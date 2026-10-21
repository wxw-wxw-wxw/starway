package agentruntime

import (
	"context"           // 构造健康探测请求上下文。
	"encoding/json"     // 编码测试健康响应正文。
	"errors"            // 判断底层 Runtime 健康错误。
	"net/http"          // 提供测试 Runtime 健康端点。
	"net/http/httptest" // 创建本地 HTTP 测试服务器。
	"os"                // 为受控 Python 黄金生成进程设置隔离环境。
	"os/exec"           // 调用 Python 正式健康载荷编码入口。
	"path/filepath"     // 从测试文件定位相邻 Python 子模块。
	"runtime"           // 取得当前测试源码位置，不依赖工作目录。
	"strings"           // 拼接测试响应体。
	"sync/atomic"       // 为乱序探测分配确定性调用序号。
	"testing"           // 提供 Go 测试能力。
	"time"              // 配置 Runtime 客户端超时。

	"github.com/wxw-wxw-wxw/starway/internal/config" // 构造经过校验的 Runtime 配置。
)

func TestHealthTrackedClient_Transitions(t *testing.T) {
	available := false
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/runtime/internal/v1/health" {
			t.Fatalf("健康端点路径不正确：%s", request.URL.Path)
		}
		if request.Header.Get("X-Starway-Internal-Token") != strings.Repeat("a", 32) {
			t.Fatal("健康探测没有携带内部认证头")
		}
		if !available {
			writer.WriteHeader(http.StatusServiceUnavailable)
			_, _ = writer.Write([]byte(`{"status":"degraded","dependencies":{"database":"unavailable","model":"available","workflow":"available","rag":"disabled"},"service":"starway-agent-runtime","contract_version":"` + ContractVersion + `"}`))
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"status":"ok","dependencies":{"database":"available","model":"available","workflow":"available","rag":"disabled"},"service":"starway-agent-runtime","contract_version":"` + ContractVersion + `"}`))
	}))
	defer server.Close()

	runtimeConfig := config.AgentRuntimeConfig{
		Enabled:               true,
		BaseURL:               server.URL + "/runtime",
		SharedSecret:          strings.Repeat("a", 32),
		ConnectTimeout:        time.Second,
		ResponseHeaderTimeout: time.Second,
		NoEventTimeout:        time.Second,
		MaxRequestBytes:       1024,
		MaxEventBytes:         1024,
	}
	client, err := NewClient(runtimeConfig)
	if err != nil {
		t.Fatal(err)
	}
	tracked := NewHealthTrackedClient(client)
	if tracked.Status() != "unavailable" || tracked.Available() {
		t.Fatal("初始 Runtime 状态应为不可用")
	}

	if err := tracked.CheckHealth(context.Background()); err == nil || tracked.Available() {
		t.Fatal("不可用 Runtime 探测结果不正确")
	}

	available = true
	if err := tracked.CheckHealth(context.Background()); err != nil || !tracked.Available() || tracked.Status() != "available" {
		t.Fatalf("Runtime 恢复后的健康状态不正确：err=%v available=%v status=%q", err, tracked.Available(), tracked.Status())
	}
}

func TestHealthTrackedClient_OptionalDualPathMalformedDoesNotBreakLegacy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"status":"ok","dependencies":{"database":"available","model":"available","workflow":"available"},"service":"starway-agent-runtime","contract_version":"` + ContractVersion + `","dual_path":{"status":"available","assembly_version":"dual-path-main-assembly-v1","checked_at":{"bad":"shape"}}}`))
	}))
	defer server.Close()
	client, err := NewClient(config.AgentRuntimeConfig{
		Enabled: true, BaseURL: server.URL, SharedSecret: strings.Repeat("a", 32),
		ConnectTimeout: time.Second, ResponseHeaderTimeout: time.Second,
		NoEventTimeout: time.Second, MaxRequestBytes: 1024, MaxEventBytes: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tracked := NewHealthTrackedClient(client)
	if err := tracked.CheckHealth(context.Background()); err != nil || !tracked.Available() {
		t.Fatalf("malformed optional dual-path field must preserve core health: %v", err)
	}
	if _, ok := tracked.DualPathReadiness(time.Now().UTC(), time.Minute); ok {
		t.Fatal("malformed checked_at must leave dual-path unavailable")
	}
}

func TestHealthTrackedClient_RejectsFutureOptionalCheckedAtWithoutBreakingLegacy(t *testing.T) {
	future := time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"status":"ok","dependencies":{"database":"available","model":"available","workflow":"available"},"service":"starway-agent-runtime","contract_version":"` + ContractVersion + `","dual_path":{"status":"available","assembly_version":"dual-path-main-assembly-v1","checked_at":"` + future + `"}}`))
	}))
	defer server.Close()
	client, err := NewClient(testHealthRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tracked := NewHealthTrackedClient(client)
	if err := tracked.CheckHealth(context.Background()); err != nil || !tracked.Available() {
		t.Fatalf("invalid optional checked_at must not break legacy readiness: %v", err)
	}
	if _, ok := tracked.DualPathReadiness(time.Now(), time.Minute); ok {
		t.Fatal("future checked_at must disable only dual-path readiness")
	}
}

func TestParseDualPathReadiness_ClockSkewBoundaries(t *testing.T) {
	now := time.Date(2026, 10, 16, 0, 0, 0, 123456000, time.UTC)
	if dualPathMaxFutureClockSkew != time.Second {
		t.Fatal("future wall-clock tolerance must remain bounded to one second")
	}
	tests := []struct {
		name     string
		offset   time.Duration
		accepted bool
	}{
		{"past", -time.Minute, true},
		{"present", 0, true},
		{"observed_windows_clock_difference", 580300 * time.Nanosecond, true},
		{"inside_tolerance", time.Second - time.Nanosecond, true},
		{"exact_tolerance", time.Second, true},
		{"outside_tolerance", time.Second + time.Nanosecond, false},
		{"clearly_future", time.Minute, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			checkedAt := now.Add(test.offset)
			raw, err := json.Marshal(map[string]string{
				"status":           "available",
				"assembly_version": "dual-path-main-assembly-v1",
				"checked_at":       checkedAt.Format(time.RFC3339Nano),
			})
			if err != nil {
				t.Fatal(err)
			}
			readiness := parseDualPathReadinessAt(raw, now)
			if (readiness != nil) != test.accepted {
				t.Fatalf("offset=%v: accepted=%v, want %v", test.offset, readiness != nil, test.accepted)
			}
			if readiness != nil && (!readiness.CheckedAt.Equal(checkedAt) ||
				readiness.Status != "available" || readiness.AssemblyVersion != "dual-path-main-assembly-v1") {
				t.Fatalf("parser must preserve the original health facts: %+v", readiness)
			}
		})
	}
}

func TestParseDualPathReadiness_ClockSkewDoesNotAcceptMalformedMetadata(t *testing.T) {
	now := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		raw  string
	}{
		{"missing", ""},
		{"null", `null`},
		{"malformed_json", `{`},
		{"non_string_timestamp", `{"status":"available","assembly_version":"v1","checked_at":123}`},
		{"invalid_timestamp", `{"status":"available","assembly_version":"v1","checked_at":"invalid"}`},
		{"missing_timestamp", `{"status":"available","assembly_version":"v1"}`},
		{"missing_version", `{"status":"available","checked_at":"2026-10-16T00:00:00Z"}`},
		{"unavailable", `{"status":"unavailable","assembly_version":"v1","checked_at":"2026-10-16T00:00:00Z"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := parseDualPathReadinessAt(json.RawMessage(test.raw), now); got != nil {
				t.Fatalf("invalid metadata must remain unavailable: %+v", got)
			}
		})
	}
}

func TestHealthTrackedClient_ClockSkewDoesNotExtendFreshness(t *testing.T) {
	observed := time.Now()
	checkedAt := observed.Add(time.Second)
	raw, err := json.Marshal(map[string]string{
		"status":           "available",
		"assembly_version": "dual-path-main-assembly-v1",
		"checked_at":       checkedAt.Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	readiness := parseDualPathReadinessAt(raw, observed)
	if readiness == nil {
		t.Fatal("timestamp at the allowed clock-skew boundary must be accepted")
	}
	readiness.ObservedAt = observed
	readiness.Generation = 7
	tracked := NewHealthTrackedClient(nil)
	tracked.readiness.Store(readiness)
	const maxAge = 65 * time.Second
	if got, ok := tracked.DualPathReadiness(observed.Add(maxAge), maxAge); !ok ||
		!got.CheckedAt.Equal(checkedAt) || !got.ObservedAt.Equal(observed) || got.Generation != 7 {
		t.Fatal("freshness boundary must preserve the original snapshot facts")
	}
	if _, ok := tracked.DualPathReadiness(observed.Add(maxAge+time.Nanosecond), maxAge); ok {
		t.Fatal("accepted future checked_at must not extend the monotonic freshness TTL")
	}
	if _, ok := tracked.DualPathReadiness(observed.Add(-time.Nanosecond), maxAge); ok {
		t.Fatal("negative observed age must remain invalid")
	}
}

func TestHealthTrackedClient_OlderSuccessCannotOverwriteNewerFailure(t *testing.T) {
	oldEntered := make(chan struct{})
	releaseOld := make(chan struct{})
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(oldEntered)
			<-releaseOld
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"status":"ok","dependencies":{"database":"available","model":"available","workflow":"available"},"service":"starway-agent-runtime","contract_version":"` + ContractVersion + `","dual_path":{"status":"available","assembly_version":"dual-path-main-assembly-v1","checked_at":"2020-01-01T00:00:00Z"}}`))
			return
		}
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = writer.Write([]byte(`{"status":"degraded","dependencies":{"database":"unavailable","model":"available","workflow":"available"},"service":"starway-agent-runtime","contract_version":"` + ContractVersion + `"}`))
	}))
	defer server.Close()
	client, err := NewClient(testHealthRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tracked := NewHealthTrackedClient(client)
	oldDone := make(chan error, 1)
	go func() { oldDone <- tracked.CheckHealth(context.Background()) }()
	<-oldEntered
	if err := tracked.CheckHealth(context.Background()); err == nil {
		t.Fatal("newer failed probe should report failure")
	}
	close(releaseOld)
	if err := <-oldDone; err != nil {
		t.Fatalf("older request itself should have succeeded: %v", err)
	}
	if tracked.Available() || tracked.Status() != "unavailable" {
		t.Fatal("late old success must not overwrite the newer failed snapshot")
	}
	if _, ok := tracked.DualPathReadiness(time.Now(), time.Minute); ok {
		t.Fatal("a failed newest probe must leave no dual-path snapshot")
	}
}

func TestClient_CheckHealthParsesPythonDualPathHealthGolden(t *testing.T) {
	// Run Python's actual response encoder with a fixed clock; these bytes, not a
	// hand-maintained JSON fixture, are what the production Go parser consumes.
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate health test source")
	}
	backendRoot := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	pythonRoot := filepath.Clean(filepath.Join(backendRoot, "..", "starway-agent"))
	python := os.Getenv("AGENT_RUNTIME_TEST_PYTHON")
	if python == "" {
		var err error
		python, err = exec.LookPath("python")
		if err != nil {
			t.Fatalf("Python interpreter required for cross-language health golden: %v", err)
		}
	}
	script := strings.Join([]string{
		"from datetime import datetime, timezone",
		"import sys",
		"from services.runtime_dependencies import RuntimeHealthSnapshot",
		"from runtime_app import _encode_runtime_health_payload",
		"snapshot = RuntimeHealthSnapshot(database='available', model='available', workflow='available', rag='disabled', dual_path='available', dual_path_assembly_version='dual-path-main-assembly-v1', dual_path_checked_at=datetime(2020, 1, 2, 3, 4, 5, 123456, tzinfo=timezone.utc))",
		"sys.stdout.buffer.write(_encode_runtime_health_payload(snapshot).body)",
	}, "\n")
	command := exec.Command(python, "-c", script)
	command.Dir = pythonRoot
	command.Env = make([]string, 0, len(os.Environ())+3)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PYTHONPATH=") ||
			strings.HasPrefix(entry, "DATABASE_URL=") ||
			strings.HasPrefix(entry, "REDIS_URL=") {
			continue
		}
		command.Env = append(command.Env, entry)
	}
	command.Env = append(command.Env,
		"PYTHONPATH="+pythonRoot,
		"DATABASE_URL=postgresql+asyncpg://test:test@127.0.0.1:5432/test",
		"REDIS_URL=redis://127.0.0.1:6379/15",
	)
	payload, err := command.Output()
	if err != nil {
		t.Fatalf("Python formal health encoder failed: %v", err)
	}
	if len(payload) == 0 {
		t.Fatal("Python formal health encoder returned an empty payload")
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write(payload)
	}))
	defer server.Close()
	client, err := NewClient(testHealthRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	readiness, err := client.CheckHealthSnapshot(context.Background())
	if err != nil || readiness == nil {
		t.Fatalf("Go production parser rejected Python health golden: readiness=%+v err=%v", readiness, err)
	}
	if readiness.AssemblyVersion != "dual-path-main-assembly-v1" ||
		!readiness.CheckedAt.Equal(time.Date(2020, 1, 2, 3, 4, 5, 123456000, time.UTC)) {
		t.Fatalf("parsed health facts differ from Python golden: %+v", readiness)
	}
}

func TestClient_CheckHealthRejectsInvalidPayloads(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
	}{
		{
			name:       "degraded core dependency",
			statusCode: http.StatusOK,
			body:       `{"status":"degraded","dependencies":{"database":"unavailable","model":"available","workflow":"available"},"service":"starway-agent-runtime","contract_version":"1.2"}`,
		},
		{
			// 升级到 1.3 后必须继续拒绝 1.2：版本严格匹配，
			// 不做静默兼容，让半升级的 Runtime 立刻暴露。
			name:       "legacy contract 1.2",
			statusCode: http.StatusOK,
			body:       `{"status":"ok","dependencies":{"database":"available","model":"available","workflow":"available"},"service":"starway-agent-runtime","contract_version":"1.2"}`,
		},
		{
			name:       "wrong contract",
			statusCode: http.StatusOK,
			body:       `{"status":"ok","dependencies":{"database":"available","model":"available","workflow":"available"},"service":"starway-agent-runtime","contract_version":"2.0"}`,
		},
		{
			name:       "malformed json",
			statusCode: http.StatusOK,
			body:       `{"status":"ok"`,
		},
		{
			name:       "trailing json",
			statusCode: http.StatusOK,
			body:       `{"status":"ok"}{"status":"ok"}`,
		},
		{
			name:       "oversized body",
			statusCode: http.StatusOK,
			body:       string(make([]byte, runtimeHealthMaxResponseBytes+1)),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(
				writer http.ResponseWriter,
				_ *http.Request,
			) {
				writer.WriteHeader(test.statusCode)
				_, _ = writer.Write([]byte(test.body))
			}))
			defer server.Close()

			client, err := NewClient(testHealthRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			if err := client.CheckHealth(context.Background()); err == nil {
				t.Fatal("无效健康响应不应通过")
			}
		})
	}
}

func TestClient_CheckHealthAcceptsOptionalRAGFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		writer.WriteHeader(http.StatusOK)
		payload := map[string]any{
			"status": "ok",
			"dependencies": map[string]string{
				"database": "available",
				"model":    "available",
				"workflow": "available",
				"rag":      "unavailable",
			},
			"service":          "starway-agent-runtime",
			"contract_version": ContractVersion,
		}
		_ = json.NewEncoder(writer).Encode(payload)
	}))
	defer server.Close()

	client, err := NewClient(testHealthRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if err := client.CheckHealth(context.Background()); err != nil {
		t.Fatalf("RAG 不可用不应阻断核心健康：%v", err)
	}
}

func TestClient_CheckHealthAcceptsOptionalRedisFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		writer.WriteHeader(http.StatusOK)
		payload := map[string]any{
			"status": "degraded",
			"dependencies": map[string]string{
				"database": "available",
				"model":    "available",
				"workflow": "available",
				"rag":      "disabled",
				"redis":    "unavailable",
			},
			"service":          "starway-agent-runtime",
			"contract_version": ContractVersion,
		}
		_ = json.NewEncoder(writer).Encode(payload)
	}))
	defer server.Close()

	client, err := NewClient(testHealthRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if err := client.CheckHealth(context.Background()); err != nil {
		t.Fatalf("Redis 不可用但核心依赖可用时不应阻断 Runtime：%v", err)
	}
}

func testHealthRuntimeConfig(baseURL string) config.AgentRuntimeConfig {
	return config.AgentRuntimeConfig{
		Enabled:               true,
		BaseURL:               baseURL,
		SharedSecret:          strings.Repeat("a", 32),
		ConnectTimeout:        time.Second,
		ResponseHeaderTimeout: time.Second,
	}
}

func TestHealthTrackedClient_Disabled(t *testing.T) {
	tracked := NewHealthTrackedClient(nil)
	if tracked.Status() != "disabled" || tracked.Available() {
		t.Fatal("未装配 Runtime 时应报告 disabled")
	}
	if !errors.Is(tracked.CheckHealth(context.Background()), ErrRuntimeDisabled) {
		t.Fatal("未装配 Runtime 的健康探测错误不正确")
	}
	if !errors.Is(tracked.Stream(context.Background(), AgentRuntimeRequest{}, nil), ErrRuntimeDisabled) {
		t.Fatal("未装配 Runtime 的流式调用错误不正确")
	}
}
