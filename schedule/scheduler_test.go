package schedule

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// frozenClock is a manually controlled clock for deterministic scheduling
// tests; all methods are safe for concurrent use.
type frozenClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFrozenClock(t time.Time) *frozenClock { return &frozenClock{t: t} }

func (c *frozenClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *frozenClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func (c *frozenClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type recordingNotifier struct {
	mu   sync.Mutex
	msgs []*model.MessageExternal
}

func (n *recordingNotifier) Notify(_ uint, msg *model.MessageExternal) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.msgs = append(n.msgs, msg)
}

func (n *recordingNotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.msgs)
}

func (n *recordingNotifier) snapshot() []*model.MessageExternal {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]*model.MessageExternal(nil), n.msgs...)
}

func newScheduleTestService(t *testing.T, clk *frozenClock) (*Service, *testdb.Database, *model.Application, *recordingNotifier) {
	t.Helper()
	db := testdb.NewDB(t)
	t.Cleanup(db.Close)
	app := db.User(1).NewAppWithToken(1, "app-token-1")
	app.Name = "Monday Oncall"
	app.DefaultPriority = 3
	notifier := &recordingNotifier{}
	svc := NewService(db, notifier)
	svc.Now = clk.Now
	return svc, db, app, notifier
}

func intPtr(v int) *int { return &v }

func countAppMessages(t *testing.T, db *testdb.Database, appID uint) int {
	t.Helper()
	msgs, err := db.GetMessagesByApplication(appID)
	require.NoError(t, err)
	return len(msgs)
}

// TestCreate_ResolvesDefaultsAndPersistsIdentity checks that the server time
// is stored exactly as requested, application defaults are frozen into the
// appointment and the revocable identity is random and unique.
func TestCreate_ResolvesDefaultsAndPersistsIdentity(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	svc, db, app, _ := newScheduleTestService(t, clk)
	executeAt := clk.Now().Add(2 * time.Hour)

	first, err := svc.Create(CreateInput{
		Application: app,
		Message:     &model.CreateMessage{Message: "  monday reminder  "},
		ExecuteAt:   executeAt,
	})
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusPending, first.Status)
	assert.Len(t, first.PublicID, 43, "256 random bits base64url encode to 43 chars")
	assert.Equal(t, "Monday Oncall", first.Title, "empty title falls back to the application name")
	assert.Equal(t, 3, first.Priority, "nil priority falls back to the application default")
	assert.Equal(t, executeAt.UTC(), first.ExecuteAt)
	assert.Equal(t, uint(1), first.UserID)

	second, err := svc.Create(CreateInput{
		Application: app,
		Message:     &model.CreateMessage{Message: "explicit priority", Title: "T", Priority: intPtr(9)},
		ExecuteAt:   executeAt.Add(time.Minute),
	})
	require.NoError(t, err)
	assert.Equal(t, 9, second.Priority)
	assert.NotEqual(t, first.PublicID, second.PublicID)

	stored, err := db.GetScheduledMessageByPublicID(first.PublicID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, first.ID, stored.ID)
	assert.Equal(t, executeAt.UTC(), stored.ExecuteAt)
}

func TestCreate_RejectsPastTimeAndEmptyMessage(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	svc, _, app, _ := newScheduleTestService(t, clk)

	_, err := svc.Create(CreateInput{Application: app, Message: &model.CreateMessage{Message: "x"}, ExecuteAt: clk.Now()})
	assert.ErrorIs(t, err, ErrExecutionTimeInPast)

	_, err = svc.Create(CreateInput{Application: app, Message: &model.CreateMessage{Message: "x"}, ExecuteAt: clk.Now().Add(-time.Second)})
	assert.ErrorIs(t, err, ErrExecutionTimeInPast)

	_, err = svc.Create(CreateInput{Application: app, Message: &model.CreateMessage{Message: "   "}, ExecuteAt: clk.Now().Add(time.Hour)})
	assert.Error(t, err)

	_, err = svc.Create(CreateInput{Application: nil, Message: &model.CreateMessage{Message: "x"}, ExecuteAt: clk.Now().Add(time.Hour)})
	assert.Error(t, err)
}

// TestRunOnce_TwoPassesDeliverExactlyOneMessage is the core acceptance
// scenario: with a frozen clock, one due appointment is dispatched by the
// first scheduler pass and a second pass (retry / re-scheduling) must not
// create another message or push another event.
func TestRunOnce_TwoPassesDeliverExactlyOneMessage(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	svc, db, app, notifier := newScheduleTestService(t, clk)
	executeAt := clk.Now().Add(30 * time.Minute)

	scheduled, err := svc.Create(CreateInput{
		Application: app,
		Message: &model.CreateMessage{
			Message:  "Monday on-call reminder",
			Title:    "值班提醒",
			Priority: intPtr(5),
			Extras:   map[string]any{"home::test::oncall": map[string]any{"team": "sre"}},
		},
		ExecuteAt: executeAt,
	})
	require.NoError(t, err)

	// Before the execution time the scan finds nothing.
	before, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, Report{Due: 0, Delivered: 0, Skipped: 0, Failed: 0}, before)
	assert.Equal(t, 0, countAppMessages(t, db, app.ID))

	// Freeze the clock at the server execution time and run the scheduler twice.
	clk.Set(executeAt)

	first, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, Report{Due: 1, Delivered: 1}, first)

	second, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, Report{}, second, "the sent appointment is no longer due")

	// Database: exactly one message, written at the frozen execution instant.
	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, scheduled.ApplicationID, msgs[0].ApplicationID)
	assert.Equal(t, "Monday on-call reminder", msgs[0].Message)
	assert.Equal(t, "值班提醒", msgs[0].Title)
	assert.Equal(t, 5, msgs[0].Priority)
	assert.Equal(t, executeAt, msgs[0].Date)
	assert.JSONEq(t, `{"home::test::oncall":{"team":"sre"}}`, string(msgs[0].Extras))

	// Appointment finalized with the message link.
	final, err := db.GetScheduledMessageByID(scheduled.ID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusSent, final.Status)
	require.NotNil(t, final.MessageID)
	assert.Equal(t, msgs[0].ID, *final.MessageID)
	require.NotNil(t, final.SentAt)
	assert.Equal(t, 1, final.Attempts)

	// Realtime event: exactly one push with the full external payload.
	require.Equal(t, 1, notifier.count())
	pushed := notifier.snapshot()[0]
	assert.Equal(t, msgs[0].ID, pushed.ID)
	assert.Equal(t, app.ID, pushed.ApplicationID)
	assert.Equal(t, "值班提醒", pushed.Title)
	require.NotNil(t, pushed.Priority)
	assert.Equal(t, 5, *pushed.Priority)
	require.Contains(t, pushed.Extras, "home::test::oncall")
	assert.Equal(t, map[string]any{"team": "sre"}, pushed.Extras["home::test::oncall"])
}

// TestCancel_PreventsDelivery verifies the single cancellation of the second
// appointment in the acceptance scenario: after cancellation the scheduler
// never writes the message or pushes an event, and cancellation is idempotent.
func TestCancel_PreventsDelivery(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	svc, db, app, notifier := newScheduleTestService(t, clk)
	executeAt := clk.Now().Add(time.Hour)

	scheduled, err := svc.Create(CreateInput{
		Application: app,
		Message:     &model.CreateMessage{Message: "must never arrive"},
		ExecuteAt:   executeAt,
	})
	require.NoError(t, err)

	cancelled, err := svc.Cancel(scheduled.PublicID, app, app.UserID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusCancelled, cancelled.Status)
	assert.Equal(t, model.ScheduledCancelReasonUser, cancelled.CancelReason)
	require.NotNil(t, cancelled.CancelledAt)

	// Cancelling again is a harmless idempotent read of the terminal state.
	again, err := svc.Cancel(scheduled.PublicID, app, app.UserID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusCancelled, again.Status)

	// The numeric id is also a valid revocation identity.
	byNumeric, err := svc.Create(CreateInput{
		Application: app,
		Message:     &model.CreateMessage{Message: "cancel by numeric id"},
		ExecuteAt:   executeAt.Add(time.Hour),
	})
	require.NoError(t, err)
	cancelledByID, err := svc.Cancel(strconv.FormatUint(uint64(byNumeric.ID), 10), app, app.UserID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusCancelled, cancelledByID.Status)

	clk.Set(executeAt.Add(2 * time.Hour))
	report, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, report.Due)
	assert.Equal(t, 0, report.Delivered)
	assert.Equal(t, 0, notifier.count())
	assert.Equal(t, 0, countAppMessages(t, db, app.ID))

	row, err := db.GetScheduledMessageByID(scheduled.ID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusCancelled, row.Status)
}

// TestCancel_AfterDeliveryRejected and ownership checks.
func TestCancel_Rules(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	svc, db, app, _ := newScheduleTestService(t, clk)
	executeAt := clk.Now().Add(10 * time.Minute)

	scheduled, err := svc.Create(CreateInput{Application: app, Message: &model.CreateMessage{Message: "deliver me"}, ExecuteAt: executeAt})
	require.NoError(t, err)

	// Unknown identity.
	_, err = svc.Cancel("does-not-exist", app, app.UserID)
	assert.ErrorIs(t, err, ErrScheduleNotFound)
	_, err = svc.Get("does-not-exist", app, app.UserID)
	assert.ErrorIs(t, err, ErrScheduleNotFound)

	// A different application token cannot cancel the appointment (404 shape).
	otherApp := db.User(2).NewAppWithToken(2, "app-token-2")
	_, err = svc.Cancel(scheduled.PublicID, otherApp, otherApp.UserID)
	assert.ErrorIs(t, err, ErrScheduleNotFound)

	// A different user via client/basic auth is also rejected.
	_, err = svc.Cancel(scheduled.PublicID, nil, 999)
	assert.ErrorIs(t, err, ErrScheduleNotFound)

	// Owned read works.
	got, err := svc.Get(scheduled.PublicID, app, app.UserID)
	require.NoError(t, err)
	assert.Equal(t, scheduled.ID, got.ID)

	// Deliver, then cancellation must conflict.
	clk.Set(executeAt)
	report, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, report.Delivered)

	_, err = svc.Cancel(scheduled.PublicID, app, app.UserID)
	assert.ErrorIs(t, err, ErrScheduleAlreadySent)
}

// TestConcurrentInstances_ProduceOneMessage runs several scheduler instances
// (each with its own Service but the same database and clock) over the same due
// appointment concurrently, mimicking two deployed instances scanning at the
// same time. Exactly one message and one push must result.
func TestConcurrentInstances_ProduceOneMessage(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	db := testdb.NewDB(t)
	t.Cleanup(db.Close)
	app := db.User(1).NewAppWithToken(1, "app-token-1")
	app.Name = "Concurrent App"

	seed := NewService(db, &recordingNotifier{})
	seed.Now = clk.Now
	executeAt := clk.Now().Add(time.Minute)
	scheduled, err := seed.Create(CreateInput{Application: app, Message: &model.CreateMessage{Message: "only once"}, ExecuteAt: executeAt})
	require.NoError(t, err)
	clk.Set(executeAt)

	const instances = 8
	notifier := &recordingNotifier{}
	var wg sync.WaitGroup
	errs := make(chan error, instances)
	for range instances {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := NewService(db, notifier)
			svc.Now = clk.Now
			_, runErr := svc.RunOnce(context.Background())
			errs <- runErr
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, msgs, 1, "concurrent schedulers must create exactly one message")
	assert.Equal(t, 1, notifier.count(), "exactly one realtime push")

	final, err := db.GetScheduledMessageByID(scheduled.ID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusSent, final.Status)
	assert.Equal(t, 1, final.Attempts, "only the winning claim increments attempts")
	require.NotNil(t, final.MessageID)
	assert.Equal(t, msgs[0].ID, *final.MessageID)
}

// flakyStore fails the first delivery attempt and delegates afterwards,
// simulating a transient database outage with retry.
type flakyStore struct {
	Store
	failRemaining atomic.Int32
}

func (f *flakyStore) DeliverScheduledMessage(scheduled *model.ScheduledMessage, now time.Time) (bool, *model.Message, error) {
	if f.failRemaining.Add(-1) >= 0 {
		return false, nil, errors.New("simulated transient database failure")
	}
	return f.Store.DeliverScheduledMessage(scheduled, now)
}

// TestRetryAfterFailure_StillOneMessage proves a failed delivery rolls the
// claim back to pending and the next pass retries without duplicating.
func TestRetryAfterFailure_StillOneMessage(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	db := testdb.NewDB(t)
	t.Cleanup(db.Close)
	app := db.User(1).NewAppWithToken(1, "app-token-1")

	notifier := &recordingNotifier{}
	flaky := &flakyStore{Store: db}
	flaky.failRemaining.Store(1)
	svc := NewService(flaky, notifier)
	svc.Now = clk.Now

	executeAt := clk.Now().Add(time.Minute)
	scheduled, err := svc.Create(CreateInput{Application: app, Message: &model.CreateMessage{Message: "retry me"}, ExecuteAt: executeAt})
	require.NoError(t, err)
	clk.Set(executeAt)

	first, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, first.Failed)
	assert.Equal(t, 0, first.Delivered)
	assert.Equal(t, 0, notifier.count())

	row, err := db.GetScheduledMessageByID(scheduled.ID)
	require.NoError(t, err)
	assert.Equal(t, model.ScheduledStatusPending, row.Status, "failed tx rolls the claim back to pending")
	assert.NotEmpty(t, row.LastError)

	second, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, second.Delivered)

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	assert.Len(t, msgs, 1)
	assert.Equal(t, 1, notifier.count())
}

// TestRunOnce_NonUTCTimezoneClock_DoesNotFireEarly is a regression for the
// SQLite text-time comparison: appointments are stored as UTC while the
// production clock returns the server local zone. The scan normalizes to UTC
// so a due row cannot be matched via lexicographic ordering across offsets.
func TestRunOnce_NonUTCTimezoneClock_DoesNotFireEarly(t *testing.T) {
	loc := time.FixedZone("CST", 8*60*60) // machine local-style +08:00
	base := time.Date(2026, 12, 8, 5, 57, 0, 0, loc)
	clk := newFrozenClock(base)
	svc, db, app, notifier := newScheduleTestService(t, clk)
	executeAt := clk.Now().Add(8 * time.Second) // 05:57:08 +08 == 21:57:08 UTC

	scheduled, err := svc.Create(CreateInput{
		Application: app,
		Message:     &model.CreateMessage{Message: "timezone check"},
		ExecuteAt:   executeAt,
	})
	require.NoError(t, err)

	stored, err := db.GetScheduledMessageByID(scheduled.ID)
	require.NoError(t, err)
	assert.True(t, stored.ExecuteAt.Equal(executeAt.UTC()))
	if _, offset := stored.ExecuteAt.Zone(); assert.Equal(t, 0, offset) {
		// stored instant is UTC regardless of the caller zone
	}

	// A pass before the execution instant must not deliver (the pre-fix code
	// compared the +08 bound string against the UTC stored string and fired early).
	before, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, before.Due)
	assert.Equal(t, 0, notifier.count())

	// Move the clock to the execution instant and dispatch.
	clk.Set(executeAt)
	after, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, after.Delivered)
	assert.Equal(t, 1, notifier.count())

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.False(t, msgs[0].Date.Before(executeAt.UTC()), "message must not be dated before the scheduled instant")
	_, offset := msgs[0].Date.Zone()
	assert.Equal(t, 0, offset, "delivery timestamps are normalized to UTC")
}

// TestInvalidateApplication_CancelsPending checks the token-revocation hook
// at the service level.
func TestInvalidateApplication_CancelsPending(t *testing.T) {
	clk := newFrozenClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	svc, db, app, notifier := newScheduleTestService(t, clk)

	for i := 0; i < 2; i++ {
		_, err := svc.Create(CreateInput{
			Application: app,
			Message:     &model.CreateMessage{Message: "pending"},
			ExecuteAt:   clk.Now().Add(time.Hour + time.Duration(i)*time.Minute),
		})
		require.NoError(t, err)
	}

	invalidated, err := svc.InvalidateApplication(app.ID, model.ScheduledCancelReasonTokenRevoked)
	require.NoError(t, err)
	assert.Equal(t, int64(2), invalidated)

	clk.Advance(3 * time.Hour)
	report, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, report.Delivered)
	assert.Equal(t, 0, notifier.count())

	var rows []*model.ScheduledMessage
	require.NoError(t, db.DB.Find(&rows).Error)
	for _, row := range rows {
		assert.Equal(t, model.ScheduledStatusCancelled, row.Status)
		assert.Equal(t, model.ScheduledCancelReasonTokenRevoked, row.CancelReason)
	}
}
