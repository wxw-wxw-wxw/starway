package token

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "01234567890123456789012345678901"

// TestManager_GenerateAndParse 验证合法 Token 可以生成并解析。
func TestManager_GenerateAndParse(
	t *testing.T,
) {

	manager, err := NewManager(
		testSecret,
		15*time.Minute,
	)

	if err != nil {
		t.Fatal(err)
	}

	fixedTime := time.Date(
		2026,
		time.August,
		19,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	manager.now = func() time.Time {
		return fixedTime
	}

	tokenString, err := manager.Generate(
		"user-123",
		"student",
	)

	if err != nil {
		t.Fatal(err)
	}

	claims, err := manager.Parse(
		tokenString,
	)

	if err != nil {
		t.Fatal(err)
	}

	if claims.Subject != "user-123" {
		t.Fatalf(
			"expected subject user-123, got %s",
			claims.Subject,
		)
	}

	if claims.Role != "student" {
		t.Fatalf(
			"expected role student, got %s",
			claims.Role,
		)
	}

	if claims.Issuer != issuer {
		t.Fatalf(
			"expected issuer %s, got %s",
			issuer,
			claims.Issuer,
		)
	}

	expectedExpiration := fixedTime.Add(
		15 * time.Minute,
	)

	if claims.ExpiresAt == nil ||
		!claims.ExpiresAt.Time.Equal(
			expectedExpiration,
		) {

		t.Fatal(
			"unexpected token expiration time",
		)
	}
}

// TestManager_Parse_ExpiredToken 验证过期 Token 会被拒绝。
func TestManager_Parse_ExpiredToken(
	t *testing.T,
) {

	manager, err := NewManager(
		testSecret,
		15*time.Minute,
	)

	if err != nil {
		t.Fatal(err)
	}

	issuedAt := time.Date(
		2026,
		time.August,
		19,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	manager.now = func() time.Time {
		return issuedAt
	}

	tokenString, err := manager.Generate(
		"user-123",
		"student",
	)

	if err != nil {
		t.Fatal(err)
	}

	manager.now = func() time.Time {
		return issuedAt.Add(
			16 * time.Minute,
		)
	}

	_, err = manager.Parse(
		tokenString,
	)

	if !errors.Is(
		err,
		ErrInvalidToken,
	) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}
}

// TestManager_Parse_WrongSecret 验证使用不同密钥时签名校验失败。
func TestManager_Parse_WrongSecret(
	t *testing.T,
) {

	firstManager, err := NewManager(
		testSecret,
		15*time.Minute,
	)

	if err != nil {
		t.Fatal(err)
	}

	secondManager, err := NewManager(
		"abcdefghijklmnopqrstuvwxyz123456",
		15*time.Minute,
	)

	if err != nil {
		t.Fatal(err)
	}

	tokenString, err := firstManager.Generate(
		"user-123",
		"student",
	)

	if err != nil {
		t.Fatal(err)
	}

	_, err = secondManager.Parse(
		tokenString,
	)

	if !errors.Is(
		err,
		ErrInvalidToken,
	) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}
}

// TestManager_Parse_TamperedToken 验证 Token 内容被修改后会被拒绝。
func TestManager_Parse_TamperedToken(
	t *testing.T,
) {

	manager, err := NewManager(
		testSecret,
		15*time.Minute,
	)

	if err != nil {
		t.Fatal(err)
	}

	tokenString, err := manager.Generate(
		"user-123",
		"student",
	)

	if err != nil {
		t.Fatal(err)
	}

	parts := strings.Split(
		tokenString,
		".",
	)

	if len(parts) != 3 {
		t.Fatal(
			"expected JWT to contain three parts",
		)
	}

	if strings.HasSuffix(
		parts[1],
		"A",
	) {
		parts[1] = parts[1][:len(parts[1])-1] + "B"
	} else {
		parts[1] = parts[1][:len(parts[1])-1] + "A"
	}

	tamperedToken := strings.Join(
		parts,
		".",
	)

	_, err = manager.Parse(
		tamperedToken,
	)

	if !errors.Is(
		err,
		ErrInvalidToken,
	) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}
}

// TestManager_Parse_RejectsUnexpectedAlgorithm 验证非 HS256 Token 会被拒绝。
func TestManager_Parse_RejectsUnexpectedAlgorithm(
	t *testing.T,
) {

	manager, err := NewManager(
		testSecret,
		15*time.Minute,
	)

	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()

	claims := Claims{
		Role: "student",

		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer,

			Subject: "user-123",

			IssuedAt: jwt.NewNumericDate(
				now,
			),

			ExpiresAt: jwt.NewNumericDate(
				now.Add(
					15 * time.Minute,
				),
			),
		},
	}

	unexpectedToken := jwt.NewWithClaims(
		jwt.SigningMethodHS512,
		claims,
	)

	tokenString, err := unexpectedToken.SignedString(
		[]byte(testSecret),
	)

	if err != nil {
		t.Fatal(err)
	}

	_, err = manager.Parse(
		tokenString,
	)

	if !errors.Is(
		err,
		ErrInvalidToken,
	) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}
}

// TestNewManager_WeakSecret 验证过短 JWT 密钥会被拒绝。
func TestNewManager_WeakSecret(
	t *testing.T,
) {

	_, err := NewManager(
		"short-secret",
		15*time.Minute,
	)

	if !errors.Is(
		err,
		ErrWeakSecret,
	) {
		t.Fatalf(
			"expected ErrWeakSecret, got %v",
			err,
		)
	}
}

// 会话令牌的编号形式与数据库主键一致，都是 uuid。
const (
	testSessionUserID = "11111111-1111-4111-8111-111111111111"

	testSessionID = "22222222-2222-4222-8222-222222222222"
)

// newTestManagerAt 创建时钟固定在指定时刻的 JWT Manager。
func newTestManagerAt(
	t *testing.T,
	now time.Time,
) *Manager {

	t.Helper()

	manager, err := NewManager(
		testSecret,
		15*time.Minute,
	)

	if err != nil {
		t.Fatal(err)
	}

	manager.now = func() time.Time {
		return now
	}

	return manager
}

// TestManager_GenerateForSessionAndParse 验证带会话编号的令牌可以生成并解析。
func TestManager_GenerateForSessionAndParse(
	t *testing.T,
) {

	fixedTime := time.Date(
		2026,
		time.September,
		18,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	manager := newTestManagerAt(
		t,
		fixedTime,
	)

	tokenString, err := manager.GenerateForSession(
		testSessionUserID,
		testSessionID,
	)

	if err != nil {
		t.Fatal(err)
	}

	claims, err := manager.Parse(
		tokenString,
	)

	if err != nil {
		t.Fatal(err)
	}

	if claims.Subject != testSessionUserID {
		t.Fatalf(
			"expected subject %s, got %s",
			testSessionUserID,
			claims.Subject,
		)
	}

	if claims.SessionID != testSessionID {
		t.Fatalf(
			"expected session id %s, got %s",
			testSessionID,
			claims.SessionID,
		)
	}

	// 会话令牌不带角色：授权必须来自数据库，不能来自令牌。
	if claims.Role != "" {
		t.Fatalf(
			"expected empty role, got %s",
			claims.Role,
		)
	}

	if claims.Issuer != issuer {
		t.Fatalf(
			"expected issuer %s, got %s",
			issuer,
			claims.Issuer,
		)
	}

	expectedExpiration := fixedTime.Add(
		15 * time.Minute,
	)

	if claims.ExpiresAt == nil ||
		!claims.ExpiresAt.Time.Equal(
			expectedExpiration,
		) {

		t.Fatal(
			"unexpected token expiration time",
		)
	}
}

// TestManager_GenerateForSession_RejectsInvalidIdentifiers 验证非法编号签不出令牌。
func TestManager_GenerateForSession_RejectsInvalidIdentifiers(
	t *testing.T,
) {

	manager := newTestManagerAt(
		t,
		time.Now(),
	)

	cases := []struct {
		name string

		userID string

		sessionID string

		expected error
	}{
		{
			name:      "空用户编号",
			userID:    "",
			sessionID: testSessionID,
			expected:  ErrInvalidUserID,
		},
		{
			name:      "非 uuid 用户编号",
			userID:    "user-123",
			sessionID: testSessionID,
			expected:  ErrInvalidUserID,
		},
		{
			name:      "空会话编号",
			userID:    testSessionUserID,
			sessionID: "",
			expected:  ErrInvalidSessionID,
		},
		{
			name:      "非 uuid 会话编号",
			userID:    testSessionUserID,
			sessionID: "session-123",
			expected:  ErrInvalidSessionID,
		},
		{
			name:      "连字符错位的会话编号",
			userID:    testSessionUserID,
			sessionID: "22222222-2222-4222-8222-22222222222",
			expected:  ErrInvalidSessionID,
		},
		{
			name:      "含非十六进制字符的会话编号",
			userID:    testSessionUserID,
			sessionID: "2222222z-2222-4222-8222-222222222222",
			expected:  ErrInvalidSessionID,
		},
	}

	for _, testCase := range cases {

		t.Run(
			testCase.name,
			func(t *testing.T) {

				tokenString, err := manager.GenerateForSession(
					testCase.userID,
					testCase.sessionID,
				)

				if !errors.Is(
					err,
					testCase.expected,
				) {
					t.Fatalf(
						"expected %v, got %v",
						testCase.expected,
						err,
					)
				}

				if tokenString != "" {
					t.Fatal(
						"非法编号不得签出令牌",
					)
				}

				// 错误信息只说明编号不合法，不回显编号本身。
				for _, identifier := range []string{
					testCase.userID,
					testCase.sessionID,
				} {

					if identifier != "" &&
						strings.Contains(
							err.Error(),
							identifier,
						) {

						t.Fatalf(
							"错误信息不应包含编号 %s：%v",
							identifier,
							err,
						)
					}
				}
			},
		)
	}
}

// TestManager_Parse_RejectsInvalidSessionTokens 验证会话令牌同样受签名与期限约束。
func TestManager_Parse_RejectsInvalidSessionTokens(
	t *testing.T,
) {

	issuedAt := time.Date(
		2026,
		time.September,
		18,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	issuerManager := newTestManagerAt(
		t,
		issuedAt,
	)

	tokenString, err := issuerManager.GenerateForSession(
		testSessionUserID,
		testSessionID,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Run(
		"过期后解析",
		func(t *testing.T) {

			_, err := newTestManagerAt(
				t,
				issuedAt.Add(
					16*time.Minute,
				),
			).Parse(
				tokenString,
			)

			if !errors.Is(
				err,
				ErrInvalidToken,
			) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}
		},
	)

	t.Run(
		"内容被篡改",
		func(t *testing.T) {

			parts := strings.Split(
				tokenString,
				".",
			)

			if len(parts) != 3 {
				t.Fatal(
					"expected JWT to contain three parts",
				)
			}

			if strings.HasSuffix(
				parts[1],
				"A",
			) {
				parts[1] = parts[1][:len(parts[1])-1] + "B"
			} else {
				parts[1] = parts[1][:len(parts[1])-1] + "A"
			}

			_, err := issuerManager.Parse(
				strings.Join(
					parts,
					".",
				),
			)

			if !errors.Is(
				err,
				ErrInvalidToken,
			) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}
		},
	)

	t.Run(
		"使用其他密钥解析",
		func(t *testing.T) {

			otherManager, err := NewManager(
				"abcdefghijklmnopqrstuvwxyz123456",
				15*time.Minute,
			)

			if err != nil {
				t.Fatal(err)
			}

			_, err = otherManager.Parse(
				tokenString,
			)

			if !errors.Is(
				err,
				ErrInvalidToken,
			) {
				t.Fatalf(
					"expected ErrInvalidToken, got %v",
					err,
				)
			}
		},
	)
}

// TestManager_Parse_OldTokenStillRequiresRole 验证放宽只对带 sid 的新令牌生效。
func TestManager_Parse_OldTokenStillRequiresRole(
	t *testing.T,
) {

	now := time.Now()

	// 手工签一枚既没有 sid 又没有角色的令牌：这不是合法的新令牌，也不是合法的
	// 旧令牌，解析必须拒绝。
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer,

			Subject: testSessionUserID,

			IssuedAt: jwt.NewNumericDate(
				now,
			),

			ExpiresAt: jwt.NewNumericDate(
				now.Add(
					15 * time.Minute,
				),
			),
		},
	}

	unexpectedToken := jwt.NewWithClaims(
		jwt.SigningMethodHS256,
		claims,
	)

	tokenString, err := unexpectedToken.SignedString(
		[]byte(testSecret),
	)

	if err != nil {
		t.Fatal(err)
	}

	manager := newTestManagerAt(
		t,
		now,
	)

	_, err = manager.Parse(
		tokenString,
	)

	if !errors.Is(
		err,
		ErrInvalidToken,
	) {
		t.Fatalf(
			"expected ErrInvalidToken, got %v",
			err,
		)
	}
}

// tokenPayload 解码 JWT 载荷，用于断言令牌里实际写了哪些字段。
func tokenPayload(
	t *testing.T,
	tokenString string,
) map[string]any {

	t.Helper()

	parts := strings.Split(
		tokenString,
		".",
	)

	if len(parts) != 3 {
		t.Fatalf(
			"expected JWT to contain three parts, got %d",
			len(parts),
		)
	}

	decoded, err := base64.RawURLEncoding.DecodeString(
		parts[1],
	)

	if err != nil {
		t.Fatalf(
			"解码令牌载荷失败：%v",
			err,
		)
	}

	payload := map[string]any{}

	if err := json.Unmarshal(
		decoded,
		&payload,
	); err != nil {
		t.Fatalf(
			"解析令牌载荷失败：%v",
			err,
		)
	}

	return payload
}

// TestManager_GenerateForSession_OmitsEmptyRole 验证会话令牌载荷里没有 role 字段。
func TestManager_GenerateForSession_OmitsEmptyRole(
	t *testing.T,
) {

	manager := newTestManagerAt(
		t,
		time.Now(),
	)

	sessionToken, err := manager.GenerateForSession(
		testSessionUserID,
		testSessionID,
	)

	if err != nil {
		t.Fatal(err)
	}

	sessionPayload := tokenPayload(
		t,
		sessionToken,
	)

	if _, exists := sessionPayload["role"]; exists {
		t.Fatalf(
			"会话令牌载荷不应包含 role 字段：%v",
			sessionPayload,
		)
	}

	if sessionPayload["sid"] != testSessionID {
		t.Fatalf(
			"会话令牌载荷应带会话编号：%v",
			sessionPayload,
		)
	}

	// 旧令牌不受影响：非空角色照样写进载荷，且不凭空多出 sid 字段。
	legacyToken, err := manager.Generate(
		testSessionUserID,
		"student",
	)

	if err != nil {
		t.Fatal(err)
	}

	legacyPayload := tokenPayload(
		t,
		legacyToken,
	)

	if legacyPayload["role"] != "student" {
		t.Fatalf(
			"旧令牌载荷应保留非空角色：%v",
			legacyPayload,
		)
	}

	if _, exists := legacyPayload["sid"]; exists {
		t.Fatalf(
			"旧令牌载荷不应包含 sid 字段：%v",
			legacyPayload,
		)
	}
}

// TestManager_GenerateForSession_NormalizesIdentifiers 验证大写编号被规范成小写。
func TestManager_GenerateForSession_NormalizesIdentifiers(
	t *testing.T,
) {

	manager := newTestManagerAt(
		t,
		time.Now(),
	)

	tokenString, err := manager.GenerateForSession(
		strings.ToUpper(
			testSessionUserID,
		),
		strings.ToUpper(
			testSessionID,
		),
	)

	if err != nil {
		t.Fatal(err)
	}

	claims, err := manager.Parse(
		tokenString,
	)

	if err != nil {
		t.Fatal(err)
	}

	// 数据库查回的是 uuid 的小写形式：令牌里必须也是小写才能逐字符对上。
	if claims.Subject != testSessionUserID {
		t.Fatalf(
			"expected subject %s, got %s",
			testSessionUserID,
			claims.Subject,
		)
	}

	if claims.SessionID != testSessionID {
		t.Fatalf(
			"expected session id %s, got %s",
			testSessionID,
			claims.SessionID,
		)
	}

	payload := tokenPayload(
		t,
		tokenString,
	)

	if payload["sub"] != testSessionUserID ||
		payload["sid"] != testSessionID {

		t.Fatalf(
			"令牌载荷中的编号应为规范小写：%v",
			payload,
		)
	}
}
