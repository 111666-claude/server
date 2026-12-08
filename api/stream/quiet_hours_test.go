package stream

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// quietScenarioClock is the deterministic server clock used by the scenario.
// The window is 22:00-08:00 UTC (cross-midnight) and only priorities >= 4 break
// through. The three messages straddle midnight with priorities 0, 3 and 4.
func TestQuietHoursTwoClientsCrossMidnightScenario(t *testing.T) {
	mode.Set(mode.TestDev)

	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1).App(1) // user 1 owns application 1

	clock := time.Date(2026, 12, 8, 23, 58, 0, 0, time.UTC)
	api := New(500*time.Millisecond, 500*time.Millisecond, []string{})
	api.nowFn = func() time.Time { return clock }
	defer api.Close()

	clientsByWho := map[string]*model.Client{
		// Phone: the single token with an optional quiet window + priority exception.
		"phone": {
			UserID:        1,
			Token:         "phone-quiet-token",
			Name:          "Night phone",
			QuietStart:    "22:00",
			QuietEnd:      "08:00",
			QuietPriority: 4,
			QuietTimezone: "UTC",
		},
		// Browser: a legacy token without any quiet configuration; default immediate push.
		"browser": {
			UserID: 1,
			Token:  "browser-legacy-token",
			Name:   "Day browser",
		},
	}
	server := bootQuietTestServer(t, api, func(c *gin.Context) {
		auth.RegisterClient(c, clientsByWho[c.Query("who")])
	})
	defer server.Close()

	phone := testClient(t, wsURL(server.URL)+"?who=phone")
	defer phone.conn.Close()
	browser := testClient(t, wsURL(server.URL)+"?who=browser")
	defer browser.conn.Close()

	waitForConnectedClients(api, 2)

	// Sanity: the per-connection snapshots were built from the token configs.
	phoneConns := clients(api, 1)
	require.Len(t, phoneConns, 2)
	var phoneConn, browserConn *client
	for _, c := range phoneConns {
		switch c.token {
		case "phone-quiet-token":
			phoneConn = c
		case "browser-legacy-token":
			browserConn = c
		}
	}
	require.NotNil(t, phoneConn)
	require.NotNil(t, browserConn)
	assert.True(t, phoneConn.quiet.Configured)
	assert.False(t, browserConn.quiet.Configured)

	type scenarioMessage struct {
		id       uint
		priority int
		when     time.Time
		title    string
	}
	messages := []scenarioMessage{
		{id: 101, priority: 0, when: time.Date(2026, 12, 8, 23, 58, 0, 0, time.UTC), title: "M1 normal before midnight"},
		{id: 102, priority: 3, when: time.Date(2026, 12, 9, 0, 2, 0, 0, time.UTC), title: "M2 high but below exception after midnight"},
		{id: 103, priority: 4, when: time.Date(2026, 12, 9, 0, 5, 0, 0, time.UTC), title: "M3 urgent after midnight"},
	}

	for _, msg := range messages {
		clock = msg.when

		// The message is always persisted first (as MessageAPI.createMessage does).
		require.NoError(t, db.CreateMessage(&model.Message{
			ID:            msg.id,
			ApplicationID: 1,
			Title:         msg.title,
			Message:       msg.title,
			Priority:      msg.priority,
			Date:          msg.when,
		}))

		priority := msg.priority
		api.Notify(1, &model.MessageExternal{
			ID:            msg.id,
			ApplicationID: 1,
			Title:         msg.title,
			Message:       msg.title,
			Priority:      &priority,
			Date:          msg.when,
		})

		if msg.priority >= clientsByWho["phone"].QuietPriority {
			// Urgent message breaks through the quiet window on the phone.
			got := recvScenarioMessage(t, phone, time.Second)
			assert.Equal(t, msg.id, got.ID)
			require.NotNil(t, got.Priority)
			assert.Equal(t, msg.priority, *got.Priority)
		} else {
			// Normal messages are withheld from the phone's real-time stream.
			phone.expectNoMessage()
		}

		// The unconfigured legacy client receives every message immediately.
		got := recvScenarioMessage(t, browser, time.Second)
		assert.Equal(t, msg.id, got.ID)
		require.NotNil(t, got.Priority)
		assert.Equal(t, msg.priority, *got.Priority)
	}

	// History check: all three messages are stored and readable for the user,
	// including the ones the phone did not receive in real time.
	history, err := db.GetMessagesByUserSince(1, 100, 0)
	require.NoError(t, err)
	require.Len(t, history, 3)
	assert.Equal(t, []uint{103, 102, 101}, []uint{history[0].ID, history[1].ID, history[2].ID})
	assert.Equal(t, []int{4, 3, 0}, []int{history[0].Priority, history[1].Priority, history[2].Priority})

	// Daytime: the window has ended (09:00 UTC) and the phone stream resumes
	// delivering even low-priority messages.
	clock = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	dayPriority := 1
	api.Notify(1, &model.MessageExternal{ID: 104, Title: "M4 daytime normal", Message: "M4", Priority: &dayPriority, Date: clock})
	got := recvScenarioMessage(t, phone, time.Second)
	assert.Equal(t, uint(104), got.ID)
	got = recvScenarioMessage(t, browser, time.Second)
	assert.Equal(t, uint(104), got.ID)

	// No stray frames left on either stream.
	phone.expectNoMessage()
	browser.expectNoMessage()
}

// TestQuietHoursReconnectReloadsConfig verifies that a fresh connection picks
// up the server-side configuration at handshake time and that a configuration
// update is applied to existing connections without reconnecting.
func TestQuietHoursReconnectAndLiveUpdate(t *testing.T) {
	mode.Set(mode.TestDev)

	clock := time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC) // inside 22:00-08:00
	api := New(500*time.Millisecond, 500*time.Millisecond, []string{})
	api.nowFn = func() time.Time { return clock }
	defer api.Close()

	cfg := &model.Client{
		UserID:        7,
		Token:         "reconnect-token",
		QuietStart:    "22:00",
		QuietEnd:      "08:00",
		QuietPriority: 4,
		QuietTimezone: "UTC",
	}
	server := bootQuietTestServer(t, api, func(c *gin.Context) {
		auth.RegisterClient(c, cfg)
	})
	defer server.Close()

	ws := testClient(t, wsURL(server.URL))
	defer ws.conn.Close()
	waitForConnectedClients(api, 1)

	p0 := 0
	api.Notify(7, &model.MessageExternal{ID: 1, Priority: &p0})
	ws.expectNoMessage()

	p4 := 4
	api.Notify(7, &model.MessageExternal{ID: 2, Priority: &p4})
	got := recvScenarioMessage(t, ws, time.Second)
	assert.Equal(t, uint(2), got.ID)

	// The client configuration is changed server-side to a daytime-only window
	// (09:00-18:00); the current clock (23:00) is outside it, so the existing
	// connection must start delivering low-priority messages immediately.
	cfg.QuietStart = "09:00"
	cfg.QuietEnd = "18:00"
	cfg.QuietPriority = 2
	api.UpdateClientConfig(cfg)

	api.Notify(7, &model.MessageExternal{ID: 3, Priority: &p0})
	got = recvScenarioMessage(t, ws, time.Second)
	assert.Equal(t, uint(3), got.ID)

	// Reconnect: the new handshake builds the snapshot from the current config.
	ws.conn.Close()
	waitForConnectedClients(api, 0)
	ws2 := testClient(t, wsURL(server.URL))
	defer ws2.conn.Close()
	waitForConnectedClients(api, 1)

	api.Notify(7, &model.MessageExternal{ID: 4, Priority: &p0})
	got = recvScenarioMessage(t, ws2, time.Second)
	assert.Equal(t, uint(4), got.ID)

	// While the daytime window is active at 10:00, priority 0 is muted again
	// and priority 2 passes the inclusive threshold.
	clock = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	api.Notify(7, &model.MessageExternal{ID: 5, Priority: &p0})
	ws2.expectNoMessage()
	p2 := 2
	api.Notify(7, &model.MessageExternal{ID: 6, Priority: &p2})
	got = recvScenarioMessage(t, ws2, time.Second)
	assert.Equal(t, uint(6), got.ID)
}

func bootQuietTestServer(t *testing.T, api *API, handler gin.HandlerFunc) *httptest.Server {
	t.Helper()
	r := gin.New()
	r.Use(handler)
	r.GET("/", api.Handle)
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	return server
}

func recvScenarioMessage(t *testing.T, c *testingClient, timeout time.Duration) model.MessageExternal {
	t.Helper()
	select {
	case msg := <-c.readMessage:
		return msg
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for websocket message")
		return model.MessageExternal{}
	}
}
