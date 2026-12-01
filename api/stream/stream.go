package stream

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/config"
	"github.com/gotify/server/v3/model"
)

// The ApplicationDatabase is used to validate the applications a client wants
// to subscribe to.
type ApplicationDatabase interface {
	GetApplicationByID(id uint) (*model.Application, error)
}

// The API provides a handler for a WebSocket stream API.
type API struct {
	clients     map[uint][]*client
	lock        sync.RWMutex
	pingPeriod  time.Duration
	pongTimeout time.Duration
	upgrader    *websocket.Upgrader
	// DB is used to check that a client only subscribes to applications it is
	// allowed to view. It may be nil, in which case application subscriptions
	// cannot be used.
	DB ApplicationDatabase
}

// New creates a new instance of API.
// pingPeriod: is the interval, in which is server sends the a ping to the client.
// pongTimeout: is the duration after the connection will be terminated, when the client does not respond with the
// pong command.
// db: optional database used to authorize application subscriptions.
func New(pingPeriod, pongTimeout time.Duration, allowedWebSocketOrigins []string, db ...ApplicationDatabase) *API {
	api := &API{
		clients:     make(map[uint][]*client),
		pingPeriod:  pingPeriod,
		pongTimeout: pingPeriod + pongTimeout,
		upgrader:    newUpgrader(allowedWebSocketOrigins),
	}
	if len(db) > 0 {
		api.DB = db[0]
	}
	return api
}

// CollectConnectedClientTokens returns all tokens of the connected clients.
func (a *API) CollectConnectedClientTokens() []string {
	a.lock.RLock()
	defer a.lock.RUnlock()
	var clients []string
	for _, cs := range a.clients {
		for _, c := range cs {
			clients = append(clients, c.token)
		}
	}
	return uniq(clients)
}

// NotifyDeletedUser closes existing connections for the given user.
func (a *API) NotifyDeletedUser(userID uint) error {
	a.lock.Lock()
	defer a.lock.Unlock()
	if clients, ok := a.clients[userID]; ok {
		for _, client := range clients {
			client.Close()
		}
		delete(a.clients, userID)
	}
	return nil
}

// NotifyDeletedClient closes existing connections with the given token.
func (a *API) NotifyDeletedClient(userID uint, token string) {
	a.lock.Lock()
	defer a.lock.Unlock()
	if clients, ok := a.clients[userID]; ok {
		for i := len(clients) - 1; i >= 0; i-- {
			client := clients[i]
			if client.token == token {
				client.Close()
				clients = append(clients[:i], clients[i+1:]...)
			}
		}
		a.clients[userID] = clients
	}
}

// Notify notifies the clients with the given userID that a new messages was created.
// Clients which subscribed to a specific set of applications only receive
// messages from those applications.
func (a *API) Notify(userID uint, msg *model.MessageExternal) {
	a.lock.RLock()
	defer a.lock.RUnlock()
	if clients, ok := a.clients[userID]; ok {
		for _, c := range clients {
			if !c.subscribed(msg.ApplicationID) {
				continue
			}
			select {
			case c.write <- msg:
			case <-c.closed:
			}
		}
	}
}

// NotifyDeletedApplication removes the deleted application from the
// subscriptions of the connected clients. Connections which are no longer
// subscribed to any application are closed, so a subscription can never
// outlive its applications. Clients without an explicit subscription are not
// affected because they receive messages from all applications.
func (a *API) NotifyDeletedApplication(userID, applicationID uint) {
	a.lock.Lock()
	defer a.lock.Unlock()
	clients, ok := a.clients[userID]
	if !ok {
		return
	}
	remaining := make([]*client, 0, len(clients))
	for _, c := range clients {
		if !c.unsubscribe(applicationID) {
			c.Close()
			continue
		}
		remaining = append(remaining, c)
	}
	a.clients[userID] = remaining
}

func (a *API) remove(remove *client) {
	a.lock.Lock()
	defer a.lock.Unlock()
	if userIDClients, ok := a.clients[remove.userID]; ok {
		for i, client := range userIDClients {
			if client == remove {
				a.clients[remove.userID] = append(userIDClients[:i], userIDClients[i+1:]...)
				break
			}
		}
	}
}

func (a *API) register(client *client) {
	a.lock.Lock()
	defer a.lock.Unlock()
	a.clients[client.userID] = append(a.clients[client.userID], client)
}

// Handle handles incoming requests. First it upgrades the protocol to the WebSocket protocol and then starts listening
// for read and writes.
// swagger:operation GET /stream message streamMessages
//
// Websocket, return newly created messages.
//
// The optional `apps` query parameter restricts the stream to the given
// application ids: `?apps=1,2,3`. It may be repeated. When omitted or empty,
// messages from all applications of the user are streamed.
//
//	---
//	schema: ws, wss
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: apps
//	  in: query
//	  description: comma separated application ids to subscribe to, may be repeated
//	  required: false
//	  type: array
//	  items:
//	    type: integer
//	    format: int64
//	  collectionFormat: multi
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/Message"
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
//	  500:
//	    description: Server Error
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *API) Handle(ctx *gin.Context) {
	userID := auth.GetUserID(ctx)
	applications, status, err := a.subscriptions(ctx, userID)
	if err != nil {
		ctx.AbortWithError(status, err)
		return
	}

	conn, err := a.upgrader.Upgrade(ctx.Writer, ctx.Request, nil)
	if err != nil {
		ctx.Error(err)
		return
	}

	var token string
	if c := auth.GetClient(ctx); c != nil {
		token = c.Token
	}
	client := newClient(conn, userID, token, applications, a.remove)
	a.register(client)
	go client.startReading(a.pongTimeout)
	go client.startWriteHandler(a.pingPeriod)
}

// subscriptions parses the `apps` query parameter and checks that every
// referenced application exists and belongs to the authenticated user. It
// returns a nil map when no application filter was requested, meaning that the
// client receives messages from all applications. On error, the returned
// status is the HTTP status code to reject the request with.
func (a *API) subscriptions(ctx *gin.Context, userID uint) (map[uint]struct{}, int, error) {
	values, ok := ctx.Request.URL.Query()["apps"]
	if !ok {
		return nil, 0, nil
	}

	applications := make(map[uint]struct{})
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := strconv.ParseUint(part, 10, 0)
			if err != nil || id == 0 {
				return nil, http.StatusBadRequest, fmt.Errorf("invalid application id %q", part)
			}
			if _, duplicate := applications[uint(id)]; duplicate {
				continue
			}
			if a.DB == nil {
				return nil, http.StatusInternalServerError, fmt.Errorf("application subscriptions are not supported")
			}
			app, err := a.DB.GetApplicationByID(uint(id))
			if err != nil {
				return nil, http.StatusInternalServerError, err
			}
			if app == nil || app.UserID != userID {
				// Do not distinguish between a nonexistent application and an
				// application owned by another user to avoid leaking ids.
				return nil, http.StatusNotFound, fmt.Errorf("application with id %d doesn't exist", id)
			}
			applications[uint(id)] = struct{}{}
		}
	}

	if len(applications) == 0 {
		// An explicitly empty filter (e.g. `?apps=`) keeps the full stream to
		// stay backwards compatible.
		return nil, 0, nil
	}
	return applications, 0, nil
}

// Close closes all client connections and stops answering new connections.
func (a *API) Close() {
	a.lock.Lock()
	defer a.lock.Unlock()

	for _, clients := range a.clients {
		for _, client := range clients {
			client.Close()
		}
	}
	for k := range a.clients {
		delete(a.clients, k)
	}
}

func uniq[T comparable](s []T) []T {
	m := make(map[T]struct{}, len(s))
	r := make([]T, 0, len(s))
	for _, v := range s {
		if _, ok := m[v]; !ok {
			m[v] = struct{}{}
			r = append(r, v)
		}
	}
	return r
}

func isAllowedOrigin(r *http.Request, allowedOrigins []*regexp.Regexp) bool {
	origin := r.Header.Get("origin")
	if origin == "" {
		return true
	}

	u, err := url.Parse(origin)
	if err != nil {
		return false
	}

	if strings.EqualFold(u.Host, r.Host) {
		return true
	}

	return config.MatchesFully(allowedOrigins, strings.ToLower(u.Hostname()))
}

func newUpgrader(allowedWebSocketOrigins []string) *websocket.Upgrader {
	compiledAllowedOrigins := config.CompileAllowedOrigins(allowedWebSocketOrigins)
	return &websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin: func(r *http.Request) bool {
			return isAllowedOrigin(r, compiledAllowedOrigins)
		},
	}
}
