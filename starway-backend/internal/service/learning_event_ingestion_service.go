package service

import (
	"context"      // 管理后台提取、模型调用和写入的生命周期。
	"errors"       // 区分来源已删除与可重试失败。
	"fmt"          // 构造有界向量文本。
	"math"         // 避免向量转为 float32 时溢出。
	"strings"      // 校验模型候选字段。
	"time"         // 控制扫描、模型请求、租约和重试间隔。
	"unicode/utf8" // 按 Unicode 字符数限制候选字段。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 调用 Runtime 提取候选并生成向量。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 构造 Go 唯一写入的学习事件。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 扫描可恢复任务并幂等保存事件。
	"go.uber.org/zap"                                      // 记录不包含问答正文的后台任务状态。
)

const (
	learningEventIngestionScanInterval   = 15 * time.Second
	learningEventIngestionRequestTimeout = 2 * time.Minute
	learningEventIngestionLeaseDuration  = 5 * time.Minute
	learningEventIngestionScanLimit      = 100
	learningEventIngestionBatchLimit     = 5
	learningEventIngestionMaxRetryDelay  = 15 * time.Minute
	learningEventEmbeddingModelVersion   = "g7-v1"
)

var (
	// ErrLearningEventCandidateInvalid 表示模型候选不满足 Go 业务边界。
	ErrLearningEventCandidateInvalid = errors.New("learning event candidate is invalid")
)

// LearningEventExtractionTaskStore 定义持久提取任务所需的仓储操作。
type LearningEventExtractionTaskStore interface {
	EnqueueCompletedRuns(
		ctx context.Context,
		limit int,
	) (int64, error)
	ClaimNext(
		ctx context.Context,
		leaseDuration time.Duration,
	) (*repository.LearningEventExtractionJob, error)
	GetSource(
		ctx context.Context,
		runID string,
	) (*repository.LearningEventExtractionSource, error)
	Finish(
		ctx context.Context,
		job repository.LearningEventExtractionJob,
		skipped bool,
	) error
	Retry(
		ctx context.Context,
		job repository.LearningEventExtractionJob,
		errorCode string,
		delay time.Duration,
	) error
}

// LearningEventCandidateGenerator 由 Python Runtime 根据已持久问答生成候选。
type LearningEventCandidateGenerator interface {
	Extract(
		ctx context.Context,
		input agentruntime.LearningEventExtractionRequest,
	) (*agentruntime.LearningEventExtractionResponse, error)
}

// LearningEventEmbeddingGenerator 为学习事件候选生成固定版本的文档向量。
type LearningEventEmbeddingGenerator interface {
	EmbedDocuments(
		ctx context.Context,
		input agentruntime.MemoryEmbeddingRequest,
	) (*agentruntime.MemoryEmbeddingResponse, error)
}

// LearningEventCandidateStore 是提取服务唯一使用的业务事件写入接口。
type LearningEventCandidateStore interface {
	Create(
		ctx context.Context,
		event model.LearningEvent,
	) (*model.LearningEvent, bool, error)
}

// LearningEventIngestionBatchResult 汇总一次有界扫描的入队和任务结果。
type LearningEventIngestionBatchResult struct {
	Enqueued  int64
	Completed int
	Skipped   int
	Failed    int
}

// ReviewPlanTightener 定义用新学习事件收紧复习计划的能力。
//
// 复习计划服务实现它：是否可信、要不要收紧都由那一侧判断，提取服务只负责
// 在真实写入路径上把事件交出去。
type ReviewPlanTightener interface {
	TightenForNegativeEvent(
		ctx context.Context,
		event model.LearningEvent,
	) error
}

// LearningEventReviewDependencies 汇总可选的复习计划收紧依赖。
//
// 不传依赖时提取流程照常写入事件，只是不收紧任何计划；装配在任务 8 完成。
type LearningEventReviewDependencies struct {
	Tightener ReviewPlanTightener
}

// LearningEventIngestionService 后台抽取成功问答并幂等写入学习事件。
type LearningEventIngestionService struct {
	tasks     LearningEventExtractionTaskStore
	generator LearningEventCandidateGenerator
	embedding LearningEventEmbeddingGenerator
	events    LearningEventCandidateStore
	reviews   ReviewPlanTightener
	logger    *zap.Logger
}

// NewLearningEventIngestionService 创建具备数据库恢复能力的后台提取服务。
func NewLearningEventIngestionService(
	tasks LearningEventExtractionTaskStore,
	generator LearningEventCandidateGenerator,
	embedding LearningEventEmbeddingGenerator,
	events LearningEventCandidateStore,
	appLogger *zap.Logger,
	reviewDependencies ...LearningEventReviewDependencies,
) *LearningEventIngestionService {
	if appLogger == nil {
		appLogger = zap.NewNop()
	}
	service := &LearningEventIngestionService{
		tasks:     tasks,
		generator: generator,
		embedding: embedding,
		events:    events,
		logger:    appLogger,
	}
	if len(reviewDependencies) > 0 {
		service.reviews = reviewDependencies[0].Tightener
	}

	return service
}

// Run 立即执行一次有界扫描，此后定期恢复未完成的成功运行。
func (s *LearningEventIngestionService) Run(ctx context.Context) {
	if s == nil || s.tasks == nil || s.generator == nil || s.embedding == nil || s.events == nil {
		return
	}
	ticker := time.NewTicker(learningEventIngestionScanInterval)
	defer ticker.Stop()
	for {
		if _, err := s.ProcessBatch(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn("学习事件提取扫描失败，等待后续恢复", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ProcessBatch 每轮最多发现 100 个新来源并处理 5 个任务。
func (s *LearningEventIngestionService) ProcessBatch(
	ctx context.Context,
) (LearningEventIngestionBatchResult, error) {
	if s == nil || s.tasks == nil || s.generator == nil || s.embedding == nil || s.events == nil {
		return LearningEventIngestionBatchResult{}, errors.New("learning event ingestion service unavailable")
	}
	result := LearningEventIngestionBatchResult{}
	var err error
	result.Enqueued, err = s.tasks.EnqueueCompletedRuns(ctx, learningEventIngestionScanLimit)
	if err != nil {
		return result, fmt.Errorf("enqueue completed learning sources: %w", err)
	}
	for index := 0; index < learningEventIngestionBatchLimit && ctx.Err() == nil; index++ {
		job, claimErr := s.tasks.ClaimNext(ctx, learningEventIngestionLeaseDuration)
		if claimErr != nil {
			return result, fmt.Errorf("claim learning event extraction job: %w", claimErr)
		}
		if job == nil {
			break
		}
		outcome, processErr := s.processJob(ctx, *job)
		if processErr == nil {
			switch outcome {
			case "completed":
				result.Completed++
			case "skipped":
				result.Skipped++
			}
			continue
		}
		result.Failed++
		if retryErr := s.scheduleRetry(ctx, *job, processErr); retryErr != nil {
			if errors.Is(retryErr, repository.ErrLearningEventExtractionJobLeaseLost) {
				s.logger.Info(
					"学习事件提取任务租约已被接管",
					zap.String("agent_run_id", job.AgentRunID),
				)
				continue
			}
			return result, fmt.Errorf("schedule learning event extraction retry: %w", retryErr)
		}
		s.logger.Warn(
			"学习事件提取失败，已安排数据库重试",
			zap.String("agent_run_id", job.AgentRunID),
			zap.Error(processErr),
		)
	}
	return result, nil
}

func (s *LearningEventIngestionService) processJob(
	ctx context.Context,
	job repository.LearningEventExtractionJob,
) (string, error) {
	source, err := s.tasks.GetSource(ctx, job.AgentRunID)
	if errors.Is(err, repository.ErrLearningEventExtractionSourceNotFound) {
		if finishErr := s.tasks.Finish(ctx, job, true); finishErr != nil {
			return "", finishErr
		}
		return "skipped", nil
	}
	if err != nil {
		return "", err
	}
	request := learningEventExtractionRequest(*source)
	requestContext, cancel := context.WithTimeout(ctx, learningEventIngestionRequestTimeout)
	defer cancel()
	candidates, err := s.generator.Extract(requestContext, request)
	if err != nil {
		return "", learningEventJobError{code: "extraction_failed", cause: err}
	}
	if err := validateLearningEventExtractionResult(request, candidates); err != nil {
		return "", learningEventJobError{code: "extraction_invalid", cause: err}
	}
	if len(candidates.Candidates) == 0 {
		if err := s.tasks.Finish(ctx, job, false); err != nil {
			return "", err
		}
		return "completed", nil
	}
	if err := s.persistCandidates(requestContext, *source, candidates.Candidates); err != nil {
		return "", err
	}
	if err := s.tasks.Finish(ctx, job, false); err != nil {
		return "", err
	}
	return "completed", nil
}

func (s *LearningEventIngestionService) persistCandidates(
	ctx context.Context,
	source repository.LearningEventExtractionSource,
	candidates []agentruntime.LearningEventCandidate,
) error {
	texts := make([]string, len(candidates))
	for index, candidate := range candidates {
		texts[index] = learningEventEmbeddingText(source, candidate)
	}
	embeddings, err := s.embedding.EmbedDocuments(
		ctx,
		agentruntime.MemoryEmbeddingRequest{Texts: texts},
	)
	if err != nil {
		return learningEventJobError{code: "embedding_failed", cause: err}
	}
	if embeddings == nil ||
		embeddings.Model != "text-embedding-v4" ||
		embeddings.Version != learningEventEmbeddingModelVersion ||
		embeddings.Dimensions != 1024 ||
		len(embeddings.Vectors) != len(candidates) {
		return learningEventJobError{
			code:  "embedding_invalid",
			cause: ErrLearningEventCandidateInvalid,
		}
	}
	for index, candidate := range candidates {
		vector, vectorErr := learningEventVector(embeddings.Vectors[index])
		if vectorErr != nil {
			return learningEventJobError{code: "embedding_invalid", cause: vectorErr}
		}
		modelName := embeddings.Model
		modelVersion := embeddings.Version
		event := model.LearningEvent{
			UserID:              source.UserID,
			Subject:             source.Subject,
			EducationStage:      source.EducationStage,
			KnowledgePointKey:   candidate.KnowledgePointKey,
			KnowledgePointLabel: candidate.KnowledgePointLabel,
			EventType:           "learning_signal",
			EvidenceDirection:   candidate.EvidenceDirection,
			EvidenceStrength:    candidate.EvidenceStrength,
			Confidence:          candidate.Confidence,
			Summary:             candidate.Summary,
			SourceType:          source.SourceType,
			SourceID:            source.SourceID,
			ConversationID:      learningEventStringPointer(source.ConversationID),
			SourceAgentRunID:    learningEventStringPointer(source.AgentRunID),
			Status:              model.LearningEventStatusActive,
			OccurredAt:          source.OccurredAt,
			Embedding:           vector,
			EmbeddingModel:      &modelName,
			EmbeddingVersion:    &modelVersion,
		}
		stored, _, err := s.events.Create(ctx, event)
		if err != nil {
			return learningEventJobError{code: "write_failed", cause: err}
		}
		if err := s.tightenReviewPlan(ctx, stored); err != nil {
			return learningEventJobError{code: "review_tighten_failed", cause: err}
		}
	}
	return nil
}

// tightenReviewPlan 把新写入的学习事件交给复习计划服务判断是否收紧计划。
//
// 事件这时已经提交：收紧失败返回可重试错误，重试会命中事件的幂等键（不会
// 重复写事件），而收紧本身按最新触发事件去重，所以重试只会补做没成功的那一
// 步。幂等重放的事件也要再交一次，否则「事件写成功、收紧失败」的任务永远补
// 不上收紧。
func (s *LearningEventIngestionService) tightenReviewPlan(
	ctx context.Context,
	event *model.LearningEvent,
) error {
	if s == nil || s.reviews == nil || event == nil {
		return nil
	}

	return s.reviews.TightenForNegativeEvent(ctx, *event)
}

func (s *LearningEventIngestionService) scheduleRetry(
	ctx context.Context,
	job repository.LearningEventExtractionJob,
	processErr error,
) error {
	code := "processing_failed"
	var jobError learningEventJobError
	if errors.As(processErr, &jobError) {
		code = jobError.code
	}
	retryContext := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		retryContext, cancel = context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
	}
	return s.tasks.Retry(
		retryContext,
		job,
		code,
		learningEventRetryDelay(job.AttemptCount),
	)
}

type learningEventJobError struct {
	code  string
	cause error
}

func (e learningEventJobError) Error() string {
	return e.code + ": " + e.cause.Error()
}

func (e learningEventJobError) Unwrap() error {
	return e.cause
}

func learningEventExtractionRequest(
	source repository.LearningEventExtractionSource,
) agentruntime.LearningEventExtractionRequest {
	return agentruntime.LearningEventExtractionRequest{
		Source: agentruntime.LearningEventExtractionSource{
			UserID:         source.UserID,
			ConversationID: source.ConversationID,
			AgentRunID:     source.AgentRunID,
			SourceType:     source.SourceType,
			SourceID:       source.SourceID,
		},
		Subject:        source.Subject,
		EducationStage: source.EducationStage,
		Question:       source.Question,
		Answer:         source.Answer,
		AnchorQuestion: source.AnchorQuestion,
		AnchorAnswer:   source.AnchorAnswer,
	}
}

func validateLearningEventExtractionResult(
	request agentruntime.LearningEventExtractionRequest,
	response *agentruntime.LearningEventExtractionResponse,
) error {
	if response == nil || response.Source != request.Source || len(response.Candidates) > 5 {
		return ErrLearningEventCandidateInvalid
	}
	seenKeys := make(map[string]struct{}, len(response.Candidates))
	for _, candidate := range response.Candidates {
		if !validLearningEventCandidateText(candidate.KnowledgePointKey, 200) ||
			!validLearningEventCandidateText(candidate.KnowledgePointLabel, 200) ||
			!validLearningEventCandidateText(candidate.Summary, 2_000) ||
			(candidate.EvidenceDirection != model.LearningEventEvidenceDirectionPositive &&
				candidate.EvidenceDirection != model.LearningEventEvidenceDirectionNeutral &&
				candidate.EvidenceDirection != model.LearningEventEvidenceDirectionNegative) ||
			(candidate.EvidenceStrength != model.LearningEventEvidenceStrengthLow &&
				candidate.EvidenceStrength != model.LearningEventEvidenceStrengthMedium &&
				candidate.EvidenceStrength != model.LearningEventEvidenceStrengthHigh) ||
			math.IsNaN(candidate.Confidence) || math.IsInf(candidate.Confidence, 0) ||
			candidate.Confidence < 0 || candidate.Confidence > 1 {
			return ErrLearningEventCandidateInvalid
		}
		if _, exists := seenKeys[candidate.KnowledgePointKey]; exists {
			return ErrLearningEventCandidateInvalid
		}
		seenKeys[candidate.KnowledgePointKey] = struct{}{}
	}
	return nil
}

func learningEventEmbeddingText(
	source repository.LearningEventExtractionSource,
	candidate agentruntime.LearningEventCandidate,
) string {
	var parts []string
	if source.Subject != nil {
		parts = append(parts, "学科："+*source.Subject)
	}
	if source.EducationStage != nil {
		parts = append(parts, "学段："+*source.EducationStage)
	}
	parts = append(
		parts,
		"知识点："+candidate.KnowledgePointLabel,
		"证据："+candidate.EvidenceDirection,
		candidate.Summary,
	)
	return strings.Join(parts, "\n")
}

func learningEventVector(values []float64) ([]float32, error) {
	if len(values) != 1024 {
		return nil, ErrLearningEventCandidateInvalid
	}
	vector := make([]float32, len(values))
	for index, value := range values {
		converted := float32(value)
		if math.IsNaN(value) || math.IsInf(value, 0) || math.IsInf(float64(converted), 0) {
			return nil, ErrLearningEventCandidateInvalid
		}
		vector[index] = converted
	}
	return vector, nil
}

func validLearningEventCandidateText(value string, maxLength int) bool {
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= maxLength
}

func learningEventStringPointer(value string) *string {
	return &value
}

func learningEventRetryDelay(attemptCount int) time.Duration {
	delay := 10 * time.Second
	for attempt := 1; attempt < attemptCount && delay < learningEventIngestionMaxRetryDelay; attempt++ {
		delay *= 2
	}
	if delay > learningEventIngestionMaxRetryDelay {
		return learningEventIngestionMaxRetryDelay
	}
	return delay
}
