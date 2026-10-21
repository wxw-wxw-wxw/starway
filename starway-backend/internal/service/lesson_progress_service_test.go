package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

const (
	lessonProgressTestLessonID = "44444444-4444-4444-4444-444444444444"

	lessonProgressTestCourseID = "55555555-5555-5555-5555-555555555555"
)

type fakeProgressUserReader struct {
	called         bool
	receivedUserID string

	user *model.User
	err  error
}

func (f *fakeProgressUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	f.called = true
	f.receivedUserID = userID

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

type fakeProgressLessonReader struct {
	called           bool
	receivedLessonID string

	lesson *model.Lesson
	err    error
}

func (f *fakeProgressLessonReader) GetByID(
	ctx context.Context,
	lessonID string,
) (*model.Lesson, error) {

	f.called = true
	f.receivedLessonID = lessonID

	if f.err != nil {
		return nil, f.err
	}

	return f.lesson, nil
}

type fakeProgressCourseReader struct {
	called           bool
	receivedCourseID string

	course *model.Course
	err    error
}

func (f *fakeProgressCourseReader) GetByID(
	ctx context.Context,
	courseID string,
) (*model.Course, error) {

	f.called = true
	f.receivedCourseID = courseID

	if f.err != nil {
		return nil, f.err
	}

	return f.course, nil
}

type fakeProgressEnrollmentChecker struct {
	called            bool
	receivedCourseID  string
	receivedStudentID string

	exists bool
	err    error
}

func (f *fakeProgressEnrollmentChecker) HasActiveEnrollment(
	ctx context.Context,
	courseID string,
	studentID string,
) (bool, error) {

	f.called = true
	f.receivedCourseID = courseID
	f.receivedStudentID = studentID

	if f.err != nil {
		return false, f.err
	}

	return f.exists, nil
}

type fakeLessonProgressRepository struct {
	upsertCalled bool
	getCalled    bool

	receivedLessonID       string
	receivedStudentID      string
	receivedProgressSecond int
	receivedCompletedAt    *time.Time

	progress  *model.LessonProgress
	upsertErr error
	getErr    error
}

func (f *fakeLessonProgressRepository) Upsert(
	ctx context.Context,
	lessonID string,
	studentID string,
	progressSeconds int,
	completedAt *time.Time,
) (*model.LessonProgress, error) {

	f.upsertCalled = true
	f.receivedLessonID = lessonID
	f.receivedStudentID = studentID
	f.receivedProgressSecond = progressSeconds
	f.receivedCompletedAt = completedAt

	if f.upsertErr != nil {
		return nil, f.upsertErr
	}

	return f.progress, nil
}

func (f *fakeLessonProgressRepository) GetByLessonAndStudent(
	ctx context.Context,
	lessonID string,
	studentID string,
) (*model.LessonProgress, error) {

	f.getCalled = true
	f.receivedLessonID = lessonID
	f.receivedStudentID = studentID

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.progress, nil
}

type lessonProgressServiceFixture struct {
	service *LessonProgressService

	userReader         *fakeProgressUserReader
	lessonReader       *fakeProgressLessonReader
	courseReader       *fakeProgressCourseReader
	enrollmentChecker  *fakeProgressEnrollmentChecker
	progressRepository *fakeLessonProgressRepository
}

func newLessonProgressServiceFixture() *lessonProgressServiceFixture {

	durationSeconds := 600

	userReader := &fakeProgressUserReader{
		user: &model.User{
			ID:     "student-123",
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}

	lessonReader := &fakeProgressLessonReader{
		lesson: &model.Lesson{
			ID:              lessonProgressTestLessonID,
			CourseID:        lessonProgressTestCourseID,
			DurationSeconds: &durationSeconds,
		},
	}

	courseReader := &fakeProgressCourseReader{
		course: &model.Course{
			ID:     lessonProgressTestCourseID,
			Status: model.CourseStatusPublished,
		},
	}

	enrollmentChecker :=
		&fakeProgressEnrollmentChecker{
			exists: true,
		}

	progressRepository :=
		&fakeLessonProgressRepository{
			progress: &model.LessonProgress{
				ID:              "progress-123",
				LessonID:        lessonProgressTestLessonID,
				StudentID:       "student-123",
				ProgressSeconds: 120,
			},
		}

	return &lessonProgressServiceFixture{
		service: NewLessonProgressService(
			userReader,
			lessonReader,
			courseReader,
			enrollmentChecker,
			progressRepository,
		),
		userReader:         userReader,
		lessonReader:       lessonReader,
		courseReader:       courseReader,
		enrollmentChecker:  enrollmentChecker,
		progressRepository: progressRepository,
	}
}

func TestLessonProgressService_UpdateProgress(
	t *testing.T,
) {

	fixture := newLessonProgressServiceFixture()

	progress, err := fixture.service.UpdateProgress(
		context.Background(),
		"student-123",
		lessonProgressTestLessonID,
		UpdateLessonProgressInput{
			ProgressSeconds: 120,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if progress != fixture.progressRepository.progress {
		t.Fatal(
			"expected repository progress",
		)
	}

	if !fixture.progressRepository.upsertCalled {
		t.Fatal(
			"expected progress Upsert to be called",
		)
	}

	if fixture.progressRepository.receivedLessonID !=
		lessonProgressTestLessonID {

		t.Fatal(
			"unexpected lesson ID",
		)
	}

	if fixture.progressRepository.receivedStudentID !=
		"student-123" {

		t.Fatal(
			"unexpected student ID",
		)
	}

	if fixture.progressRepository.receivedProgressSecond != 120 {
		t.Fatal(
			"unexpected progress seconds",
		)
	}

	if fixture.progressRepository.receivedCompletedAt != nil {
		t.Fatal(
			"expected nil completion time",
		)
	}
}

func TestLessonProgressService_UpdateProgress_AutoCompletes(
	t *testing.T,
) {

	fixture := newLessonProgressServiceFixture()

	_, err := fixture.service.UpdateProgress(
		context.Background(),
		"student-123",
		lessonProgressTestLessonID,
		UpdateLessonProgressInput{
			ProgressSeconds: 650,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if fixture.progressRepository.receivedProgressSecond != 600 {
		t.Fatalf(
			"expected clamped progress 600, got %d",
			fixture.progressRepository.receivedProgressSecond,
		)
	}

	if fixture.progressRepository.receivedCompletedAt == nil {
		t.Fatal(
			"expected automatic completion time",
		)
	}
}

func TestLessonProgressService_UpdateProgress_ExplicitCompletion(
	t *testing.T,
) {

	fixture := newLessonProgressServiceFixture()

	fixture.lessonReader.lesson.DurationSeconds = nil

	_, err := fixture.service.UpdateProgress(
		context.Background(),
		"student-123",
		lessonProgressTestLessonID,
		UpdateLessonProgressInput{
			ProgressSeconds: 30,
			Completed:       true,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if fixture.progressRepository.receivedProgressSecond != 30 {
		t.Fatal(
			"unexpected progress seconds",
		)
	}

	if fixture.progressRepository.receivedCompletedAt == nil {
		t.Fatal(
			"expected explicit completion time",
		)
	}
}

func TestLessonProgressService_UpdateProgress_InvalidInput(
	t *testing.T,
) {

	tests := []struct {
		name     string
		lessonID string
		input    UpdateLessonProgressInput
		expected error
	}{
		{
			name:     "invalid_lesson_id",
			lessonID: "invalid-lesson-id",
			input: UpdateLessonProgressInput{
				ProgressSeconds: 10,
			},
			expected: ErrInvalidLessonID,
		},
		{
			name:     "negative_progress",
			lessonID: lessonProgressTestLessonID,
			input: UpdateLessonProgressInput{
				ProgressSeconds: -1,
			},
			expected: ErrInvalidProgressSeconds,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			fixture :=
				newLessonProgressServiceFixture()

			_, err := fixture.service.UpdateProgress(
				context.Background(),
				"student-123",
				test.lessonID,
				test.input,
			)

			if !errors.Is(
				err,
				test.expected,
			) {
				t.Fatalf(
					"expected %v, got %v",
					test.expected,
					err,
				)
			}

			if fixture.userReader.called ||
				fixture.progressRepository.upsertCalled {

				t.Fatal(
					"dependencies must not be called",
				)
			}
		})
	}
}

func TestLessonProgressService_UpdateProgress_ForbiddenRole(
	t *testing.T,
) {

	roles := []string{
		model.UserRoleTeacher,
		model.UserRoleAdmin,
	}

	for _, role := range roles {

		t.Run(role, func(t *testing.T) {

			fixture :=
				newLessonProgressServiceFixture()

			fixture.userReader.user.Role = role

			_, err := fixture.service.UpdateProgress(
				context.Background(),
				fixture.userReader.user.ID,
				lessonProgressTestLessonID,
				UpdateLessonProgressInput{
					ProgressSeconds: 30,
				},
			)

			if !errors.Is(
				err,
				ErrLessonProgressForbidden,
			) {
				t.Fatalf(
					"expected ErrLessonProgressForbidden, got %v",
					err,
				)
			}

			if fixture.lessonReader.called ||
				fixture.progressRepository.upsertCalled {

				t.Fatal(
					"lesson and progress repositories must not be called",
				)
			}
		})
	}
}

func TestLessonProgressService_UpdateProgress_UserDisabled(
	t *testing.T,
) {

	fixture := newLessonProgressServiceFixture()

	fixture.userReader.user.Status =
		model.UserStatusDisabled

	_, err := fixture.service.UpdateProgress(
		context.Background(),
		"student-123",
		lessonProgressTestLessonID,
		UpdateLessonProgressInput{
			ProgressSeconds: 30,
		},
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

	if fixture.lessonReader.called ||
		fixture.progressRepository.upsertCalled {

		t.Fatal(
			"lesson and progress repositories must not be called",
		)
	}
}

func TestLessonProgressService_UpdateProgress_Unavailable(
	t *testing.T,
) {

	tests := []struct {
		name                  string
		courseStatus          string
		enrollmentExists      bool
		expectEnrollmentCheck bool
	}{
		{
			name:                  "draft_course",
			courseStatus:          model.CourseStatusDraft,
			enrollmentExists:      true,
			expectEnrollmentCheck: false,
		},
		{
			name:                  "archived_course",
			courseStatus:          model.CourseStatusArchived,
			enrollmentExists:      true,
			expectEnrollmentCheck: false,
		},
		{
			name:                  "no_active_enrollment",
			courseStatus:          model.CourseStatusPublished,
			enrollmentExists:      false,
			expectEnrollmentCheck: true,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			fixture :=
				newLessonProgressServiceFixture()

			fixture.courseReader.course.Status =
				test.courseStatus

			fixture.enrollmentChecker.exists =
				test.enrollmentExists

			_, err := fixture.service.UpdateProgress(
				context.Background(),
				"student-123",
				lessonProgressTestLessonID,
				UpdateLessonProgressInput{
					ProgressSeconds: 30,
				},
			)

			if !errors.Is(
				err,
				ErrLessonProgressUnavailable,
			) {
				t.Fatalf(
					"expected ErrLessonProgressUnavailable, got %v",
					err,
				)
			}

			if fixture.enrollmentChecker.called !=
				test.expectEnrollmentCheck {

				t.Fatal(
					"unexpected enrollment check state",
				)
			}

			if fixture.progressRepository.upsertCalled {
				t.Fatal(
					"progress Upsert must not be called",
				)
			}
		})
	}
}

func TestLessonProgressService_UpdateProgress_DependencyError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"progress repository failed",
	)

	fixture := newLessonProgressServiceFixture()

	fixture.progressRepository.upsertErr =
		expectedErr

	_, err := fixture.service.UpdateProgress(
		context.Background(),
		"student-123",
		lessonProgressTestLessonID,
		UpdateLessonProgressInput{
			ProgressSeconds: 30,
		},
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
}

func TestLessonProgressService_GetProgress(
	t *testing.T,
) {

	fixture := newLessonProgressServiceFixture()

	progress, err := fixture.service.GetProgress(
		context.Background(),
		"student-123",
		lessonProgressTestLessonID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if progress != fixture.progressRepository.progress {
		t.Fatal(
			"expected repository progress",
		)
	}

	if !fixture.progressRepository.getCalled {
		t.Fatal(
			"expected progress Get to be called",
		)
	}

	if fixture.progressRepository.receivedLessonID !=
		lessonProgressTestLessonID {

		t.Fatal(
			"unexpected lesson ID",
		)
	}

	if fixture.progressRepository.receivedStudentID !=
		"student-123" {

		t.Fatal(
			"unexpected student ID",
		)
	}
}

func TestLessonProgressService_GetProgress_DependencyError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"progress lookup failed",
	)

	fixture := newLessonProgressServiceFixture()

	fixture.progressRepository.getErr =
		expectedErr

	_, err := fixture.service.GetProgress(
		context.Background(),
		"student-123",
		lessonProgressTestLessonID,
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
}
