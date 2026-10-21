package service

import (
	"context" // 构造清理轮次的取消与超时场景。
	"errors"  // 注入并判定数据库、存储与哨兵错误。
	"fmt"     // 组合哨兵包装与敏感文本。
	"strings" // 断言错误文案不含敏感标记。
	"sync"    // 保护假替身的跨协程记录。
	"testing" // 编写清理服务单元测试。
	"time"    // 构造租约剩余、退避与删除超时。

	"github.com/wxw-wxw-wxw/starway/internal/cache"               // 记录失效作用域替身。
	"github.com/wxw-wxw-wxw/starway/internal/model"               // 重排与墓碑返回类型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"          // 复用冻结的输入与结果类型。
	"github.com/wxw-wxw-wxw/starway/internal/storage"             // 复用对象不存在哨兵。
	"github.com/wxw-wxw-wxw/starway/internal/storage/storagetest" // 复用默认假存储。
)

const (
	aiCleanupUnitImageA = "11111111-1111-4111-8111-111111111111"

	aiCleanupUnitImageB = "22222222-2222-4222-8222-222222222222"

	aiCleanupUnitImageC = "33333333-3333-4333-8333-333333333333"

	aiCleanupUnitImageD = "44444444-4444-4444-8444-444444444444"

	aiCleanupUnitImageE = "55555555-5555-4555-8555-555555555555"

	aiCleanupUnitKeyA = "ai-images/unit-a.png"

	aiCleanupUnitKeyB = "ai-images/unit-b.png"

	aiCleanupUnitKeyC = "ai-images/unit-c.png"

	aiCleanupUnitKeyD = "ai-images/unit-d.png"

	aiCleanupUnitKeyE = "ai-images/unit-e.png"

	aiCleanupUnitUserOne = "u14-unit-one"

	aiCleanupUnitUserTwo = "u14-unit-two"

	aiCleanupUnitConversationOne = "c14-unit-one"

	aiCleanupUnitConversationTwo = "c14-unit-two"
)

// aiCleanupUnitLeaseUntil 是假校验结果里的固定租约截止时间。
var aiCleanupUnitLeaseUntil = time.Unix(1_900_000_000, 0).UTC()

// aIImageCleanupUnitClaim 构造一个最小领取项。
func aIImageCleanupUnitClaim(
	imageID string,
	objectKey string,
	version int,
	attemptCount int,
) repository.AIImageCleanupClaim {
	return repository.AIImageCleanupClaim{
		ImageID:      imageID,
		ObjectKey:    objectKey,
		Version:      version,
		AttemptCount: attemptCount,
		LeaseUntil:   aiCleanupUnitLeaseUntil,
	}
}

// aIImageCleanupUnitValidValidation 构造“有效且剩余租约充足”的校验结果。
func aIImageCleanupUnitValidValidation() *repository.ValidateAIImageCleanupClaimResult {
	return &repository.ValidateAIImageCleanupClaimResult{
		Valid:          true,
		LeaseUntil:     aiCleanupUnitLeaseUntil,
		RemainingLease: 4 * time.Minute,
	}
}

// aIImageCleanupUnitCompleteCall 记录一次墓碑完成调用。
type aIImageCleanupUnitCompleteCall struct {
	imageID string

	version int
}

// aIImageCleanupUnitRequeueCall 记录一次重排调用。
type aIImageCleanupUnitRequeueCall struct {
	imageID string

	version int

	retryDelay time.Duration
}

// aIImageCleanupFakeStore 是可编排的仓储替身：记录调用参数，并允许按编号注入
// 校验、完成与重排结果，用于覆盖服务层的全部分支。
type aIImageCleanupFakeStore struct {
	claimResult *repository.ClaimAIImageDeletionBatchResult

	claimErr error

	claimInput repository.ClaimAIImageDeletionBatchInput

	claimCalls int

	// claimCommitted 只在领取成功返回时置位，供对象存储替身断言“事务外删除”。
	claimCommitted bool

	// claimStarted/claimRelease 让用例把领取调用悬停在“事务未提交”阶段。
	claimStarted chan struct{}

	claimRelease chan struct{}

	onClaim func()

	validateResults map[string]*repository.ValidateAIImageCleanupClaimResult

	validateErrs map[string]error

	validateNil map[string]bool

	validateCalls []string

	onValidate func(imageID string)

	completeErrs map[string]error

	completeCalls []aIImageCleanupUnitCompleteCall

	onComplete func(imageID string)

	requeueErrs map[string]error

	requeueCalls []aIImageCleanupUnitRequeueCall

	onRequeue func(imageID string)
}

func (f *aIImageCleanupFakeStore) ClaimDeletionBatch(
	ctx context.Context,
	input repository.ClaimAIImageDeletionBatchInput,
) (*repository.ClaimAIImageDeletionBatchResult, error) {
	f.claimCalls++
	f.claimInput = input

	if f.claimStarted != nil {
		close(f.claimStarted)
	}
	if f.claimRelease != nil {
		<-f.claimRelease
	}
	if f.onClaim != nil {
		f.onClaim()
	}
	if f.claimErr != nil {
		return nil, f.claimErr
	}

	f.claimCommitted = true
	return f.claimResult, nil
}

func (f *aIImageCleanupFakeStore) ValidateCleanupClaim(
	ctx context.Context,
	imageID string,
	expectedVersion int,
	expectedObjectKey string,
) (*repository.ValidateAIImageCleanupClaimResult, error) {
	f.validateCalls = append(f.validateCalls, imageID)

	if f.onValidate != nil {
		f.onValidate(imageID)
	}
	if err, ok := f.validateErrs[imageID]; ok {
		return nil, err
	}
	if f.validateNil[imageID] {
		return nil, nil
	}
	if result, ok := f.validateResults[imageID]; ok {
		return result, nil
	}
	return aIImageCleanupUnitValidValidation(), nil
}

func (f *aIImageCleanupFakeStore) CompleteDeletion(
	ctx context.Context,
	imageID string,
	expectedVersion int,
) (*model.AIImage, error) {
	f.completeCalls = append(
		f.completeCalls,
		aIImageCleanupUnitCompleteCall{imageID: imageID, version: expectedVersion},
	)

	if f.onComplete != nil {
		f.onComplete(imageID)
	}
	if err, ok := f.completeErrs[imageID]; ok {
		return nil, err
	}
	return &model.AIImage{ID: imageID, Version: expectedVersion + 1}, nil
}

func (f *aIImageCleanupFakeStore) RequeueDeletion(
	ctx context.Context,
	imageID string,
	expectedVersion int,
	retryDelay time.Duration,
) (*model.AIImage, error) {
	f.requeueCalls = append(
		f.requeueCalls,
		aIImageCleanupUnitRequeueCall{
			imageID:    imageID,
			version:    expectedVersion,
			retryDelay: retryDelay,
		},
	)

	if f.onRequeue != nil {
		f.onRequeue(imageID)
	}
	if err, ok := f.requeueErrs[imageID]; ok {
		return nil, err
	}
	return &model.AIImage{ID: imageID, Version: expectedVersion + 1}, nil
}

// aIImageCleanupProbeObjectStore 在真实假存储之上记录删除时的上下文剩余时间与
// 领取提交状态，用于证明事务外调用和删除超时口径。
type aIImageCleanupProbeObjectStore struct {
	*storagetest.FakeObjectStorage

	mu sync.Mutex

	remainingAtDelete []time.Duration

	committedAtDelete []bool

	claimCommitted func() bool

	onDelete func()
}

func (s *aIImageCleanupProbeObjectStore) Delete(
	ctx context.Context,
	objectKey string,
) error {
	s.mu.Lock()
	if deadline, ok := ctx.Deadline(); ok {
		s.remainingAtDelete = append(s.remainingAtDelete, time.Until(deadline))
	} else {
		s.remainingAtDelete = append(s.remainingAtDelete, -1)
	}
	if s.claimCommitted != nil {
		s.committedAtDelete = append(s.committedAtDelete, s.claimCommitted())
	}
	s.mu.Unlock()

	if s.onDelete != nil {
		s.onDelete()
	}

	return s.FakeObjectStorage.Delete(ctx, objectKey)
}

// aIImageCleanupPartialDeleteStore 让指定对象键删除失败，其余键走真实替身，
// 并自行记录全部删除调用，用于构造“同批部分成功”场景。
type aIImageCleanupPartialDeleteStore struct {
	*storagetest.FakeObjectStorage

	failureKey string

	failureErr error

	calls []string
}

func (s *aIImageCleanupPartialDeleteStore) Delete(
	ctx context.Context,
	objectKey string,
) error {
	s.calls = append(s.calls, objectKey)

	if objectKey == s.failureKey {
		return s.failureErr
	}
	return s.FakeObjectStorage.Delete(ctx, objectKey)
}

// aIImageCleanupMissingObjectStore 模拟对象存储对已不存在对象返回指定错误；
// err 为空时返回裸 storage.ErrObjectNotFound。
type aIImageCleanupMissingObjectStore struct {
	*storagetest.FakeObjectStorage

	err error
}

func (s *aIImageCleanupMissingObjectStore) Delete(
	ctx context.Context,
	objectKey string,
) error {
	_ = s.FakeObjectStorage.Delete(ctx, objectKey)

	if s.err != nil {
		return s.err
	}
	return storage.ErrObjectNotFound
}

// aIImageCleanupCacheStub 是最小缓存替身：记录失效作用域，可注入失效错误。
type aIImageCleanupCacheStub struct {
	mu sync.Mutex

	scopes []cache.ContextCacheScope

	failErr error
}

func (c *aIImageCleanupCacheStub) Get(
	ctx context.Context,
	key cache.ContextCacheKey,
	destination any,
) error {
	return nil
}

func (c *aIImageCleanupCacheStub) Set(
	ctx context.Context,
	key cache.ContextCacheKey,
	value any,
	ttl time.Duration,
) error {
	return nil
}

func (c *aIImageCleanupCacheStub) InvalidateScope(
	ctx context.Context,
	scope cache.ContextCacheScope,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.scopes = append(c.scopes, scope)
	return c.failErr
}

// recordedScopes 返回失效调用快照。
func (c *aIImageCleanupCacheStub) recordedScopes() []cache.ContextCacheScope {
	c.mu.Lock()
	defer c.mu.Unlock()

	return append([]cache.ContextCacheScope(nil), c.scopes...)
}

// newAIImageCleanupUnitService 用给定替身构造服务并保持默认选项。
func newAIImageCleanupUnitService(
	t *testing.T,
	store AIImageCleanupStore,
	objectStore AIImageCleanupObjectStore,
	contextCache cache.ContextCache,
	options AIImageCleanupServiceOptions,
) *AIImageCleanupService {
	t.Helper()

	cleanup, err := NewAIImageCleanupService(
		store,
		objectStore,
		contextCache,
		options,
	)
	if err != nil {
		t.Fatalf("构造清理服务失败：%v", err)
	}

	return cleanup
}

func TestAIImageCleanupService_OptionsAndConstruction(
	t *testing.T,
) {
	objectStore := storagetest.NewFakeObjectStorage()

	if _, err := NewAIImageCleanupService(nil, objectStore, nil, AIImageCleanupServiceOptions{}); !errors.Is(err, ErrInvalidAIImageCleanupConfig) {
		t.Fatalf("缺少仓储必须返回配置错误，实际：%v", err)
	}
	if _, err := NewAIImageCleanupService(&aIImageCleanupFakeStore{}, nil, nil, AIImageCleanupServiceOptions{}); !errors.Is(err, ErrInvalidAIImageCleanupConfig) {
		t.Fatalf("缺少对象存储必须返回配置错误，实际：%v", err)
	}

	t.Run("默认选项透传领取参数", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{}
		cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

		result, err := cleanup.Cleanup(context.Background())
		if err != nil {
			t.Fatalf("空批次清理必须成功：%v", err)
		}
		if result != (AIImageCleanupResult{}) {
			t.Fatalf("空批次结果必须全零：%+v", result)
		}
		if store.claimCalls != 1 {
			t.Fatalf("必须恰好领取一次：%d", store.claimCalls)
		}
		want := repository.ClaimAIImageDeletionBatchInput{
			BatchSize:   100,
			LeaseTTL:    5 * time.Minute,
			DeleteDelay: 24 * time.Hour,
		}
		if store.claimInput != want {
			t.Fatalf("默认领取参数不符：%+v", store.claimInput)
		}
	})

	t.Run("显式选项透传领取参数", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{}
		cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{
			BatchSize:     3,
			LeaseTTL:      2 * time.Minute,
			DeleteDelay:   3 * time.Hour,
			RetryBase:     30 * time.Second,
			RetryMax:      time.Hour,
			DeleteTimeout: 10 * time.Second,
		})

		if _, err := cleanup.Cleanup(context.Background()); err != nil {
			t.Fatalf("显式选项清理必须成功：%v", err)
		}
		want := repository.ClaimAIImageDeletionBatchInput{
			BatchSize:   3,
			LeaseTTL:    2 * time.Minute,
			DeleteDelay: 3 * time.Hour,
		}
		if store.claimInput != want {
			t.Fatalf("显式领取参数不符：%+v", store.claimInput)
		}
	})

	t.Run("非法选项一律拒绝", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{}
		cases := []struct {
			name    string
			options AIImageCleanupServiceOptions
		}{
			{name: "批次为零值以下", options: AIImageCleanupServiceOptions{BatchSize: -1}},
			{name: "批次超过上界", options: AIImageCleanupServiceOptions{BatchSize: 1001}},
			{name: "租约为负", options: AIImageCleanupServiceOptions{LeaseTTL: -time.Second}},
			{name: "删除期限为负", options: AIImageCleanupServiceOptions{DeleteDelay: -time.Second}},
			{name: "退避基础为负", options: AIImageCleanupServiceOptions{RetryBase: -time.Second}},
			{name: "退避上限为负", options: AIImageCleanupServiceOptions{RetryMax: -time.Second}},
			{name: "退避基础超过退避上限", options: AIImageCleanupServiceOptions{RetryBase: 2 * time.Minute, RetryMax: time.Minute}},
			{name: "显式退避上限低于默认退避基础", options: AIImageCleanupServiceOptions{RetryMax: 30 * time.Second}},
			{name: "删除超时为负", options: AIImageCleanupServiceOptions{DeleteTimeout: -time.Second}},
			{
				name: "删除超时等于租约",
				options: AIImageCleanupServiceOptions{
					LeaseTTL:      time.Minute,
					DeleteTimeout: time.Minute,
				},
			},
			{
				name: "删除超时超过租约",
				options: AIImageCleanupServiceOptions{
					LeaseTTL:      10 * time.Second,
					DeleteTimeout: 30 * time.Second,
				},
			},
			{
				name: "默认删除超时超过显式短租约",
				options: AIImageCleanupServiceOptions{
					LeaseTTL: 10 * time.Second,
				},
			},
		}

		for _, testCase := range cases {
			_, err := NewAIImageCleanupService(
				store,
				objectStore,
				nil,
				testCase.options,
			)
			if !errors.Is(err, ErrInvalidAIImageCleanupConfig) {
				t.Fatalf("%s 必须被拒绝，实际：%v", testCase.name, err)
			}
		}
	})

	t.Run("退避基础上限相等合法且退避不超上限", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{}
		cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{
			RetryBase: 2 * time.Minute,
			RetryMax:  2 * time.Minute,
		})

		if delay := cleanup.aiImageCleanupRetryDelay(1); delay != 2*time.Minute {
			t.Fatalf("首次退避必须等于基础退避：%v", delay)
		}
		for _, attempt := range []int{2, 3, 17, 2147483646} {
			delay := cleanup.aiImageCleanupRetryDelay(attempt)
			if delay > 2*time.Minute {
				t.Fatalf("尝试 %d 的退避必须不超过上限，实际 %v", attempt, delay)
			}
		}
	})

	t.Run("绕过构造器的非法退避区间在触达依赖前拒绝", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{}
		probeObjectStore := storagetest.NewFakeObjectStorage()
		literal := &AIImageCleanupService{
			store:       store,
			objectStore: probeObjectStore,
			options: AIImageCleanupServiceOptions{
				BatchSize:     1,
				LeaseTTL:      time.Minute,
				DeleteDelay:   time.Hour,
				RetryBase:     2 * time.Minute,
				RetryMax:      time.Minute,
				DeleteTimeout: 10 * time.Second,
			},
		}

		result, err := literal.Cleanup(context.Background())
		if !errors.Is(err, ErrInvalidAIImageCleanupConfig) {
			t.Fatalf("非法退避区间必须返回配置错误：%v", err)
		}
		if result != (AIImageCleanupResult{}) {
			t.Fatalf("非法退避区间结果必须全零：%+v", result)
		}
		if store.claimCalls != 0 {
			t.Fatalf("非法退避区间不得触达仓储：%d", store.claimCalls)
		}
		if len(probeObjectStore.DeleteCalls()) != 0 {
			t.Fatalf("非法退避区间不得触达对象存储：%v", probeObjectStore.DeleteCalls())
		}
	})

	t.Run("零值服务字面量拒绝执行", func(t *testing.T) {
		literal := &AIImageCleanupService{}
		result, err := literal.Cleanup(context.Background())
		if !errors.Is(err, ErrInvalidAIImageCleanupConfig) {
			t.Fatalf("零值服务必须返回配置错误：%v", err)
		}
		if result != (AIImageCleanupResult{}) {
			t.Fatalf("零值服务结果必须全零：%+v", result)
		}
	})

	t.Run("缺少选项的服务字面量拒绝执行", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{}
		literal := &AIImageCleanupService{
			store:       store,
			objectStore: objectStore,
		}
		if _, err := literal.Cleanup(context.Background()); !errors.Is(err, ErrInvalidAIImageCleanupConfig) {
			t.Fatalf("缺少选项必须返回配置错误：%v", err)
		}
		if store.claimCalls != 0 {
			t.Fatalf("缺少选项不得触达仓储：%d", store.claimCalls)
		}
	})
}

func TestAIImageCleanupService_EmptyBatch(
	t *testing.T,
) {
	t.Run("空结果指针", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{}
		objectStore := storagetest.NewFakeObjectStorage()
		cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

		result, err := cleanup.Cleanup(context.Background())
		if err != nil {
			t.Fatalf("空批次必须成功：%v", err)
		}
		if result != (AIImageCleanupResult{}) {
			t.Fatalf("空批次结果必须全零：%+v", result)
		}
		if len(objectStore.DeleteCalls()) != 0 {
			t.Fatalf("空批次不得删除对象：%v", objectStore.DeleteCalls())
		}
	})

	t.Run("空领取列表", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{
			claimResult: &repository.ClaimAIImageDeletionBatchResult{},
		}
		objectStore := storagetest.NewFakeObjectStorage()
		cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

		result, err := cleanup.Cleanup(context.Background())
		if err != nil {
			t.Fatalf("空领取列表必须成功：%v", err)
		}
		if result != (AIImageCleanupResult{}) {
			t.Fatalf("空领取列表结果必须全零：%+v", result)
		}
		if len(objectStore.DeleteCalls()) != 0 {
			t.Fatalf("空领取列表不得删除对象：%v", objectStore.DeleteCalls())
		}
	})
}

func TestAIImageCleanupService_DeletesAndCompletes(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 5, 1),
			},
		},
	}
	objectStore := storagetest.NewFakeObjectStorage()
	objectStore.SeedObject(aiCleanupUnitKeyA, []byte("a"), "image/png")
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("删除成功路径必须无错误：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 1, Completed: 1}
	if result != want {
		t.Fatalf("结果不符：%+v", result)
	}
	deleted := objectStore.DeleteCalls()
	if len(deleted) != 1 || deleted[0] != aiCleanupUnitKeyA {
		t.Fatalf("删除调用不符：%v", deleted)
	}
	if _, exists := objectStore.Object(aiCleanupUnitKeyA); exists {
		t.Fatal("对象必须已被删除")
	}
	if len(store.completeCalls) != 1 ||
		store.completeCalls[0] != (aIImageCleanupUnitCompleteCall{imageID: aiCleanupUnitImageA, version: 5}) {
		t.Fatalf("墓碑调用不符：%+v", store.completeCalls)
	}
	if len(store.requeueCalls) != 0 {
		t.Fatalf("成功路径不得重排：%+v", store.requeueCalls)
	}
	if store.validateCalls[0] != aiCleanupUnitImageA {
		t.Fatalf("必须先校验再删除：%v", store.validateCalls)
	}
}

func TestAIImageCleanupService_MissingObjectCompletes(
	t *testing.T,
) {
	cases := []struct {
		name      string
		deleteErr error
	}{
		{name: "裸对象不存在哨兵", deleteErr: nil},
		{name: "包装后的对象不存在哨兵", deleteErr: fmt.Errorf("storage: %w", storage.ErrObjectNotFound)},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &aIImageCleanupFakeStore{
				claimResult: &repository.ClaimAIImageDeletionBatchResult{
					Claims: []repository.AIImageCleanupClaim{
						aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
					},
				},
			}
			objectStore := &aIImageCleanupMissingObjectStore{
				FakeObjectStorage: storagetest.NewFakeObjectStorage(),
				err:               testCase.deleteErr,
			}
			cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

			result, err := cleanup.Cleanup(context.Background())
			if err != nil {
				t.Fatalf("对象已不存在必须按成功处理：%v", err)
			}
			want := AIImageCleanupResult{Claimed: 1, Completed: 1}
			if result != want {
				t.Fatalf("对象已不存在的结果不符：%+v", result)
			}
			if len(store.completeCalls) != 1 {
				t.Fatalf("对象已不存在仍必须完成墓碑：%+v", store.completeCalls)
			}
			if len(store.requeueCalls) != 0 {
				t.Fatalf("对象已不存在不得重排：%+v", store.requeueCalls)
			}
		})
	}
}

func TestAIImageCleanupService_ObjectFailureRequeuesWithBackoff(
	t *testing.T,
) {
	t.Run("对象失败按当前版本与退避重排", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{
			claimResult: &repository.ClaimAIImageDeletionBatchResult{
				Claims: []repository.AIImageCleanupClaim{
					aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 7, 3),
				},
			},
		}
		objectStore := storagetest.NewFakeObjectStorage()
		objectStore.SetDeleteFailure(errors.New("delete boom"))
		cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

		result, err := cleanup.Cleanup(context.Background())
		if err != nil {
			t.Fatalf("对象失败重排成功时整轮必须无错误：%v", err)
		}
		want := AIImageCleanupResult{Claimed: 1, ObjectFailed: 1}
		if result != want {
			t.Fatalf("对象失败结果不符：%+v", result)
		}
		if len(store.completeCalls) != 0 {
			t.Fatalf("对象失败不得完成墓碑：%+v", store.completeCalls)
		}
		if len(store.requeueCalls) != 1 {
			t.Fatalf("对象失败必须重排一次：%+v", store.requeueCalls)
		}
		wantRequeue := aIImageCleanupUnitRequeueCall{
			imageID:    aiCleanupUnitImageA,
			version:    7,
			retryDelay: 4 * time.Minute,
		}
		if store.requeueCalls[0] != wantRequeue {
			t.Fatalf("重排参数不符：%+v", store.requeueCalls[0])
		}
	})

	t.Run("退避饱和且与尝试次数不成线性", func(t *testing.T) {
		cases := []struct {
			name      string
			attempt   int
			retryBase time.Duration
			retryMax  time.Duration
			wantDelay time.Duration
		}{
			{name: "首次尝试取基础退避", attempt: 1, retryBase: time.Minute, retryMax: 6 * time.Hour, wantDelay: time.Minute},
			{name: "第二次尝试翻倍", attempt: 2, retryBase: time.Minute, retryMax: 6 * time.Hour, wantDelay: 2 * time.Minute},
			{name: "第次尝试持续翻倍", attempt: 6, retryBase: time.Minute, retryMax: 6 * time.Hour, wantDelay: 32 * time.Minute},
			{name: "未达上限仍翻倍", attempt: 9, retryBase: time.Minute, retryMax: 6 * time.Hour, wantDelay: 256 * time.Minute},
			{name: "第一次越过上限即饱和", attempt: 10, retryBase: time.Minute, retryMax: 6 * time.Hour, wantDelay: 6 * time.Hour},
			{name: "极端尝试次数直接饱和", attempt: 2147483646, retryBase: time.Minute, retryMax: 6 * time.Hour, wantDelay: 6 * time.Hour},
			{name: "自定义基础上限饱和", attempt: 5, retryBase: 100 * time.Millisecond, retryMax: time.Second, wantDelay: time.Second},
			{name: "自定义参数未达上限", attempt: 4, retryBase: 100 * time.Millisecond, retryMax: time.Second, wantDelay: 800 * time.Millisecond},
			{name: "两次饱和不动", attempt: 3, retryBase: 400 * time.Millisecond, retryMax: time.Second, wantDelay: time.Second},
		}

		for _, testCase := range cases {
			cleanup := &AIImageCleanupService{
				options: AIImageCleanupServiceOptions{
					RetryBase: testCase.retryBase,
					RetryMax:  testCase.retryMax,
				},
			}
			delay := cleanup.aiImageCleanupRetryDelay(testCase.attempt)
			if delay != testCase.wantDelay {
				t.Fatalf("%s：退避不符，实际 %v，期望 %v", testCase.name, delay, testCase.wantDelay)
			}
		}
	})
}

func TestAIImageCleanupService_PartialBatchContinues(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageB, aiCleanupUnitKeyB, 3, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageC, aiCleanupUnitKeyC, 4, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageD, "submissions/not-ai.png", 5, 1),
			},
			Scheduled: 2,
		},
		validateResults: map[string]*repository.ValidateAIImageCleanupClaimResult{
			aiCleanupUnitImageC: {Valid: false, LeaseUntil: aiCleanupUnitLeaseUntil},
		},
	}
	objectStore := &aIImageCleanupPartialDeleteStore{
		FakeObjectStorage: storagetest.NewFakeObjectStorage(),
		failureKey:        aiCleanupUnitKeyB,
		failureErr:        errors.New("delete boom"),
	}
	objectStore.SeedObject(aiCleanupUnitKeyA, []byte("a"), "image/png")
	objectStore.SeedObject(aiCleanupUnitKeyB, []byte("b"), "image/png")
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("部分成功路径必须无错误：%v", err)
	}
	want := AIImageCleanupResult{
		Claimed:      4,
		Scheduled:    2,
		Completed:    1,
		ObjectFailed: 1,
		LeaseInvalid: 1,
		InvalidClaim: 1,
	}
	if result != want {
		t.Fatalf("部分成功结果不符：%+v", result)
	}
	if len(store.validateCalls) != 3 {
		t.Fatalf("前缀不合规的领取项不得进入校验：%v", store.validateCalls)
	}
	if len(store.completeCalls) != 1 || store.completeCalls[0].imageID != aiCleanupUnitImageA {
		t.Fatalf("只允许第一项完成墓碑：%+v", store.completeCalls)
	}
	if len(store.requeueCalls) != 1 || store.requeueCalls[0].imageID != aiCleanupUnitImageB {
		t.Fatalf("只允许第二项重排：%+v", store.requeueCalls)
	}
	if _, exists := objectStore.Object(aiCleanupUnitKeyB); !exists {
		t.Fatal("删除失败的对象不得从存储中消失")
	}
	if _, exists := objectStore.Object(aiCleanupUnitKeyA); exists {
		t.Fatal("删除成功的对象必须已从存储中消失")
	}
}

func TestAIImageCleanupService_CompleteFailureKeepsDeleting(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageB, aiCleanupUnitKeyB, 3, 1),
			},
		},
		completeErrs: map[string]error{
			aiCleanupUnitImageA: repository.ErrAIImageStateConflict,
			aiCleanupUnitImageB: errors.New("complete boom"),
		},
	}
	objectStore := storagetest.NewFakeObjectStorage()
	objectStore.SeedObject(aiCleanupUnitKeyA, []byte("a"), "image/png")
	objectStore.SeedObject(aiCleanupUnitKeyB, []byte("b"), "image/png")
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("完成失败必须留在计数中而不结束整轮：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 2, DatabaseFailed: 2}
	if result != want {
		t.Fatalf("完成失败结果不符：%+v", result)
	}
	if len(store.completeCalls) != 2 {
		t.Fatalf("每项都必须尝试完成墓碑：%+v", store.completeCalls)
	}
	if len(store.requeueCalls) != 0 {
		t.Fatalf("对象已删除时不得重排：%+v", store.requeueCalls)
	}
	if len(objectStore.DeleteCalls()) != 2 {
		t.Fatalf("完成失败不得阻止后续删除：%v", objectStore.DeleteCalls())
	}
}

func TestAIImageCleanupService_RequeueFailureCountsDatabaseFailure(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageB, aiCleanupUnitKeyB, 3, 2),
			},
		},
		requeueErrs: map[string]error{
			aiCleanupUnitImageA: repository.ErrAIImageStateConflict,
		},
	}
	objectStore := storagetest.NewFakeObjectStorage()
	objectStore.SetDeleteFailure(errors.New("delete boom"))
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("重排失败必须留在计数中而不结束整轮：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 2, ObjectFailed: 2, DatabaseFailed: 1}
	if result != want {
		t.Fatalf("重排失败结果不符：%+v", result)
	}
	if len(store.requeueCalls) != 2 {
		t.Fatalf("两项都必须尝试重排：%+v", store.requeueCalls)
	}
	if store.requeueCalls[1].retryDelay != 2*time.Minute {
		t.Fatalf("第二项退避必须按尝试次数翻倍：%+v", store.requeueCalls[1])
	}
	if len(store.completeCalls) != 0 {
		t.Fatalf("对象失败路径不得完成墓碑：%+v", store.completeCalls)
	}
}

func TestAIImageCleanupService_ClaimUncertaintyDoesNoDelete(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimErr: errors.New("claim timeout"),
	}
	objectStore := storagetest.NewFakeObjectStorage()
	cacheStub := &aIImageCleanupCacheStub{}
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, cacheStub, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(context.Background())
	if !errors.Is(err, ErrAIImageCleanupFailed) {
		t.Fatalf("领取失败必须返回清理失败哨兵：%v", err)
	}
	if result != (AIImageCleanupResult{}) {
		t.Fatalf("领取失败结果必须全零：%+v", result)
	}
	if len(objectStore.DeleteCalls()) != 0 {
		t.Fatalf("领取结果不确定时零 Delete：%v", objectStore.DeleteCalls())
	}
	if len(store.validateCalls) != 0 || len(store.completeCalls) != 0 || len(store.requeueCalls) != 0 {
		t.Fatalf("领取失败不得触达后续动作：%+v %+v %+v", store.validateCalls, store.completeCalls, store.requeueCalls)
	}
	if len(cacheStub.recordedScopes()) != 0 {
		t.Fatalf("领取失败不得失效缓存：%v", cacheStub.recordedScopes())
	}
}

func TestAIImageCleanupService_LeaseInvalidDoesNoDelete(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageB, aiCleanupUnitKeyB, 3, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageC, aiCleanupUnitKeyC, 4, 1),
			},
		},
		validateResults: map[string]*repository.ValidateAIImageCleanupClaimResult{
			aiCleanupUnitImageA: {Valid: false, LeaseUntil: aiCleanupUnitLeaseUntil},
			aiCleanupUnitImageB: {Valid: true, LeaseUntil: aiCleanupUnitLeaseUntil, RemainingLease: 0},
		},
		validateNil: map[string]bool{aiCleanupUnitImageC: true},
	}
	objectStore := storagetest.NewFakeObjectStorage()
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("租约失效属于正常竞态结果：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 3, LeaseInvalid: 3}
	if result != want {
		t.Fatalf("租约失效结果不符：%+v", result)
	}
	if len(objectStore.DeleteCalls()) != 0 {
		t.Fatalf("租约失效必须零 Delete：%v", objectStore.DeleteCalls())
	}
	if len(store.completeCalls) != 0 || len(store.requeueCalls) != 0 {
		t.Fatalf("租约失效不得完成或重排：%+v %+v", store.completeCalls, store.requeueCalls)
	}
}

func TestAIImageCleanupService_InvalidClaimDoesNoDelete(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, "submissions/not-ai.png", 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageB, "ai-images/", 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageC, "", 2, 1),
				aIImageCleanupUnitClaim("", aiCleanupUnitKeyD, 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageD, aiCleanupUnitKeyD, 0, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageE, aiCleanupUnitKeyE, 2, 1),
			},
		},
		validateErrs: map[string]error{
			aiCleanupUnitImageE: repository.ErrInvalidAIImageInput,
		},
	}
	objectStore := storagetest.NewFakeObjectStorage()
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("不合规领取项属于计数结果而非整轮错误：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 6, InvalidClaim: 6}
	if result != want {
		t.Fatalf("不合规领取项结果不符：%+v", result)
	}
	if len(objectStore.DeleteCalls()) != 0 {
		t.Fatalf("不合规领取项必须零 Delete：%v", objectStore.DeleteCalls())
	}
	if len(store.validateCalls) != 1 || store.validateCalls[0] != aiCleanupUnitImageE {
		t.Fatalf("只有编号合法项才进入校验：%v", store.validateCalls)
	}
	if len(store.completeCalls) != 0 || len(store.requeueCalls) != 0 {
		t.Fatalf("不合规领取项不得完成或重排：%+v %+v", store.completeCalls, store.requeueCalls)
	}
}

func TestAIImageCleanupService_DeleteTimeoutFollowsRemainingLease(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageB, aiCleanupUnitKeyB, 3, 1),
			},
		},
		validateResults: map[string]*repository.ValidateAIImageCleanupClaimResult{
			aiCleanupUnitImageA: {Valid: true, LeaseUntil: aiCleanupUnitLeaseUntil, RemainingLease: 2 * time.Second},
			aiCleanupUnitImageB: {Valid: true, LeaseUntil: aiCleanupUnitLeaseUntil, RemainingLease: 3 * time.Minute},
		},
	}
	objectStore := &aIImageCleanupProbeObjectStore{
		FakeObjectStorage: storagetest.NewFakeObjectStorage(),
	}
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	if _, err := cleanup.Cleanup(context.Background()); err != nil {
		t.Fatalf("删除超时口径用例必须成功：%v", err)
	}

	objectStore.mu.Lock()
	remaining := append([]time.Duration(nil), objectStore.remainingAtDelete...)
	objectStore.mu.Unlock()

	if len(remaining) != 2 {
		t.Fatalf("必须记录两次删除上下文：%v", remaining)
	}
	if remaining[0] <= 1500*time.Millisecond || remaining[0] > 2100*time.Millisecond {
		t.Fatalf("短租约必须收窄删除超时：%v", remaining[0])
	}
	if remaining[1] <= 29*time.Second || remaining[1] > 30*time.Second+100*time.Millisecond {
		t.Fatalf("充足租约必须使用默认删除超时：%v", remaining[1])
	}
}

func TestAIImageCleanupService_DeleteRunsAfterClaimCommit(
	t *testing.T,
) {
	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
			},
		},
		claimStarted: make(chan struct{}),
		claimRelease: make(chan struct{}),
	}
	objectStore := &aIImageCleanupProbeObjectStore{
		FakeObjectStorage: storagetest.NewFakeObjectStorage(),
		claimCommitted:    func() bool { return store.claimCommitted },
	}
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	var (
		result AIImageCleanupResult
		err    error
	)

	done := make(chan struct{})
	go func() {
		defer close(done)
		result, err = cleanup.Cleanup(context.Background())
	}()

	<-store.claimStarted
	if len(objectStore.DeleteCalls()) != 0 {
		t.Fatalf("领取事务尚未提交时不得删除对象：%v", objectStore.DeleteCalls())
	}

	close(store.claimRelease)
	<-done

	if err != nil {
		t.Fatalf("事务外删除用例必须成功：%v", err)
	}
	if result != (AIImageCleanupResult{Claimed: 1, Completed: 1}) {
		t.Fatalf("事务外删除结果不符：%+v", result)
	}

	objectStore.mu.Lock()
	committed := append([]bool(nil), objectStore.committedAtDelete...)
	objectStore.mu.Unlock()

	if len(committed) != 1 || !committed[0] {
		t.Fatalf("删除必须发生在领取提交之后：%v", committed)
	}
}

func TestAIImageCleanupService_CancellationStopsLaterItems(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageB, aiCleanupUnitKeyB, 3, 1),
				aIImageCleanupUnitClaim(aiCleanupUnitImageC, aiCleanupUnitKeyC, 4, 1),
			},
		},
		onComplete: func(imageID string) {
			if imageID == aiCleanupUnitImageA {
				cancel()
			}
		},
	}
	objectStore := storagetest.NewFakeObjectStorage()
	objectStore.SeedObject(aiCleanupUnitKeyA, []byte("a"), "image/png")
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消必须返回取消错误：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 3, Completed: 1}
	if result != want {
		t.Fatalf("取消后的部分计数不符：%+v", result)
	}
	if len(store.validateCalls) != 1 || store.validateCalls[0] != aiCleanupUnitImageA {
		t.Fatalf("取消后不得开始后续项：%v", store.validateCalls)
	}
	if len(objectStore.DeleteCalls()) != 1 {
		t.Fatalf("取消后不得删除后续对象：%v", objectStore.DeleteCalls())
	}
	if len(store.completeCalls) != 1 {
		t.Fatalf("取消后不得完成后续墓碑：%+v", store.completeCalls)
	}
}

func TestAIImageCleanupService_CancelledBeforeClaim(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	store := &aIImageCleanupFakeStore{}
	objectStore := storagetest.NewFakeObjectStorage()
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("入口取消必须返回取消错误：%v", err)
	}
	if result != (AIImageCleanupResult{}) {
		t.Fatalf("入口取消结果必须全零：%+v", result)
	}
	if store.claimCalls != 0 {
		t.Fatalf("入口取消必须零领取：%d", store.claimCalls)
	}
	if len(objectStore.DeleteCalls()) != 0 {
		t.Fatalf("入口取消必须零 Delete：%v", objectStore.DeleteCalls())
	}
}

func TestAIImageCleanupService_CancellationDuringClaimStillInvalidates(
	t *testing.T,
) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := &aIImageCleanupFakeStore{
		claimResult: &repository.ClaimAIImageDeletionBatchResult{
			Claims: []repository.AIImageCleanupClaim{
				aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
			},
			InvalidationScopes: []repository.AIImageCleanupScope{
				{UserID: aiCleanupUnitUserOne, ConversationID: aiCleanupUnitConversationOne},
			},
		},
		onClaim: cancel,
	}
	objectStore := storagetest.NewFakeObjectStorage()
	cacheStub := &aIImageCleanupCacheStub{}
	cleanup := newAIImageCleanupUnitService(t, store, objectStore, cacheStub, AIImageCleanupServiceOptions{})

	result, err := cleanup.Cleanup(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("领取期间取消必须返回取消错误：%v", err)
	}
	want := AIImageCleanupResult{Claimed: 1}
	if result != want {
		t.Fatalf("领取期间取消的计数不符：%+v", result)
	}
	if len(cacheStub.recordedScopes()) != 5 {
		t.Fatalf("已提交领取的作用域仍必须失效：%v", cacheStub.recordedScopes())
	}
	if len(objectStore.DeleteCalls()) != 0 {
		t.Fatalf("取消后不得删除对象：%v", objectStore.DeleteCalls())
	}
}

func TestAIImageCleanupService_InvalidationScopesAndFailure(
	t *testing.T,
) {
	newStore := func() *aIImageCleanupFakeStore {
		return &aIImageCleanupFakeStore{
			claimResult: &repository.ClaimAIImageDeletionBatchResult{
				Scheduled: 4,
				InvalidationScopes: []repository.AIImageCleanupScope{
					{UserID: aiCleanupUnitUserOne, ConversationID: aiCleanupUnitConversationOne},
					{UserID: aiCleanupUnitUserTwo, ConversationID: aiCleanupUnitConversationTwo},
				},
			},
		}
	}

	t.Run("提交后按实际作用域失效五个缓存种类", func(t *testing.T) {
		cacheStub := &aIImageCleanupCacheStub{}
		cleanup := newAIImageCleanupUnitService(t, newStore(), storagetest.NewFakeObjectStorage(), cacheStub, AIImageCleanupServiceOptions{})

		result, err := cleanup.Cleanup(context.Background())
		if err != nil {
			t.Fatalf("排入延迟路径必须成功：%v", err)
		}
		want := AIImageCleanupResult{Scheduled: 4}
		if result != want {
			t.Fatalf("排入延迟结果不符：%+v", result)
		}

		scopes := cacheStub.recordedScopes()
		if len(scopes) != 10 {
			t.Fatalf("两个作用域各五个缓存种类：%v", scopes)
		}
		wantKinds := map[string]bool{
			cache.ContextCacheKindPin:          true,
			cache.ContextCacheKindMainOverview: true,
			cache.ContextCacheKindMainRecent:   true,
			cache.ContextCacheKindSideOverview: true,
			cache.ContextCacheKindSideRecent:   true,
		}
		for _, scope := range scopes {
			if !wantKinds[scope.Kind] {
				t.Fatalf("出现未知缓存种类：%+v", scope)
			}
			wantUser := aiCleanupUnitUserOne
			wantConversation := aiCleanupUnitConversationOne
			if scope.UserID == aiCleanupUnitUserTwo {
				wantUser = aiCleanupUnitUserTwo
				wantConversation = aiCleanupUnitConversationTwo
			}
			if scope.UserID != wantUser || scope.ConversationID != wantConversation {
				t.Fatalf("作用域参数不符：%+v", scope)
			}
		}
	})

	t.Run("缓存失效失败不影响计数", func(t *testing.T) {
		cacheStub := &aIImageCleanupCacheStub{failErr: errors.New("redis unavailable")}
		cleanup := newAIImageCleanupUnitService(t, newStore(), storagetest.NewFakeObjectStorage(), cacheStub, AIImageCleanupServiceOptions{})

		result, err := cleanup.Cleanup(context.Background())
		if err != nil {
			t.Fatalf("缓存失效失败必须 best-effort：%v", err)
		}
		if result != (AIImageCleanupResult{Scheduled: 4}) {
			t.Fatalf("缓存失效失败不得改变计数：%+v", result)
		}
		if len(cacheStub.recordedScopes()) != 10 {
			t.Fatalf("失效失败前仍必须逐个尝试：%v", cacheStub.recordedScopes())
		}
	})

	t.Run("未装配缓存时跳过", func(t *testing.T) {
		cleanup := newAIImageCleanupUnitService(t, newStore(), storagetest.NewFakeObjectStorage(), nil, AIImageCleanupServiceOptions{})

		result, err := cleanup.Cleanup(context.Background())
		if err != nil {
			t.Fatalf("未装配缓存必须正常完成：%v", err)
		}
		if result != (AIImageCleanupResult{Scheduled: 4}) {
			t.Fatalf("未装配缓存结果不符：%+v", result)
		}
	})
}

func TestAIImageCleanupService_SensitiveErrorsDoNotLeak(
	t *testing.T,
) {
	sensitiveText := strings.Join([]string{
		"object ai-images/secret-file.png",
		"postgres://starway:topsecret@db:5432/starway_test",
		"https://storage.example/put?X-Amz-Signature=deadbeef",
		"original_filename=private.png",
	}, " | ")

	t.Run("领取失败不泄漏驱动文本", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{
			claimErr: errors.New(sensitiveText),
		}
		cleanup := newAIImageCleanupUnitService(t, store, storagetest.NewFakeObjectStorage(), nil, AIImageCleanupServiceOptions{})

		_, err := cleanup.Cleanup(context.Background())
		if err == nil {
			t.Fatal("领取失败必须返回错误")
		}
		if err.Error() != ErrAIImageCleanupFailed.Error() {
			t.Fatalf("错误文案必须只含稳定哨兵：%q", err.Error())
		}
		if !errors.Is(err, ErrAIImageCleanupFailed) {
			t.Fatalf("错误必须可用哨兵判定：%v", err)
		}
	})

	t.Run("校验致命失败不泄漏驱动文本", func(t *testing.T) {
		store := &aIImageCleanupFakeStore{
			claimResult: &repository.ClaimAIImageDeletionBatchResult{
				Claims: []repository.AIImageCleanupClaim{
					aIImageCleanupUnitClaim(aiCleanupUnitImageA, aiCleanupUnitKeyA, 2, 1),
				},
			},
			validateErrs: map[string]error{
				aiCleanupUnitImageA: errors.New(sensitiveText),
			},
		}
		objectStore := storagetest.NewFakeObjectStorage()
		cleanup := newAIImageCleanupUnitService(t, store, objectStore, nil, AIImageCleanupServiceOptions{})

		_, err := cleanup.Cleanup(context.Background())
		if err == nil {
			t.Fatal("校验致命失败必须返回错误")
		}
		if err.Error() != ErrAIImageCleanupFailed.Error() {
			t.Fatalf("错误文案必须只含稳定哨兵：%q", err.Error())
		}
		for _, marker := range []string{
			"secret-file.png",
			"postgres://",
			"X-Amz-Signature",
			"private.png",
			"topsecret",
		} {
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("错误文案泄漏敏感标记 %q：%q", marker, err.Error())
			}
		}
		if len(objectStore.DeleteCalls()) != 0 {
			t.Fatalf("校验致命失败必须零 Delete：%v", objectStore.DeleteCalls())
		}
	})
}
