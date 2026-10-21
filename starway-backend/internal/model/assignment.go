package model

import "time"

const (
	AssignmentStatusDraft = "draft" // 草稿

	AssignmentStatusPublished = "published" // 已发布

	AssignmentStatusClosed = "closed" // 已关闭
)

// Assignment 表示课程中的一份作业。
type Assignment struct {
	ID string

	CourseID string

	CreatorID string

	Title string

	Description *string

	Status string

	DueAt *time.Time

	// MaxScore 使用精确十进制字符串，例如 "100.00"。
	// nil 表示未设置满分。
	MaxScore *string

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}
