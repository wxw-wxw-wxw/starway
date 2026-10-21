package token

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer = "starway-backend"

	minSecretLength = 32
)

// ErrInvalidToken 表示 JWT 无效、过期或无法通过验证。
var ErrInvalidToken = errors.New("invalid token")

// ErrWeakSecret 表示 JWT HMAC 密钥长度不足。
var ErrWeakSecret = errors.New("jwt secret is too short")

// ErrInvalidTTL 表示 Access Token 的有效时间配置无效。
var ErrInvalidTTL = errors.New("invalid access token ttl")

// ErrInvalidUserID 表示用户编号为空或不是 uuid 形式。
var ErrInvalidUserID = errors.New("invalid user id")

// ErrInvalidSessionID 表示会话编号为空或不是 uuid 形式。
var ErrInvalidSessionID = errors.New("invalid session id")

// Claims 表示 Starway Access Token 中携带的声明。
//
// SessionID 是数据库会话编号 sid：带 sid 的令牌由严格会话认证中间件回查数据库
// 后放行，令牌里的角色只是历史字段，不参与授权判断。
//
// 两个字段都带 omitempty：会话令牌的载荷里不出现 role，旧令牌的载荷里不出现
// sid，两种令牌各自只携带自己用得到的字段。
type Claims struct {
	Role string `json:"role,omitempty"`

	SessionID string `json:"sid,omitempty"`

	jwt.RegisteredClaims
}

// Manager 负责 JWT Access Token 的生成和验证。
type Manager struct {
	secret []byte

	accessTokenTTL time.Duration

	now func() time.Time
}

// NewManager 创建 JWT TokenManager。
func NewManager(
	secret string,
	accessTokenTTL time.Duration,
) (*Manager, error) {

	if len([]byte(secret)) < minSecretLength {
		return nil, ErrWeakSecret
	}

	if accessTokenTTL <= 0 {
		return nil, ErrInvalidTTL
	}

	return &Manager{
		secret: []byte(
			secret,
		),

		accessTokenTTL: accessTokenTTL,

		now: time.Now,
	}, nil
}

// Generate 生成用户的 JWT Access Token。
func (m *Manager) Generate(
	userID string,
	role string,
) (string, error) {

	now := m.now()

	claims := Claims{
		Role: role,

		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer,

			Subject: userID,

			IssuedAt: jwt.NewNumericDate(
				now,
			),

			ExpiresAt: jwt.NewNumericDate(
				now.Add(
					m.accessTokenTTL,
				),
			),
		},
	}

	return m.sign(
		claims,
	)
}

// GenerateForSession 生成绑定数据库会话的 Access Token。
//
// 与 Generate 的差别：令牌额外带上会话编号 sid，且不写角色——权限由中间件回查
// 数据库后的最新角色决定，令牌本身不携带授权信息。签名算法、签发者与默认有效期
// 与旧令牌保持一致。
//
// 编号先规范化为小写再签发：uuid 的文本形式大小写都合法，数据库查回的是小写，
// 令牌里写成小写才能与查询结果逐字符对上。编号为空或不是 uuid 形式时拒绝签发：
// 那样的令牌既定位不到会话，也不该被签出来。
func (m *Manager) GenerateForSession(
	userID string,
	sessionID string,
) (string, error) {

	canonicalUserID := strings.ToLower(
		userID,
	)

	canonicalSessionID := strings.ToLower(
		sessionID,
	)

	if !isUUID(canonicalUserID) {
		return "",
			ErrInvalidUserID
	}

	if !isUUID(canonicalSessionID) {
		return "",
			ErrInvalidSessionID
	}

	now := m.now()

	claims := Claims{
		SessionID: canonicalSessionID,

		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer,

			Subject: canonicalUserID,

			IssuedAt: jwt.NewNumericDate(
				now,
			),

			ExpiresAt: jwt.NewNumericDate(
				now.Add(
					m.accessTokenTTL,
				),
			),
		},
	}

	return m.sign(
		claims,
	)
}

// sign 使用当前密钥与 HS256 签署声明。
func (m *Manager) sign(
	claims Claims,
) (string, error) {

	token := jwt.NewWithClaims(
		jwt.SigningMethodHS256,
		claims,
	)

	signedToken, err := token.SignedString(
		m.secret,
	)

	if err != nil {
		return "",
			fmt.Errorf(
				"sign access token: %w",
				err,
			)
	}

	return signedToken, nil
}

// Parse 验证 JWT Access Token 并返回其中的声明。
func (m *Manager) Parse(
	tokenString string,
) (*Claims, error) {

	claims := &Claims{}

	parsedToken, err := jwt.ParseWithClaims(
		tokenString,
		claims,
		func(
			token *jwt.Token,
		) (any, error) {

			return m.secret, nil
		},
		jwt.WithValidMethods(
			[]string{
				jwt.SigningMethodHS256.Alg(),
			},
		),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithIssuer(
			issuer,
		),
		jwt.WithTimeFunc(
			m.now,
		),
	)

	if err != nil {
		return nil,
			fmt.Errorf(
				"%w: %v",
				ErrInvalidToken,
				err,
			)
	}

	if !parsedToken.Valid {
		return nil, ErrInvalidToken
	}

	if claims.Subject == "" ||
		claims.IssuedAt == nil {

		return nil, ErrInvalidToken
	}

	// 旧令牌没有 sid，必须带角色；带 sid 的新令牌角色可以为空，因为它不靠角色
	// 授权。这里只放宽新令牌，旧令牌原有的约束不变。
	if claims.SessionID == "" &&
		claims.Role == "" {

		return nil, ErrInvalidToken
	}

	return claims, nil
}

// isUUID 判断编号是否为 8-4-4-4-12 的 uuid 文本形式。
//
// 与 internal/agentruntime 的同名校验口径一致：长度、四个连字符位置与十六进制
// 内容都要成立。中间件另有一份等价实现，避免为复用而扩大本包的公开接口。
func isUUID(
	value string,
) bool {
	if len(value) != 36 {
		return false
	}

	for _, position := range []int{8, 13, 18, 23} {
		if value[position] != '-' {
			return false
		}
	}

	compact := value[:8] +
		value[9:13] +
		value[14:18] +
		value[19:23] +
		value[24:]

	_, err := hex.DecodeString(compact)
	return err == nil
}
