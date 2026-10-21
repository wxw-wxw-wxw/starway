package model

import "time" // 表示旁路线程和旁路问答的创建、更新、关闭及删除时间。

// SideThread 表示围绕一条主回答展开的持久化旁路讨论窗口。
type SideThread struct {
	ID string

	ConversationID string

	AnchorMessageID string

	NextTurnNumber int64

	SummaryContent *string

	SummaryThroughTurnNumber int64

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time

	ClosedAt *time.Time

	DeletedAt *time.Time
}

// SideInteraction 表示旁路线程中的一轮用户提问和 AI 回答。
type SideInteraction struct {
	ID string

	SideThreadID string

	TurnNumber int64

	QuestionContent string

	AnswerContent string

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}
