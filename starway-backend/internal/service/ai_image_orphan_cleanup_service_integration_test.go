package service

import (
	"context" // 建立隔离数据库与真实对象存储调用。
	"errors"  // 判定对象不存在哨兵。
	"fmt"     // 构造适配器的防御性错误文本。
	"os"      // 读取既有测试库与对象存储变量。
	"strconv" // 解析对象存储是否使用 SSL。
	"strings" // 校验测试桶名称并断言前缀。
	"sync"    // 保护适配器在服务调用期间的记录。
	"testing" // 编写真实依赖集成测试。
	"time"    // 计算真实对象年龄与测试宽限期。

	"github.com/wxw-wxw-wxw/starway/internal/storage" // 使用真实 S3 对象存储。
)

// 本文件是任务 15 的真实依赖集成测试：真实 PostgreSQL（复用任务 14 同包的独占
// schema 助手，schema 名在本文件里显式 t.Logf 留档）加真实 MinIO/S3，孤儿扫描
// 从列举到删除全程走生产代码。
//
// 枚举隔离（批复口径）：测试专属适配器把实际传给 MinIO 的 List 前缀收窄到本轮
// 随机子前缀 ai-images/integration/<suffix>/，不是先枚举整个 ai-images/ 再过滤
// 结果；同时断言生产服务传入的确实是 ai-images/。适配器只用于隔离，不新增生产
// 可调前缀后门；Delete 在转发之前必须同时通过「本轮子前缀」与「精确允许集合」两道
// 守卫，越界立即返回错误、真实存储零调用，事后调用记录与拒绝记录一并保留。
//
// 年龄边界：真实对象的 LastModified 由对象存储决定，测试不伪造、不改服务器时钟。
// 默认 24h 宽限期用于证明“新对象保留”；旧对象删除用按真实年龄推导的显式短宽限期
// （取最小年龄的一半，并先断言最小年龄不小于 20ms）验证。

// errOrphanIntegrationDeleteOutOfBounds 表示删除调用越出本轮允许范围：守卫在转发之前
// 返回它，真实对象存储零调用。它只存在于测试里，生产服务看不到、也不需要知道它。
var errOrphanIntegrationDeleteOutOfBounds = errors.New(
	"orphan integration delete outside the current round's allowed keys",
)

// aiOrphanIntegrationStore 是本用例的存储适配器：收窄 List、透传 Stat、并在 Delete
// 转发之前用「本轮子前缀 + 精确允许集合」两道守卫拦截越界删除；同时记录全部列举前缀、
// 删除尝试、被拒绝的越界调用与真正转发给真实存储的删除次数。
type aiOrphanIntegrationStore struct {
	t *testing.T

	real *storage.S3ObjectStorage

	// innerPrefix 是实际交给 MinIO 的本轮随机构子前缀。
	innerPrefix string

	// allowedKeys 是本轮明确创建、允许删除的对象键集合；它在构造后只读。
	allowedKeys map[string]struct{}

	mu sync.Mutex

	listPrefixes []string

	deleteCalls []string

	// rejectedDeletes 记录被守卫拒绝、未转发给真实存储的对象键。
	rejectedDeletes []string

	// forwardedDeletes 统计真正到达真实存储的删除调用。
	forwardedDeletes int
}

// List 断言生产服务请求固定图片前缀，但只把本轮子前缀交给真实 MinIO。
func (s *aiOrphanIntegrationStore) List(
	ctx context.Context,
	input storage.ListObjectsInput,
) ([]storage.ObjectInfo, error) {
	s.mu.Lock()
	s.listPrefixes = append(s.listPrefixes, input.Prefix)
	s.mu.Unlock()

	if input.Prefix != aiImageObjectKeyPrefix {
		return nil, fmt.Errorf(
			"孤儿扫描必须请求 %q，实际 %q",
			aiImageObjectKeyPrefix,
			input.Prefix,
		)
	}

	return s.real.List(
		ctx,
		storage.ListObjectsInput{Prefix: s.innerPrefix},
	)
}

// Stat 透传真实对象复核。
func (s *aiOrphanIntegrationStore) Stat(
	ctx context.Context,
	objectKey string,
) (*storage.ObjectInfo, error) {
	return s.real.Stat(ctx, objectKey)
}

// Delete 先记录尝试，再做事前守卫：对象键必须同时位于本轮子前缀下、且登记在本轮
// 明确创建的允许集合内，才允许转发给真实存储；越界立即返回错误，真实存储零调用。
// 事后调用记录与拒绝记录都保留，供用例核对。
func (s *aiOrphanIntegrationStore) Delete(
	ctx context.Context,
	objectKey string,
) error {
	s.mu.Lock()

	s.deleteCalls = append(s.deleteCalls, objectKey)
	_, allowed := s.allowedKeys[objectKey]

	s.mu.Unlock()

	if !strings.HasPrefix(objectKey, s.innerPrefix) || !allowed {
		s.mu.Lock()
		s.rejectedDeletes = append(s.rejectedDeletes, objectKey)
		s.mu.Unlock()

		return errOrphanIntegrationDeleteOutOfBounds
	}

	s.mu.Lock()
	s.forwardedDeletes++
	s.mu.Unlock()

	return s.real.Delete(ctx, objectKey)
}

// recordedRejectedDeletes 返回被守卫拒绝、未转发给真实存储的对象键副本。
func (s *aiOrphanIntegrationStore) recordedRejectedDeletes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.rejectedDeletes...)
}

// forwardedDeleteCount 返回真正到达真实存储的删除调用次数。
func (s *aiOrphanIntegrationStore) forwardedDeleteCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.forwardedDeletes
}

// recordedListPrefixes 返回列举前缀记录的副本。
func (s *aiOrphanIntegrationStore) recordedListPrefixes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.listPrefixes...)
}

// recordedDeleteCalls 返回删除调用记录的副本。
func (s *aiOrphanIntegrationStore) recordedDeleteCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.deleteCalls...)
}

// requireOrphanS3TestEnv 读取并核对真实依赖变量；缺变量时按可选集成测试跳过。
func requireOrphanS3TestEnv(t *testing.T) (*storage.S3ObjectStorage, string) {
	t.Helper()

	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("未配置 TEST_DATABASE_URL，跳过可选孤儿扫描集成测试")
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
		t.Skip("未配置 TEST_OBJECT_STORAGE_*，跳过可选孤儿扫描集成测试")
	}

	if strings.ToLower(bucket) != aiCleanupIntegrationTestBucket {
		t.Fatal("孤儿扫描集成测试只能使用 starway-test-submissions 隔离存储桶")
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

	return store, bucket
}

// TestAIImageOrphanCleanupService_S3Integration 用真实 PostgreSQL 与真实 MinIO
// 跑孤儿扫描：默认 24h 宽限期下新对象全部保留；按真实年龄推导的短宽限期下，
// 无记录对象被真实删除、有记录对象保留、其他业务对象不动，且全部操作只涉及
// 本轮明确记录的对象键。
func TestAIImageOrphanCleanupService_S3Integration(
	t *testing.T,
) {
	store, _ := requireOrphanS3TestEnv(t)

	env := createAIImageCleanupIntegrationEnv(t)
	// 记录本用例实际使用的精确 schema 名（-v 输出留档）；清理由助手按精确名
	// 整片删除，不做任何前缀匹配。
	t.Logf("孤儿集成用例复用隔离 schema：%s", env.schema)

	ctx := context.Background()

	randomSuffix := aiCleanupIntegrationRandomHex(t, 6)
	innerPrefix := "ai-images/integration/" + randomSuffix + "/"
	outsideSuffix := aiCleanupIntegrationRandomHex(t, 6)
	outsideKey := "ai-images/integration/" + outsideSuffix + "/untouched.bin"

	orphanOldKey := innerPrefix + "orphan-old.png"
	recordedKey := innerPrefix + "recorded.png"
	freshKey := innerPrefix + "fresh.png"

	recordedKeys := []string{orphanOldKey, recordedKey, freshKey, outsideKey}

	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer cancel()

		for _, objectKey := range recordedKeys {
			_ = store.Delete(cleanupContext, objectKey)
		}
	})

	upload := func(objectKey string) {
		t.Helper()

		payload := "orphan cleanup integration object"

		_, err := store.Put(
			ctx,
			storage.PutObjectInput{
				ObjectKey:   objectKey,
				Reader:      strings.NewReader(payload),
				SizeBytes:   int64(len(payload)),
				ContentType: "image/png",
			},
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	upload(orphanOldKey)
	upload(recordedKey)
	upload(freshKey)
	upload(outsideKey)

	// recordedKey 有一条真实的 ready 图片记录：存在性查询必须保留它。
	recordedID := env.insertReadyImage(
		t,
		"orphan-recorded",
		recordedKey,
		env.now.Add(24*time.Hour),
	)

	// 真实年龄全部由对象存储给出：取上传后的数据库时间与三个对象在 List 里的
	// LastModified 的最小年龄，短宽限期取其一半，保证三个对象在扫描时刻都严格
	// 超过宽限期。必须用 List 口径推导：MinIO 的 StatObject 会把 LastModified
	// 截断到整秒，用 Stat 推导会高估年龄，让宽限期相对 List 年龄偏大。
	var uploadedAt time.Time
	if err := env.pool.QueryRow(
		ctx,
		"SELECT clock_timestamp()",
	).Scan(&uploadedAt); err != nil {
		t.Fatalf("读取数据库时间失败：%v", err)
	}

	listed, err := store.List(ctx, storage.ListObjectsInput{Prefix: innerPrefix})
	if err != nil {
		t.Fatalf("复核上传对象失败：%v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("本轮子前缀必须恰好三个对象：%d", len(listed))
	}

	minAge := 24 * time.Hour
	for _, object := range listed {
		age := uploadedAt.Sub(object.LastModified)
		if age < minAge {
			minAge = age
		}
	}
	if minAge < 20*time.Millisecond {
		t.Fatalf("环境无法构造确定的真实年龄边界：最小年龄=%s", minAge)
	}
	grace := minAge / 2

	t.Logf(
		"真实枚举范围：%s（生产服务请求 ai-images/，适配器收窄到本轮子前缀）",
		innerPrefix,
	)

	allowedKeys := make(map[string]struct{}, len(recordedKeys))
	for _, objectKey := range recordedKeys {
		allowedKeys[objectKey] = struct{}{}
	}

	adapter := &aiOrphanIntegrationStore{
		t:           t,
		real:        store,
		innerPrefix: innerPrefix,
		allowedKeys: allowedKeys,
	}

	// 第一轮：默认 24h 宽限期，三个新对象全部保留。
	defaultCleanup, err := NewAIImageOrphanCleanupService(
		env.repo,
		adapter,
		AIImageOrphanCleanupOptions{},
	)
	if err != nil {
		t.Fatalf("构造默认孤儿清理服务失败：%v", err)
	}

	defaultResult, err := defaultCleanup.Cleanup(ctx)
	if err != nil {
		t.Fatalf("默认宽限期扫描必须成功：%v", err)
	}
	wantDefault := AIImageOrphanCleanupResult{
		Scanned:       3,
		RecentSkipped: 3,
	}
	if defaultResult != wantDefault {
		t.Fatalf("默认宽限期必须保留全部新对象：%+v", defaultResult)
	}

	for _, objectKey := range []string{orphanOldKey, recordedKey, freshKey, outsideKey} {
		if _, err := store.Stat(ctx, objectKey); err != nil {
			t.Fatalf("默认宽限期内对象必须保留：key=%s err=%v", objectKey, err)
		}
	}
	if calls := adapter.recordedDeleteCalls(); len(calls) != 0 {
		t.Fatalf("默认宽限期不得删除任何对象：%v", calls)
	}
	if forwarded := adapter.forwardedDeleteCount(); forwarded != 0 {
		t.Fatalf("默认宽限期不得把删除转发给真实存储：%d", forwarded)
	}

	// 第二轮：按真实年龄推导的短宽限期。无记录对象真实删除；有记录对象保留；
	// 子前缀之外的控制对象完全不可见。
	shortCleanup, err := NewAIImageOrphanCleanupService(
		env.repo,
		adapter,
		AIImageOrphanCleanupOptions{GracePeriod: grace},
	)
	if err != nil {
		t.Fatalf("构造短宽限期孤儿清理服务失败：%v", err)
	}

	shortResult, err := shortCleanup.Cleanup(ctx)
	if err != nil {
		t.Fatalf("短宽限期扫描必须成功：%v", err)
	}
	wantShort := AIImageOrphanCleanupResult{
		Scanned:    3,
		Eligible:   3,
		Referenced: 1,
		Deleted:    2,
	}
	if shortResult != wantShort {
		t.Fatalf("短宽限期扫描结果不符：%+v", shortResult)
	}

	// 本轮明确记录的两个孤儿必须被真实删除。
	for _, objectKey := range []string{orphanOldKey, freshKey} {
		if _, err := store.Stat(ctx, objectKey); !errors.Is(err, storage.ErrObjectNotFound) {
			t.Fatalf("孤儿对象必须被真实删除：key=%s err=%v", objectKey, err)
		}
	}

	// 有记录对象必须保留字节，数据库行也必须原样不动。
	if _, err := store.Stat(ctx, recordedKey); err != nil {
		t.Fatalf("有记录对象必须保留：%v", err)
	}
	stored := env.loadStoredImage(t, recordedID)
	if stored.status != "ready" ||
		stored.objectKey == nil ||
		*stored.objectKey != recordedKey ||
		stored.version != 1 ||
		stored.deletedAt != nil {
		t.Fatalf("有记录对象对应的数据库行不得被孤儿扫描改动：%+v", stored)
	}

	// 子前缀之外的控制对象必须仍然存在。
	if _, err := store.Stat(ctx, outsideKey); err != nil {
		t.Fatalf("本轮子前缀之外的对象必须保留：%v", err)
	}

	// 删除调用只允许指向本轮明确记录的对象键，且恰好是这两个孤儿。
	deleteCalls := adapter.recordedDeleteCalls()
	if len(deleteCalls) != 2 {
		t.Fatalf("本轮必须恰好删除两个孤儿：%v", deleteCalls)
	}

	recordedSet := map[string]struct{}{}
	for _, objectKey := range recordedKeys {
		recordedSet[objectKey] = struct{}{}
	}

	deletedSet := map[string]int{}
	for _, objectKey := range deleteCalls {
		if _, ok := recordedSet[objectKey]; !ok {
			t.Fatalf("删除调用越出本轮记录键：%q", objectKey)
		}
		if objectKey == recordedKey || objectKey == outsideKey {
			t.Fatalf("有记录对象与控制对象不得被删除：%q", objectKey)
		}
		deletedSet[objectKey]++
	}
	if deletedSet[orphanOldKey] != 1 || deletedSet[freshKey] != 1 {
		t.Fatalf("两个孤儿必须各删除一次：%v", deleteCalls)
	}

	// 生产服务不得尝试删除本轮允许集合之外的对象；两次删除必须都真正到达真实存储。
	if rejected := adapter.recordedRejectedDeletes(); len(rejected) != 0 {
		t.Fatalf("生产服务不得尝试删除本轮允许集合之外的对象：%v", rejected)
	}
	if forwarded := adapter.forwardedDeleteCount(); forwarded != 2 {
		t.Fatalf("必须恰好两次删除真正到达真实存储：%d", forwarded)
	}

	// 生产服务两次都请求 ai-images/，真实枚举只发生在本轮子前缀。
	prefixes := adapter.recordedListPrefixes()
	if len(prefixes) != 2 {
		t.Fatalf("两次扫描必须各列举一次：%v", prefixes)
	}
	for _, prefix := range prefixes {
		if prefix != aiImageObjectKeyPrefix {
			t.Fatalf("生产服务必须请求固定图片前缀：%v", prefixes)
		}
	}
}

// TestAIImageOrphanCleanupService_S3IntegrationDeleteGuard 证明适配器的删除守卫在
// 转发之前拦截一切越界删除：子前缀内但未登记、与本轮子前缀平行、以及完全无关前缀的
// 对象键都立即返回稳定错误，真实存储零调用；守卫只用本轮创建的对象做正向对照，
// 不操作任何真实的非本轮对象。
func TestAIImageOrphanCleanupService_S3IntegrationDeleteGuard(
	t *testing.T,
) {
	store, _ := requireOrphanS3TestEnv(t)

	ctx := context.Background()

	innerPrefix := "ai-images/integration/" + aiCleanupIntegrationRandomHex(t, 6) + "/"
	allowedKey := innerPrefix + "guard-allowed.png"

	allowedKeys := map[string]struct{}{allowedKey: {}}

	adapter := &aiOrphanIntegrationStore{
		t:           t,
		real:        store,
		innerPrefix: innerPrefix,
		allowedKeys: allowedKeys,
	}

	outOfBounds := []string{
		innerPrefix + "not-registered.png",
		"ai-images/integration/" + aiCleanupIntegrationRandomHex(t, 6) + "/parallel.png",
		"submissions/outside-attachment.bin",
		"ai-images/" + strings.Repeat("f", 64),
	}

	for _, objectKey := range outOfBounds {
		if err := adapter.Delete(ctx, objectKey); !errors.Is(
			err,
			errOrphanIntegrationDeleteOutOfBounds,
		) {
			t.Fatalf("越界删除必须被守卫拒绝：err=%v", err)
		}
	}

	if forwarded := adapter.forwardedDeleteCount(); forwarded != 0 {
		t.Fatalf("越界删除不得转发给真实存储：%d", forwarded)
	}

	if rejected := adapter.recordedRejectedDeletes(); len(rejected) != len(outOfBounds) {
		t.Fatalf("守卫必须逐次记录越界拒绝：%v", rejected)
	}

	if calls := adapter.recordedDeleteCalls(); len(calls) != len(outOfBounds) {
		t.Fatalf("事后调用记录必须保留全部尝试：%v", calls)
	}

	// 正向对照：本轮创建、且登记进允许集合的对象可以真正删除。
	payload := "orphan delete guard control"

	if _, err := store.Put(
		ctx,
		storage.PutObjectInput{
			ObjectKey:   allowedKey,
			Reader:      strings.NewReader(payload),
			SizeBytes:   int64(len(payload)),
			ContentType: "image/png",
		},
	); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer cancel()

		_ = store.Delete(cleanupContext, allowedKey)
	})

	if err := adapter.Delete(ctx, allowedKey); err != nil {
		t.Fatalf("登记在本轮允许集合内的对象必须可以删除：%v", err)
	}

	if forwarded := adapter.forwardedDeleteCount(); forwarded != 1 {
		t.Fatalf("允许集合内的删除必须恰好转发一次：%d", forwarded)
	}

	if rejected := adapter.recordedRejectedDeletes(); len(rejected) != len(outOfBounds) {
		t.Fatalf("正向删除不得产生新的拒绝记录：%v", rejected)
	}

	if _, err := store.Stat(ctx, allowedKey); !errors.Is(
		err,
		storage.ErrObjectNotFound,
	) {
		t.Fatalf("正向对照对象必须被真实删除：err=%v", err)
	}
}
