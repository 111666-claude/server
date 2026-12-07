package database

import (
	"errors"
	"time"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// ErrScheduledNotPending is returned by the delivery transaction when the
// appointment was already claimed, sent or cancelled by another scheduler
// instance or a concurrent cancellation. Callers treat it as "nothing to do".
var ErrScheduledNotPending = errors.New("scheduled message is not pending")

// CreateScheduledMessage persists a new one-shot appointment.
func (d *GormDatabase) CreateScheduledMessage(scheduled *model.ScheduledMessage) error {
	return d.DB.Create(scheduled).Error
}

// GetScheduledMessageByPublicID returns the appointment with the given revocable
// identity or nil when it does not exist.
func (d *GormDatabase) GetScheduledMessageByPublicID(publicID string) (*model.ScheduledMessage, error) {
	scheduled := new(model.ScheduledMessage)
	err := d.DB.Where("public_id = ?", publicID).Find(scheduled).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if scheduled.PublicID == publicID {
		return scheduled, err
	}
	return nil, err
}

// GetScheduledMessageByID returns the appointment with the given numeric id or
// nil when it does not exist.
func (d *GormDatabase) GetScheduledMessageByID(id uint) (*model.ScheduledMessage, error) {
	scheduled := new(model.ScheduledMessage)
	err := d.DB.Find(scheduled, id).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if scheduled.ID == id {
		return scheduled, err
	}
	return nil, err
}

// GetDueScheduledMessages returns pending appointments whose execution time has
// passed, ordered by execution time so the oldest appointment is delivered
// first. The returned rows are only candidates: DeliverScheduledMessage
// arbitrates concurrent claims atomically.
func (d *GormDatabase) GetDueScheduledMessages(now time.Time, limit int) ([]*model.ScheduledMessage, error) {
	// execute_at is stored in UTC; normalize the boundary so SQLite's text
	// time comparison does not mix timezone offsets.
	now = now.UTC()
	var scheduled []*model.ScheduledMessage
	db := d.DB.Where("status = ? AND execute_at <= ?", model.ScheduledStatusPending, now).
		Order("execute_at ASC, id ASC")
	if limit > 0 {
		db = db.Limit(limit)
	}
	if err := db.Find(&scheduled).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	return scheduled, nil
}

// CancelScheduledMessage atomically revokes a pending appointment identified
// by its public identity. It returns the (possibly already terminal) row. The
// boolean cancelled reports whether this call performed the pending->cancelled
// transition; cancelling an already cancelled appointment is idempotent.
// Cancelling an already sent appointment is rejected with
// model.ErrScheduledAlreadySent.
func (d *GormDatabase) CancelScheduledMessage(publicID, reason string, now time.Time) (*model.ScheduledMessage, bool, error) {
	scheduled, err := d.GetScheduledMessageByPublicID(publicID)
	if err != nil || scheduled == nil {
		return scheduled, false, err
	}
	switch scheduled.Status {
	case model.ScheduledStatusCancelled:
		return scheduled, false, nil
	case model.ScheduledStatusSent:
		return scheduled, false, model.ErrScheduledAlreadySent
	}

	res := d.DB.Model(&model.ScheduledMessage{}).
		Where("public_id = ? AND status = ?", publicID, model.ScheduledStatusPending).
		Updates(map[string]any{
			"status":        model.ScheduledStatusCancelled,
			"cancel_reason": reason,
			"cancelled_at":  now,
			"updated_at":    now,
		})
	if res.Error != nil {
		return nil, false, res.Error
	}
	updated, err := d.GetScheduledMessageByPublicID(publicID)
	if err != nil {
		return nil, false, err
	}
	// RowsAffected == 0 means a concurrent delivery/cancellation won the race;
	// report the current state instead of claiming the cancellation.
	return updated, res.RowsAffected == 1, nil
}

// CancelPendingScheduledMessagesByApplication invalidates every pending
// appointment of an application, e.g. after its token was regenerated. Already
// sent or cancelled rows are untouched. Returns the number of invalidated rows.
func (d *GormDatabase) CancelPendingScheduledMessagesByApplication(applicationID uint, reason string, now time.Time) (int64, error) {
	res := d.DB.Model(&model.ScheduledMessage{}).
		Where("application_id = ? AND status = ?", applicationID, model.ScheduledStatusPending).
		Updates(map[string]any{
			"status":        model.ScheduledStatusCancelled,
			"cancel_reason": reason,
			"cancelled_at":  now,
			"updated_at":    now,
		})
	return res.RowsAffected, res.Error
}

// DeleteScheduledMessagesByApplication removes all appointments of an
// application. It is part of the application deletion cascade so no orphaned
// appointment can fire after the application (and its token) is gone.
func (d *GormDatabase) DeleteScheduledMessagesByApplication(applicationID uint) error {
	return d.DB.Where("application_id = ?", applicationID).Delete(&model.ScheduledMessage{}).Error
}

// RecordScheduledDeliveryError stores the last delivery failure without
// changing the appointment status; the failed delivery transaction rolled the
// claim back, so the row remains pending and is retried by a later pass.
func (d *GormDatabase) RecordScheduledDeliveryError(id uint, cause error, now time.Time) error {
	return d.DB.Model(&model.ScheduledMessage{}).Where("id = ?", id).
		Updates(map[string]any{"last_error": cause.Error(), "updated_at": now}).Error
}

// DeliverScheduledMessage performs the exactly-once delivery of one
// appointment. Inside a single transaction it:
//
//  1. wins the arbitration gate with a conditional pending->sending update
//     (RowsAffected == 1);
//  2. inserts the Message row;
//  3. finalizes the appointment as sent and links the message id.
//
// Because the gate and the message insert share one transaction, a failed
// attempt rolls the claim back to pending (safe retry) and two scheduler
// instances racing for the same row cannot both insert a message: the loser's
// conditional update matches zero rows after the winner commits. When the
// appointment is no longer pending (delivered, cancelled or claimed elsewhere)
// it returns delivered=false with no error and the caller skips the push.
func (d *GormDatabase) DeliverScheduledMessage(scheduled *model.ScheduledMessage, now time.Time) (delivered bool, message *model.Message, err error) {
	msg := &model.Message{
		ApplicationID: scheduled.ApplicationID,
		Message:       scheduled.Message,
		Title:         scheduled.Title,
		Priority:      scheduled.Priority,
		Extras:        scheduled.Extras,
		Date:          now,
	}

	err = d.DB.Transaction(func(tx *gorm.DB) error {
		claim := tx.Model(&model.ScheduledMessage{}).
			Where("id = ? AND status = ?", scheduled.ID, model.ScheduledStatusPending).
			Updates(map[string]any{
				"status":     model.ScheduledStatusSending,
				"claimed_at": now,
				"attempts":   gorm.Expr("attempts + 1"),
				"updated_at": now,
				"last_error": "",
			})
		if claim.Error != nil {
			return claim.Error
		}
		if claim.RowsAffected == 0 {
			return ErrScheduledNotPending
		}

		if err := tx.Create(msg).Error; err != nil {
			return err
		}

		finalize := tx.Model(&model.ScheduledMessage{}).Where("id = ?", scheduled.ID).
			Updates(map[string]any{
				"status":     model.ScheduledStatusSent,
				"message_id": msg.ID,
				"sent_at":    now,
				"updated_at": now,
				"last_error": "",
			})
		if finalize.Error != nil {
			return finalize.Error
		}
		if finalize.RowsAffected == 0 {
			// The row vanished between the claim and the finalize (e.g. an
			// application deletion cascade); roll the whole delivery back.
			return ErrScheduledNotPending
		}

		scheduled.Status = model.ScheduledStatusSent
		scheduled.MessageID = &msg.ID
		scheduled.SentAt = &now
		return nil
	})
	if errors.Is(err, ErrScheduledNotPending) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return true, msg, nil
}
