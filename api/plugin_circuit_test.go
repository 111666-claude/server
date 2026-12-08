package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/plugin"
	"github.com/gotify/server/v3/plugin/testing/mock"
	"github.com/gotify/server/v3/test"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

func TestPluginCircuitSuite(t *testing.T) {
	suite.Run(t, new(PluginCircuitSuite))
}

// PluginCircuitSuite covers the admin-facing circuit breaker endpoints.
type PluginCircuitSuite struct {
	suite.Suite
	db       *testdb.Database
	a        *PluginAPI
	ctx      *gin.Context
	recorder *httptest.ResponseRecorder
	manager  *plugin.Manager
}

func (s *PluginCircuitSuite) SetupTest() {
	s.db = testdb.NewDB(s.T())

	manager, err := plugin.NewManager(s.db.GormDatabase, "", nil, nil)
	assert.Nil(s.T(), err)
	s.manager = manager

	mockPlugin := new(mock.Plugin)
	assert.Nil(s.T(), manager.LoadPlugin(mockPlugin))
	s.db.User(1)
	assert.Nil(s.T(), manager.InitializeForUserID(1))

	s.a = &PluginAPI{DB: s.db, Manager: manager}
	s.resetContext()
}

func (s *PluginCircuitSuite) TearDownTest() {
	s.db.Close()
}

func (s *PluginCircuitSuite) resetContext() {
	s.recorder = httptest.NewRecorder()
	s.ctx, _ = gin.CreateTestContext(s.recorder)
	s.ctx.Request = httptest.NewRequest("GET", "/plugin/circuits", nil)
}

func (s *PluginCircuitSuite) pluginID() uint {
	conf, err := s.db.GetPluginConfByUserAndPath(1, mock.ModulePath)
	s.Require().NoError(err)
	s.Require().NotNil(conf)
	return conf.ID
}

func (s *PluginCircuitSuite) Test_GetCircuitStatuses_returnsAllBreakers() {
	test.WithUser(s.ctx, 1)
	s.a.GetCircuitStatuses(s.ctx)

	assert.Equal(s.T(), 200, s.ctx.Writer.Status())
	statuses := make([]plugin.CircuitStatus, 0)
	assert.Nil(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), &statuses))
	assert.NotEmpty(s.T(), statuses)

	pid := s.pluginID()
	var found bool
	for _, st := range statuses {
		assert.Equal(s.T(), plugin.CircuitClosed, st.State)
		if st.PluginID == pid {
			found = true
		}
	}
	assert.True(s.T(), found)
}

func (s *PluginCircuitSuite) Test_GetCircuitStatus_singlePlugin() {
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.GetCircuitStatus(s.ctx)

	assert.Equal(s.T(), 200, s.ctx.Writer.Status())
	status := plugin.CircuitStatus{}
	assert.Nil(s.T(), json.Unmarshal(s.recorder.Body.Bytes(), &status))
	assert.Equal(s.T(), uint(1), status.PluginID)
	assert.Equal(s.T(), plugin.CircuitClosed, status.State)
}

func (s *PluginCircuitSuite) Test_GetCircuitStatus_unknownPlugin_returnsNotFound() {
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "999"}}
	s.a.GetCircuitStatus(s.ctx)
	assert.Equal(s.T(), 404, s.ctx.Writer.Status())
}

func (s *PluginCircuitSuite) Test_ResetPluginCircuit_closesBreaker() {
	pid := s.pluginID()
	// Reset is a no-op on an already closed breaker but must still persist the
	// closed state and answer 200, which is what an admin retry observes.
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "1"}}
	s.a.ResetPluginCircuit(s.ctx)
	assert.Equal(s.T(), 200, s.ctx.Writer.Status())

	status, err := s.manager.CircuitStatus(pid)
	s.Require().NoError(err)
	assert.Equal(s.T(), plugin.CircuitClosed, status.State)

	conf, err := s.db.GetPluginConfByID(pid)
	s.Require().NoError(err)
	assert.Equal(s.T(), string(plugin.CircuitClosed), conf.CircuitState)
}

func (s *PluginCircuitSuite) Test_ResetPluginCircuit_unknownPlugin_returnsNotFound() {
	test.WithUser(s.ctx, 1)
	s.ctx.Params = gin.Params{{Key: "id", Value: "999"}}
	s.a.ResetPluginCircuit(s.ctx)
	assert.Equal(s.T(), 404, s.ctx.Writer.Status())
}
