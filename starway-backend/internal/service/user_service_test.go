package service

import (
	"context"
	"errors"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

type fakeUserReader struct {
	getByIDCalled  bool
	receivedUserID string

	user *model.User
	err  error
}

func (f *fakeUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	f.getByIDCalled = true
	f.receivedUserID = userID

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

func TestUserService_GetProfile(
	t *testing.T,
) {

	expectedUser := &model.User{
		ID:           "user-123",
		Username:     "alice",
		PasswordHash: "stored_password_hash",
		Role:         "student",
		Status:       "active",
	}

	userReader := &fakeUserReader{
		user: expectedUser,
	}

	userService := NewUserService(
		userReader,
	)

	user, err := userService.GetProfile(
		context.Background(),
		"user-123",
	)

	if err != nil {
		t.Fatal(err)
	}

	if !userReader.getByIDCalled {
		t.Fatal(
			"expected GetByID to be called",
		)
	}

	if userReader.receivedUserID != "user-123" {
		t.Fatalf(
			"expected user ID user-123, got %s",
			userReader.receivedUserID,
		)
	}

	if user != expectedUser {
		t.Fatal(
			"expected UserService to return repository user",
		)
	}
}

func TestUserService_GetProfile_RepositoryError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"get user failed",
	)

	userReader := &fakeUserReader{
		err: expectedErr,
	}

	userService := NewUserService(
		userReader,
	)

	_, err := userService.GetProfile(
		context.Background(),
		"user-123",
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected repository error, got %v",
			err,
		)
	}
}
