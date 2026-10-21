package service

import (
	"context" // 传递 Pin 业务请求的取消信号和超时。
	"errors"  // 定义 Pin 输入和版本错误。
	"math"    // 限制版本号在 PostgreSQL INTEGER 的有效范围内。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // Pin 写入成功后失效会话 Pin 缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户和 Pin 数据模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用 Pin 仓储并复用稳定错误。
)

var (
	// ErrInvalidConversationPinID 表示会话编号格式无效。
	ErrInvalidConversationPinID = errors.New("invalid conversation pin ID")

	// ErrInvalidConversationPinMessageID 表示消息编号格式无效。
	ErrInvalidConversationPinMessageID = errors.New("invalid conversation pin message ID")

	// ErrInvalidConversationPinMessageVersion 表示源消息版本无效。
	ErrInvalidConversationPinMessageVersion = errors.New("invalid conversation pin message version")

	// ErrInvalidConversationPinVersion 表示 Pin 预期版本无效。
	ErrInvalidConversationPinVersion = errors.New("invalid conversation pin version")
)

// SetConversationPinInput 表示设置或替换会话 Pin 的用户输入。
type SetConversationPinInput struct {
	MessageID string

	MessageVersion int

	ExpectedVersion int
}

// ConversationPinUserReader 定义 Pin 业务需要的用户查询能力。
type ConversationPinUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// ConversationPinStore 定义 Pin 业务层需要的数据访问能力。
type ConversationPinStore interface {
	GetByConversation(
		ctx context.Context,
		userID string,
		conversationID string,
	) (*model.ConversationPin, error)

	Set(
		ctx context.Context,
		input repository.SetConversationPinInput,
	) (*model.ConversationPin, error)

	Remove(
		ctx context.Context,
		userID string,
		conversationID string,
		expectedVersion int,
	) error
}

type conversationPinContextCacheReader interface {
	GetContextCacheValue(
		ctx context.Context,
		userID string,
		conversationID string,
		pinID string,
	) (*cache.PinnedMessageContextCache, error)
}

// ConversationPinService 负责 Pin 用户权限和输入版本校验。
type ConversationPinService struct {
	userReader ConversationPinUserReader

	store ConversationPinStore

	contextCache cache.ContextCache
}

// NewConversationPinService 创建 Pin 业务服务。
func NewConversationPinService(
	userReader ConversationPinUserReader,
	store ConversationPinStore,
	contextCaches ...cache.ContextCache,
) *ConversationPinService {
	pinService := &ConversationPinService{
		userReader: userReader,
		store:      store,
	}
	if len(contextCaches) > 0 {
		pinService.contextCache = contextCaches[0]
	}
	return pinService
}

// GetPin 查询当前用户在指定会话中的 Pin。
func (s *ConversationPinService) GetPin(
	ctx context.Context,
	userID string,
	conversationID string,
) (*model.ConversationPin, error) {
	if !isValidConversationID(conversationID) {
		return nil, ErrInvalidConversationPinID
	}

	user, err := s.getActivePinUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	pin, err := s.store.GetByConversation(
		ctx,
		user.ID,
		conversationID,
	)
	if err == nil {
		s.cachePinBestEffort(ctx, user.ID, conversationID, pin)
	}
	return pin, err
}

// SetPin 创建或按预期版本原子替换当前会话 Pin。
func (s *ConversationPinService) SetPin(
	ctx context.Context,
	userID string,
	conversationID string,
	input SetConversationPinInput,
) (*model.ConversationPin, error) {
	if !isValidConversationID(conversationID) {
		return nil, ErrInvalidConversationPinID
	}
	if !isValidConversationID(input.MessageID) {
		return nil, ErrInvalidConversationPinMessageID
	}
	if input.MessageVersion < 1 || input.MessageVersion >= math.MaxInt32 {
		return nil, ErrInvalidConversationPinMessageVersion
	}
	if input.ExpectedVersion < 0 || input.ExpectedVersion >= math.MaxInt32 {
		return nil, ErrInvalidConversationPinVersion
	}

	user, err := s.getActivePinUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	pin, err := s.store.Set(
		ctx,
		repository.SetConversationPinInput{
			UserID:          user.ID,
			ConversationID:  conversationID,
			MessageID:       input.MessageID,
			MessageVersion:  input.MessageVersion,
			ExpectedVersion: input.ExpectedVersion,
		},
	)
	if err != nil {
		return nil, err
	}
	cache.InvalidateScopeBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheScope{
			Kind:           cache.ContextCacheKindPin,
			UserID:         user.ID,
			ConversationID: conversationID,
		},
	)
	s.cachePinBestEffort(ctx, user.ID, conversationID, pin)
	return pin, nil
}

// RemovePin 按预期版本解除当前会话 Pin。
func (s *ConversationPinService) RemovePin(
	ctx context.Context,
	userID string,
	conversationID string,
	expectedVersion int,
) error {
	if !isValidConversationID(conversationID) {
		return ErrInvalidConversationPinID
	}
	if expectedVersion < 1 || expectedVersion >= math.MaxInt32 {
		return ErrInvalidConversationPinVersion
	}

	user, err := s.getActivePinUser(
		ctx,
		userID,
	)
	if err != nil {
		return err
	}

	if err := s.store.Remove(
		ctx,
		user.ID,
		conversationID,
		expectedVersion,
	); err != nil {
		return err
	}
	cache.InvalidateScopeBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheScope{
			Kind:           cache.ContextCacheKindPin,
			UserID:         user.ID,
			ConversationID: conversationID,
		},
	)
	return nil
}

func (s *ConversationPinService) getActivePinUser(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	if s == nil || s.userReader == nil || s.store == nil {
		return nil, ErrAIConversationForbidden
	}

	user, err := s.userReader.GetByID(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, repository.ErrUserNotFound
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent &&
		user.Role != model.UserRoleTeacher {
		return nil, ErrAIConversationForbidden
	}

	return user, nil
}

func (s *ConversationPinService) cachePinBestEffort(
	ctx context.Context,
	userID string,
	conversationID string,
	pin *model.ConversationPin,
) {
	if s == nil || s.contextCache == nil || pin == nil {
		return
	}
	reader, ok := s.store.(conversationPinContextCacheReader)
	if !ok {
		return
	}
	value, err := reader.GetContextCacheValue(
		ctx,
		userID,
		conversationID,
		pin.ID,
	)
	if err != nil || value == nil || value.ID != pin.ID ||
		value.ConversationID != conversationID || value.MessageID != pin.MessageID ||
		value.MessageVersion != pin.MessageVersion || value.Version != pin.Version {
		return
	}
	cache.SetBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheKey{
			Scope: cache.ContextCacheScope{
				Kind:           cache.ContextCacheKindPin,
				UserID:         userID,
				ConversationID: conversationID,
				PinID:          pin.ID,
			},
			DataVersion: int64(pin.Version),
		},
		value,
	)
}
