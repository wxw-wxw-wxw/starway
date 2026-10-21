package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// ErrLessonProgressNotFound 表示指定学习进度不存在。
var ErrLessonProgressNotFound = errors.New(
	"lesson progress not found",
)

// LessonProgressRepository 负责 lesson_progress 表的数据访问。
type LessonProgressRepository struct {
	db *pgxpool.Pool
}

// NewLessonProgressRepository 创建学习进度数据访问对象。
func NewLessonProgressRepository(
	db *pgxpool.Pool,
) *LessonProgressRepository {

	return &LessonProgressRepository{
		db: db,
	}
}

// Upsert 创建或更新学生的课时进度，并保证进度不会倒退。
func (r *LessonProgressRepository) Upsert(
	ctx context.Context,
	lessonID string,
	studentID string,
	progressSeconds int,
	completedAt *time.Time,
) (*model.LessonProgress, error) {

	const query = `
		INSERT INTO lesson_progress (
			lesson_id,
			student_id,
			progress_seconds,
			completed_at
		)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (lesson_id, student_id)
		DO UPDATE SET
			progress_seconds = GREATEST(
				lesson_progress.progress_seconds,
				EXCLUDED.progress_seconds
			),
			completed_at = COALESCE(
				lesson_progress.completed_at,
				EXCLUDED.completed_at
			),
			updated_at = NOW()
		RETURNING
			id::text,
			lesson_id::text,
			student_id::text,
			progress_seconds,
			completed_at,
			created_at,
			updated_at
	`

	progress, err := scanLessonProgress(
		r.db.QueryRow(
			ctx,
			query,
			lessonID,
			studentID,
			progressSeconds,
			completedAt,
		),
	)

	if err != nil {

		var pgErr *pgconn.PgError

		if errors.As(
			err,
			&pgErr,
		) {

			if pgErr.Code == "23503" &&
				pgErr.ConstraintName ==
					"lesson_progress_lesson_id_fkey" {

				return nil, ErrLessonNotFound
			}

			if pgErr.Code == "23503" &&
				pgErr.ConstraintName ==
					"lesson_progress_student_id_fkey" {

				return nil, ErrUserNotFound
			}
		}

		return nil, err
	}

	return progress, nil
}

// GetByLessonAndStudent 查询学生在指定课时中的进度。
func (r *LessonProgressRepository) GetByLessonAndStudent(
	ctx context.Context,
	lessonID string,
	studentID string,
) (*model.LessonProgress, error) {

	const query = `
		SELECT
			id::text,
			lesson_id::text,
			student_id::text,
			progress_seconds,
			completed_at,
			created_at,
			updated_at
		FROM lesson_progress
		WHERE lesson_id = $1
			AND student_id = $2
	`

	progress, err := scanLessonProgress(
		r.db.QueryRow(
			ctx,
			query,
			lessonID,
			studentID,
		),
	)

	if errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return nil, ErrLessonProgressNotFound
	}

	if err != nil {
		return nil, err
	}

	return progress, nil
}

// scanLessonProgress 扫描一条学习进度查询结果。
func scanLessonProgress(
	row pgx.Row,
) (*model.LessonProgress, error) {

	var progress model.LessonProgress

	err := row.Scan(
		&progress.ID,
		&progress.LessonID,
		&progress.StudentID,
		&progress.ProgressSeconds,
		&progress.CompletedAt,
		&progress.CreatedAt,
		&progress.UpdatedAt,
	)

	if err != nil {
		return nil, err
	}

	return &progress, nil
}
