package model

import (
	"errors"
	"testing"
)

func TestPublicRegistrationRole(t *testing.T) {
	for _, role := range []string{UserRoleStudent, UserRoleTeacher} {
		got, err := PublicRegistrationRole(role)
		if err != nil || got != role {
			t.Fatalf("role not preserved: %q %v", got, err)
		}
	}
	got, err := PublicRegistrationRole()
	if err != nil || got != UserRoleStudent {
		t.Fatal("omitted role must remain student")
	}
	for _, roles := range [][]string{{"admin"}, {""}, {"Teacher"}, {" teacher "}, {"student", "teacher"}} {
		if _, err := PublicRegistrationRole(roles...); !errors.Is(err, ErrInvalidRegistrationRole) {
			t.Fatalf("unsafe role accepted: %q", roles)
		}
	}
}
