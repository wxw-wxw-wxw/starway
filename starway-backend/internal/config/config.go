package config

import (
	"fmt"       // 构造不包含密钥值的配置错误。
	"net/netip" // 解析受信任反向代理网段。
	"net/url"   // 解析并限制 Python Runtime 地址。
	"os"        // 读取进程环境变量。
	"sort"      // 排序受信网段，让判定顺序确定。
	"strconv"   // 解析对象存储和孤儿清理的布尔开关。
	"strings"   // 清理并校验对象存储配置文本。
	"time"      // 解析和限制下载有效期、清理间隔与宽限期。

	"github.com/google/uuid"   // 严格解析双路径测试账号 UUID。
	"github.com/joho/godotenv" // 在本地开发时加载可选 .env 文件。
)

const (
	// AuthCookieModeProduction 使用 __Host- 前缀与 Secure Cookie，且来源必须是 HTTPS。
	AuthCookieModeProduction = "production"

	// AuthCookieModeLocal 只用于本地开发：来源必须是 http://localhost 或
	// http://127.0.0.1，并使用不带 __Host- 前缀、Secure=false 的本地 Cookie。
	AuthCookieModeLocal = "local"
)

const (
	defaultAgentRuntimeConnectTimeout = 3 * time.Second

	defaultAgentRuntimeResponseHeaderTimeout = 5 * time.Second

	defaultAgentRuntimeNoEventTimeout = 30 * time.Second

	defaultAgentRuntimeMainTotalTimeout = 9 * time.Minute

	defaultAgentRuntimeSideTotalTimeout = 3 * time.Minute

	// 复习出题与评价各自是一次非流式结构化生成，冻结文档第 22 节给出的
	// 单次预算就是 120 秒：出题和评价是两次独立运行，不共享这 120 秒。
	defaultAgentRuntimeReviewGenerationTimeout = 120 * time.Second

	defaultAgentRuntimeReviewEvaluationTimeout = 120 * time.Second

	defaultAgentRuntimeCleanupTimeout = 3 * time.Second

	defaultAgentRuntimePendingStartTTL = 2 * time.Minute

	defaultAgentRuntimeHealthCheckInterval = 30 * time.Second

	defaultAgentRuntimeHealthCheckTimeout = 5 * time.Second

	defaultAgentRuntimeMaxRequestBytes int64 = 256 * 1024

	defaultAgentRuntimeMaxEventBytes int64 = 512 * 1024

	// 复习后台任务的两组配置：过期回收和向量补齐。
	//
	// 过期判定必须明显长于一次出题或评价的总超时：运行进行中不会刷新
	// updated_at，回收窗口比 120 秒总超时还短就会把正常运行的复习判死。
	defaultReviewRunStaleTTL = 5 * time.Minute

	minReviewRunStaleTTL = 3 * time.Minute

	maxReviewRunStaleTTL = time.Hour

	defaultReviewCleanupInterval = time.Minute

	minReviewCleanupInterval = 10 * time.Second

	maxReviewCleanupInterval = 24 * time.Hour

	defaultReviewCleanupBatchSize = 100

	maxReviewCleanupBatchSize = 1000

	defaultReviewEmbeddingScanInterval = 30 * time.Second

	minReviewEmbeddingScanInterval = 10 * time.Second

	maxReviewEmbeddingScanInterval = 24 * time.Hour

	defaultReviewEmbeddingBatchSize = 10

	maxReviewEmbeddingBatchSize = 100

	minObjectStorageDownloadTTL = time.Minute

	maxObjectStorageDownloadTTL = 15 * time.Minute

	minObjectStorageOrphanCleanupInterval = 5 * time.Minute

	minObjectStorageOrphanGracePeriod = 24 * time.Hour

	// AI 图片输入的数据上限必须与任务 1 迁移写入的列级硬上限取同一数值，
	// 否则配置层允许的值会在写库时被 CHECK 约束拒绝：服务启动成功，运行到
	// 持久化阶段才失败，属于跨层约束不一致。
	//
	// 对应约束：ai_images_size_bytes_check、ai_images_width_check、
	// ai_images_height_check、ai_images_pixel_count_check、
	// message_images_ordinal_check。
	aiImageDatabaseMaxImagesPerMessage = 3

	aiImageDatabaseMaxFileBytes int64 = 10485760

	aiImageDatabaseMaxWidth = 4096

	aiImageDatabaseMaxHeight = 4096

	aiImageDatabaseMaxPixels int64 = 16000000

	defaultAIImageMaxImagesPerMessage = aiImageDatabaseMaxImagesPerMessage

	defaultAIImageMaxFileBytes = aiImageDatabaseMaxFileBytes

	defaultAIImageMaxWidth = aiImageDatabaseMaxWidth

	defaultAIImageMaxHeight = aiImageDatabaseMaxHeight

	defaultAIImageMaxPixels = aiImageDatabaseMaxPixels

	// 从未绑定与已绑定图片的保留期限：未绑定 24 小时后进入删除，
	// 已绑定从最近一次有效使用起保留 7 天。
	defaultAIImageUnboundTTL = 24 * time.Hour

	minAIImageUnboundTTL = time.Hour

	maxAIImageUnboundTTL = 168 * time.Hour

	defaultAIImageBoundTTL = 168 * time.Hour

	minAIImageBoundTTL = 24 * time.Hour

	maxAIImageBoundTTL = 720 * time.Hour

	defaultAIImageDeleteDelay = 24 * time.Hour

	minAIImageDeleteDelay = time.Hour

	maxAIImageDeleteDelay = 168 * time.Hour

	defaultAIImageCleanupInterval = 15 * time.Minute

	minAIImageCleanupInterval = time.Minute

	maxAIImageCleanupInterval = 24 * time.Hour

	defaultAIImageCleanupBatchSize = 100

	maxAIImageCleanupBatchSize = 1000

	defaultAIImageCleanupLeaseTTL = 5 * time.Minute

	minAIImageCleanupLeaseTTL = 30 * time.Second

	maxAIImageCleanupLeaseTTL = 30 * time.Minute

	defaultAIImageCleanupRetryBase = time.Minute

	minAIImageCleanupRetryBase = time.Second

	maxAIImageCleanupRetryBase = time.Hour

	defaultAIImageCleanupRetryMax = 6 * time.Hour

	maxAIImageCleanupRetryMax = 24 * time.Hour

	defaultAIImagePreviewTTL = 5 * time.Minute

	minAIImagePreviewTTL = time.Minute

	maxAIImagePreviewTTL = 15 * time.Minute

	defaultAIImageInternalReadTTL = 2 * time.Minute

	minAIImageInternalReadTTL = 30 * time.Second

	maxAIImageInternalReadTTL = 5 * time.Minute

	defaultMemoryEmbeddingModel = "text-embedding-v4"

	defaultMemoryEmbeddingDimensions = 1024

	defaultMemoryEmbeddingTimeout = 20 * time.Second

	defaultMemoryEmbeddingBatchSize = 10

	defaultMemoryEmbeddingMaxInputTokens = 8192

	defaultMemoryMainContextWindowTokens = 1_048_576

	defaultMemoryMainContextSoftLimitTokens = 14_000

	defaultMemoryMainContextHardLimitTokens = 18_000

	defaultMemoryMainOutputReserveTokens = 6_000

	defaultMemoryMainRecentTurnLimit = 5

	defaultMemoryMainRecentHistorySoftTokens = 4_000

	defaultMemoryMainRecentHistoryHardTokens = 5_000

	defaultMemorySideContextWindowTokens = 1_048_576

	defaultMemorySideContextSoftLimitTokens = 6_000

	defaultMemorySideContextHardLimitTokens = 8_000

	defaultMemorySideOutputReserveTokens = 3_000

	defaultMemorySideRecentTurnLimit = 5

	defaultMemoryOverviewSummaryTargetTokens = 900

	defaultMemoryOverviewSummaryMaxTokens = 1200

	defaultMemorySegmentSummaryTargetTokens = 450

	defaultMemorySegmentSummaryMaxTokens = 600

	defaultMemorySegmentSourceMaxTokens = 12_000

	defaultMemorySegmentMaxTurns = 10

	defaultMemorySegmentCheckEveryTurns = 5

	defaultRedisConnectTimeout = 250 * time.Millisecond

	defaultRedisReadTimeout = 500 * time.Millisecond

	// defaultAuthCookieMode 是生产默认值：缺少配置时按最严格的一档运行，
	// 想用明文 HTTP 必须显式声明 local。
	defaultAuthCookieMode = AuthCookieModeProduction

	defaultAuthRefreshConcurrencyWindow = 5 * time.Second

	// 限流默认值来自 G8 冻结文档的第七组额度：七组正常额度可被环境变量覆盖，
	// 四组降级额度只在代码里定义，不开放环境变量（见下面的 degradedRateLimit 常量）。
	defaultRateLimitNamespace = "starway:ratelimit:v1"

	defaultRateLimitLocalMaxEntries = 10_000

	defaultRateLimitLoginPrincipalCapacity = 5

	defaultRateLimitLoginPrincipalRefillEvery = 2 * time.Minute

	defaultRateLimitLoginIPCapacity = 30

	defaultRateLimitLoginIPRefillEvery = 2 * time.Second

	defaultRateLimitRegisterIPCapacity = 30

	defaultRateLimitRegisterIPRefillEvery = time.Minute

	defaultRateLimitRefreshSessionCapacity = 3

	defaultRateLimitRefreshSessionRefillEvery = time.Minute

	defaultRateLimitRefreshIPCapacity = 60

	defaultRateLimitRefreshIPRefillEvery = time.Second

	defaultRateLimitAIUserCapacity = 3

	defaultRateLimitAIUserRefillEvery = time.Minute

	defaultRateLimitAIGlobalCapacity = 12

	defaultRateLimitAIGlobalRefillEvery = 5 * time.Second

	// 降级额度是经过审查的安全默认值：Redis 不可用时必须比正常额度更严格。
	// 它们与 internal/ratelimit 的 Bucket.Degraded 一一对应，且不覆盖三个跨实例
	// 总量作用域（登录 IP 总量、刷新 IP 总量、AI 全平台），因为进程内无法诚实保证。
	degradedRateLimitLoginPrincipalCapacity = 2

	degradedRateLimitLoginPrincipalRefillEvery = 5 * time.Minute

	degradedRateLimitRegisterIPCapacity = 5

	degradedRateLimitRegisterIPRefillEvery = 10 * time.Minute

	degradedRateLimitRefreshSessionCapacity = 2

	degradedRateLimitRefreshSessionRefillEvery = 5 * time.Minute

	degradedRateLimitAIUserCapacity = 1

	degradedRateLimitAIUserRefillEvery = 5 * time.Minute

	// 限流配置的合法区间，与 internal/ratelimit 的策略校验保持一致：容量、恢复
	// 周期和"从空恢复到满"的总时长都要有上限，既保证 Lua 数值计算精确，也避免
	// 出现没有意义的限流参数。
	minRateLimitCapacity = int64(1)

	maxRateLimitCapacity = int64(1_000_000)

	minRateLimitRefillEvery = time.Millisecond

	maxRateLimitRefillEvery = 24 * time.Hour

	maxRateLimitFullRefill = 30 * 24 * time.Hour

	minRateLimitLocalMaxEntries = 64

	maxRateLimitLocalMaxEntries = 1_000_000

	maxRateLimitNamespaceLength = 64

	defaultMemoryProfileCacheTTL = 45 * time.Minute

	defaultMemoryPinCacheTTL = 45 * time.Minute

	defaultMemoryOverviewCacheTTL = 30 * time.Minute

	defaultMemoryMainRecentCacheTTL = 20 * time.Minute

	defaultMemorySideRecentCacheTTL = 20 * time.Minute
)

// ObjectStorageConfig 表示已经解析和校验的对象存储配置。
type ObjectStorageConfig struct {
	Endpoint string

	PublicEndpoint string

	AccessKey string

	SecretKey string

	Bucket string

	Region string

	UseSSL bool

	PublicUseSSL bool

	DownloadTTL time.Duration

	OrphanCleanupEnabled bool

	OrphanCleanupInterval time.Duration

	OrphanGracePeriod time.Duration
}

// AIImageConfig 表示已经解析和校验的 AI 图片输入配置。
//
// 它与 ObjectStorageConfig 分离：图片业务参数属于图片功能自己的生命周期，
// 混进对象存储配置会让两种功能的默认值和边界互相牵连。
type AIImageConfig struct {
	MaxImagesPerMessage int

	MaxFileBytes int64

	MaxWidth int

	MaxHeight int

	MaxPixels int64

	UnboundTTL time.Duration

	BoundTTL time.Duration

	DeleteDelay time.Duration

	CleanupInterval time.Duration

	CleanupBatchSize int

	CleanupLeaseTTL time.Duration

	CleanupRetryBase time.Duration

	CleanupRetryMax time.Duration

	PreviewTTL time.Duration

	InternalReadTTL time.Duration
}

// AgentRuntimeConfig 表示已经解析和校验的 Python Runtime 配置。
type AgentRuntimeConfig struct {
	Enabled bool

	BaseURL string

	SharedSecret string

	ConnectTimeout time.Duration

	ResponseHeaderTimeout time.Duration

	NoEventTimeout time.Duration

	MainTotalTimeout time.Duration

	SideTotalTimeout time.Duration

	// ReviewGenerationTimeout 与 ReviewEvaluationTimeout 是复习两次运行的
	// 独立总超时：出题和评价各自计时，一次运行超时不影响另一次。
	ReviewGenerationTimeout time.Duration

	ReviewEvaluationTimeout time.Duration

	CleanupTimeout time.Duration

	PendingStartTTL time.Duration

	HealthCheckInterval time.Duration

	HealthCheckTimeout time.Duration

	MaxRequestBytes int64

	MaxEventBytes int64
}

// DualPathConfig keeps allowlist admission by default; AllUsers is an explicit rollout.
type DualPathConfig struct {
	Enabled     bool
	AllUsers    bool
	TestUserIDs map[uuid.UUID]struct{}
}

// ContextTokenBudgetConfig 描述一个运行模式的上下文预算。
type ContextTokenBudgetConfig struct {
	ModelContextWindowTokens int

	SoftLimitTokens int

	HardLimitTokens int

	OutputReserveTokens int
}

// MainContextMemoryConfig 描述主线历史窗口和上下文预算。
type MainContextMemoryConfig struct {
	ContextTokenBudgetConfig

	RecentTurnLimit int

	RecentHistorySoftLimitTokens int

	RecentHistoryHardLimitTokens int
}

// SideContextMemoryConfig 描述旁路历史窗口和上下文预算。
type SideContextMemoryConfig struct {
	ContextTokenBudgetConfig

	RecentTurnLimit int
}

// ContextSummaryConfig 描述总览和分段摘要的长度边界。
type ContextSummaryConfig struct {
	OverviewTargetTokens int

	OverviewMaxTokens int

	SegmentTargetTokens int

	SegmentMaxTokens int

	SegmentSourceMaxTokens int

	SegmentMaxTurns int

	SegmentCheckEveryTurns int
}

// MemoryConfig 保存已经校验的 G7 上下文和记忆参数。
type MemoryConfig struct {
	RedisEnabled bool

	RedisURL string // 可能包含凭据，禁止将该值写入日志。

	RedisConnectTimeout time.Duration

	RedisReadTimeout time.Duration

	EmbeddingModel string

	EmbeddingDimensions int

	EmbeddingTimeout time.Duration

	EmbeddingBatchSize int

	EmbeddingMaxInputTokens int

	MainContext MainContextMemoryConfig

	SideContext SideContextMemoryConfig

	Summary ContextSummaryConfig

	ProfileCacheTTL time.Duration

	PinCacheTTL time.Duration

	OverviewCacheTTL time.Duration

	MainRecentCacheTTL time.Duration

	SideRecentCacheTTL time.Duration
}

// ReviewConfig 保存复习后台任务的扫描与批量参数。
//
// 它只管复习自己的后台节奏：出题和评价的 120 秒总超时属于 Agent Runtime 配置，
// 这里不复制第二份。清理与向量补齐都是"扫描数据库、修正状态"的任务，不需要
// Runtime 客户端，因此 Agent Runtime 停用时这两个任务照常运行。
type ReviewConfig struct {
	// RunStaleTTL 是活跃复习运行多久没有更新就被判定为卡死。
	RunStaleTTL time.Duration

	// CleanupInterval 是过期回收的扫描间隔。
	CleanupInterval time.Duration

	// CleanupBatchSize 是单次回收的最大运行数。
	CleanupBatchSize int

	// EmbeddingScanInterval 是复习学习事件向量补齐的扫描间隔。
	EmbeddingScanInterval time.Duration

	// EmbeddingBatchSize 是单次扫描领取的最大向量任务数。
	EmbeddingBatchSize int
}

// RedisConfig 保存独立校验后的可选 Redis 连接参数。
type RedisConfig struct {
	Enabled bool

	URL string // 可能包含凭据，禁止将该值写入日志。

	ConnectTimeout time.Duration

	ReadTimeout time.Duration
}

// AuthSessionConfig 保存已经解析和校验的认证会话配置。
//
// PublicOrigin 是唯一允许的请求来源（纯 origin）。生产部署必须让前端与 API 使用
// 同一主机名：CSRF Cookie 不带 Domain、只属于设置它的主机，前端脚本只有与 API
// 同主机的页面才读得到它，也就才有可能把值填进 CSRF 请求头。
type AuthSessionConfig struct {
	PublicOrigin string

	CookieMode string

	RefreshConcurrencyWindow time.Duration
}

// UsesProductionCookies 报告当前模式是否使用生产 Cookie 名称与安全属性。
func (c AuthSessionConfig) UsesProductionCookies() bool {
	return c.CookieMode == AuthCookieModeProduction
}

// RateLimitPolicy 是校验后的单桶策略：容量与"恢复 1 个额度所需时间"。
//
// 成本由调用点决定，这里不保存：同一作用域在正常与降级模式下成本相同，而容量和
// 恢复速度才是需要集中配置、避免散落魔法数字的部分。
type RateLimitPolicy struct {
	Capacity int64

	RefillEvery time.Duration
}

// RateLimitConfig 保存已经解析和校验的限流配置。
//
// 前七组是 Redis 正常额度，可被环境变量覆盖；后四组是 Redis 不可用时的进程内收紧
// 额度，只由代码里的安全默认值给出。三个跨实例总量作用域（登录 IP 总量、刷新 IP
// 总量、AI 全平台）没有降级策略：进程内无法诚实地保证全局额度。
type RateLimitConfig struct {
	Namespace string

	LocalMaxEntries int

	LoginPrincipal RateLimitPolicy

	LoginIP RateLimitPolicy

	RegisterIP RateLimitPolicy

	RefreshSession RateLimitPolicy

	RefreshIP RateLimitPolicy

	AIUser RateLimitPolicy

	AIGlobal RateLimitPolicy

	DegradedLoginPrincipal RateLimitPolicy

	DegradedRegisterIP RateLimitPolicy

	DegradedRefreshSession RateLimitPolicy

	DegradedAIUser RateLimitPolicy
}

type Config struct {
	AppPort string

	DatabaseURL string

	RedisURL string

	RedisConnectTimeout string

	RedisReadTimeout string

	// TrustedProxyCIDRs 是受信任反向代理网段的原始配置（逗号分隔），空值表示不
	// 信任任何代理；解析与校验见 ValidatedTrustedProxyCIDRs。
	TrustedProxyCIDRs string

	MemoryEmbeddingModel string

	MemoryEmbeddingDimensions string

	MemoryEmbeddingTimeout string

	MemoryEmbeddingBatchSize string

	MemoryEmbeddingMaxInputTokens string

	MemoryMainContextWindowTokens string

	MemoryMainContextSoftLimitTokens string

	MemoryMainContextHardLimitTokens string

	MemoryMainOutputReserveTokens string

	MemoryMainRecentTurnLimit string

	MemoryMainRecentHistorySoftLimitTokens string

	MemoryMainRecentHistoryHardLimitTokens string

	MemorySideContextWindowTokens string

	MemorySideContextSoftLimitTokens string

	MemorySideContextHardLimitTokens string

	MemorySideOutputReserveTokens string

	MemorySideRecentTurnLimit string

	MemoryOverviewSummaryTargetTokens string

	MemoryOverviewSummaryMaxTokens string

	MemorySegmentSummaryTargetTokens string

	MemorySegmentSummaryMaxTokens string

	MemorySegmentSourceMaxTokens string

	MemorySegmentMaxTurns string

	MemorySegmentCheckEveryTurns string

	MemoryProfileCacheTTL string

	MemoryPinCacheTTL string

	MemoryOverviewCacheTTL string

	MemoryMainRecentCacheTTL string

	MemorySideRecentCacheTTL string

	JWTSecret string

	JWTAccessTokenTTL string

	AuthPublicOrigin string

	AuthCookieMode string

	AuthRefreshConcurrencyWindow string

	RateLimitNamespace string

	RateLimitLocalMaxEntries string

	RateLimitLoginPrincipalCapacity string

	RateLimitLoginPrincipalRefillEvery string

	RateLimitLoginIPCapacity string

	RateLimitLoginIPRefillEvery string

	RateLimitRegisterIPCapacity string

	RateLimitRegisterIPRefillEvery string

	RateLimitRefreshSessionCapacity string

	RateLimitRefreshSessionRefillEvery string

	RateLimitRefreshIPCapacity string

	RateLimitRefreshIPRefillEvery string

	RateLimitAIUserCapacity string

	RateLimitAIUserRefillEvery string

	RateLimitAIGlobalCapacity string

	RateLimitAIGlobalRefillEvery string

	AgentRuntimeBaseURL string

	AgentRuntimeSharedSecret string

	AgentRuntimeConnectTimeout string

	AgentRuntimeResponseHeaderTimeout string

	AgentRuntimeNoEventTimeout string

	AgentRuntimeMainTotalTimeout string

	AgentRuntimeSideTotalTimeout string

	AgentRuntimeReviewGenerationTimeout string

	AgentRuntimeReviewEvaluationTimeout string

	AgentRuntimeCleanupTimeout string

	AgentRuntimePendingStartTTL string

	AgentRuntimeHealthCheckInterval string

	AgentRuntimeHealthCheckTimeout string

	AgentRuntimeMaxRequestBytes string

	AgentRuntimeMaxEventBytes string

	// DualPathEnabled is parsed strictly: empty/false disables the new path,
	// malformed values make only dual-path unavailable (legacy remains usable).
	DualPathEnabled string

	// MainDualPathAllUsers explicitly admits all authenticated accounts, including new ones.
	MainDualPathAllUsers string

	// MainDualPathTestUserIDs is a comma-separated canonical UUID allowlist.
	MainDualPathTestUserIDs string

	ReviewRunStaleTTL string

	ReviewCleanupInterval string

	ReviewCleanupBatchSize string

	ReviewEmbeddingScanInterval string

	ReviewEmbeddingBatchSize string

	ObjectStorageEndpoint string

	ObjectStoragePublicEndpoint string

	ObjectStorageAccessKey string

	ObjectStorageSecretKey string

	ObjectStorageBucket string

	ObjectStorageRegion string

	ObjectStorageUseSSL string

	ObjectStoragePublicUseSSL string

	ObjectStorageDownloadTTL string

	ObjectStorageOrphanCleanupEnabled string

	ObjectStorageOrphanCleanupInterval string

	ObjectStorageOrphanGracePeriod string

	AIImageMaxImagesPerMessage string

	AIImageMaxFileBytes string

	AIImageMaxWidth string

	AIImageMaxHeight string

	AIImageMaxPixels string

	AIImageUnboundTTL string

	AIImageBoundTTL string

	AIImageDeleteDelay string

	AIImageCleanupInterval string

	AIImageCleanupBatchSize string

	AIImageCleanupLeaseTTL string

	AIImageCleanupRetryBase string

	AIImageCleanupRetryMax string

	AIImagePreviewTTL string

	AIImageInternalReadTTL string
}

func Load() *Config {

	// 加载 .env 文件
	// 如果不存在也不会阻止程序启动
	_ = godotenv.Load()

	return &Config{

		AppPort: getEnv(
			"APP_PORT",
			"8080",
		),

		DatabaseURL: getEnv(
			"DATABASE_URL",
			"",
		),

		RedisURL: getEnv(
			"REDIS_URL",
			"",
		),

		RedisConnectTimeout: getEnv(
			"REDIS_CONNECT_TIMEOUT",
			"250ms",
		),

		RedisReadTimeout: getEnv(
			"REDIS_READ_TIMEOUT",
			"500ms",
		),

		TrustedProxyCIDRs: getEnv(
			"TRUSTED_PROXY_CIDRS",
			"",
		),

		MemoryEmbeddingModel: getEnv(
			"MEMORY_EMBEDDING_MODEL",
			defaultMemoryEmbeddingModel,
		),

		MemoryEmbeddingDimensions: getEnv(
			"MEMORY_EMBEDDING_DIMENSIONS",
			"1024",
		),

		MemoryEmbeddingTimeout: getEnv(
			"MEMORY_EMBEDDING_TIMEOUT",
			"20s",
		),

		MemoryEmbeddingBatchSize: getEnv(
			"MEMORY_EMBEDDING_BATCH_SIZE",
			"10",
		),

		MemoryEmbeddingMaxInputTokens: getEnv(
			"MEMORY_EMBEDDING_MAX_INPUT_TOKENS",
			"8192",
		),

		MemoryMainContextWindowTokens: getEnv(
			"MEMORY_MAIN_CONTEXT_WINDOW_TOKENS",
			"1048576",
		),

		MemoryMainContextSoftLimitTokens: getEnv(
			"MEMORY_MAIN_CONTEXT_SOFT_LIMIT_TOKENS",
			"14000",
		),

		MemoryMainContextHardLimitTokens: getEnv(
			"MEMORY_MAIN_CONTEXT_HARD_LIMIT_TOKENS",
			"18000",
		),

		MemoryMainOutputReserveTokens: getEnv(
			"MEMORY_MAIN_OUTPUT_RESERVE_TOKENS",
			"6000",
		),

		MemoryMainRecentTurnLimit: getEnv(
			"MEMORY_MAIN_RECENT_TURN_LIMIT",
			"5",
		),

		MemoryMainRecentHistorySoftLimitTokens: getEnv(
			"MEMORY_MAIN_RECENT_HISTORY_SOFT_LIMIT_TOKENS",
			"4000",
		),

		MemoryMainRecentHistoryHardLimitTokens: getEnv(
			"MEMORY_MAIN_RECENT_HISTORY_HARD_LIMIT_TOKENS",
			"5000",
		),

		MemorySideContextWindowTokens: getEnv(
			"MEMORY_SIDE_CONTEXT_WINDOW_TOKENS",
			"1048576",
		),

		MemorySideContextSoftLimitTokens: getEnv(
			"MEMORY_SIDE_CONTEXT_SOFT_LIMIT_TOKENS",
			"6000",
		),

		MemorySideContextHardLimitTokens: getEnv(
			"MEMORY_SIDE_CONTEXT_HARD_LIMIT_TOKENS",
			"8000",
		),

		MemorySideOutputReserveTokens: getEnv(
			"MEMORY_SIDE_OUTPUT_RESERVE_TOKENS",
			"3000",
		),

		MemorySideRecentTurnLimit: getEnv(
			"MEMORY_SIDE_RECENT_TURN_LIMIT",
			"5",
		),

		MemoryOverviewSummaryTargetTokens: getEnv(
			"MEMORY_OVERVIEW_SUMMARY_TARGET_TOKENS",
			"900",
		),

		MemoryOverviewSummaryMaxTokens: getEnv(
			"MEMORY_OVERVIEW_SUMMARY_MAX_TOKENS",
			"1200",
		),

		MemorySegmentSummaryTargetTokens: getEnv(
			"MEMORY_SEGMENT_SUMMARY_TARGET_TOKENS",
			"450",
		),

		MemorySegmentSummaryMaxTokens: getEnv(
			"MEMORY_SEGMENT_SUMMARY_MAX_TOKENS",
			"600",
		),

		MemorySegmentSourceMaxTokens: getEnv(
			"MEMORY_SEGMENT_SOURCE_MAX_TOKENS",
			"12000",
		),

		MemorySegmentMaxTurns: getEnv(
			"MEMORY_SEGMENT_MAX_TURNS",
			"10",
		),

		MemorySegmentCheckEveryTurns: getEnv(
			"MEMORY_SEGMENT_CHECK_EVERY_TURNS",
			"5",
		),

		MemoryProfileCacheTTL: getEnv(
			"MEMORY_PROFILE_CACHE_TTL",
			"45m",
		),

		MemoryPinCacheTTL: getEnv(
			"MEMORY_PIN_CACHE_TTL",
			"45m",
		),

		MemoryOverviewCacheTTL: getEnv(
			"MEMORY_OVERVIEW_CACHE_TTL",
			"30m",
		),

		MemoryMainRecentCacheTTL: getEnv(
			"MEMORY_MAIN_RECENT_CACHE_TTL",
			"20m",
		),

		MemorySideRecentCacheTTL: getEnv(
			"MEMORY_SIDE_RECENT_CACHE_TTL",
			"20m",
		),

		JWTSecret: getEnv(
			"JWT_SECRET",
			"",
		),

		JWTAccessTokenTTL: getEnv(
			"JWT_ACCESS_TOKEN_TTL",
			"15m",
		),

		AuthPublicOrigin: getEnv(
			"AUTH_PUBLIC_ORIGIN",
			"",
		),

		AuthCookieMode: getEnv(
			"AUTH_COOKIE_MODE",
			defaultAuthCookieMode,
		),

		AuthRefreshConcurrencyWindow: getEnv(
			"AUTH_REFRESH_CONCURRENCY_WINDOW",
			defaultAuthRefreshConcurrencyWindow.String(),
		),

		RateLimitNamespace: getEnv(
			"RATE_LIMIT_NAMESPACE",
			defaultRateLimitNamespace,
		),

		RateLimitLocalMaxEntries: getEnv(
			"RATE_LIMIT_LOCAL_MAX_ENTRIES",
			strconv.Itoa(defaultRateLimitLocalMaxEntries),
		),

		RateLimitLoginPrincipalCapacity: getEnv(
			"RATE_LIMIT_LOGIN_PRINCIPAL_CAPACITY",
			strconv.FormatInt(defaultRateLimitLoginPrincipalCapacity, 10),
		),

		RateLimitLoginPrincipalRefillEvery: getEnv(
			"RATE_LIMIT_LOGIN_PRINCIPAL_REFILL_EVERY",
			defaultRateLimitLoginPrincipalRefillEvery.String(),
		),

		RateLimitLoginIPCapacity: getEnv(
			"RATE_LIMIT_LOGIN_IP_CAPACITY",
			strconv.FormatInt(defaultRateLimitLoginIPCapacity, 10),
		),

		RateLimitLoginIPRefillEvery: getEnv(
			"RATE_LIMIT_LOGIN_IP_REFILL_EVERY",
			defaultRateLimitLoginIPRefillEvery.String(),
		),

		RateLimitRegisterIPCapacity: getEnv(
			"RATE_LIMIT_REGISTER_IP_CAPACITY",
			strconv.FormatInt(defaultRateLimitRegisterIPCapacity, 10),
		),

		RateLimitRegisterIPRefillEvery: getEnv(
			"RATE_LIMIT_REGISTER_IP_REFILL_EVERY",
			defaultRateLimitRegisterIPRefillEvery.String(),
		),

		RateLimitRefreshSessionCapacity: getEnv(
			"RATE_LIMIT_REFRESH_SESSION_CAPACITY",
			strconv.FormatInt(defaultRateLimitRefreshSessionCapacity, 10),
		),

		RateLimitRefreshSessionRefillEvery: getEnv(
			"RATE_LIMIT_REFRESH_SESSION_REFILL_EVERY",
			defaultRateLimitRefreshSessionRefillEvery.String(),
		),

		RateLimitRefreshIPCapacity: getEnv(
			"RATE_LIMIT_REFRESH_IP_CAPACITY",
			strconv.FormatInt(defaultRateLimitRefreshIPCapacity, 10),
		),

		RateLimitRefreshIPRefillEvery: getEnv(
			"RATE_LIMIT_REFRESH_IP_REFILL_EVERY",
			defaultRateLimitRefreshIPRefillEvery.String(),
		),

		RateLimitAIUserCapacity: getEnv(
			"RATE_LIMIT_AI_USER_CAPACITY",
			strconv.FormatInt(defaultRateLimitAIUserCapacity, 10),
		),

		RateLimitAIUserRefillEvery: getEnv(
			"RATE_LIMIT_AI_USER_REFILL_EVERY",
			defaultRateLimitAIUserRefillEvery.String(),
		),

		RateLimitAIGlobalCapacity: getEnv(
			"RATE_LIMIT_AI_GLOBAL_CAPACITY",
			strconv.FormatInt(defaultRateLimitAIGlobalCapacity, 10),
		),

		RateLimitAIGlobalRefillEvery: getEnv(
			"RATE_LIMIT_AI_GLOBAL_REFILL_EVERY",
			defaultRateLimitAIGlobalRefillEvery.String(),
		),

		AgentRuntimeBaseURL: getEnv(
			"AGENT_RUNTIME_BASE_URL",
			"",
		),

		AgentRuntimeSharedSecret: getEnv(
			"AGENT_RUNTIME_SHARED_SECRET",
			"",
		),

		AgentRuntimeConnectTimeout: getEnv(
			"AGENT_RUNTIME_CONNECT_TIMEOUT",
			"3s",
		),

		AgentRuntimeResponseHeaderTimeout: getEnv(
			"AGENT_RUNTIME_RESPONSE_HEADER_TIMEOUT",
			"5s",
		),

		AgentRuntimeNoEventTimeout: getEnv(
			"AGENT_RUNTIME_NO_EVENT_TIMEOUT",
			"30s",
		),

		AgentRuntimeMainTotalTimeout: getEnv(
			"AGENT_RUNTIME_MAIN_TOTAL_TIMEOUT",
			"9m",
		),

		AgentRuntimeSideTotalTimeout: getEnv(
			"AGENT_RUNTIME_SIDE_TOTAL_TIMEOUT",
			"3m",
		),

		AgentRuntimeReviewGenerationTimeout: getEnv(
			"AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT",
			"2m",
		),

		AgentRuntimeReviewEvaluationTimeout: getEnv(
			"AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT",
			"2m",
		),

		AgentRuntimeCleanupTimeout: getEnv(
			"AGENT_RUNTIME_CLEANUP_TIMEOUT",
			"3s",
		),

		AgentRuntimePendingStartTTL: getEnv(
			"AGENT_RUNTIME_PENDING_START_TTL",
			"2m",
		),

		AgentRuntimeHealthCheckInterval: getEnv(
			"AGENT_RUNTIME_HEALTH_CHECK_INTERVAL",
			"30s",
		),

		AgentRuntimeHealthCheckTimeout: getEnv(
			"AGENT_RUNTIME_HEALTH_CHECK_TIMEOUT",
			"5s",
		),

		AgentRuntimeMaxRequestBytes: getEnv(
			"AGENT_RUNTIME_MAX_REQUEST_BYTES",
			"262144",
		),

		AgentRuntimeMaxEventBytes: getEnv(
			"AGENT_RUNTIME_MAX_EVENT_BYTES",
			"524288",
		),

		DualPathEnabled:      getEnv("AGENT_DUAL_PATH_ENABLED", "false"),
		MainDualPathAllUsers: getEnv("AGENT_MAIN_DUAL_PATH_ALL_USERS", "false"),

		MainDualPathTestUserIDs: getEnv(
			"AGENT_MAIN_DUAL_PATH_TEST_USER_IDS",
			"",
		),

		ReviewRunStaleTTL: getEnv(
			"REVIEW_RUN_STALE_TTL",
			"5m",
		),

		ReviewCleanupInterval: getEnv(
			"REVIEW_CLEANUP_INTERVAL",
			"1m",
		),

		ReviewCleanupBatchSize: getEnv(
			"REVIEW_CLEANUP_BATCH_SIZE",
			"100",
		),

		ReviewEmbeddingScanInterval: getEnv(
			"REVIEW_EMBEDDING_SCAN_INTERVAL",
			"30s",
		),

		ReviewEmbeddingBatchSize: getEnv(
			"REVIEW_EMBEDDING_BATCH_SIZE",
			"10",
		),

		ObjectStorageEndpoint: getEnv(
			"OBJECT_STORAGE_ENDPOINT",
			"",
		),

		ObjectStoragePublicEndpoint: getEnv(
			"OBJECT_STORAGE_PUBLIC_ENDPOINT",
			"",
		),

		ObjectStorageAccessKey: getEnv(
			"OBJECT_STORAGE_ACCESS_KEY",
			"",
		),

		ObjectStorageSecretKey: getEnv(
			"OBJECT_STORAGE_SECRET_KEY",
			"",
		),

		ObjectStorageBucket: getEnv(
			"OBJECT_STORAGE_BUCKET",
			"",
		),

		ObjectStorageRegion: getEnv(
			"OBJECT_STORAGE_REGION",
			"us-east-1",
		),

		ObjectStorageUseSSL: getEnv(
			"OBJECT_STORAGE_USE_SSL",
			"false",
		),

		ObjectStoragePublicUseSSL: getEnv(
			"OBJECT_STORAGE_PUBLIC_USE_SSL",
			"",
		),

		ObjectStorageDownloadTTL: getEnv(
			"OBJECT_STORAGE_DOWNLOAD_TTL",
			"5m",
		),

		ObjectStorageOrphanCleanupEnabled: getEnv(
			"OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED",
			"false",
		),

		ObjectStorageOrphanCleanupInterval: getEnv(
			"OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL",
			"6h",
		),

		ObjectStorageOrphanGracePeriod: getEnv(
			"OBJECT_STORAGE_ORPHAN_GRACE_PERIOD",
			"24h",
		),

		AIImageMaxImagesPerMessage: getEnv(
			"AI_IMAGE_MAX_IMAGES_PER_MESSAGE",
			"3",
		),

		AIImageMaxFileBytes: getEnv(
			"AI_IMAGE_MAX_FILE_BYTES",
			"10485760",
		),

		AIImageMaxWidth: getEnv(
			"AI_IMAGE_MAX_WIDTH",
			"4096",
		),

		AIImageMaxHeight: getEnv(
			"AI_IMAGE_MAX_HEIGHT",
			"4096",
		),

		AIImageMaxPixels: getEnv(
			"AI_IMAGE_MAX_PIXELS",
			"16000000",
		),

		AIImageUnboundTTL: getEnv(
			"AI_IMAGE_UNBOUND_TTL",
			"24h",
		),

		AIImageBoundTTL: getEnv(
			"AI_IMAGE_BOUND_TTL",
			"168h",
		),

		AIImageDeleteDelay: getEnv(
			"AI_IMAGE_DELETE_DELAY",
			"24h",
		),

		AIImageCleanupInterval: getEnv(
			"AI_IMAGE_CLEANUP_INTERVAL",
			"15m",
		),

		AIImageCleanupBatchSize: getEnv(
			"AI_IMAGE_CLEANUP_BATCH_SIZE",
			"100",
		),

		AIImageCleanupLeaseTTL: getEnv(
			"AI_IMAGE_CLEANUP_LEASE_TTL",
			"5m",
		),

		AIImageCleanupRetryBase: getEnv(
			"AI_IMAGE_CLEANUP_RETRY_BASE",
			"1m",
		),

		AIImageCleanupRetryMax: getEnv(
			"AI_IMAGE_CLEANUP_RETRY_MAX",
			"6h",
		),

		AIImagePreviewTTL: getEnv(
			"AI_IMAGE_PREVIEW_TTL",
			"5m",
		),

		AIImageInternalReadTTL: getEnv(
			"AI_IMAGE_INTERNAL_READ_TTL",
			"2m",
		),
	}
}

// ValidatedAgentRuntime 解析 Runtime 配置，不连接外部服务。
func (c *Config) ValidatedAgentRuntime() (
	AgentRuntimeConfig,
	error,
) {
	baseURL := strings.TrimSpace(c.AgentRuntimeBaseURL)
	sharedSecret := c.AgentRuntimeSharedSecret

	connectTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_CONNECT_TIMEOUT",
		c.AgentRuntimeConnectTimeout,
		defaultAgentRuntimeConnectTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	responseHeaderTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_RESPONSE_HEADER_TIMEOUT",
		c.AgentRuntimeResponseHeaderTimeout,
		defaultAgentRuntimeResponseHeaderTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	noEventTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_NO_EVENT_TIMEOUT",
		c.AgentRuntimeNoEventTimeout,
		defaultAgentRuntimeNoEventTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	mainTotalTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_MAIN_TOTAL_TIMEOUT",
		c.AgentRuntimeMainTotalTimeout,
		defaultAgentRuntimeMainTotalTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	sideTotalTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_SIDE_TOTAL_TIMEOUT",
		c.AgentRuntimeSideTotalTimeout,
		defaultAgentRuntimeSideTotalTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	reviewGenerationTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_REVIEW_GENERATION_TIMEOUT",
		c.AgentRuntimeReviewGenerationTimeout,
		defaultAgentRuntimeReviewGenerationTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	reviewEvaluationTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_REVIEW_EVALUATION_TIMEOUT",
		c.AgentRuntimeReviewEvaluationTimeout,
		defaultAgentRuntimeReviewEvaluationTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	cleanupTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_CLEANUP_TIMEOUT",
		c.AgentRuntimeCleanupTimeout,
		defaultAgentRuntimeCleanupTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	pendingStartTTL, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_PENDING_START_TTL",
		c.AgentRuntimePendingStartTTL,
		defaultAgentRuntimePendingStartTTL,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	healthCheckInterval, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_HEALTH_CHECK_INTERVAL",
		c.AgentRuntimeHealthCheckInterval,
		defaultAgentRuntimeHealthCheckInterval,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	healthCheckTimeout, err := parseAgentRuntimeDuration(
		"AGENT_RUNTIME_HEALTH_CHECK_TIMEOUT",
		c.AgentRuntimeHealthCheckTimeout,
		defaultAgentRuntimeHealthCheckTimeout,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	maxRequestBytes, err := parseAgentRuntimeBytes(
		"AGENT_RUNTIME_MAX_REQUEST_BYTES",
		c.AgentRuntimeMaxRequestBytes,
		defaultAgentRuntimeMaxRequestBytes,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	maxEventBytes, err := parseAgentRuntimeBytes(
		"AGENT_RUNTIME_MAX_EVENT_BYTES",
		c.AgentRuntimeMaxEventBytes,
		defaultAgentRuntimeMaxEventBytes,
	)
	if err != nil {
		return AgentRuntimeConfig{}, err
	}

	validated := AgentRuntimeConfig{
		Enabled:                 baseURL != "" && sharedSecret != "",
		BaseURL:                 strings.TrimRight(baseURL, "/"),
		SharedSecret:            sharedSecret,
		ConnectTimeout:          connectTimeout,
		ResponseHeaderTimeout:   responseHeaderTimeout,
		NoEventTimeout:          noEventTimeout,
		MainTotalTimeout:        mainTotalTimeout,
		SideTotalTimeout:        sideTotalTimeout,
		ReviewGenerationTimeout: reviewGenerationTimeout,
		ReviewEvaluationTimeout: reviewEvaluationTimeout,
		CleanupTimeout:          cleanupTimeout,
		PendingStartTTL:         pendingStartTTL,
		HealthCheckInterval:     healthCheckInterval,
		HealthCheckTimeout:      healthCheckTimeout,
		MaxRequestBytes:         maxRequestBytes,
		MaxEventBytes:           maxEventBytes,
	}

	if !validated.Enabled {
		if baseURL == "" && sharedSecret == "" {
			return validated, nil
		}

		return AgentRuntimeConfig{}, fmt.Errorf(
			"AGENT_RUNTIME_BASE_URL and AGENT_RUNTIME_SHARED_SECRET must be configured together",
		)
	}

	parsedURL, err := url.Parse(baseURL)
	if err != nil ||
		(parsedURL.Scheme != "http" && parsedURL.Scheme != "https") ||
		parsedURL.Host == "" ||
		parsedURL.User != nil ||
		parsedURL.RawQuery != "" ||
		parsedURL.Fragment != "" {
		return AgentRuntimeConfig{}, fmt.Errorf(
			"AGENT_RUNTIME_BASE_URL must be an http or https URL without credentials, query, or fragment",
		)
	}

	if len(sharedSecret) < 32 ||
		len(sharedSecret) > 512 ||
		strings.TrimSpace(sharedSecret) != sharedSecret {
		return AgentRuntimeConfig{}, fmt.Errorf(
			"AGENT_RUNTIME_SHARED_SECRET must be 32 to 512 printable ASCII characters",
		)
	}

	for _, value := range sharedSecret {
		if value < 0x21 || value > 0x7e {
			return AgentRuntimeConfig{}, fmt.Errorf(
				"AGENT_RUNTIME_SHARED_SECRET must be 32 to 512 printable ASCII characters",
			)
		}
	}

	return validated, nil
}

// ValidatedDualPath strictly parses the opt-in switch and canonical UUID allowlist.
// Callers must treat an error as dual-path unavailable while keeping legacy alive.
func (c *Config) ValidatedDualPath() (DualPathConfig, error) {
	if c == nil {
		return DualPathConfig{}, fmt.Errorf("双路径配置无效")
	}
	enabledRaw := strings.TrimSpace(c.DualPathEnabled)
	if enabledRaw == "" {
		enabledRaw = "false"
	}
	var enabled bool
	switch enabledRaw {
	case "true":
		enabled = true
	case "false":
		enabled = false
	default:
		return DualPathConfig{}, fmt.Errorf("AGENT_DUAL_PATH_ENABLED must be true or false")
	}
	allUsersRaw := strings.TrimSpace(c.MainDualPathAllUsers)
	if allUsersRaw == "" {
		allUsersRaw = "false"
	}
	if allUsersRaw != "true" && allUsersRaw != "false" {
		return DualPathConfig{}, fmt.Errorf("AGENT_MAIN_DUAL_PATH_ALL_USERS must be true or false")
	}
	allUsers := enabled && allUsersRaw == "true"
	users := make(map[uuid.UUID]struct{})
	raw := strings.TrimSpace(c.MainDualPathTestUserIDs)
	if raw != "" {
		for _, part := range strings.Split(raw, ",") {
			value := strings.TrimSpace(part)
			id, err := uuid.Parse(value)
			if err != nil || id.String() != value {
				return DualPathConfig{}, fmt.Errorf("AGENT_MAIN_DUAL_PATH_TEST_USER_IDS must contain canonical UUIDs")
			}
			if _, duplicate := users[id]; duplicate {
				return DualPathConfig{}, fmt.Errorf("AGENT_MAIN_DUAL_PATH_TEST_USER_IDS must not contain duplicates")
			}
			users[id] = struct{}{}
		}
	}
	if !enabled {
		users = make(map[uuid.UUID]struct{})
	}
	return DualPathConfig{Enabled: enabled, AllUsers: allUsers, TestUserIDs: users}, nil
}

// ValidatedReview 解析并校验复习后台任务的扫描与批量配置。
//
// 过期判定、扫描间隔和批量大小都必须有界：它们直接决定后台任务每轮能改动多少
// 行复习数据，放开成任意值就等于允许一次扫描把整张表锁住或者把正常运行的复习
// 判死。这里不校验出题和评价的总超时，那属于 Agent Runtime 配置，重复建立第二
// 套只会让两处取值打架。
func (c *Config) ValidatedReview() (ReviewConfig, error) {
	// 解析复用记忆配置的两个通用助手：它们只按环境变量名和上下界工作，
	// 与记忆本身无关，另抄一份只会多出第二个真源。
	runStaleTTL, err := parseMemoryDuration(
		"REVIEW_RUN_STALE_TTL",
		c.ReviewRunStaleTTL,
		defaultReviewRunStaleTTL,
		minReviewRunStaleTTL,
		maxReviewRunStaleTTL,
	)
	if err != nil {
		return ReviewConfig{}, err
	}

	cleanupInterval, err := parseMemoryDuration(
		"REVIEW_CLEANUP_INTERVAL",
		c.ReviewCleanupInterval,
		defaultReviewCleanupInterval,
		minReviewCleanupInterval,
		maxReviewCleanupInterval,
	)
	if err != nil {
		return ReviewConfig{}, err
	}

	cleanupBatchSize, err := parseMemoryInteger(
		"REVIEW_CLEANUP_BATCH_SIZE",
		c.ReviewCleanupBatchSize,
		defaultReviewCleanupBatchSize,
		1,
		maxReviewCleanupBatchSize,
	)
	if err != nil {
		return ReviewConfig{}, err
	}

	embeddingScanInterval, err := parseMemoryDuration(
		"REVIEW_EMBEDDING_SCAN_INTERVAL",
		c.ReviewEmbeddingScanInterval,
		defaultReviewEmbeddingScanInterval,
		minReviewEmbeddingScanInterval,
		maxReviewEmbeddingScanInterval,
	)
	if err != nil {
		return ReviewConfig{}, err
	}

	embeddingBatchSize, err := parseMemoryInteger(
		"REVIEW_EMBEDDING_BATCH_SIZE",
		c.ReviewEmbeddingBatchSize,
		defaultReviewEmbeddingBatchSize,
		1,
		maxReviewEmbeddingBatchSize,
	)
	if err != nil {
		return ReviewConfig{}, err
	}

	return ReviewConfig{
		RunStaleTTL:           runStaleTTL,
		CleanupInterval:       cleanupInterval,
		CleanupBatchSize:      cleanupBatchSize,
		EmbeddingScanInterval: embeddingScanInterval,
		EmbeddingBatchSize:    embeddingBatchSize,
	}, nil
}

// ValidatedMemory 解析并校验 G7 记忆、上下文和向量配置。
func (c *Config) ValidatedMemory() (
	MemoryConfig,
	error,
) {
	redisConfig, err := c.ValidatedRedis()
	if err != nil {
		return MemoryConfig{}, err
	}

	embeddingModel := strings.TrimSpace(
		c.MemoryEmbeddingModel,
	)
	if embeddingModel == "" {
		embeddingModel = defaultMemoryEmbeddingModel
	}
	if embeddingModel != defaultMemoryEmbeddingModel {
		return MemoryConfig{}, fmt.Errorf(
			"MEMORY_EMBEDDING_MODEL must be %s",
			defaultMemoryEmbeddingModel,
		)
	}

	validated := MemoryConfig{
		RedisEnabled:        redisConfig.Enabled,
		RedisURL:            redisConfig.URL,
		RedisConnectTimeout: redisConfig.ConnectTimeout,
		RedisReadTimeout:    redisConfig.ReadTimeout,
		EmbeddingModel:      embeddingModel,
		MainContext: MainContextMemoryConfig{
			ContextTokenBudgetConfig: ContextTokenBudgetConfig{
				ModelContextWindowTokens: defaultMemoryMainContextWindowTokens,
				SoftLimitTokens:          defaultMemoryMainContextSoftLimitTokens,
				HardLimitTokens:          defaultMemoryMainContextHardLimitTokens,
				OutputReserveTokens:      defaultMemoryMainOutputReserveTokens,
			},
			RecentTurnLimit:              defaultMemoryMainRecentTurnLimit,
			RecentHistorySoftLimitTokens: defaultMemoryMainRecentHistorySoftTokens,
			RecentHistoryHardLimitTokens: defaultMemoryMainRecentHistoryHardTokens,
		},
		SideContext: SideContextMemoryConfig{
			ContextTokenBudgetConfig: ContextTokenBudgetConfig{
				ModelContextWindowTokens: defaultMemorySideContextWindowTokens,
				SoftLimitTokens:          defaultMemorySideContextSoftLimitTokens,
				HardLimitTokens:          defaultMemorySideContextHardLimitTokens,
				OutputReserveTokens:      defaultMemorySideOutputReserveTokens,
			},
			RecentTurnLimit: defaultMemorySideRecentTurnLimit,
		},
		Summary: ContextSummaryConfig{
			OverviewTargetTokens:   defaultMemoryOverviewSummaryTargetTokens,
			OverviewMaxTokens:      defaultMemoryOverviewSummaryMaxTokens,
			SegmentTargetTokens:    defaultMemorySegmentSummaryTargetTokens,
			SegmentMaxTokens:       defaultMemorySegmentSummaryMaxTokens,
			SegmentSourceMaxTokens: defaultMemorySegmentSourceMaxTokens,
			SegmentMaxTurns:        defaultMemorySegmentMaxTurns,
			SegmentCheckEveryTurns: defaultMemorySegmentCheckEveryTurns,
		},
	}

	integerFields := []struct {
		name         string
		rawValue     string
		defaultValue int
		minValue     int
		maxValue     int
		target       *int
	}{
		{
			name:         "MEMORY_EMBEDDING_DIMENSIONS",
			rawValue:     c.MemoryEmbeddingDimensions,
			defaultValue: defaultMemoryEmbeddingDimensions,
			minValue:     defaultMemoryEmbeddingDimensions,
			maxValue:     defaultMemoryEmbeddingDimensions,
			target:       &validated.EmbeddingDimensions,
		},
		{
			name:         "MEMORY_EMBEDDING_BATCH_SIZE",
			rawValue:     c.MemoryEmbeddingBatchSize,
			defaultValue: defaultMemoryEmbeddingBatchSize,
			minValue:     1,
			maxValue:     10,
			target:       &validated.EmbeddingBatchSize,
		},
		{
			name:         "MEMORY_EMBEDDING_MAX_INPUT_TOKENS",
			rawValue:     c.MemoryEmbeddingMaxInputTokens,
			defaultValue: defaultMemoryEmbeddingMaxInputTokens,
			minValue:     1,
			maxValue:     8192,
			target:       &validated.EmbeddingMaxInputTokens,
		},
		{
			name:         "MEMORY_MAIN_CONTEXT_WINDOW_TOKENS",
			rawValue:     c.MemoryMainContextWindowTokens,
			defaultValue: defaultMemoryMainContextWindowTokens,
			minValue:     16_000,
			maxValue:     2_000_000,
			target:       &validated.MainContext.ModelContextWindowTokens,
		},
		{
			name:         "MEMORY_MAIN_CONTEXT_SOFT_LIMIT_TOKENS",
			rawValue:     c.MemoryMainContextSoftLimitTokens,
			defaultValue: defaultMemoryMainContextSoftLimitTokens,
			minValue:     1000,
			maxValue:     defaultMemoryMainContextHardLimitTokens,
			target:       &validated.MainContext.SoftLimitTokens,
		},
		{
			name:         "MEMORY_MAIN_CONTEXT_HARD_LIMIT_TOKENS",
			rawValue:     c.MemoryMainContextHardLimitTokens,
			defaultValue: defaultMemoryMainContextHardLimitTokens,
			minValue:     1000,
			maxValue:     defaultMemoryMainContextHardLimitTokens,
			target:       &validated.MainContext.HardLimitTokens,
		},
		{
			name:         "MEMORY_MAIN_OUTPUT_RESERVE_TOKENS",
			rawValue:     c.MemoryMainOutputReserveTokens,
			defaultValue: defaultMemoryMainOutputReserveTokens,
			minValue:     1000,
			maxValue:     32_000,
			target:       &validated.MainContext.OutputReserveTokens,
		},
		{
			name:         "MEMORY_MAIN_RECENT_TURN_LIMIT",
			rawValue:     c.MemoryMainRecentTurnLimit,
			defaultValue: defaultMemoryMainRecentTurnLimit,
			minValue:     1,
			maxValue:     5,
			target:       &validated.MainContext.RecentTurnLimit,
		},
		{
			name:         "MEMORY_MAIN_RECENT_HISTORY_SOFT_LIMIT_TOKENS",
			rawValue:     c.MemoryMainRecentHistorySoftLimitTokens,
			defaultValue: defaultMemoryMainRecentHistorySoftTokens,
			minValue:     100,
			maxValue:     defaultMemoryMainRecentHistoryHardTokens,
			target:       &validated.MainContext.RecentHistorySoftLimitTokens,
		},
		{
			name:         "MEMORY_MAIN_RECENT_HISTORY_HARD_LIMIT_TOKENS",
			rawValue:     c.MemoryMainRecentHistoryHardLimitTokens,
			defaultValue: defaultMemoryMainRecentHistoryHardTokens,
			minValue:     100,
			maxValue:     defaultMemoryMainRecentHistoryHardTokens,
			target:       &validated.MainContext.RecentHistoryHardLimitTokens,
		},
		{
			name:         "MEMORY_SIDE_CONTEXT_WINDOW_TOKENS",
			rawValue:     c.MemorySideContextWindowTokens,
			defaultValue: defaultMemorySideContextWindowTokens,
			minValue:     16_000,
			maxValue:     2_000_000,
			target:       &validated.SideContext.ModelContextWindowTokens,
		},
		{
			name:         "MEMORY_SIDE_CONTEXT_SOFT_LIMIT_TOKENS",
			rawValue:     c.MemorySideContextSoftLimitTokens,
			defaultValue: defaultMemorySideContextSoftLimitTokens,
			minValue:     1000,
			maxValue:     defaultMemorySideContextHardLimitTokens,
			target:       &validated.SideContext.SoftLimitTokens,
		},
		{
			name:         "MEMORY_SIDE_CONTEXT_HARD_LIMIT_TOKENS",
			rawValue:     c.MemorySideContextHardLimitTokens,
			defaultValue: defaultMemorySideContextHardLimitTokens,
			minValue:     1000,
			maxValue:     defaultMemorySideContextHardLimitTokens,
			target:       &validated.SideContext.HardLimitTokens,
		},
		{
			name:         "MEMORY_SIDE_OUTPUT_RESERVE_TOKENS",
			rawValue:     c.MemorySideOutputReserveTokens,
			defaultValue: defaultMemorySideOutputReserveTokens,
			minValue:     1000,
			maxValue:     32_000,
			target:       &validated.SideContext.OutputReserveTokens,
		},
		{
			name:         "MEMORY_SIDE_RECENT_TURN_LIMIT",
			rawValue:     c.MemorySideRecentTurnLimit,
			defaultValue: defaultMemorySideRecentTurnLimit,
			minValue:     1,
			maxValue:     5,
			target:       &validated.SideContext.RecentTurnLimit,
		},
		{
			name:         "MEMORY_OVERVIEW_SUMMARY_TARGET_TOKENS",
			rawValue:     c.MemoryOverviewSummaryTargetTokens,
			defaultValue: defaultMemoryOverviewSummaryTargetTokens,
			minValue:     100,
			maxValue:     defaultMemoryOverviewSummaryMaxTokens,
			target:       &validated.Summary.OverviewTargetTokens,
		},
		{
			name:         "MEMORY_OVERVIEW_SUMMARY_MAX_TOKENS",
			rawValue:     c.MemoryOverviewSummaryMaxTokens,
			defaultValue: defaultMemoryOverviewSummaryMaxTokens,
			minValue:     100,
			maxValue:     1200,
			target:       &validated.Summary.OverviewMaxTokens,
		},
		{
			name:         "MEMORY_SEGMENT_SUMMARY_TARGET_TOKENS",
			rawValue:     c.MemorySegmentSummaryTargetTokens,
			defaultValue: defaultMemorySegmentSummaryTargetTokens,
			minValue:     100,
			maxValue:     defaultMemorySegmentSummaryMaxTokens,
			target:       &validated.Summary.SegmentTargetTokens,
		},
		{
			name:         "MEMORY_SEGMENT_SUMMARY_MAX_TOKENS",
			rawValue:     c.MemorySegmentSummaryMaxTokens,
			defaultValue: defaultMemorySegmentSummaryMaxTokens,
			minValue:     100,
			maxValue:     defaultMemorySegmentSummaryMaxTokens,
			target:       &validated.Summary.SegmentMaxTokens,
		},
		{
			name:         "MEMORY_SEGMENT_SOURCE_MAX_TOKENS",
			rawValue:     c.MemorySegmentSourceMaxTokens,
			defaultValue: defaultMemorySegmentSourceMaxTokens,
			minValue:     1000,
			maxValue:     defaultMemorySegmentSourceMaxTokens,
			target:       &validated.Summary.SegmentSourceMaxTokens,
		},
		{
			name:         "MEMORY_SEGMENT_MAX_TURNS",
			rawValue:     c.MemorySegmentMaxTurns,
			defaultValue: defaultMemorySegmentMaxTurns,
			minValue:     1,
			maxValue:     10,
			target:       &validated.Summary.SegmentMaxTurns,
		},
		{
			name:         "MEMORY_SEGMENT_CHECK_EVERY_TURNS",
			rawValue:     c.MemorySegmentCheckEveryTurns,
			defaultValue: defaultMemorySegmentCheckEveryTurns,
			minValue:     1,
			maxValue:     10,
			target:       &validated.Summary.SegmentCheckEveryTurns,
		},
	}

	for _, field := range integerFields {
		value, err := parseMemoryInteger(
			field.name,
			field.rawValue,
			field.defaultValue,
			field.minValue,
			field.maxValue,
		)
		if err != nil {
			return MemoryConfig{}, err
		}
		*field.target = value
	}

	if validated.EmbeddingDimensions != defaultMemoryEmbeddingDimensions {
		return MemoryConfig{}, fmt.Errorf(
			"MEMORY_EMBEDDING_DIMENSIONS must be %d",
			defaultMemoryEmbeddingDimensions,
		)
	}

	if validated.MainContext.SoftLimitTokens >
		validated.MainContext.HardLimitTokens ||
		validated.SideContext.SoftLimitTokens >
			validated.SideContext.HardLimitTokens ||
		validated.MainContext.RecentHistorySoftLimitTokens >
			validated.MainContext.RecentHistoryHardLimitTokens ||
		validated.MainContext.RecentHistoryHardLimitTokens >
			validated.MainContext.HardLimitTokens ||
		validated.Summary.OverviewTargetTokens >
			validated.Summary.OverviewMaxTokens ||
		validated.Summary.SegmentTargetTokens >
			validated.Summary.SegmentMaxTokens ||
		validated.Summary.SegmentCheckEveryTurns >
			validated.Summary.SegmentMaxTurns {
		return MemoryConfig{}, fmt.Errorf(
			"G7 memory soft, hard, target, and interval limits are inconsistent",
		)
	}

	if validated.MainContext.HardLimitTokens+
		validated.MainContext.OutputReserveTokens >=
		validated.MainContext.ModelContextWindowTokens ||
		validated.SideContext.HardLimitTokens+
			validated.SideContext.OutputReserveTokens >=
			validated.SideContext.ModelContextWindowTokens {
		return MemoryConfig{}, fmt.Errorf(
			"G7 context and output budgets must fit model context windows",
		)
	}

	durationFields := []struct {
		name         string
		rawValue     string
		defaultValue time.Duration
		minValue     time.Duration
		maxValue     time.Duration
		target       *time.Duration
	}{
		{
			name:         "MEMORY_EMBEDDING_TIMEOUT",
			rawValue:     c.MemoryEmbeddingTimeout,
			defaultValue: defaultMemoryEmbeddingTimeout,
			minValue:     time.Second,
			maxValue:     2 * time.Minute,
			target:       &validated.EmbeddingTimeout,
		},
		{
			name:         "MEMORY_PROFILE_CACHE_TTL",
			rawValue:     c.MemoryProfileCacheTTL,
			defaultValue: defaultMemoryProfileCacheTTL,
			minValue:     time.Minute,
			maxValue:     time.Hour,
			target:       &validated.ProfileCacheTTL,
		},
		{
			name:         "MEMORY_PIN_CACHE_TTL",
			rawValue:     c.MemoryPinCacheTTL,
			defaultValue: defaultMemoryPinCacheTTL,
			minValue:     time.Minute,
			maxValue:     time.Hour,
			target:       &validated.PinCacheTTL,
		},
		{
			name:         "MEMORY_OVERVIEW_CACHE_TTL",
			rawValue:     c.MemoryOverviewCacheTTL,
			defaultValue: defaultMemoryOverviewCacheTTL,
			minValue:     time.Minute,
			maxValue:     time.Hour,
			target:       &validated.OverviewCacheTTL,
		},
		{
			name:         "MEMORY_MAIN_RECENT_CACHE_TTL",
			rawValue:     c.MemoryMainRecentCacheTTL,
			defaultValue: defaultMemoryMainRecentCacheTTL,
			minValue:     time.Minute,
			maxValue:     time.Hour,
			target:       &validated.MainRecentCacheTTL,
		},
		{
			name:         "MEMORY_SIDE_RECENT_CACHE_TTL",
			rawValue:     c.MemorySideRecentCacheTTL,
			defaultValue: defaultMemorySideRecentCacheTTL,
			minValue:     time.Minute,
			maxValue:     time.Hour,
			target:       &validated.SideRecentCacheTTL,
		},
	}

	for _, field := range durationFields {
		value, err := parseMemoryDuration(
			field.name,
			field.rawValue,
			field.defaultValue,
			field.minValue,
			field.maxValue,
		)
		if err != nil {
			return MemoryConfig{}, err
		}
		*field.target = value
	}

	return validated, nil
}

// ValidatedRedis 仅解析可选 Redis 缓存配置，不依赖记忆或向量配置。
func (c *Config) ValidatedRedis() (RedisConfig, error) {
	redisURL := strings.TrimSpace(c.RedisURL)
	if err := validateMemoryRedisURL(redisURL); err != nil {
		return RedisConfig{}, err
	}

	connectTimeout, err := parseMemoryDuration(
		"REDIS_CONNECT_TIMEOUT",
		c.RedisConnectTimeout,
		defaultRedisConnectTimeout,
		10*time.Millisecond,
		5*time.Second,
	)
	if err != nil {
		return RedisConfig{}, err
	}

	readTimeout, err := parseMemoryDuration(
		"REDIS_READ_TIMEOUT",
		c.RedisReadTimeout,
		defaultRedisReadTimeout,
		10*time.Millisecond,
		10*time.Second,
	)
	if err != nil {
		return RedisConfig{}, err
	}

	return RedisConfig{
		Enabled:        redisURL != "",
		URL:            redisURL,
		ConnectTimeout: connectTimeout,
		ReadTimeout:    readTimeout,
	}, nil
}

// ValidatedAuthSession 解析并校验认证会话配置（任务 5 的登录与刷新接口）。
//
// 允许来源缺失或非法时直接返回错误：调用方按启动失败处理。生产模式绝不因为来源没配好
// 就退化成不校验来源，也不允许把 Secure 关掉；明文 HTTP 只能出现在显式 local 模式。
func (c *Config) ValidatedAuthSession() (AuthSessionConfig, error) {
	mode := strings.TrimSpace(c.AuthCookieMode)
	if mode == "" {
		mode = defaultAuthCookieMode
	}

	if mode != AuthCookieModeProduction &&
		mode != AuthCookieModeLocal {

		return AuthSessionConfig{}, fmt.Errorf(
			"AUTH_COOKIE_MODE must be %s or %s",
			AuthCookieModeProduction,
			AuthCookieModeLocal,
		)
	}

	production := mode == AuthCookieModeProduction

	publicOrigin, err := validateAuthPublicOrigin(
		c.AuthPublicOrigin,
		production,
	)
	if err != nil {
		return AuthSessionConfig{}, err
	}

	window := defaultAuthRefreshConcurrencyWindow

	if rawWindow := strings.TrimSpace(
		c.AuthRefreshConcurrencyWindow,
	); rawWindow != "" {

		parsedWindow, err := time.ParseDuration(rawWindow)
		if err != nil || parsedWindow <= 0 {
			return AuthSessionConfig{}, fmt.Errorf(
				"AUTH_REFRESH_CONCURRENCY_WINDOW must be a positive duration",
			)
		}

		window = parsedWindow
	}

	return AuthSessionConfig{
		PublicOrigin: publicOrigin,

		CookieMode: mode,

		RefreshConcurrencyWindow: window,
	}, nil
}

// ValidatedTrustedProxyCIDRs 解析并校验受信任的反向代理网段。
//
// 空值表示不信任任何代理，是合法配置而不是错误；非法 CIDR、空项、
// 0.0.0.0/0 与 ::/0 一律拒绝——不存在“信任所有来源”的默认值。IPv4 映射 IPv6 的前缀
// 只有在 bits >= 96 时才能无损折算成 IPv4 网段（例如 ::ffff:10.0.0.0/104
// 折算为 10.0.0.0/8）；bits < 96 的前缀会覆盖到映射地址之外的空间，
// 折算只会把受信范围放大，因此直接拒绝。
func (c *Config) ValidatedTrustedProxyCIDRs() ([]netip.Prefix, error) {
	raw := strings.TrimSpace(c.TrustedProxyCIDRs)
	if raw == "" {
		return nil, nil
	}

	items := strings.Split(raw, ",")

	prefixes := make([]netip.Prefix, 0, len(items))
	seen := make(map[string]struct{}, len(items))

	for index, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			return nil, fmt.Errorf(
				"TRUSTED_PROXY_CIDRS item %d is empty",
				index+1,
			)
		}

		prefix, err := netip.ParsePrefix(trimmed)
		if err != nil {
			return nil, fmt.Errorf(
				"TRUSTED_PROXY_CIDRS item %d is not a valid CIDR: %s",
				index+1,
				trimmed,
			)
		}

		if prefix.Addr().Is4In6() {
			if prefix.Bits() < 96 {
				return nil, fmt.Errorf(
					"TRUSTED_PROXY_CIDRS item %d is an IPv4-mapped prefix wider than /96: %s",
					index+1,
					trimmed,
				)
			}

			prefix = netip.PrefixFrom(
				prefix.Addr().Unmap(),
				prefix.Bits()-96,
			)
		}

		masked := prefix.Masked()
		if masked.Bits() == 0 {
			return nil, fmt.Errorf(
				"TRUSTED_PROXY_CIDRS item %d must not trust every address: %s",
				index+1,
				trimmed,
			)
		}

		key := masked.String()
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}

		prefixes = append(prefixes, masked)
	}

	sort.Slice(prefixes, func(i, j int) bool {
		return prefixes[i].String() < prefixes[j].String()
	})

	return prefixes, nil
}

// ValidatedRateLimit 解析并校验限流配置，不连接 Redis。
//
// Redis 未配置不是限流配置错误：REDIS_URL 由 ValidatedRedis 负责，运行时会选择
// 进程内回退。三组跨实例总量作用域没有降级策略，进程内不提供对应额度。
func (c *Config) ValidatedRateLimit() (RateLimitConfig, error) {
	namespace := strings.TrimSpace(c.RateLimitNamespace)
	if namespace == "" {
		namespace = defaultRateLimitNamespace
	}

	if err := validateRateLimitNamespace(namespace); err != nil {
		return RateLimitConfig{}, err
	}

	localMaxEntries, err := parseMemoryInteger(
		"RATE_LIMIT_LOCAL_MAX_ENTRIES",
		c.RateLimitLocalMaxEntries,
		defaultRateLimitLocalMaxEntries,
		minRateLimitLocalMaxEntries,
		maxRateLimitLocalMaxEntries,
	)
	if err != nil {
		return RateLimitConfig{}, err
	}

	validated := RateLimitConfig{
		Namespace:       namespace,
		LocalMaxEntries: localMaxEntries,

		DegradedLoginPrincipal: RateLimitPolicy{
			Capacity:    degradedRateLimitLoginPrincipalCapacity,
			RefillEvery: degradedRateLimitLoginPrincipalRefillEvery,
		},

		DegradedRegisterIP: RateLimitPolicy{
			Capacity:    degradedRateLimitRegisterIPCapacity,
			RefillEvery: degradedRateLimitRegisterIPRefillEvery,
		},

		DegradedRefreshSession: RateLimitPolicy{
			Capacity:    degradedRateLimitRefreshSessionCapacity,
			RefillEvery: degradedRateLimitRefreshSessionRefillEvery,
		},

		DegradedAIUser: RateLimitPolicy{
			Capacity:    degradedRateLimitAIUserCapacity,
			RefillEvery: degradedRateLimitAIUserRefillEvery,
		},
	}

	normal := []struct {
		capacityName    string
		rawCapacity     string
		refillName      string
		rawRefillEvery  string
		defaultCapacity int64
		defaultRefill   time.Duration
		target          *RateLimitPolicy
	}{
		{
			"RATE_LIMIT_LOGIN_PRINCIPAL_CAPACITY",
			c.RateLimitLoginPrincipalCapacity,
			"RATE_LIMIT_LOGIN_PRINCIPAL_REFILL_EVERY",
			c.RateLimitLoginPrincipalRefillEvery,
			defaultRateLimitLoginPrincipalCapacity,
			defaultRateLimitLoginPrincipalRefillEvery,
			&validated.LoginPrincipal,
		},
		{
			"RATE_LIMIT_LOGIN_IP_CAPACITY",
			c.RateLimitLoginIPCapacity,
			"RATE_LIMIT_LOGIN_IP_REFILL_EVERY",
			c.RateLimitLoginIPRefillEvery,
			defaultRateLimitLoginIPCapacity,
			defaultRateLimitLoginIPRefillEvery,
			&validated.LoginIP,
		},
		{
			"RATE_LIMIT_REGISTER_IP_CAPACITY",
			c.RateLimitRegisterIPCapacity,
			"RATE_LIMIT_REGISTER_IP_REFILL_EVERY",
			c.RateLimitRegisterIPRefillEvery,
			defaultRateLimitRegisterIPCapacity,
			defaultRateLimitRegisterIPRefillEvery,
			&validated.RegisterIP,
		},
		{
			"RATE_LIMIT_REFRESH_SESSION_CAPACITY",
			c.RateLimitRefreshSessionCapacity,
			"RATE_LIMIT_REFRESH_SESSION_REFILL_EVERY",
			c.RateLimitRefreshSessionRefillEvery,
			defaultRateLimitRefreshSessionCapacity,
			defaultRateLimitRefreshSessionRefillEvery,
			&validated.RefreshSession,
		},
		{
			"RATE_LIMIT_REFRESH_IP_CAPACITY",
			c.RateLimitRefreshIPCapacity,
			"RATE_LIMIT_REFRESH_IP_REFILL_EVERY",
			c.RateLimitRefreshIPRefillEvery,
			defaultRateLimitRefreshIPCapacity,
			defaultRateLimitRefreshIPRefillEvery,
			&validated.RefreshIP,
		},
		{
			"RATE_LIMIT_AI_USER_CAPACITY",
			c.RateLimitAIUserCapacity,
			"RATE_LIMIT_AI_USER_REFILL_EVERY",
			c.RateLimitAIUserRefillEvery,
			defaultRateLimitAIUserCapacity,
			defaultRateLimitAIUserRefillEvery,
			&validated.AIUser,
		},
		{
			"RATE_LIMIT_AI_GLOBAL_CAPACITY",
			c.RateLimitAIGlobalCapacity,
			"RATE_LIMIT_AI_GLOBAL_REFILL_EVERY",
			c.RateLimitAIGlobalRefillEvery,
			defaultRateLimitAIGlobalCapacity,
			defaultRateLimitAIGlobalRefillEvery,
			&validated.AIGlobal,
		},
	}

	for _, field := range normal {
		policy, err := parseRateLimitPolicy(
			field.capacityName,
			field.rawCapacity,
			field.defaultCapacity,
			field.refillName,
			field.rawRefillEvery,
			field.defaultRefill,
		)
		if err != nil {
			return RateLimitConfig{}, err
		}

		*field.target = policy
	}

	// 降级额度是代码里的常量，这里再校验一遍非宽于关系：将来有人调整这些常量时，
	// 配置层会立刻拒绝"降级反而更宽松"的组合。
	degraded := []struct {
		scope    string
		normal   RateLimitPolicy
		degraded RateLimitPolicy
	}{
		{"login principal", validated.LoginPrincipal, validated.DegradedLoginPrincipal},
		{"register ip", validated.RegisterIP, validated.DegradedRegisterIP},
		{"refresh session", validated.RefreshSession, validated.DegradedRefreshSession},
		{"ai user", validated.AIUser, validated.DegradedAIUser},
	}

	for _, pair := range degraded {
		if err := validateDegradedRateLimit(
			pair.scope,
			pair.normal,
			pair.degraded,
		); err != nil {
			return RateLimitConfig{}, err
		}
	}

	return validated, nil
}

// parseRateLimitPolicy 解析容量与"恢复 1 个额度所需时间"这一对配置。
func parseRateLimitPolicy(
	capacityName string,
	rawCapacity string,
	defaultCapacity int64,
	refillName string,
	rawRefillEvery string,
	defaultRefillEvery time.Duration,
) (RateLimitPolicy, error) {
	capacity := defaultCapacity

	if trimmed := strings.TrimSpace(rawCapacity); trimmed != "" {
		parsed, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil || parsed < minRateLimitCapacity ||
			parsed > maxRateLimitCapacity {

			return RateLimitPolicy{}, fmt.Errorf(
				"%s must be an integer between %d and %d",
				capacityName,
				minRateLimitCapacity,
				maxRateLimitCapacity,
			)
		}

		capacity = parsed
	}

	refillEvery, err := parseMemoryDuration(
		refillName,
		rawRefillEvery,
		defaultRefillEvery,
		minRateLimitRefillEvery,
		maxRateLimitRefillEvery,
	)
	if err != nil {
		return RateLimitPolicy{}, err
	}

	policy := RateLimitPolicy{
		Capacity:    capacity,
		RefillEvery: refillEvery,
	}

	if err := validateRateLimitPolicy(policy); err != nil {
		return RateLimitPolicy{}, fmt.Errorf(
			"%s and %s: %s",
			capacityName,
			refillName,
			err.Error(),
		)
	}

	return policy, nil
}

// validateRateLimitPolicy 校验策略本身的边界。
func validateRateLimitPolicy(policy RateLimitPolicy) error {
	if policy.Capacity <= 0 || policy.Capacity > maxRateLimitCapacity {
		return fmt.Errorf(
			"capacity must be between %d and %d",
			minRateLimitCapacity,
			maxRateLimitCapacity,
		)
	}
	if policy.RefillEvery < minRateLimitRefillEvery ||
		policy.RefillEvery > maxRateLimitRefillEvery {

		return fmt.Errorf(
			"refill interval must be between %s and %s",
			minRateLimitRefillEvery,
			maxRateLimitRefillEvery,
		)
	}

	// 运行时按毫秒换算恢复速度，非整毫秒会被截断成更短的周期（1500us 变成 1ms），
	// 实际额度比配置宽松，因此必须在启动期拒绝。
	if policy.RefillEvery%time.Millisecond != 0 {
		return fmt.Errorf(
			"refill interval must be a whole number of milliseconds",
		)
	}

	// 用整除去比较，避免容量与恢复周期相乘溢出。
	if policy.Capacity > int64(maxRateLimitFullRefill/policy.RefillEvery) {
		return fmt.Errorf(
			"full refill must not exceed %s",
			maxRateLimitFullRefill,
		)
	}

	return nil
}

// validateRateLimitNamespace 校验命名空间是安全的公共前缀。
//
// 规则与 internal/ratelimit 的前缀校验一致：同一环境的多个实例必须使用相同命名
// 空间才能共享额度，命名空间也会成为限流键的可见前缀，因此不允许空格、引号、
// 斜杠、非 ASCII 与控制字符。错误文本只包含变量名，不回显取值。
func validateRateLimitNamespace(namespace string) error {
	if namespace == "" || len(namespace) > maxRateLimitNamespaceLength {
		return fmt.Errorf(
			"RATE_LIMIT_NAMESPACE must be 1..%d characters",
			maxRateLimitNamespaceLength,
		)
	}

	for index := 0; index < len(namespace); index++ {
		character := namespace[index]

		switch {
		case character >= 'a' && character <= 'z':
		case character >= 'A' && character <= 'Z':
		case character >= '0' && character <= '9':
		case character == '-', character == '_', character == '.':
		case character == ':':
		default:
			return fmt.Errorf(
				"RATE_LIMIT_NAMESPACE must use safe ASCII characters",
			)
		}
	}

	return nil
}

// validateDegradedRateLimit 校验降级策略合法且不宽于正常策略。
func validateDegradedRateLimit(
	scope string,
	normal RateLimitPolicy,
	degraded RateLimitPolicy,
) error {
	if err := validateRateLimitPolicy(degraded); err != nil {
		return fmt.Errorf(
			"degraded rate limit for %s is invalid: %s",
			scope,
			err.Error(),
		)
	}

	if degraded.Capacity > normal.Capacity ||
		degraded.RefillEvery < normal.RefillEvery {

		return fmt.Errorf(
			"degraded rate limit for %s must not be wider than the normal rate limit",
			scope,
		)
	}

	return nil
}

// validateAuthPublicOrigin 校验唯一的允许来源是纯 origin。
//
// 纯 origin 只允许「协议 + 主机 + 可选端口」：任何路径、查询串、片段、用户信息或
// 结尾斜杠都会被折叠成同样的请求来源，放行它们等于悄悄放宽来源校验，因此一律拒绝。
func validateAuthPublicOrigin(
	rawOrigin string,
	production bool,
) (string, error) {
	origin := strings.TrimSpace(rawOrigin)

	if origin == "" {
		return "", fmt.Errorf(
			"AUTH_PUBLIC_ORIGIN must be set",
		)
	}

	parsedOrigin, err := url.Parse(origin)

	if err != nil ||
		parsedOrigin.Scheme == "" ||
		parsedOrigin.Host == "" {

		return "", fmt.Errorf(
			"AUTH_PUBLIC_ORIGIN must be a full origin such as https://app.example.com",
		)
	}

	// 用重组结果做全等比较，而不是逐字段挑选：只要配置值里多出任何字符
	// （路径、查询串、片段、用户信息、结尾斜杠），重组出的 origin 就对不上。
	if parsedOrigin.Scheme+"://"+parsedOrigin.Host != origin {
		return "", fmt.Errorf(
			"AUTH_PUBLIC_ORIGIN must not contain a path, query, fragment, or user info",
		)
	}

	hostname := parsedOrigin.Hostname()

	if production {

		// 生产来源必须是 HTTPS：__Host- 前缀的 Cookie 只在 Secure 下成立，
		// 明文来源既配不出这套 Cookie，也不该被当成生产部署。
		if parsedOrigin.Scheme != "https" {
			return "", fmt.Errorf(
				"AUTH_PUBLIC_ORIGIN must use https in %s mode",
				AuthCookieModeProduction,
			)
		}

		return origin, nil
	}

	// 本地模式只服务于本机开发，来源限定为 http://localhost 或 http://127.0.0.1：
	// 协议也必须是 http。https 属于生产形态（要走生产模式），而 ftp、ws 这类协议
	// 根本不会出现在浏览器的 Origin 头里，配了也只会让每次请求都被拒。
	if parsedOrigin.Scheme != "http" {
		return "", fmt.Errorf(
			"AUTH_PUBLIC_ORIGIN must use http in %s mode",
			AuthCookieModeLocal,
		)
	}

	// 主机名严格限定为本机地址，避免有人把 AUTH_COOKIE_MODE 调成 local 后，
	// 用明文 HTTP 对外提供认证接口。
	if hostname != "localhost" && hostname != "127.0.0.1" {
		return "", fmt.Errorf(
			"AUTH_PUBLIC_ORIGIN must use localhost or 127.0.0.1 in %s mode",
			AuthCookieModeLocal,
		)
	}

	return origin, nil
}

func parseMemoryInteger(
	name string,
	rawValue string,
	defaultValue int,
	minValue int,
	maxValue int,
) (int, error) {
	rawValue = strings.TrimSpace(rawValue)
	if rawValue == "" {
		return defaultValue, nil
	}

	value, err := strconv.Atoi(rawValue)
	if err != nil || value < minValue || value > maxValue {
		return 0, fmt.Errorf(
			"%s must be an integer between %d and %d",
			name,
			minValue,
			maxValue,
		)
	}

	return value, nil
}

func parseMemoryDuration(
	name string,
	rawValue string,
	defaultValue time.Duration,
	minValue time.Duration,
	maxValue time.Duration,
) (time.Duration, error) {
	rawValue = strings.TrimSpace(rawValue)
	if rawValue == "" {
		return defaultValue, nil
	}

	value, err := time.ParseDuration(rawValue)
	if err != nil || value < minValue || value > maxValue {
		return 0, fmt.Errorf(
			"%s must be between %s and %s",
			name,
			minValue,
			maxValue,
		)
	}

	return value, nil
}

func validateMemoryRedisURL(redisURL string) error {
	if redisURL == "" {
		return nil
	}

	parsedURL, err := url.Parse(redisURL)
	if err != nil ||
		(parsedURL.Scheme != "redis" && parsedURL.Scheme != "rediss") ||
		parsedURL.Hostname() == "" ||
		parsedURL.Fragment != "" {
		return fmt.Errorf(
			"REDIS_URL must be a valid redis or rediss URL",
		)
	}

	if parsedURL.Path != "" && parsedURL.Path != "/" {
		databaseIndex := strings.TrimPrefix(
			parsedURL.Path,
			"/",
		)
		value, err := strconv.Atoi(databaseIndex)
		if err != nil || value < 0 {
			return fmt.Errorf(
				"REDIS_URL must contain a non-negative database index",
			)
		}
	}

	return nil
}

func parseAgentRuntimeDuration(
	name string,
	rawValue string,
	defaultValue time.Duration,
) (time.Duration, error) {
	rawValue = strings.TrimSpace(rawValue)
	if rawValue == "" {
		return defaultValue, nil
	}

	value, err := time.ParseDuration(rawValue)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration", name)
	}

	return value, nil
}

func parseAgentRuntimeBytes(
	name string,
	rawValue string,
	defaultValue int64,
) (int64, error) {
	rawValue = strings.TrimSpace(rawValue)
	if rawValue == "" {
		return defaultValue, nil
	}

	value, err := strconv.ParseInt(rawValue, 10, 64)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive byte count", name)
	}

	return value, nil
}

// ValidatedObjectStorage 解析并校验对象存储配置，但不会连接外部服务。
func (c *Config) ValidatedObjectStorage() (
	ObjectStorageConfig,
	error,
) {
	endpoint := strings.TrimSpace(c.ObjectStorageEndpoint)
	publicEndpoint := strings.TrimSpace(c.ObjectStoragePublicEndpoint)
	accessKey := strings.TrimSpace(c.ObjectStorageAccessKey)
	secretKey := strings.TrimSpace(c.ObjectStorageSecretKey)
	bucket := strings.TrimSpace(c.ObjectStorageBucket)
	region := strings.TrimSpace(c.ObjectStorageRegion)

	required := []struct {
		name string

		value string
	}{
		{name: "OBJECT_STORAGE_ENDPOINT", value: endpoint},
		{name: "OBJECT_STORAGE_ACCESS_KEY", value: accessKey},
		{name: "OBJECT_STORAGE_SECRET_KEY", value: secretKey},
		{name: "OBJECT_STORAGE_BUCKET", value: bucket},
		{name: "OBJECT_STORAGE_REGION", value: region},
	}

	for _, item := range required {
		if item.value == "" {
			return ObjectStorageConfig{}, fmt.Errorf(
				"%s is required",
				item.name,
			)
		}
	}

	if err := validateObjectStorageEndpoint(
		"OBJECT_STORAGE_ENDPOINT",
		endpoint,
	); err != nil {
		return ObjectStorageConfig{}, err
	}

	if publicEndpoint == "" {
		publicEndpoint = endpoint
	} else if err := validateObjectStorageEndpoint(
		"OBJECT_STORAGE_PUBLIC_ENDPOINT",
		publicEndpoint,
	); err != nil {
		return ObjectStorageConfig{}, err
	}

	useSSL, err := strconv.ParseBool(c.ObjectStorageUseSSL)
	if err != nil {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_USE_SSL must be true or false",
		)
	}

	publicUseSSL := useSSL
	if strings.TrimSpace(c.ObjectStoragePublicUseSSL) != "" {
		publicUseSSL, err = strconv.ParseBool(
			c.ObjectStoragePublicUseSSL,
		)
		if err != nil {
			return ObjectStorageConfig{}, fmt.Errorf(
				"OBJECT_STORAGE_PUBLIC_USE_SSL must be true or false",
			)
		}
	}

	downloadTTL, err := time.ParseDuration(
		c.ObjectStorageDownloadTTL,
	)
	if err != nil {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_DOWNLOAD_TTL is invalid",
		)
	}
	if downloadTTL < minObjectStorageDownloadTTL ||
		downloadTTL > maxObjectStorageDownloadTTL {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_DOWNLOAD_TTL must be between 1m and 15m",
		)
	}

	orphanCleanupEnabled, err := strconv.ParseBool(
		c.ObjectStorageOrphanCleanupEnabled,
	)
	if err != nil {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED must be true or false",
		)
	}

	orphanCleanupInterval, err := time.ParseDuration(
		c.ObjectStorageOrphanCleanupInterval,
	)
	if err != nil {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL is invalid",
		)
	}
	if orphanCleanupInterval < minObjectStorageOrphanCleanupInterval {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_ORPHAN_CLEANUP_INTERVAL must be at least 5m",
		)
	}

	orphanGracePeriod, err := time.ParseDuration(
		c.ObjectStorageOrphanGracePeriod,
	)
	if err != nil {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_ORPHAN_GRACE_PERIOD is invalid",
		)
	}
	if orphanGracePeriod < minObjectStorageOrphanGracePeriod {
		return ObjectStorageConfig{}, fmt.Errorf(
			"OBJECT_STORAGE_ORPHAN_GRACE_PERIOD must be at least 24h",
		)
	}

	return ObjectStorageConfig{
		Endpoint:              endpoint,
		PublicEndpoint:        publicEndpoint,
		AccessKey:             accessKey,
		SecretKey:             secretKey,
		Bucket:                bucket,
		Region:                region,
		UseSSL:                useSSL,
		PublicUseSSL:          publicUseSSL,
		DownloadTTL:           downloadTTL,
		OrphanCleanupEnabled:  orphanCleanupEnabled,
		OrphanCleanupInterval: orphanCleanupInterval,
		OrphanGracePeriod:     orphanGracePeriod,
	}, nil
}

// ValidatedAIImage 解析并校验 AI 图片配置。
//
// 本方法只读取图片自己的字段，不检查对象存储端点、凭据或存储桶，
// 因此对象存储凭据缺失不会让图片配置校验失败。
func (c *Config) ValidatedAIImage() (
	AIImageConfig,
	error,
) {
	maxImagesPerMessage, err := parseMemoryInteger(
		"AI_IMAGE_MAX_IMAGES_PER_MESSAGE",
		c.AIImageMaxImagesPerMessage,
		defaultAIImageMaxImagesPerMessage,
		1,
		aiImageDatabaseMaxImagesPerMessage,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	maxFileBytes, err := parseAIImageBytes(
		"AI_IMAGE_MAX_FILE_BYTES",
		c.AIImageMaxFileBytes,
		defaultAIImageMaxFileBytes,
		1,
		aiImageDatabaseMaxFileBytes,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	maxWidth, err := parseMemoryInteger(
		"AI_IMAGE_MAX_WIDTH",
		c.AIImageMaxWidth,
		defaultAIImageMaxWidth,
		1,
		aiImageDatabaseMaxWidth,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	maxHeight, err := parseMemoryInteger(
		"AI_IMAGE_MAX_HEIGHT",
		c.AIImageMaxHeight,
		defaultAIImageMaxHeight,
		1,
		aiImageDatabaseMaxHeight,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	maxPixels, err := parseAIImageBytes(
		"AI_IMAGE_MAX_PIXELS",
		c.AIImageMaxPixels,
		defaultAIImageMaxPixels,
		1,
		aiImageDatabaseMaxPixels,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	unboundTTL, err := parseMemoryDuration(
		"AI_IMAGE_UNBOUND_TTL",
		c.AIImageUnboundTTL,
		defaultAIImageUnboundTTL,
		minAIImageUnboundTTL,
		maxAIImageUnboundTTL,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	boundTTL, err := parseMemoryDuration(
		"AI_IMAGE_BOUND_TTL",
		c.AIImageBoundTTL,
		defaultAIImageBoundTTL,
		minAIImageBoundTTL,
		maxAIImageBoundTTL,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	deleteDelay, err := parseMemoryDuration(
		"AI_IMAGE_DELETE_DELAY",
		c.AIImageDeleteDelay,
		defaultAIImageDeleteDelay,
		minAIImageDeleteDelay,
		maxAIImageDeleteDelay,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	cleanupInterval, err := parseMemoryDuration(
		"AI_IMAGE_CLEANUP_INTERVAL",
		c.AIImageCleanupInterval,
		defaultAIImageCleanupInterval,
		minAIImageCleanupInterval,
		maxAIImageCleanupInterval,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	cleanupBatchSize, err := parseMemoryInteger(
		"AI_IMAGE_CLEANUP_BATCH_SIZE",
		c.AIImageCleanupBatchSize,
		defaultAIImageCleanupBatchSize,
		1,
		maxAIImageCleanupBatchSize,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	cleanupLeaseTTL, err := parseMemoryDuration(
		"AI_IMAGE_CLEANUP_LEASE_TTL",
		c.AIImageCleanupLeaseTTL,
		defaultAIImageCleanupLeaseTTL,
		minAIImageCleanupLeaseTTL,
		maxAIImageCleanupLeaseTTL,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	cleanupRetryBase, err := parseMemoryDuration(
		"AI_IMAGE_CLEANUP_RETRY_BASE",
		c.AIImageCleanupRetryBase,
		defaultAIImageCleanupRetryBase,
		minAIImageCleanupRetryBase,
		maxAIImageCleanupRetryBase,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	cleanupRetryMax, err := parseMemoryDuration(
		"AI_IMAGE_CLEANUP_RETRY_MAX",
		c.AIImageCleanupRetryMax,
		defaultAIImageCleanupRetryMax,
		minAIImageCleanupRetryBase,
		maxAIImageCleanupRetryMax,
	)
	if err != nil {
		return AIImageConfig{}, err
	}
	if cleanupRetryMax < cleanupRetryBase {
		return AIImageConfig{}, fmt.Errorf(
			"AI_IMAGE_CLEANUP_RETRY_MAX must not be less than AI_IMAGE_CLEANUP_RETRY_BASE",
		)
	}

	previewTTL, err := parseMemoryDuration(
		"AI_IMAGE_PREVIEW_TTL",
		c.AIImagePreviewTTL,
		defaultAIImagePreviewTTL,
		minAIImagePreviewTTL,
		maxAIImagePreviewTTL,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	internalReadTTL, err := parseMemoryDuration(
		"AI_IMAGE_INTERNAL_READ_TTL",
		c.AIImageInternalReadTTL,
		defaultAIImageInternalReadTTL,
		minAIImageInternalReadTTL,
		maxAIImageInternalReadTTL,
	)
	if err != nil {
		return AIImageConfig{}, err
	}

	return AIImageConfig{
		MaxImagesPerMessage: maxImagesPerMessage,
		MaxFileBytes:        maxFileBytes,
		MaxWidth:            maxWidth,
		MaxHeight:           maxHeight,
		MaxPixels:           maxPixels,
		UnboundTTL:          unboundTTL,
		BoundTTL:            boundTTL,
		DeleteDelay:         deleteDelay,
		CleanupInterval:     cleanupInterval,
		CleanupBatchSize:    cleanupBatchSize,
		CleanupLeaseTTL:     cleanupLeaseTTL,
		CleanupRetryBase:    cleanupRetryBase,
		CleanupRetryMax:     cleanupRetryMax,
		PreviewTTL:          previewTTL,
		InternalReadTTL:     internalReadTTL,
	}, nil
}

// parseAIImageBytes 解析带上下界的图片字节数配置。
//
// 图片大小与像素上限对应数据库的 bigint 列，所以这里用 64 位整数解析；
// 错误只包含环境变量名和固定区间，不回显用户提供的原始文本。
func parseAIImageBytes(
	name string,
	rawValue string,
	defaultValue int64,
	minValue int64,
	maxValue int64,
) (int64, error) {
	rawValue = strings.TrimSpace(rawValue)
	if rawValue == "" {
		return defaultValue, nil
	}

	value, err := strconv.ParseInt(rawValue, 10, 64)
	if err != nil || value < minValue || value > maxValue {
		return 0, fmt.Errorf(
			"%s must be an integer between %d and %d",
			name,
			minValue,
			maxValue,
		)
	}

	return value, nil
}

// validateObjectStorageEndpoint 要求 SDK 地址只包含主机和可选端口。
func validateObjectStorageEndpoint(
	name string,
	endpoint string,
) error {
	if strings.Contains(endpoint, "://") ||
		strings.ContainsAny(endpoint, "/?#") {
		return fmt.Errorf(
			"%s must contain only host and optional port",
			name,
		)
	}

	return nil
}

func getEnv(
	key string,
	defaultValue string,
) string {

	value := os.Getenv(key)

	if value == "" {

		return defaultValue

	}

	return value
}
