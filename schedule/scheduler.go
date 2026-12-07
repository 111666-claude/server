// Package schedule implements one-shot scheduled message appointments for
// application tokens.
//
// A caller that only holds an application token can create an appointment with
// a server-side execution time and receives an opaque revocable identity. The
// durable appointment row is the only state; the worker scans due rows and
// delivers each one through an atomic claim transaction (see
// database.DeliverScheduledMessage), so retries and multiple scheduler
// instances never produce more than one message.
package schedule

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/rs/zerolog/log"
)

// DefaultPollInterval is how often the worker scans for due appointments.
// Delivery latency is bounded by this interval plus the scan itself.
const DefaultPollInterval = time.Second

// DefaultBatchSize is the maximum number of due appointments claimed per pass.
const DefaultBatchSize = 100

// IdentityLength is the number of random bytes used for a revocation identity.
const IdentityLength = 32

// Sentinel errors mapped to HTTP status codes by the API layer.
var (
	// ErrExecutionTimeInPast indicates the requested execution time is not in
	// the future relative to the server clock.
	ErrExecutionTimeInPast = errors.New("scheduled execution time must be in the future")
	// ErrScheduleNotFound indicates no appointment matches the identity.
	ErrScheduleNotFound = errors.New("scheduled message does not exist")
	// ErrScheduleAlreadySent indicates a sent appointment cannot be cancelled.
	ErrScheduleAlreadySent = errors.New("scheduled message was already delivered")
	// ErrIdentityGeneration indicates the random source failed.
	ErrIdentityGeneration = errors.New("could not generate revocation identity")
)

// Store is the database access required by the appointment service and worker.
// *database.GormDatabase satisfies this interface.
type Store interface {
	CreateScheduledMessage(scheduled *model.ScheduledMessage) error
	GetScheduledMessageByPublicID(publicID string) (*model.ScheduledMessage, error)
	GetScheduledMessageByID(id uint) (*model.ScheduledMessage, error)
	GetDueScheduledMessages(now time.Time, limit int) ([]*model.ScheduledMessage, error)
	CancelScheduledMessage(publicID, reason string, now time.Time) (*model.ScheduledMessage, bool, error)
	CancelPendingScheduledMessagesByApplication(applicationID uint, reason string, now time.Time) (int64, error)
	DeliverScheduledMessage(scheduled *model.ScheduledMessage, now time.Time) (delivered bool, message *model.Message, err error)
	RecordScheduledDeliveryError(id uint, cause error, now time.Time) error
}

// Notifier pushes a delivered message to the user's connected clients.
// *stream.API satisfies this interface.
type Notifier interface {
	Notify(userID uint, message *model.MessageExternal)
}

// Clock returns the current server time. Tests inject a frozen/mutable clock.
type Clock func() time.Time

// Service creates, revokes and dispatches scheduled appointments.
type Service struct {
	Store    Store
	Notifier Notifier
	// Now defaults to time.Now when nil.
	Now Clock
	// BatchSize limits due rows per RunOnce pass; defaults to DefaultBatchSize.
	BatchSize int
	// NewIdentity generates the opaque revocable identity; defaults to a
	// 256-bit random base64url token.
	NewIdentity func() (string, error)
}

// NewService creates a Service with production defaults.
func NewService(store Store, notifier Notifier) *Service {
	return &Service{
		Store:       store,
		Notifier:    notifier,
		Now:         time.Now,
		BatchSize:   DefaultBatchSize,
		NewIdentity: NewRevocationIdentity,
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) batchSize() int {
	if s.BatchSize > 0 {
		return s.BatchSize
	}
	return DefaultBatchSize
}

// CreateInput is the validated payload for a new appointment.
type CreateInput struct {
	// Application is the authenticated application the appointment belongs to.
	Application *model.Application
	// Message carries the message content as submitted; application defaults
	// (title, priority) are resolved here and frozen into the appointment.
	Message *model.CreateMessage
	// ExecuteAt is the server-side execution time requested by the caller.
	ExecuteAt time.Time
}

// Create persists a pending one-shot appointment and returns the stored row
// (including its PublicID as the revocable identity).
func (s *Service) Create(in CreateInput) (*model.ScheduledMessage, error) {
	if s.Store == nil {
		return nil, errors.New("schedule store is not configured")
	}
	now := s.now()
	executeAt := in.ExecuteAt.UTC()
	if !executeAt.After(now.UTC()) {
		return nil, ErrExecutionTimeInPast
	}
	if in.Application == nil {
		return nil, errors.New("application is required")
	}
	if in.Message == nil || strings.TrimSpace(in.Message.Message) == "" {
		return nil, errors.New("message is required")
	}

	title := strings.TrimSpace(in.Message.Title)
	if title == "" {
		title = in.Application.Name
	}
	priority := in.Application.DefaultPriority
	if in.Message.Priority != nil {
		priority = *in.Message.Priority
	}

	var extras []byte
	if in.Message.Extras != nil {
		var err error
		extras, err = json.Marshal(in.Message.Extras)
		if err != nil {
			return nil, err
		}
	}

	identity, err := s.newIdentity()
	if err != nil {
		return nil, ErrIdentityGeneration
	}

	scheduled := &model.ScheduledMessage{
		PublicID:      identity,
		ApplicationID: in.Application.ID,
		UserID:        in.Application.UserID,
		Message:       in.Message.Message,
		Title:         title,
		Priority:      priority,
		Extras:        extras,
		ExecuteAt:     executeAt,
		Status:        model.ScheduledStatusPending,
	}
	if err := s.Store.CreateScheduledMessage(scheduled); err != nil {
		return nil, err
	}
	log.Info().Uint("schedule_id", scheduled.ID).Uint("application_id", scheduled.ApplicationID).
		Time("execute_at", executeAt).Msg("Scheduled message appointment created")
	return scheduled, nil
}

// Cancel revokes an appointment. identity may be the opaque PublicID or the
// numeric appointment id. When app is non-nil (application-token auth) the
// appointment must belong to that application; otherwise userID is the owning
// user (client token or basic auth). Cancelling an already cancelled
// appointment returns its current state without error; cancelling a sent one
// returns ErrScheduleAlreadySent.
func (s *Service) Cancel(identity string, app *model.Application, userID uint) (*model.ScheduledMessage, error) {
	scheduled, err := s.resolve(identity)
	if err != nil {
		return nil, err
	}
	if !s.authorized(scheduled, app, userID) {
		// Do not reveal existence to a caller that does not own the appointment.
		return nil, ErrScheduleNotFound
	}
	if scheduled.Status == model.ScheduledStatusSent {
		return scheduled, ErrScheduleAlreadySent
	}
	if scheduled.Status == model.ScheduledStatusCancelled {
		return scheduled, nil
	}

	updated, cancelled, err := s.Store.CancelScheduledMessage(scheduled.PublicID, model.ScheduledCancelReasonUser, s.now())
	if err != nil {
		if errors.Is(err, model.ErrScheduledAlreadySent) {
			return scheduled, ErrScheduleAlreadySent
		}
		return nil, err
	}
	if updated == nil {
		return nil, ErrScheduleNotFound
	}
	if cancelled {
		log.Info().Uint("schedule_id", updated.ID).Uint("application_id", updated.ApplicationID).
			Msg("Scheduled message appointment cancelled")
	}
	return updated, nil
}

// Get returns an appointment after applying the same ownership rules as Cancel.
func (s *Service) Get(identity string, app *model.Application, userID uint) (*model.ScheduledMessage, error) {
	scheduled, err := s.resolve(identity)
	if err != nil {
		return nil, err
	}
	if !s.authorized(scheduled, app, userID) {
		return nil, ErrScheduleNotFound
	}
	return scheduled, nil
}

// InvalidateApplication cancels every pending appointment of an application
// (used after token regeneration). It is safe to call when the store has no
// matching rows.
func (s *Service) InvalidateApplication(applicationID uint, reason string) (int64, error) {
	return s.Store.CancelPendingScheduledMessagesByApplication(applicationID, reason, s.now())
}

func (s *Service) resolve(identity string) (*model.ScheduledMessage, error) {
	if identity == "" {
		return nil, ErrScheduleNotFound
	}
	// A pure numeric identity addresses the primary key; everything else is
	// treated as the opaque revocable identity.
	if id, err := strconv.ParseUint(identity, 10, 64); err == nil && id > 0 {
		scheduled, err := s.Store.GetScheduledMessageByID(uint(id))
		if err != nil {
			return nil, err
		}
		if scheduled == nil {
			return nil, ErrScheduleNotFound
		}
		return scheduled, nil
	}
	scheduled, err := s.Store.GetScheduledMessageByPublicID(identity)
	if err != nil {
		return nil, err
	}
	if scheduled == nil {
		return nil, ErrScheduleNotFound
	}
	return scheduled, nil
}

func (s *Service) authorized(scheduled *model.ScheduledMessage, app *model.Application, userID uint) bool {
	if app != nil {
		return scheduled.ApplicationID == app.ID
	}
	return scheduled.UserID == userID
}

func (s *Service) newIdentity() (string, error) {
	if s.NewIdentity != nil {
		return s.NewIdentity()
	}
	return NewRevocationIdentity()
}

// Report summarizes one scheduler pass.
type Report struct {
	// Due is the number of pending due rows scanned.
	Due int
	// Delivered is the number of appointments that won the claim and created
	// a message in this pass.
	Delivered int
	// Skipped is the number of candidates lost to a concurrent claim or
	// cancellation (another instance/request handled them first).
	Skipped int
	// Failed is the number of deliveries that errored; those rows remain
	// pending and are retried on a later pass.
	Failed int
}

// RunOnce performs a single dispatch pass with the service clock. It is safe
// to call concurrently from multiple scheduler instances: the database claim
// arbitrates who delivers each row.
//
// All comparison and delivery timestamps are normalized to UTC: the stored
// execute_at is UTC (caller timestamps are normalized at creation), and
// SQLite persists time values as zone-qualified text, so comparing differently
// zoned wall-clock strings would misorder due rows. Real SQL databases have
// native temporal types and are unaffected by the normalization.
func (s *Service) RunOnce(ctx context.Context) (Report, error) {
	report := Report{}
	if s.Store == nil {
		return report, errors.New("schedule store is not configured")
	}
	now := s.now().UTC()
	due, err := s.Store.GetDueScheduledMessages(now, s.batchSize())
	if err != nil {
		return report, err
	}
	report.Due = len(due)

	for _, scheduled := range due {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		// Re-read the clock per row (normalized to UTC) so a long pass
		// timestamps deliveries with the actual delivery instant while the
		// due boundary stays the pass instant.
		delivered, msg, err := s.Store.DeliverScheduledMessage(scheduled, s.now().UTC())
		if err != nil {
			report.Failed++
			log.Error().Err(err).Uint("schedule_id", scheduled.ID).
				Msg("Scheduled message delivery failed; appointment remains pending for retry")
			if recordErr := s.Store.RecordScheduledDeliveryError(scheduled.ID, err, s.now().UTC()); recordErr != nil {
				log.Warn().Err(recordErr).Uint("schedule_id", scheduled.ID).Msg("Could not record scheduled delivery error")
			}
			continue
		}
		if !delivered || msg == nil {
			report.Skipped++
			continue
		}
		report.Delivered++
		if s.Notifier != nil {
			s.Notifier.Notify(scheduled.UserID, model.ToExternalMessage(msg))
		}
		log.Info().Uint("schedule_id", scheduled.ID).Uint("message_id", msg.ID).
			Uint("application_id", scheduled.ApplicationID).Msg("Scheduled message delivered")
	}
	return report, nil
}

// Run runs an immediate pass and then repeats every interval until ctx is
// cancelled. A failing pass is logged and the loop continues with the next
// tick; individual failed deliveries are retried because their claim rolled
// back to pending.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	s.runTick(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("Scheduled message worker stopped")
			return
		case <-ticker.C:
			s.runTick(ctx)
		}
	}
}

func (s *Service) runTick(ctx context.Context) {
	report, err := s.RunOnce(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		log.Error().Err(err).Msg("Scheduled message scan failed")
		return
	}
	if report.Delivered > 0 || report.Failed > 0 {
		log.Info().
			Int("due", report.Due).Int("delivered", report.Delivered).
			Int("skipped", report.Skipped).Int("failed", report.Failed).
			Msg("Scheduled message pass finished")
	}
}

// NewRevocationIdentity returns a fresh unguessable revocable identity:
// 256 random bits encoded as unpadded base64url.
func NewRevocationIdentity() (string, error) {
	b := make([]byte, IdentityLength)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
