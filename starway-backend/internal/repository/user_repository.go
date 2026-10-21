package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

var ErrUserNotFound = errors.New("user not found")
var ErrUserAlreadyExists = errors.New("user already exists")

// UserRepository 负责 users 表的数据访问。
type UserRepository struct {
	db *pgxpool.Pool
}

// NewUserRepository 创建用户数据访问对象。
func NewUserRepository(
	db *pgxpool.Pool,
) *UserRepository {

	return &UserRepository{
		db: db,
	}
}

// Create 创建一个用户并返回数据库中的完整用户记录。
func (r *UserRepository) Create(
	ctx context.Context,
	username string,
	passwordHash string,
	roles ...string,
) (*model.User, error) {
	role, err := model.PublicRegistrationRole(roles...)
	if err != nil {
		return nil, err
	}

	const query = `
		INSERT INTO users (
			username,
			password_hash,
			role
		)
		VALUES ($1, $2, $3)
		RETURNING
			id::text,
			username,
			password_hash,
			role,
			status,
			created_at,
			updated_at
	`

	var user model.User

	err = r.db.QueryRow(
		ctx,
		query,
		username,
		passwordHash,
		role,
	).Scan(
		&user.ID,
		&user.Username,
		&user.PasswordHash,
		&user.Role,
		&user.Status,
		&user.CreatedAt,
		&user.UpdatedAt,
	)

	if err != nil {
		var pgErr *pgconn.PgError

		if errors.As(
			err,
			&pgErr,
		) &&
			pgErr.Code == "23505" &&
			pgErr.ConstraintName == "users_username_key" {

			return nil, ErrUserAlreadyExists
		}

		return nil, err
	}

	return &user, nil
}

// GetByUsername 根据登录用户名查询用户。
func (r *UserRepository) GetByUsername(
	ctx context.Context,
	username string,
) (*model.User, error) {

	const query = `
		SELECT
			id::text,
			username,
			password_hash,
			role,
			status,
			created_at,
			updated_at
		FROM users
		WHERE username = $1
	`

	var user model.User

	err := r.db.QueryRow(
		ctx,
		query,
		username,
	).Scan(
		&user.ID,
		&user.Username,
		&user.PasswordHash,
		&user.Role,
		&user.Status,
		&user.CreatedAt,
		&user.UpdatedAt,
	)

	if errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return nil, ErrUserNotFound
	}

	if err != nil {
		return nil, err
	}

	return &user, nil
}

// GetByID 根据用户 ID 查询用户。
func (r *UserRepository) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	const query = `
		SELECT
			id::text,
			username,
			password_hash,
			role,
			status,
			created_at,
			updated_at
		FROM users
		WHERE id = $1
	`

	var user model.User

	err := r.db.QueryRow(
		ctx,
		query,
		userID,
	).Scan(
		&user.ID,
		&user.Username,
		&user.PasswordHash,
		&user.Role,
		&user.Status,
		&user.CreatedAt,
		&user.UpdatedAt,
	)

	if errors.Is(
		err,
		pgx.ErrNoRows,
	) {
		return nil, ErrUserNotFound
	}

	if err != nil {
		return nil, err
	}

	return &user, nil
}
