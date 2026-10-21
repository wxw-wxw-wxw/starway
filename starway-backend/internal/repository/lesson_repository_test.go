package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestLessonRepository_Create(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	course := createTestCourseForLesson(
		t,
		pool,
		"lesson_create_teacher",
	)

	description := "介绍 Go 后端项目的整体结构"

	videoURL := "https://example.com/videos/go-backend"

	durationSeconds := 900

	lesson, err := repo.Create(
		context.Background(),
		course.ID,
		"Go 项目结构",
		&description,
		&videoURL,
		1,
		&durationSeconds,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestLesson(
				t,
				pool,
				lesson.ID,
			)
		},
	)

	if lesson.ID == "" {
		t.Fatal(
			"expected database-generated lesson ID",
		)
	}

	if lesson.CourseID != course.ID {
		t.Fatalf(
			"expected course ID %s, got %s",
			course.ID,
			lesson.CourseID,
		)
	}

	if lesson.Title != "Go 项目结构" {
		t.Fatalf(
			"expected title Go 项目结构, got %s",
			lesson.Title,
		)
	}

	if lesson.Description == nil ||
		*lesson.Description != description {

		t.Fatal(
			"unexpected lesson description",
		)
	}

	if lesson.VideoURL == nil ||
		*lesson.VideoURL != videoURL {

		t.Fatal(
			"unexpected lesson video URL",
		)
	}

	if lesson.Position != 1 {
		t.Fatalf(
			"expected position 1, got %d",
			lesson.Position,
		)
	}

	if lesson.DurationSeconds == nil ||
		*lesson.DurationSeconds != durationSeconds {

		t.Fatal(
			"unexpected lesson duration",
		)
	}

	if lesson.CreatedAt.IsZero() {
		t.Fatal(
			"expected created time",
		)
	}

	if lesson.UpdatedAt.IsZero() {
		t.Fatal(
			"expected updated time",
		)
	}
}

func TestLessonRepository_Create_NullableFields(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	course := createTestCourseForLesson(
		t,
		pool,
		"lesson_nullable_teacher",
	)

	lesson, err := repo.Create(
		context.Background(),
		course.ID,
		"纯文字课时",
		nil,
		nil,
		1,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestLesson(
				t,
				pool,
				lesson.ID,
			)
		},
	)

	if lesson.Description != nil {
		t.Fatal(
			"expected nil description",
		)
	}

	if lesson.VideoURL != nil {
		t.Fatal(
			"expected nil video URL",
		)
	}

	if lesson.DurationSeconds != nil {
		t.Fatal(
			"expected nil duration",
		)
	}
}

func TestLessonRepository_Create_CourseNotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	_, err := repo.Create(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
		"Missing Course Lesson",
		nil,
		nil,
		1,
		nil,
	)

	if !errors.Is(
		err,
		ErrCourseNotFound,
	) {
		t.Fatalf(
			"expected ErrCourseNotFound, got %v",
			err,
		)
	}
}

func TestLessonRepository_Create_PositionConflict(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	course := createTestCourseForLesson(
		t,
		pool,
		"lesson_position_conflict_teacher",
	)

	firstLesson, err := repo.Create(
		context.Background(),
		course.ID,
		"First Lesson",
		nil,
		nil,
		1,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestLesson(
				t,
				pool,
				firstLesson.ID,
			)
		},
	)

	_, err = repo.Create(
		context.Background(),
		course.ID,
		"Conflicting Lesson",
		nil,
		nil,
		1,
		nil,
	)

	if !errors.Is(
		err,
		ErrLessonPositionConflict,
	) {
		t.Fatalf(
			"expected ErrLessonPositionConflict, got %v",
			err,
		)
	}
}

func TestLessonRepository_Create_CheckConstraints(
	t *testing.T,
) {

	tests := []struct {
		name                    string
		username                string
		title                   string
		videoURL                string
		videoURLProvided        bool
		position                int
		durationSeconds         int
		durationSecondsProvided bool
		expectedConstraint      string
	}{
		{
			name:               "blank_title",
			username:           "lesson_blank_title_teacher",
			title:              "   ",
			position:           1,
			expectedConstraint: "lessons_title_length_check",
		},
		{
			name:               "zero_position",
			username:           "lesson_zero_position_teacher",
			title:              "Invalid Position Lesson",
			position:           0,
			expectedConstraint: "lessons_position_check",
		},
		{
			name:               "negative_position",
			username:           "lesson_negative_position_teacher",
			title:              "Invalid Position Lesson",
			position:           -1,
			expectedConstraint: "lessons_position_check",
		},
		{
			name:                    "zero_duration",
			username:                "lesson_zero_duration_teacher",
			title:                   "Invalid Duration Lesson",
			position:                1,
			durationSeconds:         0,
			durationSecondsProvided: true,
			expectedConstraint:      "lessons_duration_seconds_check",
		},
		{
			name:                    "negative_duration",
			username:                "lesson_negative_duration_teacher",
			title:                   "Invalid Duration Lesson",
			position:                1,
			durationSeconds:         -1,
			durationSecondsProvided: true,
			expectedConstraint:      "lessons_duration_seconds_check",
		},
		{
			name:               "blank_video_url",
			username:           "lesson_blank_video_teacher",
			title:              "Invalid Video Lesson",
			videoURL:           "   ",
			videoURLProvided:   true,
			position:           1,
			expectedConstraint: "lessons_video_url_not_blank_check",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			pool := setupTestDB(t)

			repo := NewLessonRepository(
				pool,
			)

			course := createTestCourseForLesson(
				t,
				pool,
				test.username,
			)

			var videoURL *string

			if test.videoURLProvided {
				videoURL = &test.videoURL
			}

			var durationSeconds *int

			if test.durationSecondsProvided {
				durationSeconds =
					&test.durationSeconds
			}

			_, err := repo.Create(
				context.Background(),
				course.ID,
				test.title,
				nil,
				videoURL,
				test.position,
				durationSeconds,
			)

			requireLessonConstraintError(
				t,
				err,
				test.expectedConstraint,
			)
		})
	}
}

func TestLessonRepository_GetByID(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	course := createTestCourseForLesson(
		t,
		pool,
		"lesson_get_teacher",
	)

	description := "用于测试课时详情查询"

	videoURL := "https://example.com/videos/get-lesson"

	durationSeconds := 720

	createdLesson, err := repo.Create(
		context.Background(),
		course.ID,
		"Get Lesson",
		&description,
		&videoURL,
		1,
		&durationSeconds,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestLesson(
				t,
				pool,
				createdLesson.ID,
			)
		},
	)

	lesson, err := repo.GetByID(
		context.Background(),
		createdLesson.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if lesson.ID != createdLesson.ID {
		t.Fatalf(
			"expected lesson ID %s, got %s",
			createdLesson.ID,
			lesson.ID,
		)
	}

	if lesson.CourseID != course.ID {
		t.Fatalf(
			"expected course ID %s, got %s",
			course.ID,
			lesson.CourseID,
		)
	}

	if lesson.Title != "Get Lesson" {
		t.Fatalf(
			"expected title Get Lesson, got %s",
			lesson.Title,
		)
	}

	if lesson.Description == nil ||
		*lesson.Description != description {

		t.Fatal(
			"unexpected lesson description",
		)
	}

	if lesson.VideoURL == nil ||
		*lesson.VideoURL != videoURL {

		t.Fatal(
			"unexpected lesson video URL",
		)
	}

	if lesson.Position != 1 {
		t.Fatalf(
			"expected position 1, got %d",
			lesson.Position,
		)
	}

	if lesson.DurationSeconds == nil ||
		*lesson.DurationSeconds != durationSeconds {

		t.Fatal(
			"unexpected lesson duration",
		)
	}

	if lesson.CreatedAt.IsZero() {
		t.Fatal(
			"expected created time",
		)
	}

	if lesson.UpdatedAt.IsZero() {
		t.Fatal(
			"expected updated time",
		)
	}
}

func TestLessonRepository_ListByCourse(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	course := createTestCourseForLesson(
		t,
		pool,
		"lesson_list_teacher",
	)

	otherCourse := createTestCourseForLesson(
		t,
		pool,
		"lesson_list_other_teacher",
	)

	description := "包含完整视频信息的课时"

	videoURL := "https://example.com/videos/lesson-one"

	durationSeconds := 600

	thirdLesson := createTestLessonForList(
		t,
		pool,
		repo,
		course.ID,
		"Third Lesson",
		nil,
		nil,
		3,
		nil,
	)

	firstLesson := createTestLessonForList(
		t,
		pool,
		repo,
		course.ID,
		"First Lesson",
		&description,
		&videoURL,
		1,
		&durationSeconds,
	)

	secondLesson := createTestLessonForList(
		t,
		pool,
		repo,
		course.ID,
		"Second Lesson",
		nil,
		nil,
		2,
		nil,
	)

	createTestLessonForList(
		t,
		pool,
		repo,
		otherCourse.ID,
		"Other Course Lesson",
		nil,
		nil,
		1,
		nil,
	)

	lessons, err := repo.ListByCourse(
		context.Background(),
		course.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(lessons) != 3 {
		t.Fatalf(
			"expected 3 lessons, got %d",
			len(lessons),
		)
	}

	expectedLessonIDs := []string{
		firstLesson.ID,
		secondLesson.ID,
		thirdLesson.ID,
	}

	for index, expectedLessonID := range expectedLessonIDs {

		if lessons[index].ID != expectedLessonID {
			t.Fatalf(
				"expected lesson %s at index %d, got %s",
				expectedLessonID,
				index,
				lessons[index].ID,
			)
		}

		if lessons[index].CourseID != course.ID {
			t.Fatalf(
				"unexpected course ID %s",
				lessons[index].CourseID,
			)
		}

		expectedPosition := index + 1

		if lessons[index].Position !=
			expectedPosition {

			t.Fatalf(
				"expected position %d, got %d",
				expectedPosition,
				lessons[index].Position,
			)
		}
	}

	if lessons[0].Description == nil ||
		*lessons[0].Description != description {

		t.Fatal(
			"unexpected first lesson description",
		)
	}

	if lessons[0].VideoURL == nil ||
		*lessons[0].VideoURL != videoURL {

		t.Fatal(
			"unexpected first lesson video URL",
		)
	}

	if lessons[0].DurationSeconds == nil ||
		*lessons[0].DurationSeconds !=
			durationSeconds {

		t.Fatal(
			"unexpected first lesson duration",
		)
	}

	if lessons[1].Description != nil {
		t.Fatal(
			"expected nil second lesson description",
		)
	}

	if lessons[1].VideoURL != nil {
		t.Fatal(
			"expected nil second lesson video URL",
		)
	}

	if lessons[1].DurationSeconds != nil {
		t.Fatal(
			"expected nil second lesson duration",
		)
	}
}

func TestLessonRepository_ListByCourse_Empty(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	course := createTestCourseForLesson(
		t,
		pool,
		"lesson_empty_list_teacher",
	)

	lessons, err := repo.ListByCourse(
		context.Background(),
		course.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if lessons == nil {
		t.Fatal(
			"expected empty non-nil lesson slice",
		)
	}

	if len(lessons) != 0 {
		t.Fatalf(
			"expected no lessons, got %d",
			len(lessons),
		)
	}
}

func createTestLessonForList(
	t *testing.T,
	pool *pgxpool.Pool,
	repo *LessonRepository,
	courseID string,
	title string,
	description *string,
	videoURL *string,
	position int,
	durationSeconds *int,
) *model.Lesson {

	t.Helper()

	lesson, err := repo.Create(
		context.Background(),
		courseID,
		title,
		description,
		videoURL,
		position,
		durationSeconds,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestLesson(
				t,
				pool,
				lesson.ID,
			)
		},
	)

	return lesson
}

func createTestCourseForLesson(
	t *testing.T,
	pool *pgxpool.Pool,
	username string,
) *model.Course {

	t.Helper()

	teacherID := createTestTeacher(
		t,
		pool,
		username,
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	courseRepo := NewCourseRepository(
		pool,
	)

	course, err := courseRepo.Create(
		context.Background(),
		teacherID,
		"Lesson Test Course",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				course.ID,
			)
		},
	)

	return course
}

func cleanupTestLesson(
	t *testing.T,
	pool *pgxpool.Pool,
	lessonID string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		DELETE FROM lessons
		WHERE id = $1
		`,
		lessonID,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func requireLessonConstraintError(
	t *testing.T,
	err error,
	expectedConstraint string,
) {

	t.Helper()

	if err == nil {
		t.Fatal(
			"expected lesson constraint error",
		)
	}

	var pgErr *pgconn.PgError

	if !errors.As(
		err,
		&pgErr,
	) {
		t.Fatalf(
			"expected PostgreSQL error, got %v",
			err,
		)
	}

	if pgErr.ConstraintName != expectedConstraint {
		t.Fatalf(
			"expected constraint %s, got %s",
			expectedConstraint,
			pgErr.ConstraintName,
		)
	}
}

func TestLessonRepository_GetByID_NullableFields(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	course := createTestCourseForLesson(
		t,
		pool,
		"lesson_get_null_teacher",
	)

	createdLesson, err := repo.Create(
		context.Background(),
		course.ID,
		"Text Lesson",
		nil,
		nil,
		1,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestLesson(
				t,
				pool,
				createdLesson.ID,
			)
		},
	)

	lesson, err := repo.GetByID(
		context.Background(),
		createdLesson.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if lesson.Description != nil {
		t.Fatal(
			"expected nil description",
		)
	}

	if lesson.VideoURL != nil {
		t.Fatal(
			"expected nil video URL",
		)
	}

	if lesson.DurationSeconds != nil {
		t.Fatal(
			"expected nil duration",
		)
	}
}

func TestLessonRepository_GetByID_NotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonRepository(
		pool,
	)

	_, err := repo.GetByID(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
	)

	if !errors.Is(
		err,
		ErrLessonNotFound,
	) {
		t.Fatalf(
			"expected ErrLessonNotFound, got %v",
			err,
		)
	}
}
