package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	gerror "github.com/gotify/server/v3/error"
	"github.com/gotify/server/v3/mode"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

func TestMessageRateLimitSuite(t *testing.T) {
	suite.Run(t, new(MessageRateLimitSuite))
}

type MessageRateLimitSuite struct {
	suite.Suite
	db       *testdb.Database
	recorder *httptest.ResponseRecorder
	limiter  *fakeMessageRateLimiter
	a        *MessageAPI
}

// fakeMessageRateLimiter is a scriptable MessageRateLimiter that records the
// application IDs it was asked about.
type fakeMessageRateLimiter struct {
	allowedBy  map[uint]bool
	retryAfter time.Duration
	calls      []uint
}

func (f *fakeMessageRateLimiter) Allow(applicationID uint) (bool, time.Duration) {
	f.calls = append(f.calls, applicationID)
	if allowed, ok := f.allowedBy[applicationID]; ok {
		return allowed, f.retryAfter
	}
	return true, 0
}

func (s *MessageRateLimitSuite) BeforeTest(string, string) {
	mode.Set(mode.TestDev)
	s.db = testdb.NewDB(s.T())
	s.limiter = &fakeMessageRateLimiter{allowedBy: map[uint]bool{}, retryAfter: 42 * time.Second}
	s.a = &MessageAPI{DB: s.db, Notifier: &noopNotifier{}, RateLimiter: s.limiter}
}

func (s *MessageRateLimitSuite) AfterTest(string, string) {
	s.db.Close()
}

// serve runs the CreateMessage handler through a fresh gin engine containing
// the production error middleware, so AbortWithError renders the standard
// JSON error body. Authentication is registered up front via the route hook.
func (s *MessageRateLimitSuite) serve(body string, register func(ctx *gin.Context)) {
	engine := gin.New()
	engine.Use(gerror.Handler())
	engine.POST("/message", func(ctx *gin.Context) {
		register(ctx)
		s.a.CreateMessage(ctx)
	})
	s.recorder = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/message", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(s.recorder, req)
}

func (s *MessageRateLimitSuite) withApp(app *model.Application) func(*gin.Context) {
	return func(ctx *gin.Context) { auth.RegisterApplication(ctx, app) }
}

func (s *MessageRateLimitSuite) withClient(client *model.Client) func(*gin.Context) {
	return func(ctx *gin.Context) { auth.RegisterClient(ctx, client) }
}

func (s *MessageRateLimitSuite) Test_AllowedMessageIsStoredAndNotified() {
	app := s.db.User(4).NewAppWithToken(7, "app-token")

	s.serve(`{"message": "mymessage"}`, s.withApp(app))

	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), []uint{7}, s.limiter.calls)
	msgs, err := s.db.GetMessagesByApplication(7)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
}

func (s *MessageRateLimitSuite) Test_RateLimitedMessageReturns429AndIsNotStored() {
	app := s.db.User(4).NewAppWithToken(7, "app-token")
	s.limiter.allowedBy[app.ID] = false

	s.serve(`{"message": "mymessage"}`, s.withApp(app))

	assert.Equal(s.T(), http.StatusTooManyRequests, s.recorder.Code)
	// A recognizable rate-limit response with a retry hint.
	assert.Equal(s.T(), "42", s.recorder.Header().Get("Retry-After"))
	test.BodyEquals(s.T(), &model.Error{
		Error:            http.StatusText(http.StatusTooManyRequests),
		ErrorCode:        http.StatusTooManyRequests,
		ErrorDescription: "rate limit exceeded: too many messages for this application, retry later",
	}, s.recorder)

	if msgs, err := s.db.GetMessagesByApplication(7); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs, "rejected messages must not be written to the database")
	}
}

func (s *MessageRateLimitSuite) Test_RetryAfterRoundsUpToWholeSeconds() {
	app := s.db.User(4).NewAppWithToken(7, "app-token")
	s.limiter.allowedBy[app.ID] = false
	s.limiter.retryAfter = 2500 * time.Millisecond

	s.serve(`{"message": "mymessage"}`, s.withApp(app))

	assert.Equal(s.T(), http.StatusTooManyRequests, s.recorder.Code)
	assert.Equal(s.T(), "3", s.recorder.Header().Get("Retry-After"))
}

func (s *MessageRateLimitSuite) Test_OtherApplicationsAreUnaffected() {
	user := s.db.User(4)
	limitedApp := user.NewAppWithToken(7, "limited-token")
	otherApp := user.NewAppWithToken(8, "other-token")
	s.limiter.allowedBy[limitedApp.ID] = false

	// The limited application is rejected.
	s.serve(`{"message": "mymessage"}`, s.withApp(limitedApp))
	assert.Equal(s.T(), http.StatusTooManyRequests, s.recorder.Code)

	// A different application on the same instance still succeeds, because the
	// limiter is consulted with its own application ID.
	s.serve(`{"message": "mymessage"}`, s.withApp(otherApp))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), []uint{7, 8}, s.limiter.calls)

	if msgs, err := s.db.GetMessagesByApplication(7); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
}

func (s *MessageRateLimitSuite) Test_LimitIsScopedToAuthenticatedTargetApplication() {
	// Client-token request targeting app 7: the limiter must see the resolved
	// target application, not the client.
	user := s.db.User(4)
	user.NewAppWithToken(7, "app-token")
	client := user.NewClientWithToken(1, "client-token")

	s.serve(`{"appid": 7, "message": "mymessage"}`, s.withClient(client))

	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), []uint{7}, s.limiter.calls)
}

func (s *MessageRateLimitSuite) Test_UnresolvableRequestIsNotCounted() {
	// Missing appid with a client token fails with 400 before the limiter runs.
	user := s.db.User(4)
	client := user.NewClientWithToken(1, "client-token")

	s.serve(`{"message": "mymessage"}`, s.withClient(client))

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Empty(s.T(), s.limiter.calls)
}

func (s *MessageRateLimitSuite) Test_InvalidBodyIsNotCounted() {
	app := s.db.User(4).NewAppWithToken(7, "app-token")

	s.serve(`{"title": "no message field"}`, s.withApp(app))

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Empty(s.T(), s.limiter.calls, "binding failures must not consume rate-limit quota")
}

func (s *MessageRateLimitSuite) Test_NilLimiterKeepsLegacyBehavior() {
	s.a.RateLimiter = nil
	app := s.db.User(4).NewAppWithToken(7, "app-token")

	s.serve(`{"message": "mymessage"}`, s.withApp(app))

	assert.Equal(s.T(), 200, s.recorder.Code)
	msgs, err := s.db.GetMessagesByApplication(7)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
}

type noopNotifier struct{}

func (noopNotifier) Notify(uint, *model.MessageExternal) {}
