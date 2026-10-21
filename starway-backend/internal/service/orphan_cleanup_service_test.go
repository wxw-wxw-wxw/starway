package service

import (
	"context" // 创建孤儿对象清理测试上下文。
	"errors"  // 构造并判断数据库和存储失败。
	"os"      // 读取可选的真实 S3 集成测试环境变量。
	"strconv" // 解析集成测试是否使用 SSL。
	"strings" // 校验测试桶名称并创建上传数据流。
	"testing" // 编写孤儿对象清理单元测试。
	"time"    // 构造宽限期边界前后的对象修改时间。

	"github.com/wxw-wxw-wxw/starway/internal/storage"             // 使用统一对象存储接口和 S3 实现。
	"github.com/wxw-wxw-wxw/starway/internal/storage/storagetest" // 使用可观察、可注入失败的模拟存储。
)

func TestOrphanCleanupService_Cleanup(
	t *testing.T,
) {
	now := time.Date(2026, time.September, 6, 12, 0, 0, 0, time.UTC)
	store := storagetest.NewFakeObjectStorage()
	store.SeedObjectAt("submissions/a-orphan", []byte("a"), "text/plain", now.Add(-25*time.Hour))
	store.SeedObjectAt("submissions/b-referenced", []byte("b"), "text/plain", now.Add(-48*time.Hour))
	store.SeedObjectAt("submissions/c-recent", []byte("c"), "text/plain", now.Add(-23*time.Hour))
	store.SeedObjectAt("submissions/d-unknown-time", []byte("d"), "text/plain", time.Time{})
	store.SeedObjectAt("submissions/e-boundary", []byte("e"), "text/plain", now.Add(-24*time.Hour))
	store.SeedObjectAt("other/f-untouched", []byte("f"), "text/plain", now.Add(-48*time.Hour))
	references := &orphanReferenceReaderFake{
		references: map[string]bool{
			"submissions/b-referenced": true,
		},
	}

	cleanup, err := NewOrphanCleanupService(store, references, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cleanup.now = func() time.Time { return now }

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Scanned != 5 ||
		result.Eligible != 2 ||
		result.Referenced != 1 ||
		result.RecentSkipped != 3 ||
		result.Deleted != 1 {
		t.Fatalf("清理统计不正确：%+v", result)
	}
	if calls := store.DeleteCalls(); len(calls) != 1 || calls[0] != "submissions/a-orphan" {
		t.Fatalf("孤儿对象删除调用不正确：%v", calls)
	}
	if _, exists := store.Object("submissions/a-orphan"); exists {
		t.Fatal("超过宽限期且无引用的对象应被删除")
	}
	for _, objectKey := range []string{
		"submissions/b-referenced",
		"submissions/c-recent",
		"submissions/d-unknown-time",
		"submissions/e-boundary",
		"other/f-untouched",
	} {
		if _, exists := store.Object(objectKey); !exists {
			t.Fatalf("受保护对象不应被删除：%s", objectKey)
		}
	}
}

func TestOrphanCleanupService_DatabaseErrorDeletesNothing(
	t *testing.T,
) {
	now := time.Date(2026, time.September, 6, 12, 0, 0, 0, time.UTC)
	store := storagetest.NewFakeObjectStorage()
	store.SeedObjectAt("submissions/a-first", []byte("a"), "text/plain", now.Add(-48*time.Hour))
	store.SeedObjectAt("submissions/b-second", []byte("b"), "text/plain", now.Add(-48*time.Hour))
	databaseError := errors.New("database unavailable")
	references := &orphanReferenceReaderFake{
		failAtCall: 2,
		failure:    databaseError,
	}
	cleanup, err := NewOrphanCleanupService(store, references, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cleanup.now = func() time.Time { return now }

	_, err = cleanup.Cleanup(context.Background())
	if !errors.Is(err, databaseError) {
		t.Fatalf("应保留数据库错误：%v", err)
	}
	if len(store.DeleteCalls()) != 0 {
		t.Fatal("任一数据库引用检查失败时，本轮不应删除任何对象")
	}
}

func TestOrphanCleanupService_StorageErrors(
	t *testing.T,
) {
	t.Run("list_failure", func(t *testing.T) {
		store := storagetest.NewFakeObjectStorage()
		store.SetListFailure(storage.ErrStorageUnavailable)
		cleanup, err := NewOrphanCleanupService(
			store,
			&orphanReferenceReaderFake{},
			24*time.Hour,
		)
		if err != nil {
			t.Fatal(err)
		}

		_, err = cleanup.Cleanup(context.Background())
		if !errors.Is(err, storage.ErrStorageUnavailable) ||
			len(store.DeleteCalls()) != 0 {
			t.Fatalf("列举失败应停止清理：%v", err)
		}
	})

	t.Run("delete_failure", func(t *testing.T) {
		now := time.Date(2026, time.September, 6, 12, 0, 0, 0, time.UTC)
		store := storagetest.NewFakeObjectStorage()
		store.SeedObjectAt("submissions/orphan", []byte("a"), "text/plain", now.Add(-48*time.Hour))
		store.SetDeleteFailure(storage.ErrStorageUnavailable)
		cleanup, err := NewOrphanCleanupService(
			store,
			&orphanReferenceReaderFake{},
			24*time.Hour,
		)
		if err != nil {
			t.Fatal(err)
		}
		cleanup.now = func() time.Time { return now }

		result, err := cleanup.Cleanup(context.Background())
		if !errors.Is(err, storage.ErrStorageUnavailable) ||
			result.Deleted != 0 ||
			len(store.DeleteCalls()) != 1 {
			t.Fatalf("删除失败结果不正确：result=%+v err=%v", result, err)
		}
	})
}

// TestOrphanCleanupService_CleanupCancelledBeforeStart 证明上下文在进入清理前已结束时，
// 对象列举、数据库引用检查与对象删除都不会发生。
func TestOrphanCleanupService_CleanupCancelledBeforeStart(
	t *testing.T,
) {
	now := time.Date(2026, time.September, 6, 12, 0, 0, 0, time.UTC)
	store := &orphanObjectStoreFake{
		FakeObjectStorage: storagetest.NewFakeObjectStorage(),
	}
	store.SeedObjectAt("submissions/a-orphan", []byte("a"), "text/plain", now.Add(-48*time.Hour))
	references := &orphanReferenceReaderFake{}
	cleanup, err := NewOrphanCleanupService(store, references, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cleanup.now = func() time.Time { return now }

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := cleanup.Cleanup(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的上下文必须返回取消错误：%v", err)
	}
	if calls := store.ListCalls(); len(calls) != 0 {
		t.Fatalf("上下文已结束时不得列举对象：%v", calls)
	}
	if len(references.calls) != 0 {
		t.Fatalf("上下文已结束时不得发起数据库引用检查：%v", references.calls)
	}
	if calls := store.DeleteCalls(); len(calls) != 0 {
		t.Fatalf("上下文已结束时不得删除对象：%v", calls)
	}
	if result != (OrphanCleanupResult{}) {
		t.Fatalf("上下文已结束时统计应保持为零值：%+v", result)
	}
}

// TestOrphanCleanupService_CleanupCancelledDuringReferenceChecks 证明引用检查期间取消后，
// 后续引用检查与全部删除都不再发起。
func TestOrphanCleanupService_CleanupCancelledDuringReferenceChecks(
	t *testing.T,
) {
	now := time.Date(2026, time.September, 6, 12, 0, 0, 0, time.UTC)
	store := &orphanObjectStoreFake{
		FakeObjectStorage: storagetest.NewFakeObjectStorage(),
	}
	store.SeedObjectAt("submissions/a-first", []byte("a"), "text/plain", now.Add(-48*time.Hour))
	store.SeedObjectAt("submissions/b-second", []byte("b"), "text/plain", now.Add(-48*time.Hour))
	store.SeedObjectAt("submissions/c-third", []byte("c"), "text/plain", now.Add(-48*time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 第一次引用检查返回后取消上下文：后续检查与删除都必须被服务自己拦下。
	references := &orphanReferenceReaderFake{
		onCall: func(callIndex int, _ string) {
			if callIndex == 1 {
				cancel()
			}
		},
	}

	cleanup, err := NewOrphanCleanupService(store, references, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cleanup.now = func() time.Time { return now }

	result, err := cleanup.Cleanup(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("引用检查期间取消必须返回取消错误：%v", err)
	}
	if len(references.calls) != 1 {
		t.Fatalf("取消后不得继续引用检查，实际调用：%v", references.calls)
	}
	if calls := store.DeleteCalls(); len(calls) != 0 {
		t.Fatalf("取消后不得进入删除阶段：%v", calls)
	}
	if result.Deleted != 0 {
		t.Fatalf("取消后删除数量必须为零：%+v", result)
	}
}

// TestOrphanCleanupService_CleanupCancelledAfterFirstDelete 证明第一项删除完成后取消，
// 第二项及后续删除不再发起，而已经完成的数量保留在统计里。
func TestOrphanCleanupService_CleanupCancelledAfterFirstDelete(
	t *testing.T,
) {
	now := time.Date(2026, time.September, 6, 12, 0, 0, 0, time.UTC)
	store := &orphanObjectStoreFake{
		FakeObjectStorage: storagetest.NewFakeObjectStorage(),
	}
	store.SeedObjectAt("submissions/a-first", []byte("a"), "text/plain", now.Add(-48*time.Hour))
	store.SeedObjectAt("submissions/b-second", []byte("b"), "text/plain", now.Add(-48*time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 第一项删除成功后取消上下文：第二项不得再被删除，已删除数量不得被清掉。
	store.onDelete = func(deleteIndex int) {
		if deleteIndex == 1 {
			cancel()
		}
	}

	cleanup, err := NewOrphanCleanupService(store, &orphanReferenceReaderFake{}, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cleanup.now = func() time.Time { return now }

	result, err := cleanup.Cleanup(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("删除阶段取消必须返回取消错误：%v", err)
	}
	deleted := store.DeleteCalls()
	if len(deleted) != 1 || deleted[0] != "submissions/a-first" {
		t.Fatalf("取消后只允许第一项删除，实际：%v", deleted)
	}
	if result.Deleted != 1 {
		t.Fatalf("已经完成的删除数量必须保留：%+v", result)
	}
	if _, exists := store.Object("submissions/b-second"); !exists {
		t.Fatal("取消后不得删除第二项孤儿对象")
	}
}

func TestOrphanCleanupService_S3Integration(
	t *testing.T,
) {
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
		t.Skip("未配置 TEST_OBJECT_STORAGE_*，跳过可选孤儿对象集成测试")
	}

	if strings.ToLower(bucket) != "starway-test-submissions" {
		t.Fatal("孤儿对象集成测试只能使用 starway-test-submissions 隔离存储桶")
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

	existingObjects, err := store.List(
		context.Background(),
		storage.ListObjectsInput{
			Prefix: submissionObjectPrefix,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(existingObjects) != 0 {
		t.Fatalf(
			"测试前 submissions/ 必须为空，当前有 %d 个对象",
			len(existingObjects),
		)
	}

	testID := strconv.FormatInt(
		time.Now().UnixNano(),
		10,
	)
	orphanKey := submissionObjectPrefix +
		"integration/" +
		testID +
		"/orphan.txt"
	referencedKey := submissionObjectPrefix +
		"integration/" +
		testID +
		"/referenced.txt"

	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer cancel()

		_ = store.Delete(cleanupContext, orphanKey)
		_ = store.Delete(cleanupContext, referencedKey)
	})

	upload := func(
		objectKey string,
		content string,
	) {
		t.Helper()

		_, err := store.Put(
			context.Background(),
			storage.PutObjectInput{
				ObjectKey:   objectKey,
				Reader:      strings.NewReader(content),
				SizeBytes:   int64(len(content)),
				ContentType: "text/plain",
			},
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	upload(orphanKey, "orphan integration object")
	upload(referencedKey, "referenced integration object")

	references := &orphanReferenceReaderFake{
		references: map[string]bool{
			referencedKey: true,
		},
	}

	cleanup, err := NewOrphanCleanupService(
		store,
		references,
		24*time.Hour,
	)
	if err != nil {
		t.Fatal(err)
	}

	// 只推进测试服务的时钟，不修改电脑或 MinIO 的系统时间。
	cleanup.now = func() time.Time {
		return time.Now().UTC().Add(25 * time.Hour)
	}

	result, err := cleanup.Cleanup(
		context.Background(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Scanned != 2 ||
		result.Eligible != 2 ||
		result.Referenced != 1 ||
		result.RecentSkipped != 0 ||
		result.Deleted != 1 {
		t.Fatalf("真实存储清理统计不正确：%+v", result)
	}

	_, err = store.Stat(
		context.Background(),
		orphanKey,
	)
	if !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("孤儿对象应被真实删除：%v", err)
	}

	_, err = store.Stat(
		context.Background(),
		referencedKey,
	)
	if err != nil {
		t.Fatalf("数据库仍引用的对象必须保留：%v", err)
	}
}

func TestOrphanCleanupService_InvalidConfiguration(
	t *testing.T,
) {
	cleanup, err := NewOrphanCleanupService(
		storagetest.NewFakeObjectStorage(),
		&orphanReferenceReaderFake{},
		0,
	)
	if !errors.Is(err, ErrInvalidOrphanCleanupConfig) || cleanup != nil {
		t.Fatalf("无效宽限期应被拒绝：%v", err)
	}
}

type orphanReferenceReaderFake struct {
	references map[string]bool

	calls []string

	failAtCall int

	failure error

	// onCall 在每次引用检查返回前回调，用来在检查过程中制造取消。
	onCall func(callIndex int, objectKey string)
}

func (f *orphanReferenceReaderFake) ExistsByObjectKey(
	_ context.Context,
	objectKey string,
) (bool, error) {
	f.calls = append(f.calls, objectKey)

	if f.onCall != nil {
		f.onCall(len(f.calls), objectKey)
	}

	if f.failAtCall > 0 && len(f.calls) == f.failAtCall {
		return false, f.failure
	}

	return f.references[objectKey], nil
}

// orphanObjectStoreFake 在可观察假存储之上增加删除回调，并刻意让列举与删除都不检查上下文：
// 取消边界必须由清理服务自己负责，不能依赖某个恰好实现了上下文检查的存储实现。
// 否则「取消后不再调用」会由假存储代为满足，测试就变成了空证明。
type orphanObjectStoreFake struct {
	*storagetest.FakeObjectStorage

	onDelete func(deleteIndex int)
}

// List 用脱离取消的上下文调用底层假存储，让「取消后不得列举」只能由服务的显式检查保证。
func (f *orphanObjectStoreFake) List(
	ctx context.Context,
	input storage.ListObjectsInput,
) ([]storage.ObjectInfo, error) {
	return f.FakeObjectStorage.List(context.WithoutCancel(ctx), input)
}

// Delete 同样脱离取消调用底层假存储，删除成功后再按测试需要回调。
func (f *orphanObjectStoreFake) Delete(
	ctx context.Context,
	objectKey string,
) error {
	if err := f.FakeObjectStorage.Delete(
		context.WithoutCancel(ctx),
		objectKey,
	); err != nil {
		return err
	}

	if f.onDelete != nil {
		f.onDelete(len(f.DeleteCalls()))
	}

	return nil
}
