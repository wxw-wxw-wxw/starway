package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

const selectPublishedCourses = `
		SELECT
			c.id::text,
			c.teacher_id::text,
			c.title,
			c.description,
			c.status,
			c.capacity,
			c.created_at,
			c.updated_at
		FROM courses AS c
		WHERE c.status = 'published'
`

const publishedCourseListOrder = `
		ORDER BY
			c.created_at DESC,
			c.id DESC
		LIMIT $1
`

// ListPublished 分页查询所有已发布课程。
func (r *CourseRepository) ListPublished(
	ctx context.Context,
	limit int,
	offset int,
) ([]model.Course, error) {
	return r.readPublishedCourses(ctx, nil, limit, offset, nil)
}

// SearchPublished 按课程名、教师用户名或教师编号筛选已发布课程。
func (r *CourseRepository) SearchPublished(
	ctx context.Context,
	search model.CourseSearch,
	limit int,
	offset int,
) ([]model.Course, error) {
	return r.readPublishedCourses(ctx, &search, limit, offset, nil)
}

// ListPublishedAfter 从游标后的第一门课开始读，沿用课程广场的排序和筛选条件。
func (r *CourseRepository) ListPublishedAfter(
	ctx context.Context,
	search *model.CourseSearch,
	limit int,
	after model.PublishedCoursePosition,
) ([]model.Course, error) {
	return r.readPublishedCourses(ctx, search, limit, 0, &after)
}

func (r *CourseRepository) readPublishedCourses(
	ctx context.Context,
	search *model.CourseSearch,
	limit, offset int,
	after *model.PublishedCoursePosition,
) ([]model.Course, error) {
	query := selectPublishedCourses
	args := []any{limit}
	if after != nil {
		query += " AND (c.created_at, c.id) < ($2, $3)"
		args = append(args, after.CreatedAt, after.ID)
	}
	if search != nil {
		placeholder := fmt.Sprintf("$%d", len(args)+1)
		filter, keyword, err := publishedCourseSearchCondition(*search, placeholder)
		if err != nil {
			return nil, err
		}
		query += filter
		args = append(args, keyword)
	}
	query += publishedCourseListOrder
	if after == nil {
		query += fmt.Sprintf(" OFFSET $%d", len(args)+1)
		args = append(args, offset)
	}
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanCourseRows(rows)
}

func publishedCourseSearchCondition(search model.CourseSearch, placeholder string) (string, string, error) {
	var filter string
	keyword := search.Keyword
	switch search.Field {
	case model.CourseSearchByName:
		filter = " AND c.title ILIKE " + placeholder + " ESCAPE '!'"
		keyword = courseSearchPattern(keyword)
	case model.CourseSearchByTeacherName:
		const teacherFilter = ` AND EXISTS (
			SELECT 1 FROM users AS teacher
			WHERE teacher.id = c.teacher_id AND teacher.role = 'teacher' AND teacher.username`
		if search.Match == model.TeacherNameMatchPartial {
			filter = teacherFilter + " ILIKE " + placeholder + " ESCAPE '!')"
			keyword = courseSearchPattern(keyword)
		} else {
			filter = teacherFilter + " = " + placeholder + ")"
		}
	case model.CourseSearchByTeacherID:
		filter = " AND c.teacher_id = " + placeholder
	default:
		return "", "", errors.New("unsupported published course search field")
	}
	return filter, keyword, nil
}

var courseSearchPatternEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func courseSearchPattern(keyword string) string {
	// 用户输入中的 LIKE 元字符按字面量匹配。
	return "%" + courseSearchPatternEscaper.Replace(keyword) + "%"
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
