package handler

import (
	"context"        // 定义图片处理器依赖的最小业务接口。
	"encoding/hex"   // 校验请求编号与图片编号主体是否为十六进制字符。
	"errors"         // 识别请求体大小、图片内容、仓储与存储错误。
	"io"             // 把多部分文件回调适配成业务层需要的可读可关闭流。
	"math"           // 在相加之前安全检查请求体上限是否溢出。
	"mime"           // 严格解析多部分 Content-Type 与 boundary。
	"mime/multipart" // 识别多部分表单错误与文件头类型。
	"net/http"       // 限制请求体大小并设置 HTTP 状态码。
	"strings"        // 检查 boundary 是否空白、把编号规范化为小写。
	"time"           // 表示公开响应中的时间字段与预览有效秒数。

	"github.com/gin-gonic/gin" // 读取认证上下文、路由参数并发送响应。
	"go.uber.org/zap"          // 只记录不含图片敏感数据的固定运维事件。

	"github.com/wxw-wxw-wxw/starway/internal/imageinput" // 识别图片过大的细分错误。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 把数据库图片模型投影为安全响应。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 识别图片仓储哨兵与删除结果。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用图片业务服务的输入输出与错误。
)

const (
	// aiImageMultipartOverheadBytes 是请求体上限中给多部分边界、各字段头和
	// request_id 预留的余量：文件本身的上限由业务层按 MaxFileBytes 判定，
	// HTTP 层只保证“文件上限加余量”之外的请求在读进内存前就被拒绝。
	aiImageMultipartOverheadBytes int64 = 1 << 20

	// aiImageMultipartMemoryBytes 是标准库保留在内存中的多部分字节阈值，
	// 超过这个阈值的文件部分会被落到临时文件；它与上面的余量是两回事，
	// 刻意保持独立，避免调整请求体上限时改变临时文件行为。
	aiImageMultipartMemoryBytes int64 = 1 << 20
)

// ErrInvalidAIImageHandlerConfig 表示图片处理器的依赖或设置非法。
//
// 构造失败一律返回这个哨兵：装配缺失必须在启动时就暴露，而不是等到第一个
// 请求进来才在处理器里崩溃或产生缺少图片接口的生产路由。
var ErrInvalidAIImageHandlerConfig = errors.New(
	"invalid ai image handler config",
)

// AIImageService 是图片处理器需要的最小业务能力。
//
// HTTP 层只调用任务 4 的业务服务：仓储与对象存储都不注入处理器，避免把
// 所有权校验、过期判断或签名签发绕过去。
type AIImageService interface {
	Upload(
		context.Context,
		service.UploadAIImageInput,
	) (*service.UploadAIImageResult, error)

	Preview(
		context.Context,
		string,
		string,
	) (*service.AIImagePreviewResult, error)

	Delete(
		context.Context,
		string,
		string,
	) (*repository.ScheduleAIImageDeletionResult, error)
}

// AIImageHandlerSettings 是图片处理器唯一的可配置项。
//
// MaxFileBytes 与业务服务的同名选项来自同一份已校验配置，保证 HTTP 层
// 的请求体上限和业务层的文件上限不会各自漂移。
type AIImageHandlerSettings struct {
	MaxFileBytes int64
}

// AIImageHandler 暴露图片上传、授权预览与延迟删除三个受保护接口。
type AIImageHandler struct {
	imageService AIImageService

	logger *zap.Logger

	// maxRequestBodyBytes 在构造时算好：它必须是一个常量事实，而不是每次
	// 请求重新相加，否则配置漂移与溢出都会推迟到请求路径上才暴露。
	maxRequestBodyBytes int64
}

// NewAIImageHandler 构造图片处理器。
//
// 失败关闭的四种情况：业务服务为空、日志器为空、MaxFileBytes 非正数、
// MaxFileBytes 加余量溢出 int64。请求体上限在相加之前先比较，不依赖有符号
// 整数溢出后的回绕结果来判断。
func NewAIImageHandler(
	imageService AIImageService,
	settings AIImageHandlerSettings,
	logger *zap.Logger,
) (*AIImageHandler, error) {

	if imageService == nil || logger == nil {
		return nil, ErrInvalidAIImageHandlerConfig
	}

	if settings.MaxFileBytes <= 0 {
		return nil, ErrInvalidAIImageHandlerConfig
	}

	if settings.MaxFileBytes > math.MaxInt64-aiImageMultipartOverheadBytes {
		return nil, ErrInvalidAIImageHandlerConfig
	}

	return &AIImageHandler{
		imageService:        imageService,
		logger:              logger,
		maxRequestBodyBytes: settings.MaxFileBytes + aiImageMultipartOverheadBytes,
	}, nil
}

// Upload 接收一张图片，按上传请求编号幂等：首次创建返回 201，重放返回 200。
func (h *AIImageHandler) Upload(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		writeAIImageMissingContextError(c, h.logger)
		return
	}

	// 只有标准的多部分表单配非空 boundary 才可能解析出唯一形状；
	// boundary 缺失在这里就拒绝，不留给 ParseMultipartForm 间接发现。
	mediaType, params, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil ||
		mediaType != "multipart/form-data" ||
		strings.TrimSpace(params["boundary"]) == "" {
		writeAIImageRequestFormatError(c)
		return
	}

	c.Request.Body = http.MaxBytesReader(
		c.Writer,
		c.Request.Body,
		h.maxRequestBodyBytes,
	)
	if err := c.Request.ParseMultipartForm(
		aiImageMultipartMemoryBytes,
	); err != nil {
		if isAIImageRequestTooLarge(err) {
			c.JSON(
				http.StatusRequestEntityTooLarge,
				errorResponse{
					Code:    "ai_image_request_too_large",
					Message: "图片上传请求超过大小限制",
				},
			)
			return
		}

		writeAIImageRequestFormatError(c)
		return
	}

	// 解析成功后立刻登记清理：后面的每一条返回路径（含字段校验失败、
	// 业务错误与成功）都会经过这里释放临时文件。
	defer func() {
		if c.Request.MultipartForm != nil {
			_ = c.Request.MultipartForm.RemoveAll()
		}
	}()

	form := c.Request.MultipartForm
	if !validAIImageUploadFormFields(form.Value, form.File) {
		writeAIImageRequestFormatError(c)
		return
	}

	requestIDValues := form.Value["request_id"]
	if !isCanonicalAIImageID(requestIDValues[0]) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_ai_image_request_id",
				Message: "图片上传请求编号格式无效",
			},
		)
		return
	}

	// 校验通过后统一成小写：幂等键与查询口径只有一种形式，上游大小写差异
	// 不能变成两条不同的图片记录。
	requestID := strings.ToLower(requestIDValues[0])

	fileHeader := form.File["file"][0]
	open := func() (io.ReadCloser, error) {
		return fileHeader.Open()
	}

	result, err := h.imageService.Upload(
		c.Request.Context(),
		service.UploadAIImageInput{
			UserID:          userID,
			UploadRequestID: requestID,
			File: service.AIImageFileInput{
				OriginalFilename: fileHeader.Filename,
				DeclaredMIMEType: fileHeader.Header.Get("Content-Type"),
				DeclaredSize:     fileHeader.Size,
				Open:             open,
			},
		},
	)
	if err != nil {
		h.writeAIImageUploadError(c, userID, requestID, err)
		return
	}

	if result == nil {
		h.writeAIImageInternalError(
			c,
			userID,
			zap.String("request_id", requestID),
		)
		return
	}

	// 并发落败对象清理失败只产生固定运维事件：这里不得记录候选对象键或
	// 底层删除错误，客户端也不该看到内部清理细节。
	if result.CleanupDeferred {
		h.logger.Warn(
			"ai image upload cleanup deferred",
			zap.String("user_id", userID),
			zap.String("image_id", result.Image.ID),
		)
	}

	// 重放命中已有记录时返回 200：客户端拿到的上传请求编号来自数据库记录，
	// 不是多部分表单里的原值。
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}

	c.JSON(
		status,
		aiImageUploadResponse{
			Image:    newAIImageResponse(result.Image),
			Replayed: result.Replayed,
		},
	)
}

// Preview 返回一张图片的短期预览地址。
//
// 响应是 JSON 而不是重定向：签名地址只存在于本次成功响应里，不进入日志，
// 也不进入其他响应。
func (h *AIImageHandler) Preview(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		writeAIImageMissingContextError(c, h.logger)
		return
	}

	imageID := c.Param("image_id")
	if !isCanonicalAIImageID(imageID) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_ai_image_id",
				Message: "图片编号格式无效",
			},
		)
		return
	}

	normalizedImageID := strings.ToLower(imageID)
	result, err := h.imageService.Preview(
		c.Request.Context(),
		userID,
		normalizedImageID,
	)
	if err != nil {
		h.writeAIImageAccessError(c, userID, normalizedImageID, err)
		return
	}

	if result == nil {
		h.writeAIImageInternalError(
			c,
			userID,
			zap.String("image_id", normalizedImageID),
		)
		return
	}

	// 预览地址必须每次都从服务器取：中间缓存或客户端缓存都可能把别人的
	// 或已过期的签名地址继续发给下一个使用者。
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")

	// 只用整数除法换算完整秒数：浮点换算会把时长语义交给浮点舍入，
	// 这里固定为“向下取整到完整秒”。
	c.JSON(
		http.StatusOK,
		aiImagePreviewResponse{
			URL:              result.URL,
			ExpiresInSeconds: int64(result.ExpiresIn / time.Second),
		},
	)
}

// Delete 调度一次延迟删除：首次进入待删除返回 202，重复调用返回 200。
//
// 删除响应只表达生命周期事实，不代表对象已经物理删除。
func (h *AIImageHandler) Delete(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		writeAIImageMissingContextError(c, h.logger)
		return
	}

	imageID := c.Param("image_id")
	if !isCanonicalAIImageID(imageID) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_ai_image_id",
				Message: "图片编号格式无效",
			},
		)
		return
	}

	normalizedImageID := strings.ToLower(imageID)
	result, err := h.imageService.Delete(
		c.Request.Context(),
		userID,
		normalizedImageID,
	)
	if err != nil {
		h.writeAIImageAccessError(c, userID, normalizedImageID, err)
		return
	}

	if result == nil {
		h.writeAIImageInternalError(
			c,
			userID,
			zap.String("image_id", normalizedImageID),
		)
		return
	}

	// 已经处于待删除、删除中或已删除时是重复调度，返回 200；
	// 只有本次调用首次把记录推进到待删除才是 202。
	status := http.StatusAccepted
	if result.Replayed {
		status = http.StatusOK
	}

	c.JSON(
		status,
		aiImageDeleteResponse{
			Image:    newAIImageResponse(result.Image),
			Replayed: result.Replayed,
		},
	)
}

// validAIImageUploadFormFields 判断表单是否恰好只有 request_id 与 file 两个字段。
//
// 文本字段与文件字段分开计数：把 file 当文本发送会多出一个文本字段，把
// request_id 当文件发送会多出一个文件字段，两者都在这里被拒绝。
func validAIImageUploadFormFields(
	values map[string][]string,
	files map[string][]*multipart.FileHeader,
) bool {
	if len(values) != 1 {
		return false
	}

	requestIDValues, hasRequestID := values["request_id"]
	if !hasRequestID || len(requestIDValues) != 1 {
		return false
	}

	if len(files) != 1 {
		return false
	}

	fileHeaders, hasFile := files["file"]
	if !hasFile || len(fileHeaders) != 1 {
		return false
	}

	return true
}

// isCanonicalAIImageID 判断编号是否为 8-4-4-4-12 的规范 uuid 文本形式。
//
// 与 handler.isValidSubmissionRequestID、middleware.isUUID 同一口径：只接受
// 长度 36、四个规定位置是分隔符、其余 32 个字符全是十六进制的编号。这里
// 不 TrimSpace（带空白的前后缀不是规范编号，必须拒绝）、不限 UUID 版本、
// 也不额外拒绝全零编号；接受大写十六进制，由调用方统一转成小写。
func isCanonicalAIImageID(value string) bool {
	if len(value) != 36 {
		return false
	}

	if value[8] != '-' ||
		value[13] != '-' ||
		value[18] != '-' ||
		value[23] != '-' {
		return false
	}

	hexValue := value[:8] +
		value[9:13] +
		value[14:18] +
		value[19:23] +
		value[24:]

	_, err := hex.DecodeString(hexValue)
	return err == nil
}

// isAIImageRequestTooLarge 判断多部分解析错误是否表示请求体或字段超过上限。
//
// 两种都归入 413：MaxBytesError 是 HTTP 层硬上限命中；ErrMessageTooLarge 是
// 标准库对超大非文件字段的判定，保留它是为了在上限配置变大后仍然稳定映射。
func isAIImageRequestTooLarge(err error) bool {
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) {
		return true
	}

	return errors.Is(err, multipart.ErrMessageTooLarge)
}

// aiImageResponse 是图片的公开安全投影。
//
// 明确不含 user_id、object_key、sha256、last_effective_bound_at、delete_reason、
// 清理租约字段与任何内部读取或签名信息：所有权永远是数据库查询的结果，
// 不是客户端可以据以推断的响应字段。
type aiImageResponse struct {
	ID string `json:"id"`

	UploadRequestID string `json:"upload_request_id"`

	OriginalFilename string `json:"original_filename"`

	MIMEType string `json:"mime_type"`

	SizeBytes int64 `json:"size_bytes"`

	Width int `json:"width"`

	Height int `json:"height"`

	Status string `json:"status"`

	ExpiresAt time.Time `json:"expires_at"`

	DeleteAfter *time.Time `json:"delete_after,omitempty"`

	DeletedAt *time.Time `json:"deleted_at,omitempty"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// aiImageUploadResponse 是上传结果：首次创建 201，幂等重放 200。
//
// Replayed 不带 omitempty：重放标记是客户端判断是否命中幂等记录的依据，
// 不能因为 false 就从响应里消失。
type aiImageUploadResponse struct {
	Image aiImageResponse `json:"image"`

	Replayed bool `json:"replayed"`
}

// aiImagePreviewResponse 是一次预览签名结果。
type aiImagePreviewResponse struct {
	URL string `json:"url"`

	ExpiresInSeconds int64 `json:"expires_in_seconds"`
}

// aiImageDeleteResponse 是一次延迟删除调度结果。
type aiImageDeleteResponse struct {
	Image aiImageResponse `json:"image"`

	Replayed bool `json:"replayed"`
}

// newAIImageResponse 把数据库图片模型逐字段投影成公开响应。
func newAIImageResponse(image model.AIImage) aiImageResponse {
	return aiImageResponse{
		ID:               image.ID,
		UploadRequestID:  image.UploadRequestID,
		OriginalFilename: image.OriginalFilename,
		MIMEType:         image.MIMEType,
		SizeBytes:        image.SizeBytes,
		Width:            image.Width,
		Height:           image.Height,
		Status:           image.Status,
		ExpiresAt:        image.ExpiresAt,
		DeleteAfter:      image.DeleteAfter,
		DeletedAt:        image.DeletedAt,
		Version:          image.Version,
		CreatedAt:        image.CreatedAt,
		UpdatedAt:        image.UpdatedAt,
	}
}

// writeAIImageMissingContextError 处理缺少认证上下文的情况。
//
// 三个接口共用同一个 500 missing_context：认证中间件缺失是服务端装配问题，
// 不是客户端的请求错误。这里只记固定事件名，没有任何请求数据可记。
func writeAIImageMissingContextError(c *gin.Context, logger *zap.Logger) {
	logger.Error("user ID missing from request context")

	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "missing_context",
			Message: "用户上下文不存在",
		},
	)
}

// writeAIImageRequestFormatError 统一返回 400：请求形状、字段集合或解析失败。
func writeAIImageRequestFormatError(c *gin.Context) {
	c.JSON(
		http.StatusBadRequest,
		errorResponse{
			Code:    "invalid_request",
			Message: "图片上传请求格式无效",
		},
	)
}

// writeAIImageUploadError 按最具体错误优先映射上传错误。
//
// imageinput.ErrImageTooLarge 必须排在 service.ErrInvalidAIImage 之前：图片过大
// 走 413，其他内容非法才是 400。带 ErrAIImageCleanupFailed 的上传冲突仍然是
// 409、带它的仓储错误仍然是仓储不可用，只有单独命中清理失败才归入
// ai_image_upload_unavailable。
func (h *AIImageHandler) writeAIImageUploadError(
	c *gin.Context,
	userID string,
	requestID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, imageinput.ErrImageTooLarge):
		status = http.StatusRequestEntityTooLarge
		code = "ai_image_request_too_large"
		message = "图片上传请求超过大小限制"

	case errors.Is(err, service.ErrInvalidAIImage):
		status = http.StatusBadRequest
		code = "invalid_ai_image"
		message = "图片文件无效"

	case errors.Is(err, repository.ErrAIImageUploadRequestConflict):
		status = http.StatusConflict
		code = "image_upload_request_conflict"
		message = "同一上传请求编号已用于其他图片"

	case errors.Is(err, repository.ErrAIImageNotFound):
		status = http.StatusNotFound
		code = "ai_image_not_found"
		message = "图片不存在"

	case errors.Is(err, repository.ErrAIImageInUse):
		status = http.StatusConflict
		code = "image_in_use"
		message = "图片已被消息引用，不能删除"

	case errors.Is(err, service.ErrAIImageObjectUnavailable):
		status = http.StatusConflict
		code = "ai_image_unavailable"
		message = "图片已过期或当前不可用"

	case errors.Is(err, service.ErrAIImageInputUnavailable):
		status = http.StatusServiceUnavailable
		code = "ai_image_input_unavailable"
		message = "图片上传暂时不可用，请稍后重试"

	case errors.Is(err, repository.ErrAIImageCreateResultUncertain):
		status = http.StatusServiceUnavailable
		code = "image_upload_result_uncertain"
		message = "图片上传结果暂时无法确认，请使用相同请求编号重试"

	case errors.Is(err, service.ErrAIImageStorageUnavailable),
		errors.Is(err, service.ErrAIImageStorageInconsistent):
		status = http.StatusServiceUnavailable
		code = "object_storage_unavailable"
		message = "图片存储服务暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrAIImageRepositoryUnavailable):
		status = http.StatusServiceUnavailable
		code = "ai_image_repository_unavailable"
		message = "图片数据服务暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrAIImageRandomUnavailable),
		errors.Is(err, repository.ErrAIImageObjectKeyConflict),
		errors.Is(err, service.ErrAIImageCleanupFailed):
		status = http.StatusServiceUnavailable
		code = "ai_image_upload_unavailable"
		message = "图片上传暂时不可用，请稍后重试"
	}

	if status >= http.StatusInternalServerError {
		h.writeAIImageFailureLog(
			userID,
			code,
			zap.String("request_id", requestID),
		)
	}

	c.JSON(status, errorResponse{Code: code, Message: message})
}

// writeAIImageAccessError 映射预览与删除路径的错误。
//
// 与上传一致的冻结规则：imageinput.ErrImageTooLarge 必须排在通用非法错误之前。
// 两个哨兵同时命中（复合错误）时按最具体的超大错误返回 413，而不是被通用的
// 非法编号分支先吃掉——否则同一个错误在上传路径是 413、在访问路径是 400。
//
// 与上传不同的是这条路径上的语义：service.ErrInvalidAIImage 与
// repository.ErrInvalidAIImageInput 表示编号非法（400 invalid_ai_image_id），
// 不能被当成文件内容错误。不存在与跨用户共用同一个 404，状态、错误码与
// 文案完全一致。
func (h *AIImageHandler) writeAIImageAccessError(
	c *gin.Context,
	userID string,
	imageID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, imageinput.ErrImageTooLarge):
		status = http.StatusRequestEntityTooLarge
		code = "ai_image_request_too_large"
		message = "图片上传请求超过大小限制"

	case errors.Is(err, service.ErrInvalidAIImage),
		errors.Is(err, repository.ErrInvalidAIImageInput):
		status = http.StatusBadRequest
		code = "invalid_ai_image_id"
		message = "图片编号格式无效"

	case errors.Is(err, repository.ErrAIImageUploadRequestConflict):
		status = http.StatusConflict
		code = "image_upload_request_conflict"
		message = "同一上传请求编号已用于其他图片"

	case errors.Is(err, repository.ErrAIImageNotFound):
		status = http.StatusNotFound
		code = "ai_image_not_found"
		message = "图片不存在"

	case errors.Is(err, repository.ErrAIImageInUse):
		status = http.StatusConflict
		code = "image_in_use"
		message = "图片已被消息引用，不能删除"

	case errors.Is(err, service.ErrAIImageObjectUnavailable):
		status = http.StatusConflict
		code = "ai_image_unavailable"
		message = "图片已过期或当前不可用"

	case errors.Is(err, service.ErrAIImageInputUnavailable):
		status = http.StatusServiceUnavailable
		code = "ai_image_input_unavailable"
		message = "图片上传暂时不可用，请稍后重试"

	case errors.Is(err, repository.ErrAIImageCreateResultUncertain):
		status = http.StatusServiceUnavailable
		code = "image_upload_result_uncertain"
		message = "图片上传结果暂时无法确认，请使用相同请求编号重试"

	case errors.Is(err, service.ErrAIImageStorageUnavailable),
		errors.Is(err, service.ErrAIImageStorageInconsistent):
		status = http.StatusServiceUnavailable
		code = "object_storage_unavailable"
		message = "图片存储服务暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrAIImageRepositoryUnavailable):
		status = http.StatusServiceUnavailable
		code = "ai_image_repository_unavailable"
		message = "图片数据服务暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrAIImageRandomUnavailable),
		errors.Is(err, repository.ErrAIImageObjectKeyConflict),
		errors.Is(err, service.ErrAIImageCleanupFailed):
		status = http.StatusServiceUnavailable
		code = "ai_image_upload_unavailable"
		message = "图片上传暂时不可用，请稍后重试"
	}

	if status >= http.StatusInternalServerError {
		h.writeAIImageFailureLog(
			userID,
			code,
			zap.String("image_id", imageID),
		)
	}

	c.JSON(status, errorResponse{Code: code, Message: message})
}

// writeAIImageInternalError 处理业务层返回 (nil, nil) 的矛盾结果。
//
// 既不能产生空成功响应，也不能把内部状态当成“图片不存在”之类的业务结论：
// 一律按 500 internal_error 失败关闭，并只记录固定事件名、错误码、用户编号
// 与请求编号或图片编号。
func (h *AIImageHandler) writeAIImageInternalError(
	c *gin.Context,
	userID string,
	identifier zap.Field,
) {
	h.writeAIImageFailureLog(userID, "internal_error", identifier)

	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "internal_error",
			Message: "服务器内部错误",
		},
	)
}

// writeAIImageFailureLog 记录 5xx 的固定运维事件。
//
// 只写事件名、错误码、用户编号与请求编号或图片编号：底层错误文本、原文件名、
// 文件 MIME、对象键、摘要、签名地址与请求内容都不进日志。
func (h *AIImageHandler) writeAIImageFailureLog(
	userID string,
	code string,
	identifier zap.Field,
) {
	h.logger.Error(
		"ai image request failed",
		zap.String("user_id", userID),
		zap.String("error_code", code),
		identifier,
	)
}
