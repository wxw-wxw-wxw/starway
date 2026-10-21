package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

func (f *conversationHandlerServiceFake) RenameConversation(context.Context, string, string, string, int) (*model.Conversation, error) {
	return nil, errors.New("unexpected rename")
}

type renameConversationServiceFake struct {
	*conversationHandlerServiceFake
	calls int
	err   error
}

func (f *renameConversationServiceFake) RenameConversation(_ context.Context, userID, id, title string, version int) (*model.Conversation, error) {
	f.calls++
	if userID != conversationHandlerUserID || id != conversationHandlerConversationID || title != "新名称" || version != 4 {
		return nil, errors.New("wrong rename input")
	}
	if f.err != nil {
		return nil, f.err
	}
	return &model.Conversation{ID: id, UserID: userID, Title: &title, Version: 5}, nil
}

func TestConversationHandler_Rename(t *testing.T) {
	for _, tc := range []struct {
		name, body    string
		err           error
		status, calls int
		code          string
	}{
		{"success", `{"title":"新名称","expected_version":4}`, nil, 200, 1, `"version":5`},
		{"missing_title", `{"expected_version":4}`, nil, 400, 0, "invalid_request"},
		{"null_title", `{"title":null,"expected_version":4}`, nil, 400, 0, "invalid_request"},
		{"missing_version", `{"title":"新名称"}`, nil, 400, 0, "invalid_request"},
		{"wrong_version_type", `{"title":"新名称","expected_version":"4"}`, nil, 400, 0, "invalid_request"},
		{"conflict", `{"title":"新名称","expected_version":4}`, repository.ErrConversationUpdateConflict, 409, 1, "conversation_update_conflict"},
		{"not_owned", `{"title":"新名称","expected_version":4}`, repository.ErrConversationNotFound, 404, 1, "conversation_not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &renameConversationServiceFake{conversationHandlerServiceFake: &conversationHandlerServiceFake{}, err: tc.err}
			r := performConversationHandlerRequest(t, fake, http.MethodPatch, "/api/v1/conversations/:conversation_id", "/api/v1/conversations/"+conversationHandlerConversationID, tc.body, true, func(h *ConversationHandler) gin.HandlerFunc { return h.Rename })
			if r.Code != tc.status || fake.calls != tc.calls || !strings.Contains(r.Body.String(), tc.code) {
				t.Fatalf("status=%d calls=%d", r.Code, fake.calls)
			}
		})
	}
}
