package service

import (
	"context" // 为 Pin 业务测试提供上下文。
	"errors"  // 验证权限与输入哨兵错误。
	"testing" // 提供 Go 测试能力。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 断言 Pin 修改失效会话缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户和 Pin 测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 验证传给仓储的 Pin 数据。
)

const (
	conversationPinServiceUserID = "11111111-1111-1111-1111-111111111111"

	conversationPinServiceConversationID = "22222222-2222-2222-2222-222222222222"

	conversationPinServiceMessageID = "33333333-3333-3333-3333-333333333333"
)

type conversationPinServiceFakeUserReader struct {
	user *model.User

	err error

	called bool
}

func (f *conversationPinServiceFakeUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	f.called = true
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}

type conversationPinServiceFakeStore struct {
	pin *model.ConversationPin

	cacheValue *cache.PinnedMessageContextCache

	err error

	getCalled bool

	setCalled bool

	removeCalled bool

	receivedUserID string

	receivedConversationID string

	receivedSetInput repository.SetConversationPinInput

	receivedExpectedVersion int
}

func (f *conversationPinServiceFakeStore) GetContextCacheValue(
	context.Context,
	string,
	string,
	string,
) (*cache.PinnedMessageContextCache, error) {
	return f.cacheValue, f.err
}

func (f *conversationPinServiceFakeStore) GetByConversation(
	ctx context.Context,
	userID string,
	conversationID string,
) (*model.ConversationPin, error) {
	f.getCalled = true
	f.receivedUserID = userID
	f.receivedConversationID = conversationID
	return f.pin, f.err
}

func (f *conversationPinServiceFakeStore) Set(
	ctx context.Context,
	input repository.SetConversationPinInput,
) (*model.ConversationPin, error) {
	f.setCalled = true
	f.receivedSetInput = input
	return f.pin, f.err
}

func (f *conversationPinServiceFakeStore) Remove(
	ctx context.Context,
	userID string,
	conversationID string,
	expectedVersion int,
) error {
	f.removeCalled = true
	f.receivedUserID = userID
	f.receivedConversationID = conversationID
	f.receivedExpectedVersion = expectedVersion
	return f.err
}

func newConversationPinServiceFixture() (
	*ConversationPinService,
	*conversationPinServiceFakeUserReader,
	*conversationPinServiceFakeStore,
) {
	users := &conversationPinServiceFakeUserReader{
		user: &model.User{
			ID:     conversationPinServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
	store := &conversationPinServiceFakeStore{
		pin: &model.ConversationPin{
			ID:             "44444444-4444-4444-4444-444444444444",
			ConversationID: conversationPinServiceConversationID,
			MessageID:      conversationPinServiceMessageID,
			MessageVersion: 1,
			Version:        1,
		},
		cacheValue: &cache.PinnedMessageContextCache{
			ID:             "44444444-4444-4444-4444-444444444444",
			ConversationID: conversationPinServiceConversationID,
			MessageID:      conversationPinServiceMessageID,
			MessageVersion: 1,
			MessageContent: "完整固定答案",
			Version:        1,
		},
	}
	return NewConversationPinService(users, store), users, store
}

func TestConversationPinService_SetPin_DelegatesValidatedInput(t *testing.T) {
	service, users, store := newConversationPinServiceFixture()
	input := SetConversationPinInput{
		MessageID:       conversationPinServiceMessageID,
		MessageVersion:  1,
		ExpectedVersion: 4,
	}

	pin, err := service.SetPin(
		context.Background(),
		conversationPinServiceUserID,
		conversationPinServiceConversationID,
		input,
	)
	if err != nil || pin != store.pin {
		t.Fatalf("设置 Pin 结果不正确：pin=%+v, err=%v", pin, err)
	}
	if !users.called || !store.setCalled {
		t.Fatal("有效 Pin 设置应先检查用户，再调用仓储")
	}
	want := repository.SetConversationPinInput{
		UserID:          conversationPinServiceUserID,
		ConversationID:  conversationPinServiceConversationID,
		MessageID:       conversationPinServiceMessageID,
		MessageVersion:  1,
		ExpectedVersion: 4,
	}
	if store.receivedSetInput != want {
		t.Fatalf("传给仓储的 Pin 输入不正确：%+v", store.receivedSetInput)
	}
}

func TestConversationPinService_SetPin_InvalidatesCacheAfterStoreSuccess(t *testing.T) {
	users := &conversationPinServiceFakeUserReader{
		user: &model.User{
			ID:     conversationPinServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
	store := &conversationPinServiceFakeStore{
		pin: &model.ConversationPin{
			ID:             "44444444-4444-4444-4444-444444444444",
			ConversationID: conversationPinServiceConversationID,
			MessageID:      conversationPinServiceMessageID,
			MessageVersion: 1,
			Version:        1,
		},
		cacheValue: &cache.PinnedMessageContextCache{
			ID:             "44444444-4444-4444-4444-444444444444",
			ConversationID: conversationPinServiceConversationID,
			MessageID:      conversationPinServiceMessageID,
			MessageVersion: 1,
			MessageContent: "完整固定答案",
			Version:        1,
		},
	}
	cacheSpy := &contextCacheSpy{}
	service := NewConversationPinService(users, store, cacheSpy)

	_, err := service.SetPin(
		context.Background(),
		conversationPinServiceUserID,
		conversationPinServiceConversationID,
		SetConversationPinInput{
			MessageID:      conversationPinServiceMessageID,
			MessageVersion: 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(cacheSpy.scopes) != 1 ||
		cacheSpy.scopes[0].Kind != cache.ContextCacheKindPin ||
		cacheSpy.scopes[0].UserID != conversationPinServiceUserID ||
		cacheSpy.scopes[0].ConversationID != conversationPinServiceConversationID {
		t.Fatalf("Pin 更新应失效当前用户会话的 Pin 缓存：%+v", cacheSpy.scopes)
	}
	if len(cacheSpy.sets) != 1 {
		t.Fatalf("Pin 更新后应写入包含完整答案正文的新缓存：%+v", cacheSpy.sets)
	}
	set := cacheSpy.sets[0]
	value, ok := set.value.(*cache.PinnedMessageContextCache)
	if !ok || value.MessageContent != "完整固定答案" ||
		set.key.Scope.PinID != store.pin.ID || set.key.DataVersion != int64(store.pin.Version) {
		t.Fatalf("Pin 缓存必须隔离具体记录并包含完整正文：%+v", set)
	}
}

func TestConversationPinService_GetAndRemove(t *testing.T) {
	service, _, store := newConversationPinServiceFixture()
	_, err := service.GetPin(
		context.Background(),
		conversationPinServiceUserID,
		conversationPinServiceConversationID,
	)
	if err != nil || !store.getCalled {
		t.Fatalf("查询 Pin 没有正确委托：%v", err)
	}

	if err := service.RemovePin(
		context.Background(),
		conversationPinServiceUserID,
		conversationPinServiceConversationID,
		3,
	); err != nil {
		t.Fatal(err)
	}
	if !store.removeCalled || store.receivedExpectedVersion != 3 {
		t.Fatal("解除 Pin 没有传递当前用户和预期版本")
	}
}

func TestConversationPinService_RejectsInvalidIDsAndVersions(t *testing.T) {
	tests := []struct {
		name  string
		input SetConversationPinInput
		want  error
	}{
		{
			name: "消息编号无效",
			input: SetConversationPinInput{
				MessageID:      "invalid",
				MessageVersion: 1,
			},
			want: ErrInvalidConversationPinMessageID,
		},
		{
			name: "消息版本无效",
			input: SetConversationPinInput{
				MessageID:      conversationPinServiceMessageID,
				MessageVersion: 0,
			},
			want: ErrInvalidConversationPinMessageVersion,
		},
		{
			name: "Pin 版本无效",
			input: SetConversationPinInput{
				MessageID:       conversationPinServiceMessageID,
				MessageVersion:  1,
				ExpectedVersion: -1,
			},
			want: ErrInvalidConversationPinVersion,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, users, store := newConversationPinServiceFixture()
			_, err := service.SetPin(
				context.Background(),
				conversationPinServiceUserID,
				conversationPinServiceConversationID,
				test.input,
			)
			if !errors.Is(err, test.want) {
				t.Fatalf("预期错误 %v，实际为 %v", test.want, err)
			}
			if users.called || store.setCalled {
				t.Fatal("输入无效时不应读取用户或调用仓储")
			}
		})
	}

	service, users, store := newConversationPinServiceFixture()
	_, err := service.GetPin(
		context.Background(),
		conversationPinServiceUserID,
		"invalid",
	)
	if !errors.Is(err, ErrInvalidConversationPinID) || users.called || store.getCalled {
		t.Fatal("会话编号无效时不应读取用户或访问仓储")
	}

	if err := service.RemovePin(
		context.Background(),
		conversationPinServiceUserID,
		conversationPinServiceConversationID,
		0,
	); !errors.Is(err, ErrInvalidConversationPinVersion) || store.removeCalled {
		t.Fatal("解除 Pin 时版本无效应提前拒绝")
	}
}

func TestConversationPinService_RejectsInactiveAndUnsupportedUsers(t *testing.T) {
	tests := []struct {
		name string
		user *model.User
		want error
	}{
		{
			name: "禁用用户",
			user: &model.User{
				ID:     conversationPinServiceUserID,
				Role:   model.UserRoleStudent,
				Status: model.UserStatusDisabled,
			},
			want: ErrUserDisabled,
		},
		{
			name: "不支持的角色",
			user: &model.User{
				ID:     conversationPinServiceUserID,
				Role:   model.UserRoleAdmin,
				Status: model.UserStatusActive,
			},
			want: ErrAIConversationForbidden,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			users := &conversationPinServiceFakeUserReader{user: test.user}
			store := &conversationPinServiceFakeStore{}
			service := NewConversationPinService(users, store)
			_, err := service.GetPin(
				context.Background(),
				conversationPinServiceUserID,
				conversationPinServiceConversationID,
			)
			if !errors.Is(err, test.want) {
				t.Fatalf("预期错误 %v，实际为 %v", test.want, err)
			}
			if store.getCalled {
				t.Fatal("未授权用户不应访问 Pin 仓储")
			}
		})
	}
}

func TestConversationPinService_PassesRepositoryNotFound(t *testing.T) {
	service, _, store := newConversationPinServiceFixture()
	store.err = repository.ErrConversationNotFound
	_, err := service.GetPin(
		context.Background(),
		conversationPinServiceUserID,
		conversationPinServiceConversationID,
	)
	if !errors.Is(err, repository.ErrConversationNotFound) {
		t.Fatal("仓储会话不存在错误应保持可识别")
	}
}

func TestConversationPinService_AllowsTeacher(t *testing.T) {
	users := &conversationPinServiceFakeUserReader{
		user: &model.User{
			ID:     conversationPinServiceUserID,
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusActive,
		},
	}
	store := &conversationPinServiceFakeStore{}
	service := NewConversationPinService(users, store)
	_, err := service.GetPin(
		context.Background(),
		conversationPinServiceUserID,
		conversationPinServiceConversationID,
	)
	if err != nil || !store.getCalled {
		t.Fatal("活跃教师用户应允许查询会话 Pin")
	}
}
