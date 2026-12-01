// Package ratelimit provides a per-key sliding-window rate limiter.
package ratelimit

import (
	"sync"
	"time"
)

// Clock returns the current time. Indirecting time through a function allows
// tests to drive the limiter with a controllable clock.
type Clock func() time.Time

// Limiter limits the number of allowed events per key within a sliding time
// window. All methods are safe for concurrent use.
//
// A limiter with a non-positive limit or window is disabled: Allow always
// permits the event and no background goroutine is started.
type Limiter struct {
	limit  int
	window time.Duration
	now    Clock

	mu      sync.Mutex
	entries map[uint][]time.Time

	stop    chan struct{}
	stopped chan struct{}
}

// New creates a Limiter that allows at most limit events per window for each
// key. The clock drives every time decision; pass time.Now in production and a
// controllable clock in tests. When limit is not positive the returned
// limiter is disabled.
func New(limit int, window time.Duration, clock Clock) *Limiter {
	l := &Limiter{
		limit:  limit,
		window: window,
		now:    clock,
	}
	if !l.Enabled() {
		return l
	}
	if l.now == nil {
		l.now = time.Now
	}
	l.entries = make(map[uint][]time.Time)
	l.stop = make(chan struct{})
	l.stopped = make(chan struct{})
	go l.cleanupLoop()
	return l
}

// Enabled reports whether the limiter rejects events.
func (l *Limiter) Enabled() bool {
	return l != nil && l.limit > 0 && l.window > 0
}

// Allow reports whether an event for the given key is permitted. On success
// the event is counted; on rejection the event is not counted and retryAfter
// is the time until the oldest counted event leaves the window, i.e. the
// earliest point at which a retry can succeed. A disabled limiter always
// allows the event.
func (l *Limiter) Allow(key uint) (allowed bool, retryAfter time.Duration) {
	if !l.Enabled() {
		return true, 0
	}

	now := l.now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	stamps := prune(l.entries[key], cutoff)

	if len(stamps) >= l.limit {
		// stamps[0] is the oldest counted event; a slot frees when it leaves
		// the window. Clamp defensively so a misbehaving clock cannot produce
		// a non-positive retry hint.
		retryAfter = stamps[0].Add(l.window).Sub(now)
		if retryAfter <= 0 {
			retryAfter = time.Second
		}
		return false, retryAfter
	}

	l.entries[key] = append(stamps, now)
	return true, 0
}

// Close stops the background cleanup goroutine. It is a no-op on a disabled
// limiter and must be called at most once.
func (l *Limiter) Close() {
	if !l.Enabled() {
		return
	}
	close(l.stop)
	<-l.stopped
}

// cleanupLoop periodically removes timestamps that have left the window and
// deletes keys without remaining events, so applications that stop sending
// do not retain state forever.
func (l *Limiter) cleanupLoop() {
	interval := l.window
	if interval > time.Minute {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			close(l.stopped)
			return
		case <-ticker.C:
			l.cleanup(l.now())
		}
	}
}

// cleanup drops expired timestamps for every key and removes keys that have no
// remaining events.
func (l *Limiter) cleanup(now time.Time) {
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()

	for key, stamps := range l.entries {
		pruned := prune(stamps, cutoff)
		if len(pruned) == 0 {
			delete(l.entries, key)
		} else if len(pruned) != len(stamps) {
			l.entries[key] = pruned
		}
	}
}

// prune returns stamps without entries that are not newer than cutoff,
// compacting the slice in place. The window is half-open: an event whose
// timestamp equals now-window has aged out.
func prune(stamps []time.Time, cutoff time.Time) []time.Time {
	i := 0
	for i < len(stamps) && !stamps[i].After(cutoff) {
		i++
	}
	return stamps[i:]
}
