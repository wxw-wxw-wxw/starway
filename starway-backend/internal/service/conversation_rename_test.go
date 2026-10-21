package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

func (f *fakeConversationRepository) Rename(context.Context, string, string, string, int) (*model.Conversation, error) {
	return nil, errors.New("unexpected rename")
}

type renameConversationRepositoryFake struct {
	*fakeConversationRepository
	calls int
	title string
}

func (f *renameConversationRepositoryFake) Rename(_ context.Context, id, userID, title string, version int) (*model.Conversation, error) {
	f.calls++
	f.title = title
	updated := *f.conversation
	updated.Title = &title
	updated.Version = version + 1
	return &updated, nil
}

func TestConversationService_RenameConversation(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		version     int
		owner       string
		kind        string
		want        error
	}{
		{"valid", "  数学错题整理  ", 2, conversationServiceUserID, model.ConversationTypeMain, nil},
		{"unicode_limit", strings.Repeat("数", 200), 2, conversationServiceUserID, model.ConversationTypeMain, nil},
		{"empty", "  ", 2, conversationServiceUserID, model.ConversationTypeMain, ErrInvalidConversationTitle},
		{"too_long", strings.Repeat("数", 201), 2, conversationServiceUserID, model.ConversationTypeMain, ErrInvalidConversationTitle},
		{"bad_version", "标题", 0, conversationServiceUserID, model.ConversationTypeMain, ErrInvalidConversationVersion},
		{"stale_version", "标题", 1, conversationServiceUserID, model.ConversationTypeMain, repository.ErrConversationUpdateConflict},
		{"other_owner", "标题", 2, "other-user", model.ConversationTypeMain, repository.ErrConversationNotFound},
		{"review", "标题", 2, conversationServiceUserID, "review", repository.ErrConversationNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &renameConversationRepositoryFake{fakeConversationRepository: &fakeConversationRepository{conversation: &model.Conversation{ID: conversationServiceID, UserID: tc.owner, ConversationType: tc.kind, Version: 2}}}
			svc := newTestConversationService(activeConversationUserReader(model.UserRoleStudent), repo, &fakeConversationAgentRunRepository{})
			updated, err := svc.RenameConversation(context.Background(), conversationServiceUserID, conversationServiceID, tc.title, tc.version)
			if !errors.Is(err, tc.want) {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.want != nil {
				if repo.calls != 0 || updated != nil {
					t.Fatal("rejected rename performed a write")
				}
				return
			}
			if repo.calls != 1 || repo.title != strings.TrimSpace(tc.title) || updated.Version != 3 || updated.ID != conversationServiceID {
				t.Fatal("rename facts mismatch")
			}
		})
	}
}
