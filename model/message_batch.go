package model

// MessageBatchRecord holds the persisted state of an atomic batch creation.
// It is written in the same transaction as the batch messages so that a
// database failure cannot leave messages without their idempotency record.
type MessageBatchRecord struct {
	ID uint `gorm:"autoIncrement;primaryKey"`
	// ApplicationID scopes the idempotency key to a single application.
	ApplicationID uint `gorm:"uniqueIndex:uix_message_batches_application_key,priority:1"`
	// IdempotencyKey is the optional client supplied key. Batches without a
	// key leave it empty and are never looked up.
	IdempotencyKey string `gorm:"type:varchar(180);uniqueIndex:uix_message_batches_application_key,priority:2"`
	// ResponseSnapshot is the JSON encoded MessageBatch returned to the client,
	// allowing identical replays even after messages were deleted meanwhile.
	ResponseSnapshot []byte `gorm:"type:text"`
}
