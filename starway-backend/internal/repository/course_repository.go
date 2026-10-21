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

// ErrCourseNotFound 表示课程不存在。
var ErrCourseNotFound = errors.New(
	"course not found",
)

// ErrCourseTeacherNotFound 表示课程所属教师不存在。
var ErrCourseTeacherNotFound = errors.New(
	"course teacher not found",
)

// ErrCourseStatusConflict 表示课程当前状态与更新要求不一致。
var ErrCourseStatusConflict = errors.New(
	"course status conflict",
)

// ErrCourseUpdateConflict 表示课程基本信息在更新前已经发生变化。
var ErrCourseUpdateConflict = errors.New(
	"course update conflict",
)

// ErrCourseCapacityBelowEnrollment 表示新容量低于当前有效选课人数。
var ErrCourseCapacityBelowEnrollment = errors.New(
	"course capacity below active enrollments",
)

// CourseRepository 负责 courses 表的数据访问。
type CourseRepository struct {
	db *pgxpool.Pool
}

// NewCourseRepository 创建课程数据访问对象。
func NewCourseRepository(
	db *pgxpool.Pool,
) *CourseRepository {

	return &CourseRepository{
		db: db,
	}
}

// Create 创建一门草稿课程并返回数据库中的完整课程记录。
func (r *CourseRepository) Create(
	ctx context.Context,
	teacherID string,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {

	const query = `
		INSERT INTO courses (
			teacher_id,
			title,
			description,
			capacity
		)
		VALUES ($1, $2, $3, $4)
		RETURNING
			id::text,
			teacher_id::text,
			title,
			description,
			status,
			capacity,
			created_at,
			updated_at
	`

	var course model.Course

	err := r.db.QueryRow(
		ctx,
		query,
		teacherID,
		title,
		description,
		capacity,
	).Scan(
		&course.ID,
		&course.TeacherID,
		&course.Title,
		&course.Description,
		&course.Status,
		&course.Capacity,
		&course.CreatedAt,
		&course.UpdatedAt,
	)

	if err != nil {

		var pgErr *pgconn.PgError

		if errors.As(
			err,
			&pgErr,
		) &&
			pgErr.Code == "23503" &&
			pgErr.ConstraintName == "courses_teacher_id_fkey" {

			return nil, ErrCourseTeacherNotFound
		}

		return nil, err
	}

	return &course, nil
}

// GetByID 根据课程 ID 查询课程。
func (r *CourseRepository) GetByID(
	ctx context.Context,
	courseID string,
) (*model.Course, error) {

	const query = `
		SELECT
			id::text,
			teacher_id::text,
			title,
			description,
			status,
			capacity,
			created_at,
			updated_at
		FROM courses
		WHERE id = $1
	`

	var course model.Course

	err := r.db.QueryRow(
		ctx,
		query,
		courseID,
	).Scan(
		&course.ID,
		&course.TeacherID,
		&course.Title,
		&course.Description,
		&course.Status,
		&course.Capacity,
		&course.CreatedAt,
		&course.UpdatedAt,
	)

	if errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return nil, ErrCourseNotFound
	}

	if err != nil {
		return nil, err
	}

	return &course, nil
}

// UpdateStatus 在课程当前状态符合预期时原子更新课程状态。
func (r *CourseRepository) UpdateStatus(
	ctx context.Context,
	courseID string,
	expectedStatus string,
	newStatus string,
) (*model.Course, error) {

	const query = `
		UPDATE courses
		SET
			status = $3,
			updated_at = NOW()
		WHERE id = $1
			AND status = $2
		RETURNING
			id::text,
			teacher_id::text,
			title,
			description,
			status,
			capacity,
			created_at,
			updated_at
	`

	var course model.Course

	err := r.db.QueryRow(
		ctx,
		query,
		courseID,
		expectedStatus,
		newStatus,
	).Scan(
		&course.ID,
		&course.TeacherID,
		&course.Title,
		&course.Description,
		&course.Status,
		&course.Capacity,
		&course.CreatedAt,
		&course.UpdatedAt,
	)

	if errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return nil, ErrCourseStatusConflict
	}

	if err != nil {
		return nil, err
	}

	return &course, nil
}

// UpdateDetails 锁定课程并检查有效选课人数，再原子更新课程基本信息。
func (r *CourseRepository) UpdateDetails(
	ctx context.Context,
	courseID string,
	expectedUpdatedAt time.Time,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const lockQuery = `
		SELECT id::text
		FROM courses
		WHERE id = $1
			AND updated_at = $2
		FOR UPDATE
	`

	var lockedCourseID string
	err = tx.QueryRow(
		ctx,
		lockQuery,
		courseID,
		expectedUpdatedAt,
	).Scan(&lockedCourseID)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCourseUpdateConflict
	}
	if err != nil {
		return nil, err
	}

	if capacity != nil {
		const countQuery = `
			SELECT COUNT(*)
			FROM course_enrollments
			WHERE course_id = $1
				AND status = $2
		`

		var activeCount int
		err = tx.QueryRow(
			ctx,
			countQuery,
			lockedCourseID,
			model.EnrollmentStatusActive,
		).Scan(&activeCount)
		if err != nil {
			return nil, err
		}

		if activeCount > *capacity {
			return nil, ErrCourseCapacityBelowEnrollment
		}
	}

	const updateQuery = `
		UPDATE courses
		SET
			title = $3,
			description = $4,
			capacity = $5,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND updated_at = $2
		RETURNING
			id::text,
			teacher_id::text,
			title,
			description,
			status,
			capacity,
			created_at,
			updated_at
	`

	var course model.Course
	err = tx.QueryRow(
		ctx,
		updateQuery,
		courseID,
		expectedUpdatedAt,
		title,
		description,
		capacity,
	).Scan(
		&course.ID,
		&course.TeacherID,
		&course.Title,
		&course.Description,
		&course.Status,
		&course.Capacity,
		&course.CreatedAt,
		&course.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCourseUpdateConflict
	}
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &course, nil
}

// ListByTeacher 分页查询指定教师创建的课程。
func (r *CourseRepository) ListByTeacher(
	ctx context.Context,
	teacherID string,
	limit int,
	offset int,
) ([]model.Course, error) {

	const query = `
		SELECT
			id::text,
			teacher_id::text,
			title,
			description,
			status,
			capacity,
			created_at,
			updated_at
		FROM courses
		WHERE teacher_id = $1
		ORDER BY
			created_at DESC,
			id DESC
		LIMIT $2
		OFFSET $3
	`

	rows, err := r.db.Query(
		ctx,
		query,
		teacherID,
		limit,
		offset,
	)

	if err != nil {
		return nil, err
	}

	return scanCourseRows(
		rows,
	)
}

// ListPublished 分页查询所有已发布课程。
func (r *CourseRepository) ListPublished(
	ctx context.Context,
	limit int,
	offset int,
) ([]model.Course, error) {

	const query = `
		SELECT
			id::text,
			teacher_id::text,
			title,
			description,
			status,
			capacity,
			created_at,
			updated_at
		FROM courses
		WHERE status = $1
		ORDER BY
			created_at DESC,
			id DESC
		LIMIT $2
		OFFSET $3
	`

	rows, err := r.db.Query(
		ctx,
		query,
		model.CourseStatusPublished,
		limit,
		offset,
	)

	if err != nil {
		return nil, err
	}

	return scanCourseRows(
		rows,
	)
}

// scanCourseRows 扫描课程列表查询结果。
func scanCourseRows(
	rows pgx.Rows,
) ([]model.Course, error) {

	defer rows.Close()

	courses := make(
		[]model.Course,
		0,
	)

	for rows.Next() {

		var course model.Course

		err := rows.Scan(
			&course.ID,
			&course.TeacherID,
			&course.Title,
			&course.Description,
			&course.Status,
			&course.Capacity,
			&course.CreatedAt,
			&course.UpdatedAt,
		)

		if err != nil {
			return nil, err
		}

		courses = append(
			courses,
			course,
		)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return courses, nil
}
