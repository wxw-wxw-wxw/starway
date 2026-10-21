package service

import (
	"context"      // 传递请求上下文、取消信号和超时。
	"encoding/hex" // 校验作业编号中的十六进制字符，属于 Go 标准库。
	"errors"       // 定义可以被调用方识别的业务错误。
	"math"         // 使用数据库版本号对应的整数上限，防止版本递增溢出。
	"strings"      // 清理文本、拆分和规范化十进制字符串。
	"time"         // 表示和校验作业截止时间。
	"unicode/utf8" // 校验文本编码，并按字符而非字节计算标题长度。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户、课程和作业模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用仓储层定义的版本冲突错误。
)

const (
	// DefaultAssignmentListLimit 是作业列表默认返回数量。
	DefaultAssignmentListLimit = 20

	// MaxAssignmentListLimit 是作业列表单次最多返回数量。
	MaxAssignmentListLimit = 100
)

var (
	// ErrAssignmentCreationForbidden 表示当前用户无权创建作业。
	ErrAssignmentCreationForbidden = errors.New(
		"assignment creation forbidden",
	)

	// ErrArchivedCourseAssignmentCreation 表示已归档课程不能新增作业。
	ErrArchivedCourseAssignmentCreation = errors.New(
		"archived course cannot create assignments",
	)

	// ErrInvalidAssignmentTitle 表示作业标题不符合要求。
	ErrInvalidAssignmentTitle = errors.New(
		"invalid assignment title",
	)

	// ErrInvalidAssignmentDueAt 表示作业截止时间不符合要求。
	ErrInvalidAssignmentDueAt = errors.New(
		"invalid assignment due_at",
	)

	// ErrInvalidAssignmentMaxScore 表示作业满分不符合要求。
	ErrInvalidAssignmentMaxScore = errors.New(
		"invalid assignment max_score",
	)

	// ErrInvalidAssignmentID 表示作业编号格式不正确。
	ErrInvalidAssignmentID = errors.New(
		"invalid assignment ID",
	)

	// ErrAssignmentAccessForbidden 表示当前用户无权查看作业。
	ErrAssignmentAccessForbidden = errors.New(
		"assignment access forbidden",
	)

	// ErrInvalidAssignmentPagination 表示作业列表分页参数不符合要求。
	ErrInvalidAssignmentPagination = errors.New(
		"invalid assignment pagination",
	)

	// ErrAssignmentUpdateForbidden 表示当前用户无权修改作业内容。
	ErrAssignmentUpdateForbidden = errors.New(
		"assignment update forbidden",
	)

	// ErrArchivedCourseAssignmentUpdate 表示归档课程不能修改作业内容。
	ErrArchivedCourseAssignmentUpdate = errors.New(
		"archived course cannot update assignments",
	)

	// ErrAssignmentNotEditable 表示作业不是草稿，不能修改内容。
	ErrAssignmentNotEditable = errors.New(
		"assignment is not editable",
	)

	// ErrEmptyAssignmentUpdate 表示没有提供任何可修改字段。
	ErrEmptyAssignmentUpdate = errors.New(
		"empty assignment update",
	)

	// ErrInvalidAssignmentVersion 表示预期版本号不合法。
	ErrInvalidAssignmentVersion = errors.New(
		"invalid assignment version",
	)

	// ErrInvalidAssignmentTargetStatus 表示目标状态不受支持。
	ErrInvalidAssignmentTargetStatus = errors.New(
		"invalid assignment target status",
	)

	// ErrAssignmentStatusUpdateForbidden 表示当前用户无权修改作业状态。
	ErrAssignmentStatusUpdateForbidden = errors.New(
		"assignment status update forbidden",
	)

	// ErrArchivedCourseAssignmentStatusUpdate 表示归档课程不能修改作业状态。
	ErrArchivedCourseAssignmentStatusUpdate = errors.New(
		"archived course cannot update assignment status",
	)

	// ErrInvalidAssignmentStatusTransition 表示当前状态不能转为目标状态。
	ErrInvalidAssignmentStatusTransition = errors.New(
		"invalid assignment status transition",
	)
)

// CreateAssignmentInput 表示创建作业时可以提供的业务字段。
type CreateAssignmentInput struct {
	Title       string
	Description *string
	DueAt       *time.Time
	MaxScore    *string
}

// UpdateAssignmentDetailsInput 表示作业内容的部分字段修改请求。
type UpdateAssignmentDetailsInput struct {
	ExpectedVersion int

	TitleProvided bool
	Title         *string

	DescriptionProvided bool
	Description         *string

	DueAtProvided bool
	DueAt         *time.Time

	MaxScoreProvided bool
	MaxScore         *string
}

// UpdateAssignmentStatusInput 表示作业状态修改请求。
type UpdateAssignmentStatusInput struct {
	ExpectedVersion int
	Status          string
}

// AssignmentUserReader 定义查询当前用户所需的能力。
type AssignmentUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// AssignmentCourseReader 定义查询作业所属课程所需的能力。
type AssignmentCourseReader interface {
	GetByID(
		ctx context.Context,
		courseID string,
	) (*model.Course, error)
}

// AssignmentRepository 定义作业业务需要的数据访问能力。
type AssignmentRepository interface {
	Create(
		ctx context.Context,
		courseID string,
		creatorID string,
		title string,
		description *string,
		dueAt *time.Time,
		maxScore *string,
	) (*model.Assignment, error)

	GetByID(
		ctx context.Context,
		assignmentID string,
	) (*model.Assignment, error)

	ListByCourse(
		ctx context.Context,
		courseID string,
		statuses []string,
		limit int,
		offset int,
	) ([]model.Assignment, error)

	UpdateStatus(
		ctx context.Context,
		assignmentID string,
		expectedVersion int,
		expectedStatus string,
		newStatus string,
	) (*model.Assignment, error)

	UpdateDetails(
		ctx context.Context,
		assignmentID string,
		expectedVersion int,
		title string,
		description *string,
		dueAt *time.Time,
		maxScore *string,
	) (*model.Assignment, error)
}

// AssignmentEnrollmentChecker 定义检查学生有效选课关系所需的能力。
type AssignmentEnrollmentChecker interface {
	HasActiveEnrollment(
		ctx context.Context,
		courseID string,
		studentID string,
	) (bool, error)
}

// AssignmentService 负责作业相关的业务逻辑。
type AssignmentService struct {
	userReader           AssignmentUserReader
	courseReader         AssignmentCourseReader
	assignmentRepository AssignmentRepository
	enrollmentChecker    AssignmentEnrollmentChecker
}

// NewAssignmentService 创建作业业务服务。
func NewAssignmentService(
	userReader AssignmentUserReader,
	courseReader AssignmentCourseReader,
	assignmentRepository AssignmentRepository,
	enrollmentChecker AssignmentEnrollmentChecker,
) *AssignmentService {
	return &AssignmentService{
		userReader:           userReader,
		courseReader:         courseReader,
		assignmentRepository: assignmentRepository,
		enrollmentChecker:    enrollmentChecker,
	}
}

// CreateAssignment 检查课程管理权限和作业字段，并创建草稿作业。
func (s *AssignmentService) CreateAssignment(
	ctx context.Context,
	userID string,
	courseID string,
	input CreateAssignmentInput,
) (*model.Assignment, error) {
	if !isValidCourseID(courseID) {
		return nil, ErrInvalidCourseID
	}

	user, err := s.getActiveUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	course, err := s.courseReader.GetByID(ctx, courseID)
	if err != nil {
		return nil, err
	}

	if !canManageCourse(user, course) {
		return nil, ErrAssignmentCreationForbidden
	}

	if course.Status == model.CourseStatusArchived {
		return nil, ErrArchivedCourseAssignmentCreation
	}

	title, err := normalizeAssignmentTitle(input.Title)
	if err != nil {
		return nil, err
	}

	if err := validateAssignmentDueAt(input.DueAt); err != nil {
		return nil, err
	}

	maxScore, err := normalizeAssignmentMaxScore(input.MaxScore)
	if err != nil {
		return nil, err
	}

	description := normalizeAssignmentDescription(input.Description)

	return s.assignmentRepository.Create(
		ctx,
		course.ID,
		user.ID,
		title,
		description,
		input.DueAt,
		maxScore,
	)
}

// GetAssignment 查询作业，并检查当前用户是否有权查看。
func (s *AssignmentService) GetAssignment(
	ctx context.Context,
	userID string,
	assignmentID string,
) (*model.Assignment, error) {
	if !isValidAssignmentID(assignmentID) {
		return nil, ErrInvalidAssignmentID
	}

	user, err := s.getActiveUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	assignment, err := s.assignmentRepository.GetByID(
		ctx,
		assignmentID,
	)
	if err != nil {
		return nil, err
	}

	// 根据作业记录中的课程编号查询课程，避免使用不可信的外部课程信息。
	course, err := s.courseReader.GetByID(
		ctx,
		assignment.CourseID,
	)
	if err != nil {
		return nil, err
	}

	// 管理者可以查看作业，不要求具有学生选课关系。
	if canManageCourse(user, course) {
		return assignment, nil
	}

	// 非管理者只有学生可以继续进入选课检查。
	if user.Role != model.UserRoleStudent ||
		course.Status != model.CourseStatusPublished {
		return nil, ErrAssignmentAccessForbidden
	}

	// 学生不能查看草稿或其他未明确允许的作业状态。
	if assignment.Status != model.AssignmentStatusPublished &&
		assignment.Status != model.AssignmentStatusClosed {
		return nil, ErrAssignmentAccessForbidden
	}

	enrolled, err := s.enrollmentChecker.HasActiveEnrollment(
		ctx,
		course.ID,
		user.ID,
	)
	if err != nil {
		return nil, err
	}

	if !enrolled {
		return nil, ErrAssignmentAccessForbidden
	}

	return assignment, nil
}

// ListCourseAssignments 查询当前用户有权查看的课程作业列表。
func (s *AssignmentService) ListCourseAssignments(
	ctx context.Context,
	userID string,
	courseID string,
	limit int,
	offset int,
) ([]model.Assignment, error) {
	if !isValidCourseID(courseID) {
		return nil, ErrInvalidCourseID
	}

	user, err := s.getActiveUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	course, err := s.courseReader.GetByID(ctx, courseID)
	if err != nil {
		return nil, err
	}

	var statuses []string

	if canManageCourse(user, course) {
		// 所属教师和管理员可以查看课程中的全部已定义作业状态。
		// 归档课程仍允许管理者查看历史作业。
		statuses = []string{
			model.AssignmentStatusDraft,
			model.AssignmentStatusPublished,
			model.AssignmentStatusClosed,
		}
	} else {
		// 非管理者只有学生可以继续，并且课程必须已发布。
		if user.Role != model.UserRoleStudent ||
			course.Status != model.CourseStatusPublished {
			return nil, ErrAssignmentAccessForbidden
		}

		enrolled, err := s.enrollmentChecker.HasActiveEnrollment(
			ctx,
			course.ID,
			user.ID,
		)
		if err != nil {
			return nil, err
		}

		if !enrolled {
			return nil, ErrAssignmentAccessForbidden
		}

		// 学生不能查出草稿作业。
		statuses = []string{
			model.AssignmentStatusPublished,
			model.AssignmentStatusClosed,
		}
	}

	limit, offset, err = normalizeAssignmentPagination(limit, offset)
	if err != nil {
		return nil, err
	}

	return s.assignmentRepository.ListByCourse(
		ctx,
		course.ID,
		statuses,
		limit,
		offset,
	)
}

// UpdateAssignmentDetails 校验管理权限、状态和版本，合并字段后更新草稿作业。
func (s *AssignmentService) UpdateAssignmentDetails(
	ctx context.Context,
	userID string,
	assignmentID string,
	input UpdateAssignmentDetailsInput,
) (*model.Assignment, error) {
	if !isValidAssignmentID(assignmentID) {
		return nil, ErrInvalidAssignmentID
	}

	if !input.TitleProvided &&
		!input.DescriptionProvided &&
		!input.DueAtProvided &&
		!input.MaxScoreProvided {
		return nil, ErrEmptyAssignmentUpdate
	}

	// 数据库版本号使用 INTEGER，保存时还需要再加一。
	if input.ExpectedVersion < 1 ||
		input.ExpectedVersion >= math.MaxInt32 {
		return nil, ErrInvalidAssignmentVersion
	}

	user, err := s.getActiveUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	assignment, err := s.assignmentRepository.GetByID(ctx, assignmentID)
	if err != nil {
		return nil, err
	}

	// 课程编号必须来自作业记录，不能由调用方另外指定。
	course, err := s.courseReader.GetByID(ctx, assignment.CourseID)
	if err != nil {
		return nil, err
	}

	if !canManageCourse(user, course) {
		return nil, ErrAssignmentUpdateForbidden
	}

	if course.Status == model.CourseStatusArchived {
		return nil, ErrArchivedCourseAssignmentUpdate
	}

	// 只明确允许草稿状态，其他状态一律拒绝。
	if assignment.Status != model.AssignmentStatusDraft {
		return nil, ErrAssignmentNotEditable
	}

	// 必须基于客户端看到的同一版本合并字段。
	if assignment.Version != input.ExpectedVersion {
		return nil, repository.ErrAssignmentUpdateConflict
	}

	title := assignment.Title
	if input.TitleProvided {
		if input.Title == nil {
			return nil, ErrInvalidAssignmentTitle
		}

		title, err = normalizeAssignmentTitle(*input.Title)
		if err != nil {
			return nil, err
		}
	}

	description := assignment.Description
	if input.DescriptionProvided {
		description = normalizeAssignmentDescription(input.Description)
	}

	dueAt := assignment.DueAt
	if input.DueAtProvided {
		if err := validateAssignmentDueAt(input.DueAt); err != nil {
			return nil, err
		}

		dueAt = input.DueAt
	}

	maxScore := assignment.MaxScore
	if input.MaxScoreProvided {
		maxScore, err = normalizeAssignmentMaxScore(input.MaxScore)
		if err != nil {
			return nil, err
		}
	}

	return s.assignmentRepository.UpdateDetails(
		ctx,
		assignment.ID,
		input.ExpectedVersion,
		title,
		description,
		dueAt,
		maxScore,
	)
}

// UpdateAssignmentStatus 检查权限、课程状态、版本和状态流转后修改作业状态。
func (s *AssignmentService) UpdateAssignmentStatus(
	ctx context.Context,
	userID string,
	assignmentID string,
	input UpdateAssignmentStatusInput,
) (*model.Assignment, error) {
	if !isValidAssignmentID(assignmentID) {
		return nil, ErrInvalidAssignmentID
	}

	// 接口只允许客户端请求发布或关闭，草稿状态不能作为目标状态。
	if input.Status != model.AssignmentStatusPublished &&
		input.Status != model.AssignmentStatusClosed {
		return nil, ErrInvalidAssignmentTargetStatus
	}

	// 数据库版本使用 INTEGER，更新成功时还需要再增加一次。
	if input.ExpectedVersion < 1 ||
		input.ExpectedVersion >= math.MaxInt32 {
		return nil, ErrInvalidAssignmentVersion
	}

	user, err := s.getActiveUser(ctx, userID)
	if err != nil {
		return nil, err
	}

	assignment, err := s.assignmentRepository.GetByID(
		ctx,
		assignmentID,
	)
	if err != nil {
		return nil, err
	}

	// 课程编号必须来自作业记录，不能由请求另外指定。
	course, err := s.courseReader.GetByID(
		ctx,
		assignment.CourseID,
	)
	if err != nil {
		return nil, err
	}

	if !canManageCourse(user, course) {
		return nil, ErrAssignmentStatusUpdateForbidden
	}

	if course.Status == model.CourseStatusArchived {
		return nil, ErrArchivedCourseAssignmentStatusUpdate
	}

	// 先确认客户端读取的版本仍然是当前版本。
	if assignment.Version != input.ExpectedVersion {
		return nil, repository.ErrAssignmentStatusConflict
	}

	// 只允许草稿发布，以及已发布作业关闭。
	validTransition :=
		assignment.Status == model.AssignmentStatusDraft &&
			input.Status == model.AssignmentStatusPublished ||
			assignment.Status == model.AssignmentStatusPublished &&
				input.Status == model.AssignmentStatusClosed

	if !validTransition {
		return nil, ErrInvalidAssignmentStatusTransition
	}

	return s.assignmentRepository.UpdateStatus(
		ctx,
		assignment.ID,
		input.ExpectedVersion,
		assignment.Status,
		input.Status,
	)
}

// normalizeAssignmentPagination 校验并规范化作业列表分页参数。
func normalizeAssignmentPagination(
	limit int,
	offset int,
) (int, int, error) {
	if limit == 0 {
		limit = DefaultAssignmentListLimit
	}

	if limit < 1 ||
		limit > MaxAssignmentListLimit ||
		offset < 0 {
		return 0, 0, ErrInvalidAssignmentPagination
	}

	return limit, offset, nil
}

// isValidAssignmentID 校验作业编号是否符合标准 UUID 字符串格式。
func isValidAssignmentID(assignmentID string) bool {
	if len(assignmentID) != 36 {
		return false
	}

	if assignmentID[8] != '-' ||
		assignmentID[13] != '-' ||
		assignmentID[18] != '-' ||
		assignmentID[23] != '-' {
		return false
	}

	// 仅去掉四个规定位置上的分隔符，其他位置必须全部为十六进制字符。
	hexValue := assignmentID[:8] +
		assignmentID[9:13] +
		assignmentID[14:18] +
		assignmentID[19:23] +
		assignmentID[24:]

	_, err := hex.DecodeString(hexValue)
	return err == nil
}

// getActiveUser 查询用户，并确认用户状态正常。
func (s *AssignmentService) getActiveUser(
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

	return user, nil
}

// normalizeAssignmentTitle 清理标题并校验字符长度。
func normalizeAssignmentTitle(title string) (string, error) {
	title = strings.TrimSpace(title)

	if !utf8.ValidString(title) {
		return "", ErrInvalidAssignmentTitle
	}

	length := utf8.RuneCountInString(title)
	if length < 1 || length > 120 {
		return "", ErrInvalidAssignmentTitle
	}

	return title, nil
}

// normalizeAssignmentDescription 清理描述，空描述转换为 nil。
func normalizeAssignmentDescription(description *string) *string {
	if description == nil {
		return nil
	}

	value := strings.TrimSpace(*description)
	if value == "" {
		return nil
	}

	return &value
}

// validateAssignmentDueAt 校验截止时间本身，不限制草稿使用过去时间。
func validateAssignmentDueAt(dueAt *time.Time) error {
	if dueAt == nil {
		return nil
	}

	// 限定常规接口时间的年份范围，避免后续响应编码失败。
	if dueAt.IsZero() || dueAt.Year() < 1 || dueAt.Year() > 9999 {
		return ErrInvalidAssignmentDueAt
	}

	return nil
}

// normalizeAssignmentMaxScore 将合法满分规范化为两位小数字符串。
func normalizeAssignmentMaxScore(maxScore *string) (*string, error) {
	if maxScore == nil {
		return nil, nil
	}

	value := strings.TrimSpace(*maxScore)

	integerPart, fractionalPart, hasDecimalPoint := strings.Cut(
		value,
		".",
	)

	if !isAssignmentScoreDigits(integerPart) {
		return nil, ErrInvalidAssignmentMaxScore
	}

	if hasDecimalPoint {
		if len(fractionalPart) < 1 ||
			len(fractionalPart) > 2 ||
			!isAssignmentScoreDigits(fractionalPart) {
			return nil, ErrInvalidAssignmentMaxScore
		}
	}

	// 去掉整数部分多余的前导零。
	integerPart = strings.TrimLeft(integerPart, "0")
	if integerPart == "" {
		integerPart = "0"
	}

	// 最多六位有效整数数字，对应数据库满分上限 999999.99。
	if len(integerPart) > 6 {
		return nil, ErrInvalidAssignmentMaxScore
	}

	// 整数补成 .00，一位小数补成两位小数。
	fractionalPart += strings.Repeat(
		"0",
		2-len(fractionalPart),
	)

	if integerPart == "0" && fractionalPart == "00" {
		return nil, ErrInvalidAssignmentMaxScore
	}

	normalized := integerPart + "." + fractionalPart
	return &normalized, nil
}

// isAssignmentScoreDigits 判断字符串是否仅包含半角数字 0～9。
func isAssignmentScoreDigits(value string) bool {
	if value == "" {
		return false
	}

	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}

	return true
}
