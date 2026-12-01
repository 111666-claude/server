package cleanup

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeStore is a scripted MessageExpiryStore: the first failTimes calls return
// err, subsequent calls return the configured deleted count. It records the
// times it was asked to clean and the clocks used.
type fakeStore struct {
	calls     int32
	failTimes int32
	err       error
	deleted   int64
	times     []time.Time
}

func (f *fakeStore) CleanupExpiredMessages(now time.Time) (int64, error) {
	call := atomic.AddInt32(&f.calls, 1)
	f.times = append(f.times, now)
	if call <= f.failTimes {
		return 0, f.err
	}
	return f.deleted, nil
}

func newTestCleaner(store MessageExpiryStore) *MessageCleaner {
	return &MessageCleaner{
		Store:      store,
		Now:        func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
		MaxRetries: 3,
		RetryDelay: 0, // keep retry tests deterministic and fast
	}
}

// TestCleanupOnce_RetriesUntilSuccess verifies that a failing cleanup is
// retried with the same safe conditional operation and eventually succeeds;
// the deleted count of the successful attempt is returned.
func TestCleanupOnce_RetriesUntilSuccess(t *testing.T) {
	store := &fakeStore{failTimes: 2, err: errors.New("sqlite: database is locked"), deleted: 7}
	c := newTestCleaner(store)

	deleted, err := c.CleanupOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(7), deleted)
	assert.Equal(t, int32(3), atomic.LoadInt32(&store.calls), "expected initial attempt + 2 retries")
}

// TestCleanupOnce_SucceedsOnFirstAttempt verifies the happy path does not
// retry and reports the deleted rows.
func TestCleanupOnce_SucceedsOnFirstAttempt(t *testing.T) {
	store := &fakeStore{deleted: 3}
	c := newTestCleaner(store)

	deleted, err := c.CleanupOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(3), deleted)
	assert.Equal(t, int32(1), atomic.LoadInt32(&store.calls))
}

// TestCleanupOnce_ExhaustsRetries verifies that persistent failures are
// propagated after MaxRetries+1 attempts (the "cleanup retry" safety net).
func TestCleanupOnce_ExhaustsRetries(t *testing.T) {
	storeErr := errors.New("connection refused")
	store := &fakeStore{failTimes: 100, err: storeErr}
	c := newTestCleaner(store)
	c.MaxRetries = 2 // 3 attempts total

	_, err := c.CleanupOnce(context.Background())
	require.ErrorIs(t, err, storeErr)
	assert.Equal(t, int32(3), atomic.LoadInt32(&store.calls))
}

// TestCleanupOnce_RetryUsesFreshServerTime verifies each retry evaluates the
// expiry boundary against a fresh server-clock reading instead of reusing the
// tick's original instant.
func TestCleanupOnce_RetryUsesFreshServerTime(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var nowCalls int32
	store := &fakeStore{failTimes: 1, err: errors.New("boom"), deleted: 2}
	c := newTestCleaner(store)
	c.Now = func() time.Time {
		n := atomic.AddInt32(&nowCalls, 1)
		return base.Add(time.Duration(n) * time.Second)
	}

	deleted, err := c.CleanupOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(2), deleted)
	require.Len(t, store.times, 2)
	assert.Equal(t, base.Add(time.Second), store.times[0], "first attempt uses the initial server time")
	assert.Equal(t, base.Add(2*time.Second), store.times[1], "retry re-reads the server clock")
}

// TestCleanupOnce_ContextCanceledDuringBackoff verifies a canceled context
// aborts the retry wait instead of sleeping the full backoff.
func TestCleanupOnce_ContextCanceledDuringBackoff(t *testing.T) {
	store := &fakeStore{failTimes: 100, err: errors.New("boom")}
	c := newTestCleaner(store)
	c.RetryDelay = time.Minute

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already canceled before the first attempt is even made

	_, err := c.CleanupOnce(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(0), atomic.LoadInt32(&store.calls), "canceled ctx must prevent any attempt")
}

// TestCleanupOnce_ContextCanceledBetweenAttempts verifies cancellation while
// waiting for the retry delay stops further attempts.
func TestCleanupOnce_ContextCanceledBetweenAttempts(t *testing.T) {
	store := &fakeStore{failTimes: 100, err: errors.New("boom")}
	c := newTestCleaner(store)
	c.RetryDelay = 50 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	_, err := c.CleanupOnce(ctx)
	elapsed := time.Since(start)
	require.ErrorIs(t, err, context.Canceled)
	assert.Less(t, elapsed, 400*time.Millisecond, "retry backoff should be interrupted by cancellation")
}

// TestCleanupOnce_NoStore returns a descriptive error instead of panicking.
func TestCleanupOnce_NoStore(t *testing.T) {
	c := NewMessageCleaner(nil)
	c.RetryDelay = 0
	_, err := c.CleanupOnce(context.Background())
	require.ErrorIs(t, err, ErrNoStore)
}

// TestRun_PeriodicAndStopsOnCancel verifies the background loop performs an
// immediate pass, keeps running across failed passes (retried inside), and
// stops when the context is canceled.
func TestRun_PeriodicAndStopsOnCancel(t *testing.T) {
	store := &fakeStore{failTimes: 0, deleted: 1}
	c := NewMessageCleaner(store)
	c.RetryDelay = 0
	c.Now = time.Now

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx, 20*time.Millisecond)
		close(done)
	}()

	// Wait until the loop has run several ticks (immediate pass + ticks).
	require.Eventually(t, func() bool {
		return atomic.LoadInt32(&store.calls) >= 3
	}, 2*time.Second, 5*time.Millisecond)

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup worker did not stop after context cancellation")
	}
	callsAfterStop := atomic.LoadInt32(&store.calls)
	time.Sleep(60 * time.Millisecond)
	assert.Equal(t, callsAfterStop, atomic.LoadInt32(&store.calls), "worker kept cleaning after cancel")
}

// TestRun_SurvivesPersistentFailures verifies a failing store does not kill
// the loop: the immediate pass exhausts retries, later ticks still attempt
// cleanup.
func TestRun_SurvivesPersistentFailures(t *testing.T) {
	store := &fakeStore{failTimes: 100000, err: errors.New("db down")}
	c := NewMessageCleaner(store)
	c.MaxRetries = 0 // one attempt per tick to keep the test fast
	c.RetryDelay = 0

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx, 15*time.Millisecond)

	require.Eventually(t, func() bool {
		return atomic.LoadInt32(&store.calls) >= 3
	}, 2*time.Second, 5*time.Millisecond, "worker should keep retrying across ticks despite failures")
}
