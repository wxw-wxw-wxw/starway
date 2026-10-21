package handler

import (
	"crypto/subtle" // 常量时间比较 CSRF 请求头与 Cookie。
	"net/http"      // 构造并写入 Cookie。
	"strings"       // 规范化请求头取值。
	"time"          // 使用数据库给出的会话绝对到期时间。

	"github.com/gin-gonic/gin" // 从请求上下文读写 Cookie 与请求头。
)

const (
	// CSRFFieldHeaderName 是前端放 CSRF 校验值的自定义请求头名称。
	CSRFFieldHeaderName = "X-Starway-CSRF"

	// productionRefreshCookieName 是生产环境的刷新令牌 Cookie。
	//
	// __Host- 前缀强制该 Cookie 必须带 Secure、Path=/ 且不带 Domain，浏览器只把它
	// 发给设置它的那个主机，子域拿不到。
	productionRefreshCookieName = "__Host-starway_refresh"

	// productionCSRFCookieName 是生产环境的 CSRF 校验值 Cookie。
	productionCSRFCookieName = "__Host-starway_csrf"

	// 本地模式不使用 __Host- 前缀：本地是明文 HTTP，而带前缀的 Cookie 必须是 Secure，
	// 否则浏览器直接丢弃。Secure=false 只在显式 local 模式下出现。
	localRefreshCookieName = "starway_refresh"

	localCSRFCookieName = "starway_csrf"
)

// AuthSettings 是一次装配固定的认证接口设置。
//
// AllowedOrigin 是唯一的允许来源（纯 origin）；Production 决定 Cookie 名称前缀与
// Secure 属性。生产部署必须让前端与 API 使用同一主机名：CSRF Cookie 是主机专属的
// （不带 Domain），前端脚本只有与 API 同主机的页面才能读到它并填写请求头。
type AuthSettings struct {
	AllowedOrigin string

	Production bool
}

// refreshCookieName 返回当前模式下刷新令牌 Cookie 的名称。
func (s AuthSettings) refreshCookieName() string {

	if s.Production {
		return productionRefreshCookieName
	}

	return localRefreshCookieName
}

// csrfCookieName 返回当前模式下 CSRF 校验值 Cookie 的名称。
func (s AuthSettings) csrfCookieName() string {

	if s.Production {
		return productionCSRFCookieName
	}

	return localCSRFCookieName
}

// refreshCookie 构造刷新令牌 Cookie。
//
// 只设置数据库给出的绝对到期时间：不使用本机时钟计算 Max-Age，多实例时钟偏差会让
// 数据库里仍然有效的会话在浏览器侧提前过期。HttpOnly 让页面脚本读不到刷新令牌。
func (s AuthSettings) refreshCookie(
	value string,
	expiresAt time.Time,
) *http.Cookie {

	return &http.Cookie{
		Name:  s.refreshCookieName(),
		Value: value,

		Path: "/",

		// 不设置 Domain：Cookie 只属于当前主机，不扩散到子域。
		Expires: expiresAt,

		HttpOnly: true,

		Secure: s.Production,

		SameSite: http.SameSiteStrictMode,
	}
}

// csrfCookie 构造页面可读的 CSRF 校验值 Cookie。
//
// 与刷新 Cookie 同路径、同到期时间、同 Secure 与 SameSite、同样不设 Domain，
// 区别只在名称与 HttpOnly：刷新那枚是 HttpOnly=true，这枚必须是 false，
// 页面才读得到它并把值放进自定义请求头。
func (s AuthSettings) csrfCookie(
	value string,
	expiresAt time.Time,
) *http.Cookie {

	return &http.Cookie{
		Name:  s.csrfCookieName(),
		Value: value,

		Path: "/",

		Expires: expiresAt,

		HttpOnly: false,

		Secure: s.Production,

		SameSite: http.SameSiteStrictMode,
	}
}

// writeLoginCookies 写入登录成功后的两枚 Cookie。
func (s AuthSettings) writeLoginCookies(
	c *gin.Context,
	refreshToken string,
	csrfValue string,
	expiresAt time.Time,
) {

	http.SetCookie(
		c.Writer,
		s.refreshCookie(refreshToken, expiresAt),
	)

	http.SetCookie(
		c.Writer,
		s.csrfCookie(csrfValue, expiresAt),
	)
}

// writeRefreshCookie 写入刷新成功后的新刷新令牌 Cookie。
//
// 只写这一枚：CSRF 校验值在会话内保持不变，库中摘要也没变，重写它既无必要，
// 也会把同一个值再发一遍。
func (s AuthSettings) writeRefreshCookie(
	c *gin.Context,
	refreshToken string,
	expiresAt time.Time,
) {

	http.SetCookie(
		c.Writer,
		s.refreshCookie(refreshToken, expiresAt),
	)
}

// authCookieDeletionExpires 是删除 Cookie 时使用的固定过去时间。
//
// 用固定常量而不是 time.Now()：删除指令不该依赖本机时钟，多实例之间的时钟偏差也不会
// 让删除失效。它与负的 MaxAge 一起表达“立刻丢弃这枚 Cookie”。
var authCookieDeletionExpires = time.Unix(0, 0).UTC()

// deletionCookie 构造一枚删除语义的 Cookie。
//
// 名称、Path、Domain、Secure、SameSite 与 HttpOnly 全部复用签发时的取值——删除的必须
// 正是当初写下的那一枚，属性不一致浏览器不会覆盖它。值为空、到期时间为固定的过去时间，
// MaxAge 取负值：这里的 MaxAge 是删除指令（Go 会序列化成 Max-Age=0），不是按本机时钟
// 计算有效期，因此与签发 Cookie 不设 Max-Age 的约束不冲突。
func (s AuthSettings) deletionCookie(
	name string,
	httpOnly bool,
) *http.Cookie {

	return &http.Cookie{
		Name:  name,
		Value: "",

		Path: "/",

		// 不设置 Domain：与签发时一致，只删除当前主机上的那一枚。
		Expires: authCookieDeletionExpires,

		MaxAge: -1,

		HttpOnly: httpOnly,

		Secure: s.Production,

		SameSite: http.SameSiteStrictMode,
	}
}

// clearAuthCookies 同时清除刷新 Cookie 与 CSRF Cookie。
//
// 只在退出或改密的数据库操作确实成功之后调用：失败响应不该覆盖并发请求刚写入的有效
// Cookie，也不该在凭据仍然有效时把它们删掉。
func (s AuthSettings) clearAuthCookies(
	c *gin.Context,
) {

	http.SetCookie(
		c.Writer,
		s.deletionCookie(
			s.refreshCookieName(),
			true,
		),
	)

	http.SetCookie(
		c.Writer,
		s.deletionCookie(
			s.csrfCookieName(),
			false,
		),
	)
}

// requestOriginAllowed 判断请求来源是否与配置的唯一允许来源精确一致。
//
// 缺失、空值、"null"（沙箱或跨源重定向会产生）、出现多次、以及任何协议/主机/端口
// 不同都拒绝。配置侧已保证允许来源是纯 origin，因此这里只做全等比较，不放行
// 任何前缀匹配或通配。
func (s AuthSettings) requestOriginAllowed(
	c *gin.Context,
) bool {

	if c == nil ||
		c.Request == nil {

		return false
	}

	origins := c.Request.Header.Values("Origin")

	if len(origins) != 1 {
		return false
	}

	origin := strings.TrimSpace(origins[0])

	if origin == "" ||
		origin == "null" ||
		origin != s.AllowedOrigin {

		return false
	}

	return s.AllowedOrigin != ""
}

// requestCSRFHeader 取出唯一的 CSRF 请求头取值。
//
// 缺失或出现多次都按无效处理：多值可能来自代理拼接，不能挑一个当作客户端本意。
func requestCSRFHeader(
	c *gin.Context,
) (string, bool) {

	if c == nil ||
		c.Request == nil {

		return "", false
	}

	values := c.Request.Header.Values(CSRFFieldHeaderName)

	if len(values) != 1 {
		return "", false
	}

	value := values[0]

	if value == "" {
		return "", false
	}

	return value, true
}

// csrfValuesMatch 以常量时间比较请求头与 Cookie 中的 CSRF 校验值。
//
// 这只是双提交的第一道校验：真正的判定仍是任务 4 服务与库中摘要的比较，两者都通过
// 才算合法。任一侧为空直接判定不匹配，不做真值比较。
func csrfValuesMatch(
	headerValue string,
	cookieValue string,
) bool {

	if headerValue == "" ||
		cookieValue == "" {

		return false
	}

	return subtle.ConstantTimeCompare(
		[]byte(headerValue),
		[]byte(cookieValue),
	) == 1
}
