package service

import (
	"context"
	"errors"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

const enrollmentTestCourseID = "22222222-2222-2222-2222-222222222222"

type fakeEnrollmentUserReader struct {
	getByIDCalled  bool
	receivedUserID string

	user *model.User
	err  error
}

func (f *fakeEnrollmentUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	f.getByIDCalled = true
	f.receivedUserID = userID

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

type fakeEnrollmentRepository struct {
	enrollCalled bool

	receivedCourseID  string
	receivedStudentID string

	enrollment *model.CourseEnrollment
	err        error

	listByStudentCalled bool

	receivedListStudentID string
	receivedLimit         int
	receivedOffset        int

	enrolledCourses []model.EnrolledCourse
	listErr         error
}

func (f *fakeEnrollmentRepository) Enroll(
	ctx context.Context,
	courseID string,
	studentID string,
) (*model.CourseEnrollment, error) {

	f.enrollCalled = true
	f.receivedCourseID = courseID
	f.receivedStudentID = studentID

	if f.err != nil {
		return nil, f.err
	}

	return f.enrollment, nil
}

func (f *fakeEnrollmentRepository) ListByStudent(
	ctx context.Context,
	studentID string,
	limit int,
	offset int,
) ([]model.EnrolledCourse, error) {

	f.listByStudentCalled = true
	f.receivedListStudentID = studentID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.enrolledCourses, nil
}

func TestEnrollmentService_EnrollCourse(
	t *testing.T,
) {

	expectedEnrollment := &model.CourseEnrollment{
		ID:        "enrollment-123",
		CourseID:  enrollmentTestCourseID,
		StudentID: "student-123",
		Status:    model.EnrollmentStatusActive,
	}

	userReader := &fakeEnrollmentUserReader{
		user: &model.User{
			ID:     "student-123",
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}

	enrollmentRepository := &fakeEnrollmentRepository{
		enrollment: expectedEnrollment,
	}

	enrollmentService := NewEnrollmentService(
		userReader,
		enrollmentRepository,
	)

	enrollment, err := enrollmentService.EnrollCourse(
		context.Background(),
		"student-123",
		enrollmentTestCourseID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !userReader.getByIDCalled {
		t.Fatal(
			"expected user GetByID to be called",
		)
	}

	if userReader.receivedUserID != "student-123" {
		t.Fatalf(
			"expected user ID student-123, got %s",
			userReader.receivedUserID,
		)
	}

	if !enrollmentRepository.enrollCalled {
		t.Fatal(
			"expected repository Enroll to be called",
		)
	}

	if enrollmentRepository.receivedCourseID !=
		enrollmentTestCourseID {

		t.Fatalf(
			"expected course ID %s, got %s",
			enrollmentTestCourseID,
			enrollmentRepository.receivedCourseID,
		)
	}

	if enrollmentRepository.receivedStudentID !=
		"student-123" {

		t.Fatalf(
			"expected student ID student-123, got %s",
			enrollmentRepository.receivedStudentID,
		)
	}

	if enrollment != expectedEnrollment {
		t.Fatal(
			"expected service to return repository enrollment",
		)
	}
}

func TestEnrollmentService_EnrollCourse_InvalidCourseID(
	t *testing.T,
) {

	tests := []string{
		"",
		"not-a-uuid",
		"22222222-2222-2222-2222-22222222222z",
	}

	for _, courseID := range tests {

		t.Run(courseID, func(t *testing.T) {

			userReader := &fakeEnrollmentUserReader{}

			enrollmentRepository :=
				&fakeEnrollmentRepository{}

			enrollmentService := NewEnrollmentService(
				userReader,
				enrollmentRepository,
			)

			_, err := enrollmentService.EnrollCourse(
				context.Background(),
				"student-123",
				courseID,
			)

			if !errors.Is(
				err,
				ErrInvalidCourseID,
			) {
				t.Fatalf(
					"expected ErrInvalidCourseID, got %v",
					err,
				)
			}

			if userReader.getByIDCalled {
				t.Fatal(
					"user GetByID must not be called",
				)
			}

			if enrollmentRepository.enrollCalled {
				t.Fatal(
					"repository Enroll must not be called",
				)
			}
		})
	}
}

func TestEnrollmentService_EnrollCourse_ForbiddenRole(
	t *testing.T,
) {

	roles := []string{
		model.UserRoleTeacher,
		model.UserRoleAdmin,
	}

	for _, role := range roles {

		t.Run(role, func(t *testing.T) {

			userReader := &fakeEnrollmentUserReader{
				user: &model.User{
					ID:     "user-123",
					Role:   role,
					Status: model.UserStatusActive,
				},
			}

			enrollmentRepository :=
				&fakeEnrollmentRepository{}

			enrollmentService := NewEnrollmentService(
				userReader,
				enrollmentRepository,
			)

			_, err := enrollmentService.EnrollCourse(
				context.Background(),
				"user-123",
				enrollmentTestCourseID,
			)

			if !errors.Is(
				err,
				ErrCourseEnrollmentForbidden,
			) {
				t.Fatalf(
					"expected ErrCourseEnrollmentForbidden, got %v",
					err,
				)
			}

			if enrollmentRepository.enrollCalled {
				t.Fatal(
					"repository Enroll must not be called",
				)
			}
		})
	}
}

func TestEnrollmentService_EnrollCourse_UserDisabled(
	t *testing.T,
) {

	userReader := &fakeEnrollmentUserReader{
		user: &model.User{
			ID:     "student-123",
			Role:   model.UserRoleStudent,
			Status: model.UserStatusDisabled,
		},
	}

	enrollmentRepository := &fakeEnrollmentRepository{}

	enrollmentService := NewEnrollmentService(
		userReader,
		enrollmentRepository,
	)

	_, err := enrollmentService.EnrollCourse(
		context.Background(),
		"student-123",
		enrollmentTestCourseID,
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if enrollmentRepository.enrollCalled {
		t.Fatal(
			"repository Enroll must not be called",
		)
	}
}

func TestEnrollmentService_EnrollCourse_UserReaderError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"get user failed",
	)

	userReader := &fakeEnrollmentUserReader{
		err: expectedErr,
	}

	enrollmentRepository := &fakeEnrollmentRepository{}

	enrollmentService := NewEnrollmentService(
		userReader,
		enrollmentRepository,
	)

	_, err := enrollmentService.EnrollCourse(
		context.Background(),
		"student-123",
		enrollmentTestCourseID,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected user reader error, got %v",
			err,
		)
	}

	if enrollmentRepository.enrollCalled {
		t.Fatal(
			"repository Enroll must not be called",
		)
	}
}

func TestEnrollmentService_EnrollCourse_RepositoryErrors(
	t *testing.T,
) {

	tests := []struct {
		name string
		err  error
	}{
		{
			name: "course_not_found",
			err:  repository.ErrCourseNotFound,
		},
		{
			name: "course_not_open",
			err:  repository.ErrCourseNotOpenForEnrollment,
		},
		{
			name: "already_enrolled",
			err:  repository.ErrEnrollmentAlreadyExists,
		},
		{
			name: "capacity_reached",
			err:  repository.ErrCourseCapacityReached,
		},
		{
			name: "internal_error",
			err: errors.New(
				"enrollment repository failed",
			),
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			userReader := &fakeEnrollmentUserReader{
				user: &model.User{
					ID:     "student-123",
					Role:   model.UserRoleStudent,
					Status: model.UserStatusActive,
				},
			}

			enrollmentRepository :=
				&fakeEnrollmentRepository{
					err: test.err,
				}

			enrollmentService := NewEnrollmentService(
				userReader,
				enrollmentRepository,
			)

			_, err := enrollmentService.EnrollCourse(
				context.Background(),
				"student-123",
				enrollmentTestCourseID,
			)

			if !errors.Is(
				err,
				test.err,
			) {
				t.Fatalf(
					"expected %v, got %v",
					test.err,
					err,
				)
			}

			if !enrollmentRepository.enrollCalled {
				t.Fatal(
					"expected repository Enroll to be called",
				)
			}
		})
	}
}

func TestEnrollmentService_ListMyCourses(
	t *testing.T,
) {

	expectedCourses := []model.EnrolledCourse{
		{
			Enrollment: model.CourseEnrollment{
				ID:        "enrollment-1",
				CourseID:  "course-1",
				StudentID: "student-123",
				Status:    model.EnrollmentStatusActive,
			},
			Course: model.Course{
				ID:     "course-1",
				Title:  "Go Backend",
				Status: model.CourseStatusPublished,
			},
		},
		{
			Enrollment: model.CourseEnrollment{
				ID:        "enrollment-2",
				CourseID:  "course-2",
				StudentID: "student-123",
				Status:    model.EnrollmentStatusActive,
			},
			Course: model.Course{
				ID:     "course-2",
				Title:  "AI Learning",
				Status: model.CourseStatusPublished,
			},
		},
	}

	userReader := &fakeEnrollmentUserReader{
		user: &model.User{
			ID:     "student-123",
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}

	enrollmentRepository := &fakeEnrollmentRepository{
		enrolledCourses: expectedCourses,
	}

	enrollmentService := NewEnrollmentService(
		userReader,
		enrollmentRepository,
	)

	courses, err := enrollmentService.ListMyCourses(
		context.Background(),
		"student-123",
		10,
		5,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !userReader.getByIDCalled {
		t.Fatal(
			"expected user GetByID to be called",
		)
	}

	if userReader.receivedUserID != "student-123" {
		t.Fatalf(
			"expected student ID student-123, got %s",
			userReader.receivedUserID,
		)
	}

	if !enrollmentRepository.listByStudentCalled {
		t.Fatal(
			"expected ListByStudent to be called",
		)
	}

	if enrollmentRepository.receivedListStudentID !=
		"student-123" {

		t.Fatalf(
			"expected student ID student-123, got %s",
			enrollmentRepository.receivedListStudentID,
		)
	}

	if enrollmentRepository.receivedLimit != 10 {
		t.Fatalf(
			"expected limit 10, got %d",
			enrollmentRepository.receivedLimit,
		)
	}

	if enrollmentRepository.receivedOffset != 5 {
		t.Fatalf(
			"expected offset 5, got %d",
			enrollmentRepository.receivedOffset,
		)
	}

	if len(courses) != 2 {
		t.Fatalf(
			"expected 2 enrolled courses, got %d",
			len(courses),
		)
	}

	if courses[0].Course.ID != "course-1" {
		t.Fatalf(
			"expected first course course-1, got %s",
			courses[0].Course.ID,
		)
	}

	if courses[0].Enrollment.ID != "enrollment-1" {
		t.Fatalf(
			"expected first enrollment enrollment-1, got %s",
			courses[0].Enrollment.ID,
		)
	}
}

func TestEnrollmentService_ListMyCourses_DefaultPagination(
	t *testing.T,
) {

	enrollmentRepository := &fakeEnrollmentRepository{
		enrolledCourses: []model.EnrolledCourse{},
	}

	enrollmentService := NewEnrollmentService(
		&fakeEnrollmentUserReader{
			user: &model.User{
				ID:     "student-123",
				Role:   model.UserRoleStudent,
				Status: model.UserStatusActive,
			},
		},
		enrollmentRepository,
	)

	_, err := enrollmentService.ListMyCourses(
		context.Background(),
		"student-123",
		0,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if enrollmentRepository.receivedLimit !=
		DefaultCourseListLimit {

		t.Fatalf(
			"expected default limit %d, got %d",
			DefaultCourseListLimit,
			enrollmentRepository.receivedLimit,
		)
	}

	if enrollmentRepository.receivedOffset != 0 {
		t.Fatalf(
			"expected offset 0, got %d",
			enrollmentRepository.receivedOffset,
		)
	}
}

func TestEnrollmentService_ListMyCourses_Empty(
	t *testing.T,
) {

	enrollmentRepository := &fakeEnrollmentRepository{
		enrolledCourses: make(
			[]model.EnrolledCourse,
			0,
		),
	}

	enrollmentService := NewEnrollmentService(
		&fakeEnrollmentUserReader{
			user: &model.User{
				ID:     "student-123",
				Role:   model.UserRoleStudent,
				Status: model.UserStatusActive,
			},
		},
		enrollmentRepository,
	)

	courses, err := enrollmentService.ListMyCourses(
		context.Background(),
		"student-123",
		20,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if courses == nil {
		t.Fatal(
			"expected empty non-nil enrolled course slice",
		)
	}

	if len(courses) != 0 {
		t.Fatalf(
			"expected empty list, got %d",
			len(courses),
		)
	}
}

func TestEnrollmentService_ListMyCourses_ForbiddenRole(
	t *testing.T,
) {

	roles := []string{
		model.UserRoleTeacher,
		model.UserRoleAdmin,
	}

	for _, role := range roles {

		t.Run(role, func(t *testing.T) {

			enrollmentRepository :=
				&fakeEnrollmentRepository{}

			enrollmentService := NewEnrollmentService(
				&fakeEnrollmentUserReader{
					user: &model.User{
						ID:     "user-123",
						Role:   role,
						Status: model.UserStatusActive,
					},
				},
				enrollmentRepository,
			)

			_, err := enrollmentService.ListMyCourses(
				context.Background(),
				"user-123",
				20,
				0,
			)

			if !errors.Is(
				err,
				ErrEnrollmentListingForbidden,
			) {
				t.Fatalf(
					"expected ErrEnrollmentListingForbidden, got %v",
					err,
				)
			}

			if enrollmentRepository.listByStudentCalled {
				t.Fatal(
					"ListByStudent must not be called",
				)
			}
		})
	}
}

func TestEnrollmentService_ListMyCourses_UserDisabled(
	t *testing.T,
) {

	enrollmentRepository := &fakeEnrollmentRepository{}

	enrollmentService := NewEnrollmentService(
		&fakeEnrollmentUserReader{
			user: &model.User{
				ID:     "student-123",
				Role:   model.UserRoleStudent,
				Status: model.UserStatusDisabled,
			},
		},
		enrollmentRepository,
	)

	_, err := enrollmentService.ListMyCourses(
		context.Background(),
		"student-123",
		20,
		0,
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if enrollmentRepository.listByStudentCalled {
		t.Fatal(
			"ListByStudent must not be called",
		)
	}
}

func TestEnrollmentService_ListMyCourses_InvalidPagination(
	t *testing.T,
) {

	tests := []struct {
		name   string
		limit  int
		offset int
	}{
		{
			name:   "negative_limit",
			limit:  -1,
			offset: 0,
		},
		{
			name:   "limit_too_large",
			limit:  MaxCourseListLimit + 1,
			offset: 0,
		},
		{
			name:   "negative_offset",
			limit:  20,
			offset: -1,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			enrollmentRepository :=
				&fakeEnrollmentRepository{}

			enrollmentService := NewEnrollmentService(
				&fakeEnrollmentUserReader{
					user: &model.User{
						ID:     "student-123",
						Role:   model.UserRoleStudent,
						Status: model.UserStatusActive,
					},
				},
				enrollmentRepository,
			)

			_, err := enrollmentService.ListMyCourses(
				context.Background(),
				"student-123",
				test.limit,
				test.offset,
			)

			if !errors.Is(
				err,
				ErrInvalidCoursePagination,
			) {
				t.Fatalf(
					"expected ErrInvalidCoursePagination, got %v",
					err,
				)
			}

			if enrollmentRepository.listByStudentCalled {
				t.Fatal(
					"ListByStudent must not be called",
				)
			}
		})
	}
}

func TestEnrollmentService_ListMyCourses_UserReaderError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"get user failed",
	)

	enrollmentRepository := &fakeEnrollmentRepository{}

	enrollmentService := NewEnrollmentService(
		&fakeEnrollmentUserReader{
			err: expectedErr,
		},
		enrollmentRepository,
	)

	_, err := enrollmentService.ListMyCourses(
		context.Background(),
		"student-123",
		20,
		0,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected user reader error, got %v",
			err,
		)
	}

	if enrollmentRepository.listByStudentCalled {
		t.Fatal(
			"ListByStudent must not be called",
		)
	}
}

func TestEnrollmentService_ListMyCourses_RepositoryError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"list enrolled courses failed",
	)

	enrollmentRepository := &fakeEnrollmentRepository{
		listErr: expectedErr,
	}

	enrollmentService := NewEnrollmentService(
		&fakeEnrollmentUserReader{
			user: &model.User{
				ID:     "student-123",
				Role:   model.UserRoleStudent,
				Status: model.UserStatusActive,
			},
		},
		enrollmentRepository,
	)

	_, err := enrollmentService.ListMyCourses(
		context.Background(),
		"student-123",
		20,
		0,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected repository error, got %v",
			err,
		)
	}

	if !enrollmentRepository.listByStudentCalled {
		t.Fatal(
			"expected ListByStudent to be called",
		)
	}
}
