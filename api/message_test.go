package api

import (
	"encoding/json"
	"errors"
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
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

func mustApp(t *testing.T, db *testdb.Database, token string) *model.Application {
	app, err := db.GetApplicationByToken(token)
	require.NoError(t, err)
	require.NotNil(t, app)
	return app
}

func TestMessageSuite(t *testing.T) {
	suite.Run(t, new(MessageSuite))
}

type MessageSuite struct {
	suite.Suite
	db              *testdb.Database
	a               *MessageAPI
	ctx             *gin.Context
	recorder        *httptest.ResponseRecorder
	notifiedMessage *model.MessageExternal
	notifiedBatch   []*model.MessageExternal
}

func (s *MessageSuite) BeforeTest(suiteName, testName string) {
	mode.Set(mode.TestDev)
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/irrelevant", nil)
	s.db = testdb.NewDB(s.T())
	s.notifiedMessage = nil
	s.notifiedBatch = nil
	s.a = &MessageAPI{DB: s.db, Notifier: s}
}

func (s *MessageSuite) AfterTest(string, string) {
	s.db.Close()
}

func (s *MessageSuite) Notify(userID uint, msg *model.MessageExternal) {
	s.notifiedMessage = msg
	s.notifiedBatch = append(s.notifiedBatch, msg)
}

func (s *MessageSuite) Test_ensureCorrectJsonRepresentation() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")

	actual := &model.PagedMessages{
		Paging: model.Paging{Limit: 5, Since: 122, Size: 5, Next: "/message?limit=5&since=122"},
		Messages: []*model.MessageExternal{{ID: 55, ApplicationID: 2, Message: "hi", Title: "hi", Date: t, Priority: intPtr(4), Extras: map[string]any{
			"test::string": "string",
			"test::array":  []any{1, 2, 3},
			"test::int":    1,
			"test::float":  0.5,
		}}},
	}
	test.JSONEquals(s.T(), actual, `{"paging": {"limit":5, "since": 122, "size": 5, "next": "/message?limit=5&since=122"},
                                              "messages": [{"id":55,"appid":2,"message":"hi","title":"hi","priority":4,"date":"2017-01-02T00:00:00Z","extras":{"test::string":"string","test::array":[1,2,3],"test::int":1,"test::float":0.5}}]}`)
}

func (s *MessageSuite) Test_GetMessages() {
	user := s.db.User(5)
	first := user.App(1).NewMessage(1)
	second := user.App(2).NewMessage(2)
	firstExternal := toExternalMessage(&first)
	secondExternal := toExternalMessage(&second)

	test.WithUser(s.ctx, 5)
	s.a.GetMessages(s.ctx)

	expected := &model.PagedMessages{
		Paging:   model.Paging{Limit: 100, Size: 2, Next: ""},
		Messages: []*model.MessageExternal{secondExternal, firstExternal},
	}

	test.BodyEquals(s.T(), expected, s.recorder)
}

func (s *MessageSuite) Test_GetMessages_WithLimit_ReturnsNext() {
	user := s.db.User(5)
	app1 := user.App(1)
	app2 := user.App(2)
	var messages []*model.Message
	for i := 100; i >= 1; i -= 2 {
		one := app2.NewMessage(uint(i))
		two := app1.NewMessage(uint(i - 1))
		messages = append(messages, &one, &two)
	}

	s.withURL("http", "example.com", "/messages", "limit=5")
	test.WithUser(s.ctx, 5)
	s.a.GetMessages(s.ctx)

	// Since: entries with ids from 100 - 96 will be returned (5 entries)
	expected := &model.PagedMessages{
		Paging:   model.Paging{Limit: 5, Size: 5, Since: 96, Next: "/messages?limit=5&since=96"},
		Messages: toExternalMessages(messages[:5]),
	}

	test.BodyEquals(s.T(), expected, s.recorder)
}

func (s *MessageSuite) Test_GetMessages_WithLimit_WithSince_ReturnsNext() {
	user := s.db.User(5)
	app1 := user.App(1)
	app2 := user.App(2)
	var messages []*model.Message
	for i := 100; i >= 1; i -= 2 {
		one := app2.NewMessage(uint(i))
		two := app1.NewMessage(uint(i - 1))
		messages = append(messages, &one, &two)
	}

	s.withURL("http", "example.com", "/messages", "limit=13&since=55")
	test.WithUser(s.ctx, 5)
	s.a.GetMessages(s.ctx)

	// Since: entries with ids from 54 - 42 will be returned (13 entries)
	expected := &model.PagedMessages{
		Paging:   model.Paging{Limit: 13, Size: 13, Since: 42, Next: "/messages?limit=13&since=42"},
		Messages: toExternalMessages(messages[46 : 46+13]),
	}
	test.BodyEquals(s.T(), expected, s.recorder)
}

func (s *MessageSuite) Test_GetMessages_BadRequestOnInvalidLimit() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withURL("http", "example.com", "/messages", "limit=555")
	s.a.GetMessages(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *MessageSuite) Test_GetMessages_BadRequestOnInvalidLimit_Negative() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withURL("http", "example.com", "/messages", "limit=-5")
	s.a.GetMessages(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *MessageSuite) Test_GetMessagesWithToken_InvalidLimit_BadRequest() {
	s.db.User(4).App(2).NewMessage(1)

	test.WithUser(s.ctx, 4)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.withURL("http", "example.com", "/messages", "limit=555")
	s.a.GetMessagesWithApplication(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *MessageSuite) Test_GetMessagesWithToken() {
	msg := s.db.User(4).App(2).NewMessage(1)

	test.WithUser(s.ctx, 4)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.a.GetMessagesWithApplication(s.ctx)

	expected := &model.PagedMessages{
		Paging:   model.Paging{Limit: 100, Size: 1, Next: ""},
		Messages: toExternalMessages([]*model.Message{&msg}),
	}

	test.BodyEquals(s.T(), expected, s.recorder)
}

func (s *MessageSuite) Test_GetMessagesWithToken_WithLimit_ReturnsNext() {
	user := s.db.User(5)
	app1 := user.App(2)
	var messages []*model.Message
	for i := 100; i >= 1; i-- {
		msg := app1.NewMessage(uint(i))
		messages = append(messages, &msg)
	}

	s.withURL("http", "example.com", "/app/2/message", "limit=9")
	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.a.GetMessagesWithApplication(s.ctx)

	// Since: entries with ids from 100 - 92 will be returned (9 entries)
	expected := &model.PagedMessages{
		Paging:   model.Paging{Limit: 9, Size: 9, Since: 92, Next: "/app/2/message?limit=9&since=92"},
		Messages: toExternalMessages(messages[:9]),
	}

	test.BodyEquals(s.T(), expected, s.recorder)
}

func (s *MessageSuite) Test_GetMessagesWithToken_WithLimit_WithSince_ReturnsNext() {
	user := s.db.User(5)
	app1 := user.App(2)
	var messages []*model.Message
	for i := 100; i >= 1; i-- {
		msg := app1.NewMessage(uint(i))
		messages = append(messages, &msg)
	}

	s.withURL("http", "example.com", "/app/2/message", "limit=13&since=55")
	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.a.GetMessagesWithApplication(s.ctx)

	// Since: entries with ids from 54 - 42 will be returned (13 entries)
	expected := &model.PagedMessages{
		Paging:   model.Paging{Limit: 13, Size: 13, Since: 42, Next: "/app/2/message?limit=13&since=42"},
		Messages: toExternalMessages(messages[46 : 46+13]),
	}
	test.BodyEquals(s.T(), expected, s.recorder)
}

func (s *MessageSuite) Test_GetMessagesWithToken_withWrongUser_expectNotFound() {
	s.db.User(4)
	s.db.User(5).App(2).Message(66)

	test.WithUser(s.ctx, 4)
	s.ctx.Params = gin.Params{{Key: "id", Value: "2"}}
	s.a.GetMessagesWithApplication(s.ctx)

	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *MessageSuite) Test_DeleteMessage_invalidID() {
	s.ctx.Params = gin.Params{{Key: "id", Value: "string"}}

	s.a.DeleteMessage(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *MessageSuite) Test_DeleteMessage_notExistingID() {
	s.db.User(1).App(5).Message(55)

	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.DeleteMessage(s.ctx)

	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *MessageSuite) Test_DeleteMessage_existingIDButNotOwner() {
	s.db.User(1).App(10).Message(100)
	s.db.User(2)

	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "100"}}
	s.a.DeleteMessage(s.ctx)

	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *MessageSuite) Test_DeleteMessage() {
	s.db.User(6).App(1).Message(50)

	test.WithUser(s.ctx, 6)
	s.ctx.Params = gin.Params{{Key: "id", Value: "50"}}
	s.a.DeleteMessage(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageNotExist(50)
}

func (s *MessageSuite) Test_DeleteMessageWithID() {
	s.db.User(2).AppWithToken(5, "mytoken").Message(55)

	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "5"}}
	s.a.DeleteMessageWithApplication(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageNotExist(55)
}

func (s *MessageSuite) Test_DeleteMessageWithToken_notExistingID() {
	s.db.User(2).AppWithToken(1, "wrong").Message(1)

	test.WithUser(s.ctx, 2)
	s.ctx.Params = gin.Params{{Key: "id", Value: "55"}}
	s.a.DeleteMessageWithApplication(s.ctx)

	s.db.AssertMessageExist(1)
	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *MessageSuite) Test_DeleteMessageWithToken_notOwner() {
	s.db.User(4)
	s.db.User(2).App(55).Message(5)

	test.WithUser(s.ctx, 4)
	s.ctx.Params = gin.Params{{Key: "id", Value: "55"}}
	s.a.DeleteMessageWithApplication(s.ctx)

	s.db.AssertMessageExist(5)
	assert.Equal(s.T(), 404, s.recorder.Code)
}

func (s *MessageSuite) Test_DeleteMessages() {
	userBuilder := s.db.User(4)
	userBuilder.App(5).Message(5).Message(6)
	userBuilder.App(2).Message(7).Message(8)
	s.db.User(5).App(7).Message(22)

	test.WithUser(s.ctx, 4)
	s.a.DeleteMessages(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	s.db.AssertMessageExist(22)
	s.db.AssertMessageNotExist(5, 6, 7, 8)
}

func (s *MessageSuite) Test_CreateMessage_onJson_allParams() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")

	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(7, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"title": "mytitle", "message": "mymessage", "priority": 1}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(7)
	assert.NoError(s.T(), err)
	expected := &model.MessageExternal{ID: 1, ApplicationID: 7, Title: "mytitle", Message: "mymessage", Priority: intPtr(1), Date: t}
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), expected, s.notifiedMessage)
}

func (s *MessageSuite) Test_CreateMessage_WithDefaultPriority() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")

	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithTokenAndDefaultPriority(8, "app-token", 5))
	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"title": "mytitle", "message": "mymessage"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	expected := &model.MessageExternal{ID: 1, ApplicationID: 8, Title: "mytitle", Message: "mymessage", Priority: intPtr(5), Date: t}
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), expected, s.notifiedMessage)
}

func (s *MessageSuite) Test_CreateMessage_WithTitle() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(5, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"title": "mytitle", "message": "mymessage"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(5)
	assert.NoError(s.T(), err)
	expected := &model.MessageExternal{ID: 1, ApplicationID: 5, Title: "mytitle", Message: "mymessage", Date: t, Priority: intPtr(0)}
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), expected, s.notifiedMessage)
}

func (s *MessageSuite) Test_CreateMessage_failWhenNoMessage() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(1, "app-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"title": "mytitle"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	if msgs, err := s.db.GetMessagesByApplication(1); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Nil(s.T(), s.notifiedMessage)
}

func (s *MessageSuite) Test_CreateMessage_WithoutTitle() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithTokenAndName(8, "app-token", "Application name"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"message": "mymessage"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), "Application name", msgs[0].Title)
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), "mymessage", s.notifiedMessage.Message)
}

func (s *MessageSuite) Test_CreateMessage_WithBlankTitle() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithTokenAndName(8, "app-token", "Application name"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"message": "mymessage", "title": "  "}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), "Application name", msgs[0].Title)
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), "mymessage", msgs[0].Message)
}

func (s *MessageSuite) Test_CreateMessage_IgnoreID() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithTokenAndName(8, "app-token", "Application name"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"message": "mymessage", "id": 1337}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assert.NotEqual(s.T(), msgs[0].ID, uint(1337))
	assert.Equal(s.T(), 200, s.recorder.Code)
}

func (s *MessageSuite) Test_CreateMessage_WithExtras() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithTokenAndName(8, "app-token", "Application name"))

	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"message": "mymessage", "title": "msg with extras", "extras": {"gotify::test":{"int":1,"float":0.5,"string":"test","array":[1,2,3]}}}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	expected := &model.MessageExternal{
		ID:            1,
		ApplicationID: 8,
		Message:       "mymessage",
		Title:         "msg with extras",
		Date:          t,
		Priority:      intPtr(0),
		Extras: map[string]any{
			"gotify::test": map[string]any{
				"string": "test",
				"array":  []any{float64(1), float64(2), float64(3)},
				"int":    float64(1),
				"float":  float64(0.5),
			},
		},
	}
	assert.Len(s.T(), msgs, 1)

	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))

	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), uint(1), s.notifiedMessage.ID)
}

func (s *MessageSuite) Test_CreateMessage_failWhenPriorityNotNumber() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(8, "app-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"title": "mytitle", "message": "mymessage", "priority": "asd"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Nil(s.T(), s.notifiedMessage)
	if msgs, err := s.db.GetMessagesByApplication(1); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
}

func (s *MessageSuite) Test_CreateMessage_onQueryData() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(2, "app-token"))

	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	s.ctx.Request = httptest.NewRequest("POST", "/message?title=mytitle&message=mymessage&priority=1", nil)
	s.ctx.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	s.a.CreateMessage(s.ctx)

	expected := &model.MessageExternal{ID: 1, ApplicationID: 2, Title: "mytitle", Message: "mymessage", Priority: intPtr(1), Date: t}

	msgs, err := s.db.GetMessagesByApplication(2)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), uint(1), s.notifiedMessage.ID)
}

func (s *MessageSuite) Test_CreateMessage_onFormData() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(99, "app-token"))

	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`title=mytitle&message=mymessage&priority=1`))
	s.ctx.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	s.a.CreateMessage(s.ctx)

	expected := &model.MessageExternal{ID: 1, ApplicationID: 99, Title: "mytitle", Message: "mymessage", Priority: intPtr(1), Date: t}
	msgs, err := s.db.GetMessagesByApplication(99)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), uint(1), s.notifiedMessage.ID)
}

func (s *MessageSuite) Test_CreateMessage_clientToken_usesBodyAppId() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	user := s.db.User(4)
	user.NewAppWithToken(7, "app-token")
	auth.RegisterClient(s.ctx, user.NewClientWithToken(1, "client-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"appid": 7, "title": "mytitle", "message": "mymessage", "priority": 1}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(7)
	assert.NoError(s.T(), err)
	expected := &model.MessageExternal{ID: 1, ApplicationID: 7, Title: "mytitle", Message: "mymessage", Priority: intPtr(1), Date: t}
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), expected, s.notifiedMessage)
}

func (s *MessageSuite) Test_CreateMessage_clientToken_missingAppId_400() {
	user := s.db.User(4)
	user.NewAppWithToken(7, "app-token")
	auth.RegisterClient(s.ctx, user.NewClientWithToken(1, "client-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"title": "mytitle", "message": "mymessage"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Nil(s.T(), s.notifiedMessage)
	if msgs, err := s.db.GetMessagesByApplication(7); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
}

func (s *MessageSuite) Test_CreateMessage_clientToken_appNotOwned_400() {
	s.db.User(5).NewAppWithToken(7, "other-app-token")
	auth.RegisterClient(s.ctx, s.db.User(4).NewClientWithToken(1, "client-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"appid": 7, "message": "mymessage"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Nil(s.T(), s.notifiedMessage)
	if msgs, err := s.db.GetMessagesByApplication(7); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
}

func (s *MessageSuite) Test_CreateMessage_clientToken_unknownAppId_400() {
	auth.RegisterClient(s.ctx, s.db.User(4).NewClientWithToken(1, "client-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"appid": 999, "message": "mymessage"}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Nil(s.T(), s.notifiedMessage)
}

func (s *MessageSuite) Test_CreateMessage_basicAuth_usesBodyAppId() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	s.db.User(4).NewAppWithToken(7, "app-token")
	test.WithUser(s.ctx, 4)

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"appid": 7, "title": "mytitle", "message": "mymessage", "priority": 1}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(7)
	assert.NoError(s.T(), err)
	expected := &model.MessageExternal{ID: 1, ApplicationID: 7, Title: "mytitle", Message: "mymessage", Priority: intPtr(1), Date: t}
	assert.Len(s.T(), msgs, 1)
	assert.Equal(s.T(), expected, toExternalMessage(msgs[0]))
	assert.Equal(s.T(), 200, s.recorder.Code)
	assert.Equal(s.T(), expected, s.notifiedMessage)
}

func (s *MessageSuite) Test_CreateMessage_appToken_ignoresBodyAppId() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	user := s.db.User(4)
	user.NewAppWithToken(7, "other-app-token")
	auth.RegisterApplication(s.ctx, user.NewAppWithToken(8, "app-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message", strings.NewReader(`{"appid": 7, "title": "mytitle", "message": "mymessage", "priority": 1}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessage(s.ctx)

	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 1)
	if msgs7, err := s.db.GetMessagesByApplication(7); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs7)
	}
	assert.Equal(s.T(), 200, s.recorder.Code)
}

func (s *MessageSuite) Test_CreateMessages_happyPath_storesInOrderAndNotifiesInOrder() {
	t, _ := time.Parse("2006/01/02", "2017/01/02")
	timeNow = func() time.Time { return t }
	defer func() { timeNow = time.Now }()

	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithTokenAndName(8, "app-token", "Application name"))
	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{
		"key": "alert-run-1",
		"messages": [
			{"title": "first", "message": "m1", "priority": 1, "extras": {"gotify::test": {"int": 1}}},
			{"message": "m2"},
			{"title": "third", "message": "m3", "priority": 5}
		]
	}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	msgs, err := s.db.GetMessagesByApplication(8)
	assert.NoError(s.T(), err)
	assert.Len(s.T(), msgs, 3)
	// IDs are assigned in input order and are consecutive.
	assert.Equal(s.T(), uint(1), msgs[2].ID)
	assert.Equal(s.T(), uint(2), msgs[1].ID)
	assert.Equal(s.T(), uint(3), msgs[0].ID)

	expected := &model.MessageBatch{
		Key: "alert-run-1",
		Messages: []*model.MessageExternal{
			{ID: 1, ApplicationID: 8, Title: "first", Message: "m1", Priority: intPtr(1), Date: t, Extras: map[string]any{"gotify::test": map[string]any{"int": float64(1)}}},
			{ID: 2, ApplicationID: 8, Title: "Application name", Message: "m2", Priority: intPtr(0), Date: t},
			{ID: 3, ApplicationID: 8, Title: "third", Message: "m3", Priority: intPtr(5), Date: t},
		},
	}
	actual := &model.MessageBatch{}
	assert.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), actual))
	assert.Equal(s.T(), expected, actual)
	assert.False(s.T(), actual.Replayed)

	// Notifications follow the request order and carry the same IDs.
	assert.Len(s.T(), s.notifiedBatch, 3)
	assert.Equal(s.T(), uint(1), s.notifiedBatch[0].ID)
	assert.Equal(s.T(), uint(2), s.notifiedBatch[1].ID)
	assert.Equal(s.T(), uint(3), s.notifiedBatch[2].ID)
	assert.Equal(s.T(), "m1", s.notifiedBatch[0].Message)
	assert.Equal(s.T(), "m2", s.notifiedBatch[1].Message)
	assert.Equal(s.T(), "m3", s.notifiedBatch[2].Message)
}

func (s *MessageSuite) Test_CreateMessages_secondMessageInvalid_rejectsWholeBatch() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(8, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{
		"messages": [
			{"title": "first", "message": "m1"},
			{"title": "second without message"},
			{"title": "third", "message": "m3"}
		]
	}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	// Nothing is stored and nothing is pushed when any message is invalid.
	if msgs, err := s.db.GetMessagesByApplication(8); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
	assert.Empty(s.T(), s.notifiedBatch)
}

func (s *MessageSuite) Test_CreateMessages_emptyBatch_isRejected() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(8, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{"messages": []}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	assert.Empty(s.T(), s.notifiedBatch)
}

func (s *MessageSuite) Test_CreateMessages_exceedingLimit_isRejected() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(8, "app-token"))
	entries := make([]string, MaxBatchMessages+1)
	for i := range entries {
		entries[i] = `{"message":"m"}`
	}
	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{"messages":[`+strings.Join(entries, ",")+`]}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	if msgs, err := s.db.GetMessagesByApplication(8); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
	assert.Empty(s.T(), s.notifiedBatch)
}

func (s *MessageSuite) Test_CreateMessages_databaseFailure_leavesNoMessagesAndNoStream() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(8, "app-token"))
	failingDB := &failingBatchDatabase{Database: s.db, failAfter: 2}
	s.a = &MessageAPI{DB: failingDB, Notifier: s}

	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{
		"messages": [
			{"message": "m1"},
			{"message": "m2"},
			{"message": "m3"}
		]
	}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")

	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 500, s.recorder.Code)
	// The transaction must have rolled back even though two rows were inserted.
	if msgs, err := s.db.GetMessagesByApplication(8); assert.NoError(s.T(), err) {
		assert.Empty(s.T(), msgs)
	}
	assert.Empty(s.T(), s.notifiedBatch)
}

func (s *MessageSuite) Test_CreateMessages_retryWithKey_replaysWithoutDuplicates() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(8, "app-token"))
	body := `{
		"key": "dedupe-key",
		"messages": [
			{"message": "m1"},
			{"message": "m2"}
		]
	}`

	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(body))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateMessages(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)

	first := &model.MessageBatch{}
	assert.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), first))
	assert.False(s.T(), first.Replayed)
	assert.Len(s.T(), first.Messages, 2)
	firstIDs := []uint{first.Messages[0].ID, first.Messages[1].ID}

	// Retry the exact same request with the same idempotency key.
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	auth.RegisterApplication(s.ctx, mustApp(s.T(), s.db, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(body))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	replayed := &model.MessageBatch{}
	assert.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), replayed))
	assert.True(s.T(), replayed.Replayed)
	assert.Equal(s.T(), firstIDs, []uint{replayed.Messages[0].ID, replayed.Messages[1].ID})

	// Still only the original two messages and only the first batch notified.
	if msgs, err := s.db.GetMessagesByApplication(8); assert.NoError(s.T(), err) {
		assert.Len(s.T(), msgs, 2)
	}
	assert.Len(s.T(), s.notifiedBatch, 2)
}

func (s *MessageSuite) Test_CreateMessages_sameKeyDifferentApplication_isNotReplayed() {
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(8, "app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{"key":"shared","messages":[{"message":"m1"}]}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateMessages(s.ctx)
	assert.Equal(s.T(), 200, s.recorder.Code)

	// Another application reusing the same key gets its own batch.
	auth.RegisterApplication(s.ctx, s.db.User(4).NewAppWithToken(9, "other-app-token"))
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	auth.RegisterApplication(s.ctx, mustApp(s.T(), s.db, "other-app-token"))
	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{"key":"shared","messages":[{"message":"m2"}]}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	replayed := &model.MessageBatch{}
	assert.NoError(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), replayed))
	assert.False(s.T(), replayed.Replayed)
	if msgs, err := s.db.GetMessagesByApplication(9); assert.NoError(s.T(), err) {
		assert.Len(s.T(), msgs, 1)
	}
}

func (s *MessageSuite) Test_CreateMessages_clientToken_mixedAppIds_isRejected() {
	user := s.db.User(4)
	user.NewAppWithToken(7, "app-token-7")
	user.NewAppWithToken(8, "app-token-8")
	auth.RegisterClient(s.ctx, user.NewClientWithToken(1, "client-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{
		"messages": [
			{"appid": 7, "message": "m1"},
			{"appid": 8, "message": "m2"}
		]
	}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	s.db.AssertMessageNotExist(1, 2)
	assert.Empty(s.T(), s.notifiedBatch)
}

func (s *MessageSuite) Test_CreateMessages_clientToken_usesBodyAppId() {
	user := s.db.User(4)
	user.NewAppWithToken(7, "app-token-7")
	auth.RegisterClient(s.ctx, user.NewClientWithToken(1, "client-token"))

	s.ctx.Request = httptest.NewRequest("POST", "/message/batch", strings.NewReader(`{
		"messages": [
			{"appid": 7, "message": "m1"},
			{"appid": 7, "message": "m2"}
		]
	}`))
	s.ctx.Request.Header.Set("Content-Type", "application/json")
	s.a.CreateMessages(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	if msgs, err := s.db.GetMessagesByApplication(7); assert.NoError(s.T(), err) {
		assert.Len(s.T(), msgs, 2)
	}
	assert.Len(s.T(), s.notifiedBatch, 2)
}

// failingBatchDatabase wraps the real database and aborts the batch
// transaction after failAfter messages have been created inside it.
type failingBatchDatabase struct {
	*testdb.Database
	failAfter int
}

func (f *failingBatchDatabase) CreateMessages(messages []*model.Message, record *model.MessageBatchRecord, buildSnapshot func(created []*model.Message) ([]byte, error)) error {
	return f.DB.Transaction(func(tx *gorm.DB) error {
		for i, msg := range messages {
			if i >= f.failAfter {
				return errors.New("injected failure during batch insert")
			}
			if err := tx.Create(msg).Error; err != nil {
				return err
			}
		}
		return errors.New("injected failure before commit")
	})
}

func (s *MessageSuite) withURL(scheme, host, path, query string) {
	s.ctx.Request.URL = &url.URL{Path: path, RawQuery: query}
	s.ctx.Set("location", &url.URL{Scheme: scheme, Host: host})
}

func intPtr(x int) *int {
	return &x
}
