package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ttlTestBase is the fixed server clock used for API-level expiry tests.
// Both the API clock seam (api.timeNow, used for Date/ExpiresAt on creation)
// and the database clock (testdb.Now, used by the read predicates) are
// pinned to it so boundary behavior is deterministic.
var ttlTestBase = time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)

func pinTTLClock(t *testing.T) func() {
	t.Helper()
	oldAPITime := timeNow
	timeNow = func() time.Time { return ttlTestBase }
	oldDBTime := testdb.Now
	testdb.Now = ttlTestBase
	return func() {
		timeNow = oldAPITime
		testdb.Now = oldDBTime
	}
}

// Test_CreateMessage_WithTTL stores the derived expiry, returns it in the
// response and forwards it (additively) through the WebSocket notifier.
func (s *MessageSuite) Test_CreateMessage_WithTTL() {
	restoreClock := pinTTLClock(s.T())
	defer restoreClock()

	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(7, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message",
		strings.NewReader(`{"title":"temp-alert","message":"will expire","ttl":3600}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	require.Equal(s.T(), 200, s.recorder.Code, "body: %s", s.recorder.Body.String())

	var created model.MessageExternal
	require.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), &created))
	require.NotNil(s.T(), created.ExpiresAt)
	assert.Equal(s.T(), ttlTestBase.Add(3600*time.Second), *created.ExpiresAt)
	assert.Equal(s.T(), ttlTestBase, created.Date)

	stored, err := s.db.GetMessageByID(created.ID)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), stored.ExpiresAt)
	assert.Equal(s.T(), ttlTestBase.Add(3600*time.Second), *stored.ExpiresAt)
	assert.Equal(s.T(), "temp-alert", stored.Title)

	// The real-time push path receives the expiry-enriched payload.
	require.NotNil(s.T(), s.notifiedMessage)
	assert.Equal(s.T(), created.ID, s.notifiedMessage.ID)
	require.NotNil(s.T(), s.notifiedMessage.ExpiresAt)
	assert.Equal(s.T(), *created.ExpiresAt, *s.notifiedMessage.ExpiresAt)

	// The JSON representation exposes the absolute server expiry.
	assert.Contains(s.T(), s.recorder.Body.String(), `"expiresAt":"2024-06-01T13:00:00Z"`)
}

// Test_CreateMessage_TTL_OmittedKeepsPermanent verifies the default behavior:
// no ttl means no ExpiresAt anywhere and the JSON omits the field.
func (s *MessageSuite) Test_CreateMessage_TTL_OmittedKeepsPermanent() {
	restoreClock := pinTTLClock(s.T())
	defer restoreClock()

	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(7, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message",
		strings.NewReader(`{"title":"permanent","message":"forever"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	require.Equal(s.T(), 200, s.recorder.Code, "body: %s", s.recorder.Body.String())
	assert.NotContains(s.T(), s.recorder.Body.String(), "expiresAt")

	var created model.MessageExternal
	require.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), &created))
	assert.Nil(s.T(), created.ExpiresAt)

	stored, err := s.db.GetMessageByID(created.ID)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), stored.ExpiresAt)
	require.NotNil(s.T(), s.notifiedMessage)
	assert.Nil(s.T(), s.notifiedMessage.ExpiresAt)
}

// Test_CreateMessage_TTL_ZeroMeansPermanent verifies an explicit ttl of 0 is
// accepted and treated as permanent (mirroring the client expiry convention).
func (s *MessageSuite) Test_CreateMessage_TTL_ZeroMeansPermanent() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(7, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message",
		strings.NewReader(`{"message":"zero ttl","ttl":0}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code, "body: %s", s.recorder.Body.String())
	var created model.MessageExternal
	require.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), &created))
	assert.Nil(s.T(), created.ExpiresAt)
}

// Test_CreateMessage_WithTTL_QueryForm verifies ttl is accepted via the
// form/query binding path used by simple senders and shell scripts.
func (s *MessageSuite) Test_CreateMessage_WithTTL_QueryForm() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(2, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message?title=mytitle&message=mymessage&ttl=120", nil)
	s.ctx.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	s.a.CreateMessage(s.ctx)

	require.Equal(s.T(), 200, s.recorder.Code, "body: %s", s.recorder.Body.String())
	msgs, err := s.db.GetMessagesByApplication(2)
	require.NoError(s.T(), err)
	require.Len(s.T(), msgs, 1)
	require.NotNil(s.T(), msgs[0].ExpiresAt)
	assert.Equal(s.T(), 120*time.Second, msgs[0].ExpiresAt.Sub(msgs[0].Date))
	require.NotNil(s.T(), s.notifiedMessage.ExpiresAt)
	assert.Equal(s.T(), msgs[0].ID, s.notifiedMessage.ID)
}

// TestCreateMessageTTLValidation rejects invalid and over-limit TTL values
// with HTTP 400 and never persists a message or emits a notification.
func TestCreateMessageTTLValidation(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		target      string
		body        string
	}{
		{"json negative", "application/json", "/message", `{"message":"m","ttl":-1}`},
		{"json over max", "application/json", "/message", fmt.Sprintf(`{"message":"m","ttl":%d}`, model.MaxMessageTTLSeconds+1)},
		{"json not numeric", "application/json", "/message", `{"message":"m","ttl":"soon"}`},
		{"json fractional", "application/json", "/message", `{"message":"m","ttl":1.5}`},
		{"json huge overflow", "application/json", "/message", `{"message":"m","ttl":99999999999999999999}`},
		{"form negative", "application/x-www-form-urlencoded", "/message", "message=m&ttl=-5"},
		{
			"form over max", "application/x-www-form-urlencoded", "/message",
			fmt.Sprintf("message=m&ttl=%d", model.MaxMessageTTLSeconds+1),
		},
		{"form not numeric", "application/x-www-form-urlencoded", "/message", "message=m&ttl=abc"},
		{"query negative", "application/x-www-form-urlencoded", "/message?ttl=-10", "message=m"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode.Set(mode.TestDev)
			db := testdb.NewDB(t)
			defer db.Close()
			api := &MessageAPI{DB: db, Notifier: noopTTLNotifier{}}
			app := db.User(4).NewAppWithToken(7, "app-token")

			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest("POST", tc.target, strings.NewReader(tc.body))
			ctx.Request.Header.Set("Content-Type", tc.contentType)
			auth.RegisterApplication(ctx, app)

			api.CreateMessage(ctx)

			assert.Equal(t, 400, recorder.Code, "expected 400, body: %s", recorder.Body.String())
			msgs, err := db.GetMessagesByApplication(7)
			require.NoError(t, err)
			assert.Empty(t, msgs, "no message must be persisted for invalid ttl")
		})
	}
}

// TestCreateMessageTTLMaxAccepted verifies the upper bound itself is accepted
// (boundary of the validation range).
func TestCreateMessageTTLMaxAccepted(t *testing.T) {
	mode.Set(mode.TestDev)
	db := testdb.NewDB(t)
	defer db.Close()
	api := &MessageAPI{DB: db, Notifier: noopTTLNotifier{}}
	app := db.User(4).NewAppWithToken(7, "app-token")

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	body := fmt.Sprintf(`{"message":"m","ttl":%d}`, model.MaxMessageTTLSeconds)
	ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	auth.RegisterApplication(ctx, app)

	api.CreateMessage(ctx)

	assert.Equal(t, 200, recorder.Code, "body: %s", recorder.Body.String())
	msgs, err := db.GetMessagesByApplication(7)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.NotNil(t, msgs[0].ExpiresAt)
	assert.Equal(t, time.Duration(model.MaxMessageTTLSeconds)*time.Second, msgs[0].ExpiresAt.Sub(msgs[0].Date))
}

type noopTTLNotifier struct{}

func (noopTTLNotifier) Notify(uint, *model.MessageExternal) {}

// Test_GetMessages_ExpiryBoundaryViaAPI drives both list endpoints through the
// real handlers with the database clock pinned, asserting the exact boundary
// instant is hidden while a one-second-future deadline is returned.
func (s *MessageSuite) Test_GetMessages_ExpiryBoundaryViaAPI() {
	restoreClock := pinTTLClock(s.T())
	defer restoreClock()

	s.db.User(5).App(1)
	base := testdb.Now

	mk := func(name string, expiresAt time.Time) *model.Message {
		m := &model.Message{ApplicationID: 1, Message: name, Title: name, Date: base, ExpiresAt: &expiresAt}
		require.NoError(s.T(), s.db.CreateMessage(m))
		return m
	}
	future := mk("future", base.Add(time.Second))
	atBoundary := mk("boundary", base)
	past := mk("past", base.Add(-time.Second))
	perm := &model.Message{ApplicationID: 1, Message: "permanent", Title: "permanent", Date: base}
	require.NoError(s.T(), s.db.CreateMessage(perm))

	// User-wide endpoint.
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest("GET", "/message", nil)
	test.WithUser(ctx, 5)
	s.a.GetMessages(ctx)
	require.Equal(s.T(), 200, rec.Code)
	var paged model.PagedMessages
	require.NoError(s.T(), json.Unmarshal(rec.Body.Bytes(), &paged))
	userIDs := externalIDs(paged.Messages)
	assert.ElementsMatch(s.T(), []uint{future.ID, perm.ID}, userIDs)
	assert.NotContains(s.T(), userIDs, atBoundary.ID)
	assert.NotContains(s.T(), userIDs, past.ID)

	// Application-scoped endpoint.
	recApp := httptest.NewRecorder()
	ctxApp, _ := gin.CreateTestContext(recApp)
	ctxApp.Request = httptest.NewRequest("GET", "/application/1/message", nil)
	ctxApp.Params = gin.Params{{Key: "id", Value: "1"}}
	test.WithUser(ctxApp, 5)
	s.a.GetMessagesWithApplication(ctxApp)
	require.Equal(s.T(), 200, recApp.Code)
	var pagedApp model.PagedMessages
	require.NoError(s.T(), json.Unmarshal(recApp.Body.Bytes(), &pagedApp))
	assert.ElementsMatch(s.T(), []uint{future.ID, perm.ID}, externalIDs(pagedApp.Messages))
}

// Test_GetMessages_ExpiredCrossPageViaHandler is the end-to-end cross-page
// test: expired rows are interleaved across two applications and many pages;
// the test follows the paging Next links produced by the real handlers and
// verifies the complete visible set is returned exactly once with no expired
// leakage for both the user and the application endpoint.
func (s *MessageSuite) Test_GetMessages_ExpiredCrossPageViaHandler() {
	restoreClock := pinTTLClock(s.T())
	defer restoreClock()

	s.db.User(5).App(1)
	s.db.User(5).App(2)
	base := testdb.Now

	type seeded struct {
		id      uint
		visible bool
		appID   uint
	}
	var seeds []seeded
	expired := map[uint]bool{}

	seed := func(appID uint, ordinal int) {
		var exp *time.Time
		switch {
		case ordinal%4 == 0:
			t := base.Add(-time.Duration(ordinal) * time.Minute)
			exp = &t
		case ordinal%5 == 0:
			t := base.Add(time.Hour)
			exp = &t
		}
		m := &model.Message{ApplicationID: appID, Message: fmt.Sprintf("m-%d-%d", appID, ordinal), Date: base, ExpiresAt: exp}
		require.NoError(s.T(), s.db.CreateMessage(m))
		visible := exp == nil || exp.After(base)
		seeds = append(seeds, seeded{id: m.ID, visible: visible, appID: appID})
		if !visible {
			expired[m.ID] = true
		}
	}
	for i := 1; i <= 14; i++ {
		seed(1, i)
		seed(2, i)
	}
	require.NotEmpty(s.T(), expired)

	wantUser := map[uint]bool{}
	wantApp1 := map[uint]bool{}
	for _, sd := range seeds {
		if sd.visible {
			wantUser[sd.id] = true
			if sd.appID == 1 {
				wantApp1[sd.id] = true
			}
		}
	}

	// User endpoint, limit 6: follow Next links.
	gotUser, pagesUser, firstSince := s.walkMessagePages("/message?limit=6", "", 5, func(ctx *gin.Context) {
		test.WithUser(ctx, 5)
		s.a.GetMessages(ctx)
	})
	assert.GreaterOrEqual(s.T(), pagesUser, 3, "expected multiple user pages, got %d", pagesUser)
	assert.Equal(s.T(), len(wantUser), len(gotUser))
	seen := map[uint]int{}
	for _, id := range gotUser {
		seen[id]++
		assert.False(s.T(), expired[id], "expired message %d leaked through user paging", id)
		assert.True(s.T(), wantUser[id], "unexpected message %d", id)
	}
	for id, n := range seen {
		assert.Equal(s.T(), 1, n, "message %d appeared on %d pages", id, n)
	}
	for id := range wantUser {
		assert.Contains(s.T(), seen, id)
	}
	// At least one expired row sat inside the ID window of the first page
	// (its id is above the first page cursor) and was filtered by SQL.
	var skippedInFirstWindow bool
	for id := range expired {
		if id > firstSince {
			skippedInFirstWindow = true
		}
	}
	assert.True(s.T(), skippedInFirstWindow, "setup should place expired rows inside a scanned page window")

	// Application endpoint for app 1, limit 4.
	gotApp1, pagesApp1, _ := s.walkMessagePages("/application/1/message?limit=4", "1", 5, func(ctx *gin.Context) {
		test.WithUser(ctx, 5)
		s.a.GetMessagesWithApplication(ctx)
	})
	assert.GreaterOrEqual(s.T(), pagesApp1, 3, "expected multiple app pages, got %d", pagesApp1)
	assert.Equal(s.T(), len(wantApp1), len(gotApp1))
	seenApp := map[uint]int{}
	for _, id := range gotApp1 {
		seenApp[id]++
		assert.False(s.T(), expired[id], "expired message %d leaked through app paging", id)
		assert.True(s.T(), wantApp1[id], "unexpected app message %d", id)
	}
	for id := range wantApp1 {
		assert.Contains(s.T(), seenApp, id)
	}
}

// walkMessagePages invokes the handler for every page following the returned
// Next link and collects the message IDs. path is the first request target;
// pathParamID sets the :id route param when non-empty.
func (s *MessageSuite) walkMessagePages(firstTarget, pathParamID string, maxPages int, invoke func(*gin.Context)) ([]uint, int, uint) {
	var ids []uint
	target := firstTarget
	pages := 0
	var firstSince uint
	for target != "" {
		require.Less(s.T(), pages, maxPages, "pagination did not terminate after %d pages", maxPages)
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		parsed, err := url.Parse(target)
		require.NoError(s.T(), err)
		ctx.Request = httptest.NewRequest("GET", parsed.Path+"?"+parsed.RawQuery, nil)
		if pathParamID != "" {
			ctx.Params = gin.Params{{Key: "id", Value: pathParamID}}
		}
		invoke(ctx)
		require.Equal(s.T(), 200, rec.Code, "page %d target %s body: %s", pages+1, target, rec.Body.String())

		var paged model.PagedMessages
		require.NoError(s.T(), json.Unmarshal(rec.Body.Bytes(), &paged))
		if pages == 0 {
			firstSince = paged.Paging.Since
		}
		for _, m := range paged.Messages {
			ids = append(ids, m.ID)
		}
		pages++
		target = paged.Paging.Next
	}
	return ids, pages, firstSince
}

func externalIDs(msgs []*model.MessageExternal) []uint {
	ids := make([]uint, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}
