package plugin

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// fakeClock is a manually controlled clock: Now only changes when Advance is
// called, so cooldown/probe timing can be asserted deterministically without
// real sleeps.
type fakeClock struct {
	t time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time { return c.t }

func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func TestCircuitBreaker_startsClosedAndAllowsCalls(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 3, time.Minute, clock.Now)

	calls := 0
	assert.NoError(t, b.Do(func() error { calls++; return nil }))
	assert.Equal(t, 1, calls)

	status := b.Status()
	assert.Equal(t, CircuitClosed, status.State)
	assert.Equal(t, int64(1), status.TotalCalls)
	assert.Equal(t, int64(0), status.TotalFailures)
	assert.Equal(t, int64(0), status.TotalSkipped)
}

func TestCircuitBreaker_opensAfterConsecutiveFailures(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(7, 3, time.Minute, clock.Now)
	boom := errors.New("boom")

	// Two failures stay closed.
	assert.ErrorIs(t, b.Do(func() error { return boom }), boom)
	assert.ErrorIs(t, b.Do(func() error { return boom }), boom)
	assert.Equal(t, CircuitClosed, b.Status().State)
	assert.Equal(t, 2, b.Status().ConsecutiveFails)

	// Third failure trips the breaker.
	assert.ErrorIs(t, b.Do(func() error { return boom }), boom)
	status := b.Status()
	assert.Equal(t, CircuitOpen, status.State)
	assert.Equal(t, 3, status.ConsecutiveFails)
	assert.Equal(t, "boom", status.LastError)
	assert.Equal(t, clock.Now(), status.OpenedAt)
	assert.Equal(t, clock.Now().Add(time.Minute), status.ProbeScheduledAt)
	assert.Equal(t, int64(3), status.TotalCalls)
	assert.Equal(t, int64(3), status.TotalFailures)
}

func TestCircuitBreaker_openSkipsCallsWithoutInvoking(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 1, time.Minute, clock.Now)
	assert.Error(t, b.Do(func() error { return errors.New("fail") }))
	assert.Equal(t, CircuitOpen, b.Status().State)

	invoked := false
	err := b.Do(func() error { invoked = true; return nil })
	assert.ErrorIs(t, err, ErrCircuitOpen)
	assert.False(t, invoked, "the plugin must not be called while the circuit is open")
	assert.Equal(t, int64(1), b.Status().TotalSkipped)

	// Still inside the cooldown: more calls are skipped too.
	clock.Advance(30 * time.Second)
	err = b.Do(func() error { invoked = true; return nil })
	assert.ErrorIs(t, err, ErrCircuitOpen)
	assert.False(t, invoked)
	assert.Equal(t, int64(2), b.Status().TotalSkipped)
}

func TestCircuitBreaker_cooldownAllowsOneProbeAndSuccessCloses(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 1, time.Minute, clock.Now)
	assert.Error(t, b.Do(func() error { return errors.New("fail") }))
	assert.Equal(t, CircuitOpen, b.Status().State)

	// Cooldown elapses: the breaker still reports open until a call arrives,
	// the transition to half-open happens lazily on the next Do.
	clock.Advance(time.Minute)
	assert.Equal(t, CircuitOpen, b.Status().State)

	probeCalls := 0
	assert.NoError(t, b.Do(func() error { probeCalls++; return nil }))
	assert.Equal(t, 1, probeCalls)

	status := b.Status()
	assert.Equal(t, CircuitClosed, status.State)
	assert.Equal(t, 0, status.ConsecutiveFails)
	assert.Empty(t, status.LastError)
	assert.True(t, status.OpenedAt.IsZero())

	// After recovery, calls flow normally again and counters keep counting.
	assert.NoError(t, b.Do(func() error { return nil }))
	assert.Equal(t, CircuitClosed, b.Status().State)
	assert.Equal(t, int64(3), b.Status().TotalCalls)
}

func TestCircuitBreaker_halfOpenRejectsSecondCallWhileProbeInFlight(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 1, time.Minute, clock.Now)
	assert.Error(t, b.Do(func() error { return errors.New("fail") }))
	clock.Advance(time.Minute)

	// First call after cooldown enters half-open. We simulate a probe that
	// has not returned yet by checking allow() semantics through Do: run the
	// probe in a blocked fashion via the breaker's state directly.
	b.mu.Lock()
	assert.True(t, b.allow())
	assert.Equal(t, CircuitHalfOpen, b.state)
	// Probe in flight: the next allow() must be rejected.
	assert.False(t, b.allow())
	b.mu.Unlock()
}

func TestCircuitBreaker_failedProbeReopensAndRestartsCooldown(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 1, time.Minute, clock.Now)
	assert.Error(t, b.Do(func() error { return errors.New("first") }))
	firstOpenedAt := b.Status().OpenedAt

	clock.Advance(time.Minute)
	assert.Error(t, b.Do(func() error { return errors.New("probe failed") }))

	status := b.Status()
	assert.Equal(t, CircuitOpen, status.State)
	assert.Equal(t, "probe failed", status.LastError)
	assert.True(t, status.OpenedAt.After(firstOpenedAt), "cooldown must restart from the failed probe")
	assert.Equal(t, clock.Now(), status.OpenedAt)

	// The reopened circuit blocks again until the fresh cooldown.
	err := b.Do(func() error { return nil })
	assert.ErrorIs(t, err, ErrCircuitOpen)
}

func TestCircuitBreaker_successResetsConsecutiveFailures(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 3, time.Minute, clock.Now)
	boom := errors.New("boom")

	assert.Error(t, b.Do(func() error { return boom }))
	assert.Error(t, b.Do(func() error { return boom }))
	assert.NoError(t, b.Do(func() error { return nil }))
	assert.Equal(t, 0, b.Status().ConsecutiveFails, "intermittent failures must not accumulate across a success")

	// Two more failures after the reset must not trip (counter restarted).
	assert.Error(t, b.Do(func() error { return boom }))
	assert.Error(t, b.Do(func() error { return boom }))
	assert.Equal(t, CircuitClosed, b.Status().State)
}

func TestCircuitBreaker_manualResetClosesImmediately(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 1, time.Minute, clock.Now)
	assert.Error(t, b.Do(func() error { return errors.New("fail") }))
	assert.Equal(t, CircuitOpen, b.Status().State)

	b.Reset()

	status := b.Status()
	assert.Equal(t, CircuitClosed, status.State)
	assert.Equal(t, 0, status.ConsecutiveFails)
	assert.Empty(t, status.LastError)
	assert.True(t, status.OpenedAt.IsZero())

	// Reset without waiting for the cooldown: the next call goes through.
	called := false
	assert.NoError(t, b.Do(func() error { called = true; return nil }))
	assert.True(t, called)

	// Cumulative counters are retained for observability.
	assert.Equal(t, int64(1), b.Status().TotalFailures)
	assert.Equal(t, int64(2), b.Status().TotalCalls)
}

func TestCircuitBreaker_resetKeepsCumulativeCounters(t *testing.T) {
	clock := newFakeClock()
	b := NewCircuitBreaker(1, 1, time.Minute, clock.Now)
	assert.Error(t, b.Do(func() error { return errors.New("fail") }))
	_ = b.Do(func() error { return nil }) // skipped
	b.Reset()

	status := b.Status()
	assert.Equal(t, int64(1), status.TotalFailures)
	assert.Equal(t, int64(1), status.TotalSkipped)
	assert.Equal(t, int64(1), status.TotalCalls)
}

func TestCircuitBreaker_nilClockFallsBackToTimeNow(t *testing.T) {
	b := NewCircuitBreaker(1, 1, time.Minute, nil)
	assert.NotPanics(t, func() {
		assert.NoError(t, b.Do(func() error { return nil }))
	})
}
