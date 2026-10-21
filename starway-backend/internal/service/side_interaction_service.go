package service

import (
	"context"      // 传递旁路业务请求的取消信号。
	"errors"       // 定义旁路输入、权限和版本错误。
	"math"         // 限制版本号在 PostgreSQL INTEGER 的有效范围内。
	"strings"      // 清理旁路请求编号和问题首尾空白。
	"unicode/utf8" // 按字符校验中文和英文问题长度。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 删除旁路线程后失效其 Redis 上下文缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 返回旁路线程、轮次和运行模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 用 AI 用户桶和平台总桶判定新工作准入。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用旁路原子仓储操作。
)

const (
	DefaultSideThreadListLimit = 20

	DefaultSideInteractionListLimit = 20

	MaxSideListLimit = 100

	MaxSideQuestionLength = 5000
)

var (
	// ErrSideInteractionForbidden 表示用户身份不允许使用旁路问答。
	ErrSideInteractionForbidden = errors.New("side interaction forbidden")

	// ErrSideInteractionAdmissionRequired 表示创建服务时缺少 AI 准入组件。
	ErrSideInteractionAdmissionRequired = errors.New("side interaction admission is required")

	// ErrInvalidSideConversationID 表示主会话编号格式不正确。
	ErrInvalidSideConversationID = errors.New("invalid side conversation ID")

	// ErrInvalidSideThreadID 表示旁路线程编号格式不正确。
	ErrInvalidSideThreadID = errors.New("invalid side thread ID")

	// ErrInvalidSideAnchorMessageID 表示锚点助手消息编号格式不正确。
	ErrInvalidSideAnchorMessageID = errors.New("invalid side anchor message ID")

	// ErrInvalidSideInteractionID 表示旁路轮次编号格式不正确。
	ErrInvalidSideInteractionID = errors.New("invalid side interaction ID")

	// ErrInvalidSideRequestID 表示旁路请求编号为空、无效或过长。
	ErrInvalidSideRequestID = errors.New("invalid side request ID")

	// ErrInvalidSideQuestion 表示旁路问题为空、编码无效或超过长度限制。
	ErrInvalidSideQuestion = errors.New("invalid side question")

	// ErrInvalidSideInteractionContent 是问题错误的语义别名，便于 Handler 按内容语义映射。
	ErrInvalidSideInteractionContent = ErrInvalidSideQuestion

	// ErrInvalidSidePagination 表示旁路列表分页参数不合法。
	ErrInvalidSidePagination = errors.New("invalid side pagination")

	// ErrInvalidSideThreadVersion 表示线程乐观锁版本不合法。
	ErrInvalidSideThreadVersion = errors.New("invalid side thread version")
)

// CreateSideThreadInput 表示创建或取得旁路线程的请求参数。
type CreateSideThreadInput struct {
	ConversationID string

	AnchorMessageID string
}

// CreateReviewSideThreadInput 表示在已经结束的复习题目上创建旁路线程。
//
// 复习题目没有主回答消息可以让学生挑选，锚点由服务端按题目解析；这里同时带上
// 复习会话与题目，是为了让仓储能校验"这道题属于这场复习"，而不是只信一个题目
// 编号。
type CreateReviewSideThreadInput struct {
	SessionID string

	ItemID string
}

// CreateSideInteractionInput 表示创建一轮旁路问题的请求参数。
type CreateSideInteractionInput struct {
	RequestID string

	Content string

	MemorySearchMode string
}

// RetrySideInteractionInput 表示旁路失败或取消后的重试请求参数。
type RetrySideInteractionInput struct {
	ParentRequestID string

	RequestID string

	MemorySearchMode string
}

// SideThreadPage 表示包含分页元数据的一页旁路线程。
type SideThreadPage struct {
	Items []model.SideThread

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// SideInteractionPage 表示包含分页元数据的一页旁路轮次。
type SideInteractionPage struct {
	Items []repository.SideInteractionRun

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// SideInteractionUserReader 定义旁路业务查询当前用户所需要的能力。
type SideInteractionUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// SideInteractionRepository 定义旁路业务层所需要的原子数据操作。
type SideInteractionRepository interface {
	CreateOrGetThread(
		ctx context.Context,
		userID string,
		conversationID string,
		anchorMessageID string,
	) (*model.SideThread, bool, error)

	CreateOrGetReviewThread(
		ctx context.Context,
		userID string,
		sessionID string,
		itemID string,
	) (*model.SideThread, bool, error)

	GetThread(
		ctx context.Context,
		userID string,
		threadID string,
	) (*model.SideThread, error)

	// GetRuntimeContext 按当前用户读取旁路运行的锚点上下文，越权与不存在
	// 返回 not found。
	//
	// 新工作准入用它做幂等预检：编号属于当前用户时不重复扣额度，内容一致
	// 与重试资格仍由原有原子仓储方法判定。
	GetRuntimeContext(
		ctx context.Context,
		userID string,
		requestID string,
	) (*repository.SideInteractionRuntimeContext, error)

	ListThreads(
		ctx context.Context,
		userID string,
		conversationID string,
		limit int,
		offset int,
	) (*repository.SideThreadListPage, error)

	SoftDeleteThread(
		ctx context.Context,
		userID string,
		threadID string,
		expectedVersion int,
	) (*model.SideThread, error)

	CreateInteraction(
		ctx context.Context,
		input repository.CreateSideInteractionInput,
	) (*repository.CreatedSideInteraction, error)

	GetInteraction(
		ctx context.Context,
		userID string,
		interactionID string,
	) (*repository.SideInteractionRun, error)

	ListInteractions(
		ctx context.Context,
		userID string,
		threadID string,
		limit int,
		offset int,
	) (*repository.SideInteractionListPage, error)

	RetrySideInteraction(
		ctx context.Context,
		input repository.RetrySideInteractionInput,
	) (*repository.SideInteractionRun, error)
}

// SideInteractionService 负责旁路线程、轮次和重试的业务校验与授权。
type SideInteractionService struct {
	userReader SideInteractionUserReader

	repository SideInteractionRepository

	// admission 是新工作的准入判定：用户桶与平台总桶一次原子判定。
	admission ratelimit.Admission

	contextCache cache.ContextCache
}

// NewSideInteractionService 创建旁路业务服务。
//
// admission 是必填依赖：新旁路提问与主动重试都必须先过用户桶和平台总桶，
// 缺失时直接失败，而不是退化成没有限流的静默放行。
func NewSideInteractionService(
	userReader SideInteractionUserReader,
	repository SideInteractionRepository,
	admission ratelimit.Admission,
	contextCaches ...cache.ContextCache,
) (*SideInteractionService, error) {
	if admission == nil {
		return nil, ErrSideInteractionAdmissionRequired
	}

	sideService := &SideInteractionService{
		userReader: userReader,
		repository: repository,
		admission:  admission,
	}
	if len(contextCaches) > 0 {
		sideService.contextCache = contextCaches[0]
	}
	return sideService, nil
}

// CreateThread 创建或取得当前用户锚点对应的旁路线程。
func (s *SideInteractionService) CreateThread(
	ctx context.Context,
	userID string,
	input CreateSideThreadInput,
) (*model.SideThread, bool, error) {
	if !isValidSideID(input.ConversationID) {
		return nil, false, ErrInvalidSideConversationID
	}
	if !isValidSideID(input.AnchorMessageID) {
		return nil, false, ErrInvalidSideAnchorMessageID
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, false, err
	}

	return s.repository.CreateOrGetThread(
		ctx,
		user.ID,
		input.ConversationID,
		input.AnchorMessageID,
	)
}

// CreateReviewThread 在已结束的复习题目上创建或取得旁路线程。
//
// 入口是受控的：普通旁路创建只服务 main 会话，复习会话只能走这里，并且必须
// 复习已结束、这道题已完成评价且反馈已写回。
func (s *SideInteractionService) CreateReviewThread(
	ctx context.Context,
	userID string,
	input CreateReviewSideThreadInput,
) (*model.SideThread, bool, error) {
	if !isValidSideID(input.SessionID) {
		return nil, false, ErrInvalidReviewSessionID
	}
	if !isValidSideID(input.ItemID) {
		return nil, false, ErrInvalidReviewItemID
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, false, err
	}

	return s.repository.CreateOrGetReviewThread(
		ctx,
		user.ID,
		input.SessionID,
		input.ItemID,
	)
}

// GetThread 查询当前用户可访问的旁路线程。
func (s *SideInteractionService) GetThread(
	ctx context.Context,
	userID string,
	threadID string,
) (*model.SideThread, error) {
	if !isValidSideID(threadID) {
		return nil, ErrInvalidSideThreadID
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	return s.repository.GetThread(ctx, user.ID, threadID)
}

// ListThreads 分页查询当前用户在指定会话下的旁路线程。
func (s *SideInteractionService) ListThreads(
	ctx context.Context,
	userID string,
	conversationID string,
	limit int,
	offset int,
) (*SideThreadPage, error) {
	if !isValidSideID(conversationID) {
		return nil, ErrInvalidSideConversationID
	}

	limit, offset, err := normalizeSidePagination(
		limit,
		offset,
		DefaultSideThreadListLimit,
	)
	if err != nil {
		return nil, err
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	stored, err := s.repository.ListThreads(
		ctx,
		user.ID,
		conversationID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	return &SideThreadPage{
		Items:  stored.Items,
		Limit:  limit,
		Offset: offset,
		Total:  stored.Total,
		HasMore: sidePageHasMore(
			offset,
			len(stored.Items),
			stored.Total,
		),
	}, nil
}

// DeleteThread 按版本号软删除当前用户的旁路线程。
func (s *SideInteractionService) DeleteThread(
	ctx context.Context,
	userID string,
	threadID string,
	expectedVersion int,
) (*model.SideThread, error) {
	if !isValidSideID(threadID) {
		return nil, ErrInvalidSideThreadID
	}
	if !isValidSideVersion(expectedVersion) {
		return nil, ErrInvalidSideThreadVersion
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	deletedThread, err := s.repository.SoftDeleteThread(
		ctx,
		user.ID,
		threadID,
		expectedVersion,
	)
	if err != nil {
		return nil, err
	}
	cache.InvalidateSideThreadBestEffort(
		ctx,
		s.contextCache,
		user.ID,
		deletedThread.ConversationID,
		deletedThread.ID,
	)
	return deletedThread, nil
}

// CreateInteraction 校验问题并原子创建旁路轮次和 pending 运行。
func (s *SideInteractionService) CreateInteraction(
	ctx context.Context,
	userID string,
	threadID string,
	input CreateSideInteractionInput,
) (*repository.CreatedSideInteraction, error) {
	if !isValidSideID(threadID) {
		return nil, ErrInvalidSideThreadID
	}

	requestID, err := normalizeSideRequestID(input.RequestID)
	if err != nil {
		return nil, err
	}

	content, err := normalizeSideQuestion(input.Content)
	if err != nil {
		return nil, err
	}
	memorySearchMode := input.MemorySearchMode
	if memorySearchMode == "" {
		memorySearchMode = model.AgentRunMemorySearchModeAuto
	}
	if !isValidMemorySearchMode(memorySearchMode) {
		return nil, ErrInvalidMemorySearchMode
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	// 父线程先按当前用户校验归属：别人的线程不能借这个入口产生新工作，
	// 此时不扣额度也不写库。
	if _, err := s.repository.GetThread(
		ctx,
		user.ID,
		threadID,
	); err != nil {
		return nil, err
	}

	if err := s.admitNewSideInteraction(
		ctx,
		user.ID,
		requestID,
	); err != nil {
		return nil, err
	}

	createdInteraction, err := s.repository.CreateInteraction(
		ctx,
		repository.CreateSideInteractionInput{
			UserID:           user.ID,
			SideThreadID:     threadID,
			RequestID:        requestID,
			QuestionContent:  content,
			MemorySearchMode: memorySearchMode,
		},
	)
	if err != nil {
		return nil, err
	}
	return createdInteraction, nil
}

// GetInteraction 查询当前用户可访问的旁路轮次及最新运行。
func (s *SideInteractionService) GetInteraction(
	ctx context.Context,
	userID string,
	interactionID string,
) (*repository.SideInteractionRun, error) {
	if !isValidSideID(interactionID) {
		return nil, ErrInvalidSideInteractionID
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	return s.repository.GetInteraction(ctx, user.ID, interactionID)
}

// ListInteractions 分页查询线程中的旁路轮次，并计算是否还有下一页。
func (s *SideInteractionService) ListInteractions(
	ctx context.Context,
	userID string,
	threadID string,
	limit int,
	offset int,
) (*SideInteractionPage, error) {
	if !isValidSideID(threadID) {
		return nil, ErrInvalidSideThreadID
	}

	limit, offset, err := normalizeSidePagination(
		limit,
		offset,
		DefaultSideInteractionListLimit,
	)
	if err != nil {
		return nil, err
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	stored, err := s.repository.ListInteractions(
		ctx,
		user.ID,
		threadID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	return &SideInteractionPage{
		Items:  stored.Items,
		Limit:  limit,
		Offset: offset,
		Total:  stored.Total,
		HasMore: sidePageHasMore(
			offset,
			len(stored.Items),
			stored.Total,
		),
	}, nil
}

// RetryInteraction 为失败或取消的旁路运行创建一条不分叉的重试运行。
func (s *SideInteractionService) RetryInteraction(
	ctx context.Context,
	userID string,
	parentRequestID string,
	input RetrySideInteractionInput,
) (*repository.SideInteractionRun, error) {
	parentRequestID, err := normalizeSideRequestID(parentRequestID)
	if err != nil {
		return nil, err
	}

	requestID, err := normalizeSideRequestID(input.RequestID)
	if err != nil {
		return nil, err
	}
	if input.MemorySearchMode != "" &&
		!isValidMemorySearchMode(input.MemorySearchMode) {
		return nil, ErrInvalidMemorySearchMode
	}

	user, err := s.getActiveSideUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	// 父运行先按当前用户校验归属：越权与不存在的运行不能借重试入口产生
	// 新工作，此时不扣额度也不写库；是否允许重试仍由原有原子仓储方法判定。
	if _, err := s.repository.GetRuntimeContext(
		ctx,
		user.ID,
		parentRequestID,
	); err != nil {
		return nil, err
	}

	if err := s.admitNewSideInteraction(
		ctx,
		user.ID,
		requestID,
	); err != nil {
		return nil, err
	}

	retriedInteraction, err := s.repository.RetrySideInteraction(
		ctx,
		repository.RetrySideInteractionInput{
			UserID:           user.ID,
			ParentRequestID:  parentRequestID,
			RequestID:        requestID,
			MemorySearchMode: input.MemorySearchMode,
		},
	)
	if err != nil {
		return nil, err
	}
	return retriedInteraction, nil
}

func isValidMemorySearchMode(mode string) bool {
	return mode == model.AgentRunMemorySearchModeOff ||
		mode == model.AgentRunMemorySearchModeAuto ||
		mode == model.AgentRunMemorySearchModeForce
}

// admitNewSideInteraction 为一次新的旁路工作做用户作用域幂等预检与一次原子准入。
//
// 预检用运行上下文查询回答"当前用户是否已经有这个编号的请求"：命中时限流器
// 零调用，由原有原子仓储方法决定返回原结果还是原冲突；只有确认是新请求时才
// 扣一次"用户桶 + 平台总桶"的额度。预检读库失败原样返回，既不扣额度也不写库。
func (s *SideInteractionService) admitNewSideInteraction(
	ctx context.Context,
	userID string,
	requestID string,
) error {
	_, err := s.repository.GetRuntimeContext(
		ctx,
		userID,
		requestID,
	)
	if err == nil {
		return nil
	}
	if !errors.Is(err, repository.ErrAgentRunNotFound) {
		return err
	}

	return s.admission.AllowAI(ctx, userID)
}

// getActiveSideUser 查询学生或教师用户，并确认账号可用。
func (s *SideInteractionService) getActiveSideUser(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	if s == nil || s.userReader == nil || s.repository == nil {
		return nil, ErrSideInteractionForbidden
	}

	user, err := s.userReader.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, repository.ErrUserNotFound
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent && user.Role != model.UserRoleTeacher {
		return nil, ErrSideInteractionForbidden
	}

	return user, nil
}

// normalizeSideQuestion 清理旁路问题并按 Unicode 字符数执行 1–5000 限制。
func normalizeSideQuestion(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", ErrInvalidSideQuestion
	}

	value = strings.TrimSpace(value)
	if value == "" || utf8.RuneCountInString(value) > MaxSideQuestionLength {
		return "", ErrInvalidSideQuestion
	}

	return value, nil
}

// normalizeSideRequestID 复用主运行请求编号规则，但返回旁路专用错误。
func normalizeSideRequestID(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", ErrInvalidSideRequestID
	}

	value = strings.TrimSpace(value)
	if value == "" || utf8.RuneCountInString(value) > MaxAgentRequestIDLength {
		return "", ErrInvalidSideRequestID
	}

	return value, nil
}

// normalizeSidePagination 规范化旁路线程和轮次列表分页参数。
func normalizeSidePagination(limit, offset, defaultLimit int) (int, int, error) {
	if limit == 0 {
		limit = defaultLimit
	}
	if limit < 1 || limit > MaxSideListLimit || offset < 0 {
		return 0, 0, ErrInvalidSidePagination
	}

	return limit, offset, nil
}

// sidePageHasMore 判断旁路分页当前页后是否仍有记录。
func sidePageHasMore(offset, itemCount int, total int64) bool {
	return int64(offset)+int64(itemCount) < total
}

// isValidSideID 复用 UUID 格式校验，统一旁路对象的编号边界。
func isValidSideID(value string) bool {
	return isValidConversationID(value)
}

// isValidSideVersion 判断旁路线程的乐观锁版本是否有效。
func isValidSideVersion(value int) bool {
	return value >= 1 && value < math.MaxInt32
}
