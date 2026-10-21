package service

import (
	"context"
	"errors"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

// fakeUserRepository 是用于 AuthService 单元测试的假用户仓库。
type fakeUserRepository struct {
	createCalled bool

	receivedUsername     string
	receivedPasswordHash string
	receivedRoles        []string

	user *model.User
	err  error

	getByUsernameCalled bool
	receivedGetUsername string

	getUser *model.User
	getErr  error
}

// Create 模拟用户仓库的创建用户行为。
func (f *fakeUserRepository) Create(
	ctx context.Context,
	username string,
	passwordHash string,
	roles ...string,
) (*model.User, error) {

	f.createCalled = true

	f.receivedUsername = username
	f.receivedPasswordHash = passwordHash
	f.receivedRoles = roles

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

// GetByUsername 模拟按用户名查询用户。
func (f *fakeUserRepository) GetByUsername(
	ctx context.Context,
	username string,
) (*model.User, error) {

	f.getByUsernameCalled = true
	f.receivedGetUsername = username

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.getUser, nil
}

type fakePasswordHasher struct {
	receivedPassword string

	hash string
	err  error

	verifyCalled           bool
	receivedVerifyPassword string
	receivedEncodedHash    string

	verifyResult bool
	verifyErr    error
}

// Hash 模拟密码哈希行为。
func (f *fakePasswordHasher) Hash(
	password string,
) (string, error) {

	f.receivedPassword = password

	if f.err != nil {
		return "", f.err
	}

	return f.hash, nil
}

// Verify 模拟密码验证行为。
func (f *fakePasswordHasher) Verify(
	password string,
	encodedHash string,
) (bool, error) {

	f.verifyCalled = true

	f.receivedVerifyPassword = password
	f.receivedEncodedHash = encodedHash

	if f.verifyErr != nil {
		return false, f.verifyErr
	}

	return f.verifyResult, nil
}

// TestAuthService_Register 验证注册流程会先哈希密码，再创建用户。
func TestAuthService_Register(
	t *testing.T,
) {

	expectedUser := &model.User{
		ID:           "test-user-id",
		Username:     "alice",
		PasswordHash: "hashed_password",
		Role:         "student",
		Status:       "active",
	}

	userRepository := &fakeUserRepository{
		user: expectedUser,
	}

	passwordHasher := &fakePasswordHasher{
		hash: "hashed_password",
	}

	authService := NewAuthService(
		userRepository,
		passwordHasher,
	)

	ctx := context.Background()

	user, err := authService.Register(
		ctx,
		"alice",
		"plain_password",
	)

	if err != nil {
		t.Fatal(err)
	}

	if passwordHasher.receivedPassword != "plain_password" {
		t.Fatalf(
			"expected hasher to receive plain_password, got %s",
			passwordHasher.receivedPassword,
		)
	}

	if !userRepository.createCalled {
		t.Fatal(
			"expected user repository Create to be called",
		)
	}

	if userRepository.receivedUsername != "alice" {
		t.Fatalf(
			"expected username alice, got %s",
			userRepository.receivedUsername,
		)
	}

	if userRepository.receivedPasswordHash != "hashed_password" {
		t.Fatalf(
			"expected password hash hashed_password, got %s",
			userRepository.receivedPasswordHash,
		)
	}

	if user != expectedUser {
		t.Fatal(
			"expected AuthService to return repository user",
		)
	}
}

// TestAuthService_Login 验证正确用户名和密码可以成功登录。
func TestAuthService_Login(
	t *testing.T,
) {

	expectedUser := &model.User{
		ID:           "test-user-id",
		Username:     "alice",
		PasswordHash: "stored_password_hash",
		Role:         "student",
		Status:       "active",
	}

	userRepository := &fakeUserRepository{
		getUser: expectedUser,
	}

	passwordHasher := &fakePasswordHasher{
		verifyResult: true,
	}

	authService := NewAuthService(
		userRepository,
		passwordHasher,
	)

	ctx := context.Background()

	user, err := authService.Login(
		ctx,
		"alice",
		"plain_password",
	)

	if err != nil {
		t.Fatal(err)
	}

	if !userRepository.getByUsernameCalled {
		t.Fatal(
			"expected GetByUsername to be called",
		)
	}

	if userRepository.receivedGetUsername != "alice" {
		t.Fatalf(
			"expected username alice, got %s",
			userRepository.receivedGetUsername,
		)
	}

	if !passwordHasher.verifyCalled {
		t.Fatal(
			"expected password Verify to be called",
		)
	}

	if passwordHasher.receivedVerifyPassword != "plain_password" {
		t.Fatalf(
			"unexpected password passed to Verify",
		)
	}

	if passwordHasher.receivedEncodedHash != "stored_password_hash" {
		t.Fatalf(
			"unexpected encoded hash passed to Verify",
		)
	}

	if user != expectedUser {
		t.Fatal(
			"expected Login to return repository user",
		)
	}
}

// TestAuthService_Login_UserNotFound 验证不存在的用户返回统一凭证错误。
func TestAuthService_Login_UserNotFound(
	t *testing.T,
) {

	userRepository := &fakeUserRepository{
		getErr: repository.ErrUserNotFound,
	}

	passwordHasher := &fakePasswordHasher{}

	authService := NewAuthService(
		userRepository,
		passwordHasher,
	)

	ctx := context.Background()

	_, err := authService.Login(
		ctx,
		"missing_user",
		"plain_password",
	)

	if !errors.Is(
		err,
		ErrInvalidCredentials,
	) {
		t.Fatalf(
			"expected ErrInvalidCredentials, got %v",
			err,
		)
	}

	if passwordHasher.verifyCalled {
		t.Fatal(
			"password Verify must not be called when user does not exist",
		)
	}
}

// TestAuthService_Login_WrongPassword 验证错误密码返回统一凭证错误。
func TestAuthService_Login_WrongPassword(
	t *testing.T,
) {

	userRepository := &fakeUserRepository{
		getUser: &model.User{
			ID:           "test-user-id",
			Username:     "alice",
			PasswordHash: "stored_password_hash",
			Status:       "active",
		},
	}

	passwordHasher := &fakePasswordHasher{
		verifyResult: false,
	}

	authService := NewAuthService(
		userRepository,
		passwordHasher,
	)

	ctx := context.Background()

	_, err := authService.Login(
		ctx,
		"alice",
		"wrong_password",
	)

	if !errors.Is(
		err,
		ErrInvalidCredentials,
	) {
		t.Fatalf(
			"expected ErrInvalidCredentials, got %v",
			err,
		)
	}
}

// TestAuthService_Login_UserDisabled 验证凭证正确但用户被禁用时拒绝登录。
func TestAuthService_Login_UserDisabled(
	t *testing.T,
) {

	userRepository := &fakeUserRepository{
		getUser: &model.User{
			ID:           "test-user-id",
			Username:     "alice",
			PasswordHash: "stored_password_hash",
			Status:       "disabled",
		},
	}

	passwordHasher := &fakePasswordHasher{
		verifyResult: true,
	}

	authService := NewAuthService(
		userRepository,
		passwordHasher,
	)

	ctx := context.Background()

	_, err := authService.Login(
		ctx,
		"alice",
		"plain_password",
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if !passwordHasher.verifyCalled {
		t.Fatal(
			"expected password verification before disabled status check",
		)
	}
}
