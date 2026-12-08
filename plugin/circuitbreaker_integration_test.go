//go:build linux || darwin

package plugin

import (
	"errors"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/plugin/compat"
	"github.com/gotify/server/v3/plugin/testing/mock"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

const (
	brokenPluginPath = "github.com/gotify/server/v3/plugin/testing/mock/broken-receiver"
	goodPluginPath   = "github.com/gotify/server/v3/plugin/testing/mock/good-receiver"

	// Test tuning: a short real timeout makes the blocking plugin fail fast,
	// while the cooldown is driven entirely by the frozen clock.
	testCallTimeout      = 25 * time.Millisecond
	testFailureThreshold = 3
	testCooldown         = time.Minute
)

// CircuitBreakerSuite exercises bounded failure isolation end to end:
// one failing plugin and one healthy plugin share a user, a frozen clock
// controls the cooldown, and the tests count actual plugin invocations and
// stored/pushed messages.
type CircuitBreakerSuite struct {
	suite.Suite
	db      *testdb.Database
	manager *Manager
	clock   *fakeClock

	broken     *mock.Plugin
	brokenInst *mock.PluginInstance
	good       *mock.Plugin
	goodInst   *mock.PluginInstance

	brokenID uint
	goodID   uint
	appID    uint

	notified []*model.MessageExternal
}

func TestCircuitBreakerSuite(t *testing.T) {
	suite.Run(t, new(CircuitBreakerSuite))
}

func (s *CircuitBreakerSuite) SetupTest() {
	s.clock = newFakeClock()
	s.db = testdb.NewDBWithDefaultUser(s.T())
	s.notified = nil

	e := gin.New()
	manager, err := NewManager(s.db.GormDatabase, "", e.Group("/plugin/:id/custom/"), s)
	s.Require().NoError(err)
	manager.setClock(s.clock.Now)
	manager.setCircuitConfig(testCallTimeout, testFailureThreshold, testCooldown)
	s.manager = manager

	s.broken = &mock.Plugin{ModulePathOverride: brokenPluginPath, NameOverride: "broken receiver"}
	s.good = &mock.Plugin{ModulePathOverride: goodPluginPath, NameOverride: "good receiver"}
	s.Require().NoError(manager.LoadPlugin(s.broken))
	s.Require().NoError(manager.LoadPlugin(s.good))

	userCtx := compat.UserContext{ID: 1, Admin: true}
	s.Require().NoError(manager.initializeSingleUserPlugin(userCtx, s.broken))
	s.Require().NoError(manager.initializeSingleUserPlugin(userCtx, s.good))

	s.brokenInst = s.broken.Instance(0)
	s.goodInst = s.good.Instance(0)
	s.brokenInst.SetCapability(compat.MessageReceiver, true)
	s.goodInst.SetCapability(compat.MessageReceiver, true)

	s.brokenID = s.getConfID(brokenPluginPath, 1)
	s.goodID = s.getConfID(goodPluginPath, 1)
	s.appID = s.createExternalApp()

	s.Require().NoError(manager.SetPluginEnabled(s.brokenID, true))
	s.Require().NoError(manager.SetPluginEnabled(s.goodID, true))
}

func (s *CircuitBreakerSuite) getConfID(modulePath string, userID uint) uint {
	conf, err := s.db.GetPluginConfByUserAndPath(userID, modulePath)
	s.Require().NoError(err)
	s.Require().NotNil(conf)
	return conf.ID
}

func (s *CircuitBreakerSuite) createExternalApp() uint {
	app := &model.Application{
		Token:    "Aexternal_circuit",
		Name:     "circuit test app",
		UserID:   1,
		Internal: false,
	}
	s.Require().NoError(s.db.CreateApplication(app))
	return app.ID
}

// Notify implements Notifier, recording every client push.
func (s *CircuitBreakerSuite) Notify(_ uint, message *model.MessageExternal) {
	s.notified = append(s.notified, message)
}

func (s *CircuitBreakerSuite) externalMessage(text string) *model.MessageExternal {
	prio := 5
	return &model.MessageExternal{
		ApplicationID: s.appID,
		Title:         "t",
		Message:       text,
		Priority:      &prio,
		Date:          s.clock.Now(),
	}
}

// waitFor blocks until cond is true or the timeout elapses.
func (s *CircuitBreakerSuite) waitFor(cond func() bool, msg string) {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	s.Fail("timed out waiting for: " + msg)
}

// persistedState reads the circuit state written to the database, allowing
// tests to wait for the asynchronous persistence instead of racing it.
func (s *CircuitBreakerSuite) persistedState(pluginID uint) string {
	conf, err := s.db.GetPluginConfByID(pluginID)
	s.Require().NoError(err)
	return conf.CircuitState
}

func (s *CircuitBreakerSuite) waitForPersistedState(pluginID uint, want CircuitState) {
	s.waitFor(func() bool { return CircuitState(s.persistedState(pluginID)) == want },
		"persisted circuit state "+string(want))
}

// dispatch simulates one incoming application message through the public
// manager entry point.
func (s *CircuitBreakerSuite) dispatch(text string) {
	s.manager.NotifyApplicationMessages(1, s.externalMessage(text))
}

// TestHealthyPluginReceivesEveryMessage establishes the baseline: with no
// failures both plugins are invoked once per message.
func (s *CircuitBreakerSuite) TestHealthyPluginReceivesEveryMessage() {
	for i := 0; i < 5; i++ {
		s.dispatch("ok")
	}
	s.waitFor(func() bool { return s.goodInst.ReceiveCount() == 5 }, "good plugin to receive 5 messages")
	s.waitFor(func() bool { return s.brokenInst.ReceiveCount() == 5 }, "broken plugin (not yet failing) to receive 5 messages")

	status, err := s.manager.CircuitStatus(s.goodID)
	s.Require().NoError(err)
	assert.Equal(s.T(), CircuitClosed, status.State)
	status, err = s.manager.CircuitStatus(s.brokenID)
	s.Require().NoError(err)
	assert.Equal(s.T(), CircuitClosed, status.State)
}

// TestBlockingPluginTimesOutAndTrips verifies the call deadline: a plugin
// whose ReceiveMessage never returns counts as a failure after the timeout
// instead of blocking message processing, and trips after the threshold.
func (s *CircuitBreakerSuite) TestBlockingPluginTimesOutAndTrips() {
	s.brokenInst.BlockReceiving()

	for i := 0; i < testFailureThreshold; i++ {
		s.dispatch("blocked")
	}
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.State == CircuitOpen
	}, "blocking plugin to trip on timeouts")

	status, _ := s.manager.CircuitStatus(s.brokenID)
	assert.Equal(s.T(), int64(testFailureThreshold), status.TotalCalls)
	assert.Equal(s.T(), int64(testFailureThreshold), status.TotalFailures)
	assert.Contains(s.T(), status.LastError, "did not process the message within")

	// The healthy plugin was never delayed by the blocking one.
	s.waitFor(func() bool { return s.goodInst.ReceiveCount() == testFailureThreshold },
		"healthy plugin unaffected by blocking plugin")

	// Unblock the parked calls so their goroutines can finish; the breaker is
	// already open, so they no longer influence the state.
	s.brokenInst.Release()
}

// TestFailingPluginTripsAndGetsIsolated is the core failure-isolation test:
// after threshold consecutive failures the broken plugin stops being called,
// while the healthy plugin keeps receiving every message.
func (s *CircuitBreakerSuite) TestFailingPluginTripsAndGetsIsolated() {
	s.brokenInst.SetReceiveError(errors.New("plugin boom"))

	const total = 8
	for i := 0; i < total; i++ {
		s.dispatch("msg")
	}

	// Wait until every dispatch has been accounted for: calls plus skips
	// equals the number of messages. The breaker opens after the threshold,
	// but a call already past the gate when it trips may still run, so the
	// exact split can be threshold or threshold+1 depending on scheduling.
	s.waitFor(func() bool {
		status, _ := s.manager.CircuitStatus(s.brokenID)
		return status.State == CircuitOpen &&
			status.TotalCalls+status.TotalSkipped == int64(total)
	}, "broken circuit to open and account for every message")

	s.waitFor(func() bool { return s.goodInst.ReceiveCount() == total }, "good plugin to receive every message")

	brokenStatus, err := s.manager.CircuitStatus(s.brokenID)
	s.Require().NoError(err)
	assert.Equal(s.T(), CircuitOpen, brokenStatus.State)
	assert.Equal(s.T(), testFailureThreshold, brokenStatus.ConsecutiveFails)
	// Bounded isolation: at most one extra call can slip through while the
	// breaker trips, never the full burst.
	assert.LessOrEqual(s.T(), brokenStatus.TotalCalls, int64(testFailureThreshold+1))
	assert.GreaterOrEqual(s.T(), brokenStatus.TotalCalls, int64(testFailureThreshold))
	assert.Equal(s.T(), brokenStatus.TotalCalls, brokenStatus.TotalFailures)
	assert.Equal(s.T(), int64(total), brokenStatus.TotalCalls+brokenStatus.TotalSkipped)
	assert.Contains(s.T(), brokenStatus.LastError, "plugin boom")
	// The number of real plugin invocations matches the calls the breaker allowed.
	assert.Equal(s.T(), int(brokenStatus.TotalCalls), s.brokenInst.ReceiveCount())

	goodStatus, err := s.manager.CircuitStatus(s.goodID)
	s.Require().NoError(err)
	assert.Equal(s.T(), CircuitClosed, goodStatus.State)
	assert.Equal(s.T(), int64(total), goodStatus.TotalCalls)
	assert.Equal(s.T(), total, s.goodInst.ReceiveCount())

	// The open state was persisted for restart recovery.
	s.waitForPersistedState(s.brokenID, CircuitOpen)
	conf, err := s.db.GetPluginConfByID(s.brokenID)
	s.Require().NoError(err)
	assert.Equal(s.T(), string(CircuitOpen), conf.CircuitState)
	assert.False(s.T(), conf.CircuitOpenedAt.IsZero())
	assert.Contains(s.T(), conf.CircuitLastError, "plugin boom")
}

// TestCooldownReleasesSingleProbe verifies the half-open behavior with the
// frozen clock: exactly one probe goes out, and its success reopens traffic.
func (s *CircuitBreakerSuite) TestCooldownReleasesSingleProbe() {
	s.brokenInst.SetReceiveError(errors.New("boom"))
	for i := 0; i < testFailureThreshold; i++ {
		s.dispatch("msg")
	}
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.State == CircuitOpen
	}, "circuit to open")

	// Before the cooldown, calls stay skipped. Make sure each skipped
	// dispatch has actually been processed before moving the frozen clock,
	// otherwise an in-flight goroutine could observe the advanced time.
	s.dispatch("while-open")
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.TotalSkipped >= 1
	}, "first open-period call to be skipped")
	s.clock.Advance(30 * time.Second)
	s.dispatch("still-open")
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.TotalSkipped >= 2
	}, "second open-period call to be skipped")
	st, _ := s.manager.CircuitStatus(s.brokenID)
	assert.Equal(s.T(), CircuitOpen, st.State)
	callsBeforeProbe := s.brokenInst.ReceiveCount()

	// Cooldown elapses: the next message becomes the single probe.
	s.clock.Advance(30 * time.Second)
	s.brokenInst.SetReceiveError(nil) // plugin recovered
	s.dispatch("probe")
	s.waitFor(func() bool {
		status, _ := s.manager.CircuitStatus(s.brokenID)
		return status.State == CircuitClosed
	}, "successful probe to close the circuit")

	assert.Equal(s.T(), callsBeforeProbe+1, s.brokenInst.ReceiveCount(), "exactly one probe call must reach the plugin")

	// Traffic is fully restored.
	s.dispatch("after-recovery")
	s.waitFor(func() bool {
		return s.brokenInst.ReceiveCount() == callsBeforeProbe+2
	}, "traffic to resume after recovery")

	status, _ := s.manager.CircuitStatus(s.brokenID)
	assert.Equal(s.T(), CircuitClosed, status.State)
	assert.Equal(s.T(), 0, status.ConsecutiveFails)

	// Recovery is persisted too, including clearing the opened-at timestamp.
	s.waitFor(func() bool {
		c, err := s.db.GetPluginConfByID(s.brokenID)
		s.Require().NoError(err)
		return c.CircuitState == string(CircuitClosed) && c.CircuitOpenedAt.IsZero()
	}, "persisted closed state with cleared opened-at")
	conf, err := s.db.GetPluginConfByID(s.brokenID)
	s.Require().NoError(err)
	assert.Equal(s.T(), string(CircuitClosed), conf.CircuitState)
	assert.True(s.T(), conf.CircuitOpenedAt.IsZero())
}

// TestFailedProbeReopensCircuit checks that a failing half-open probe
// restarts the cooldown instead of accidentally closing the breaker.
func (s *CircuitBreakerSuite) TestFailedProbeReopensCircuit() {
	s.brokenInst.SetReceiveError(errors.New("still broken"))
	for i := 0; i < testFailureThreshold; i++ {
		s.dispatch("msg")
	}
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.State == CircuitOpen
	}, "circuit to open")

	firstOpenedAt := s.breakerOpenedAt()
	s.clock.Advance(time.Minute)
	s.dispatch("probe")
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.State == CircuitOpen && s.breakerOpenedAt().After(firstOpenedAt)
	}, "failed probe to reopen with a fresh cooldown")

	status, _ := s.manager.CircuitStatus(s.brokenID)
	assert.Equal(s.T(), CircuitOpen, status.State)
	assert.Equal(s.T(), s.clock.Now(), status.OpenedAt)

	// Immediately after the failed probe, calls are skipped again.
	skippedBefore := s.breakerStatus().TotalSkipped
	s.dispatch("blocked-again")
	s.waitFor(func() bool {
		return s.breakerStatus().TotalSkipped > skippedBefore
	}, "post-probe call to be skipped")
	status, _ = s.manager.CircuitStatus(s.brokenID)
	assert.GreaterOrEqual(s.T(), status.TotalSkipped, int64(1))
}

// TestManualRetryClosesCircuit backs the admin action: ResetCircuit lets the
// next message through without waiting for the cooldown.
func (s *CircuitBreakerSuite) TestManualRetryClosesCircuit() {
	s.brokenInst.SetReceiveError(errors.New("boom"))
	for i := 0; i < testFailureThreshold; i++ {
		s.dispatch("msg")
	}
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.State == CircuitOpen
	}, "circuit to open")

	s.Require().NoError(s.manager.ResetCircuit(s.brokenID))
	status, err := s.manager.CircuitStatus(s.brokenID)
	s.Require().NoError(err)
	assert.Equal(s.T(), CircuitClosed, status.State)

	// No clock advancement: the very next message is delivered immediately.
	before := s.brokenInst.ReceiveCount()
	s.dispatch("manual-retry")
	s.waitFor(func() bool { return s.brokenInst.ReceiveCount() == before+1 }, "manual retry to deliver immediately")

	conf, err := s.db.GetPluginConfByID(s.brokenID)
	s.Require().NoError(err)
	assert.Equal(s.T(), string(CircuitClosed), conf.CircuitState)
}

// TestPluginErrorsDoNotBlockMessagePersistenceAndPush verifies the ordering
// guarantee, mirroring the production sequence in api/message.go: the message
// is first stored, then clients are notified, and only afterwards the plugin
// manager is invoked. Plugin health must not change the first two steps.
func (s *CircuitBreakerSuite) TestPluginErrorsDoNotBlockMessagePersistenceAndPush() {
	s.brokenInst.SetReceiveError(errors.New("boom"))

	const total = 6
	for i := 0; i < total; i++ {
		// Same order as MessageAPI.createMessage.
		internal := &model.Message{
			ApplicationID: s.appID,
			Title:         "t",
			Message:       "hello",
			Priority:      5,
			Date:          s.clock.Now(),
		}
		s.Require().NoError(s.db.CreateMessage(internal))
		external := &model.MessageExternal{
			ID:            internal.ID,
			ApplicationID: internal.ApplicationID,
			Title:         internal.Title,
			Message:       internal.Message,
			Priority:      &internal.Priority,
			Date:          internal.Date,
		}
		s.Notify(1, external)                            // client push
		s.manager.NotifyApplicationMessages(1, external) // plugin fan-out
	}

	// All six messages were stored and pushed even though the plugin tripped.
	msgs, err := s.db.GetMessagesByApplicationSince(s.appID, 100, 0)
	s.Require().NoError(err)
	assert.Len(s.T(), msgs, total)
	s.waitFor(func() bool { return len(s.notified) == total }, "all client notifications")
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.State == CircuitOpen
	}, "broken circuit to open")
	s.waitFor(func() bool { return s.goodInst.ReceiveCount() == total }, "healthy plugin to receive every message")
	assert.Equal(s.T(), total, s.goodInst.ReceiveCount(), "healthy plugin still gets every message")
	assert.Equal(s.T(), testFailureThreshold, s.brokenInst.ReceiveCount(), "broken plugin stops being called after tripping")
}

// TestInternalApplicationMessagesAreNotDispatched prevents notification
// loops: messages a plugin itself creates must not be fed back to plugins.
func (s *CircuitBreakerSuite) TestInternalApplicationMessagesAreNotDispatched() {
	internalApp := &model.Application{
		Token:    "Ainternal_circuit",
		Name:     "internal",
		UserID:   1,
		Internal: true,
	}
	s.Require().NoError(s.db.CreateApplication(internalApp))

	prio := 5
	s.manager.NotifyApplicationMessages(1, &model.MessageExternal{
		ApplicationID: internalApp.ID,
		Message:       "from a plugin",
		Priority:      &prio,
		Date:          s.clock.Now(),
	})
	time.Sleep(50 * time.Millisecond)
	assert.Equal(s.T(), 0, s.brokenInst.ReceiveCount())
	assert.Equal(s.T(), 0, s.goodInst.ReceiveCount())
}

// TestRestartDoesNotTreatSuspendedPluginAsHealthy verifies persistence:
// a new manager over the same database restores the open state, so no plugin
// call happens until the cooldown or a manual retry.
func (s *CircuitBreakerSuite) TestRestartDoesNotTreatSuspendedPluginAsHealthy() {
	s.brokenInst.SetReceiveError(errors.New("boom"))
	for i := 0; i < testFailureThreshold; i++ {
		s.dispatch("msg")
	}
	s.waitFor(func() bool {
		st, _ := s.manager.CircuitStatus(s.brokenID)
		return st.State == CircuitOpen
	}, "circuit to open")
	s.waitForPersistedState(s.brokenID, CircuitOpen)
	openerAt := s.breakerOpenedAt()

	// Simulate a server restart: a brand new manager with freshly constructed
	// plugin objects over the same database, mirroring a real process restart.
	newManager, err := NewManager(s.db.GormDatabase, "", gin.New().Group("/plugin/:id/custom/"), s)
	s.Require().NoError(err)
	newClock := newFakeClock()
	newClock.t = openerAt // restart happens right after the trip, inside cooldown
	newManager.setClock(newClock.Now)

	restartedBroken := &mock.Plugin{ModulePathOverride: brokenPluginPath}
	restartedGood := &mock.Plugin{ModulePathOverride: goodPluginPath}
	s.Require().NoError(newManager.LoadPlugin(restartedBroken))
	s.Require().NoError(newManager.LoadPlugin(restartedGood))
	s.Require().NoError(newManager.InitializeForUserID(1))
	restartedBrokenInst := restartedBroken.Instance(0)
	restartedBrokenInst.SetCapability(compat.MessageReceiver, true)
	restartedGood.Instance(0).SetCapability(compat.MessageReceiver, true)

	status, err := newManager.CircuitStatus(s.brokenID)
	s.Require().NoError(err)
	assert.Equal(s.T(), CircuitOpen, status.State, "restored breaker must not start closed")
	assert.Equal(s.T(), testFailureThreshold, status.ConsecutiveFails)
	assert.Contains(s.T(), status.LastError, "boom")

	// A message right after restart is skipped: the freshly loaded plugin is
	// not invoked at all.
	newManager.NotifyApplicationMessages(1, s.externalMessage("after restart"))
	time.Sleep(50 * time.Millisecond)
	assert.Equal(s.T(), 0, restartedBrokenInst.ReceiveCount(), "suspended plugin must not be called right after restart")

	// Manual retry after restart re-enables delivery immediately.
	s.Require().NoError(newManager.ResetCircuit(s.brokenID))
	newManager.NotifyApplicationMessages(1, s.externalMessage("after reset"))
	s.waitFor(func() bool { return restartedBrokenInst.ReceiveCount() == 1 }, "manual retry after restart to deliver")

	// The healthy plugin was never suspended and keeps receiving messages.
	newManager.NotifyApplicationMessages(1, s.externalMessage("to good"))
	s.waitFor(func() bool { return restartedGood.Instance(0).ReceiveCount() == 2 }, "healthy plugin delivery after restart")
}

func (s *CircuitBreakerSuite) breakerOpenedAt() time.Time {
	st, err := s.manager.CircuitStatus(s.brokenID)
	s.Require().NoError(err)
	return st.OpenedAt
}

func (s *CircuitBreakerSuite) breakerStatus() CircuitStatus {
	st, err := s.manager.CircuitStatus(s.brokenID)
	s.Require().NoError(err)
	return st
}
