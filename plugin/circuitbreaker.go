package plugin

import (
	"errors"
	"sync"
	"time"
)

// Circuit states.
const (
	// CircuitClosed lets every request through and counts consecutive failures.
	CircuitClosed CircuitState = "closed"
	// CircuitOpen blocks every request until the cooldown elapsed.
	CircuitOpen CircuitState = "open"
	// CircuitHalfOpen lets exactly one probe request through.
	CircuitHalfOpen CircuitState = "half-open"
)

// CircuitState is the state of a plugin's failure circuit.
type CircuitState string

// ErrCircuitOpen is returned when a plugin call is skipped because its circuit is open.
var ErrCircuitOpen = errors.New("plugin circuit is open: plugin temporarily suspended after repeated failures")

// Default circuit breaker tuning. Timeout and cooldown are intentionally kept
// short enough that a stuck plugin cannot delay message processing for long,
// while still giving a healthy but slow plugin room to answer.
const (
	// DefaultCallTimeout bounds a single plugin invocation.
	DefaultCallTimeout = 5 * time.Second
	// DefaultFailureThreshold opens the circuit after that many consecutive failures.
	DefaultFailureThreshold = 3
	// DefaultCooldown is how long the circuit stays open before a probe is allowed.
	DefaultCooldown = 60 * time.Second
)

// CircuitStatus is the observable snapshot of one plugin's circuit.
type CircuitStatus struct {
	PluginID         uint         `json:"pluginId"`
	State            CircuitState `json:"state"`
	ConsecutiveFails int          `json:"consecutiveFailures"`
	LastError        string       `json:"lastError,omitempty"`
	OpenedAt         time.Time    `json:"openedAt,omitempty"`
	ProbeScheduledAt time.Time    `json:"probeScheduledAt,omitempty"`
	TotalCalls       int64        `json:"totalCalls"`
	TotalFailures    int64        `json:"totalFailures"`
	TotalSkipped     int64        `json:"totalSkipped"`
}

// CircuitBreaker implements bounded failure isolation for a single plugin instance.
//
// State machine:
//
//   - closed:   all calls are executed; DefaultFailureThreshold consecutive
//     failures trip the circuit into open.
//   - open:     all calls are rejected immediately (no plugin invocation);
//     after Cooldown the next call transitions to half-open and is used as a probe.
//   - half-open: exactly one probe call runs; success closes the circuit,
//     any failure re-opens it and restarts the cooldown.
//
// A success in closed state resets the consecutive failure counter, so
// intermittent failures never trip the breaker.
//
// The breaker only governs whether a call is attempted; it never decides
// whether a message is stored or pushed to clients.
type CircuitBreaker struct {
	mu sync.Mutex

	pluginID         uint
	failureThreshold int
	cooldown         time.Duration
	now              func() time.Time

	state            CircuitState
	consecutiveFails int
	lastError        string
	openedAt         time.Time
	probeScheduledAt time.Time
	totalCalls       int64
	totalFailures    int64
	totalSkipped     int64

	// seq increments on every state transition and identifies the newest
	// persistence callback, allowing stale ones to be discarded.
	seq uint64

	// onStateChange is invoked while holding no breaker lock whenever the
	// state transitions (closed<->open, open->half-open). The manager uses it
	// to persist exactly once per transition, avoiding read-modify-write races
	// between concurrent dispatch goroutines. The sequence number lets the
	// manager discard out-of-order callbacks.
	onStateChange func(pluginID uint, seq uint64, status CircuitStatus)
}

// NewCircuitBreaker creates a breaker with the given tuning and clock.
// A nil clock falls back to time.Now so production code does not need to wire one.
func NewCircuitBreaker(pluginID uint, failureThreshold int, cooldown time.Duration, now func() time.Time) *CircuitBreaker {
	if now == nil {
		now = time.Now
	}
	return &CircuitBreaker{
		pluginID:         pluginID,
		failureThreshold: failureThreshold,
		cooldown:         cooldown,
		now:              now,
		state:            CircuitClosed,
	}
}

// SetStateChangeHook registers the transition callback. It must be called
// before the breaker is used, so it does not take the lock.
func (b *CircuitBreaker) SetStateChangeHook(hook func(pluginID uint, seq uint64, status CircuitStatus)) {
	b.onStateChange = hook
}

// allow decides whether a call may proceed, transitioning open -> half-open
// when the cooldown has elapsed. The caller must hold mu.
func (b *CircuitBreaker) allow() bool {
	switch b.state {
	case CircuitClosed:
		return true
	case CircuitHalfOpen:
		// A probe is already in flight.
		return false
	case CircuitOpen:
		if b.now().Sub(b.openedAt) >= b.cooldown {
			b.setStateLocked(CircuitHalfOpen)
			return true
		}
		return false
	default:
		return true
	}
}

// setStateLocked moves the breaker to a new state and fires the transition
// hook asynchronously so the hook (which may touch the database) never runs
// under the breaker lock or serializes message dispatch.
// The caller must hold mu.
func (b *CircuitBreaker) setStateLocked(newState CircuitState) {
	if b.state == newState {
		return
	}
	b.state = newState
	b.seq++
	if b.onStateChange != nil {
		snapshot := b.snapshotLocked()
		seq := b.seq
		hook := b.onStateChange
		go hook(b.pluginID, seq, snapshot)
	}
}

// Do runs fn when the circuit permits the call. In open state the function is
// not invoked at all and ErrCircuitOpen is returned. fn is responsible for
// enforcing its own deadline; callers in the manager wrap plugin invocations
// with a context timeout so a hung plugin counts as one failure instead of
// blocking message processing indefinitely.
func (b *CircuitBreaker) Do(fn func() error) error {
	b.mu.Lock()
	if !b.allow() {
		b.totalSkipped++
		b.mu.Unlock()
		return ErrCircuitOpen
	}
	b.totalCalls++
	b.mu.Unlock()

	err := fn()

	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.recordFailureLocked(err)
	} else {
		b.recordSuccessLocked()
	}
	return err
}

func (b *CircuitBreaker) recordFailureLocked(err error) {
	b.totalFailures++
	b.lastError = err.Error()

	switch b.state {
	case CircuitHalfOpen:
		// The probe failed: re-open and restart the cooldown.
		b.tripLocked()
	case CircuitClosed:
		b.consecutiveFails++
		if b.consecutiveFails >= b.failureThreshold {
			b.tripLocked()
		}
	}
}

func (b *CircuitBreaker) recordSuccessLocked() {
	b.consecutiveFails = 0
	b.lastError = ""
	// Clear the open timestamps before emitting the transition so the closed
	// snapshot persisted by the hook already carries zeroed times.
	b.openedAt = time.Time{}
	b.probeScheduledAt = time.Time{}
	if b.state != CircuitClosed {
		b.setStateLocked(CircuitClosed)
	}
}

func (b *CircuitBreaker) tripLocked() {
	b.openedAt = b.now()
	b.probeScheduledAt = b.openedAt.Add(b.cooldown)
	b.setStateLocked(CircuitOpen)
}

// RestoreAsOpen rehydrates an open circuit from persisted state. Unlike
// tripLocked it does not fire the transition hook: a restart is not a new
// failure, and the database already holds this state, so writing it again
// would only produce noise and needlessly bump the transition sequence.
func (b *CircuitBreaker) RestoreAsOpen(lastError string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = CircuitOpen
	b.consecutiveFails = b.failureThreshold
	b.lastError = lastError
	b.openedAt = b.now()
	b.probeScheduledAt = b.openedAt.Add(b.cooldown)
}

// Reset closes the circuit and clears the consecutive failure counter while
// keeping the cumulative counters. It backs the admin "manual retry" action:
// the next message is delivered to the plugin immediately without waiting
// for the cooldown.
func (b *CircuitBreaker) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.consecutiveFails = 0
	b.lastError = ""
	// Clear timestamps before emitting the closed transition so the
	// persisted snapshot carries zeroed times.
	b.openedAt = time.Time{}
	b.probeScheduledAt = time.Time{}
	b.setStateLocked(CircuitClosed)
}

// Status returns a point-in-time, copied snapshot safe to serialize. It
// reports the breaker's actual internal state; the open -> half-open move
// happens lazily inside the next Do call once the cooldown has elapsed.
func (b *CircuitBreaker) Status() CircuitStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snapshotLocked()
}

// CurrentSeq returns the current transition sequence number.
func (b *CircuitBreaker) CurrentSeq() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

func (b *CircuitBreaker) snapshotLocked() CircuitStatus {
	return CircuitStatus{
		PluginID:         b.pluginID,
		State:            b.state,
		ConsecutiveFails: b.consecutiveFails,
		LastError:        b.lastError,
		OpenedAt:         b.openedAt,
		ProbeScheduledAt: b.probeScheduledAt,
		TotalCalls:       b.totalCalls,
		TotalFailures:    b.totalFailures,
		TotalSkipped:     b.totalSkipped,
	}
}
