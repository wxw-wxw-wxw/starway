package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// TeacherNameSearchState 和账号状态一起读取教师用户名集合的数据库代号。
func (r *CourseRepository) TeacherNameSearchState(
	ctx context.Context,
	userID string,
) (status string, generation string, err error) {
	err = r.db.QueryRow(ctx, `
		SELECT u.status, COALESCE(g.generation::text, '')
		FROM users AS u
		LEFT JOIN teacher_name_search_generation AS g ON g.singleton
		WHERE u.id = $1
	`, userID).Scan(&status, &generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrUserNotFound
	}
	return status, generation, err
}

// TeacherNameSearchSnapshot 在同一个 SQL 快照内读取代号和教师用户名。
func (r *CourseRepository) TeacherNameSearchSnapshot(
	ctx context.Context,
	limit int,
) (string, []string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT g.generation::text, u.username
		FROM teacher_name_search_generation AS g
		LEFT JOIN users AS u ON u.role = 'teacher'
		WHERE g.singleton
		LIMIT $1
	`, limit)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()

	var generation string
	var names []string
	for rows.Next() {
		var name *string
		if err := rows.Scan(&generation, &name); err != nil {
			return "", nil, err
		}
		if name != nil {
			names = append(names, *name)
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	return generation, names, nil
}
