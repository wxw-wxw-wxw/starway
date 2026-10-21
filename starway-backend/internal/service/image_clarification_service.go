package service

import (
	"context"      // 传递事务与缓存失效的取消信号。
	"errors"       // 定义稳定哨兵并保留仓储哨兵的可判定性。
	"strings"      // 规范化编号与回答的首尾空白。
	"time"         // 表示图片延期周期并校验构造参数。
	"unicode/utf8" // 按字符数校验回答，与数据库列口径一致。

	"github.com/google/uuid" // 规范化澄清编号与用户编号。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 提交后失效主线近期上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 对外返回澄清与运行事实。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用唯一的原子回答方法。
)

const (
	// MaxImageClarificationAnswerLength 是澄清回答的字符上限。
	//
	// 与数据库 answer_content 列和内部协议口径一致，也刻意不随数据库列宽度
	// 放宽：列是 VARCHAR(2000)，超过它的回答即使能存下也会破坏幂等比较口径。
	MaxImageClarificationAnswerLength = 2000

	// imageClarificationIdentifierMaxLength 是编号参数进入解析器之前的字节上限，
	// 远大于规范 UUID 文本长度，只用于挡住任意长输入。
	imageClarificationIdentifierMaxLength = 64
)

var (
	// ErrInvalidImageClarificationID 表示澄清编号不是可解析的 UUID 文本。
	ErrInvalidImageClarificationID = errors.New(
		"invalid image clarification ID",
	)

	// ErrInvalidImageClarificationAnswer 表示回答不合法：空、超长或 UTF-8 无效。
	ErrInvalidImageClarificationAnswer = errors.New(
		"invalid image clarification answer",
	)

	// ErrImageClarificationStoreRequired 表示构造服务时缺少仓储。
	ErrImageClarificationStoreRequired = errors.New(
		"image clarification store is required",
	)

	// ErrInvalidImageClarificationOptions 表示构造服务时图片延期周期缺失或越界。
	ErrInvalidImageClarificationOptions = errors.New(
		"invalid image clarification options",
	)

	// ErrImageClarificationUnavailable 表示无法安全确认澄清状态：数据库依赖失败、
	// 认证上下文里的用户编号不是规范 UUID，或返回了半份事实。出现它时调用方
	// 不得假设"没有发生写入"。
	ErrImageClarificationUnavailable = errors.New(
		"image clarification unavailable",
	)
)

// imageClarificationBusinessSentinels 是允许按原样透传给上层的仓储哨兵。
//
// 它们都表示已经判定的业务事实，上层据此给出不同状态码与文案；未登记的失败
// 一律收敛成 ErrImageClarificationUnavailable，不把数据库故障伪装成业务冲突。
var imageClarificationBusinessSentinels = []error{
	repository.ErrImageClarificationNotFound,
	repository.ErrImageClarificationConflict,
	repository.ErrImageClarificationAnswerInvalid,
	repository.ErrImageClarificationStateConflict,
	repository.ErrImageClarificationUnavailable,
	repository.ErrAgentRunActiveConflict,
	repository.ErrAgentRunNotFound,
	repository.ErrAIImageNotFound,
	repository.ErrAIImageExpired,
	repository.ErrAIImageNotBindable,
	repository.ErrAIImageStateConflict,
}

// ImageClarificationAnswerInput 是回答一次图片澄清的全部用户输入。
//
// 不含用户编号：用户编号来自认证上下文，与请求体分离，调用方无法用请求体
// 冒充别人。
type ImageClarificationAnswerInput struct {
	ClarificationID string

	RequestID string

	Answer string
}

// ImageClarificationAnswerResult 是回答澄清的结果。
//
// Replayed 为真表示这次调用没有写入任何数据，返回的是此前已经解决的同一组
// 运行与消息。三个字段都来自仓储同一次提交的返回事实，不使用事务前快照。
type ImageClarificationAnswerResult struct {
	Clarification model.ImageClarification

	Turn repository.AgentRunTurn

	Replayed bool
}

// ImageClarificationStore 是澄清业务服务需要的最小仓储能力。
//
// 只有一个原子方法：回答澄清要同时解决澄清、创建两条消息、创建继续运行并
// 延期原图，服务层不允许把这些写操作拆开手工编排。
type ImageClarificationStore interface {
	Resolve(
		ctx context.Context,
		input repository.ResolveImageClarificationInput,
	) (*repository.ResolveImageClarificationResult, error)
}

// ImageClarificationDependencies 是澄清服务的依赖与显式配置。
type ImageClarificationDependencies struct {
	// ContextCache 为 nil 时跳过缓存失效：缓存是尽力而为的加速层，不是事实来源。
	ContextCache cache.ContextCache

	// BoundTTL 是复制过来的原图相对延期周期，必须为正。
	BoundTTL time.Duration
}

// ImageClarificationService 负责回答图片澄清并继续主线运行。
type ImageClarificationService struct {
	repository ImageClarificationStore

	contextCache cache.ContextCache

	boundTTL time.Duration
}

// NewImageClarificationService 创建图片澄清业务服务。
//
// 失败关闭的两种情况：缺少仓储、延期周期非正数。两者都是装配事实，必须在
// 启动时就暴露，而不是等到第一个回答请求进来才失败。
func NewImageClarificationService(
	store ImageClarificationStore,
	dependencies ImageClarificationDependencies,
) (*ImageClarificationService, error) {

	if store == nil {
		return nil, ErrImageClarificationStoreRequired
	}

	if dependencies.BoundTTL <= 0 {
		return nil, ErrInvalidImageClarificationOptions
	}

	return &ImageClarificationService{
		repository:   store,
		contextCache: dependencies.ContextCache,
		boundTTL:     dependencies.BoundTTL,
	}, nil
}

// Answer 回答一次图片澄清，并在同一事务内继续主线运行。
//
// 全部输入边界在仓储调用之前收口；回答先规范化再交给仓储，数据库与幂等
// 比较使用的都是这份规范化文本。
func (s *ImageClarificationService) Answer(
	ctx context.Context,
	userID string,
	input ImageClarificationAnswerInput,
) (*ImageClarificationAnswerResult, error) {

	if s == nil || s.repository == nil {
		return nil, newAIImageServiceError(ErrImageClarificationUnavailable)
	}

	normalizedUserID, err := normalizeImageClarificationIdentifier(userID)
	if err != nil {
		// 用户编号来自认证上下文，正常会话里必然是规范 UUID。走到这里说明
		// 服务端事实不一致，客户端无法自行修复，按依赖不可用收口。
		return nil, newAIImageServiceError(
			ErrImageClarificationUnavailable,
			err,
		)
	}

	clarificationID, err := normalizeImageClarificationIdentifier(
		input.ClarificationID,
	)
	if err != nil {
		return nil, newAIImageServiceError(
			ErrInvalidImageClarificationID,
			err,
		)
	}

	requestID, err := normalizeAgentRequestID(input.RequestID)
	if err != nil {
		return nil, newAIImageServiceError(ErrInvalidAgentRequestID, err)
	}

	answer, err := normalizeImageClarificationAnswer(input.Answer)
	if err != nil {
		return nil, newAIImageServiceError(
			ErrInvalidImageClarificationAnswer,
			err,
		)
	}

	resolved, err := s.repository.Resolve(
		ctx,
		repository.ResolveImageClarificationInput{
			UserID:          normalizedUserID,
			ClarificationID: clarificationID,
			RequestID:       requestID,
			AnswerContent:   answer,
			BoundTTL:        s.boundTTL,
		},
	)
	if err != nil {
		return nil, mapImageClarificationRepositoryError(err)
	}

	if resolved == nil || resolved.Turn.Run.ConversationID == "" {
		// 仓储报告成功却没有给出继续运行所在会话：继续下去会写出没有澄清
		// 编号的响应或失效错误的缓存作用域。
		return nil, newAIImageServiceError(ErrImageClarificationUnavailable)
	}

	// 事务已经提交，缓存失效是尽力而为：它失败不得伪装成数据库回滚，
	// 因此这里既不检查返回值，也不改变成功结果。
	cache.InvalidateScopeBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheScope{
			Kind:           cache.ContextCacheKindMainRecent,
			UserID:         normalizedUserID,
			ConversationID: resolved.Turn.Run.ConversationID,
		},
	)

	return &ImageClarificationAnswerResult{
		Clarification: resolved.Clarification,
		Turn:          resolved.Turn,
		Replayed:      resolved.Replayed,
	}, nil
}

// mapImageClarificationRepositoryError 把仓储错误收敛成稳定哨兵。
//
// 已登记的业务哨兵原样透传；其余失败一律映射为 ErrImageClarificationUnavailable。
// 两种映射都用只输出稳定文本的错误包装器：底层驱动错误可能带 SQL 片段、约束名
// 或参数值，只能作为原因留在 Unwrap 链里，不得进入对外文案。
func mapImageClarificationRepositoryError(err error) error {
	for _, sentinel := range imageClarificationBusinessSentinels {
		if errors.Is(err, sentinel) {
			return newAIImageServiceError(sentinel, err)
		}
	}

	return newAIImageServiceError(ErrImageClarificationUnavailable, err)
}

// normalizeImageClarificationIdentifier 校验并规范化一个编号参数。
//
// 先做文本有效性检查，避免把任意长文本或非法编码交给解析器；解析成功后统一
// 输出规范 UUID 文本：大小写、URN 前缀与花括号形式都指向同一条记录，规范化
// 之后下游只看到一种形式。
func normalizeImageClarificationIdentifier(
	value string,
) (string, error) {

	if !utf8.ValidString(value) ||
		len(value) == 0 ||
		len(value) > imageClarificationIdentifierMaxLength {
		return "", ErrInvalidImageClarificationID
	}

	parsed, err := uuid.Parse(strings.TrimSpace(value))
	if err != nil {
		return "", ErrInvalidImageClarificationID
	}

	return parsed.String(), nil
}

// normalizeImageClarificationAnswer 规范化并校验回答文本。
//
// 返回新字符串：调用方传入的字符串不会被修改。首尾空白被去掉后才计字符数，
// 数据库与幂等比较使用的都是这份规范化文本。
func normalizeImageClarificationAnswer(
	value string,
) (string, error) {

	if !utf8.ValidString(value) {
		return "", ErrInvalidImageClarificationAnswer
	}

	trimmed := strings.TrimSpace(value)
	length := utf8.RuneCountInString(trimmed)

	if length < 1 ||
		length > MaxImageClarificationAnswerLength {
		return "", ErrInvalidImageClarificationAnswer
	}

	return trimmed, nil
}
