package model

import "time"

// 图片视觉澄清状态，与迁移中 image_clarifications.status 的取值一一对应。
const (
	// ImageClarificationStatusPending 表示等待学生回答。
	ImageClarificationStatusPending = "pending"

	// ImageClarificationStatusResolved 表示学生已回答并继续运行。
	ImageClarificationStatusResolved = "resolved"

	// ImageClarificationStatusAbandoned 表示已终止且不再继续。
	ImageClarificationStatusAbandoned = "abandoned"
)

// ImageClarification 表示一次图片视觉澄清问答的持久化事实。
//
// 只表示已经发生的事实，不含状态迁移方法：首版同一会话最多一条待处理，
// 同一个来源消息最多一条澄清，因此不会对同一原问题无限追问。
type ImageClarification struct {
	ID string

	ConversationID string

	SourceMessageID string

	// SourceRunID 是触发澄清的运行；运行被删除后为空。
	SourceRunID *string

	QuestionContent string

	// AnswerContent 为空表示尚未回答。
	AnswerContent *string

	Status string

	// AnswerRequestID 与 ContinuationRequestID 非空时分别唯一，支持幂等处理。
	AnswerRequestID *string

	ContinuationRequestID *string

	// ResolvedAt 是终止时间，resolved 与 abandoned 都写在这里。
	ResolvedAt *time.Time

	CreatedAt time.Time

	UpdatedAt time.Time

	Version int
}
