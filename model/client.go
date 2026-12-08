package model

import "time"

// Client Model
//
// The Client holds information about a device which can receive notifications (and other stuff).
//
// swagger:model Client
type Client struct {
	// The client id.
	//
	// read only: true
	// required: true
	// example: 5
	ID uint `gorm:"primaryKey;autoIncrement" json:"id"`
	// The client token. Can be used as `clientToken`. See Authentication.
	//
	// read only: true
	// example: CWH0wZ5r0Mbac.r
	Token  string `gorm:"type:varchar(180);uniqueIndex:uix_clients_token" json:"token,omitempty"`
	UserID uint   `gorm:"index" json:"-"`
	// The client name. This is how the client should be displayed to the user.
	//
	// required: true
	// example: Android Phone
	Name string `gorm:"type:text" form:"name" query:"name" json:"name" binding:"required"`
	// The date the client was created.
	//
	// read only: true
	// required: true
	// example: 2019-01-01T00:00:00Z
	CreatedAt time.Time `json:"createdAt"`
	// The last time the client token was used.
	//
	// read only: true
	// example: 2019-01-01T00:00:00Z
	LastUsed *time.Time `json:"lastUsed"`
	// The time until which this client's session is elevated.
	//
	// read only: true
	ElevatedUntil *time.Time `json:"elevatedUntil,omitempty"`
	// The number of seconds of inactivity after which the client is removed.
	// 0 means the client never expires.
	//
	// example: 2592000
	ExpiresAfterInactivitySeconds uint `gorm:"default:0;not null" form:"expiresAfterInactivitySeconds" query:"expiresAfterInactivitySeconds" json:"expiresAfterInactivitySeconds"`
	// The time at which this client will expire due to inactivity, or null if it never expires.
	//
	// read only: true
	// example: 2019-01-01T00:00:00Z
	ExpiresAt *time.Time `gorm:"index" json:"expiresAt,omitempty"`
	// The start of the optional daily quiet window as a 24-hour "HH:MM" value,
	// evaluated in QuietTimezone (or the server local timezone when empty).
	// When QuietStart is later than QuietEnd the window crosses midnight.
	// Empty together with QuietEnd disables the quiet window; legacy clients
	// without these fields keep receiving every message immediately.
	//
	// example: 22:00
	QuietStart string `gorm:"type:varchar(5);not null;default:''" form:"quietStart" query:"quietStart" json:"quietStart,omitempty"`
	// The end of the optional daily quiet window as a 24-hour "HH:MM" value.
	// The window is half-open: it is active from QuietStart (inclusive) until
	// QuietEnd (exclusive).
	//
	// example: 08:00
	QuietEnd string `gorm:"type:varchar(5);not null;default:''" form:"quietEnd" query:"quietEnd" json:"quietEnd,omitempty"`
	// The minimum message priority (inclusive) that bypasses the quiet window.
	// While the window is active, messages with a lower priority are still stored
	// but are not pushed in real time to this client; messages with priority
	// greater than or equal to this value (urgent alerts) are pushed as usual.
	//
	// example: 4
	QuietPriority int `gorm:"not null;default:0" form:"quietPriority" query:"quietPriority" json:"quietPriority,omitempty"`
	// The IANA timezone used to evaluate the quiet window (for example
	// "Asia/Shanghai" or "UTC"). Empty means the server's local timezone.
	// The client device timezone is never used; all decisions are made
	// server-side.
	//
	// example: Asia/Shanghai
	QuietTimezone string `gorm:"type:varchar(64);not null;default:''" form:"quietTimezone" query:"quietTimezone" json:"quietTimezone,omitempty"`
}

func (c *Client) PopulateExpiresAt() {
	c.ExpiresAt = c.calculateExpiresAt()
}

func (c *Client) calculateExpiresAt() *time.Time {
	if c.ExpiresAfterInactivitySeconds == 0 {
		return nil
	}
	reference := c.CreatedAt
	if c.LastUsed != nil {
		reference = *c.LastUsed
	}
	expiry := reference.Add(time.Duration(c.ExpiresAfterInactivitySeconds) * time.Second)
	return &expiry
}
