package api

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (s *ClientSuite) Test_CreateClient_acceptsQuietWindowAndPriorityException() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withFormData("name=night-phone&quietStart=22:00&quietEnd=08:00&quietPriority=4&quietTimezone=Asia%2FShanghai")

	s.a.CreateClient(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	client, err := s.db.GetClientByID(1)
	require.NoError(s.T(), err)
	require.NotNil(s.T(), client)
	assert.Equal(s.T(), "22:00", client.QuietStart)
	assert.Equal(s.T(), "08:00", client.QuietEnd)
	assert.Equal(s.T(), 4, client.QuietPriority)
	assert.Equal(s.T(), "Asia/Shanghai", client.QuietTimezone)

	window, err := client.QuietWindow()
	require.NoError(s.T(), err)
	assert.True(s.T(), window.Configured)
}

func (s *ClientSuite) Test_CreateClient_withoutQuietParamsKeepsLegacyImmediatePush() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withFormData("name=legacy-token")

	s.a.CreateClient(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	client, err := s.db.GetClientByID(1)
	require.NoError(s.T(), err)
	window, err := client.QuietWindow()
	require.NoError(s.T(), err)
	assert.False(s.T(), window.Configured)
	assert.True(s.T(), window.AllowsRealTimePush(0, time.Now()))
}

func (s *ClientSuite) Test_CreateClient_rejectsInvalidQuietTime() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withFormData("name=bad&quietStart=25:00&quietEnd=08:00")

	s.a.CreateClient(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	clients, err := s.db.GetClientsByUser(5)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), clients)
}

func (s *ClientSuite) Test_CreateClient_rejectsOneSidedQuietWindow() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withFormData("name=bad&quietStart=22:00")

	s.a.CreateClient(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *ClientSuite) Test_CreateClient_rejectsUnknownTimezone() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withFormData("name=bad&quietStart=22:00&quietEnd=08:00&quietTimezone=Mars%2FOlympus")

	s.a.CreateClient(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *ClientSuite) Test_CreateClient_rejectsNegativeQuietPriority() {
	s.db.User(5)
	test.WithUser(s.ctx, 5)
	s.withFormData("name=bad&quietStart=22:00&quietEnd=08:00&quietPriority=-1")

	s.a.CreateClient(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
}

func (s *ClientSuite) Test_UpdateClient_updatesQuietWindowAndNotifiesStream() {
	s.db.User(5).Client(1)
	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}

	var updated *model.Client
	s.a.ClientUpdated = func(client *model.Client) { updated = client }

	s.withFormData("name=night-phone&quietStart=23:30&quietEnd=07:30&quietPriority=5&quietTimezone=UTC")
	s.a.UpdateClient(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	require.NotNil(s.T(), updated, "ClientUpdated hook must be invoked")
	assert.Equal(s.T(), "23:30", updated.QuietStart)
	assert.Equal(s.T(), "07:30", updated.QuietEnd)
	assert.Equal(s.T(), 5, updated.QuietPriority)
	assert.Equal(s.T(), "UTC", updated.QuietTimezone)

	client, err := s.db.GetClientByID(1)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "23:30", client.QuietStart)
	assert.Equal(s.T(), "07:30", client.QuietEnd)
	assert.Equal(s.T(), 5, client.QuietPriority)
}

func (s *ClientSuite) Test_UpdateClient_canClearQuietWindow() {
	client := s.db.User(5).NewClientWithToken(1, "client1")
	client.QuietStart = "22:00"
	client.QuietEnd = "08:00"
	client.QuietPriority = 4
	require.NoError(s.T(), s.db.UpdateClient(client))

	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.withFormData("name=phone&quietStart=&quietEnd=&quietPriority=0")

	s.a.UpdateClient(s.ctx)

	assert.Equal(s.T(), 200, s.recorder.Code)
	stored, err := s.db.GetClientByID(1)
	require.NoError(s.T(), err)
	assert.Empty(s.T(), stored.QuietStart)
	assert.Empty(s.T(), stored.QuietEnd)
	assert.Equal(s.T(), 0, stored.QuietPriority)
	window, err := stored.QuietWindow()
	require.NoError(s.T(), err)
	assert.False(s.T(), window.Configured)
}

func (s *ClientSuite) Test_UpdateClient_invalidQuietConfigKeepsStoredValues() {
	client := s.db.User(5).NewClientWithToken(1, "client1")
	client.QuietStart = "22:00"
	client.QuietEnd = "08:00"
	client.QuietPriority = 4
	require.NoError(s.T(), s.db.UpdateClient(client))

	test.WithUser(s.ctx, 5)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.withFormData("name=phone&quietStart=not-a-time&quietEnd=08:00")

	s.a.UpdateClient(s.ctx)

	assert.Equal(s.T(), 400, s.recorder.Code)
	stored, err := s.db.GetClientByID(1)
	require.NoError(s.T(), err)
	assert.Equal(s.T(), "22:00", stored.QuietStart, "valid stored config must remain untouched")
	assert.Equal(s.T(), "08:00", stored.QuietEnd)
	assert.Equal(s.T(), 4, stored.QuietPriority)
}
