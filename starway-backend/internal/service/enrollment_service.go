package service

import (
	"context"
	"errors"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// ErrCourseEnrollmentForbidden 表示当前用户身份不允许作为学生选课。
var ErrCourseEnrollmentForbidden = errors.New(
	"course enrollment forbidden",
)

// ErrEnrollmentListingForbidden 表示当前用户无权查询学生选课列表。
var ErrEnrollmentListingForbidden = errors.New(
	"enrollment listing forbidden",
)

// EnrollmentUserReader 定义 EnrollmentService 查询当前用户所需要的能力。
type EnrollmentUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// EnrollmentRepository 定义 EnrollmentService 读写选课关系所需要的能力。
type EnrollmentRepository interface {
	Enroll(
		ctx context.Context,
		courseID string,
		studentID string,
	) (*model.CourseEnrollment, error)

	ListByStudent(
		ctx context.Context,
		studentID string,
		limit int,
		offset int,
	) ([]model.EnrolledCourse, error)
}

// EnrollmentService 负责学生选课相关的业务逻辑。
type EnrollmentService struct {
	userReader           EnrollmentUserReader
	enrollmentRepository EnrollmentRepository
}

// NewEnrollmentService 创建选课业务服务。
func NewEnrollmentService(
	userReader EnrollmentUserReader,
	enrollmentRepository EnrollmentRepository,
) *EnrollmentService {

	return &EnrollmentService{
		userReader:           userReader,
		enrollmentRepository: enrollmentRepository,
	}
}

// EnrollCourse 校验当前用户身份，并加入指定课程。
func (s *EnrollmentService) EnrollCourse(
	ctx context.Context,
	userID string,
	courseID string,
) (*model.CourseEnrollment, error) {

	if !isValidCourseID(
		courseID,
	) {
		return nil, ErrInvalidCourseID
	}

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

	if user.Role != model.UserRoleStudent {
		return nil, ErrCourseEnrollmentForbidden
	}

	return s.enrollmentRepository.Enroll(
		ctx,
		courseID,
		user.ID,
	)
}

// ListMyCourses 查询当前学生有效且可访问的已选课程。
func (s *EnrollmentService) ListMyCourses(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) ([]model.EnrolledCourse, error) {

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

	if user.Role != model.UserRoleStudent {
		return nil, ErrEnrollmentListingForbidden
	}

	limit, offset, err = normalizeCoursePagination(
		limit,
		offset,
	)

	if err != nil {
		return nil, err
	}

	return s.enrollmentRepository.ListByStudent(
		ctx,
		user.ID,
		limit,
		offset,
	)
}
