package model

import "time"

// PluginConf holds information about the plugin.
type PluginConf struct {
	ID            uint `gorm:"primaryKey;autoIncrement"`
	UserID        uint
	ModulePath    string `gorm:"type:text"`
	Token         string `gorm:"type:varchar(180);uniqueIndex:uix_plugin_confs_token"`
	ApplicationID uint
	Enabled       bool
	CreatedAt     time.Time
	Config        []byte
	Storage       []byte

	// Circuit breaker state for inbound message delivery. These fields are
	// only written by the plugin manager. A non-closed state survives a
	// restart: on the next startup the plugin starts suspended instead of
	// being optimistically treated as healthy.
	CircuitState     string `gorm:"not null;default:''"`
	CircuitOpenedAt  time.Time
	CircuitLastError string `gorm:"type:text"`
}

// PluginConfExternal Model
//
// Holds information about a plugin instance for one user.
//
// swagger:model PluginConf
type PluginConfExternal struct {
	// The plugin id.
	//
	// read only: true
	// required: true
	// example: 25
	ID uint `json:"id"`
	// The date the plugin was created.
	//
	// read only: true
	// required: true
	// example: 2019-01-01T00:00:00Z
	CreatedAt time.Time `json:"createdAt"`
	// The plugin name.
	//
	// read only: true
	// required: true
	// example: RSS poller
	Name string `json:"name"`
	// The user name. For login.
	//
	// required: true
	// example: P1234
	Token string `binding:"required" json:"token" query:"token" form:"token"`
	// The module path of the plugin.
	//
	// example: github.com/gotify/server/plugin/example/echo
	// read only: true
	// required: true
	ModulePath string `json:"modulePath" form:"modulePath" query:"modulePath"`
	// The author of the plugin.
	//
	// example: jmattheis
	// read only: true
	Author string `json:"author,omitempty" form:"author" query:"author"`
	// The website of the plugin.
	//
	// example: gotify.net
	// read only: true
	Website string `json:"website,omitempty" form:"website" query:"website"`
	// The license of the plugin.
	//
	// example: MIT
	// read only: true
	License string `json:"license,omitempty" form:"license" query:"license"`
	// Whether the plugin instance is enabled.
	//
	// example: true
	// required: true
	Enabled bool `json:"enabled"`
	// Capabilities the plugin provides
	//
	// example: ["webhook","display"]
	// required: true
	Capabilities []string `json:"capabilities"`
}

// PluginCircuitStatus is the observable failure-isolation state of one plugin.
//
// swagger:model PluginCircuitStatus
type PluginCircuitStatus struct {
	// The plugin id.
	//
	// read only: true
	// required: true
	// example: 25
	PluginID uint `json:"pluginId"`
	// The circuit state: closed (healthy), open (suspended after repeated
	// failures) or half-open (one probe request is being tried).
	//
	// read only: true
	// required: true
	// example: open
	State string `json:"state"`
	// Consecutive failures counted since the last success.
	//
	// read only: true
	// required: true
	// example: 3
	ConsecutiveFailures int `json:"consecutiveFailures"`
	// Error message of the last failed plugin invocation.
	//
	// read only: true
	// example: context deadline exceeded
	LastError string `json:"lastError,omitempty"`
	// When the circuit was opened.
	//
	// read only: true
	OpenedAt time.Time `json:"openedAt,omitempty"`
	// When the next probe request is scheduled.
	//
	// read only: true
	ProbeScheduledAt time.Time `json:"probeScheduledAt,omitempty"`
	// Total invocations attempted since startup.
	//
	// read only: true
	// required: true
	TotalCalls int64 `json:"totalCalls"`
	// Total failed invocations since startup.
	//
	// read only: true
	// required: true
	TotalFailures int64 `json:"totalFailures"`
	// Total invocations skipped while the circuit was open.
	//
	// read only: true
	// required: true
	TotalSkipped int64 `json:"totalSkipped"`
}
