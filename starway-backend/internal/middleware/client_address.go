package middleware

import (
	"errors"    // 定义地址解析的稳定错误哨兵。
	"net"       // 拆分 RemoteAddr 的主机与端口。
	"net/http"  // 读取请求对端与转发头。
	"net/netip" // 与转发链共用同一套规范化语义。
	"strings"   // 拆分多行转发头里的逗号分隔项。
)

// 地址解析的稳定错误：调用方只按哨兵判断，不依赖错误文本，也不猜测地址。
var (
	// ErrInvalidRemoteAddress 表示直接对端地址无法解析。
	ErrInvalidRemoteAddress = errors.New("client address: remote address is invalid")

	// ErrInvalidForwardedChain 表示受信代理给出的 X-Forwarded-For 链非法。
	ErrInvalidForwardedChain = errors.New("client address: forwarded chain is invalid")
)

// ClientAddressResolver 解析限流使用的客户端地址。
//
// 接口放在这里是因为解析规则属于传输层细节；消费方（HTTP 处理器）只需按
// 本接口接收依赖，不必依赖具体实现。
type ClientAddressResolver interface {
	Resolve(request *http.Request) (string, error)
}

// TrustedProxyResolver 只信任显式配置的反向代理网段。
//
// 不得改用 Gin 默认代理设置下的 ClientIP()：那会信任客户端自填的转发头，
// 让任何人都能伪造限流主体。这里的规则是确定的：直接对端不受信时所有转发头
// 一律忽略；对端受信时从右向左跳过受信代理，取第一个不受信地址。
type TrustedProxyResolver struct {
	prefixes []netip.Prefix
}

// NewTrustedProxyResolver 创建解析器；空网段表示不信任任何代理。
//
// 网段必须已经过配置层校验（合法 CIDR、已规范化、不含 0.0.0.0/0 与 ::/0）；
// 这里复制一份，避免调用方后续修改切片影响判定。
func NewTrustedProxyResolver(
	prefixes []netip.Prefix,
) *TrustedProxyResolver {

	return &TrustedProxyResolver{
		prefixes: append(
			[]netip.Prefix(nil),
			prefixes...,
		),
	}
}

// Resolve 返回本次请求的客户端地址规范形式。
func (r *TrustedProxyResolver) Resolve(
	request *http.Request,
) (string, error) {

	if request == nil {
		return "", ErrInvalidRemoteAddress
	}

	peer, err := parseClientPeerAddress(request.RemoteAddr)
	if err != nil {
		return "", err
	}

	if r == nil || !r.trusts(peer) {
		// 不受信来源：连转发链都不解析，坏头不会影响普通路由。
		return peer.String(), nil
	}

	chain, err := parseForwardedChain(
		request.Header.Values("X-Forwarded-For"),
	)
	if err != nil {
		return "", err
	}

	if len(chain) == 0 {
		// 受信代理没有给出转发头：退回代理地址本身。多个客户端会因为共享
		// 这个更严格的桶而被一起限制，不会造成绕过。
		return peer.String(), nil
	}

	for index := len(chain) - 1; index >= 0; index-- {
		if r.trusts(chain[index]) {
			continue
		}

		return chain[index].String(), nil
	}

	// 整条链都是受信代理：使用最左侧的有效地址。
	return chain[0].String(), nil
}

// trusts 判断地址是否落在受信代理网段内。
func (r *TrustedProxyResolver) trusts(
	address netip.Addr,
) bool {

	for _, prefix := range r.prefixes {
		if prefix.Contains(address) {
			return true
		}
	}

	return false
}

// parseClientPeerAddress 解析直接对端地址。
//
// 只接受 host:port 形式；IPv4 映射 IPv6 与 IPv6 区域标识都会被规范化，避免
// 同一个客户端因为表示形式不同落到不同的桶里。
func parseClientPeerAddress(
	remoteAddr string,
) (netip.Addr, error) {

	host, _, err := net.SplitHostPort(
		strings.TrimSpace(remoteAddr),
	)
	if err != nil {
		return netip.Addr{}, ErrInvalidRemoteAddress
	}

	address, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, ErrInvalidRemoteAddress
	}

	address = address.Unmap().WithZone("")
	if !address.IsValid() {
		return netip.Addr{}, ErrInvalidRemoteAddress
	}

	return address, nil
}

// parseForwardedChain 把多行、逗号分隔的转发头合并成一条有序链。
//
// 空项、带非法字符或不是合法 IP 的项都让整条链作废：受信代理给出的链不可信
// 时宁可拒绝本次受限请求，也不能猜一个地址。
func parseForwardedChain(
	lines []string,
) ([]netip.Addr, error) {

	if len(lines) == 0 {
		return nil, nil
	}

	chain := make([]netip.Addr, 0, len(lines))

	for _, line := range lines {
		for _, item := range strings.Split(line, ",") {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				return nil, ErrInvalidForwardedChain
			}

			address, err := netip.ParseAddr(trimmed)
			if err != nil {
				return nil, ErrInvalidForwardedChain
			}

			// 带区域标识的地址（如 fe80::1%eth0）只在特定主机上可解析，不是
			// 可比较的客户端地址：接受它会让同一个客户端按主机名落到不同桶。
			// 直接对端不受此限制，它的区域标识由内核给出且只用于本机比较。
			if address.Zone() != "" {
				return nil, ErrInvalidForwardedChain
			}

			address = address.Unmap()
			if !address.IsValid() {
				return nil, ErrInvalidForwardedChain
			}

			chain = append(chain, address)
		}
	}

	return chain, nil
}
