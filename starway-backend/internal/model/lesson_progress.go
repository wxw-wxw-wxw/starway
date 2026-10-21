package model

import "time"

// LessonProgress 表示一名学生在一个课时中的学习进度。
type LessonProgress struct {
	ID string

	LessonID string

	StudentID string

	ProgressSeconds int

	CompletedAt *time.Time

	CreatedAt time.Time

	UpdatedAt time.Time
}
