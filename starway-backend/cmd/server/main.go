package main

import (
	"context"
	"crypto/sha256" // 计算对象存储身份摘要，作为锁资源名。
	"encoding/hex"  // 输出固定 64 位小写十六进制摘要。
	"errors"
	"fmt" // 拼接带长度前缀的身份输入。
	"net/http"
	"os"
	"os/signal"
	"strings" // 端点大小写归一化。
	"syscall"
	"time"

	"github.com/redis/go-redis/v9" // 创建缓存、限流与健康探测共享的 Redis 客户端。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 调用并探测可选 Python Runtime。
	"github.com/wxw-wxw-wxw/starway/internal/cache"        // 缓存上下文并在业务写入后失效旧值。
	"github.com/wxw-wxw-wxw/starway/internal/config"
	"github.com/wxw-wxw-wxw/starway/internal/database"
	"github.com/wxw-wxw-wxw/starway/internal/distributedlock" // 复用任务 14 的租约锁原语。
	"github.com/wxw-wxw-wxw/starway/internal/handler"
	"github.com/wxw-wxw-wxw/starway/internal/health" // 跟踪可选 Redis 依赖状态。
	"github.com/wxw-wxw-wxw/starway/internal/logger"
	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 按受信代理网段解析客户端地址。
	"github.com/wxw-wxw-wxw/starway/internal/password"
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit" // 受限入口的集中准入与严格本地回退。
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/router"
	"github.com/wxw-wxw-wxw/starway/internal/service"
	"github.com/wxw-wxw-wxw/starway/internal/storage" // 连接 S3 兼容对象存储并保存提交附件。
	"github.com/wxw-wxw-wxw/starway/internal/token"

	"go.uber.org/zap"
)

const (
	databaseHealthCheckInterval = 30 * time.Second

	databaseHealthCheckTimeout = 5 * time.Second

	objectStorageHealthCheckInterval = 30 * time.Second

	objectStorageHealthCheckTimeout = 5 * time.Second

	redisHealthCheckInterval = 30 * time.Second

	agentRunCleanupInterval = time.Minute

	agentRunCleanupBatchSize = service.DefaultAgentRunCleanupBatchSize

	// orphanCleanupReleaseTimeout 是释放租约的独立超时：即使父上下文已因进程退出而取消，
	// 也要在共享 Redis 客户端关闭前尽力释放，避免锁白占到 TTL 自然过期。
	orphanCleanupReleaseTimeout = 5 * time.Second
)

// clarificationSourceReaderAdapter 把来源读取仓储适配成业务层的最小预检接口。
//
// 预检只回答"这个来源当前是否可用"：它**不**构造请求、也不替代创建事务内的
// 权威判定（URL 会话一致性、来源资格、有序图片与幂等指纹都在写事务里做）。
type clarificationSourceReaderAdapter struct {
	repository *repository.ClarificationContextRepository
}

func (a clarificationSourceReaderAdapter) VerifyContinuationSource(
	ctx context.Context,
	userID string,
	conversationID string,
	sourceRunID string,
) error {
	_, err := a.repository.LoadContinuationSource(
		ctx,
		userID,
		conversationID,
		sourceRunID,
		repository.MaxContinuationRequiredMessageIDs,
	)
	return err
}

func main() {

	cfg := config.Load()

	appLogger := logger.New()

	defer appLogger.Sync()

	dbPool, err := database.NewPostgres(
		cfg.DatabaseURL,
	)

	if err != nil {

		appLogger.Error(
			"database connection failed",
			zap.Error(err),
		)

		return
	}

	defer dbPool.Close()

	appLogger.Info(
		"database connected",
	)
	databaseHealth := database.NewHealthTrackedDatabase(dbPool)
	databaseCheckContext, cancelDatabaseCheck := context.WithTimeout(
		context.Background(),
		databaseHealthCheckTimeout,
	)
	if err := databaseHealth.CheckHealth(databaseCheckContext); err != nil {
		appLogger.Warn(
			"database health probe failed; server starting unavailable",
			zap.Error(err),
		)
	}
	cancelDatabaseCheck()

	redisConfig, redisConfigErr := cfg.ValidatedRedis()

	// Redis 在本任务里是一项应就绪的依赖：即便没有配置 REDIS_URL，限流也从第一个
	// 请求起退回进程内严格额度，上下文读回退 PostgreSQL。/health 因此必须如实显示
	// unavailable（整体 degraded），而不是 disabled 的完整健康。
	redisHealth := health.NewRedisHealth(
		nil,
		true,
	)

	var redisClient *redis.Client
	var redisContextCache *cache.RedisContextCache
	var contextCache cache.ContextCache

	if redisConfigErr != nil {
		appLogger.Warn(
			"invalid Redis configuration; context reads use PostgreSQL and rate limiting uses the in-process strict fallback",
			zap.Error(redisConfigErr),
		)
	} else if !redisConfig.Enabled {
		appLogger.Warn(
			"redis is not configured; context reads use PostgreSQL and rate limiting uses the in-process strict fallback",
		)
	} else {
		redisClient, err = cache.NewRedisClientFromURL(
			redisConfig.URL,
			redisConfig.ConnectTimeout,
			redisConfig.ReadTimeout,
		)
		if err != nil {
			appLogger.Warn(
				"invalid Redis client configuration; context reads use PostgreSQL and rate limiting uses the in-process strict fallback",
			)
		} else {
			// 上下文缓存、限流令牌桶与健康探测共用这一个连接池。关闭职责只在这里，
			// 而且只关一次：缓存适配器与令牌桶都不持有连接池，也不各自关闭。
			defer func() {
				if closeErr := redisClient.Close(); closeErr != nil {
					appLogger.Warn("redis client close failed", zap.Error(closeErr))
				}
			}()

			redisContextCache = cache.NewRedisContextCache(
				redisClient,
				redisHealth,
			)
			contextCache = redisContextCache
			redisHealth.SetPinger(redisContextCache)
			checkTimeout := redisConfig.ConnectTimeout + redisConfig.ReadTimeout
			checkContext, cancelCheck := context.WithTimeout(
				context.Background(),
				checkTimeout,
			)
			if checkErr := redisHealth.CheckHealth(checkContext); checkErr != nil {
				appLogger.Warn(
					"redis unavailable; server starting in degraded mode",
					zap.Error(checkErr),
				)
			} else {
				appLogger.Info("redis connected")
			}
			cancelCheck()
		}
	}
	if contextCache != nil {
		memoryConfig, memoryConfigErr := cfg.ValidatedMemory()
		if memoryConfigErr != nil {
			appLogger.Warn(
				"invalid G7 cache TTL configuration; using defaults",
			)
		} else {
			contextCache = cache.NewContextCacheWithTTLs(
				contextCache,
				cache.ContextCacheTTLs{
					Profile:    memoryConfig.ProfileCacheTTL,
					Pin:        memoryConfig.PinCacheTTL,
					Overview:   memoryConfig.OverviewCacheTTL,
					MainRecent: memoryConfig.MainRecentCacheTTL,
					SideRecent: memoryConfig.SideRecentCacheTTL,
				},
			)
		}
	}

	// 限流与准入属于基础设施，先建好再注入各业务服务。准入密钥使用 JWT_SECRET：
	// 桶键里的主体摘要是 HMAC，密钥与令牌签名同源，且不进入日志与响应。有共享
	// Redis 客户端时优先用任务 7 的令牌桶，否则从第一个请求起就用严格本地额度：
	// 本地不提供跨实例总量，三个总量作用域会返回 503，而不是被放行。
	rateLimitConfig, err := cfg.ValidatedRateLimit()

	if err != nil {

		appLogger.Error(
			"rate limit configuration invalid",
			zap.Error(err),
		)

		return
	}

	trustedProxyPrefixes, err := cfg.ValidatedTrustedProxyCIDRs()

	if err != nil {

		appLogger.Error(
			"trusted proxy configuration invalid",
			zap.Error(err),
		)

		return
	}

	localLimiter, err := ratelimit.NewLocalLimiter(
		rateLimitConfig.LocalMaxEntries,
	)

	if err != nil {

		appLogger.Error(
			"local rate limiter initialization failed",
			zap.Error(err),
		)

		return
	}

	// 有共享客户端时限流优先走 Redis 令牌桶；没有（未配置或配置非法）时保持 nil，
	// 从第一个请求起就走本地严格额度。令牌桶的状态上报走带日志的包装器：它只在
	// 状态翻转时记录，并且同时说明两种回退；健康探测本身仍由原始 redisHealth 负责。
	var redisPrimary ratelimit.PrimaryEvaluator

	if redisClient != nil {
		redisTokenBucket, bucketErr := ratelimit.NewRedisTokenBucket(
			redisClient,
			redisRateLimitStatus{
				health: redisHealth,
				logger: appLogger,
			},
			rateLimitConfig.Namespace,
		)
		if bucketErr != nil {
			appLogger.Error(
				"redis rate limit bucket initialization failed",
				zap.Error(bucketErr),
			)

			return
		}

		redisPrimary = redisTokenBucket
	}

	admissionService, err := ratelimit.NewAdmissionService(
		rateLimitConfig,
		[]byte(cfg.JWTSecret),
		ratelimit.NewFallbackLimiter(
			redisPrimary,
			localLimiter,
		),
	)

	if err != nil {

		appLogger.Error(
			"admission initialization failed",
			zap.Error(err),
		)

		return
	}

	clientAddressResolver := middleware.NewTrustedProxyResolver(
		trustedProxyPrefixes,
	)

	userRepository := repository.NewUserRepository(
		dbPool,
	)

	courseRepository := repository.NewCourseRepository(
		dbPool,
	)

	enrollmentRepository :=
		repository.NewEnrollmentRepository(
			dbPool,
		)

	lessonRepository := repository.NewLessonRepository(
		dbPool,
	)

	lessonProgressRepository :=
		repository.NewLessonProgressRepository(
			dbPool,
		)

	assignmentRepository := repository.NewAssignmentRepository(
		dbPool,
	)

	conversationRepository := repository.NewConversationRepository(
		dbPool,
	)

	conversationPinRepository := repository.NewConversationPinRepository(
		dbPool,
	)

	learningProfileRepository := repository.NewLearningProfileRepository(
		dbPool,
	)

	learningEventRepository := repository.NewLearningEventRepository(
		dbPool,
	)

	// 复习结算在事务里只入队一条待向量化任务：领任务、调模型、写回向量都由
	// 后台补齐服务在事务之外完成。
	learningEventEmbeddingRepository := repository.NewLearningEventEmbeddingRepository(
		dbPool,
	)

	learningEventExtractionRepository := repository.NewLearningEventExtractionRepository(
		dbPool,
	)

	// 复习计划服务要和仓储一起先建好：学习事件提取服务在构造时就需要注入
	// 可信负向事件的收紧能力，装配顺序不能倒过来。
	reviewPlanRepository := repository.NewReviewPlanRepository(
		dbPool,
	)

	reviewPlanService := service.NewReviewPlanService(
		userRepository,
		reviewPlanRepository,
	)

	// 复习会话服务既给公开复习接口用，也给复习运行的分流处理器用：
	// 两者共用同一份状态机，不各自维护一套会话状态。
	reviewSessionRepository := repository.NewReviewSessionRepository(
		dbPool,
	)

	reviewSessionService, err := service.NewReviewSessionService(
		userRepository,
		reviewSessionRepository,
		admissionService,
	)

	if err != nil {

		appLogger.Error(
			"review session service initialization failed",
			zap.Error(err),
		)

		return
	}

	agentRunRepository := repository.NewAgentRunRepository(
		dbPool,
	)

	// 轻量步骤写入器与通用补问来源读取器：复用同一个连接池，不新建第二套连接。
	// 任务 15 只做**最小装配**：不实现模型工厂、不加环境开关、不改默认路径。
	agentRunStepRepository := repository.NewAgentRunStepRepository(
		dbPool,
	)

	clarificationContextRepository := repository.NewClarificationContextRepository(
		dbPool,
	)

	sideInteractionRepository := repository.NewSideInteractionRepository(
		dbPool,
	)

	contextSummaryRepository := repository.NewContextSummaryRepository(
		dbPool,
		contextCache,
	)

	submissionRepository := repository.NewSubmissionRepository(
		dbPool,
	)

	attachmentRepository := repository.NewAttachmentRepository(
		dbPool,
	)

	objectStorageConfig, err := cfg.ValidatedObjectStorage()
	if err != nil {
		appLogger.Error(
			"invalid object storage configuration",
			zap.Error(err),
		)
		return
	}

	s3ObjectStorage, err := storage.NewS3ObjectStorage(
		storage.S3Config{
			Endpoint:       objectStorageConfig.Endpoint,
			PublicEndpoint: objectStorageConfig.PublicEndpoint,
			AccessKey:      objectStorageConfig.AccessKey,
			SecretKey:      objectStorageConfig.SecretKey,
			Bucket:         objectStorageConfig.Bucket,
			Region:         objectStorageConfig.Region,
			UseSSL:         objectStorageConfig.UseSSL,
			PublicUseSSL:   objectStorageConfig.PublicUseSSL,
		},
	)
	if err != nil {
		appLogger.Error(
			"object storage initialization failed",
			zap.Error(err),
		)
		return
	}
	objectStorage := storage.NewHealthTrackedObjectStorage(s3ObjectStorage)

	storageCheckContext, cancelStorageCheck := context.WithTimeout(
		context.Background(),
		objectStorageHealthCheckTimeout,
	)
	if err := objectStorage.CheckBucket(storageCheckContext); err != nil {
		appLogger.Warn(
			"object storage unavailable; server starting in degraded mode",
			zap.Error(err),
		)
	} else {
		appLogger.Info("object storage connected")
	}
	cancelStorageCheck()

	aiImageConfig, err := cfg.ValidatedAIImage()
	if err != nil {
		appLogger.Error(
			"invalid ai image configuration",
			zap.Error(err),
		)
		return
	}

	aiImageRepository := repository.NewAIImageRepository(
		dbPool,
	)

	// 澄清仓储复用唯一的 PostgreSQL 连接池：回答澄清要在一个事务里解决澄清、
	// 写两条消息、建继续运行并延期原图，这个原子方法就在这个仓储上；装配层因此
	// 不必再注入别的仓储，也不新建第二个连接池。
	imageClarificationRepository := repository.NewImageClarificationRepository(
		dbPool,
	)

	// 图片服务与提交附件共用同一个对象存储包装器：健康状态只跟踪一处，
	// 不额外创建第二个 S3 客户端。
	aiImageService, err := service.NewAIImageService(
		aiImageRepository,
		objectStorage,
		aiImageServiceOptionsFromConfig(aiImageConfig),
	)
	if err != nil {
		appLogger.Error(
			"ai image service initialization failed",
			zap.Error(err),
		)
		return
	}

	// 图片清理的两个通道共用同一个图片仓储、同一个对象存储包装器与同一个上下文缓存：
	// 数据库通道负责到期记录的领取、对象删除与墓碑，孤儿通道负责扫描对象存储里没有
	// 数据库记录的图片对象。这里只构造服务，周期调度由后面的监控统一驱动。
	aiImageCleanupService, err := service.NewAIImageCleanupService(
		aiImageRepository,
		objectStorage,
		contextCache,
		aiImageCleanupServiceOptionsFromConfig(aiImageConfig),
	)
	if err != nil {
		appLogger.Error(
			"ai image cleanup service initialization failed",
			zap.Error(err),
		)
		return
	}

	aiImageOrphanCleanupService, err := service.NewAIImageOrphanCleanupService(
		aiImageRepository,
		objectStorage,
		aiImageOrphanCleanupServiceOptionsFromConfig(aiImageConfig),
	)
	if err != nil {
		appLogger.Error(
			"ai image orphan cleanup service initialization failed",
			zap.Error(err),
		)
		return
	}

	runtimeConfig, err := cfg.ValidatedAgentRuntime()
	if err != nil {
		appLogger.Error(
			"invalid agent runtime configuration; AI runtime disabled",
			zap.Error(err),
		)
		fallbackConfig, fallbackErr := (&config.Config{}).ValidatedAgentRuntime()
		if fallbackErr != nil {
			appLogger.Error(
				"agent runtime fallback configuration failed",
				zap.Error(fallbackErr),
			)
			return
		}
		runtimeConfig = fallbackConfig
	}

	// 复习后台任务只修正状态、不碰计划：配置非法时退回默认节奏继续提供传统业务，
	// 默认判定窗口比出题和评价的超时都长，不会误伤进行中的复习。
	reviewConfig, reviewConfigErr := cfg.ValidatedReview()
	if reviewConfigErr != nil {
		appLogger.Error(
			"invalid review background task configuration; using defaults",
			zap.Error(reviewConfigErr),
		)
		fallbackReviewConfig, fallbackReviewErr := (&config.Config{}).ValidatedReview()
		if fallbackReviewErr != nil {
			appLogger.Error(
				"review background task fallback configuration failed",
				zap.Error(fallbackReviewErr),
			)
			return
		}
		reviewConfig = fallbackReviewConfig
	}

	runtimeHealth := agentruntime.NewHealthTrackedClient(nil)
	defer runtimeHealth.Close()
	if runtimeConfig.Enabled {
		runtimeClient, clientErr := agentruntime.NewClient(runtimeConfig)
		if clientErr != nil {
			appLogger.Error(
				"agent runtime initialization failed; AI runtime unavailable",
				zap.Error(clientErr),
			)
		} else {
			runtimeHealth = agentruntime.NewHealthTrackedClient(runtimeClient)
			checkContext, cancelCheck := context.WithTimeout(
				context.Background(),
				runtimeConfig.HealthCheckTimeout,
			)
			if checkErr := runtimeHealth.CheckHealth(checkContext); checkErr != nil {
				appLogger.Warn(
					"agent runtime unavailable; server starting in degraded mode",
					zap.Error(checkErr),
				)
			} else {
				appLogger.Info("agent runtime connected")
			}
			cancelCheck()
		}
	}

	dualPathConfig, dualPathConfigErr := cfg.ValidatedDualPath()
	if dualPathConfigErr != nil {
		// 新能力配置错误只关闭双路径准入，不能连带关闭仍可用的 legacy Runtime。
		appLogger.Warn("dual-path configuration invalid; new path unavailable")
		dualPathConfig = config.DualPathConfig{Enabled: false}
	}
	dualPathAdmission := service.NewDualPathAdmission(
		dualPathConfig,
		runtimeHealth,
		runtimeConfig.HealthCheckInterval,
		runtimeConfig.HealthCheckTimeout,
	)

	var contextSummaryService *service.ContextSummaryService
	var contextSummaryClient *agentruntime.ContextSummaryClient
	var contextSummaryMemoryClient *agentruntime.MemoryClient
	var learningEventIngestionService *service.LearningEventIngestionService
	var learningEventEmbeddingService *service.LearningEventEmbeddingService
	var learningEventClient *agentruntime.LearningEventClient
	var learningEventMemoryClient *agentruntime.MemoryClient
	if runtimeConfig.Enabled {
		contextSummaryClient, err = agentruntime.NewContextSummaryClient(runtimeConfig)
		if err != nil {
			appLogger.Warn(
				"context summary runtime client unavailable; summary generation is temporarily disabled",
				zap.Error(err),
			)
		} else {
			defer contextSummaryClient.Close()
			contextSummaryMemoryClient, err = agentruntime.NewMemoryClient(runtimeConfig)
			if err != nil {
				appLogger.Warn(
					"context summary embedding client unavailable; summary generation is temporarily disabled",
					zap.Error(err),
				)
			}
		}
		if contextSummaryClient != nil && contextSummaryMemoryClient != nil {
			contextSummaryService = service.NewContextSummaryService(
				contextSummaryRepository,
				contextSummaryClient,
				contextSummaryMemoryClient,
				appLogger,
			)
		}
		learningEventClient, err = agentruntime.NewLearningEventClient(runtimeConfig)
		if err != nil {
			appLogger.Warn(
				"learning event extraction client unavailable; completed answers will remain queued for recovery",
				zap.Error(err),
			)
		}
		learningEventMemoryClient, err = agentruntime.NewMemoryClient(runtimeConfig)
		if err != nil {
			appLogger.Warn(
				"learning event embedding client unavailable; completed answers will remain queued for recovery",
				zap.Error(err),
			)
		}
		if learningEventClient != nil && learningEventMemoryClient != nil {
			learningEventIngestionService = service.NewLearningEventIngestionService(
				learningEventExtractionRepository,
				learningEventClient,
				learningEventMemoryClient,
				learningEventRepository,
				appLogger,
				service.LearningEventReviewDependencies{
					Tightener: reviewPlanService,
				},
			)
		}
		// 向量补齐服务只需要向量客户端：复习结算入队的任务在抽取客户端不可用时
		// 依然能补齐，少一个依赖就少一类"事件已入库但永远没有向量"的悬挂。
		if learningEventMemoryClient != nil {
			learningEventEmbeddingService, err = service.NewLearningEventEmbeddingService(
				learningEventEmbeddingRepository,
				learningEventMemoryClient,
				reviewConfig.EmbeddingScanInterval,
				reviewConfig.EmbeddingBatchSize,
				appLogger,
			)
			if err != nil {
				appLogger.Warn(
					"learning event embedding worker unavailable; review events remain queued for recovery",
					zap.Error(err),
				)
				learningEventEmbeddingService = nil
			}
		}
	}
	if learningEventClient != nil {
		defer learningEventClient.Close()
	}
	if contextSummaryMemoryClient != nil {
		defer contextSummaryMemoryClient.Close()
	}
	if learningEventMemoryClient != nil {
		defer learningEventMemoryClient.Close()
	}

	passwordHasher := password.NewArgon2Hasher()

	authService := service.NewAuthService(
		userRepository,
		passwordHasher,
	)

	userService := service.NewUserService(
		userRepository,
	)

	// 已发布课程列表缓存复用上文的共享客户端与同一个健康探针：客户端已构造即注入，
	// 即使启动探测暂时失败也由请求路径自行降级与恢复；没有共享客户端时保持 nil，
	// 课程列表在实例内合并并限并发回源 PostgreSQL。缓存和回填锁共用同一连接池。
	var publishedCourseListCache cache.PublishedCourseListCache
	var publishedCourseListLease *distributedlock.RedisLeaseLock

	if redisClient != nil {
		redisCourseListCache, courseListCacheErr :=
			cache.NewRedisPublishedCourseListCache(
				redisClient,
				cache.DefaultPublishedCourseListCacheNamespace,
				redisHealth,
			)
		if courseListCacheErr != nil {
			appLogger.Warn(
				"published course list cache initialization failed; course lists read from PostgreSQL",
				zap.Error(courseListCacheErr),
			)
		} else {
			publishedCourseListCache = redisCourseListCache
			lease, leaseErr := distributedlock.NewRedisLeaseLock(
				redisClient,
				cache.DefaultPublishedCourseListCacheNamespace+":refill",
				redisHealth,
			)
			if leaseErr != nil {
				appLogger.Warn("published course list lease initialization failed", zap.Error(leaseErr))
			} else {
				publishedCourseListLease = lease
			}
		}
	}

	courseService := service.NewCourseServiceWithPublishedListCache(
		userRepository,
		courseRepository,
		publishedCourseListCache,
		appLogger,
		publishedCourseListLease,
	)

	enrollmentService := service.NewEnrollmentService(
		userRepository,
		enrollmentRepository,
	)

	lessonService := service.NewLessonService(
		userRepository,
		courseRepository,
		lessonRepository,
		enrollmentRepository,
	)

	lessonProgressService :=
		service.NewLessonProgressService(
			userRepository,
			lessonRepository,
			courseRepository,
			enrollmentRepository,
			lessonProgressRepository,
		)

	assignmentService := service.NewAssignmentService(
		userRepository,
		courseRepository,
		assignmentRepository,
		enrollmentRepository,
	)

	submissionService := service.NewSubmissionService(
		userRepository,
		assignmentRepository,
		courseRepository,
		enrollmentRepository,
		submissionRepository,
		objectStorage,
		service.SubmissionDownloadDependencies{
			AttachmentReader:          attachmentRepository,
			AttachmentReferenceReader: attachmentRepository,
			DownloadTTL:               objectStorageConfig.DownloadTTL,
		},
	)

	conversationService, err := service.NewConversationService(
		userRepository,
		conversationRepository,
		agentRunRepository,
		admissionService,
		conversationImageOptionsFromConfig(aiImageConfig),
		contextCache,
	)

	if err != nil {

		appLogger.Error(
			"conversation service initialization failed",
			zap.Error(err),
		)

		return
	}

	conversationPinService := service.NewConversationPinService(
		userRepository,
		conversationPinRepository,
		contextCache,
	)

	learningProfileService := service.NewLearningProfileService(
		userRepository,
		learningProfileRepository,
		contextCache,
	)

	learningEventService := service.NewLearningEventService(
		userRepository,
		learningEventRepository,
	)

	sideInteractionService, err := service.NewSideInteractionService(
		userRepository,
		sideInteractionRepository,
		admissionService,
		contextCache,
	)

	if err != nil {

		appLogger.Error(
			"side interaction service initialization failed",
			zap.Error(err),
		)

		return
	}

	var agentRunStreamRepository service.AgentRunStreamRepository = agentRunRepository
	var sideInteractionStreamRepository service.SideInteractionStreamRepository = sideInteractionRepository
	if contextSummaryService != nil {
		agentRunStreamRepository = service.WithContextSummaryNotifications(
			agentRunStreamRepository,
			contextSummaryService,
		)
		sideInteractionStreamRepository = service.WithSideContextSummaryNotifications(
			sideInteractionStreamRepository,
			contextSummaryService,
		)
	}

	// 读图依赖全部复用装配里已有的实例：视觉仓储就是图片仓储，签名器就是图片
	// 服务用的那个健康跟踪对象存储包装器（不建第二个 S3 客户端），读取有效期
	// 由已验证的图片配置映射而来，服务层不读环境变量。澄清完成能力显式注入
	// 运行仓储：needs_clarification 的原子完成路径缺了它会失败关闭，学生就
	// 永远拿不到澄清编号；这里复用运行仓储上已有的单事务方法，不新建仓储。
	// 通用补问来源预检：把仓储的只读来源读取适配成业务层的最小预检接口。
	conversationService = conversationService.WithClarificationSourceReader(
		clarificationSourceReaderAdapter{repository: clarificationContextRepository},
	)
	conversationService = conversationService.WithDualPathAdmission(dualPathAdmission)

	agentRunStreamService := service.NewAgentRunStreamService(
		agentRunStreamRepository,
		runtimeHealth,
		runtimeConfig,
		conversationPinRepository,
		service.AgentRunStreamDependencies{
			ContextCache:            contextCache,
			VisionRepository:        aiImageRepository,
			ClarificationRepository: agentRunRepository,
			InternalImageSigner:     objectStorage,
			VisionOptions:           agentRunVisionOptionsFromConfig(aiImageConfig),
			// 轻量步骤写入器：dual_path 的 step 事件缺了它会失败关闭。
			StepRepository: agentRunStepRepository,
			// 双路径主线运行的原子完成能力：dual_path 收到主结果时缺了它失败关闭。
			MainRunFinalizer: agentRunRepository,
			// 通用补问来源链事实：带来源的运行在装配缺失时固定失败关闭。
			ContinuationFacts: clarificationContextRepository,
			// 提问与流服务共享同一个账号/健康快照准入对象；新能力默认关闭。
			DualPathAdmission: dualPathAdmission,
		},
	)

	sideInteractionStreamService := service.NewSideInteractionStreamService(
		sideInteractionStreamRepository,
		runtimeHealth,
		runtimeConfig,
		conversationPinRepository,
		contextCache,
	)

	unifiedAgentRunStreamService := service.NewUnifiedAgentRunStreamService(
		agentRunRepository,
		agentRunStreamService,
		sideInteractionStreamService,
	)

	agentRunStreamHandler := handler.NewAgentRunStreamHandler(
		unifiedAgentRunStreamService,
		appLogger,
	)

	// 复习运行复用统一流式地址：分流处理器先看运行模式，复习运行交给
	// 复习编排，其他运行原样回落给通用处理器。
	reviewAgentStreamService := service.NewReviewAgentStreamService(
		reviewSessionService,
		runtimeHealth,
		runtimeConfig,
		reviewPlanRepository,
	)

	reviewAgentStreamHandler := handler.NewReviewAgentStreamHandler(
		agentRunRepository,
		agentRunStreamHandler,
		reviewAgentStreamService,
		appLogger,
	)

	agentRunCleanupService, err := service.NewAgentRunCleanupService(
		agentRunRepository,
		runtimeConfig.PendingStartTTL,
		agentRunCleanupBatchSize,
		contextCache,
	)
	if err != nil {
		appLogger.Error(
			"agent run cleanup initialization failed",
			zap.Error(err),
		)
		return
	}

	// 复习回收复用会话仓储里同一套超时回收：它只修正状态、不删数据、不推进计划。
	reviewCleanupService, err := service.NewReviewCleanupService(
		reviewSessionRepository,
		reviewConfig.RunStaleTTL,
		reviewConfig.CleanupBatchSize,
	)
	if err != nil {
		appLogger.Error(
			"review cleanup initialization failed",
			zap.Error(err),
		)
		return
	}

	accessTokenTTL, err := time.ParseDuration(
		cfg.JWTAccessTokenTTL,
	)

	if err != nil {

		appLogger.Error(
			"invalid access token ttl",
			zap.String(
				"value",
				cfg.JWTAccessTokenTTL,
			),
			zap.Error(err),
		)

		return
	}

	tokenManager, err := token.NewManager(
		cfg.JWTSecret,
		accessTokenTTL,
	)

	if err != nil {

		appLogger.Error(
			"token manager initialization failed",
			zap.Error(err),
		)

		return
	}
	authSessionConfig, err := cfg.ValidatedAuthSession()

	if err != nil {

		appLogger.Error(
			"auth session configuration invalid",
			zap.Error(err),
		)

		return
	}

	authSessionRepository := repository.NewAuthSessionRepository(
		dbPool,
	)

	sessionLoginService := service.NewSessionLoginService(
		authService,
		authSessionRepository,
		tokenManager,
	)

	refreshService, err := service.NewRefreshService(
		authSessionRepository,
		tokenManager,
		admissionService,
		authSessionConfig.RefreshConcurrencyWindow,
	)

	if err != nil {

		appLogger.Error(
			"refresh service initialization failed",
			zap.Error(err),
		)

		return
	}

	// 退出与改密码走独立的账号安全服务：改密的“更新哈希＋撤销全部会话”由仓储的
	// 单事务原语完成，处理器只负责校验请求、映射错误与清除 Cookie。
	accountSecurityService := service.NewAccountSecurityService(
		userRepository,
		authSessionRepository,
		passwordHasher,
	)

	authHandler, err := handler.NewAuthHandler(
		authService,
		sessionLoginService,
		refreshService,
		accountSecurityService,
		admissionService,
		clientAddressResolver,
		handler.AuthSettings{
			AllowedOrigin: authSessionConfig.PublicOrigin,

			Production: authSessionConfig.UsesProductionCookies(),
		},
		appLogger,
	)

	if err != nil {

		appLogger.Error(
			"auth handler initialization failed",
			zap.Error(err),
		)

		return
	}

	userHandler := handler.NewUserHandler(
		userService,
		appLogger,
	)

	courseHandler := handler.NewCourseHandler(
		courseService,
		appLogger,
	)

	enrollmentHandler := handler.NewEnrollmentHandler(
		enrollmentService,
		appLogger,
	)

	lessonHandler := handler.NewLessonHandler(
		lessonService,
		appLogger,
	)

	lessonProgressHandler :=
		handler.NewLessonProgressHandler(
			lessonProgressService,
			appLogger,
		)

	assignmentHandler := handler.NewAssignmentHandler(
		assignmentService,
		appLogger,
	)

	submissionHandler := handler.NewSubmissionHandler(
		submissionService,
		appLogger,
	)

	aiImageHandler, err := handler.NewAIImageHandler(
		aiImageService,
		aiImageHandlerSettingsFromConfig(aiImageConfig),
		appLogger,
	)
	if err != nil {
		appLogger.Error(
			"ai image handler initialization failed",
			zap.Error(err),
		)
		return
	}

	// 澄清服务复用已验证的图片配置与装配里已有的上下文缓存：延期周期与上传绑定
	// 原图用的是同一个配置值，缓存失效也是同一套作用域，不新建缓存层。周期非法时
	// 服务层构造器直接拒绝，不退回"澄清回答不延期原图"。
	imageClarificationService, err := service.NewImageClarificationService(
		imageClarificationRepository,
		service.ImageClarificationDependencies{
			ContextCache: contextCache,
			BoundTTL:     aiImageConfig.BoundTTL,
		},
	)
	if err != nil {
		appLogger.Error(
			"image clarification service initialization failed",
			zap.Error(err),
		)
		return
	}

	imageClarificationHandler, err := handler.NewImageClarificationHandler(
		imageClarificationService,
		appLogger,
	)
	if err != nil {
		appLogger.Error(
			"image clarification handler initialization failed",
			zap.Error(err),
		)
		return
	}

	healthHandler := handler.NewHealthHandler(
		databaseHealth,
		objectStorage,
		runtimeHealth,
		redisHealth,
	)

	conversationHandler := handler.NewConversationHandler(
		conversationService,
		appLogger,
	)

	conversationPinHandler := handler.NewConversationPinHandler(
		conversationPinService,
		appLogger,
	)

	learningProfileHandler := handler.NewLearningProfileHandler(
		learningProfileService,
		appLogger,
	)

	learningEventHandler := handler.NewLearningEventHandler(
		learningEventService,
		appLogger,
	)

	reviewPlanHandler := handler.NewReviewPlanHandler(
		reviewPlanService,
		appLogger,
	)

	reviewSessionHandler := handler.NewReviewSessionHandler(
		reviewSessionService,
		appLogger,
	)

	sideInteractionHandler := handler.NewSideInteractionHandler(
		sideInteractionService,
		appLogger,
	)

	// 生产入口：受保护路由使用数据库会话认证，令牌里的会话编号必须仍能查到
	// 未撤销、未到期的会话才放行；构造函数拒绝空的依赖，装配缺失在启动时就暴露。
	httpRouter, err := router.NewWithSessionAuth(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		sideInteractionHandler,
		healthHandler,
		conversationPinHandler,
		learningProfileHandler,
		learningEventHandler,
		reviewPlanHandler,
		reviewAgentStreamHandler,
		reviewSessionHandler,
		aiImageHandler,
		imageClarificationHandler,
		tokenManager,
		authSessionRepository,
		submissionHandler,
	)

	if err != nil {

		appLogger.Error(
			"router initialization failed",
			zap.Error(err),
		)

		return
	}

	server := &http.Server{
		Addr:    ":" + cfg.AppPort,
		Handler: httpRouter,
	}

	storageBackgroundContext, stopStorageBackgroundTasks := context.WithCancel(
		context.Background(),
	)
	var contextSummaryWorkerDone chan struct{}
	if contextSummaryService != nil {
		contextSummaryWorkerDone = make(chan struct{})
		go func() {
			defer close(contextSummaryWorkerDone)
			contextSummaryService.Run(storageBackgroundContext)
		}()
	}
	var learningEventWorkerDone chan struct{}
	if learningEventIngestionService != nil {
		learningEventWorkerDone = make(chan struct{})
		go func() {
			defer close(learningEventWorkerDone)
			learningEventIngestionService.Run(storageBackgroundContext)
		}()
	}
	var learningEventEmbeddingWorkerDone chan struct{}
	if learningEventEmbeddingService != nil {
		learningEventEmbeddingWorkerDone = make(chan struct{})
		go func() {
			defer close(learningEventEmbeddingWorkerDone)
			learningEventEmbeddingService.Run(storageBackgroundContext)
		}()
	}
	// 孤儿清理监控与图片清理监控的完成通道：只有真正启动监控时才创建，等待逻辑与
	// 其它后台工作器一致。它们与上面的等待块一起保证「监控结束（含释放租约）先于
	// 共享 Redis 客户端关闭」。
	var orphanCleanupWorkerDone chan struct{}
	var aiImageCleanupWorkerDone chan struct{}
	defer func() {
		stopStorageBackgroundTasks()
		if contextSummaryWorkerDone != nil {
			<-contextSummaryWorkerDone
		}
		if learningEventWorkerDone != nil {
			<-learningEventWorkerDone
		}
		if learningEventEmbeddingWorkerDone != nil {
			<-learningEventEmbeddingWorkerDone
		}
		if orphanCleanupWorkerDone != nil {
			<-orphanCleanupWorkerDone
		}
		if aiImageCleanupWorkerDone != nil {
			<-aiImageCleanupWorkerDone
		}
	}()
	go monitorObjectStorage(
		storageBackgroundContext,
		objectStorage,
		appLogger,
	)
	go monitorDatabase(
		storageBackgroundContext,
		databaseHealth,
		appLogger,
	)
	if redisHealth.Enabled() && redisContextCache != nil {
		go monitorRedis(
			storageBackgroundContext,
			redisHealth,
			redisHealthCheckInterval,
			redisConfig.ConnectTimeout+redisConfig.ReadTimeout,
			appLogger,
		)
	}
	go monitorAgentRuntime(
		storageBackgroundContext,
		runtimeHealth,
		runtimeConfig.HealthCheckInterval,
		runtimeConfig.HealthCheckTimeout,
		appLogger,
	)
	go monitorExpiredPendingRuns(
		storageBackgroundContext,
		agentRunCleanupService,
		agentRunCleanupInterval,
		appLogger,
	)
	go monitorStaleReviewRuns(
		storageBackgroundContext,
		reviewCleanupService,
		reviewConfig.CleanupInterval,
		appLogger,
	)

	if objectStorageConfig.OrphanCleanupEnabled {
		orphanCleanupService, err := service.NewOrphanCleanupService(
			objectStorage,
			attachmentRepository,
			objectStorageConfig.OrphanGracePeriod,
		)
		if err != nil {
			appLogger.Error(
				"invalid orphan cleanup configuration",
				zap.Error(err),
			)
			return
		}

		// 共享锁复用唯一的 Redis 客户端与同一个健康状态，不新建连接池、不重复关闭。
		// 只看客户端是否创建成功，不看启动探测结果：Redis 暂时不可用时监控照常存在，
		// 后续周期可以自动恢复。客户端缺失或锁构造失败时，孤儿清理暂停并只记录一次
		// 启动警告，服务器继续启动；绝不退化成无锁清理。
		locker, lockErr := newOrphanCleanupLocker(
			redisClient,
			redisHealth,
		)
		if lockErr != nil {
			appLogger.Warn(
				"orphan object cleanup paused; shared Redis lock is unavailable",
			)
		} else {
			orphanCleanupWorkerDone = make(chan struct{})

			go func() {
				defer close(orphanCleanupWorkerDone)

				monitorOrphanObjects(
					storageBackgroundContext,
					orphanCleanupService,
					locker,
					orphanCleanupMonitorConfig{
						cleanupInterval: objectStorageConfig.OrphanCleanupInterval,
						resource: orphanCleanupLockResource(
							objectStorageConfig.Endpoint,
							objectStorageConfig.Bucket,
							objectStorageConfig.Region,
							objectStorageConfig.UseSSL,
						),
						leaseTTL:       distributedlock.DefaultLeaseTTL,
						renewInterval:  distributedlock.DefaultRenewInterval,
						releaseTimeout: orphanCleanupReleaseTimeout,
					},
					appLogger,
				)
			}()
		}
	}

	// 图片清理监控复用唯一的共享 Redis 客户端与同一个健康状态，不看
	// OBJECT_STORAGE_ORPHAN_CLEANUP_ENABLED：清理到期图片与回收对象孤儿是图片
	// 生命周期的一部分。只看客户端是否创建成功，不看启动探测结果：Redis 暂时
	// 不可用时监控照常注册，后续周期可以自动恢复。客户端缺失或锁构造失败时，
	// 图片清理暂停并只记录一次启动警告，服务器继续启动；绝不退化成无锁清理。
	aiImageCleanupLocker, aiImageCleanupLockErr := newOrphanCleanupLocker(
		redisClient,
		redisHealth,
	)
	if aiImageCleanupLockErr != nil {
		appLogger.Warn(
			"ai image cleanup paused; shared Redis lock is unavailable",
		)
	} else {
		aiImageCleanupWorkerDone = make(chan struct{})

		go func() {
			defer close(aiImageCleanupWorkerDone)

			monitorAIImageCleanup(
				storageBackgroundContext,
				aiImageCleanupService,
				aiImageOrphanCleanupService,
				aiImageCleanupLocker,
				aiImageCleanupMonitorConfigFromConfig(
					aiImageConfig,
					aiImageCleanupLockResource(
						objectStorageConfig.Endpoint,
						objectStorageConfig.Bucket,
						objectStorageConfig.Region,
						objectStorageConfig.UseSSL,
					),
				),
				appLogger,
			)
		}()
	}

	serverErrCh := make(
		chan error,
		1,
	)

	go func() {

		appLogger.Info(
			"server starting",
			zap.String(
				"port",
				cfg.AppPort,
			),
		)

		err := server.ListenAndServe()

		if err != nil &&
			!errors.Is(
				err,
				http.ErrServerClosed,
			) {

			serverErrCh <- err

			return
		}

		serverErrCh <- nil
	}()

	signalCtx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)

	defer stop()

	select {

	case <-signalCtx.Done():

		appLogger.Info(
			"shutdown signal received",
		)

	case err := <-serverErrCh:

		if err != nil {

			appLogger.Error(
				"server failed",
				zap.Error(err),
			)
		}

		return
	}

	shutdownCtx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)

	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {

		appLogger.Error(
			"server shutdown failed",
			zap.Error(err),
		)

		return
	}

	if err := <-serverErrCh; err != nil {

		appLogger.Error(
			"server stopped unexpectedly",
			zap.Error(err),
		)

		return
	}

	appLogger.Info(
		"server stopped gracefully",
	)
}

// aiImageHandlerSettingsFromConfig 把图片配置映射成处理器设置。
//
// 处理器只需要请求体上限所需的最大文件字节数：把它单独提出来做纯映射，
// 是为了让"配置到处理器"这一段能被直接测试，而不是只能靠启动进程观察。
func aiImageHandlerSettingsFromConfig(
	input config.AIImageConfig,
) handler.AIImageHandlerSettings {
	return handler.AIImageHandlerSettings{
		MaxFileBytes: input.MaxFileBytes,
	}
}

// aiImageServiceOptionsFromConfig 把图片配置映射成业务选项。
//
// 只映射校验与生命周期真正需要的七项：清理间隔、清理租约、批量上限与重试退避等
// 属于后台清理任务的字段不经过这里，而是由 aiImageCleanupServiceOptionsFromConfig
// 与 aiImageOrphanCleanupServiceOptionsFromConfig 单独映射。
func aiImageServiceOptionsFromConfig(
	input config.AIImageConfig,
) service.AIImageServiceOptions {
	return service.AIImageServiceOptions{
		MaxFileBytes: input.MaxFileBytes,
		MaxWidth:     input.MaxWidth,
		MaxHeight:    input.MaxHeight,
		MaxPixels:    input.MaxPixels,
		UnboundTTL:   input.UnboundTTL,
		DeleteDelay:  input.DeleteDelay,
		PreviewTTL:   input.PreviewTTL,
	}
}

// aiImageCleanupDeleteTimeoutCap 是图片清理单次对象删除超时的上界：与数据库清理
// 租约配合，保证删除超时严格小于租约（最短合法租约为 30 秒，取一半即 15 秒）。
const aiImageCleanupDeleteTimeoutCap = 30 * time.Second

// aiImageOrphanGracePeriod 是图片孤儿扫描的固定孤儿宽限期：它独立于数据库记录的
// 删除延迟（DeleteDelay 的合法上限为 168 小时），不随删除延迟调整；只清理长期没有
// 数据库记录的图片对象，避免误删正在写入的新对象。
const aiImageOrphanGracePeriod = 24 * time.Hour

// aiImageOrphanIOTimeout 是图片孤儿扫描每次对象存储 I/O 的固定超时。
const aiImageOrphanIOTimeout = 30 * time.Second

// aiImageCleanupRoundTimeout 是图片清理监控单轮的总预算：数据库通道与孤儿通道
// 顺序执行共享它，耗尽时本轮不再启动孤儿扫描。
const aiImageCleanupRoundTimeout = 10 * time.Minute

// aiImageCleanupServiceOptionsFromConfig 把已校验的图片配置映射成数据库驱动清理的选项。
//
// 六项里五项直映同名配置；唯一派生的是删除超时：取 aiImageCleanupDeleteTimeoutCap
// 与清理租约一半的较小值，保证删除超时严格小于租约。租约为零（由业务层补默认值）
// 时保留上界，补默认后的 5 分钟租约仍严格大于 30 秒。
func aiImageCleanupServiceOptionsFromConfig(
	input config.AIImageConfig,
) service.AIImageCleanupServiceOptions {
	deleteTimeout := aiImageCleanupDeleteTimeoutCap

	if input.CleanupLeaseTTL > 0 {
		if half := input.CleanupLeaseTTL / 2; half < deleteTimeout {
			deleteTimeout = half
		}
	}

	return service.AIImageCleanupServiceOptions{
		BatchSize:     input.CleanupBatchSize,
		LeaseTTL:      input.CleanupLeaseTTL,
		DeleteDelay:   input.DeleteDelay,
		RetryBase:     input.CleanupRetryBase,
		RetryMax:      input.CleanupRetryMax,
		DeleteTimeout: deleteTimeout,
	}
}

// aiImageOrphanCleanupServiceOptionsFromConfig 把已校验的图片配置映射成孤儿扫描的选项。
//
// 只有批量上限来自配置；宽限期与单次 I/O 超时是固定生产参数，不开放配置，
// 避免把宽限期调小后误删正在写入的新图片。
func aiImageOrphanCleanupServiceOptionsFromConfig(
	input config.AIImageConfig,
) service.AIImageOrphanCleanupOptions {
	return service.AIImageOrphanCleanupOptions{
		BatchSize:   input.CleanupBatchSize,
		GracePeriod: aiImageOrphanGracePeriod,
		IOTimeout:   aiImageOrphanIOTimeout,
	}
}

// aiImageCleanupMonitorConfigFromConfig 把已校验的图片配置与资源名组装成监控配置。
//
// 周期来自配置；资源名由调用方按对象存储身份生成；租期、续租间隔与释放超时复用
// 附件孤儿监控的同一组生产默认值；本轮总预算固定为 aiImageCleanupRoundTimeout。
func aiImageCleanupMonitorConfigFromConfig(
	input config.AIImageConfig,
	resource string,
) aiImageCleanupMonitorConfig {
	return aiImageCleanupMonitorConfig{
		orphanCleanupMonitorConfig: orphanCleanupMonitorConfig{
			cleanupInterval: input.CleanupInterval,
			resource:        resource,
			leaseTTL:        distributedlock.DefaultLeaseTTL,
			renewInterval:   distributedlock.DefaultRenewInterval,
			releaseTimeout:  orphanCleanupReleaseTimeout,
		},
		roundTimeout: aiImageCleanupRoundTimeout,
	}
}

// conversationImageOptionsFromConfig 把已验证的图片配置映射成会话业务的
// 图片绑定选项。
//
// 复用调用方已经取得的 AIImageConfig：这里不重新解析环境变量，也不复制
// 任何默认值，条数上限与绑定有效期缺失或越界时由业务层构造器直接拒绝。
func conversationImageOptionsFromConfig(
	input config.AIImageConfig,
) service.ConversationImageOptions {
	return service.ConversationImageOptions{
		MaxImagesPerMessage: input.MaxImagesPerMessage,
		BoundTTL:            input.BoundTTL,
	}
}

// agentRunVisionOptionsFromConfig 把已验证的图片配置映射成读图运行时选项。
//
// 只取已经校验过的读取有效期：装配层不替业务补默认值，服务层也不读环境变量；
// 有效期缺失或非正数时由请求期失败关闭，不会退回"丢掉图片按纯文字提问"。
func agentRunVisionOptionsFromConfig(
	input config.AIImageConfig,
) service.AgentRunVisionOptions {
	return service.AgentRunVisionOptions{
		InternalReadTTL: input.InternalReadTTL,
	}
}

func monitorAgentRuntime(
	ctx context.Context,
	runtimeHealth *agentruntime.HealthTrackedClient,
	interval time.Duration,
	timeout time.Duration,
	appLogger *zap.Logger,
) {
	if runtimeHealth == nil || runtimeHealth.Status() == "disabled" {
		return
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	check := func() bool {
		wasAvailable := runtimeHealth.Available()
		checkContext, cancel := context.WithTimeout(ctx, timeout)
		err := runtimeHealth.CheckHealth(checkContext)
		cancel()
		if ctx.Err() != nil {
			return false
		}

		isAvailable := runtimeHealth.Available()
		if isAvailable == wasAvailable {
			return true
		}
		if err != nil {
			appLogger.Warn(
				"agent runtime became unavailable",
				zap.Error(err),
			)
		} else {
			appLogger.Info("agent runtime recovered")
		}
		return true
	}

	if !check() {
		return
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !check() {
				return
			}
		}
	}
}

// redisRateLimitStatus 把限流判定观察到的 Redis 状态变化上报给共享的 RedisHealth，
// 并在状态真的翻转时记录一条日志。
//
// 令牌桶每次判定都会上报，逐次打印会淹没日志；这里只在翻转时各记一条。故障日志
// 同时说明两种回退，恢复日志说明共享额度重新生效，都不包含连接串。上下文缓存与
// 健康探测继续使用原始 redisHealth 上报，包装器只服务于令牌桶。
type redisRateLimitStatus struct {
	health *health.RedisHealth

	logger *zap.Logger
}

// 编译期断言：包装器必须满足令牌桶要求的状态上报接口。
var _ ratelimit.RedisStatusReporter = redisRateLimitStatus{}

// MarkAvailable 只在 Redis 由不可用翻转为可用时记录恢复日志。
func (s redisRateLimitStatus) MarkAvailable() {
	if s.health == nil {
		return
	}

	if !s.health.Available() && s.logger != nil {
		s.logger.Info(
			"redis rate limit buckets recovered; shared rate limit buckets are in use again",
		)
	}

	s.health.MarkAvailable()
}

// MarkUnavailable 只在 Redis 由可用翻转为不可用时记录故障日志。
func (s redisRateLimitStatus) MarkUnavailable() {
	if s.health == nil {
		return
	}

	if s.health.Available() && s.logger != nil {
		s.logger.Warn(
			"redis rate limit buckets unavailable; context reads use PostgreSQL and rate limiting uses the in-process strict fallback",
		)
	}

	s.health.MarkUnavailable()
}

func monitorRedis(
	ctx context.Context,
	redisHealth *health.RedisHealth,
	interval time.Duration,
	timeout time.Duration,
	appLogger *zap.Logger,
) {
	if redisHealth == nil || !redisHealth.Enabled() {
		return
	}
	if interval <= 0 {
		interval = redisHealthCheckInterval
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			wasAvailable := redisHealth.Available()
			checkContext, cancel := context.WithTimeout(ctx, timeout)
			err := redisHealth.CheckHealth(checkContext)
			cancel()
			if ctx.Err() != nil {
				return
			}
			isAvailable := redisHealth.Available()
			if isAvailable == wasAvailable {
				continue
			}
			if err != nil {
				appLogger.Warn(
					"redis became unavailable; context reads use PostgreSQL and rate limiting uses the in-process strict fallback",
				)
				continue
			}
			appLogger.Info(
				"redis recovered; shared context cache and shared rate limit buckets are in use again",
			)
		}
	}
}

func monitorExpiredPendingRuns(
	ctx context.Context,
	cleanupService *service.AgentRunCleanupService,
	interval time.Duration,
	appLogger *zap.Logger,
) {
	if cleanupService == nil {
		return
	}
	if interval <= 0 {
		interval = time.Minute
	}

	cleanup := func() bool {
		count, err := cleanupService.Cleanup(ctx)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			appLogger.Warn(
				"expired agent runs cleanup failed; will retry",
				zap.Error(err),
			)
			return true
		}
		if count > 0 {
			appLogger.Info(
				"expired agent runs cleaned",
				zap.Int("count", count),
			)
		}
		return true
	}

	if !cleanup() {
		return
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !cleanup() {
				return
			}
		}
	}
}

// monitorStaleReviewRuns 按配置节奏回收卡死的复习运行。
//
// 每次只扫描一批，剩下的留给下一轮：一次扫描不阻塞进程关闭，也不会长时间持有
// 行锁。扫描失败只记录重试，不回滚任何已经结算的复习结果。
func monitorStaleReviewRuns(
	ctx context.Context,
	cleanupService *service.ReviewCleanupService,
	interval time.Duration,
	appLogger *zap.Logger,
) {
	if cleanupService == nil {
		return
	}
	if interval <= 0 {
		interval = time.Minute
	}

	cleanup := func() bool {
		count, err := cleanupService.Cleanup(ctx)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			appLogger.Warn(
				"stale review run recovery failed; will retry",
				zap.Error(err),
			)
			return true
		}
		if count > 0 {
			appLogger.Info(
				"stale review runs recovered",
				zap.Int("count", count),
			)
		}
		return true
	}

	if !cleanup() {
		return
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !cleanup() {
				return
			}
		}
	}
}

func monitorObjectStorage(
	ctx context.Context,
	objectStorage *storage.HealthTrackedObjectStorage,
	appLogger *zap.Logger,
) {
	ticker := time.NewTicker(objectStorageHealthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			wasAvailable := objectStorage.Available()
			checkContext, cancel := context.WithTimeout(
				ctx,
				objectStorageHealthCheckTimeout,
			)
			err := objectStorage.CheckBucket(checkContext)
			cancel()
			if ctx.Err() != nil {
				return
			}

			isAvailable := objectStorage.Available()
			if isAvailable == wasAvailable {
				continue
			}
			if err != nil {
				appLogger.Warn(
					"object storage became unavailable",
					zap.Error(err),
				)
				continue
			}

			appLogger.Info("object storage recovered")
		}
	}
}

func monitorDatabase(
	ctx context.Context,
	databaseHealth *database.HealthTrackedDatabase,
	appLogger *zap.Logger,
) {
	if databaseHealth == nil {
		return
	}

	ticker := time.NewTicker(databaseHealthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			wasAvailable := databaseHealth.Available()
			checkContext, cancel := context.WithTimeout(
				ctx,
				databaseHealthCheckTimeout,
			)
			err := databaseHealth.CheckHealth(checkContext)
			cancel()
			if ctx.Err() != nil {
				return
			}

			isAvailable := databaseHealth.Available()
			if isAvailable == wasAvailable {
				continue
			}
			if err != nil {
				appLogger.Warn(
					"database became unavailable",
					zap.Error(err),
				)
				continue
			}

			appLogger.Info("database recovered")
		}
	}
}

// errOrphanCleanupLockUnavailable 是装配与适配器共用的稳定错误：本轮拿不到租约，不得清理。
var errOrphanCleanupLockUnavailable = errors.New(
	"orphan cleanup distributed lock unavailable",
)

// errInvalidOrphanCleanupMonitorConfig 表示监控配置非法；它是稳定错误，不携带任何配置值。
var errInvalidOrphanCleanupMonitorConfig = errors.New(
	"invalid orphan cleanup monitor configuration",
)

// orphanCleanupRunner 是监控需要的最小清理能力，真实 *service.OrphanCleanupService 直接满足。
type orphanCleanupRunner interface {
	Cleanup(ctx context.Context) (service.OrphanCleanupResult, error)
}

// orphanCleanupLease 是本轮租约需要的最小能力，真实 *distributedlock.Lease 直接满足。
type orphanCleanupLease interface {
	Renew(ctx context.Context, ttl time.Duration) (bool, error)

	Release(ctx context.Context) (bool, error)
}

// orphanCleanupLocker 是监控需要的抢锁能力。
//
// 三态不变量：成功时 lease 非空、acquired=true、err=nil；正常竞争失败时 lease=nil、
// acquired=false、err=nil；错误时 lease=nil、acquired=false、err 非空。
type orphanCleanupLocker interface {
	TryAcquire(
		ctx context.Context,
		resource string,
		ttl time.Duration,
	) (orphanCleanupLease, bool, error)
}

// redisLeaseLocker 把任务 14 的锁组件收敛为监控需要的三态结果。
//
// 它不保存额外持锁状态、不启动协程、不重试、不记录锁键与持有者标识，也不创建或关闭 Redis 客户端。
type redisLeaseLocker struct {
	lock *distributedlock.RedisLeaseLock
}

// TryAcquire 取一次抢锁结果并收敛为监控需要的三态结果。
func (l redisLeaseLocker) TryAcquire(
	ctx context.Context,
	resource string,
	ttl time.Duration,
) (orphanCleanupLease, bool, error) {
	result, err := l.lock.TryAcquire(ctx, resource, ttl)
	if err != nil {
		return nil, false, err
	}

	return convertOrphanCleanupAcquireResult(result)
}

// convertOrphanCleanupAcquireResult 是纯粹的转换：一旦收到违反任务 14 三态不变量的组合，
// 就收敛为不可用错误，绝不让监控在没有租约的情况下继续清理。
//
// 独立成函数是为了能对不变量违规组合做确定性测试：那些组合无法通过真实锁组件构造出来。
func convertOrphanCleanupAcquireResult(
	result distributedlock.AcquireResult,
) (orphanCleanupLease, bool, error) {
	if !result.Acquired {
		if result.Lease != nil {
			return nil, false, errOrphanCleanupLockUnavailable
		}

		return nil, false, nil
	}

	if result.Lease == nil {
		return nil, false, errOrphanCleanupLockUnavailable
	}

	return result.Lease, true, nil
}

// newOrphanCleanupLocker 复用唯一的共享 Redis 客户端与同一个健康状态构造锁适配器。
// 客户端缺失或命名空间非法时返回稳定错误，调用方据此暂停孤儿清理，而不是无锁执行。
func newOrphanCleanupLocker(
	client *redis.Client,
	status distributedlock.RedisStatusReporter,
) (orphanCleanupLocker, error) {
	if client == nil {
		return nil, errOrphanCleanupLockUnavailable
	}

	lock, err := distributedlock.NewRedisLeaseLock(
		client,
		distributedlock.DefaultNamespace,
		status,
	)
	if err != nil {
		return nil, err
	}

	return redisLeaseLocker{lock: lock}, nil
}

// orphanCleanupMonitorConfig 是监控的运行参数：生产值在装配处固定，测试可传更短的租期与周期。
type orphanCleanupMonitorConfig struct {
	cleanupInterval time.Duration

	resource string

	leaseTTL time.Duration

	renewInterval time.Duration

	releaseTimeout time.Duration
}

// validateOrphanCleanupMonitorConfig 校验监控配置；非法时安全停止监控，不 panic。
func validateOrphanCleanupMonitorConfig(
	config orphanCleanupMonitorConfig,
) error {
	if config.cleanupInterval <= 0 ||
		config.leaseTTL <= 0 ||
		config.renewInterval <= 0 ||
		config.renewInterval >= config.leaseTTL ||
		config.releaseTimeout <= 0 ||
		config.resource == "" {
		return errInvalidOrphanCleanupMonitorConfig
	}

	return nil
}

// orphanCleanupLockResource 依据对象存储身份生成稳定的锁资源名。
//
// 输入只有端点（先转小写）、桶、区域与是否使用 SSL（安全套接层）四项，按「字节数:值」
// 的长度前缀拼接后取 SHA-256（安全哈希算法），输出固定为 orphan-cleanup:<64 位小写十六进制>。
// 访问密钥、秘密密钥、公共端点、下载有效期、清理周期与宽限期都不参与，因此共享同一对象
// 存储的不同实例得到同一个资源名，而分属不同端点、桶、区域或 SSL 设置的实例不会互相抢锁。
func orphanCleanupLockResource(
	endpoint string,
	bucket string,
	region string,
	useSSL bool,
) string {
	var builder strings.Builder

	writeField := func(value string) {
		fmt.Fprintf(&builder, "%d:%s", len(value), value)
	}

	writeField(strings.ToLower(endpoint))
	writeField(bucket)
	writeField(region)

	if useSSL {
		writeField("true")
	} else {
		writeField("false")
	}

	digest := sha256.Sum256([]byte(builder.String()))

	return "orphan-cleanup:" + hex.EncodeToString(digest[:])
}

// orphanCleanupRenewOutcome 是本轮续租器的最终原因。
type orphanCleanupRenewOutcome int

const (
	// orphanCleanupRenewStopped 表示本轮上下文正常结束：清理已完成或父上下文已取消。
	orphanCleanupRenewStopped orphanCleanupRenewOutcome = iota

	// orphanCleanupRenewLost 表示续租返回 false：租约已经丢失或被接管。
	orphanCleanupRenewLost

	// orphanCleanupRenewFailed 表示续租返回错误：无法确认租约是否仍属于本轮。
	orphanCleanupRenewFailed
)

// orphanCleanupRenewer 是本轮唯一的续租器，只服务本轮租约；释放职责只在主流程。
type orphanCleanupRenewer struct {
	lease orphanCleanupLease

	leaseTTL time.Duration

	interval time.Duration

	cancelRound context.CancelFunc

	// result 容量为 1：续租器只在这里发送一次最终原因，即使主流程仍在清理也不会阻塞。
	result chan orphanCleanupRenewOutcome
}

// startOrphanCleanupRenewer 在调用清理之前启动续租器；第一次续租发生在一个完整续租间隔之后。
func startOrphanCleanupRenewer(
	ctx context.Context,
	lease orphanCleanupLease,
	config orphanCleanupMonitorConfig,
	cancelRound context.CancelFunc,
) *orphanCleanupRenewer {
	renewer := &orphanCleanupRenewer{
		lease:       lease,
		leaseTTL:    config.leaseTTL,
		interval:    config.renewInterval,
		cancelRound: cancelRound,
		result:      make(chan orphanCleanupRenewOutcome, 1),
	}

	go renewer.run(ctx)

	return renewer
}

// run 周期续租，并在锁丢失或续租失败时取消本轮清理上下文；它从不释放租约。
func (r *orphanCleanupRenewer) run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			// 父上下文取消与本轮清理结束都属于正常停止，不是锁丢失。
			r.report(orphanCleanupRenewStopped)

			return

		case <-ticker.C:
			renewed, err := r.lease.Renew(ctx, r.leaseTTL)

			if err != nil {
				// 上下文已结束时报错只是停止过程的产物，按正常停止处理。
				if ctx.Err() != nil {
					r.report(orphanCleanupRenewStopped)

					return
				}

				r.report(orphanCleanupRenewFailed)
				r.cancelRound()

				return
			}

			if !renewed {
				r.report(orphanCleanupRenewLost)
				r.cancelRound()

				return
			}
		}
	}
}

// report 发送且只发送一次最终原因。
func (r *orphanCleanupRenewer) report(outcome orphanCleanupRenewOutcome) {
	r.result <- outcome
}

// wait 等待续租器退出并返回最终原因；主流程必须在释放租约之前调用它。
func (r *orphanCleanupRenewer) wait() orphanCleanupRenewOutcome {
	return <-r.result
}

// releaseOrphanCleanupLease 用独立的短超时上下文释放租约。
//
// 使用 context.Background() 是刻意设计：父上下文可能正因进程退出而取消，但仍应在共享
// Redis 客户端关闭前尽力释放，避免锁白占到 TTL 自然过期。调用前必须确认续租器已退出，
// 释放与续租不并发操作同一租约。
func releaseOrphanCleanupLease(
	lease orphanCleanupLease,
	config orphanCleanupMonitorConfig,
) (bool, error) {
	releaseCtx, cancelRelease := context.WithTimeout(
		context.Background(),
		config.releaseTimeout,
	)
	defer cancelRelease()

	return lease.Release(releaseCtx)
}

// logOrphanCleanupRound 按固定优先级记录本轮主结果：
// 父上下文结束就不记录清理失败或成功；续租返回 false 只记锁丢失；续租报错只记续租失败；
// 续租正常停止时才记录清理失败或清理完成。释放警告独立记录，它只影响锁的自然过期时间。
func logOrphanCleanupRound(
	ctx context.Context,
	appLogger *zap.Logger,
	outcome orphanCleanupRenewOutcome,
	cleanupErr error,
	result service.OrphanCleanupResult,
	released bool,
	releaseErr error,
) {
	if ctx.Err() == nil {
		switch outcome {
		case orphanCleanupRenewLost:
			appLogger.Warn(
				"orphan object cleanup cancelled; distributed lock lost",
			)

		case orphanCleanupRenewFailed:
			appLogger.Warn(
				"orphan object cleanup cancelled; distributed lock renewal failed",
			)

		default:
			if cleanupErr != nil {
				appLogger.Warn(
					"orphan object cleanup failed; will retry",
					zap.Error(cleanupErr),
				)
			} else {
				appLogger.Info(
					"orphan object cleanup completed",
					zap.Int("scanned", result.Scanned),
					zap.Int("eligible", result.Eligible),
					zap.Int("referenced", result.Referenced),
					zap.Int("recent_skipped", result.RecentSkipped),
					zap.Int("deleted", result.Deleted),
				)
			}
		}
	}

	if releaseErr != nil {
		appLogger.Warn(
			"orphan object cleanup lock release failed; lease will expire",
		)

		return
	}

	if !released {
		appLogger.Warn(
			"orphan object cleanup lock no longer owned at release",
		)
	}
}

// runOrphanCleanupRound 执行一轮清理，返回是否应继续监控循环。
//
// 严格顺序：检查父上下文 → 尝试获取租约 → 竞争失败或获取失败都只跳过本轮 → 创建本轮
// 上下文并启动唯一续租器 → 用本轮上下文执行清理 → 取消本轮上下文 → 等待续租器退出 →
// 用独立上下文释放租约 → 记录结果。分布式锁只用于尽力减少多实例重复清理：进程长暂停、
// 网络分区、Redis 故障转移或租约过期时仍可能短暂出现两个实例同时清理；数据库引用检查
// 与对象宽限期才是删除安全依据。
func runOrphanCleanupRound(
	ctx context.Context,
	runner orphanCleanupRunner,
	locker orphanCleanupLocker,
	config orphanCleanupMonitorConfig,
	appLogger *zap.Logger,
) bool {
	if ctx.Err() != nil {
		return false
	}

	lease, acquired, err := locker.TryAcquire(
		ctx,
		config.resource,
		config.leaseTTL,
	)

	if err != nil {
		if ctx.Err() != nil {
			// 父上下文已经结束：安静退出监控，不记录误导性的依赖故障。
			return false
		}

		// Redis 暂不可用或协议失败：跳过本轮，不使用进程内替代锁，下一周期重新尝试。
		appLogger.Warn(
			"orphan object cleanup skipped; distributed lock unavailable",
		)

		return true
	}

	if !acquired {
		// 另一个实例正在清理：跳过本轮，不等待、不重试、不启动续租器、不释放。
		appLogger.Debug(
			"orphan object cleanup skipped; lock held by another instance",
		)

		return true
	}

	if lease == nil {
		// 适配器已保证不变量，这里是最后一道防线：没有租约绝不清理。
		appLogger.Warn(
			"orphan object cleanup skipped; distributed lock unavailable",
		)

		return true
	}

	roundCtx, cancelRound := context.WithCancel(ctx)

	renewer := startOrphanCleanupRenewer(
		roundCtx,
		lease,
		config,
		cancelRound,
	)

	result, cleanupErr := runner.Cleanup(roundCtx)

	// 先通知续租器停止并等它退出，再释放租约：两者不并发操作同一租约。
	cancelRound()

	outcome := renewer.wait()

	released, releaseErr := releaseOrphanCleanupLease(
		lease,
		config,
	)

	logOrphanCleanupRound(
		ctx,
		appLogger,
		outcome,
		cleanupErr,
		result,
		released,
		releaseErr,
	)

	return ctx.Err() == nil
}

// monitorOrphanObjects 立即执行一轮清理，随后按周期执行，直到父上下文结束。
//
// 只有父上下文结束才会退出监控：竞争失败与 Redis 故障都只跳过本轮，因此 Redis 恢复后
// 后续周期会自动继续，不需要重建监控，也不需要重启服务器。
func monitorOrphanObjects(
	ctx context.Context,
	runner orphanCleanupRunner,
	locker orphanCleanupLocker,
	config orphanCleanupMonitorConfig,
	appLogger *zap.Logger,
) {
	if err := validateOrphanCleanupMonitorConfig(config); err != nil {
		appLogger.Warn(
			"orphan object cleanup monitor configuration invalid; monitor stopped",
		)

		return
	}

	ticker := time.NewTicker(config.cleanupInterval)
	defer ticker.Stop()

	if !runOrphanCleanupRound(ctx, runner, locker, config, appLogger) {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			if !runOrphanCleanupRound(ctx, runner, locker, config, appLogger) {
				return
			}
		}
	}
}
