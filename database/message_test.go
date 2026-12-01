package database

import (
	"sync"
	"testing"
	"time"

	"github.com/gotify/server/v3/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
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

func (s *DatabaseSuite) TestCreateMessageIdempotent_withoutKey_alwaysCreates() {
	app := s.createApp("A0000000000")

	for i := 0; i < 2; i++ {
		msg := &model.Message{ApplicationID: app.ID, Message: "same content"}
		created, result, err := s.db.CreateMessageIdempotent(msg, "")
		require.NoError(s.T(), err)
		assert.True(s.T(), created)
		assert.Equal(s.T(), msg, result)
		assert.Nil(s.T(), result.IdempotencyKey)
		assert.Empty(s.T(), result.IdempotencyHash)
	}

	msgs, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 2)
}

func (s *DatabaseSuite) TestCreateMessageIdempotent_sameKeyAndContent_returnsFirst() {
	app := s.createApp("A0000000000")

	first := &model.Message{ApplicationID: app.ID, Message: "hello", Title: "title", Priority: 1}
	created, result, err := s.db.CreateMessageIdempotent(first, "key-1")
	require.NoError(s.T(), err)
	assert.True(s.T(), created)
	assert.Equal(s.T(), first, result)
	assert.NotZero(s.T(), result.ID)
	assert.Equal(s.T(), "key-1", *result.IdempotencyKey)

	retry := &model.Message{ApplicationID: app.ID, Message: "hello", Title: "title", Priority: 1}
	created, result, err = s.db.CreateMessageIdempotent(retry, "key-1")
	require.NoError(s.T(), err)
	assert.False(s.T(), created, "a retry must not create a new message")
	assert.Equal(s.T(), first.ID, result.ID, "the initially created message is returned")
	assert.Equal(s.T(), first.Date, result.Date)

	msgs, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1, "the retry must not be stored")
}

func (s *DatabaseSuite) TestCreateMessageIdempotent_sameKeyDifferentContent_conflict() {
	app := s.createApp("A0000000000")

	first := &model.Message{ApplicationID: app.ID, Message: "hello"}
	created, _, err := s.db.CreateMessageIdempotent(first, "key-1")
	require.NoError(s.T(), err)
	assert.True(s.T(), created)

	for _, conflicting := range []*model.Message{
		{ApplicationID: app.ID, Message: "other message"},
		{ApplicationID: app.ID, Message: "hello", Title: "other title"},
		{ApplicationID: app.ID, Message: "hello", Priority: 5},
		{ApplicationID: app.ID, Message: "hello", Extras: []byte(`{"a":1}`)},
	} {
		created, result, err := s.db.CreateMessageIdempotent(conflicting, "key-1")
		require.ErrorIs(s.T(), err, model.ErrIdempotencyKeyConflict)
		assert.False(s.T(), created)
		assert.Nil(s.T(), result)
	}

	msgs, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1, "conflicting retries must not be stored")
}

func (s *DatabaseSuite) TestCreateMessageIdempotent_differentApplications_sameKey() {
	app1 := s.createApp("A0000000000")
	app2 := s.createApp("A0000000001")

	created, msg1, err := s.db.CreateMessageIdempotent(&model.Message{ApplicationID: app1.ID, Message: "hello"}, "shared-key")
	require.NoError(s.T(), err)
	assert.True(s.T(), created)

	created, msg2, err := s.db.CreateMessageIdempotent(&model.Message{ApplicationID: app2.ID, Message: "hello"}, "shared-key")
	require.NoError(s.T(), err)
	assert.True(s.T(), created, "the same key may be used independently by another application")
	assert.NotEqual(s.T(), msg1.ID, msg2.ID)

	msgs1, err := s.db.GetMessagesByApplication(app1.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs1, 1)
	msgs2, err := s.db.GetMessagesByApplication(app2.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs2, 1)
}

func (s *DatabaseSuite) TestCreateMessageIdempotent_concurrentRetries_createOne() {
	app := s.createApp("A0000000000")

	const requests = 10
	var wg sync.WaitGroup
	results := make([]*model.Message, requests)
	errs := make([]error, requests)
	createdCount := int64(0)
	var mu sync.Mutex

	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			msg := &model.Message{ApplicationID: app.ID, Message: "concurrent", Title: "title"}
			created, result, err := s.db.CreateMessageIdempotent(msg, "concurrent-key")
			results[i] = result
			errs[i] = err
			if err == nil && created {
				mu.Lock()
				createdCount++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	for i := 0; i < requests; i++ {
		require.NoError(s.T(), errs[i], "request %d", i)
		require.NotNil(s.T(), results[i], "request %d", i)
	}
	assert.Equal(s.T(), int64(1), createdCount, "only one request may create the message")
	for i := 1; i < requests; i++ {
		assert.Equal(s.T(), results[0].ID, results[i].ID, "all retries return the same message")
	}

	msgs, err := s.db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1, "concurrent retries must store only one message")
}

func (s *DatabaseSuite) TestCreateMessageIdempotent_survivesReopen() {
	path := s.tmpDir.Path("idempotency.db")
	db, err := New("sqlite3", path, "defaultUser", "defaultPass", 5, false, fixedNow)
	require.NoError(s.T(), err)
	user := &model.User{Name: "test", Pass: []byte{1}}
	require.NoError(s.T(), db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: "A0000000000"}
	require.NoError(s.T(), db.CreateApplication(app))

	created, first, err := db.CreateMessageIdempotent(&model.Message{ApplicationID: app.ID, Message: "hello"}, "restart-key")
	require.NoError(s.T(), err)
	assert.True(s.T(), created)
	db.Close()

	db, err = New("sqlite3", path, "defaultUser", "defaultPass", 5, false, fixedNow)
	require.NoError(s.T(), err)
	defer db.Close()

	created, result, err := db.CreateMessageIdempotent(&model.Message{ApplicationID: app.ID, Message: "hello"}, "restart-key")
	require.NoError(s.T(), err)
	assert.False(s.T(), created, "the key must still be known after a restart")
	assert.Equal(s.T(), first.ID, result.ID)

	_, _, err = db.CreateMessageIdempotent(&model.Message{ApplicationID: app.ID, Message: "other"}, "restart-key")
	require.ErrorIs(s.T(), err, model.ErrIdempotencyKeyConflict)

	msgs, err := db.GetMessagesByApplication(app.ID)
	require.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
}

func (s *DatabaseSuite) TestCreateMessageIdempotent_upgradesExistingMessagesTable() {
	path := s.tmpDir.Path("upgrade.db")

	// Simulate a database created before idempotency support existed.
	oldDB, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(s.T(), err)
	require.NoError(s.T(), oldDB.Migrator().CreateTable(new(model.User), new(model.Application)))
	oldMessages := &struct {
		ID            uint `gorm:"autoIncrement;primaryKey;index"`
		ApplicationID uint
		Message       string `gorm:"type:text"`
		Title         string `gorm:"type:text"`
		Priority      int
		Extras        []byte
		Date          time.Time
	}{}
	require.NoError(s.T(), oldDB.Table("messages").Migrator().CreateTable(oldMessages))
	require.NoError(s.T(), oldDB.Create(&model.User{Name: "old", Pass: []byte{1}}).Error)
	require.NoError(s.T(), oldDB.Create(&model.Application{ID: 1, UserID: 1, Token: "A0000000000"}).Error)
	require.NoError(s.T(), oldDB.Table("messages").Create(map[string]any{
		"application_id": 1, "message": "old message", "title": "", "priority": 0, "extras": []byte{}, "date": fixedNow(),
	}).Error)
	sqlDB, err := oldDB.DB()
	require.NoError(s.T(), err)
	require.NoError(s.T(), sqlDB.Close())

	db, err := New("sqlite3", path, "defaultUser", "defaultPass", 5, false, fixedNow)
	require.NoError(s.T(), err)
	defer db.Close()

	// The legacy message survives the migration.
	msgs, err := db.GetMessagesByApplication(1)
	require.NoError(s.T(), err)
	require.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), "old message", msgs[0].Message)
	assert.Nil(s.T(), msgs[0].IdempotencyKey)

	created, first, err := db.CreateMessageIdempotent(&model.Message{ApplicationID: 1, Message: "hello"}, "upgrade-key")
	require.NoError(s.T(), err)
	assert.True(s.T(), created)

	created, result, err := db.CreateMessageIdempotent(&model.Message{ApplicationID: 1, Message: "hello"}, "upgrade-key")
	require.NoError(s.T(), err)
	assert.False(s.T(), created, "idempotency must work after upgrading an existing database")
	assert.Equal(s.T(), first.ID, result.ID)
}

func (s *DatabaseSuite) createApp(token string) *model.Application {
	user := &model.User{Name: "user" + token, Pass: []byte{1}}
	require.NoError(s.T(), s.db.CreateUser(user))
	app := &model.Application{UserID: user.ID, Token: token}
	require.NoError(s.T(), s.db.CreateApplication(app))
	return app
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
