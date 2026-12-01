package model

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"strings"
	"time"
)

// IdempotencyKeyMaxLength is the maximal allowed length of an idempotency key.
const IdempotencyKeyMaxLength = 255

// ErrIdempotencyKeyConflict is returned when an idempotency key was already used
// for a message with different content.
var ErrIdempotencyKeyConflict = errors.New("idempotency key was already used with different message content")

// ContentHash returns a stable digest of the message content that defines whether
// two creations with the same idempotency key are considered equal. The
// application and idempotency key are not part of it.
func (m *Message) ContentHash() string {
	h := sha256.New()
	writeHashField(h, []byte(m.Message))
	writeHashField(h, []byte(m.Title))
	var priority [8]byte
	binary.BigEndian.PutUint64(priority[:], uint64(m.Priority))
	writeHashField(h, priority[:])
	writeHashField(h, canonicalExtras(m.Extras))
	return hex.EncodeToString(h.Sum(nil))
}

// canonicalExtras treats absent and empty extras identically, so a retry that
// omits the extras field of the first request is not reported as a conflict.
func canonicalExtras(extras []byte) []byte {
	switch strings.TrimSpace(string(extras)) {
	case "", "{}", "null":
		return nil
	}
	return extras
}

func writeHashField(h hash.Hash, field []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(field)))
	_, _ = h.Write(length[:])
	_, _ = h.Write(field)
}

// Message holds information about a message.
type Message struct {
	ID            uint   `gorm:"autoIncrement;primaryKey;index"`
	ApplicationID uint   `gorm:"uniqueIndex:uix_messages_application_idempotency_key,priority:1"`
	Message       string `gorm:"type:text"`
	Title         string `gorm:"type:text"`
	Priority      int
	Extras        []byte
	Date          time.Time
	// IdempotencyKey is the optional key used to deduplicate retried message
	// creations. It is nil for messages that were created without a key.
	IdempotencyKey *string `gorm:"type:varchar(255);uniqueIndex:uix_messages_application_idempotency_key,priority:2"`
	// IdempotencyHash is the digest of the message content at creation time.
	// It is used to reject retries that reuse an idempotency key with different
	// content. It is empty for messages that were created without a key.
	IdempotencyHash string `gorm:"type:varchar(64)"`
}

// MessageExternal Model
//
// The MessageExternal holds information about a message which was sent by an Application.
//
// swagger:model Message
type MessageExternal struct {
	// The message id.
	//
	// read only: true
	// required: true
	// example: 25
	ID uint `json:"id"`
	// The application id that send this message.
	//
	// read only: true
	// required: true
	// example: 5
	ApplicationID uint `form:"appid" query:"appid" json:"appid"`
	// The message. Markdown (excluding html) is allowed.
	//
	// required: true
	// example: **Backup** was successfully finished.
	Message string `form:"message" query:"message" json:"message" binding:"required"`
	// The title of the message.
	//
	// example: Backup
	Title string `form:"title" query:"title" json:"title"`
	// The priority of the message. If unset, then the default priority of the
	// application will be used.
	//
	// example: 2
	Priority *int `form:"priority" query:"priority" json:"priority"`
	// The extra data sent along the message.
	//
	// The extra fields are stored in a key-value scheme. Only accepted in CreateMessage requests with application/json content-type.
	//
	// The keys should be in the following format: &lt;top-namespace&gt;::[&lt;sub-namespace&gt;::]&lt;action&gt;
	//
	// These namespaces are reserved and might be used in the official clients: gotify android ios web server client. Do not use them for other purposes.
	//
	// example: {"home::appliances::thermostat::change_temperature":{"temperature":23},"home::appliances::lighting::on":{"brightness":15}}
	Extras map[string]any `form:"-" query:"-" json:"extras,omitempty"`
	// The date the message was created.
	//
	// read only: true
	// required: true
	// example: 2018-02-27T19:36:10.5045044+01:00
	Date time.Time `json:"date"`
}

// CreateMessage Model
//
// The CreateMessage holds information about a message that will be sent.
//
// swagger:model CreateMessage
type CreateMessage struct {
	// The application id that send this message. Always set when returned via the API.
	//
	// example: 5
	ApplicationID uint `form:"appid" query:"appid" json:"appid"`
	// The message. Markdown (excluding html) is allowed.
	//
	// required: true
	// example: **Backup** was successfully finished.
	Message string `form:"message" query:"message" json:"message" binding:"required"`
	// The title of the message.
	//
	// example: Backup
	Title string `form:"title" query:"title" json:"title"`
	// The priority of the message. If unset, then the default priority of the
	// application will be used.
	//
	// example: 2
	Priority *int `form:"priority" query:"priority" json:"priority"`
	// The extra data sent along the message.
	//
	// The extra fields are stored in a key-value scheme. Only accepted in CreateMessage requests with application/json content-type.
	//
	// The keys should be in the following format: &lt;top-namespace&gt;::[&lt;sub-namespace&gt;::]&lt;action&gt;
	//
	// These namespaces are reserved and might be used in the official clients: gotify android ios web server client. Do not use them for other purposes.
	//
	// example: {"home::appliances::thermostat::change_temperature":{"temperature":23},"home::appliances::lighting::on":{"brightness":15}}
	Extras map[string]any `form:"-" query:"-" json:"extras,omitempty"`
	// The optional idempotency key. Retries that use the same key for the same
	// application and the same content return the initially created message
	// instead of creating a duplicate. Reusing a key with different content is
	// rejected. It can also be supplied via the `Idempotency-Key` header.
	//
	// example: 9a5c3f6e-1d2b-4c7a-8e9f-0a1b2c3d4e5f
	IdempotencyKey string `form:"-" query:"-" json:"idempotency_key,omitempty"`
}
