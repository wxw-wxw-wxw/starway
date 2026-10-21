package service

import (
	"context" // 传递向量补齐任务的取消信号和每轮扫描的截止时间。
	"errors"  // 区分租约丢失、来源缺失和依赖故障。
	"fmt"     // 包装领取与收尾失败，保留原始错误链。
	"strings" // 判断事件是否还有可向量化的公开文本。
	"time"    // 表示任务租约与退避重试间隔。

	"go.uber.org/zap" // 记录不含题目、答案与画像的后台任务状态。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 调用既有向量接口并复用请求响应结构。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 使用向量化任务模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 领取任务、读取事件内容并写回向量。
)

const (
	// learningEventEmbeddingLeaseDuration 是向量任务的租约时长。
	//
	// 它必须明显长于一次向量调用（配置里的 MEMORY_EMBEDDING_TIMEOUT，默认 20 秒）：
	// 租约比调用还短，同一个任务就会被另一个实例重复领取。
	learningEventEmbeddingLeaseDuration = 5 * time.Minute

	// learningEventEmbeddingMaxErrorCodeLength 是写入任务表的错误码上限。
	learningEventEmbeddingMaxErrorCodeLength = 100
)

var (
	// ErrLearningEventEmbeddingUnavailable 表示向量补齐服务的依赖不完整。
	ErrLearningEventEmbeddingUnavailable = errors.New("learning event embedding service unavailable")

	// ErrInvalidLearningEventEmbeddingConfig 表示向量补齐服务的扫描配置非法。
	ErrInvalidLearningEventEmbeddingConfig = errors.New(
		"invalid learning event embedding configuration",
	)
)

// 向量补齐任务的单步结果。
const (
	learningEventEmbeddingOutcomeCompleted = "completed"
	learningEventEmbeddingOutcomeSkipped   = "skipped"
)

// LearningEventEmbeddingJobStore 定义复核向量任务所需的仓储操作。
//
// 领取、读取来源和收尾都要求带租约调用：租约令牌让"另一个实例已经接管"变成
// 一个可判定的结果，而不是重复写坏同一条事件。
type LearningEventEmbeddingJobStore interface {
	ClaimNext(
		ctx context.Context,
		leaseDuration time.Duration,
	) (*model.LearningEventEmbeddingJob, error)

	GetSource(
		ctx context.Context,
		learningEventID string,
	) (*repository.LearningEventEmbeddingSource, error)

	CompleteWithEmbedding(
		ctx context.Context,
		job model.LearningEventEmbeddingJob,
		embeddingValues []float32,
		embeddingModel string,
		embeddingVersion string,
	) error

	Finish(
		ctx context.Context,
		job model.LearningEventEmbeddingJob,
		skipped bool,
	) error

	Retry(
		ctx context.Context,
		job model.LearningEventEmbeddingJob,
		errorCode string,
		delay time.Duration,
	) error
}

// LearningEventEmbeddingBatchResult 汇总一次有界扫描的任务结果。
type LearningEventEmbeddingBatchResult struct {
	Claimed int

	Completed int

	Skipped int

	Retried int

	LeaseLost int
}

// LearningEventEmbeddingService 为复习结算写下的学习事件补齐向量。
//
// 复习结算在事务里只写事件和一条待向量化任务：持有事务期间调用外部向量服务会
// 把数据库连接和行锁一起拖住。向量由这个后台服务在事务之外补齐，失败只影响这条
// 事件的向量，不回滚已经成功的复习结算，也不改变任何会话、题目或计划状态。
//
// 它是幂等的：任务带租约，重复处理写回的是同一份向量；租约被接管时按"已被别的
// 实例完成"处理，不重复破坏事件。写回与收尾由仓储的单事务原语完成，服务这边
// 不再有"先写事件、再标记完成"的中间态。
type LearningEventEmbeddingService struct {
	jobs      LearningEventEmbeddingJobStore
	embedding LearningEventEmbeddingGenerator

	scanInterval time.Duration

	batchSize int

	logger *zap.Logger
}

// NewLearningEventEmbeddingService 创建复习学习事件向量补齐服务。
func NewLearningEventEmbeddingService(
	jobs LearningEventEmbeddingJobStore,
	embedding LearningEventEmbeddingGenerator,
	scanInterval time.Duration,
	batchSize int,
	appLogger *zap.Logger,
) (*LearningEventEmbeddingService, error) {
	if jobs == nil || embedding == nil {
		return nil, ErrLearningEventEmbeddingUnavailable
	}
	if scanInterval <= 0 || batchSize <= 0 {
		return nil, ErrInvalidLearningEventEmbeddingConfig
	}
	if appLogger == nil {
		appLogger = zap.NewNop()
	}

	return &LearningEventEmbeddingService{
		jobs:         jobs,
		embedding:    embedding,
		scanInterval: scanInterval,
		batchSize:    batchSize,
		logger:       appLogger,
	}, nil
}

// Run 立即执行一次有界扫描，此后按配置间隔继续补齐。
//
// 关闭时只等待当前这一批收尾，不会为了清空待办而延长进程存活：没处理完的
// 任务留在表里，租约到期后由下一个实例接管。
func (s *LearningEventEmbeddingService) Run(ctx context.Context) {
	if s == nil || s.jobs == nil || s.embedding == nil {
		return
	}

	ticker := time.NewTicker(s.scanInterval)
	defer ticker.Stop()

	for {
		if _, err := s.ProcessBatch(ctx); err != nil && ctx.Err() == nil {
			s.logger.Warn(
				"复习学习事件向量扫描失败，等待后续恢复",
				zap.Error(err),
			)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ProcessBatch 每轮最多领取 batchSize 个任务，逐个补齐向量。
//
// 单条任务失败不回滚整批：任务本身已带退避重试，继续处理后面的任务才能让本轮
// 的扫描上限被真正用满。
func (s *LearningEventEmbeddingService) ProcessBatch(
	ctx context.Context,
) (LearningEventEmbeddingBatchResult, error) {
	if s == nil || s.jobs == nil || s.embedding == nil {
		return LearningEventEmbeddingBatchResult{}, ErrLearningEventEmbeddingUnavailable
	}

	result := LearningEventEmbeddingBatchResult{}

	for index := 0; index < s.batchSize && ctx.Err() == nil; index++ {
		job, err := s.jobs.ClaimNext(ctx, learningEventEmbeddingLeaseDuration)
		if err != nil {
			return result, fmt.Errorf("claim learning event embedding job: %w", err)
		}
		if job == nil {
			break
		}

		result.Claimed++

		outcome, processErr := s.processJob(ctx, *job)
		if processErr == nil {
			switch outcome {
			case learningEventEmbeddingOutcomeCompleted:
				result.Completed++
			case learningEventEmbeddingOutcomeSkipped:
				result.Skipped++
			}

			continue
		}

		if errors.Is(processErr, repository.ErrLearningEventEmbeddingJobLeaseLost) {
			result.LeaseLost++
			s.logger.Info(
				"复习学习事件向量任务租约已被接管",
				zap.String("learning_event_id", job.LearningEventID),
			)

			continue
		}

		if retryErr := s.scheduleRetry(ctx, *job, processErr); retryErr != nil {
			if errors.Is(retryErr, repository.ErrLearningEventEmbeddingJobLeaseLost) {
				result.LeaseLost++

				continue
			}

			return result, fmt.Errorf(
				"schedule learning event embedding retry: %w",
				retryErr,
			)
		}

		result.Retried++
		s.logger.Warn(
			"复习学习事件向量任务失败，等待退避重试",
			zap.String("learning_event_id", job.LearningEventID),
			zap.String("error_code", learningEventEmbeddingErrorCode(processErr)),
			zap.Int("attempt_count", job.AttemptCount),
		)
	}

	return result, nil
}

// processJob 处理一个已领取的任务，返回单步结果。
func (s *LearningEventEmbeddingService) processJob(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
) (string, error) {
	source, err := s.jobs.GetSource(ctx, job.LearningEventID)
	if errors.Is(err, repository.ErrLearningEventEmbeddingSourceNotFound) {
		// 事件已经不存在：任务没有可向量化的对象。这是终态而不是故障，
		// 重试只会让它反复占住每轮的扫描上限。
		if finishErr := s.jobs.Finish(ctx, job, true); finishErr != nil {
			return "", finishErr
		}

		return learningEventEmbeddingOutcomeSkipped, nil
	}
	if err != nil {
		return "", learningEventJobError{code: "source_unavailable", cause: err}
	}

	text := learningEventEmbeddingSourceText(*source)
	if text == "" {
		// 没有公开文本的事件不需要向量：跳过同样记终态。
		if finishErr := s.jobs.Finish(ctx, job, true); finishErr != nil {
			return "", finishErr
		}

		return learningEventEmbeddingOutcomeSkipped, nil
	}

	embeddings, err := s.embedding.EmbedDocuments(
		ctx,
		agentruntime.MemoryEmbeddingRequest{Texts: []string{text}},
	)
	if err != nil {
		return "", learningEventJobError{code: "embedding_failed", cause: err}
	}
	if embeddings == nil ||
		embeddings.Model != "text-embedding-v4" ||
		embeddings.Version != learningEventEmbeddingModelVersion ||
		embeddings.Dimensions != 1024 ||
		len(embeddings.Vectors) != 1 {
		return "", learningEventJobError{
			code:  "embedding_invalid",
			cause: ErrLearningEventCandidateInvalid,
		}
	}

	vector, err := learningEventVector(embeddings.Vectors[0])
	if err != nil {
		return "", learningEventJobError{code: "embedding_invalid", cause: err}
	}

	// 写向量与标记完成是仓储里的同一个事务：租约核对、事件写入与任务收尾一起成功
	// 或一起回滚。拆成两步会留下窗口——租约过期的旧持有者能在新持有者写完之后用
	// 旧结果覆盖它，而它随后失败的 Finish 撤不回已经发生的写入。
	//
	// 外部向量调用已经在上一步完成，不进入这个事务。
	if err := s.jobs.CompleteWithEmbedding(
		ctx,
		job,
		vector,
		embeddings.Model,
		embeddings.Version,
	); err != nil {
		// 租约丢失要原样返回：ProcessBatch 靠它把"已被接管"与"写入失败"分开，
		// 前者不安排重试。
		if errors.Is(err, repository.ErrLearningEventEmbeddingJobLeaseLost) {
			return "", err
		}

		return "", learningEventJobError{code: "write_failed", cause: err}
	}

	return learningEventEmbeddingOutcomeCompleted, nil
}

// scheduleRetry 释放租约并按已领取次数安排退避重试。
func (s *LearningEventEmbeddingService) scheduleRetry(
	ctx context.Context,
	job model.LearningEventEmbeddingJob,
	processErr error,
) error {
	return s.jobs.Retry(
		ctx,
		job,
		learningEventEmbeddingErrorCode(processErr),
		learningEventRetryDelay(job.AttemptCount),
	)
}

// learningEventEmbeddingSourceText 拼出待向量化的公开文本。
//
// 只使用学科、学段、知识点、证据方向和摘要：学生原始答案、对话正文、隐藏的
// 评价理由和 prompt 都不进入向量输入。摘要为空时返回空串，调用方按跳过处理。
func learningEventEmbeddingSourceText(
	source repository.LearningEventEmbeddingSource,
) string {
	summary := strings.TrimSpace(source.Summary)
	if summary == "" {
		return ""
	}

	var parts []string
	if source.Subject != nil {
		parts = append(parts, "学科："+*source.Subject)
	}
	if source.EducationStage != nil {
		parts = append(parts, "学段："+*source.EducationStage)
	}
	parts = append(
		parts,
		"知识点："+source.KnowledgePointLabel,
		"证据："+source.EvidenceDirection,
		summary,
	)

	return strings.Join(parts, "\n")
}

// learningEventEmbeddingErrorCode 取稳定错误码，不把任意错误文本写进任务表。
func learningEventEmbeddingErrorCode(processErr error) string {
	code := "embedding_failed"

	var jobErr learningEventJobError
	if errors.As(processErr, &jobErr) && jobErr.code != "" {
		code = jobErr.code
	}
	if len(code) > learningEventEmbeddingMaxErrorCodeLength {
		return code[:learningEventEmbeddingMaxErrorCodeLength]
	}

	return code
}
