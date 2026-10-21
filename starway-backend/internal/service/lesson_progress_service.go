package service

import (
	"context"
	"errors"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// ErrInvalidLessonID 表示课时 ID 格式不正确。
var ErrInvalidLessonID = errors.New(
	"invalid lesson ID",
)

// ErrLessonProgressForbidden 表示当前用户身份不能操作学习进度。
var ErrLessonProgressForbidden = errors.New(
	"lesson progress forbidden",
)

// ErrLessonProgressUnavailable 表示当前课时不允许该学生学习。
var ErrLessonProgressUnavailable = errors.New(
	"lesson progress unavailable",
)

// ErrInvalidProgressSeconds 表示学习进度秒数不符合要求。
var ErrInvalidProgressSeconds = errors.New(
	"invalid progress seconds",
)

// UpdateLessonProgressInput 表示更新课时进度所需的业务参数。
type UpdateLessonProgressInput struct {
	ProgressSeconds int

	Completed bool
}

// LessonProgressUserReader 定义查询当前用户所需要的能力。
type LessonProgressUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// LessonProgressLessonReader 定义查询课时所需要的能力。
type LessonProgressLessonReader interface {
	GetByID(
		ctx context.Context,
		lessonID string,
	) (*model.Lesson, error)
}

// LessonProgressCourseReader 定义查询课时所属课程所需要的能力。
type LessonProgressCourseReader interface {
	GetByID(
		ctx context.Context,
		courseID string,
	) (*model.Course, error)
}

// LessonProgressEnrollmentChecker 定义检查有效选课关系所需要的能力。
type LessonProgressEnrollmentChecker interface {
	HasActiveEnrollment(
		ctx context.Context,
		courseID string,
		studentID string,
	) (bool, error)
}

// LessonProgressRepository 定义学习进度数据读写能力。
type LessonProgressRepository interface {
	Upsert(
		ctx context.Context,
		lessonID string,
		studentID string,
		progressSeconds int,
		completedAt *time.Time,
	) (*model.LessonProgress, error)

	GetByLessonAndStudent(
		ctx context.Context,
		lessonID string,
		studentID string,
	) (*model.LessonProgress, error)
}

// LessonProgressService 负责学生课时进度相关的业务逻辑。
type LessonProgressService struct {
	userReader         LessonProgressUserReader
	lessonReader       LessonProgressLessonReader
	courseReader       LessonProgressCourseReader
	enrollmentChecker  LessonProgressEnrollmentChecker
	progressRepository LessonProgressRepository
}

// NewLessonProgressService 创建课时进度业务服务。
func NewLessonProgressService(
	userReader LessonProgressUserReader,
	lessonReader LessonProgressLessonReader,
	courseReader LessonProgressCourseReader,
	enrollmentChecker LessonProgressEnrollmentChecker,
	progressRepository LessonProgressRepository,
) *LessonProgressService {

	return &LessonProgressService{
		userReader:         userReader,
		lessonReader:       lessonReader,
		courseReader:       courseReader,
		enrollmentChecker:  enrollmentChecker,
		progressRepository: progressRepository,
	}
}

// UpdateProgress 校验学习权限，并创建或更新当前学生的课时进度。
func (s *LessonProgressService) UpdateProgress(
	ctx context.Context,
	userID string,
	lessonID string,
	input UpdateLessonProgressInput,
) (*model.LessonProgress, error) {

	if !isValidLessonID(
		lessonID,
	) {
		return nil, ErrInvalidLessonID
	}

	if input.ProgressSeconds < 0 {
		return nil, ErrInvalidProgressSeconds
	}

	student, lesson, err :=
		s.authorizeStudentLesson(
			ctx,
			userID,
			lessonID,
		)

	if err != nil {
		return nil, err
	}

	progressSeconds := input.ProgressSeconds
	completed := input.Completed

	if lesson.DurationSeconds != nil &&
		progressSeconds >= *lesson.DurationSeconds {

		progressSeconds = *lesson.DurationSeconds
		completed = true
	}

	var completedAt *time.Time

	if completed {

		completedAtValue := time.Now().
			UTC()

		completedAt = &completedAtValue
	}

	return s.progressRepository.Upsert(
		ctx,
		lesson.ID,
		student.ID,
		progressSeconds,
		completedAt,
	)
}

// GetProgress 查询当前学生在指定课时中的学习进度。
func (s *LessonProgressService) GetProgress(
	ctx context.Context,
	userID string,
	lessonID string,
) (*model.LessonProgress, error) {

	student, lesson, err :=
		s.authorizeStudentLesson(
			ctx,
			userID,
			lessonID,
		)

	if err != nil {
		return nil, err
	}

	return s.progressRepository.GetByLessonAndStudent(
		ctx,
		lesson.ID,
		student.ID,
	)
}

// authorizeStudentLesson 校验学生是否有权学习指定课时。
func (s *LessonProgressService) authorizeStudentLesson(
	ctx context.Context,
	userID string,
	lessonID string,
) (*model.User, *model.Lesson, error) {

	if !isValidLessonID(
		lessonID,
	) {
		return nil, nil, ErrInvalidLessonID
	}

	user, err := s.userReader.GetByID(
		ctx,
		userID,
	)

	if err != nil {
		return nil, nil, err
	}

	if user.Status != model.UserStatusActive {
		return nil, nil, ErrUserDisabled
	}

	if user.Role != model.UserRoleStudent {
		return nil, nil, ErrLessonProgressForbidden
	}

	lesson, err := s.lessonReader.GetByID(
		ctx,
		lessonID,
	)

	if err != nil {
		return nil, nil, err
	}

	course, err := s.courseReader.GetByID(
		ctx,
		lesson.CourseID,
	)

	if err != nil {
		return nil, nil, err
	}

	if course.Status != model.CourseStatusPublished {
		return nil, nil, ErrLessonProgressUnavailable
	}

	enrolled, err :=
		s.enrollmentChecker.HasActiveEnrollment(
			ctx,
			course.ID,
			user.ID,
		)

	if err != nil {
		return nil, nil, err
	}

	if !enrolled {
		return nil, nil, ErrLessonProgressUnavailable
	}

	return user, lesson, nil
}

// isValidLessonID 判断课时 ID 是否符合 UUID 字符串格式。
func isValidLessonID(
	lessonID string,
) bool {

	return isValidCourseID(
		lessonID,
	)
}
