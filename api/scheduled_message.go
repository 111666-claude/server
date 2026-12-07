package api

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotify/server/v3/auth"
	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/schedule"
)

// ScheduleService is the appointment use-case surface required by the message
// handlers. *schedule.Service is adapted to this shape by the router.
type ScheduleService interface {
	CreateSchedule(app *model.Application, message *model.CreateMessage, executeAt time.Time) (*model.ScheduledMessage, error)
	CancelSchedule(identity string, app *model.Application, userID uint) (*model.ScheduledMessage, error)
	GetSchedule(identity string, app *model.Application, userID uint) (*model.ScheduledMessage, error)
}

// createMessageRequest is the CreateMessage payload plus the alternative
// field names accepted for the server execution time. The canonical field is
// model.CreateMessage.ScheduledAt (JSON "scheduledAt"); the aliases let
// scheduling clients that already use a different vocabulary work unchanged.
type createMessageRequest struct {
	model.CreateMessage
	ScheduleAt       *time.Time `json:"scheduleAt,omitempty" form:"scheduleAt" query:"scheduleAt"`
	ScheduledAtSnake *time.Time `json:"scheduled_at,omitempty" form:"scheduled_at" query:"scheduled_at"`
	ExecuteAt        *time.Time `json:"executeAt,omitempty" form:"executeAt" query:"executeAt"`
	ExecuteAtSnake   *time.Time `json:"execute_at,omitempty" form:"execute_at" query:"execute_at"`
	SendAt           *time.Time `json:"sendAt,omitempty" form:"sendAt" query:"sendAt"`
	SendAtSnake      *time.Time `json:"send_at,omitempty" form:"send_at" query:"send_at"`
	RunAt            *time.Time `json:"runAt,omitempty" form:"runAt" query:"runAt"`
	RunAtSnake       *time.Time `json:"run_at,omitempty" form:"run_at" query:"run_at"`
	DeliverAt        *time.Time `json:"deliverAt,omitempty" form:"deliverAt" query:"deliverAt"`
	DeliverAtSnake   *time.Time `json:"deliver_at,omitempty" form:"deliver_at" query:"deliver_at"`
}

// bindCreateMessage binds the message request and resolves the optional
// execution time from the canonical or an alias field. On a binding error gin
// (via MustBindWith) has already aborted the context with 400; it returns nil
// in that case.
func bindCreateMessage(ctx *gin.Context) (*model.CreateMessage, *time.Time) {
	req := createMessageRequest{}
	if err := ctx.Bind(&req); err != nil {
		return nil, nil
	}
	message := req.CreateMessage
	executeAt := message.ScheduledAt
	if executeAt == nil {
		for _, candidate := range []*time.Time{
			req.ScheduleAt, req.ScheduledAtSnake,
			req.ExecuteAt, req.ExecuteAtSnake,
			req.SendAt, req.SendAtSnake,
			req.RunAt, req.RunAtSnake,
			req.DeliverAt, req.DeliverAtSnake,
		} {
			if candidate != nil {
				executeAt = candidate
				break
			}
		}
	}
	return &message, executeAt
}

// createScheduledMessage stores a one-shot appointment instead of sending the
// message immediately and returns the appointment descriptor.
func (a *MessageAPI) createScheduledMessage(ctx *gin.Context, app *model.Application, message *model.CreateMessage, executeAt time.Time) {
	if a.Schedules == nil {
		ctx.AbortWithError(500, errors.New("scheduled messages are not enabled"))
		return
	}
	scheduled, err := a.Schedules.CreateSchedule(app, message, executeAt)
	if err != nil {
		mapScheduleError(ctx, err)
		return
	}
	ctx.JSON(200, toScheduledExternal(scheduled))
}

// CancelScheduledMessage revokes a pending appointment by its revocable
// identity (cancelToken or numeric id).
//
// swagger:operation DELETE /message/scheduled/{cancelToken} message cancelScheduledMessage
//
// Cancel a scheduled message appointment.
//
// The appointment must belong to the authenticated application token (or to the
// authenticated client/basic-auth user). Cancelling an already cancelled
// appointment returns its current state; cancelling a delivered appointment
// returns 409.
//
//	---
//	produces: [application/json]
//	security: [appTokenAuthorizationHeader: [], appTokenHeader: [], appTokenQuery: [], clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: cancelToken
//	  in: path
//	  description: the revocable identity (cancelToken) or numeric appointment id
//	  required: true
//	  type: string
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/ScheduledMessage"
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
//	  409:
//	    description: Conflict, the appointment was already delivered
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *MessageAPI) CancelScheduledMessage(ctx *gin.Context) {
	if a.Schedules == nil {
		ctx.AbortWithError(500, errors.New("scheduled messages are not enabled"))
		return
	}
	identity := ctx.Param("cancelToken")
	scheduled, err := a.Schedules.CancelSchedule(identity, auth.GetApplication(ctx), auth.GetUserID(ctx))
	if err != nil {
		mapScheduleError(ctx, err)
		return
	}
	ctx.JSON(200, toScheduledExternal(scheduled))
}

// GetScheduledMessage returns the current state of an appointment.
//
// swagger:operation GET /message/scheduled/{cancelToken} message getScheduledMessage
//
// Get a scheduled message appointment.
//
//	---
//	produces: [application/json]
//	security: [appTokenAuthorizationHeader: [], appTokenHeader: [], appTokenQuery: [], clientTokenAuthorizationHeader: [], clientTokenHeader: [], clientTokenQuery: [], basicAuth: []]
//	parameters:
//	- name: cancelToken
//	  in: path
//	  description: the revocable identity (cancelToken) or numeric appointment id
//	  required: true
//	  type: string
//	responses:
//	  200:
//	    description: Ok
//	    schema:
//	      $ref: "#/definitions/ScheduledMessage"
//	  401:
//	    description: Unauthorized
//	    schema:
//	        $ref: "#/definitions/Error"
//	  404:
//	    description: Not Found
//	    schema:
//	        $ref: "#/definitions/Error"
func (a *MessageAPI) GetScheduledMessage(ctx *gin.Context) {
	if a.Schedules == nil {
		ctx.AbortWithError(500, errors.New("scheduled messages are not enabled"))
		return
	}
	identity := ctx.Param("cancelToken")
	scheduled, err := a.Schedules.GetSchedule(identity, auth.GetApplication(ctx), auth.GetUserID(ctx))
	if err != nil {
		mapScheduleError(ctx, err)
		return
	}
	ctx.JSON(200, toScheduledExternal(scheduled))
}

func mapScheduleError(ctx *gin.Context, err error) {
	switch {
	case errors.Is(err, schedule.ErrExecutionTimeInPast):
		ctx.AbortWithError(400, err)
	case errors.Is(err, schedule.ErrScheduleNotFound):
		ctx.AbortWithError(404, err)
	case errors.Is(err, schedule.ErrScheduleAlreadySent):
		ctx.AbortWithError(409, err)
	default:
		ctx.AbortWithError(500, err)
	}
}

func toScheduledExternal(s *model.ScheduledMessage) *model.ScheduledMessageExternal {
	priority := s.Priority
	res := &model.ScheduledMessageExternal{
		ID:            s.ID,
		CancelToken:   s.PublicID,
		ApplicationID: s.ApplicationID,
		Message:       s.Message,
		Title:         s.Title,
		Priority:      &priority,
		ScheduledAt:   s.ExecuteAt,
		Status:        s.Status,
		CreatedAt:     s.CreatedAt,
		SentAt:        s.SentAt,
		CancelledAt:   s.CancelledAt,
		MessageID:     s.MessageID,
	}
	if len(s.Extras) != 0 {
		res.Extras = make(map[string]any)
		_ = json.Unmarshal(s.Extras, &res.Extras)
	}
	return res
}
