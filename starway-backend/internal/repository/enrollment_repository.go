package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// ErrCourseNotOpenForEnrollment 表示课程当前不允许学生加入。
var ErrCourseNotOpenForEnrollment = errors.New(
	"course not open for enrollment",
)

// ErrEnrollmentAlreadyExists 表示学生已经加入过该课程。
var ErrEnrollmentAlreadyExists = errors.New(
	"course enrollment already exists",
)

// ErrCourseCapacityReached 表示课程有效选课人数已经达到容量上限。
var ErrCourseCapacityReached = errors.New(
	"course capacity reached",
)

// EnrollmentRepository 负责 course_enrollments 表的数据访问。
type EnrollmentRepository struct {
	db *pgxpool.Pool
}

// NewEnrollmentRepository 创建选课数据访问对象。
func NewEnrollmentRepository(
	db *pgxpool.Pool,
) *EnrollmentRepository {

	return &EnrollmentRepository{
		db: db,
	}
}

// Enroll 在事务中检查课程状态和容量，并创建学生选课记录。
func (r *EnrollmentRepository) Enroll(
	ctx context.Context,
	courseID string,
	studentID string,
) (*model.CourseEnrollment, error) {

	tx, err := r.db.Begin(
		ctx,
	)

	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const lockCourseQuery = `
		SELECT
			status,
			capacity
		FROM courses
		WHERE id = $1
		FOR UPDATE
	`

	var courseStatus string
	var capacity *int

	err = tx.QueryRow(
		ctx,
		lockCourseQuery,
		courseID,
	).Scan(
		&courseStatus,
		&capacity,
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

	if courseStatus != model.CourseStatusPublished {
		return nil, ErrCourseNotOpenForEnrollment
	}

	const findExistingQuery = `
		SELECT id::text
		FROM course_enrollments
		WHERE course_id = $1
			AND student_id = $2
	`

	var existingEnrollmentID string

	err = tx.QueryRow(
		ctx,
		findExistingQuery,
		courseID,
		studentID,
	).Scan(
		&existingEnrollmentID,
	)

	switch {

	case err == nil:
		return nil, ErrEnrollmentAlreadyExists

	case errors.Is(
		err,
		pgx.ErrNoRows,
	):
		// 没有已有选课关系，可以继续检查课程容量。

	default:
		return nil, err
	}

	if capacity != nil {

		const countActiveQuery = `
			SELECT COUNT(*)
			FROM course_enrollments
			WHERE course_id = $1
				AND status = $2
		`

		var activeEnrollmentCount int

		err = tx.QueryRow(
			ctx,
			countActiveQuery,
			courseID,
			model.EnrollmentStatusActive,
		).Scan(
			&activeEnrollmentCount,
		)

		if err != nil {
			return nil, err
		}

		if activeEnrollmentCount >= *capacity {
			return nil, ErrCourseCapacityReached
		}
	}

	const insertEnrollmentQuery = `
		INSERT INTO course_enrollments (
			course_id,
			student_id
		)
		VALUES ($1, $2)
		RETURNING
			id::text,
			course_id::text,
			student_id::text,
			status,
			created_at,
			updated_at
	`

	var enrollment model.CourseEnrollment

	err = tx.QueryRow(
		ctx,
		insertEnrollmentQuery,
		courseID,
		studentID,
	).Scan(
		&enrollment.ID,
		&enrollment.CourseID,
		&enrollment.StudentID,
		&enrollment.Status,
		&enrollment.CreatedAt,
		&enrollment.UpdatedAt,
	)

	if err != nil {

		var pgErr *pgconn.PgError

		if errors.As(
			err,
			&pgErr,
		) {

			switch pgErr.ConstraintName {

			case "course_enrollments_course_student_key":
				return nil, ErrEnrollmentAlreadyExists

			case "course_enrollments_student_id_fkey":
				return nil, ErrUserNotFound

			case "course_enrollments_course_id_fkey":
				return nil, ErrCourseNotFound
			}
		}

		return nil, err
	}

	if err := tx.Commit(
		ctx,
	); err != nil {

		return nil, err
	}

	return &enrollment, nil
}

// HasActiveEnrollment 判断学生是否存在指定课程的有效选课关系。
func (r *EnrollmentRepository) HasActiveEnrollment(
	ctx context.Context,
	courseID string,
	studentID string,
) (bool, error) {

	const query = `
		SELECT EXISTS (
			SELECT 1
			FROM course_enrollments
			WHERE course_id = $1
				AND student_id = $2
				AND status = $3
		)
	`

	var exists bool

	err := r.db.QueryRow(
		ctx,
		query,
		courseID,
		studentID,
		model.EnrollmentStatusActive,
	).Scan(
		&exists,
	)

	if err != nil {
		return false, err
	}

	return exists, nil
}

// ListByStudent 分页查询学生当前有效且可访问的已选课程。
func (r *EnrollmentRepository) ListByStudent(
	ctx context.Context,
	studentID string,
	limit int,
	offset int,
) ([]model.EnrolledCourse, error) {

	const query = `
		SELECT
			e.id::text,
			e.course_id::text,
			e.student_id::text,
			e.status,
			e.created_at,
			e.updated_at,

			c.id::text,
			c.teacher_id::text,
			c.title,
			c.description,
			c.status,
			c.capacity,
			c.created_at,
			c.updated_at
		FROM course_enrollments AS e
		INNER JOIN courses AS c
			ON c.id = e.course_id
		WHERE e.student_id = $1
			AND e.status = $2
			AND c.status = $3
		ORDER BY
			e.created_at DESC,
			e.id DESC
		LIMIT $4
		OFFSET $5
	`

	rows, err := r.db.Query(
		ctx,
		query,
		studentID,
		model.EnrollmentStatusActive,
		model.CourseStatusPublished,
		limit,
		offset,
	)

	if err != nil {
		return nil, err
	}

	defer rows.Close()

	enrolledCourses := make(
		[]model.EnrolledCourse,
		0,
	)

	for rows.Next() {

		var enrolledCourse model.EnrolledCourse

		err := rows.Scan(
			&enrolledCourse.Enrollment.ID,
			&enrolledCourse.Enrollment.CourseID,
			&enrolledCourse.Enrollment.StudentID,
			&enrolledCourse.Enrollment.Status,
			&enrolledCourse.Enrollment.CreatedAt,
			&enrolledCourse.Enrollment.UpdatedAt,

			&enrolledCourse.Course.ID,
			&enrolledCourse.Course.TeacherID,
			&enrolledCourse.Course.Title,
			&enrolledCourse.Course.Description,
			&enrolledCourse.Course.Status,
			&enrolledCourse.Course.Capacity,
			&enrolledCourse.Course.CreatedAt,
			&enrolledCourse.Course.UpdatedAt,
		)

		if err != nil {
			return nil, err
		}

		enrolledCourses = append(
			enrolledCourses,
			enrolledCourse,
		)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return enrolledCourses, nil
}
