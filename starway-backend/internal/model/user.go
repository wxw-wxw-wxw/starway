package model

import (
	"errors"
	"time"
)

var ErrInvalidRegistrationRole = errors.New("invalid registration role")

// PublicRegistrationRole permits student/teacher self-registration, never admin.
// Omitted role preserves the original student registration contract.
func PublicRegistrationRole(roles ...string) (string, error) {
	if len(roles) == 0 {
		return UserRoleStudent, nil
	}
	if len(roles) != 1 || (roles[0] != UserRoleStudent && roles[0] != UserRoleTeacher) {
		return "", ErrInvalidRegistrationRole
	}
	return roles[0], nil
}

const (
	UserRoleStudent = "student"

	UserRoleTeacher = "teacher"

	UserRoleAdmin = "admin"

	UserStatusActive = "active"

	UserStatusDisabled = "disabled"
)

// User 表示 Starway 系统中的用户实体。
type User struct {
	ID string

	Username string

	PasswordHash string

	Role string

	Status string

	CreatedAt time.Time

	UpdatedAt time.Time
}
