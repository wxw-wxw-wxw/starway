package service

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// ErrLessonCreationForbidden 表示当前用户无权在指定课程中创建课时。
var ErrLessonCreationForbidden = errors.New(
	"lesson creation forbidden",
)

// ErrLessonAccessForbidden 表示当前用户无权查看指定课程的课时。
var ErrLessonAccessForbidden = errors.New(
	"lesson access forbidden",
)

// ErrArchivedCourseLessonCreation 表示已归档课程不能新增课时。
var ErrArchivedCourseLessonCreation = errors.New(
	"archived course cannot create lessons",
)

// ErrInvalidLessonTitle 表示课时标题不符合要求。
var ErrInvalidLessonTitle = errors.New(
	"invalid lesson title",
)

// ErrInvalidLessonPosition 表示课时位置不符合要求。
var ErrInvalidLessonPosition = errors.New(
	"invalid lesson position",
)

// ErrInvalidLessonDuration 表示课时时长不符合要求。
var ErrInvalidLessonDuration = errors.New(
	"invalid lesson duration",
)

// CreateLessonInput 表示创建课时所需的业务参数。
type CreateLessonInput struct {
	Title string

	Description *string

	VideoURL *string

	Position int

	DurationSeconds *int
}

// LessonUserReader 定义查询当前用户所需要的能力。
type LessonUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// LessonCourseReader 定义查询课时所属课程所需要的能力。
type LessonCourseReader interface {
	GetByID(
		ctx context.Context,
		courseID string,
	) (*model.Course, error)
}

// LessonRepository 定义课时数据读写能力。
type LessonRepository interface {
	Create(
		ctx context.Context,
		courseID string,
		title string,
		description *string,
		videoURL *string,
		position int,
		durationSeconds *int,
	) (*model.Lesson, error)

	ListByCourse(
		ctx context.Context,
		courseID string,
	) ([]model.Lesson, error)
}

// LessonEnrollmentChecker 定义检查学生有效选课关系所需要的能力。
type LessonEnrollmentChecker interface {
	HasActiveEnrollment(
		ctx context.Context,
		courseID string,
		studentID string,
	) (bool, error)
}

// LessonService 负责课时相关的业务逻辑。
type LessonService struct {
	userReader        LessonUserReader
	courseReader      LessonCourseReader
	lessonRepository  LessonRepository
	enrollmentChecker LessonEnrollmentChecker
}

// NewLessonService 创建课时业务服务。
func NewLessonService(
	userReader LessonUserReader,
	courseReader LessonCourseReader,
	lessonRepository LessonRepository,
	enrollmentChecker LessonEnrollmentChecker,
) *LessonService {

	return &LessonService{
		userReader:        userReader,
		courseReader:      courseReader,
		lessonRepository:  lessonRepository,
		enrollmentChecker: enrollmentChecker,
	}
}

// CreateLesson 校验课程管理权限和课时字段，并创建课时。
func (s *LessonService) CreateLesson(
	ctx context.Context,
	userID string,
	courseID string,
	input CreateLessonInput,
) (*model.Lesson, error) {

	if !isValidCourseID(
		courseID,
	) {
		return nil, ErrInvalidCourseID
	}

	user, err := s.getActiveUser(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	course, err := s.courseReader.GetByID(
		ctx,
		courseID,
	)

	if err != nil {
		return nil, err
	}

	if !canManageCourse(
		user,
		course,
	) {
		return nil, ErrLessonCreationForbidden
	}

	if course.Status == model.CourseStatusArchived {
		return nil, ErrArchivedCourseLessonCreation
	}

	title, err := normalizeLessonTitle(
		input.Title,
	)

	if err != nil {
		return nil, err
	}

	if err := validateLessonPosition(
		input.Position,
	); err != nil {

		return nil, err
	}

	if err := validateLessonDuration(
		input.DurationSeconds,
	); err != nil {

		return nil, err
	}

	description := normalizeOptionalLessonText(
		input.Description,
	)

	videoURL := normalizeOptionalLessonText(
		input.VideoURL,
	)

	return s.lessonRepository.Create(
		ctx,
		course.ID,
		title,
		description,
		videoURL,
		input.Position,
		input.DurationSeconds,
	)
}

// ListCourseLessons 检查课时访问权限，并返回课程的完整课时目录。
func (s *LessonService) ListCourseLessons(
	ctx context.Context,
	userID string,
	courseID string,
) ([]model.Lesson, error) {

	if !isValidCourseID(
		courseID,
	) {
		return nil, ErrInvalidCourseID
	}

	user, err := s.getActiveUser(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	course, err := s.courseReader.GetByID(
		ctx,
		courseID,
	)

	if err != nil {
		return nil, err
	}

	canViewLessons := canManageCourse(
		user,
		course,
	)

	if !canViewLessons &&
		user.Role == model.UserRoleStudent &&
		course.Status == model.CourseStatusPublished {

		canViewLessons, err =
			s.enrollmentChecker.HasActiveEnrollment(
				ctx,
				course.ID,
				user.ID,
			)

		if err != nil {
			return nil, err
		}
	}

	if !canViewLessons {
		return nil, ErrLessonAccessForbidden
	}

	return s.lessonRepository.ListByCourse(
		ctx,
		course.ID,
	)
}

// getActiveUser 查询用户并确认用户状态正常。
func (s *LessonService) getActiveUser(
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

	return user, nil
}

// normalizeLessonTitle 去除课时标题两侧空格并校验字符长度。
func normalizeLessonTitle(
	title string,
) (string, error) {

	title = strings.TrimSpace(
		title,
	)

	titleLength := utf8.RuneCountInString(
		title,
	)

	if titleLength < 1 ||
		titleLength > 120 {

		return "", ErrInvalidLessonTitle
	}

	return title, nil
}

// normalizeOptionalLessonText 去除可空课时文本两侧空格，空文本转换为 nil。
func normalizeOptionalLessonText(
	value *string,
) *string {

	if value == nil {
		return nil
	}

	trimmedValue := strings.TrimSpace(
		*value,
	)

	if trimmedValue == "" {
		return nil
	}

	return &trimmedValue
}

// validateLessonPosition 校验课时位置必须大于零。
func validateLessonPosition(
	position int,
) error {

	if position <= 0 {
		return ErrInvalidLessonPosition
	}

	return nil
}

// validateLessonDuration 校验可选课时时长必须大于零。
func validateLessonDuration(
	durationSeconds *int,
) error {

	if durationSeconds != nil &&
		*durationSeconds <= 0 {

		return ErrInvalidLessonDuration
	}

	return nil
}
