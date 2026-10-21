package service

import (
	"context" // 运行向量补齐服务的测试调用。
	"errors"  // 注入依赖故障并校验稳定错误。
	"testing" // 提供 Go 测试能力。
	"time"    // 校验租约与退避间隔。

	"go.uber.org/zap" // 提供无输出测试日志器。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 构造向量请求与响应。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 构造向量化任务模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 注入来源缺失与租约丢失。
)

const (
	learningEventEmbeddingTestEventID = "11111111-1111-1111-1111-111111111111"
	learningEventEmbeddingTestUserID  = "22222222-2222-2222-2222-222222222222"
)

// TestLearningEventEmbeddingServiceProcessesJob 验证成功路径只调用一次原子完成。
//
// 写向量与收尾任务由仓储的单事务原语一并完成，服务侧不再有独立的写入器和第二次
// Finish：这条断言就是"没有中间态"的回归保护。
func TestLearningEventEmbeddingServiceProcessesJob(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs: []model.LearningEventEmbeddingJob{
			learningEventEmbeddingTestJob(1),
		},
		source: learningEventEmbeddingTestSource(),
	}
	embedding := &learningEventEmbeddingGeneratorFake{}

	service, err := NewLearningEventEmbeddingService(
		jobs,
		embedding,
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Claimed != 1 || result.Completed != 1 || result.Retried != 0 {
		t.Fatalf("成功任务计数不正确：%+v", result)
	}
	if jobs.leaseDuration != learningEventEmbeddingLeaseDuration {
		t.Fatalf("领取租约不正确：%s", jobs.leaseDuration)
	}
	if len(embedding.requests) != 1 || len(embedding.requests[0].Texts) != 1 {
		t.Fatalf("向量请求不正确：%+v", embedding.requests)
	}
	if len(jobs.completed) != 1 ||
		jobs.completed[0].jobID != learningEventEmbeddingTestJob(1).ID ||
		jobs.completed[0].eventID != learningEventEmbeddingTestEventID ||
		len(jobs.completed[0].values) != 1024 ||
		jobs.completed[0].values[0] != 0.25 ||
		jobs.completed[0].model != "text-embedding-v4" ||
		jobs.completed[0].version != learningEventEmbeddingModelVersion {
		t.Fatalf("原子完成参数不正确：%+v", jobs.completed)
	}
	if len(jobs.finished) != 0 {
		t.Fatalf("成功路径不得再单独收尾任务：%+v", jobs.finished)
	}
	if len(jobs.retries) != 0 {
		t.Fatalf("成功任务不应安排重试：%+v", jobs.retries)
	}
}

// TestLearningEventEmbeddingServiceEmbedsPublicTextOnly 验证向量输入不含隐藏内容。
func TestLearningEventEmbeddingServiceEmbedsPublicTextOnly(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs:   []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(1)},
		source: learningEventEmbeddingTestSource(),
	}
	embedding := &learningEventEmbeddingGeneratorFake{}

	service, err := NewLearningEventEmbeddingService(
		jobs,
		embedding,
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.ProcessBatch(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(embedding.requests) != 1 {
		t.Fatalf("应发出一次向量请求：%+v", embedding.requests)
	}
	text := embedding.requests[0].Texts[0]
	if text != "学科：数学\n学段：初中\n知识点：一元二次方程\n证据：negative\n该知识点连续两次判错" {
		t.Fatalf("向量输入不是公开文本拼装结果：%q", text)
	}
}

func TestLearningEventEmbeddingServiceRetriesOnDependencyFailure(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs:   []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(3)},
		source: learningEventEmbeddingTestSource(),
	}
	embedding := &learningEventEmbeddingGeneratorFake{err: errors.New("runtime unavailable")}

	service, err := NewLearningEventEmbeddingService(
		jobs,
		embedding,
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Claimed != 1 || result.Retried != 1 || result.Completed != 0 {
		t.Fatalf("依赖故障应安排重试：%+v", result)
	}
	if len(jobs.completed) != 0 || len(jobs.finished) != 0 {
		t.Fatal("向量失败时不得写回事件或收尾任务")
	}
	if len(jobs.retries) != 1 ||
		jobs.retries[0].errorCode != "embedding_failed" ||
		jobs.retries[0].delay != 40*time.Second {
		t.Fatalf("退避重试参数不正确：%+v", jobs.retries)
	}
}

// TestLearningEventEmbeddingServiceRetryBackoffGrows 验证退避随领取次数增长。
func TestLearningEventEmbeddingServiceRetryBackoffGrows(t *testing.T) {
	delays := make([]time.Duration, 0, 3)

	for _, attempt := range []int{1, 2, 4} {
		jobs := &learningEventEmbeddingJobStoreFake{
			jobs:   []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(attempt)},
			source: learningEventEmbeddingTestSource(),
		}
		service, err := NewLearningEventEmbeddingService(
			jobs,
			&learningEventEmbeddingGeneratorFake{err: errors.New("runtime unavailable")},
			30*time.Second,
			10,
			zap.NewNop(),
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.ProcessBatch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(jobs.retries) != 1 {
			t.Fatalf("应安排一次重试：%+v", jobs.retries)
		}
		delays = append(delays, jobs.retries[0].delay)
	}

	if delays[0] != 10*time.Second || delays[1] != 20*time.Second || delays[2] != 80*time.Second {
		t.Fatalf("退避间隔不正确：%+v", delays)
	}
}

// TestLearningEventEmbeddingServiceSkipsDeletedSource 验证来源消失按终态收尾。
func TestLearningEventEmbeddingServiceSkipsDeletedSource(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs:      []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(1)},
		source:    learningEventEmbeddingTestSource(),
		sourceErr: repository.ErrLearningEventEmbeddingSourceNotFound,
	}
	embedding := &learningEventEmbeddingGeneratorFake{}

	service, err := NewLearningEventEmbeddingService(
		jobs,
		embedding,
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Skipped != 1 || result.Retried != 0 {
		t.Fatalf("来源缺失应跳过：%+v", result)
	}
	if len(jobs.finished) != 1 || !jobs.finished[0].skipped {
		t.Fatalf("来源缺失应把任务标记为跳过：%+v", jobs.finished)
	}
	if len(jobs.completed) != 0 {
		t.Fatalf("跳过不得走带向量的原子完成：%+v", jobs.completed)
	}
	if len(embedding.requests) != 0 {
		t.Fatal("来源缺失时不应调用向量服务")
	}
}

// TestLearningEventEmbeddingServiceSkipsBlankSummary 验证空摘要不占用扫描。
func TestLearningEventEmbeddingServiceSkipsBlankSummary(t *testing.T) {
	source := learningEventEmbeddingTestSource()
	source.Summary = "   "

	jobs := &learningEventEmbeddingJobStoreFake{
		jobs:   []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(1)},
		source: source,
	}
	embedding := &learningEventEmbeddingGeneratorFake{}

	service, err := NewLearningEventEmbeddingService(
		jobs,
		embedding,
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Skipped != 1 || len(embedding.requests) != 0 {
		t.Fatalf("空摘要应跳过且不调用向量服务：%+v", result)
	}
	if len(jobs.completed) != 0 ||
		len(jobs.finished) != 1 ||
		!jobs.finished[0].skipped {
		t.Fatalf("空摘要应走无向量的跳过收尾：%+v %+v", jobs.completed, jobs.finished)
	}
}

// TestLearningEventEmbeddingServiceRejectsInvalidVector 验证维度不符不写回事件。
func TestLearningEventEmbeddingServiceRejectsInvalidVector(t *testing.T) {
	tests := []struct {
		name     string
		response *agentruntime.MemoryEmbeddingResponse
	}{
		{
			name: "维度不是 1024",
			response: &agentruntime.MemoryEmbeddingResponse{
				Model:      "text-embedding-v4",
				Version:    learningEventEmbeddingModelVersion,
				Dimensions: 768,
				Vectors:    [][]float64{make([]float64, 768)},
			},
		},
		{
			name: "模型版本不符",
			response: &agentruntime.MemoryEmbeddingResponse{
				Model:      "text-embedding-v4",
				Version:    "g7-v0",
				Dimensions: 1024,
				Vectors:    [][]float64{make([]float64, 1024)},
			},
		},
		{
			name: "向量条数不符",
			response: &agentruntime.MemoryEmbeddingResponse{
				Model:      "text-embedding-v4",
				Version:    learningEventEmbeddingModelVersion,
				Dimensions: 1024,
				Vectors:    [][]float64{},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			jobs := &learningEventEmbeddingJobStoreFake{
				jobs:   []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(1)},
				source: learningEventEmbeddingTestSource(),
			}
			service, err := NewLearningEventEmbeddingService(
				jobs,
				&learningEventEmbeddingGeneratorFake{response: test.response},
				30*time.Second,
				10,
				zap.NewNop(),
			)
			if err != nil {
				t.Fatal(err)
			}

			result, err := service.ProcessBatch(context.Background())
			if err != nil {
				t.Fatal(err)
			}

			if result.Retried != 1 || len(jobs.completed) != 0 {
				t.Fatalf("非法向量不得写回事件：%+v", result)
			}
			if len(jobs.retries) != 1 || jobs.retries[0].errorCode != "embedding_invalid" {
				t.Fatalf("非法向量应记稳定错误码：%+v", jobs.retries)
			}
		})
	}
}

// TestLearningEventEmbeddingServiceToleratesLeaseHandover 验证租约被接管不再是故障。
//
// 多个实例同时扫描时，慢的那一个会输掉租约。这不是错误：别的实例已经在处理
// 同一个任务，本轮直接跳过，让扫描继续往前走。原子完成返回的租约丢失必须原样
// 冒泡到计数，不能被当成"写入失败"去安排重试。
func TestLearningEventEmbeddingServiceToleratesLeaseHandover(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs:        []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(1)},
		source:      learningEventEmbeddingTestSource(),
		completeErr: repository.ErrLearningEventEmbeddingJobLeaseLost,
	}
	service, err := NewLearningEventEmbeddingService(
		jobs,
		&learningEventEmbeddingGeneratorFake{},
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatalf("租约被接管不应中断扫描：%v", err)
	}
	if result.LeaseLost != 1 || result.Completed != 0 || result.Retried != 0 {
		t.Fatalf("租约丢失计数不正确：%+v", result)
	}
	if len(jobs.retries) != 0 || len(jobs.completed) != 0 || len(jobs.finished) != 0 {
		t.Fatalf("租约丢失不得重试或收尾：%+v %+v", jobs.retries, jobs.finished)
	}
}

// TestLearningEventEmbeddingServiceToleratesLeaseHandoverOnSkip 验证跳过路径同样容忍租约丢失。
//
// 跳过走的是不带向量的 Finish：它同样可能因为任务已被接管而失败，处理方式与
// 完成路径一致——计数后继续下一轮，不安排重试。
func TestLearningEventEmbeddingServiceToleratesLeaseHandoverOnSkip(t *testing.T) {
	source := learningEventEmbeddingTestSource()
	source.Summary = "   "

	jobs := &learningEventEmbeddingJobStoreFake{
		jobs:      []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(1)},
		source:    source,
		finishErr: repository.ErrLearningEventEmbeddingJobLeaseLost,
	}
	service, err := NewLearningEventEmbeddingService(
		jobs,
		&learningEventEmbeddingGeneratorFake{},
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatalf("跳过时租约被接管不应中断扫描：%v", err)
	}
	if result.LeaseLost != 1 || result.Skipped != 0 || result.Retried != 0 {
		t.Fatalf("租约丢失计数不正确：%+v", result)
	}
}

// TestLearningEventEmbeddingServiceRetriesAtomicCompletionFailure 验证写入故障的退避重试。
//
// 原子完成返回的普通数据库错误按既有退避安排重试；向量调用本身不在事务里，
// 重试时会重新调用一次外部服务——这是已知且被接受的边界。
func TestLearningEventEmbeddingServiceRetriesAtomicCompletionFailure(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs:        []model.LearningEventEmbeddingJob{learningEventEmbeddingTestJob(1)},
		source:      learningEventEmbeddingTestSource(),
		completeErr: errors.New("connection reset by peer"),
	}
	embedding := &learningEventEmbeddingGeneratorFake{}
	service, err := NewLearningEventEmbeddingService(
		jobs,
		embedding,
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatalf("写入故障不应中断扫描：%v", err)
	}
	if result.Retried != 1 || result.Completed != 0 || result.LeaseLost != 0 {
		t.Fatalf("写入故障应安排一次重试：%+v", result)
	}
	if len(jobs.retries) != 1 ||
		jobs.retries[0].errorCode != "write_failed" ||
		jobs.retries[0].delay != 10*time.Second {
		t.Fatalf("退避重试参数不正确：%+v", jobs.retries)
	}
	if len(jobs.completed) != 0 || len(jobs.finished) != 0 {
		t.Fatalf("写入故障时不得完成或收尾：%+v %+v", jobs.completed, jobs.finished)
	}
	if len(embedding.requests) != 1 {
		t.Fatalf("本轮应只调用一次向量服务：%+v", embedding.requests)
	}
}

// TestLearningEventEmbeddingServiceRepeatedProcessingIsIdempotent 验证重复处理同一任务。
//
// 租约过期后任务会被重新领取：第二次写回的是同一份向量，事件不会被写坏，
// 第二次收尾同样落到终态。
func TestLearningEventEmbeddingServiceRepeatedProcessingIsIdempotent(t *testing.T) {
	source := learningEventEmbeddingTestSource()
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs: []model.LearningEventEmbeddingJob{
			learningEventEmbeddingTestJob(1),
			learningEventEmbeddingTestJob(2),
		},
		source: source,
	}
	service, err := NewLearningEventEmbeddingService(
		jobs,
		&learningEventEmbeddingGeneratorFake{},
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Completed != 2 || len(jobs.completed) != 2 {
		t.Fatalf("重复领取应各自完成：%+v %d", result, len(jobs.completed))
	}
	if jobs.completed[0].eventID != jobs.completed[1].eventID ||
		jobs.completed[0].values[0] != jobs.completed[1].values[0] ||
		jobs.completed[0].model != jobs.completed[1].model ||
		jobs.completed[0].version != jobs.completed[1].version {
		t.Fatal("重复处理写回的内容应完全一致")
	}
}

// TestLearningEventEmbeddingServiceRespectsBatchLimit 验证单轮扫描有确定上限。
func TestLearningEventEmbeddingServiceRespectsBatchLimit(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{
		jobs: []model.LearningEventEmbeddingJob{
			learningEventEmbeddingTestJob(1),
			learningEventEmbeddingTestJob(2),
			learningEventEmbeddingTestJob(3),
		},
		source: learningEventEmbeddingTestSource(),
	}
	service, err := NewLearningEventEmbeddingService(
		jobs,
		&learningEventEmbeddingGeneratorFake{},
		30*time.Second,
		2,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if result.Claimed != 2 || result.Completed != 2 || len(jobs.claimed) != 2 {
		t.Fatalf("单轮扫描应受批次上限约束：%+v", result)
	}
}

// TestLearningEventEmbeddingServicePropagatesClaimFailure 验证领取失败上抛。
func TestLearningEventEmbeddingServicePropagatesClaimFailure(t *testing.T) {
	wantErr := errors.New("database unavailable")
	jobs := &learningEventEmbeddingJobStoreFake{claimErr: wantErr}
	service, err := NewLearningEventEmbeddingService(
		jobs,
		&learningEventEmbeddingGeneratorFake{},
		30*time.Second,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	result, err := service.ProcessBatch(context.Background())
	if !errors.Is(err, wantErr) || result.Claimed != 0 {
		t.Fatalf("领取失败应上抛原始错误：%+v %v", result, err)
	}
}

// TestLearningEventEmbeddingServiceRunStopsOnShutdown 验证关闭时后台循环及时退出。
func TestLearningEventEmbeddingServiceRunStopsOnShutdown(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{}
	service, err := NewLearningEventEmbeddingService(
		jobs,
		&learningEventEmbeddingGeneratorFake{},
		time.Minute,
		10,
		zap.NewNop(),
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)
		service.Run(ctx)
	}()

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("关闭后后台循环没有退出")
	}
}

func TestLearningEventEmbeddingServiceInvalidConfiguration(t *testing.T) {
	jobs := &learningEventEmbeddingJobStoreFake{}
	embedding := &learningEventEmbeddingGeneratorFake{}

	tests := []struct {
		name         string
		jobs         LearningEventEmbeddingJobStore
		embedding    LearningEventEmbeddingGenerator
		scanInterval time.Duration
		batchSize    int
		wantErr      error
	}{
		{
			name:         "缺少任务仓储",
			embedding:    embedding,
			scanInterval: time.Minute,
			batchSize:    10,
			wantErr:      ErrLearningEventEmbeddingUnavailable,
		},
		{
			name:         "缺少向量服务",
			jobs:         jobs,
			scanInterval: time.Minute,
			batchSize:    10,
			wantErr:      ErrLearningEventEmbeddingUnavailable,
		},
		{
			name:         "扫描间隔无效",
			jobs:         jobs,
			embedding:    embedding,
			scanInterval: 0,
			batchSize:    10,
			wantErr:      ErrInvalidLearningEventEmbeddingConfig,
		},
		{
			name:         "批次无效",
			jobs:         jobs,
			embedding:    embedding,
			scanInterval: time.Minute,
			batchSize:    0,
			wantErr:      ErrInvalidLearningEventEmbeddingConfig,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, err := NewLearningEventEmbeddingService(
				test.jobs,
				test.embedding,
				test.scanInterval,
				test.batchSize,
				zap.NewNop(),
			)
			if !errors.Is(err, test.wantErr) || service != nil {
				t.Fatalf("无效配置应被拒绝：%v", err)
			}
		})
	}
}

// TestLearningEventEmbeddingServiceProcessBatchRejectsIncompleteService 验证零值服务。
func TestLearningEventEmbeddingServiceProcessBatchRejectsIncompleteService(t *testing.T) {
	var empty *LearningEventEmbeddingService
	if _, err := empty.ProcessBatch(context.Background()); !errors.Is(err, ErrLearningEventEmbeddingUnavailable) {
		t.Fatalf("零值服务应返回依赖缺失：%v", err)
	}
}

// TestLearningEventEmbeddingSourceText 验证公开文本拼装。
func TestLearningEventEmbeddingSourceText(t *testing.T) {
	source := learningEventEmbeddingTestSource()
	source.Subject = nil
	source.EducationStage = nil

	if text := learningEventEmbeddingSourceText(source); text != "知识点：一元二次方程\n证据：negative\n该知识点连续两次判错" {
		t.Fatalf("缺少学科与学段时不应留下空行：%q", text)
	}

	source.Summary = ""
	if text := learningEventEmbeddingSourceText(source); text != "" {
		t.Fatalf("空摘要应返回空串：%q", text)
	}
}

func learningEventEmbeddingTestJob(attemptCount int) model.LearningEventEmbeddingJob {
	leaseToken := "33333333-3333-3333-3333-333333333333"

	return model.LearningEventEmbeddingJob{
		ID:              "44444444-4444-4444-4444-444444444444",
		LearningEventID: learningEventEmbeddingTestEventID,
		Status:          model.LearningEventEmbeddingJobStatusProcessing,
		AttemptCount:    attemptCount,
		LeaseToken:      &leaseToken,
	}
}

func learningEventEmbeddingTestSource() repository.LearningEventEmbeddingSource {
	subject := "数学"
	educationStage := "初中"

	return repository.LearningEventEmbeddingSource{
		EventID:             learningEventEmbeddingTestEventID,
		UserID:              learningEventEmbeddingTestUserID,
		Subject:             &subject,
		EducationStage:      &educationStage,
		KnowledgePointKey:   "math-quadratic-equation",
		KnowledgePointLabel: "一元二次方程",
		EvidenceDirection:   "negative",
		Summary:             "该知识点连续两次判错",
	}
}

type learningEventEmbeddingJobStoreFake struct {
	jobs []model.LearningEventEmbeddingJob

	source repository.LearningEventEmbeddingSource

	sourceErr error

	claimErr error

	completeErr error

	finishErr error

	retryErr error

	claimed []string

	leaseDuration time.Duration

	completed []learningEventEmbeddingComplete

	finished []learningEventEmbeddingFinish

	retries []learningEventEmbeddingRetry
}

type learningEventEmbeddingComplete struct {
	jobID string

	eventID string

	values []float32

	model string

	version string
}

type learningEventEmbeddingFinish struct {
	jobID string

	skipped bool
}

type learningEventEmbeddingRetry struct {
	jobID string

	errorCode string

	delay time.Duration
}

func (f *learningEventEmbeddingJobStoreFake) ClaimNext(
	ctx context.Context,
	leaseDuration time.Duration,
) (*model.LearningEventEmbeddingJob, error) {
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	f.leaseDuration = leaseDuration
	if len(f.jobs) == 0 {
		return nil, nil
	}

	job := f.jobs[0]
	if len(f.jobs) > 1 {
		f.jobs = f.jobs[1:]
	} else {
		f.jobs = nil
	}
	f.claimed = append(f.claimed, job.ID)

	return &job, nil
}

func (f *learningEventEmbeddingJobStoreFake) GetSource(
	ctx context.Context,
	learningEventID string,
) (*repository.LearningEventEmbeddingSource, error) {
	if f.sourceErr != nil {
		return nil, f.sourceErr
	}
	source := f.source

	return &source, nil
}

func (f *learningEventEmbeddingJobStoreFake) CompleteWithEmbedding(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
	embeddingValues []float32,
	embeddingModel string,
	embeddingVersion string,
) error {
	if f.completeErr != nil {
		return f.completeErr
	}
	f.completed = append(f.completed, learningEventEmbeddingComplete{
		jobID:   job.ID,
		eventID: job.LearningEventID,
		values:  embeddingValues,
		model:   embeddingModel,
		version: embeddingVersion,
	})

	return nil
}

func (f *learningEventEmbeddingJobStoreFake) Finish(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
	skipped bool,
) error {
	if f.finishErr != nil {
		return f.finishErr
	}
	f.finished = append(f.finished, learningEventEmbeddingFinish{jobID: job.ID, skipped: skipped})

	return nil
}

func (f *learningEventEmbeddingJobStoreFake) Retry(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
	errorCode string,
	delay time.Duration,
) error {
	if f.retryErr != nil {
		return f.retryErr
	}
	f.retries = append(
		f.retries,
		learningEventEmbeddingRetry{jobID: job.ID, errorCode: errorCode, delay: delay},
	)

	return nil
}

type learningEventEmbeddingGeneratorFake struct {
	requests []agentruntime.MemoryEmbeddingRequest

	response *agentruntime.MemoryEmbeddingResponse

	err error
}

func (f *learningEventEmbeddingGeneratorFake) EmbedDocuments(
	ctx context.Context,
	input agentruntime.MemoryEmbeddingRequest,
) (*agentruntime.MemoryEmbeddingResponse, error) {
	f.requests = append(f.requests, input)
	if f.err != nil {
		return nil, f.err
	}
	if f.response != nil {
		return f.response, nil
	}
	vectors := make([][]float64, len(input.Texts))
	for index := range vectors {
		vector := make([]float64, 1024)
		vector[0] = 0.25
		vectors[index] = vector
	}

	return &agentruntime.MemoryEmbeddingResponse{
		Model:      "text-embedding-v4",
		Version:    learningEventEmbeddingModelVersion,
		Dimensions: 1024,
		Vectors:    vectors,
	}, nil
}
