package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/wxw-wxw-wxw/starway/internal/agentruntime"
	"github.com/wxw-wxw-wxw/starway/internal/cache"
	"github.com/wxw-wxw-wxw/starway/internal/config"
	"github.com/wxw-wxw-wxw/starway/internal/handler"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/router"
	"github.com/wxw-wxw-wxw/starway/internal/service"
	"github.com/wxw-wxw-wxw/starway/internal/token"
)

type dualPathE2EPythonConfig struct {
	SharedSecret       string   `json:"shared_secret"`
	ControlToken       string   `json:"control_token"`
	DatabaseURL        string   `json:"database_url"`
	Schema             string   `json:"schema"`
	RedisURL           string   `json:"redis_url"`
	InternalAPIBaseURL string   `json:"internal_api_base_url"`
	VisionOrigins      []string `json:"vision_origins"`
	Host               string   `json:"host"`
}

type dualPathE2EPythonRuntime struct {
	command      *exec.Cmd
	baseURL      string
	controlURL   string
	controlToken string
	sharedSecret string
	pid          int
	stdout       *aiImageE2ESafeBuffer
	stopOnce     sync.Once
}

type dualPathE2EServerOptions struct {
	mainTotalTimeout time.Duration
	mainRunFinalizer service.AgentRunMainFinalizer
	streamRepository service.AgentRunStreamRepository
	admission        *dualPathE2ERecordingAdmission
}

// Quota storage is outside this fixture; record the delegated admission boundary
// rather than claiming that the no-op quota adapter is a production limiter.
type dualPathE2ERecordingAdmission struct {
	conversationImageAdmissionStub
	calls atomic.Int32
}

func (a *dualPathE2ERecordingAdmission) AllowAI(ctx context.Context, userID string) error {
	a.calls.Add(1)
	return a.conversationImageAdmissionStub.AllowAI(ctx, userID)
}

type dualPathE2ESSEEvent struct {
	Type       string          `json:"-"`
	Raw        json.RawMessage `json:"-"`
	RunID      string          `json:"run_id"`
	Request    string          `json:"request_id"`
	Code       string          `json:"code"`
	Content    string          `json:"content"`
	MainResult *struct {
		Body               string `json:"body"`
		ResultKind         string `json:"result_kind"`
		ExecutionPath      string `json:"execution_path"`
		UpgradedFromSimple *bool  `json:"upgraded_from_simple"`
	} `json:"main_result"`
}

func TestDualPathE2EParserPreservesMalformedRawSSE(t *testing.T) {
	const payload = `{"candidate":"task17-raw-sse-canary", broken}`
	events, err := parseDualPathE2ESSE(strings.NewReader("event: completed\ndata: " + payload + "\n\n"))
	if err != nil {
		t.Fatalf("读取合成原始 SSE 失败：%v", err)
	}
	if len(events) != 1 || events[0].Type != "invalid" || string(events[0].Raw) != payload {
		t.Fatalf("格式错误事件没有保留完整原始载荷：events=%+v", events)
	}
}

func streamDualPathE2E(
	t *testing.T,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	runID string,
) []dualPathE2ESSEEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	events, err := streamDualPathE2EWithContext(ctx, server, user, runID)
	if err != nil {
		t.Fatalf("双路径 SSE 流读取失败：%v", err)
	}
	return events
}

func streamDualPathE2EWithContext(
	ctx context.Context,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	runID string,
) ([]dualPathE2ESSEEvent, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		server.server.URL+"/api/v1/agent-runs/"+runID+"/stream", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+user.Token)
	response, err := server.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, dualPathE2EHTTPError(response)
	}
	return parseDualPathE2ESSE(response.Body)
}

// Preserve the public fixed error code, never the raw body or error message.
// A 503 alone cannot distinguish readiness, admission and uncertain COMMIT.
func dualPathE2EHTTPError(response *http.Response) error {
	return dualPathE2EHTTPStatusError(response.StatusCode, response.Body)
}

func dualPathE2EHTTPStatusError(status int, body io.Reader) error {
	code := "unrecognized_error"
	var payload struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(io.LimitReader(body, 4096)).Decode(&payload) == nil {
		switch payload.Code {
		case "agent_runtime_unavailable", "dual_path_unavailable", "run_outcome_unknown",
			"agent_run_admission_timeout", "object_storage_unavailable", "streaming_unsupported",
			"clarification_chain_out_of_context", "clarification_source_unavailable",
			"agent_run_not_streamable", "agent_run_not_found", "internal_error",
			"agent_run_not_retryable", "agent_run_retry_conflict", "agent_request_conflict",
			"conversation_has_active_run", "conversation_not_found", "invalid_agent_request_id":
			code = payload.Code
		}
	}
	return fmt.Errorf("unexpected HTTP status %d code=%s", status, code)
}

func TestDualPathE2EHTTPFailureReportsOnlyFixedCode(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		code string
	}{
		{"runtime", `{"code":"agent_runtime_unavailable","message":"SYNTHETIC-PRIVATE-MARKER"}`, "agent_runtime_unavailable"},
		{"dual_path", `{"code":"dual_path_unavailable"}`, "dual_path_unavailable"},
		{"unknown_commit", `{"code":"run_outcome_unknown"}`, "run_outcome_unknown"},
		{"untrusted_code", `{"code":"SYNTHETIC-PRIVATE-MARKER"}`, "unrecognized_error"},
		{"malformed", `SYNTHETIC-PRIVATE-MARKER`, "unrecognized_error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader(test.body)),
			}
			defer response.Body.Close()
			err := dualPathE2EHTTPError(response)
			want := "unexpected HTTP status 503 code=" + test.code
			if err.Error() != want || strings.Contains(err.Error(), "SYNTHETIC-PRIVATE-MARKER") {
				t.Fatal("HTTP failure must preserve only status and the allowlisted fixed code")
			}
		})
	}
}

func parseDualPathE2ESSE(reader io.Reader) ([]dualPathE2ESSEEvent, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	events := make([]dualPathE2ESSEEvent, 0, 12)
	var eventName string
	var data []byte
	flush := func() {
		if len(data) == 0 {
			return
		}
		var event dualPathE2ESSEEvent
		if err := json.Unmarshal(data, &event); err != nil {
			events = append(events, dualPathE2ESSEEvent{
				Type: "invalid",
				Raw:  append(json.RawMessage(nil), data...),
			})
			eventName, data = "", nil
			return
		}
		event.Type = eventName
		event.Raw = append(json.RawMessage(nil), data...)
		events = append(events, event)
		eventName, data = "", nil
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "event: "):
			eventName = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = append(data, strings.TrimPrefix(line, "data: ")...)
		}
	}
	if err := scanner.Err(); err != nil {
		return events, err
	}
	flush()
	return events, nil
}

func requireDualPathCompleted(t *testing.T, events []dualPathE2ESSEEvent) dualPathE2ESSEEvent {
	t.Helper()
	completed, err := validateDualPathCompleted(events)
	if err != nil {
		t.Fatal(err)
	}
	return completed
}

func validateDualPathCompleted(events []dualPathE2ESSEEvent) (dualPathE2ESSEEvent, error) {
	var completed *dualPathE2ESSEEvent
	for _, event := range events {
		if event.Type == "invalid" {
			return dualPathE2ESSEEvent{}, fmt.Errorf("双路径事件流包含无法解析的原始 SSE 载荷")
		}
		if event.Type == "error" {
			return dualPathE2ESSEEvent{}, fmt.Errorf("双路径运行出现错误帧：%s", event.Code)
		}
		if event.Type == "completed" {
			if completed != nil {
				return dualPathE2ESSEEvent{}, fmt.Errorf("双路径事件流出现重复 completed 终帧")
			}
			copy := event
			completed = &copy
		}
	}
	if completed == nil {
		return dualPathE2ESSEEvent{}, fmt.Errorf("双路径运行没有 completed 终帧")
	}
	if events[len(events)-1].Type != "completed" {
		return dualPathE2ESSEEvent{}, fmt.Errorf("completed 不是事件流末帧：last=%q", events[len(events)-1].Type)
	}
	return *completed, nil
}

func TestDualPathE2ECompletionValidationScansEntireSequence(t *testing.T) {
	completed := dualPathE2ESSEEvent{Type: "completed"}
	for name, events := range map[string][]dualPathE2ESSEEvent{
		"error_after_completed": {completed, {Type: "error", Code: "late_error"}},
		"duplicate_completed":   {completed, completed},
		"invalid_after_completed": {
			completed, {Type: "invalid", Raw: json.RawMessage(`{"candidate":"canary" broken}`)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateDualPathCompleted(events); err == nil {
				t.Fatal("事件序列的尾部故障没有被发现")
			}
		})
	}
}

func TestDualPathE2EStreamReadFailureReturnsToOwnerPromptly(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			return
		}
		_, _ = io.WriteString(w, "event: answer\ndata: {\"content\":")
		flusher.Flush()
		connection, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = connection.Close()
		}
	}))
	t.Cleanup(httpServer.Close)
	server := &aiImageE2EServer{server: httpServer, client: httpServer.Client()}
	user := &aiImageE2EUser{Token: "synthetic-test-token"}
	type result struct {
		events []dualPathE2ESSEEvent
		err    error
	}
	returned := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		events, err := streamDualPathE2EWithContext(ctx, server, user, "synthetic-run")
		returned <- result{events: events, err: err}
	}()
	select {
	case value := <-returned:
		if value.err == nil {
			t.Fatalf("人为截断的 SSE 应作为读取错误返回，events=%d", len(value.events))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SSE 读取失败没有及时交回主测试协程")
	}
}

func dualPathPythonEntryPath(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "starway-agent", "tests", "dual_path_e2e_runtime.py"))
	if err != nil {
		t.Fatal("定位双路径 Python 入口失败")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("双路径 Python 入口不存在：%v", err)
	}
	return path
}

func startDualPathE2EPython(
	t *testing.T,
	env *aiImageE2EEnv,
	listener net.Listener,
) *dualPathE2EPythonRuntime {
	t.Helper()
	python := os.Getenv(aiImageE2EPythonEnv)
	readerURL := os.Getenv(aiImageE2EReaderDBEnv)
	redisURL := os.Getenv(aiImageE2ERedisURLEnv)
	if python == "" || readerURL == "" || redisURL == "" {
		t.Fatal("双路径 E2E 缺少已批准的测试运行时配置")
	}
	parsedReader, err := url.Parse(readerURL)
	if err != nil || parsedReader.Scheme == "" {
		t.Fatal("Python 只读测试连接无法解析")
	}
	legacyORMReader := *parsedReader
	legacyORMReader.Scheme = "postgresql+asyncpg"
	if db, err := dualPathE2EGoRedisDatabase(redisURL); err != nil || db != 15 {
		t.Fatal("Python Runtime 必须使用测试 Redis db15")
	}

	sharedSecret := aiImageE2ERandomHex(t, 32)
	controlToken := aiImageE2ERandomHex(t, 32)
	configValue := dualPathE2EPythonConfig{
		SharedSecret:       sharedSecret,
		ControlToken:       controlToken,
		DatabaseURL:        readerURL,
		Schema:             env.schema,
		RedisURL:           redisURL,
		InternalAPIBaseURL: "http://" + listener.Addr().String(),
		VisionOrigins:      []string{env.storageEndpoint},
		Host:               "127.0.0.1",
	}
	payload, err := json.Marshal(configValue)
	if err != nil {
		t.Fatal("编码双路径 Python 配置失败")
	}
	configPath := filepath.Join(t.TempDir(), "dual-path-runtime-config.json")
	if err := os.WriteFile(configPath, payload, 0o600); err != nil {
		t.Fatal("写入临时双路径 Runtime 配置失败")
	}

	entryPath := dualPathPythonEntryPath(t)
	command := exec.Command(python, "-m", "tests.dual_path_e2e_runtime", "--config", configPath)
	command.Dir = filepath.Dir(filepath.Dir(entryPath))
	command.Env = append(dualPathPythonChildEnvironment(),
		"DATABASE_URL="+legacyORMReader.String(),
		"REDIS_URL="+redisURL,
	)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal("创建 Python Runtime 输出管道失败")
	}
	stderr := &aiImageE2ESafeBuffer{}
	command.Stderr = stderr
	if err := command.Start(); err != nil {
		t.Fatal("启动测试 Python Runtime 失败")
	}
	runtime := &dualPathE2EPythonRuntime{
		command: command, controlToken: controlToken, sharedSecret: sharedSecret,
		pid: command.Process.Pid, stdout: &aiImageE2ESafeBuffer{},
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("测试 Python Runtime 输出（已避免打印配置与请求正文）：%s", stderr.String())
		}
		runtime.stop(t)
	})

	ready := make(chan []byte, 1)
	readerError := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				runtime.stdout.Write(line)
				if bytes.HasPrefix(line, []byte("DUAL_PATH_E2E_READY ")) {
					ready <- bytes.TrimSpace(bytes.TrimPrefix(line, []byte("DUAL_PATH_E2E_READY ")))
				}
			}
			if err != nil {
				readerError <- err
				return
			}
		}
	}()
	select {
	case raw := <-ready:
		var handshake struct {
			BaseURL    string `json:"base_url"`
			ControlURL string `json:"control_url"`
			PID        int    `json:"pid"`
		}
		if err := json.Unmarshal(raw, &handshake); err != nil || handshake.BaseURL == "" || handshake.ControlURL == "" {
			t.Fatalf("Python Runtime 就绪载荷无效：%v", err)
		}
		runtime.baseURL = handshake.BaseURL
		runtime.controlURL = handshake.ControlURL
		if handshake.PID > 0 {
			runtime.pid = handshake.PID
		}
	case err := <-readerError:
		t.Fatalf("Python Runtime 未能启动：%v；stderr=%s", err, stderr.String())
	case <-time.After(40 * time.Second):
		t.Fatalf("等待 Python Runtime 就绪超时；stderr=%s", stderr.String())
	}
	return runtime
}

func dualPathPythonChildEnvironment() []string {
	allowed := map[string]bool{"PATH": true, "SYSTEMROOT": true, "WINDIR": true, "TEMP": true, "TMP": true, "USERPROFILE": true}
	result := []string{"PYTHONIOENCODING=utf-8", "PYTHONUNBUFFERED=1"}
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if ok && allowed[strings.ToUpper(key)] {
			result = append(result, item)
		}
	}
	return result
}

func (r *dualPathE2EPythonRuntime) stop(t *testing.T) {
	t.Helper()
	r.stopOnce.Do(func() {
		if r.command == nil || r.command.Process == nil {
			return
		}
		client := &http.Client{Timeout: 3 * time.Second}
		request, _ := http.NewRequest(http.MethodPost, r.controlURL+"/shutdown", nil)
		if request != nil {
			request.Header.Set("X-E2E-Control-Token", r.controlToken)
			if response, err := client.Do(request); err == nil {
				_ = response.Body.Close()
			}
		}
		done := make(chan error, 1)
		go func() { done <- r.command.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Python Runtime 退出异常：%v", err)
			}
		case <-time.After(8 * time.Second):
			t.Errorf("Python Runtime 正常关闭超时，必须强制终止；不计为正常收口（pid=%d）", r.pid)
			if err := r.command.Process.Kill(); err != nil {
				t.Errorf("强制终止本测试 Python 进程失败（pid=%d）", r.pid)
			}
			select {
			case err := <-done:
				t.Logf("Python Runtime 强制终止后已回收，异常退出=%t", err != nil)
			case <-time.After(2 * time.Second):
				t.Errorf("Python Runtime 进程未能有界退出（pid=%d）", r.pid)
			}
		}
	})
}

func (r *dualPathE2EPythonRuntime) controlJSON(t *testing.T, method, path string, body any) []byte {
	t.Helper()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal("编码测试控制请求失败")
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, r.controlURL+path, payload)
	if err != nil {
		t.Fatal("构造测试控制请求失败")
	}
	request.Header.Set("X-E2E-Control-Token", r.controlToken)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("测试控制请求失败：%v", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("测试控制请求失败：status=%d readErr=%v", response.StatusCode, err)
	}
	return raw
}

func (r *dualPathE2EPythonRuntime) configureCase(t *testing.T, caseID string, options map[string]any) {
	t.Helper()
	payload := make(map[string]any, len(options)+1)
	payload["case_id"] = caseID
	for key, value := range options {
		payload[key] = value
	}
	r.controlJSON(t, http.MethodPost, "/configure-case", payload)
}

func (r *dualPathE2EPythonRuntime) releaseCase(t *testing.T, caseID string) {
	t.Helper()
	r.controlJSON(t, http.MethodPost, "/release-case", map[string]string{"case_id": caseID})
}

func buildDualPathE2EServer(
	t *testing.T,
	env *aiImageE2EEnv,
	python *dualPathE2EPythonRuntime,
	redisURL string,
	allowlistedUserID string,
	listener net.Listener,
	options ...dualPathE2EServerOptions,
) *aiImageE2EServer {
	t.Helper()
	var optionsValue dualPathE2EServerOptions
	if len(options) > 0 {
		optionsValue = options[0]
	}
	ctx := context.Background()
	imageConfig, err := (&config.Config{}).ValidatedAIImage()
	if err != nil {
		t.Fatalf("取得 AI 图片配置失败：%v", err)
	}
	cacheClient, err := cache.NewRedisClientFromURL(redisURL, 3*time.Second, 3*time.Second)
	if err != nil {
		t.Fatal("创建 Redis 上下文客户端失败")
	}
	t.Cleanup(func() { _ = cacheClient.Close() })
	contextCache := cache.NewRedisContextCache(cacheClient)

	userRepository := repository.NewUserRepository(env.pool)
	conversationRepository := repository.NewConversationRepository(env.pool)
	pinRepository := repository.NewConversationPinRepository(env.pool)
	runRepository := repository.NewAgentRunRepository(env.pool)
	stepRepository := repository.NewAgentRunStepRepository(env.pool)
	sideRepository := repository.NewSideInteractionRepository(env.pool)
	imageRepository := repository.NewAIImageRepository(env.pool)
	clarificationRepository := repository.NewClarificationContextRepository(env.pool)
	imageClarificationRepository := repository.NewImageClarificationRepository(env.pool)
	authSessionRepository := repository.NewAuthSessionRepository(env.pool)

	mainTimeout := 3 * time.Minute
	if optionsValue.mainTotalTimeout > 0 {
		mainTimeout = optionsValue.mainTotalTimeout
	}
	runtimeConfig := config.AgentRuntimeConfig{
		Enabled: true, BaseURL: python.baseURL, SharedSecret: python.sharedSecret,
		ConnectTimeout: 5 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
		NoEventTimeout: 30 * time.Second, MainTotalTimeout: mainTimeout,
		SideTotalTimeout: 2 * time.Minute, CleanupTimeout: 10 * time.Second,
		PendingStartTTL: 5 * time.Minute, HealthCheckInterval: 15 * time.Second,
		HealthCheckTimeout: 5 * time.Second, MaxRequestBytes: 4 << 20,
		MaxEventBytes: 1 << 20, ReviewGenerationTimeout: 60 * time.Second,
		ReviewEvaluationTimeout: 60 * time.Second,
	}
	runtimeClient, err := agentruntime.NewClient(runtimeConfig)
	if err != nil {
		t.Fatal("创建生产 Runtime 客户端失败")
	}
	runtimeHealth := agentruntime.NewHealthTrackedClient(runtimeClient)
	t.Cleanup(runtimeHealth.Close)
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := waitDualPathE2EReady(checkCtx, runtimeHealth); err != nil {
		t.Fatalf("双路径测试装置尚未就绪：%v", err)
	}
	// Production keeps refreshing readiness. A one-shot probe in a multi-minute
	// fixture otherwise expires after 35s and turns later requests into spurious
	// admission failures unrelated to the scenario under test.
	probeCtx, stopProbes := context.WithCancel(context.Background())
	probesDone := make(chan struct{})
	go func() {
		defer close(probesDone)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(probeCtx, 5*time.Second)
				if err := runtimeHealth.CheckHealth(ctx); err != nil && probeCtx.Err() == nil {
					// No raw network/database errors: only safe probe classification.
					t.Logf("Runtime 定期健康探测失败：deadline=%t canceled=%t available=%t type=%T",
						errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
						runtimeHealth.Available(), err)
				} else if err == nil {
					if _, ready := runtimeHealth.DualPathReadiness(time.Now(), 35*time.Second); !ready {
						t.Log("Runtime 核心健康通过，但双路径就绪元数据缺失或被拒绝")
						logDualPathE2EHealthMetadata(ctx, t, python)
					}
				}
				cancel()
			}
		}
	}()
	t.Cleanup(func() {
		stopProbes()
		select {
		case <-probesDone:
		case <-time.After(6 * time.Second):
			t.Error("测试健康探测任务未有界退出")
		}
	})

	dualConfig, err := (&config.Config{
		DualPathEnabled: "true", MainDualPathTestUserIDs: allowlistedUserID,
	}).ValidatedDualPath()
	if err != nil {
		t.Fatalf("双路径测试账号配置不合法：%v", err)
	}
	admission := service.NewDualPathAdmission(dualConfig, runtimeHealth, 15*time.Second, 5*time.Second)

	imageService, err := service.NewAIImageService(imageRepository, env.guard, aiImageServiceOptionsFromConfig(imageConfig))
	if err != nil {
		t.Fatalf("创建图片服务失败：%v", err)
	}
	imageHandler, err := handler.NewAIImageHandler(imageService, aiImageHandlerSettingsFromConfig(imageConfig), env.logger)
	if err != nil {
		t.Fatalf("创建图片处理器失败：%v", err)
	}
	quotaAdmission := optionsValue.admission
	if quotaAdmission == nil {
		quotaAdmission = &dualPathE2ERecordingAdmission{}
	}
	conversationService, err := service.NewConversationService(
		userRepository, conversationRepository, runRepository,
		quotaAdmission, conversationImageOptionsFromConfig(imageConfig), contextCache,
	)
	if err != nil {
		t.Fatalf("创建会话服务失败：%v", err)
	}
	conversationService = conversationService.
		WithClarificationSourceReader(clarificationSourceReaderAdapter{repository: clarificationRepository}).
		WithDualPathAdmission(admission)
	conversationHandler := handler.NewConversationHandler(conversationService, env.logger)
	var mainRunFinalizer service.AgentRunMainFinalizer = runRepository
	if optionsValue.mainRunFinalizer != nil {
		mainRunFinalizer = optionsValue.mainRunFinalizer
	}
	var streamRepository service.AgentRunStreamRepository = runRepository
	if optionsValue.streamRepository != nil {
		streamRepository = optionsValue.streamRepository
	}
	agentRunService := service.NewAgentRunStreamService(
		streamRepository, runtimeHealth, runtimeConfig, pinRepository,
		service.AgentRunStreamDependencies{
			ContextCache: contextCache, VisionRepository: imageRepository,
			ClarificationRepository: runRepository, InternalImageSigner: env.guard,
			VisionOptions:  agentRunVisionOptionsFromConfig(imageConfig),
			StepRepository: stepRepository, MainRunFinalizer: mainRunFinalizer,
			ContinuationFacts: clarificationRepository, DualPathAdmission: admission,
		},
	)
	streamHandler := handler.NewAgentRunStreamHandler(
		service.NewUnifiedAgentRunStreamService(runRepository, agentRunService,
			service.NewSideInteractionStreamService(sideRepository, runtimeHealth, runtimeConfig, pinRepository, contextCache)),
		env.logger,
	)
	imageClarificationService, err := service.NewImageClarificationService(
		imageClarificationRepository,
		service.ImageClarificationDependencies{ContextCache: contextCache, BoundTTL: imageConfig.BoundTTL},
	)
	if err != nil {
		t.Fatalf("创建图片澄清服务失败：%v", err)
	}
	imageClarificationHandler, err := handler.NewImageClarificationHandler(imageClarificationService, env.logger)
	if err != nil {
		t.Fatalf("创建图片澄清处理器失败：%v", err)
	}
	manager, err := token.NewManager(aiImageE2ERandomHex(t, 32), time.Hour)
	if err != nil {
		t.Fatal("创建测试访问令牌管理器失败")
	}
	untouched := aiImageE2EUntouchedStub{t: t}
	engine, err := router.NewWithSessionAuth(
		env.logger, untouched, untouched, untouched, untouched, untouched, untouched, untouched,
		conversationHandler, streamHandler, untouched, untouched, untouched, untouched, untouched,
		untouched, nil, untouched, imageHandler, imageClarificationHandler, manager, authSessionRepository,
	)
	if err != nil {
		t.Fatalf("创建生产路由失败：%v", err)
	}
	imageAccessService := service.NewAgentRunImageAccessService(
		runRepository,
		env.guard,
		service.AgentRunImageAccessOptions{InternalReadTTL: imageConfig.InternalReadTTL},
	)
	imageAccessHandler, err := handler.NewAgentRunImageAccessHandler(imageAccessService)
	if err != nil {
		t.Fatalf("创建生产内部图片访问处理器失败：%v", err)
	}
	router.RegisterInternalImageAccess(engine, imageAccessHandler, python.sharedSecret)
	server := httptest.NewUnstartedServer(engine)
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return &aiImageE2EServer{
		server: server, client: server.Client(), router: engine, pool: env.pool,
		contextCache: contextCache, aiImageRepository: imageRepository,
		imageClarificationRepository: imageClarificationRepository,
		agentRunRepository:           runRepository, conversationRepository: conversationRepository,
		authSessionRepository: authSessionRepository, tokenManager: manager,
		storageGuard: env.guard, runtimeConfig: runtimeConfig,
	}
}

// Only fixed health booleans and a clock delta are exposed, never the raw body.
func logDualPathE2EHealthMetadata(ctx context.Context, t *testing.T, python *dualPathE2EPythonRuntime) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, python.baseURL+"/internal/v1/health", nil)
	if err != nil {
		return
	}
	request.Header.Set("X-Starway-Internal-Token", python.sharedSecret)
	response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
	if err != nil {
		t.Log("Runtime 双路径元数据诊断请求失败（未输出底层错误）")
		return
	}
	defer response.Body.Close()
	var payload struct {
		DualPath struct {
			Status          string `json:"status"`
			AssemblyVersion string `json:"assembly_version"`
			CheckedAt       string `json:"checked_at"`
		} `json:"dual_path"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&payload) != nil {
		t.Log("Runtime 双路径元数据诊断解码失败（未输出原始载荷）")
		return
	}
	checked, parseErr := time.Parse(time.RFC3339Nano, payload.DualPath.CheckedAt)
	var ahead time.Duration
	if parseErr == nil {
		ahead = checked.Sub(time.Now().UTC())
	}
	t.Logf("Runtime 双路径元数据诊断：http=%d available=%t version_match=%t timestamp_valid=%t ahead_ns=%d",
		response.StatusCode, payload.DualPath.Status == "available",
		payload.DualPath.AssemblyVersion == service.DualPathAssemblyVersion, parseErr == nil, ahead.Nanoseconds())
}

func createDualPathE2EUser(
	t *testing.T,
	env *aiImageE2EEnv,
	server *aiImageE2EServer,
	userID string,
) *aiImageE2EUser {
	t.Helper()
	if _, err := uuid.Parse(userID); err != nil {
		t.Fatal("双路径测试用户编号非法")
	}
	if _, err := env.pool.Exec(context.Background(),
		"INSERT INTO users (id, username, password_hash, role) VALUES ($1::uuid, $2, $3, 'student')",
		userID, "dual_e2e_"+aiImageE2ERandomHex(t, 8), "fake_hash"); err != nil {
		t.Fatalf("创建真实双路径测试用户失败：%v", err)
	}
	csrf := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, csrf); err != nil {
		t.Fatal("生成会话摘要失败")
	}
	var sessionID string
	if err := env.pool.QueryRow(context.Background(), `
		INSERT INTO auth_sessions (user_id, csrf_token_hash, created_at, expires_at)
		VALUES ($1::uuid, $2, now(), now() + interval '2 hours') RETURNING id::text
	`, userID, csrf).Scan(&sessionID); err != nil {
		t.Fatalf("创建真实设备会话失败：%v", err)
	}
	accessToken, err := server.tokenManager.GenerateForSession(userID, sessionID)
	if err != nil {
		t.Fatal("签发测试访问令牌失败")
	}
	user := &aiImageE2EUser{UserID: userID, SessionID: sessionID, Token: accessToken}
	response, raw := server.doJSON(t, http.MethodPost, "/api/v1/conversations", user, map[string]string{
		"title": "双路径端到端验收", "subject": string(agentruntime.AgentSubjectMath),
		"education_stage": string(agentruntime.AgentEducationStageMiddle),
	})
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("创建测试会话失败：status=%d body=%s", response.StatusCode, raw)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.ID == "" {
		t.Fatalf("创建测试会话响应无效：%v", err)
	}
	user.ConversationID = created.ID
	return user
}

func createDualPathE2EConversation(
	t *testing.T,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
) string {
	t.Helper()
	response, raw := server.doJSON(t, http.MethodPost, "/api/v1/conversations", user,
		map[string]string{
			"title":           "双路径并发隔离验收",
			"subject":         string(agentruntime.AgentSubjectMath),
			"education_stage": string(agentruntime.AgentEducationStageMiddle),
		})
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("创建并发隔离会话失败：status=%d", response.StatusCode)
	}
	var created map[string]any
	if err := json.Unmarshal(raw, &created); err != nil || created["id"] == "" {
		t.Fatal("并发隔离会话响应缺少编号")
	}
	return created["id"].(string)
}

func askDualPathE2E(t *testing.T, server *aiImageE2EServer, user *aiImageE2EUser, requestID, mode, content string) string {
	t.Helper()
	body := map[string]any{"request_id": requestID, "content": "TASK17_CASE=" + requestID + " " + content}
	if mode != "" {
		body["answer_mode"] = mode
	}
	response, raw := server.doJSON(t, http.MethodPost,
		"/api/v1/conversations/"+user.ConversationID+"/messages", user, body)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("创建运行失败：status=%d body=%s", response.StatusCode, raw)
	}
	var turn struct {
		Run struct {
			ID         string  `json:"id"`
			Status     string  `json:"status"`
			AnswerMode *string `json:"answer_mode"`
			RequestID  string  `json:"request_id"`
		} `json:"run"`
	}
	if err := json.Unmarshal(raw, &turn); err != nil || turn.Run.ID == "" {
		t.Fatalf("运行响应无效：%v", err)
	}
	if turn.Run.RequestID == "" {
		t.Fatal("运行响应缺少流式运行请求编号")
	}
	return turn.Run.RequestID
}

func askDualPathE2EContinuation(
	t *testing.T,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	requestID, sourceRunID, content string,
) string {
	t.Helper()
	response, raw := server.doJSON(t, http.MethodPost,
		"/api/v1/conversations/"+user.ConversationID+"/messages", user,
		map[string]any{
			"request_id":    requestID,
			"answer_mode":   "deep",
			"source_run_id": sourceRunID,
			"content":       "TASK17_CASE=" + requestID + " " + content,
		})
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("创建通用补问继续运行失败：status=%d body=%s", response.StatusCode, raw)
	}
	var turn map[string]any
	if err := json.Unmarshal(raw, &turn); err != nil {
		t.Fatalf("解析通用补问运行响应失败：%v", err)
	}
	run, ok := turn["run"].(map[string]any)
	if !ok || run["id"] == "" || run["request_id"] == "" {
		t.Fatal("通用补问运行响应缺少运行身份")
	}
	return run["request_id"].(string)
}

func openDualPathE2EListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("创建 Go 内部回环监听器失败：%v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func requireDualPathE2EEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		aiImageE2EDatabaseURLEnv, aiImageE2ERedisURLEnv, aiImageE2EPythonEnv,
		aiImageE2EReaderDBEnv, "TEST_OBJECT_STORAGE_ENDPOINT",
		"TEST_OBJECT_STORAGE_ACCESS_KEY", "TEST_OBJECT_STORAGE_SECRET_KEY",
		"TEST_OBJECT_STORAGE_BUCKET", "TEST_OBJECT_STORAGE_USE_SSL",
	} {
		if os.Getenv(name) == "" {
			t.Skip("缺少本任务已批准的本地测试服务配置")
		}
	}
	redisURL := os.Getenv(aiImageE2ERedisURLEnv)
	if db, err := dualPathE2EGoRedisDatabase(redisURL); err != nil || db != 15 {
		t.Fatal("Redis 驱动解析目标不是 db15；拒绝执行夹具写入")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	python := os.Getenv(aiImageE2EPythonEnv)
	command := exec.CommandContext(ctx, python, "-c",
		"import redis,sys; print(redis.Redis.from_url(sys.stdin.read()).connection_pool.connection_kwargs['db'])")
	command.Stdin = strings.NewReader(redisURL)
	output, err := command.Output()
	if err != nil || strings.TrimSpace(string(output)) != "15" {
		t.Fatal("Python Redis 驱动解析目标不是 db15；拒绝执行夹具写入")
	}
}

func dualPathE2EGoRedisDatabase(rawURL string) (int, error) {
	options, err := redis.ParseURL(rawURL)
	if err != nil {
		return 0, err
	}
	return options.DB, nil
}

func TestDualPathE2ERedisURLDriverDatabaseParsing(t *testing.T) {
	for _, test := range []struct {
		name    string
		url     string
		wantDB  int
		wantErr bool
	}{
		{name: "db15_path", url: "redis://127.0.0.1:6379/15", wantDB: 15},
		{name: "db0_path", url: "redis://127.0.0.1:6379/0", wantDB: 0},
		{name: "query_overrides_path", url: "redis://127.0.0.1:6379/15?db=0", wantDB: 0},
		{name: "invalid_db", url: "redis://127.0.0.1:6379/15?db=bad", wantErr: true},
		{name: "invalid_url", url: "not-a-redis-url", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := dualPathE2EGoRedisDatabase(test.url)
			if test.wantErr {
				if err == nil {
					t.Fatal("非法 Redis 目标未被驱动拒绝")
				}
				return
			}
			if err != nil || db != test.wantDB {
				t.Fatalf("Redis 驱动解析 DB 不符：got=%d err=%v", db, err)
			}
		})
	}
}

func removeDualPathE2ECache(t *testing.T, cacheClient *cache.RedisContextCache, userID, conversationID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, scope := range []cache.ContextCacheScope{
		{Kind: cache.ContextCacheKindProfile, UserID: userID},
		{Kind: cache.ContextCacheKindMainOverview, UserID: userID, ConversationID: conversationID},
		{Kind: cache.ContextCacheKindMainRecent, UserID: userID, ConversationID: conversationID},
	} {
		if err := cacheClient.InvalidateScope(ctx, scope); err != nil {
			t.Errorf("清理本轮精确缓存作用域失败：%v", err)
		}
	}
}

func waitDualPathE2EReady(
	ctx context.Context,
	health *agentruntime.HealthTrackedClient,
) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		if err := health.CheckHealth(ctx); err == nil {
			snapshot, ok := health.DualPathReadiness(
				time.Now(),
				35*time.Second,
			)
			if ok &&
				snapshot.AssemblyVersion == service.DualPathAssemblyVersion {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf(
				"等待双路径就绪超时：core_available=%t: %w",
				health.Available(),
				ctx.Err(),
			)
		case <-ticker.C:
		}
	}
}
