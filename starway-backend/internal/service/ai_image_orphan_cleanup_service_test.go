package service

import (
	"context" // 构造取消矩阵与替身调用的上下文。
	"errors"  // 判定稳定哨兵与包装错误。
	"fmt"     // 构造带对象键的底层错误验证不泄漏。
	"strings" // 断言错误文本不包含对象键与驱动细节。
	"testing" // 编写和运行 Go 自动化测试。
	"time"    // 构造观察时间与年龄边界。

	"github.com/wxw-wxw-wxw/starway/internal/storage" // 复用对象信息与不存在哨兵。
)

// 本文件是任务 15 的孤儿清理服务单测（`TestAIImageOrphanCleanupService_` 前缀，
// 真实依赖用例另见集成测试文件）。所有顺序或并发语义都用钩子与屏障表达，
// 不依赖 sleep：时间全部来自固定观察值与夹具取值。

// aiOrphanTestObservedAt 是本文件统一的数据库观察时间。
var aiOrphanTestObservedAt = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

// aiOrphanTestCutoff 是观察时间减 24h 的截止点；恰好等于它的对象不删。
func aiOrphanTestCutoff() time.Time {
	return aiOrphanTestObservedAt.Add(-defaultAIImageOrphanCleanupGracePeriod)
}

// aiOrphanTestEligibleObject 返回一条明显早于截止点的候选对象。
func aiOrphanTestEligibleObject(objectKey string) storage.ObjectInfo {
	return storage.ObjectInfo{
		ObjectKey:    objectKey,
		LastModified: aiOrphanTestCutoff().Add(-time.Hour),
	}
}

// aiOrphanInfoPtr 返回对象信息的指针副本。
func aiOrphanInfoPtr(info storage.ObjectInfo) *storage.ObjectInfo {
	return &info
}

// aiOrphanScanStoreFake 是 AIImageOrphanScanStore 的最小替身。
type aiOrphanScanStoreFake struct {
	scanTime time.Time

	scanErr error

	scanCalls int

	exists map[string]bool

	existsErr map[string]error

	existsCalls []string

	// existsHook 在每次存在性查询记录之后、返回之前调用，用来注入
	// “查询期间状态变化”的行为。
	existsHook func(objectKey string)
}

// GetOrphanScanTime 返回夹具观察时间或注入错误。
func (f *aiOrphanScanStoreFake) GetOrphanScanTime(
	ctx context.Context,
) (time.Time, error) {
	f.scanCalls++

	return f.scanTime, f.scanErr
}

// ExistsByObjectKey 返回夹具存在性并记录调用顺序。
func (f *aiOrphanScanStoreFake) ExistsByObjectKey(
	ctx context.Context,
	objectKey string,
) (bool, error) {
	f.existsCalls = append(f.existsCalls, objectKey)

	if f.existsHook != nil {
		f.existsHook(objectKey)
	}

	if err := f.existsErr[objectKey]; err != nil {
		return false, err
	}

	return f.exists[objectKey], nil
}

// aiOrphanObjectStoreFake 是 AIImageOrphanObjectStore 的最小替身。
type aiOrphanObjectStoreFake struct {
	objects []storage.ObjectInfo

	listErr error

	listCalls int

	listPrefixes []string

	stat map[string]*storage.ObjectInfo

	statErr map[string]error

	statCalls []string

	// statHook 在每次 Stat 记录之后、返回之前调用（复核屏障）。
	statHook func(objectKey string)

	deleteErr map[string]error

	deleteCalls []string

	// deleteHook 在每次 Delete 记录之后、返回之前调用（删除阶段取消）。
	deleteHook func(objectKey string)
}

// List 返回夹具对象并记录请求前缀。
func (f *aiOrphanObjectStoreFake) List(
	ctx context.Context,
	input storage.ListObjectsInput,
) ([]storage.ObjectInfo, error) {
	f.listCalls++
	f.listPrefixes = append(f.listPrefixes, input.Prefix)

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.objects, nil
}

// Stat 返回夹具对象信息或注入错误；未登记键返回 (nil, nil) 表示元数据不可确认。
func (f *aiOrphanObjectStoreFake) Stat(
	ctx context.Context,
	objectKey string,
) (*storage.ObjectInfo, error) {
	f.statCalls = append(f.statCalls, objectKey)

	if f.statHook != nil {
		f.statHook(objectKey)
	}

	if err := f.statErr[objectKey]; err != nil {
		return nil, err
	}

	if info, ok := f.stat[objectKey]; ok {
		return info, nil
	}

	return nil, nil
}

// Delete 记录调用并返回夹具错误。
func (f *aiOrphanObjectStoreFake) Delete(
	ctx context.Context,
	objectKey string,
) error {
	f.deleteCalls = append(f.deleteCalls, objectKey)

	if f.deleteHook != nil {
		f.deleteHook(objectKey)
	}

	return f.deleteErr[objectKey]
}

// newAIImageOrphanTestService 构造被测服务与两个替身。
func newAIImageOrphanTestService(
	t *testing.T,
	options AIImageOrphanCleanupOptions,
) (*AIImageOrphanCleanupService, *aiOrphanScanStoreFake, *aiOrphanObjectStoreFake) {
	t.Helper()

	store := &aiOrphanScanStoreFake{
		scanTime:  aiOrphanTestObservedAt,
		exists:    map[string]bool{},
		existsErr: map[string]error{},
	}
	objects := &aiOrphanObjectStoreFake{
		stat:      map[string]*storage.ObjectInfo{},
		statErr:   map[string]error{},
		deleteErr: map[string]error{},
	}

	cleanup, err := NewAIImageOrphanCleanupService(store, objects, options)
	if err != nil {
		t.Fatalf("构造孤儿清理服务失败：%v", err)
	}

	return cleanup, store, objects
}

// requireOrphanStableError 断言错误是对外稳定哨兵且保留底层原因。
func requireOrphanStableError(
	t *testing.T,
	err error,
	cause error,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("期望稳定错误，实际 nil")
	}
	if !errors.Is(err, ErrAIImageOrphanCleanupFailed) {
		t.Fatalf("错误必须是稳定哨兵：%v", err)
	}
	if err.Error() != "ai image orphan cleanup failed" {
		t.Fatalf("错误文本必须只有稳定哨兵：%q", err.Error())
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Fatalf("底层原因必须经 Unwrap 保留：%v", err)
	}
}

// TestAIImageOrphanCleanupService_CancelledBeforeStartZeroCalls 证明 ctx 已取消
// 时零数据库/存储调用。
func TestAIImageOrphanCleanupService_CancelledBeforeStartZeroCalls(t *testing.T) {
	cleanup, store, objects := newAIImageOrphanTestService(
		t,
		AIImageOrphanCleanupOptions{},
	)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := cleanup.Cleanup(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("期望父上下文取消：%v", err)
	}
	if result != (AIImageOrphanCleanupResult{}) {
		t.Fatalf("取消时不得产生计数：%+v", result)
	}
	if store.scanCalls != 0 || objects.listCalls != 0 ||
		len(objects.statCalls) != 0 || len(objects.deleteCalls) != 0 ||
		len(store.existsCalls) != 0 {
		t.Fatalf("取消时不得发起任何调用")
	}
}

// TestAIImageOrphanCleanupService_ScanTimeFailureDeletesNothing 证明观察时间失败
// 或为零值时失败关闭：零 List/Stat/Delete。
func TestAIImageOrphanCleanupService_ScanTimeFailureDeletesNothing(t *testing.T) {
	t.Run("数据库失败", func(t *testing.T) {
		cleanup, store, objects := newAIImageOrphanTestService(
			t,
			AIImageOrphanCleanupOptions{},
		)

		databaseErr := errors.New("dial backend:5432 failed")
		store.scanErr = databaseErr

		result, err := cleanup.Cleanup(context.Background())
		requireOrphanStableError(t, err, databaseErr)

		if result != (AIImageOrphanCleanupResult{}) || objects.listCalls != 0 {
			t.Fatalf("观察时间失败必须零调用：%+v list=%d", result, objects.listCalls)
		}
	})

	t.Run("零值时间", func(t *testing.T) {
		cleanup, store, objects := newAIImageOrphanTestService(
			t,
			AIImageOrphanCleanupOptions{},
		)

		store.scanTime = time.Time{}

		result, err := cleanup.Cleanup(context.Background())
		requireOrphanStableError(t, err, errAIImageOrphanScanTimeInvalid)

		if result != (AIImageOrphanCleanupResult{}) || objects.listCalls != 0 {
			t.Fatalf("零值观察时间必须失败关闭：%+v list=%d", result, objects.listCalls)
		}
	})
}

// TestAIImageOrphanCleanupService_PrefixAndDuplicateHandling 证明越界键与重复项
// 的处理：空前缀、非图片前缀不参与，重复键只删一次。
func TestAIImageOrphanCleanupService_PrefixAndDuplicateHandling(t *testing.T) {
	cleanup, store, objects := newAIImageOrphanTestService(
		t,
		AIImageOrphanCleanupOptions{},
	)

	duplicateKey := "ai-images/orphan.png"
	multibyteKey := "ai-images/图像-孤儿.png"

	objects.objects = []storage.ObjectInfo{
		{ObjectKey: "", LastModified: aiOrphanTestCutoff().Add(-time.Hour)},
		aiOrphanTestEligibleObject("submissions/foreign.png"),
		aiOrphanTestEligibleObject(duplicateKey),
		aiOrphanTestEligibleObject(duplicateKey),
		aiOrphanTestEligibleObject(multibyteKey),
	}
	objects.stat[duplicateKey] = aiOrphanInfoPtr(
		aiOrphanTestEligibleObject(duplicateKey),
	)
	objects.stat[multibyteKey] = aiOrphanInfoPtr(
		aiOrphanTestEligibleObject(multibyteKey),
	)

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("前缀与重复处理不得失败：%v", err)
	}

	want := AIImageOrphanCleanupResult{Scanned: 5, Eligible: 2, Deleted: 2}
	if result != want {
		t.Fatalf("计数不符：%+v", result)
	}

	if len(objects.listPrefixes) != 1 ||
		objects.listPrefixes[0] != aiImageObjectKeyPrefix {
		t.Fatalf("列举必须只请求图片前缀：%v", objects.listPrefixes)
	}

	// 越界键绝不进入检查或删除。
	for _, call := range append(append([]string{}, objects.statCalls...), objects.deleteCalls...) {
		if call != duplicateKey && call != multibyteKey {
			t.Fatalf("越界对象不得被触碰：%s", call)
		}
	}

	// 重复键只 Stat 一次、Delete 一次；存在性查询两次（阶段一 + 阶段二复核）。
	if got := len(objects.deleteCalls); got != 2 {
		t.Fatalf("重复键只能删除一次：%v", objects.deleteCalls)
	}
	if got := len(store.existsCalls); got != 4 {
		t.Fatalf("存在性查询必须一阶段一次、二阶段一次：%v", store.existsCalls)
	}
}

// TestAIImageOrphanCleanupService_AgeBoundaryStrictlyBefore 证明年龄边界严格：
// 零时间、未来时间与恰好等于截止点的对象都不删，只有严格更早的才删。
func TestAIImageOrphanCleanupService_AgeBoundaryStrictlyBefore(t *testing.T) {
	cleanup, _, objects := newAIImageOrphanTestService(
		t,
		AIImageOrphanCleanupOptions{},
	)

	zeroKey := "ai-images/zero-time.png"
	futureKey := "ai-images/future.png"
	boundaryKey := "ai-images/boundary.png"
	justPastKey := "ai-images/just-past.png"

	objects.objects = []storage.ObjectInfo{
		{ObjectKey: zeroKey, LastModified: time.Time{}},
		{ObjectKey: futureKey, LastModified: aiOrphanTestObservedAt.Add(time.Hour)},
		{ObjectKey: boundaryKey, LastModified: aiOrphanTestCutoff()},
		{
			ObjectKey:    justPastKey,
			LastModified: aiOrphanTestCutoff().Add(-time.Nanosecond),
		},
	}
	objects.stat[justPastKey] = aiOrphanInfoPtr(storage.ObjectInfo{
		ObjectKey:    justPastKey,
		LastModified: aiOrphanTestCutoff().Add(-time.Nanosecond),
	})

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("边界扫描不得失败：%v", err)
	}

	want := AIImageOrphanCleanupResult{
		Scanned:       4,
		Eligible:      1,
		RecentSkipped: 3,
		Deleted:       1,
	}
	if result != want {
		t.Fatalf("边界计数不符：%+v", result)
	}
	if len(objects.deleteCalls) != 1 || objects.deleteCalls[0] != justPastKey {
		t.Fatalf("只有严格早于截止点的对象可删：%v", objects.deleteCalls)
	}
}

// TestAIImageOrphanCleanupService_AllChecksPrecedeDeletes 证明阶段一任一检查失败
// 时本轮 Delete 为零：后一个候选的数据库故障不能先删掉前一个孤儿。
func TestAIImageOrphanCleanupService_AllChecksPrecedeDeletes(t *testing.T) {
	cleanup, store, objects := newAIImageOrphanTestService(
		t,
		AIImageOrphanCleanupOptions{},
	)

	firstKey := "ai-images/first.png"
	secondKey := "ai-images/second.png"

	objects.objects = []storage.ObjectInfo{
		aiOrphanTestEligibleObject(firstKey),
		aiOrphanTestEligibleObject(secondKey),
	}

	databaseErr := errors.New("connection reset by peer")
	store.existsErr[secondKey] = databaseErr

	result, err := cleanup.Cleanup(context.Background())
	requireOrphanStableError(t, err, databaseErr)

	if result.Eligible != 2 || result.Deleted != 0 {
		t.Fatalf("候选检查失败时不得删除任何对象：%+v", result)
	}
	if len(objects.statCalls) != 0 || len(objects.deleteCalls) != 0 {
		t.Fatalf("阶段一未完成不得进入删除阶段：stat=%v delete=%v", objects.statCalls, objects.deleteCalls)
	}
}

// TestAIImageOrphanCleanupService_DeleteRechecksRecordAndAge 证明删除阶段先
// Stat 复核再查数据库再检查上下文：复核期间新增记录被最终查询拦下，对象变新或
// 元数据不可确认都不删。
func TestAIImageOrphanCleanupService_DeleteRechecksRecordAndAge(t *testing.T) {
	cleanup, store, objects := newAIImageOrphanTestService(
		t,
		AIImageOrphanCleanupOptions{},
	)

	appearingKey := "ai-images/appearing.png"
	freshAtStatKey := "ai-images/fresh-at-stat.png"
	nilInfoKey := "ai-images/nil-info.png"
	mismatchKey := "ai-images/mismatch.png"

	objects.objects = []storage.ObjectInfo{
		aiOrphanTestEligibleObject(appearingKey),
		aiOrphanTestEligibleObject(freshAtStatKey),
		aiOrphanTestEligibleObject(nilInfoKey),
		aiOrphanTestEligibleObject(mismatchKey),
	}

	// 屏障：appearingKey 在 Stat 复核期间新出现数据库记录。
	objects.statHook = func(objectKey string) {
		if objectKey == appearingKey {
			store.exists[appearingKey] = true
		}
	}
	objects.stat[appearingKey] = aiOrphanInfoPtr(
		aiOrphanTestEligibleObject(appearingKey),
	)
	objects.stat[freshAtStatKey] = aiOrphanInfoPtr(storage.ObjectInfo{
		ObjectKey:    freshAtStatKey,
		LastModified: aiOrphanTestCutoff().Add(time.Minute),
	})
	objects.stat[mismatchKey] = aiOrphanInfoPtr(
		aiOrphanTestEligibleObject("ai-images/other.png"),
	)

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("复核阶段不得失败：%v", err)
	}

	want := AIImageOrphanCleanupResult{
		Scanned:       4,
		Eligible:      4,
		RecentSkipped: 4,
	}
	if result != want {
		t.Fatalf("复核跳过计数不符：%+v", result)
	}
	if len(objects.deleteCalls) != 0 {
		t.Fatalf("复核不通过的对象绝不删除：%v", objects.deleteCalls)
	}

	// 新出现记录与对象变新都必须在最终数据库查询之前被拦下：
	// appearingKey 经过阶段一与阶段二共两次查询；Stat 已发现变新或元数据不可
	// 确认的对象只有阶段一那一次查询，不再进入最终查询。
	checksPerKey := map[string]int{}

	for _, call := range store.existsCalls {
		checksPerKey[call]++
	}

	if checksPerKey[appearingKey] != 2 {
		t.Fatalf("新出现记录必须经过阶段一与阶段二两次查询：%v", store.existsCalls)
	}
	for _, key := range []string{freshAtStatKey, nilInfoKey, mismatchKey} {
		if checksPerKey[key] != 1 {
			t.Fatalf("复核不通过的对象不得再发起最终查询：key=%s calls=%v", key, store.existsCalls)
		}
	}
}

// TestAIImageOrphanCleanupService_StatAndDeleteNotFoundSemantics 证明 Stat 与
// Delete 的对象不存在语义，以及其他错误必须停止新增删除并返回部分计数。
func TestAIImageOrphanCleanupService_StatAndDeleteNotFoundSemantics(t *testing.T) {
	cleanup, _, objects := newAIImageOrphanTestService(
		t,
		AIImageOrphanCleanupOptions{},
	)

	statNotFoundKey := "ai-images/stat-not-found.png"
	deleteOKKey := "ai-images/delete-ok.png"
	deleteNotFoundKey := "ai-images/delete-not-found.png"
	deleteWrappedNotFoundKey := "ai-images/delete-wrapped.png"
	deleteFailedKey := "ai-images/delete-failed.png"
	afterFailureKey := "ai-images/after-failure.png"

	keys := []string{
		statNotFoundKey,
		deleteOKKey,
		deleteNotFoundKey,
		deleteWrappedNotFoundKey,
		deleteFailedKey,
		afterFailureKey,
	}
	for _, key := range keys {
		objects.objects = append(objects.objects, aiOrphanTestEligibleObject(key))
		objects.stat[key] = aiOrphanInfoPtr(aiOrphanTestEligibleObject(key))
	}

	objects.statErr[statNotFoundKey] = storage.ErrObjectNotFound
	objects.deleteErr[deleteNotFoundKey] = storage.ErrObjectNotFound
	objects.deleteErr[deleteWrappedNotFoundKey] = fmt.Errorf(
		"delete object: %w",
		storage.ErrObjectNotFound,
	)
	deleteErr := errors.New("temporary network failure")
	objects.deleteErr[deleteFailedKey] = deleteErr

	result, err := cleanup.Cleanup(context.Background())
	requireOrphanStableError(t, err, deleteErr)

	want := AIImageOrphanCleanupResult{
		Scanned:  6,
		Eligible: 6,
		Deleted:  4,
	}
	if result != want {
		t.Fatalf("部分计数不符：%+v", result)
	}

	for _, call := range objects.deleteCalls {
		if call == statNotFoundKey {
			t.Fatalf("Stat 已不存在的对象不得调用 Delete")
		}
	}
	// 失败之后的候选不得再被 Stat 或 Delete。
	for _, call := range objects.statCalls {
		if call == afterFailureKey {
			t.Fatalf("删除失败后不得继续复核后续对象：%v", objects.statCalls)
		}
	}
	if len(objects.deleteCalls) != 4 ||
		objects.deleteCalls[3] != deleteFailedKey {
		t.Fatalf("删除调用序列不符：%v", objects.deleteCalls)
	}
}

// TestAIImageOrphanCleanupService_DeleteCapAndDuplicates 证明删除数量受批量上界
// 限制，但全部有界候选都先完成数据库检查；重复列表项只处理一次。
func TestAIImageOrphanCleanupService_DeleteCapAndDuplicates(t *testing.T) {
	cleanup, store, objects := newAIImageOrphanTestService(
		t,
		AIImageOrphanCleanupOptions{BatchSize: 2},
	)

	keys := []string{
		"ai-images/cap-a.png",
		"ai-images/cap-b.png",
		"ai-images/cap-c.png",
		"ai-images/cap-d.png",
	}

	objects.objects = []storage.ObjectInfo{
		aiOrphanTestEligibleObject(keys[0]),
		aiOrphanTestEligibleObject(keys[0]),
		aiOrphanTestEligibleObject(keys[1]),
		aiOrphanTestEligibleObject(keys[2]),
		aiOrphanTestEligibleObject(keys[3]),
	}
	for _, key := range keys {
		objects.stat[key] = aiOrphanInfoPtr(aiOrphanTestEligibleObject(key))
	}

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("批量上界扫描不得失败：%v", err)
	}

	want := AIImageOrphanCleanupResult{Scanned: 5, Eligible: 4, Deleted: 2}
	if result != want {
		t.Fatalf("上界计数不符：%+v", result)
	}
	if len(objects.deleteCalls) != 2 ||
		objects.deleteCalls[0] != keys[0] ||
		objects.deleteCalls[1] != keys[1] {
		t.Fatalf("删除必须按列举顺序受上界截断：%v", objects.deleteCalls)
	}
	// 阶段一必须覆盖全部四个候选，而不是只查前两个。
	if len(store.existsCalls) != 6 {
		t.Fatalf("阶段一必须检查全部候选：%v", store.existsCalls)
	}
}

// TestAIImageOrphanCleanupService_CancellationMatrix 证明检查中与首次删除后的
// 取消都停止新增调用并返回部分计数。
func TestAIImageOrphanCleanupService_CancellationMatrix(t *testing.T) {
	t.Run("检查中取消", func(t *testing.T) {
		cleanup, store, objects := newAIImageOrphanTestService(
			t,
			AIImageOrphanCleanupOptions{},
		)

		firstKey := "ai-images/cancel-check-first.png"
		secondKey := "ai-images/cancel-check-second.png"

		objects.objects = []storage.ObjectInfo{
			aiOrphanTestEligibleObject(firstKey),
			aiOrphanTestEligibleObject(secondKey),
		}

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		store.existsHook = func(objectKey string) {
			if objectKey == firstKey {
				cancel()
			}
		}

		result, err := cleanup.Cleanup(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("期望取消错误：%v", err)
		}
		if result.Deleted != 0 ||
			len(objects.statCalls) != 0 ||
			len(objects.deleteCalls) != 0 {
			t.Fatalf("检查中取消不得进入删除阶段：%+v", result)
		}
	})

	t.Run("首次删除后取消", func(t *testing.T) {
		cleanup, _, objects := newAIImageOrphanTestService(
			t,
			AIImageOrphanCleanupOptions{},
		)

		firstKey := "ai-images/cancel-delete-first.png"
		secondKey := "ai-images/cancel-delete-second.png"

		objects.objects = []storage.ObjectInfo{
			aiOrphanTestEligibleObject(firstKey),
			aiOrphanTestEligibleObject(secondKey),
		}
		objects.stat[firstKey] = aiOrphanInfoPtr(
			aiOrphanTestEligibleObject(firstKey),
		)
		objects.stat[secondKey] = aiOrphanInfoPtr(
			aiOrphanTestEligibleObject(secondKey),
		)

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)

		objects.deleteHook = func(objectKey string) {
			if objectKey == firstKey {
				cancel()
			}
		}

		result, err := cleanup.Cleanup(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("期望取消错误：%v", err)
		}
		if result.Deleted != 1 {
			t.Fatalf("已完成的第一项必须如实计数：%+v", result)
		}
		if len(objects.deleteCalls) != 1 ||
			objects.deleteCalls[0] != firstKey {
			t.Fatalf("取消后不得继续删除：%v", objects.deleteCalls)
		}
		for _, call := range objects.statCalls {
			if call == secondKey {
				t.Fatalf("取消后不得复核第二个对象：%v", objects.statCalls)
			}
		}
	})
}

// TestAIImageOrphanCleanupService_ErrorsDoNotLeakKeys 证明对外错误只输出稳定
// 哨兵，不泄漏对象键、驱动细节或凭据文本。
func TestAIImageOrphanCleanupService_ErrorsDoNotLeakKeys(t *testing.T) {
	t.Run("观察时间错误", func(t *testing.T) {
		cleanup, store, _ := newAIImageOrphanTestService(
			t,
			AIImageOrphanCleanupOptions{},
		)

		store.scanErr = errors.New(
			"dial tcp secret-db-host:5432: password=abc123 rejected",
		)

		_, err := cleanup.Cleanup(context.Background())
		requireOrphanStableError(t, err, store.scanErr)

		if strings.Contains(err.Error(), "secret-db-host") ||
			strings.Contains(err.Error(), "abc123") {
			t.Fatalf("错误文本不得泄漏连接细节：%q", err.Error())
		}
	})

	t.Run("删除错误", func(t *testing.T) {
		cleanup, _, objects := newAIImageOrphanTestService(
			t,
			AIImageOrphanCleanupOptions{},
		)

		secretKey := "ai-images/secret-object-key.png"
		objects.objects = []storage.ObjectInfo{
			aiOrphanTestEligibleObject(secretKey),
		}
		objects.stat[secretKey] = aiOrphanInfoPtr(
			aiOrphanTestEligibleObject(secretKey),
		)
		objects.deleteErr[secretKey] = fmt.Errorf(
			"S3 access key rejected for object %q",
			secretKey,
		)

		_, err := cleanup.Cleanup(context.Background())
		requireOrphanStableError(t, err, objects.deleteErr[secretKey])

		if strings.Contains(err.Error(), "secret-object-key") ||
			strings.Contains(err.Error(), "access key") {
			t.Fatalf("错误文本不得泄漏对象键或凭据文本：%q", err.Error())
		}
	})
}

// TestAIImageOrphanCleanupService_OptionsValidation 证明选项默认值、非法选项
// 与构造后不变式复核。
func TestAIImageOrphanCleanupService_OptionsValidation(t *testing.T) {
	store := &aiOrphanScanStoreFake{
		scanTime:  aiOrphanTestObservedAt,
		exists:    map[string]bool{},
		existsErr: map[string]error{},
	}
	objects := &aiOrphanObjectStoreFake{
		stat:      map[string]*storage.ObjectInfo{},
		statErr:   map[string]error{},
		deleteErr: map[string]error{},
	}

	if _, err := NewAIImageOrphanCleanupService(nil, objects, AIImageOrphanCleanupOptions{}); !errors.Is(err, ErrInvalidAIImageOrphanCleanupConfig) {
		t.Fatalf("nil 仓储必须先行拒绝：%v", err)
	}
	if _, err := NewAIImageOrphanCleanupService(store, nil, AIImageOrphanCleanupOptions{}); !errors.Is(err, ErrInvalidAIImageOrphanCleanupConfig) {
		t.Fatalf("nil 对象存储必须先行拒绝：%v", err)
	}

	invalidOptions := []AIImageOrphanCleanupOptions{
		{BatchSize: -1},
		{BatchSize: 1001},
		{GracePeriod: -time.Second},
		{IOTimeout: -time.Second},
	}
	for _, options := range invalidOptions {
		if _, err := NewAIImageOrphanCleanupService(store, objects, options); !errors.Is(err, ErrInvalidAIImageOrphanCleanupConfig) {
			t.Fatalf("非法选项必须先行拒绝：%+v err=%v", options, err)
		}
	}

	// 零值选项补默认值后必须可构造且可运行。
	defaulted, err := NewAIImageOrphanCleanupService(
		store,
		objects,
		AIImageOrphanCleanupOptions{},
	)
	if err != nil {
		t.Fatalf("零值选项必须取默认值：%v", err)
	}
	if defaulted.options.BatchSize != defaultAIImageOrphanCleanupBatchSize ||
		defaulted.options.GracePeriod != defaultAIImageOrphanCleanupGracePeriod ||
		defaulted.options.IOTimeout != defaultAIImageOrphanCleanupIOTimeout {
		t.Fatalf("默认值不符：%+v", defaulted.options)
	}

	result, err := defaulted.Cleanup(context.Background())
	if err != nil || result != (AIImageOrphanCleanupResult{}) {
		t.Fatalf("默认配置必须可运行：result=%+v err=%v", result, err)
	}

	// 构造后如果被并发改成非法值，调用必须重新拒绝且零调用。
	broken, err := NewAIImageOrphanCleanupService(
		store,
		objects,
		AIImageOrphanCleanupOptions{},
	)
	if err != nil {
		t.Fatalf("构造失败：%v", err)
	}
	broken.options.IOTimeout = 0

	scanCalls := store.scanCalls

	_, err = broken.Cleanup(context.Background())
	if !errors.Is(err, ErrInvalidAIImageOrphanCleanupConfig) {
		t.Fatalf("非法选项在调用时必须重新拒绝：%v", err)
	}
	if store.scanCalls != scanCalls {
		t.Fatalf("非法选项不得发起任何调用")
	}
}
