package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit" // 受限入口的集中准入组件。
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/service"
)

// AuthService 定义 AuthHandler 所需要的注册业务能力。
//
// 登录不再走这里：登录改成建立设备会话并签发带会话编号的令牌，由
// SessionLoginService 负责。
type AuthService interface {
	Register(
		ctx context.Context,
		username string,
		password string,
		roles ...string,
	) (*model.User, error)
}

// SessionLoginService 定义登录建立会话并签发凭据的能力。
type SessionLoginService interface {
	LoginWithSession(
		ctx context.Context,
		username string,
		password string,
	) (*service.SessionLoginResult, error)
}

// RefreshService 定义刷新令牌轮换能力。
//
// clientAddress 由处理器按受信代理规则解析后传入：刷新业务要用它完成只依赖 IP
// 的准入判定，自己无法从令牌里得到可信来源。
type RefreshService interface {
	Refresh(
		ctx context.Context,
		rawRefreshToken string,
		csrfToken string,
		clientAddress string,
	) (*service.RefreshResult, error)
}

// AccountSecurityService 定义退出与改密码能力。
//
// 三个方法都只接收认证中间件已经确认过的用户编号与会话编号，业务层不重新解析令牌。
type AccountSecurityService interface {
	Logout(
		ctx context.Context,
		userID string,
		sessionID string,
	) error

	LogoutAll(
		ctx context.Context,
		userID string,
	) error

	ChangePassword(
		ctx context.Context,
		userID string,
		currentPassword string,
		newPassword string,
	) error
}

// AuthHandler 负责认证相关的 HTTP 请求与响应。
type AuthHandler struct {
	authService AuthService

	sessionLoginService SessionLoginService

	refreshService RefreshService

	accountSecurityService AccountSecurityService

	// admission 是受限入口的集中准入组件；准入结果由 admit 统一映射成响应。
	admission ratelimit.Admission

	// clientAddressResolver 解析可信客户端地址，用于选定额度作用域。
	clientAddressResolver ClientAddressResolver

	authSettings AuthSettings

	logger *zap.Logger
}

// NewAuthHandler 创建认证 HTTP 处理器。
//
// 准入组件与地址解析器都是必需依赖：缺任何一个都无法为受限入口提供额度
// 保护，因此在这里拒绝，而不是让服务带着一个空依赖启动。
func NewAuthHandler(
	authService AuthService,
	sessionLoginService SessionLoginService,
	refreshService RefreshService,
	accountSecurityService AccountSecurityService,
	admission ratelimit.Admission,
	clientAddressResolver ClientAddressResolver,
	authSettings AuthSettings,
	logger *zap.Logger,
) (*AuthHandler, error) {

	if admission == nil {
		return nil, errors.New("handler: admission is required")
	}

	if clientAddressResolver == nil {
		return nil, errors.New("handler: client address resolver is required")
	}

	return &AuthHandler{
		authService: authService,

		sessionLoginService: sessionLoginService,

		refreshService: refreshService,

		accountSecurityService: accountSecurityService,

		admission: admission,

		clientAddressResolver: clientAddressResolver,

		authSettings: authSettings,

		logger: logger,
	}, nil
}

// registerRequest 表示注册接口的请求体。
type registerRequest struct {
	Username string          `json:"username"`
	Password string          `json:"password"`
	Role     json.RawMessage `json:"role"`
}

// registerResponse 表示注册成功后返回给客户端的用户信息。
type registerResponse struct {
	ID string `json:"id"`

	Username string `json:"username"`

	Role string `json:"role"`

	Status string `json:"status"`

	CreatedAt time.Time `json:"created_at"`
}

// loginRequest 表示登录接口的请求体。
type loginRequest struct {
	Username string `json:"username"`

	Password string `json:"password"`
}

// loginResponse 表示登录和刷新成功后返回的 Access Token。
//
// 刷新令牌与 CSRF 校验值只出现在各自的 Cookie 里，绝不进入响应体。
type loginResponse struct {
	AccessToken string `json:"access_token"`

	TokenType string `json:"token_type"`
}

// errorResponse 表示 API 的错误响应。
type errorResponse struct {
	Code string `json:"code"`

	Message string `json:"message"`
}

// passwordChangeRequest 表示改密码接口的请求体。
//
// 两个字段都不做 TrimSpace：空格是密码内容的一部分。字段缺失留给格式校验处理，
// 与“请求体根本解析不了”分开成两个错误码。
type passwordChangeRequest struct {
	CurrentPassword string `json:"current_password"`

	NewPassword string `json:"new_password"`
}

const (
	// passwordChangeMinRunes 是新密码的最短长度，与注册接口保持一致。
	passwordChangeMinRunes = 15

	// passwordChangeMaxRunes 是新旧密码共用的最长长度。
	passwordChangeMaxRunes = 128
)

// Register 处理用户注册请求。
//
// 顺序固定为：请求体与格式校验 → 客户端地址解析 → 注册 IP 准入 → 创建用户。
// 无效 JSON、非法用户名或密码不消耗额度；格式合法但用户名已存在的请求会消耗
// 一次额度，否则攻击者可以用"已知存在的用户名"无限探测。
func (h *AuthHandler) Register(
	c *gin.Context,
) {

	var request registerRequest

	if err := c.ShouldBindJSON(
		&request,
	); err != nil {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效",
			},
		)

		return
	}

	role := model.UserRoleStudent
	if request.Role != nil {
		if err := json.Unmarshal(request.Role, &role); err != nil {
			c.JSON(http.StatusBadRequest, errorResponse{Code: "invalid_registration_role", Message: "只能注册学生或教师账号"})
			return
		}
		// JSON null is not the same as an omitted role.
		if strings.TrimSpace(string(request.Role)) == "null" {
			role = ""
		}
	}
	if _, err := model.PublicRegistrationRole(role); err != nil {
		c.JSON(http.StatusBadRequest, errorResponse{Code: "invalid_registration_role", Message: "只能注册学生或教师账号"})
		return
	}

	request.Username = strings.TrimSpace(
		request.Username,
	)

	usernameLength := utf8.RuneCountInString(
		request.Username,
	)

	if usernameLength < 3 ||
		usernameLength > 32 {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_username",
				Message: "用户名长度必须为 3 到 32 个字符",
			},
		)

		return
	}

	passwordLength := utf8.RuneCountInString(
		request.Password,
	)

	if passwordLength < 15 ||
		passwordLength > 128 {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_password",
				Message: "密码长度必须为 15 到 128 个字符",
			},
		)

		return
	}

	address, ok := resolveClientAddress(c, h.clientAddressResolver)
	if !ok {
		return
	}

	if !admit(c, func(ctx context.Context) error {
		return h.admission.AllowRegister(ctx, address)
	}) {
		return
	}

	user, err := h.authService.Register(
		c.Request.Context(),
		request.Username,
		request.Password,
		role,
	)

	if errors.Is(
		err,
		repository.ErrUserAlreadyExists,
	) {

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "username_already_exists",
				Message: "用户名已存在",
			},
		)

		return
	}

	if err != nil {

		h.logger.Error(
			"register user failed",
			zap.Error(err),
		)

		c.JSON(
			http.StatusInternalServerError,
			errorResponse{
				Code:    "internal_error",
				Message: "服务器内部错误",
			},
		)

		return
	}

	c.JSON(
		http.StatusCreated,
		registerResponse{
			ID:        user.ID,
			Username:  user.Username,
			Role:      user.Role,
			Status:    user.Status,
			CreatedAt: user.CreatedAt,
		},
	)
}

// Login 校验凭据、建立设备会话并签发带会话编号的访问令牌。
//
// 顺序固定为：请求来源校验 → 请求体与格式校验 → 客户端地址解析 → 登录主体与
// 来源 IP 原子准入 → 建会话与签发 → 写 Cookie 与响应体。
//
// 来源不过关、格式非法或额度耗尽时都不校验密码、不查库、不写任何 Cookie：密码
// 哈希验证是登录最贵的一步，也是最需要额度保护的一步。注册接口不涉及 Cookie，
// 因此不做来源校验。
func (h *AuthHandler) Login(
	c *gin.Context,
) {

	if !h.authSettings.requestOriginAllowed(c) {

		writeOriginNotAllowed(c)

		return
	}

	var request loginRequest

	if err := c.ShouldBindJSON(
		&request,
	); err != nil {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效",
			},
		)

		return
	}

	request.Username = strings.TrimSpace(
		request.Username,
	)

	usernameLength := utf8.RuneCountInString(
		request.Username,
	)

	passwordLength := utf8.RuneCountInString(
		request.Password,
	)

	if usernameLength < 3 ||
		usernameLength > 32 ||
		passwordLength == 0 ||
		passwordLength > 128 {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_login_request",
				Message: "用户名或密码格式无效",
			},
		)

		return
	}

	address, ok := resolveClientAddress(c, h.clientAddressResolver)
	if !ok {
		return
	}

	if !admit(c, func(ctx context.Context) error {
		return h.admission.AllowLogin(ctx, address, request.Username)
	}) {
		return
	}

	result, err := h.sessionLoginService.LoginWithSession(
		c.Request.Context(),
		request.Username,
		request.Password,
	)

	if err != nil {

		h.writeLoginServiceError(c, err)

		return
	}

	if !isSessionLoginResultComplete(result) {

		// 凭据不完整时宁可让客户端重新登录，也不写出半枚 Cookie。
		h.logger.Error(
			"login returned incomplete credentials",
		)

		writeAuthUnavailable(c)

		return
	}

	h.authSettings.writeLoginCookies(
		c,
		result.RefreshToken,
		result.CSRFValue,
		result.SessionExpiresAt,
	)

	c.JSON(
		http.StatusOK,
		loginResponse{
			AccessToken: result.AccessToken,
			TokenType:   "Bearer",
		},
	)
}

// Refresh 用刷新 Cookie 换取新的访问令牌与新刷新 Cookie。
//
// 这是公开路由（没有访问令牌也能调用），但不是无认证路由：先校验请求来源，再用
// 常量时间比较请求头与 Cookie 中的 CSRF 值，然后解析可信客户端地址，最后才把
// 刷新令牌原文与地址交给业务层，由业务层完成准入、与库中摘要核对并原子轮换。
// 前置拒绝的路径既不查询数据库也不轮换凭据，因此不消耗额度；业务层的准入失败
// 由这里统一映射成 429 或 503。任何失败都不写新 Cookie，也不清除旧 Cookie：晚到
// 的失败响应不应该覆盖其他请求刚写入的新凭据。
func (h *AuthHandler) Refresh(
	c *gin.Context,
) {

	if !h.authSettings.requestOriginAllowed(c) {

		writeOriginNotAllowed(c)

		return
	}

	rawRefreshToken, err := c.Cookie(
		h.authSettings.refreshCookieName(),
	)

	if err != nil ||
		rawRefreshToken == "" {

		// 没有刷新 Cookie 就是没有凭据，不必打扰业务层。
		writeInvalidRefreshCredentials(c)

		return
	}

	csrfHeaderValue, ok := requestCSRFHeader(c)

	if !ok {

		writeRefreshCSRFFailure(c)

		return
	}

	csrfCookieValue, err := c.Cookie(
		h.authSettings.csrfCookieName(),
	)

	if err != nil ||
		!csrfValuesMatch(
			csrfHeaderValue,
			csrfCookieValue,
		) {

		writeRefreshCSRFFailure(c)

		return
	}

	address, ok := resolveClientAddress(
		c,
		h.clientAddressResolver,
	)

	if !ok {
		return
	}

	result, err := h.refreshService.Refresh(
		c.Request.Context(),
		rawRefreshToken,
		csrfHeaderValue,
		address,
	)

	if err != nil {

		// 业务层的准入失败必须先于业务错误映射：额度耗尽与依赖不可用都不是
		// 凭据问题，不能改写成 401。
		if isAdmissionError(err) {

			writeAdmissionError(c, err)

			return
		}

		h.writeRefreshServiceError(c, err)

		return
	}

	if !isRefreshResultComplete(result) {

		h.logger.Error(
			"refresh returned incomplete credentials",
		)

		writeAuthUnavailable(c)

		return
	}

	h.authSettings.writeRefreshCookie(
		c,
		result.RefreshToken,
		result.SessionExpiresAt,
	)

	c.JSON(
		http.StatusOK,
		loginResponse{
			AccessToken: result.AccessToken,
			TokenType:   "Bearer",
		},
	)
}

// Logout 处理当前设备退出请求。
//
// 只撤销访问令牌里的那一条会话：其他设备不受影响。数据库确认撤销之后才清除两枚
// Cookie；任何失败都不写 Set-Cookie，避免失败响应覆盖并发请求刚写入的有效凭据。
func (h *AuthHandler) Logout(
	c *gin.Context,
) {

	userID, sessionID, ok := h.authorizeAccountStateChange(c)

	if !ok {
		return
	}

	if err := h.accountSecurityService.Logout(
		c.Request.Context(),
		userID,
		sessionID,
	); err != nil {

		h.writeAccountSecurityError(
			c,
			"logout failed",
			err,
		)

		return
	}

	h.authSettings.clearAuthCookies(c)

	c.Status(http.StatusNoContent)
}

// LogoutAll 处理全部设备退出请求。
//
// 包含当前设备在内的全部会话都被撤销；其他设备的 Cookie 无法由本响应删除，但它们
// 的会话已经失效，下一次受保护请求与刷新都会失败并要求重新登录。
func (h *AuthHandler) LogoutAll(
	c *gin.Context,
) {

	userID, _, ok := h.authorizeAccountStateChange(c)

	if !ok {
		return
	}

	if err := h.accountSecurityService.LogoutAll(
		c.Request.Context(),
		userID,
	); err != nil {

		h.writeAccountSecurityError(
			c,
			"logout all failed",
			err,
		)

		return
	}

	h.authSettings.clearAuthCookies(c)

	c.Status(http.StatusNoContent)
}

// ChangePassword 处理改密码请求。
//
// 请求体解析失败（空体、语法错误、字段类型不对）与密码规则不合规分开成两个错误码：
// 前者是 invalid_request，后者是 invalid_password_change，两者的客户端处置不同。
// 数据库事务提交成功后才清除 Cookie——改密成功后当前设备也要重新登录。
func (h *AuthHandler) ChangePassword(
	c *gin.Context,
) {

	userID, _, ok := h.authorizeAccountStateChange(c)

	if !ok {
		return
	}

	var request passwordChangeRequest

	if err := c.ShouldBindJSON(
		&request,
	); err != nil {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "请求体格式无效",
			},
		)

		return
	}

	if !isPasswordChangeRequestValid(request) {

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_password_change",
				Message: "新密码格式无效或与当前密码相同",
			},
		)

		return
	}

	if err := h.accountSecurityService.ChangePassword(
		c.Request.Context(),
		userID,
		request.CurrentPassword,
		request.NewPassword,
	); err != nil {

		h.writeAccountSecurityError(
			c,
			"change password failed",
			err,
		)

		return
	}

	h.authSettings.clearAuthCookies(c)

	c.Status(http.StatusNoContent)
}

// authorizeAccountStateChange 执行三个状态变更接口共用的前置校验。
//
// 顺序固定为：来源精确匹配 → CSRF 双提交常量时间相等 → 从认证上下文读取用户与会话
// 编号。这里不再回查数据库里的 CSRF 摘要：三条路由已经要求访问令牌并由 SessionAuth
// 回查过会话，Origin 加双提交 CSRF 的作用是阻止浏览器跨站发起状态变更。
//
// 任一步失败都不调用业务服务、不写任何 Cookie，响应已经写好并返回 false。
func (h *AuthHandler) authorizeAccountStateChange(
	c *gin.Context,
) (string, string, bool) {

	if !h.authSettings.requestOriginAllowed(c) {

		writeOriginNotAllowed(c)

		return "", "", false
	}

	csrfHeaderValue, ok := requestCSRFHeader(c)

	if !ok {

		writeRefreshCSRFFailure(c)

		return "", "", false
	}

	csrfCookieValue, err := c.Cookie(
		h.authSettings.csrfCookieName(),
	)

	if err != nil ||
		!csrfValuesMatch(
			csrfHeaderValue,
			csrfCookieValue,
		) {

		writeRefreshCSRFFailure(c)

		return "", "", false
	}

	userID, valid := authenticatedUserID(c)

	if !valid {

		h.logger.Error(
			"user ID missing from request context",
		)

		writeMissingContext(
			c,
			"用户上下文不存在",
		)

		return "", "", false
	}

	sessionID, valid := authenticatedSessionID(c)

	if !valid {

		h.logger.Error(
			"session ID missing from request context",
		)

		writeMissingContext(
			c,
			"会话上下文不存在",
		)

		return "", "", false
	}

	return userID, sessionID, true
}

// isPasswordChangeRequestValid 校验改密请求的字段与密码规则。
//
// 当前密码非空且不超过 128 个字符；新密码 15 到 128 个字符；新旧明文不能相同。
// 长度按 Unicode 字符计数，且一律不做 TrimSpace：空格属于密码内容。业务层还会把
// 新密码规则再查一遍，这里的作用是让不合规请求在调用业务服务之前就被拒绝。
func isPasswordChangeRequestValid(
	request passwordChangeRequest,
) bool {

	currentPasswordLength := utf8.RuneCountInString(
		request.CurrentPassword,
	)

	if currentPasswordLength == 0 ||
		currentPasswordLength > passwordChangeMaxRunes {

		return false
	}

	newPasswordLength := utf8.RuneCountInString(
		request.NewPassword,
	)

	if newPasswordLength < passwordChangeMinRunes ||
		newPasswordLength > passwordChangeMaxRunes {

		return false
	}

	return request.NewPassword != request.CurrentPassword
}

// writeAccountSecurityError 把账号安全业务错误映射成公开响应。
//
// 旧密码错误固定为 400，绝不能用 401：前端会把 401 当作访问令牌失效并强制登出，而
// 这里只是用户输错了旧密码。并发冲突是独立的 409，因为用户输入本身没有错。其余失败
// 一律固定文案的 503，既不透露底层依赖报错，也不让客户端误以为应当重试密码。
func (h *AuthHandler) writeAccountSecurityError(
	c *gin.Context,
	logMessage string,
	err error,
) {

	switch {
	case errors.Is(err, service.ErrCurrentPasswordIncorrect):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "current_password_incorrect",
				Message: "当前密码不正确",
			},
		)

	case errors.Is(err, service.ErrInvalidPasswordChange):

		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_password_change",
				Message: "新密码格式无效或与当前密码相同",
			},
		)

	case errors.Is(err, service.ErrAccountPasswordConflict):

		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "password_change_conflict",
				Message: "密码已被修改，请重新登录后再试",
			},
		)

	case errors.Is(err, service.ErrAccountSessionInvalid):

		writeSessionInvalid(c)

	case errors.Is(err, service.ErrUserDisabled):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

	default:

		h.logger.Error(
			logMessage,
			zap.Error(err),
		)

		writeAuthUnavailable(c)
	}
}

// writeSessionInvalid 返回会话失效的固定响应。
//
// 文案与认证中间件的 session_invalid 保持一致：客户端处置都是重新登录。
func writeSessionInvalid(
	c *gin.Context,
) {

	c.JSON(
		http.StatusUnauthorized,
		errorResponse{
			Code:    "session_invalid",
			Message: "会话无效或已过期",
		},
	)
}

// writeMissingContext 返回认证上下文缺失的固定响应。
//
// 沿用仓库既有的 missing_context 约定（500）：能进入受保护处理器却没有上下文，说明
// 路由或中间件装配出了问题，属于服务端错误，不是客户端凭据问题，因此不返回 401。
func writeMissingContext(
	c *gin.Context,
	message string,
) {

	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "missing_context",
			Message: message,
		},
	)
}

// writeLoginServiceError 把登录业务错误映射成公开响应。
//
// 凭据错误与用户禁用沿用既有 401/403 语义；其余失败一律固定文案的 503，既不透露
// 底层依赖报错，也不让客户端误以为应当重试密码。
func (h *AuthHandler) writeLoginServiceError(
	c *gin.Context,
	err error,
) {

	switch {
	case errors.Is(err, service.ErrInvalidCredentials):

		c.JSON(
			http.StatusUnauthorized,
			errorResponse{
				Code:    "invalid_credentials",
				Message: "用户名或密码错误",
			},
		)

	case errors.Is(err, service.ErrUserDisabled):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

	default:

		h.logger.Error(
			"login user failed",
			zap.Error(err),
		)

		writeAuthUnavailable(c)
	}
}

// writeRefreshServiceError 把刷新业务错误映射成公开响应。
//
// 401 的三种来源（未知令牌、会话已撤销或到期、超窗重放的已撤销会话）对外合并成同一个
// 错误码，客户端处置都是重新登录，也不给攻击者留下"重放是否被识别"的探针。
func (h *AuthHandler) writeRefreshServiceError(
	c *gin.Context,
	err error,
) {

	switch {
	case errors.Is(err, service.ErrRefreshInvalidCredentials),
		errors.Is(err, service.ErrRefreshSessionInvalid),
		errors.Is(err, service.ErrRefreshReplayDetected):

		writeInvalidRefreshCredentials(c)

	case errors.Is(err, service.ErrRefreshCSRFMismatch):

		writeRefreshCSRFFailure(c)

	case errors.Is(err, service.ErrRefreshUserDisabled):

		c.JSON(
			http.StatusForbidden,
			errorResponse{
				Code:    "user_disabled",
				Message: "用户已被禁用",
			},
		)

	case errors.Is(err, service.ErrRefreshConflict):

		// 五秒内的并发败者：不写也不清 Cookie，客户端保留现有凭据稍后重试。
		c.JSON(
			http.StatusConflict,
			errorResponse{
				Code:    "refresh_conflict",
				Message: "刷新请求冲突，请稍后重试",
			},
		)

	default:

		h.logger.Error(
			"refresh session failed",
			zap.Error(err),
		)

		writeAuthUnavailable(c)
	}
}

// writeOriginNotAllowed 返回来源校验失败的固定响应。
func writeOriginNotAllowed(
	c *gin.Context,
) {

	c.JSON(
		http.StatusForbidden,
		errorResponse{
			Code:    "origin_not_allowed",
			Message: "请求来源不被允许",
		},
	)
}

// writeInvalidRefreshCredentials 返回无效刷新凭据的固定响应。
func writeInvalidRefreshCredentials(
	c *gin.Context,
) {

	c.JSON(
		http.StatusUnauthorized,
		errorResponse{
			Code:    "invalid_refresh_credentials",
			Message: "刷新凭据无效，请重新登录",
		},
	)
}

// writeRefreshCSRFFailure 返回 CSRF 校验失败的固定响应。
func writeRefreshCSRFFailure(
	c *gin.Context,
) {

	c.JSON(
		http.StatusForbidden,
		errorResponse{
			Code:    "refresh_csrf_mismatch",
			Message: "刷新请求校验失败",
		},
	)
}

// writeAuthUnavailable 返回认证依赖不可用的固定响应。
func writeAuthUnavailable(
	c *gin.Context,
) {

	c.JSON(
		http.StatusServiceUnavailable,
		errorResponse{
			Code:    "auth_unavailable",
			Message: "认证服务暂不可用，请稍后重试",
		},
	)
}

// isSessionLoginResultComplete 确认登录结果可以安全地写成两枚 Cookie。
func isSessionLoginResultComplete(
	result *service.SessionLoginResult,
) bool {

	return result != nil &&
		result.AccessToken != "" &&
		result.RefreshToken != "" &&
		result.CSRFValue != "" &&
		!result.SessionExpiresAt.IsZero()
}

// isRefreshResultComplete 确认刷新结果可以安全地写成新刷新 Cookie。
func isRefreshResultComplete(
	result *service.RefreshResult,
) bool {

	return result != nil &&
		result.AccessToken != "" &&
		result.RefreshToken != "" &&
		!result.SessionExpiresAt.IsZero()
}
