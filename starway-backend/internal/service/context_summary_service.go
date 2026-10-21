package service

import (
	"context" // 为后台扫描、模型调用和数据库写入提供可取消的生命周期。
	"errors"  // 将已知并发冲突与普通摘要失败区分开。
	"fmt"     // 构造不包含来源正文的摘要失败上下文。
	"math"    // 拒绝无法安全写入 pgvector 的非有限或溢出向量值。
	"time"    // 控制扫描频率、单次模型调用和批处理耗时。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 请求 Python 生成摘要候选。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 使用摘要作用域与分层摘要模型常量。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 扫描来源边界并乐观锁持久化摘要。
	"go.uber.org/zap"                                      // 记录不含对话正文的后台摘要状态。
)

const (
	contextSummaryScanInterval     = time.Minute
	contextSummaryRequestTimeout   = 2 * time.Minute
	contextSummaryScanLimit        = 100
	contextSummaryMaxModelCalls    = 32
	contextSummaryMainCheckEvery   = 5
	contextSummarySideCheckEvery   = 4
	contextSummarySegmentMaxTurns  = 10
	contextSummarySegmentMaxTokens = 12_000
	contextSummaryOverviewEvery    = 50
	contextSummaryEmbeddingModel   = "text-embedding-v4"
	contextSummaryEmbeddingVersion = "g7-v1"
	contextSummaryEmbeddingSize    = 1024
)

// ContextSummaryRepository 是后台摘要扫描与持久化所需的最小仓储契约。
type ContextSummaryRepository interface {
	ListPendingSegmentWork(
		ctx context.Context,
		options repository.ContextSummaryScanOptions,
	) (repository.ContextSummarySegmentWorkPage, error)
	ListOverviewRebuildCandidates(
		ctx context.Context,
		options repository.ContextSummaryScanOptions,
	) (repository.ContextSummaryOverviewWorkPage, error)
	GetOverview(
		ctx context.Context,
		scope repository.ContextSummaryScope,
	) (*model.ContextSummary, error)
	ListSegments(
		ctx context.Context,
		scope repository.ContextSummaryScope,
		startPosition int64,
		endPosition int64,
	) ([]model.ContextSummary, error)
	SaveSegment(
		ctx context.Context,
		input repository.ContextSummaryWriteInput,
	) (*model.ContextSummary, error)
	SaveSegments(
		ctx context.Context,
		rebuildGroupID string,
		expectedPartCount int,
		inputs []repository.ContextSummaryWriteInput,
	) ([]*model.ContextSummary, error)
	SaveOverview(
		ctx context.Context,
		input repository.ContextSummaryWriteInput,
	) (*model.ContextSummary, error)
}

// ContextSummaryCandidateGenerator 生成 Python Runtime 摘要候选，不写数据库。
type ContextSummaryCandidateGenerator interface {
	Generate(
		ctx context.Context,
		input agentruntime.ContextSummaryCandidateRequest,
	) (*agentruntime.ContextSummaryCandidate, error)
}

// ContextSummaryEmbeddingGenerator 为可检索的分段摘要生成固定规格文档向量。
type ContextSummaryEmbeddingGenerator interface {
	EmbedDocuments(
		ctx context.Context,
		input agentruntime.MemoryEmbeddingRequest,
	) (*agentruntime.MemoryEmbeddingResponse, error)
}

// ContextSummaryBatchResult 汇总一次有界扫描中处理的候选和失败数量。
type ContextSummaryBatchResult struct {
	Generated int
	Saved     int
	Failed    int
}

// ContextSummaryService 在单个后台循环中生成、保存并恢复分层摘要。
type ContextSummaryService struct {
	repository ContextSummaryRepository
	generator  ContextSummaryCandidateGenerator
	embedding  ContextSummaryEmbeddingGenerator
	logger     *zap.Logger
	notify     chan struct{}
}

// NewContextSummaryService 创建容量固定为一的摘要后台任务协调器。
func NewContextSummaryService(
	repo ContextSummaryRepository,
	generator ContextSummaryCandidateGenerator,
	embedding ContextSummaryEmbeddingGenerator,
	appLogger *zap.Logger,
) *ContextSummaryService {
	if appLogger == nil {
		appLogger = zap.NewNop()
	}
	return &ContextSummaryService{
		repository: repo,
		generator:  generator,
		embedding:  embedding,
		logger:     appLogger,
		notify:     make(chan struct{}, 1),
	}
}

// Notify 请求尽快扫描；满载时合并通知，不创建额外 goroutine。
func (s *ContextSummaryService) Notify() {
	if s == nil {
		return
	}
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Run 立即扫描一次，此后按成功回答通知或固定周期恢复遗漏任务。
func (s *ContextSummaryService) Run(ctx context.Context) {
	if s == nil || s.repository == nil || s.generator == nil || s.embedding == nil {
		return
	}
	ticker := time.NewTicker(contextSummaryScanInterval)
	defer ticker.Stop()
	for {
		if _, err := s.ProcessBatch(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("上下文摘要扫描失败，等待后续恢复", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.notify:
		case <-ticker.C:
		}
	}
}

// ProcessBatch 有界处理一批待生成摘要；单条失败留给下次数据库扫描重试。
func (s *ContextSummaryService) ProcessBatch(
	ctx context.Context,
) (ContextSummaryBatchResult, error) {
	if s == nil || s.repository == nil || s.generator == nil || s.embedding == nil {
		return ContextSummaryBatchResult{}, errors.New("context summary service unavailable")
	}
	result := ContextSummaryBatchResult{}
	failedScopes := make(map[repository.ContextSummaryScope]struct{})
	remainingCalls := contextSummaryMaxModelCalls
	if err := s.processPendingSegments(ctx, &result, failedScopes, &remainingCalls); err != nil {
		return result, err
	}
	if remainingCalls == 0 || ctx.Err() != nil {
		return result, nil
	}
	if err := s.processPendingOverviews(ctx, &result, failedScopes, &remainingCalls); err != nil {
		return result, err
	}
	return result, nil
}

func (s *ContextSummaryService) processPendingSegments(
	ctx context.Context,
	result *ContextSummaryBatchResult,
	failedScopes map[repository.ContextSummaryScope]struct{},
	remainingCalls *int,
) error {
	options := contextSummaryScanOptions()
	afterType := ""
	afterID := ""
	for pageNumber := 0; pageNumber < contextSummaryScanLimit && ctx.Err() == nil; pageNumber++ {
		options.AfterScopeType = afterType
		options.AfterScopeID = afterID
		page, err := s.repository.ListPendingSegmentWork(ctx, options)
		if err != nil {
			return fmt.Errorf("list pending summary segments: %w", err)
		}
		cursorType, cursorID := afterType, afterID
		for index := 0; index < len(page.Items); {
			work := page.Items[index]
			groupEnd := index + 1
			if work.RebuildGroupID != "" {
				for groupEnd < len(page.Items) &&
					page.Items[groupEnd].RebuildGroupID == work.RebuildGroupID {
					groupEnd++
				}
				if groupEnd-index != work.RebuildPartCount {
					failedScopes[work.Scope] = struct{}{}
					s.logItemFailure("resegmentation group is incomplete", work.Scope)
					index = groupEnd
					continue
				}
			}
			group := page.Items[index:groupEnd]
			if len(group) > *remainingCalls {
				return nil
			}
			*remainingCalls -= len(group)
			var processErr error
			generated := 0
			if work.RebuildGroupID != "" {
				generated, processErr = s.processSegmentRebuildGroup(ctx, group)
				if processErr == nil {
					result.Saved += generated
				}
			} else {
				var wasGenerated bool
				wasGenerated, processErr = s.processSegment(ctx, work)
				if wasGenerated {
					generated = 1
				}
				if processErr == nil {
					result.Saved++
				}
			}
			result.Generated += generated
			if processErr != nil {
				result.Failed++
				failedScopes[work.Scope] = struct{}{}
				s.logItemFailure("segment summary generation or save failed", work.Scope)
			}
			index = groupEnd
		}
		if len(page.Items) > 0 {
			last := page.Items[len(page.Items)-1].Scope
			cursorType = last.ScopeType
			if last.ScopeType == model.ContextSummaryScopeMain {
				cursorID = last.ConversationID
			} else {
				cursorID = last.SideThreadID
			}
		} else {
			cursorType = page.NextScopeType
			cursorID = page.NextScopeID
		}
		if !page.HasMore || *remainingCalls == 0 {
			return nil
		}
		if cursorType == afterType && cursorID == afterID {
			return nil
		}
		afterType, afterID = cursorType, cursorID
	}
	return nil
}

func (s *ContextSummaryService) processSegment(
	ctx context.Context,
	work repository.ContextSummarySegmentWork,
) (bool, error) {
	candidate, err := s.generateSegmentCandidate(ctx, work)
	if err != nil {
		return false, err
	}
	if len(work.Sources) > 1 && candidate.SourceTokenCount > contextSummarySegmentMaxTokens {
		return true, repository.ErrContextSummarySegmentLimit
	}
	input, err := s.contextSummarySegmentWriteInput(ctx, work.Scope, candidate)
	if err != nil {
		return true, err
	}
	_, err = s.repository.SaveSegment(ctx, input)
	return true, err
}

func (s *ContextSummaryService) processSegmentRebuildGroup(
	ctx context.Context,
	works []repository.ContextSummarySegmentWork,
) (int, error) {
	inputs := make([]repository.ContextSummaryWriteInput, 0, len(works))
	for _, work := range works {
		candidate, err := s.generateSegmentCandidate(ctx, work)
		if err != nil {
			return len(inputs), err
		}
		if len(work.Sources) > 1 && candidate.SourceTokenCount > contextSummarySegmentMaxTokens {
			return len(inputs) + 1, repository.ErrContextSummarySegmentLimit
		}
		input, err := s.contextSummarySegmentWriteInput(ctx, work.Scope, candidate)
		if err != nil {
			return len(inputs) + 1, err
		}
		inputs = append(inputs, input)
	}
	_, err := s.repository.SaveSegments(
		ctx,
		works[0].RebuildGroupID,
		works[0].RebuildPartCount,
		inputs,
	)
	if err == nil {
		return len(inputs), nil
	}
	return len(inputs), err
}

func (s *ContextSummaryService) generateSegmentCandidate(
	ctx context.Context,
	work repository.ContextSummarySegmentWork,
) (*agentruntime.ContextSummaryCandidate, error) {
	request := agentruntime.ContextSummaryCandidateRequest{
		ScopeType:       work.Scope.ScopeType,
		SummaryType:     model.ContextSummaryTypeSegment,
		StartPosition:   work.StartPosition,
		EndPosition:     work.EndPosition,
		CoverageVersion: work.CoverageVersion,
		SourceTurns:     make([]agentruntime.ContextSummarySourceTurn, 0, len(work.Sources)),
		SegmentSummaries: make(
			[]agentruntime.ContextSummarySegmentSource,
			0,
		),
	}
	for _, source := range work.Sources {
		request.SourceTurns = append(request.SourceTurns, agentruntime.ContextSummarySourceTurn{
			Position:         source.Position,
			UserContent:      source.UserContent,
			AssistantContent: source.AssistantContent,
			TokenUpperBound:  source.TokenUpperBound,
		})
	}
	callContext, cancel := context.WithTimeout(ctx, contextSummaryRequestTimeout)
	defer cancel()
	candidate, err := s.generator.Generate(callContext, request)
	if err != nil {
		return nil, fmt.Errorf("generate context segment candidate: %w", err)
	}
	if candidate == nil {
		return nil, agentruntime.ErrContextSummaryRuntimeInvalidResponse
	}
	return candidate, nil
}

func (s *ContextSummaryService) processPendingOverviews(
	ctx context.Context,
	result *ContextSummaryBatchResult,
	failedScopes map[repository.ContextSummaryScope]struct{},
	remainingCalls *int,
) error {
	options := contextSummaryScanOptions()
	afterType := ""
	afterID := ""
	for pageNumber := 0; pageNumber < contextSummaryScanLimit && ctx.Err() == nil; pageNumber++ {
		options.AfterScopeType = afterType
		options.AfterScopeID = afterID
		page, err := s.repository.ListOverviewRebuildCandidates(ctx, options)
		if err != nil {
			return fmt.Errorf("list pending summary overviews: %w", err)
		}
		for _, work := range page.Items {
			if _, failed := failedScopes[work.Scope]; failed {
				continue
			}
			if *remainingCalls == 0 {
				return nil
			}
			*remainingCalls -= 1
			generated, err := s.processOverview(ctx, work)
			if generated {
				result.Generated++
			}
			if err != nil {
				result.Failed++
				failedScopes[work.Scope] = struct{}{}
				s.logItemFailure("overview summary generation or save failed", work.Scope)
				continue
			}
			result.Saved++
		}
		if !page.HasMore || *remainingCalls == 0 {
			return nil
		}
		if page.NextScopeType == afterType && page.NextScopeID == afterID {
			return nil
		}
		afterType, afterID = page.NextScopeType, page.NextScopeID
	}
	return nil
}

func (s *ContextSummaryService) processOverview(
	ctx context.Context,
	work repository.ContextSummaryOverviewWork,
) (bool, error) {
	previous, err := s.repository.GetOverview(ctx, work.Scope)
	if errors.Is(err, repository.ErrContextSummaryNotFound) {
		previous = nil
	} else if err != nil {
		return false, err
	}
	startPosition := int64(1)
	segmentStart := int64(0)
	if previous != nil && !work.Rebuild {
		startPosition = previous.StartPosition
		segmentStart = previous.EndPosition
	}
	segments, err := s.repository.ListSegments(ctx, work.Scope, segmentStart, work.EndPosition)
	if err != nil {
		return false, err
	}
	if len(segments) == 0 {
		return false, repository.ErrContextSummaryRangeInvalid
	}
	coveredEnd := int64(0)
	coverageVersion := int64(0)
	request := agentruntime.ContextSummaryCandidateRequest{
		ScopeType:        work.Scope.ScopeType,
		SummaryType:      model.ContextSummaryTypeOverview,
		StartPosition:    startPosition,
		CoverageVersion:  work.CoverageVersion,
		SourceTurns:      make([]agentruntime.ContextSummarySourceTurn, 0),
		SegmentSummaries: make([]agentruntime.ContextSummarySegmentSource, 0, len(segments)),
		Rebuild:          work.Rebuild || previous == nil,
	}
	if previous != nil && !request.Rebuild {
		request.PreviousOverview = previous.Content
		if previous.CoverageVersion > coverageVersion {
			coverageVersion = previous.CoverageVersion
		}
	}
	for _, segment := range segments {
		if segment.EndPosition > work.EndPosition {
			continue
		}
		request.SegmentSummaries = append(request.SegmentSummaries, agentruntime.ContextSummarySegmentSource{
			StartPosition:     segment.StartPosition,
			EndPosition:       segment.EndPosition,
			Content:           segment.Content,
			SummaryTokenCount: segment.SummaryTokenCount,
		})
		if segment.EndPosition > coveredEnd {
			coveredEnd = segment.EndPosition
		}
		if segment.CoverageVersion > coverageVersion {
			coverageVersion = segment.CoverageVersion
		}
	}
	if len(request.SegmentSummaries) == 0 || coveredEnd < 1 || coverageVersion < 1 {
		return false, repository.ErrContextSummaryRangeInvalid
	}
	request.EndPosition = coveredEnd
	request.CoverageVersion = coverageVersion
	callContext, cancel := context.WithTimeout(ctx, contextSummaryRequestTimeout)
	defer cancel()
	candidate, err := s.generator.Generate(callContext, request)
	if err != nil {
		return false, fmt.Errorf("generate context overview candidate: %w", err)
	}
	if candidate == nil {
		return false, agentruntime.ErrContextSummaryRuntimeInvalidResponse
	}
	_, err = s.repository.SaveOverview(ctx, repository.ContextSummaryWriteInput{
		Scope:                   work.Scope,
		StartPosition:           candidate.StartPosition,
		EndPosition:             candidate.EndPosition,
		Content:                 candidate.Content,
		SourceTokenCount:        candidate.SourceTokenCount,
		SummaryTokenCount:       candidate.SummaryTokenCount,
		CoverageVersion:         candidate.CoverageVersion,
		ExpectedVersion:         work.ExpectedVersion,
		ExpectedCoverageVersion: work.ExpectedCoverageVersion,
	})
	return true, err
}

func contextSummaryWriteInput(
	scope repository.ContextSummaryScope,
	candidate *agentruntime.ContextSummaryCandidate,
) repository.ContextSummaryWriteInput {
	return repository.ContextSummaryWriteInput{
		Scope:             scope,
		StartPosition:     candidate.StartPosition,
		EndPosition:       candidate.EndPosition,
		Content:           candidate.Content,
		SourceTokenCount:  candidate.SourceTokenCount,
		SummaryTokenCount: candidate.SummaryTokenCount,
		CoverageVersion:   candidate.CoverageVersion,
	}
}

func (s *ContextSummaryService) contextSummarySegmentWriteInput(
	ctx context.Context,
	scope repository.ContextSummaryScope,
	candidate *agentruntime.ContextSummaryCandidate,
) (repository.ContextSummaryWriteInput, error) {
	callContext, cancel := context.WithTimeout(ctx, contextSummaryRequestTimeout)
	defer cancel()
	response, err := s.embedding.EmbedDocuments(
		callContext,
		agentruntime.MemoryEmbeddingRequest{Texts: []string{candidate.Content}},
	)
	if err != nil {
		return repository.ContextSummaryWriteInput{}, fmt.Errorf(
			"generate context segment embedding: %w",
			err,
		)
	}
	if response == nil || response.Model != contextSummaryEmbeddingModel ||
		response.Version != contextSummaryEmbeddingVersion ||
		response.Dimensions != contextSummaryEmbeddingSize || len(response.Vectors) != 1 {
		return repository.ContextSummaryWriteInput{}, agentruntime.ErrMemoryRuntimeInvalidResponse
	}
	vector, err := contextSummaryVector(response.Vectors[0])
	if err != nil {
		return repository.ContextSummaryWriteInput{}, err
	}
	modelName := response.Model
	modelVersion := response.Version
	input := contextSummaryWriteInput(scope, candidate)
	input.Embedding = vector
	input.EmbeddingModel = &modelName
	input.EmbeddingVersion = &modelVersion
	return input, nil
}

func contextSummaryVector(values []float64) ([]float32, error) {
	if len(values) != contextSummaryEmbeddingSize {
		return nil, agentruntime.ErrMemoryRuntimeInvalidResponse
	}
	vector := make([]float32, len(values))
	for index, value := range values {
		converted := float32(value)
		if math.IsNaN(value) || math.IsInf(value, 0) || math.IsInf(float64(converted), 0) {
			return nil, agentruntime.ErrMemoryRuntimeInvalidResponse
		}
		vector[index] = converted
	}
	return vector, nil
}

func contextSummaryScanOptions() repository.ContextSummaryScanOptions {
	return repository.ContextSummaryScanOptions{
		MainCheckEveryTurns:       contextSummaryMainCheckEvery,
		SideCheckEveryTurns:       contextSummarySideCheckEvery,
		SegmentMaxTurns:           contextSummarySegmentMaxTurns,
		SegmentSourceMaxTokens:    contextSummarySegmentMaxTokens,
		OverviewRebuildEveryTurns: contextSummaryOverviewEvery,
		Limit:                     contextSummaryScanLimit,
	}
}

func (s *ContextSummaryService) logItemFailure(message string, scope repository.ContextSummaryScope) {
	s.logger.Warn(
		message,
		zap.String("scope_type", scope.ScopeType),
		zap.String("error", "retry_scheduled"),
	)
}

type contextSummaryAgentRunRepository struct {
	AgentRunStreamRepository
	notify func()
}

// GetNextMainRecentContextSnapshot 保留被装饰仓储的主线缓存预热能力。
func (r contextSummaryAgentRunRepository) GetNextMainRecentContextSnapshot(
	ctx context.Context,
	userID string,
	conversationID string,
	limit int,
) (*repository.MainRecentContextSnapshot, error) {
	reader, ok := r.AgentRunStreamRepository.(interface {
		GetNextMainRecentContextSnapshot(
			context.Context,
			string,
			string,
			int,
		) (*repository.MainRecentContextSnapshot, error)
	})
	if !ok {
		return nil, fmt.Errorf(
			"context summary repository does not support main recent snapshot",
		)
	}
	return reader.GetNextMainRecentContextSnapshot(
		ctx,
		userID,
		conversationID,
		limit,
	)
}

func (r contextSummaryAgentRunRepository) Complete(
	ctx context.Context,
	input repository.CompleteAgentRunInput,
) (*model.AgentRun, error) {
	run, err := r.AgentRunStreamRepository.Complete(ctx, input)
	if err == nil && run != nil && run.Status == model.AgentRunStatusCompleted && r.notify != nil {
		r.notify()
	}
	return run, err
}

type contextSummarySideInteractionRepository struct {
	SideInteractionStreamRepository
	notify func()
}

// GetNextSideRecentContextSnapshot 保留被装饰仓储的旁路缓存预热能力。
func (r contextSummarySideInteractionRepository) GetNextSideRecentContextSnapshot(
	ctx context.Context,
	userID string,
	sideThreadID string,
	limit int,
) (*repository.SideRecentContextSnapshot, error) {
	reader, ok := r.SideInteractionStreamRepository.(interface {
		GetNextSideRecentContextSnapshot(
			context.Context,
			string,
			string,
			int,
		) (*repository.SideRecentContextSnapshot, error)
	})
	if !ok {
		return nil, fmt.Errorf(
			"context summary repository does not support side recent snapshot",
		)
	}
	return reader.GetNextSideRecentContextSnapshot(
		ctx,
		userID,
		sideThreadID,
		limit,
	)
}

func (r contextSummarySideInteractionRepository) CompleteSideInteraction(
	ctx context.Context,
	input repository.CompleteSideInteractionInput,
) (*repository.SideInteractionRun, error) {
	run, err := r.SideInteractionStreamRepository.CompleteSideInteraction(ctx, input)
	if err == nil && run != nil && run.LatestRun != nil &&
		run.LatestRun.Status == model.AgentRunStatusCompleted && r.notify != nil {
		r.notify()
	}
	return run, err
}

// WithContextSummaryNotifications 在主回答成功持久化后非阻塞触发摘要扫描。
func WithContextSummaryNotifications(
	repo AgentRunStreamRepository,
	contextSummary *ContextSummaryService,
) AgentRunStreamRepository {
	if contextSummary == nil {
		return repo
	}
	return contextSummaryAgentRunRepository{AgentRunStreamRepository: repo, notify: contextSummary.Notify}
}

// WithSideContextSummaryNotifications 在旁路回答成功持久化后非阻塞触发摘要扫描。
func WithSideContextSummaryNotifications(
	repo SideInteractionStreamRepository,
	contextSummary *ContextSummaryService,
) SideInteractionStreamRepository {
	if contextSummary == nil {
		return repo
	}
	return contextSummarySideInteractionRepository{SideInteractionStreamRepository: repo, notify: contextSummary.Notify}
}
