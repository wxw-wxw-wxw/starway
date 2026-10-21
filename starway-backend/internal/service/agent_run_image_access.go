package service

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/storage"
)

// 任务 4 内部图片访问服务：Python 运行时用它读取一条运行绑定图片的当前状态，
// 必要时换取短时签名地址。
//
// 只读、只回报数据库事实与短期签名，不写任何表、不续期、不改变图片生命周期。
// 判定与签名之间必然存在时间差（TOCTOU）：签名前逐张复检剩余保留期，但无法
// 消除读取状态与签名之间的竞态；到期判断一律以运行时上下文里的数据库时间为
// 锚点（见 repository.AgentRunRuntimeContext.ObservedAt），本机时钟只用于
// "已经等了多久"的耗时扣除。
const (
	// AgentRunImageAccessMaxImages 是单次访问请求允许的图片张数上限，
	// 与 Python 运行时的 MAX_RUNTIME_IMAGES 契约一致。
	AgentRunImageAccessMaxImages = 3

	// AgentRunImageAccessStateAccessible 表示图片当前可用。
	AgentRunImageAccessStateAccessible = "accessible"

	// AgentRunImageAccessStateDeleted 表示图片已物理删除，行只作墓碑保留。
	AgentRunImageAccessStateDeleted = "deleted"

	// AgentRunImageAccessStateDeletePending 表示图片已进入（或按保留期应进入）
	// 删除流程，不允许再被读取。
	AgentRunImageAccessStateDeletePending = "delete_pending"
)

var (
	// ErrAgentRunImageAccessDenied 表示运行、会话、消息或图片绑定对不上：
	// 对调用方只暴露"拒绝"，不泄露这些对象是否存在。
	ErrAgentRunImageAccessDenied = errors.New(
		"agent run image access denied",
	)

	// ErrAgentRunImageAccessUnavailable 表示依赖不可用或无法生成有效期限的
	// 短期签名：失败关闭，绝不扩大权限期限。
	ErrAgentRunImageAccessUnavailable = errors.New(
		"agent run image access unavailable",
	)
)

// AgentRunImageAccessRepository 定义读取运行归属上下文所需的能力。
type AgentRunImageAccessRepository interface {
	GetRuntimeContext(
		ctx context.Context,
		userID string,
		requestID string,
	) (*repository.AgentRunRuntimeContext, error)
}

// AgentRunImageAccessOptions 是内部图片访问服务的构造参数。
type AgentRunImageAccessOptions struct {
	// InternalReadTTL 是内部读地址的最大有效期：签名期限只会等于或短于它。
	InternalReadTTL time.Duration
}

// AgentRunImageAccessInput 是一次内部访问请求的已解析入参。
//
// ImageIDs 必须是规范小写 UUID 文本且已在处理器层完成校验；本服务再按
// 1..AgentRunImageAccessMaxImages 复核一次，越界一律拒绝。
type AgentRunImageAccessInput struct {
	UserID string

	ConversationID string

	RunID string

	RequestID string

	MessageID string

	ImageIDs []string

	Renew bool
}

// AgentRunImageAccessImage 是一条图片访问事实。
type AgentRunImageAccessImage struct {
	ImageID string

	// Ordinal 是消息绑定位置（从 1 开始），不是请求下标。
	Ordinal int

	State string

	SHA256 string

	MIMEType string

	SizeBytes int64

	Width int

	Height int

	// FetchURL 只在 Renew 请求且签名成功时非空。
	FetchURL *string

	// URLExpiresAt 与 FetchURL 同生共死。
	URLExpiresAt *time.Time
}

// AgentRunImageAccessResult 是一次内部访问请求的完整结果。
type AgentRunImageAccessResult struct {
	// ObservedAt 是读取状态时的数据库时间。
	ObservedAt time.Time

	Images []AgentRunImageAccessImage
}

// AgentRunImageAccessService 负责运行归属校验、状态映射与短期签名。
type AgentRunImageAccessService struct {
	repository AgentRunImageAccessRepository

	internalImageSigner AgentRunInternalImageSigner

	internalReadTTL time.Duration

	// now 是本机时钟。只用于扣除方法内已经消耗的时间；图片生命周期判断
	// 一律以数据库时间为准。
	now func() time.Time
}

// NewAgentRunImageAccessService 创建内部图片访问服务。
//
// 依赖全部显式传入；缺失依赖不在构造期恐慌，而是在请求期失败关闭为
// ErrAgentRunImageAccessUnavailable。
func NewAgentRunImageAccessService(
	repository AgentRunImageAccessRepository,
	internalImageSigner AgentRunInternalImageSigner,
	options AgentRunImageAccessOptions,
) *AgentRunImageAccessService {

	return &AgentRunImageAccessService{
		repository: repository,

		internalImageSigner: internalImageSigner,

		internalReadTTL: options.InternalReadTTL,

		now: time.Now,
	}
}

// CheckAccess 读取一条运行绑定图片的当前状态；Renew 为真时再换取签名地址。
func (s *AgentRunImageAccessService) CheckAccess(
	ctx context.Context,
	input AgentRunImageAccessInput,
) (*AgentRunImageAccessResult, error) {

	if s == nil ||
		s.repository == nil ||
		s.internalImageSigner == nil ||
		s.internalReadTTL <= 0 {
		return nil, ErrAgentRunImageAccessUnavailable
	}

	if len(input.ImageIDs) == 0 ||
		len(input.ImageIDs) > AgentRunImageAccessMaxImages {
		return nil, ErrAgentRunImageAccessDenied
	}

	// started 是耗时扣除的本机锚点：从读取上下文之前开始计时，
	// 方法内部的等待（数据库、逐张签名之间的间隔）都要从剩余期限里扣掉。
	started := s.now()

	runtimeContext, err := s.repository.GetRuntimeContext(
		ctx,
		input.UserID,
		input.RequestID,
	)
	if err != nil {
		if errors.Is(err, repository.ErrAgentRunNotFound) {
			return nil, ErrAgentRunImageAccessDenied
		}

		return nil, ErrAgentRunImageAccessUnavailable
	}

	if runtimeContext == nil {
		return nil, ErrAgentRunImageAccessUnavailable
	}

	turn := runtimeContext.Turn

	if turn.Run.ID != input.RunID ||
		turn.Run.ConversationID != input.ConversationID ||
		turn.UserMessage.ID != input.MessageID {
		return nil, ErrAgentRunImageAccessDenied
	}

	// 只服务进行中的主线运行：旁路、复习、已完成或已取消的运行不再放行
	// 图片访问；用户的账号被停用同样一律拒绝。
	if turn.Run.Mode != model.AgentRunModeMain ||
		(turn.Run.Status != model.AgentRunStatusPending &&
			turn.Run.Status != model.AgentRunStatusRunning) ||
		runtimeContext.UserStatus != model.UserStatusActive {
		return nil, ErrAgentRunImageAccessDenied
	}

	// ordinal 是消息绑定事实：按 turn 内的排列位置编号，与请求顺序无关。
	positionByImageID := make(map[string]int, len(turn.Images))

	for position, image := range turn.Images {
		positionByImageID[image.ID] = position
	}

	selected := make([]agentRunImageAccessSelection, 0, len(input.ImageIDs))

	for _, imageID := range input.ImageIDs {
		position, ok := positionByImageID[imageID]
		if !ok {
			return nil, ErrAgentRunImageAccessDenied
		}

		image := turn.Images[position]

		selected = append(selected, agentRunImageAccessSelection{
			image: image,

			ordinal: position + 1,

			state: agentRunImageAccessState(
				image,
				runtimeContext.ObservedAt,
			),
		})
	}

	// 所选图片必须按原绑定 ordinal 严格升序：乱序请求整批拒绝，且在任何
	// 签名调用之前返回（签名调用 0 次）；合法子集保留原 ordinal，不重新编号。
	for index := 1; index < len(selected); index++ {
		if selected[index].ordinal <= selected[index-1].ordinal {
			return nil, ErrAgentRunImageAccessDenied
		}
	}

	result := &AgentRunImageAccessResult{
		ObservedAt: runtimeContext.ObservedAt,

		Images: make([]AgentRunImageAccessImage, 0, len(selected)),
	}

	if input.Renew {
		signedURLs, err := s.signRenewedImages(
			ctx,
			selected,
			runtimeContext.ObservedAt,
			started,
		)
		if err != nil {
			return nil, err
		}

		for index, selection := range selected {
			grant := agentRunImageAccessGrant(selection)

			grant.FetchURL = signedURLs[index].fetchURL

			grant.URLExpiresAt = signedURLs[index].expiresAt

			result.Images = append(result.Images, grant)
		}

		return result, nil
	}

	for _, selection := range selected {
		result.Images = append(result.Images, agentRunImageAccessGrant(selection))
	}

	return result, nil
}

// agentRunImageAccessSelection 是被选中的一张图片及它的绑定事实。
type agentRunImageAccessSelection struct {
	image model.AIImage

	ordinal int

	state string
}

// agentRunImageAccessSignedURL 是一次成功签名的产物。
type agentRunImageAccessSignedURL struct {
	fetchURL *string

	expiresAt *time.Time
}

// agentRunImageAccessGrant 把选中图片整理成对外的访问事实。
func agentRunImageAccessGrant(
	selection agentRunImageAccessSelection,
) AgentRunImageAccessImage {

	return AgentRunImageAccessImage{
		ImageID: selection.image.ID,

		Ordinal: selection.ordinal,

		State: selection.state,

		SHA256: hex.EncodeToString(selection.image.SHA256),

		MIMEType: selection.image.MIMEType,

		SizeBytes: selection.image.SizeBytes,

		Width: selection.image.Width,

		Height: selection.image.Height,
	}
}

// agentRunImageAccessState 把持久化状态映射成访问契约里的三态。
//
// 一切无法立即读取的情况都折叠为 delete_pending：ready 但对象键缺失或
// 保留期已过（清理还没跑到）、未知状态，都属于"不允许再读取"，但底行仍在、
// 元数据仍可回报，便于运行时清掉已缓存的字节引用。
func agentRunImageAccessState(
	image model.AIImage,
	observedAt time.Time,
) string {

	switch image.Status {
	case model.AIImageStatusReady:
		if image.ObjectKey == nil ||
			strings.TrimSpace(*image.ObjectKey) == "" {
			return AgentRunImageAccessStateDeletePending
		}

		if !image.ExpiresAt.After(observedAt) {
			return AgentRunImageAccessStateDeletePending
		}

		return AgentRunImageAccessStateAccessible

	case model.AIImageStatusDeleted:
		return AgentRunImageAccessStateDeleted

	case model.AIImageStatusDeletePending,
		model.AIImageStatusDeleting:
		return AgentRunImageAccessStateDeletePending

	default:
		return AgentRunImageAccessStateDeletePending
	}
}

// signRenewedImages 为整批可访问图片生成短期签名地址。
//
// 两层检查都失败关闭：
//  1. 前置整批检查：任何一张不可访问就整批拒绝（零签名）；任何一张剩余
//     保留期耗尽就失败关闭（零签名）。
//  2. 逐签复检：每次签名前用最新的本机时刻重新计算剩余期限；签名期限取
//     min(InternalReadTTL, 剩余期限) 并向下取整到秒，报告的到期时间用
//     t_sign 的整秒加该期限——只可能比真实到期更早，不会扩大权限期限。
//
// 任何一步失败都整批不返回地址：已经签出的地址直接丢弃。
func (s *AgentRunImageAccessService) signRenewedImages(
	ctx context.Context,
	selected []agentRunImageAccessSelection,
	observedAt time.Time,
	started time.Time,
) ([]agentRunImageAccessSignedURL, error) {

	for _, selection := range selected {
		if selection.state != AgentRunImageAccessStateAccessible {
			return nil, ErrAgentRunImageAccessDenied
		}

		remaining := selection.image.ExpiresAt.Sub(observedAt) -
			s.now().Sub(started)
		if remaining <= 0 {
			return nil, ErrAgentRunImageAccessUnavailable
		}
	}

	signedURLs := make(
		[]agentRunImageAccessSignedURL,
		0,
		len(selected),
	)

	for _, selection := range selected {
		tSign := s.now()

		remaining := selection.image.ExpiresAt.Sub(observedAt) -
			tSign.Sub(started)
		if remaining <= 0 {
			return nil, ErrAgentRunImageAccessUnavailable
		}

		signedTTL := s.internalReadTTL
		if remaining < signedTTL {
			signedTTL = remaining
		}

		signedTTL = signedTTL.Truncate(time.Second)
		if signedTTL <= 0 {
			return nil, ErrAgentRunImageAccessUnavailable
		}

		fetchURL, err := s.internalImageSigner.PresignInternalRead(
			ctx,
			storage.PresignInternalReadInput{
				ObjectKey: *selection.image.ObjectKey,

				Expires: signedTTL,
			},
		)
		if err != nil {
			return nil, ErrAgentRunImageAccessUnavailable
		}

		expiresAt := tSign.Truncate(time.Second).Add(signedTTL)

		signedURL := fetchURL

		signedURLs = append(signedURLs, agentRunImageAccessSignedURL{
			fetchURL: &signedURL,

			expiresAt: &expiresAt,
		})
	}

	return signedURLs, nil
}
