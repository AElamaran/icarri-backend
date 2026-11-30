// Package handler serves the chat endpoints under /v1/me/conversations.
package handler

import (
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/chat/service"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
)

// Handler serves conversations and messages.
type Handler struct{ svc *service.Service }

// New returns the handler.
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// Register adds the routes under /v1/me. Both modes use them: the caller's id comes from the
// session and only participants see a conversation.
func (h *Handler) Register(g httpx.Groups) {
	g.Me.GET("/conversations", h.conversations)
	g.Me.GET("/conversations/:conversationId/messages", h.messages)
	g.Me.POST("/conversations/:conversationId/messages", h.send)
	g.Me.POST("/conversations/:conversationId/read", h.read)
}

func me(c echo.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

func conversationID(c echo.Context) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Param("conversationId"))
	if err != nil {
		return uuid.Nil, problem.NotFound()
	}
	return id, nil
}

func messageAPI(m service.Message) api.ChatMessage {
	return api.ChatMessage{Id: m.ID, Sender: api.ChatMessageSender(m.Sender), Kind: api.ChatMessageKind(m.Kind), Body: m.Body,
		ClientMessageId: m.ClientMessageID, SentAt: m.SentAt.UTC()}
}

func conversationAPI(c service.Conversation) api.Conversation {
	out := api.Conversation{Id: c.ID, Status: api.ConversationStatus(c.Status), UnreadCount: c.Unread}
	out.Context.Type, out.Context.Id, out.Context.Reference, out.Context.Title = api.ConversationContextType(c.ContextType), c.ContextID, c.Ref, c.Title
	out.OtherParty.DisplayName, out.OtherParty.Initials = c.OtherName, c.OtherInitials
	out.OtherParty.Role = api.ConversationOtherPartyRole(c.OtherRole)
	if c.ClosesAt != nil {
		t := c.ClosesAt.UTC()
		out.ClosesAt = &t
	}
	if c.Last != nil {
		m := messageAPI(*c.Last)
		out.LastMessage = &m
	}
	return out
}

func (h *Handler) conversations(c echo.Context) error {
	user, err := me(c)
	if err != nil {
		return err
	}
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	list, next, err := h.svc.Conversations(c.Request().Context(), user, limit, c.QueryParam("cursor"))
	if err != nil {
		return err
	}
	items := make([]api.Conversation, len(list))
	for i, conv := range list {
		items[i] = conversationAPI(conv)
	}
	var cursor *string
	if next != "" {
		cursor = &next
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "next_cursor": cursor})
}

// queryID reads an optional message id from the query (the contract has checked its format).
func queryID(c echo.Context, name string) (*int64, error) {
	raw := c.QueryParam(name)
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, problem.Validation(problem.FieldError{Field: name, Code: "format", Message: "Use a message id."})
	}
	return &v, nil
}

func (h *Handler) messages(c echo.Context) error {
	user, err := me(c)
	if err != nil {
		return err
	}
	id, err := conversationID(c)
	if err != nil {
		return err
	}
	before, err := queryID(c, "before_id")
	if err != nil {
		return err
	}
	after, err := queryID(c, "after_id")
	if err != nil {
		return err
	}
	limit, _ := strconv.Atoi(c.QueryParam("limit"))
	list, more, err := h.svc.Messages(c.Request().Context(), user, id, before, after, limit)
	if err != nil {
		return err
	}
	items := make([]api.ChatMessage, len(list))
	for i, m := range list {
		items[i] = messageAPI(m)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items, "has_more": more})
}

func (h *Handler) send(c echo.Context) error {
	user, err := me(c)
	if err != nil {
		return err
	}
	id, err := conversationID(c)
	if err != nil {
		return err
	}
	var in api.ChatMessageInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	m, err := h.svc.Send(c.Request().Context(), user, id, in.ClientMessageId, in.Body)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, messageAPI(m))
}

func (h *Handler) read(c echo.Context) error {
	user, err := me(c)
	if err != nil {
		return err
	}
	id, err := conversationID(c)
	if err != nil {
		return err
	}
	var in api.MeMarkConversationReadJSONBody
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	if err := h.svc.MarkRead(c.Request().Context(), user, id, in.UpToMessageId); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}
