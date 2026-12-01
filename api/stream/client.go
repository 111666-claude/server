package stream

import (
	"time"

	"github.com/gorilla/websocket"
	"github.com/gotify/server/v3/model"
	"github.com/rs/zerolog/log"
)

const (
	writeWait = 2 * time.Second
)

var ping = func(conn *websocket.Conn) error {
	return conn.WriteMessage(websocket.PingMessage, nil)
}

var writeJSON = func(conn *websocket.Conn, v any) error {
	return conn.WriteJSON(v)
}

type client struct {
	conn    *websocket.Conn
	onClose func(*client)
	write   chan *model.MessageExternal
	closed  chan struct{}
	userID  uint
	token   string
	once    once
	// applications is the set of application ids the client subscribed to.
	// A nil set means that the client receives messages from all applications.
	applications map[uint]struct{}
}

func newClient(conn *websocket.Conn, userID uint, token string, applications map[uint]struct{}, onClose func(*client)) *client {
	return &client{
		conn:         conn,
		write:        make(chan *model.MessageExternal, 1),
		closed:       make(chan struct{}),
		userID:       userID,
		token:        token,
		applications: applications,
		onClose:      onClose,
	}
}

// subscribed reports whether the client is interested in messages from the
// given application. A client without an explicit subscription receives
// messages from every application.
func (c *client) subscribed(applicationID uint) bool {
	if c.applications == nil {
		return true
	}
	_, ok := c.applications[applicationID]
	return ok
}

// unsubscribe removes the application from the client's subscription and
// reports whether the client is still subscribed to at least one application.
// Callers must hold the API lock because it mutates the shared set.
func (c *client) unsubscribe(applicationID uint) bool {
	if c.applications == nil {
		// Unrestricted clients are not filtered and therefore unaffected.
		return true
	}
	delete(c.applications, applicationID)
	return len(c.applications) > 0
}

// Close closes the connection.
func (c *client) Close() {
	c.once.Do(func() {
		c.conn.Close()
		close(c.closed)
	})
}

// NotifyClose closes the connection and notifies that the connection was closed.
func (c *client) NotifyClose() {
	c.once.Do(func() {
		c.conn.Close()
		close(c.closed)
		c.onClose(c)
	})
}

// startWriteHandler starts listening on the client connection. As we do not need anything from the client,
// we ignore incoming messages. Leaves the loop on errors.
func (c *client) startReading(pongWait time.Duration) {
	defer c.NotifyClose()
	c.conn.SetReadLimit(64)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(appData string) error {
		c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})
	for {
		if _, _, err := c.conn.NextReader(); err != nil {
			printWebSocketError("ReadError", err)
			return
		}
	}
}

// startWriteHandler starts the write loop. The method has the following tasks:
// * ping the client in the interval provided as parameter
// * write messages send by the channel to the client
// * on errors exit the loop.
func (c *client) startWriteHandler(pingPeriod time.Duration) {
	pingTicker := time.NewTicker(pingPeriod)
	defer func() {
		c.NotifyClose()
		pingTicker.Stop()
	}()

	for {
		select {
		case <-c.closed:
			return
		case message := <-c.write:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := writeJSON(c.conn, message); err != nil {
				printWebSocketError("WriteError", err)
				return
			}
		case <-pingTicker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := ping(c.conn); err != nil {
				printWebSocketError("PingError", err)
				return
			}
		}
	}
}

func printWebSocketError(prefix string, err error) {
	closeError, ok := err.(*websocket.CloseError)

	if ok && closeError != nil && (closeError.Code == 1000 || closeError.Code == 1001) {
		// normal closure
		return
	}

	log.Warn().Err(err).Msgf("WebSocket %s", prefix)
}
