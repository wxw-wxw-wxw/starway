package config

import (
	"fmt"     // 拼接核对迁移约束时使用的固定片段。
	"os"      // 读取任务 1 迁移和环境变量模板以核对硬上限。
	"strings" // 检查配置错误不泄露密钥内容。
	"testing" // 编写和运行配置自动化测试。
	"time"    // 校验解析后的下载有效期。

	"github.com/google/uuid"
)

func TestConfig_ValidatedObjectStorage(
	t *testing.T,
) {
	config := &Config{
		ObjectStorageEndpoint:              "minio:9000",
		ObjectStorageAccessKey:             "test-access",
		ObjectStorageSecretKey:             "test-secret",
		ObjectStorageBucket:                "starway-submissions",
		ObjectStorageRegion:                "us-east-1",
		ObjectStorageUseSSL:                "true",
		ObjectStorageDownloadTTL:           "5m",
		ObjectStoragePublicUseSSL:          "",
		ObjectStorageOrphanCleanupEnabled:  "false",
		ObjectStorageOrphanCleanupInterval: "6h",
		ObjectStorageOrphanGracePeriod:     "24h",
	}

	validated, err := config.ValidatedObjectStorage()
	if err != nil {
		t.Fatal(err)
	}

	if validated.Endpoint != "minio:9000" ||
		validated.PublicEndpoint != "minio:9000" ||
		validated.AccessKey != "test-access" ||
		validated.SecretKey != "test-secret" ||
		validated.Bucket != "starway-submissions" ||
		validated.Region != "us-east-1" ||
		!validated.UseSSL ||
		!validated.PublicUseSSL ||
		validated.DownloadTTL != 5*time.Minute ||
		validated.OrphanCleanupEnabled ||
		validated.OrphanCleanupInterval != 6*time.Hour ||
		validated.OrphanGracePeriod != 24*time.Hour {
		t.Fatalf("解析后的对象存储配置不正确：%+v", validated)
	}
}

func TestConfig_ValidatedDualPath(t *testing.T) {
	first := uuid.New()
	second := uuid.New()
	cases := []struct {
		name    string
		enabled string
		users   string
		want    int
		wantErr bool
	}{
		{name: "default disabled", enabled: "", want: 0},
		{name: "explicit disabled ignores allowlist", enabled: "false", users: first.String(), want: 0},
		{name: "enabled allowlist", enabled: "true", users: first.String() + "," + second.String(), want: 2},
		{name: "malformed switch", enabled: "yes", wantErr: true},
		{name: "noncanonical uuid", enabled: "true", users: strings.ToUpper(first.String()), wantErr: true},
		{name: "duplicate uuid", enabled: "true", users: first.String() + "," + first.String(), wantErr: true},
		{name: "empty list", enabled: "true", want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (&Config{DualPathEnabled: tc.enabled, MainDualPathTestUserIDs: tc.users}).ValidatedDualPath()
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidatedDualPath() error = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && len(got.TestUserIDs) != tc.want {
				t.Fatalf("allowlist size = %d, want %d", len(got.TestUserIDs), tc.want)
			}
			if err == nil && tc.enabled == "false" && got.Enabled {
				t.Fatal("explicit false enabled dual path")
			}
		})
	}
}

func TestConfig_ValidatedDualPathAllUsers(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, allUsers, users string
		wantAll, wantErr               bool
	}{
		{name: "default remains allowlist", enabled: "true"},
		{name: "explicit all users", enabled: "true", allUsers: "true", wantAll: true},
		{name: "disabled total switch wins", enabled: "false", allUsers: "true"},
		{name: "false preserves allowlist", enabled: "true", allUsers: "false"},
		{name: "malformed scope rejected", enabled: "true", allUsers: "yes", wantErr: true},
		{name: "all users does not hide malformed allowlist", enabled: "true", allUsers: "true", users: "*", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := (&Config{DualPathEnabled: tc.enabled, MainDualPathAllUsers: tc.allUsers, MainDualPathTestUserIDs: tc.users}).ValidatedDualPath()
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if err == nil && got.AllUsers != tc.wantAll {
				t.Fatalf("all users = %v, want %v", got.AllUsers, tc.wantAll)
			}
		})
	}
}

func TestConfig_ValidatedObjectStorage_PublicOverrides(
	t *testing.T,
) {
	config := validObjectStorageTestConfig()
	config.ObjectStoragePublicEndpoint = "localhost:9000"
	config.ObjectStoragePublicUseSSL = "false"

	validated, err := config.ValidatedObjectStorage()
	if err != nil {
		t.Fatal(err)
	}

	if validated.PublicEndpoint != "localhost:9000" ||
		validated.PublicUseSSL {
		t.Fatalf("公共对象存储配置不正确：%+v", validated)
	}
}

func TestConfig_ValidatedObjectStorage_Invalid(
	t *testing.T,
) {
	tests := []struct {
		name string

		change func(*Config)

		wantMessage string
	}{
		{
			name: "missing_endpoint",
			change: func(config *Config) {
				config.ObjectStorageEndpoint = ""
			},
			wantMessage: "OBJECT_STORAGE_ENDPOINT is required",
		},
		{
			name: "endpoint_with_scheme",
			change: func(config *Config) {
				config.ObjectStorageEndpoint = "http://localhost:9000"
			},
			wantMessage: "OBJECT_STORAGE_ENDPOINT must contain only host",
		},
		{
			name: "invalid_internal_ssl",
			change: func(config *Config) {
				config.ObjectStorageUseSSL = "sometimes"
			},
			wantMessage: "OBJECT_STORAGE_USE_SSL must be true or false",
		},
		{
			name: "invalid_public_ssl",
			change: func(config *Config) {
				config.ObjectStoragePublicUseSSL = "sometimes"
			},
			wantMessage: "OBJECT_STORAGE_PUBLIC_USE_SSL must be true or false",
		},
		{
			name: "invalid_ttl",
			change: func(config *Config) {
				config.ObjectStorageDownloadTTL = "soon"
			},
			wantMessage: "OBJECT_STORAGE_DOWNLOAD_TTL is invalid",
		},
		{
			name: "ttl_too_short",
			change: func(config *Config) {
				config.ObjectStorageDownloadTTL = "59s"
			},
			wantMessage: "between 1m and 15m",
		},
		{
			name: "ttl_too_long",
			change: func(config *Config) {
				config.ObjectStorageDownloadTTL = "16m"
			},
			wantMessage: "between 1m and 15m",
		},
		{
			name: "invalid_cleanup_enabled",
			change: func(config *Config) {
				config.ObjectStorageOrphanCleanupEnabled = "sometimes"
			},
			wantMessage: "OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED must be true or false",
		},
		{
			name: "invalid_cleanup_interval",
			change: func(config *Config) {
				config.ObjectStorageOrphanCleanupInterval = "later"
			},
			wantMessage: "OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL is invalid",
		},
		{
			name: "cleanup_interval_too_short",
			change: func(config *Config) {
				config.ObjectStorageOrphanCleanupInterval = "4m59s"
			},
			wantMessage: "OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL must be at least 5m",
		},
		{
			name: "invalid_cleanup_grace_period",
			change: func(config *Config) {
				config.ObjectStorageOrphanGracePeriod = "later"
			},
			wantMessage: "OBJECT_STORAGE_ORPHAN_GRACE_PERIOD is invalid",
		},
		{
			name: "cleanup_grace_period_too_short",
			change: func(config *Config) {
				config.ObjectStorageOrphanGracePeriod = "23h59m"
			},
			wantMessage: "OBJECT_STORAGE_ORPHAN_GRACE_PERIOD must be at least 24h",
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			config := validObjectStorageTestConfig()
			test.change(config)

			_, err := config.ValidatedObjectStorage()
			if err == nil || !strings.Contains(err.Error(), test.wantMessage) {
				t.Fatalf("预期包含 %q 的错误，实际为 %v", test.wantMessage, err)
			}
			if strings.Contains(err.Error(), config.ObjectStorageSecretKey) {
				t.Fatal("配置错误不应包含访问密钥")
			}
		})
	}
}

func TestLoad_ObjectStorageDefaults(
	t *testing.T,
) {
	t.Setenv("OBJECT_STORAGE_ENDPOINT", "localhost:9000")
	t.Setenv("OBJECT_STORAGE_PUBLIC_ENDPOINT", "")
	t.Setenv("OBJECT_STORAGE_ACCESS_KEY", "placeholder-access")
	t.Setenv("OBJECT_STORAGE_SECRET_KEY", "placeholder-secret")
	t.Setenv("OBJECT_STORAGE_BUCKET", "starway-submissions")
	t.Setenv("OBJECT_STORAGE_REGION", "")
	t.Setenv("OBJECT_STORAGE_USE_SSL", "")
	t.Setenv("OBJECT_STORAGE_PUBLIC_USE_SSL", "")
	t.Setenv("OBJECT_STORAGE_DOWNLOAD_TTL", "")
	t.Setenv("OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED", "")
	t.Setenv("OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL", "")
	t.Setenv("OBJECT_STORAGE_ORPHAN_GRACE_PERIOD", "")

	loaded := Load()
	validated, err := loaded.ValidatedObjectStorage()
	if err != nil {
		t.Fatal(err)
	}

	if validated.Region != "us-east-1" ||
		validated.UseSSL ||
		validated.PublicUseSSL ||
		validated.DownloadTTL != 5*time.Minute ||
		validated.OrphanCleanupEnabled ||
		validated.OrphanCleanupInterval != 6*time.Hour ||
		validated.OrphanGracePeriod != 24*time.Hour {
		t.Fatalf("对象存储默认配置不正确：%+v", validated)
	}
}

func TestConfig_ValidatedAgentRuntime_DefaultsDisabled(
	t *testing.T,
) {
	config := &Config{}

	validated, err := config.ValidatedAgentRuntime()
	if err != nil {
		t.Fatal(err)
	}

	if validated.Enabled ||
		validated.BaseURL != "" ||
		validated.SharedSecret != "" ||
		validated.ConnectTimeout != 3*time.Second ||
		validated.ResponseHeaderTimeout != 5*time.Second ||
		validated.NoEventTimeout != 30*time.Second ||
		validated.MainTotalTimeout != 9*time.Minute ||
		validated.SideTotalTimeout != 3*time.Minute ||
		validated.ReviewGenerationTimeout != 2*time.Minute ||
		validated.ReviewEvaluationTimeout != 2*time.Minute ||
		validated.CleanupTimeout != 3*time.Second ||
		validated.PendingStartTTL != 2*time.Minute ||
		validated.HealthCheckInterval != 30*time.Second ||
		validated.HealthCheckTimeout != 5*time.Second ||
		validated.MaxRequestBytes != 256*1024 ||
		validated.MaxEventBytes != 512*1024 {
		t.Fatalf("Runtime 禁用或默认配置不正确：%+v", validated)
	}
}

func TestConfig_ValidatedAgentRuntime_Valid(
	t *testing.T,
) {
	config := validAgentRuntimeTestConfig()

	validated, err := config.ValidatedAgentRuntime()
	if err != nil {
		t.Fatal(err)
	}

	if !validated.Enabled ||
		validated.BaseURL != "http://localhost:8001/runtime" ||
		validated.SharedSecret != config.AgentRuntimeSharedSecret ||
		validated.ConnectTimeout != 2*time.Second ||
		validated.ResponseHeaderTimeout != 4*time.Second ||
		validated.NoEventTimeout != 20*time.Second ||
		validated.MainTotalTimeout != 2*time.Minute ||
		validated.SideTotalTimeout != 45*time.Second ||
		validated.ReviewGenerationTimeout != 90*time.Second ||
		validated.ReviewEvaluationTimeout != 75*time.Second ||
		validated.CleanupTimeout != 2*time.Second ||
		validated.PendingStartTTL != time.Minute ||
		validated.HealthCheckInterval != 15*time.Second ||
		validated.HealthCheckTimeout != 4*time.Second ||
		validated.MaxRequestBytes != 1000 ||
		validated.MaxEventBytes != 2000 {
		t.Fatalf("Runtime 配置解析不正确：%+v", validated)
	}
}

func TestConfig_ValidatedAgentRuntime_Invalid(
	t *testing.T,
) {
	tests := []struct {
		name   string
		change func(*Config)
	}{
		{
			name: "only_base_url",
			change: func(config *Config) {
				config.AgentRuntimeSharedSecret = ""
			},
		},
		{
			name: "only_shared_secret",
			change: func(config *Config) {
				config.AgentRuntimeBaseURL = ""
			},
		},
		{
			name: "unsupported_scheme",
			change: func(config *Config) {
				config.AgentRuntimeBaseURL = "ftp://localhost:8001"
			},
		},
		{
			name: "userinfo",
			change: func(config *Config) {
				config.AgentRuntimeBaseURL = "http://user:pass@localhost:8001"
			},
		},
		{
			name: "query",
			change: func(config *Config) {
				config.AgentRuntimeBaseURL = "http://localhost:8001?x=1"
			},
		},
		{
			name: "short_secret",
			change: func(config *Config) {
				config.AgentRuntimeSharedSecret = "too-short"
			},
		},
		{
			name: "secret_with_whitespace",
			change: func(config *Config) {
				config.AgentRuntimeSharedSecret = strings.Repeat("a", 31) + " a"
			},
		},
		{
			name: "invalid_duration",
			change: func(config *Config) {
				config.AgentRuntimeNoEventTimeout = "later"
			},
		},
		{
			name: "invalid_byte_limit",
			change: func(config *Config) {
				config.AgentRuntimeMaxEventBytes = "-1"
			},
		},
		{
			name: "invalid_review_generation_timeout",
			change: func(config *Config) {
				config.AgentRuntimeReviewGenerationTimeout = "later"
			},
		},
		{
			name: "invalid_review_evaluation_timeout",
			change: func(config *Config) {
				config.AgentRuntimeReviewEvaluationTimeout = "0s"
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := validAgentRuntimeTestConfig()
			test.change(config)

			_, err := config.ValidatedAgentRuntime()
			if err == nil {
				t.Fatal("非法 Runtime 配置应返回错误")
			}
			if config.AgentRuntimeSharedSecret != "" &&
				strings.Contains(err.Error(), config.AgentRuntimeSharedSecret) {
				t.Fatal("Runtime 配置错误不应包含共享密钥")
			}
		})
	}
}

func TestLoad_AgentRuntimeTotalTimeoutDefaults(
	t *testing.T,
) {
	t.Setenv(
		"AGENT_RUNTIME_MAIN_TOTAL_TIMEOUT",
		"",
	)
	t.Setenv(
		"AGENT_RUNTIME_SIDE_TOTAL_TIMEOUT",
		"",
	)

	loaded := Load()

	if loaded.AgentRuntimeMainTotalTimeout != "9m" ||
		loaded.AgentRuntimeSideTotalTimeout != "3m" {
		t.Fatalf(
			"Runtime 默认总超时不正确：main=%q, side=%q",
			loaded.AgentRuntimeMainTotalTimeout,
			loaded.AgentRuntimeSideTotalTimeout,
		)
	}
}

// TestLoad_AgentRuntimeReviewTimeoutDefaults 覆盖复习出题与评价的独立预算。
//
// 冻结文档第 22 节把出题和评价各定为 120 秒：两次运行不共享同一次超时，
// 所以两个环境变量各自有默认值。
func TestLoad_AgentRuntimeReviewTimeoutDefaults(
	t *testing.T,
) {
	t.Setenv(
		"AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT",
		"",
	)
	t.Setenv(
		"AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT",
		"",
	)

	loaded := Load()

	if loaded.AgentRuntimeReviewGenerationTimeout != "2m" ||
		loaded.AgentRuntimeReviewEvaluationTimeout != "2m" {
		t.Fatalf(
			"复习默认超时不正确：generation=%q, evaluation=%q",
			loaded.AgentRuntimeReviewGenerationTimeout,
			loaded.AgentRuntimeReviewEvaluationTimeout,
		)
	}
}

func TestConfig_ValidatedMemory_Defaults(
	t *testing.T,
) {
	validated, err := (&Config{}).ValidatedMemory()
	if err != nil {
		t.Fatal(err)
	}

	if validated.RedisEnabled ||
		validated.RedisURL != "" ||
		validated.RedisConnectTimeout != 250*time.Millisecond ||
		validated.RedisReadTimeout != 500*time.Millisecond ||
		validated.EmbeddingModel != "text-embedding-v4" ||
		validated.EmbeddingDimensions != 1024 ||
		validated.EmbeddingTimeout != 20*time.Second ||
		validated.EmbeddingBatchSize != 10 ||
		validated.EmbeddingMaxInputTokens != 8192 ||
		validated.MainContext.ModelContextWindowTokens != 1_048_576 ||
		validated.MainContext.SoftLimitTokens != 14_000 ||
		validated.MainContext.HardLimitTokens != 18_000 ||
		validated.MainContext.OutputReserveTokens != 6_000 ||
		validated.MainContext.RecentTurnLimit != 5 ||
		validated.MainContext.RecentHistorySoftLimitTokens != 4_000 ||
		validated.MainContext.RecentHistoryHardLimitTokens != 5_000 ||
		validated.SideContext.SoftLimitTokens != 6_000 ||
		validated.SideContext.HardLimitTokens != 8_000 ||
		validated.SideContext.OutputReserveTokens != 3_000 ||
		validated.SideContext.RecentTurnLimit != 5 ||
		validated.Summary.OverviewTargetTokens != 900 ||
		validated.Summary.OverviewMaxTokens != 1200 ||
		validated.Summary.SegmentTargetTokens != 450 ||
		validated.Summary.SegmentMaxTokens != 600 ||
		validated.Summary.SegmentSourceMaxTokens != 12_000 ||
		validated.Summary.SegmentMaxTurns != 10 ||
		validated.Summary.SegmentCheckEveryTurns != 5 ||
		validated.ProfileCacheTTL != 45*time.Minute ||
		validated.PinCacheTTL != 45*time.Minute ||
		validated.OverviewCacheTTL != 30*time.Minute ||
		validated.MainRecentCacheTTL != 20*time.Minute ||
		validated.SideRecentCacheTTL != 20*time.Minute {
		t.Fatalf("G7 默认配置不正确：%+v", validated)
	}
}

func TestConfig_ValidatedRedis_IndependentOfMemorySettings(
	t *testing.T,
) {
	config := &Config{
		RedisURL:             "redis://localhost:6379/0",
		RedisConnectTimeout:  "400ms",
		RedisReadTimeout:     "800ms",
		MemoryEmbeddingModel: "invalid-model",
	}

	validated, err := config.ValidatedRedis()
	if err != nil {
		t.Fatalf("无关的记忆配置不应阻止 Redis 配置校验：%v", err)
	}

	if !validated.Enabled ||
		validated.URL != config.RedisURL ||
		validated.ConnectTimeout != 400*time.Millisecond ||
		validated.ReadTimeout != 800*time.Millisecond {
		t.Fatalf("Redis 配置解析不正确：%+v", validated)
	}
}

func TestConfig_ValidatedRedis_DefaultsAndInvalidConfiguration(
	t *testing.T,
) {
	validated, err := (&Config{}).ValidatedRedis()
	if err != nil {
		t.Fatal(err)
	}
	if validated.Enabled ||
		validated.URL != "" ||
		validated.ConnectTimeout != 250*time.Millisecond ||
		validated.ReadTimeout != 500*time.Millisecond {
		t.Fatalf("Redis 默认配置不正确：%+v", validated)
	}

	invalid := &Config{
		RedisURL: "redis://user:secret@localhost:6379/not-a-database",
	}
	if _, err := invalid.ValidatedRedis(); err == nil {
		t.Fatal("Redis 数据库编号非法时应返回配置错误")
	} else if strings.Contains(err.Error(), "secret") {
		t.Fatal("Redis 配置错误不应包含连接凭据")
	}
}

func TestConfig_ValidatedMemory_ValidOverrides(
	t *testing.T,
) {
	config := validMemoryTestConfig()
	validated, err := config.ValidatedMemory()
	if err != nil {
		t.Fatal(err)
	}

	if !validated.RedisEnabled ||
		validated.RedisURL != config.RedisURL ||
		validated.RedisConnectTimeout != 400*time.Millisecond ||
		validated.RedisReadTimeout != 800*time.Millisecond ||
		validated.EmbeddingTimeout != 30*time.Second ||
		validated.EmbeddingBatchSize != 4 ||
		validated.MainContext.SoftLimitTokens != 12_000 ||
		validated.MainContext.RecentTurnLimit != 4 ||
		validated.SideContext.SoftLimitTokens != 5_000 ||
		validated.SideContext.RecentTurnLimit != 3 ||
		validated.ProfileCacheTTL != 30*time.Minute {
		t.Fatalf("G7 环境变量覆盖解析不正确：%+v", validated)
	}
}

func TestConfig_ValidatedMemory_Invalid(
	t *testing.T,
) {
	tests := []struct {
		name   string
		change func(*Config)
	}{
		{
			name: "unsupported_embedding_model",
			change: func(config *Config) {
				config.MemoryEmbeddingModel = "text-embedding-v3"
			},
		},
		{
			name: "wrong_embedding_dimensions",
			change: func(config *Config) {
				config.MemoryEmbeddingDimensions = "768"
			},
		},
		{
			name: "batch_size_over_provider_limit",
			change: func(config *Config) {
				config.MemoryEmbeddingBatchSize = "11"
			},
		},
		{
			name: "input_tokens_over_provider_limit",
			change: func(config *Config) {
				config.MemoryEmbeddingMaxInputTokens = "8193"
			},
		},
		{
			name: "embedding_timeout_too_short",
			change: func(config *Config) {
				config.MemoryEmbeddingTimeout = "500ms"
			},
		},
		{
			name: "invalid_redis_scheme",
			change: func(config *Config) {
				config.RedisURL = "http://localhost:6379/0"
			},
		},
		{
			name: "invalid_redis_database_index",
			change: func(config *Config) {
				config.RedisURL = "redis://user:secret@localhost:6379/not-a-number"
			},
		},
		{
			name: "main_soft_limit_over_hard_limit",
			change: func(config *Config) {
				config.MemoryMainContextSoftLimitTokens = "18001"
			},
		},
		{
			name: "side_soft_limit_over_hard_limit",
			change: func(config *Config) {
				config.MemorySideContextSoftLimitTokens = "8001"
			},
		},
		{
			name: "recent_history_soft_limit_over_hard_limit",
			change: func(config *Config) {
				config.MemoryMainRecentHistorySoftLimitTokens = "5001"
			},
		},
		{
			name: "overview_target_over_maximum",
			change: func(config *Config) {
				config.MemoryOverviewSummaryTargetTokens = "1201"
			},
		},
		{
			name: "segment_target_over_maximum",
			change: func(config *Config) {
				config.MemorySegmentSummaryTargetTokens = "601"
			},
		},
		{
			name: "segment_check_interval_over_segment_length",
			change: func(config *Config) {
				config.MemorySegmentCheckEveryTurns = "6"
				config.MemorySegmentMaxTurns = "5"
			},
		},
		{
			name: "context_window_cannot_fit_budget",
			change: func(config *Config) {
				config.MemoryMainContextWindowTokens = "20000"
			},
		},
		{
			name: "invalid_redis_connect_timeout",
			change: func(config *Config) {
				config.RedisConnectTimeout = "later"
			},
		},
		{
			name: "cache_ttl_out_of_range",
			change: func(config *Config) {
				config.MemoryProfileCacheTTL = "30s"
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := &Config{}
			test.change(config)

			_, err := config.ValidatedMemory()
			if err == nil {
				t.Fatal("非法 G7 配置应返回错误")
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatal("配置错误不应包含 Redis 密钥")
			}
		})
	}
}

func TestLoad_MemorySettings(
	t *testing.T,
) {
	t.Setenv("REDIS_URL", "")
	t.Setenv("MEMORY_EMBEDDING_BATCH_SIZE", "4")
	t.Setenv("MEMORY_MAIN_RECENT_TURN_LIMIT", "3")
	t.Setenv("MEMORY_PROFILE_CACHE_TTL", "30m")

	validated, err := Load().ValidatedMemory()
	if err != nil {
		t.Fatal(err)
	}

	if validated.RedisEnabled ||
		validated.EmbeddingBatchSize != 4 ||
		validated.MainContext.RecentTurnLimit != 3 ||
		validated.ProfileCacheTTL != 30*time.Minute {
		t.Fatalf("G7 环境配置加载不正确：%+v", validated)
	}
}

func validAgentRuntimeTestConfig() *Config {
	return &Config{
		AgentRuntimeBaseURL:               "http://localhost:8001/runtime/",
		AgentRuntimeSharedSecret:          strings.Repeat("a", 32),
		AgentRuntimeConnectTimeout:        "2s",
		AgentRuntimeResponseHeaderTimeout: "4s",
		AgentRuntimeNoEventTimeout:        "20s",
		AgentRuntimeMainTotalTimeout:      "2m",
		AgentRuntimeSideTotalTimeout:      "45s",

		AgentRuntimeReviewGenerationTimeout: "90s",
		AgentRuntimeReviewEvaluationTimeout: "75s",

		AgentRuntimeCleanupTimeout:      "2s",
		AgentRuntimePendingStartTTL:     "1m",
		AgentRuntimeHealthCheckInterval: "15s",
		AgentRuntimeHealthCheckTimeout:  "4s",
		AgentRuntimeMaxRequestBytes:     "1000",
		AgentRuntimeMaxEventBytes:       "2000",
	}
}

func validMemoryTestConfig() *Config {
	return &Config{
		RedisURL:                         "rediss://memory-reader:placeholder@localhost:6379/0",
		RedisConnectTimeout:              "400ms",
		RedisReadTimeout:                 "800ms",
		MemoryEmbeddingTimeout:           "30s",
		MemoryEmbeddingBatchSize:         "4",
		MemoryMainContextSoftLimitTokens: "12000",
		MemoryMainRecentTurnLimit:        "4",
		MemorySideContextSoftLimitTokens: "5000",
		MemorySideRecentTurnLimit:        "3",
		MemoryProfileCacheTTL:            "30m",
	}
}

func validObjectStorageTestConfig() *Config {
	return &Config{
		ObjectStorageEndpoint:              "localhost:9000",
		ObjectStoragePublicEndpoint:        "localhost:9000",
		ObjectStorageAccessKey:             "test-access",
		ObjectStorageSecretKey:             "test-secret",
		ObjectStorageBucket:                "starway-submissions",
		ObjectStorageRegion:                "us-east-1",
		ObjectStorageUseSSL:                "false",
		ObjectStoragePublicUseSSL:          "false",
		ObjectStorageDownloadTTL:           "5m",
		ObjectStorageOrphanCleanupEnabled:  "false",
		ObjectStorageOrphanCleanupInterval: "6h",
		ObjectStorageOrphanGracePeriod:     "24h",
	}
}

// validAIImageTestConfig 返回一份全部字段合法且都不是默认值的图片配置。
func validAIImageTestConfig() *Config {
	return &Config{
		AIImageMaxImagesPerMessage: "2",
		AIImageMaxFileBytes:        "5242880",
		AIImageMaxWidth:            "2048",
		AIImageMaxHeight:           "2048",
		AIImageMaxPixels:           "4000000",
		AIImageUnboundTTL:          "48h",
		AIImageBoundTTL:            "336h",
		AIImageDeleteDelay:         "48h",
		AIImageCleanupInterval:     "30m",
		AIImageCleanupBatchSize:    "50",
		AIImageCleanupLeaseTTL:     "10m",
		AIImageCleanupRetryBase:    "2m",
		AIImageCleanupRetryMax:     "12h",
		AIImagePreviewTTL:          "10m",
		AIImageInternalReadTTL:     "4m",
	}
}

// TestValidatedReviewConfigDefaults 覆盖复习后台任务的默认节奏。
//
// 过期判定默认 5 分钟：必须明显长于出题和评价各自的 120 秒总超时，否则回收
// 会把仍在正常调用模型的复习判死。
func TestValidatedReviewConfigDefaults(
	t *testing.T,
) {
	validated, err := (&Config{}).ValidatedReview()
	if err != nil {
		t.Fatal(err)
	}

	if validated.RunStaleTTL != 5*time.Minute ||
		validated.CleanupInterval != time.Minute ||
		validated.CleanupBatchSize != 100 ||
		validated.EmbeddingScanInterval != 30*time.Second ||
		validated.EmbeddingBatchSize != 10 {
		t.Fatalf(
			"复习后台任务默认配置不正确：%+v",
			validated,
		)
	}
}

// TestValidatedReviewConfigOverrides 覆盖显式配置生效。
func TestValidatedReviewConfigOverrides(
	t *testing.T,
) {
	validated, err := (&Config{
		ReviewRunStaleTTL:           "10m",
		ReviewCleanupInterval:       "30s",
		ReviewCleanupBatchSize:      "25",
		ReviewEmbeddingScanInterval: "2m",
		ReviewEmbeddingBatchSize:    "4",
	}).ValidatedReview()
	if err != nil {
		t.Fatal(err)
	}

	if validated.RunStaleTTL != 10*time.Minute ||
		validated.CleanupInterval != 30*time.Second ||
		validated.CleanupBatchSize != 25 ||
		validated.EmbeddingScanInterval != 2*time.Minute ||
		validated.EmbeddingBatchSize != 4 {
		t.Fatalf(
			"复习后台任务显式配置未生效：%+v",
			validated,
		)
	}
}

// TestValidatedReviewConfigInvalid 覆盖非法取值的拒绝。
//
// 过期判定低于下限是最危险的一类：它会把正在进行的一次出题或评价当成卡死，
// 学生看到的是"题目还在生成就被判失败"，所以必须拒绝而不是钳到边界。
func TestValidatedReviewConfigInvalid(
	t *testing.T,
) {
	tests := []struct {
		name   string
		config *Config
	}{
		{
			name: "过期判定短于一次出题",
			config: &Config{
				ReviewRunStaleTTL: "1m",
			},
		},
		{
			name: "过期判定不是时长",
			config: &Config{
				ReviewRunStaleTTL: "soon",
			},
		},
		{
			name: "过期判定超上限",
			config: &Config{
				ReviewRunStaleTTL: "2h",
			},
		},
		{
			name: "清理间隔过短",
			config: &Config{
				ReviewCleanupInterval: "1s",
			},
		},
		{
			name: "清理间隔不是时长",
			config: &Config{
				ReviewCleanupInterval: "每分钟",
			},
		},
		{
			name: "清理批次为零",
			config: &Config{
				ReviewCleanupBatchSize: "0",
			},
		},
		{
			name: "清理批次超上限",
			config: &Config{
				ReviewCleanupBatchSize: "1001",
			},
		},
		{
			name: "清理批次不是整数",
			config: &Config{
				ReviewCleanupBatchSize: "many",
			},
		},
		{
			name: "向量扫描间隔过短",
			config: &Config{
				ReviewEmbeddingScanInterval: "1s",
			},
		},
		{
			name: "向量批次为零",
			config: &Config{
				ReviewEmbeddingBatchSize: "0",
			},
		},
		{
			name: "向量批次超上限",
			config: &Config{
				ReviewEmbeddingBatchSize: "101",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			validated, err := test.config.ValidatedReview()
			if err == nil {
				t.Fatalf("非法配置应被拒绝：%+v", validated)
			}
			if validated != (ReviewConfig{}) {
				t.Fatalf("拒绝时不得返回半成品配置：%+v", validated)
			}
		})
	}
}

// TestLoad_ReviewBackgroundConfigDefaults 覆盖环境变量默认值。
func TestLoad_ReviewBackgroundConfigDefaults(
	t *testing.T,
) {
	for _, name := range []string{
		"REVIEW_RUN_STALE_TTL",
		"REVIEW_CLEANUP_INTERVAL",
		"REVIEW_CLEANUP_BATCH_SIZE",
		"REVIEW_EMBEDDING_SCAN_INTERVAL",
		"REVIEW_EMBEDDING_BATCH_SIZE",
	} {
		t.Setenv(name, "")
	}

	loaded := Load()

	if loaded.ReviewRunStaleTTL != "5m" ||
		loaded.ReviewCleanupInterval != "1m" ||
		loaded.ReviewCleanupBatchSize != "100" ||
		loaded.ReviewEmbeddingScanInterval != "30s" ||
		loaded.ReviewEmbeddingBatchSize != "10" {
		t.Fatalf(
			"复习后台任务默认环境变量不正确：%+v",
			loaded,
		)
	}
}

func TestAuthSessionConfig_ProductionOrigin(
	t *testing.T,
) {
	config := &Config{
		AuthPublicOrigin: "https://app.example.com",
	}

	validated, err := config.ValidatedAuthSession()
	if err != nil {
		t.Fatal(err)
	}

	if validated.PublicOrigin != "https://app.example.com" ||
		validated.CookieMode != AuthCookieModeProduction ||
		!validated.UsesProductionCookies() ||
		validated.RefreshConcurrencyWindow != 5*time.Second {
		t.Fatalf("认证会话默认配置不正确：%+v", validated)
	}

	// 端口属于纯 origin 的一部分，必须原样保留。
	withPort := &Config{
		AuthPublicOrigin: "https://app.example.com:8443",

		AuthCookieMode: AuthCookieModeProduction,
	}

	validatedWithPort, err := withPort.ValidatedAuthSession()
	if err != nil {
		t.Fatal(err)
	}

	if validatedWithPort.PublicOrigin != "https://app.example.com:8443" {
		t.Fatalf(
			"带端口的来源应原样保留：%+v",
			validatedWithPort,
		)
	}
}

func TestAuthSessionConfig_RejectsNonOriginValues(
	t *testing.T,
) {
	invalidOrigins := []string{
		"",
		"   ",
		"https://app.example.com/",
		"https://app.example.com/login",
		"https://app.example.com?next=1",
		"https://app.example.com#fragment",
		"https://user:secret@app.example.com",
		"app.example.com",
		"//app.example.com",
	}

	for _, origin := range invalidOrigins {
		config := &Config{
			AuthPublicOrigin: origin,
		}

		if _, err := config.ValidatedAuthSession(); err == nil {
			t.Fatalf("非纯 origin 的来源 %q 应被拒绝", origin)
		}
	}
}

func TestAuthSessionConfig_ProductionRequiresHTTPS(
	t *testing.T,
) {
	config := &Config{
		AuthPublicOrigin: "http://app.example.com",

		AuthCookieMode: AuthCookieModeProduction,
	}

	if _, err := config.ValidatedAuthSession(); err == nil {
		t.Fatal("生产模式必须要求 https 来源，不得静默降级")
	}
}

func TestAuthSessionConfig_LocalModeRestrictsHost(
	t *testing.T,
) {
	usable := []string{
		"http://localhost:8080",
		"http://127.0.0.1:8080",
		"http://localhost",
	}

	for _, origin := range usable {
		config := &Config{
			AuthPublicOrigin: origin,

			AuthCookieMode: AuthCookieModeLocal,
		}

		validated, err := config.ValidatedAuthSession()
		if err != nil {
			t.Fatalf("本地来源 %q 应可用：%v", origin, err)
		}

		if validated.UsesProductionCookies() {
			t.Fatalf("本地模式不得使用生产 Cookie：%+v", validated)
		}

		if validated.PublicOrigin != origin {
			t.Fatalf("来源应原样保留：%+v", validated)
		}
	}

	rejected := []string{
		"http://192.168.1.10:8080",
		"http://localhost.evil.example.com",
		"https://app.example.com",
	}

	for _, origin := range rejected {
		config := &Config{
			AuthPublicOrigin: origin,

			AuthCookieMode: AuthCookieModeLocal,
		}

		// local 模式只服务于本机开发：主机名限定本机地址。
		if _, err := config.ValidatedAuthSession(); err == nil {
			t.Fatalf("local 模式不接受来源 %q", origin)
		}
	}

	// 协议必须是 http：这三种即使主机名就是本机地址也要拒，且失败原因必须是协议，
	// 而不是被主机名规则顺带拦下——否则放宽协议时这条测试会静默失效。
	protocolRejected := []string{
		"ftp://localhost",
		"ws://localhost",
		"https://localhost",
	}

	for _, origin := range protocolRejected {
		config := &Config{
			AuthPublicOrigin: origin,

			AuthCookieMode: AuthCookieModeLocal,
		}

		_, err := config.ValidatedAuthSession()

		if err == nil {
			t.Fatalf("local 模式不接受来源 %q", origin)
		}

		if !strings.Contains(
			err.Error(),
			"must use http in local mode",
		) {
			t.Fatalf(
				"来源 %q 应因协议不是 http 被拒，实际错误为：%v",
				origin,
				err,
			)
		}
	}
}

func TestAuthSessionConfig_InvalidModeAndWindow(
	t *testing.T,
) {
	invalidModes := []string{
		"prod",
		"PRODUCTION",
		"true",
	}

	for _, mode := range invalidModes {
		config := &Config{
			AuthPublicOrigin: "https://app.example.com",

			AuthCookieMode: mode,
		}

		if _, err := config.ValidatedAuthSession(); err == nil {
			t.Fatalf("未知的 Cookie 模式 %q 应被拒绝", mode)
		}
	}

	invalidWindows := []string{
		"0s",
		"-1s",
		"not-a-duration",
	}

	for _, window := range invalidWindows {
		config := &Config{
			AuthPublicOrigin: "https://app.example.com",

			AuthRefreshConcurrencyWindow: window,
		}

		if _, err := config.ValidatedAuthSession(); err == nil {
			t.Fatalf("非法并发窗口 %q 应被拒绝", window)
		}
	}

	config := &Config{
		AuthPublicOrigin: "https://app.example.com",

		AuthRefreshConcurrencyWindow: "2s",
	}

	validated, err := config.ValidatedAuthSession()
	if err != nil {
		t.Fatal(err)
	}

	if validated.RefreshConcurrencyWindow != 2*time.Second {
		t.Fatalf("并发窗口应按配置解析：%+v", validated)
	}
}

func TestConfig_LoadAuthSessionEnvironment(
	t *testing.T,
) {
	t.Setenv("AUTH_PUBLIC_ORIGIN", "http://localhost:8080")

	t.Setenv("AUTH_COOKIE_MODE", AuthCookieModeLocal)

	t.Setenv("AUTH_REFRESH_CONCURRENCY_WINDOW", "2s")

	loaded := Load()

	if loaded.AuthPublicOrigin != "http://localhost:8080" ||
		loaded.AuthCookieMode != AuthCookieModeLocal ||
		loaded.AuthRefreshConcurrencyWindow != "2s" {
		t.Fatalf(
			"认证会话环境变量未正确加载：%+v",
			loaded,
		)
	}

	validated, err := loaded.ValidatedAuthSession()
	if err != nil {
		t.Fatal(err)
	}

	if validated.UsesProductionCookies() ||
		validated.RefreshConcurrencyWindow != 2*time.Second {
		t.Fatalf("认证会话配置解析不正确：%+v", validated)
	}
}

func TestConfig_LoadAuthSessionDefaults(
	t *testing.T,
) {
	t.Setenv("AUTH_PUBLIC_ORIGIN", "")

	t.Setenv("AUTH_COOKIE_MODE", "")

	t.Setenv("AUTH_REFRESH_CONCURRENCY_WINDOW", "")

	loaded := Load()

	if loaded.AuthCookieMode != AuthCookieModeProduction {
		t.Fatalf(
			"Cookie 模式默认值必须是生产模式：%+v",
			loaded,
		)
	}

	if loaded.AuthRefreshConcurrencyWindow != "5s" {
		t.Fatalf(
			"并发窗口默认值必须是 5s：%+v",
			loaded,
		)
	}

	// 来源缺失必须报错：默认值里没有"不校验来源"这一项。
	if _, err := loaded.ValidatedAuthSession(); err == nil {
		t.Fatal("缺少 AUTH_PUBLIC_ORIGIN 时必须返回配置错误")
	}
}

// TestRateLimitConfigDefaults 验证七组正常额度、四组降级额度与固定默认值一致。
func TestRateLimitConfigDefaults(t *testing.T) {
	validated, err := (&Config{}).ValidatedRateLimit()
	if err != nil {
		t.Fatalf("默认限流配置必须可校验：%v", err)
	}

	if validated.Namespace != "starway:ratelimit:v1" {
		t.Fatalf("命名空间默认值不正确：%q", validated.Namespace)
	}
	if validated.LocalMaxEntries != 10_000 {
		t.Fatalf("本地条目上限默认值不正确：%d", validated.LocalMaxEntries)
	}

	normal := []struct {
		name     string
		actual   RateLimitPolicy
		capacity int64
		refill   time.Duration
	}{
		{"登录：IP＋规范化用户名", validated.LoginPrincipal, 5, 2 * time.Minute},
		{"登录：IP 总量", validated.LoginIP, 30, 2 * time.Second},
		{"注册：IP", validated.RegisterIP, 30, time.Minute},
		{"刷新：设备会话", validated.RefreshSession, 3, time.Minute},
		{"刷新：IP 总量", validated.RefreshIP, 60, time.Second},
		{"新 AI 工作：用户共享桶", validated.AIUser, 3, time.Minute},
		{"新 AI 工作：平台总量", validated.AIGlobal, 12, 5 * time.Second},
	}

	for _, policy := range normal {
		if policy.actual.Capacity != policy.capacity ||
			policy.actual.RefillEvery != policy.refill {

			t.Fatalf(
				"%s 的正常额度与冻结值不一致：%+v",
				policy.name,
				policy.actual,
			)
		}
	}

	degraded := []struct {
		name     string
		actual   RateLimitPolicy
		capacity int64
		refill   time.Duration
	}{
		{"登录：IP＋规范化用户名", validated.DegradedLoginPrincipal, 2, 5 * time.Minute},
		{"注册：IP", validated.DegradedRegisterIP, 5, 10 * time.Minute},
		{"刷新：设备会话", validated.DegradedRefreshSession, 2, 5 * time.Minute},
		{"新 AI 工作：用户共享桶", validated.DegradedAIUser, 1, 5 * time.Minute},
	}

	for _, policy := range degraded {
		if policy.actual.Capacity != policy.capacity ||
			policy.actual.RefillEvery != policy.refill {

			t.Fatalf(
				"%s 的降级额度与冻结值不一致：%+v",
				policy.name,
				policy.actual,
			)
		}
	}

	// Redis 未配置不是限流配置错误：运行时进入进程内回退。
	redisConfig, err := (&Config{}).ValidatedRedis()
	if err != nil || redisConfig.Enabled {
		t.Fatalf(
			"Redis 未配置时应保持限流配置可用：enabled=%t err=%v",
			redisConfig.Enabled,
			err,
		)
	}
}

// TestRateLimitConfigDegradedNotWider 验证降级额度不宽于对应正常额度。
func TestRateLimitConfigDegradedNotWider(t *testing.T) {
	validated, err := (&Config{}).ValidatedRateLimit()
	if err != nil {
		t.Fatalf("默认限流配置必须可校验：%v", err)
	}

	pairs := []struct {
		scope    string
		normal   RateLimitPolicy
		degraded RateLimitPolicy
	}{
		{"登录：IP＋规范化用户名", validated.LoginPrincipal, validated.DegradedLoginPrincipal},
		{"注册：IP", validated.RegisterIP, validated.DegradedRegisterIP},
		{"刷新：设备会话", validated.RefreshSession, validated.DegradedRefreshSession},
		{"新 AI 工作：用户共享桶", validated.AIUser, validated.DegradedAIUser},
	}

	for _, pair := range pairs {
		if pair.degraded.Capacity > pair.normal.Capacity ||
			pair.degraded.RefillEvery < pair.normal.RefillEvery {

			t.Fatalf(
				"%s 的降级额度不得宽于正常额度：normal=%+v degraded=%+v",
				pair.scope,
				pair.normal,
				pair.degraded,
			)
		}
	}
}

// TestRateLimitConfigOverrides 验证合法覆盖解析正确且不影响其他配置。
func TestRateLimitConfigOverrides(t *testing.T) {
	t.Setenv("RATE_LIMIT_NAMESPACE", "starway:ratelimit:test")
	t.Setenv("RATE_LIMIT_LOCAL_MAX_ENTRIES", "500")
	t.Setenv("RATE_LIMIT_LOGIN_PRINCIPAL_CAPACITY", "9")
	t.Setenv("RATE_LIMIT_LOGIN_PRINCIPAL_REFILL_EVERY", "90s")
	t.Setenv("RATE_LIMIT_AI_GLOBAL_CAPACITY", "20")
	t.Setenv("RATE_LIMIT_AI_GLOBAL_REFILL_EVERY", "250ms")
	t.Setenv("REDIS_URL", "")

	loaded := Load()

	validated, err := loaded.ValidatedRateLimit()
	if err != nil {
		t.Fatalf("合法覆盖必须可校验：%v", err)
	}

	if validated.Namespace != "starway:ratelimit:test" {
		t.Fatalf("命名空间覆盖未生效：%q", validated.Namespace)
	}
	if validated.LocalMaxEntries != 500 {
		t.Fatalf("本地条目上限覆盖未生效：%d", validated.LocalMaxEntries)
	}

	expectedPrincipal := RateLimitPolicy{
		Capacity:    9,
		RefillEvery: 90 * time.Second,
	}
	if validated.LoginPrincipal != expectedPrincipal {
		t.Fatalf(
			"登录主体额度覆盖未生效：%+v",
			validated.LoginPrincipal,
		)
	}

	expectedGlobal := RateLimitPolicy{
		Capacity:    20,
		RefillEvery: 250 * time.Millisecond,
	}
	if validated.AIGlobal != expectedGlobal {
		t.Fatalf("AI 平台总额度覆盖未生效：%+v", validated.AIGlobal)
	}

	if validated.RegisterIP.Capacity != 30 ||
		validated.RegisterIP.RefillEvery != time.Minute {

		t.Fatalf("未覆盖的额度必须保持默认值：%+v", validated.RegisterIP)
	}

	// 降级额度不开放环境变量：运维无法把它调得比正常额度更宽。
	if validated.DegradedLoginPrincipal.Capacity != 2 ||
		validated.DegradedLoginPrincipal.RefillEvery != 5*time.Minute {

		t.Fatalf("降级额度必须是代码内的安全默认值：%+v", validated.DegradedLoginPrincipal)
	}

	redisConfig, err := loaded.ValidatedRedis()
	if err != nil || redisConfig.Enabled {
		t.Fatalf(
			"Redis 未配置时仍应通过校验：enabled=%t err=%v",
			redisConfig.Enabled,
			err,
		)
	}

	memoryConfig, err := loaded.ValidatedMemory()
	if err != nil {
		t.Fatalf("限流配置不得影响记忆配置：%v", err)
	}
	if memoryConfig.EmbeddingDimensions <= 0 {
		t.Fatalf("记忆配置应保持默认值：%+v", memoryConfig)
	}
}

// TestRateLimitConfigInvalid 验证非法取值返回固定配置错误且不含凭据。
func TestRateLimitConfigInvalid(t *testing.T) {
	cases := []struct {
		name   string
		config Config
	}{
		{"容量为零", Config{RateLimitLoginIPCapacity: "0"}},
		{"容量为负", Config{RateLimitLoginIPCapacity: "-3"}},
		{"容量不是整数", Config{RateLimitAIUserCapacity: "many"}},
		{"容量超上限", Config{RateLimitAIGlobalCapacity: "1000001"}},
		{"恢复周期为零", Config{RateLimitRefreshIPRefillEvery: "0s"}},
		{"恢复周期为负", Config{RateLimitRegisterIPRefillEvery: "-1s"}},
		{"恢复周期超过上限", Config{RateLimitLoginPrincipalRefillEvery: "25h"}},
		{"恢复周期不是整毫秒", Config{RateLimitAIUserRefillEvery: "1500us"}},
		{"恢复周期带纳秒余数", Config{RateLimitAIGlobalRefillEvery: "1s1ns"}},
		{"满桶恢复时间超过上限", Config{
			RateLimitRefreshSessionCapacity:    "10",
			RateLimitRefreshSessionRefillEvery: "168h",
		}},
		{"命名空间含空格", Config{RateLimitNamespace: "starway ratelimit"}},
		{"命名空间含斜杠", Config{RateLimitNamespace: "starway/ratelimit"}},
		{"命名空间超长", Config{RateLimitNamespace: strings.Repeat("n", 65)}},
		{"条目上限过小", Config{RateLimitLocalMaxEntries: "63"}},
		{"条目上限过大", Config{RateLimitLocalMaxEntries: "1000001"}},
		{"条目上限不是整数", Config{RateLimitLocalMaxEntries: "many"}},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := testCase.config.ValidatedRateLimit()
			if err == nil {
				t.Fatal("非法限流配置必须返回错误")
			}

			if strings.Contains(err.Error(), "://") ||
				strings.Contains(err.Error(), "REDIS_URL") {

				t.Fatalf(
					"限流配置错误不得包含 Redis 连接或凭据信息：%v",
					err,
				)
			}
		})
	}
}

// TestTrustedProxyCIDRConfiguration 覆盖受信代理网段的解析规则：空值合法、
// 前缀规范化并去重、IPv4 映射前缀按 bits 折算，以及所有必须拒绝的配置。
func TestTrustedProxyCIDRConfiguration(t *testing.T) {
	t.Run("空值与全空白表示不信任任何代理", func(t *testing.T) {
		for _, raw := range []string{"", "   "} {
			config := &Config{TrustedProxyCIDRs: raw}

			prefixes, err := config.ValidatedTrustedProxyCIDRs()
			if err != nil {
				t.Fatalf("空值配置必须合法：%v", err)
			}

			if len(prefixes) != 0 {
				t.Fatalf("prefixes = %v, want empty", prefixes)
			}
		}
	})

	t.Run("规范化去重并按字符串排序", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
			want []string
		}{
			{
				name: "单项保持原样",
				raw:  "10.0.0.0/8",
				want: []string{"10.0.0.0/8"},
			},
			{
				name: "未掩码地址被规范化且重复项被去掉",
				raw:  " 10.1.2.3/8 , 192.168.1.0/24,10.0.0.0/8 ",
				want: []string{"10.0.0.0/8", "192.168.1.0/24"},
			},
			{
				name: "顺序不影响结果",
				raw:  "192.168.1.0/24,10.0.0.0/8",
				want: []string{"10.0.0.0/8", "192.168.1.0/24"},
			},
			{
				name: "IPv6 前缀保持 IPv6",
				raw:  "2001:db8::/32",
				want: []string{"2001:db8::/32"},
			},
			{
				name: "IPv4 映射前缀折算成 IPv4",
				raw:  "::ffff:10.0.0.0/104, ::ffff:192.168.1.0/120",
				want: []string{"10.0.0.0/8", "192.168.1.0/24"},
			},
			{
				name: "折算后的重复项也被去掉",
				raw:  "::ffff:10.0.0.0/104,10.0.0.0/8",
				want: []string{"10.0.0.0/8"},
			},
		}

		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				config := &Config{TrustedProxyCIDRs: testCase.raw}

				prefixes, err := config.ValidatedTrustedProxyCIDRs()
				if err != nil {
					t.Fatalf("合法配置不得报错：%v", err)
				}

				got := make([]string, 0, len(prefixes))
				for _, prefix := range prefixes {
					got = append(got, prefix.String())
				}

				if strings.Join(got, ",") != strings.Join(testCase.want, ",") {
					t.Fatalf("prefixes = %v, want %v", got, testCase.want)
				}
			})
		}
	})

	t.Run("非法配置被拒绝且不泄露其他配置", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
		}{
			{"缺少前缀长度", "10.0.0.0"},
			{"掩码长度越界", "10.0.0.0/33"},
			{"尾随逗号产生空项", "10.0.0.0/8,"},
			{"前置逗号产生空项", ",10.0.0.0/8"},
			{"中央空项", "10.0.0.0/8,,192.168.1.0/24"},
			{"信任所有 IPv4", "0.0.0.0/0"},
			{"信任所有 IPv6", "::/0"},
			{"映射前缀覆盖全部 IPv4", "::ffff:0.0.0.0/96"},
			{"映射前缀宽于 96", "::ffff:0.0.0.0/95"},
			{"非 IP 文本", "proxy.internal/8"},
		}

		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				config := &Config{
					TrustedProxyCIDRs: testCase.raw,

					JWTSecret: "jwt-secret-sentinel",

					RedisURL: "redis://sentinel",
				}

				_, err := config.ValidatedTrustedProxyCIDRs()
				if err == nil {
					t.Fatal("非法代理网段配置必须返回错误")
				}

				if strings.Contains(err.Error(), "jwt-secret-sentinel") ||
					strings.Contains(err.Error(), "redis://sentinel") ||
					strings.Contains(err.Error(), "://") {

					t.Fatalf(
						"代理网段配置错误不得包含其他配置：%v",
						err,
					)
				}
			})
		}
	})
}

// TestConfig_ValidatedAIImage_Defaults 覆盖图片配置的全部默认值。
//
// 五个数据上限的默认值必须与任务 1 迁移写入的列级 CHECK 约束同值：配置层一旦
// 放宽，服务仍能启动，只会在写库阶段被约束拒绝，属于跨层约束不一致。
func TestConfig_ValidatedAIImage_Defaults(t *testing.T) {
	validated, err := (&Config{}).ValidatedAIImage()
	if err != nil {
		t.Fatalf("空配置必须落到默认值：%v", err)
	}

	if validated.MaxImagesPerMessage != 3 ||
		validated.MaxFileBytes != 10485760 ||
		validated.MaxWidth != 4096 ||
		validated.MaxHeight != 4096 ||
		validated.MaxPixels != 16000000 ||
		validated.UnboundTTL != 24*time.Hour ||
		validated.BoundTTL != 168*time.Hour ||
		validated.DeleteDelay != 24*time.Hour ||
		validated.CleanupInterval != 15*time.Minute ||
		validated.CleanupBatchSize != 100 ||
		validated.CleanupLeaseTTL != 5*time.Minute ||
		validated.CleanupRetryBase != time.Minute ||
		validated.CleanupRetryMax != 6*time.Hour ||
		validated.PreviewTTL != 5*time.Minute ||
		validated.InternalReadTTL != 2*time.Minute {

		t.Fatalf("图片配置默认值不正确：%+v", validated)
	}

	if validated.MaxImagesPerMessage != aiImageDatabaseMaxImagesPerMessage ||
		validated.MaxFileBytes != aiImageDatabaseMaxFileBytes ||
		validated.MaxWidth != aiImageDatabaseMaxWidth ||
		validated.MaxHeight != aiImageDatabaseMaxHeight ||
		validated.MaxPixels != aiImageDatabaseMaxPixels {

		t.Fatal("图片数据上限的默认值必须等于数据库硬上限")
	}
}

// TestConfig_ValidatedAIImage_ValidOverrides 覆盖每一类合法覆盖，
// 并确认整数与时长两端空白都会被去掉。
func TestConfig_ValidatedAIImage_ValidOverrides(t *testing.T) {
	config := validAIImageTestConfig()
	config.AIImageMaxImagesPerMessage = " 2 "
	config.AIImageCleanupInterval = " 30m "

	validated, err := config.ValidatedAIImage()
	if err != nil {
		t.Fatal(err)
	}

	if validated.MaxImagesPerMessage != 2 ||
		validated.MaxFileBytes != 5242880 ||
		validated.MaxWidth != 2048 ||
		validated.MaxHeight != 2048 ||
		validated.MaxPixels != 4000000 ||
		validated.UnboundTTL != 48*time.Hour ||
		validated.BoundTTL != 336*time.Hour ||
		validated.DeleteDelay != 48*time.Hour ||
		validated.CleanupInterval != 30*time.Minute ||
		validated.CleanupBatchSize != 50 ||
		validated.CleanupLeaseTTL != 10*time.Minute ||
		validated.CleanupRetryBase != 2*time.Minute ||
		validated.CleanupRetryMax != 12*time.Hour ||
		validated.PreviewTTL != 10*time.Minute ||
		validated.InternalReadTTL != 4*time.Minute {

		t.Fatalf("图片配置覆盖值解析不正确：%+v", validated)
	}
}

// TestConfig_ValidatedAIImage_Invalid 覆盖每个数值和时长的零、负数、
// 下界前一单位、上界后一单位以及非法文本。
func TestConfig_ValidatedAIImage_Invalid(t *testing.T) {
	t.Run("整数边界与非法文本", func(t *testing.T) {
		cases := []struct {
			name string

			change func(*Config)

			wantMessage string
		}{
			{
				name: "max_images_zero",
				change: func(config *Config) {
					config.AIImageMaxImagesPerMessage = "0"
				},
				wantMessage: "AI_IMAGE_MAX_IMAGES_PER_MESSAGE must be an integer between 1 and 3",
			},
			{
				name: "max_images_negative",
				change: func(config *Config) {
					config.AIImageMaxImagesPerMessage = "-1"
				},
				wantMessage: "AI_IMAGE_MAX_IMAGES_PER_MESSAGE must be an integer between 1 and 3",
			},
			{
				name: "max_images_above_max",
				change: func(config *Config) {
					config.AIImageMaxImagesPerMessage = "4"
				},
				wantMessage: "AI_IMAGE_MAX_IMAGES_PER_MESSAGE must be an integer between 1 and 3",
			},
			{
				name: "max_images_not_integer",
				change: func(config *Config) {
					config.AIImageMaxImagesPerMessage = "three"
				},
				wantMessage: "AI_IMAGE_MAX_IMAGES_PER_MESSAGE must be an integer between 1 and 3",
			},
			{
				name: "max_file_bytes_zero",
				change: func(config *Config) {
					config.AIImageMaxFileBytes = "0"
				},
				wantMessage: "AI_IMAGE_MAX_FILE_BYTES must be an integer between 1 and 10485760",
			},
			{
				name: "max_file_bytes_negative",
				change: func(config *Config) {
					config.AIImageMaxFileBytes = "-1"
				},
				wantMessage: "AI_IMAGE_MAX_FILE_BYTES must be an integer between 1 and 10485760",
			},
			{
				name: "max_file_bytes_above_max",
				change: func(config *Config) {
					config.AIImageMaxFileBytes = "10485761"
				},
				wantMessage: "AI_IMAGE_MAX_FILE_BYTES must be an integer between 1 and 10485760",
			},
			{
				name: "max_file_bytes_not_integer",
				change: func(config *Config) {
					config.AIImageMaxFileBytes = "10MiB"
				},
				wantMessage: "AI_IMAGE_MAX_FILE_BYTES must be an integer between 1 and 10485760",
			},
			{
				name: "max_width_zero",
				change: func(config *Config) {
					config.AIImageMaxWidth = "0"
				},
				wantMessage: "AI_IMAGE_MAX_WIDTH must be an integer between 1 and 4096",
			},
			{
				name: "max_width_negative",
				change: func(config *Config) {
					config.AIImageMaxWidth = "-1"
				},
				wantMessage: "AI_IMAGE_MAX_WIDTH must be an integer between 1 and 4096",
			},
			{
				name: "max_width_above_max",
				change: func(config *Config) {
					config.AIImageMaxWidth = "4097"
				},
				wantMessage: "AI_IMAGE_MAX_WIDTH must be an integer between 1 and 4096",
			},
			{
				name: "max_height_zero",
				change: func(config *Config) {
					config.AIImageMaxHeight = "0"
				},
				wantMessage: "AI_IMAGE_MAX_HEIGHT must be an integer between 1 and 4096",
			},
			{
				name: "max_height_negative",
				change: func(config *Config) {
					config.AIImageMaxHeight = "-1"
				},
				wantMessage: "AI_IMAGE_MAX_HEIGHT must be an integer between 1 and 4096",
			},
			{
				name: "max_height_above_max",
				change: func(config *Config) {
					config.AIImageMaxHeight = "4097"
				},
				wantMessage: "AI_IMAGE_MAX_HEIGHT must be an integer between 1 and 4096",
			},
			{
				name: "max_pixels_zero",
				change: func(config *Config) {
					config.AIImageMaxPixels = "0"
				},
				wantMessage: "AI_IMAGE_MAX_PIXELS must be an integer between 1 and 16000000",
			},
			{
				name: "max_pixels_negative",
				change: func(config *Config) {
					config.AIImageMaxPixels = "-1"
				},
				wantMessage: "AI_IMAGE_MAX_PIXELS must be an integer between 1 and 16000000",
			},
			{
				name: "max_pixels_above_max",
				change: func(config *Config) {
					config.AIImageMaxPixels = "16000001"
				},
				wantMessage: "AI_IMAGE_MAX_PIXELS must be an integer between 1 and 16000000",
			},
			{
				name: "cleanup_batch_size_zero",
				change: func(config *Config) {
					config.AIImageCleanupBatchSize = "0"
				},
				wantMessage: "AI_IMAGE_CLEANUP_BATCH_SIZE must be an integer between 1 and 1000",
			},
			{
				name: "cleanup_batch_size_negative",
				change: func(config *Config) {
					config.AIImageCleanupBatchSize = "-1"
				},
				wantMessage: "AI_IMAGE_CLEANUP_BATCH_SIZE must be an integer between 1 and 1000",
			},
			{
				name: "cleanup_batch_size_above_max",
				change: func(config *Config) {
					config.AIImageCleanupBatchSize = "1001"
				},
				wantMessage: "AI_IMAGE_CLEANUP_BATCH_SIZE must be an integer between 1 and 1000",
			},
			{
				name: "cleanup_batch_size_not_integer",
				change: func(config *Config) {
					config.AIImageCleanupBatchSize = "many"
				},
				wantMessage: "AI_IMAGE_CLEANUP_BATCH_SIZE must be an integer between 1 and 1000",
			},
		}

		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				config := validAIImageTestConfig()
				testCase.change(config)

				_, err := config.ValidatedAIImage()
				if err == nil ||
					!strings.Contains(err.Error(), testCase.wantMessage) {

					t.Fatalf(
						"预期错误包含 %q，实际为 %v",
						testCase.wantMessage,
						err,
					)
				}
			})
		}
	})

	t.Run("时长边界与非法文本", func(t *testing.T) {
		cases := []struct {
			name string

			change func(*Config)

			wantMessage string
		}{
			{
				name: "unbound_ttl_below_min",
				change: func(config *Config) {
					config.AIImageUnboundTTL = "59m"
				},
				wantMessage: "AI_IMAGE_UNBOUND_TTL must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "unbound_ttl_above_max",
				change: func(config *Config) {
					config.AIImageUnboundTTL = "169h"
				},
				wantMessage: "AI_IMAGE_UNBOUND_TTL must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "unbound_ttl_zero",
				change: func(config *Config) {
					config.AIImageUnboundTTL = "0s"
				},
				wantMessage: "AI_IMAGE_UNBOUND_TTL must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "unbound_ttl_negative",
				change: func(config *Config) {
					config.AIImageUnboundTTL = "-1h"
				},
				wantMessage: "AI_IMAGE_UNBOUND_TTL must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "unbound_ttl_not_duration",
				change: func(config *Config) {
					config.AIImageUnboundTTL = "a day"
				},
				wantMessage: "AI_IMAGE_UNBOUND_TTL must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "bound_ttl_below_min",
				change: func(config *Config) {
					config.AIImageBoundTTL = "23h"
				},
				wantMessage: "AI_IMAGE_BOUND_TTL must be between 24h0m0s and 720h0m0s",
			},
			{
				name: "bound_ttl_above_max",
				change: func(config *Config) {
					config.AIImageBoundTTL = "721h"
				},
				wantMessage: "AI_IMAGE_BOUND_TTL must be between 24h0m0s and 720h0m0s",
			},
			{
				name: "bound_ttl_zero",
				change: func(config *Config) {
					config.AIImageBoundTTL = "0s"
				},
				wantMessage: "AI_IMAGE_BOUND_TTL must be between 24h0m0s and 720h0m0s",
			},
			{
				name: "bound_ttl_negative",
				change: func(config *Config) {
					config.AIImageBoundTTL = "-24h"
				},
				wantMessage: "AI_IMAGE_BOUND_TTL must be between 24h0m0s and 720h0m0s",
			},
			{
				name: "delete_delay_below_min",
				change: func(config *Config) {
					config.AIImageDeleteDelay = "59m"
				},
				wantMessage: "AI_IMAGE_DELETE_DELAY must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "delete_delay_above_max",
				change: func(config *Config) {
					config.AIImageDeleteDelay = "169h"
				},
				wantMessage: "AI_IMAGE_DELETE_DELAY must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "delete_delay_negative",
				change: func(config *Config) {
					config.AIImageDeleteDelay = "-1h"
				},
				wantMessage: "AI_IMAGE_DELETE_DELAY must be between 1h0m0s and 168h0m0s",
			},
			{
				name: "cleanup_interval_below_min",
				change: func(config *Config) {
					config.AIImageCleanupInterval = "59s"
				},
				wantMessage: "AI_IMAGE_CLEANUP_INTERVAL must be between 1m0s and 24h0m0s",
			},
			{
				name: "cleanup_interval_above_max",
				change: func(config *Config) {
					config.AIImageCleanupInterval = "25h"
				},
				wantMessage: "AI_IMAGE_CLEANUP_INTERVAL must be between 1m0s and 24h0m0s",
			},
			{
				name: "cleanup_interval_not_duration",
				change: func(config *Config) {
					config.AIImageCleanupInterval = "soon"
				},
				wantMessage: "AI_IMAGE_CLEANUP_INTERVAL must be between 1m0s and 24h0m0s",
			},
			{
				name: "cleanup_lease_ttl_below_min",
				change: func(config *Config) {
					config.AIImageCleanupLeaseTTL = "29s"
				},
				wantMessage: "AI_IMAGE_CLEANUP_LEASE_TTL must be between 30s and 30m0s",
			},
			{
				name: "cleanup_lease_ttl_above_max",
				change: func(config *Config) {
					config.AIImageCleanupLeaseTTL = "31m"
				},
				wantMessage: "AI_IMAGE_CLEANUP_LEASE_TTL must be between 30s and 30m0s",
			},
			{
				name: "cleanup_lease_ttl_zero",
				change: func(config *Config) {
					config.AIImageCleanupLeaseTTL = "0s"
				},
				wantMessage: "AI_IMAGE_CLEANUP_LEASE_TTL must be between 30s and 30m0s",
			},
			{
				name: "cleanup_retry_base_below_min",
				change: func(config *Config) {
					config.AIImageCleanupRetryBase = "999ms"
				},
				wantMessage: "AI_IMAGE_CLEANUP_RETRY_BASE must be between 1s and 1h0m0s",
			},
			{
				name: "cleanup_retry_base_above_max",
				change: func(config *Config) {
					config.AIImageCleanupRetryBase = "61m"
				},
				wantMessage: "AI_IMAGE_CLEANUP_RETRY_BASE must be between 1s and 1h0m0s",
			},
			{
				name: "cleanup_retry_base_not_duration",
				change: func(config *Config) {
					config.AIImageCleanupRetryBase = "hourly"
				},
				wantMessage: "AI_IMAGE_CLEANUP_RETRY_BASE must be between 1s and 1h0m0s",
			},
			{
				name: "cleanup_retry_max_below_min",
				change: func(config *Config) {
					config.AIImageCleanupRetryMax = "999ms"
				},
				wantMessage: "AI_IMAGE_CLEANUP_RETRY_MAX must be between 1s and 24h0m0s",
			},
			{
				name: "cleanup_retry_max_above_max",
				change: func(config *Config) {
					config.AIImageCleanupRetryMax = "25h"
				},
				wantMessage: "AI_IMAGE_CLEANUP_RETRY_MAX must be between 1s and 24h0m0s",
			},
			{
				name: "cleanup_retry_max_not_duration",
				change: func(config *Config) {
					config.AIImageCleanupRetryMax = "6 hours"
				},
				wantMessage: "AI_IMAGE_CLEANUP_RETRY_MAX must be between 1s and 24h0m0s",
			},
			{
				name: "preview_ttl_below_min",
				change: func(config *Config) {
					config.AIImagePreviewTTL = "59s"
				},
				wantMessage: "AI_IMAGE_PREVIEW_TTL must be between 1m0s and 15m0s",
			},
			{
				name: "preview_ttl_above_max",
				change: func(config *Config) {
					config.AIImagePreviewTTL = "16m"
				},
				wantMessage: "AI_IMAGE_PREVIEW_TTL must be between 1m0s and 15m0s",
			},
			{
				name: "preview_ttl_zero",
				change: func(config *Config) {
					config.AIImagePreviewTTL = "0s"
				},
				wantMessage: "AI_IMAGE_PREVIEW_TTL must be between 1m0s and 15m0s",
			},
			{
				name: "internal_read_ttl_below_min",
				change: func(config *Config) {
					config.AIImageInternalReadTTL = "29s"
				},
				wantMessage: "AI_IMAGE_INTERNAL_READ_TTL must be between 30s and 5m0s",
			},
			{
				name: "internal_read_ttl_above_max",
				change: func(config *Config) {
					config.AIImageInternalReadTTL = "6m"
				},
				wantMessage: "AI_IMAGE_INTERNAL_READ_TTL must be between 30s and 5m0s",
			},
			{
				name: "internal_read_ttl_negative",
				change: func(config *Config) {
					config.AIImageInternalReadTTL = "-1m"
				},
				wantMessage: "AI_IMAGE_INTERNAL_READ_TTL must be between 30s and 5m0s",
			},
		}

		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				config := validAIImageTestConfig()
				testCase.change(config)

				_, err := config.ValidatedAIImage()
				if err == nil ||
					!strings.Contains(err.Error(), testCase.wantMessage) {

					t.Fatalf(
						"预期错误包含 %q，实际为 %v",
						testCase.wantMessage,
						err,
					)
				}
			})
		}
	})
}

// TestConfig_ValidatedAIImage_RejectsRetryMaxBelowBase 覆盖交叉约束：
// 重试上限不得低于重试基数，两者相等是合法下界。
func TestConfig_ValidatedAIImage_RejectsRetryMaxBelowBase(t *testing.T) {
	config := validAIImageTestConfig()
	config.AIImageCleanupRetryBase = "1h"
	config.AIImageCleanupRetryMax = "1m"

	_, err := config.ValidatedAIImage()
	if err == nil ||
		!strings.Contains(
			err.Error(),
			"AI_IMAGE_CLEANUP_RETRY_MAX must not be less than "+
				"AI_IMAGE_CLEANUP_RETRY_BASE",
		) {

		t.Fatalf("预期重试上限低于基数被拒绝，实际为 %v", err)
	}

	config.AIImageCleanupRetryMax = "1h"

	if _, err := config.ValidatedAIImage(); err != nil {
		t.Fatalf("重试上限等于基数必须合法：%v", err)
	}
}

// TestConfig_ValidatedAIImage_ErrorDoesNotLeakSentinels 覆盖配置错误
// 只包含环境变量名和固定原因：不回显原始取值，也不携带端点或凭据。
func TestConfig_ValidatedAIImage_ErrorDoesNotLeakSentinels(t *testing.T) {
	const (
		sentinelEndpoint  = "sentinel-endpoint-3f9a.example:9000"
		sentinelAccessKey = "sentinel-access-8c1d"
		sentinelSecretKey = "sentinel-secret-6e2b"
		sentinelObjectKey = "sentinel-object-key-4a7c/photo.jpg"
	)

	config := validAIImageTestConfig()
	config.ObjectStorageEndpoint = sentinelEndpoint
	config.ObjectStorageAccessKey = sentinelAccessKey
	config.ObjectStorageSecretKey = sentinelSecretKey
	config.AIImageMaxFileBytes = sentinelObjectKey

	if config.AIImageMaxFileBytes != sentinelObjectKey {
		t.Fatal("用例前提不成立：对象键形状的哨兵值未注入待校验字段")
	}

	_, err := config.ValidatedAIImage()
	if err == nil {
		t.Fatal("非法图片配置必须返回错误")
	}

	message := err.Error()
	if !strings.Contains(message, "AI_IMAGE_MAX_FILE_BYTES") {
		t.Fatalf("预期错误指明环境变量名，实际为 %v", err)
	}

	for _, sentinel := range []struct {
		label string
		value string
	}{
		{label: "端点", value: sentinelEndpoint},
		{label: "访问密钥", value: sentinelAccessKey},
		{label: "密钥", value: sentinelSecretKey},
		{label: "对象键", value: sentinelObjectKey},
	} {
		if strings.Contains(message, sentinel.value) {
			t.Fatalf("配置错误不得包含%s哨兵值：%v", sentinel.label, err)
		}
	}

	if strings.Contains(message, "://") {
		t.Fatalf("配置错误不得包含地址信息：%v", err)
	}
}

// TestConfig_ValidatedAIImage_IndependentOfObjectStorage 覆盖图片配置
// 校验不依赖对象存储凭据：存储配置本身非法时图片配置仍必须通过。
func TestConfig_ValidatedAIImage_IndependentOfObjectStorage(t *testing.T) {
	config := &Config{}

	if _, err := config.ValidatedObjectStorage(); err == nil {
		t.Fatal("用例前提不成立：缺少对象存储配置时本应校验失败")
	}

	if _, err := config.ValidatedAIImage(); err != nil {
		t.Fatalf("图片配置校验不得依赖对象存储凭据：%v", err)
	}
}

// TestLoad_AIImageSettings 覆盖 Load 读取全部图片环境变量。
func TestLoad_AIImageSettings(t *testing.T) {
	t.Setenv("AI_IMAGE_MAX_IMAGES_PER_MESSAGE", "2")
	t.Setenv("AI_IMAGE_MAX_FILE_BYTES", "5242880")
	t.Setenv("AI_IMAGE_MAX_WIDTH", "2048")
	t.Setenv("AI_IMAGE_MAX_HEIGHT", "2048")
	t.Setenv("AI_IMAGE_MAX_PIXELS", "4000000")

	t.Setenv("AI_IMAGE_UNBOUND_TTL", "48h")
	t.Setenv("AI_IMAGE_BOUND_TTL", "336h")
	t.Setenv("AI_IMAGE_DELETE_DELAY", "48h")
	t.Setenv("AI_IMAGE_CLEANUP_INTERVAL", "30m")
	t.Setenv("AI_IMAGE_CLEANUP_BATCH_SIZE", "50")
	t.Setenv("AI_IMAGE_CLEANUP_LEASE_TTL", "10m")
	t.Setenv("AI_IMAGE_CLEANUP_RETRY_BASE", "2m")
	t.Setenv("AI_IMAGE_CLEANUP_RETRY_MAX", "12h")
	t.Setenv("AI_IMAGE_PREVIEW_TTL", "10m")
	t.Setenv("AI_IMAGE_INTERNAL_READ_TTL", "4m")

	validated, err := Load().ValidatedAIImage()
	if err != nil {
		t.Fatal(err)
	}

	if validated.MaxImagesPerMessage != 2 ||
		validated.MaxFileBytes != 5242880 ||
		validated.MaxWidth != 2048 ||
		validated.MaxHeight != 2048 ||
		validated.MaxPixels != 4000000 ||
		validated.UnboundTTL != 48*time.Hour ||
		validated.BoundTTL != 336*time.Hour ||
		validated.DeleteDelay != 48*time.Hour ||
		validated.CleanupInterval != 30*time.Minute ||
		validated.CleanupBatchSize != 50 ||
		validated.CleanupLeaseTTL != 10*time.Minute ||
		validated.CleanupRetryBase != 2*time.Minute ||
		validated.CleanupRetryMax != 12*time.Hour ||
		validated.PreviewTTL != 10*time.Minute ||
		validated.InternalReadTTL != 4*time.Minute {

		t.Fatalf("AI 图片环境配置加载不正确：%+v", validated)
	}
}

// TestLoad_AIImageDefaults 覆盖全部图片环境变量为空时落到默认值。
func TestLoad_AIImageDefaults(t *testing.T) {
	for _, key := range []string{
		"AI_IMAGE_MAX_IMAGES_PER_MESSAGE",
		"AI_IMAGE_MAX_FILE_BYTES",
		"AI_IMAGE_MAX_WIDTH",
		"AI_IMAGE_MAX_HEIGHT",
		"AI_IMAGE_MAX_PIXELS",
		"AI_IMAGE_UNBOUND_TTL",
		"AI_IMAGE_BOUND_TTL",
		"AI_IMAGE_DELETE_DELAY",
		"AI_IMAGE_CLEANUP_INTERVAL",
		"AI_IMAGE_CLEANUP_BATCH_SIZE",
		"AI_IMAGE_CLEANUP_LEASE_TTL",
		"AI_IMAGE_CLEANUP_RETRY_BASE",
		"AI_IMAGE_CLEANUP_RETRY_MAX",
		"AI_IMAGE_PREVIEW_TTL",
		"AI_IMAGE_INTERNAL_READ_TTL",
	} {
		t.Setenv(key, "")
	}

	validated, err := Load().ValidatedAIImage()
	if err != nil {
		t.Fatal(err)
	}

	if validated.MaxImagesPerMessage != aiImageDatabaseMaxImagesPerMessage ||
		validated.MaxFileBytes != aiImageDatabaseMaxFileBytes ||
		validated.MaxWidth != aiImageDatabaseMaxWidth ||
		validated.MaxHeight != aiImageDatabaseMaxHeight ||
		validated.MaxPixels != aiImageDatabaseMaxPixels ||
		validated.UnboundTTL != 24*time.Hour ||
		validated.BoundTTL != 168*time.Hour ||
		validated.DeleteDelay != 24*time.Hour ||
		validated.CleanupInterval != 15*time.Minute ||
		validated.CleanupBatchSize != 100 ||
		validated.CleanupLeaseTTL != 5*time.Minute ||
		validated.CleanupRetryBase != time.Minute ||
		validated.CleanupRetryMax != 6*time.Hour ||
		validated.PreviewTTL != 5*time.Minute ||
		validated.InternalReadTTL != 2*time.Minute {

		t.Fatalf("AI 图片环境配置默认值不正确：%+v", validated)
	}
}

// TestAIImageDatabaseCapsMatchMigration 把 Go 侧的数据硬上限钉在任务 1 迁移的
// CHECK 约束文本上：任何一侧单独改动都会让本测试失败，避免只靠注释声称一致。
func TestAIImageDatabaseCapsMatchMigration(t *testing.T) {
	const migrationPath = "../../migrations/20260926000000_create_ai_images.sql"

	content, err := os.ReadFile(migrationPath)
	if err != nil {
		t.Fatalf("必须能读取任务 1 迁移以核对硬上限：%v", err)
	}

	migration := string(content)

	cases := []struct {
		constraint string

		fragment string
	}{
		{
			constraint: "ai_images_size_bytes_check",
			fragment: fmt.Sprintf(
				"CHECK (size_bytes BETWEEN 1 AND %d)",
				aiImageDatabaseMaxFileBytes,
			),
		},
		{
			constraint: "ai_images_width_check",
			fragment: fmt.Sprintf(
				"CHECK (width BETWEEN 1 AND %d)",
				aiImageDatabaseMaxWidth,
			),
		},
		{
			constraint: "ai_images_height_check",
			fragment: fmt.Sprintf(
				"CHECK (height BETWEEN 1 AND %d)",
				aiImageDatabaseMaxHeight,
			),
		},
		{
			constraint: "ai_images_pixel_count_check",
			fragment: fmt.Sprintf(
				"CHECK (width::bigint * height::bigint <= %d)",
				aiImageDatabaseMaxPixels,
			),
		},
		{
			constraint: "message_images_ordinal_check",
			fragment: fmt.Sprintf(
				"CHECK (ordinal BETWEEN 1 AND %d)",
				aiImageDatabaseMaxImagesPerMessage,
			),
		},
	}

	for _, testCase := range cases {
		marker := "CONSTRAINT " + testCase.constraint

		start := strings.Index(migration, marker)
		if start < 0 {
			t.Fatalf("迁移中找不到约束 %s", testCase.constraint)
		}

		block := migration[start:]
		if end := strings.Index(block[len(marker):], "CONSTRAINT "); end >= 0 {
			block = block[:len(marker)+end]
		}

		if !strings.Contains(block, testCase.fragment) {
			t.Fatalf(
				"约束 %s 与 Go 常量不一致：约束块中没有 %q",
				testCase.constraint,
				testCase.fragment,
			)
		}
	}
}

// TestAIImageEnvTemplatesAreValid 保证两份环境变量模板里的 AI 图片取值本身
// 能通过启动校验：直接复制模板的用户不应因为模板越界而启动失败。
func TestAIImageEnvTemplatesAreValid(
	t *testing.T,
) {
	const aiImageVariableCount = 15

	templates := []struct {
		name string

		path string
	}{
		{name: "env_example", path: "../../.env.example"},
		{
			name: "env_test_example",
			path: "../../.env.test.example",
		},
	}

	for _, template := range templates {
		t.Run(template.name, func(t *testing.T) {
			content, err := os.ReadFile(template.path)
			if err != nil {
				t.Fatalf("必须能读取环境变量模板：%v", err)
			}

			applied := 0
			for _, line := range strings.Split(string(content), "\n") {
				name, value, found := strings.Cut(
					strings.TrimSpace(line),
					"=",
				)
				if !found || !strings.HasPrefix(name, "AI_IMAGE_") {
					continue
				}

				t.Setenv(name, value)
				applied++
			}

			if applied != aiImageVariableCount {
				t.Fatalf(
					"模板必须列出全部 %d 个 AI 图片变量，实际为 %d",
					aiImageVariableCount,
					applied,
				)
			}

			if _, err := Load().ValidatedAIImage(); err != nil {
				t.Fatalf("模板取值必须能通过启动校验：%v", err)
			}
		})
	}
}
