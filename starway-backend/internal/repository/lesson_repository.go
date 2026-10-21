package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// ErrLessonNotFound 表示指定课时不存在。
var ErrLessonNotFound = errors.New(
	"lesson not found",
)

// ErrLessonPositionConflict 表示课程中的课时位置已经被占用。
var ErrLessonPositionConflict = errors.New(
	"lesson position conflict",
)

// LessonRepository 负责 lessons 表的数据访问。
type LessonRepository struct {
	db *pgxpool.Pool
}

// NewLessonRepository 创建课时数据访问对象。
func NewLessonRepository(
	db *pgxpool.Pool,
) *LessonRepository {

	return &LessonRepository{
		db: db,
	}
}

// Create 创建一个课时并返回数据库中的完整记录。
func (r *LessonRepository) Create(
	ctx context.Context,
	courseID string,
	title string,
	description *string,
	videoURL *string,
	position int,
	durationSeconds *int,
) (*model.Lesson, error) {

	const query = `
		INSERT INTO lessons (
			course_id,
			title,
			description,
			video_url,
			position,
			duration_seconds
		)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING
			id::text,
			course_id::text,
			title,
			description,
			video_url,
			position,
			duration_seconds,
			created_at,
			updated_at
	`

	var lesson model.Lesson

	err := r.db.QueryRow(
		ctx,
		query,
		courseID,
		title,
		description,
		videoURL,
		position,
		durationSeconds,
	).Scan(
		&lesson.ID,
		&lesson.CourseID,
		&lesson.Title,
		&lesson.Description,
		&lesson.VideoURL,
		&lesson.Position,
		&lesson.DurationSeconds,
		&lesson.CreatedAt,
		&lesson.UpdatedAt,
	)

	if err != nil {

		var pgErr *pgconn.PgError

		if errors.As(
			err,
			&pgErr,
		) {

			if pgErr.Code == "23503" &&
				pgErr.ConstraintName ==
					"lessons_course_id_fkey" {

				return nil, ErrCourseNotFound
			}

			if pgErr.Code == "23505" &&
				pgErr.ConstraintName ==
					"lessons_course_id_position_key" {

				return nil, ErrLessonPositionConflict
			}
		}

		return nil, err
	}

	return &lesson, nil
}

// GetByID 根据课时 ID 查询课时。
func (r *LessonRepository) GetByID(
	ctx context.Context,
	lessonID string,
) (*model.Lesson, error) {

	const query = `
		SELECT
			id::text,
			course_id::text,
			title,
			description,
			video_url,
			position,
			duration_seconds,
			created_at,
			updated_at
		FROM lessons
		WHERE id = $1
	`

	var lesson model.Lesson

	err := r.db.QueryRow(
		ctx,
		query,
		lessonID,
	).Scan(
		&lesson.ID,
		&lesson.CourseID,
		&lesson.Title,
		&lesson.Description,
		&lesson.VideoURL,
		&lesson.Position,
		&lesson.DurationSeconds,
		&lesson.CreatedAt,
		&lesson.UpdatedAt,
	)

	if errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return nil, ErrLessonNotFound
	}

	if err != nil {
		return nil, err
	}

	return &lesson, nil
}

// ListByCourse 按位置升序查询指定课程的全部课时。
func (r *LessonRepository) ListByCourse(
	ctx context.Context,
	courseID string,
) ([]model.Lesson, error) {

	const query = `
		SELECT
			id::text,
			course_id::text,
			title,
			description,
			video_url,
			position,
			duration_seconds,
			created_at,
			updated_at
		FROM lessons
		WHERE course_id = $1
		ORDER BY position ASC
	`

	rows, err := r.db.Query(
		ctx,
		query,
		courseID,
	)

	if err != nil {
		return nil, err
	}

	return scanLessonRows(
		rows,
	)
}

// scanLessonRows 扫描课时列表查询结果。
func scanLessonRows(
	rows pgx.Rows,
) ([]model.Lesson, error) {

	defer rows.Close()

	lessons := make(
		[]model.Lesson,
		0,
	)

	for rows.Next() {

		var lesson model.Lesson

		err := rows.Scan(
			&lesson.ID,
			&lesson.CourseID,
			&lesson.Title,
			&lesson.Description,
			&lesson.VideoURL,
			&lesson.Position,
			&lesson.DurationSeconds,
			&lesson.CreatedAt,
			&lesson.UpdatedAt,
		)

		if err != nil {
			return nil, err
		}

		lessons = append(
			lessons,
			lesson,
		)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return lessons, nil
}
