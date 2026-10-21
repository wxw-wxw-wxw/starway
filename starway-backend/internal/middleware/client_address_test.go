package middleware

import (
	"errors"            // 判断地址解析的稳定错误哨兵。
	"net/http"          // 构造请求头。
	"net/http/httptest" // 构造带 RemoteAddr 的请求。
	"net/netip"         // 构造受信代理网段与规范化断言。
	"testing"           // 提供 Go 单元测试能力。
)

// testTrustedPrefixes 返回本文件统一使用的受信网段：一个 IPv4 大网段加一个
// /24，足以覆盖"单跳""多跳""全链受信"三种分支。
func testTrustedPrefixes(t *testing.T) []netip.Prefix {
	t.Helper()

	return []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),

		netip.MustParsePrefix("192.168.1.0/24"),
	}
}

// newTestClientAddressRequest 构造只带 RemoteAddr 与 X-Forwarded-For 的请求。
//
// 多层转发头用多次 AddHeader 表达，与 HTTP 报文里的多行转发头一致。
func newTestClientAddressRequest(
	t *testing.T,
	remoteAddr string,
	forwardedLines ...string,
) *http.Request {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)

	request.RemoteAddr = remoteAddr

	for _, line := range forwardedLines {
		request.Header.Add("X-Forwarded-For", line)
	}

	return request
}

// TestClientAddressResolveIgnoresForwardedHeaderFromUntrustedPeer 确认没有受信
// 代理时客户端就是直接对端：客户端自填的 X-Forwarded-For 必须完全不参与判定。
func TestClientAddressResolveIgnoresForwardedHeaderFromUntrustedPeer(t *testing.T) {
	resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

	request := newTestClientAddressRequest(
		t,
		"203.0.113.9:5555",
		"198.51.100.7, 10.0.0.9",
	)

	address, err := resolver.Resolve(request)
	if err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}

	if address != "203.0.113.9" {
		t.Fatalf("address = %q, want %q", address, "203.0.113.9")
	}
}

// TestClientAddressResolveWithoutTrustedProxies 确认空网段等价于"不信任任何
// 代理"：即使转发头看起来像受信代理地址，也必须被忽略。
func TestClientAddressResolveWithoutTrustedProxies(t *testing.T) {
	resolver := NewTrustedProxyResolver(nil)

	request := newTestClientAddressRequest(
		t,
		"203.0.113.9:5555",
		"10.0.0.9",
	)

	address, err := resolver.Resolve(request)
	if err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}

	if address != "203.0.113.9" {
		t.Fatalf("address = %q, want %q", address, "203.0.113.9")
	}
}

// TestClientAddressResolveBehindTrustedProxy 覆盖受信代理之后的取值规则：
// 从右向左跳过受信代理，第一个不受信地址就是客户端；整条链都受信时取最左
// 地址；完全没有转发头时退回直接代理地址。
func TestClientAddressResolveBehindTrustedProxy(t *testing.T) {
	testCases := []struct {
		name           string
		remoteAddr     string
		forwardedLines []string
		want           string
	}{
		{
			name:           "单跳受信代理",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"198.51.100.7"},
			want:           "198.51.100.7",
		},
		{
			name:           "多跳受信代理取最右不受信地址",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"198.51.100.7, 10.0.0.9, 192.168.1.6"},
			want:           "198.51.100.7",
		},
		{
			name:           "最右一项不受信",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"198.51.100.7, 203.0.113.9"},
			want:           "203.0.113.9",
		},
		{
			name:           "整条链全部受信取最左地址",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"10.0.0.3, 192.168.1.6"},
			want:           "10.0.0.3",
		},
		{
			name:       "受信代理没有转发头时退回代理地址",
			remoteAddr: "192.168.1.6:443",
			want:       "192.168.1.6",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

			request := newTestClientAddressRequest(
				t,
				testCase.remoteAddr,
				testCase.forwardedLines...,
			)

			address, err := resolver.Resolve(request)
			if err != nil {
				t.Fatalf("Resolve returned error: %v", err)
			}

			if address != testCase.want {
				t.Fatalf("address = %q, want %q", address, testCase.want)
			}
		})
	}
}

// TestClientAddressResolveMergesForwardedLines 确认多行转发头按出现顺序合并，
// 合并顺序直接决定从右向左的遍历结果。
func TestClientAddressResolveMergesForwardedLines(t *testing.T) {
	resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

	request := newTestClientAddressRequest(
		t,
		"10.0.0.5:443",
		"198.51.100.7, 10.0.0.9",
		"192.168.1.6",
	)

	address, err := resolver.Resolve(request)
	if err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}

	if address != "198.51.100.7" {
		t.Fatalf("address = %q, want %q", address, "198.51.100.7")
	}
}

// TestClientAddressResolveRejectsMalformedInput 确认非法输入返回稳定错误：
// 受信代理给出的坏链必须拒绝本次受限请求，不受信来源的坏链必须被直接忽略，
// 两者不能互相污染。
func TestClientAddressResolveRejectsMalformedInput(t *testing.T) {
	testCases := []struct {
		name           string
		remoteAddr     string
		forwardedLines []string
		wantErr        error
	}{
		{
			name:       "直接对端不是地址端口组合",
			remoteAddr: "not-an-address",
			wantErr:    ErrInvalidRemoteAddress,
		},
		{
			name:       "直接对端缺少端口",
			remoteAddr: "203.0.113.9",
			wantErr:    ErrInvalidRemoteAddress,
		},
		{
			name:           "受信代理给出空项",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"198.51.100.7,,10.0.0.9"},
			wantErr:        ErrInvalidForwardedChain,
		},
		{
			name:           "受信代理给出纯空白转发头",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"   "},
			wantErr:        ErrInvalidForwardedChain,
		},
		{
			name:           "受信代理给出带方括号的地址",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"[2001:db8::1]"},
			wantErr:        ErrInvalidForwardedChain,
		},
		{
			name:           "受信代理给出非 IP 文本",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"unknown"},
			wantErr:        ErrInvalidForwardedChain,
		},
		{
			name:           "受信代理给出带区域标识的 IPv6 地址",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"fe80::1%eth0"},
			wantErr:        ErrInvalidForwardedChain,
		},
		{
			name:           "受信代理给出的链里混入带区域标识的地址",
			remoteAddr:     "10.0.0.5:443",
			forwardedLines: []string{"198.51.100.7, fe80::1%eth0"},
			wantErr:        ErrInvalidForwardedChain,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

			request := newTestClientAddressRequest(
				t,
				testCase.remoteAddr,
				testCase.forwardedLines...,
			)

			address, err := resolver.Resolve(request)
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("error = %v, want %v", err, testCase.wantErr)
			}

			if address != "" {
				t.Fatalf("address = %q, want empty on error", address)
			}
		})
	}

	t.Run("不受信来源的坏链被忽略", func(t *testing.T) {
		resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

		request := newTestClientAddressRequest(
			t,
			"203.0.113.9:5555",
			"unknown, ,",
		)

		address, err := resolver.Resolve(request)
		if err != nil {
			t.Fatalf("Resolve returned error: %v", err)
		}

		if address != "203.0.113.9" {
			t.Fatalf("address = %q, want %q", address, "203.0.113.9")
		}
	})
}

// TestClientAddressResolveNormalizesMappedIPv4 确认 IPv4 映射 IPv6 在两端都被
// 规范化：对端与转发链里的 ::ffff: 形式都要与普通 IPv4 得到同一个地址，否则
// 同一客户端会因为表示形式不同而落到两个桶里。
func TestClientAddressResolveNormalizesMappedIPv4(t *testing.T) {
	resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

	t.Run("映射形式的直接对端", func(t *testing.T) {
		request := newTestClientAddressRequest(t, "[::ffff:203.0.113.9]:443")

		address, err := resolver.Resolve(request)
		if err != nil {
			t.Fatalf("Resolve returned error: %v", err)
		}

		if address != "203.0.113.9" {
			t.Fatalf("address = %q, want %q", address, "203.0.113.9")
		}
	})

	t.Run("映射形式的受信代理与客户端", func(t *testing.T) {
		request := newTestClientAddressRequest(
			t,
			"[::ffff:10.0.0.5]:443",
			"::ffff:198.51.100.7",
		)

		address, err := resolver.Resolve(request)
		if err != nil {
			t.Fatalf("Resolve returned error: %v", err)
		}

		if address != "198.51.100.7" {
			t.Fatalf("address = %q, want %q", address, "198.51.100.7")
		}
	})

	t.Run("映射形式的 IPv6 客户端保持 IPv6", func(t *testing.T) {
		request := newTestClientAddressRequest(t, "10.0.0.5:443", "2001:db8::7")

		address, err := resolver.Resolve(request)
		if err != nil {
			t.Fatalf("Resolve returned error: %v", err)
		}

		if address != "2001:db8::7" {
			t.Fatalf("address = %q, want %q", address, "2001:db8::7")
		}
	})

	t.Run("返回值是规范化地址而不是原文", func(t *testing.T) {
		request := newTestClientAddressRequest(
			t,
			"10.0.0.5:443",
			"2001:0db8:0000:0000:0000:0000:0000:0007",
		)

		address, err := resolver.Resolve(request)
		if err != nil {
			t.Fatalf("Resolve returned error: %v", err)
		}

		if _, err := netip.ParseAddr(address); err != nil {
			t.Fatalf("address %q is not a parseable address: %v", address, err)
		}

		if address != "2001:db8::7" {
			t.Fatalf("address = %q, want %q", address, "2001:db8::7")
		}
	})
}

// TestClientAddressResolveKeepsDirectPeerZoneNormalization 固定本轮收紧的边界：
// 区域标识只在 X-Forwarded-For 里被拒绝；直接对端的区域标识仍按原有规则规范化掉，
// 避免同一个客户端因为本机表示形式不同落到两个桶里。
func TestClientAddressResolveKeepsDirectPeerZoneNormalization(t *testing.T) {
	resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

	t.Run("直接对端的区域标识被规范化", func(t *testing.T) {
		request := newTestClientAddressRequest(t, "[fe80::1%eth0]:5555")

		address, err := resolver.Resolve(request)
		if err != nil {
			t.Fatalf("Resolve returned error: %v", err)
		}

		if address != "fe80::1" {
			t.Fatalf("address = %q, want %q", address, "fe80::1")
		}
	})

	t.Run("同样形式出现在转发头里必须被拒绝", func(t *testing.T) {
		request := newTestClientAddressRequest(t, "10.0.0.5:443", "fe80::1%eth0")

		address, err := resolver.Resolve(request)
		if !errors.Is(err, ErrInvalidForwardedChain) {
			t.Fatalf("error = %v, want %v", err, ErrInvalidForwardedChain)
		}

		if address != "" {
			t.Fatalf("address = %q, want empty on error", address)
		}
	})
}

// TestClientAddressResolveRejectsNilRequest 确认空请求不会被当成合法来源。
func TestClientAddressResolveRejectsNilRequest(t *testing.T) {
	resolver := NewTrustedProxyResolver(testTrustedPrefixes(t))

	address, err := resolver.Resolve(nil)
	if !errors.Is(err, ErrInvalidRemoteAddress) {
		t.Fatalf("error = %v, want %v", err, ErrInvalidRemoteAddress)
	}

	if address != "" {
		t.Fatalf("address = %q, want empty on error", address)
	}
}
