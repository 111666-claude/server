package database

import (
	"errors"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func (s *DatabaseSuite) TestMessage() {
	messages, err := s.db.GetMessageByID(5)
	require.NoError(s.T(), err)
	assert.Nil(s.T(), messages, "not existing message")

	user := &model.User{Name: "test", Pass: []byte{1}}
	s.db.CreateUser(user)
	assert.NotEqual(s.T(), 0, user.ID)

	backupServer := &model.Application{UserID: user.ID, Token: "A0000000000", Name: "backupserver"}
	s.db.CreateApplication(backupServer)
	assert.NotEqual(s.T(), 0, backupServer.ID)

	msgs, err := s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	backupdone := &model.Message{ApplicationID: backupServer.ID, Message: "backup done", Title: "backup", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(backupdone))
	assert.NotEqual(s.T(), 0, backupdone.ID)

	messages, err = s.db.GetMessageByID(backupdone.ID)
	require.NoError(s.T(), err)
	assertEquals(s.T(), messages, backupdone)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	loginServer := &model.Application{UserID: user.ID, Token: "A0000000001", Name: "loginserver"}
	require.NoError(s.T(), s.db.CreateApplication(loginServer))
	assert.NotEqual(s.T(), 0, loginServer.ID)

	logindone := &model.Message{ApplicationID: loginServer.ID, Message: "login done", Title: "login", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(logindone))
	assert.NotEqual(s.T(), 0, logindone.ID)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], logindone)
	assertEquals(s.T(), msgs[1], backupdone)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	loginfailed := &model.Message{ApplicationID: loginServer.ID, Message: "login failed", Title: "login", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(loginfailed))
	assert.NotEqual(s.T(), 0, loginfailed.ID)

	msgs, err = s.db.GetMessagesByApplication(backupServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], backupdone)

	msgs, err = s.db.GetMessagesByApplication(loginServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], loginfailed)
	assertEquals(s.T(), msgs[1], logindone)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 3)
	assertEquals(s.T(), msgs[0], loginfailed)
	assertEquals(s.T(), msgs[1], logindone)
	assertEquals(s.T(), msgs[2], backupdone)

	backupfailed := &model.Message{ApplicationID: backupServer.ID, Message: "backup failed", Title: "backup", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(backupfailed))
	assert.NotEqual(s.T(), 0, backupfailed.ID)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 4)
	assertEquals(s.T(), msgs[0], backupfailed)
	assertEquals(s.T(), msgs[1], loginfailed)
	assertEquals(s.T(), msgs[2], logindone)
	assertEquals(s.T(), msgs[3], backupdone)

	msgs, err = s.db.GetMessagesByApplication(loginServer.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], loginfailed)
	assertEquals(s.T(), msgs[1], logindone)

	require.NoError(s.T(), s.db.DeleteMessagesByApplication(loginServer.ID))
	msgs, err = s.db.GetMessagesByApplication(loginServer.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
	assertEquals(s.T(), msgs[0], backupfailed)
	assertEquals(s.T(), msgs[1], backupdone)

	logindone = &model.Message{ApplicationID: loginServer.ID, Message: "login done", Title: "login", Priority: 1, Date: time.Now()}
	require.NoError(s.T(), s.db.CreateMessage(logindone))
	assert.NotEqual(s.T(), 0, logindone.ID)

	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 3)
	assertEquals(s.T(), msgs[0], logindone)
	assertEquals(s.T(), msgs[1], backupfailed)
	assertEquals(s.T(), msgs[2], backupdone)

	s.db.DeleteMessagesByUser(user.ID)
	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)

	logout := &model.Message{ApplicationID: loginServer.ID, Message: "logout success", Title: "logout", Priority: 1, Date: time.Now()}
	s.db.CreateMessage(logout)
	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assertEquals(s.T(), msgs[0], logout)

	require.NoError(s.T(), s.db.DeleteMessageByID(logout.ID))
	msgs, err = s.db.GetMessagesByUser(user.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), msgs)
}

func (s *DatabaseSuite) TestGetMessagesSince() {
	user := &model.User{Name: "test", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))

	app := &model.Application{UserID: user.ID, Token: "A0000000000"}
	app2 := &model.Application{UserID: user.ID, Token: "A0000000001"}
	require.NoError(s.T(), s.db.CreateApplication(app))
	require.NoError(s.T(), s.db.CreateApplication(app2))

	curDate := time.Now()
	for i := 1; i <= 500; i++ {
		s.db.CreateMessage(&model.Message{ApplicationID: app.ID, Message: "abc", Date: curDate.Add(time.Duration(i) * time.Second)})
		s.db.CreateMessage(&model.Message{ApplicationID: app2.ID, Message: "abc", Date: curDate.Add(time.Duration(i) * time.Second)})
	}

	actual, err := s.db.GetMessagesByUserSince(user.ID, 50, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 1000, 951, 1)

	actual, err = s.db.GetMessagesByUserSince(user.ID, 50, 951)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 950, 901, 1)

	actual, err = s.db.GetMessagesByUserSince(user.ID, 100, 951)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 100)
	hasIDInclusiveBetween(s.T(), actual, 950, 851, 1)

	actual, err = s.db.GetMessagesByUserSince(user.ID, 100, 51)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 50, 1, 1)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 50, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 999, 901, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 50, 901)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 899, 801, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 100, 666)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 100)
	hasIDInclusiveBetween(s.T(), actual, 665, 467, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app.ID, 100, 101)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 99, 1, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 50, 0)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 1000, 902, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 50, 902)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 900, 802, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 100, 667)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 100)
	hasIDInclusiveBetween(s.T(), actual, 666, 468, 2)

	actual, err = s.db.GetMessagesByApplicationSince(app2.ID, 100, 102)
	require.NoError(s.T(), err)
	assert.Len(s.T(), actual, 50)
	hasIDInclusiveBetween(s.T(), actual, 100, 2, 2)
}

func hasIDInclusiveBetween(t *testing.T, msgs []*model.Message, from, to, decrement int) {
	index := 0
	for expectedID := from; expectedID >= to; expectedID -= decrement {
		if !assert.Equal(t, uint(expectedID), msgs[index].ID) {
			break
		}
		index++
	}
	assert.Equal(t, index, len(msgs), "not all entries inside msgs were checked")
}

// assertEquals compares messages and correctly check dates.
func assertEquals(t *testing.T, left, right *model.Message) {
	assert.Equal(t, left.Date.Unix(), right.Date.Unix())
	left.Date = right.Date
	assert.Equal(t, left, right)
}

func (s *DatabaseSuite) TestCreateMessagesBatch() {
	user := &model.User{Name: "batchuser", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A0000000002", Name: "batchapp"}
	require.NoError(s.T(), s.db.CreateApplication(app))

	messages := []*model.Message{
		{ApplicationID: app.ID, Message: "first", Title: "t1", Priority: 1, Date: time.Now()},
		{ApplicationID: app.ID, Message: "second", Title: "t2", Priority: 2, Date: time.Now()},
		{ApplicationID: app.ID, Message: "third", Title: "t3", Priority: 3, Date: time.Now()},
	}
	record := &model.MessageBatchRecord{ApplicationID: app.ID, IdempotencyKey: "run-1"}
	snapshotCalled := false
	err := s.db.CreateMessages(messages, record, func(created []*model.Message) ([]byte, error) {
		snapshotCalled = true
		assert.Equal(s.T(), messages, created)
		return []byte(`{"key":"run-1"}`), nil
	})
	require.NoError(s.T(), err)
	assert.True(s.T(), snapshotCalled)

	// IDs are assigned in input order.
	assert.Equal(s.T(), uint(1), messages[0].ID)
	assert.Equal(s.T(), uint(2), messages[1].ID)
	assert.Equal(s.T(), uint(3), messages[2].ID)

	stored, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), stored, 3)
	assert.Equal(s.T(), "third", stored[0].Message)
	assert.Equal(s.T(), "first", stored[2].Message)

	batchRecord, err := s.db.GetMessageBatch(app.ID, "run-1")
	require.NoError(s.T(), err)
	require.NotNil(s.T(), batchRecord)
	assert.Equal(s.T(), []byte(`{"key":"run-1"}`), batchRecord.ResponseSnapshot)

	missing, err := s.db.GetMessageBatch(app.ID, "unknown")
	require.NoError(s.T(), err)
	assert.Nil(s.T(), missing)
}

func (s *DatabaseSuite) TestCreateMessagesBatch_rollsBackOnFailure() {
	user := &model.User{Name: "rollbackuser", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A0000000003", Name: "rollbackapp"}
	require.NoError(s.T(), s.db.CreateApplication(app))

	injected := errors.New("boom")
	messages := []*model.Message{
		{ApplicationID: app.ID, Message: "first", Date: time.Now()},
		{ApplicationID: app.ID, Message: "second", Date: time.Now()},
	}
	err := s.db.inTransaction(func(tx *gorm.DB) error {
		if createErr := tx.Create(messages).Error; createErr != nil {
			return createErr
		}
		assert.NotZero(s.T(), messages[0].ID)
		return injected
	})
	assert.ErrorIs(s.T(), err, injected)

	stored, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), stored)

	// A following successful batch starts from a clean table; rollback must not
	// have left any visible rows.
	retry := []*model.Message{{ApplicationID: app.ID, Message: "after-rollback", Date: time.Now()}}
	require.NoError(s.T(), s.db.CreateMessages(retry, nil, nil))
	assert.Len(s.T(), retry, 1)
	assert.NotZero(s.T(), retry[0].ID)
}

func (s *DatabaseSuite) TestCreateMessagesBatch_duplicateKeyIsRejected() {
	user := &model.User{Name: "dupeuser", Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A0000000004", Name: "dupeapp"}
	require.NoError(s.T(), s.db.CreateApplication(app))
	otherApp := &model.Application{UserID: user.ID, Token: "A0000000005", Name: "otherapp"}
	require.NoError(s.T(), s.db.CreateApplication(otherApp))

	first := []*model.Message{{ApplicationID: app.ID, Message: "one", Date: time.Now()}}
	require.NoError(s.T(), s.db.CreateMessages(first,
		&model.MessageBatchRecord{ApplicationID: app.ID, IdempotencyKey: "same-key"},
		func(created []*model.Message) ([]byte, error) { return []byte("{}"), nil }))

	// The same key for the same application collides and rolls everything back.
	conflictingMessages := []*model.Message{{ApplicationID: app.ID, Message: "two", Date: time.Now()}}
	err := s.db.CreateMessages(conflictingMessages,
		&model.MessageBatchRecord{ApplicationID: app.ID, IdempotencyKey: "same-key"},
		func(created []*model.Message) ([]byte, error) { return []byte("{}"), nil })
	assert.ErrorIs(s.T(), err, gorm.ErrDuplicatedKey)

	stored, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), stored, 1)
	assert.Equal(s.T(), "one", stored[0].Message)

	// The key is scoped per application, so another app may reuse it.
	otherMessages := []*model.Message{{ApplicationID: otherApp.ID, Message: "three", Date: time.Now()}}
	err = s.db.CreateMessages(otherMessages,
		&model.MessageBatchRecord{ApplicationID: otherApp.ID, IdempotencyKey: "same-key"},
		func(created []*model.Message) ([]byte, error) { return []byte("{}"), nil })
	assert.NoError(s.T(), err)
	otherStored, err := s.db.GetMessagesByApplication(otherApp.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), otherStored, 1)
}
