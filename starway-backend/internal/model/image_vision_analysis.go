package model

import (
	"encoding/json"
	"time"
)

// 视觉分析结果状态，与迁移中 message_vision_analyses.status 的取值一一对应。
const (
	// VisionAnalysisStatusSufficient 表示图片与问题信息足够，可以继续答题。
	VisionAnalysisStatusSufficient = "sufficient"

	// VisionAnalysisStatusNeedsClarification 表示需要向学生追问。
	VisionAnalysisStatusNeedsClarification = "needs_clarification"

	// VisionAnalysisStatusNeedsReupload 表示图片不可用，需要学生重新上传。
	VisionAnalysisStatusNeedsReupload = "needs_reupload"
)

// MessageVisionAnalysis 表示一条用户消息的视觉分析结果，字段与迁移一一对应。
//
// 结果按“消息 + 源指纹”复用：同一条原消息重试时读取既有行，不重复生成；
// 原图对象过期删除后分析仍然保留，因此来源运行被删除时只置空指针。
type MessageVisionAnalysis struct {
	ID string

	MessageID string

	// AgentRunID 是产生该分析的运行；运行被删除后为空。
	AgentRunID *string

	// SourceFingerprint 是“文字问题 + 有序图片”的原始 32 字节源指纹。
	SourceFingerprint []byte

	Status string

	// ModelName、PromptVersion、SchemaVersion 都是有界非空版本字段。
	ModelName string

	PromptVersion string

	SchemaVersion string

	// Repaired 表示这次结构化分析是否经过一次格式修复。它与三个版本字段
	// 一样是“结果从哪里来”的来源事实：不参与复用兼容判定，但必须原样保留，
	// 既不能合并进 analysis_json，也不能用日志代替。
	Repaired bool

	// AnalysisJSON 保存已经过校验但仍保持 JSON 原文的分析结果。
	AnalysisJSON json.RawMessage

	// CompactProjection 是有界非空精简投影，不保存临时地址、Base64
	// 或模型原始推理链。
	CompactProjection string

	CreatedAt time.Time

	UpdatedAt time.Time

	Version int
}
