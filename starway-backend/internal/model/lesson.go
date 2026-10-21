package model

import "time"

// Lesson 表示一门课程中的一个有序课时。
type Lesson struct {
	ID string

	CourseID string

	Title string

	Description *string

	VideoURL *string

	Position int

	DurationSeconds *int

	CreatedAt time.Time

	UpdatedAt time.Time
}
