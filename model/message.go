package model

import (
	"time"
)

// Message holds information about a message.
type Message struct {
	ID            uint `gorm:"autoIncrement;primaryKey;index"`
	ApplicationID uint
	Message       string `gorm:"type:text"`
	Title         string `gorm:"type:text"`
	Priority      int
	Extras        []byte
	Date          time.Time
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

// CreateMessagesBatch Model
//
// The CreateMessagesBatch holds a capped list of messages which are created
// atomically for a single application.
//
// swagger:model CreateMessagesBatch
type CreateMessagesBatch struct {
	// An optional idempotency key. When a batch with the same key is sent again
	// for the same application, the original result is returned without creating
	// duplicate messages or stream notifications.
	//
	// example: alert-run-42
	Key string `form:"key" query:"key" json:"key,omitempty" binding:"max=180"`
	// The messages to create. They are stored in one transaction and pushed to
	// the stream in the given order. At least 1 and at most 100 messages are
	// allowed.
	//
	// required: true
	// minItems: 1
	// maxItems: 100
	Messages []CreateMessage `form:"messages" query:"messages" json:"messages" binding:"required,min=1,max=100,dive"`
}

// MessageBatch Model
//
// The MessageBatch is the result of an atomic batch message creation.
//
// swagger:model MessageBatch
type MessageBatch struct {
	// The idempotency key of the batch. Empty when no key was provided.
	//
	// read only: true
	// example: alert-run-42
	Key string `json:"key,omitempty"`
	// Whether the result was replayed from an earlier request with the same
	// idempotency key.
	//
	// read only: true
	// required: true
	// example: false
	Replayed bool `json:"replayed"`
	// The created messages, in the order of the request.
	//
	// read only: true
	// required: true
	Messages []*MessageExternal `json:"messages"`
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
}
