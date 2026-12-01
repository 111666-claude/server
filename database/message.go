package database

import (
	"errors"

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

// CreateMessageIdempotent creates a message, optionally deduplicated by an idempotency key.
//
// If key is empty the message is always created, exactly like CreateMessage.
// Otherwise the key may only be used once per application with identical content:
// repeated calls return the initially created message and created is false, so
// the caller can skip side effects such as push notifications. Reusing a key with
// different content returns model.ErrIdempotencyKeyConflict.
//
// The uniqueness is enforced by the (application_id, idempotency_key) database
// index, so deduplication also holds for concurrent calls and after a restart.
func (d *GormDatabase) CreateMessageIdempotent(message *model.Message, key string) (created bool, result *model.Message, err error) {
	if key == "" {
		return true, message, d.CreateMessage(message)
	}
	message.IdempotencyKey = &key

	if message.IdempotencyHash == "" {
		message.IdempotencyHash = message.ContentHash()
	}

	// Fast path for the common retry: the message already exists.
	if existing, err := d.getMessageByIdempotencyKey(message.ApplicationID, key); err == nil {
		return matchExisting(existing, message)
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil, err
	}

	// Insert. A concurrent request may have stored the message in the meantime;
	// the unique index then rejects this insert instead of duplicating it.
	err = d.DB.Create(message).Error
	if err != nil {
		if !errors.Is(err, gorm.ErrDuplicatedKey) {
			return false, nil, err
		}
		// The concurrent transaction has committed, so the row is now visible.
		existing, lookupErr := d.getMessageByIdempotencyKey(message.ApplicationID, key)
		if lookupErr != nil {
			return false, nil, lookupErr
		}
		return matchExisting(existing, message)
	}
	return true, message, nil
}

// matchExisting decides whether a retry may reuse the stored message or conflicts.
func matchExisting(existing, retry *model.Message) (bool, *model.Message, error) {
	if existing.IdempotencyHash != retry.IdempotencyHash {
		return false, nil, model.ErrIdempotencyKeyConflict
	}
	return false, existing, nil
}

// getMessageByIdempotencyKey returns the message stored for the application and key.
func (d *GormDatabase) getMessageByIdempotencyKey(appID uint, key string) (*model.Message, error) {
	existing := new(model.Message)
	err := d.DB.Where("application_id = ? AND idempotency_key = ?", appID, key).First(existing).Error
	if err != nil {
		return nil, err
	}
	return existing, nil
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
