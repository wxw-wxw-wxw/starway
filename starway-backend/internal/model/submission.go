package model

import "time" // 表示提交、评分和成绩发布时间。

const (
	SubmissionAttemptStatusSubmitted = "submitted" // 已提交，等待评分。

	SubmissionAttemptStatusGraded = "graded" // 已评分。
)

// AssignmentSubmission 表示学生对一份作业的逻辑提交。
type AssignmentSubmission struct {
	ID string

	AssignmentID string

	StudentID string

	LatestAttemptNumber int

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}

// AssignmentSubmissionAttempt 表示逻辑提交中的一次不可变提交内容。
// 评分字段可以更新，但提交正文和提交编号不允许被覆盖。
type AssignmentSubmissionAttempt struct {
	ID string

	SubmissionID string

	AttemptNumber int

	Content *string

	Status string

	SubmittedAt time.Time

	// Score 使用精确十进制字符串，例如 "85.50"。
	Score *string

	Feedback *string

	GradedBy *string

	GradedAt *time.Time

	GradePublishedAt *time.Time

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}

// AssignmentSubmissionRequest 表示一次客户端提交请求的幂等记录。
// 指纹是 32 字节的内容摘要，只用于比较同一请求编号下的内容是否一致。
type AssignmentSubmissionRequest struct {
	RequestID string

	// RequestFingerprint 是调用方计算好的 32 字节内容指纹。
	RequestFingerprint []byte

	AttemptID string

	CreatedAt time.Time
}

// SubmissionAttachment 表示一次提交关联的附件元数据。
// 文件字节保存在对象存储中，不保存在数据库模型中。
type SubmissionAttachment struct {
	ID string

	AttemptID string

	OriginalFilename string

	ObjectKey string

	ContentType string

	SizeBytes int64

	SHA256 string

	CreatedAt time.Time
}
