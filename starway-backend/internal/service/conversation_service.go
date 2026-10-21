package service

import (
	"context"      // 传递业务请求的取消信号和超时。
	"encoding/hex" // 校验 UUID 中除分隔符外的字符。
	"errors"       // 定义业务层错误。
	"math"         // 限制数据库 INTEGER 版本的有效范围。
	"strings"      // 清理会话元数据、请求编号和消息内容。
	"time"         // 用相对周期表达图片绑定有效期。
	"unicode/utf8" // 按字符校验中文和英文文本长度。

	"github.com/google/uuid"                             // 把图片编号规范化为 UUID 规范文本。
	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 删除会话后失效其 Redis 上下文缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户、会话和消息模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 用 AI 用户桶和平台总桶判定新工作准入。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用会话和 Agent 运行仓储。
)

const (
	DefaultConversationListLimit = 20

	MaxConversationListLimit = 100

	MaxConversationTitleLength = 200

	MaxConversationSubjectLength = 100

	MaxConversationEducationStageLength = 100

	MaxAgentRequestIDLength = 100

	MaxConversationMessageLength = 100000

	// MaxConversationMessageImages 是单条主线消息允许绑定的图片数量上限，
	// 与数据库配置的硬上限保持一致，图片选项传入更大的值会被拒绝。
	MaxConversationMessageImages = 3

	// MaxConversationImageIDLength 是图片编号进入解析器之前的字节上限，远大于
	// 规范 UUID 文本长度，只用于挡住任意长的输入。
	MaxConversationImageIDLength = 64
)

var (
	ErrAIConversationForbidden = errors.New(
		"AI conversation forbidden",
	)

	// ErrConversationAdmissionRequired 表示创建服务时缺少 AI 准入组件。
	ErrConversationAdmissionRequired = errors.New(
		"conversation admission is required",
	)

	ErrInvalidConversationID = errors.New(
		"invalid conversation ID",
	)

	ErrInvalidConversationTitle = errors.New(
		"invalid conversation title",
	)

	ErrInvalidConversationSubject = errors.New(
		"invalid conversation subject",
	)

	ErrInvalidConversationEducationStage = errors.New(
		"invalid conversation education stage",
	)

	ErrInvalidConversationPagination = errors.New(
		"invalid conversation pagination",
	)

	ErrInvalidConversationVersion = errors.New(
		"invalid conversation version",
	)

	ErrInvalidAgentRequestID = errors.New(
		"invalid agent request ID",
	)

	ErrInvalidConversationMessage = errors.New(
		"invalid conversation message",
	)

	// ErrDualPathUnavailable 表示请求事实要求双路径新能力，但当前用户不可用。
	//
	// 它发生在**扣减限流额度、创建记录与发出 Runtime 请求之前**：显式 concise/deep
	// 或带来源的请求在能力不可用时固定失败，绝不静默回落到 legacy 执行。
	ErrDualPathUnavailable = errors.New(
		"dual path capability unavailable",
	)

	// ErrInvalidAnswerMode 表示 answer_mode 取值不在受控集合内。
	ErrInvalidAnswerMode = errors.New(
		"invalid answer mode",
	)

	// ErrInvalidSourceRunID 表示 source_run_id 形状非法（空串/非 UUID）。
	ErrInvalidSourceRunID = errors.New(
		"invalid source run id",
	)

	ErrInvalidMemorySearchMode = errors.New(
		"invalid memory search mode",
	)

	// ErrInvalidConversationImageOptions 表示创建服务时图片绑定选项缺失或越界。
	ErrInvalidConversationImageOptions = errors.New(
		"invalid conversation image options",
	)

	// ErrInvalidConversationImageIDs 表示主线提问携带的图片编号非法、超长或超量。
	ErrInvalidConversationImageIDs = errors.New(
		"invalid conversation image IDs",
	)
)

// CreateConversationInput 表示创建会话时提供的标题和 Runtime 元数据。
// 标题可选；学科和学习阶段必须使用当前 Runtime 支持的枚举值。
type CreateConversationInput struct {
	Title *string

	Subject *string

	EducationStage *string
}

// AskConversationInput 表示用户发起一次 AI 请求的数据。
type AskConversationInput struct {
	RequestID string

	Content string

	MemorySearchMode string

	// ImageIDs 是按语义顺序携带的图片编号，nil 与空切片都表示纯文本提问。
	// 编号在查询用户之前就被规范化为 UUID：合法且互不重复的编号保持原有
	// 语义顺序，出现重复则直接拒绝，业务层不会修改调用方传入的切片。
	ImageIDs []string

	// AnswerMode 是请求给出的回答模式；nil 表示**省略**（不是 auto）。
	// 省略与显式 auto 在能力不可用时含义不同，因此必须用指针保留区别。
	AnswerMode *string

	// SourceRunID 是通用补问的来源运行；nil 表示普通提问。
	SourceRunID *string
}

// RetryAgentRunInput 表示主动重试一次失败或取消运行时的新请求编号。
//
// 重试不接受图片编号：新运行的图片只能沿父运行原有引用复制，客户端无法借
// 重试替换、追加或删除图片，因此这里没有也不应该有图片字段。
type RetryAgentRunInput struct {
	RequestID string
}

// ConversationImageOptions 表示主线提问允许携带的图片绑定选项。
//
// 必须由装配层从已验证的图片配置显式传入：业务层不读环境变量，也不自带
// 默认值，配置缺失时构造直接失败，而不是退化成没有上限的静默放行。
type ConversationImageOptions struct {
	// MaxImagesPerMessage 是单条主线消息允许绑定的图片数量上限。
	MaxImagesPerMessage int

	// BoundTTL 是图片绑定后相对延期的有效期，必须大于零。
	BoundTTL time.Duration
}

// ConversationPage 表示用户的一页会话。
type ConversationPage struct {
	Items []model.Conversation

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// ConversationMessagePage 表示一页会话消息。
type ConversationMessagePage struct {
	Items []repository.MessageHistoryItem

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// ConversationUserReader 定义查询当前用户所需的能力。
type ConversationUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// ConversationRepository 定义会话业务需要的数据访问能力。
type ConversationRepository interface {
	Rename(ctx context.Context, conversationID string, userID string, title string, expectedVersion int) (*model.Conversation, error)

	Create(
		ctx context.Context,
		userID string,
		title *string,
		subject *string,
		educationStage *string,
	) (*model.Conversation, error)

	GetByID(
		ctx context.Context,
		conversationID string,
	) (*model.Conversation, error)

	ListByUser(
		ctx context.Context,
		userID string,
		limit int,
		offset int,
	) (*repository.ConversationListPage, error)

	SoftDelete(
		ctx context.Context,
		conversationID string,
		userID string,
		expectedVersion int,
	) (*model.Conversation, error)
}

// ConversationAgentRunRepository 定义用户会话功能需要的 Agent 数据访问能力。
type ConversationAgentRunRepository interface {
	CreatePending(
		ctx context.Context,
		input repository.CreatePendingAgentRunInput,
	) (*repository.AgentRunTurn, error)

	GetByRequestID(
		ctx context.Context,
		requestID string,
	) (*repository.AgentRunTurn, error)

	// GetMode 按当前用户读取运行模式，越权与不存在返回 not found。
	//
	// 新工作准入用它做幂等预检：编号属于当前用户时不重复扣额度，内容指纹与
	// 重试资格仍由原有原子仓储方法判定。
	GetMode(
		ctx context.Context,
		userID string,
		requestID string,
	) (string, error)

	RetryMain(
		ctx context.Context,
		input repository.RetryMainAgentRunInput,
	) (*repository.AgentRunTurn, error)

	// CreateClarificationContinuation 原子创建一次"通用补问继续"运行。
	//
	// 来源资格、URL 会话一致性、有序图片与幂等指纹都在它的写事务内做权威判定。
	CreateClarificationContinuation(
		ctx context.Context,
		input repository.CreateClarificationContinuationInput,
	) (*repository.AgentRunTurn, error)

	ListMessagesByConversation(
		ctx context.Context,
		conversationID string,
		userID string,
		limit int,
		offset int,
	) (*repository.MessageListPage, error)
}

// DualPathAdmission 是"双路径新能力是否对当前用户开放"的注入缝。
//
// 默认 nil ⇒ **不可用**：生产默认仍是 legacy，不新增环境开关、不组装 Python 模型。
// 测试显式注入 Enabled 返回 true 的实现。任务 16 会替换这一处装配（由正式账号与
// 配置驱动的模型工厂选择），本卡不实现模型工厂、不做默认切换。
type DualPathAdmission interface {
	Enabled(userID string) bool
}

// ClarificationSourceReader 是通用补问来源在**扣额度之前**的最低限度只读检查。
//
// 它只做形状与归属的廉价检查，让明显越权/明显不可用的来源在扣减限流额度与创建
// 记录之前被拒绝；**权威判定仍在创建事务内**（仓储 + 行锁）。
type ClarificationSourceReader interface {
	VerifyContinuationSource(
		ctx context.Context,
		userID string,
		conversationID string,
		sourceRunID string,
	) error
}

// RequestSelectionFacts 是 Ask/Retry 解析出的请求事实。
//
// 两个字段都用指针：nil 是**有语义的值**，不是"未填"。
//   - AnswerMode  nil ⇒ 省略；非 nil ⇒ 显式给出（可能是 auto）
//   - SourceRunID nil ⇒ 普通提问；非 nil 非空 ⇒ 通用补问继续
//
// 来源用**单一字段**表达，从构造上排除"有来源但编号为空"的自相矛盾状态。
type RequestSelectionFacts struct {
	AnswerMode  *string
	SourceRunID *string
}

// ConversationService 负责 AI 会话权限、输入校验和分页处理。
type ConversationService struct {
	userReader ConversationUserReader

	conversationRepository ConversationRepository

	agentRunRepository ConversationAgentRunRepository

	// admission 是新工作的准入判定：用户桶与平台总桶一次原子判定。
	admission ratelimit.Admission

	// imageOptions 是图片绑定的数量上限与有效期，由装配层显式传入。
	imageOptions ConversationImageOptions

	contextCache cache.ContextCache

	// dualPathAdmission 与 clarificationSourceReader 都是**可选**注入缝：默认 nil
	// 表示新能力未装配，旧行为完全不变，也不新增环境开关。
	dualPathAdmission         DualPathAdmission
	clarificationSourceReader ClarificationSourceReader
}

// NewConversationService 创建 AI 会话业务服务。
//
// admission 是必填依赖：提问与主动重试都必须先过用户桶和平台总桶，缺失时
// 直接失败，而不是退化成没有限流的静默放行。imageOptions 同样必填：图片
// 上限或有效期非法时构造失败，业务层不提供任何默认值。
func NewConversationService(
	userReader ConversationUserReader,
	conversationRepository ConversationRepository,
	agentRunRepository ConversationAgentRunRepository,
	admission ratelimit.Admission,
	imageOptions ConversationImageOptions,
	contextCaches ...cache.ContextCache,
) (*ConversationService, error) {
	if admission == nil {
		return nil, ErrConversationAdmissionRequired
	}

	if err := validateConversationImageOptions(imageOptions); err != nil {
		return nil, err
	}

	conversationService := &ConversationService{
		userReader:             userReader,
		conversationRepository: conversationRepository,
		agentRunRepository:     agentRunRepository,
		admission:              admission,
		imageOptions:           imageOptions,
	}
	if len(contextCaches) > 0 {
		conversationService.contextCache = contextCaches[0]
	}
	return conversationService, nil
}

// WithDualPathAdmission 注入双路径能力开关；不注入即表示未装配（默认 legacy）。
func (s *ConversationService) WithDualPathAdmission(admission DualPathAdmission) *ConversationService {
	s.dualPathAdmission = admission
	return s
}

// WithClarificationSourceReader 注入通用补问来源的预检读取器。
func (s *ConversationService) WithClarificationSourceReader(
	reader ClarificationSourceReader,
) *ConversationService {
	s.clarificationSourceReader = reader
	return s
}

// admitOwned 返回"本次请求的限流准入"回调：由仓储在**取得 request_id 创建资格
// 之后**、同一个事务内调用一次。重放分支不会调用它。
func (s *ConversationService) admitOwned(userID string) repository.AdmitFunc {
	admission := s.admission
	return func(ctx context.Context) error {
		return admission.AllowAI(ctx, userID)
	}
}

// normalizeSourceRunID 校验并规范化通用补问的来源运行编号。
//
// 口径与图片编号一致：字符串边界检查 → uuid.Parse 判合法性 → 统一成规范文本。
// 非法值在这里被拒绝，**不会**到达能力查询、来源读取或仓储调用。
func normalizeSourceRunID(value string) (string, error) {
	if value == "" ||
		!utf8.ValidString(value) ||
		len(value) > MaxAgentRequestIDLength ||
		strings.TrimSpace(value) != value {
		return "", ErrInvalidSourceRunID
	}
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", ErrInvalidSourceRunID
	}
	return parsed.String(), nil
}

// dualPathEnabled 报告双路径新能力当前是否对该用户开放；未装配即不可用。
func (s *ConversationService) dualPathEnabled(userID string) bool {
	return s.dualPathAdmission != nil && s.dualPathAdmission.Enabled(userID)
}

// resolveSelectionFacts 把请求事实 + 能力开关变成"将落库的请求事实"。
//
// 先做**形状与取值**校验：非法模式/非法来源先于任何能力判定被拒绝，且空来源
// 返回 ErrInvalidSourceRunID，不会被误报成模式错误。
//
// 能力**不可用**：省略模式与显式 auto **都可以**保持 legacy（两者此时语义相同），
// 落库 answer_mode 为 **NULL**（NULL 的含义是"未按新能力准入"）；显式
// concise/deep 或带来源一律拒绝——早于扣额度、建记录与 Runtime 请求。
//
// 能力**可用**：落库规范化 answer_mode（含 auto）。它声明的是"这条运行已按新能力
// 准入"这一**请求事实**，不是 execution_path（真实解题路径只在完成时写入）。
func (s *ConversationService) resolveSelectionFacts(
	userID string,
	facts RequestSelectionFacts,
) (*string, *string, error) {
	if facts.AnswerMode != nil && !model.IsAnswerMode(*facts.AnswerMode) {
		return nil, nil, ErrInvalidAnswerMode
	}
	if facts.SourceRunID != nil {
		normalizedSourceRunID, err := normalizeSourceRunID(*facts.SourceRunID)
		if err != nil {
			return nil, nil, err
		}
		facts.SourceRunID = &normalizedSourceRunID
	}

	if !s.dualPathEnabled(userID) {
		if facts.SourceRunID != nil {
			return nil, nil, ErrDualPathUnavailable
		}
		if facts.AnswerMode != nil && *facts.AnswerMode != model.AnswerModeAuto {
			return nil, nil, ErrDualPathUnavailable
		}
		// 省略或显式 auto：同样保持 legacy，持久化 NULL。
		return nil, nil, nil
	}

	mode := model.AnswerModeAuto
	if facts.AnswerMode != nil {
		mode = *facts.AnswerMode
	}
	return &mode, facts.SourceRunID, nil
}

// CreateConversation 创建当前用户的学习会话。
func (s *ConversationService) CreateConversation(
	ctx context.Context,
	userID string,
	input CreateConversationInput,
) (*model.Conversation, error) {
	user, err := s.getActiveConversationUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	title, err := normalizeOptionalConversationText(
		input.Title,
		MaxConversationTitleLength,
		ErrInvalidConversationTitle,
	)
	if err != nil {
		return nil, err
	}

	subject, err := normalizeConversationSubject(
		input.Subject,
	)
	if err != nil {
		return nil, err
	}

	educationStage, err := normalizeConversationEducationStage(
		input.EducationStage,
	)
	if err != nil {
		return nil, err
	}

	return s.conversationRepository.Create(
		ctx,
		user.ID,
		title,
		subject,
		educationStage,
	)
}

// GetConversation 查询当前用户拥有的有效普通会话。
func (s *ConversationService) GetConversation(
	ctx context.Context,
	userID string,
	conversationID string,
) (*model.Conversation, error) {
	if !isValidConversationID(conversationID) {
		return nil, ErrInvalidConversationID
	}

	user, err := s.getActiveConversationUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	return s.getMainConversation(
		ctx,
		user.ID,
		conversationID,
	)
}

// ListConversations 分页查询当前用户的有效普通会话。
//
// 复习会话由复习接口单独返回，这里的分页总数也只统计 main。
func (s *ConversationService) ListConversations(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) (*ConversationPage, error) {
	user, err := s.getActiveConversationUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	limit, offset, err = normalizeConversationPagination(
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	storedPage, err := s.conversationRepository.ListByUser(
		ctx,
		user.ID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	return &ConversationPage{
		Items:  storedPage.Items,
		Limit:  limit,
		Offset: offset,
		Total:  storedPage.Total,
		HasMore: conversationPageHasMore(
			offset,
			len(storedPage.Items),
			storedPage.Total,
		),
	}, nil
}

// RenameConversation 只修改当前用户普通会话的标题，不重建会话或运行。
func (s *ConversationService) RenameConversation(ctx context.Context, userID, conversationID, title string, expectedVersion int) (*model.Conversation, error) {
	if !isValidConversationID(conversationID) {
		return nil, ErrInvalidConversationID
	}
	if expectedVersion < 1 || expectedVersion >= math.MaxInt32 {
		return nil, ErrInvalidConversationVersion
	}
	normalized, err := normalizeOptionalConversationText(&title, MaxConversationTitleLength, ErrInvalidConversationTitle)
	if err != nil || normalized == nil {
		return nil, ErrInvalidConversationTitle
	}
	user, err := s.getActiveConversationUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	conversation, err := s.getMainConversation(ctx, user.ID, conversationID)
	if err != nil {
		return nil, err
	}
	if conversation.Version != expectedVersion {
		return nil, repository.ErrConversationUpdateConflict
	}
	updated, err := s.conversationRepository.Rename(ctx, conversation.ID, user.ID, *normalized, expectedVersion)
	if err != nil {
		return nil, err
	}
	cache.InvalidateConversationBestEffort(ctx, s.contextCache, user.ID, conversation.ID)
	return updated, nil
}

// DeleteConversation 通过版本号软删除当前用户的普通会话。
func (s *ConversationService) DeleteConversation(
	ctx context.Context,
	userID string,
	conversationID string,
	expectedVersion int,
) (*model.Conversation, error) {
	if !isValidConversationID(conversationID) {
		return nil, ErrInvalidConversationID
	}

	if expectedVersion < 1 ||
		expectedVersion >= math.MaxInt32 {
		return nil, ErrInvalidConversationVersion
	}

	user, err := s.getActiveConversationUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	conversation, err := s.getMainConversation(
		ctx,
		user.ID,
		conversationID,
	)
	if err != nil {
		return nil, err
	}

	if conversation.Version != expectedVersion {
		return nil, repository.ErrConversationUpdateConflict
	}

	deletedConversation, err := s.conversationRepository.SoftDelete(
		ctx,
		conversation.ID,
		user.ID,
		expectedVersion,
	)
	if err != nil {
		return nil, err
	}
	cache.InvalidateConversationBestEffort(
		ctx,
		s.contextCache,
		user.ID,
		conversation.ID,
	)
	return deletedConversation, nil
}

// AskConversation 验证用户问题并原子创建等待执行的 Agent 运行。
func (s *ConversationService) AskConversation(
	ctx context.Context,
	userID string,
	conversationID string,
	input AskConversationInput,
) (*repository.AgentRunTurn, error) {
	if !isValidConversationID(conversationID) {
		return nil, ErrInvalidConversationID
	}

	requestID, err := normalizeAgentRequestID(
		input.RequestID,
	)
	if err != nil {
		return nil, err
	}

	content, err := normalizeConversationMessage(
		input.Content,
	)
	if err != nil {
		return nil, err
	}

	memorySearchMode := input.MemorySearchMode
	if memorySearchMode == "" {
		memorySearchMode = model.AgentRunMemorySearchModeAuto
	}
	if memorySearchMode != model.AgentRunMemorySearchModeOff &&
		memorySearchMode != model.AgentRunMemorySearchModeAuto &&
		memorySearchMode != model.AgentRunMemorySearchModeForce {
		return nil, ErrInvalidMemorySearchMode
	}

	// 图片编号在触碰任何下游之前校验并规范化：非法编号不查用户、不查会话、
	// 不扣额度、不写库。纯文本提问同样走这一条路径，ImageIDs 为 nil。
	imageIDs, err := normalizeConversationImageIDs(
		input.ImageIDs,
		s.imageOptions.MaxImagesPerMessage,
	)
	if err != nil {
		return nil, err
	}

	user, err := s.getActiveConversationUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	// 提问同样只服务普通会话：复习会话必须走复习接口的状态机，不能借普通
	// 提问入口插入主线运行。
	if _, err := s.getMainConversation(
		ctx,
		user.ID,
		conversationID,
	); err != nil {
		return nil, err
	}

	// 已存在且归属合法的请求按**持久化事实**处理：它不应被**当前**能力开关
	// 重新支配（开关后来打开不能把原 legacy 请求算成 auto；开关后来关闭也不能
	// 让原 dual_path 请求提前失败）。这里的预查询**只**用来决定"是否还要跑
	// 当前能力准入"；重放/冲突的最终判定仍在创建事务内由仓储负责。
	_, modeErr := s.agentRunRepository.GetMode(ctx, user.ID, requestID)
	isNewRequest := errors.Is(modeErr, repository.ErrAgentRunNotFound)
	if modeErr != nil && !isNewRequest {
		return nil, modeErr
	}

	var answerMode *string
	sourceRunID := input.SourceRunID

	if isNewRequest {
		// 只有**新建**请求才执行当前能力准入；不通过时早于扣额度、建记录与
		// Runtime 请求。
		resolvedMode, resolvedSource, err := s.resolveSelectionFacts(
			user.ID,
			RequestSelectionFacts{
				AnswerMode:  input.AnswerMode,
				SourceRunID: input.SourceRunID,
			},
		)
		if err != nil {
			return nil, err
		}
		answerMode, sourceRunID = resolvedMode, resolvedSource
	} else {
		// 重放：把请求**声明的**形状透传（省略按默认 auto 归一），由仓储用
		// 持久化事实做完整指纹比较。
		declaredMode := model.AnswerModeAuto
		if input.AnswerMode != nil {
			declaredMode = *input.AnswerMode
		}
		answerMode = &declaredMode
	}

	// 通用补问继续：**新建**请求在扣额度之前先做一次只读形状/归属检查；
	// 重放不做这一步（权威判定在创建事务内，且来源读取器存在与否不应改变
	// 一条已存在请求的结局）。
	if sourceRunID != nil {
		normalizedSource, err := normalizeSourceRunID(*sourceRunID)
		if err != nil {
			return nil, err
		}

		if isNewRequest {
			if s.clarificationSourceReader == nil {
				// 未装配来源读取器 ⇒ 新能力不可用，固定失败，绝不回落成普通提问。
				return nil, ErrDualPathUnavailable
			}
			if err := s.clarificationSourceReader.VerifyContinuationSource(
				ctx,
				user.ID,
				conversationID,
				normalizedSource,
			); err != nil {
				return nil, err
			}
		}

		continuationMode := model.AnswerModeAuto
		if answerMode != nil {
			continuationMode = *answerMode
		}

		createdTurn, err := s.agentRunRepository.CreateClarificationContinuation(
			ctx,
			repository.CreateClarificationContinuationInput{
				SourceRunID:      normalizedSource,
				ConversationID:   conversationID,
				UserID:           user.ID,
				RequestID:        requestID,
				UserContent:      content,
				MemorySearchMode: memorySearchMode,
				AnswerMode:       continuationMode,
				ImageIDs:         imageIDs,
				BoundTTL:         s.imageOptions.BoundTTL,
				AdmitRequest:     s.admitOwned(user.ID),
			},
		)
		if err != nil {
			return nil, err
		}
		return createdTurn, nil
	}

	// 有效期只有带图片时才被仓储读取，纯文本请求带上它也会被忽略：单一
	// 代码路径，避免按图片数量分叉出两套入参。
	//
	// 限流扣减由仓储在**取得 request_id 创建资格之后**、同一个事务内调用一次：
	// 同编号并发首次请求只有一个事务扣减，另一个走重放分支（零准入）。
	createdTurn, err := s.agentRunRepository.CreatePending(
		ctx,
		repository.CreatePendingAgentRunInput{
			ConversationID:   conversationID,
			UserID:           user.ID,
			RequestID:        requestID,
			UserContent:      content,
			MemorySearchMode: memorySearchMode,
			ImageIDs:         imageIDs,
			BoundTTL:         s.imageOptions.BoundTTL,
			AnswerMode:       answerMode,
			AdmitRequest:     s.admitOwned(user.ID),
		},
	)
	if err != nil {
		return nil, err
	}
	return createdTurn, nil
}

// ListMessages 分页查询当前用户普通会话的消息。
func (s *ConversationService) ListMessages(
	ctx context.Context,
	userID string,
	conversationID string,
	limit int,
	offset int,
) (*ConversationMessagePage, error) {
	if !isValidConversationID(conversationID) {
		return nil, ErrInvalidConversationID
	}

	user, err := s.getActiveConversationUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	limit, offset, err = normalizeConversationPagination(
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	// 复习会话的消息里包含题目和评价过程，只能从复习接口读取。
	if _, err := s.getMainConversation(
		ctx,
		user.ID,
		conversationID,
	); err != nil {
		return nil, err
	}

	storedPage, err := s.agentRunRepository.ListMessagesByConversation(
		ctx,
		conversationID,
		user.ID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	return &ConversationMessagePage{
		Items:  storedPage.Items,
		Limit:  limit,
		Offset: offset,
		Total:  storedPage.Total,
		HasMore: conversationPageHasMore(
			offset,
			len(storedPage.Items),
			storedPage.Total,
		),
	}, nil
}

// GetAgentRun 查询当前用户有权访问的一次 Agent 运行。
func (s *ConversationService) GetAgentRun(
	ctx context.Context,
	userID string,
	requestID string,
) (*repository.AgentRunTurn, error) {
	requestID, err := normalizeAgentRequestID(
		requestID,
	)
	if err != nil {
		return nil, err
	}

	user, err := s.getActiveConversationUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	turn, err := s.agentRunRepository.GetByRequestID(
		ctx,
		requestID,
	)
	if err != nil {
		return nil, err
	}

	conversation, err := s.conversationRepository.GetByID(
		ctx,
		turn.Run.ConversationID,
	)
	if errors.Is(
		err,
		repository.ErrConversationNotFound,
	) {
		return nil, repository.ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}

	if conversation.UserID != user.ID {
		return nil, repository.ErrAgentRunNotFound
	}

	return turn, nil
}

// RetryAgentRun 为失败或取消的主线运行创建一条新的待执行运行。
func (s *ConversationService) RetryAgentRun(
	ctx context.Context,
	userID string,
	parentRequestID string,
	input RetryAgentRunInput,
) (*repository.AgentRunTurn, error) {
	parentRequestID, err := normalizeAgentRequestID(parentRequestID)
	if err != nil {
		return nil, err
	}

	requestID, err := normalizeAgentRequestID(input.RequestID)
	if err != nil {
		return nil, err
	}

	user, err := s.getActiveConversationUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	// 父运行先按当前用户校验归属与业务入口类型：越权、不存在的运行和非
	// 主线运行都不能借重试入口产生新工作，此时不扣额度也不写库。
	parentMode, err := s.agentRunRepository.GetMode(
		ctx,
		user.ID,
		parentRequestID,
	)
	if err != nil {
		return nil, err
	}
	if parentMode != model.AgentRunModeMain {
		return nil, repository.ErrAgentRunRetryNotAllowed
	}

	// 重试不传图片编号：父运行原有引用由仓储按新运行复制，这里只补上延期
	// 图片所需的相对有效期。
	//
	// 限流扣减同样由仓储在**取得 request_id 创建资格、且父运行资格与有效图片组
	// 都校验完成之后**、同一个事务内调用一次；重放分支零准入。
	retriedTurn, err := s.agentRunRepository.RetryMain(
		ctx,
		repository.RetryMainAgentRunInput{
			UserID:          user.ID,
			ParentRequestID: parentRequestID,
			RequestID:       requestID,
			BoundTTL:        s.imageOptions.BoundTTL,
			DualPathEnabled: s.dualPathEnabled(user.ID),
			AdmitRequest:    s.admitOwned(user.ID),
		},
	)
	if err != nil {
		// 仓储在锁内判定"父运行按新能力准入、而当前不可用"：对外统一成能力不可用，
		// 不泄露父运行的具体元数据。
		if errors.Is(err, repository.ErrAgentRunDualPathUnavailable) {
			return nil, ErrDualPathUnavailable
		}
		return nil, err
	}
	return retriedTurn, nil
}

// admitNewAgentRun 为一次新的 AI 工作做用户作用域幂等预检与一次原子准入。
//
// 预检只回答"当前用户是否已经有这个编号的请求"：命中时限流器零调用，由原有
// 原子仓储方法决定返回原结果还是原冲突；只有确认是新请求时才扣一次"用户桶 +
// 平台总桶"的额度。预检读库失败原样返回，既不扣额度也不写库。
func (s *ConversationService) admitNewAgentRun(
	ctx context.Context,
	userID string,
	requestID string,
) error {
	_, err := s.agentRunRepository.GetMode(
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

// getActiveConversationUser 查询学生或教师用户，并确认账号可用。
func (s *ConversationService) getActiveConversationUser(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	user, err := s.userReader.GetByID(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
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

// getMainConversation 查询当前用户拥有的普通主线会话。
//
// 复习会话（conversation_type=review）只能从复习接口访问：对普通会话接口
// 来说它和"不存在"没有区别，因此统一返回 ErrConversationNotFound，不泄漏
// 复习会话是否存在。
func (s *ConversationService) getMainConversation(
	ctx context.Context,
	userID string,
	conversationID string,
) (*model.Conversation, error) {
	conversation, err := s.conversationRepository.GetByID(
		ctx,
		conversationID,
	)
	if err != nil {
		return nil, err
	}

	if conversation.UserID != userID ||
		conversation.ConversationType != model.ConversationTypeMain {
		return nil, repository.ErrConversationNotFound
	}

	return conversation, nil
}

// normalizeOptionalConversationText 清理并校验一个可选会话字段。
func normalizeOptionalConversationText(
	value *string,
	maxLength int,
	invalidError error,
) (*string, error) {
	if value == nil {
		return nil, nil
	}

	if !utf8.ValidString(*value) {
		return nil, invalidError
	}

	normalized := strings.TrimSpace(*value)
	if normalized == "" {
		return nil, nil
	}

	if utf8.RuneCountInString(normalized) > maxLength {
		return nil, invalidError
	}

	return &normalized, nil
}

// normalizeConversationSubject 要求学科使用当前 Runtime 支持的枚举值。
func normalizeConversationSubject(
	value *string,
) (*string, error) {
	normalized, err := normalizeOptionalConversationText(
		value,
		MaxConversationSubjectLength,
		ErrInvalidConversationSubject,
	)
	if err != nil ||
		normalized == nil ||
		!isRuntimeSubject(*normalized) {
		return nil, ErrInvalidConversationSubject
	}

	return normalized, nil
}

// normalizeConversationEducationStage 要求学段使用当前 Runtime 支持的枚举值。
func normalizeConversationEducationStage(
	value *string,
) (*string, error) {
	normalized, err := normalizeOptionalConversationText(
		value,
		MaxConversationEducationStageLength,
		ErrInvalidConversationEducationStage,
	)
	if err != nil ||
		normalized == nil ||
		!isRuntimeEducationStage(*normalized) {
		return nil, ErrInvalidConversationEducationStage
	}

	return normalized, nil
}

// normalizeAgentRequestID 清理并校验请求幂等编号。
func normalizeAgentRequestID(
	requestID string,
) (string, error) {
	if !utf8.ValidString(requestID) {
		return "", ErrInvalidAgentRequestID
	}

	requestID = strings.TrimSpace(requestID)
	length := utf8.RuneCountInString(requestID)

	if length < 1 ||
		length > MaxAgentRequestIDLength {
		return "", ErrInvalidAgentRequestID
	}

	return requestID, nil
}

// validateConversationImageOptions 校验图片绑定选项。
//
// 上限必须在 1 到 MaxConversationMessageImages 之间，有效期必须大于零：
// 任何缺失或越界都返回 ErrInvalidConversationImageOptions。
func validateConversationImageOptions(
	options ConversationImageOptions,
) error {
	if options.MaxImagesPerMessage < 1 ||
		options.MaxImagesPerMessage > MaxConversationMessageImages ||
		options.BoundTTL <= 0 {
		return ErrInvalidConversationImageOptions
	}

	return nil
}

// normalizeConversationImageIDs 校验并规范化主线提问携带的图片编号。
//
// 返回新切片：编号统一规范化为 UUID，合法且互不重复的编号保持原始语义顺序；
// 调用方传入的切片不会被修改。nil 与空切片等价，都表示纯文本提问。
//
// 重复按规范 UUID 检测：完全相同的编号，以及大小写、URN、花括号、无连字符
// 等仅文本形式不同的同一 UUID，都算重复。发现重复立即拒绝，业务层不替用户
// 静默修改图片列表。
//
// 数量上限按原始条目数判定：超限与非法编号一样属于请求格式错误，不会因为
// 其中若干条目指向同一张图片而被接受。
func normalizeConversationImageIDs(
	imageIDs []string,
	maxImages int,
) ([]string, error) {
	if len(imageIDs) == 0 {
		return nil, nil
	}

	if len(imageIDs) > maxImages {
		return nil, ErrInvalidConversationImageIDs
	}

	normalized := make([]string, 0, len(imageIDs))
	seen := make(map[string]struct{}, len(imageIDs))

	for _, imageID := range imageIDs {
		if imageID == "" ||
			!utf8.ValidString(imageID) ||
			len(imageID) > MaxConversationImageIDLength ||
			strings.TrimSpace(imageID) != imageID {
			return nil, ErrInvalidConversationImageIDs
		}

		parsedImageID, err := uuid.Parse(imageID)
		if err != nil {
			return nil, ErrInvalidConversationImageIDs
		}

		canonicalImageID := parsedImageID.String()
		if _, exists := seen[canonicalImageID]; exists {
			return nil, ErrInvalidConversationImageIDs
		}

		seen[canonicalImageID] = struct{}{}
		normalized = append(normalized, canonicalImageID)
	}

	return normalized, nil
}

// normalizeConversationMessage 清理并校验用户消息。
func normalizeConversationMessage(
	content string,
) (string, error) {
	if !utf8.ValidString(content) {
		return "", ErrInvalidConversationMessage
	}

	content = strings.TrimSpace(content)
	length := utf8.RuneCountInString(content)

	if length < 1 ||
		length > MaxConversationMessageLength {
		return "", ErrInvalidConversationMessage
	}

	return content, nil
}

// normalizeConversationPagination 校验并规范化会话分页参数。
func normalizeConversationPagination(
	limit int,
	offset int,
) (int, int, error) {
	if limit == 0 {
		limit = DefaultConversationListLimit
	}

	if limit < 1 ||
		limit > MaxConversationListLimit ||
		offset < 0 {
		return 0, 0, ErrInvalidConversationPagination
	}

	return limit, offset, nil
}

// conversationPageHasMore 判断当前页后面是否还有数据。
func conversationPageHasMore(
	offset int,
	itemCount int,
	total int64,
) bool {
	return int64(offset)+int64(itemCount) < total
}

// isValidConversationID 判断会话 ID 是否符合 UUID 字符串格式。
func isValidConversationID(
	conversationID string,
) bool {
	if len(conversationID) != 36 {
		return false
	}

	for _, position := range []int{
		8,
		13,
		18,
		23,
	} {
		if conversationID[position] != '-' {
			return false
		}
	}

	hexValue := conversationID[:8] +
		conversationID[9:13] +
		conversationID[14:18] +
		conversationID[19:23] +
		conversationID[24:]

	_, err := hex.DecodeString(hexValue)

	return err == nil
}
