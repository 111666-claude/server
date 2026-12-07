package router

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

// schedFrozenClock is the controllable clock for the end-to-end acceptance
// scenario. The benchmark scenario is executed with a frozen clock so timing
// is deterministic and no real-time sleeping is needed.
type schedFrozenClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *schedFrozenClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *schedFrozenClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func newSchedTestServer(t *testing.T, clk *schedFrozenClock) (*httptest.Server, *testdb.Database, *Runtime, func()) {
	t.Helper()
	mode.Set(mode.TestDev)
	db := testdb.NewDBWithDefaultUser(t)
	conf := &config.Configuration{
		Server: config.Server{
			MaxBodyBytes: 1024 * 1024,
			Stream:       config.Stream{PingPeriodSeconds: 60},
		},
		PassStrength:     5,
		LocalAuthEnabled: true,
	}
	// A one-hour poll interval keeps the background loop from firing during the
	// scenario; the test drives Runtime.Scheduler.RunOnce explicitly (the
	// "two schedulings" of the acceptance script).
	g, runtime, closable := CreateWithOptions(db.GormDatabase,
		&model.VersionInfo{Version: "scheduled-test", Commit: "test", BuildDate: "2026-12-08"},
		conf, Options{Now: clk.Now, SchedulePollInterval: time.Hour})
	server := httptest.NewServer(g)
	cleanup := func() {
		closable()
		server.Close()
		db.Close()
	}
	return server, db, runtime, cleanup
}

func schedBasicAuth() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:pw"))
}

func schedCreateApp(t *testing.T, server *httptest.Server, name string) *model.Application {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, server.URL+"/application", strings.NewReader(`{"name":"`+name+`"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", schedBasicAuth())
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode, "create app: %s", string(raw))
	app := &model.Application{}
	require.NoError(t, json.Unmarshal(raw, app))
	require.NotEmpty(t, app.Token)
	return app
}

func schedDialStream(t *testing.T, server *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := strings.Replace(server.URL, "http://", "ws://", 1) + "/stream"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Authorization": []string{schedBasicAuth()}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func schedPostMessage(t *testing.T, server *httptest.Server, appToken, body string) (int, *model.ScheduledMessageExternal, *model.MessageExternal, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, server.URL+"/message", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gotify-Key", appToken)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	var scheduled model.ScheduledMessageExternal
	var message model.MessageExternal
	_ = json.Unmarshal(raw, &scheduled)
	_ = json.Unmarshal(raw, &message)
	return res.StatusCode, &scheduled, &message, raw
}

func schedDoDelete(t *testing.T, server *httptest.Server, appToken, path string, useBasic bool) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, server.URL+path, nil)
	require.NoError(t, err)
	if appToken != "" {
		req.Header.Set("X-Gotify-Key", appToken)
	}
	if useBasic {
		req.Header.Set("Authorization", schedBasicAuth())
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	return res.StatusCode
}

func schedDoGet(t *testing.T, server *httptest.Server, appToken, path string) (int, model.ScheduledMessageExternal) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
	require.NoError(t, err)
	if appToken != "" {
		req.Header.Set("X-Gotify-Key", appToken)
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	var out model.ScheduledMessageExternal
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

// TestScheduledMessage_Acceptance_FrozenClockTwoPassesOneCancel is the
// end-to-end acceptance script from the task: a monitoring system holds only an
// application token and books a Monday delivery now; the clock is frozen, the
// scheduler is run twice at the execution instant and a second appointment is
// cancelled once. It then checks both the database rows and the realtime
// websocket events: exactly one message and one push for the first appointment,
// and nothing for the cancelled one.
func TestScheduledMessage_Acceptance_FrozenClockTwoPassesOneCancel(t *testing.T) {
	// 2026-12-07 is a Monday (UTC). The clock stays frozen unless explicitly moved.
	clk := &schedFrozenClock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	server, db, runtime, cleanup := newSchedTestServer(t, clk)
	defer cleanup()

	app := schedCreateApp(t, server, "Monday On-call Monitor")
	ws := schedDialStream(t, server)

	// --- Appointment 1: due in 30 minutes, carries extras and a title. ---
	executeAt1 := clk.Now().Add(30 * time.Minute)
	body1 := fmt.Sprintf(
		`{"message":"Monday 09:00 on-call handover","title":"值班交接","priority":5,`+
			`"extras":{"home::test::oncall":{"team":"sre","shift":"monday"}},"scheduledAt":%q}`,
		executeAt1.Format(time.RFC3339))
	code, sched1, _, raw1 := schedPostMessage(t, server, app.Token, body1)
	require.Equal(t, http.StatusOK, code, string(raw1))
	require.NotEmpty(t, sched1.CancelToken)
	assert.Equal(t, model.ScheduledStatusPending, sched1.Status)
	assert.Equal(t, app.ID, sched1.ApplicationID)
	assert.True(t, sched1.ScheduledAt.Equal(executeAt1))

	// The appointment is persisted with the server execution time and the
	// revocable identity.
	row1, err := db.GetScheduledMessageByPublicID(sched1.CancelToken)
	require.NoError(t, err)
	require.NotNil(t, row1)
	assert.Equal(t, executeAt1.UTC(), row1.ExecuteAt)
	assert.Equal(t, uint(1), row1.UserID, "the default admin user owns the application")
	assert.Equal(t, "值班交接", row1.Title, "submitted title is frozen into the appointment")

	// A pass before the due time delivers nothing.
	pre, err := runtime.Scheduler.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, pre.Delivered)

	// Freeze the clock at the execution time and run the scheduler twice.
	clk.Set(executeAt1)
	pass1, err := runtime.Scheduler.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, pass1.Due)
	assert.Equal(t, 1, pass1.Delivered)
	pass2, err := runtime.Scheduler.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, pass2.Delivered, "the second scheduling pass must be a no-op")

	// Database check: exactly one message was written.
	messages, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	require.Len(t, messages, 1, "two scheduler passes must yield exactly one message")
	theMessage := messages[0]
	assert.Equal(t, "Monday 09:00 on-call handover", theMessage.Message)
	assert.Equal(t, 5, theMessage.Priority)
	assert.Equal(t, executeAt1, theMessage.Date, "message date is the server execution instant")
	assert.JSONEq(t, `{"home::test::oncall":{"team":"sre","shift":"monday"}}`, string(theMessage.Extras))

	final1, err := db.GetScheduledMessageByID(row1.ID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusSent, final1.Status)
	require.NotNil(t, final1.MessageID)
	assert.Equal(t, theMessage.ID, *final1.MessageID)

	// Realtime check: exactly one websocket event with the pushed payload.
	require.NoError(t, ws.SetReadDeadline(time.Now().Add(5*time.Second)))
	var pushed model.MessageExternal
	require.NoError(t, ws.ReadJSON(&pushed))
	assert.Equal(t, theMessage.ID, pushed.ID)
	assert.Equal(t, app.ID, pushed.ApplicationID)
	assert.Equal(t, "值班交接", pushed.Title)
	require.NotNil(t, pushed.Priority)
	assert.Equal(t, 5, *pushed.Priority)
	require.Contains(t, pushed.Extras, "home::test::oncall")
	oncall, ok := pushed.Extras["home::test::oncall"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "sre", oncall["team"])

	// No second realtime event from the duplicate pass.
	require.NoError(t, ws.SetReadDeadline(time.Now().Add(300*time.Millisecond)))
	assert.Error(t, ws.ReadJSON(&pushed), "no duplicate websocket event may be pushed")

	// --- Appointment 2: due one hour after the (now frozen) clock, then cancelled once. ---
	executeAt2 := clk.Now().Add(time.Hour)
	body2 := fmt.Sprintf(`{"message":"this appointment is cancelled","scheduledAt":%q}`, executeAt2.Format(time.RFC3339))
	code, sched2, _, raw2 := schedPostMessage(t, server, app.Token, body2)
	require.Equal(t, http.StatusOK, code, string(raw2))
	require.NotEmpty(t, sched2.CancelToken)

	// GET by the revocable identity exposes the pending state (canonical route).
	getCode, got2 := schedDoGet(t, server, app.Token, "/message/scheduled/"+sched2.CancelToken)
	require.Equal(t, http.StatusOK, getCode)
	assert.Equal(t, model.ScheduledStatusPending, got2.Status)

	// One cancellation, via the dedicated resource alias route, authenticated
	// with the application token.
	cancelCode := schedDoDelete(t, server, app.Token, "/scheduled-message/"+sched2.CancelToken, false)
	assert.Equal(t, http.StatusOK, cancelCode)

	row2, err := db.GetScheduledMessageByPublicID(sched2.CancelToken)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusCancelled, row2.Status)
	assert.Equal(t, model.ScheduledCancelReasonUser, row2.CancelReason)
	require.NotNil(t, row2.CancelledAt)

	// Move the clock past the second execution time and dispatch: nothing fires.
	clk.Set(executeAt2.Add(30 * time.Minute))
	pass3, err := runtime.Scheduler.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, pass3.Due)
	assert.Equal(t, 0, pass3.Delivered)

	// Database and realtime remain unchanged: still exactly one message/event.
	messages, err = db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, messages, 1, "cancelled appointment must not create a message")

	require.NoError(t, ws.SetReadDeadline(time.Now().Add(300*time.Millisecond)))
	assert.Error(t, ws.ReadJSON(&pushed), "cancelled appointment must not push a websocket event")

	// Final database state: one sent appointment linked to the message and one
	// cancelled appointment with the user cancellation reason.
	var allRows []*model.ScheduledMessage
	require.NoError(t, db.DB.Find(&allRows).Error)
	require.Len(t, allRows, 2)
	byStatus := map[string]*model.ScheduledMessage{}
	for _, row := range allRows {
		byStatus[row.Status] = row
	}
	sent := byStatus[model.ScheduledStatusSent]
	cancelled := byStatus[model.ScheduledStatusCancelled]
	require.NotNil(t, sent)
	require.NotNil(t, cancelled)
	assert.Equal(t, theMessage.ID, *sent.MessageID)
	assert.Equal(t, model.ScheduledCancelReasonUser, cancelled.CancelReason)
}

// TestScheduledMessage_AppDeletionInvalidates verifies that deleting the
// application removes its appointments and the scheduler never delivers them.
func TestScheduledMessage_AppDeletionInvalidates(t *testing.T) {
	clk := &schedFrozenClock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	server, db, runtime, cleanup := newSchedTestServer(t, clk)
	defer cleanup()

	app := schedCreateApp(t, server, "Doomed Monitor")
	executeAt := clk.Now().Add(time.Minute)
	_, sched, _, raw := schedPostMessage(t, server, app.Token,
		fmt.Sprintf(`{"message":"after app delete","scheduledAt":%q}`, executeAt.Format(time.RFC3339)))
	require.Equal(t, http.StatusOK, 200, string(raw))

	// Delete the application with the admin basic auth (elevated route accepts
	// the authenticated admin via basic auth).
	assert.Equal(t, http.StatusOK, schedDoDelete(t, server, "", "/application/"+fmt.Sprint(app.ID), true))

	// The appointment cascade-deleted with the application.
	got, err := db.GetScheduledMessageByPublicID(sched.CancelToken)
	require.NoError(t, err)
	assert.Nil(t, got)

	clk.Set(executeAt)
	report, err := runtime.Scheduler.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, report.Delivered)
	assert.Equal(t, 0, len(mustAppMessages(t, db, app.ID)))
}

// TestScheduledMessage_TokenRegenerationInvalidates verifies that rotating the
// application token cancels pending appointments atomically, the old token is
// rejected afterwards and the new token still sends immediately.
func TestScheduledMessage_TokenRegenerationInvalidates(t *testing.T) {
	clk := &schedFrozenClock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	server, db, runtime, cleanup := newSchedTestServer(t, clk)
	defer cleanup()

	app := schedCreateApp(t, server, "Rotating Token Monitor")
	executeAt := clk.Now().Add(time.Minute)
	_, sched, _, raw := schedPostMessage(t, server, app.Token,
		fmt.Sprintf(`{"message":"must die with old token","scheduledAt":%q}`, executeAt.Format(time.RFC3339)))
	require.Equal(t, http.StatusOK, 200, string(raw))

	// Regenerate the token through the security endpoint.
	req, err := http.NewRequest(http.MethodPut, server.URL+"/application/"+fmt.Sprint(app.ID)+"/security",
		strings.NewReader(`{"regenerateToken":true}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", schedBasicAuth())
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var security model.SecurityUpdateActionResponse
	require.NoError(t, json.NewDecoder(res.Body).Decode(&security))
	require.NotNil(t, security.RegenerateToken)
	require.NotEmpty(t, security.RegenerateToken.Token)
	newToken := security.RegenerateToken.Token

	// The pending appointment was invalidated with the token_revoked reason.
	row, err := db.GetScheduledMessageByPublicID(sched.CancelToken)
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.Equal(t, model.ScheduledStatusCancelled, row.Status)
	assert.Equal(t, model.ScheduledCancelReasonTokenRevoked, row.CancelReason)

	// The old token no longer authenticates.
	oldCode, _, _, _ := schedPostMessage(t, server, app.Token, `{"message":"old token attempt"}`)
	assert.Equal(t, http.StatusUnauthorized, oldCode)

	// The new token still works for the unchanged immediate send path.
	newCode, _, immediate, newRaw := schedPostMessage(t, server, newToken, `{"message":"new token immediate"}`)
	require.Equal(t, http.StatusOK, newCode, string(newRaw))
	assert.NotZero(t, immediate.ID)

	// Advance and dispatch: the revoked appointment never fires.
	clk.Set(executeAt.Add(time.Minute))
	report, err := runtime.Scheduler.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, report.Delivered)

	messages := mustAppMessages(t, db, app.ID)
	require.Len(t, messages, 1)
	assert.Equal(t, "new token immediate", messages[0].Message)
}

// TestScheduledMessage_ImmediateOverHTTPStreamsEvent guards the backward
// compatible path end-to-end through the full router and websocket stack.
func TestScheduledMessage_ImmediateOverHTTPStreamsEvent(t *testing.T) {
	clk := &schedFrozenClock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	server, db, _, cleanup := newSchedTestServer(t, clk)
	defer cleanup()

	app := schedCreateApp(t, server, "Immediate App")
	ws := schedDialStream(t, server)

	code, _, msg, raw := schedPostMessage(t, server, app.Token, `{"message":"instant","title":"now"}`)
	require.Equal(t, http.StatusOK, code, string(raw))
	assert.NotZero(t, msg.ID)

	require.NoError(t, ws.SetReadDeadline(time.Now().Add(5*time.Second)))
	var pushed model.MessageExternal
	require.NoError(t, ws.ReadJSON(&pushed))
	assert.Equal(t, msg.ID, pushed.ID)
	assert.Equal(t, "instant", pushed.Message)

	var scheduledCount int64
	require.NoError(t, db.DB.Model(&model.ScheduledMessage{}).Count(&scheduledCount).Error)
	assert.Equal(t, int64(0), scheduledCount)
}

func mustAppMessages(t *testing.T, db *testdb.Database, appID uint) []*model.Message {
	t.Helper()
	msgs, err := db.GetMessagesByApplication(appID)
	require.NoError(t, err)
	return msgs
}
