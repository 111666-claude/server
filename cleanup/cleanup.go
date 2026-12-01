// Package cleanup contains the background maintenance jobs for expiring
// messages.
package cleanup

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
)

// ErrNoStore is returned when a MessageCleaner is configured without a store.
var ErrNoStore = errors.New("message cleanup store is not configured")

// MessageExpiryStore is the database access required by the message cleanup.
// *database.GormDatabase satisfies this interface.
type MessageExpiryStore interface {
	// CleanupExpiredMessages deletes messages with expires_at <= now and
	// returns the number of deleted rows. The operation must be safe to
	// retry because its predicate only matches currently expired rows.
	CleanupExpiredMessages(now time.Time) (int64, error)
}

// DefaultMessageCleanupInterval is how often expired messages are removed
// from the database. The first run happens immediately when the worker starts
// so messages that expired while the server was down are cleaned up promptly.
const DefaultMessageCleanupInterval = 5 * time.Minute

// DefaultMaxCleanupRetries is the number of additional attempts performed
// within a single cleanup tick after the first attempt fails.
const DefaultMaxCleanupRetries = 3

// DefaultRetryDelay is the backoff between retry attempts of one tick.
const DefaultRetryDelay = time.Second

// MessageCleaner periodically removes expired messages with retries.
type MessageCleaner struct {
	Store      MessageExpiryStore
	Now        func() time.Time
	MaxRetries int
	RetryDelay time.Duration
}

// NewMessageCleaner creates a MessageCleaner with production defaults.
func NewMessageCleaner(store MessageExpiryStore) *MessageCleaner {
	return &MessageCleaner{
		Store:      store,
		Now:        time.Now,
		MaxRetries: DefaultMaxCleanupRetries,
		RetryDelay: DefaultRetryDelay,
	}
}

// CleanupOnce runs one cleanup pass, retrying failed database operations.
//
// Retrying is safe: CleanupExpiredMessages issues a single conditional DELETE
// restricted to rows whose expiry boundary has passed, so a retry never removes
// non-expired or already-deleted rows. It returns the number of rows deleted
// by the successful attempt and the last error if every attempt failed.
func (c *MessageCleaner) CleanupOnce(ctx context.Context) (int64, error) {
	if c.Store == nil {
		return 0, ErrNoStore
	}
	now := c.now()
	maxAttempts := c.MaxRetries + 1
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		deleted, err := c.Store.CleanupExpiredMessages(now)
		if err == nil {
			if attempt > 1 {
				log.Info().Int("attempt", attempt).Int64("deleted", deleted).Msg("Expired message cleanup succeeded after retry")
			}
			return deleted, nil
		}
		lastErr = err
		log.Error().Err(err).Int("attempt", attempt).Int("max_attempts", maxAttempts).Msg("Expired message cleanup attempt failed")

		if attempt == maxAttempts {
			break
		}
		if !c.waitForRetry(ctx) {
			return 0, ctx.Err()
		}
		// Re-evaluate the boundary on the next attempt so the retry uses the
		// current server time instead of the original tick instant.
		now = c.now()
	}
	return 0, lastErr
}

// Run executes a cleanup pass immediately and then on every tick of the
// given interval until ctx is canceled. A failing pass is logged and the
// loop continues with the next tick; individual passes already retry.
func (c *MessageCleaner) Run(ctx context.Context, interval time.Duration) {
	c.runTick(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("Expired message cleanup worker stopped")
			return
		case <-ticker.C:
			c.runTick(ctx)
		}
	}
}

func (c *MessageCleaner) runTick(ctx context.Context) {
	deleted, err := c.CleanupOnce(ctx)
	if err != nil {
		log.Error().Err(err).Msg("Expired message cleanup did not complete; will retry on the next interval")
		return
	}
	if deleted > 0 {
		log.Info().Int64("deleted", deleted).Msg("Cleaned up expired messages")
	}
}

func (c *MessageCleaner) waitForRetry(ctx context.Context) bool {
	if c.RetryDelay <= 0 {
		return true
	}
	timer := time.NewTimer(c.RetryDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *MessageCleaner) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
