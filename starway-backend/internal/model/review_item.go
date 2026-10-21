package model

import (
	"encoding/json" // 保存评分规则原文，避免仓储层改写模型给出的结构。
	"time"          // 表示题目的创建和更新时间。
)

const (
	// ReviewItemStatusPendingGeneration 表示题目还没有生成。
	ReviewItemStatusPendingGeneration = "pending_generation"

	// ReviewItemStatusAwaitingAnswer 表示题目已经生成，等待学生作答。
	ReviewItemStatusAwaitingAnswer = "awaiting_answer"

	// ReviewItemStatusPendingEvaluation 表示学生已经正式作答，等待评价。
	ReviewItemStatusPendingEvaluation = "pending_evaluation"

	// ReviewItemStatusAwaitingSelfAssessment 表示模型结论置信度不足，
	// 等待学生自评。
	ReviewItemStatusAwaitingSelfAssessment = "awaiting_self_assessment"

	// ReviewItemStatusCompleted 表示这道题已经得出结论。
	ReviewItemStatusCompleted = "completed"

	// ReviewItemStatusRetryableFailed 表示生成或评价失败但可以显式重试。
	ReviewItemStatusRetryableFailed = "retryable_failed"

	// ReviewItemStatusFailed 表示这道题以失败结束，不再重试。
	ReviewItemStatusFailed = "failed"
)

const (
	// ReviewItemDifficultyBasic 是降低难度后的补救题。
	ReviewItemDifficultyBasic = "basic"

	// ReviewItemDifficultyMedium 是每场复习首题使用的默认难度。
	ReviewItemDifficultyMedium = "medium"

	// ReviewItemDifficultyAdvanced 是答对且置信充分后的提高难度。
	ReviewItemDifficultyAdvanced = "advanced"
)

const (
	// ReviewItemSelfAssessmentMastered 表示学生自评这道题已经掌握。
	ReviewItemSelfAssessmentMastered = "mastered"

	// ReviewItemSelfAssessmentNeedsReview 表示学生自评这道题需要再复习。
	// 取值与计划级自评使用同一套学生可见词汇。
	ReviewItemSelfAssessmentNeedsReview = "needs_review"
)

// 冻结文档第 22 节的内容上限。超限的模型输出按 review_output_invalid 处理，
// 数据库只兜底更宽的长度约束，业务上限由仓储在落库前校验。
const (
	// ReviewItemMaxQuestionLength 是题目文本的字符上限。
	ReviewItemMaxQuestionLength = 5000

	// ReviewItemMaxAnswerLength 是学生正式作答的字符上限。
	ReviewItemMaxAnswerLength = 10000

	// ReviewItemMaxFeedbackLength 是公开反馈的字符上限。
	ReviewItemMaxFeedbackLength = 10000

	// ReviewItemMaxStandardAnswerLength 是参考答案的字符上限。
	ReviewItemMaxStandardAnswerLength = 10000

	// ReviewItemMaxEvaluationReasonLength 是内部评价理由的字符上限。
	ReviewItemMaxEvaluationReasonLength = 2000
)

// ReviewItem 是一场复习里的一道题。
//
// 题目、学生答案和公开反馈保存在会话的 messages 里，这里只保存指针和生成
// 时的题目快照；StandardAnswer、GradingRules 和 EvaluationReason 是隐藏
// 字段，可以落库供评价使用，但绝不能出现在学生接口的响应里。
type ReviewItem struct {
	ID string

	ReviewSessionID string

	// Ordinal 是题号，从 1 开始，同一场复习内唯一且最多 3 题。
	Ordinal int

	Difficulty string

	Status string

	QuestionMessageID *string

	AnswerMessageID *string

	FeedbackMessageID *string

	// QuestionSnapshot 是出题时的题目快照。评价使用快照而不是重新读取
	// 消息，避免消息被改写后同一份答案得到不同结论。
	QuestionSnapshot *string

	// StandardAnswer 与 GradingRules 是隐藏的参考答案和评分规则，只用于
	// 服务端评价与审计。
	StandardAnswer *string

	GradingRules json.RawMessage

	// EvaluationResult 是这道题的结论：passed/partial/failed。
	EvaluationResult *string

	EvaluationConfidence *float64

	// EvaluationReason 是模型的内部理由，不对外公开。
	EvaluationReason *string

	// SelfAssessment 是低置信度时的学生自评。
	SelfAssessment *string

	// HintCount 是这道题累计给出的提示次数。
	HintCount int

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}

// ReviewItemStatuses 返回复习题目的合法状态取值。
func ReviewItemStatuses() []string {
	return []string{
		ReviewItemStatusPendingGeneration,
		ReviewItemStatusAwaitingAnswer,
		ReviewItemStatusPendingEvaluation,
		ReviewItemStatusAwaitingSelfAssessment,
		ReviewItemStatusCompleted,
		ReviewItemStatusRetryableFailed,
		ReviewItemStatusFailed,
	}
}

// ReviewItemDifficulties 返回复习题目难度的合法取值。
func ReviewItemDifficulties() []string {
	return []string{
		ReviewItemDifficultyBasic,
		ReviewItemDifficultyMedium,
		ReviewItemDifficultyAdvanced,
	}
}

// ReviewItemSelfAssessments 返回学生自评的合法取值。
func ReviewItemSelfAssessments() []string {
	return []string{
		ReviewItemSelfAssessmentMastered,
		ReviewItemSelfAssessmentNeedsReview,
	}
}

// ReviewItemOrdinalInRange 判断题号是否落在数据库允许的闭区间内。
func ReviewItemOrdinalInRange(ordinal int) bool {
	return ordinal >= 1 && ordinal <= ReviewSessionMaxItemCount
}
