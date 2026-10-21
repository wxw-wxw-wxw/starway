package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestUserRepository_RejectsNonPublicRoleBeforeDatabase(t *testing.T) {
	// nil pool proves a rejected role never reaches QueryRow.
	repo := NewUserRepository(nil)
	for _, role := range []string{"admin", "", "Teacher"} {
		_, err := repo.Create(context.Background(), "unused", "unused", role)
		if !errors.Is(err, model.ErrInvalidRegistrationRole) {
			t.Fatal("invalid role accepted")
		}
	}
}
