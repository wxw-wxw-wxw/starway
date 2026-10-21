package model

import "time" // 表示复习会话的开始、结束、创建、更新及软删除时间。

const (
	// ReviewSessionStatusPending 表示会话已创建，还没有发起出题运行。
	ReviewSessionStatusPending = "pending"

	// ReviewSessionStatusGenerating 表示正在生成题目。
	ReviewSessionStatusGenerating = "generating"

	// ReviewSessionStatusAwaitingAnswer 表示题目已经生成，等待学生作答。
	ReviewSessionStatusAwaitingAnswer = "awaiting_answer"

	// ReviewSessionStatusEvaluating 表示正在评价学生答案。
	ReviewSessionStatusEvaluating = "evaluating"

	// ReviewSessionStatusAwaitingSelfAssessment 表示模型结论置信度不足，
	// 等待学生自评。
	ReviewSessionStatusAwaitingSelfAssessment = "awaiting_self_assessment"

	// ReviewSessionStatusRetryableFailed 表示本次运行失败但可以显式重试，
	// 不是终态：必须重试或取消之后才能开始另一场复习。
	ReviewSessionStatusRetryableFailed = "retryable_failed"

	// ReviewSessionStatusCompleted 表示复习已经结算并算出结论。
	ReviewSessionStatusCompleted = "completed"

	// ReviewSessionStatusFailed 表示复习以失败结束（结算失败或无法继续）。
	ReviewSessionStatusFailed = "failed"

	// ReviewSessionStatusCancelled 表示学生主动取消。
	ReviewSessionStatusCancelled = "cancelled"
)

// 冻结文档第 11 节与第 24 节的整场结论。阶段怎么推进由业务层按结论与开始
// 阶段决定，模型只固定取值域。
const (
	// ReviewSessionResultPassed 表示本次复习通过，阶段按整档周期推进。
	ReviewSessionResultPassed = "passed"

	// ReviewSessionResultPartial 表示只答对一部分：阶段原地保留，但缩短
	// 下一次复习的间隔。
	ReviewSessionResultPartial = "partial"

	// ReviewSessionResultFailed 表示本次复习没有通过，回到需要巩固的起点。
	ReviewSessionResultFailed = "failed"
)

const (
	// ReviewSessionResultSourceModel 表示结论来自模型判断。
	ReviewSessionResultSourceModel = "model"

	// ReviewSessionResultSourceSelfAssessment 表示结论来自学生自评。
	ReviewSessionResultSourceSelfAssessment = "self_assessment"
)

const (
	// ReviewSessionMinItemCount 是触发结算所需的最少题数。
	ReviewSessionMinItemCount = 1

	// ReviewSessionMaxItemCount 是冻结文档第 16 节允许的最大题数。
	ReviewSessionMaxItemCount = 3
)

// ReviewSession 是一次针对某个知识点的复习。
//
// 一场复习对应一个独立的 conversation_type=review 会话：题目、学生答案和
// 公开反馈都保存在这个会话的 messages 里，复习会话只能从复习接口访问。
// 同一学生同时最多有一场未结束的复习，由数据库的部分唯一索引保证。
type ReviewSession struct {
	ID string

	UserID string

	ReviewPlanID string

	ConversationID string

	// StartStage 是开始复习时计划的阶段，结算按它计算下一阶段。
	StartStage int

	// Status 是复习会话状态机中的位置，取值见 ReviewSessionStatus* 常量。
	Status string

	// Result 与 ResultSource 同时为空表示还没有结论；有结论时 Result 取值
	// passed/partial/failed，ResultSource 说明结论来自模型还是学生自评。
	Result *string

	ResultSource *string

	// Confidence 是模型对整场结论的置信度，低置信度会转入学生自评。
	Confidence *float64

	// ItemCount 是已经正式出过的题数，最多 ReviewSessionMaxItemCount 题。
	ItemCount int

	// FinishedAt 是结算、失败或取消的时间，未结束的会话为空。
	FinishedAt *time.Time

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time

	// DeletedAt 非空表示会话已软删除，此后不再占用"一个学生一场未结束
	// 复习"的唯一位置。
	DeletedAt *time.Time
}

// ReviewSessionStatuses 返回复习会话的合法状态取值。
func ReviewSessionStatuses() []string {
	return []string{
		ReviewSessionStatusPending,
		ReviewSessionStatusGenerating,
		ReviewSessionStatusAwaitingAnswer,
		ReviewSessionStatusEvaluating,
		ReviewSessionStatusAwaitingSelfAssessment,
		ReviewSessionStatusRetryableFailed,
		ReviewSessionStatusCompleted,
		ReviewSessionStatusFailed,
		ReviewSessionStatusCancelled,
	}
}

// ReviewSessionTerminalStatuses 返回不再占用"一个学生一场未结束复习"唯一
// 位置的终态。retryable_failed 不在其中：它必须显式重试或取消。
func ReviewSessionTerminalStatuses() []string {
	return []string{
		ReviewSessionStatusCompleted,
		ReviewSessionStatusFailed,
		ReviewSessionStatusCancelled,
	}
}

// ReviewSessionResultSources 返回复习结论来源的合法取值。
func ReviewSessionResultSources() []string {
	return []string{
		ReviewSessionResultSourceModel,
		ReviewSessionResultSourceSelfAssessment,
	}
}

// ReviewSessionItemCountInRange 判断题数是否落在数据库允许的闭区间内。
func ReviewSessionItemCountInRange(itemCount int) bool {
	return itemCount >= 0 && itemCount <= ReviewSessionMaxItemCount
}
