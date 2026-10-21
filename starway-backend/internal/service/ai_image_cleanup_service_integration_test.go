package service

import (
	"context"      // 建立隔离数据库与真实对象存储调用。
	"crypto/rand"  // 生成隔离 schema 与夹具标识的随机后缀。
	"encoding/hex" // 把随机字节编码成可读十六进制。
	"errors"       // 判定对象不存在哨兵。
	"fmt"          // 拼装隔离 schema 的 DDL。
	"os"           // 读取既有测试库与对象存储变量。
	"strconv"      // 解析对象存储是否使用 SSL。
	"strings"      // 校验测试桶名称并创建上传数据流。
	"sync"         // 保护删除探针在服务调用期间的记录。
	"testing"      // 编写真实依赖集成测试。
	"time"         // 构造到期与未到期夹具。

	"github.com/jackc/pgx/v5/pgxpool" // 使用测试 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/repository" // 用生产仓储领取到期行。
	"github.com/wxw-wxw-wxw/starway/internal/storage"    // 使用真实 S3 对象存储。
)

// 本文件是任务 14 的真实依赖集成测试：真实 PostgreSQL（独占 schema）加真实
// MinIO/S3，一轮服务清理从领取到墓碑全程走生产代码。隔离方案与仓储测试同源
// 但自带最小实现：复制八张表、补集内 14 条外键，连接池 search_path 只指向本
// 用例 schema，绝不触碰测试库里的 public 数据。
const (
	// aiCleanupIntegrationSchemaPrefix 是独占 schema 的固定前缀。全小写：未加
	// 引号的标识符会被 PostgreSQL 折叠，改用大写会与 current_schema() 不一致。
	aiCleanupIntegrationSchemaPrefix = "aiinteg_"

	// aiCleanupIntegrationTestBucket 是本用例唯一允许使用的隔离桶。
	aiCleanupIntegrationTestBucket = "starway-test-submissions"
)

// aiCleanupIntegrationTables 是隔离 schema 复制的八张表。
var aiCleanupIntegrationTables = []string{
	"users",
	"conversations",
	"messages",
	"agent_runs",
	"ai_images",
	"message_images",
	"message_vision_analyses",
	"image_clarifications",
}

// aiCleanupIntegrationForeignKeys 是复制表之后逐条补足的集内 14 条外键。
//
// 定义逐字来自线上约束（probe 日志，与仓储测试同一清单）。agent_runs 指向
// review_items / review_sessions / side_interactions 的三条集外外键按第一闸门
// 报告省略：夹具里这三列恒为 NULL，本文件不对它们做任何断言。
var aiCleanupIntegrationForeignKeys = []string{
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_assistant_message_id_fkey FOREIGN KEY (assistant_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_retry_of_run_id_fkey FOREIGN KEY (retry_of_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_user_message_id_fkey FOREIGN KEY (user_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.ai_images ADD CONSTRAINT ai_images_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.conversations ADD CONSTRAINT conversations_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_message_id_fkey FOREIGN KEY (source_message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_run_id_fkey FOREIGN KEY (source_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_image_id_fkey FOREIGN KEY (image_id) REFERENCES %[1]s.ai_images(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_agent_run_id_fkey FOREIGN KEY (agent_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.messages ADD CONSTRAINT messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
}

// aiCleanupIntegrationRandomHex 返回指定字节数的随机小写十六进制。
func aiCleanupIntegrationRandomHex(
	t *testing.T,
	byteCount int,
) string {
	t.Helper()

	buffer := make([]byte, byteCount)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("生成随机标识失败：%v", err)
	}

	return hex.EncodeToString(buffer)
}

// aiCleanupIntegrationEnv 是一次集成用例私有的隔离数据库与夹具入口。
type aiCleanupIntegrationEnv struct {
	// schema 是本用例独占的 schema 名。
	schema string

	// sourcePool 的 search_path 是默认值，只用来建库与删库。
	sourcePool *pgxpool.Pool

	// pool 是主池：search_path 只指向 schema。
	pool *pgxpool.Pool

	// repo 是被测仓储，全部调用都走生产 SQL。
	repo *repository.AIImageRepository

	// userID 与 conversationID 是主夹具。
	userID string

	conversationID string

	// now 是建立夹具时的数据库时间。
	now time.Time
}

// createAIImageCleanupIntegrationEnv 建立隔离 schema、夹具用户与会话。
//
// 清理顺序：后注册的清理先跑——schema 池先关闭并整片删除 schema，
// sourcePool 的关闭注册在最前面而最后执行。
func createAIImageCleanupIntegrationEnv(
	t *testing.T,
) *aiCleanupIntegrationEnv {
	t.Helper()

	ctx := context.Background()

	sourcePool, err := pgxpool.New(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatalf("建立测试库连接池失败：%v", err)
	}
	t.Cleanup(sourcePool.Close)

	schema := aiCleanupIntegrationSchemaPrefix +
		aiCleanupIntegrationRandomHex(t, 6)

	statements := []string{"CREATE SCHEMA " + schema}

	for _, table := range aiCleanupIntegrationTables {
		statements = append(statements, fmt.Sprintf(
			"CREATE TABLE %s.%s (LIKE public.%s INCLUDING ALL)",
			schema,
			table,
			table,
		))
	}

	for _, template := range aiCleanupIntegrationForeignKeys {
		statements = append(statements, fmt.Sprintf(template, schema))
	}

	for _, statement := range statements {
		if _, err := sourcePool.Exec(ctx, statement); err != nil {
			t.Fatalf("搭建隔离 schema 失败：%v", err)
		}
	}

	config, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatalf("解析测试库连接失败：%v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("建立隔离 schema 连接池失败：%v", err)
	}

	t.Cleanup(func() {
		pool.Close()

		if _, err := sourcePool.Exec(
			context.Background(),
			"DROP SCHEMA "+schema+" CASCADE",
		); err != nil {
			t.Errorf("删除隔离 schema 失败：%v", err)
		}
	})

	var currentSchema string
	if err := pool.QueryRow(ctx, "SELECT current_schema()").Scan(&currentSchema); err != nil {
		t.Fatalf("读取当前 schema 失败：%v", err)
	}
	if currentSchema != schema {
		t.Fatalf("search_path 未生效：期望 schema=%s，实际=%s", schema, currentSchema)
	}

	env := &aiCleanupIntegrationEnv{
		schema:     schema,
		sourcePool: sourcePool,
		pool:       pool,
		repo:       repository.NewAIImageRepository(pool),
	}

	if err := pool.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&env.now); err != nil {
		t.Fatalf("读取数据库时间失败：%v", err)
	}

	if err := pool.QueryRow(
		ctx,
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, 'student')
		RETURNING id::text
		`,
		"u14integ_"+aiCleanupIntegrationRandomHex(t, 4),
		"fake_hash",
	).Scan(&env.userID); err != nil {
		t.Fatalf("创建隔离用户失败：%v", err)
	}

	if err := pool.QueryRow(
		ctx,
		"INSERT INTO conversations (user_id) VALUES ($1::uuid) RETURNING id::text",
		env.userID,
	).Scan(&env.conversationID); err != nil {
		t.Fatalf("创建隔离会话失败：%v", err)
	}

	return env
}

// insertReadyImage 写入一条 ready 图片夹具并返回编号。
func (env *aiCleanupIntegrationEnv) insertReadyImage(
	t *testing.T,
	requestSuffix string,
	objectKey string,
	expiresAt time.Time,
) string {
	t.Helper()

	fixtureCreatedAt := env.now.Add(-3 * time.Hour)
	sha256 := make([]byte, 32)
	for index := range sha256 {
		sha256[index] = 0x2a
	}

	var imageID string
	err := env.pool.QueryRow(
		context.Background(),
		`
		INSERT INTO ai_images (
			user_id,
			upload_request_id,
			object_key,
			original_filename,
			mime_type,
			size_bytes,
			width,
			height,
			sha256,
			status,
			expires_at,
			cleanup_attempt_count,
			created_at,
			updated_at,
			version
		)
		VALUES (
			$1::uuid,
			$2,
			$3,
			'集成夹具.png',
			'image/png',
			1024,
			64,
			64,
			$4,
			'ready',
			$5,
			0,
			$6,
			$6,
			1
		)
		RETURNING id::text
		`,
		env.userID,
		"req-"+requestSuffix+"-"+aiCleanupIntegrationRandomHex(t, 4),
		objectKey,
		sha256,
		expiresAt,
		fixtureCreatedAt,
	).Scan(&imageID)
	if err != nil {
		t.Fatalf("写入图片夹具失败：%v", err)
	}

	return imageID
}

// referenceImage 建立“会话消息引用图片”的实际引用关系。
func (env *aiCleanupIntegrationEnv) referenceImage(
	t *testing.T,
	imageID string,
	sequenceNumber int64,
) {
	t.Helper()

	ctx := context.Background()

	var messageID string
	if err := env.pool.QueryRow(
		ctx,
		`
		INSERT INTO messages (
			conversation_id,
			sequence_number,
			role,
			content,
			status
		)
		VALUES ($1::uuid, $2, 'user', '图片问题', 'completed')
		RETURNING id::text
		`,
		env.conversationID,
		sequenceNumber,
	).Scan(&messageID); err != nil {
		t.Fatalf("创建隔离消息失败：%v", err)
	}

	if _, err := env.pool.Exec(
		ctx,
		`
		INSERT INTO message_images (message_id, image_id, ordinal)
		VALUES ($1::uuid, $2::uuid, 1)
		`,
		messageID,
		imageID,
	); err != nil {
		t.Fatalf("插入图片引用失败：%v", err)
	}
}

// storedImage 是一条图片行在清理后的关键列快照。
type storedImage struct {
	status string

	objectKey *string

	version int

	deletedAt *time.Time

	cleanupLeaseUntil *time.Time
}

// loadStoredImage 读取图片行的关键列。
func (env *aiCleanupIntegrationEnv) loadStoredImage(
	t *testing.T,
	imageID string,
) storedImage {
	t.Helper()

	var stored storedImage
	err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT status, object_key, version, deleted_at, cleanup_lease_until
		FROM ai_images
		WHERE id = $1::uuid
		`,
		imageID,
	).Scan(
		&stored.status,
		&stored.objectKey,
		&stored.version,
		&stored.deletedAt,
		&stored.cleanupLeaseUntil,
	)
	if err != nil {
		t.Fatalf("读取图片行失败：%v", err)
	}

	return stored
}

// aiCleanupIntegrationDeleteProbe 包住真实对象存储，逐次记录删除的对象键与真实
// 返回值，用于证明接管轮的第二次 Delete 只调用一次。对象的真实缺失由 Stat 证明；
// 那次 Delete 返回 nil 或对象不存在哨兵都按对象已完成处理。
type aiCleanupIntegrationDeleteProbe struct {
	underlying storage.ObjectStorage

	mu sync.Mutex

	calls []string

	errs []error
}

// Delete 先走真实删除，再记录本次调用的对象键与错误。
func (p *aiCleanupIntegrationDeleteProbe) Delete(
	ctx context.Context,
	objectKey string,
) error {
	err := p.underlying.Delete(ctx, objectKey)

	p.mu.Lock()
	p.calls = append(p.calls, objectKey)
	p.errs = append(p.errs, err)
	p.mu.Unlock()

	return err
}

// recorded 返回删除调用与错误的副本。
func (p *aiCleanupIntegrationDeleteProbe) recorded() ([]string, []error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return append([]string(nil), p.calls...), append([]error(nil), p.errs...)
}

// TestAIImageCleanupService_S3Integration 用真实 PostgreSQL 与真实 MinIO 跑服务
// 清理：无引用到期行与有引用到期行都应删除对象并落墓碑，未到期行不动，缓存失效
// 作用域来自数据库里的实际引用关系；第二阶段证明对象已删而完成未发生时，租约
// 到期后的接管轮再次 Delete（对象此前已由 Stat 证明不存在）并完成墓碑。
func TestAIImageCleanupService_S3Integration(
	t *testing.T,
) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("未配置 TEST_DATABASE_URL，跳过可选图片清理集成测试")
	}

	endpoint := os.Getenv("TEST_OBJECT_STORAGE_ENDPOINT")
	accessKey := os.Getenv("TEST_OBJECT_STORAGE_ACCESS_KEY")
	secretKey := os.Getenv("TEST_OBJECT_STORAGE_SECRET_KEY")
	bucket := os.Getenv("TEST_OBJECT_STORAGE_BUCKET")
	useSSLText := os.Getenv("TEST_OBJECT_STORAGE_USE_SSL")

	if endpoint == "" ||
		accessKey == "" ||
		secretKey == "" ||
		bucket == "" ||
		useSSLText == "" {
		t.Skip("未配置 TEST_OBJECT_STORAGE_*，跳过可选图片清理集成测试")
	}

	if strings.ToLower(bucket) != aiCleanupIntegrationTestBucket {
		t.Fatal("图片清理集成测试只能使用 starway-test-submissions 隔离存储桶")
	}

	useSSL, err := strconv.ParseBool(useSSLText)
	if err != nil {
		t.Fatal("TEST_OBJECT_STORAGE_USE_SSL 必须是 true 或 false")
	}

	store, err := storage.NewS3ObjectStorage(
		storage.S3Config{
			Endpoint:       endpoint,
			PublicEndpoint: endpoint,
			AccessKey:      accessKey,
			SecretKey:      secretKey,
			Bucket:         bucket,
			Region:         "us-east-1",
			UseSSL:         useSSL,
			PublicUseSSL:   useSSL,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CheckBucket(context.Background()); err != nil {
		t.Fatal(err)
	}

	env := createAIImageCleanupIntegrationEnv(t)
	ctx := context.Background()

	randomSuffix := aiCleanupIntegrationRandomHex(t, 6)
	unreferencedKey := "ai-images/integration/" + randomSuffix + "/expired-unreferenced.png"
	referencedKey := "ai-images/integration/" + randomSuffix + "/expired-referenced.png"
	freshKey := "ai-images/integration/" + randomSuffix + "/still-fresh.png"
	takeoverKey := "ai-images/integration/" + randomSuffix + "/takeover.png"

	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer cancel()

		_ = store.Delete(cleanupContext, unreferencedKey)
		_ = store.Delete(cleanupContext, referencedKey)
		_ = store.Delete(cleanupContext, freshKey)
		_ = store.Delete(cleanupContext, takeoverKey)
	})

	upload := func(objectKey string) {
		t.Helper()

		_, err := store.Put(
			ctx,
			storage.PutObjectInput{
				ObjectKey:   objectKey,
				Reader:      strings.NewReader("cleanup integration object"),
				SizeBytes:   int64(len("cleanup integration object")),
				ContentType: "image/png",
			},
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	upload(unreferencedKey)
	upload(referencedKey)
	upload(freshKey)

	expiredAt := env.now.Add(-time.Hour)

	unreferencedID := env.insertReadyImage(
		t,
		"unreferenced",
		unreferencedKey,
		expiredAt,
	)
	referencedID := env.insertReadyImage(
		t,
		"referenced",
		referencedKey,
		expiredAt,
	)
	env.referenceImage(t, referencedID, 1)
	freshID := env.insertReadyImage(
		t,
		"fresh",
		freshKey,
		env.now.Add(24*time.Hour),
	)

	cacheStub := &aIImageCleanupCacheStub{}
	cleanup, err := NewAIImageCleanupService(
		env.repo,
		store,
		cacheStub,
		AIImageCleanupServiceOptions{},
	)
	if err != nil {
		t.Fatalf("构造清理服务失败：%v", err)
	}

	result, err := cleanup.Cleanup(ctx)
	if err != nil {
		t.Fatalf("真实依赖清理必须成功：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 2, Completed: 2}
	if result != want {
		t.Fatalf("真实依赖清理结果不符：%+v", result)
	}

	// 到期对象的真实字节必须已被删除，未到期对象必须原样保留。
	for _, deletedKey := range []string{unreferencedKey, referencedKey} {
		if _, err := store.Stat(ctx, deletedKey); !errors.Is(err, storage.ErrObjectNotFound) {
			t.Fatalf("到期对象必须被真实删除：key=%s err=%v", deletedKey, err)
		}
	}
	if _, err := store.Stat(ctx, freshKey); err != nil {
		t.Fatalf("未到期对象必须保留：%v", err)
	}

	// 墓碑：对象键清空、版本推进、租约释放、删除时间落实。
	for _, deletedID := range []string{unreferencedID, referencedID} {
		stored := env.loadStoredImage(t, deletedID)
		if stored.status != "deleted" {
			t.Fatalf("到期行必须落墓碑：%+v", stored)
		}
		if stored.objectKey != nil {
			t.Fatalf("墓碑必须清空对象键：%+v", stored)
		}
		if stored.version != 3 {
			t.Fatalf("领取与完成必须各推进一次版本：%+v", stored)
		}
		if stored.deletedAt == nil {
			t.Fatalf("墓碑必须记录删除时间：%+v", stored)
		}
		if stored.cleanupLeaseUntil != nil {
			t.Fatalf("完成墓碑必须释放租约：%+v", stored)
		}
	}

	// 未到期行不动：状态、对象键与版本全部保持。
	fresh := env.loadStoredImage(t, freshID)
	if fresh.status != "ready" ||
		fresh.objectKey == nil ||
		*fresh.objectKey != freshKey ||
		fresh.version != 1 ||
		fresh.deletedAt != nil {
		t.Fatalf("未到期行不得被清理：%+v", fresh)
	}

	// 缓存失效作用域来自数据库里的实际引用关系：只有被引用的到期图片会话。
	scopes := cacheStub.recordedScopes()
	if len(scopes) != 5 {
		t.Fatalf("实际引用会话必须失效五个缓存种类：%v", scopes)
	}
	for _, scope := range scopes {
		if scope.UserID != env.userID ||
			scope.ConversationID != env.conversationID {
			t.Fatalf("失效作用域必须来自实际引用关系：%+v", scope)
		}
	}

	// —— 第二阶段：对象已删而完成未发生时，租约到期接管后再次 Delete 可完成 ——
	//
	// 工作者 A 用生产仓储领取到期行并真实删除对象，但不完成墓碑（模拟删除后进程
	// 中断）；随后按数据库时间把租约推回到期（满足约束的夹具控制，不等真实时长），
	// 再跑一轮服务清理：接管轮对已不存在对象再次 Delete（S3 幂等删除返回成功），
	// 并落下墓碑。
	upload(takeoverKey)
	takeoverID := env.insertReadyImage(t, "takeover", takeoverKey, expiredAt)

	workerClaims, err := env.repo.ClaimDeletionBatch(
		ctx,
		repository.ClaimAIImageDeletionBatchInput{
			BatchSize:   1,
			LeaseTTL:    5 * time.Minute,
			DeleteDelay: 24 * time.Hour,
		},
	)
	if err != nil {
		t.Fatalf("接管前领取失败：%v", err)
	}
	if workerClaims == nil || len(workerClaims.Claims) != 1 {
		t.Fatalf("接管前必须恰好领取一条：%+v", workerClaims)
	}
	workerClaim := workerClaims.Claims[0]
	if workerClaim.ImageID != takeoverID ||
		workerClaim.ObjectKey != takeoverKey ||
		workerClaim.Version != 2 {
		t.Fatalf("接管前领取项不符：%+v", workerClaim)
	}

	// 工作者 A 删掉真实对象但不完成墓碑。
	if err := store.Delete(ctx, takeoverKey); err != nil {
		t.Fatalf("工作者 A 删除对象失败：%v", err)
	}
	if _, err := store.Stat(ctx, takeoverKey); !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("工作者 A 后对象必须已不存在：err=%v", err)
	}
	stored := env.loadStoredImage(t, takeoverID)
	if stored.status != "deleting" ||
		stored.objectKey == nil ||
		*stored.objectKey != takeoverKey ||
		stored.cleanupLeaseUntil == nil {
		t.Fatalf("完成未发生时行必须停在 deleting 且保留对象键与租约：%+v", stored)
	}

	// 把租约按数据库时间推回到期：夹具控制，不等待真实时长。
	if _, err := env.pool.Exec(
		ctx,
		`
		UPDATE ai_images
		SET cleanup_lease_until = clock_timestamp() - INTERVAL '1 second'
		WHERE id = $1::uuid
		`,
		takeoverID,
	); err != nil {
		t.Fatalf("推回到期租约失败：%v", err)
	}

	// 接管轮：第二次 Delete 走探针包住的真实对象存储。
	probe := &aiCleanupIntegrationDeleteProbe{underlying: store}
	takeoverCache := &aIImageCleanupCacheStub{}
	takeoverCleanup, err := NewAIImageCleanupService(
		env.repo,
		probe,
		takeoverCache,
		AIImageCleanupServiceOptions{},
	)
	if err != nil {
		t.Fatalf("构造接管清理服务失败：%v", err)
	}

	takeoverResult, err := takeoverCleanup.Cleanup(ctx)
	if err != nil {
		t.Fatalf("接管清理必须成功：%v", err)
	}
	if want := (AIImageCleanupResult{Claimed: 1, Completed: 1}); takeoverResult != want {
		t.Fatalf("接管清理结果不符：%+v", takeoverResult)
	}

	probeCalls, probeErrs := probe.recorded()
	if len(probeCalls) != 1 || probeCalls[0] != takeoverKey {
		t.Fatalf("接管轮必须只对已删对象调用一次 Delete：%v", probeCalls)
	}
	// 对象的真实缺失已由上面的 Stat=ErrObjectNotFound 证明。S3 的 DeleteObject 是
	// 幂等操作：删除不存在的键返回成功；若实现返回对象不存在哨兵，服务同样按完成
	// 处理。两种结果都必须被视为“对象已完成”。
	if len(probeErrs) != 1 ||
		(probeErrs[0] != nil && !errors.Is(probeErrs[0], storage.ErrObjectNotFound)) {
		t.Fatalf("接管轮真实删除必须按对象已完成返回：%v", probeErrs)
	}

	// 接管完成墓碑：版本 1（创建）→2（A 领取）→3（接管领取）→4（完成）。
	stored = env.loadStoredImage(t, takeoverID)
	if stored.status != "deleted" ||
		stored.objectKey != nil ||
		stored.version != 4 ||
		stored.deletedAt == nil ||
		stored.cleanupLeaseUntil != nil {
		t.Fatalf("接管后必须落墓碑：%+v", stored)
	}
	if scopes := takeoverCache.recordedScopes(); len(scopes) != 0 {
		t.Fatalf("无引用行不得产生失效作用域：%v", scopes)
	}
}
