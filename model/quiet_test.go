package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseQuietClockTime(t *testing.T) {
	tests := []struct {
		value   string
		minutes int
		err     bool
	}{
		{"00:00", 0, false},
		{"08:00", 8 * 60, false},
		{"22:30", 22*60 + 30, false},
		{"23:59", 23*60 + 59, false},
		{" 07:05 ", 7*60 + 5, false},
		{"24:00", 0, true},
		{"12:60", 0, true},
		{"noon", 0, true},
		{"", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			got, err := ParseQuietClockTime(tt.value)
			if tt.err {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.minutes, got)
		})
	}
}

func TestClient_QuietWindow_disabledByDefaultAndLegacyToken(t *testing.T) {
	// Old tokens only have the persisted columns at their zero values.
	window, err := (&Client{}).QuietWindow()
	require.NoError(t, err)
	assert.False(t, window.Configured)
	assert.False(t, window.ActiveAt(time.Date(2026, 12, 8, 23, 59, 0, 0, time.UTC)))
	assert.True(t, window.AllowsRealTimePush(0, time.Date(2026, 12, 8, 23, 59, 0, 0, time.UTC)))

	// Setting only one boundary is a configuration error.
	_, err = (&Client{QuietStart: "22:00"}).QuietWindow()
	assert.Error(t, err)
	_, err = (&Client{QuietEnd: "08:00"}).QuietWindow()
	assert.Error(t, err)

	// Unknown timezone is rejected server-side.
	_, err = (&Client{QuietStart: "22:00", QuietEnd: "08:00", QuietTimezone: "Not/AZone"}).QuietWindow()
	assert.Error(t, err)
}

func TestQuietWindow_ActiveAt_crossMidnight(t *testing.T) {
	window, err := (&Client{
		QuietStart:    "22:00",
		QuietEnd:      "08:00",
		QuietPriority: 4,
		QuietTimezone: "UTC",
	}).QuietWindow()
	require.NoError(t, err)
	assert.True(t, window.Configured)

	utc := time.UTC
	cases := []struct {
		name string
		when time.Time
		want bool
	}{
		{"before window 21:59", time.Date(2026, 12, 8, 21, 59, 0, 0, utc), false},
		{"start boundary inclusive 22:00", time.Date(2026, 12, 8, 22, 0, 0, 0, utc), true},
		{"evening 23:58", time.Date(2026, 12, 8, 23, 58, 0, 0, utc), true},
		{"just before midnight 23:59", time.Date(2026, 12, 8, 23, 59, 59, 0, utc), true},
		{"midnight 00:00", time.Date(2026, 12, 9, 0, 0, 0, 0, utc), true},
		{"after midnight 00:02", time.Date(2026, 12, 9, 0, 2, 0, 0, utc), true},
		{"morning 07:59", time.Date(2026, 12, 9, 7, 59, 0, 0, utc), true},
		{"end boundary exclusive 08:00", time.Date(2026, 12, 9, 8, 0, 0, 0, utc), false},
		{"daytime 08:01", time.Date(2026, 12, 9, 8, 1, 0, 0, utc), false},
		{"noon", time.Date(2026, 12, 9, 12, 0, 0, 0, utc), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, window.ActiveAt(tc.when))
		})
	}
}

func TestQuietWindow_ActiveAt_sameDayWindow(t *testing.T) {
	window, err := (&Client{QuietStart: "09:00", QuietEnd: "18:00", QuietTimezone: "UTC"}).QuietWindow()
	require.NoError(t, err)

	assert.False(t, window.ActiveAt(time.Date(2026, 12, 8, 8, 59, 0, 0, time.UTC)))
	assert.True(t, window.ActiveAt(time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)))
	assert.True(t, window.ActiveAt(time.Date(2026, 12, 8, 17, 59, 0, 0, time.UTC)))
	assert.False(t, window.ActiveAt(time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)))
	assert.False(t, window.ActiveAt(time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)))
}

func TestQuietWindow_ActiveAt_timezoneServerRule(t *testing.T) {
	// The same absolute instant is 23:30 in Shanghai (UTC+8) but 15:30 UTC.
	instant := time.Date(2026, 12, 8, 15, 30, 0, 0, time.UTC)

	shanghai, err := (&Client{QuietStart: "22:00", QuietEnd: "08:00", QuietTimezone: "Asia/Shanghai"}).QuietWindow()
	require.NoError(t, err)
	utcWindow, err := (&Client{QuietStart: "22:00", QuietEnd: "08:00", QuietTimezone: "UTC"}).QuietWindow()
	require.NoError(t, err)

	// 23:30 Shanghai is inside the overnight window; 15:30 UTC is not.
	assert.True(t, shanghai.ActiveAt(instant))
	assert.False(t, utcWindow.ActiveAt(instant))

	// The client device timezone must not influence the decision: passing the
	// instant in another location yields the same server-side result.
	inShanghai := instant.In(mustLoadLocation(t, "Asia/Shanghai"))
	assert.True(t, shanghai.ActiveAt(inShanghai))
	assert.True(t, shanghai.ActiveAt(instant))
}

func TestQuietWindow_AllowsRealTimePush_priorityException(t *testing.T) {
	window, err := (&Client{QuietStart: "22:00", QuietEnd: "08:00", QuietPriority: 4, QuietTimezone: "UTC"}).QuietWindow()
	require.NoError(t, err)
	night := time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC)
	day := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	for _, priority := range []int{0, 1, 2, 3} {
		assert.False(t, window.AllowsRealTimePush(priority, night),
			"priority %d must be muted inside the window", priority)
	}
	for _, priority := range []int{4, 5, 7} {
		assert.True(t, window.AllowsRealTimePush(priority, night),
			"priority %d is urgent and must break through", priority)
	}
	// Threshold is inclusive.
	assert.True(t, window.AllowsRealTimePush(4, night))
	// Outside the window every priority is pushed immediately.
	for _, priority := range []int{0, 1, 2, 3, 4} {
		assert.True(t, window.AllowsRealTimePush(priority, day))
	}
}

func TestQuietWindow_AllowsRealTimePush_thresholdZeroPushesEverything(t *testing.T) {
	window, err := (&Client{QuietStart: "22:00", QuietEnd: "08:00", QuietPriority: 0, QuietTimezone: "UTC"}).QuietWindow()
	require.NoError(t, err)
	night := time.Date(2026, 12, 8, 23, 30, 0, 0, time.UTC)
	assert.True(t, window.AllowsRealTimePush(0, night))
	assert.True(t, window.AllowsRealTimePush(3, night))
}

func mustLoadLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	require.NoError(t, err)
	return loc
}
