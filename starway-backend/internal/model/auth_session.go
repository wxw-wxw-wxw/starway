package model

import "time"

// AuthSession 表示一次设备或浏览器登录建立的认证会话。
//
// 会话保存 CSRF 校验值的摘要与生命周期时间；明文刷新令牌、Cookie 值
// 都不进入本模型。用户删除时会话随外键级联删除。
type AuthSession struct {
	ID string

	UserID string

	// CSRFTokenHash 是浏览器 CSRF Cookie 中明文校验值的 SHA-256 摘要。
	CSRFTokenHash []byte

	CreatedAt time.Time

	ExpiresAt time.Time

	// RevokedAt 非空表示该会话已被退出或撤销。
	RevokedAt *time.Time
}

// AuthRefreshToken 表示会话内一枚刷新令牌的轮换记录。
//
// 表中只保存令牌哈希，且每枚令牌单独成行、不被后继覆盖，因此更早的旧令牌
// 仍能定位到所属会话并识别重放。
type AuthRefreshToken struct {
	ID string

	SessionID string

	// TokenHash 是刷新令牌明文的不透明哈希。
	TokenHash []byte

	// RotatedFromTokenID 指向被本次轮换取代的旧令牌；首枚令牌为空。
	RotatedFromTokenID *string

	IssuedAt time.Time

	// UsedAt 非空表示该令牌已被用于轮换，不可再次使用。
	UsedAt *time.Time
}
