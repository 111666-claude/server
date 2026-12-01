package database

import (
	"time"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetMessageByID returns the messages for the given id or nil.
//
// Unlike the list queries this lookup is not expiry filtered, so callers such
// as the delete handler can still resolve and authorize a message that has
// reached its expiry boundary but has not yet been removed by the cleanup.
func (d *GormDatabase) GetMessageByID(id uint) (*model.Message, error) {
	msg := new(model.Message)
	err := d.DB.Find(msg, id).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if msg.ID == id {
		return msg, err
	}
	return nil, err
}

// CreateMessage creates a message.
func (d *GormDatabase) CreateMessage(message *model.Message) error {
	return d.DB.Create(message).Error
}

// visibleMessages filters out messages whose expiry boundary has passed
// according to the server clock. A message is considered expired when its
// ExpiresAt is not null and is not after now (i.e. ExpiresAt <= now), so the
// exact boundary instant is already hidden. Permanent messages
// (ExpiresAt IS NULL) and messages with a future ExpiresAt are kept.
func (d *GormDatabase) visibleMessages(tx *gorm.DB) *gorm.DB {
	return tx.Where("expires_at IS NULL OR expires_at > ?", d.DB.NowFunc())
}

// GetMessagesByUser returns all messages from a user.
func (d *GormDatabase) GetMessagesByUser(userID uint) ([]*model.Message, error) {
	var messages []*model.Message
	err := d.visibleMessages(d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
		Where("messages.application_id = applications.id").Order("messages.id desc")).Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByUserSince returns limited messages from a user.
// If since is 0 it will be ignored. Expired messages are excluded in the SQL
// predicate before pagination, so page cursors only walk visible messages.
func (d *GormDatabase) GetMessagesByUserSince(userID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.visibleMessages(d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
		Where("messages.application_id = applications.id").Order("messages.id desc").Limit(limit))
	if since != 0 {
		db = db.Where("messages.id < ?", since)
	}
	err := db.Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByApplication returns all messages from an application.
func (d *GormDatabase) GetMessagesByApplication(tokenID uint) ([]*model.Message, error) {
	var messages []*model.Message
	err := d.visibleMessages(d.DB.Where("application_id = ?", tokenID).Order("messages.id desc")).Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByApplicationSince returns limited messages from an application.
// If since is 0 it will be ignored. Expired messages are excluded in the SQL
// predicate before pagination, so page cursors only walk visible messages.
func (d *GormDatabase) GetMessagesByApplicationSince(appID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.visibleMessages(d.DB.Where("application_id = ?", appID).Order("messages.id desc").Limit(limit))
	if since != 0 {
		db = db.Where("messages.id < ?", since)
	}
	err := db.Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// DeleteMessageByID deletes a message by its id.
func (d *GormDatabase) DeleteMessageByID(id uint) error {
	return d.DB.Where("id = ?", id).Delete(&model.Message{}).Error
}

// DeleteMessagesByApplication deletes all messages from an application.
func (d *GormDatabase) DeleteMessagesByApplication(applicationID uint) error {
	return d.DB.Where("application_id = ?", applicationID).Delete(&model.Message{}).Error
}

// DeleteMessagesByUser deletes all messages from a user.
func (d *GormDatabase) DeleteMessagesByUser(userID uint) error {
	app, _ := d.GetApplicationsByUser(userID)
	for _, app := range app {
		d.DeleteMessagesByApplication(app.ID)
	}
	return nil
}

// CleanupExpiredMessages permanently deletes messages whose expiry boundary
// has been reached (expires_at IS NOT NULL AND expires_at <= now).
//
// The predicate is scoped to the messages table and the expiry column only:
// permanent messages, messages with a future expiry and all rows of other
// applications/users are never matched. The statement is idempotent, so a
// failed or interrupted run can safely be retried: rows already deleted are
// simply not matched again. It returns the number of deleted rows.
func (d *GormDatabase) CleanupExpiredMessages(now time.Time) (int64, error) {
	result := d.DB.Where("expires_at IS NOT NULL AND expires_at <= ?", now).Delete(&model.Message{})
	if result.Error != nil {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}
