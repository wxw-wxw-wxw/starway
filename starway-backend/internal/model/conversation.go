package model

import "time" // 表示会话、消息和智能体运行的创建、更新及状态时间。

const (
	MessageRoleUser = "user"

	MessageRoleAssistant = "assistant"

	MessageStatusPending = "pending"

	MessageStatusCompleted = "completed"

	MessageStatusFailed = "failed"

	AgentRunStatusPending = "pending"

	AgentRunStatusRunning = "running"

	AgentRunStatusCompleted = "completed"

	AgentRunStatusFailed = "failed"

	AgentRunStatusCancelled = "cancelled"

	AgentRunModeMain = "main"

	AgentRunModeSide = "side"

	// AgentRunModeReviewGenerate 表示一次为复习会话生成题目的运行。
	AgentRunModeReviewGenerate = "review_generate"

	// AgentRunModeReviewEvaluate 表示一次评价复习作答的运行。
	AgentRunModeReviewEvaluate = "review_evaluate"

	AgentRunMemorySearchModeOff = "off"

	AgentRunMemorySearchModeAuto = "auto"

	AgentRunMemorySearchModeForce = "force"

	ConversationTypeMain = "main"

	ConversationTypeReview = "review"
)

// Conversation 表示一个用户与 AI 的学习会话。
type Conversation struct {
	ID string

	UserID string

	Title *string

	Subject *string

	EducationStage *string

	// ConversationType 区分普通主线会话和复习会话：普通会话列表、详情、
	// 消息、删除、提问和 Pin 只处理 main，复习会话只能从复习接口访问。
	ConversationType string

	NextMessageSequence int64

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time

	DeletedAt *time.Time
}

// Message 表示学习会话中的一条用户消息或 AI 消息。
type Message struct {
	ID string

	ConversationID string

	SequenceNumber int64

	Role string

	Content string

	Status string

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}

// AgentRun 表示一次从用户消息到 AI 回复的生成过程。
type AgentRun struct {
	ID string

	ConversationID string

	UserMessageID *string

	AssistantMessageID *string

	Mode string

	MemorySearchMode string

	SideInteractionID *string

	// ReviewSessionID 和 ReviewItemID 是复习运行的权威关联：复习模式不复用
	// 主线的消息外键，UserMessageID 和 AssistantMessageID 必须为空，题目、
	// 学生答案和公开反馈由 review_items 指向对应消息。
	ReviewSessionID *string

	ReviewItemID *string

	RetryOfRunID *string

	// HasRetry 是读取时从子运行存在性计算的事实，不是新增数据库列。
	HasRetry bool

	RequestID string

	Status string

	StartedAt *time.Time

	FinishedAt *time.Time

	ErrorCode *string

	ErrorMessage *string

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time

	// 任务 11–14 的双路径元数据：旧运行与旁路/复习运行在这些字段上为 nil
	// （"未知/未适用"），读取方不得把 nil 当成零值或任何通过事实。
	AnswerMode *string

	ExecutionPath *string

	UpgradedFromSimple *bool

	ResultKind *string

	CheckStrength *string

	TerminationReason *string

	AuthoritativeMessageID *string

	SourceRunID *string

	SolverTurnsStarted *int

	ModelRequestsStarted *int

	ToolCallsStarted *int

	VerificationTurnsStarted *int

	RevisionCount *int

	ChargedTokens *int64

	UsageEstimated *bool

	ConfigVersion *string

	PromptVersion *string

	SchemaVersion *string

	ProtocolVersion *string
}

// AgentRunModeIsReview 判断一次运行是否属于复习模式（生成题目或评价作答）。
func AgentRunModeIsReview(mode string) bool {
	return mode == AgentRunModeReviewGenerate ||
		mode == AgentRunModeReviewEvaluate
}
