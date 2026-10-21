package service

import (
	"context" // 验证后台任务可取消且不阻塞回答完成。
	"errors"  // 模拟模型错误与乐观锁冲突。
	"fmt"     // 生成可读的分段与测试来源文本。
	"sync"    // 在测试假仓储中保护并发访问。
	"testing" // 运行摘要后台服务测试。
	"time"    // 为来源创建稳定时间戳并设置关闭等待上限。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 校验请求与候选的数据契约。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 构造摘要及 AgentRun 测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 模拟摘要扫描、保存和完成写入。
	"go.uber.org/zap"                                      // 使用无输出日志器运行后台服务。
)

type fakeContextSummaryGenerator struct {
	mu       sync.Mutex
	requests []agentruntime.ContextSummaryCandidateRequest
	failAt   int
	callErr  error
}

type fakeContextSummaryEmbeddingGenerator struct {
	requests []agentruntime.MemoryEmbeddingRequest
	callErr  error
	response *agentruntime.MemoryEmbeddingResponse
}

func (g *fakeContextSummaryEmbeddingGenerator) EmbedDocuments(
	_ context.Context,
	request agentruntime.MemoryEmbeddingRequest,
) (*agentruntime.MemoryEmbeddingResponse, error) {
	g.requests = append(g.requests, request)
	if g.callErr != nil {
		return nil, g.callErr
	}
	if g.response != nil {
		return g.response, nil
	}
	vectors := make([][]float64, len(request.Texts))
	for index := range vectors {
		vectors[index] = make([]float64, contextSummaryEmbeddingSize)
		vectors[index][0] = 0.25
	}
	return &agentruntime.MemoryEmbeddingResponse{
		Model:      contextSummaryEmbeddingModel,
		Version:    contextSummaryEmbeddingVersion,
		Dimensions: contextSummaryEmbeddingSize,
		Vectors:    vectors,
	}, nil
}

func newFakeContextSummaryEmbeddingGenerator() *fakeContextSummaryEmbeddingGenerator {
	return &fakeContextSummaryEmbeddingGenerator{}
}

func (g *fakeContextSummaryGenerator) Generate(
	_ context.Context,
	request agentruntime.ContextSummaryCandidateRequest,
) (*agentruntime.ContextSummaryCandidate, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, request)
	if g.failAt > 0 && len(g.requests) == g.failAt {
		return nil, g.callErr
	}
	sourceCount := 0
	for _, source := range request.SourceTurns {
		sourceCount += source.TokenUpperBound
	}
	for _, source := range request.SegmentSummaries {
		sourceCount += source.SummaryTokenCount
	}
	return &agentruntime.ContextSummaryCandidate{
		SummaryType:       request.SummaryType,
		StartPosition:     request.StartPosition,
		EndPosition:       request.EndPosition,
		CoverageVersion:   request.CoverageVersion,
		Content:           fmt.Sprintf("%s摘要%d-%d", request.SummaryType, request.StartPosition, request.EndPosition),
		SourceTokenCount:  sourceCount,
		SummaryTokenCount: 10,
	}, nil
}

type fakeContextSummaryRepository struct {
	repository.ContextSummaryRepository
	mu                 sync.Mutex
	segmentPage        repository.ContextSummarySegmentWorkPage
	overviewPage       repository.ContextSummaryOverviewWorkPage
	segments           map[string][]model.ContextSummary
	overviews          map[repository.ContextSummaryScope]*model.ContextSummary
	savedSegments      []repository.ContextSummaryWriteInput
	savedOverview      []repository.ContextSummaryWriteInput
	saveSegmentErrors  []error
	saveOverviewErrors []error
	saveGroupCalls     int
}

func newFakeContextSummaryRepository() *fakeContextSummaryRepository {
	return &fakeContextSummaryRepository{
		segments:  make(map[string][]model.ContextSummary),
		overviews: make(map[repository.ContextSummaryScope]*model.ContextSummary),
	}
}

func (r *fakeContextSummaryRepository) ListPendingSegmentWork(
	context.Context,
	repository.ContextSummaryScanOptions,
) (repository.ContextSummarySegmentWorkPage, error) {
	return r.segmentPage, nil
}

func (r *fakeContextSummaryRepository) ListOverviewRebuildCandidates(
	context.Context,
	repository.ContextSummaryScanOptions,
) (repository.ContextSummaryOverviewWorkPage, error) {
	return r.overviewPage, nil
}

func (r *fakeContextSummaryRepository) GetOverview(
	_ context.Context,
	scope repository.ContextSummaryScope,
) (*model.ContextSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	overview := r.overviews[scope]
	if overview == nil {
		return nil, repository.ErrContextSummaryNotFound
	}
	copy := *overview
	return &copy, nil
}

func (r *fakeContextSummaryRepository) ListSegments(
	_ context.Context,
	scope repository.ContextSummaryScope,
	startPosition int64,
	endPosition int64,
) ([]model.ContextSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	segments := r.segments[contextSummaryTestScopeKey(scope)]
	result := make([]model.ContextSummary, 0, len(segments))
	for _, segment := range segments {
		if (startPosition == 0 || segment.EndPosition >= startPosition) &&
			(endPosition == 0 || segment.StartPosition <= endPosition) {
			result = append(result, segment)
		}
	}
	return result, nil
}

func (r *fakeContextSummaryRepository) SaveSegment(
	_ context.Context,
	input repository.ContextSummaryWriteInput,
) (*model.ContextSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.saveSegmentErrors) > 0 {
		err := r.saveSegmentErrors[0]
		r.saveSegmentErrors = r.saveSegmentErrors[1:]
		if err != nil {
			return nil, err
		}
	}
	r.savedSegments = append(r.savedSegments, input)
	segment := contextSummaryTestModel(input, model.ContextSummaryTypeSegment, len(r.savedSegments))
	key := contextSummaryTestScopeKey(input.Scope)
	r.segments[key] = append(r.segments[key], *segment)
	return segment, nil
}

func (r *fakeContextSummaryRepository) SaveSegments(
	_ context.Context,
	_ string,
	_ int,
	inputs []repository.ContextSummaryWriteInput,
) ([]*model.ContextSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saveGroupCalls++
	results := make([]*model.ContextSummary, 0, len(inputs))
	for _, input := range inputs {
		r.savedSegments = append(r.savedSegments, input)
		segment := contextSummaryTestModel(input, model.ContextSummaryTypeSegment, len(r.savedSegments))
		key := contextSummaryTestScopeKey(input.Scope)
		r.segments[key] = append(r.segments[key], *segment)
		results = append(results, segment)
	}
	return results, nil
}

func (r *fakeContextSummaryRepository) SaveOverview(
	_ context.Context,
	input repository.ContextSummaryWriteInput,
) (*model.ContextSummary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.saveOverviewErrors) > 0 {
		err := r.saveOverviewErrors[0]
		r.saveOverviewErrors = r.saveOverviewErrors[1:]
		if err != nil {
			return nil, err
		}
	}
	r.savedOverview = append(r.savedOverview, input)
	version := len(r.savedOverview)
	overview := contextSummaryTestModel(input, model.ContextSummaryTypeOverview, version)
	r.overviews[input.Scope] = overview
	return overview, nil
}

func contextSummaryTestModel(
	input repository.ContextSummaryWriteInput,
	summaryType string,
	version int,
) *model.ContextSummary {
	return &model.ContextSummary{
		ScopeType:         input.Scope.ScopeType,
		SummaryType:       summaryType,
		StartPosition:     input.StartPosition,
		EndPosition:       input.EndPosition,
		Content:           input.Content,
		CoverageVersion:   input.CoverageVersion,
		Version:           version,
		SummaryTokenCount: input.SummaryTokenCount,
	}
}

func contextSummaryTestScopeKey(scope repository.ContextSummaryScope) string {
	return scope.ScopeType + ":" + scope.ConversationID + ":" + scope.SideThreadID
}

func contextSummaryTestWork(start, end int64) repository.ContextSummarySegmentWork {
	work := repository.ContextSummarySegmentWork{
		Scope: repository.ContextSummaryScope{
			ScopeType:      model.ContextSummaryScopeMain,
			ConversationID: "11111111-1111-4111-8111-111111111111",
		},
		StartPosition:   start,
		EndPosition:     end,
		CoverageVersion: end * 100,
		ExpectedVersion: 0,
		Sources:         make([]repository.ContextSummarySourceTurn, 0, end-start+1),
	}
	for position := start; position <= end; position++ {
		work.Sources = append(work.Sources, repository.ContextSummarySourceTurn{
			Position:         position,
			UserContent:      fmt.Sprintf("问题%d", position),
			AssistantContent: fmt.Sprintf("回答%d", position),
			UpdatedAt:        time.UnixMicro(position * 100),
			TokenUpperBound:  20,
		})
	}
	work.SuccessfulTurnCount = len(work.Sources)
	work.SourceTokenUpperBound = len(work.Sources) * 20
	return work
}

func TestContextSummaryService_ProcessBatchBuilds100TurnHierarchy(t *testing.T) {
	repo := newFakeContextSummaryRepository()
	generator := &fakeContextSummaryGenerator{}
	workItems := make([]repository.ContextSummarySegmentWork, 0, 10)
	for start := int64(1); start <= 100; start += 10 {
		work := contextSummaryTestWork(start, start+9)
		workItems = append(workItems, work)
	}
	repo.segmentPage.Items = workItems
	scope := workItems[0].Scope
	repo.overviewPage.Items = []repository.ContextSummaryOverviewWork{
		{
			Scope: scope, EndPosition: 50, CoverageVersion: 5_000,
			ExpectedVersion: 0, ExpectedCoverageVersion: 0, Rebuild: true,
		},
		{
			Scope: scope, EndPosition: 100, CoverageVersion: 10_000,
			ExpectedVersion: 1, ExpectedCoverageVersion: 5_000, Rebuild: true,
		},
	}

	embedding := newFakeContextSummaryEmbeddingGenerator()
	service := NewContextSummaryService(repo, generator, embedding, zap.NewNop())
	result, err := service.ProcessBatch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Generated != 12 || result.Saved != 12 || result.Failed != 0 {
		t.Fatalf("100 轮分层摘要结果不正确：%+v", result)
	}
	if len(repo.savedSegments) != 10 || len(repo.savedOverview) != 2 {
		t.Fatalf("分段/总览摘要数量不正确：segments=%d overviews=%d", len(repo.savedSegments), len(repo.savedOverview))
	}
	if len(embedding.requests) != 10 {
		t.Fatalf("10 个分段摘要应各生成一次向量，实际请求 %d 次", len(embedding.requests))
	}
	for _, input := range repo.savedSegments {
		if len(input.Embedding) != contextSummaryEmbeddingSize || input.EmbeddingModel == nil ||
			*input.EmbeddingModel != contextSummaryEmbeddingModel || input.EmbeddingVersion == nil ||
			*input.EmbeddingVersion != contextSummaryEmbeddingVersion {
			t.Fatalf("分段摘要没有携带固定规格向量：%+v", input)
		}
	}
	for _, input := range repo.savedOverview {
		if len(input.Embedding) != 0 || input.EmbeddingModel != nil || input.EmbeddingVersion != nil {
			t.Fatalf("直接加载的总览摘要不应生成检索向量：%+v", input)
		}
	}
	if len(generator.requests) != 12 {
		t.Fatalf("应生成 10 个分段和 2 个总览，实际请求 %d 次", len(generator.requests))
	}
	if generator.requests[10].EndPosition != 50 || len(generator.requests[10].SegmentSummaries) != 5 {
		t.Fatalf("第一个总览未覆盖前 50 轮：%+v", generator.requests[10])
	}
	if generator.requests[10].SourceTurns == nil {
		t.Fatal("总览摘要请求必须把 source_turns 编码为空数组，而不是 null")
	}
	if !generator.requests[11].Rebuild || generator.requests[11].EndPosition != 100 ||
		len(generator.requests[11].SegmentSummaries) != 10 {
		t.Fatalf("第 100 轮总览未从分段摘要完整重建：%+v", generator.requests[11])
	}
	for _, request := range generator.requests[:10] {
		if request.SummaryType != model.ContextSummaryTypeSegment || len(request.SourceTurns) != 10 {
			t.Fatalf("分段任务没有遵守 10 轮上限：%+v", request)
		}
		if request.SegmentSummaries == nil {
			t.Fatal("分段摘要请求必须把 segment_summaries 编码为空数组，而不是 null")
		}
	}
}

func TestContextSummaryService_IncrementalOverviewUsesPreviousAndOverlappingSegment(t *testing.T) {
	repo := newFakeContextSummaryRepository()
	generator := &fakeContextSummaryGenerator{}
	work := contextSummaryTestWork(51, 55)
	repo.segmentPage.Items = []repository.ContextSummarySegmentWork{work}
	key := contextSummaryTestScopeKey(work.Scope)
	for start := int64(1); start <= 41; start += 10 {
		segmentWork := contextSummaryTestWork(start, start+9)
		input := repository.ContextSummaryWriteInput{
			Scope:             work.Scope,
			StartPosition:     segmentWork.StartPosition,
			EndPosition:       segmentWork.EndPosition,
			Content:           fmt.Sprintf("历史分段%d-%d", start, start+9),
			SummaryTokenCount: 10,
			CoverageVersion:   segmentWork.CoverageVersion,
		}
		repo.segments[key] = append(repo.segments[key], *contextSummaryTestModel(
			input,
			model.ContextSummaryTypeSegment,
			len(repo.segments[key])+1,
		))
	}
	repo.overviews[work.Scope] = &model.ContextSummary{
		ScopeType:       model.ContextSummaryScopeMain,
		SummaryType:     model.ContextSummaryTypeOverview,
		StartPosition:   1,
		EndPosition:     50,
		Content:         "此前的会话总览",
		CoverageVersion: 5_000,
		Version:         1,
	}
	repo.overviewPage.Items = []repository.ContextSummaryOverviewWork{{
		Scope: work.Scope, EndPosition: 55, CoverageVersion: 5_500,
		ExpectedVersion: 1, ExpectedCoverageVersion: 5_000, Rebuild: false,
	}}

	service := NewContextSummaryService(repo, generator, newFakeContextSummaryEmbeddingGenerator(), zap.NewNop())
	result, err := service.ProcessBatch(context.Background())
	if err != nil || result.Saved != 2 || result.Failed != 0 {
		t.Fatalf("增量摘要处理失败：result=%+v err=%v", result, err)
	}
	if len(generator.requests) != 2 {
		t.Fatalf("预期一个新分段与一个总览更新，实际调用 %d 次", len(generator.requests))
	}
	overviewRequest := generator.requests[1]
	if overviewRequest.Rebuild || overviewRequest.PreviousOverview != "此前的会话总览" ||
		overviewRequest.EndPosition != 55 || len(overviewRequest.SegmentSummaries) != 2 {
		t.Fatalf("增量总览没有合并旧总览、边界重叠分段和新分段：%+v", overviewRequest)
	}
}

func TestContextSummaryService_UsesSideScopeAndFourTurnCheck(t *testing.T) {
	repo := newFakeContextSummaryRepository()
	generator := &fakeContextSummaryGenerator{}
	work := contextSummaryTestWork(1, 4)
	work.Scope = repository.ContextSummaryScope{
		ScopeType:    model.ContextSummaryScopeSide,
		SideThreadID: "22222222-2222-4222-8222-222222222222",
	}
	repo.segmentPage.Items = []repository.ContextSummarySegmentWork{work}
	service := NewContextSummaryService(repo, generator, newFakeContextSummaryEmbeddingGenerator(), zap.NewNop())

	result, err := service.ProcessBatch(context.Background())
	if err != nil || result.Saved != 1 || result.Failed != 0 {
		t.Fatalf("旁路摘要任务失败：result=%+v err=%v", result, err)
	}
	if len(generator.requests) != 1 || generator.requests[0].ScopeType != model.ContextSummaryScopeSide {
		t.Fatalf("旁路摘要请求作用域不正确：%+v", generator.requests)
	}
}

func TestContextSummaryService_FailureAndConflictAreRecoveredByNextScan(t *testing.T) {
	repo := newFakeContextSummaryRepository()
	work := contextSummaryTestWork(1, 5)
	repo.segmentPage.Items = []repository.ContextSummarySegmentWork{work}
	repo.saveSegmentErrors = []error{repository.ErrContextSummaryConflict, nil}
	generator := &fakeContextSummaryGenerator{failAt: 1, callErr: errors.New("temporary model failure")}
	service := NewContextSummaryService(repo, generator, newFakeContextSummaryEmbeddingGenerator(), zap.NewNop())

	first, err := service.ProcessBatch(context.Background())
	if err != nil || first.Generated != 0 || first.Failed != 1 {
		t.Fatalf("模型失败应只记录后台失败：result=%+v err=%v", first, err)
	}
	generator.failAt = 0
	second, err := service.ProcessBatch(context.Background())
	if err != nil || second.Generated != 1 || second.Saved != 0 || second.Failed != 1 {
		t.Fatalf("乐观锁冲突不应影响回答且应留待重试：result=%+v err=%v", second, err)
	}
	third, err := service.ProcessBatch(context.Background())
	if err != nil || third.Generated != 1 || third.Saved != 1 || third.Failed != 0 {
		t.Fatalf("后续扫描应恢复摘要写入：result=%+v err=%v", third, err)
	}
}

func TestContextSummaryService_EmbeddingFailureLeavesSegmentForRecovery(t *testing.T) {
	repo := newFakeContextSummaryRepository()
	repo.segmentPage.Items = []repository.ContextSummarySegmentWork{contextSummaryTestWork(1, 5)}
	embedding := newFakeContextSummaryEmbeddingGenerator()
	embedding.callErr = errors.New("temporary embedding failure")
	service := NewContextSummaryService(
		repo,
		&fakeContextSummaryGenerator{},
		embedding,
		zap.NewNop(),
	)

	failed, err := service.ProcessBatch(context.Background())
	if err != nil || failed.Generated != 1 || failed.Saved != 0 || failed.Failed != 1 {
		t.Fatalf("向量失败应保留摘要来源等待恢复：result=%+v err=%v", failed, err)
	}
	if len(repo.savedSegments) != 0 {
		t.Fatal("向量生成失败时不得保存不可检索的分段摘要")
	}
	embedding.callErr = nil
	recovered, err := service.ProcessBatch(context.Background())
	if err != nil || recovered.Saved != 1 || recovered.Failed != 0 {
		t.Fatalf("后续扫描应恢复摘要向量和写入：result=%+v err=%v", recovered, err)
	}
}

func TestContextSummaryService_RebuildGroupPersistsAtomically(t *testing.T) {
	repo := newFakeContextSummaryRepository()
	first := contextSummaryTestWork(1, 5)
	second := contextSummaryTestWork(6, 10)
	for index, work := range []*repository.ContextSummarySegmentWork{&first, &second} {
		work.RebuildGroupID = "old-segment-id"
		work.RebuildPartCount = 2
		if index == 0 {
			work.ExpectedVersion = 3
			work.ExpectedCoverageVersion = 500
		}
	}
	repo.segmentPage.Items = []repository.ContextSummarySegmentWork{first, second}
	generator := &fakeContextSummaryGenerator{failAt: 2, callErr: errors.New("temporary failure")}
	service := NewContextSummaryService(repo, generator, newFakeContextSummaryEmbeddingGenerator(), zap.NewNop())

	failed, err := service.ProcessBatch(context.Background())
	if err != nil || failed.Saved != 0 || failed.Failed != 1 || repo.saveGroupCalls != 0 {
		t.Fatalf("分组候选未全部生成时不得部分写库：result=%+v calls=%d err=%v", failed, repo.saveGroupCalls, err)
	}
	generator.failAt = 0
	saved, err := service.ProcessBatch(context.Background())
	if err != nil || saved.Saved != 2 || repo.saveGroupCalls != 1 || len(repo.savedSegments) != 2 {
		t.Fatalf("完整重分组应一次原子保存：result=%+v calls=%d err=%v", saved, repo.saveGroupCalls, err)
	}
}

func TestContextSummaryService_RunStopsAfterCancellation(t *testing.T) {
	repo := newFakeContextSummaryRepository()
	service := NewContextSummaryService(repo, &fakeContextSummaryGenerator{}, newFakeContextSummaryEmbeddingGenerator(), zap.NewNop())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		service.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("取消上下文后后台扫描器没有退出")
	}
}

type completedAgentRunRepository struct {
	AgentRunStreamRepository
	completeErr  error
	mainSnapshot *repository.MainRecentContextSnapshot
}

func (r completedAgentRunRepository) Complete(
	context.Context,
	repository.CompleteAgentRunInput,
) (*model.AgentRun, error) {
	return &model.AgentRun{Status: model.AgentRunStatusCompleted}, r.completeErr
}

func (r completedAgentRunRepository) GetNextMainRecentContextSnapshot(
	context.Context,
	string,
	string,
	int,
) (*repository.MainRecentContextSnapshot, error) {
	return r.mainSnapshot, nil
}

type completedSideInteractionRepository struct {
	SideInteractionStreamRepository
	completeErr  error
	sideSnapshot *repository.SideRecentContextSnapshot
}

func (r completedSideInteractionRepository) CompleteSideInteraction(
	context.Context,
	repository.CompleteSideInteractionInput,
) (*repository.SideInteractionRun, error) {
	return &repository.SideInteractionRun{
		LatestRun: &model.AgentRun{Status: model.AgentRunStatusCompleted},
	}, r.completeErr
}

func (r completedSideInteractionRepository) GetNextSideRecentContextSnapshot(
	context.Context,
	string,
	string,
	int,
) (*repository.SideRecentContextSnapshot, error) {
	return r.sideSnapshot, nil
}

func TestContextSummaryNotificationsPreserveCacheWarmupReaders(t *testing.T) {
	service := NewContextSummaryService(
		newFakeContextSummaryRepository(),
		&fakeContextSummaryGenerator{},
		newFakeContextSummaryEmbeddingGenerator(),
		zap.NewNop(),
	)
	mainSnapshot := &repository.MainRecentContextSnapshot{DataVersion: 2}
	mainRepo := WithContextSummaryNotifications(
		completedAgentRunRepository{mainSnapshot: mainSnapshot},
		service,
	)
	mainReader, ok := mainRepo.(interface {
		GetNextMainRecentContextSnapshot(
			context.Context,
			string,
			string,
			int,
		) (*repository.MainRecentContextSnapshot, error)
	})
	if !ok {
		t.Fatal("主线摘要装饰器丢失了缓存预热读取能力")
	}
	actualMain, err := mainReader.GetNextMainRecentContextSnapshot(
		context.Background(),
		"user-id",
		"conversation-id",
		10,
	)
	if err != nil || actualMain != mainSnapshot {
		t.Fatalf("主线缓存预热读取没有转发：snapshot=%+v err=%v", actualMain, err)
	}

	sideSnapshot := &repository.SideRecentContextSnapshot{DataVersion: 3}
	sideRepo := WithSideContextSummaryNotifications(
		completedSideInteractionRepository{sideSnapshot: sideSnapshot},
		service,
	)
	sideReader, ok := sideRepo.(interface {
		GetNextSideRecentContextSnapshot(
			context.Context,
			string,
			string,
			int,
		) (*repository.SideRecentContextSnapshot, error)
	})
	if !ok {
		t.Fatal("旁路摘要装饰器丢失了缓存预热读取能力")
	}
	actualSide, err := sideReader.GetNextSideRecentContextSnapshot(
		context.Background(),
		"user-id",
		"side-thread-id",
		10,
	)
	if err != nil || actualSide != sideSnapshot {
		t.Fatalf("旁路缓存预热读取没有转发：snapshot=%+v err=%v", actualSide, err)
	}
}

func TestContextSummaryNotificationsOnlyFollowSuccessfulPersistence(t *testing.T) {
	service := NewContextSummaryService(newFakeContextSummaryRepository(), &fakeContextSummaryGenerator{}, newFakeContextSummaryEmbeddingGenerator(), zap.NewNop())
	mainRepo := WithContextSummaryNotifications(completedAgentRunRepository{}, service)
	if _, err := mainRepo.Complete(context.Background(), repository.CompleteAgentRunInput{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-service.notify:
	default:
		t.Fatal("主回答成功持久化后没有触发摘要通知")
	}

	mainRepo = WithContextSummaryNotifications(completedAgentRunRepository{completeErr: errors.New("write failed")}, service)
	if _, err := mainRepo.Complete(context.Background(), repository.CompleteAgentRunInput{}); err == nil {
		t.Fatal("模拟的主回答持久化错误没有返回")
	}
	select {
	case <-service.notify:
		t.Fatal("主回答持久化失败不应触发摘要通知")
	default:
	}

	sideRepo := WithSideContextSummaryNotifications(completedSideInteractionRepository{}, service)
	if _, err := sideRepo.CompleteSideInteraction(context.Background(), repository.CompleteSideInteractionInput{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-service.notify:
	default:
		t.Fatal("旁路回答成功持久化后没有触发摘要通知")
	}
}
