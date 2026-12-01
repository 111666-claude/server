package database

import (
	"fmt"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// expiryBase is the fixed server clock used by the DatabaseSuite database
// (see fixedNow in database_test.go). All expiry boundaries in these tests
// are expressed relative to it so the read predicate (which uses DB.NowFunc)
// and the explicit cleanup "now" argument share the same instant.
func expiryBase() time.Time { return now }

func ptrTime(t time.Time) *time.Time { return &t }

func (s *DatabaseSuite) createExpiryUser(name string) *model.User {
	user := &model.User{Name: name, Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	return user
}

func (s *DatabaseSuite) createExpiryApp(userID uint, token string) *model.Application {
	app := &model.Application{UserID: userID, Token: token, Name: token}
	require.NoError(s.T(), s.db.CreateApplication(app))
	return app
}

func (s *DatabaseSuite) createExpiryMessage(appID uint, msg string, expiresAt *time.Time) *model.Message {
	m := &model.Message{ApplicationID: appID, Message: msg, Title: msg, Date: expiryBase(), ExpiresAt: expiresAt}
	require.NoError(s.T(), s.db.CreateMessage(m))
	return m
}

func messageIDSet(msgs []*model.Message) []uint {
	ids := make([]uint, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

func (s *DatabaseSuite) assertMessageExists(id uint) {
	msg, err := s.db.GetMessageByID(id)
	require.NoError(s.T(), err)
	assert.NotNil(s.T(), msg, "message %d must exist", id)
}

func (s *DatabaseSuite) assertMessageMissing(id uint) {
	msg, err := s.db.GetMessageByID(id)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), msg, "message %d must not exist", id)
}

// walkUserPages follows the id-desc/since cursor protocol used by
// GetMessages (limit pageSize) until no more rows are returned.
func (s *DatabaseSuite) walkUserPages(userID uint, pageSize int) ([]uint, int) {
	var ids []uint
	since := uint(0)
	pages := 0
	for {
		page, err := s.db.GetMessagesByUserSince(userID, pageSize, since)
		require.NoError(s.T(), err)
		pages++
		if len(page) == 0 {
			break
		}
		for _, m := range page {
			ids = append(ids, m.ID)
		}
		since = page[len(page)-1].ID
		if len(page) < pageSize {
			break
		}
	}
	return ids, pages
}

// walkApplicationPages follows the id-desc/since cursor protocol used by
// GetMessagesWithApplication.
func (s *DatabaseSuite) walkApplicationPages(appID uint, pageSize int) ([]uint, int) {
	var ids []uint
	since := uint(0)
	pages := 0
	for {
		page, err := s.db.GetMessagesByApplicationSince(appID, pageSize, since)
		require.NoError(s.T(), err)
		pages++
		if len(page) == 0 {
			break
		}
		for _, m := range page {
			ids = append(ids, m.ID)
		}
		since = page[len(page)-1].ID
		if len(page) < pageSize {
			break
		}
	}
	return ids, pages
}

// TestMessageExpiryBoundary verifies the exact expiry boundary semantics:
// a message whose expires_at equals the server time is expired (reads exclude
// it, cleanup deletes it), one second before is expired and one second after
// is still visible. Permanent messages are always visible.
func (s *DatabaseSuite) TestMessageExpiryBoundary() {
	user := s.createExpiryUser("boundary-user")
	app := s.createExpiryApp(user.ID, "BOUNDARY-APP")
	base := expiryBase()

	permanent := s.createExpiryMessage(app.ID, "permanent", nil)
	future := s.createExpiryMessage(app.ID, "future", ptrTime(base.Add(time.Second)))
	atBoundary := s.createExpiryMessage(app.ID, "at-boundary", ptrTime(base))
	past := s.createExpiryMessage(app.ID, "past", ptrTime(base.Add(-time.Second)))

	// Application-scoped paginated read uses the database server clock.
	msgs, err := s.db.GetMessagesByApplicationSince(app.ID, 100, 0)
	require.NoError(s.T(), err)
	returned := messageIDSet(msgs)
	assert.ElementsMatch(s.T(), []uint{permanent.ID, future.ID}, returned)
	assert.NotContains(s.T(), returned, atBoundary.ID)
	assert.NotContains(s.T(), returned, past.ID)

	// User-scoped read applies the same boundary.
	userMsgs, err := s.db.GetMessagesByUserSince(user.ID, 100, 0)
	require.NoError(s.T(), err)
	assert.ElementsMatch(s.T(), []uint{permanent.ID, future.ID}, messageIDSet(userMsgs))

	// The unpaged read APIs honor the boundary as well.
	allApp, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.ElementsMatch(s.T(), []uint{permanent.ID, future.ID}, messageIDSet(allApp))

	// Cleanup with the boundary instant deletes exactly the rows at or before
	// the boundary (equality included).
	deleted, err := s.db.CleanupExpiredMessages(base)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(2), deleted)

	for _, id := range []uint{atBoundary.ID, past.ID} {
		s.assertMessageMissing(id)
	}
	s.assertMessageExists(permanent.ID)
	s.assertMessageExists(future.ID)

	// A retry of the same cleanup pass is a no-op and must not error.
	deletedAgain, err := s.db.CleanupExpiredMessages(base)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(0), deletedAgain)
	s.assertMessageExists(permanent.ID)
	s.assertMessageExists(future.ID)

	// Advancing the server clock past the future message expires it and the
	// next cleanup removes it too.
	later := base.Add(2 * time.Second)
	deletedLater, err := s.db.CleanupExpiredMessages(later)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(1), deletedLater)
	for _, id := range []uint{future.ID} {
		s.assertMessageMissing(id)
	}
	s.assertMessageExists(permanent.ID)
}

// TestCleanupExpiredMessagesIsolation verifies cleanup only removes expired
// rows of the messages table and never touches permanent messages,
// not-yet-expired messages, or data belonging to other applications/users.
// It also exercises repeated (retried) cleanup runs against real SQLite.
func (s *DatabaseSuite) TestCleanupExpiredMessagesIsolation() {
	user1 := s.createExpiryUser("iso-user-1")
	app1 := s.createExpiryApp(user1.ID, "ISO-APP-1")
	user2 := s.createExpiryUser("iso-user-2")
	app2 := s.createExpiryApp(user2.ID, "ISO-APP-2")

	base := expiryBase()

	app1Permanent := s.createExpiryMessage(app1.ID, "app1-permanent", nil)
	app1Future := s.createExpiryMessage(app1.ID, "app1-future", ptrTime(base.Add(time.Hour)))
	app1Boundary := s.createExpiryMessage(app1.ID, "app1-boundary", ptrTime(base))
	app1Past := s.createExpiryMessage(app1.ID, "app1-past", ptrTime(base.Add(-time.Hour)))

	app2Permanent := s.createExpiryMessage(app2.ID, "app2-permanent", nil)
	app2Future := s.createExpiryMessage(app2.ID, "app2-future", ptrTime(base.Add(time.Minute)))
	app2Expired := s.createExpiryMessage(app2.ID, "app2-expired", ptrTime(base.Add(-time.Minute)))

	// Sanity: all rows exist before cleanup.
	for _, id := range []uint{
		app1Permanent.ID, app1Future.ID, app1Boundary.ID, app1Past.ID,
		app2Permanent.ID, app2Future.ID, app2Expired.ID,
	} {
		s.assertMessageExists(id)
	}

	deleted, err := s.db.CleanupExpiredMessages(base)
	require.NoError(s.T(), err)
	// app1 boundary + past and app2 expired: three rows across two users/apps.
	assert.Equal(s.T(), int64(3), deleted)

	for _, id := range []uint{app1Boundary.ID, app1Past.ID, app2Expired.ID} {
		s.assertMessageMissing(id)
	}

	// Everything that must survive does, including the other application's
	// permanent and future messages.
	s.assertMessageExists(app1Permanent.ID)
	s.assertMessageExists(app1Future.ID)
	s.assertMessageExists(app2Permanent.ID)
	s.assertMessageExists(app2Future.ID)

	// The surviving rows are exactly what the paginated reads expose for
	// each application and user.
	app1Msgs, err := s.db.GetMessagesByApplicationSince(app1.ID, 100, 0)
	require.NoError(s.T(), err)
	assert.ElementsMatch(s.T(), []uint{app1Permanent.ID, app1Future.ID}, messageIDSet(app1Msgs))

	app2Msgs, err := s.db.GetMessagesByApplicationSince(app2.ID, 100, 0)
	require.NoError(s.T(), err)
	assert.ElementsMatch(s.T(), []uint{app2Permanent.ID, app2Future.ID}, messageIDSet(app2Msgs))

	user1Msgs, err := s.db.GetMessagesByUserSince(user1.ID, 100, 0)
	require.NoError(s.T(), err)
	assert.ElementsMatch(s.T(), []uint{app1Permanent.ID, app1Future.ID}, messageIDSet(user1Msgs))

	user2Msgs, err := s.db.GetMessagesByUserSince(user2.ID, 100, 0)
	require.NoError(s.T(), err)
	assert.ElementsMatch(s.T(), []uint{app2Permanent.ID, app2Future.ID}, messageIDSet(user2Msgs))

	// Retrying cleanup after a successful pass deletes nothing and keeps all
	// surviving data intact.
	retryDeleted, err := s.db.CleanupExpiredMessages(base)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(0), retryDeleted)
	s.assertMessageExists(app1Permanent.ID)
	s.assertMessageExists(app1Future.ID)
	s.assertMessageExists(app2Permanent.ID)
	s.assertMessageExists(app2Future.ID)
}

// TestGetMessagesSinceExpiredCrossPage seeds expired rows interleaved with
// visible rows across many pages and walks the same id-desc/since cursor
// protocol as the HTTP handlers. It asserts that no expired row is ever
// returned, every visible row is returned exactly once, and the walk
// terminates with the complete visible set.
func (s *DatabaseSuite) TestGetMessagesSinceExpiredCrossPage() {
	user := s.createExpiryUser("cross-page-user")
	appA := s.createExpiryApp(user.ID, "CROSS-A")
	appB := s.createExpiryApp(user.ID, "CROSS-B")

	base := expiryBase()
	const perApp = 40

	type seededMessage struct {
		id      uint
		visible bool
		appID   uint
	}
	var seeded []seededMessage
	expiredIDs := map[uint]bool{}

	seed := func(appID uint, ordinal int, label string) {
		var expiresAt *time.Time
		// Deterministic interleaving: every 3rd message is already expired
		// (some exactly at the boundary), every 7th has a future expiry,
		// the rest are permanent.
		switch ordinal % 3 {
		case 0:
			if ordinal%6 == 0 {
				expiresAt = ptrTime(base) // exact boundary -> expired
			} else {
				expiresAt = ptrTime(base.Add(-time.Duration(ordinal) * time.Second))
			}
		case 1:
			if ordinal%7 == 0 {
				expiresAt = ptrTime(base.Add(time.Duration(ordinal) * time.Second))
			}
		}
		m := s.createExpiryMessage(appID, fmt.Sprintf("%s-%d", label, ordinal), expiresAt)
		visible := expiresAt == nil || expiresAt.After(base)
		seeded = append(seeded, seededMessage{id: m.ID, visible: visible, appID: appID})
		if !visible {
			expiredIDs[m.ID] = true
		}
	}

	for i := 1; i <= perApp; i++ {
		seed(appA.ID, i, "A")
		seed(appB.ID, i, "B")
	}
	require.NotEmpty(s.T(), expiredIDs, "test setup must include expired messages")

	wantVisibleUser := map[uint]bool{}
	wantVisibleAppA := map[uint]bool{}
	for _, sm := range seeded {
		if sm.visible {
			wantVisibleUser[sm.id] = true
			if sm.appID == appA.ID {
				wantVisibleAppA[sm.id] = true
			}
		}
	}

	// Walk the user-scoped pagination with a small page size.
	gotUser, userPages := s.walkUserPages(user.ID, 7)
	assert.True(s.T(), userPages >= 3, "expected multiple user pages, got %d", userPages)
	assert.Equal(s.T(), len(wantVisibleUser), len(gotUser))
	gotSet := map[uint]int{}
	for _, id := range gotUser {
		gotSet[id]++
		assert.False(s.T(), expiredIDs[id], "expired message %d leaked into user pages", id)
		assert.True(s.T(), wantVisibleUser[id], "unexpected message %d in user pages", id)
	}
	for id, count := range gotSet {
		assert.Equal(s.T(), 1, count, "message %d returned on multiple pages", id)
	}
	for id := range wantVisibleUser {
		assert.Contains(s.T(), gotSet, id, "visible message %d missing from paged walk", id)
	}

	// Walk the application-scoped pagination for appA only.
	gotAppA, appPages := s.walkApplicationPages(appA.ID, 5)
	assert.True(s.T(), appPages >= 3, "expected at least 3 app pages, got %d", appPages)
	assert.Equal(s.T(), len(wantVisibleAppA), len(gotAppA))
	appASet := map[uint]int{}
	for _, id := range gotAppA {
		appASet[id]++
		assert.False(s.T(), expiredIDs[id], "expired message %d leaked into app pages", id)
		assert.True(s.T(), wantVisibleAppA[id], "unexpected message %d in app pages", id)
	}
	for id := range wantVisibleAppA {
		assert.Contains(s.T(), appASet, id, "appA visible message %d missing", id)
	}

	// The cleanup removes every expired row seeded above, across both apps.
	deleted, err := s.db.CleanupExpiredMessages(base)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(len(expiredIDs)), deleted)
	for id := range expiredIDs {
		s.assertMessageMissing(id)
	}
}

// TestCleanupExpiredMessagesEmptyIsNoop ensures cleanup on an empty table is
// successful and reports zero deletions (the steady-state path and the retry
// path after all rows are gone).
func (s *DatabaseSuite) TestCleanupExpiredMessagesEmptyIsNoop() {
	deleted, err := s.db.CleanupExpiredMessages(expiryBase())
	require.NoError(s.T(), err)
	assert.Equal(s.T(), int64(0), deleted)
}
