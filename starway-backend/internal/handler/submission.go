package handler

import (
	"context"        // 定义提交处理器依赖的业务接口上下文。
	"encoding/hex"   // 校验请求编号主体是否为 32 个十六进制字符。
	"encoding/json"  // 区分评分字段未提供、显式 null 和字符串值。
	"errors"         // 识别业务、仓储和请求体大小错误。
	"io"             // 将多部分文件适配为业务层需要的可读可关闭流。
	"mime"           // 校验请求 Content-Type 是否为 multipart/form-data。
	"mime/multipart" // 读取多部分请求中的文件字段定义。
	"net/http"       // 限制请求体并使用 HTTP 状态码。
	"strconv"        // 将表单版本字段转换为整数。
	"time"           // 表示提交响应中的时间字段。

	"github.com/gin-gonic/gin" // 读取路由参数、表单并发送响应。
	"go.uber.org/zap"          // 记录内部错误和补偿清理失败。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造安全的提交响应。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 识别提交条件和版本冲突错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用学生提交业务服务。
)

const (
	maxSubmissionRequestSize int64 = 105 * 1024 * 1024

	maxSubmissionMultipartMemory int64 = 8 * 1024 * 1024
)

type SubmissionService interface {
	SubmitAssignmentIdempotent(
		ctx context.Context,
		userID string,
		assignmentID string,
		input service.SubmitAssignmentIdempotentInput,
	) (*repository.SubmissionRequestResult, error)

	GetMySubmissionHistory(
		ctx context.Context,
		userID string,
		assignmentID string,
		limit int,
		offset int,
	) (*service.StudentSubmissionHistory, error)

	ListAssignmentSubmissions(
		ctx context.Context,
		userID string,
		assignmentID string,
		limit int,
		offset int,
	) (*service.ManagedSubmissionListPage, error)

	GetSubmissionAttempts(
		ctx context.Context,
		userID string,
		submissionID string,
		limit int,
		offset int,
	) (*service.ManagedSubmissionHistoryView, error)

	GetSubmissionAttempt(
		ctx context.Context,
		userID string,
		attemptID string,
	) (*service.ManagedSubmissionAttemptDetailView, error)

	GradeSubmissionAttempt(
		ctx context.Context,
		userID string,
		attemptID string,
		input service.GradeSubmissionAttemptInput,
	) (*service.ManagedSubmissionAttemptDetailView, error)

	PublishAssignmentGrades(
		ctx context.Context,
		userID string,
		assignmentID string,
	) (int64, error)

	AuthorizeAttachmentDownload(
		ctx context.Context,
		userID string,
		attachmentID string,
	) (*service.AuthorizedAttachmentDownload, error)
}

// SubmissionHandler 负责学生提交作业的 HTTP 请求与响应。
type SubmissionHandler struct {
	submissionService SubmissionService

	logger *zap.Logger
}

// NewSubmissionHandler 创建学生提交请求处理器。
func NewSubmissionHandler(
	submissionService SubmissionService,
	logger *zap.Logger,
) *SubmissionHandler {
	return &SubmissionHandler{
		submissionService: submissionService,
		logger:            logger,
	}
}

type submissionResponse struct {
	ID string `json:"id"`

	AssignmentID string `json:"assignment_id"`

	StudentID string `json:"student_id"`

	// RequestID 来自数据库里的幂等记录，不是表单原值回显。
	RequestID string `json:"request_id"`

	// Replayed 显式给出，不能用 omitempty 隐藏首次提交的 false。
	Replayed bool `json:"replayed"`

	LatestAttemptNumber int `json:"latest_attempt_number"`

	Version int `json:"version"`

	Attempt submissionAttemptResponse `json:"attempt"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type submissionAttemptResponse struct {
	ID string `json:"id"`

	SubmissionID string `json:"submission_id"`

	AttemptNumber int `json:"attempt_number"`

	Content *string `json:"content"`

	Status string `json:"status"`

	SubmittedAt time.Time `json:"submitted_at"`

	Version int `json:"version"`

	Attachments []submissionAttachmentResponse `json:"attachments"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type submissionAttachmentResponse struct {
	ID string `json:"id"`

	AttemptID string `json:"attempt_id"`

	OriginalFilename string `json:"original_filename"`

	ContentType string `json:"content_type"`

	SizeBytes int64 `json:"size_bytes"`

	SHA256 string `json:"sha256"`

	CreatedAt time.Time `json:"created_at"`
}

type studentSubmissionHistoryResponse struct {
	ID string `json:"id"`

	AssignmentID string `json:"assignment_id"`

	StudentID string `json:"student_id"`

	LatestAttemptNumber int `json:"latest_attempt_number"`

	Version int `json:"version"`

	Attempts []studentSubmissionAttemptResponse `json:"attempts"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type studentSubmissionAttemptResponse struct {
	ID string `json:"id"`

	SubmissionID string `json:"submission_id"`

	AttemptNumber int `json:"attempt_number"`

	Content *string `json:"content"`

	Status string `json:"status"`

	SubmittedAt time.Time `json:"submitted_at"`

	Score *string `json:"score,omitempty"`

	Feedback *string `json:"feedback,omitempty"`

	GradedAt *time.Time `json:"graded_at,omitempty"`

	GradePublishedAt *time.Time `json:"grade_published_at,omitempty"`

	Version int `json:"version"`

	Attachments []submissionAttachmentResponse `json:"attachments"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type managedSubmissionListResponse struct {
	Items []managedSubmissionListItemResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

type managedSubmissionListItemResponse struct {
	SubmissionID string `json:"submission_id"`

	StudentID string `json:"student_id"`

	StudentUsername string `json:"student_username"`

	SubmissionVersion int `json:"submission_version"`

	LatestAttemptNumber int `json:"latest_attempt_number"`

	LatestAttemptID string `json:"latest_attempt_id"`

	LatestSubmittedAt time.Time `json:"latest_submitted_at"`

	LatestAttemptStatus string `json:"latest_attempt_status"`

	Score *string `json:"score"`

	GradePublished bool `json:"grade_published"`

	AttachmentCount int `json:"attachment_count"`
}

type managedSubmissionHistoryResponse struct {
	ID string `json:"id"`

	AssignmentID string `json:"assignment_id"`

	StudentID string `json:"student_id"`

	LatestAttemptNumber int `json:"latest_attempt_number"`

	Version int `json:"version"`

	Attempts []managedSubmissionAttemptResponse `json:"attempts"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type managedSubmissionAttemptDetailResponse struct {
	Submission submissionIdentityResponse `json:"submission"`

	Attempt managedSubmissionAttemptResponse `json:"attempt"`
}

type submissionIdentityResponse struct {
	ID string `json:"id"`

	AssignmentID string `json:"assignment_id"`

	StudentID string `json:"student_id"`

	LatestAttemptNumber int `json:"latest_attempt_number"`

	Version int `json:"version"`
}

type managedSubmissionAttemptResponse struct {
	ID string `json:"id"`

	SubmissionID string `json:"submission_id"`

	AttemptNumber int `json:"attempt_number"`

	Content *string `json:"content"`

	Status string `json:"status"`

	SubmittedAt time.Time `json:"submitted_at"`

	Score *string `json:"score"`

	Feedback *string `json:"feedback"`

	GradedBy *string `json:"graded_by"`

	GradedAt *time.Time `json:"graded_at"`

	GradePublishedAt *time.Time `json:"grade_published_at"`

	Version int `json:"version"`

	Attachments []submissionAttachmentResponse `json:"attachments"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type gradeSubmissionAttemptRequest struct {
	ExpectedVersion *int `json:"expected_version"`

	Score optionalNullableString `json:"score"`

	Feedback optionalNullableString `json:"feedback"`
}

type optionalNullableString struct {
	Provided bool

	Value *string
}

type publishAssignmentGradesResponse struct {
	PublishedCount int64 `json:"published_count"`
}

func (field *optionalNullableString) UnmarshalJSON(data []byte) error {
	field.Provided = true
	if string(data) == "null" {
		field.Value = nil
		return nil
	}

	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	field.Value = &value
	return nil
}

// Submit 解析多部分文件请求，并调用学生提交业务服务。
func (h *SubmissionHandler) Submit(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.logger.Error("user ID missing from request context")
		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "missing_context",
				Message: "用户上下文不存在",
			},
		)
		return
	}

	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求必须使用 multipart/form-data",
			},
		)
		return
	}

	c.Request.Body = http.MaxBytesReader(
		c.Writer,
		c.Request.Body,
		maxSubmissionRequestSize,
	)
	if err := c.Request.ParseMultipartForm(
		maxSubmissionMultipartMemory,
	); err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			c.JSON(
				http.StatusRequestEntityTooLarge,
				errorResponse{
					Code:    "submission_request_too_large",
					Message: "提交请求体不能超过 105 MiB",
				},
			)
			return
		}

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "多部分表单格式无效",
			},
		)
		return
	}
	defer func() {
		if c.Request.MultipartForm != nil {
			_ = c.Request.MultipartForm.RemoveAll()
		}
	}()

	form := c.Request.MultipartForm
	if !validSubmissionFormFields(form.Value, form.File) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "提交表单包含未知或重复字段",
			},
		)
		return
	}

	requestIDValues := form.Value["request_id"]
	if len(requestIDValues) != 1 ||
		!isValidSubmissionRequestID(requestIDValues[0]) {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_submission_request_id",
				Message: "请求编号格式无效",
			},
		)
		return
	}
	requestID := requestIDValues[0]

	versionValues := form.Value["expected_submission_version"]
	if len(versionValues) != 1 {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "必须提供一个 expected_submission_version",
			},
		)
		return
	}
	expectedVersion, err := strconv.Atoi(versionValues[0])
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_submission_version",
				Message: "提交版本必须是整数",
			},
		)
		return
	}

	var content *string
	if contentValues := form.Value["content"]; len(contentValues) == 1 {
		content = &contentValues[0]
	}

	fileHeaders := form.File["files"]
	files := make(
		[]service.SubmissionFileInput,
		0,
		len(fileHeaders),
	)
	for _, fileHeader := range fileHeaders {
		currentHeader := fileHeader
		open := func() (io.ReadCloser, error) {
			return currentHeader.Open()
		}
		files = append(
			files,
			service.SubmissionFileInput{
				OriginalFilename:    currentHeader.Filename,
				DeclaredContentType: currentHeader.Header.Get("Content-Type"),
				SizeBytes:           currentHeader.Size,
				Open:                open,
			},
		)
	}

	assignmentID := c.Param("assignment_id")
	result, err := h.submissionService.SubmitAssignmentIdempotent(
		c.Request.Context(),
		userID,
		assignmentID,
		service.SubmitAssignmentIdempotentInput{
			RequestID:                 requestID,
			ExpectedSubmissionVersion: expectedVersion,
			Content:                   content,
			Files:                     files,
		},
	)
	if err != nil {
		h.writeSubmissionError(c, userID, assignmentID, err)
		return
	}

	// 重放命中已有请求记录，返回原结果；只有首次创建才是 201。
	status := http.StatusCreated
	if result.Replayed {
		status = http.StatusOK
	}

	c.JSON(status, newSubmissionResponse(result))
}

// GetMine 返回当前学生对指定作业的全部分页提交历史。
func (h *SubmissionHandler) GetMine(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.logger.Error("user ID missing from request context")
		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "missing_context",
				Message: "用户上下文不存在",
			},
		)
		return
	}

	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_pagination",
				Message: "分页参数必须是整数",
			},
		)
		return
	}

	assignmentID := c.Param("assignment_id")
	history, err := h.submissionService.GetMySubmissionHistory(
		c.Request.Context(),
		userID,
		assignmentID,
		limit,
		offset,
	)
	if err != nil {
		h.writeStudentSubmissionHistoryError(
			c,
			userID,
			assignmentID,
			err,
		)
		return
	}

	c.JSON(http.StatusOK, newStudentSubmissionHistoryResponse(history))
}

// ListByAssignment 返回课程教师或管理员可见的最新提交摘要列表。
func (h *SubmissionHandler) ListByAssignment(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingSubmissionContext(c)
		return
	}

	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		h.writeInvalidSubmissionPagination(c)
		return
	}

	assignmentID := c.Param("assignment_id")
	page, err := h.submissionService.ListAssignmentSubmissions(
		c.Request.Context(),
		userID,
		assignmentID,
		limit,
		offset,
	)
	if err != nil {
		h.writeManagedSubmissionError(c, userID, assignmentID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		managedSubmissionListResponse{
			Items:   newManagedSubmissionListItemResponses(page.Items),
			Limit:   page.Limit,
			Offset:  page.Offset,
			Total:   page.Total,
			HasMore: page.HasMore,
		},
	)
}

// ListAttempts 返回一个逻辑提交的全部分页提交次数。
func (h *SubmissionHandler) ListAttempts(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingSubmissionContext(c)
		return
	}

	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		h.writeInvalidSubmissionPagination(c)
		return
	}

	submissionID := c.Param("submission_id")
	history, err := h.submissionService.GetSubmissionAttempts(
		c.Request.Context(),
		userID,
		submissionID,
		limit,
		offset,
	)
	if err != nil {
		h.writeManagedSubmissionError(c, userID, submissionID, err)
		return
	}

	c.JSON(http.StatusOK, newManagedSubmissionHistoryResponse(history))
}

// GetAttempt 返回一个提交次数的完整管理端详情。
func (h *SubmissionHandler) GetAttempt(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingSubmissionContext(c)
		return
	}

	attemptID := c.Param("attempt_id")
	detail, err := h.submissionService.GetSubmissionAttempt(
		c.Request.Context(),
		userID,
		attemptID,
	)
	if err != nil {
		h.writeManagedSubmissionError(c, userID, attemptID, err)
		return
	}

	c.JSON(http.StatusOK, newManagedSubmissionAttemptDetailResponse(detail))
}

// GradeAttempt 解析三态评分字段并评分当前最新提交次数。
func (h *SubmissionHandler) GradeAttempt(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingSubmissionContext(c)
		return
	}

	var request gradeSubmissionAttemptRequest
	if err := c.ShouldBindJSON(&request); err != nil ||
		request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "评分请求格式无效或缺少 expected_version",
			},
		)
		return
	}

	attemptID := c.Param("attempt_id")
	detail, err := h.submissionService.GradeSubmissionAttempt(
		c.Request.Context(),
		userID,
		attemptID,
		service.GradeSubmissionAttemptInput{
			ExpectedVersion:  *request.ExpectedVersion,
			ScoreProvided:    request.Score.Provided,
			Score:            request.Score.Value,
			FeedbackProvided: request.Feedback.Provided,
			Feedback:         request.Feedback.Value,
		},
	)
	if err != nil {
		h.writeManagedSubmissionError(c, userID, attemptID, err)
		return
	}

	c.JSON(http.StatusOK, newManagedSubmissionAttemptDetailResponse(detail))
}

// PublishGrades 批量发布一份作业当前最新且已评分的成绩。
func (h *SubmissionHandler) PublishGrades(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingSubmissionContext(c)
		return
	}

	assignmentID := c.Param("assignment_id")
	count, err := h.submissionService.PublishAssignmentGrades(
		c.Request.Context(),
		userID,
		assignmentID,
	)
	if err != nil {
		h.writeManagedSubmissionError(c, userID, assignmentID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		publishAssignmentGradesResponse{PublishedCount: count},
	)
}

// DownloadAttachment 完成数据库授权后跳转到短期预签名下载地址。
func (h *SubmissionHandler) DownloadAttachment(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingSubmissionContext(c)
		return
	}

	attachmentID := c.Param("attachment_id")
	download, err := h.submissionService.AuthorizeAttachmentDownload(
		c.Request.Context(),
		userID,
		attachmentID,
	)
	if err != nil {
		h.writeManagedSubmissionError(c, userID, attachmentID, err)
		return
	}

	c.Redirect(http.StatusFound, download.URL)
}

func (h *SubmissionHandler) writeMissingSubmissionContext(c *gin.Context) {
	h.logger.Error("user ID missing from request context")
	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "missing_context",
			Message: "用户上下文不存在",
		},
	)
}

func (h *SubmissionHandler) writeInvalidSubmissionPagination(c *gin.Context) {
	c.JSON(
		http.StatusBadRequest,
		errorResponse{
			Code:    "invalid_pagination",
			Message: "分页参数必须是整数",
		},
	)
}

func validSubmissionFormFields(
	values map[string][]string,
	files map[string][]*multipart.FileHeader,
) bool {
	for key, entries := range values {
		if key != "request_id" &&
			key != "expected_submission_version" &&
			key != "content" {
			return false
		}
		if len(entries) != 1 {
			return false
		}
	}

	for key := range files {
		if key != "files" {
			return false
		}
	}

	return true
}

// isValidSubmissionRequestID 判断请求编号是否为 8-4-4-4-12 的 uuid 文本形式。
//
// 与 service.isValidAssignmentID、middleware.isUUID 保持同一口径：只接受长度 36、
// 四个规定位置是分隔符、其余 32 个字符全是十六进制的编号。这里不 TrimSpace、
// 不限 UUID 版本、也不额外拒绝全零编号；每个包各留一份实现，规则由各自的测试固定。
func isValidSubmissionRequestID(value string) bool {
	if len(value) != 36 {
		return false
	}

	if value[8] != '-' ||
		value[13] != '-' ||
		value[18] != '-' ||
		value[23] != '-' {
		return false
	}

	// 仅去掉四个规定位置上的分隔符，其他位置必须全部为十六进制字符。
	hexValue := value[:8] +
		value[9:13] +
		value[14:18] +
		value[19:23] +
		value[24:]

	_, err := hex.DecodeString(hexValue)
	return err == nil
}

func (h *SubmissionHandler) writeSubmissionError(
	c *gin.Context,
	userID string,
	assignmentID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, service.ErrInvalidAssignmentID):
		status = http.StatusBadRequest
		code = "invalid_assignment_id"
		message = "作业编号格式无效"

	case errors.Is(err, service.ErrInvalidSubmissionVersion):
		status = http.StatusBadRequest
		code = "invalid_submission_version"
		message = "提交版本必须为 0 到 2147483646 的整数"

	case errors.Is(err, service.ErrInvalidSubmissionRequestID):
		status = http.StatusBadRequest
		code = "invalid_submission_request_id"
		message = "请求编号格式无效"

	case errors.Is(err, service.ErrInvalidSubmissionContent),
		errors.Is(err, service.ErrEmptySubmission):
		status = http.StatusBadRequest
		code = "invalid_submission_content"
		message = "提交必须包含有效文本或至少一个附件"

	case errors.Is(err, service.ErrInvalidSubmissionFilename),
		errors.Is(err, service.ErrSubmissionFileOpen),
		errors.Is(err, service.ErrSubmissionFileRead),
		errors.Is(err, service.ErrSubmissionFileSizeMismatch):
		status = http.StatusBadRequest
		code = "invalid_submission_file"
		message = "提交附件无效"

	case errors.Is(err, service.ErrTooManySubmissionFiles),
		errors.Is(err, service.ErrSubmissionFileTooLarge),
		errors.Is(err, service.ErrSubmissionFilesTooLarge):
		status = http.StatusRequestEntityTooLarge
		code = "submission_files_too_large"
		message = "附件数量或大小超过限制"

	case errors.Is(err, service.ErrUnsupportedSubmissionFileType):
		status = http.StatusUnsupportedMediaType
		code = "unsupported_submission_file_type"
		message = "附件类型不受支持或与文件内容不一致"

	case errors.Is(err, service.ErrSubmissionForbidden),
		errors.Is(err, service.ErrUserDisabled),
		errors.Is(err, repository.ErrActiveEnrollmentRequired):
		status = http.StatusForbidden
		code = "submission_forbidden"
		message = "当前用户无权提交该作业"

	case errors.Is(err, repository.ErrUserNotFound):
		status = http.StatusNotFound
		code = "user_not_found"
		message = "用户不存在"

	case errors.Is(err, repository.ErrAssignmentNotFound):
		status = http.StatusNotFound
		code = "assignment_not_found"
		message = "作业不存在"

	case errors.Is(err, repository.ErrCourseNotFound):
		status = http.StatusNotFound
		code = "course_not_found"
		message = "课程不存在"

	case errors.Is(err, repository.ErrSubmissionVersionConflict):
		status = http.StatusConflict
		code = "submission_version_conflict"
		message = "提交版本已经发生变化，请刷新后重试"

	// 请求编号冲突可能和补偿清理失败组合出现：冲突是主错误，必须优先映射成
	// 409，不能因为同时带着清理失败就变成 500。清理失败只额外写内部日志。
	case errors.Is(err, repository.ErrSubmissionRequestConflict):
		status = http.StatusConflict
		code = "submission_request_conflict"
		message = "请求编号已用于其他提交内容，请使用新的请求编号重新提交"

	case errors.Is(err, service.ErrSubmissionFileChanged):
		status = http.StatusConflict
		code = "submission_file_changed"
		message = "附件在提交过程中发生变化，请重新选择文件后重试"

	case errors.Is(err, repository.ErrAssignmentNotOpenForSubmission):
		status = http.StatusConflict
		code = "assignment_not_open_for_submission"
		message = "作业当前不允许提交"

	case errors.Is(err, repository.ErrArchivedCourseSubmission):
		status = http.StatusConflict
		code = "archived_course_submission"
		message = "已归档课程不允许提交作业"

	case errors.Is(err, repository.ErrSubmissionDeadlinePassed):
		status = http.StatusConflict
		code = "submission_deadline_passed"
		message = "作业截止时间已过"

	case errors.Is(err, service.ErrSubmissionStorageUnavailable):
		status = http.StatusServiceUnavailable
		code = "submission_storage_unavailable"
		message = "附件存储暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrSubmissionSafetyUnavailable):
		status = http.StatusServiceUnavailable
		code = "submission_safety_unavailable"
		message = "提交安全检查暂时不可用，请稍后重试"

	// 提交结果不确定不是业务冲突：客户端必须用同一个请求编号重试，
	// 换新编号会绕过幂等记录，可能造成重复提交。
	case errors.Is(err, repository.ErrSubmissionCommitUncertain):
		status = http.StatusServiceUnavailable
		code = "submission_result_uncertain"
		message = "提交结果暂时无法确认，请使用相同请求编号重试"
	}

	if status == http.StatusInternalServerError ||
		errors.Is(err, service.ErrSubmissionCleanupFailed) ||
		errors.Is(err, repository.ErrSubmissionCommitUncertain) ||
		errors.Is(err, service.ErrSubmissionSafetyUnavailable) {
		h.writeSubmissionFailureLog(userID, assignmentID, code, err)
	}

	c.JSON(status, errorResponse{Code: code, Message: message})
}

// writeSubmissionFailureLog 记录提交失败的内部日志。
//
// 只记录稳定字段：已识别的错误可能和补偿清理失败组合出现，而清理失败的底层文本、
// 存储错误文本都可能带对象键、连接串或请求指纹，原始组合错误不能直接进日志。
// 未识别且不含清理失败的错误保留原有记录方式，便于排查没有专属错误码的故障。
func (h *SubmissionHandler) writeSubmissionFailureLog(
	userID string,
	assignmentID string,
	code string,
	err error,
) {
	cleanupFailed := errors.Is(err, service.ErrSubmissionCleanupFailed)
	fields := []zap.Field{
		zap.String("user_id", userID),
		zap.String("assignment_id", assignmentID),
		zap.String("error_code", code),
		zap.Bool("cleanup_failed", cleanupFailed),
	}
	if code == "internal_error" && !cleanupFailed {
		fields = append(fields, zap.Error(err))
	}

	h.logger.Error("submit assignment failed", fields...)
}

func (h *SubmissionHandler) writeStudentSubmissionHistoryError(
	c *gin.Context,
	userID string,
	assignmentID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, service.ErrInvalidAssignmentID):
		status = http.StatusBadRequest
		code = "invalid_assignment_id"
		message = "作业编号格式无效"

	case errors.Is(err, service.ErrInvalidAssignmentPagination):
		status = http.StatusBadRequest
		code = "invalid_pagination"
		message = "limit 必须为 1 到 100，offset 不能小于 0"

	case errors.Is(err, service.ErrInvalidGradeVersion):
		status = http.StatusBadRequest
		code = "invalid_grade_version"
		message = "评分版本必须为正整数"

	case errors.Is(err, service.ErrInvalidSubmissionScore),
		errors.Is(err, service.ErrSubmissionScoreRequired),
		errors.Is(err, service.ErrSubmissionScoreExceedsMax),
		errors.Is(err, service.ErrSubmissionScoreNotAllowed),
		errors.Is(err, service.ErrInvalidSubmissionFeedback),
		errors.Is(err, service.ErrEmptySubmissionGrade):
		status = http.StatusBadRequest
		code = "invalid_submission_grade"
		message = "分数或评语不符合当前作业的评分规则"

	case errors.Is(err, service.ErrUserDisabled),
		errors.Is(err, service.ErrSubmissionForbidden):
		status = http.StatusForbidden
		code = "submission_history_forbidden"
		message = "当前用户无权查看学生提交历史"

	case errors.Is(err, repository.ErrUserNotFound):
		status = http.StatusNotFound
		code = "user_not_found"
		message = "用户不存在"

	case errors.Is(err, repository.ErrSubmissionNotFound):
		status = http.StatusNotFound
		code = "submission_not_found"
		message = "还没有该作业的提交记录"
	}

	if status == http.StatusInternalServerError {
		h.logger.Error(
			"get student submission history failed",
			zap.String("user_id", userID),
			zap.String("assignment_id", assignmentID),
			zap.Error(err),
		)
	}

	c.JSON(status, errorResponse{Code: code, Message: message})
}

func (h *SubmissionHandler) writeManagedSubmissionError(
	c *gin.Context,
	userID string,
	resourceID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, service.ErrInvalidAssignmentID):
		status = http.StatusBadRequest
		code = "invalid_assignment_id"
		message = "作业编号格式无效"

	case errors.Is(err, service.ErrInvalidSubmissionID):
		status = http.StatusBadRequest
		code = "invalid_submission_id"
		message = "逻辑提交编号格式无效"

	case errors.Is(err, service.ErrInvalidSubmissionAttemptID):
		status = http.StatusBadRequest
		code = "invalid_submission_attempt_id"
		message = "提交次数编号格式无效"

	case errors.Is(err, service.ErrInvalidSubmissionAttachmentID):
		status = http.StatusBadRequest
		code = "invalid_submission_attachment_id"
		message = "附件编号格式无效"

	case errors.Is(err, service.ErrInvalidAssignmentPagination):
		status = http.StatusBadRequest
		code = "invalid_pagination"
		message = "limit 必须为 1 到 100，offset 不能小于 0"

	case errors.Is(err, service.ErrUserDisabled),
		errors.Is(err, service.ErrSubmissionManagementForbidden):
		status = http.StatusForbidden
		code = "submission_management_forbidden"
		message = "当前用户无权管理这些提交"

	case errors.Is(err, service.ErrSubmissionAttachmentDownloadForbidden):
		status = http.StatusForbidden
		code = "submission_attachment_download_forbidden"
		message = "当前用户无权下载该附件"

	case errors.Is(err, repository.ErrUserNotFound):
		status = http.StatusNotFound
		code = "user_not_found"
		message = "用户不存在"

	case errors.Is(err, repository.ErrAssignmentNotFound):
		status = http.StatusNotFound
		code = "assignment_not_found"
		message = "作业不存在"

	case errors.Is(err, repository.ErrCourseNotFound):
		status = http.StatusNotFound
		code = "course_not_found"
		message = "课程不存在"

	case errors.Is(err, repository.ErrSubmissionNotFound):
		status = http.StatusNotFound
		code = "submission_not_found"
		message = "逻辑提交不存在"

	case errors.Is(err, repository.ErrSubmissionAttemptNotFound):
		status = http.StatusNotFound
		code = "submission_attempt_not_found"
		message = "提交次数不存在"

	case errors.Is(err, repository.ErrSubmissionAttachmentNotFound):
		status = http.StatusNotFound
		code = "submission_attachment_not_found"
		message = "附件不存在"

	case errors.Is(err, repository.ErrSubmissionGradeConflict),
		errors.Is(err, service.ErrSubmissionAttemptNotLatest):
		status = http.StatusConflict
		code = "submission_grade_conflict"
		message = "提交次数或评分版本已经发生变化"

	case errors.Is(err, service.ErrAssignmentNotGradable):
		status = http.StatusConflict
		code = "assignment_not_gradable"
		message = "作业当前状态不允许评分"

	case errors.Is(err, service.ErrArchivedCourseGrading):
		status = http.StatusConflict
		code = "archived_course_grading"
		message = "已归档课程不允许评分"

	case errors.Is(err, repository.ErrGradePublicationConflict):
		status = http.StatusConflict
		code = "grade_publication_conflict"
		message = "作业或课程状态已经变化，成绩未发布"

	case errors.Is(err, service.ErrSubmissionStorageUnavailable):
		status = http.StatusServiceUnavailable
		code = "submission_storage_unavailable"
		message = "附件存储暂时不可用，请稍后重试"

	case errors.Is(err, service.ErrSubmissionAttachmentObjectMissing):
		status = http.StatusInternalServerError
		code = "submission_attachment_inconsistent"
		message = "附件数据暂时不可用"
	}

	if status == http.StatusInternalServerError {
		h.logger.Error(
			"managed submission query failed",
			zap.String("user_id", userID),
			zap.String("resource_id", resourceID),
			zap.Error(err),
		)
	}

	c.JSON(status, errorResponse{Code: code, Message: message})
}

func newSubmissionResponse(
	result *repository.SubmissionRequestResult,
) submissionResponse {
	attachments := make(
		[]submissionAttachmentResponse,
		0,
		len(result.Attachments),
	)
	for i := range result.Attachments {
		attachments = append(
			attachments,
			newSubmissionAttachmentResponse(&result.Attachments[i]),
		)
	}

	// 只挑公开字段：整个 Request 模型里含请求指纹，不能直接嵌入响应。
	return submissionResponse{
		ID:                  result.Submission.ID,
		AssignmentID:        result.Submission.AssignmentID,
		StudentID:           result.Submission.StudentID,
		RequestID:           result.Request.RequestID,
		Replayed:            result.Replayed,
		LatestAttemptNumber: result.Submission.LatestAttemptNumber,
		Version:             result.Submission.Version,
		Attempt: submissionAttemptResponse{
			ID:            result.Attempt.ID,
			SubmissionID:  result.Attempt.SubmissionID,
			AttemptNumber: result.Attempt.AttemptNumber,
			Content:       result.Attempt.Content,
			Status:        result.Attempt.Status,
			SubmittedAt:   result.Attempt.SubmittedAt,
			Version:       result.Attempt.Version,
			Attachments:   attachments,
			CreatedAt:     result.Attempt.CreatedAt,
			UpdatedAt:     result.Attempt.UpdatedAt,
		},
		CreatedAt: result.Submission.CreatedAt,
		UpdatedAt: result.Submission.UpdatedAt,
	}
}

func newSubmissionAttachmentResponse(
	attachment *model.SubmissionAttachment,
) submissionAttachmentResponse {
	return submissionAttachmentResponse{
		ID:               attachment.ID,
		AttemptID:        attachment.AttemptID,
		OriginalFilename: attachment.OriginalFilename,
		ContentType:      attachment.ContentType,
		SizeBytes:        attachment.SizeBytes,
		SHA256:           attachment.SHA256,
		CreatedAt:        attachment.CreatedAt,
	}
}

func newStudentSubmissionHistoryResponse(
	history *service.StudentSubmissionHistory,
) studentSubmissionHistoryResponse {
	attempts := make(
		[]studentSubmissionAttemptResponse,
		0,
		len(history.Attempts),
	)
	for _, attempt := range history.Attempts {
		attachments := make(
			[]submissionAttachmentResponse,
			0,
			len(attempt.Attachments),
		)
		for _, attachment := range attempt.Attachments {
			attachments = append(
				attachments,
				submissionAttachmentResponse{
					ID:               attachment.ID,
					AttemptID:        attachment.AttemptID,
					OriginalFilename: attachment.OriginalFilename,
					ContentType:      attachment.ContentType,
					SizeBytes:        attachment.SizeBytes,
					SHA256:           attachment.SHA256,
					CreatedAt:        attachment.CreatedAt,
				},
			)
		}

		attempts = append(
			attempts,
			studentSubmissionAttemptResponse{
				ID:               attempt.ID,
				SubmissionID:     attempt.SubmissionID,
				AttemptNumber:    attempt.AttemptNumber,
				Content:          attempt.Content,
				Status:           attempt.Status,
				SubmittedAt:      attempt.SubmittedAt,
				Score:            attempt.Score,
				Feedback:         attempt.Feedback,
				GradedAt:         attempt.GradedAt,
				GradePublishedAt: attempt.GradePublishedAt,
				Version:          attempt.Version,
				Attachments:      attachments,
				CreatedAt:        attempt.CreatedAt,
				UpdatedAt:        attempt.UpdatedAt,
			},
		)
	}

	return studentSubmissionHistoryResponse{
		ID:                  history.Submission.ID,
		AssignmentID:        history.Submission.AssignmentID,
		StudentID:           history.Submission.StudentID,
		LatestAttemptNumber: history.Submission.LatestAttemptNumber,
		Version:             history.Submission.Version,
		Attempts:            attempts,
		Limit:               history.Limit,
		Offset:              history.Offset,
		Total:               history.Total,
		HasMore:             history.HasMore,
		CreatedAt:           history.Submission.CreatedAt,
		UpdatedAt:           history.Submission.UpdatedAt,
	}
}

func newManagedSubmissionListItemResponses(
	items []service.ManagedSubmissionListItem,
) []managedSubmissionListItemResponse {
	responses := make([]managedSubmissionListItemResponse, 0, len(items))
	for _, item := range items {
		responses = append(
			responses,
			managedSubmissionListItemResponse{
				SubmissionID:        item.SubmissionID,
				StudentID:           item.StudentID,
				StudentUsername:     item.StudentUsername,
				SubmissionVersion:   item.SubmissionVersion,
				LatestAttemptNumber: item.LatestAttemptNumber,
				LatestAttemptID:     item.LatestAttemptID,
				LatestSubmittedAt:   item.LatestSubmittedAt,
				LatestAttemptStatus: item.LatestAttemptStatus,
				Score:               item.Score,
				GradePublished:      item.GradePublished,
				AttachmentCount:     item.AttachmentCount,
			},
		)
	}

	return responses
}

func newManagedSubmissionHistoryResponse(
	history *service.ManagedSubmissionHistoryView,
) managedSubmissionHistoryResponse {
	return managedSubmissionHistoryResponse{
		ID:                  history.Submission.ID,
		AssignmentID:        history.Submission.AssignmentID,
		StudentID:           history.Submission.StudentID,
		LatestAttemptNumber: history.Submission.LatestAttemptNumber,
		Version:             history.Submission.Version,
		Attempts:            newManagedSubmissionAttemptResponses(history.Attempts),
		Limit:               history.Limit,
		Offset:              history.Offset,
		Total:               history.Total,
		HasMore:             history.HasMore,
		CreatedAt:           history.Submission.CreatedAt,
		UpdatedAt:           history.Submission.UpdatedAt,
	}
}

func newManagedSubmissionAttemptDetailResponse(
	detail *service.ManagedSubmissionAttemptDetailView,
) managedSubmissionAttemptDetailResponse {
	return managedSubmissionAttemptDetailResponse{
		Submission: submissionIdentityResponse{
			ID:                  detail.Submission.ID,
			AssignmentID:        detail.Submission.AssignmentID,
			StudentID:           detail.Submission.StudentID,
			LatestAttemptNumber: detail.Submission.LatestAttemptNumber,
			Version:             detail.Submission.Version,
		},
		Attempt: newManagedSubmissionAttemptResponse(detail.Attempt),
	}
}

func newManagedSubmissionAttemptResponses(
	attempts []service.ManagedSubmissionAttemptView,
) []managedSubmissionAttemptResponse {
	responses := make([]managedSubmissionAttemptResponse, 0, len(attempts))
	for _, attempt := range attempts {
		responses = append(
			responses,
			newManagedSubmissionAttemptResponse(attempt),
		)
	}

	return responses
}

func newManagedSubmissionAttemptResponse(
	attempt service.ManagedSubmissionAttemptView,
) managedSubmissionAttemptResponse {
	attachments := make(
		[]submissionAttachmentResponse,
		0,
		len(attempt.Attachments),
	)
	for _, attachment := range attempt.Attachments {
		attachments = append(
			attachments,
			submissionAttachmentResponse{
				ID:               attachment.ID,
				AttemptID:        attachment.AttemptID,
				OriginalFilename: attachment.OriginalFilename,
				ContentType:      attachment.ContentType,
				SizeBytes:        attachment.SizeBytes,
				SHA256:           attachment.SHA256,
				CreatedAt:        attachment.CreatedAt,
			},
		)
	}

	return managedSubmissionAttemptResponse{
		ID:               attempt.ID,
		SubmissionID:     attempt.SubmissionID,
		AttemptNumber:    attempt.AttemptNumber,
		Content:          attempt.Content,
		Status:           attempt.Status,
		SubmittedAt:      attempt.SubmittedAt,
		Score:            attempt.Score,
		Feedback:         attempt.Feedback,
		GradedBy:         attempt.GradedBy,
		GradedAt:         attempt.GradedAt,
		GradePublishedAt: attempt.GradePublishedAt,
		Version:          attempt.Version,
		Attachments:      attachments,
		CreatedAt:        attempt.CreatedAt,
		UpdatedAt:        attempt.UpdatedAt,
	}
}
