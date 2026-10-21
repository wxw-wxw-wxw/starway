package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

const lessonTestCourseID = "33333333-3333-3333-3333-333333333333"

type fakeLessonUserReader struct {
	called         bool
	receivedUserID string

	user *model.User
	err  error
}

func (f *fakeLessonUserReader) GetByID(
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

type fakeLessonCourseReader struct {
	called           bool
	receivedCourseID string

	course *model.Course
	err    error
}

func (f *fakeLessonCourseReader) GetByID(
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

type fakeLessonRepository struct {
	createCalled bool

	receivedCourseID       string
	receivedTitle          string
	receivedDescription    *string
	receivedVideoURL       *string
	receivedPosition       int
	receivedDurationSecond *int

	lesson    *model.Lesson
	createErr error

	listCalled   bool
	listCourseID string
	lessons      []model.Lesson
	listErr      error
}

func (f *fakeLessonRepository) Create(
	ctx context.Context,
	courseID string,
	title string,
	description *string,
	videoURL *string,
	position int,
	durationSeconds *int,
) (*model.Lesson, error) {

	f.createCalled = true
	f.receivedCourseID = courseID
	f.receivedTitle = title
	f.receivedDescription = description
	f.receivedVideoURL = videoURL
	f.receivedPosition = position
	f.receivedDurationSecond = durationSeconds

	if f.createErr != nil {
		return nil, f.createErr
	}

	return f.lesson, nil
}

func (f *fakeLessonRepository) ListByCourse(
	ctx context.Context,
	courseID string,
) ([]model.Lesson, error) {

	f.listCalled = true
	f.listCourseID = courseID

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.lessons, nil
}

type fakeLessonEnrollmentChecker struct {
	called            bool
	receivedCourseID  string
	receivedStudentID string

	exists bool
	err    error
}

func (f *fakeLessonEnrollmentChecker) HasActiveEnrollment(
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

func TestLessonService_CreateLesson(
	t *testing.T,
) {

	expectedLesson := &model.Lesson{
		ID:       "lesson-123",
		CourseID: lessonTestCourseID,
		Title:    "Go 项目结构",
		Position: 1,
	}

	userReader := &fakeLessonUserReader{
		user: activeLessonUser(
			"teacher-123",
			model.UserRoleTeacher,
		),
	}

	courseReader := &fakeLessonCourseReader{
		course: &model.Course{
			ID:        lessonTestCourseID,
			TeacherID: "teacher-123",
			Status:    model.CourseStatusDraft,
		},
	}

	lessonRepository := &fakeLessonRepository{
		lesson: expectedLesson,
	}

	service := NewLessonService(
		userReader,
		courseReader,
		lessonRepository,
		&fakeLessonEnrollmentChecker{},
	)

	description := "  介绍 Go 项目结构  "
	videoURL := "  https://example.com/video  "
	durationSeconds := 600

	lesson, err := service.CreateLesson(
		context.Background(),
		"teacher-123",
		lessonTestCourseID,
		CreateLessonInput{
			Title:           "  Go 项目结构  ",
			Description:     &description,
			VideoURL:        &videoURL,
			Position:        1,
			DurationSeconds: &durationSeconds,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if !lessonRepository.createCalled {
		t.Fatal(
			"expected lesson Create to be called",
		)
	}

	if lessonRepository.receivedCourseID !=
		lessonTestCourseID {

		t.Fatal(
			"unexpected course ID",
		)
	}

	if lessonRepository.receivedTitle !=
		"Go 项目结构" {

		t.Fatalf(
			"expected trimmed title, got %s",
			lessonRepository.receivedTitle,
		)
	}

	if lessonRepository.receivedDescription == nil ||
		*lessonRepository.receivedDescription !=
			"介绍 Go 项目结构" {

		t.Fatal(
			"expected trimmed description",
		)
	}

	if lessonRepository.receivedVideoURL == nil ||
		*lessonRepository.receivedVideoURL !=
			"https://example.com/video" {

		t.Fatal(
			"expected trimmed video URL",
		)
	}

	if lessonRepository.receivedPosition != 1 {
		t.Fatal(
			"unexpected lesson position",
		)
	}

	if lessonRepository.receivedDurationSecond == nil ||
		*lessonRepository.receivedDurationSecond != 600 {

		t.Fatal(
			"unexpected lesson duration",
		)
	}

	if lesson != expectedLesson {
		t.Fatal(
			"expected repository lesson",
		)
	}
}

func TestLessonService_CreateLesson_EmptyOptionalFields(
	t *testing.T,
) {

	description := "   "
	videoURL := "\t"

	lessonRepository := &fakeLessonRepository{
		lesson: &model.Lesson{},
	}

	service := NewLessonService(
		&fakeLessonUserReader{
			user: activeLessonUser(
				"teacher-123",
				model.UserRoleTeacher,
			),
		},
		&fakeLessonCourseReader{
			course: &model.Course{
				ID:        lessonTestCourseID,
				TeacherID: "teacher-123",
				Status:    model.CourseStatusDraft,
			},
		},
		lessonRepository,
		&fakeLessonEnrollmentChecker{},
	)

	_, err := service.CreateLesson(
		context.Background(),
		"teacher-123",
		lessonTestCourseID,
		CreateLessonInput{
			Title:       "Text Lesson",
			Description: &description,
			VideoURL:    &videoURL,
			Position:    1,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if lessonRepository.receivedDescription != nil {
		t.Fatal(
			"expected nil description",
		)
	}

	if lessonRepository.receivedVideoURL != nil {
		t.Fatal(
			"expected nil video URL",
		)
	}
}

func TestLessonService_CreateLesson_Admin(
	t *testing.T,
) {

	lessonRepository := &fakeLessonRepository{
		lesson: &model.Lesson{},
	}

	service := NewLessonService(
		&fakeLessonUserReader{
			user: activeLessonUser(
				"admin-123",
				model.UserRoleAdmin,
			),
		},
		&fakeLessonCourseReader{
			course: &model.Course{
				ID:        lessonTestCourseID,
				TeacherID: "teacher-123",
				Status:    model.CourseStatusPublished,
			},
		},
		lessonRepository,
		&fakeLessonEnrollmentChecker{},
	)

	_, err := service.CreateLesson(
		context.Background(),
		"admin-123",
		lessonTestCourseID,
		CreateLessonInput{
			Title:    "Admin Lesson",
			Position: 1,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if !lessonRepository.createCalled {
		t.Fatal(
			"expected admin to create lesson",
		)
	}
}

func TestLessonService_CreateLesson_Forbidden(
	t *testing.T,
) {

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "student",
			userID: "student-123",
			role:   model.UserRoleStudent,
		},
		{
			name:   "other_teacher",
			userID: "other-teacher-123",
			role:   model.UserRoleTeacher,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			lessonRepository :=
				&fakeLessonRepository{}

			service := NewLessonService(
				&fakeLessonUserReader{
					user: activeLessonUser(
						test.userID,
						test.role,
					),
				},
				&fakeLessonCourseReader{
					course: &model.Course{
						ID:        lessonTestCourseID,
						TeacherID: "owner-123",
						Status:    model.CourseStatusDraft,
					},
				},
				lessonRepository,
				&fakeLessonEnrollmentChecker{},
			)

			_, err := service.CreateLesson(
				context.Background(),
				test.userID,
				lessonTestCourseID,
				CreateLessonInput{
					Title:    "Forbidden Lesson",
					Position: 1,
				},
			)

			if !errors.Is(
				err,
				ErrLessonCreationForbidden,
			) {
				t.Fatalf(
					"expected ErrLessonCreationForbidden, got %v",
					err,
				)
			}

			if lessonRepository.createCalled {
				t.Fatal(
					"lesson Create must not be called",
				)
			}
		})
	}
}

func TestLessonService_CreateLesson_Archived(
	t *testing.T,
) {

	lessonRepository := &fakeLessonRepository{}

	service := NewLessonService(
		&fakeLessonUserReader{
			user: activeLessonUser(
				"teacher-123",
				model.UserRoleTeacher,
			),
		},
		&fakeLessonCourseReader{
			course: &model.Course{
				ID:        lessonTestCourseID,
				TeacherID: "teacher-123",
				Status:    model.CourseStatusArchived,
			},
		},
		lessonRepository,
		&fakeLessonEnrollmentChecker{},
	)

	_, err := service.CreateLesson(
		context.Background(),
		"teacher-123",
		lessonTestCourseID,
		CreateLessonInput{
			Title:    "Archived Lesson",
			Position: 1,
		},
	)

	if !errors.Is(
		err,
		ErrArchivedCourseLessonCreation,
	) {
		t.Fatalf(
			"expected ErrArchivedCourseLessonCreation, got %v",
			err,
		)
	}

	if lessonRepository.createCalled {
		t.Fatal(
			"archived course must not create lessons",
		)
	}
}

func TestLessonService_CreateLesson_InvalidCourseID(
	t *testing.T,
) {

	userReader := &fakeLessonUserReader{}
	courseReader := &fakeLessonCourseReader{}
	lessonRepository := &fakeLessonRepository{}

	service := NewLessonService(
		userReader,
		courseReader,
		lessonRepository,
		&fakeLessonEnrollmentChecker{},
	)

	_, err := service.CreateLesson(
		context.Background(),
		"teacher-123",
		"invalid-course-id",
		CreateLessonInput{
			Title:    "Lesson",
			Position: 1,
		},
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

	if userReader.called ||
		courseReader.called ||
		lessonRepository.createCalled {

		t.Fatal(
			"dependencies must not be called",
		)
	}
}

func TestLessonService_CreateLesson_InvalidFields(
	t *testing.T,
) {

	longTitle := strings.Repeat(
		"课",
		121,
	)

	zeroDuration := 0
	negativeDuration := -1

	tests := []struct {
		name     string
		input    CreateLessonInput
		expected error
	}{
		{
			name: "blank_title",
			input: CreateLessonInput{
				Title:    "   ",
				Position: 1,
			},
			expected: ErrInvalidLessonTitle,
		},
		{
			name: "long_title",
			input: CreateLessonInput{
				Title:    longTitle,
				Position: 1,
			},
			expected: ErrInvalidLessonTitle,
		},
		{
			name: "zero_position",
			input: CreateLessonInput{
				Title:    "Lesson",
				Position: 0,
			},
			expected: ErrInvalidLessonPosition,
		},
		{
			name: "negative_position",
			input: CreateLessonInput{
				Title:    "Lesson",
				Position: -1,
			},
			expected: ErrInvalidLessonPosition,
		},
		{
			name: "zero_duration",
			input: CreateLessonInput{
				Title:           "Lesson",
				Position:        1,
				DurationSeconds: &zeroDuration,
			},
			expected: ErrInvalidLessonDuration,
		},
		{
			name: "negative_duration",
			input: CreateLessonInput{
				Title:           "Lesson",
				Position:        1,
				DurationSeconds: &negativeDuration,
			},
			expected: ErrInvalidLessonDuration,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			lessonRepository :=
				&fakeLessonRepository{}

			service := NewLessonService(
				&fakeLessonUserReader{
					user: activeLessonUser(
						"teacher-123",
						model.UserRoleTeacher,
					),
				},
				&fakeLessonCourseReader{
					course: &model.Course{
						ID:        lessonTestCourseID,
						TeacherID: "teacher-123",
						Status:    model.CourseStatusDraft,
					},
				},
				lessonRepository,
				&fakeLessonEnrollmentChecker{},
			)

			_, err := service.CreateLesson(
				context.Background(),
				"teacher-123",
				lessonTestCourseID,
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

			if lessonRepository.createCalled {
				t.Fatal(
					"lesson Create must not be called",
				)
			}
		})
	}
}

func TestLessonService_CreateLesson_UserDisabled(
	t *testing.T,
) {

	courseReader := &fakeLessonCourseReader{}

	service := NewLessonService(
		&fakeLessonUserReader{
			user: &model.User{
				ID:     "teacher-123",
				Role:   model.UserRoleTeacher,
				Status: model.UserStatusDisabled,
			},
		},
		courseReader,
		&fakeLessonRepository{},
		&fakeLessonEnrollmentChecker{},
	)

	_, err := service.CreateLesson(
		context.Background(),
		"teacher-123",
		lessonTestCourseID,
		CreateLessonInput{
			Title:    "Lesson",
			Position: 1,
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

	if courseReader.called {
		t.Fatal(
			"course reader must not be called",
		)
	}
}

func TestLessonService_ListCourseLessons_Student(
	t *testing.T,
) {

	expectedLessons := []model.Lesson{
		{
			ID:       "lesson-1",
			CourseID: lessonTestCourseID,
			Title:    "Lesson One",
			Position: 1,
		},
	}

	checker := &fakeLessonEnrollmentChecker{
		exists: true,
	}

	lessonRepository := &fakeLessonRepository{
		lessons: expectedLessons,
	}

	service := NewLessonService(
		&fakeLessonUserReader{
			user: activeLessonUser(
				"student-123",
				model.UserRoleStudent,
			),
		},
		&fakeLessonCourseReader{
			course: &model.Course{
				ID:        lessonTestCourseID,
				TeacherID: "teacher-123",
				Status:    model.CourseStatusPublished,
			},
		},
		lessonRepository,
		checker,
	)

	lessons, err := service.ListCourseLessons(
		context.Background(),
		"student-123",
		lessonTestCourseID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !checker.called {
		t.Fatal(
			"expected enrollment check",
		)
	}

	if checker.receivedCourseID !=
		lessonTestCourseID ||
		checker.receivedStudentID !=
			"student-123" {

		t.Fatal(
			"unexpected enrollment check arguments",
		)
	}

	if !lessonRepository.listCalled {
		t.Fatal(
			"expected lesson list query",
		)
	}

	if lessonRepository.listCourseID !=
		lessonTestCourseID {

		t.Fatal(
			"unexpected lesson list course ID",
		)
	}

	if len(lessons) != 1 ||
		lessons[0].ID != "lesson-1" {

		t.Fatal(
			"unexpected lesson list",
		)
	}
}

func TestLessonService_ListCourseLessons_Managers(
	t *testing.T,
) {

	tests := []struct {
		name   string
		user   *model.User
		course *model.Course
	}{
		{
			name: "owner_teacher_draft",
			user: activeLessonUser(
				"teacher-123",
				model.UserRoleTeacher,
			),
			course: &model.Course{
				ID:        lessonTestCourseID,
				TeacherID: "teacher-123",
				Status:    model.CourseStatusDraft,
			},
		},
		{
			name: "admin_archived",
			user: activeLessonUser(
				"admin-123",
				model.UserRoleAdmin,
			),
			course: &model.Course{
				ID:        lessonTestCourseID,
				TeacherID: "teacher-123",
				Status:    model.CourseStatusArchived,
			},
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			checker :=
				&fakeLessonEnrollmentChecker{}

			lessonRepository :=
				&fakeLessonRepository{
					lessons: []model.Lesson{},
				}

			service := NewLessonService(
				&fakeLessonUserReader{
					user: test.user,
				},
				&fakeLessonCourseReader{
					course: test.course,
				},
				lessonRepository,
				checker,
			)

			_, err := service.ListCourseLessons(
				context.Background(),
				test.user.ID,
				lessonTestCourseID,
			)

			if err != nil {
				t.Fatal(err)
			}

			if checker.called {
				t.Fatal(
					"manager must not require enrollment check",
				)
			}

			if !lessonRepository.listCalled {
				t.Fatal(
					"expected lesson list query",
				)
			}
		})
	}
}

func TestLessonService_ListCourseLessons_Forbidden(
	t *testing.T,
) {

	tests := []struct {
		name                  string
		user                  *model.User
		courseStatus          string
		enrollmentExists      bool
		expectEnrollmentCheck bool
	}{
		{
			name: "student_not_enrolled",
			user: activeLessonUser(
				"student-123",
				model.UserRoleStudent,
			),
			courseStatus:          model.CourseStatusPublished,
			enrollmentExists:      false,
			expectEnrollmentCheck: true,
		},
		{
			name: "student_draft_course",
			user: activeLessonUser(
				"student-123",
				model.UserRoleStudent,
			),
			courseStatus: model.CourseStatusDraft,
		},
		{
			name: "student_archived_course",
			user: activeLessonUser(
				"student-123",
				model.UserRoleStudent,
			),
			courseStatus: model.CourseStatusArchived,
		},
		{
			name: "other_teacher",
			user: activeLessonUser(
				"other-teacher-123",
				model.UserRoleTeacher,
			),
			courseStatus: model.CourseStatusPublished,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			checker :=
				&fakeLessonEnrollmentChecker{
					exists: test.enrollmentExists,
				}

			lessonRepository :=
				&fakeLessonRepository{}

			service := NewLessonService(
				&fakeLessonUserReader{
					user: test.user,
				},
				&fakeLessonCourseReader{
					course: &model.Course{
						ID:        lessonTestCourseID,
						TeacherID: "owner-123",
						Status:    test.courseStatus,
					},
				},
				lessonRepository,
				checker,
			)

			_, err := service.ListCourseLessons(
				context.Background(),
				test.user.ID,
				lessonTestCourseID,
			)

			if !errors.Is(
				err,
				ErrLessonAccessForbidden,
			) {
				t.Fatalf(
					"expected ErrLessonAccessForbidden, got %v",
					err,
				)
			}

			if checker.called !=
				test.expectEnrollmentCheck {

				t.Fatal(
					"unexpected enrollment check state",
				)
			}

			if lessonRepository.listCalled {
				t.Fatal(
					"lesson list must not be queried",
				)
			}
		})
	}
}

func TestLessonService_ListCourseLessons_InvalidCourseID(
	t *testing.T,
) {

	userReader := &fakeLessonUserReader{}
	courseReader := &fakeLessonCourseReader{}
	lessonRepository := &fakeLessonRepository{}
	checker := &fakeLessonEnrollmentChecker{}

	service := NewLessonService(
		userReader,
		courseReader,
		lessonRepository,
		checker,
	)

	_, err := service.ListCourseLessons(
		context.Background(),
		"student-123",
		"invalid-course-id",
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

	if userReader.called ||
		courseReader.called ||
		checker.called ||
		lessonRepository.listCalled {

		t.Fatal(
			"dependencies must not be called",
		)
	}
}

func TestLessonService_ListCourseLessons_DependencyErrors(
	t *testing.T,
) {

	t.Run("enrollment_checker", func(t *testing.T) {

		expectedErr := errors.New(
			"enrollment check failed",
		)

		lessonRepository :=
			&fakeLessonRepository{}

		service := NewLessonService(
			&fakeLessonUserReader{
				user: activeLessonUser(
					"student-123",
					model.UserRoleStudent,
				),
			},
			&fakeLessonCourseReader{
				course: &model.Course{
					ID:        lessonTestCourseID,
					TeacherID: "teacher-123",
					Status:    model.CourseStatusPublished,
				},
			},
			lessonRepository,
			&fakeLessonEnrollmentChecker{
				err: expectedErr,
			},
		)

		_, err := service.ListCourseLessons(
			context.Background(),
			"student-123",
			lessonTestCourseID,
		)

		if !errors.Is(
			err,
			expectedErr,
		) {
			t.Fatalf(
				"expected checker error, got %v",
				err,
			)
		}

		if lessonRepository.listCalled {
			t.Fatal(
				"lesson list must not be queried",
			)
		}
	})

	t.Run("lesson_repository", func(t *testing.T) {

		expectedErr := errors.New(
			"lesson list failed",
		)

		service := NewLessonService(
			&fakeLessonUserReader{
				user: activeLessonUser(
					"teacher-123",
					model.UserRoleTeacher,
				),
			},
			&fakeLessonCourseReader{
				course: &model.Course{
					ID:        lessonTestCourseID,
					TeacherID: "teacher-123",
					Status:    model.CourseStatusDraft,
				},
			},
			&fakeLessonRepository{
				listErr: expectedErr,
			},
			&fakeLessonEnrollmentChecker{},
		)

		_, err := service.ListCourseLessons(
			context.Background(),
			"teacher-123",
			lessonTestCourseID,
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
	})
}

func activeLessonUser(
	userID string,
	role string,
) *model.User {

	return &model.User{
		ID:     userID,
		Role:   role,
		Status: model.UserStatusActive,
	}
}
