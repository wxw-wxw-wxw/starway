package model

import "time" // 表示任务的可用时间、租约到期时间和收尾时间。

// 学习事件向量化任务的状态。任务与学习事件同事务入队，真正的向量化调用在
// 事务之外由后台处理器执行：pending 等待领取，processing 已被某个工作进程
// 租用，completed 表示向量已写回事件，skipped 表示这条事件不需要向量。
const (
	// LearningEventEmbeddingJobStatusPending 表示任务等待被领取。
	LearningEventEmbeddingJobStatusPending = "pending"

	// LearningEventEmbeddingJobStatusProcessing 表示任务已被租用。
	LearningEventEmbeddingJobStatusProcessing = "processing"

	// LearningEventEmbeddingJobStatusCompleted 表示向量已经写回学习事件。
	LearningEventEmbeddingJobStatusCompleted = "completed"

	// LearningEventEmbeddingJobStatusSkipped 表示这条事件不需要向量。
	LearningEventEmbeddingJobStatusSkipped = "skipped"
)

// LearningEventEmbeddingJob 表示一条学习事件的向量化任务。
//
// 一条学习事件最多一条任务，由 learning_event_id 上的唯一约束保证：复习结算
// 重复提交、后台处理器重复扫描都不会产生第二条任务。租约与重试次数让外部
// Embedding 服务降级、进程重启或超时之后仍能补齐向量。
type LearningEventEmbeddingJob struct {
	ID string

	// LearningEventID 是任务要向量化的学习事件，也是任务的幂等键。
	LearningEventID string

	Status string

	// AttemptCount 是已经领取过的次数，首次领取后为 1。
	AttemptCount int

	// AvailableAt 是任务最早可以被领取的时间，退避重试靠它生效。
	AvailableAt time.Time

	// LeaseToken 与 LeaseExpiresAt 是当前租约：只有持有同一令牌的工作进程
	// 可以收尾或重试，租约过期后其他进程可以安全接管。
	LeaseToken *string

	LeaseExpiresAt *time.Time

	// LastErrorCode 是最近一次失败的稳定错误码，不保存任意错误文本。
	LastErrorCode *string

	FinishedAt *time.Time

	CreatedAt time.Time

	UpdatedAt time.Time
}

// LearningEventEmbeddingJobStatuses 返回向量化任务的合法状态取值。
func LearningEventEmbeddingJobStatuses() []string {
	return []string{
		LearningEventEmbeddingJobStatusPending,
		LearningEventEmbeddingJobStatusProcessing,
		LearningEventEmbeddingJobStatusCompleted,
		LearningEventEmbeddingJobStatusSkipped,
	}
}

// LearningEventEmbeddingJobStatusTerminal 判断任务是否已经走到终态。
func LearningEventEmbeddingJobStatusTerminal(status string) bool {
	return status == LearningEventEmbeddingJobStatusCompleted ||
		status == LearningEventEmbeddingJobStatusSkipped
}
