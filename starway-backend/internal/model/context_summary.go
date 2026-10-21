package model

import "time" // 表示上下文摘要的创建和更新时间。

const (
	ContextSummaryScopeMain = "main"
	ContextSummaryScopeSide = "side"

	ContextSummaryTypeOverview = "overview"
	ContextSummaryTypeSegment  = "segment"
)

// ContextSummary 表示主会话或旁路线程中的总览摘要或分段摘要。
type ContextSummary struct {
	ID string

	ScopeType string

	ConversationID *string

	SideThreadID *string

	SummaryType string

	// Position 使用作用域内成功问答轮次编号；主线与旁路各自独立递增。
	StartPosition int64

	EndPosition int64

	Content string

	SourceTokenCount int

	SummaryTokenCount int

	Embedding []float32

	EmbeddingModel *string

	EmbeddingVersion *string

	// CoverageVersion 标记生成摘要时读取的来源覆盖快照版本。
	CoverageVersion int64

	// Version 是该摘要记录用于乐观锁更新的版本。
	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}
