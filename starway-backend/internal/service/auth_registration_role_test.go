package service

import (
	"context"
	"errors"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestAuthService_PublicRegistrationRoles(t *testing.T) {
	for _, role := range []string{"student", "teacher"} {
		repo := &fakeUserRepository{user: &model.User{Role: role}}
		hash := &fakePasswordHasher{hash: "synthetic-hash"}
		got, err := NewAuthService(repo, hash).Register(context.Background(), "new_user", "synthetic-password", role)
		if err != nil || got.Role != role || len(repo.receivedRoles) != 1 || repo.receivedRoles[0] != role || repo.receivedPasswordHash != "synthetic-hash" {
			t.Fatal("registration role/hash not persisted")
		}
	}
	repo := &fakeUserRepository{}
	hash := &fakePasswordHasher{}
	_, err := NewAuthService(repo, hash).Register(context.Background(), "new_user", "synthetic-password", "admin")
	if !errors.Is(err, model.ErrInvalidRegistrationRole) || repo.createCalled || hash.receivedPassword != "" {
		t.Fatal("invalid role must fail before hashing or writing")
	}
}
