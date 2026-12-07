package database

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func retentionTestDB(t *testing.T) *GormDatabase {
	t.Helper()
	db, err := New("sqlite3", fmt.Sprintf("file:retention-%d?mode=memory&cache=shared", time.Now().UnixNano()),
		"admin", "pw", 5, false, fixedNow)
	require.NoError(t, err)
	t.Cleanup(db.Close)
	return db
}

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

// createRetentionApp creates an application with the given id and optional policy.
func createRetentionApp(t *testing.T, db *GormDatabase, id uint, count *int, maxBytes *int64) *model.Application {
	t.Helper()
	app := &model.Application{
		ID:                id,
		UserID:            1,
		Token:             fmt.Sprintf("token-%d", id),
		Name:              fmt.Sprintf("app-%d", id),
		RetentionCount:    count,
		RetentionMaxBytes: maxBytes,
	}
	require.NoError(t, db.CreateApplication(app))
	return app
}

// insertRetentionMessage inserts a message with an explicit id and content.
func insertRetentionMessage(t *testing.T, db *GormDatabase, id, appID uint, body string, date time.Time) {
	t.Helper()
	msg := &model.Message{ID: id, ApplicationID: appID, Message: body, Date: date}
	require.NoError(t, db.CreateMessage(msg))
}

func remainingIDsDesc(t *testing.T, db *GormDatabase, appID uint) []uint {
	t.Helper()
	msgs, err := db.GetMessagesByApplication(appID)
	require.NoError(t, err)
	ids := make([]uint, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

// TestPruneCountKeepsNewestThree_TwoAppsFiveMessagesLimitThree is the mandated
// acceptance scenario: two applications, five fixed-length messages each, a
// count limit of three on the first app leaves exactly ids 3,4,5 (returned
// newest-first), while the unconfigured second app keeps all five.
func TestPruneCountKeepsNewestThree_TwoAppsFiveMessagesLimitThree(t *testing.T) {
	db := retentionTestDB(t)
	createRetentionApp(t, db, 1, nil, nil)
	createRetentionApp(t, db, 2, nil, nil)

	const fixedBody = "fixed-msg-0001" // same byte length for every row
	for i := uint(1); i <= 5; i++ {
		insertRetentionMessage(t, db, i, 1, fixedBody, time.Time{})
	}
	for i := uint(6); i <= 10; i++ {
		insertRetentionMessage(t, db, i, 2, fixedBody, time.Time{})
	}

	// Tighten app 1 to three messages after the history exists: the policy
	// update must run the same stable cleanup rule.
	app1, err := db.GetApplicationByID(1)
	require.NoError(t, err)
	app1.RetentionCount = intPtr(3)
	require.NoError(t, db.UpdateApplication(app1))

	assert.Equal(t, []uint{5, 4, 3}, remainingIDsDesc(t, db, 1), "limited app keeps the newest three ids")
	assert.Equal(t, []uint{10, 9, 8, 7, 6}, remainingIDsDesc(t, db, 2), "unconfigured app is untouched")

	// The deleted ids are really gone from every read path.
	for _, id := range []uint{1, 2} {
		msg, err := db.GetMessageByID(id)
		require.NoError(t, err)
		assert.Nil(t, msg, "id %d must be cleaned", id)
	}
}

// TestCreateMessageEnforcesPolicyOnWrite verifies the write path itself prunes:
// the policy exists before the five messages are inserted.
func TestCreateMessageEnforcesPolicyOnWrite(t *testing.T) {
	db := retentionTestDB(t)
	createRetentionApp(t, db, 1, intPtr(3), nil)

	for i := uint(1); i <= 5; i++ {
		insertRetentionMessage(t, db, i, 1, "x", time.Time{})
	}
	assert.Equal(t, []uint{5, 4, 3}, remainingIDsDesc(t, db, 1))
}

// TestPruneByteLimit keeps the maximal newest suffix whose body bytes fit.
func TestPruneByteLimit(t *testing.T) {
	t.Run("cap fits exactly three fixed 10-byte messages", func(t *testing.T) {
		db := retentionTestDB(t)
		createRetentionApp(t, db, 1, nil, int64Ptr(30))
		for i := uint(1); i <= 5; i++ {
			insertRetentionMessage(t, db, i, 1, "0123456789", time.Time{}) // 10 bytes each
		}
		assert.Equal(t, []uint{5, 4, 3}, remainingIDsDesc(t, db, 1))
	})

	t.Run("cap 25 keeps the newest two (20 bytes)", func(t *testing.T) {
		db := retentionTestDB(t)
		createRetentionApp(t, db, 1, nil, int64Ptr(25))
		for i := uint(1); i <= 5; i++ {
			insertRetentionMessage(t, db, i, 1, "0123456789", time.Time{})
		}
		assert.Equal(t, []uint{5, 4}, remainingIDsDesc(t, db, 1))
	})

	t.Run("count and byte limits combine with the stricter rule", func(t *testing.T) {
		// Both limits loose for five 10-byte rows (50 bytes total): nothing deleted.
		db := retentionTestDB(t)
		app := createRetentionApp(t, db, 1, intPtr(5), int64Ptr(1000))
		for i := uint(1); i <= 5; i++ {
			insertRetentionMessage(t, db, i, 1, "0123456789", time.Time{})
		}
		assert.Len(t, remainingIDsDesc(t, db, 1), 5)

		// Tighten bytes to 25: the newest two (20 bytes) survive.
		app.RetentionMaxBytes = int64Ptr(25)
		require.NoError(t, db.UpdateApplication(app))
		assert.Equal(t, []uint{5, 4}, remainingIDsDesc(t, db, 1))

		// Then tighten count to 1: the newest single row survives.
		app.RetentionCount = intPtr(1)
		require.NoError(t, db.UpdateApplication(app))
		assert.Equal(t, []uint{5}, remainingIDsDesc(t, db, 1))
	})

	t.Run("count wins when bytes are loose", func(t *testing.T) {
		db := retentionTestDB(t)
		createRetentionApp(t, db, 1, intPtr(3), int64Ptr(100000))
		for i := uint(1); i <= 5; i++ {
			insertRetentionMessage(t, db, i, 1, "0123456789", time.Time{})
		}
		assert.Equal(t, []uint{5, 4, 3}, remainingIDsDesc(t, db, 1))
	})
}

// TestPruneStableOrderingByDateAndID checks the composite ordering at the engine
// level: dates decide first, equal dates are disambiguated by id.
func TestPruneStableOrderingByDateAndID(t *testing.T) {
	db := retentionTestDB(t)
	createRetentionApp(t, db, 1, nil, nil)

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []struct {
		id   uint
		date time.Time
	}{
		{1, base.Add(3 * time.Hour)}, // newest date, smallest id
		{2, base},                    // oldest date
		{3, base.Add(2 * time.Hour)},
		{4, base}, // same oldest date as id 2, larger id -> removed after id 2
	}
	for _, r := range rows {
		insertRetentionMessage(t, db, r.id, 1, "m", r.date)
	}

	var deleted uint
	require.NoError(t, db.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		deleted, err = PruneMessages(tx, 1, intPtr(2), nil)
		return err
	}))
	assert.Equal(t, uint(2), deleted)
	// Oldest-first key order: (base,2) < (base,4) < (base+2h,3) < (base+3h,1).
	// Count 2 deletes ids 2 and 4; survivors are ids 3 and 1.
	assert.Equal(t, []uint{3, 1}, remainingIDsDesc(t, db, 1))
}

// TestRetentionPolicyTightenAndClear exercises lowering and removing the policy.
func TestRetentionPolicyTightenAndClear(t *testing.T) {
	db := retentionTestDB(t)
	app := createRetentionApp(t, db, 1, intPtr(10), nil)
	for i := uint(1); i <= 10; i++ {
		insertRetentionMessage(t, db, i, 1, "m", time.Time{})
	}
	assert.Len(t, remainingIDsDesc(t, db, 1), 10)

	// Lower the count to 4: the same rule immediately cleans the excess.
	app.RetentionCount = intPtr(4)
	require.NoError(t, db.UpdateApplication(app))
	assert.Equal(t, []uint{10, 9, 8, 7}, remainingIDsDesc(t, db, 1))

	// Raising the limit does not resurrect deleted rows; new writes grow again
	// up to the new ceiling.
	app.RetentionCount = intPtr(8)
	require.NoError(t, db.UpdateApplication(app))
	assert.Len(t, remainingIDsDesc(t, db, 1), 4)
	insertRetentionMessage(t, db, 11, 1, "m", time.Time{})
	insertRetentionMessage(t, db, 12, 1, "m", time.Time{})
	assert.Equal(t, []uint{12, 11, 10, 9, 8, 7}, remainingIDsDesc(t, db, 1))

	// Clearing the policy (nil pointers) makes the app unlimited again.
	app.RetentionCount = nil
	app.RetentionMaxBytes = nil
	require.NoError(t, db.UpdateApplication(app))
	for i := uint(13); i <= 30; i++ {
		insertRetentionMessage(t, db, i, 1, "m", time.Time{})
	}
	assert.Len(t, remainingIDsDesc(t, db, 1), 24) // surviving ids 7..30
}

// TestRetentionIsolatedPerApplication ensures cleanup of one app never touches
// another app's rows, including when both share a user.
func TestRetentionIsolatedPerApplication(t *testing.T) {
	db := retentionTestDB(t)
	createRetentionApp(t, db, 1, intPtr(2), nil)
	createRetentionApp(t, db, 2, intPtr(2), nil)
	for i := uint(1); i <= 5; i++ {
		insertRetentionMessage(t, db, i, 1, "a", time.Time{})
		insertRetentionMessage(t, db, 100+i, 2, "b", time.Time{})
	}
	assert.Equal(t, []uint{5, 4}, remainingIDsDesc(t, db, 1))
	assert.Equal(t, []uint{105, 104}, remainingIDsDesc(t, db, 2))

	// User-wide listing only ever sees surviving rows.
	userMsgs, err := db.GetMessagesByUser(1)
	require.NoError(t, err)
	assert.Len(t, userMsgs, 4)
}

// TestPruneMessagesRejectsInvalidPolicy guards the engine entry point.
func TestPruneMessagesRejectsInvalidPolicy(t *testing.T) {
	db := retentionTestDB(t)
	err := db.DB.Transaction(func(tx *gorm.DB) error {
		_, err := PruneMessages(tx, 1, intPtr(0), nil)
		return err
	})
	assert.Error(t, err)

	err = db.DB.Transaction(func(tx *gorm.DB) error {
		_, err := PruneMessages(tx, 1, nil, int64Ptr(-1))
		return err
	})
	assert.Error(t, err)
}

// TestRetentionConcurrentSendsNeverExceedCount hammers the write path from
// many goroutines against a fixed count limit and asserts the ceiling is never
// overshot and exactly the newest ids survive.
func TestRetentionConcurrentSendsNeverExceedCount(t *testing.T) {
	db := retentionTestDB(t)
	const limit = 10
	createRetentionApp(t, db, 1, intPtr(limit), nil)
	createRetentionApp(t, db, 2, nil, nil) // unlimited neighbor for isolation

	const writers = 8
	const perWriter = 25
	var createdMu sync.Mutex
	var createdIDs []uint
	errCh := make(chan error, writers*2)

	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				msg := &model.Message{ApplicationID: 1, Message: "concurrent"}
				if err := db.CreateMessage(msg); err != nil {
					errCh <- err
					return
				}
				createdMu.Lock()
				createdIDs = append(createdIDs, msg.ID)
				createdMu.Unlock()

				// The unlimited neighbor receives the same load.
				if err := db.CreateMessage(&model.Message{ApplicationID: 2, Message: "neighbor"}); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	surviving := remainingIDsDesc(t, db, 1)
	assert.Len(t, surviving, limit, "concurrent sends must not overshoot the count limit")

	createdMu.Lock()
	all := append([]uint(nil), createdIDs...)
	createdMu.Unlock()
	require.Len(t, all, writers*perWriter)
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	// All rows use the zero timestamp, so the stable order is id order and the
	// survivors are the ten highest auto-generated ids, newest first.
	expected := make([]uint, limit)
	for i := 0; i < limit; i++ {
		expected[i] = all[len(all)-1-i]
	}
	assert.Equal(t, expected, surviving)

	// The unconfigured neighbor kept every concurrent message.
	neighbor, err := db.GetMessagesByApplication(2)
	require.NoError(t, err)
	assert.Len(t, neighbor, writers*perWriter)
}

// TestRetentionConcurrentPolicyUpdates runs many policy adjustments at once on
// a backlog and asserts the shared lock/transaction makes every adjustment
// converge on the same rule without races or partial deletions.
func TestRetentionConcurrentPolicyUpdates(t *testing.T) {
	db := retentionTestDB(t)
	createRetentionApp(t, db, 1, nil, nil)
	for i := uint(1); i <= 200; i++ {
		insertRetentionMessage(t, db, i, 1, "m", time.Time{})
	}

	const updaters = 16
	var wg sync.WaitGroup
	errCh := make(chan error, updaters)
	for u := 0; u < updaters; u++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			app, err := db.GetApplicationByID(1)
			if err != nil {
				errCh <- err
				return
			}
			app.RetentionCount = intPtr(7)
			if err := db.UpdateApplication(app); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	assert.Equal(t, []uint{200, 199, 198, 197, 196, 195, 194}, remainingIDsDesc(t, db, 1))
}

// TestRetentionConcurrentSendsAndAdjustments mixes sends with tightening and
// loosening policy updates. After quiescence a final tightening is reconciled
// against a snapshot of the current rows, so the assertion is independent of
// the interleaving.
func TestRetentionConcurrentSendsAndAdjustments(t *testing.T) {
	db := retentionTestDB(t)
	createRetentionApp(t, db, 1, intPtr(20), nil)

	const writers = 6
	const perWriter = 20
	errCh := make(chan error, writers*2+1)

	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				if err := db.CreateMessage(&model.Message{ApplicationID: 1, Message: "mixed"}); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}

	var adjustWg sync.WaitGroup
	adjustWg.Add(1)
	go func() {
		defer adjustWg.Done()
		for i := 0; i < 30; i++ {
			app, err := db.GetApplicationByID(1)
			if err != nil {
				errCh <- err
				return
			}
			if i%2 == 0 {
				app.RetentionCount = intPtr(4)
			} else {
				app.RetentionCount = intPtr(40)
			}
			if err := db.UpdateApplication(app); err != nil {
				errCh <- err
				return
			}
		}
	}()

	wg.Wait()
	adjustWg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	// Snapshot the surviving rows (id desc), then apply a final tight policy.
	before, err := db.GetMessagesByApplication(1)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(before), 3, "tight phases must leave at least the tightest quota (4) rows")

	app, err := db.GetApplicationByID(1)
	require.NoError(t, err)
	app.RetentionCount = intPtr(3)
	require.NoError(t, db.UpdateApplication(app))

	after := remainingIDsDesc(t, db, 1)
	require.Len(t, after, 3)
	expected := []uint{before[0].ID, before[1].ID, before[2].ID}
	assert.Equal(t, expected, after)
}
