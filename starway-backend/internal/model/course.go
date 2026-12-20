package model

import "time"

// PublishedCoursePosition 是已发布课程固定排序中的一个位置。
type PublishedCoursePosition struct {
	CreatedAt time.Time
	ID        string
}

const (
	CourseStatusDraft = "draft"

	CourseStatusPublished = "published"

	CourseStatusArchived = "archived"
)

// CourseSearchField 表示课程广场支持的列表筛选字段。
type CourseSearchField string

const (
	CourseSearchByName        CourseSearchField = "course_name"
	CourseSearchByTeacherName CourseSearchField = "teacher_name"
	CourseSearchByTeacherID   CourseSearchField = "teacher_id"
)

// TeacherNameMatch 是教师用户名搜索的匹配方式。
type TeacherNameMatch string

const (
	TeacherNameMatchExact   TeacherNameMatch = "exact"
	TeacherNameMatchPartial TeacherNameMatch = "partial"
)

type CourseSearch struct {
	Field   CourseSearchField
	Keyword string
	Match   TeacherNameMatch
}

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
