package model

import "time" // 表示会话固定内容及偏离提醒的创建和更新时间。

// ConversationPin 表示用户在一个会话中固定的完整 AI 回答。
type ConversationPin struct {
	ID string

	ConversationID string

	MessageID string

	MessageVersion int

	Version int

	DriftCount int

	LastDriftNoticeAt *time.Time

	CreatedAt time.Time

	UpdatedAt time.Time
}
