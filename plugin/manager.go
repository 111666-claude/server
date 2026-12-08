package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"plugin"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/plugin/compat"
	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"
)

// The Database interface for encapsulating database access.
type Database interface {
	GetUsers() ([]*model.User, error)
	GetPluginConfByUserAndPath(userid uint, path string) (*model.PluginConf, error)
	CreatePluginConf(p *model.PluginConf) error
	GetPluginConfByApplicationID(appid uint) (*model.PluginConf, error)
	UpdatePluginConf(p *model.PluginConf) error
	CreateMessage(message *model.Message) error
	GetPluginConfByID(id uint) (*model.PluginConf, error)
	GetPluginConfByToken(token string) (*model.PluginConf, error)
	GetUserByID(id uint) (*model.User, error)
	CreateApplication(application *model.Application) error
	UpdateApplication(app *model.Application) error
	GetApplicationsByUser(userID uint) ([]*model.Application, error)
	GetApplicationByToken(token string) (*model.Application, error)
	GetApplicationByID(id uint) (*model.Application, error)
}

// Notifier notifies when a new message was created.
type Notifier interface {
	Notify(userID uint, message *model.MessageExternal)
}

// PluginNotifier is implemented by the plugin Manager to fan incoming
// application messages out to MessageReceiver plugins. It is the inbound
// counterpart of Notifier: plugin failures must never influence message
// storage or client delivery.
type PluginNotifier interface {
	NotifyApplicationMessages(userID uint, message *model.MessageExternal)
}

// Per-plugin call tuning defaults. A Manager snapshots these at construction;
// tests tune a specific manager via setCircuitConfig instead of mutating shared
// package state, which would race with in-flight dispatch goroutines.
var (
	defaultPluginCallTimeout       = DefaultCallTimeout
	defaultCircuitFailureThreshold = DefaultFailureThreshold
	defaultCircuitCooldown         = DefaultCooldown
)

// circuitConfig holds the per-manager failure-isolation tuning.
type circuitConfig struct {
	callTimeout      time.Duration
	failureThreshold int
	cooldown         time.Duration
}

// Manager is an encapsulating layer for plugins and manages all plugins and its instances.
type Manager struct {
	mutex     *sync.RWMutex
	instances map[uint]compat.PluginInstance
	plugins   map[string]compat.Plugin
	breakers  map[uint]*CircuitBreaker
	messages  chan MessageWithUserID
	db        Database
	mux       *gin.RouterGroup
	notifier  Notifier
	now       func() time.Time
	// persistMu serializes circuit-state writes so that transition callbacks
	// fired in quick succession (open -> half-open -> closed) cannot reach the
	// database out of order and resurrect a stale state.
	persistMu sync.Mutex
	// lastPersistedSeq records, per plugin, the newest transition already
	// written; older callbacks are discarded.
	lastPersistedSeq map[uint]uint64
	config           circuitConfig
}

// NewManager created a Manager from configurations.
func NewManager(db Database, directory string, mux *gin.RouterGroup, notifier Notifier) (*Manager, error) {
	manager := &Manager{
		mutex:            &sync.RWMutex{},
		instances:        map[uint]compat.PluginInstance{},
		plugins:          map[string]compat.Plugin{},
		breakers:         map[uint]*CircuitBreaker{},
		lastPersistedSeq: map[uint]uint64{},
		messages:         make(chan MessageWithUserID),
		db:               db,
		mux:              mux,
		notifier:         notifier,
		now:              time.Now,
		config: circuitConfig{
			callTimeout:      defaultPluginCallTimeout,
			failureThreshold: defaultCircuitFailureThreshold,
			cooldown:         defaultCircuitCooldown,
		},
	}

	go func() {
		for {
			message := <-manager.messages
			internalMsg := &model.Message{
				ApplicationID: message.Message.ApplicationID,
				Title:         message.Message.Title,
				Priority:      *message.Message.Priority,
				Date:          message.Message.Date,
				Message:       message.Message.Message,
			}
			if message.Message.Extras != nil {
				internalMsg.Extras, _ = json.Marshal(message.Message.Extras)
			}
			db.CreateMessage(internalMsg)
			message.Message.ID = internalMsg.ID
			notifier.Notify(message.UserID, &message.Message)
		}
	}()

	if err := manager.loadPlugins(directory); err != nil {
		return nil, err
	}

	users, err := manager.db.GetUsers()
	if err != nil {
		return nil, err
	}
	for _, user := range users {
		if err := manager.initializeForUser(*user); err != nil {
			return nil, err
		}
	}

	return manager, nil
}

// ErrAlreadyEnabledOrDisabled is returned on SetPluginEnabled call when a plugin is already enabled or disabled.
var ErrAlreadyEnabledOrDisabled = errors.New("config is already enabled/disabled")

// NotifyApplicationMessages fans an incoming application message out to every
// enabled MessageReceiver plugin of the owning user. The fan-out runs in its
// own goroutine and never returns an error: a slow or failing plugin must not
// delay, much less block, storing the message or pushing it to connected
// clients. Each plugin invocation is additionally bounded by the manager's
// call timeout and protected by that plugin's circuit breaker.
//
// Messages produced by a plugin's own internal application are not fed back
// to plugins, which would otherwise create notification loops.
func (m *Manager) NotifyApplicationMessages(userID uint, message *model.MessageExternal) {
	if message == nil {
		return
	}
	if m.isInternalApplication(message.ApplicationID) {
		return
	}
	go m.dispatchToPlugins(userID, *message)
}

func (m *Manager) isInternalApplication(applicationID uint) bool {
	app, err := m.db.GetApplicationByID(applicationID)
	if err != nil || app == nil {
		// Do not assume unknown applications are internal; delivery is the
		// safe default and the error is logged for observability.
		log.Warn().Err(err).Uint("application_id", applicationID).Msg("Could not look up application for plugin dispatch")
		return false
	}
	return app.Internal
}

func (m *Manager) dispatchToPlugins(userID uint, message model.MessageExternal) {
	m.mutex.RLock()
	type target struct {
		pluginID uint
		instance compat.PluginInstance
	}
	targets := make([]target, 0)
	for pluginID, instance := range m.instances {
		if !compat.HasSupport(instance, compat.MessageReceiver) {
			continue
		}
		targets = append(targets, target{pluginID: pluginID, instance: instance})
	}
	confByID := make(map[uint]*model.PluginConf, len(targets))
	for _, t := range targets {
		conf, err := m.db.GetPluginConfByID(t.pluginID)
		if err != nil {
			log.Error().Err(err).Uint("plugin_id", t.pluginID).Msg("Could not load plugin conf for dispatch")
			continue
		}
		if conf == nil || conf.UserID != userID || !conf.Enabled {
			continue
		}
		confByID[t.pluginID] = conf
	}
	m.mutex.RUnlock()

	compatMsg := compat.Message{
		Message:  message.Message,
		Title:    message.Title,
		Priority: 0,
		Extras:   message.Extras,
	}
	if message.Priority != nil {
		compatMsg.Priority = *message.Priority
	}

	for _, t := range targets {
		if _, ok := confByID[t.pluginID]; !ok {
			continue
		}
		m.deliverToPlugin(t.pluginID, t.instance, compatMsg)
	}
}

func (m *Manager) deliverToPlugin(pluginID uint, instance compat.PluginInstance, msg compat.Message) {
	breaker := m.breakerFor(pluginID)
	err := breaker.Do(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), m.config.callTimeout)
		defer cancel()

		done := make(chan error, 1)
		go func() {
			done <- instance.ReceiveMessage(msg)
		}()

		select {
		case callErr := <-done:
			return callErr
		case <-ctx.Done():
			return fmt.Errorf("plugin %d did not process the message within %s: %w", pluginID, m.config.callTimeout, ctx.Err())
		}
	})

	if errors.Is(err, ErrCircuitOpen) {
		log.Debug().Uint("plugin_id", pluginID).Msg("Skipping plugin dispatch: circuit open")
	} else if err != nil {
		log.Warn().Err(err).Uint("plugin_id", pluginID).Msg("Plugin message delivery failed")
	}
	// Persistence is driven by the breaker's state-transition hook, so there
	// is nothing to write here: a failure that does not trip the breaker (the
	// threshold was not reached yet) intentionally leaves the stored state
	// untouched.
}

// newBreaker builds a breaker wired to persist every state transition.
func (m *Manager) newBreaker(pluginID uint) *CircuitBreaker {
	breaker := NewCircuitBreaker(pluginID, m.config.failureThreshold, m.config.cooldown, m.now)
	breaker.SetStateChangeHook(m.onCircuitStateChange)
	return breaker
}

// setCircuitConfig overrides the failure-isolation tuning of this manager.
// Test-only: it mutates the manager's own configuration rather than shared
// package state, so it cannot race with goroutines owned by another manager.
func (m *Manager) setCircuitConfig(callTimeout time.Duration, failureThreshold int, cooldown time.Duration) {
	m.config = circuitConfig{
		callTimeout:      callTimeout,
		failureThreshold: failureThreshold,
		cooldown:         cooldown,
	}
}

// onCircuitStateChange is the breaker's transition callback. It runs on its
// own goroutine, so a slow database never blocks message dispatch.
func (m *Manager) onCircuitStateChange(pluginID uint, seq uint64, status CircuitStatus) {
	if err := m.writeCircuitState(pluginID, seq, status); err != nil {
		log.Error().Err(err).Uint("plugin_id", pluginID).Msg("Could not persist plugin circuit state")
	}
}

// breakerFor returns the circuit breaker for a plugin instance, creating it
// lazily. Breakers are created during initialization in practice; this keeps
// lookups safe even if an instance is registered without initialization.
func (m *Manager) breakerFor(pluginID uint) *CircuitBreaker {
	m.mutex.RLock()
	breaker, ok := m.breakers[pluginID]
	m.mutex.RUnlock()
	if ok {
		return breaker
	}

	m.mutex.Lock()
	defer m.mutex.Unlock()
	if breaker, ok = m.breakers[pluginID]; ok {
		return breaker
	}
	breaker = m.newBreaker(pluginID)
	m.breakers[pluginID] = breaker
	return breaker
}

// CircuitStatus returns the observable circuit breaker snapshot of a plugin.
func (m *Manager) CircuitStatus(pluginID uint) (CircuitStatus, error) {
	if _, err := m.Instance(pluginID); err != nil {
		return CircuitStatus{}, errors.New("instance not found")
	}
	return m.breakerFor(pluginID).Status(), nil
}

// AllCircuitStatuses returns snapshots for every managed plugin instance.
func (m *Manager) AllCircuitStatuses() []CircuitStatus {
	m.mutex.RLock()
	ids := make([]uint, 0, len(m.instances))
	for id := range m.instances {
		ids = append(ids, id)
	}
	m.mutex.RUnlock()

	statuses := make([]CircuitStatus, 0, len(ids))
	for _, id := range ids {
		statuses = append(statuses, m.breakerFor(id).Status())
	}
	return statuses
}

// ResetCircuit manually closes a plugin's circuit so the next message is
// delivered immediately instead of waiting for the cooldown. It backs the
// admin "retry now" action and does not touch the plugin's enabled flag.
func (m *Manager) ResetCircuit(pluginID uint) error {
	if _, err := m.Instance(pluginID); err != nil {
		return errors.New("instance not found")
	}
	breaker := m.breakerFor(pluginID)
	breaker.Reset()
	// Persist synchronously so the admin gets a definite result; the reset
	// hook also fires, but its write is superseded by this one.
	return m.writeCircuitState(pluginID, breaker.CurrentSeq(), breaker.Status())
}

// writeCircuitState persists a circuit snapshot onto the plugin conf. A
// dedicated lock plus a per-plugin sequence guard order concurrent transition
// callbacks so an earlier state (e.g. half-open) can never overwrite a later
// one (e.g. closed). Persistence failures are returned to synchronous callers
// (admin reset) or logged by the transition hook; they never propagate into
// the message path because the in-memory breaker still isolates the plugin.
func (m *Manager) writeCircuitState(pluginID uint, seq uint64, status CircuitStatus) error {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	if seq < m.lastPersistedSeq[pluginID] {
		// A newer transition was already persisted; this callback is stale.
		return nil
	}
	m.lastPersistedSeq[pluginID] = seq

	conf, err := m.db.GetPluginConfByID(pluginID)
	if err != nil {
		return err
	}
	if conf == nil {
		return nil
	}
	conf.CircuitState = string(status.State)
	conf.CircuitOpenedAt = status.OpenedAt
	conf.CircuitLastError = status.LastError
	return m.db.UpdatePluginConf(conf)
}

// setClock overrides the clock used by the manager and all breakers created
// so far. It exists for deterministic tests; production code keeps the
// default time.Now clock.
func (m *Manager) setClock(now func() time.Time) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.now = now
	for _, breaker := range m.breakers {
		breaker.mu.Lock()
		breaker.now = now
		breaker.mu.Unlock()
	}
}

// restoreCircuitState rehydrates a breaker from the persisted plugin conf.
// A plugin that was suspended when the server stopped must not be treated as
// healthy on the next start: the breaker reopens with a fresh cooldown. A
// half-open probe that never completed is treated as a failed open for the
// same reason — no successful call was ever observed.
func (m *Manager) restoreCircuitState(breaker *CircuitBreaker, conf *model.PluginConf) {
	switch CircuitState(conf.CircuitState) {
	case CircuitOpen, CircuitHalfOpen:
		// A half-open probe that never completed is treated as a failed open:
		// no successful call was ever observed, so assuming health would be
		// unsafe. RestoreAsOpen starts a fresh cooldown without writing back.
		breaker.RestoreAsOpen(conf.CircuitLastError)
		log.Warn().
			Uint("plugin_id", conf.ID).
			Str("last_error", conf.CircuitLastError).
			Msg("Plugin circuit restored as open after restart; plugin stays suspended until cooldown or manual retry")
	case CircuitClosed:
		// Explicitly healthy: nothing to do.
	default:
		// Legacy rows written before this feature have an empty state.
	}
}

// SetPluginEnabled sets the plugins enabled state.
func (m *Manager) SetPluginEnabled(pluginID uint, enabled bool) error {
	instance, err := m.Instance(pluginID)
	if err != nil {
		return errors.New("instance not found")
	}
	conf, err := m.db.GetPluginConfByID(pluginID)
	if err != nil {
		return err
	}

	if conf.Enabled == enabled {
		return ErrAlreadyEnabledOrDisabled
	}

	m.mutex.Lock()
	defer m.mutex.Unlock()

	if enabled {
		err = instance.Enable()
	} else {
		err = instance.Disable()
	}
	if err != nil {
		return err
	}

	if newConf, err := m.db.GetPluginConfByID(pluginID); /* conf might be updated by instance */ err == nil {
		conf = newConf
	}
	conf.Enabled = enabled
	if enabled {
		// Explicitly enabling a plugin is an admin decision to give it a
		// fresh start: clear any suspended state immediately.
		if breaker, ok := m.breakers[pluginID]; ok {
			breaker.Reset()
		}
		conf.CircuitState = string(CircuitClosed)
		conf.CircuitOpenedAt = time.Time{}
		conf.CircuitLastError = ""
	}
	return m.db.UpdatePluginConf(conf)
}

// PluginInfo returns plugin info.
func (m *Manager) PluginInfo(modulePath string) compat.Info {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if p, ok := m.plugins[modulePath]; ok {
		return p.PluginInfo()
	}
	log.Warn().Str("module_path", modulePath).Msg("Could not get plugin info")
	return compat.Info{
		Name:        "UNKNOWN",
		ModulePath:  modulePath,
		Description: "Oops something went wrong",
	}
}

// Instance returns an instance with the given ID.
func (m *Manager) Instance(pluginID uint) (compat.PluginInstance, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if instance, ok := m.instances[pluginID]; ok {
		return instance, nil
	}
	return nil, errors.New("instance not found")
}

// HasInstance returns whether the given plugin ID has a corresponding instance.
func (m *Manager) HasInstance(pluginID uint) bool {
	instance, err := m.Instance(pluginID)
	return err == nil && instance != nil
}

// RemoveUser disabled all plugins of a user when the user is disabled.
func (m *Manager) RemoveUser(userID uint) error {
	for _, p := range m.plugins {
		pluginConf, err := m.db.GetPluginConfByUserAndPath(userID, p.PluginInfo().ModulePath)
		if err != nil {
			return err
		}
		if pluginConf == nil {
			continue
		}
		if pluginConf.Enabled {
			inst, err := m.Instance(pluginConf.ID)
			if err != nil {
				continue
			}
			m.mutex.Lock()
			err = inst.Disable()
			m.mutex.Unlock()
			if err != nil {
				return err
			}
		}
		m.mutex.Lock()
		delete(m.instances, pluginConf.ID)
		delete(m.breakers, pluginConf.ID)
		m.persistMu.Lock()
		delete(m.lastPersistedSeq, pluginConf.ID)
		m.persistMu.Unlock()
		m.mutex.Unlock()
	}
	return nil
}

type pluginFileLoadError struct {
	Filename        string
	UnderlyingError error
}

func (c pluginFileLoadError) Error() string {
	return fmt.Sprintf("error while loading plugin %s: %s", c.Filename, c.UnderlyingError)
}

func (m *Manager) loadPlugins(directory string) error {
	if directory == "" {
		return nil
	}

	pluginFiles, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("error while reading directory %s", err)
	}
	for _, f := range pluginFiles {
		if f.IsDir() {
			continue
		}

		name := f.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}

		pluginPath := filepath.Join(directory, "./", name)

		log.Info().Str("path", pluginPath).Msg("Loading plugin")
		pRaw, err := plugin.Open(pluginPath)
		if err != nil {
			return pluginFileLoadError{name, err}
		}
		compatPlugin, err := compat.Wrap(pRaw)
		if err != nil {
			return pluginFileLoadError{name, err}
		}
		if err := m.LoadPlugin(compatPlugin); err != nil {
			return pluginFileLoadError{name, err}
		}
	}
	return nil
}

// LoadPlugin loads a compat plugin, exported to sideload plugins for testing purposes.
func (m *Manager) LoadPlugin(compatPlugin compat.Plugin) error {
	modulePath := compatPlugin.PluginInfo().ModulePath
	if _, ok := m.plugins[modulePath]; ok {
		return fmt.Errorf("plugin with module path %s is present at least twice", modulePath)
	}
	m.plugins[modulePath] = compatPlugin
	return nil
}

// InitializeForUserID initializes all plugin instances for a given user.
func (m *Manager) InitializeForUserID(userID uint) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	user, err := m.db.GetUserByID(userID)
	if err != nil {
		return err
	}
	if user != nil {
		return m.initializeForUser(*user)
	}
	return fmt.Errorf("user with id %d not found", userID)
}

func (m *Manager) initializeForUser(user model.User) error {
	userCtx := compat.UserContext{
		ID:    user.ID,
		Name:  user.Name,
		Admin: user.Admin,
	}

	for _, p := range m.plugins {
		if err := m.initializeSingleUserPlugin(userCtx, p); err != nil {
			return err
		}
	}

	apps, err := m.db.GetApplicationsByUser(user.ID)
	if err != nil {
		return err
	}
	for _, app := range apps {
		conf, err := m.db.GetPluginConfByApplicationID(app.ID)
		if err != nil {
			return err
		}
		if conf != nil {
			_, compatExist := m.plugins[conf.ModulePath]
			app.Internal = compatExist
		} else {
			app.Internal = false
		}
		m.db.UpdateApplication(app)
	}

	return nil
}

func (m *Manager) initializeSingleUserPlugin(userCtx compat.UserContext, p compat.Plugin) error {
	info := p.PluginInfo()
	instance := p.NewPluginInstance(userCtx)
	userID := userCtx.ID

	pluginConf, err := m.db.GetPluginConfByUserAndPath(userID, info.ModulePath)
	if err != nil {
		return err
	}

	if pluginConf == nil {
		var err error
		pluginConf, err = m.createPluginConf(instance, info, userID)
		if err != nil {
			return err
		}
	}

	m.instances[pluginConf.ID] = instance

	// Every instance gets a breaker; on restart a previously suspended
	// plugin is restored as open instead of being assumed healthy.
	if breaker, exists := m.breakers[pluginConf.ID]; !exists {
		breaker = m.newBreaker(pluginConf.ID)
		m.breakers[pluginConf.ID] = breaker
		m.restoreCircuitState(breaker, pluginConf)
	}

	if compat.HasSupport(instance, compat.Messenger) {
		if pluginConf.ApplicationID == 0 {
			// The Messenger capability was added after this plugin was first
			// initialized for the user, so no internal application exists yet.
			// Create one now, otherwise messages would be stored with
			// application_id = 0 and become orphaned (not shown, not deletable).
			app, err := m.createInternalApplication(info, userID)
			if err != nil {
				return err
			}
			pluginConf.ApplicationID = app.ID
			if err := m.db.UpdatePluginConf(pluginConf); err != nil {
				return err
			}
		}
		instance.SetMessageHandler(redirectToChannel{
			ApplicationID: pluginConf.ApplicationID,
			UserID:        pluginConf.UserID,
			Messages:      m.messages,
		})
	}
	if compat.HasSupport(instance, compat.Storager) {
		instance.SetStorageHandler(dbStorageHandler{pluginConf.ID, m.db})
	}
	if compat.HasSupport(instance, compat.Configurer) {
		m.initializeConfigurerForSingleUserPlugin(instance, pluginConf)
	}
	if compat.HasSupport(instance, compat.Webhooker) {
		id := pluginConf.ID
		g := m.mux.Group(pluginConf.Token+"/", requirePluginEnabled(id, m.db))
		instance.RegisterWebhook(strings.Replace(g.BasePath(), ":id", strconv.Itoa(int(id)), 1), g)
	}
	if pluginConf.Enabled {
		err := instance.Enable()
		if err != nil {
			// Single user plugin cannot be enabled
			// Don't panic, disable for now and wait for user to update config
			log.Warn().Err(err).Str("user", userCtx.Name).Msg("Plugin initialize failed, disabling now")
			pluginConf.Enabled = false
			m.db.UpdatePluginConf(pluginConf)
		}
	}
	return nil
}

func (m *Manager) initializeConfigurerForSingleUserPlugin(instance compat.PluginInstance, pluginConf *model.PluginConf) {
	if len(pluginConf.Config) == 0 {
		// The Configurer is newly implemented
		// Use the default config
		pluginConf.Config, _ = yaml.Marshal(instance.DefaultConfig())
		m.db.UpdatePluginConf(pluginConf)
	}
	c := instance.DefaultConfig()
	if yaml.Unmarshal(pluginConf.Config, c) != nil || instance.ValidateAndSetConfig(c) != nil {
		pluginConf.Enabled = false

		log.Warn().
			Str("module_path", pluginConf.ModulePath).
			Uint("user_id", pluginConf.UserID).
			Msg("Plugin failed to initialize because it rejected the current config. It might be outdated. A default config is used and the user would need to enable it again.")
		newConf := bytes.NewBufferString("# Plugin initialization failed because it rejected the current config. It might be outdated.\r\n# A default plugin configuration is used:\r\n")

		d, _ := yaml.Marshal(c)
		newConf.Write(d)
		newConf.WriteString("\r\n")

		newConf.WriteString("# The original configuration: \r\n")
		oldConf := bufio.NewScanner(bytes.NewReader(pluginConf.Config))
		for oldConf.Scan() {
			newConf.WriteString("# ")
			newConf.WriteString(oldConf.Text())
			newConf.WriteString("\r\n")
		}

		pluginConf.Config = newConf.Bytes()

		m.db.UpdatePluginConf(pluginConf)
		instance.ValidateAndSetConfig(instance.DefaultConfig())
	}
}

func (m *Manager) createPluginConf(instance compat.PluginInstance, info compat.Info, userID uint) (*model.PluginConf, error) {
	pluginConf := &model.PluginConf{
		UserID:     userID,
		ModulePath: info.ModulePath,
		Token:      auth.GeneratePluginToken(),
	}
	if compat.HasSupport(instance, compat.Configurer) {
		pluginConf.Config, _ = yaml.Marshal(instance.DefaultConfig())
	}
	if compat.HasSupport(instance, compat.Messenger) {
		app, err := m.createInternalApplication(info, userID)
		if err != nil {
			return nil, err
		}
		pluginConf.ApplicationID = app.ID
	}
	if err := m.db.CreatePluginConf(pluginConf); err != nil {
		return nil, err
	}
	return pluginConf, nil
}

// createInternalApplication creates the auto generated internal application a
// Messenger plugin uses to publish its messages.
func (m *Manager) createInternalApplication(info compat.Info, userID uint) (*model.Application, error) {
	tokenPublic, _ := auth.GenerateApplicationToken()
	app := &model.Application{
		Token:       tokenPublic,
		Name:        info.String(),
		UserID:      userID,
		Internal:    true,
		Description: fmt.Sprintf("auto generated application for %s", info.ModulePath),
	}
	if err := m.db.CreateApplication(app); err != nil {
		return nil, err
	}
	return app, nil
}
