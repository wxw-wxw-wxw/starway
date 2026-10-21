package service

import (
	"bytes"        // 从校验后的不可变字节创建对象上传读取器并比较摘要。
	"context"      // 传递请求上下文并派生不受取消影响的补偿上下文。
	"crypto/rand"  // 生产环境随机对象键的随机源。
	"encoding/hex" // 把随机字节编码为对象键安全字符。
	"errors"       // 组合并保留仓储、存储与补偿错误的可判定性。
	"io"           // 文件打开函数、读取器与随机源抽象。
	"strings"      // 拒绝带前后空白的编号输入，并识别空白签名地址。
	"time"         // 生命周期、预览时长与补偿超时。
	"unicode/utf8" // 校验用户编号与请求编号的文本形式。

	"github.com/google/uuid"                             // 规范化用户与上传请求编号。
	"github.com/wxw-wxw-wxw/starway/internal/imageinput" // 复用唯一文件校验入口。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 图片领域模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用任务 3 的持久化原语与稳定哨兵。
	"github.com/wxw-wxw-wxw/starway/internal/storage"    // 只依赖现有对象存储接口。
)

const (
	// aiImageObjectKeyPrefix 是图片对象键的固定前缀，孤儿扫描据此识别候选对象。
	aiImageObjectKeyPrefix = "ai-images/"

	// aiImageRandomSegmentBytes 是对象键随机段的字节数；编码后为 64 位小写十六进制。
	aiImageRandomSegmentBytes = 32

	// aiImageIdentifierMaxLength 是编号参数进入解析器之前的字节上限，远大于规范
	// UUID 文本长度，只用于挡住任意长输入。
	aiImageIdentifierMaxLength = 64

	// aiImageDeleteReasonUserRequested 是用户主动请求删除的固定原因。
	aiImageDeleteReasonUserRequested = "user_requested"

	// defaultAIImageCleanupTimeout 是补偿删除的固定短超时，不新增加环境变量。
	defaultAIImageCleanupTimeout = 5 * time.Second
)

var (
	ErrInvalidAIImage = errors.New("invalid ai image")

	// ErrAIImageInputUnavailable 表示服务端读取用户输入本身失败：打开、读取或关闭
	// 文件出错。它与 ErrInvalidAIImage 严格分开——后者只表示用户内容非法，前者是
	// 服务端输入故障，两者可用 errors.Is 区分，便于上层给出不同处置。
	ErrAIImageInputUnavailable = errors.New("ai image input unavailable")

	ErrAIImageObjectUnavailable = errors.New("ai image object unavailable")

	ErrAIImageStorageInconsistent = errors.New("ai image storage inconsistent")

	ErrAIImageStorageUnavailable = errors.New("ai image storage unavailable")

	ErrAIImageCleanupFailed = errors.New("ai image cleanup failed")

	ErrAIImageRandomUnavailable = errors.New("ai image random unavailable")

	ErrInvalidAIImageServiceConfig = errors.New("invalid ai image service config")

	// ErrAIImageRepositoryUnavailable 覆盖上传前查询与创建路径上的普通仓储失败。
	// 卡片要求“保持原错误”，但底层驱动文本可能带 SQL 片段或对象键，因此这里只
	// 对外暴露稳定哨兵，原始错误仍通过 Unwrap 参与 errors.Is 判定。
	ErrAIImageRepositoryUnavailable = errors.New("ai image repository unavailable")
)

// aiImageServiceError 让稳定哨兵与底层原因同时可判定，但 Error() 永远只输出稳定
// 哨兵文本：对象存储、文件与驱动错误可能带对象键、文件路径、端点或桶名，不得
// 进入对外文案。这里有意不使用 errors.Join，后者的 Error() 会拼接全部原因文本。
type aiImageServiceError struct {
	stable error

	causes []error
}

func (e *aiImageServiceError) Error() string {
	return e.stable.Error()
}

func (e *aiImageServiceError) Unwrap() []error {
	chain := make([]error, 0, len(e.causes)+1)
	chain = append(chain, e.stable)

	for _, cause := range e.causes {
		if cause != nil {
			chain = append(chain, cause)
		}
	}

	return chain
}

// newAIImageServiceError 组合稳定哨兵与可选底层原因。
func newAIImageServiceError(stable error, causes ...error) error {
	return &aiImageServiceError{
		stable: stable,
		causes: causes,
	}
}

// AIImageStore 是图片业务服务需要的最小仓储能力。
type AIImageStore interface {
	Create(
		context.Context,
		repository.CreateAIImageInput,
	) (*repository.CreateAIImageResult, error)

	GetByUploadRequestID(
		context.Context,
		string,
		string,
	) (*model.AIImage, error)

	GetByIDForAccess(
		context.Context,
		string,
		string,
	) (*repository.AIImageAccessSnapshot, error)

	ScheduleDeletion(
		context.Context,
		string,
		string,
		string,
		time.Duration,
	) (*repository.ScheduleAIImageDeletionResult, error)
}

// AIImageServiceOptions 是图片业务服务的上限与周期。
//
// 任务 5 负责把 config.AIImageConfig 显式映射进来，本文件不读环境变量。
type AIImageServiceOptions struct {
	MaxFileBytes int64

	MaxWidth int

	MaxHeight int

	MaxPixels int64

	UnboundTTL time.Duration

	DeleteDelay time.Duration

	PreviewTTL time.Duration
}

// AIImageServiceDependencies 是测试可注入的替身；生产使用默认值。
type AIImageServiceDependencies struct {
	Random io.Reader

	CleanupTimeout time.Duration
}

// AIImageFileInput 描述一次上传的文件来源；Open 只被调用一次。
type AIImageFileInput struct {
	OriginalFilename string

	DeclaredMIMEType string

	DeclaredSize int64

	Open func() (io.ReadCloser, error)
}

// UploadAIImageInput 是一次上传请求。
type UploadAIImageInput struct {
	UserID string

	UploadRequestID string

	File AIImageFileInput
}

// UploadAIImageResult 是一次上传的结果。
//
// CleanupDeferred 只供上层记录运维信息：并发落败对象清理失败时仍然返回胜出
// 记录，遗留对象由任务 15 的孤儿扫描回收；它不得携带对象键。
type UploadAIImageResult struct {
	Image model.AIImage

	Replayed bool

	CleanupDeferred bool
}

// AIImagePreviewResult 是一次预览签名的结果。
type AIImagePreviewResult struct {
	URL string

	ExpiresIn time.Duration
}

// AIImageService 编排图片上传、授权预览与用户延迟删除。
//
// 服务不做任何本机时间判断：到期事实一律来自仓储同一条 SQL 返回的数据库时间。
type AIImageService struct {
	store AIImageStore

	objects storage.ObjectStorage

	options AIImageServiceOptions

	random io.Reader

	cleanupTimeout time.Duration
}

// NewAIImageService 创建图片业务服务；依赖或配置非法时失败关闭。
//
// dependencies 只允许 0 个或 1 个：多于 1 个时无法判断以哪个为准，直接失败关闭，
// 不静默忽略后面的参数。
func NewAIImageService(
	store AIImageStore,
	objects storage.ObjectStorage,
	options AIImageServiceOptions,
	dependencies ...AIImageServiceDependencies,
) (*AIImageService, error) {
	if store == nil || objects == nil || len(dependencies) > 1 {
		return nil, newAIImageServiceError(ErrInvalidAIImageServiceConfig)
	}

	if options.MaxFileBytes <= 0 ||
		options.MaxWidth <= 0 ||
		options.MaxHeight <= 0 ||
		options.MaxPixels <= 0 ||
		options.UnboundTTL <= 0 ||
		options.DeleteDelay <= 0 ||
		options.PreviewTTL <= 0 {
		return nil, newAIImageServiceError(ErrInvalidAIImageServiceConfig)
	}

	service := &AIImageService{
		store:          store,
		objects:        objects,
		options:        options,
		random:         rand.Reader,
		cleanupTimeout: defaultAIImageCleanupTimeout,
	}

	if len(dependencies) > 0 {
		if dependencies[0].Random != nil {
			service.random = dependencies[0].Random
		}

		if dependencies[0].CleanupTimeout > 0 {
			service.cleanupTimeout = dependencies[0].CleanupTimeout
		}
	}

	return service, nil
}

// Upload 校验并上传一张图片，然后幂等创建元数据。
//
// 顺序固定：规范化编号 → 打开并校验文件（随即关闭）→ 上传前查询短路 → 生成
// 随机对象键 → 私有上传 → 复核上传结果 → 创建元数据 → 按下述规则保留或补偿。
// 只有 UploadRequestID 相同且五项文件指纹一致时才重放；补偿删除绝不会删除
// 仓储返回的胜出对象。
func (s *AIImageService) Upload(
	ctx context.Context,
	input UploadAIImageInput,
) (*UploadAIImageResult, error) {
	normalizedUserID, err := normalizeAIImageIdentifier(input.UserID)
	if err != nil {
		return nil, err
	}

	normalizedRequestID, err := normalizeAIImageIdentifier(input.UploadRequestID)
	if err != nil {
		return nil, err
	}

	if input.File.Open == nil {
		return nil, newAIImageServiceError(ErrInvalidAIImage)
	}

	reader, err := input.File.Open()
	if err != nil {
		// 打开失败是服务端输入故障，不是用户内容非法；错误原文可能带服务器路径，
		// 只作为 cause 留在 Unwrap 链里。
		return nil, newAIImageServiceError(ErrAIImageInputUnavailable, err)
	}

	validated, validateErr := imageinput.Validate(
		imageinput.Input{
			OriginalFilename: input.File.OriginalFilename,
			DeclaredMIMEType: input.File.DeclaredMIMEType,
			DeclaredSize:     input.File.DeclaredSize,
			Reader:           reader,
		},
		s.limits(),
	)

	closeErr := reader.Close()

	if validateErr != nil {
		// 读取失败属于服务端输入故障；其余校验失败都是用户内容非法。
		if errors.Is(validateErr, imageinput.ErrImageReadFailed) {
			return nil, newAIImageServiceError(
				ErrAIImageInputUnavailable,
				validateErr,
			)
		}

		return nil, newAIImageServiceError(ErrInvalidAIImage, validateErr)
	}

	if closeErr != nil {
		return nil, newAIImageServiceError(ErrAIImageInputUnavailable, closeErr)
	}

	existing, err := s.store.GetByUploadRequestID(
		ctx,
		normalizedUserID,
		normalizedRequestID,
	)

	switch {
	case err == nil:
		// (nil, nil) 是仓储协议异常：既不能说“没有记录”，也不能当成冲突，
		// 只能失败关闭，避免把一次未知状态当成可继续的事实。
		if existing == nil {
			return nil, newAIImageServiceError(
				ErrAIImageRepositoryUnavailable,
			)
		}

		if aiImageFingerprintMatches(*existing, validated) {
			return &UploadAIImageResult{
				Image:    *existing,
				Replayed: true,
			}, nil
		}

		return nil, newAIImageServiceError(
			repository.ErrAIImageUploadRequestConflict,
		)

	case errors.Is(err, repository.ErrAIImageNotFound):

	default:
		return nil, newAIImageServiceError(ErrAIImageRepositoryUnavailable, err)
	}

	randomSegment, err := s.randomObjectKeySegment()
	if err != nil {
		return nil, err
	}

	candidateKey := aiImageObjectKeyPrefix + normalizedUserID + "/" + randomSegment

	stored, err := s.objects.Put(
		ctx,
		storage.PutObjectInput{
			ObjectKey:   candidateKey,
			Reader:      bytes.NewReader(validated.Content),
			SizeBytes:   validated.SizeBytes,
			ContentType: validated.MIMEType,
		},
	)
	if err != nil {
		// 上传结果不确定：不写数据库，也不补偿删除；可能遗留的对象由孤儿扫描处理。
		return nil, newAIImageServiceError(ErrAIImageStorageUnavailable, err)
	}

	if stored == nil ||
		stored.ObjectKey != candidateKey ||
		stored.SizeBytes != validated.SizeBytes {
		return nil, newAIImageServiceError(ErrAIImageStorageInconsistent)
	}

	created, err := s.store.Create(
		ctx,
		repository.CreateAIImageInput{
			UserID:           normalizedUserID,
			UploadRequestID:  normalizedRequestID,
			ObjectKey:        candidateKey,
			OriginalFilename: validated.OriginalFilename,
			MIMEType:         validated.MIMEType,
			SizeBytes:        validated.SizeBytes,
			Width:            validated.Width,
			Height:           validated.Height,
			SHA256:           append([]byte(nil), validated.SHA256[:]...),
			UnboundTTL:       s.options.UnboundTTL,
		},
	)

	if err == nil {
		return s.finishAIImageUpload(ctx, created, candidateKey, validated)
	}

	switch {
	case errors.Is(err, repository.ErrAIImageCreateResultUncertain):
		// 提交结果不确定：可能已经落库，删除候选就会删掉可能已被引用的对象。
		return nil, newAIImageServiceError(
			repository.ErrAIImageCreateResultUncertain,
			err,
		)

	case errors.Is(err, repository.ErrAIImageObjectKeyConflict):
		// 对象键冲突：删掉候选可能删掉现有记录引用的对象。
		return nil, newAIImageServiceError(
			repository.ErrAIImageObjectKeyConflict,
			err,
		)
	}

	// 到这里都是确定的失败：本次候选对象一定没有被任何记录引用，可以补偿删除。
	cleanupErr := s.deleteAIImageCandidate(ctx, candidateKey)

	if errors.Is(err, repository.ErrAIImageUploadRequestConflict) {
		return nil, newAIImageServiceError(
			repository.ErrAIImageUploadRequestConflict,
			err,
			aiImageCleanupFailure(cleanupErr),
		)
	}

	return nil, newAIImageServiceError(
		ErrAIImageRepositoryUnavailable,
		err,
		aiImageCleanupFailure(cleanupErr),
	)
}

// finishAIImageUpload 处置创建结果：保留胜出对象，只清理确认落败的本次候选对象。
func (s *AIImageService) finishAIImageUpload(
	ctx context.Context,
	created *repository.CreateAIImageResult,
	candidateKey string,
	validated *imageinput.ValidatedImage,
) (*UploadAIImageResult, error) {
	if created == nil {
		return nil, newAIImageServiceError(ErrAIImageStorageInconsistent)
	}

	if !aiImageFingerprintMatches(created.Image, validated) {
		// 仓储返回与本次指纹矛盾：不删除任何对象，失败关闭。
		return nil, newAIImageServiceError(ErrAIImageStorageInconsistent)
	}

	if !created.Replayed {
		// 首次创建：返回行必须恰好指向本次候选对象，否则视为异常成功结果。
		if !aiImageRowPointsAtKey(created.Image, candidateKey) {
			return nil, newAIImageServiceError(ErrAIImageStorageInconsistent)
		}

		return &UploadAIImageResult{
			Image:    created.Image,
			Replayed: false,
		}, nil
	}

	// 重放：胜出行由并发请求创建，对象键可能不同，墓碑已清空对象键也有可能。
	if aiImageRowPointsAtKey(created.Image, candidateKey) {
		// 候选对象就是数据库记录引用的对象：保留，绝不删除。
		return &UploadAIImageResult{
			Image:    created.Image,
			Replayed: true,
		}, nil
	}

	// 已确认“候选对象键不同于胜出对象键”，才允许删除本次候选对象。
	cleanupErr := s.deleteAIImageCandidate(ctx, candidateKey)

	if cleanupErr != nil {
		return &UploadAIImageResult{
			Image:           created.Image,
			Replayed:        true,
			CleanupDeferred: true,
		}, nil
	}

	return &UploadAIImageResult{
		Image:    created.Image,
		Replayed: true,
	}, nil
}

// Preview 复核所有权、状态、数据库到期事实与对象元数据后签发短期预览地址。
//
// 预览不调用内部读取签名，不修改任何记录，也不因为查看图片延长生命周期。
func (s *AIImageService) Preview(
	ctx context.Context,
	userID string,
	imageID string,
) (*AIImagePreviewResult, error) {
	normalizedUserID, err := normalizeAIImageIdentifier(userID)
	if err != nil {
		return nil, err
	}

	normalizedImageID, err := normalizeAIImageIdentifier(imageID)
	if err != nil {
		return nil, err
	}

	snapshot, err := s.store.GetByIDForAccess(
		ctx,
		normalizedUserID,
		normalizedImageID,
	)
	if err != nil {
		if errors.Is(err, repository.ErrAIImageNotFound) {
			return nil, newAIImageServiceError(repository.ErrAIImageNotFound, err)
		}

		return nil, newAIImageServiceError(ErrAIImageRepositoryUnavailable, err)
	}

	// 快照与数据库观察时间必须由同一条 SQL 一起返回；(nil, nil) 与零值时间都是
	// 仓储协议异常，不能继续签发地址，也不能当成“对象不可用”。
	if snapshot == nil || snapshot.ObservedAt.IsZero() {
		return nil, newAIImageServiceError(ErrAIImageRepositoryUnavailable)
	}

	image := snapshot.Image

	objectKey, hasObjectKey := aiImageObjectKey(image)

	if image.Status != model.AIImageStatusReady || !hasObjectKey {
		return nil, newAIImageServiceError(ErrAIImageObjectUnavailable)
	}

	// 到期判断只使用同一条 SQL 返回的数据库时间：expires_at <= observed_at 即已到期。
	if !snapshot.ObservedAt.Before(image.ExpiresAt) {
		return nil, newAIImageServiceError(ErrAIImageObjectUnavailable)
	}

	info, err := s.objects.Stat(ctx, objectKey)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotFound) {
			return nil, newAIImageServiceError(ErrAIImageObjectUnavailable, err)
		}

		return nil, newAIImageServiceError(ErrAIImageStorageUnavailable, err)
	}

	// 内容类型必须逐字等于规范 MIME：上传时写入的就是规范 MIME，数据库也保存
	// 规范 MIME，带附加参数（如 image/png; charset=utf-8）或空值、解析失败都算
	// 不一致，不能静默视为同义。
	if info == nil ||
		info.ObjectKey != objectKey ||
		info.SizeBytes != image.SizeBytes ||
		info.ContentType != image.MIMEType {
		return nil, newAIImageServiceError(ErrAIImageStorageInconsistent)
	}

	url, err := s.objects.PresignPreview(
		ctx,
		storage.PresignPreviewInput{
			ObjectKey:       objectKey,
			Expires:         s.options.PreviewTTL,
			DisplayFilename: image.OriginalFilename,
			ContentType:     image.MIMEType,
		},
	)
	if err != nil {
		// 签名故障可能带端点或桶名，只映射为稳定哨兵。
		return nil, newAIImageServiceError(ErrAIImageStorageUnavailable, err)
	}

	// 空白地址配上 nil 错误是矛盾的成功信号：不得当成成功返回。
	if strings.TrimSpace(url) == "" {
		return nil, newAIImageServiceError(ErrAIImageStorageInconsistent)
	}

	return &AIImagePreviewResult{
		URL:       url,
		ExpiresIn: s.options.PreviewTTL,
	}, nil
}

// Delete 把未被引用的图片排入延迟删除。
//
// 本方法只调用仓储的延迟删除原语，不直接删除对象，也不参与物理清理。
func (s *AIImageService) Delete(
	ctx context.Context,
	userID string,
	imageID string,
) (*repository.ScheduleAIImageDeletionResult, error) {
	normalizedUserID, err := normalizeAIImageIdentifier(userID)
	if err != nil {
		return nil, err
	}

	normalizedImageID, err := normalizeAIImageIdentifier(imageID)
	if err != nil {
		return nil, err
	}

	result, err := s.store.ScheduleDeletion(
		ctx,
		normalizedUserID,
		normalizedImageID,
		aiImageDeleteReasonUserRequested,
		s.options.DeleteDelay,
	)
	if err != nil {
		// 按分支选择固定哨兵：原始 err 只作为 cause，绝不作为对外文案，否则
		// 带前缀包装的仓储错误会把前缀文本泄露出去。
		switch {
		case errors.Is(err, repository.ErrAIImageNotFound):
			return nil, newAIImageServiceError(
				repository.ErrAIImageNotFound,
				err,
			)

		case errors.Is(err, repository.ErrAIImageInUse):
			return nil, newAIImageServiceError(
				repository.ErrAIImageInUse,
				err,
			)

		case errors.Is(err, repository.ErrInvalidAIImageInput):
			return nil, newAIImageServiceError(
				repository.ErrInvalidAIImageInput,
				err,
			)

		default:
			return nil, newAIImageServiceError(
				ErrAIImageRepositoryUnavailable,
				err,
			)
		}
	}

	if result == nil {
		return nil, newAIImageServiceError(ErrAIImageRepositoryUnavailable)
	}

	return result, nil
}

// limits 把服务配置收敛成校验组件需要的上限。
func (s *AIImageService) limits() imageinput.Limits {
	return imageinput.Limits{
		MaxFileBytes: s.options.MaxFileBytes,
		MaxWidth:     s.options.MaxWidth,
		MaxHeight:    s.options.MaxHeight,
		MaxPixels:    s.options.MaxPixels,
	}
}

// randomObjectKeySegment 读取 32 个加密随机字节并编码为 64 位小写十六进制。
func (s *AIImageService) randomObjectKeySegment() (string, error) {
	raw := make([]byte, aiImageRandomSegmentBytes)

	if _, err := io.ReadFull(s.random, raw); err != nil {
		return "", newAIImageServiceError(ErrAIImageRandomUnavailable, err)
	}

	return hex.EncodeToString(raw), nil
}

// deleteAIImageCandidate 用脱离取消的短时上下文删除本次候选对象。
//
// 对象不存在视为补偿已完成；只能传入本服务本次生成的候选对象键。
func (s *AIImageService) deleteAIImageCandidate(
	ctx context.Context,
	candidateKey string,
) error {
	cleanupCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		s.cleanupTimeout,
	)
	defer cancel()

	err := s.objects.Delete(cleanupCtx, candidateKey)
	if err == nil || errors.Is(err, storage.ErrObjectNotFound) {
		return nil
	}

	return err
}

// aiImageCleanupFailure 只在补偿真的失败时并入可判定的补偿哨兵。
//
// 返回值本身是稳定文案的包装错误，底层删除原因只留在 Unwrap 链里，不会进入
// 对外错误文本。
func aiImageCleanupFailure(cleanupErr error) error {
	if cleanupErr == nil {
		return nil
	}

	return newAIImageServiceError(ErrAIImageCleanupFailed, cleanupErr)
}

// normalizeAIImageIdentifier 校验并规范化一个编号参数。
//
// 先做文本形式与长度上限检查，避免把任意长文本交给解析器；解析成功后统一输出
// 规范 UUID 文本，保证下游仓储拿到的是同一个形式。
func normalizeAIImageIdentifier(value string) (string, error) {
	if !utf8.ValidString(value) ||
		len(value) == 0 ||
		len(value) > aiImageIdentifierMaxLength ||
		value != strings.TrimSpace(value) {
		return "", newAIImageServiceError(ErrInvalidAIImage)
	}

	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", newAIImageServiceError(ErrInvalidAIImage, err)
	}

	return parsed.String(), nil
}

// aiImageFingerprintMatches 比较五项上传指纹：sha256、字节数、MIME、宽、高。
//
// 与仓储 Create 的幂等判定完全同义；文件名、对象键与到期时间都不参与比较，
// 因为并发上传的落败方必然可能生成不同随机对象键。
func aiImageFingerprintMatches(
	image model.AIImage,
	validated *imageinput.ValidatedImage,
) bool {
	if validated == nil {
		return false
	}

	return bytes.Equal(image.SHA256, validated.SHA256[:]) &&
		image.SizeBytes == validated.SizeBytes &&
		image.MIMEType == validated.MIMEType &&
		image.Width == validated.Width &&
		image.Height == validated.Height
}

// aiImageRowPointsAtKey 判断一行记录是否恰好引用给定对象键。
func aiImageRowPointsAtKey(image model.AIImage, objectKey string) bool {
	current, hasObjectKey := aiImageObjectKey(image)

	return hasObjectKey && current == objectKey
}

// aiImageObjectKey 返回非空对象键及其是否存在。
func aiImageObjectKey(image model.AIImage) (string, bool) {
	if image.ObjectKey == nil {
		return "", false
	}

	if *image.ObjectKey == "" {
		return "", false
	}

	return *image.ObjectKey, true
}
