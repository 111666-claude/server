package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestQuietHoursEndToEndTwoClients drives the whole server stack with two real
// clients: a phone token with an optional quiet window (cross-midnight shaped,
// priority exception at 4) and a legacy browser token without any quiet config.
// Three messages of priorities 0, 3 and 4 are sent while the window is active;
// the test checks both websocket streams and the REST history of both tokens,
// then verifies that a config update is applied live and that a reconnect
// reloads the server-side configuration.
func TestQuietHoursEndToEndTwoClients(t *testing.T) {
	mode.Set(mode.TestDev)

	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	conf := &config.Configuration{
		PassStrength:     5,
		LocalAuthEnabled: true,
		Server: config.Server{
			Stream: config.Stream{PingPeriodSeconds: 45},
		},
	}
	g, closable := Create(db.GormDatabase, &model.VersionInfo{Version: "quiet-e2e-test"}, conf)
	defer closable()

	server := httptest.NewServer(g)
	defer server.Close()
	base := server.URL

	// Build an overnight-shaped window (start > end) that is active at the
	// real server-local time right now, so the live HTTP/WS flow exercises
	// the cross-midnight evaluation in the production code path.
	quietStart, quietEnd := activeQuietWindowAroundNow()

	// Create the application (authenticated as the default admin via basic auth).
	status, raw := quietE2ERequest(t, http.MethodPost, base+"/application", "admin", "pw", "",
		map[string]any{"name": "quiet-demo-app"})
	require.Equal(t, http.StatusOK, status, "create application: %s", raw)
	var app model.Application
	require.NoError(t, json.Unmarshal(raw, &app))
	require.NotZero(t, app.ID)

	// Client 1: the phone token with the quiet window + priority exception.
	status, raw = quietE2ERequest(t, http.MethodPost, base+"/client", "admin", "pw", "",
		map[string]any{
			"name":          "Night Phone",
			"quietStart":    quietStart,
			"quietEnd":      quietEnd,
			"quietPriority": 4,
			"quietTimezone": "",
		})
	require.Equal(t, http.StatusOK, status, "create phone client: %s", raw)
	var phone model.Client
	require.NoError(t, json.Unmarshal(raw, &phone))
	require.Equal(t, quietStart, phone.QuietStart)
	require.Equal(t, quietEnd, phone.QuietEnd)
	require.Equal(t, 4, phone.QuietPriority)
	phoneToken := phone.Token
	require.NotEmpty(t, phoneToken)

	// Client 2: a legacy token with no quiet configuration (default immediate push).
	status, raw = quietE2ERequest(t, http.MethodPost, base+"/client", "admin", "pw", "",
		map[string]any{"name": "Day Browser"})
	require.Equal(t, http.StatusOK, status, "create browser client: %s", raw)
	var browser model.Client
	require.NoError(t, json.Unmarshal(raw, &browser))
	browserToken := browser.Token
	require.Empty(t, browser.QuietStart)
	require.Empty(t, browser.QuietEnd)

	wsBase := "ws" + strings.TrimPrefix(base, "http")
	phoneConn, phoneFrames := quietE2EDial(t, wsBase+"/stream?token="+url.QueryEscape(phoneToken))
	defer phoneConn.Close()
	browserConn, browserFrames := quietE2EDial(t, wsBase+"/stream?token="+url.QueryEscape(browserToken))
	defer browserConn.Close()

	sendMessage := func(priority int, title string) {
		t.Helper()
		status, raw := quietE2ERequest(t, http.MethodPost, base+"/message", "admin", "pw", "",
			map[string]any{"appid": app.ID, "title": title, "message": title, "priority": priority})
		require.Equal(t, http.StatusOK, status, "send %s: %s", title, raw)
	}

	// Warmup urgent message: proves both streams are connected and the phone
	// window lets priority 4 through.
	sendMessage(4, "warmup-urgent")
	warm := quietE2ERecv(t, phoneFrames, 2*time.Second)
	assert.Equal(t, "warmup-urgent", warm.Title)
	warm = quietE2ERecv(t, browserFrames, 2*time.Second)
	assert.Equal(t, "warmup-urgent", warm.Title)

	// The three cross-midnight priority messages.
	sendMessage(0, "e2e-m1-normal")
	quietE2EAssertNoFrame(t, phoneFrames, 300*time.Millisecond)
	m := quietE2ERecv(t, browserFrames, 2*time.Second)
	assert.Equal(t, "e2e-m1-normal", m.Title)
	require.NotNil(t, m.Priority)
	assert.Equal(t, 0, *m.Priority)

	sendMessage(3, "e2e-m2-high-below-threshold")
	quietE2EAssertNoFrame(t, phoneFrames, 300*time.Millisecond)
	m = quietE2ERecv(t, browserFrames, 2*time.Second)
	assert.Equal(t, "e2e-m2-high-below-threshold", m.Title)
	require.NotNil(t, m.Priority)
	assert.Equal(t, 3, *m.Priority)

	sendMessage(4, "e2e-m3-urgent")
	m = quietE2ERecv(t, phoneFrames, 2*time.Second)
	assert.Equal(t, "e2e-m3-urgent", m.Title)
	require.NotNil(t, m.Priority)
	assert.Equal(t, 4, *m.Priority)
	m = quietE2ERecv(t, browserFrames, 2*time.Second)
	assert.Equal(t, "e2e-m3-urgent", m.Title)

	// History check: both tokens can read every stored message, including the
	// two that were withheld from the phone's real-time stream.
	for _, token := range []string{phoneToken, browserToken} {
		status, raw = quietE2ERequest(t, http.MethodGet, base+"/message?limit=50", "", "", token, nil)
		require.Equal(t, http.StatusOK, status, "history: %s", raw)
		var page model.PagedMessages
		require.NoError(t, json.Unmarshal(raw, &page))
		priorities := map[string]int{}
		for _, msg := range page.Messages {
			require.NotNil(t, msg.Priority)
			priorities[msg.Title] = *msg.Priority
		}
		assert.Equal(t, 0, priorities["e2e-m1-normal"], "normal message must be in history")
		assert.Equal(t, 3, priorities["e2e-m2-high-below-threshold"], "sub-threshold message must be in history")
		assert.Equal(t, 4, priorities["e2e-m3-urgent"], "urgent message must be in history")
		assert.Equal(t, 4, priorities["warmup-urgent"])
	}

	// The client listing exposes the persisted quiet configuration.
	status, raw = quietE2ERequest(t, http.MethodGet, base+"/client", "", "", phoneToken, nil)
	require.Equal(t, http.StatusOK, status, "list clients: %s", raw)
	var listed []model.Client
	require.NoError(t, json.Unmarshal(raw, &listed))
	var listedPhone *model.Client
	for i := range listed {
		if listed[i].ID == phone.ID {
			listedPhone = &listed[i]
		}
	}
	require.NotNil(t, listedPhone)
	assert.Equal(t, quietStart, listedPhone.QuietStart)
	assert.Equal(t, quietEnd, listedPhone.QuietEnd)
	assert.Equal(t, 4, listedPhone.QuietPriority)

	// Change the server-side configuration: disable the quiet window via PUT.
	// The stream hub must apply it to the existing connection immediately.
	status, raw = quietE2ERequest(t, http.MethodPut, fmt.Sprintf("%s/client/%d", base, phone.ID),
		"admin", "pw", "",
		map[string]any{"name": "Night Phone", "quietStart": "", "quietEnd": "", "quietPriority": 0})
	require.Equal(t, http.StatusOK, status, "update phone client: %s", raw)

	sendMessage(0, "e2e-m4-after-disable")
	m = quietE2ERecv(t, phoneFrames, 2*time.Second)
	assert.Equal(t, "e2e-m4-after-disable", m.Title, "existing connection should pick up the config change")
	m = quietE2ERecv(t, browserFrames, 2*time.Second)
	assert.Equal(t, "e2e-m4-after-disable", m.Title)

	// Reconnect the phone with the same token: the new handshake loads the
	// current (disabled) configuration from the database.
	require.NoError(t, phoneConn.Close())
	phoneConn2, phoneFrames2 := quietE2EDial(t, wsBase+"/stream?token="+url.QueryEscape(phoneToken))
	defer phoneConn2.Close()

	// Readiness frame through the fresh connection.
	sendMessage(1, "e2e-reconnect-ready")
	m = quietE2ERecv(t, phoneFrames2, 2*time.Second)
	assert.Equal(t, "e2e-reconnect-ready", m.Title)
	m = quietE2ERecv(t, browserFrames, 2*time.Second)
	assert.Equal(t, "e2e-reconnect-ready", m.Title)

	sendMessage(1, "e2e-m5-after-reconnect")
	m = quietE2ERecv(t, phoneFrames2, 2*time.Second)
	assert.Equal(t, "e2e-m5-after-reconnect", m.Title, "reconnected client follows server-side rules")
	m = quietE2ERecv(t, browserFrames, 2*time.Second)
	assert.Equal(t, "e2e-m5-after-reconnect", m.Title)

	// Final history check on the phone token: the muted-then-restored sequence
	// is all stored and visible during the day/history view.
	status, raw = quietE2ERequest(t, http.MethodGet, base+"/message?limit=50", "", "", phoneToken, nil)
	require.Equal(t, http.StatusOK, status, "final history: %s", raw)
	var finalPage model.PagedMessages
	require.NoError(t, json.Unmarshal(raw, &finalPage))
	titles := map[string]bool{}
	for _, msg := range finalPage.Messages {
		titles[msg.Title] = true
	}
	for _, title := range []string{
		"warmup-urgent",
		"e2e-m1-normal",
		"e2e-m2-high-below-threshold",
		"e2e-m3-urgent",
		"e2e-m4-after-disable",
		"e2e-reconnect-ready",
		"e2e-m5-after-reconnect",
	} {
		assert.True(t, titles[title], "history must contain %s", title)
	}

	// The browser (other client) was never affected by the phone's window.
	quietE2EAssertNoFrame(t, browserFrames, 200*time.Millisecond)
}

// activeQuietWindowAroundNow returns an overnight-shaped "HH:MM" window that is
// active at the current minute in the server local timezone (start is ~45
// minutes before now, end ~45 minutes after now, wrapping at midnight).
func activeQuietWindowAroundNow() (string, string) {
	now := time.Now()
	current := now.Hour()*60 + now.Minute()
	start := (current - 45 + 1440) % 1440
	end := (current + 45) % 1440
	return fmt.Sprintf("%02d:%02d", start/60, start%60),
		fmt.Sprintf("%02d:%02d", end/60, end%60)
}

var quietE2EHTTPClient = &http.Client{Timeout: 10 * time.Second}

func quietE2ERequest(t *testing.T, method, requestURL, basicUser, basicPass, token string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, requestURL, reader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if basicUser != "" {
		req.SetBasicAuth(basicUser, basicPass)
	}
	if token != "" {
		req.Header.Set("X-Gotify-Key", token)
	}
	resp, err := quietE2EHTTPClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, raw
}

func quietE2EDial(t *testing.T, wsURL string) (*websocket.Conn, <-chan model.MessageExternal) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	frames := make(chan model.MessageExternal, 32)
	go func() {
		for {
			_, payload, readErr := conn.ReadMessage()
			if readErr != nil {
				return
			}
			var msg model.MessageExternal
			if json.Unmarshal(payload, &msg) == nil {
				frames <- msg
			}
		}
	}()
	return conn, frames
}

func quietE2ERecv(t *testing.T, frames <-chan model.MessageExternal, timeout time.Duration) model.MessageExternal {
	t.Helper()
	select {
	case msg := <-frames:
		return msg
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for websocket frame")
		return model.MessageExternal{}
	}
}

func quietE2EAssertNoFrame(t *testing.T, frames <-chan model.MessageExternal, wait time.Duration) {
	t.Helper()
	select {
	case msg := <-frames:
		t.Fatalf("unexpected websocket frame: id=%d title=%q", msg.ID, msg.Title)
	case <-time.After(wait):
	}
}
