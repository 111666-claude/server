package model

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // embed the IANA database so QuietTimezone works on minimal images
)

// quietClockLayout is the 24-hour layout accepted for quiet window boundaries.
const quietClockLayout = "15:04"

// QuietWindow is the evaluated daily silence window of a single client token.
//
// All decisions are made on the server: the window boundaries are clock times
// in Location (the configured IANA timezone or the server local timezone), and
// the current time is supplied by the server. A window whose Start is later
// than its End crosses midnight.
type QuietWindow struct {
	// Start is the window start in minutes after midnight [0, 1439].
	Start int
	// End is the window end in minutes after midnight [0, 1439].
	End int
	// Priority is the inclusive minimum priority that breaks through the window.
	Priority int
	// Location is the timezone used to interpret the clock times; nil means time.Local.
	Location *time.Location
	// Configured reports whether a quiet window is actually configured.
	Configured bool
}

// ParseQuietClockTime parses a 24-hour "HH:MM" value into minutes since midnight.
func ParseQuietClockTime(value string) (int, error) {
	value = strings.TrimSpace(value)
	clock, err := time.Parse(quietClockLayout, value)
	if err != nil {
		return 0, fmt.Errorf("invalid quiet time %q: expected a 24-hour HH:MM value", value)
	}
	return clock.Hour()*60 + clock.Minute(), nil
}

// QuietWindow builds and validates the quiet window configuration stored on the
// client. A client without quiet start/end is considered unconfigured, so legacy
// tokens keep the default immediate-push behavior.
func (c *Client) QuietWindow() (QuietWindow, error) {
	window := QuietWindow{Priority: c.QuietPriority}

	startValue := strings.TrimSpace(c.QuietStart)
	endValue := strings.TrimSpace(c.QuietEnd)
	if startValue == "" && endValue == "" {
		return window, nil
	}
	if startValue == "" || endValue == "" {
		return window, fmt.Errorf("quietStart and quietEnd must both be provided to configure a quiet window")
	}

	start, err := ParseQuietClockTime(startValue)
	if err != nil {
		return window, err
	}
	end, err := ParseQuietClockTime(endValue)
	if err != nil {
		return window, err
	}

	window.Start = start
	window.End = end
	window.Configured = true

	if timezone := strings.TrimSpace(c.QuietTimezone); timezone != "" {
		location, err := time.LoadLocation(timezone)
		if err != nil {
			return window, fmt.Errorf("invalid quietTimezone %q: %w", timezone, err)
		}
		window.Location = location
	}
	return window, nil
}

// location returns the timezone the window is evaluated in.
func (w QuietWindow) location() *time.Location {
	if w.Location != nil {
		return w.Location
	}
	return time.Local
}

// ActiveAt reports whether at falls inside the daily window. The interval is
// half-open: the start minute is included, the end minute is excluded. When
// Start > End the window wraps past midnight (e.g. 22:00-08:00). When
// Start == End the window is empty and therefore never active.
func (w QuietWindow) ActiveAt(at time.Time) bool {
	if !w.Configured {
		return false
	}
	local := at.In(w.location())
	minute := local.Hour()*60 + local.Minute()
	if w.Start <= w.End {
		return minute >= w.Start && minute < w.End
	}
	// Overnight window: from Start until midnight and from midnight until End.
	return minute >= w.Start || minute < w.End
}

// AllowsRealTimePush reports whether a message with the given priority must
// be pushed to the client in real time at at. Outside of an active window every
// message is pushed; inside the window only messages with priority at or above
// the configured exception threshold are pushed (urgent alerts). Normal messages
// are still persisted and remain available through the history API.
func (w QuietWindow) AllowsRealTimePush(priority int, at time.Time) bool {
	if !w.ActiveAt(at) {
		return true
	}
	return priority >= w.Priority
}
