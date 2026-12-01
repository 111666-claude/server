package stream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/fortytw2/leaktest"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	gotifyapi "github.com/gotify/server/v3/api"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailureOnNormalHttpRequest(t *testing.T) {
	mode.Set(mode.TestDev)

	defer leaktest.Check(t)()

	server, api := bootTestServer(staticUserID())
	defer server.Close()
	defer api.Close()

	resp, err := http.Get(server.URL)
	assert.Nil(t, err)
	assert.Equal(t, 400, resp.StatusCode)
	resp.Body.Close()
}

func TestWriteMessageFails(t *testing.T) {
	mode.Set(mode.TestDev)
	oldWrite := writeJSON
	// try emulate an write error, mostly this should kill the ReadMessage goroutine first but you'll never know.
	writeJSON = func(conn *websocket.Conn, v any) error {
		return errors.New("asd")
	}
	defer func() {
		writeJSON = oldWrite
	}()
	defer leaktest.Check(t)()

	server, api := bootTestServer(func(context *gin.Context) {
		auth.RegisterClient(context, &model.Client{UserID: 1})
	})
	defer server.Close()
	defer api.Close()

	wsURL := wsURL(server.URL)
	user := testClient(t, wsURL)

	waitForConnectedClients(api, 1)

	clients := clients(api, 1)
	assert.NotEmpty(t, clients)

	api.Notify(1, &model.MessageExternal{Message: "HI"})
	user.expectNoMessage()
}

func TestWritePingFails(t *testing.T) {
	mode.Set(mode.TestDev)
	oldPing := ping
	// try emulate an write error, mostly this should kill the ReadMessage gorouting first but you'll never know.
	ping = func(conn *websocket.Conn) error {
		return errors.New("asd")
	}
	defer func() {
		ping = oldPing
	}()

	defer leaktest.CheckTimeout(t, 10*time.Second)()

	server, api := bootTestServer(staticUserID())
	defer api.Close()
	defer server.Close()

	wsURL := wsURL(server.URL)
	user := testClient(t, wsURL)
	defer user.conn.Close()

	waitForConnectedClients(api, 1)

	clients := clients(api, 1)

	assert.NotEmpty(t, clients)

	time.Sleep(api.pingPeriod + (50 * time.Millisecond)) // waiting for ping

	api.Notify(1, &model.MessageExternal{Message: "HI"})
	user.expectNoMessage()
}

func TestNotifyDoesNotPanicWhenClientIsClosed(t *testing.T) {
	mode.Set(mode.TestDev)
	defer leaktest.Check(t)()

	server, api := bootTestServer(staticUserID())
	defer server.Close()
	defer api.Close()

	ws, _, err := websocket.DefaultDialer.Dial(wsURL(server.URL), nil)
	assert.Nil(t, err)
	defer ws.Close()

	waitForConnectedClients(api, 1)

	clients(api, 1)[0].Close()
	api.Notify(1, &model.MessageExternal{Message: "after close"})
}

func TestPing(t *testing.T) {
	mode.Set(mode.TestDev)

	server, api := bootTestServer(staticUserID())
	defer server.Close()
	defer api.Close()

	wsURL := wsURL(server.URL)

	user := createClient(t, wsURL)
	defer user.conn.Close()

	ping := make(chan bool)
	oldPingHandler := user.conn.PingHandler()
	user.conn.SetPingHandler(func(appData string) error {
		err := oldPingHandler(appData)
		ping <- true
		return err
	})

	startReading(user)

	expectNoMessage(user)

	select {
	case <-time.After(2 * time.Second):
		assert.Fail(t, "Expected ping but there was one :(")
	case <-ping:
		// expected
	}

	expectNoMessage(user)
	api.Notify(1, &model.MessageExternal{Message: "HI"})
	user.expectMessage(&model.MessageExternal{Message: "HI"})
}

func TestCloseClientOnNotReading(t *testing.T) {
	mode.Set(mode.TestDev)

	server, api := bootTestServer(staticUserID())
	defer server.Close()
	defer api.Close()

	wsURL := wsURL(server.URL)

	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	assert.Nil(t, err)
	defer ws.Close()

	waitForConnectedClients(api, 1)

	assert.NotEmpty(t, clients(api, 1))

	time.Sleep(api.pingPeriod + api.pongTimeout)

	assert.Empty(t, clients(api, 1))
}

func TestMessageDirectlyAfterConnect(t *testing.T) {
	mode.Set(mode.Prod)
	defer leaktest.Check(t)()
	server, api := bootTestServer(staticUserID())
	defer server.Close()
	defer api.Close()

	wsURL := wsURL(server.URL)

	user := testClient(t, wsURL)
	defer user.conn.Close()

	waitForConnectedClients(api, 1)

	api.Notify(1, &model.MessageExternal{Message: "msg"})
	user.expectMessage(&model.MessageExternal{Message: "msg"})
}

func TestDeleteClientShouldCloseConnection(t *testing.T) {
	mode.Set(mode.Prod)
	defer leaktest.Check(t)()
	server, api := bootTestServer(staticUserID())
	defer server.Close()
	defer api.Close()

	wsURL := wsURL(server.URL)

	user := testClient(t, wsURL)
	defer user.conn.Close()

	waitForConnectedClients(api, 1)

	api.Notify(1, &model.MessageExternal{Message: "msg"})
	user.expectMessage(&model.MessageExternal{Message: "msg"})

	api.NotifyDeletedClient(1, "customtoken")

	api.Notify(1, &model.MessageExternal{Message: "msg"})
	user.expectNoMessage()
}

func TestDeleteMultipleClients(t *testing.T) {
	mode.Set(mode.TestDev)

	defer leaktest.Check(t)()
	userIDs := []uint{1, 1, 1, 1, 2, 2, 3}
	tokens := []string{"1-1", "1-2", "1-2", "1-3", "2-1", "2-2", "3"}
	i := 0
	server, api := bootTestServer(func(context *gin.Context) {
		auth.RegisterClient(context, &model.Client{UserID: userIDs[i], Token: tokens[i]})
		i++
	})
	defer server.Close()

	wsURL := wsURL(server.URL)

	userOneIPhone := testClient(t, wsURL)
	defer userOneIPhone.conn.Close()
	userOneAndroid := testClient(t, wsURL)
	defer userOneAndroid.conn.Close()
	userOneBrowser := testClient(t, wsURL)
	defer userOneBrowser.conn.Close()
	userOneOther := testClient(t, wsURL)
	defer userOneOther.conn.Close()
	userOne := []*testingClient{userOneAndroid, userOneBrowser, userOneIPhone, userOneOther}

	userTwoBrowser := testClient(t, wsURL)
	defer userTwoBrowser.conn.Close()
	userTwoAndroid := testClient(t, wsURL)
	defer userTwoAndroid.conn.Close()
	userTwo := []*testingClient{userTwoAndroid, userTwoBrowser}

	userThreeAndroid := testClient(t, wsURL)
	defer userThreeAndroid.conn.Close()
	userThree := []*testingClient{userThreeAndroid}

	waitForConnectedClients(api, len(userOne)+len(userTwo)+len(userThree))

	api.Notify(1, &model.MessageExternal{ID: 4, Message: "there"})
	expectMessage(&model.MessageExternal{ID: 4, Message: "there"}, userOne...)
	expectNoMessage(userTwo...)
	expectNoMessage(userThree...)

	api.NotifyDeletedClient(1, "1-2")

	api.Notify(1, &model.MessageExternal{ID: 2, Message: "there"})
	expectMessage(&model.MessageExternal{ID: 2, Message: "there"}, userOneIPhone, userOneOther)
	expectNoMessage(userOneBrowser, userOneAndroid)
	expectNoMessage(userThree...)
	expectNoMessage(userTwo...)

	api.Notify(2, &model.MessageExternal{ID: 2, Message: "there"})
	expectNoMessage(userOne...)
	expectMessage(&model.MessageExternal{ID: 2, Message: "there"}, userTwo...)
	expectNoMessage(userThree...)

	api.Notify(3, &model.MessageExternal{ID: 5, Message: "there"})
	expectNoMessage(userOne...)
	expectNoMessage(userTwo...)
	expectMessage(&model.MessageExternal{ID: 5, Message: "there"}, userThree...)

	api.Close()
}

func TestDeleteUser(t *testing.T) {
	mode.Set(mode.TestDev)

	defer leaktest.Check(t)()
	userIDs := []uint{1, 1, 1, 1, 2, 2, 3}
	tokens := []string{"1-1", "1-2", "1-2", "1-3", "2-1", "2-2", "3"}
	i := 0
	server, api := bootTestServer(func(context *gin.Context) {
		auth.RegisterClient(context, &model.Client{UserID: userIDs[i], Token: tokens[i]})
		i++
	})
	defer server.Close()

	wsURL := wsURL(server.URL)

	userOneIPhone := testClient(t, wsURL)
	defer userOneIPhone.conn.Close()
	userOneAndroid := testClient(t, wsURL)
	defer userOneAndroid.conn.Close()
	userOneBrowser := testClient(t, wsURL)
	defer userOneBrowser.conn.Close()
	userOneOther := testClient(t, wsURL)
	defer userOneOther.conn.Close()
	userOne := []*testingClient{userOneAndroid, userOneBrowser, userOneIPhone, userOneOther}

	userTwoBrowser := testClient(t, wsURL)
	defer userTwoBrowser.conn.Close()
	userTwoAndroid := testClient(t, wsURL)
	defer userTwoAndroid.conn.Close()
	userTwo := []*testingClient{userTwoAndroid, userTwoBrowser}

	userThreeAndroid := testClient(t, wsURL)
	defer userThreeAndroid.conn.Close()
	userThree := []*testingClient{userThreeAndroid}

	waitForConnectedClients(api, len(userOne)+len(userTwo)+len(userThree))

	api.Notify(1, &model.MessageExternal{ID: 4, Message: "there"})
	expectMessage(&model.MessageExternal{ID: 4, Message: "there"}, userOne...)
	expectNoMessage(userTwo...)
	expectNoMessage(userThree...)

	api.NotifyDeletedUser(1)

	api.Notify(1, &model.MessageExternal{ID: 2, Message: "there"})
	expectNoMessage(userOne...)
	expectNoMessage(userThree...)
	expectNoMessage(userTwo...)

	api.Notify(2, &model.MessageExternal{ID: 2, Message: "there"})
	expectNoMessage(userOne...)
	expectMessage(&model.MessageExternal{ID: 2, Message: "there"}, userTwo...)
	expectNoMessage(userThree...)

	api.Notify(3, &model.MessageExternal{ID: 5, Message: "there"})
	expectNoMessage(userOne...)
	expectNoMessage(userTwo...)
	expectMessage(&model.MessageExternal{ID: 5, Message: "there"}, userThree...)

	api.Close()
}

func TestCollectConnectedClientTokens(t *testing.T) {
	mode.Set(mode.TestDev)

	defer leaktest.Check(t)()
	userIDs := []uint{1, 1, 1, 2, 2}
	tokens := []string{"1-1", "1-2", "1-2", "2-1", "2-2"}
	i := 0
	server, api := bootTestServer(func(context *gin.Context) {
		auth.RegisterClient(context, &model.Client{UserID: userIDs[i], Token: tokens[i]})
		i++
	})
	defer server.Close()

	wsURL := wsURL(server.URL)
	userOneConnOne := testClient(t, wsURL)
	defer userOneConnOne.conn.Close()
	userOneConnTwo := testClient(t, wsURL)
	defer userOneConnTwo.conn.Close()
	userOneConnThree := testClient(t, wsURL)
	defer userOneConnThree.conn.Close()
	waitForConnectedClients(api, 3)

	ret := api.CollectConnectedClientTokens()
	sort.Strings(ret)
	assert.Equal(t, []string{"1-1", "1-2"}, ret)

	userTwoConnOne := testClient(t, wsURL)
	defer userTwoConnOne.conn.Close()
	userTwoConnTwo := testClient(t, wsURL)
	defer userTwoConnTwo.conn.Close()
	waitForConnectedClients(api, 5)

	ret = api.CollectConnectedClientTokens()
	sort.Strings(ret)
	assert.Equal(t, []string{"1-1", "1-2", "2-1", "2-2"}, ret)
}

func TestMultipleClients(t *testing.T) {
	mode.Set(mode.TestDev)

	defer leaktest.Check(t)()
	userIDs := []uint{1, 1, 1, 2, 2, 3}
	i := 0
	server, api := bootTestServer(func(context *gin.Context) {
		auth.RegisterClient(context, &model.Client{UserID: userIDs[i], Token: "t" + fmt.Sprint(userIDs[i])})
		i++
	})
	defer server.Close()

	wsURL := wsURL(server.URL)

	userOneIPhone := testClient(t, wsURL)
	defer userOneIPhone.conn.Close()
	userOneAndroid := testClient(t, wsURL)
	defer userOneAndroid.conn.Close()
	userOneBrowser := testClient(t, wsURL)
	defer userOneBrowser.conn.Close()
	userOne := []*testingClient{userOneAndroid, userOneBrowser, userOneIPhone}

	userTwoBrowser := testClient(t, wsURL)
	defer userTwoBrowser.conn.Close()
	userTwoAndroid := testClient(t, wsURL)
	defer userTwoAndroid.conn.Close()
	userTwo := []*testingClient{userTwoAndroid, userTwoBrowser}

	userThreeAndroid := testClient(t, wsURL)
	defer userThreeAndroid.conn.Close()
	userThree := []*testingClient{userThreeAndroid}

	waitForConnectedClients(api, len(userOne)+len(userTwo)+len(userThree))

	// there should not be messages at the beginning
	expectNoMessage(userOne...)
	expectNoMessage(userTwo...)
	expectNoMessage(userThree...)

	api.Notify(1, &model.MessageExternal{ID: 1, Message: "hello"})
	time.Sleep(500 * time.Millisecond)
	expectMessage(&model.MessageExternal{ID: 1, Message: "hello"}, userOne...)
	expectNoMessage(userTwo...)
	expectNoMessage(userThree...)

	api.Notify(2, &model.MessageExternal{ID: 2, Message: "there"})
	expectNoMessage(userOne...)
	expectMessage(&model.MessageExternal{ID: 2, Message: "there"}, userTwo...)
	expectNoMessage(userThree...)

	userOneIPhone.conn.Close()

	expectNoMessage(userOne...)
	expectNoMessage(userTwo...)
	expectNoMessage(userThree...)

	api.Notify(1, &model.MessageExternal{ID: 3, Message: "how"})
	expectMessage(&model.MessageExternal{ID: 3, Message: "how"}, userOneAndroid, userOneBrowser)
	expectNoMessage(userOneIPhone)
	expectNoMessage(userTwo...)
	expectNoMessage(userThree...)

	api.Notify(2, &model.MessageExternal{ID: 4, Message: "are"})

	expectNoMessage(userOne...)
	expectMessage(&model.MessageExternal{ID: 4, Message: "are"}, userTwo...)
	expectNoMessage(userThree...)

	api.Close()

	api.Notify(2, &model.MessageExternal{ID: 5, Message: "you"})

	expectNoMessage(userOne...)
	expectNoMessage(userTwo...)
	expectNoMessage(userThree...)
}

func TestSubscriptionFiltersMessagesByApplication(t *testing.T) {
	mode.Set(mode.TestDev)
	defer leaktest.Check(t)()

	db := testdb.NewDB(t)
	defer db.Close()
	userOne := db.User(1)
	userOne.App(1)
	userOne.NewAppWithToken(2, "app2")
	userOne.NewAppWithToken(3, "app3")

	server, api := bootTestServerWithDB(staticUserID(), db)
	defer server.Close()
	defer api.Close()

	all := testClient(t, wsURL(server.URL))
	defer all.conn.Close()
	one := testClient(t, wsURLWithApps(server.URL, 1))
	defer one.conn.Close()
	two := testClient(t, wsURLWithApps(server.URL, 2))
	defer two.conn.Close()
	both := testClient(t, wsURLWithApps(server.URL, 1, 2))
	defer both.conn.Close()

	waitForConnectedClients(api, 4)

	api.Notify(1, &model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"})
	expectMessage(&model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"}, all, one, both)
	expectNoMessage(two)

	api.Notify(1, &model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"})
	expectMessage(&model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"}, all, two, both)
	expectNoMessage(one)

	// A message from another application of the same user must not leak to a
	// subscription which does not name it.
	api.Notify(1, &model.MessageExternal{ID: 3, ApplicationID: 3, Message: "other"})
	expectMessage(&model.MessageExternal{ID: 3, ApplicationID: 3, Message: "other"}, all)
	expectNoMessage(one, two, both)
}

func TestSubscriptionDefaultStreamsAllApplications(t *testing.T) {
	mode.Set(mode.TestDev)
	defer leaktest.Check(t)()

	db := testdb.NewDB(t)
	defer db.Close()
	userOne := db.User(1)
	userOne.App(1)
	userOne.NewAppWithToken(2, "app2")

	server, api := bootTestServerWithDB(staticUserID(), db)
	defer server.Close()
	defer api.Close()

	// Neither an absent nor an explicitly empty filter may restrict the stream.
	absent := testClient(t, wsURL(server.URL))
	defer absent.conn.Close()
	empty := testClient(t, wsURL(server.URL)+"?apps=")
	defer empty.conn.Close()

	waitForConnectedClients(api, 2)

	api.Notify(1, &model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"})
	expectMessage(&model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"}, absent, empty)

	api.Notify(1, &model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"})
	expectMessage(&model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"}, absent, empty)
}

func TestSubscriptionRejectsUnknownAndForeignApplications(t *testing.T) {
	mode.Set(mode.TestDev)

	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1).App(1)
	db.User(2).App(2)

	server, api := bootTestServerWithDB(staticUserID(), db)
	defer server.Close()
	defer api.Close()

	cases := []struct {
		name string
		url  string
	}{
		{"nonexistent", wsURLWithApps(server.URL, 999)},
		{"foreign", wsURLWithApps(server.URL, 2)},
		{"mixed valid and foreign", wsURL(server.URL) + "?apps=1,2"},
		{"invalid", wsURL(server.URL) + "?apps=abc"},
		{"zero", wsURLWithApps(server.URL, 0)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, resp, err := websocket.DefaultDialer.Dial(tc.url, nil)
			if conn != nil {
				conn.Close()
			}
			assert.Error(t, err, "the upgrade must be rejected before the websocket is established")
			require.NotNil(t, resp)
			expected := http.StatusNotFound
			if tc.name == "invalid" || tc.name == "zero" {
				expected = http.StatusBadRequest
			}
			assert.Equal(t, expected, resp.StatusCode)
		})
	}

	// A rejected subscription must not register a client.
	assert.Equal(t, 0, countClients(api))
}

func TestSubscriptionClosesConnectionWhenApplicationIsDeleted(t *testing.T) {
	mode.Set(mode.Prod)
	defer leaktest.Check(t)()

	db := testdb.NewDB(t)
	defer db.Close()
	userOne := db.User(1)
	userOne.App(1)
	userOne.NewAppWithToken(2, "app2")

	server, api := bootTestServerWithDB(staticUserID(), db)
	defer server.Close()
	defer api.Close()

	all := testClient(t, wsURL(server.URL))
	defer all.conn.Close()
	one := testClient(t, wsURLWithApps(server.URL, 1))
	defer one.conn.Close()
	two := testClient(t, wsURLWithApps(server.URL, 2))
	defer two.conn.Close()

	waitForConnectedClients(api, 3)

	api.NotifyDeletedApplication(1, 1)

	// The subscriber of the deleted application must not receive anything
	// anymore, while the remaining clients stay connected.
	api.Notify(1, &model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"})
	expectNoMessage(one)
	expectMessage(&model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"}, all)

	api.Notify(1, &model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"})
	expectMessage(&model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"}, all, two)

	// The closed subscription must be removed from the bookkeeping.
	assert.Eventually(t, func() bool { return countClients(api) == 2 }, time.Second, 10*time.Millisecond)
}

func TestSubscriptionRejectsApplicationAfterTokenDeletion(t *testing.T) {
	mode.Set(mode.TestDev)

	db := testdb.NewDB(t)
	defer db.Close()
	db.User(1).Client(1).App(1)

	authentication := auth.Auth{DB: db, LocalAuthEnabled: true}
	api := New(500*time.Millisecond, 500*time.Millisecond, []string{}, db)
	defer api.Close()

	router := gin.New()
	router.Use(authentication.RequireClient)
	router.GET("/", api.Handle)
	server := httptest.NewServer(router)
	defer server.Close()

	// A valid token can connect.
	validURL := wsURL(server.URL) + "?apps=1&token=client1"
	conn, _, err := websocket.DefaultDialer.Dial(validURL, nil)
	require.NoError(t, err)
	conn.Close()
	waitForConnectedClients(api, 1)

	// Removing the client invalidates the token for new connections.
	require.NoError(t, db.DeleteClientByID(1))
	header := http.Header{"X-Gotify-Key": []string{"client1"}}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL(server.URL)+"?apps=1", header)
	if conn != nil {
		conn.Close()
	}
	assert.Error(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

func TestSubscriptionStopsWhenApplicationIsDeleted(t *testing.T) {
	mode.Set(mode.Prod)
	defer leaktest.Check(t)()

	db := testdb.NewDB(t)
	defer db.Close()
	userOne := db.User(1)
	userOne.App(1)
	userOne.NewAppWithToken(2, "app2")

	server, api := bootTestServerWithDB(staticUserID(), db)
	defer server.Close()
	defer api.Close()

	one := testClient(t, wsURLWithApps(server.URL, 1))
	defer one.conn.Close()
	two := testClient(t, wsURLWithApps(server.URL, 2))
	defer two.conn.Close()
	both := testClient(t, wsURLWithApps(server.URL, 1, 2))
	defer both.conn.Close()
	all := testClient(t, wsURL(server.URL))
	defer all.conn.Close()

	waitForConnectedClients(api, 4)

	// The application is deleted through the API, which notifies the stream.
	applicationAPI := &gotifyapi.ApplicationAPI{
		DB:            db,
		ImageDir:      t.TempDir() + "/",
		NotifyDeleted: api.NotifyDeletedApplication,
	}
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest("DELETE", "/application/1", nil)
	ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	auth.RegisterUser(ctx, &model.User{ID: 1})
	applicationAPI.DeleteApplication(ctx)
	require.Equal(t, 200, recorder.Code)

	// Subscriptions naming the deleted application must not receive anything
	// anymore, while subscriptions of other applications stay connected.
	api.Notify(1, &model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"})
	expectNoMessage(one, both)
	expectMessage(&model.MessageExternal{ID: 1, ApplicationID: 1, Message: "one"}, all)

	// Wait until the removed client is cleaned up, then make sure no remaining
	// subscription references the deleted application.
	assert.Eventually(t, func() bool { return countClients(api) == 3 }, time.Second, 10*time.Millisecond)

	// A subscription that covered other applications continues to work.
	api.Notify(1, &model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"})
	expectMessage(&model.MessageExternal{ID: 2, ApplicationID: 2, Message: "two"}, all, two, both)
}

func Test_sameOrigin_returnsTrue(t *testing.T) {
	mode.Set(mode.Prod)
	req := httptest.NewRequest("GET", "http://example.com/stream", nil)
	req.Header.Set("Origin", "http://example.com")
	actual := isAllowedOrigin(req, nil)
	assert.True(t, actual)
}

func Test_sameOrigin_returnsTrue_withCustomPort(t *testing.T) {
	mode.Set(mode.Prod)
	req := httptest.NewRequest("GET", "http://example.com:8080/stream", nil)
	req.Header.Set("Origin", "http://example.com:8080")
	actual := isAllowedOrigin(req, nil)
	assert.True(t, actual)
}

func Test_isAllowedOrigin_withoutAllowedOrigins_failsWhenNotSameOrigin(t *testing.T) {
	mode.Set(mode.Prod)
	req := httptest.NewRequest("GET", "http://example.com/stream", nil)
	req.Header.Set("Origin", "http://gorify.example.com")
	actual := isAllowedOrigin(req, nil)
	assert.False(t, actual)
}

func Test_isAllowedOriginMatching(t *testing.T) {
	mode.Set(mode.Prod)
	compiledAllowedOrigins := config.CompileAllowedOrigins([]string{"gotify\\.net|push\\.gotify\\.net", "other\\.gotify\\.net"})

	req := httptest.NewRequest("GET", "http://example.me/stream", nil)
	req.Header.Set("Origin", "http://gotify.net")
	assert.True(t, isAllowedOrigin(req, compiledAllowedOrigins))

	req.Header.Set("Origin", "http://push.gotify.net")
	assert.True(t, isAllowedOrigin(req, compiledAllowedOrigins))

	req.Header.Set("Origin", "http://other.gotify.net")
	assert.True(t, isAllowedOrigin(req, compiledAllowedOrigins))

	req.Header.Set("Origin", "http://gotify.net.evil.net")
	assert.False(t, isAllowedOrigin(req, compiledAllowedOrigins))

	req.Header.Set("Origin", "http://evil-gotify.net")
	assert.False(t, isAllowedOrigin(req, compiledAllowedOrigins))
}

func Test_emptyOrigin_returnsTrue(t *testing.T) {
	mode.Set(mode.Prod)
	req := httptest.NewRequest("GET", "http://example.com/stream", nil)
	actual := isAllowedOrigin(req, nil)
	assert.True(t, actual)
}

func Test_otherOrigin_returnsFalse(t *testing.T) {
	mode.Set(mode.Prod)
	req := httptest.NewRequest("GET", "http://example.com/stream", nil)
	req.Header.Set("Origin", "http://otherexample.de")
	actual := isAllowedOrigin(req, nil)
	assert.False(t, actual)
}

func Test_invalidOrigin_returnsFalse(t *testing.T) {
	mode.Set(mode.Prod)
	req := httptest.NewRequest("GET", "http://example.com/stream", nil)
	req.Header.Set("Origin", "http\\://otherexample.de")
	actual := isAllowedOrigin(req, nil)
	assert.False(t, actual)
}

func clients(api *API, user uint) []*client {
	api.lock.RLock()
	defer api.lock.RUnlock()

	return api.clients[user]
}

func countClients(a *API) int {
	a.lock.RLock()
	defer a.lock.RUnlock()

	var i int
	for _, clients := range a.clients {
		i += len(clients)
	}
	return i
}

func testClient(t *testing.T, url string) *testingClient {
	client := createClient(t, url)
	startReading(client)
	return client
}

func startReading(client *testingClient) {
	go func() {
		for {
			_, payload, err := client.conn.ReadMessage()
			if err != nil {
				return
			}

			actual := &model.MessageExternal{}
			json.NewDecoder(bytes.NewBuffer(payload)).Decode(actual)
			client.readMessage <- *actual
		}
	}()
}

func createClient(t *testing.T, url string) *testingClient {
	ws, _, err := websocket.DefaultDialer.Dial(url, nil)
	assert.Nil(t, err)

	readMessages := make(chan model.MessageExternal)

	return &testingClient{conn: ws, readMessage: readMessages, t: t}
}

type testingClient struct {
	conn        *websocket.Conn
	readMessage chan model.MessageExternal
	t           *testing.T
}

func (c *testingClient) expectMessage(expected *model.MessageExternal) {
	select {
	case <-time.After(50 * time.Millisecond):
		assert.Fail(c.t, "Expected message but none was send :(")
	case actual := <-c.readMessage:
		assert.Equal(c.t, *expected, actual)
	}
}

func expectMessage(expected *model.MessageExternal, clients ...*testingClient) {
	for _, client := range clients {
		client.expectMessage(expected)
	}
}

func expectNoMessage(clients ...*testingClient) {
	for _, client := range clients {
		client.expectNoMessage()
	}
}

func (c *testingClient) expectNoMessage() {
	select {
	case <-time.After(50 * time.Millisecond):
		// no message == as expected
	case msg := <-c.readMessage:
		assert.Fail(c.t, "Expected NO message but there was one :(", fmt.Sprint(msg))
	}
}

func bootTestServer(handlerFunc gin.HandlerFunc) (*httptest.Server, *API) {
	return bootTestServerWithDB(handlerFunc, nil)
}

func bootTestServerWithDB(handlerFunc gin.HandlerFunc, db ApplicationDatabase) (*httptest.Server, *API) {
	r := gin.New()
	r.Use(handlerFunc)
	// ping every 500 ms, and the client has 500 ms to respond
	api := New(500*time.Millisecond, 500*time.Millisecond, []string{}, db)

	r.GET("/", api.Handle)
	server := httptest.NewServer(r)
	return server, api
}

func wsURL(httpURL string) string {
	return "ws" + strings.TrimPrefix(httpURL, "http")
}

func wsURLWithApps(httpURL string, apps ...uint) string {
	url := wsURL(httpURL)
	if len(apps) == 0 {
		return url
	}
	values := make([]string, len(apps))
	for i, app := range apps {
		values[i] = fmt.Sprint(app)
	}
	return url + "?apps=" + strings.Join(values, ",")
}

func staticUserID() gin.HandlerFunc {
	return func(context *gin.Context) {
		auth.RegisterClient(context, &model.Client{UserID: 1, Token: "customtoken"})
	}
}

func waitForConnectedClients(api *API, count int) {
	for range 10 {
		if countClients(api) == count {
			// ok
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
