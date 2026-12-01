package ratelimit

import (
	"sync"
	"testing"
	"time"

	"github.com/fortytw2/leaktest"
	"github.com/stretchr/testify/assert"
)

// fakeClock is a manually controlled clock for deterministic tests.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

const testWindow = time.Minute

func TestLimiter_DisabledWhenLimitNotPositive(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()

	for _, limit := range []int{0, -1} {
		l := New(limit, testWindow, clock.Now)
		assert.False(t, l.Enabled())

		// Every request is allowed, regardless of how many are made.
		for i := 0; i < 100; i++ {
			allowed, retryAfter := l.Allow(1)
			assert.True(t, allowed)
			assert.Zero(t, retryAfter)
		}
		l.Close()
	}
}

func TestLimiter_DisabledWhenWindowNotPositive(t *testing.T) {
	defer leaktest.Check(t)()
	l := New(10, 0, newFakeClock().Now)
	assert.False(t, l.Enabled())
	allowed, _ := l.Allow(1)
	assert.True(t, allowed)
	l.Close()
}

func TestLimiter_AllowsUpToLimitThenRejects(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()
	l := New(3, testWindow, clock.Now)
	defer l.Close()

	for i := 1; i <= 3; i++ {
		allowed, retryAfter := l.Allow(42)
		assert.True(t, allowed, "request %d should be allowed", i)
		assert.Zero(t, retryAfter)
	}

	allowed, retryAfter := l.Allow(42)
	assert.False(t, allowed)
	assert.Equal(t, testWindow, retryAfter)

	// The rejected request is not counted, so a different key is unaffected.
	allowed, _ = l.Allow(7)
	assert.True(t, allowed)
}

func TestLimiter_WindowsArePerKey(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()
	l := New(2, testWindow, clock.Now)
	defer l.Close()

	// Exhaust the budget of app 1.
	assertAllow(t, l, 1, true)
	assertAllow(t, l, 1, true)
	assertAllow(t, l, 1, false)

	// App 2 has an independent budget.
	assertAllow(t, l, 2, true)
	assertAllow(t, l, 2, true)
	assertAllow(t, l, 2, false)

	// App 1 stays limited even while app 2 is also full.
	assertAllow(t, l, 1, false)
}

func TestLimiter_SlidingWindowBoundary(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()
	l := New(2, testWindow, clock.Now)
	defer l.Close()

	assertAllow(t, l, 1, true) // t=0
	clock.Advance(30 * time.Second)
	assertAllow(t, l, 1, true) // t=30s, full
	assertAllow(t, l, 1, false)

	clock.Advance(30 * time.Second) // t=60s: the t=0 event ages out (half-open window)
	assertAllow(t, l, 1, true)
	assertAllow(t, l, 1, false) // t=30s event still occupies a slot

	clock.Advance(30 * time.Second) // t=90s: the t=30s event ages out
	assertAllow(t, l, 1, true)      // one slot frees, window now holds t=60s and t=90s
	assertAllow(t, l, 1, false)
}

func TestLimiter_RetryAfterPointsAtOldestEventExpiry(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()
	l := New(2, testWindow, clock.Now)
	defer l.Close()

	l.Allow(1) // oldest event at t=0
	clock.Advance(20 * time.Second)
	l.Allow(1)                      // newest event at t=20s
	clock.Advance(15 * time.Second) // now t=35s

	allowed, retryAfter := l.Allow(1)
	assert.False(t, allowed)
	// The slot of the t=0 event frees at t=60s, i.e. in 25s.
	assert.Equal(t, 25*time.Second, retryAfter)

	clock.Advance(25 * time.Second)
	allowed, _ = l.Allow(1)
	assert.True(t, allowed)
}

func TestLimiter_RejectedRequestsAreNotCounted(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()
	l := New(1, testWindow, clock.Now)
	defer l.Close()

	assertAllow(t, l, 1, true)

	// A burst of rejections must not push the expiry further into the future.
	clock.Advance(10 * time.Second)
	for i := 0; i < 5; i++ {
		allowed, retryAfter := l.Allow(1)
		assert.False(t, allowed)
		assert.Equal(t, 50*time.Second, retryAfter)
	}

	clock.Advance(50 * time.Second) // the single counted event ages out
	assertAllow(t, l, 1, true)
}

func TestLimiter_ConcurrentRequestsDoNotExceedLimit(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()
	const limit = 50
	l := New(limit, testWindow, clock.Now)
	defer l.Close()

	const goroutines = 20
	const perGoroutine = 10

	var wg sync.WaitGroup
	var successes, rejections int64
	var mu sync.Mutex

	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perGoroutine; j++ {
				allowed, _ := l.Allow(1)
				mu.Lock()
				if allowed {
					successes++
				} else {
					rejections++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, int64(limit), successes)
	assert.Equal(t, int64(goroutines*perGoroutine-limit), rejections)
}

func TestLimiter_ConcurrentRequestsAcrossKeysAreIndependent(t *testing.T) {
	defer leaktest.Check(t)()
	clock := newFakeClock()
	const limit = 10
	l := New(limit, testWindow, clock.Now)
	defer l.Close()

	const keys = 5
	var wg sync.WaitGroup
	counts := make([]int64, keys)
	var mu sync.Mutex

	wg.Add(keys)
	for k := 0; k < keys; k++ {
		go func(key uint) {
			defer wg.Done()
			for i := 0; i < limit*2; i++ {
				if allowed, _ := l.Allow(key); allowed {
					mu.Lock()
					counts[key-1]++
					mu.Unlock()
				}
			}
		}(uint(k + 1))
	}
	wg.Wait()

	for key, count := range counts {
		assert.Equal(t, int64(limit), count, "key %d should admit exactly the limit", key+1)
	}
}

func TestLimiter_CleanupRemovesExpiredState(t *testing.T) {
	defer leaktest.Check(t)()
	// The janitor ticks on wall-clock time, so this test uses a short real
	// window instead of the manually advanced fake clock.
	window := 10 * time.Millisecond
	l := New(1, window, time.Now)
	defer l.Close()

	assertAllow(t, l, 1, true)
	assert.Contains(t, l.entries, uint(1))

	// Wait for a janitor tick after the sole event has aged out.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		_, present := l.entries[uint(1)]
		l.mu.Unlock()
		if !present {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("janitor did not remove the expired key")
}

func TestLimiter_CloseStopsGoroutine(t *testing.T) {
	defer leaktest.CheckTimeout(t, 5*time.Second)()
	l := New(5, 10*time.Second, newFakeClock().Now)
	assert.True(t, l.Enabled())
	l.Close() // must not block and leaktest verifies the goroutine exits
}

func assertAllow(t *testing.T, l *Limiter, key uint, wantAllowed bool) {
	t.Helper()
	allowed, retryAfter := l.Allow(key)
	assert.Equal(t, wantAllowed, allowed)
	if !wantAllowed {
		assert.Positive(t, retryAfter)
	}
}
