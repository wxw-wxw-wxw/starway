package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// CourseUUIDs 保存一门课程及其所属教师的数据库编号。
type CourseUUIDs struct {
	CourseID  string
	TeacherID string
}

// CourseUUIDSearchState 在读当前账号时一起获取课程 UUID 集合代号。
func (r *CourseRepository) CourseUUIDSearchState(ctx context.Context, userID string) (*model.User, string, error) {
	var user model.User
	var generation string
	err := r.db.QueryRow(ctx, `
		SELECT u.id::text, u.status, u.role, COALESCE(g.generation::text, '')
		FROM users AS u
		LEFT JOIN course_uuid_search_generation AS g ON g.singleton
		WHERE u.id = $1
	`, userID).Scan(&user.ID, &user.Status, &user.Role, &generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrUserNotFound
	}
	if err != nil {
		return nil, "", err
	}
	return &user, generation, nil
}

// CourseUUIDSearchSnapshot 同一个 PostgreSQL 快照覆盖全部课程状态和课程归属关系。
func (r *CourseRepository) CourseUUIDSearchSnapshot(ctx context.Context, limit int) (string, []CourseUUIDs, error) {
	rows, err := r.db.Query(ctx, `
		SELECT g.generation::text, COALESCE(c.id::text, ''), COALESCE(c.teacher_id::text, '')
		FROM course_uuid_search_generation AS g
		LEFT JOIN courses AS c ON TRUE
		WHERE g.singleton
		LIMIT $1
	`, limit)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()

	var generation string
	var identifiers []CourseUUIDs
	for rows.Next() {
		var ids CourseUUIDs
		if err := rows.Scan(&generation, &ids.CourseID, &ids.TeacherID); err != nil {
			return "", nil, err
		}
		if ids.CourseID != "" {
			identifiers = append(identifiers, ids)
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	return generation, identifiers, nil
}
