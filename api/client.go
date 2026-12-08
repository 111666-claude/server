package api

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
)

// The ClientDatabase interface for encapsulating database access.
type ClientDatabase interface {
	CreateClient(client *model.Client) error
	GetClientByToken(token string) (*model.Client, error)
	GetClientByID(id uint) (*model.Client, error)
	GetClientsByUser(userID uint) ([]*model.Client, error)
	DeleteClientByID(id uint) error
	UpdateClient(client *model.Client) error
	UpdateClientElevatedUntil(id uint, t *time.Time) error
}

// The ClientAPI provides handlers for managing clients and applications.
type ClientAPI struct {
	DB            ClientDatabase
	ImageDir      string
	NotifyDeleted func(uint, string)
	// ClientUpdated, when set, is called after a client configuration was
	// updated so that connected websocket streams can pick up the new settings
	// (for example a changed quiet window) without waiting for a reconnect.
	ClientUpdated func(client *model.Client)
}

// Client Params Model
//
// Params allowed to create or update Clients.
//
// swagger:model ClientParams
type ClientParams struct {
	// The client name
	//
	// required: true
	// example: My Client
	Name string `form:"name" query:"name" json:"name" binding:"required"`
	// The number of seconds of inactivity after which the client is removed.
	// 0 (or omitted) means the client never expires.
	//
	// example: 2592000
	ExpiresAfterInactivitySeconds *uint `form:"expiresAfterInactivitySeconds" query:"expiresAfterInactivitySeconds" json:"expiresAfterInactivitySeconds"`
	// The start of the optional daily quiet window as a 24-hour "HH:MM" value,
	// evaluated in quietTimezone (or the server local timezone). A start later
	// than quietEnd means the window crosses midnight. Both quietStart and
	// quietEnd must be provided to enable the window; sending empty strings
	// disables it. Omitted fields keep the current value on update.
	//
	// example: 22:00
	QuietStart *string `form:"quietStart" query:"quietStart" json:"quietStart"`
	// The end of the optional daily quiet window as a 24-hour "HH:MM" value.
	//
	// example: 08:00
	QuietEnd *string `form:"quietEnd" query:"quietEnd" json:"quietEnd"`
	// The inclusive minimum message priority that bypasses the quiet window.
	// Inside an active window messages with a lower priority are stored but
	// not pushed in real time to this client; messages with priority greater
	// than or equal to this value are pushed as urgent alerts.
	//
	// example: 4
	QuietPriority *int `form:"quietPriority" query:"quietPriority" json:"quietPriority"`
	// The IANA timezone used to evaluate the quiet window, e.g. "Asia/Shanghai"
	// or "UTC". Empty uses the server local timezone. The decision is always
	// made by the server, never by the client device timezone.
	//
	// example: Asia/Shanghai
	QuietTimezone *string `form:"quietTimezone" query:"quietTimezone" json:"quietTimezone"`
}

// applyQuietParams copies the supplied quiet-window parameters onto the client
// and validates the resulting configuration. Pointer fields that are nil are
// left unchanged (partial update); a non-nil pointer, including an empty string,
// overwrites the stored value.
func applyQuietParams(client *model.Client, params *ClientParams) error {
	if params.QuietStart != nil {
		client.QuietStart = strings.TrimSpace(*params.QuietStart)
	}
	if params.QuietEnd != nil {
		client.QuietEnd = strings.TrimSpace(*params.QuietEnd)
	}
	if params.QuietPriority != nil {
		if *params.QuietPriority < 0 {
			return errors.New("quietPriority must be greater than or equal to 0")
		}
		client.QuietPriority = *params.QuietPriority
	}
	if params.QuietTimezone != nil {
		client.QuietTimezone = strings.TrimSpace(*params.QuietTimezone)
	}
	_, err := client.QuietWindow()
	return err
}

// UpdateClient updates a client by its id.
// swagger:operation PUT /client/{id} client updateClient
//
// Update a client.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: body
//	  in: body
//	  description: the client to update
//	  required: true
//	  schema:
//	    $ref: "#/definitions/ClientParams"
//	- name: id
//	  in: path
//	  description: the client id
//	  required: true
//	  type: integer
//	  format: int64
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/Client"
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
func (a *ClientAPI) UpdateClient(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		client, err := a.DB.GetClientByID(id)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		if client != nil && client.UserID == auth.GetUserID(ctx) {
			newValues := ClientParams{}
			if err := ctx.Bind(&newValues); err == nil {
				client.Name = newValues.Name
				if newValues.ExpiresAfterInactivitySeconds != nil {
					client.ExpiresAfterInactivitySeconds = *newValues.ExpiresAfterInactivitySeconds
				}
				if err := applyQuietParams(client, &newValues); err != nil {
					ctx.AbortWithError(400, err)
					return
				}

				if success := successOrAbort(ctx, 500, a.DB.UpdateClient(client)); !success {
					return
				}
				if a.ClientUpdated != nil {
					a.ClientUpdated(client)
				}
				sanitizeClient(client, time.Now())
				ctx.JSON(200, client)
			}
		} else {
			ctx.AbortWithError(404, fmt.Errorf("client with id %d doesn't exists", id))
		}
	})
}

// CreateClient creates a client and returns the access token.
// swagger:operation POST /client client createClient
//
// Create a client.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: body
//	  in: body
//	  description: the client to add
//	  required: true
//	  schema:
//	    $ref: "#/definitions/ClientParams"
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	        $ref: "#/definitions/Client"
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
func (a *ClientAPI) CreateClient(ctx *gin.Context) {
	clientParams := ClientParams{}
	if err := ctx.Bind(&clientParams); err == nil {
		tokenPublic, tokenPrivate := generateClientToken()
		client := model.Client{
			Name:   clientParams.Name,
			Token:  tokenPublic,
			UserID: auth.GetUserID(ctx),
		}
		if clientParams.ExpiresAfterInactivitySeconds != nil {
			client.ExpiresAfterInactivitySeconds = *clientParams.ExpiresAfterInactivitySeconds
		}
		if err := applyQuietParams(&client, &clientParams); err != nil {
			ctx.AbortWithError(400, err)
			return
		}

		if success := successOrAbort(ctx, 500, a.DB.CreateClient(&client)); !success {
			return
		}
		client.Token = tokenPrivate
		ctx.JSON(200, client)
	}
}

// GetClients returns all clients a user has.
// swagger:operation GET /client client getClients
//
// Return all clients.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      type: array
//	      items:
//	        $ref: "#/definitions/Client"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  403:
//	    description: Forbidden
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *ClientAPI) GetClients(ctx *gin.Context) {
	userID := auth.GetUserID(ctx)
	clients, err := a.DB.GetClientsByUser(userID)
	if success := successOrAbort(ctx, 500, err); !success {
		return
	}
	now := time.Now()
	for _, client := range clients {
		sanitizeClient(client, now)
	}
	ctx.JSON(200, clients)
}

func sanitizeClient(client *model.Client, now time.Time) {
	client.Token = ""
	if client.ElevatedUntil != nil && !now.Before(*client.ElevatedUntil) {
		client.ElevatedUntil = nil
	}
}

// DeleteClient deletes a client by its id.
// swagger:operation DELETE /client/{id} client deleteClient
//
// Delete a client.
//
// Requires elevated authentication.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	parameters:
//	- name: id
//	  in: path
//	  description: the client id
//	  required: true
//	  type: integer
//	  format: int64
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	responses:
//	  200:
//	    description: Ok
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
func (a *ClientAPI) DeleteClient(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		client, err := a.DB.GetClientByID(id)
		if success := successOrAbort(ctx, 500, err); !success {
			return
		}
		if client != nil && client.UserID == auth.GetUserID(ctx) {
			a.NotifyDeleted(client.UserID, client.Token)
			successOrAbort(ctx, 500, a.DB.DeleteClientByID(id))
		} else {
			ctx.AbortWithError(404, fmt.Errorf("client with id %d doesn't exists", id))
		}
	})
}

// swagger:operation POST /client/{id}/elevate client elevateClient
//
// Elevate a client session.
//
// Requires elevated authentication.
//
//	---
//	consumes: [application/json]
//	produces: [application/json]
//	parameters:
//	- name: id
//	  in: path
//	  description: the client id
//	  required: true
//	  type: integer
//	  format: int64
//	- name: body
//	  in: body
//	  description: the elevation request
//	  required: true
//	  schema:
//	    $ref: "#/definitions/ElevateRequest"
//	security: [clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	responses:
//	  204:
//	    description: Ok
//	  400:
//	    description: Bad Request
//	    schema:
//	        $ref: "#/definitions/Error"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *ClientAPI) ElevateClient(ctx *gin.Context) {
	withID(ctx, "id", func(id uint) {
		var params model.ElevateRequest
		if err := ctx.Bind(&params); err != nil {
			return
		}

		client, err := a.DB.GetClientByID(id)
		if err != nil {
			ctx.AbortWithError(500, err)
			return
		}
		if client == nil || client.UserID != auth.GetUserID(ctx) {
			ctx.AbortWithError(404, errors.New("client not found"))
			return
		}

		elevatedUntil := model.ElevationTime(time.Now(), params.DurationSeconds)
		if err := a.DB.UpdateClientElevatedUntil(client.ID, &elevatedUntil); err != nil {
			ctx.AbortWithError(500, err)
			return
		}

		ctx.Status(204)
	})
}
