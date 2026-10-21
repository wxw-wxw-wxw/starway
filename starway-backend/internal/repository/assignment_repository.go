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

// ErrAssignmentNotFound 表示指定作业不存在。
var ErrAssignmentNotFound = errors.New(
	"assignment not found",
)

// ErrAssignmentUpdateConflict 表示没有找到编号和版本均匹配的作业。
var ErrAssignmentUpdateConflict = errors.New(
	"assignment update conflict",
)

// ErrAssignmentStatusConflict 表示作业状态或版本已经发生变化。
var ErrAssignmentStatusConflict = errors.New(
	"assignment status conflict",
)

// AssignmentRepository 负责 assignments 表的数据访问。
type AssignmentRepository struct {
	db *pgxpool.Pool
}

// NewAssignmentRepository 创建作业数据访问对象。
func NewAssignmentRepository(
	db *pgxpool.Pool,
) *AssignmentRepository {

	return &AssignmentRepository{
		db: db,
	}
}

// Create 创建一份草稿作业，并返回数据库中的完整记录。
func (r *AssignmentRepository) Create(
	ctx context.Context,
	courseID string,
	creatorID string,
	title string,
	description *string,
	dueAt *time.Time,
	maxScore *string,
) (*model.Assignment, error) {

	const query = `
		INSERT INTO assignments (
			course_id,
			creator_id,
			title,
			description,
			due_at,
			max_score
		)
		VALUES ($1, $2, $3, $4, $5, $6::text::numeric)
		RETURNING
			id::text,
			course_id::text,
			creator_id::text,
			title,
			description,
			status,
			due_at,
			max_score::text,
			version,
			created_at,
			updated_at
	`

	var assignment model.Assignment

	err := r.db.QueryRow(
		ctx,
		query,
		courseID,
		creatorID,
		title,
		description,
		dueAt,
		maxScore,
	).Scan(
		&assignment.ID,
		&assignment.CourseID,
		&assignment.CreatorID,
		&assignment.Title,
		&assignment.Description,
		&assignment.Status,
		&assignment.DueAt,
		&assignment.MaxScore,
		&assignment.Version,
		&assignment.CreatedAt,
		&assignment.UpdatedAt,
	)

	if err != nil {

		var pgErr *pgconn.PgError

		if errors.As(
			err,
			&pgErr,
		) &&
			pgErr.Code == "23503" {

			switch pgErr.ConstraintName {

			case "assignments_course_id_fkey":
				return nil, ErrCourseNotFound

			case "assignments_creator_id_fkey":
				return nil, ErrUserNotFound
			}
		}

		return nil, err
	}

	return &assignment, nil
}

// GetByID 根据作业 ID 查询完整作业信息。
func (r *AssignmentRepository) GetByID(
	ctx context.Context,
	assignmentID string,
) (*model.Assignment, error) {

	const query = `
		SELECT
			id::text,
			course_id::text,
			creator_id::text,
			title,
			description,
			status,
			due_at,
			max_score::text,
			version,
			created_at,
			updated_at
		FROM assignments
		WHERE id = $1
	`

	var assignment model.Assignment

	err := r.db.QueryRow(
		ctx,
		query,
		assignmentID,
	).Scan(
		&assignment.ID,
		&assignment.CourseID,
		&assignment.CreatorID,
		&assignment.Title,
		&assignment.Description,
		&assignment.Status,
		&assignment.DueAt,
		&assignment.MaxScore,
		&assignment.Version,
		&assignment.CreatedAt,
		&assignment.UpdatedAt,
	)

	if errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return nil, ErrAssignmentNotFound
	}

	if err != nil {
		return nil, err
	}

	return &assignment, nil
}

// ListByCourse 分页查询指定课程中、属于指定状态范围的作业。
// statuses 为空时返回空列表，不自动扩大查询范围。
// limit 和 offset 由业务层校验后传入。
func (r *AssignmentRepository) ListByCourse(
	ctx context.Context,
	courseID string,
	statuses []string,
	limit int,
	offset int,
) ([]model.Assignment, error) {
	if len(statuses) == 0 {
		return []model.Assignment{}, nil
	}

	const query = `
		SELECT
			id::text,
			course_id::text,
			creator_id::text,
			title,
			description,
			status,
			due_at,
			max_score::text,
			version,
			created_at,
			updated_at
		FROM assignments
		WHERE course_id = $1
			AND status = ANY($2::text[])
		ORDER BY
			created_at DESC,
			id DESC
		LIMIT $3
		OFFSET $4
	`

	rows, err := r.db.Query(
		ctx,
		query,
		courseID,
		statuses,
		limit,
		offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	assignments := make([]model.Assignment, 0)

	for rows.Next() {
		var assignment model.Assignment

		err := rows.Scan(
			&assignment.ID,
			&assignment.CourseID,
			&assignment.CreatorID,
			&assignment.Title,
			&assignment.Description,
			&assignment.Status,
			&assignment.DueAt,
			&assignment.MaxScore,
			&assignment.Version,
			&assignment.CreatedAt,
			&assignment.UpdatedAt,
		)
		if err != nil {
			return nil, err
		}

		assignments = append(assignments, assignment)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return assignments, nil
}

// UpdateStatus 在状态和版本都符合预期时，原子修改作业状态。
// 本方法只负责数据库条件更新，不判断用户权限和状态流转是否合法。
func (r *AssignmentRepository) UpdateStatus(
	ctx context.Context,
	assignmentID string,
	expectedVersion int,
	expectedStatus string,
	newStatus string,
) (*model.Assignment, error) {
	const query = `
		UPDATE assignments
		SET
			status = $4,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND version = $2
			AND status = $3
		RETURNING
			id::text,
			course_id::text,
			creator_id::text,
			title,
			description,
			status,
			due_at,
			max_score::text,
			version,
			created_at,
			updated_at
	`

	var assignment model.Assignment

	err := r.db.QueryRow(
		ctx,
		query,
		assignmentID,
		expectedVersion,
		expectedStatus,
		newStatus,
	).Scan(
		&assignment.ID,
		&assignment.CourseID,
		&assignment.CreatorID,
		&assignment.Title,
		&assignment.Description,
		&assignment.Status,
		&assignment.DueAt,
		&assignment.MaxScore,
		&assignment.Version,
		&assignment.CreatedAt,
		&assignment.UpdatedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAssignmentStatusConflict
	}

	if err != nil {
		return nil, err
	}

	return &assignment, nil
}

// UpdateDetails 在版本符合预期时，原子更新作业内容并递增版本。
// description、dueAt、maxScore 为 nil 时，对应字段会被清空。
// 本方法接收最终字段值，不负责权限判断、字段合并或业务校验。
func (r *AssignmentRepository) UpdateDetails(
	ctx context.Context,
	assignmentID string,
	expectedVersion int,
	title string,
	description *string,
	dueAt *time.Time,
	maxScore *string,
) (*model.Assignment, error) {
	const query = `
		UPDATE assignments
		SET
			title = $3,
			description = $4,
			due_at = $5,
			max_score = $6::text::numeric,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE id = $1
			AND version = $2
		RETURNING
			id::text,
			course_id::text,
			creator_id::text,
			title,
			description,
			status,
			due_at,
			max_score::text,
			version,
			created_at,
			updated_at
	`

	var assignment model.Assignment

	err := r.db.QueryRow(
		ctx,
		query,
		assignmentID,
		expectedVersion,
		title,
		description,
		dueAt,
		maxScore,
	).Scan(
		&assignment.ID,
		&assignment.CourseID,
		&assignment.CreatorID,
		&assignment.Title,
		&assignment.Description,
		&assignment.Status,
		&assignment.DueAt,
		&assignment.MaxScore,
		&assignment.Version,
		&assignment.CreatedAt,
		&assignment.UpdatedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAssignmentUpdateConflict
	}

	if err != nil {
		return nil, err
	}

	return &assignment, nil
}
