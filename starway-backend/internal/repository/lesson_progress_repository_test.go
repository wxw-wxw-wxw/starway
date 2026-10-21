package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestLessonProgressRepository_Upsert_Create(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonProgressRepository(
		pool,
	)

	fixture := createLessonProgressTestFixture(
		t,
		pool,
		"lesson_progress_create",
	)

	progress, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		120,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	if progress.ID == "" {
		t.Fatal(
			"expected database-generated progress ID",
		)
	}

	if progress.LessonID != fixture.lesson.ID {
		t.Fatalf(
			"expected lesson ID %s, got %s",
			fixture.lesson.ID,
			progress.LessonID,
		)
	}

	if progress.StudentID != fixture.studentID {
		t.Fatalf(
			"expected student ID %s, got %s",
			fixture.studentID,
			progress.StudentID,
		)
	}

	if progress.ProgressSeconds != 120 {
		t.Fatalf(
			"expected progress 120, got %d",
			progress.ProgressSeconds,
		)
	}

	if progress.CompletedAt != nil {
		t.Fatal(
			"expected nil completion time",
		)
	}

	if progress.CreatedAt.IsZero() {
		t.Fatal(
			"expected created time",
		)
	}

	if progress.UpdatedAt.IsZero() {
		t.Fatal(
			"expected updated time",
		)
	}

	storedProgress, err :=
		repo.GetByLessonAndStudent(
			context.Background(),
			fixture.lesson.ID,
			fixture.studentID,
		)

	if err != nil {
		t.Fatal(err)
	}

	if storedProgress.ID != progress.ID {
		t.Fatalf(
			"expected stored progress ID %s, got %s",
			progress.ID,
			storedProgress.ID,
		)
	}

	if storedProgress.ProgressSeconds != 120 {
		t.Fatalf(
			"expected stored progress 120, got %d",
			storedProgress.ProgressSeconds,
		)
	}
}

func TestLessonProgressRepository_Upsert_DoesNotRegress(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonProgressRepository(
		pool,
	)

	fixture := createLessonProgressTestFixture(
		t,
		pool,
		"lp_no_regression",
	)

	firstProgress, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		120,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	advancedProgress, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		300,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	if advancedProgress.ID != firstProgress.ID {
		t.Fatal(
			"expected upsert to keep the same progress ID",
		)
	}

	if advancedProgress.ProgressSeconds != 300 {
		t.Fatalf(
			"expected progress 300, got %d",
			advancedProgress.ProgressSeconds,
		)
	}

	regressedRequestResult, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		180,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	if regressedRequestResult.ProgressSeconds != 300 {
		t.Fatalf(
			"expected progress to remain 300, got %d",
			regressedRequestResult.ProgressSeconds,
		)
	}

	count := countTestLessonProgress(
		t,
		pool,
		fixture.lesson.ID,
		fixture.studentID,
	)

	if count != 1 {
		t.Fatalf(
			"expected one progress record, got %d",
			count,
		)
	}
}

func TestLessonProgressRepository_Upsert_PreservesCompletion(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonProgressRepository(
		pool,
	)

	fixture := createLessonProgressTestFixture(
		t,
		pool,
		"lp_completion",
	)

	_, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		300,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	completedAt := time.Now().
		UTC().
		Truncate(
			time.Microsecond,
		)

	completedProgress, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		600,
		&completedAt,
	)

	if err != nil {
		t.Fatal(err)
	}

	if completedProgress.CompletedAt == nil {
		t.Fatal(
			"expected completion time",
		)
	}

	if !completedProgress.CompletedAt.Equal(
		completedAt,
	) {
		t.Fatal(
			"unexpected completion time",
		)
	}

	laterCompletion := completedAt.Add(
		time.Hour,
	)

	repeatedProgress, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		500,
		&laterCompletion,
	)

	if err != nil {
		t.Fatal(err)
	}

	if repeatedProgress.ProgressSeconds != 600 {
		t.Fatalf(
			"expected progress to remain 600, got %d",
			repeatedProgress.ProgressSeconds,
		)
	}

	if repeatedProgress.CompletedAt == nil ||
		!repeatedProgress.CompletedAt.Equal(
			completedAt,
		) {

		t.Fatal(
			"expected the first completion time to be preserved",
		)
	}
}

func TestLessonProgressRepository_Upsert_ForeignKeys(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonProgressRepository(
		pool,
	)

	fixture := createLessonProgressTestFixture(
		t,
		pool,
		"lp_foreign_keys",
	)

	tests := []struct {
		name          string
		lessonID      string
		studentID     string
		expectedError error
	}{
		{
			name:          "lesson_not_found",
			lessonID:      "00000000-0000-0000-0000-000000000000",
			studentID:     fixture.studentID,
			expectedError: ErrLessonNotFound,
		},
		{
			name:          "student_not_found",
			lessonID:      fixture.lesson.ID,
			studentID:     "00000000-0000-0000-0000-000000000000",
			expectedError: ErrUserNotFound,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			_, err := repo.Upsert(
				context.Background(),
				test.lessonID,
				test.studentID,
				60,
				nil,
			)

			if !errors.Is(
				err,
				test.expectedError,
			) {
				t.Fatalf(
					"expected %v, got %v",
					test.expectedError,
					err,
				)
			}
		})
	}
}

func TestLessonProgressRepository_Upsert_NegativeProgress(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonProgressRepository(
		pool,
	)

	fixture := createLessonProgressTestFixture(
		t,
		pool,
		"lesson_progress_negative",
	)

	_, err := repo.Upsert(
		context.Background(),
		fixture.lesson.ID,
		fixture.studentID,
		-1,
		nil,
	)

	requireLessonProgressConstraintError(
		t,
		err,
		"lesson_progress_seconds_check",
	)
}

func TestLessonProgressRepository_GetByLessonAndStudent_NotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewLessonProgressRepository(
		pool,
	)

	_, err := repo.GetByLessonAndStudent(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
		"00000000-0000-0000-0000-000000000000",
	)

	if !errors.Is(
		err,
		ErrLessonProgressNotFound,
	) {
		t.Fatalf(
			"expected ErrLessonProgressNotFound, got %v",
			err,
		)
	}
}

type lessonProgressTestFixture struct {
	lesson *model.Lesson

	studentID string
}

func createLessonProgressTestFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
) lessonProgressTestFixture {

	t.Helper()

	course := createTestCourseForLesson(
		t,
		pool,
		name+"_teacher",
	)

	lessonRepository := NewLessonRepository(
		pool,
	)

	lesson, err := lessonRepository.Create(
		context.Background(),
		course.ID,
		"Progress Test Lesson",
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

	studentID := createTestEnrollmentStudent(
		t,
		pool,
		name+"_student",
	)

	t.Cleanup(
		func() {
			cleanupTestEnrollmentStudent(
				t,
				pool,
				studentID,
			)
		},
	)

	t.Cleanup(
		func() {
			cleanupTestLessonProgress(
				t,
				pool,
				lesson.ID,
				studentID,
			)
		},
	)

	return lessonProgressTestFixture{
		lesson:    lesson,
		studentID: studentID,
	}
}

func cleanupTestLessonProgress(
	t *testing.T,
	pool *pgxpool.Pool,
	lessonID string,
	studentID string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		DELETE FROM lesson_progress
		WHERE lesson_id = $1
			AND student_id = $2
		`,
		lessonID,
		studentID,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func countTestLessonProgress(
	t *testing.T,
	pool *pgxpool.Pool,
	lessonID string,
	studentID string,
) int {

	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM lesson_progress
		WHERE lesson_id = $1
			AND student_id = $2
		`,
		lessonID,
		studentID,
	).Scan(
		&count,
	)

	if err != nil {
		t.Fatal(err)
	}

	return count
}

func requireLessonProgressConstraintError(
	t *testing.T,
	err error,
	expectedConstraint string,
) {

	t.Helper()

	if err == nil {
		t.Fatal(
			"expected lesson progress constraint error",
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
