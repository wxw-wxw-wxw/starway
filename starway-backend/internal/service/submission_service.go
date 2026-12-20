package service

import (
	"bufio"           // 查看文件头后继续复用同一数据流。
	"bytes"           // 精确比较请求指纹的 32 字节内容。
	"context"         // 传递业务请求的取消信号，并创建补偿清理上下文。
	"crypto/rand"     // 生成不可预测的对象存储键。
	"crypto/sha256"   // 计算附件内容的 SHA-256 摘要。
	"encoding/binary" // 以固定宽度大端字节序编码请求指纹的整数字段。
	"encoding/hex"    // 将随机值和摘要转换为小写十六进制字符串。
	"errors"          // 定义、组合和识别业务错误。
	"fmt"             // 包装补偿清理错误并保留原始错误类型。
	"hash"            // 在流式读取过程中累计附件摘要和字节数。
	"io"              // 定义文件打开结果和随机数据源。
	"math"            // 限制 PostgreSQL INTEGER 版本递增范围。
	"math/big"        // 使用有理数精确比较分数和作业满分。
	"mime"            // 解析客户端声明的内容类型。
	"net/http"        // 根据文件头识别实际内容类型。
	"net/url"         // 校验预签名下载地址只能使用 HTTP 或 HTTPS。
	"path"            // 读取并校验附件扩展名。
	"strings"         // 清理正文、文件名和内容类型。
	"time"            // 获取可注入时间并限制补偿清理时长。
	"unicode"         // 拒绝文件名中的控制字符。
	"unicode/utf8"    // 按字符而不是字节校验文本和文件名长度。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户、课程、作业和提交模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用原子提交仓储并保留仓储冲突错误。
	"github.com/wxw-wxw-wxw/starway/internal/storage"    // 通过抽象接口流式保存附件对象。
)

const (
	MaxSubmissionContentLength = 100000

	MaxSubmissionFileCount = 5

	MaxSubmissionFileSize int64 = 20 * 1024 * 1024

	MaxSubmissionTotalFileSize int64 = 100 * 1024 * 1024

	submissionFileHeaderSize int64 = 512

	submissionCleanupTimeout = 10 * time.Second

	// submissionFingerprintDomain 是请求指纹的固定域标识，末尾带版本号：
	// 编码布局一旦变更必须同时改版本号，新旧指纹不会互相比较成功。
	submissionFingerprintDomain = "starway-assignment-submission-fingerprint:v1"
)

var (
	ErrInvalidSubmissionVersion = errors.New("invalid submission version")

	ErrSubmissionForbidden = errors.New("submission forbidden")

	ErrInvalidSubmissionContent = errors.New("invalid submission content")

	ErrEmptySubmission = errors.New("empty submission")

	ErrTooManySubmissionFiles = errors.New("too many submission files")

	ErrSubmissionFileTooLarge = errors.New("submission file too large")

	ErrSubmissionFilesTooLarge = errors.New("submission files too large")

	ErrInvalidSubmissionFilename = errors.New("invalid submission filename")

	ErrUnsupportedSubmissionFileType = errors.New("unsupported submission file type")

	ErrSubmissionFileOpen = errors.New("submission file open failed")

	ErrSubmissionFileRead = errors.New("submission file read failed")

	ErrSubmissionFileSizeMismatch = errors.New("submission file size mismatch")

	ErrSubmissionStorageUnavailable = errors.New("submission storage unavailable")

	ErrSubmissionCleanupFailed = errors.New("submission cleanup failed")

	// ErrInvalidSubmissionRequestID 表示请求编号为空或只包含空白字符。
	ErrInvalidSubmissionRequestID = errors.New("invalid submission request ID")

	// ErrSubmissionSafetyUnavailable 表示带附件的提交缺少安全清理依赖，
	// 也就是提交安全依赖不可用：无法在上传失败后按引用检查安全删除对象。
	ErrSubmissionSafetyUnavailable = errors.New(
		"submission safety dependency unavailable",
	)

	// ErrSubmissionFileChanged 表示附件在预检读取与上传读取之间被改写。
	ErrSubmissionFileChanged = errors.New("submission file changed")

	// errSubmissionFingerprintEncode 表示指纹编码写入失败，正常路径不会出现。
	errSubmissionFingerprintEncode = errors.New(
		"submission fingerprint encode failed",
	)

	ErrSubmissionManagementForbidden = errors.New(
		"submission management forbidden",
	)

	ErrInvalidSubmissionID = errors.New("invalid submission ID")

	ErrInvalidSubmissionAttemptID = errors.New(
		"invalid submission attempt ID",
	)

	ErrInvalidGradeVersion = errors.New("invalid grade version")

	ErrInvalidSubmissionScore = errors.New("invalid submission score")

	ErrSubmissionScoreRequired = errors.New("submission score required")

	ErrSubmissionScoreExceedsMax = errors.New(
		"submission score exceeds maximum",
	)

	ErrSubmissionScoreNotAllowed = errors.New(
		"submission score not allowed",
	)

	ErrInvalidSubmissionFeedback = errors.New(
		"invalid submission feedback",
	)

	ErrEmptySubmissionGrade = errors.New("empty submission grade")

	ErrSubmissionAttemptNotLatest = errors.New(
		"submission attempt is not latest",
	)

	ErrAssignmentNotGradable = errors.New("assignment is not gradable")

	ErrArchivedCourseGrading = errors.New("archived course cannot be graded")

	ErrInvalidSubmissionAttachmentID = errors.New(
		"invalid submission attachment ID",
	)

	ErrSubmissionAttachmentDownloadForbidden = errors.New(
		"submission attachment download forbidden",
	)

	ErrSubmissionAttachmentObjectMissing = errors.New(
		"submission attachment object missing",
	)

	ErrInvalidPresignedDownloadURL = errors.New(
		"invalid presigned download URL",
	)
)

// SubmissionFileInput 表示一个与 HTTP 框架无关的待上传文件。
type SubmissionFileInput struct {
	OriginalFilename string

	DeclaredContentType string

	SizeBytes int64

	Open func() (io.ReadCloser, error)
}

// SubmitAssignmentInput 表示学生提交作业时提供的数据。
type SubmitAssignmentInput struct {
	ExpectedSubmissionVersion int

	Content *string

	Files []SubmissionFileInput
}

// SubmitAssignmentIdempotentInput 表示带客户端请求编号的一次提交。
// 除请求编号外的字段与普通提交入口完全一致。
type SubmitAssignmentIdempotentInput struct {
	// RequestID 是客户端为这一次提交生成的请求编号，也是幂等的唯一依据。
	RequestID string

	ExpectedSubmissionVersion int

	Content *string

	Files []SubmissionFileInput
}

// GradeSubmissionAttemptInput 使用 Provided 字段区分未提供、null 和具体值。
type GradeSubmissionAttemptInput struct {
	ExpectedVersion int

	ScoreProvided bool

	Score *string

	FeedbackProvided bool

	Feedback *string
}

// AuthorizedAttachmentDownload 是完成授权后的短期下载跳转信息。
type AuthorizedAttachmentDownload struct {
	URL string
}

// SubmissionAttachmentView 是不会暴露对象键的附件安全元数据。
type SubmissionAttachmentView struct {
	ID string

	AttemptID string

	OriginalFilename string

	ContentType string

	SizeBytes int64

	SHA256 string

	CreatedAt time.Time
}

// StudentSubmissionAttemptView 表示已经按学生成绩可见性规则脱敏的一次提交。
type StudentSubmissionAttemptView struct {
	ID string

	SubmissionID string

	AttemptNumber int

	Content *string

	Status string

	SubmittedAt time.Time

	Score *string

	Feedback *string

	GradedAt *time.Time

	GradePublishedAt *time.Time

	Version int

	Attachments []SubmissionAttachmentView

	CreatedAt time.Time

	UpdatedAt time.Time
}

// StudentSubmissionHistory 表示学生本人可见的逻辑提交和全部分页历史。
type StudentSubmissionHistory struct {
	Submission model.AssignmentSubmission

	Attempts []StudentSubmissionAttemptView

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// ManagedSubmissionListItem 是教师提交列表中的最新提交摘要。
type ManagedSubmissionListItem struct {
	SubmissionID string

	StudentID string

	StudentUsername string

	SubmissionVersion int

	LatestAttemptNumber int

	LatestAttemptID string

	LatestSubmittedAt time.Time

	LatestAttemptStatus string

	Score *string

	GradePublished bool

	AttachmentCount int
}

// ManagedSubmissionListPage 是教师作业提交列表及其分页元数据。
type ManagedSubmissionListPage struct {
	Items []ManagedSubmissionListItem

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// ManagedSubmissionAttemptView 是不含对象键的管理端提交次数视图。
type ManagedSubmissionAttemptView struct {
	ID string

	SubmissionID string

	AttemptNumber int

	Content *string

	Status string

	SubmittedAt time.Time

	Score *string

	Feedback *string

	GradedBy *string

	GradedAt *time.Time

	GradePublishedAt *time.Time

	Version int

	Attachments []SubmissionAttachmentView

	CreatedAt time.Time

	UpdatedAt time.Time
}

// ManagedSubmissionHistoryView 是教师或管理员可见的逻辑提交历史。
type ManagedSubmissionHistoryView struct {
	Submission model.AssignmentSubmission

	Attempts []ManagedSubmissionAttemptView

	Limit int

	Offset int

	Total int64

	HasMore bool
}

// ManagedSubmissionAttemptDetailView 是教师或管理员可见的单次提交详情。
type ManagedSubmissionAttemptDetailView struct {
	Submission model.AssignmentSubmission

	Attempt ManagedSubmissionAttemptView
}

type SubmissionUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

type SubmissionAssignmentReader interface {
	GetByID(
		ctx context.Context,
		assignmentID string,
	) (*model.Assignment, error)
}

type SubmissionCourseReader interface {
	GetByID(
		ctx context.Context,
		courseID string,
	) (*model.Course, error)
}

type SubmissionEnrollmentChecker interface {
	HasActiveEnrollment(
		ctx context.Context,
		courseID string,
		studentID string,
	) (bool, error)
}

type SubmissionAttachmentAccessReader interface {
	GetWithAccessByID(
		ctx context.Context,
		attachmentID string,
	) (*repository.SubmissionAttachmentAccess, error)
}

// SubmissionDownloadDependencies 是附件下载与安全清理功能的可选启动依赖。
//
// AttachmentReferenceReader 用于上传补偿前的附件引用检查：只有确认对象没有被
// 任何提交附件引用时才允许删除。纯文本提交不产生对象键，因此可以为空；
// 带附件的提交在缺失这个依赖时会以安全依赖不可用的错误提前失败。
type SubmissionDownloadDependencies struct {
	AttachmentReader SubmissionAttachmentAccessReader

	AttachmentReferenceReader SubmissionAttachmentReferenceReader

	DownloadTTL time.Duration
}

type SubmissionRepository interface {
	CreateAttempt(
		ctx context.Context,
		input repository.CreateSubmissionAttemptInput,
	) (*repository.CreatedSubmissionAttempt, error)

	CreateAttemptIdempotent(
		ctx context.Context,
		input repository.CreateIdempotentSubmissionAttemptInput,
	) (*repository.SubmissionRequestResult, error)

	GetRequestResult(
		ctx context.Context,
		assignmentID string,
		studentID string,
		requestID string,
	) (*repository.SubmissionRequestResult, error)

	GetStudentHistory(
		ctx context.Context,
		assignmentID string,
		studentID string,
		limit int,
		offset int,
	) (*repository.StudentSubmissionHistory, error)

	ListByAssignment(
		ctx context.Context,
		assignmentID string,
		limit int,
		offset int,
	) (*repository.AssignmentSubmissionListPage, error)

	GetManagedHistory(
		ctx context.Context,
		submissionID string,
		limit int,
		offset int,
	) (*repository.ManagedSubmissionHistory, error)

	GetManagedAttemptDetail(
		ctx context.Context,
		attemptID string,
	) (*repository.ManagedSubmissionAttemptDetail, error)

	GradeAttempt(
		ctx context.Context,
		input repository.GradeSubmissionAttemptInput,
	) (*model.AssignmentSubmissionAttempt, error)

	PublishGrades(
		ctx context.Context,
		assignmentID string,
		publishedAt time.Time,
	) (int64, error)
}

// SubmissionService 负责提交校验、附件上传和失败补偿。
type SubmissionService struct {
	userReader SubmissionUserReader

	assignmentReader SubmissionAssignmentReader

	courseReader SubmissionCourseReader

	enrollmentChecker SubmissionEnrollmentChecker

	submissionRepository SubmissionRepository

	objectStorage storage.ObjectStorage

	attachmentReader SubmissionAttachmentAccessReader

	attachmentReferenceReader SubmissionAttachmentReferenceReader

	downloadTTL time.Duration

	now func() time.Time

	randomReader io.Reader
}

// NewSubmissionService 创建学生提交业务服务。
func NewSubmissionService(
	userReader SubmissionUserReader,
	assignmentReader SubmissionAssignmentReader,
	courseReader SubmissionCourseReader,
	enrollmentChecker SubmissionEnrollmentChecker,
	submissionRepository SubmissionRepository,
	objectStorage storage.ObjectStorage,
	downloadDependencies ...SubmissionDownloadDependencies,
) *SubmissionService {
	result := &SubmissionService{
		userReader:           userReader,
		assignmentReader:     assignmentReader,
		courseReader:         courseReader,
		enrollmentChecker:    enrollmentChecker,
		submissionRepository: submissionRepository,
		objectStorage:        objectStorage,
		now:                  time.Now,
		randomReader:         rand.Reader,
	}
	if len(downloadDependencies) > 0 {
		result.attachmentReader = downloadDependencies[0].AttachmentReader
		result.attachmentReferenceReader =
			downloadDependencies[0].AttachmentReferenceReader
		result.downloadTTL = downloadDependencies[0].DownloadTTL
	}

	return result
}

// SubmitAssignment 检查学生和作业状态，上传附件并原子创建一次提交。
func (s *SubmissionService) SubmitAssignment(
	ctx context.Context,
	userID string,
	assignmentID string,
	input SubmitAssignmentInput,
) (*repository.CreatedSubmissionAttempt, error) {
	if !isValidAssignmentID(assignmentID) {
		return nil, ErrInvalidAssignmentID
	}
	if input.ExpectedSubmissionVersion < 0 ||
		input.ExpectedSubmissionVersion >= math.MaxInt32 {
		return nil, ErrInvalidSubmissionVersion
	}

	user, err := s.userReader.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent {
		return nil, ErrSubmissionForbidden
	}

	assignment, err := s.assignmentReader.GetByID(ctx, assignmentID)
	if err != nil {
		return nil, err
	}
	if assignment.Status != model.AssignmentStatusPublished {
		return nil, repository.ErrAssignmentNotOpenForSubmission
	}

	course, err := s.courseReader.GetByID(ctx, assignment.CourseID)
	if err != nil {
		return nil, err
	}
	if course.Status == model.CourseStatusArchived {
		return nil, repository.ErrArchivedCourseSubmission
	}

	hasEnrollment, err := s.enrollmentChecker.HasActiveEnrollment(
		ctx,
		course.ID,
		user.ID,
	)
	if err != nil {
		return nil, err
	}
	if !hasEnrollment {
		return nil, repository.ErrActiveEnrollmentRequired
	}

	submittedAt := s.now().UTC()
	if assignment.DueAt != nil && submittedAt.After(*assignment.DueAt) {
		return nil, repository.ErrSubmissionDeadlinePassed
	}

	content, err := normalizeSubmissionContent(input.Content)
	if err != nil {
		return nil, err
	}
	if err := validateSubmissionFiles(input.Files); err != nil {
		return nil, err
	}
	if content == nil && len(input.Files) == 0 {
		return nil, ErrEmptySubmission
	}

	attachments, uploadedKeys, err := s.uploadSubmissionFiles(
		ctx,
		assignment.ID,
		user.ID,
		input.Files,
	)
	if err != nil {
		return nil, err
	}

	created, err := s.submissionRepository.CreateAttempt(
		ctx,
		repository.CreateSubmissionAttemptInput{
			AssignmentID:              assignment.ID,
			StudentID:                 user.ID,
			ExpectedSubmissionVersion: input.ExpectedSubmissionVersion,
			Content:                   content,
			SubmittedAt:               submittedAt,
			Attachments:               attachments,
		},
	)
	if err != nil {
		return nil, s.withUploadCleanup(ctx, uploadedKeys, err)
	}

	return created, nil
}

// SubmitAssignmentIdempotent 按客户端请求编号提交作业，并对附件对象做安全补偿。
//
// 与 SubmitAssignment 的差别只有幂等与安全清理，校验顺序按下面的固定次序执行：
// 先校验作业编号、请求编号和期望版本，再确认有效学生、作业、课程与选课关系，
// 然后规范化正文与附件元数据、完整读取并摘取全部附件，接着计算请求指纹，
// 最后才查询请求编号。因此同编号同指纹的重放在读取文件之后、上传之前短路返回
// 原结果：不生成对象键、不上传、不创建提交，也不会被截止时间、作业状态、
// 归档课程或过期版本挡住；新请求才继续检查提交窗口并上传。
func (s *SubmissionService) SubmitAssignmentIdempotent(
	ctx context.Context,
	userID string,
	assignmentID string,
	input SubmitAssignmentIdempotentInput,
) (*repository.SubmissionRequestResult, error) {
	if !isValidAssignmentID(assignmentID) {
		return nil, ErrInvalidAssignmentID
	}
	if err := validateSubmissionRequestID(input.RequestID); err != nil {
		return nil, err
	}
	if input.ExpectedSubmissionVersion < 0 ||
		input.ExpectedSubmissionVersion >= math.MaxInt32 {
		return nil, ErrInvalidSubmissionVersion
	}

	user, err := s.userReader.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent {
		return nil, ErrSubmissionForbidden
	}

	assignment, err := s.assignmentReader.GetByID(ctx, assignmentID)
	if err != nil {
		return nil, err
	}

	course, err := s.courseReader.GetByID(ctx, assignment.CourseID)
	if err != nil {
		return nil, err
	}

	hasEnrollment, err := s.enrollmentChecker.HasActiveEnrollment(
		ctx,
		course.ID,
		user.ID,
	)
	if err != nil {
		return nil, err
	}
	if !hasEnrollment {
		return nil, repository.ErrActiveEnrollmentRequired
	}

	// 带附件的提交稍后可能需要按引用检查清理对象。缺依赖时必须在打开第一个文件、
	// 生成对象键和上传之前失败，否则会留下无法安全补偿的对象。
	// 纯文本提交不产生对象键，因此不要求这个依赖。
	if len(input.Files) > 0 && s.attachmentReferenceReader == nil {
		return nil, ErrSubmissionSafetyUnavailable
	}

	content, err := normalizeSubmissionContent(input.Content)
	if err != nil {
		return nil, err
	}
	if err := validateSubmissionFiles(input.Files); err != nil {
		return nil, err
	}
	if content == nil && len(input.Files) == 0 {
		return nil, ErrEmptySubmission
	}

	// 第一阶段：只读本地文件并算摘要，不生成对象键、不访问对象存储、不查请求编号。
	prepared, err := prepareSubmissionFiles(input.Files)
	if err != nil {
		return nil, err
	}

	fingerprint, err := submissionRequestFingerprint(
		assignment.ID,
		content,
		input.ExpectedSubmissionVersion,
		prepared,
	)
	if err != nil {
		return nil, err
	}

	existing, err := s.submissionRepository.GetRequestResult(
		ctx,
		assignment.ID,
		user.ID,
		input.RequestID,
	)
	switch {
	case err == nil:
		if !bytes.Equal(
			existing.Request.RequestFingerprint,
			fingerprint,
		) {
			// 同编号不同指纹：上传之前就冲突，本轮没有任何对象需要清理。
			return nil, repository.ErrSubmissionRequestConflict
		}

		return existing, nil

	case !errors.Is(err, repository.ErrSubmissionRequestNotFound):
		// 预检查询失败时不上传、不写库，也不谎报重放。
		return nil, err
	}

	// 只有确认是新请求才检查提交窗口：重放不能被截止、关闭或归档挡住。
	submittedAt := s.now().UTC()
	if assignment.Status != model.AssignmentStatusPublished {
		return nil, repository.ErrAssignmentNotOpenForSubmission
	}
	if course.Status == model.CourseStatusArchived {
		return nil, repository.ErrArchivedCourseSubmission
	}
	if assignment.DueAt != nil && submittedAt.After(*assignment.DueAt) {
		return nil, repository.ErrSubmissionDeadlinePassed
	}

	attachments, uploadedKeys, err := s.uploadPreparedSubmissionFiles(
		ctx,
		assignment.ID,
		user.ID,
		prepared,
	)
	if err != nil {
		return nil, err
	}

	result, err := s.submissionRepository.CreateAttemptIdempotent(
		ctx,
		repository.CreateIdempotentSubmissionAttemptInput{
			CreateSubmissionAttemptInput: repository.CreateSubmissionAttemptInput{
				AssignmentID:              assignment.ID,
				StudentID:                 user.ID,
				ExpectedSubmissionVersion: input.ExpectedSubmissionVersion,
				Content:                   content,
				SubmittedAt:               submittedAt,
				Attachments:               attachments,
			},
			RequestID:          input.RequestID,
			RequestFingerprint: fingerprint,
		},
	)
	if err != nil {
		// 提交结果不确定时绝不能立即删除对象：数据库可能已经提交成功，
		// 这些对象正是赢家提交引用的附件，删掉就会毁掉一次已经成功的提交。
		// 保留对象交给孤儿对象清理按宽限期处理。
		if errors.Is(err, repository.ErrSubmissionCommitUncertain) {
			return nil, err
		}

		return nil, s.withSubmissionReferenceCleanup(ctx, uploadedKeys, err)
	}

	if result.Replayed {
		// 并发落败：赢家已经落库并引用它自己的对象，本轮对象没有被任何提交引用。
		// 这里只做尽力而为的清理：清理失败只保留对象，不能影响已经确认的结果。
		_ = s.withSubmissionReferenceCleanup(ctx, uploadedKeys, nil)

		return result, nil
	}

	return result, nil
}

// GetMySubmissionHistory 返回学生本人的提交历史，并在业务层隐藏未发布成绩。
func (s *SubmissionService) GetMySubmissionHistory(
	ctx context.Context,
	userID string,
	assignmentID string,
	limit int,
	offset int,
) (*StudentSubmissionHistory, error) {
	if !isValidAssignmentID(assignmentID) {
		return nil, ErrInvalidAssignmentID
	}

	limit, offset, err := normalizeAssignmentPagination(limit, offset)
	if err != nil {
		return nil, err
	}

	user, err := s.userReader.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent {
		return nil, ErrSubmissionForbidden
	}

	history, err := s.submissionRepository.GetStudentHistory(
		ctx,
		assignmentID,
		user.ID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	attempts := make(
		[]StudentSubmissionAttemptView,
		0,
		len(history.Attempts),
	)
	for _, historyAttempt := range history.Attempts {
		attempt := historyAttempt.Attempt
		view := StudentSubmissionAttemptView{
			ID:            attempt.ID,
			SubmissionID:  attempt.SubmissionID,
			AttemptNumber: attempt.AttemptNumber,
			Content:       attempt.Content,
			Status:        model.SubmissionAttemptStatusSubmitted,
			SubmittedAt:   attempt.SubmittedAt,
			Version:       attempt.Version,
			Attachments:   newSubmissionAttachmentViews(historyAttempt.Attachments),
			CreatedAt:     attempt.CreatedAt,
			UpdatedAt:     attempt.UpdatedAt,
		}

		if attempt.GradePublishedAt != nil {
			view.Status = model.SubmissionAttemptStatusGraded
			view.Score = attempt.Score
			view.Feedback = attempt.Feedback
			view.GradedAt = attempt.GradedAt
			view.GradePublishedAt = attempt.GradePublishedAt
		}

		attempts = append(attempts, view)
	}

	return &StudentSubmissionHistory{
		Submission: history.Submission,
		Attempts:   attempts,
		Limit:      limit,
		Offset:     offset,
		Total:      history.Total,
		HasMore:    submissionPageHasMore(offset, len(attempts), history.Total),
	}, nil
}

// ListAssignmentSubmissions 返回课程教师或管理员可见的最新提交摘要列表。
func (s *SubmissionService) ListAssignmentSubmissions(
	ctx context.Context,
	userID string,
	assignmentID string,
	limit int,
	offset int,
) (*ManagedSubmissionListPage, error) {
	if !isValidAssignmentID(assignmentID) {
		return nil, ErrInvalidAssignmentID
	}

	limit, offset, err := normalizeAssignmentPagination(limit, offset)
	if err != nil {
		return nil, err
	}

	user, err := s.getActiveSubmissionManager(ctx, userID)
	if err != nil {
		return nil, err
	}

	assignment, err := s.assignmentReader.GetByID(ctx, assignmentID)
	if err != nil {
		return nil, err
	}
	course, err := s.courseReader.GetByID(ctx, assignment.CourseID)
	if err != nil {
		return nil, err
	}
	if err := authorizeSubmissionManager(user, course.TeacherID); err != nil {
		return nil, err
	}

	storedPage, err := s.submissionRepository.ListByAssignment(
		ctx,
		assignment.ID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}

	items := make([]ManagedSubmissionListItem, 0, len(storedPage.Items))
	for _, stored := range storedPage.Items {
		items = append(
			items,
			ManagedSubmissionListItem{
				SubmissionID:        stored.SubmissionID,
				StudentID:           stored.StudentID,
				StudentUsername:     stored.StudentUsername,
				SubmissionVersion:   stored.SubmissionVersion,
				LatestAttemptNumber: stored.LatestAttemptNumber,
				LatestAttemptID:     stored.LatestAttemptID,
				LatestSubmittedAt:   stored.LatestSubmittedAt,
				LatestAttemptStatus: stored.LatestAttemptStatus,
				Score:               stored.Score,
				GradePublished:      stored.GradePublished,
				AttachmentCount:     stored.AttachmentCount,
			},
		)
	}

	return &ManagedSubmissionListPage{
		Items:   items,
		Limit:   limit,
		Offset:  offset,
		Total:   storedPage.Total,
		HasMore: submissionPageHasMore(offset, len(items), storedPage.Total),
	}, nil
}

// GetSubmissionAttempts 返回一个逻辑提交的完整分页历史。
func (s *SubmissionService) GetSubmissionAttempts(
	ctx context.Context,
	userID string,
	submissionID string,
	limit int,
	offset int,
) (*ManagedSubmissionHistoryView, error) {
	if !isValidAssignmentID(submissionID) {
		return nil, ErrInvalidSubmissionID
	}

	limit, offset, err := normalizeAssignmentPagination(limit, offset)
	if err != nil {
		return nil, err
	}

	user, err := s.getActiveSubmissionManager(ctx, userID)
	if err != nil {
		return nil, err
	}

	history, err := s.submissionRepository.GetManagedHistory(
		ctx,
		submissionID,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}
	if err := authorizeSubmissionManager(
		user,
		history.Access.CourseTeacherID,
	); err != nil {
		return nil, err
	}

	return &ManagedSubmissionHistoryView{
		Submission: history.Access.Submission,
		Attempts:   newManagedSubmissionAttemptViews(history.Attempts),
		Limit:      limit,
		Offset:     offset,
		Total:      history.Total,
		HasMore: submissionPageHasMore(
			offset,
			len(history.Attempts),
			history.Total,
		),
	}, nil
}

func submissionPageHasMore(
	offset int,
	pageSize int,
	total int64,
) bool {
	return int64(offset)+int64(pageSize) < total
}

// GetSubmissionAttempt 返回一个提交次数的完整管理端详情。
func (s *SubmissionService) GetSubmissionAttempt(
	ctx context.Context,
	userID string,
	attemptID string,
) (*ManagedSubmissionAttemptDetailView, error) {
	if !isValidAssignmentID(attemptID) {
		return nil, ErrInvalidSubmissionAttemptID
	}

	user, err := s.getActiveSubmissionManager(ctx, userID)
	if err != nil {
		return nil, err
	}

	detail, err := s.submissionRepository.GetManagedAttemptDetail(
		ctx,
		attemptID,
	)
	if err != nil {
		return nil, err
	}
	if err := authorizeSubmissionManager(
		user,
		detail.Access.CourseTeacherID,
	); err != nil {
		return nil, err
	}

	return &ManagedSubmissionAttemptDetailView{
		Submission: detail.Access.Submission,
		Attempt: newManagedSubmissionAttemptView(
			detail.Attempt,
			detail.Attachments,
		),
	}, nil
}

// GradeSubmissionAttempt 校验权限、满分和版本后评分当前最新提交次数。
func (s *SubmissionService) GradeSubmissionAttempt(
	ctx context.Context,
	userID string,
	attemptID string,
	input GradeSubmissionAttemptInput,
) (*ManagedSubmissionAttemptDetailView, error) {
	if !isValidAssignmentID(attemptID) {
		return nil, ErrInvalidSubmissionAttemptID
	}
	if input.ExpectedVersion < 1 || input.ExpectedVersion >= math.MaxInt32 {
		return nil, ErrInvalidGradeVersion
	}

	user, err := s.getActiveSubmissionManager(ctx, userID)
	if err != nil {
		return nil, err
	}

	detail, err := s.submissionRepository.GetManagedAttemptDetail(
		ctx,
		attemptID,
	)
	if err != nil {
		return nil, err
	}
	if err := authorizeSubmissionManager(
		user,
		detail.Access.CourseTeacherID,
	); err != nil {
		return nil, err
	}
	if detail.Access.CourseStatus == model.CourseStatusArchived {
		return nil, ErrArchivedCourseGrading
	}
	if detail.Access.AssignmentStatus != model.AssignmentStatusPublished &&
		detail.Access.AssignmentStatus != model.AssignmentStatusClosed {
		return nil, ErrAssignmentNotGradable
	}
	if detail.Attempt.AttemptNumber !=
		detail.Access.Submission.LatestAttemptNumber {
		return nil, ErrSubmissionAttemptNotLatest
	}
	if detail.Attempt.Version != input.ExpectedVersion {
		return nil, repository.ErrSubmissionGradeConflict
	}

	score := detail.Attempt.Score
	if input.ScoreProvided {
		score, err = normalizeSubmissionScore(input.Score)
		if err != nil {
			return nil, err
		}

		if detail.Access.AssignmentMaxScore == nil && score != nil {
			return nil, ErrSubmissionScoreNotAllowed
		}
	}

	feedback := detail.Attempt.Feedback
	if input.FeedbackProvided {
		feedback, err = normalizeSubmissionFeedback(input.Feedback)
		if err != nil {
			return nil, err
		}
	}

	if detail.Access.AssignmentMaxScore != nil {
		if score == nil {
			return nil, ErrSubmissionScoreRequired
		}
		if submissionScoreExceedsMaximum(
			*score,
			*detail.Access.AssignmentMaxScore,
		) {
			return nil, ErrSubmissionScoreExceedsMax
		}
	} else if score != nil {
		return nil, ErrSubmissionScoreNotAllowed
	}
	if score == nil && feedback == nil {
		return nil, ErrEmptySubmissionGrade
	}

	graded, err := s.submissionRepository.GradeAttempt(
		ctx,
		repository.GradeSubmissionAttemptInput{
			AttemptID:       detail.Attempt.ID,
			ExpectedVersion: input.ExpectedVersion,
			Score:           score,
			Feedback:        feedback,
			GradedBy:        user.ID,
			GradedAt:        s.now().UTC(),
		},
	)
	if err != nil {
		return nil, err
	}

	return &ManagedSubmissionAttemptDetailView{
		Submission: detail.Access.Submission,
		Attempt: newManagedSubmissionAttemptView(
			*graded,
			detail.Attachments,
		),
	}, nil
}

// PublishAssignmentGrades 批量发布一份作业当前最新且已评分的成绩。
func (s *SubmissionService) PublishAssignmentGrades(
	ctx context.Context,
	userID string,
	assignmentID string,
) (int64, error) {
	if !isValidAssignmentID(assignmentID) {
		return 0, ErrInvalidAssignmentID
	}

	user, err := s.getActiveSubmissionManager(ctx, userID)
	if err != nil {
		return 0, err
	}
	assignment, err := s.assignmentReader.GetByID(ctx, assignmentID)
	if err != nil {
		return 0, err
	}
	course, err := s.courseReader.GetByID(ctx, assignment.CourseID)
	if err != nil {
		return 0, err
	}
	if err := authorizeSubmissionManager(user, course.TeacherID); err != nil {
		return 0, err
	}
	if course.Status == model.CourseStatusArchived {
		return 0, ErrArchivedCourseGrading
	}
	if assignment.Status != model.AssignmentStatusPublished &&
		assignment.Status != model.AssignmentStatusClosed {
		return 0, ErrAssignmentNotGradable
	}

	return s.submissionRepository.PublishGrades(
		ctx,
		assignment.ID,
		s.now().UTC(),
	)
}

// AuthorizeAttachmentDownload 校验附件关系和用户身份后生成短期下载地址。
func (s *SubmissionService) AuthorizeAttachmentDownload(
	ctx context.Context,
	userID string,
	attachmentID string,
) (*AuthorizedAttachmentDownload, error) {
	if !isValidAssignmentID(attachmentID) {
		return nil, ErrInvalidSubmissionAttachmentID
	}

	user, err := s.userReader.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if s.attachmentReader == nil || s.downloadTTL <= 0 {
		return nil, ErrSubmissionStorageUnavailable
	}

	access, err := s.attachmentReader.GetWithAccessByID(ctx, attachmentID)
	if err != nil {
		return nil, err
	}

	authorized := user.Role == model.UserRoleAdmin ||
		(user.Role == model.UserRoleStudent && user.ID == access.StudentID) ||
		(user.Role == model.UserRoleTeacher && user.ID == access.CourseTeacherID)
	if !authorized {
		return nil, ErrSubmissionAttachmentDownloadForbidden
	}

	if _, err := s.objectStorage.Stat(
		ctx,
		access.Attachment.ObjectKey,
	); err != nil {
		if errors.Is(err, storage.ErrObjectNotFound) {
			return nil, ErrSubmissionAttachmentObjectMissing
		}
		if isSubmissionStorageUnavailable(err) {
			return nil, ErrSubmissionStorageUnavailable
		}
		return nil, err
	}

	downloadURL, err := s.objectStorage.PresignDownload(
		ctx,
		storage.PresignDownloadInput{
			ObjectKey: access.Attachment.ObjectKey,
			Expires:   s.downloadTTL,
			DownloadFilename: sanitizeSubmissionDownloadFilename(
				access.Attachment.OriginalFilename,
			),
		},
	)
	if err != nil {
		if isSubmissionStorageUnavailable(err) {
			return nil, ErrSubmissionStorageUnavailable
		}
		return nil, err
	}

	parsedURL, err := url.Parse(downloadURL)
	if err != nil || parsedURL.Host == "" ||
		(parsedURL.Scheme != "http" && parsedURL.Scheme != "https") {
		return nil, ErrInvalidPresignedDownloadURL
	}

	return &AuthorizedAttachmentDownload{URL: downloadURL}, nil
}

func sanitizeSubmissionDownloadFilename(filename string) string {
	sanitized := strings.Map(
		func(character rune) rune {
			if unicode.IsControl(character) ||
				strings.ContainsRune("/\\\"':*?<>|", character) {
				return '_'
			}
			return character
		},
		filename,
	)
	sanitized = strings.TrimSpace(sanitized)
	if sanitized == "" {
		return "attachment"
	}

	return sanitized
}

func normalizeSubmissionScore(score *string) (*string, error) {
	if score == nil {
		return nil, nil
	}

	value := strings.TrimSpace(*score)
	parts := strings.Split(value, ".")
	if value == "" || len(parts) > 2 || parts[0] == "" ||
		(len(parts) == 2 && (parts[1] == "" || len(parts[1]) > 2)) {
		return nil, ErrInvalidSubmissionScore
	}
	for _, part := range parts {
		for _, character := range part {
			if character < '0' || character > '9' {
				return nil, ErrInvalidSubmissionScore
			}
		}
	}

	number, valid := new(big.Rat).SetString(value)
	maximum, _ := new(big.Rat).SetString("999999.99")
	if !valid || number.Sign() < 0 || number.Cmp(maximum) > 0 {
		return nil, ErrInvalidSubmissionScore
	}

	integerPart := strings.TrimLeft(parts[0], "0")
	if integerPart == "" {
		integerPart = "0"
	}
	normalized := integerPart
	if len(parts) == 2 {
		fraction := strings.TrimRight(parts[1], "0")
		if fraction != "" {
			normalized += "." + fraction
		}
	}

	return &normalized, nil
}

func normalizeSubmissionFeedback(feedback *string) (*string, error) {
	if feedback == nil {
		return nil, nil
	}

	value := strings.TrimSpace(*feedback)
	if value == "" {
		return nil, nil
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > 10000 {
		return nil, ErrInvalidSubmissionFeedback
	}

	return &value, nil
}

func submissionScoreExceedsMaximum(score string, maximum string) bool {
	scoreNumber, scoreValid := new(big.Rat).SetString(score)
	maximumNumber, maximumValid := new(big.Rat).SetString(maximum)
	if !scoreValid || !maximumValid {
		return true
	}

	return scoreNumber.Cmp(maximumNumber) > 0
}

func (s *SubmissionService) getActiveSubmissionManager(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	user, err := s.userReader.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleTeacher &&
		user.Role != model.UserRoleAdmin {
		return nil, ErrSubmissionManagementForbidden
	}

	return user, nil
}

func authorizeSubmissionManager(
	user *model.User,
	courseTeacherID string,
) error {
	if user.Role == model.UserRoleAdmin {
		return nil
	}
	if user.ID != courseTeacherID {
		return ErrSubmissionManagementForbidden
	}

	return nil
}

func newManagedSubmissionAttemptViews(
	attempts []repository.SubmissionAttemptHistory,
) []ManagedSubmissionAttemptView {
	views := make([]ManagedSubmissionAttemptView, 0, len(attempts))
	for _, attempt := range attempts {
		views = append(
			views,
			newManagedSubmissionAttemptView(
				attempt.Attempt,
				attempt.Attachments,
			),
		)
	}

	return views
}

func newManagedSubmissionAttemptView(
	attempt model.AssignmentSubmissionAttempt,
	attachments []model.SubmissionAttachment,
) ManagedSubmissionAttemptView {
	return ManagedSubmissionAttemptView{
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
		Attachments:      newSubmissionAttachmentViews(attachments),
		CreatedAt:        attempt.CreatedAt,
		UpdatedAt:        attempt.UpdatedAt,
	}
}

func newSubmissionAttachmentViews(
	attachments []model.SubmissionAttachment,
) []SubmissionAttachmentView {
	views := make([]SubmissionAttachmentView, 0, len(attachments))
	for _, attachment := range attachments {
		views = append(
			views,
			SubmissionAttachmentView{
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

	return views
}

func normalizeSubmissionContent(content *string) (*string, error) {
	if content == nil {
		return nil, nil
	}

	value := strings.TrimSpace(*content)
	if value == "" {
		return nil, nil
	}
	if !utf8.ValidString(value) ||
		utf8.RuneCountInString(value) > MaxSubmissionContentLength {
		return nil, ErrInvalidSubmissionContent
	}

	return &value, nil
}

// validateSubmissionRequestID 只拒绝空字符串和只包含空白字符的字符串。
//
// 完整的 UUID 格式校验属于 HTTP 输入处理，不属于业务层：这里只保证请求编号
// 可以作为幂等键使用，因此既不引入 UUID 依赖，也不复制其他包的解析代码。
func validateSubmissionRequestID(requestID string) error {
	if strings.TrimSpace(requestID) == "" {
		return ErrInvalidSubmissionRequestID
	}

	return nil
}

func validateSubmissionFiles(files []SubmissionFileInput) error {
	if len(files) > MaxSubmissionFileCount {
		return ErrTooManySubmissionFiles
	}

	var totalSize int64
	for _, file := range files {
		if _, err := normalizeSubmissionFilename(
			file.OriginalFilename,
		); err != nil {
			return err
		}
		if file.SizeBytes < 1 || file.SizeBytes > MaxSubmissionFileSize {
			return ErrSubmissionFileTooLarge
		}
		if file.Open == nil {
			return ErrSubmissionFileOpen
		}

		totalSize += file.SizeBytes
		if totalSize > MaxSubmissionTotalFileSize {
			return ErrSubmissionFilesTooLarge
		}
	}

	return nil
}

func normalizeSubmissionFilename(filename string) (string, error) {
	filename = strings.TrimSpace(filename)
	if filename == "" ||
		!utf8.ValidString(filename) ||
		utf8.RuneCountInString(filename) > 255 ||
		strings.ContainsAny(filename, "/\\") {
		return "", ErrInvalidSubmissionFilename
	}

	for _, character := range filename {
		if unicode.IsControl(character) {
			return "", ErrInvalidSubmissionFilename
		}
	}

	return filename, nil
}

func (s *SubmissionService) uploadSubmissionFiles(
	ctx context.Context,
	assignmentID string,
	studentID string,
	files []SubmissionFileInput,
) ([]repository.NewSubmissionAttachment, []string, error) {
	attachments := make(
		[]repository.NewSubmissionAttachment,
		0,
		len(files),
	)
	uploadedKeys := make([]string, 0, len(files))

	for _, file := range files {
		filename, _ := normalizeSubmissionFilename(file.OriginalFilename)
		objectKey, err := s.newSubmissionObjectKey(
			assignmentID,
			studentID,
		)
		if err != nil {
			return nil, nil, s.withUploadCleanup(
				ctx,
				uploadedKeys,
				err,
			)
		}

		// 即使上传调用返回错误，也尝试删除预定对象键，覆盖远端状态不确定的情况。
		cleanupKeys := append(
			append([]string(nil), uploadedKeys...),
			objectKey,
		)

		opened, err := file.Open()
		if err != nil {
			return nil, nil, s.withUploadCleanup(
				ctx,
				uploadedKeys,
				fmt.Errorf("%w: %v", ErrSubmissionFileOpen, err),
			)
		}

		attachment, err := s.uploadOneSubmissionFile(
			ctx,
			opened,
			file,
			filename,
			objectKey,
		)
		closeErr := opened.Close()
		if err != nil {
			return nil, nil, s.withUploadCleanup(ctx, cleanupKeys, err)
		}
		if closeErr != nil {
			return nil, nil, s.withUploadCleanup(
				ctx,
				cleanupKeys,
				fmt.Errorf("%w: %v", ErrSubmissionFileRead, closeErr),
			)
		}

		uploadedKeys = append(uploadedKeys, objectKey)
		attachments = append(attachments, *attachment)
	}

	return attachments, uploadedKeys, nil
}

func (s *SubmissionService) uploadOneSubmissionFile(
	ctx context.Context,
	opened io.Reader,
	file SubmissionFileInput,
	filename string,
	objectKey string,
) (*repository.NewSubmissionAttachment, error) {
	buffered := bufio.NewReader(opened)
	headerSize := file.SizeBytes
	if headerSize > submissionFileHeaderSize {
		headerSize = submissionFileHeaderSize
	}

	header, err := buffered.Peek(int(headerSize))
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull) {
			return nil, ErrSubmissionFileSizeMismatch
		}
		return nil, fmt.Errorf("%w: %v", ErrSubmissionFileRead, err)
	}

	detectedContentType := http.DetectContentType(header)
	contentType, err := validateSubmissionFileType(
		filename,
		file.DeclaredContentType,
		detectedContentType,
	)
	if err != nil {
		return nil, err
	}

	hasher := sha256.New()
	reader := &submissionHashingReader{
		reader: buffered,
		hasher: hasher,
	}

	stored, err := s.objectStorage.Put(
		ctx,
		storage.PutObjectInput{
			ObjectKey:   objectKey,
			Reader:      reader,
			SizeBytes:   file.SizeBytes,
			ContentType: contentType,
		},
	)
	if err != nil {
		if isSubmissionStorageUnavailable(err) {
			return nil, fmt.Errorf(
				"%w: %v",
				ErrSubmissionStorageUnavailable,
				err,
			)
		}
		return nil, err
	}
	if stored.ObjectKey != objectKey ||
		stored.SizeBytes != file.SizeBytes ||
		reader.bytesRead != file.SizeBytes {
		return nil, ErrSubmissionFileSizeMismatch
	}

	return &repository.NewSubmissionAttachment{
		OriginalFilename: filename,
		ObjectKey:        objectKey,
		ContentType:      contentType,
		SizeBytes:        file.SizeBytes,
		SHA256:           hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

type submissionHashingReader struct {
	reader io.Reader

	hasher hash.Hash

	bytesRead int64
}

func (r *submissionHashingReader) Read(buffer []byte) (int, error) {
	readCount, err := r.reader.Read(buffer)
	if readCount > 0 {
		_, _ = r.hasher.Write(buffer[:readCount])
		r.bytesRead += int64(readCount)
	}

	return readCount, err
}

func validateSubmissionFileType(
	filename string,
	declaredContentType string,
	detectedContentType string,
) (string, error) {
	extension := strings.ToLower(path.Ext(filename))
	declared, _, err := mime.ParseMediaType(declaredContentType)
	if err != nil {
		return "", ErrUnsupportedSubmissionFileType
	}
	declared = strings.ToLower(declared)
	detected := strings.ToLower(detectedContentType)

	if isSubmissionImageType(extension, declared, detected) ||
		isSubmissionPDFType(extension, declared, detected) ||
		isSubmissionTextType(extension, declared, detected) ||
		isSubmissionArchiveType(extension, declared, detected) {
		return preferredSubmissionContentType(extension, declared), nil
	}

	return "", ErrUnsupportedSubmissionFileType
}

func isSubmissionImageType(extension string, declared string, detected string) bool {
	expected := map[string]string{
		".png":  "image/png",
		".jpg":  "image/jpeg",
		".jpeg": "image/jpeg",
		".webp": "image/webp",
	}[extension]

	return expected != "" &&
		detected == expected &&
		(declared == expected || declared == "application/octet-stream")
}

func isSubmissionPDFType(extension string, declared string, detected string) bool {
	return extension == ".pdf" &&
		detected == "application/pdf" &&
		(declared == "application/pdf" || declared == "application/octet-stream")
}

func isSubmissionTextType(extension string, declared string, detected string) bool {
	textExtensions := map[string]bool{
		".txt":  true,
		".md":   true,
		".csv":  true,
		".json": true,
		".go":   true,
		".py":   true,
		".java": true,
		".js":   true,
		".ts":   true,
		".html": true,
		".css":  true,
		".sql":  true,
	}
	if !textExtensions[extension] {
		return false
	}
	// HTML source is an allowed attachment, not an inline preview. Keep the
	// extension/content/declaration binding so HTML cannot masquerade as an image
	// or another source format. Downloads retain Content-Disposition: attachment.
	if extension == ".html" && detected == "text/html; charset=utf-8" {
		return declared == "text/html" || declared == "text/plain" ||
			declared == "application/octet-stream"
	}
	if detected != "text/plain; charset=utf-8" &&
		detected != "application/json" {
		return false
	}

	return strings.HasPrefix(declared, "text/") ||
		declared == "application/json" ||
		declared == "application/javascript" ||
		declared == "application/octet-stream"
}

func isSubmissionArchiveType(extension string, declared string, detected string) bool {
	archiveExtensions := map[string]bool{
		".zip":  true,
		".docx": true,
		".pptx": true,
		".xlsx": true,
	}
	if !archiveExtensions[extension] || detected != "application/zip" {
		return false
	}

	allowedDeclared := map[string]bool{
		"application/zip":              true,
		"application/x-zip-compressed": true,
		"application/octet-stream":     true,
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   true,
		"application/vnd.openxmlformats-officedocument.presentationml.presentation": true,
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         true,
	}

	return allowedDeclared[declared]
}

func preferredSubmissionContentType(extension string, declared string) string {
	if declared != "application/octet-stream" &&
		declared != "application/x-zip-compressed" {
		return declared
	}

	switch extension {
	case ".pdf":
		return "application/pdf"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".zip":
		return "application/zip"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	default:
		return "text/plain; charset=utf-8"
	}
}

func (s *SubmissionService) newSubmissionObjectKey(
	assignmentID string,
	studentID string,
) (string, error) {
	randomBytes := make([]byte, 16)
	if _, err := io.ReadFull(s.randomReader, randomBytes); err != nil {
		return "", err
	}

	return "submissions/" + assignmentID + "/" + studentID + "/" +
		hex.EncodeToString(randomBytes), nil
}

func (s *SubmissionService) withUploadCleanup(
	ctx context.Context,
	objectKeys []string,
	primaryError error,
) error {
	if len(objectKeys) == 0 {
		return primaryError
	}

	cleanupContext, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		submissionCleanupTimeout,
	)
	defer cancel()

	var cleanupErrors []error
	for index := len(objectKeys) - 1; index >= 0; index-- {
		if err := s.objectStorage.Delete(
			cleanupContext,
			objectKeys[index],
		); err != nil {
			cleanupErrors = append(cleanupErrors, err)
		}
	}

	if len(cleanupErrors) == 0 {
		return primaryError
	}

	return errors.Join(
		primaryError,
		fmt.Errorf(
			"%w: %v",
			ErrSubmissionCleanupFailed,
			errors.Join(cleanupErrors...),
		),
	)
}

// withSubmissionReferenceCleanup 按引用检查安全删除本轮上传的对象。
//
// 对象键只来自调用方传入的这一轮上传：绝不根据赢家结果里有没有这个键来判断，
// 每个键都先向数据库确认是否已经被任何提交附件引用，确认没有被引用才删除；
// 引用检查失败时保留对象交给孤儿对象清理。主错误为空表示调用方只要求尽力而为，
// 此时只返回清理错误让调用方忽略。
func (s *SubmissionService) withSubmissionReferenceCleanup(
	ctx context.Context,
	objectKeys []string,
	primaryError error,
) error {
	if len(objectKeys) == 0 {
		return primaryError
	}

	cleanupContext, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		submissionCleanupTimeout,
	)
	defer cancel()

	var cleanupErrors []error
	for index := len(objectKeys) - 1; index >= 0; index-- {
		objectKey := objectKeys[index]

		referenced, err := s.attachmentReferenceReader.ExistsByObjectKey(
			cleanupContext,
			objectKey,
		)
		if err != nil {
			// 引用检查失败就不删：宁可把对象留给孤儿清理，也不能误删已引用对象。
			cleanupErrors = append(cleanupErrors, err)
			continue
		}
		if referenced {
			continue
		}

		if err := s.objectStorage.Delete(
			cleanupContext,
			objectKey,
		); err != nil {
			cleanupErrors = append(cleanupErrors, err)
		}
	}

	if len(cleanupErrors) == 0 {
		return primaryError
	}

	// 只暴露清理失败标记和失败对象数量：底层依赖错误文本可能带对象键，不能进公开错误。
	cleanupError := fmt.Errorf(
		"%w: %d 个对象",
		ErrSubmissionCleanupFailed,
		len(cleanupErrors),
	)
	if primaryError == nil {
		return cleanupError
	}

	return errors.Join(primaryError, cleanupError)
}

func isSubmissionStorageUnavailable(err error) bool {
	return errors.Is(err, storage.ErrStorageUnavailable) ||
		errors.Is(err, context.DeadlineExceeded)
}

// submissionPreparedFile 是第一阶段完整读取后得到的附件元数据。
//
// 字段全部来自本地读取：规范化后的文件名与媒体类型、实际校验过的字节数、
// 原始 32 字节 SHA-256 和小写十六进制形式。对象键不在其中：
// 第一阶段不生成对象键，也不接触对象存储。
type submissionPreparedFile struct {
	input SubmissionFileInput

	filename string

	contentType string

	sizeBytes int64

	sha256Raw [sha256.Size]byte

	sha256Hex string
}

// prepareSubmissionFiles 完整读取并摘取全部附件。
//
// 任一附件失败都会让整个提交停在第一阶段：此时既没有对象需要清理，
// 也不会向幂等仓储写入任何内容，因此调用方可以直接返回错误。
func prepareSubmissionFiles(
	files []SubmissionFileInput,
) ([]submissionPreparedFile, error) {
	prepared := make([]submissionPreparedFile, 0, len(files))

	for _, file := range files {
		filename, err := normalizeSubmissionFilename(file.OriginalFilename)
		if err != nil {
			return nil, err
		}

		opened, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSubmissionFileOpen, err)
		}

		read, err := readSubmissionFileDigest(opened, file, filename)

		closeErr := opened.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrSubmissionFileRead, closeErr)
		}

		prepared = append(prepared, *read)
	}

	return prepared, nil
}

// readSubmissionFileDigest 读取一个附件的完整内容并计算摘要。
//
// 读取上限固定为声明字节数加一：多读一个字节就足以判断实际内容比声明更长，
// 所以既不会把未知长度的流整个读进内存，也不会被无限流拖住。打开、读取、
// 关闭失败和声明字节数与实际不一致都会返回错误。
func readSubmissionFileDigest(
	opened io.ReadCloser,
	file SubmissionFileInput,
	filename string,
) (*submissionPreparedFile, error) {
	buffered := bufio.NewReader(opened)
	headerSize := file.SizeBytes
	if headerSize > submissionFileHeaderSize {
		headerSize = submissionFileHeaderSize
	}

	header, err := buffered.Peek(int(headerSize))
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, bufio.ErrBufferFull) {
			return nil, ErrSubmissionFileSizeMismatch
		}

		return nil, fmt.Errorf("%w: %v", ErrSubmissionFileRead, err)
	}

	contentType, err := validateSubmissionFileType(
		filename,
		file.DeclaredContentType,
		http.DetectContentType(header),
	)
	if err != nil {
		return nil, err
	}

	hasher := sha256.New()
	readCount, err := io.Copy(
		hasher,
		io.LimitReader(buffered, file.SizeBytes+1),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSubmissionFileRead, err)
	}
	if readCount != file.SizeBytes {
		return nil, ErrSubmissionFileSizeMismatch
	}

	var digest [sha256.Size]byte
	copy(digest[:], hasher.Sum(nil))

	return &submissionPreparedFile{
		input:       file,
		filename:    filename,
		contentType: contentType,
		sizeBytes:   readCount,
		sha256Raw:   digest,
		sha256Hex:   hex.EncodeToString(digest[:]),
	}, nil
}

// uploadPreparedSubmissionFiles 重新打开每个附件并上传，同时校验两次读取一致。
//
// 第二阶段只在预检确认这是一次新请求之后执行。每个文件重新打开、重新读取，
// 上传后把实际写入的字节数与摘要和第一阶段比较：不一致说明文件在两次读取之间
// 被改写，此时放弃提交，并按引用检查清理本轮已经上传的对象。
func (s *SubmissionService) uploadPreparedSubmissionFiles(
	ctx context.Context,
	assignmentID string,
	studentID string,
	prepared []submissionPreparedFile,
) ([]repository.NewSubmissionAttachment, []string, error) {
	attachments := make(
		[]repository.NewSubmissionAttachment,
		0,
		len(prepared),
	)
	uploadedKeys := make([]string, 0, len(prepared))

	for _, file := range prepared {
		objectKey, err := s.newSubmissionObjectKey(
			assignmentID,
			studentID,
		)
		if err != nil {
			return nil, nil, s.withSubmissionReferenceCleanup(
				ctx,
				uploadedKeys,
				err,
			)
		}

		// 即使上传调用返回错误，也尝试删除预定对象键，覆盖远端状态不确定的情况。
		cleanupKeys := append(
			append([]string(nil), uploadedKeys...),
			objectKey,
		)

		opened, err := file.input.Open()
		if err != nil {
			return nil, nil, s.withSubmissionReferenceCleanup(
				ctx,
				uploadedKeys,
				fmt.Errorf("%w: %v", ErrSubmissionFileOpen, err),
			)
		}

		attachment, err := s.uploadOneSubmissionFile(
			ctx,
			opened,
			file.input,
			file.filename,
			objectKey,
		)
		closeErr := opened.Close()
		if err != nil {
			return nil, nil, s.withSubmissionReferenceCleanup(
				ctx,
				cleanupKeys,
				err,
			)
		}
		if closeErr != nil {
			return nil, nil, s.withSubmissionReferenceCleanup(
				ctx,
				cleanupKeys,
				fmt.Errorf("%w: %v", ErrSubmissionFileRead, closeErr),
			)
		}
		if attachment.SizeBytes != file.sizeBytes ||
			attachment.SHA256 != file.sha256Hex {
			// 两次读取的字节不一致：文件在预检之后被改写，必须放弃本次提交。
			return nil, nil, s.withSubmissionReferenceCleanup(
				ctx,
				cleanupKeys,
				ErrSubmissionFileChanged,
			)
		}

		uploadedKeys = append(uploadedKeys, objectKey)
		attachments = append(attachments, *attachment)
	}

	return attachments, uploadedKeys, nil
}

// submissionRequestFingerprint 计算请求指纹，覆盖除请求编号之外的全部提交内容。
//
// 编码布局固定如下，所有整数都是固定宽度大端字节序，字节串带 uint64 长度前缀；
// 唯一例外是附件摘要：冻结协议要求直接写 32 字节原始内容，不带长度前缀。
// 定长与长度前缀并存，因此不存在拼接歧义，附件顺序与附件字节内容都进入指纹：
//
//	域标识（含版本号）
//	作业编号
//	正文存在标记（一个字节：0 表示没有正文，1 表示有），有正文时后随正文
//	期望逻辑提交版本（8 字节）
//	附件数量（8 字节）
//	每个附件：顺序编号（8 字节）、文件名、媒体类型、字节数（8 字节）、
//	          32 字节原始 SHA-256（裸写，不带长度前缀）
//
// 请求编号、学生编号、提交时间和随机对象键都不进入指纹：它们不改变提交内容，
// 同一份内容用不同请求编号提交必须得到同一个指纹。
func submissionRequestFingerprint(
	assignmentID string,
	content *string,
	expectedVersion int,
	prepared []submissionPreparedFile,
) ([]byte, error) {
	hasher := sha256.New()

	if err := writeFingerprintBytes(
		hasher,
		[]byte(submissionFingerprintDomain),
	); err != nil {
		return nil, err
	}
	if err := writeFingerprintBytes(hasher, []byte(assignmentID)); err != nil {
		return nil, err
	}

	if content == nil {
		if err := writeFingerprintByte(hasher, 0x00); err != nil {
			return nil, err
		}
	} else {
		if err := writeFingerprintByte(hasher, 0x01); err != nil {
			return nil, err
		}
		if err := writeFingerprintBytes(hasher, []byte(*content)); err != nil {
			return nil, err
		}
	}

	if err := writeFingerprintUint64(
		hasher,
		uint64(expectedVersion),
	); err != nil {
		return nil, err
	}
	if err := writeFingerprintUint64(
		hasher,
		uint64(len(prepared)),
	); err != nil {
		return nil, err
	}

	for index, file := range prepared {
		if err := writeFingerprintUint64(hasher, uint64(index)); err != nil {
			return nil, err
		}
		if err := writeFingerprintBytes(
			hasher,
			[]byte(file.filename),
		); err != nil {
			return nil, err
		}
		if err := writeFingerprintBytes(
			hasher,
			[]byte(file.contentType),
		); err != nil {
			return nil, err
		}
		if err := writeFingerprintUint64(
			hasher,
			uint64(file.sizeBytes),
		); err != nil {
			return nil, err
		}
		if err := writeFingerprintDigest(hasher, file.sha256Raw); err != nil {
			return nil, err
		}
	}

	var digest [sha256.Size]byte
	copy(digest[:], hasher.Sum(nil))

	return digest[:], nil
}

// writeFingerprintByte 写入一个字节的存在标记。
func writeFingerprintByte(hasher hash.Hash, value byte) error {
	if _, err := hasher.Write([]byte{value}); err != nil {
		return fmt.Errorf("%w: %v", errSubmissionFingerprintEncode, err)
	}

	return nil
}

// writeFingerprintUint64 以固定宽度大端字节序写入一个无符号整数。
func writeFingerprintUint64(hasher hash.Hash, value uint64) error {
	var buffer [8]byte
	binary.BigEndian.PutUint64(buffer[:], value)

	if _, err := hasher.Write(buffer[:]); err != nil {
		return fmt.Errorf("%w: %v", errSubmissionFingerprintEncode, err)
	}

	return nil
}

// writeFingerprintBytes 先写 uint64 长度前缀再写原始字节，避免字段拼接歧义。
func writeFingerprintBytes(hasher hash.Hash, value []byte) error {
	if err := writeFingerprintUint64(hasher, uint64(len(value))); err != nil {
		return err
	}
	if _, err := hasher.Write(value); err != nil {
		return fmt.Errorf("%w: %v", errSubmissionFingerprintEncode, err)
	}

	return nil
}

// writeFingerprintDigest 直接写入 32 字节原始摘要，不带长度前缀。
//
// 冻结协议规定附件摘要按固定宽度裸写：它本身就是定长 32 字节，加长度前缀反而
// 会改变协议字节布局。因此这里不复用 writeFingerprintBytes。
func writeFingerprintDigest(hasher hash.Hash, digest [sha256.Size]byte) error {
	if _, err := hasher.Write(digest[:]); err != nil {
		return fmt.Errorf("%w: %v", errSubmissionFingerprintEncode, err)
	}

	return nil
}
