package database

import (
	"database/sql"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// GetMessageByID returns the messages for the given id or nil.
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

// GetMessageBatch returns the idempotency record for the given application and
// key or nil when no batch was stored with that key.
func (d *GormDatabase) GetMessageBatch(applicationID uint, key string) (*model.MessageBatchRecord, error) {
	record := new(model.MessageBatchRecord)
	err := d.DB.Where("application_id = ? AND idempotency_key = ?", applicationID, key).Find(record).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	if record.ID != 0 {
		return record, err
	}
	return nil, err
}

// CreateMessages stores all messages in a single transaction. The messages keep
// their input order and receive their generated IDs. When record is non-nil it
// is created in the same transaction; buildSnapshot is called after the message
// IDs are assigned and its result is persisted as the replay response. Any error
// rolls back every message and the batch record so no partial batch survives.
func (d *GormDatabase) CreateMessages(messages []*model.Message, record *model.MessageBatchRecord, buildSnapshot func(created []*model.Message) ([]byte, error)) error {
	return d.inTransaction(func(tx *gorm.DB) error {
		if err := tx.Create(messages).Error; err != nil {
			return err
		}
		if record != nil {
			snapshot, err := buildSnapshot(messages)
			if err != nil {
				return err
			}
			record.ResponseSnapshot = snapshot
			if err := tx.Create(record).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// inTransaction runs fn inside a serializable transaction. It is a separate
// method so tests can inject failures into batch operations.
func (d *GormDatabase) inTransaction(fn func(tx *gorm.DB) error) error {
	return d.DB.Transaction(fn, &sql.TxOptions{Isolation: sql.LevelSerializable})
}

// GetMessagesByUser returns all messages from a user.
func (d *GormDatabase) GetMessagesByUser(userID uint) ([]*model.Message, error) {
	var messages []*model.Message
	err := d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
		Where("messages.application_id = applications.id").Order("messages.id desc").Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByUserSince returns limited messages from a user.
// If since is 0 it will be ignored.
func (d *GormDatabase) GetMessagesByUserSince(userID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.DB.Joins("JOIN applications ON applications.user_id = ?", userID).
		Where("messages.application_id = applications.id").Order("messages.id desc").Limit(limit)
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
	err := d.DB.Where("application_id = ?", tokenID).Order("messages.id desc").Find(&messages).Error
	if err == gorm.ErrRecordNotFound {
		err = nil
	}
	return messages, err
}

// GetMessagesByApplicationSince returns limited messages from an application.
// If since is 0 it will be ignored.
func (d *GormDatabase) GetMessagesByApplicationSince(appID uint, limit int, since uint) ([]*model.Message, error) {
	var messages []*model.Message
	db := d.DB.Where("application_id = ?", appID).Order("messages.id desc").Limit(limit)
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
