package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/api/stream"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// retentionNotifier records every message handed to the live-stream notifier.
type retentionNotifier struct {
	messages []*model.MessageExternal
}

func (n *retentionNotifier) Notify(_ uint, msg *model.MessageExternal) {
	n.messages = append(n.messages, msg)
}

// newRetentionContext builds a gin test context backed by the given recorder
// and authenticated as the given user via a client token.
func newRetentionContext(rec *httptest.ResponseRecorder, method, target, body string, userID uint) *gin.Context {
	ctx, _ := gin.CreateTestContext(rec)
	test.WithUser(ctx, userID)
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	ctx.Request = httptest.NewRequest(method, target, reader)
	if body != "" {
		ctx.Request.Header.Set("Content-Type", "application/json")
	}
	return ctx
}

func putApplicationPolicy(t *testing.T, api *ApplicationAPI, userID, appID uint, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx := newRetentionContext(rec, http.MethodPut, fmt.Sprintf("/application/%d", appID), body, userID)
	ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprint(appID)}}
	api.UpdateApplication(ctx)
	return rec
}

func createApplicationViaAPI(t *testing.T, api *ApplicationAPI, userID uint, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx := newRetentionContext(rec, http.MethodPost, "/application", body, userID)
	api.CreateApplication(ctx)
	return rec
}

func postMessageAsApp(t *testing.T, api *MessageAPI, app *model.Application, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	auth.RegisterApplication(ctx, app)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/message", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	api.CreateMessage(ctx)
	return rec
}

func getAppMessagesPage(t *testing.T, api *MessageAPI, userID, appID uint, query string) *model.PagedMessages {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx := newRetentionContext(rec, http.MethodGet, fmt.Sprintf("/application/%d/message%s", appID, query), "", userID)
	ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprint(appID)}}
	api.GetMessagesWithApplication(ctx)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var paged model.PagedMessages
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &paged))
	return &paged
}

func messageIDs(paged *model.PagedMessages) []uint {
	ids := make([]uint, 0, len(paged.Messages))
	for _, m := range paged.Messages {
		ids = append(ids, m.ID)
	}
	return ids
}

// TestRetentionAPI_TwoAppsFiveFixedMessagesLimitThree is the task's acceptance
// check exercised through the HTTP handlers: two applications, five
// fixed-length messages each, a count policy of three on the first app. The
// remaining ids of the limited app must be 3,4,5; the other app keeps 1..5 of
// its own id range. Listing and pagination must only ever return survivors.
func TestRetentionAPI_TwoAppsFiveFixedMessagesLimitThree(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	const userID uint = 1
	db.User(userID)
	appA := db.User(userID).NewAppWithToken(1, "token-a")
	appB := db.User(userID).NewAppWithToken(2, "token-b")

	notifier := &retentionNotifier{}
	msgAPI := &MessageAPI{DB: db, Notifier: notifier}
	appAPI := &ApplicationAPI{DB: db}

	// Configure app A with a count limit of 3 through the application update API.
	rec := putApplicationPolicy(t, appAPI, userID, 1,
		`{"name":"app-a","description":"limited","defaultPriority":0,"retentionCount":3}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var updatedApp model.Application
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updatedApp))
	require.NotNil(t, updatedApp.RetentionCount)
	assert.Equal(t, 3, *updatedApp.RetentionCount)
	assert.Nil(t, updatedApp.RetentionMaxBytes)

	// Five fixed-length alerts (every body is exactly 11 bytes) to app A.
	for i := 1; i <= 5; i++ {
		body := fmt.Sprintf(`{"message":"alert-%04d"}`, i)
		rec := postMessageAsApp(t, msgAPI, appA, body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	// Five fixed-length messages to the unconfigured app B.
	for i := 1; i <= 5; i++ {
		body := fmt.Sprintf(`{"message":"other-%04d"}`, i)
		rec := postMessageAsApp(t, msgAPI, appB, body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}

	// Database read path: app A keeps ids 5,4,3; app B keeps 10..6.
	appAMsgs, err := db.GetMessagesByApplication(1)
	require.NoError(t, err)
	var idsA []uint
	for _, m := range appAMsgs {
		idsA = append(idsA, m.ID)
	}
	assert.Equal(t, []uint{5, 4, 3}, idsA, "limited app remaining ids")

	appBMsgs, err := db.GetMessagesByApplication(2)
	require.NoError(t, err)
	var idsB []uint
	for _, m := range appBMsgs {
		idsB = append(idsB, m.ID)
	}
	assert.Equal(t, []uint{10, 9, 8, 7, 6}, idsB, "unconfigured app remaining ids")

	// The application-scoped list with pagination walks only survivors.
	page1 := getAppMessagesPage(t, msgAPI, userID, 1, "?limit=2")
	assert.Equal(t, []uint{5, 4}, messageIDs(page1))
	assert.Equal(t, uint(4), page1.Paging.Since)
	assert.NotEmpty(t, page1.Paging.Next)

	page2 := getAppMessagesPage(t, msgAPI, userID, 1, "?limit=2&since=4")
	assert.Equal(t, []uint{3}, messageIDs(page2))
	assert.Empty(t, page2.Paging.Next)

	// A page starting below the cleaned boundary cannot resurrect ids 1,2.
	oldPage := getAppMessagesPage(t, msgAPI, userID, 1, "?limit=100&since=3")
	assert.Equal(t, []uint{}, messageIDs(oldPage))

	// The user-wide list merges both apps and never contains cleaned ids.
	rec = httptest.NewRecorder()
	ctx := newRetentionContext(rec, http.MethodGet, "/message?limit=200", "", userID)
	msgAPI.GetMessages(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var userPaged model.PagedMessages
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &userPaged))
	assert.Equal(t, []uint{10, 9, 8, 7, 6, 5, 4, 3}, messageIDs(&userPaged))

	// The application list exposes the policy on app A and omits it on app B.
	rec = httptest.NewRecorder()
	ctx = newRetentionContext(rec, http.MethodGet, "/application", "", userID)
	appAPI.GetApplications(ctx)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var apps []model.Application
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &apps))
	require.Len(t, apps, 2)
	byID := map[uint]model.Application{}
	for _, a := range apps {
		byID[a.ID] = a
	}
	require.NotNil(t, byID[1].RetentionCount)
	assert.Equal(t, 3, *byID[1].RetentionCount)
	assert.Nil(t, byID[2].RetentionCount)
	assert.Nil(t, byID[2].RetentionMaxBytes)

	// Every live notification corresponds to a created message (the five
	// app-A sends); cleanup deletions themselves are never pushed.
	require.Len(t, notifier.messages, 10)
}

// TestRetentionAPI_CreateAppWithBytePolicyAndPrune verifies the byte quota is
// configurable at creation and enforced on the write path.
func TestRetentionAPI_CreateAppWithBytePolicyAndPrune(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1)
	appAPI := &ApplicationAPI{DB: db}
	msgAPI := &MessageAPI{DB: db, Notifier: &retentionNotifier{}}

	rec := createApplicationViaAPI(t, appAPI, 1,
		`{"name":"byte-app","retentionMaxBytes":15}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var created model.Application
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.NotNil(t, created.RetentionMaxBytes)
	assert.Equal(t, int64(15), *created.RetentionMaxBytes)

	app, err := db.GetApplicationByID(created.ID)
	require.NoError(t, err)

	// Four 5-byte bodies against a 15-byte quota: after the fourth write the
	// oldest row is removed; five writes leave exactly ids 3,4,5 (15 bytes).
	for i := 0; i < 5; i++ {
		rec := postMessageAsApp(t, msgAPI, app, `{"message":"12345"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	paged := getAppMessagesPage(t, msgAPI, 1, app.ID, "?limit=100")
	assert.Equal(t, []uint{5, 4, 3}, messageIDs(paged))

	var totalBytes int64
	for _, m := range paged.Messages {
		totalBytes += int64(len(m.Message))
	}
	assert.LessOrEqual(t, totalBytes, int64(15))
}

// TestRetentionAPI_PolicyTighteningPrunesExistingHistory verifies lowering the
// limit on an application that already has history cleans the excess immediately
// through the update handler.
func TestRetentionAPI_PolicyTighteningPrunesExistingHistory(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1)
	app := db.User(1).NewAppWithToken(1, "token-a")
	for i := uint(1); i <= 5; i++ {
		// Fixed-length rows created directly; the app has no policy yet.
		require.NoError(t, db.CreateMessage(&model.Message{
			ID: i, ApplicationID: app.ID, Message: "fixed-length",
		}))
	}

	appAPI := &ApplicationAPI{DB: db}
	rec := putApplicationPolicy(t, appAPI, 1, app.ID,
		`{"name":"app","defaultPriority":0,"retentionCount":2}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	msgAPI := &MessageAPI{DB: db, Notifier: &retentionNotifier{}}
	paged := getAppMessagesPage(t, msgAPI, 1, app.ID, "?limit=100")
	assert.Equal(t, []uint{5, 4}, messageIDs(paged))
}

// TestRetentionAPI_InvalidPolicyRejected checks validation of policy values.
func TestRetentionAPI_InvalidPolicyRejected(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1)
	db.User(1).NewAppWithToken(1, "token-a")
	appAPI := &ApplicationAPI{DB: db}

	rec := putApplicationPolicy(t, appAPI, 1, 1,
		`{"name":"app","retentionCount":0}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = putApplicationPolicy(t, appAPI, 1, 1,
		`{"name":"app","retentionMaxBytes":-10}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec = createApplicationViaAPI(t, appAPI, 1,
		`{"name":"bad","retentionCount":"not-a-number"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// The rejected updates did not persist any policy.
	app, err := db.GetApplicationByID(1)
	require.NoError(t, err)
	assert.Nil(t, app.RetentionCount)
	assert.Nil(t, app.RetentionMaxBytes)
}

// TestCreateMessage_DoesNotNotifyMessageThatRetentionRemoved proves the live
// stream boundary: if a policy removes the just-created row (a byte quota
// smaller than the message body), no stream notification is emitted.
func TestCreateMessage_DoesNotNotifyMessageThatRetentionRemoved(t *testing.T) {
	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1)
	app := db.User(1).NewAppWithToken(1, "token-a")
	app.RetentionMaxBytes = int64PtrAPI(5)
	require.NoError(t, db.UpdateApplication(app))

	notifier := &retentionNotifier{}
	msgAPI := &MessageAPI{DB: db, Notifier: notifier}
	created, err := msgAPI.createMessage(app, &model.CreateMessage{
		Message: "this-body-is-longer-than-the-byte-quota",
	})
	require.NoError(t, err)
	require.NotNil(t, created)

	stored, err := db.GetMessageByID(created.ID)
	require.NoError(t, err)
	assert.Nil(t, stored, "oversized message is removed by the byte policy")
	assert.Empty(t, notifier.messages, "pruned message must not reach the stream")
}

func int64PtrAPI(v int64) *int64 { return &v }

// wsCollectReader decodes websocket JSON messages into a channel.
func wsCollectReader(t *testing.T, conn *websocket.Conn) <-chan model.MessageExternal {
	t.Helper()
	ch := make(chan model.MessageExternal, 32)
	go func() {
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg model.MessageExternal
			if json.Unmarshal(payload, &msg) == nil {
				ch <- msg
			}
		}
	}()
	return ch
}

func dialRetentionWS(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn
}

// TestRetentionAPI_StreamOnlyDeliversLiveSurvivors wires the real websocket
// stream API to the message API. A connected client receives the five live
// messages as they are sent; a connection opened after cleanup receives no
// historical replay, so cleaned messages can never appear on the stream.
func TestRetentionAPI_StreamOnlyDeliversLiveSurvivors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	streamAPI := stream.New(100*time.Millisecond, time.Second, nil)
	t.Cleanup(streamAPI.Close)

	r := gin.New()
	r.GET("/stream", func(ctx *gin.Context) {
		auth.RegisterClient(ctx, &model.Client{UserID: 1, Token: "stream-token"})
		streamAPI.Handle(ctx)
	})
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/stream"

	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1)
	app := db.User(1).NewAppWithToken(1, "token-a")
	app.RetentionCount = intPtr(3)
	require.NoError(t, db.UpdateApplication(app))

	msgAPI := &MessageAPI{DB: db, Notifier: streamAPI}

	first := dialRetentionWS(t, wsURL)
	firstCh := wsCollectReader(t, first)

	// Wait until the stream registry knows the connection.
	require.Eventually(t, func() bool {
		for _, token := range streamAPI.CollectConnectedClientTokens() {
			if token == "stream-token" {
				return true
			}
		}
		return false
	}, 2*time.Second, 20*time.Millisecond)

	// Five sends under a count-3 policy: ids 1,2 are cleaned after ids 4,5.
	for i := 1; i <= 5; i++ {
		_, err := msgAPI.createMessage(app, &model.CreateMessage{
			Message: fmt.Sprintf("stream-msg-%d", i),
		})
		require.NoError(t, err)
	}

	receivedIDs := make([]uint, 0, 5)
	for i := 0; i < 5; i++ {
		select {
		case msg := <-firstCh:
			receivedIDs = append(receivedIDs, msg.ID)
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for stream message %d; received %v", i+1, receivedIDs)
		}
	}
	assert.Equal(t, []uint{1, 2, 3, 4, 5}, receivedIDs, "live stream delivers each new message once")

	// A brand-new connection after cleanup must not receive history replay.
	second := dialRetentionWS(t, wsURL)
	secondCh := wsCollectReader(t, second)
	select {
	case msg := <-secondCh:
		t.Fatalf("new stream connection must not replay history, got id %d", msg.ID)
	case <-time.After(300 * time.Millisecond):
		// expected: no historical messages
	}

	// The database and the list API agree on the retained tail.
	paged := getAppMessagesPage(t, msgAPI, 1, app.ID, "?limit=100")
	assert.Equal(t, []uint{5, 4, 3}, messageIDs(paged))
}
