package mock

import (
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/gotify/server/v3/plugin/compat"
)

// ModulePath is for convenient access of the module path of this mock plugin
const ModulePath = "github.com/gotify/server/v3/plugin/testing/mock"

// Name is for convenient access of the module path of the name of this mock plugin
const Name = "mock plugin"

// Plugin is a mock plugin.
type Plugin struct {
	// Instances holds every instance created for this mock plugin, in order.
	// The pointers are the same objects the manager holds, so tests can change
	// behavior (capabilities, failures, blocking) after initialization.
	Instances []*PluginInstance

	// ModulePathOverride, when set, is returned by PluginInfo instead of the
	// default ModulePath. This lets a test load several independent mock
	// plugins (each getting its own instance, conf and circuit breaker)
	// without compiling additional plugin files.
	ModulePathOverride string
	// NameOverride, when set, is returned by PluginInfo instead of Name.
	NameOverride string
}

// Instance returns the nth plugin instance as the same pointer the manager
// holds, so behavior can be changed after initialization.
func (c *Plugin) Instance(index int) *PluginInstance {
	return c.Instances[index]
}

// PluginInfo implements loader.PluginCompat
func (c *Plugin) PluginInfo() compat.Info {
	modulePath := ModulePath
	if c.ModulePathOverride != "" {
		modulePath = c.ModulePathOverride
	}
	name := Name
	if c.NameOverride != "" {
		name = c.NameOverride
	}
	return compat.Info{
		ModulePath: modulePath,
		Name:       name,
	}
}

// NewPluginInstance implements loader.PluginCompat
func (c *Plugin) NewPluginInstance(ctx compat.UserContext) compat.PluginInstance {
	inst := &PluginInstance{UserCtx: ctx, capabilities: compat.Capabilities{compat.Configurer, compat.Storager, compat.Messenger, compat.Displayer}}
	c.Instances = append(c.Instances, inst)
	return inst
}

// APIVersion implements loader.PluginCompat
func (c *Plugin) APIVersion() string {
	return "v1"
}

// PluginInstance is a mock plugin instance
type PluginInstance struct {
	UserCtx        compat.UserContext
	Enabled        bool
	DisplayString  string
	Config         *PluginConfig
	storageHandler compat.StorageHandler
	messageHandler compat.MessageHandler
	capabilities   compat.Capabilities
	BasePath       string

	// Inbound message (MessageReceiver) behavior.
	// ReceiveError, when non-nil, is returned for every inbound message.
	ReceiveError error
	// ReceiveDelay, when positive, blocks ReceiveMessage for that duration
	// (or until Release is called), simulating a hung/slow plugin.
	ReceiveDelay time.Duration
	// block, when non-nil, makes ReceiveMessage wait until it is closed via
	// Release(), enabling deterministic timeout tests without real sleeping.
	// All access goes through blockMu.
	block   chan struct{}
	blockMu sync.Mutex

	// receiveMu guards ReceivedMessages, ReceiveError and ReceiveDelay, which
	// dispatch goroutines write while tests read them concurrently.
	receiveMu        sync.Mutex
	receivedMessages []compat.Message
}

// BlockReceiving makes ReceiveMessage block until Release is called.
func (c *PluginInstance) BlockReceiving() {
	c.blockMu.Lock()
	defer c.blockMu.Unlock()
	c.block = make(chan struct{})
}

// Release unblocks a ReceiveMessage call previously parked by BlockReceiving.
func (c *PluginInstance) Release() {
	c.blockMu.Lock()
	defer c.blockMu.Unlock()
	if c.block != nil {
		close(c.block)
		c.block = nil
	}
}

// blockChannel returns the current blocking channel, or nil when not blocking.
func (c *PluginInstance) blockChannel() chan struct{} {
	c.blockMu.Lock()
	defer c.blockMu.Unlock()
	return c.block
}

// ReceiveMessage implements compat.PluginInstance.
func (c *PluginInstance) ReceiveMessage(msg compat.Message) error {
	if block := c.blockChannel(); block != nil {
		<-block
	} else if c.ReceiveDelay > 0 {
		time.Sleep(c.ReceiveDelay)
	}
	c.receiveMu.Lock()
	c.receivedMessages = append(c.receivedMessages, msg)
	err := c.ReceiveError
	c.receiveMu.Unlock()
	return err
}

// ReceiveCount returns how many inbound messages were actually delivered to
// the instance (calls skipped by a circuit breaker are not counted).
func (c *PluginInstance) ReceiveCount() int {
	c.receiveMu.Lock()
	defer c.receiveMu.Unlock()
	return len(c.receivedMessages)
}

// SetReceiveError sets the error returned for every inbound message. It is
// safe to call while dispatch goroutines are running.
func (c *PluginInstance) SetReceiveError(err error) {
	c.receiveMu.Lock()
	defer c.receiveMu.Unlock()
	c.ReceiveError = err
}

// PluginConfig is a mock plugin config struct
type PluginConfig struct {
	TestKey    string
	IsNotValid bool
}

var (
	disableFailUsers = make(map[uint]error)
	enableFailUsers  = make(map[uint]error)
)

// ReturnErrorOnEnableForUser registers a uid which will throw an error on enabling.
func ReturnErrorOnEnableForUser(uid uint, err error) {
	enableFailUsers[uid] = err
}

// ReturnErrorOnDisableForUser registers a uid which will throw an error on disabling.
func ReturnErrorOnDisableForUser(uid uint, err error) {
	disableFailUsers[uid] = err
}

// Enable implements compat.PluginInstance
func (c *PluginInstance) Enable() error {
	if err, ok := enableFailUsers[c.UserCtx.ID]; ok {
		return err
	}
	c.Enabled = true
	return nil
}

// Disable implements compat.PluginInstance
func (c *PluginInstance) Disable() error {
	if err, ok := disableFailUsers[c.UserCtx.ID]; ok {
		return err
	}
	c.Enabled = false
	return nil
}

// SetMessageHandler implements compat.Messenger
func (c *PluginInstance) SetMessageHandler(h compat.MessageHandler) {
	c.messageHandler = h
}

// SetStorageHandler implements compat.Storager
func (c *PluginInstance) SetStorageHandler(handler compat.StorageHandler) {
	c.storageHandler = handler
}

// SetStorage sets current storage
func (c *PluginInstance) SetStorage(b []byte) error {
	return c.storageHandler.Save(b)
}

// GetStorage sets current storage
func (c *PluginInstance) GetStorage() ([]byte, error) {
	return c.storageHandler.Load()
}

// RegisterWebhook implements compat.Webhooker
func (c *PluginInstance) RegisterWebhook(basePath string, mux *gin.RouterGroup) {
	c.BasePath = basePath
}

// SetCapability changes the capability of this plugin
func (c *PluginInstance) SetCapability(p compat.Capability, enable bool) {
	if enable {
		if slices.Contains(c.capabilities, p) {
			return
		}
		c.capabilities = append(c.capabilities, p)
	} else {
		newCap := make(compat.Capabilities, 0)
		for _, cap := range c.capabilities {
			if cap == p {
				continue
			}
			newCap = append(newCap, cap)
		}
		c.capabilities = newCap
	}
}

// Supports implements compat.PluginInstance
func (c *PluginInstance) Supports() compat.Capabilities {
	return c.capabilities
}

// DefaultConfig implements compat.Configuror
func (c *PluginInstance) DefaultConfig() any {
	return &PluginConfig{
		TestKey:    "default",
		IsNotValid: false,
	}
}

// ValidateAndSetConfig implements compat.Configuror
func (c *PluginInstance) ValidateAndSetConfig(config any) error {
	if config.(*PluginConfig).IsNotValid {
		return errors.New("conf is not valid")
	}
	c.Config = config.(*PluginConfig)
	return nil
}

// GetDisplay implements compat.Displayer
func (c *PluginInstance) GetDisplay(url *url.URL) string {
	return c.DisplayString
}

// TriggerMessage triggers a test message
func (c *PluginInstance) TriggerMessage() {
	c.messageHandler.SendMessage(compat.Message{
		Title:    "test message",
		Message:  "test",
		Priority: 2,
		Extras: map[string]any{
			"test::string": "test",
		},
	})
}
