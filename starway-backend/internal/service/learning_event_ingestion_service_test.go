package service

import (
	"context" // 验证后台提取任务可以取消并传递数据库调用生命周期。
	"errors"  // 构造 Runtime、向量和持久化依赖失败。
	"fmt"     // 为测试中的持久任务生成唯一编号。
	"sync"    // 保护运行生命周期和假仓储调用记录。
	"testing" // 定义学习事件提取服务测试。
	"time"    // 验证租约、退避和可取消关闭。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 构造 Runtime 提取与向量契约。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 验证写入事件的精确来源和状态。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 使用持久任务仓储模型。
)

func TestLearningEventIngestionProcessBatchPersistsPreciseMainAndSideSources(t *testing.T) {
	for _, sourceType := range []string{"main", "side"} {
		t.Run(sourceType, func(t *testing.T) {
			source := validLearningEventIngestionSource(sourceType)
			store := newFakeLearningEventExtractionTasks(source)
			generator := &fakeLearningEventCandidateGenerator{
				response: validLearningEventExtractionResponse(sourceType),
			}
			embedding := &fakeLearningEventEmbeddingGenerator{}
			events := &fakeLearningEventCandidateStore{}
			service := NewLearningEventIngestionService(store, generator, embedding, events, nil)

			result, err := service.ProcessBatch(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if result.Completed != 1 || result.Failed != 0 || len(events.created) != 1 {
				t.Fatalf("提取结果不正确：result=%+v events=%d", result, len(events.created))
			}
			request := generator.requests[0]
			if request.Source.SourceType != sourceType ||
				request.Source.AgentRunID != source.AgentRunID ||
				request.Source.SourceID != source.SourceID {
				t.Fatalf("Runtime 请求丢失来源链：%+v", request.Source)
			}
			event := events.created[0]
			if event.SourceType != sourceType || event.SourceID != source.SourceID ||
				event.ConversationID == nil || *event.ConversationID != source.ConversationID ||
				event.SourceAgentRunID == nil || *event.SourceAgentRunID != source.AgentRunID ||
				event.EvidenceDirection != "neutral" || event.Status != model.LearningEventStatusActive ||
				len(event.Embedding) != 1024 {
				t.Fatalf("写入事件来源、状态或向量错误：%+v", event)
			}
			if len(embedding.requests) != 1 || len(embedding.requests[0].Texts) != 1 {
				t.Fatalf("预期批量生成一个事件向量：%+v", embedding.requests)
			}
			// 规范知识点编号由仓储在写入事务里解析，提取服务只负责原样传递
			// 文本快照。在这里先解析会多出一个事务，事件写入失败时就会留下
			// 没有任何事件引用的临时知识点。
			if event.KnowledgePointID != nil {
				t.Fatalf("提取服务不应自己解析规范知识点编号：%q", *event.KnowledgePointID)
			}
			if event.KnowledgePointKey != "physics.kinematics.uniform_acceleration" ||
				event.KnowledgePointLabel != "匀变速直线运动" {
				t.Fatalf("事件必须原样保留运行时给出的知识点文本快照：%+v", event)
			}
		})
	}
}

func TestLearningEventIngestionEmptyCandidateCompletesWithoutEmbedding(t *testing.T) {
	source := validLearningEventIngestionSource("main")
	store := newFakeLearningEventExtractionTasks(source)
	generator := &fakeLearningEventCandidateGenerator{
		response: &agentruntime.LearningEventExtractionResponse{
			Source:     learningEventExtractionRequest(source).Source,
			Candidates: []agentruntime.LearningEventCandidate{},
		},
	}
	embedding := &fakeLearningEventEmbeddingGenerator{}
	events := &fakeLearningEventCandidateStore{}
	service := NewLearningEventIngestionService(store, generator, embedding, events, nil)

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Completed != 1 || result.Failed != 0 || len(store.finished) != 1 ||
		store.finished[0].skipped || len(embedding.requests) != 0 || len(events.created) != 0 {
		t.Fatalf("无候选任务应完成且不创建向量或事件：result=%+v store=%+v", result, store)
	}
}

func TestLearningEventIngestionRetriesExtractionEmbeddingAndWriteFailures(t *testing.T) {
	tests := []struct {
		name      string
		errorCode string
		configure func(*fakeLearningEventCandidateGenerator, *fakeLearningEventEmbeddingGenerator, *fakeLearningEventCandidateStore)
	}{
		{
			name:      "提取失败后扫描恢复",
			errorCode: "extraction_failed",
			configure: func(generator *fakeLearningEventCandidateGenerator, _ *fakeLearningEventEmbeddingGenerator, _ *fakeLearningEventCandidateStore) {
				generator.errors = []error{errors.New("Runtime unavailable")}
			},
		},
		{
			name:      "向量失败后扫描恢复",
			errorCode: "embedding_failed",
			configure: func(_ *fakeLearningEventCandidateGenerator, embedding *fakeLearningEventEmbeddingGenerator, _ *fakeLearningEventCandidateStore) {
				embedding.errors = []error{errors.New("embedding unavailable")}
			},
		},
		{
			name:      "写入失败后扫描恢复",
			errorCode: "write_failed",
			configure: func(_ *fakeLearningEventCandidateGenerator, _ *fakeLearningEventEmbeddingGenerator, events *fakeLearningEventCandidateStore) {
				events.errors = []error{errors.New("database unavailable")}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source := validLearningEventIngestionSource("main")
			store := newFakeLearningEventExtractionTasks(source)
			generator := &fakeLearningEventCandidateGenerator{
				response: validLearningEventExtractionResponse("main"),
			}
			embedding := &fakeLearningEventEmbeddingGenerator{}
			events := &fakeLearningEventCandidateStore{}
			test.configure(generator, embedding, events)
			service := NewLearningEventIngestionService(store, generator, embedding, events, nil)

			first, err := service.ProcessBatch(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if first.Failed != 1 || len(store.retried) != 1 || store.retried[0].errorCode != test.errorCode {
				t.Fatalf("失败应保留数据库重试任务：result=%+v retry=%+v", first, store.retried)
			}
			store.releaseRetry()

			second, err := service.ProcessBatch(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if second.Completed != 1 || second.Failed != 0 || len(store.finished) != 1 {
				t.Fatalf("重试后任务应完成：result=%+v", second)
			}
			if len(events.created) != 1 || events.attempts < 1 {
				t.Fatalf("重试应幂等写入事件：created=%d attempts=%d", len(events.created), events.attempts)
			}
		})
	}
}

func TestLearningEventIngestionRecoversPartialWritesIdempotently(t *testing.T) {
	source := validLearningEventIngestionSource("main")
	store := newFakeLearningEventExtractionTasks(source)
	response := validLearningEventExtractionResponse("main")
	secondCandidate := response.Candidates[0]
	secondCandidate.KnowledgePointKey = "physics.kinematics.velocity"
	secondCandidate.KnowledgePointLabel = "速度"
	secondCandidate.Summary = "学生询问速度与时间的关系。"
	response.Candidates = append(response.Candidates, secondCandidate)
	generator := &fakeLearningEventCandidateGenerator{response: response}
	embedding := &fakeLearningEventEmbeddingGenerator{}
	events := &fakeLearningEventCandidateStore{
		errors: []error{nil, errors.New("database unavailable after first insert")},
	}
	service := NewLearningEventIngestionService(store, generator, embedding, events, nil)

	first, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.Failed != 1 || len(events.created) != 1 || len(store.retried) != 1 {
		t.Fatalf("首条成功、次条失败时应留下可恢复任务：result=%+v created=%d", first, len(events.created))
	}
	store.releaseRetry()

	second, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.Completed != 1 || second.Failed != 0 || len(events.created) != 2 {
		t.Fatalf("部分写入重试应幂等补齐剩余事件：result=%+v created=%d", second, len(events.created))
	}
	if events.attempts != 4 {
		t.Fatalf("重试应重新遇到已有候选并通过唯一键去重，写入尝试数=%d", events.attempts)
	}
}

func TestLearningEventIngestionRejectsChangedSourceAndInvalidEvidence(t *testing.T) {
	tests := []struct {
		name     string
		response func(source repository.LearningEventExtractionSource) *agentruntime.LearningEventExtractionResponse
	}{
		{
			name: "来源被改写",
			response: func(source repository.LearningEventExtractionSource) *agentruntime.LearningEventExtractionResponse {
				response := validLearningEventExtractionResponse("main")
				response.Source.UserID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
				return response
			},
		},
		{
			name: "置信度越界",
			response: func(_ repository.LearningEventExtractionSource) *agentruntime.LearningEventExtractionResponse {
				response := validLearningEventExtractionResponse("main")
				response.Candidates[0].Confidence = 1.1
				return response
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			source := validLearningEventIngestionSource("main")
			store := newFakeLearningEventExtractionTasks(source)
			generator := &fakeLearningEventCandidateGenerator{response: test.response(source)}
			embedding := &fakeLearningEventEmbeddingGenerator{}
			events := &fakeLearningEventCandidateStore{}
			service := NewLearningEventIngestionService(store, generator, embedding, events, nil)

			result, err := service.ProcessBatch(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if result.Failed != 1 || len(store.retried) != 1 ||
				store.retried[0].errorCode != "extraction_invalid" ||
				len(embedding.requests) != 0 || len(events.created) != 0 {
				t.Fatalf("无效候选不应进入向量或业务写入：result=%+v", result)
			}
		})
	}
}

func TestLearningEventIngestionSkipsDeletedSourcesAndBoundsBatch(t *testing.T) {
	sources := make([]repository.LearningEventExtractionSource, 7)
	for index := range sources {
		sources[index] = validLearningEventIngestionSource("main")
		sources[index].AgentRunID = fmt.Sprintf("%08d-1111-4111-8111-111111111111", index+1)
	}
	store := newFakeLearningEventExtractionTasks(sources...)
	store.missingSources[sources[0].AgentRunID] = true
	generator := &fakeLearningEventCandidateGenerator{}
	embedding := &fakeLearningEventEmbeddingGenerator{}
	events := &fakeLearningEventCandidateStore{}
	service := NewLearningEventIngestionService(store, generator, embedding, events, nil)

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Skipped != 1 || result.Completed != 4 || len(store.pending) != 2 {
		t.Fatalf("批次应有界且跳过已删除来源：result=%+v pending=%d", result, len(store.pending))
	}
}

func TestLearningEventIngestionRunStopsOnCancellation(t *testing.T) {
	store := newFakeLearningEventExtractionTasks()
	store.enqueueCalled = make(chan struct{}, 1)
	service := NewLearningEventIngestionService(
		store,
		&fakeLearningEventCandidateGenerator{},
		&fakeLearningEventEmbeddingGenerator{},
		&fakeLearningEventCandidateStore{},
		nil,
	)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.Run(ctx)
	}()
	select {
	case <-store.enqueueCalled:
	case <-time.After(time.Second):
		t.Fatal("后台任务没有立即开始扫描")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("后台任务未能及时响应取消")
	}
}

func TestLearningEventRetryDelayIsCapped(t *testing.T) {
	if learningEventRetryDelay(1) != 10*time.Second ||
		learningEventRetryDelay(5) != 160*time.Second ||
		learningEventRetryDelay(20) != learningEventIngestionMaxRetryDelay {
		t.Fatal("学习事件重试延迟未遵循指数退避和最大等待上限")
	}
}

type fakeLearningEventExtractionTasks struct {
	mu             sync.Mutex
	pending        []repository.LearningEventExtractionJob
	deferred       []repository.LearningEventExtractionJob
	sources        map[string]repository.LearningEventExtractionSource
	missingSources map[string]bool
	finished       []struct {
		job     repository.LearningEventExtractionJob
		skipped bool
	}
	retried []struct {
		job       repository.LearningEventExtractionJob
		errorCode string
		delay     time.Duration
	}
	enqueueCalled chan struct{}
	claimCount    int
}

func newFakeLearningEventExtractionTasks(
	sources ...repository.LearningEventExtractionSource,
) *fakeLearningEventExtractionTasks {
	store := &fakeLearningEventExtractionTasks{
		sources:        make(map[string]repository.LearningEventExtractionSource),
		missingSources: make(map[string]bool),
	}
	for index, source := range sources {
		job := repository.LearningEventExtractionJob{
			ID:         fmt.Sprintf("job-%d", index+1),
			AgentRunID: source.AgentRunID,
		}
		store.pending = append(store.pending, job)
		store.sources[source.AgentRunID] = source
	}
	return store
}

func (s *fakeLearningEventExtractionTasks) EnqueueCompletedRuns(
	_ context.Context,
	_ int,
) (int64, error) {
	if s.enqueueCalled != nil {
		select {
		case s.enqueueCalled <- struct{}{}:
		default:
		}
	}
	return int64(len(s.pending) + len(s.deferred)), nil
}

func (s *fakeLearningEventExtractionTasks) ClaimNext(
	_ context.Context,
	_ time.Duration,
) (*repository.LearningEventExtractionJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil, nil
	}
	job := s.pending[0]
	s.pending = s.pending[1:]
	s.claimCount++
	job.AttemptCount++
	job.LeaseToken = fmt.Sprintf("lease-%d", s.claimCount)
	return &job, nil
}

func (s *fakeLearningEventExtractionTasks) GetSource(
	_ context.Context,
	runID string,
) (*repository.LearningEventExtractionSource, error) {
	if s.missingSources[runID] {
		return nil, repository.ErrLearningEventExtractionSourceNotFound
	}
	source, ok := s.sources[runID]
	if !ok {
		return nil, repository.ErrLearningEventExtractionSourceNotFound
	}
	return &source, nil
}

func (s *fakeLearningEventExtractionTasks) Finish(
	_ context.Context,
	job repository.LearningEventExtractionJob,
	skipped bool,
) error {
	s.finished = append(s.finished, struct {
		job     repository.LearningEventExtractionJob
		skipped bool
	}{job: job, skipped: skipped})
	return nil
}

func (s *fakeLearningEventExtractionTasks) Retry(
	_ context.Context,
	job repository.LearningEventExtractionJob,
	errorCode string,
	delay time.Duration,
) error {
	s.retried = append(s.retried, struct {
		job       repository.LearningEventExtractionJob
		errorCode string
		delay     time.Duration
	}{job: job, errorCode: errorCode, delay: delay})
	s.deferred = append(s.deferred, job)
	return nil
}

func (s *fakeLearningEventExtractionTasks) releaseRetry() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = append(s.pending, s.deferred...)
	s.deferred = nil
}

type fakeLearningEventCandidateGenerator struct {
	response *agentruntime.LearningEventExtractionResponse
	errors   []error
	requests []agentruntime.LearningEventExtractionRequest
}

func (g *fakeLearningEventCandidateGenerator) Extract(
	_ context.Context,
	input agentruntime.LearningEventExtractionRequest,
) (*agentruntime.LearningEventExtractionResponse, error) {
	g.requests = append(g.requests, input)
	if len(g.errors) > 0 {
		err := g.errors[0]
		g.errors = g.errors[1:]
		if err != nil {
			return nil, err
		}
	}
	if g.response != nil {
		return g.response, nil
	}
	return &agentruntime.LearningEventExtractionResponse{Source: input.Source}, nil
}

type fakeLearningEventEmbeddingGenerator struct {
	responses []error
	requests  []agentruntime.MemoryEmbeddingRequest
	errors    []error
}

func (g *fakeLearningEventEmbeddingGenerator) EmbedDocuments(
	_ context.Context,
	input agentruntime.MemoryEmbeddingRequest,
) (*agentruntime.MemoryEmbeddingResponse, error) {
	g.requests = append(g.requests, input)
	if len(g.errors) > 0 {
		err := g.errors[0]
		g.errors = g.errors[1:]
		if err != nil {
			return nil, err
		}
	}
	vectors := make([][]float64, len(input.Texts))
	for index := range vectors {
		vectors[index] = make([]float64, 1024)
		vectors[index][0] = 0.25
	}
	return &agentruntime.MemoryEmbeddingResponse{
		Model:      "text-embedding-v4",
		Version:    learningEventEmbeddingModelVersion,
		Dimensions: 1024,
		Vectors:    vectors,
	}, nil
}

type fakeLearningEventCandidateStore struct {
	created  []model.LearningEvent
	errors   []error
	attempts int

	// assignIDs 让假仓储像真实仓储那样给写入的事件分配编号。打开之后才能
	// 断言交给复习计划服务的到底是刚刚写入的那一条事件。
	assignIDs bool
}

func (s *fakeLearningEventCandidateStore) Create(
	_ context.Context,
	event model.LearningEvent,
) (*model.LearningEvent, bool, error) {
	s.attempts++
	if len(s.errors) > 0 {
		err := s.errors[0]
		s.errors = s.errors[1:]
		if err != nil {
			return nil, false, err
		}
	}
	for _, existing := range s.created {
		if existing.UserID == event.UserID && existing.SourceID == event.SourceID &&
			existing.KnowledgePointKey == event.KnowledgePointKey {
			return &existing, false, nil
		}
	}
	stored := event
	if s.assignIDs {
		stored.ID = fmt.Sprintf(
			"%08d-4444-4444-8444-444444444444",
			len(s.created)+1,
		)
	}
	s.created = append(s.created, stored)

	return &stored, true, nil
}

func validLearningEventIngestionSource(
	sourceType string,
) repository.LearningEventExtractionSource {
	sourceID := "44444444-4444-4444-8444-444444444444"
	if sourceType == "side" {
		sourceID = "55555555-5555-4555-8555-555555555555"
	}
	return repository.LearningEventExtractionSource{
		UserID:         "11111111-1111-4111-8111-111111111111",
		ConversationID: "22222222-2222-4222-8222-222222222222",
		AgentRunID:     "33333333-3333-4333-8333-333333333333",
		SourceType:     sourceType,
		SourceID:       sourceID,
		Subject:        testLearningEventStringPointer("物理"),
		EducationStage: testLearningEventStringPointer("高中"),
		Question:       "请解释匀变速直线运动。",
		Answer:         "速度随时间均匀变化的直线运动。",
		OccurredAt:     time.Date(2026, 9, 13, 12, 0, 0, 0, time.UTC),
	}
}

func validLearningEventExtractionResponse(
	sourceType string,
) *agentruntime.LearningEventExtractionResponse {
	source := validLearningEventIngestionSource(sourceType)
	request := learningEventExtractionRequest(source)
	return &agentruntime.LearningEventExtractionResponse{
		Source: request.Source,
		Candidates: []agentruntime.LearningEventCandidate{{
			KnowledgePointKey:   "physics.kinematics.uniform_acceleration",
			KnowledgePointLabel: "匀变速直线运动",
			EvidenceDirection:   "neutral",
			EvidenceStrength:    "low",
			Confidence:          0.65,
			Summary:             "学生询问匀变速直线运动的概念。",
		}},
	}
}

func testLearningEventStringPointer(value string) *string {
	return &value
}

// fakeReviewPlanTightener 记录收紧调用，并可以按顺序注入失败。
type fakeReviewPlanTightener struct {
	events []model.LearningEvent
	errors []error
}

func (f *fakeReviewPlanTightener) TightenForNegativeEvent(
	_ context.Context,
	event model.LearningEvent,
) error {
	f.events = append(f.events, event)
	if len(f.errors) > 0 {
		err := f.errors[0]
		f.errors = f.errors[1:]
		return err
	}

	return nil
}

// TestLearningEventIngestionTightensReviewPlansForStoredEvents 验证事件写入
// 之后才交给复习计划服务，并且交出去的是刚刚写入的那一条事件。
func TestLearningEventIngestionTightensReviewPlansForStoredEvents(t *testing.T) {
	for _, sourceType := range []string{"main", "side"} {
		t.Run(sourceType, func(t *testing.T) {
			source := validLearningEventIngestionSource(sourceType)
			store := newFakeLearningEventExtractionTasks(source)
			generator := &fakeLearningEventCandidateGenerator{
				response: validLearningEventExtractionResponse(sourceType),
			}
			embedding := &fakeLearningEventEmbeddingGenerator{}
			events := &fakeLearningEventCandidateStore{assignIDs: true}
			reviews := &fakeReviewPlanTightener{}
			service := NewLearningEventIngestionService(
				store,
				generator,
				embedding,
				events,
				nil,
				LearningEventReviewDependencies{Tightener: reviews},
			)

			result, err := service.ProcessBatch(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if result.Completed != 1 || len(events.created) != 1 {
				t.Fatalf(
					"提取结果不正确：result=%+v created=%d",
					result,
					len(events.created),
				)
			}
			if len(reviews.events) != 1 {
				t.Fatalf("写入成功后必须收紧一次，实际 %d 次", len(reviews.events))
			}
			tightened := reviews.events[0]
			if tightened.ID != events.created[0].ID || tightened.ID == "" {
				t.Fatalf(
					"交给复习计划服务的必须是刚写入的事件：%q 与 %q",
					tightened.ID,
					events.created[0].ID,
				)
			}
			if tightened.UserID != source.UserID ||
				tightened.SourceID != source.SourceID ||
				tightened.SourceType != sourceType ||
				tightened.KnowledgePointKey !=
					"physics.kinematics.uniform_acceleration" ||
				tightened.EvidenceDirection != "neutral" ||
				tightened.EvidenceStrength != "low" ||
				tightened.Status != model.LearningEventStatusActive {
				t.Fatalf("交给复习计划服务的事件不正确：%+v", tightened)
			}
			if events.attempts != 1 {
				t.Fatalf("必须先写事件再收紧计划，写入尝试数=%d", events.attempts)
			}
		})
	}
}

// TestLearningEventIngestionSkipsTighteningWithoutWrites 验证事件没有真正写
// 入时不会触碰复习计划。
func TestLearningEventIngestionSkipsTighteningWithoutWrites(t *testing.T) {
	source := validLearningEventIngestionSource("main")
	store := newFakeLearningEventExtractionTasks(source)
	generator := &fakeLearningEventCandidateGenerator{
		response: validLearningEventExtractionResponse("main"),
	}
	embedding := &fakeLearningEventEmbeddingGenerator{}
	events := &fakeLearningEventCandidateStore{
		errors: []error{errors.New("database unavailable")},
	}
	reviews := &fakeReviewPlanTightener{}
	service := NewLearningEventIngestionService(
		store,
		generator,
		embedding,
		events,
		nil,
		LearningEventReviewDependencies{Tightener: reviews},
	)

	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Failed != 1 || len(store.retried) != 1 ||
		store.retried[0].errorCode != "write_failed" {
		t.Fatalf("写入失败应保留数据库重试任务：result=%+v", result)
	}
	if len(reviews.events) != 0 {
		t.Fatalf("事件没有写入时不得收紧计划：%d 次", len(reviews.events))
	}
}

// TestLearningEventIngestionRetriesFailedReviewPlanTightening 验证事件写入成
// 功但收紧失败时任务可重试，重试只补做收紧、不重复写事件。
func TestLearningEventIngestionRetriesFailedReviewPlanTightening(t *testing.T) {
	source := validLearningEventIngestionSource("main")
	store := newFakeLearningEventExtractionTasks(source)
	generator := &fakeLearningEventCandidateGenerator{
		response: validLearningEventExtractionResponse("main"),
	}
	embedding := &fakeLearningEventEmbeddingGenerator{}
	events := &fakeLearningEventCandidateStore{assignIDs: true}
	reviews := &fakeReviewPlanTightener{
		errors: []error{errors.New("review plan unavailable")},
	}
	service := NewLearningEventIngestionService(
		store,
		generator,
		embedding,
		events,
		nil,
		LearningEventReviewDependencies{Tightener: reviews},
	)

	first, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.Failed != 1 || len(store.retried) != 1 ||
		store.retried[0].errorCode != "review_tighten_failed" {
		t.Fatalf("收紧失败应留下可重试任务：result=%+v retry=%+v", first, store.retried)
	}
	// 事件已经提交：收紧失败不能回滚事件，否则会丢掉已经提取出的学习信号。
	if len(events.created) != 1 {
		t.Fatalf("收紧失败不得丢掉已经写入的事件：created=%d", len(events.created))
	}
	store.releaseRetry()

	second, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.Completed != 1 || second.Failed != 0 || len(store.finished) != 1 {
		t.Fatalf("重试后任务应完成：result=%+v", second)
	}
	if len(reviews.events) != 2 {
		t.Fatalf("重试必须补做收紧，实际调用 %d 次", len(reviews.events))
	}
	if reviews.events[0].ID == "" ||
		reviews.events[0].ID != reviews.events[1].ID {
		t.Fatalf(
			"重试必须带着同一条事件的编号：%q 与 %q",
			reviews.events[0].ID,
			reviews.events[1].ID,
		)
	}
	if len(events.created) != 1 || events.attempts != 2 {
		t.Fatalf(
			"重试应命中幂等键而不是重复写事件：created=%d attempts=%d",
			len(events.created),
			events.attempts,
		)
	}
}
