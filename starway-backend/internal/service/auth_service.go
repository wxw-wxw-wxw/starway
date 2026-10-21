package service

import (
	"context"
	"errors"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

var ErrInvalidCredentials = errors.New("invalid credentials")
var ErrUserDisabled = errors.New("user disabled")

// UserRepository 定义 AuthService 所需要的用户数据访问能力。
type UserRepository interface {
	Create(
		ctx context.Context,
		username string,
		passwordHash string,
		roles ...string,
	) (*model.User, error)

	GetByUsername(
		ctx context.Context,
		username string,
	) (*model.User, error)
}

// PasswordHasher 定义密码哈希与验证能力。
type PasswordHasher interface {
	Hash(
		password string,
	) (string, error)

	Verify(
		password string,
		encodedHash string,
	) (bool, error)
}

// AuthService 负责用户认证相关的业务逻辑。
type AuthService struct {
	userRepository UserRepository
	passwordHasher PasswordHasher
}

// NewAuthService 创建认证业务服务。
func NewAuthService(
	userRepository UserRepository,
	passwordHasher PasswordHasher,
) *AuthService {

	return &AuthService{
		userRepository: userRepository,
		passwordHasher: passwordHasher,
	}
}

// Register 注册一个新用户。
func (s *AuthService) Register(
	ctx context.Context,
	username string,
	password string,
	roles ...string,
) (*model.User, error) {
	role, err := model.PublicRegistrationRole(roles...)
	if err != nil {
		return nil, err
	}

	passwordHash, err := s.passwordHasher.Hash(
		password,
	)

	if err != nil {
		return nil, err
	}

	user, err := s.userRepository.Create(
		ctx,
		username,
		passwordHash,
		role,
	)

	if err != nil {
		return nil, err
	}

	return user, nil
}

// Login 验证用户登录凭证并返回通过认证的用户。
func (s *AuthService) Login(
	ctx context.Context,
	username string,
	password string,
) (*model.User, error) {

	user, err := s.userRepository.GetByUsername(
		ctx,
		username,
	)

	if errors.Is(
		err,
		repository.ErrUserNotFound,
	) {
		return nil, ErrInvalidCredentials
	}

	if err != nil {
		return nil, err
	}

	passwordMatched, err := s.passwordHasher.Verify(
		password,
		user.PasswordHash,
	)

	if err != nil {
		return nil, err
	}

	if !passwordMatched {
		return nil, ErrInvalidCredentials
	}

	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}

	return user, nil
}
