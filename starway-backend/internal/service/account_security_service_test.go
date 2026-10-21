package service

import (
	"context" // 提供业务方法需要的上下文。
	"errors"  // 构造并判断哨兵错误。
	"strings" // 生成超长密码并检查错误文本不含明文。
	"testing" // 提供 Go 单元测试能力。
	"time"    // 构造会话撤销时间。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户与会话模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用仓储哨兵错误与改密参数。
)

const (
	// accountSecurityCurrentPassword 是测试用的当前密码，长度满足注册规则。
	accountSecurityCurrentPassword = "starway-current-password"

	// accountSecurityNewPassword 是测试用的新密码，长度合法且与当前密码不同。
	accountSecurityNewPassword = "starway-brand-new-password"

	// accountSecurityNewPasswordHash 是假哈希器为上面新密码返回的哈希。
	accountSecurityNewPasswordHash = "g8-argon2id-new-password-hash"
)

// fakeAccountSecurityUserRepository 是账号安全服务测试用的假用户仓库。
type fakeAccountSecurityUserRepository struct {
	getByIDCalled bool

	receivedUserID string

	user *model.User
	err  error
}

// GetByID 模拟按用户编号读取用户。
func (f *fakeAccountSecurityUserRepository) GetByID(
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

// fakeAccountSecuritySessionRepository 是账号安全服务测试用的假会话仓库。
type fakeAccountSecuritySessionRepository struct {
	revokeSessionCalled bool

	receivedRevokeUserID    string
	receivedRevokeSessionID string

	session   *model.AuthSession
	revokeErr error

	revokeAllCalled bool

	receivedRevokeAllUserID string

	revokedCount int64
	revokeAllErr error

	changePasswordCalled bool

	receivedChangeParams repository.ChangePasswordParams

	changedRevokedCount int64
	changeErr           error
}

// RevokeSession 模拟撤销单条会话。
func (f *fakeAccountSecuritySessionRepository) RevokeSession(
	ctx context.Context,
	userID string,
	sessionID string,
) (*model.AuthSession, error) {

	f.revokeSessionCalled = true

	f.receivedRevokeUserID = userID
	f.receivedRevokeSessionID = sessionID

	if f.revokeErr != nil {
		return nil, f.revokeErr
	}

	return f.session, nil
}

// RevokeAllSessions 模拟撤销该用户全部会话。
func (f *fakeAccountSecuritySessionRepository) RevokeAllSessions(
	ctx context.Context,
	userID string,
) (int64, error) {

	f.revokeAllCalled = true
	f.receivedRevokeAllUserID = userID

	if f.revokeAllErr != nil {
		return 0, f.revokeAllErr
	}

	return f.revokedCount, nil
}

// ChangePasswordAndRevokeAllSessions 模拟单事务改密与撤销。
func (f *fakeAccountSecuritySessionRepository) ChangePasswordAndRevokeAllSessions(
	ctx context.Context,
	params repository.ChangePasswordParams,
) (int64, error) {

	f.changePasswordCalled = true
	f.receivedChangeParams = params

	if f.changeErr != nil {
		return 0, f.changeErr
	}

	return f.changedRevokedCount, nil
}

// newActiveAccountSecurityUser 返回一位启用状态的测试用户。
func newActiveAccountSecurityUser(
	userID string,
) *model.User {

	return &model.User{
		ID:           userID,
		Username:     "alice",
		PasswordHash: "g8-argon2id-stored-password-hash",
		Role:         "student",
		Status:       model.UserStatusActive,
		CreatedAt:    time.Unix(1_700_000_000, 0).UTC(),
		UpdatedAt:    time.Unix(1_700_000_000, 0).UTC(),
	}
}

// newAccountSecurityServiceForTest 用给定依赖创建账号安全业务服务。
func newAccountSecurityServiceForTest(
	userRepository AccountSecurityUserRepository,
	sessionRepository AccountSecuritySessionRepository,
	passwordHasher PasswordHasher,
) *AccountSecurityService {

	return NewAccountSecurityService(
		userRepository,
		sessionRepository,
		passwordHasher,
	)
}

// requireAccountSecurityUnavailable 断言错误是固定的不可用错误。
func requireAccountSecurityUnavailable(
	t *testing.T,
	err error,
) {

	t.Helper()

	if !errors.Is(err, ErrAccountSecurityUnavailable) {
		t.Fatalf("预期不可用错误，实际为 %v", err)
	}

	if err.Error() != ErrAccountSecurityUnavailable.Error() {
		t.Fatalf("不可用错误的对外文本必须固定，实际为 %q", err.Error())
	}
}

// requireAccountSecurityErrorHasNoPlaintext 断言错误文本不包含明文密码。
func requireAccountSecurityErrorHasNoPlaintext(
	t *testing.T,
	err error,
	plaintext string,
) {

	t.Helper()

	if err == nil {
		t.Fatal("预期出现错误，实际为 nil")
	}

	if strings.Contains(
		err.Error(),
		plaintext,
	) {
		t.Fatal("错误文本不应包含密码明文")
	}
}

// TestAccountSecurityService_Logout 验证当前设备退出只撤销目标会话并核对返回事实。
func TestAccountSecurityService_Logout(
	t *testing.T,
) {

	const (
		userID    = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b01"
		sessionID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b02"
	)

	t.Run("成功退出会按用户与会话双限定撤销", func(t *testing.T) {
		revokedAt := time.Unix(1_700_000_100, 0).UTC()

		sessionRepository := &fakeAccountSecuritySessionRepository{
			session: &model.AuthSession{
				ID:        sessionID,
				UserID:    userID,
				RevokedAt: &revokedAt,
			},
		}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{},
			sessionRepository,
			&fakePasswordHasher{},
		)

		if err := service.Logout(
			context.Background(),
			userID,
			sessionID,
		); err != nil {

			t.Fatalf("退出失败：%v", err)
		}

		if sessionRepository.receivedRevokeUserID != userID ||
			sessionRepository.receivedRevokeSessionID != sessionID {

			t.Fatalf(
				"撤销参数应为 %s/%s，实际为 %s/%s",
				userID,
				sessionID,
				sessionRepository.receivedRevokeUserID,
				sessionRepository.receivedRevokeSessionID,
			)
		}
	})

	t.Run("重复撤销返回已撤销行也算成功", func(t *testing.T) {
		revokedAt := time.Unix(1_700_000_050, 0).UTC()

		sessionRepository := &fakeAccountSecuritySessionRepository{
			session: &model.AuthSession{
				ID:        sessionID,
				UserID:    userID,
				RevokedAt: &revokedAt,
			},
		}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{},
			sessionRepository,
			&fakePasswordHasher{},
		)

		if err := service.Logout(
			context.Background(),
			userID,
			sessionID,
		); err != nil {

			t.Fatalf("重复退出应成功：%v", err)
		}
	})

	t.Run("未找到会话收敛为会话失效", func(t *testing.T) {
		sessionRepository := &fakeAccountSecuritySessionRepository{
			revokeErr: repository.ErrAuthSessionNotFound,
		}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{},
			sessionRepository,
			&fakePasswordHasher{},
		)

		err := service.Logout(
			context.Background(),
			userID,
			sessionID,
		)

		if !errors.Is(err, ErrAccountSessionInvalid) {
			t.Fatalf("预期会话失效错误，实际为 %v", err)
		}
	})

	rejectedCases := []struct {
		name    string
		session *model.AuthSession
	}{
		{
			name:    "返回空会话",
			session: nil,
		},
		{
			name: "返回别的会话",
			session: &model.AuthSession{
				ID:        "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b03",
				UserID:    userID,
				RevokedAt: new(time.Time),
			},
		},
		{
			name: "返回别的用户的会话",
			session: &model.AuthSession{
				ID:        sessionID,
				UserID:    "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b04",
				RevokedAt: new(time.Time),
			},
		},
		{
			name: "返回未撤销的会话",
			session: &model.AuthSession{
				ID:     sessionID,
				UserID: userID,
			},
		},
	}

	for _, testCase := range rejectedCases {
		t.Run(testCase.name+"时不得声称退出成功", func(t *testing.T) {
			sessionRepository := &fakeAccountSecuritySessionRepository{
				session: testCase.session,
			}

			service := newAccountSecurityServiceForTest(
				&fakeAccountSecurityUserRepository{},
				sessionRepository,
				&fakePasswordHasher{},
			)

			requireAccountSecurityUnavailable(
				t,
				service.Logout(
					context.Background(),
					userID,
					sessionID,
				),
			)
		})
	}

	t.Run("仓储故障收敛为不可用", func(t *testing.T) {
		sessionRepository := &fakeAccountSecuritySessionRepository{
			revokeErr: errors.New("database is down at secret-host"),
		}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{},
			sessionRepository,
			&fakePasswordHasher{},
		)

		err := service.Logout(
			context.Background(),
			userID,
			sessionID,
		)

		requireAccountSecurityUnavailable(t, err)

		if strings.Contains(
			err.Error(),
			"secret-host",
		) {
			t.Fatal("不可用错误不得带出底层依赖细节")
		}
	})
}

// TestAccountSecurityService_LogoutAll 验证全部退出对零条与多条都算成功。
func TestAccountSecurityService_LogoutAll(
	t *testing.T,
) {

	const userID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b11"

	revokedCounts := []struct {
		name         string
		revokedCount int64
	}{
		{
			name:         "撤销多条会话",
			revokedCount: 3,
		},
		{
			name:         "本次新撤销零条",
			revokedCount: 0,
		},
	}

	for _, testCase := range revokedCounts {
		t.Run(testCase.name+"都算成功", func(t *testing.T) {
			sessionRepository := &fakeAccountSecuritySessionRepository{
				revokedCount: testCase.revokedCount,
			}

			service := newAccountSecurityServiceForTest(
				&fakeAccountSecurityUserRepository{},
				sessionRepository,
				&fakePasswordHasher{},
			)

			if err := service.LogoutAll(
				context.Background(),
				userID,
			); err != nil {

				t.Fatalf("全部退出应成功：%v", err)
			}

			if sessionRepository.receivedRevokeAllUserID != userID {
				t.Fatalf(
					"全部退出的用户编号应为 %s，实际为 %s",
					userID,
					sessionRepository.receivedRevokeAllUserID,
				)
			}
		})
	}

	t.Run("仓储故障收敛为不可用", func(t *testing.T) {
		sessionRepository := &fakeAccountSecuritySessionRepository{
			revokeAllErr: errors.New("connection reset"),
		}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{},
			sessionRepository,
			&fakePasswordHasher{},
		)

		requireAccountSecurityUnavailable(
			t,
			service.LogoutAll(
				context.Background(),
				userID,
			),
		)
	})
}

// TestAccountSecurityService_PasswordChangeSuccess 验证改密把预期旧哈希与新哈希交给仓储。
func TestAccountSecurityService_PasswordChangeSuccess(
	t *testing.T,
) {

	const userID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b21"

	user := newActiveAccountSecurityUser(userID)

	userRepository := &fakeAccountSecurityUserRepository{
		user: user,
	}

	sessionRepository := &fakeAccountSecuritySessionRepository{
		changedRevokedCount: 2,
	}

	passwordHasher := &fakePasswordHasher{
		hash:         accountSecurityNewPasswordHash,
		verifyResult: true,
	}

	service := newAccountSecurityServiceForTest(
		userRepository,
		sessionRepository,
		passwordHasher,
	)

	if err := service.ChangePassword(
		context.Background(),
		userID,
		accountSecurityCurrentPassword,
		accountSecurityNewPassword,
	); err != nil {

		t.Fatalf("改密失败：%v", err)
	}

	if userRepository.receivedUserID != userID {
		t.Fatalf("读取的用户编号应为 %s，实际为 %s", userID, userRepository.receivedUserID)
	}

	if !passwordHasher.verifyCalled ||
		passwordHasher.receivedVerifyPassword != accountSecurityCurrentPassword ||
		passwordHasher.receivedEncodedHash != user.PasswordHash {

		t.Fatal("应先用语库中的旧哈希校验当前密码")
	}

	if passwordHasher.receivedPassword != accountSecurityNewPassword {
		t.Fatal("应只对新密码生成哈希")
	}

	if !sessionRepository.changePasswordCalled {
		t.Fatal("应调用单事务改密仓储")
	}

	if sessionRepository.receivedChangeParams.UserID != userID ||
		sessionRepository.receivedChangeParams.ExpectedPasswordHash != user.PasswordHash ||
		sessionRepository.receivedChangeParams.NewPasswordHash != accountSecurityNewPasswordHash {

		t.Fatalf(
			"改密参数应为 %s/预期旧哈希/新哈希，实际为 %+v",
			userID,
			sessionRepository.receivedChangeParams,
		)
	}
}

// TestAccountSecurityService_PasswordChangeCurrentPasswordIncorrect 验证旧密码错误的分支。
func TestAccountSecurityService_PasswordChangeCurrentPasswordIncorrect(
	t *testing.T,
) {

	const userID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b31"

	sessionRepository := &fakeAccountSecuritySessionRepository{}

	passwordHasher := &fakePasswordHasher{
		hash:         accountSecurityNewPasswordHash,
		verifyResult: false,
	}

	service := newAccountSecurityServiceForTest(
		&fakeAccountSecurityUserRepository{
			user: newActiveAccountSecurityUser(userID),
		},
		sessionRepository,
		passwordHasher,
	)

	err := service.ChangePassword(
		context.Background(),
		userID,
		accountSecurityCurrentPassword,
		accountSecurityNewPassword,
	)

	if !errors.Is(err, ErrCurrentPasswordIncorrect) {
		t.Fatalf("预期当前密码错误，实际为 %v", err)
	}

	if passwordHasher.receivedPassword == accountSecurityNewPassword {
		t.Fatal("当前密码不正确时不得生成新哈希")
	}

	if sessionRepository.changePasswordCalled {
		t.Fatal("当前密码不正确时不得进入改密事务")
	}

	requireAccountSecurityErrorHasNoPlaintext(
		t,
		err,
		accountSecurityCurrentPassword,
	)
}

// TestAccountSecurityService_PasswordChangeRejectsInvalidNewPassword 验证新密码规则。
func TestAccountSecurityService_PasswordChangeRejectsInvalidNewPassword(
	t *testing.T,
) {

	const userID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b41"

	cases := []struct {
		name        string
		newPassword string
	}{
		{
			name:        "新密码太短",
			newPassword: "short-password",
		},
		{
			name:        "新密码太长",
			newPassword: strings.Repeat("a", 129),
		},
		{
			name:        "新密码与旧密码相同",
			newPassword: accountSecurityCurrentPassword,
		},
		{
			name:        "新密码只有空白字符且太短",
			newPassword: "      ",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name+"时不进入仓储", func(t *testing.T) {
			sessionRepository := &fakeAccountSecuritySessionRepository{}

			passwordHasher := &fakePasswordHasher{
				hash:         accountSecurityNewPasswordHash,
				verifyResult: true,
			}

			service := newAccountSecurityServiceForTest(
				&fakeAccountSecurityUserRepository{
					user: newActiveAccountSecurityUser(userID),
				},
				sessionRepository,
				passwordHasher,
			)

			err := service.ChangePassword(
				context.Background(),
				userID,
				accountSecurityCurrentPassword,
				testCase.newPassword,
			)

			if !errors.Is(err, ErrInvalidPasswordChange) {
				t.Fatalf("预期新密码不合法错误，实际为 %v", err)
			}

			if passwordHasher.receivedPassword == testCase.newPassword {
				t.Fatal("新密码不合法时不得生成哈希")
			}

			if sessionRepository.changePasswordCalled {
				t.Fatal("新密码不合法时不得进入改密事务")
			}

			requireAccountSecurityErrorHasNoPlaintext(
				t,
				err,
				testCase.newPassword,
			)
		})
	}

	t.Run("多字节字符按字符计数", func(t *testing.T) {
		// 15 个汉字远超 128 字节但只有 15 个字符，属于合法新密码。
		multibytePassword := strings.Repeat("密", 15)

		sessionRepository := &fakeAccountSecuritySessionRepository{}

		passwordHasher := &fakePasswordHasher{
			hash:         accountSecurityNewPasswordHash,
			verifyResult: true,
		}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{
				user: newActiveAccountSecurityUser(userID),
			},
			sessionRepository,
			passwordHasher,
		)

		if err := service.ChangePassword(
			context.Background(),
			userID,
			accountSecurityCurrentPassword,
			multibytePassword,
		); err != nil {

			t.Fatalf("15 个多字节字符应按合法长度处理：%v", err)
		}
	})

	t.Run("密码前后空格属于密码内容", func(t *testing.T) {
		spacedPassword := "  " + accountSecurityNewPassword + "  "

		sessionRepository := &fakeAccountSecuritySessionRepository{}

		passwordHasher := &fakePasswordHasher{
			hash:         accountSecurityNewPasswordHash,
			verifyResult: true,
		}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{
				user: newActiveAccountSecurityUser(userID),
			},
			sessionRepository,
			passwordHasher,
		)

		if err := service.ChangePassword(
			context.Background(),
			userID,
			accountSecurityCurrentPassword,
			spacedPassword,
		); err != nil {

			t.Fatalf("带空格的新密码应被接受：%v", err)
		}

		if passwordHasher.receivedPassword != spacedPassword {
			t.Fatal("密码不得被 TrimSpace")
		}
	})
}

// TestAccountSecurityService_PasswordChangeUserDisabled 验证禁用用户不验密也不生成哈希。
func TestAccountSecurityService_PasswordChangeUserDisabled(
	t *testing.T,
) {

	const userID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b51"

	user := newActiveAccountSecurityUser(userID)
	user.Status = model.UserStatusDisabled

	sessionRepository := &fakeAccountSecuritySessionRepository{}

	passwordHasher := &fakePasswordHasher{
		hash:         accountSecurityNewPasswordHash,
		verifyResult: true,
	}

	service := newAccountSecurityServiceForTest(
		&fakeAccountSecurityUserRepository{
			user: user,
		},
		sessionRepository,
		passwordHasher,
	)

	err := service.ChangePassword(
		context.Background(),
		userID,
		accountSecurityCurrentPassword,
		accountSecurityNewPassword,
	)

	if !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("预期用户禁用错误，实际为 %v", err)
	}

	if passwordHasher.verifyCalled {
		t.Fatal("禁用用户不应再校验密码")
	}

	if passwordHasher.receivedPassword != "" {
		t.Fatal("禁用用户不应生成新哈希")
	}

	if sessionRepository.changePasswordCalled {
		t.Fatal("禁用用户不应进入改密事务")
	}
}

// TestAccountSecurityService_PasswordChangeDependencyErrors 验证依赖失败的分类。
func TestAccountSecurityService_PasswordChangeDependencyErrors(
	t *testing.T,
) {

	const userID = "6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b61"

	userMissingCases := []struct {
		name string
		user *model.User
		err  error
	}{
		{
			name: "用户未找到",
			err:  repository.ErrUserNotFound,
		},
		{
			name: "用户读取故障",
			err:  errors.New("database is down at secret-host"),
		},
		{
			name: "用户返回空",
			user: nil,
		},
		{
			name: "用户编号不一致",
			user: newActiveAccountSecurityUser("6f1c1f60-2f6e-4f5a-9d3b-3c1f0f2a1b62"),
		},
		{
			name: "用户密码哈希为空",
			user: &model.User{
				ID:     userID,
				Status: model.UserStatusActive,
			},
		},
	}

	for _, testCase := range userMissingCases {
		t.Run(testCase.name+"时收敛正确", func(t *testing.T) {
			sessionRepository := &fakeAccountSecuritySessionRepository{}

			service := newAccountSecurityServiceForTest(
				&fakeAccountSecurityUserRepository{
					user: testCase.user,
					err:  testCase.err,
				},
				sessionRepository,
				&fakePasswordHasher{},
			)

			err := service.ChangePassword(
				context.Background(),
				userID,
				accountSecurityCurrentPassword,
				accountSecurityNewPassword,
			)

			if errors.Is(testCase.err, repository.ErrUserNotFound) {
				if !errors.Is(err, ErrAccountSessionInvalid) {
					t.Fatalf("用户消失应收敛为会话失效，实际为 %v", err)
				}
			} else {
				requireAccountSecurityUnavailable(t, err)
			}

			if sessionRepository.changePasswordCalled {
				t.Fatal("用户不可用时不得进入改密事务")
			}
		})
	}

	t.Run("校验旧密码失败时收敛为不可用", func(t *testing.T) {
		sessionRepository := &fakeAccountSecuritySessionRepository{}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{
				user: newActiveAccountSecurityUser(userID),
			},
			sessionRepository,
			&fakePasswordHasher{
				verifyErr: errors.New("argon2id unavailable"),
			},
		)

		requireAccountSecurityUnavailable(
			t,
			service.ChangePassword(
				context.Background(),
				userID,
				accountSecurityCurrentPassword,
				accountSecurityNewPassword,
			),
		)

		if sessionRepository.changePasswordCalled {
			t.Fatal("旧密码校验失败时不得进入改密事务")
		}
	})

	t.Run("生成新哈希失败时收敛为不可用", func(t *testing.T) {
		sessionRepository := &fakeAccountSecuritySessionRepository{}

		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{
				user: newActiveAccountSecurityUser(userID),
			},
			sessionRepository,
			&fakePasswordHasher{
				verifyResult: true,
				err:          errors.New("argon2id unavailable"),
			},
		)

		err := service.ChangePassword(
			context.Background(),
			userID,
			accountSecurityCurrentPassword,
			accountSecurityNewPassword,
		)

		requireAccountSecurityUnavailable(t, err)

		if sessionRepository.changePasswordCalled {
			t.Fatal("哈希失败时不得进入改密事务")
		}

		requireAccountSecurityErrorHasNoPlaintext(
			t,
			err,
			accountSecurityNewPassword,
		)
	})

	repositoryErrorCases := []struct {
		name     string
		repoErr  error
		expected error
	}{
		{
			name:     "并发改密冲突是独立错误",
			repoErr:  repository.ErrAuthSessionPasswordConflict,
			expected: ErrAccountPasswordConflict,
		},
		{
			name:     "事务内发现用户已禁用",
			repoErr:  repository.ErrAuthSessionUserDisabled,
			expected: ErrUserDisabled,
		},
		{
			name:     "事务内发现用户已消失",
			repoErr:  repository.ErrUserNotFound,
			expected: ErrAccountSessionInvalid,
		},
	}

	for _, testCase := range repositoryErrorCases {
		t.Run(testCase.name, func(t *testing.T) {
			service := newAccountSecurityServiceForTest(
				&fakeAccountSecurityUserRepository{
					user: newActiveAccountSecurityUser(userID),
				},
				&fakeAccountSecuritySessionRepository{
					changeErr: testCase.repoErr,
				},
				&fakePasswordHasher{
					hash:         accountSecurityNewPasswordHash,
					verifyResult: true,
				},
			)

			err := service.ChangePassword(
				context.Background(),
				userID,
				accountSecurityCurrentPassword,
				accountSecurityNewPassword,
			)

			if !errors.Is(err, testCase.expected) {
				t.Fatalf("预期 %v，实际为 %v", testCase.expected, err)
			}

			if testCase.expected == ErrAccountPasswordConflict &&
				errors.Is(err, ErrCurrentPasswordIncorrect) {

				t.Fatal("并发冲突不得伪装成当前密码错误")
			}
		})
	}

	t.Run("改密事务故障收敛为不可用", func(t *testing.T) {
		service := newAccountSecurityServiceForTest(
			&fakeAccountSecurityUserRepository{
				user: newActiveAccountSecurityUser(userID),
			},
			&fakeAccountSecuritySessionRepository{
				changeErr: errors.New("serialization failure at secret-host"),
			},
			&fakePasswordHasher{
				hash:         accountSecurityNewPasswordHash,
				verifyResult: true,
			},
		)

		err := service.ChangePassword(
			context.Background(),
			userID,
			accountSecurityCurrentPassword,
			accountSecurityNewPassword,
		)

		requireAccountSecurityUnavailable(t, err)

		if strings.Contains(
			err.Error(),
			"secret-host",
		) {
			t.Fatal("不可用错误不得带出底层依赖细节")
		}
	})
}

// TestAccountSecurityService_UnavailableErrorMessage 验证不可用错误保留内部原因但不外泄。
func TestAccountSecurityService_UnavailableErrorMessage(
	t *testing.T,
) {

	cause := errors.New("database is down at secret-host")

	err := accountSecurityUnavailable(cause)

	requireAccountSecurityUnavailable(t, err)

	if !errors.Is(err, cause) {
		t.Fatal("内部原因应可通过 errors.Is 找回，便于日志定位")
	}
}
