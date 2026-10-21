package model

import "time"

const (
	CourseStatusDraft = "draft"

	CourseStatusPublished = "published"

	CourseStatusArchived = "archived"
)

// Course 表示 Starway 系统中的课程实体。
type Course struct {
	ID string

	TeacherID string

	Title string

	Description *string

	Status string

	Capacity *int

	CreatedAt time.Time

	UpdatedAt time.Time
}
