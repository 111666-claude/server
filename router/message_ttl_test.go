package router

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/database"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTTLTestServer boots the full router with a real in-memory database and a
// sane WebSocket ping period (the zero value would make stream.New create a
// non-positive ticker).
func newTTLTestServer(t *testing.T) (*httptest.Server, *testdb.Database, func()) {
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
	g, closable := Create(db.GormDatabase, &model.VersionInfo{Version: "ttl-test"}, conf)
	server := httptest.NewServer(g)
	cleanup := func() {
		closable()
		server.Close()
		db.Close()
	}
	return server, db, cleanup
}

func ttlBasicAuth() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:pw"))
}

// createTTLTestApp creates an application through the API using the default
// admin user and returns its token and id.
func createTTLTestApp(t *testing.T, server *httptest.Server) *model.Application {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, server.URL+"/application", strings.NewReader(`{"name":"ttl-app"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", ttlBasicAuth())
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	app := &model.Application{}
	require.NoError(t, json.NewDecoder(res.Body).Decode(app))
	require.NotEmpty(t, app.Token)
	return app
}

func postTTLMessage(t *testing.T, server *httptest.Server, appToken, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, server.URL+"/message", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gotify-Key", appToken)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	return res
}

// TestMessageTTLHTTPLifecycle exercises the full HTTP stack: a valid TTL is
// accepted and returns the server-computed expiry; invalid and over-limit
// durations are rejected with 400 and do not create messages.
func TestMessageTTLHTTPLifecycle(t *testing.T) {
	server, _, cleanup := newTTLTestServer(t)
	defer cleanup()
	app := createTTLTestApp(t, server)

	before := time.Now()
	res := postTTLMessage(t, server, app.Token, `{"message":"ttl-ok","title":"t","ttl":120}`)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var created model.MessageExternal
	require.NoError(t, json.NewDecoder(res.Body).Decode(&created))
	assert.Equal(t, "ttl-ok", created.Message)
	require.NotNil(t, created.ExpiresAt)
	assert.WithinDuration(t, before.Add(120*time.Second), *created.ExpiresAt, 10*time.Second)

	for _, body := range []string{
		`{"message":"bad","ttl":-1}`,
		fmt.Sprintf(`{"message":"bad","ttl":%d}`, model.MaxMessageTTLSeconds+1),
		`{"message":"bad","ttl":"nope"}`,
	} {
		res := postTTLMessage(t, server, app.Token, body)
		assert.Equal(t, http.StatusBadRequest, res.StatusCode, "body %s", body)
		res.Body.Close()
	}

	// Only the valid message exists for the application.
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/application/%d/message", server.URL, app.ID), nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", ttlBasicAuth())
	listRes, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer listRes.Body.Close()
	require.Equal(t, http.StatusOK, listRes.StatusCode)
	var paged model.PagedMessages
	require.NoError(t, json.NewDecoder(listRes.Body).Decode(&paged))
	assert.Len(t, paged.Messages, 1)
	assert.Equal(t, created.ID, paged.Messages[0].ID)
}

// TestMessageTTLWebSocketPush verifies that sending a TTL message still goes
// through the existing WebSocket real-time push and the pushed payload carries
// the expiry information (additive, backward-compatible).
func TestMessageTTLWebSocketPush(t *testing.T) {
	server, _, cleanup := newTTLTestServer(t)
	defer cleanup()
	app := createTTLTestApp(t, server)

	wsURL := strings.Replace(server.URL, "http://", "ws://", 1) + "/stream"
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL, http.Header{"Authorization": []string{ttlBasicAuth()}})
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))

	before := time.Now()
	res := postTTLMessage(t, server, app.Token, `{"message":"ws-ttl","title":"ws","ttl":90}`)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)

	var pushed model.MessageExternal
	require.NoError(t, conn.ReadJSON(&pushed))
	assert.Equal(t, "ws-ttl", pushed.Message)
	assert.Equal(t, app.ID, pushed.ApplicationID)
	require.NotNil(t, pushed.ExpiresAt, "websocket push must include expiresAt for ttl messages")
	assert.WithinDuration(t, before.Add(90*time.Second), *pushed.ExpiresAt, 10*time.Second)
}

// TestMessageTTLExpiryHiddenByServerClockEndToEnd boots the router with a
// database whose clock is the real wall clock, sends a one-second TTL message
// and verifies it is initially listed but disappears from the user and
// application pagination once the server expiry boundary is reached (no manual
// deletion involved).
func TestMessageTTLExpiryHiddenByServerClockEndToEnd(t *testing.T) {
	mode.Set(mode.TestDev)
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", fmt.Sprint(time.Now().UnixNano()))
	db, err := database.New("sqlite3", dsn, "admin", "pw", 5, true, time.Now)
	require.NoError(t, err)
	defer db.Close()

	conf := &config.Configuration{
		Server: config.Server{
			MaxBodyBytes: 1024 * 1024,
			Stream:       config.Stream{PingPeriodSeconds: 60},
		},
		PassStrength:     5,
		LocalAuthEnabled: true,
	}
	g, closable := Create(db, &model.VersionInfo{Version: "ttl-expiry"}, conf)
	server := httptest.NewServer(g)
	defer func() {
		closable()
		server.Close()
	}()

	app := createTTLTestApp(t, server)

	res := postTTLMessage(t, server, app.Token, `{"message":"short-lived","ttl":1}`)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)

	listUserMessages := func() []*model.MessageExternal {
		req, err := http.NewRequest(http.MethodGet, server.URL+"/message?limit=100", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", ttlBasicAuth())
		r, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer r.Body.Close()
		require.Equal(t, http.StatusOK, r.StatusCode)
		var paged model.PagedMessages
		require.NoError(t, json.NewDecoder(r.Body).Decode(&paged))
		return paged.Messages
	}

	// Immediately after creation the message is visible.
	assert.Len(t, listUserMessages(), 1)

	// Once the server-side boundary passes the message must vanish from the
	// paginated read (poll to avoid scheduler flakiness).
	require.Eventually(t, func() bool {
		return len(listUserMessages()) == 0
	}, 5*time.Second, 100*time.Millisecond, "expired ttl message should be hidden from /message")

	// The application-scoped read hides it too.
	require.Eventually(t, func() bool {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/application/%d/message", server.URL, app.ID), nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", ttlBasicAuth())
		r, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer r.Body.Close()
		var paged model.PagedMessages
		if err := json.NewDecoder(r.Body).Decode(&paged); err != nil {
			return false
		}
		return len(paged.Messages) == 0
	}, 5*time.Second, 100*time.Millisecond, "expired ttl message should be hidden from /application/:id/message")
}
