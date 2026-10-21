package model

import "time"

const (
	EnrollmentStatusActive = "active"

	EnrollmentStatusWithdrawn = "withdrawn"
)

// CourseEnrollment 表示学生与课程之间的选课关系。
type CourseEnrollment struct {
	ID string

	CourseID string

	StudentID string

	Status string

	CreatedAt time.Time

	UpdatedAt time.Time
}

// EnrolledCourse 表示学生的选课关系及对应课程信息。
type EnrolledCourse struct {
	Enrollment CourseEnrollment

	Course Course
}
