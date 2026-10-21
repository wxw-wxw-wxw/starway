package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupTestDB(
	t *testing.T,
) *pgxpool.Pool {

	t.Helper()

	databaseURL := os.Getenv(
		"TEST_DATABASE_URL",
	)

	if databaseURL == "" {
		t.Fatal(
			"TEST_DATABASE_URL is not set",
		)
	}

	ctx := context.Background()

	pool, err := pgxpool.New(
		ctx,
		databaseURL,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			pool.Close()
		},
	)
	return pool
}

func TestUserRepository_Create(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewUserRepository(pool)

	ctx := context.Background()

	username := "test_user"

	t.Cleanup(
		func() {
			cleanupUser(
				t,
				pool,
				username,
			)
		},
	)

	user, err := repo.Create(
		ctx,
		username,
		"fake_hash",
	)

	if err != nil {
		t.Fatal(err)
	}

	if user.Username != username {
		t.Fatalf(
			"unexpected username: %s",
			user.Username,
		)
	}
}

func TestUserRepository_GetByUsername(
	t *testing.T,
) {

	pool := setupTestDB(t)

	username := "query_user"

	t.Cleanup(
		func() {
			cleanupUser(
				t,
				pool,
				username,
			)
		},
	)

	repo := NewUserRepository(
		pool,
	)

	ctx := context.Background()

	_, err := repo.Create(
		ctx,
		username,
		"fake_hash",
	)

	if err != nil {
		t.Fatal(err)
	}

	user, err := repo.GetByUsername(
		ctx,
		username,
	)

	if err != nil {
		t.Fatal(err)
	}

	if user.Username != username {

		t.Fatalf(
			"unexpected username: %s",
			user.Username,
		)
	}

	if user.PasswordHash != "fake_hash" {

		t.Fatalf(
			"unexpected password hash",
		)
	}
}

func TestUserRepository_GetByUsername_NotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewUserRepository(
		pool,
	)

	ctx := context.Background()

	_, err := repo.GetByUsername(
		ctx,
		"not_exist_user",
	)

	if !errors.Is(
		err,
		ErrUserNotFound,
	) {

		t.Fatalf(
			"expected ErrUserNotFound, got %v",
			err,
		)
	}
}

func TestUserRepository_Create_DuplicateUsername(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewUserRepository(
		pool,
	)

	ctx := context.Background()

	username := "duplicate_user"

	t.Cleanup(
		func() {
			cleanupUser(
				t,
				pool,
				username,
			)
		},
	)

	_, err := repo.Create(
		ctx,
		username,
		"fake_hash_1",
	)

	if err != nil {
		t.Fatal(err)
	}

	_, err = repo.Create(
		ctx,
		username,
		"fake_hash_2",
	)

	if !errors.Is(
		err,
		ErrUserAlreadyExists,
	) {
		t.Fatalf(
			"expected ErrUserAlreadyExists, got %v",
			err,
		)
	}
}

func TestUserRepository_GetByID(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewUserRepository(
		pool,
	)

	ctx := context.Background()

	username := "query_user_by_id"

	t.Cleanup(
		func() {
			cleanupUser(
				t,
				pool,
				username,
			)
		},
	)

	createdUser, err := repo.Create(
		ctx,
		username,
		"fake_hash",
	)

	if err != nil {
		t.Fatal(err)
	}

	user, err := repo.GetByID(
		ctx,
		createdUser.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if user.ID != createdUser.ID {
		t.Fatalf(
			"expected user ID %s, got %s",
			createdUser.ID,
			user.ID,
		)
	}

	if user.Username != username {
		t.Fatalf(
			"expected username %s, got %s",
			username,
			user.Username,
		)
	}

	if user.PasswordHash != "fake_hash" {
		t.Fatal(
			"unexpected password hash",
		)
	}
}

func TestUserRepository_GetByID_NotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewUserRepository(
		pool,
	)

	ctx := context.Background()

	_, err := repo.GetByID(
		ctx,
		"00000000-0000-0000-0000-000000000000",
	)

	if !errors.Is(
		err,
		ErrUserNotFound,
	) {
		t.Fatalf(
			"expected ErrUserNotFound, got %v",
			err,
		)
	}
}

func cleanupUser(
	t *testing.T,
	pool *pgxpool.Pool,
	username string,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		DELETE FROM users
		WHERE username = $1
		`,
		username,
	)

	if err != nil {
		t.Fatal(err)
	}
}
