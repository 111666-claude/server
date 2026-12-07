package database

import (
	"errors"
	"fmt"
	"sync"

	"github.com/gotify/server/v3/model"
	"gorm.io/gorm"
)

// retentionOrder is the stable oldest-first ordering used by retention cleanup:
// messages with an earlier creation date are removed first, and for equal dates
// the smaller id (the earlier inserted row) wins. The id tiebreak keeps the
// result deterministic when several messages share a timestamp (for example the
// fixed clock used by tests) and when dates are not populated.
const retentionOrder = "date ASC, id ASC"

// appRetentionLock returns the mutex that serializes retention-sensitive
// operations (message insertion with cleanup, policy updates with cleanup) for
// the given application within this database instance.
func (d *GormDatabase) appRetentionLock(appID uint) *sync.Mutex {
	d.retentionLockMu.Lock()
	defer d.retentionLockMu.Unlock()
	if d.retentionLocks == nil {
		d.retentionLocks = make(map[uint]*sync.Mutex)
	}
	mu, ok := d.retentionLocks[appID]
	if !ok {
		mu = &sync.Mutex{}
		d.retentionLocks[appID] = mu
	}
	return mu
}

// RetentionLimits validates a retention policy before it is persisted. A nil
// limit means the corresponding dimension is unlimited.
func RetentionLimitsValid(maxCount *int, maxBytes *int64) error {
	if maxCount != nil && *maxCount <= 0 {
		return errors.New("retention count limit must be a positive integer")
	}
	if maxBytes != nil && *maxBytes <= 0 {
		return errors.New("retention byte limit must be a positive integer")
	}
	return nil
}

// messageRetentionBytes is the byte count charged against the total-byte limit
// for one message: the UTF-8 encoded message body. Titles and extras are not
// part of the quota; the body is the fixed-length content the policy is
// configured against.
func messageRetentionBytes(msg *model.Message) int64 {
	return int64(len(msg.Message))
}

// enforceApplicationRetention loads the application's current policy and
// removes the oldest messages until every configured limit is satisfied. It is
// intended to run inside the same transaction as the write that triggered it
// (message creation or application update); the caller additionally holds the
// per-application retention lock.
func (d *GormDatabase) enforceApplicationRetention(tx *gorm.DB, appID uint) (uint, error) {
	app := new(model.Application)
	if err := tx.Where("id = ?", appID).Find(app).Error; err != nil {
		return 0, err
	}
	if app.ID != appID {
		// The application no longer exists (its messages are deleted with it).
		return 0, nil
	}
	return PruneMessages(tx, appID, app.RetentionCount, app.RetentionMaxBytes)
}

// PruneMessages deletes the oldest messages of one application so that the
// remaining set satisfies both optional limits. It returns the number of
// deleted messages.
//
// The deletion set is always a prefix of the stable oldest-first ordering
// (date ASC, id ASC): the count rule drops the excess oldest rows, and the byte
// rule drops the smallest prefix whose removal leaves a total body size within
// the byte limit. Taking the larger prefix satisfies both rules with one
// deterministic cleanup pass.
func PruneMessages(tx *gorm.DB, appID uint, maxCount *int, maxBytes *int64) (uint, error) {
	if err := RetentionLimitsValid(maxCount, maxBytes); err != nil {
		return 0, err
	}
	if maxCount == nil && maxBytes == nil {
		return 0, nil
	}

	var messages []*model.Message
	if err := tx.Where("application_id = ?", appID).
		Order(retentionOrder).
		Find(&messages).Error; err != nil {
		return 0, fmt.Errorf("load messages for retention cleanup of app %d: %w", appID, err)
	}

	deletePrefix := 0

	if maxCount != nil && len(messages) > *maxCount {
		deletePrefix = len(messages) - *maxCount
	}

	if maxBytes != nil {
		// Find the earliest index k such that the suffix messages[k:] fits the
		// byte budget. Walking from the newest message backwards accumulates the
		// maximal fitting suffix; k is the number of oldest messages that must
		// be removed for the byte rule.
		keptBytes := int64(0)
		byteDeletePrefix := len(messages)
		for i := len(messages) - 1; i >= 0; i-- {
			size := messageRetentionBytes(messages[i])
			if keptBytes+size > *maxBytes {
				break
			}
			keptBytes += size
			byteDeletePrefix = i
		}
		if byteDeletePrefix > deletePrefix {
			deletePrefix = byteDeletePrefix
		}
	}

	if deletePrefix == 0 {
		return 0, nil
	}

	ids := make([]uint, deletePrefix)
	for i := 0; i < deletePrefix; i++ {
		ids[i] = messages[i].ID
	}
	if err := tx.Where("id IN ?", ids).Delete(&model.Message{}).Error; err != nil {
		return 0, fmt.Errorf("delete %d expired messages of app %d: %w", deletePrefix, appID, err)
	}
	return uint(deletePrefix), nil
}
