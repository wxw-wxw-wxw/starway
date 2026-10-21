package model

import "time" // 表示用户学习画像的创建和更新时间。

const (
	LearningProfileDetailLevelConcise = "concise"

	LearningProfileDetailLevelStandard = "standard"

	LearningProfileDetailLevelDetailed = "detailed"

	LearningProfileGuidanceModeHintFirst = "hint_first"

	LearningProfileGuidanceModeDirect = "direct"
)

// LearningProfile 表示用户明确设置的个性化学习偏好。
type LearningProfile struct {
	UserID string

	EducationStage *string

	GradeLevel *string

	PrimarySubject *string

	LearningGoal *string

	DetailLevel string

	GuidanceMode string

	PreferExamples bool

	PreferFormulas bool

	PreferVisuals bool

	ProactiveCorrection bool

	ReviewReminders bool

	PersonalizationEnabled bool

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time
}
