package model

import (
	"encoding/json"
	"errors"
	"time"
)

// ErrScheduledAlreadySent is returned when an appointment can no longer be
// cancelled because its message has already been created.
var ErrScheduledAlreadySent = errors.New("scheduled message was already delivered")

// One-shot scheduled message statuses.
const (
	// ScheduledStatusPending is stored for an appointment that has not been
	// delivered yet and whose execution time may still be in the future.
	ScheduledStatusPending = "pending"
	// ScheduledStatusSending is the transient claim state used inside the
	// delivery transaction. It is never committed for long: the same
	// transaction either finalizes the appointment as sent or rolls the claim
	// back to pending.
	ScheduledStatusSending = "sending"
	// ScheduledStatusSent means the message row was created and the real-time
	// push was (or is about to be) dispatched.
	ScheduledStatusSent = "sent"
	// ScheduledStatusCancelled means the appointment was revoked before its
	// execution time and must never produce a message.
	ScheduledStatusCancelled = "cancelled"
)

// Reasons why a scheduled appointment was invalidated.
const (
	// ScheduledCancelReasonUser is an explicit cancellation via the API.
	ScheduledCancelReasonUser = "user"
	// ScheduledCancelReasonAppDeleted is used when the owning application is
	// deleted; the appointment rows are removed together with the application.
	ScheduledCancelReasonAppDeleted = "app_deleted"
	// ScheduledCancelReasonTokenRevoked is used when the application token is
	// regenerated, i.e. the old credential is revoked.
	ScheduledCancelReasonTokenRevoked = "token_revoked"
)

// ScheduledMessage holds a single one-shot message appointment.
//
// The appointment is accepted immediately (the caller only has the application
// token now) but the actual Message row is written and pushed by the scheduler
// at ExecuteAt. PublicID is the unguessable, revocable identity returned to the
// caller: presenting it cancels the appointment. The (status, execute_at)
// index supports the due-row scan; the atomic pending->sending claim in the
// delivery transaction guarantees that retries and concurrent scheduler
// instances produce at most one message.
type ScheduledMessage struct {
	ID uint `gorm:"primaryKey;autoIncrement"`
	// PublicID is the opaque revocable identity (capability) of the appointment.
	// It is a 256-bit random token encoded as base64url.
	PublicID string `gorm:"type:varchar(64);uniqueIndex:uix_scheduled_messages_public_id"`
	// ApplicationID is the application the message belongs to.
	ApplicationID uint `gorm:"index:idx_scheduled_due,priority:1"`
	// UserID is the owning user, denormalized so the real-time push can target
	// the user's websocket clients without joining the applications table.
	UserID uint `gorm:"index:idx_scheduled_user"`
	// The stored message payload, resolved with the application defaults at
	// creation time so later application edits do not change the appointment.
	Message  string `gorm:"type:text"`
	Title    string `gorm:"type:text"`
	Priority int
	Extras   []byte `gorm:"type:text"`
	// ExecuteAt is the server-controlled execution time (UTC). The scheduler
	// delivers rows with ExecuteAt <= now.
	ExecuteAt time.Time `gorm:"index:idx_scheduled_due,priority:2"`
	// Status is one of the ScheduledStatus* constants.
	Status string `gorm:"type:varchar(16);index:idx_scheduled_status"`
	// CancelReason records why a cancelled appointment was invalidated.
	CancelReason string `gorm:"type:varchar(64)"`
	// Attempts counts delivery claims (incremented inside the delivery tx).
	Attempts int `gorm:"default:0"`
	// MessageID links to the created Message once the appointment is sent.
	MessageID   *uint
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ClaimedAt   *time.Time
	SentAt      *time.Time
	CancelledAt *time.Time `gorm:"index:idx_scheduled_cancelled_at"`
	// LastError holds the last failed delivery attempt for diagnostics; a
	// failed delivery transaction rolls back the claim, so the row stays
	// pending and is retried on the next scheduler pass.
	LastError string `gorm:"type:text"`
}

// ScheduledMessageExternal Model
//
// The ScheduledMessageExternal holds information about a message appointment
// that was accepted but not yet delivered.
//
// swagger:model ScheduledMessage
type ScheduledMessageExternal struct {
	// The appointment id.
	//
	// read only: true
	// required: true
	// example: 12
	ID uint `json:"id"`
	// The opaque revocable identity. Use it as the cancel token when revoking
	// the appointment. It is only meaningful together with the application
	// token that created the appointment.
	//
	// read only: true
	// required: true
	// example: 9a5c3f6e1d2b4c7a8e9f0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f
	CancelToken string `json:"cancelToken"`
	// The application id that owns the appointment.
	//
	// read only: true
	// required: true
	// example: 5
	ApplicationID uint `json:"appid"`
	// The message that will be sent at the scheduled time. Markdown is allowed.
	//
	// required: true
	// example: **Backup** was successfully finished.
	Message string `json:"message"`
	// The title of the scheduled message.
	//
	// example: Backup
	Title string `json:"title"`
	// The priority of the scheduled message.
	//
	// example: 2
	Priority *int `json:"priority,omitempty"`
	// The extra data that will be sent along with the message.
	//
	// example: {"home::appliances::thermostat::change_temperature":{"temperature":23}}
	Extras map[string]any `json:"extras,omitempty"`
	// The server-side execution time at which the message will be written and
	// pushed. This is the authoritative time; clients should not schedule
	// around their own clock.
	//
	// read only: true
	// required: true
	// example: 2026-12-14T09:00:00Z
	ScheduledAt time.Time `json:"scheduledAt"`
	// The current appointment status: pending, sent or cancelled.
	//
	// read only: true
	// required: true
	// example: pending
	Status string `json:"status"`
	// The time the appointment was created.
	//
	// read only: true
	// required: true
	// example: 2026-12-08T08:00:00Z
	CreatedAt time.Time `json:"createdAt"`
	// The time the message was actually delivered (present once sent).
	//
	// read only: true
	// example: 2026-12-14T09:00:01Z
	SentAt *time.Time `json:"sentAt,omitempty"`
	// The time the appointment was cancelled (present once cancelled).
	//
	// read only: true
	// example: 2026-12-09T10:00:00Z
	CancelledAt *time.Time `json:"cancelledAt,omitempty"`
	// The id of the created message (present once sent).
	//
	// read only: true
	// example: 42
	MessageID *uint `json:"messageId,omitempty"`
}

// ToExternalMessage converts the persisted internal Message to its API
// representation, decoding the stored extras JSON blob.
func ToExternalMessage(msg *Message) *MessageExternal {
	res := &MessageExternal{
		ID:            msg.ID,
		ApplicationID: msg.ApplicationID,
		Message:       msg.Message,
		Title:         msg.Title,
		Priority:      &msg.Priority,
		Date:          msg.Date,
	}
	if len(msg.Extras) != 0 {
		res.Extras = make(map[string]any)
		_ = json.Unmarshal(msg.Extras, &res.Extras)
	}
	return res
}
