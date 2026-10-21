package service

import (
	"context"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// UserReader 定义 UserService 查询用户所需要的数据访问能力。
type UserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// UserService 负责用户资料相关的业务逻辑。
type UserService struct {
	userReader UserReader
}

// NewUserService 创建用户业务服务。
func NewUserService(
	userReader UserReader,
) *UserService {

	return &UserService{
		userReader: userReader,
	}
}

// GetProfile 查询当前用户的个人资料。
func (s *UserService) GetProfile(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	user, err := s.userReader.GetByID(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	return user, nil
}
