package model

import "time" // 表示学习事件发生、解决、创建和更新的时间。

const (
	LearningEventStatusActive = "active"

	LearningEventStatusResolvedByUser = "resolved_by_user"

	LearningEventStatusHidden = "hidden"

	LearningEventStatusDisputed = "disputed"

	LearningEventStatusSuperseded = "superseded"

	LearningEventEvidenceDirectionPositive = "positive"

	LearningEventEvidenceDirectionNeutral = "neutral"

	LearningEventEvidenceDirectionNegative = "negative"

	LearningEventEvidenceStrengthLow = "low"

	LearningEventEvidenceStrengthMedium = "medium"

	LearningEventEvidenceStrengthHigh = "high"

	LearningEventSourceMain = "main"

	LearningEventSourceSide = "side"

	LearningEventSourceUserAction = "user_action"

	LearningEventSourceReview = "review"

	LearningEventSourceAssignmentSubmission = "assignment_submission"

	LearningEventSourceTeacherFeedback = "teacher_feedback"

	LearningEventSourceCourseProgress = "course_progress"

	LearningEventSourcePractice = "practice"
)

// LearningEvent 表示带有证据来源且可供个性化检索的学习记录。
type LearningEvent struct {
	ID string

	UserID string

	Subject *string

	EducationStage *string

	KnowledgePointKey string

	KnowledgePointLabel string

	// KnowledgePointID 是知识点目录中的规范编号，与事件同事务写入。
	// 旧事件可能为空，此时只能依靠上面两个文本快照。
	KnowledgePointID *string

	EventType string

	EvidenceDirection string

	EvidenceStrength string

	Confidence float64

	Summary string

	SourceType string

	SourceID string

	ConversationID *string

	SourceAgentRunID *string

	Status string

	OccurredAt time.Time

	ResolvedAt *time.Time

	Version int

	Embedding []float32

	EmbeddingModel *string

	EmbeddingVersion *string

	CreatedAt time.Time

	UpdatedAt time.Time
}
