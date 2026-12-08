package router

import (
	"net/http"

	"github.com/stretchr/testify/assert"
)

// TestPluginCircuitRoutes_adminOnly verifies the failure-isolation endpoints
// are mounted and require an admin client: anonymous and non-admin callers are
// rejected, while the admin can read statuses.
func (s *IntegrationSuite) TestPluginCircuitRoutes_adminOnly() {
	// Anonymous access is rejected.
	req := s.newRequest("GET", "plugin/circuits", "")
	res, err := client.Do(req)
	assert.Nil(s.T(), err)
	assert.Equal(s.T(), http.StatusUnauthorized, res.StatusCode)
	res.Body.Close()

	// Create a non-admin user.
	createUser := s.newRequest("POST", "user", `{"name": "circuituser", "pass": "secret"}`)
	createUser.SetBasicAuth("admin", "pw")
	createRes, err := client.Do(createUser)
	assert.Nil(s.T(), err)
	assert.Equal(s.T(), http.StatusOK, createRes.StatusCode)
	createRes.Body.Close()

	// Non-admin users cannot observe circuit state.
	for _, path := range []string{"plugin/circuits", "plugin/1/circuit"} {
		nonAdmin := s.newRequest("GET", path, "")
		nonAdmin.SetBasicAuth("circuituser", "secret")
		r, e := client.Do(nonAdmin)
		assert.Nil(s.T(), e)
		assert.Equal(s.T(), http.StatusForbidden, r.StatusCode, "path %s must be admin-only", path)
		r.Body.Close()
	}

	// The reset action is admin-only as well.
	resetReq := s.newRequest("POST", "plugin/1/circuit/reset", "")
	resetReq.SetBasicAuth("circuituser", "secret")
	resetRes, err := client.Do(resetReq)
	assert.Nil(s.T(), err)
	assert.Equal(s.T(), http.StatusForbidden, resetRes.StatusCode)
	resetRes.Body.Close()

	// The admin gets an (empty) list of breaker statuses.
	adminReq := s.newRequest("GET", "plugin/circuits", "")
	adminReq.SetBasicAuth("admin", "pw")
	adminRes, err := client.Do(adminReq)
	assert.Nil(s.T(), err)
	assert.Equal(s.T(), http.StatusOK, adminRes.StatusCode)
	adminRes.Body.Close()
}
