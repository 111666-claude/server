package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/schedule"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schedClock is a mutable clock for API-layer tests.
type schedClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *schedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *schedClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

type schedAPINotifier struct {
	mu   sync.Mutex
	msgs []*model.MessageExternal
}

func (n *schedAPINotifier) Notify(_ uint, msg *model.MessageExternal) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.msgs = append(n.msgs, msg)
}

func (n *schedAPINotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.msgs)
}

// schedBridge adapts *schedule.Service to the api.ScheduleService interface.
type schedBridge struct{ svc *schedule.Service }

func (b schedBridge) CreateSchedule(app *model.Application, message *model.CreateMessage, executeAt time.Time) (*model.ScheduledMessage, error) {
	return b.svc.Create(schedule.CreateInput{Application: app, Message: message, ExecuteAt: executeAt})
}

func (b schedBridge) CancelSchedule(identity string, app *model.Application, userID uint) (*model.ScheduledMessage, error) {
	return b.svc.Cancel(identity, app, userID)
}

func (b schedBridge) GetSchedule(identity string, app *model.Application, userID uint) (*model.ScheduledMessage, error) {
	return b.svc.Get(identity, app, userID)
}

func newScheduledAPITest(t *testing.T) (*MessageAPI, *schedule.Service, *testdb.Database, *schedClock, *schedAPINotifier, *model.Application) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	t.Cleanup(db.Close)
	clk := &schedClock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
	app := db.User(1).NewAppWithToken(1, "app-token-1")
	app.Name = "Sched App"
	app.DefaultPriority = 2
	notifier := &schedAPINotifier{}
	svc := schedule.NewService(db, notifier)
	svc.Now = clk.Now
	a := &MessageAPI{DB: db, Notifier: notifier, Schedules: schedBridge{svc: svc}}
	return a, svc, db, clk, notifier, app
}

func schedPostMessage(t *testing.T, a *MessageAPI, app *model.Application, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/message", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	ctx.Request = req
	auth.RegisterApplication(ctx, app)
	a.CreateMessage(ctx)
	return rec
}

func schedCallHandler(t *testing.T, handler func(*gin.Context), method, target string, params gin.Params, app *model.Application) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(method, target, nil)
	ctx.Params = params
	if app != nil {
		auth.RegisterApplication(ctx, app)
	}
	handler(ctx)
	return rec
}

func decodeScheduled(t *testing.T, rec *httptest.ResponseRecorder) model.ScheduledMessageExternal {
	t.Helper()
	var out model.ScheduledMessageExternal
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return out
}

func TestScheduledCreateHandler_CanonicalField(t *testing.T) {
	a, _, db, clk, _, app := newScheduledAPITest(t)
	executeAt := clk.Now().Add(2 * time.Hour)
	body := `{"message":"monday duty","title":"Duty","priority":4,"scheduledAt":"` + executeAt.Format(time.RFC3339) + `"}`

	rec := schedPostMessage(t, a, app, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	created := decodeScheduled(t, rec)
	assert.Equal(t, model.ScheduledStatusPending, created.Status)
	require.NotEmpty(t, created.CancelToken)
	assert.Equal(t, app.ID, created.ApplicationID)
	assert.Equal(t, "monday duty", created.Message)
	assert.Equal(t, "Duty", created.Title)
	require.NotNil(t, created.Priority)
	assert.Equal(t, 4, *created.Priority)
	assert.True(t, created.ScheduledAt.Equal(executeAt))

	row, err := db.GetScheduledMessageByPublicID(created.CancelToken)
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.Equal(t, executeAt.UTC(), row.ExecuteAt)
}

func TestScheduledCreateHandler_AcceptsAliasExecuteAt(t *testing.T) {
	a, _, db, clk, _, app := newScheduledAPITest(t)
	executeAt := clk.Now().Add(90 * time.Minute)
	body := `{"message":"alias time","executeAt":"` + executeAt.Format(time.RFC3339) + `"}`

	rec := schedPostMessage(t, a, app, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	created := decodeScheduled(t, rec)
	assert.NotEmpty(t, created.CancelToken)
	assert.True(t, created.ScheduledAt.Equal(executeAt))

	row, err := db.GetScheduledMessageByID(created.ID)
	require.NoError(t, err)
	assert.Equal(t, executeAt.UTC(), row.ExecuteAt)
	// Title defaults to the application name.
	assert.Equal(t, "Sched App", row.Title)
	// Priority defaults to the application default.
	assert.Equal(t, 2, row.Priority)
}

func TestScheduledCreateHandler_RejectsPastTime(t *testing.T) {
	a, _, _, clk, _, app := newScheduledAPITest(t)
	past := clk.Now().Add(-time.Minute)
	body := `{"message":"too late","scheduledAt":"` + past.Format(time.RFC3339) + `"}`
	rec := schedPostMessage(t, a, app, body)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

// TestScheduledCreateHandler_ImmediateSendUnchanged ensures a request without
// any scheduling field still creates and pushes the message immediately.
func TestScheduledCreateHandler_ImmediateSendUnchanged(t *testing.T) {
	a, _, db, _, notifier, app := newScheduledAPITest(t)
	body := `{"message":"right now","title":"Now"}`

	rec := schedPostMessage(t, a, app, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var msg model.MessageExternal
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &msg))
	assert.NotZero(t, msg.ID)
	assert.Equal(t, "right now", msg.Message)
	assert.Equal(t, "Now", msg.Title)
	assert.Equal(t, 1, notifier.count(), "immediate send must notify exactly once")

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, msgs, 1)

	var scheduledCount int64
	require.NoError(t, db.DB.Model(&model.ScheduledMessage{}).Count(&scheduledCount).Error)
	assert.Equal(t, int64(0), scheduledCount)
}

func TestScheduledCancelAndGetHandlers(t *testing.T) {
	a, svc, _, clk, _, app := newScheduledAPITest(t)
	executeAt := clk.Now().Add(time.Hour)
	created, err := svc.Create(schedule.CreateInput{
		Application: app,
		Message:     &model.CreateMessage{Message: "cancel me"},
		ExecuteAt:   executeAt,
	})
	require.NoError(t, err)

	// GET returns the pending appointment.
	getRec := schedCallHandler(t, a.GetScheduledMessage, http.MethodGet,
		"/message/scheduled/"+created.PublicID, gin.Params{{Key: "cancelToken", Value: created.PublicID}}, app)
	require.Equal(t, http.StatusOK, getRec.Code, getRec.Body.String())
	got := decodeScheduled(t, getRec)
	assert.Equal(t, created.ID, got.ID)
	assert.Equal(t, model.ScheduledStatusPending, got.Status)

	// DELETE revokes it via the canonical route parameter.
	delRec := schedCallHandler(t, a.CancelScheduledMessage, http.MethodDelete,
		"/message/scheduled/"+created.PublicID, gin.Params{{Key: "cancelToken", Value: created.PublicID}}, app)
	require.Equal(t, http.StatusOK, delRec.Code, delRec.Body.String())
	canceled := decodeScheduled(t, delRec)
	assert.Equal(t, model.ScheduledStatusCancelled, canceled.Status)
	require.NotNil(t, canceled.CancelledAt)

	// Unknown identity -> 404.
	missingRec := schedCallHandler(t, a.CancelScheduledMessage, http.MethodDelete,
		"/message/scheduled/nope", gin.Params{{Key: "cancelToken", Value: "nope"}}, app)
	assert.Equal(t, http.StatusNotFound, missingRec.Code)
}

func TestScheduledCancelHandler_AfterDeliveryIsConflict(t *testing.T) {
	a, svc, _, clk, _, app := newScheduledAPITest(t)
	executeAt := clk.Now().Add(10 * time.Minute)
	created, err := svc.Create(schedule.CreateInput{
		Application: app,
		Message:     &model.CreateMessage{Message: "already sent"},
		ExecuteAt:   executeAt,
	})
	require.NoError(t, err)

	clk.Set(executeAt)
	report, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, report.Delivered)

	rec := schedCallHandler(t, a.CancelScheduledMessage, http.MethodDelete,
		"/message/scheduled/"+created.PublicID, gin.Params{{Key: "cancelToken", Value: created.PublicID}}, app)
	assert.Equal(t, http.StatusConflict, rec.Code)
}

func TestScheduledHandlers_WithoutServiceAreNotWired(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := testdb.NewDB(t)
	t.Cleanup(db.Close)
	app := db.User(1).NewAppWithToken(1, "app-token-1")
	a := &MessageAPI{DB: db}

	rec := schedPostMessage(t, a, app, `{"message":"x","scheduledAt":"2099-01-01T00:00:00Z"}`)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)

	cancelRec := schedCallHandler(t, a.CancelScheduledMessage, http.MethodDelete,
		"/message/scheduled/x", gin.Params{{Key: "cancelToken", Value: "x"}}, app)
	assert.Equal(t, http.StatusInternalServerError, cancelRec.Code)
}
