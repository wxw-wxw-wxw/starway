package model

import "time"

// ReviewPlan 是一名学生对一个知识点的复习安排。
//
// 同一 user_id 与 knowledge_point_id 最多存在一条未软删除的计划，由数据库
// 的部分唯一索引保证；暂停的计划仍占用这个位置，软删除后重新加入同一知识
// 点时创建新计划，不复用旧计划。
type ReviewPlan struct {
	ID string

	UserID string

	KnowledgePointID string

	// Stage 是固定复习周期中的阶段，取值 0（S0，需要巩固）到 4（S4，长期稳定）。
	Stage int

	// Status 为 active 时计划参与到期查询与提醒，paused 只是不再主动提醒，
	// 阶段与 NextReviewAt 原样保留。
	Status string

	// NextReviewAt 是周期推进算出的下一次复习时间，只有一次成功结算才会改写它。
	NextReviewAt time.Time

	// SnoozedUntil 是延后提醒的截止时间。延后只写这一列，不修改阶段和
	// NextReviewAt，因此到期判断要同时看两个时间。
	SnoozedUntil *time.Time

	// LastReviewedAt 是最近一次成功结算的服务器时间。
	LastReviewedAt *time.Time

	// CreatedFromLearningEventID 是创建计划时的评估事件，
	// LatestTriggerLearningEventID 是最近一次触发计划调整的事件。事件只是
	// 可追溯证据：事件被删除后这两列为空，计划本身继续有效。
	CreatedFromLearningEventID *string

	LatestTriggerLearningEventID *string

	Version int

	CreatedAt time.Time

	UpdatedAt time.Time

	// DeletedAt 非空表示计划已软删除，此后可以重新创建同一知识点的计划。
	DeletedAt *time.Time
}

const (
	// ReviewPlanStatusActive 表示计划参与到期查询与提醒。
	ReviewPlanStatusActive = "active"

	// ReviewPlanStatusPaused 表示计划被学生暂停：不再提醒，但仍占用
	// 同一用户与知识点的唯一计划位置。
	ReviewPlanStatusPaused = "paused"
)

// 固定复习周期阶段，对应冻结文档第 11 节的 S0～S4。阶段如何推进、间隔取
// 多少天由业务层在事务里实现，模型只固定取值域。
const (
	// ReviewPlanStageNeedsConsolidation 是 S0：需要巩固。
	ReviewPlanStageNeedsConsolidation = 0

	// ReviewPlanStageInitialMastery 是 S1：初步掌握。
	ReviewPlanStageInitialMastery = 1

	// ReviewPlanStageShortTermStable 是 S2：短期稳定。
	ReviewPlanStageShortTermStable = 2

	// ReviewPlanStageMidTermStable 是 S3：中期稳定。
	ReviewPlanStageMidTermStable = 3

	// ReviewPlanStageLongTermStable 是 S4：长期稳定。
	ReviewPlanStageLongTermStable = 4
)

const (
	// ReviewPlanStageMin 与 ReviewPlanStageMax 是阶段的合法闭区间。
	ReviewPlanStageMin = ReviewPlanStageNeedsConsolidation
	ReviewPlanStageMax = ReviewPlanStageLongTermStable
)

// ReviewPlanStatuses 返回复习计划的合法状态取值。
func ReviewPlanStatuses() []string {
	return []string{
		ReviewPlanStatusActive,
		ReviewPlanStatusPaused,
	}
}

// ReviewPlanStageInRange 判断阶段是否落在数据库允许的闭区间内。
func ReviewPlanStageInRange(stage int) bool {
	return stage >= ReviewPlanStageMin && stage <= ReviewPlanStageMax
}

// 学生自评的两种明确判断，对应冻结文档第 17 节的 decision 取值。
const (
	// ReviewDecisionMastered 表示学生自评「已经掌握」。
	ReviewDecisionMastered = "mastered"

	// ReviewDecisionNeedsReview 表示学生自评「需要复习」。
	ReviewDecisionNeedsReview = "needs_review"
)

// 一次复习的三种结果，对应冻结文档第 16 节的自适应 1～3 题规则。
const (
	// ReviewOutcomePassed 表示通过。
	ReviewOutcomePassed = "passed"

	// ReviewOutcomePartial 表示部分掌握。
	ReviewOutcomePartial = "partial"

	// ReviewOutcomeFailed 表示失败。
	ReviewOutcomeFailed = "failed"
)

// 固定复习周期的间隔，时间计算一律从服务端时钟出发。
const (
	// ReviewPlanIntervalNeedsReview 是需要复习以及失败后的补测间隔：1 天。
	ReviewPlanIntervalNeedsReview = 24 * time.Hour

	// ReviewPlanIntervalMastered 是已经掌握后的验证间隔：7 天。
	ReviewPlanIntervalMastered = 7 * 24 * time.Hour

	// ReviewPlanIntervalPartial 是部分掌握后的补测间隔：3 天。
	ReviewPlanIntervalPartial = 3 * 24 * time.Hour
)

// reviewPassedStages 与 reviewPassedIntervals 是「通过」的固定推进矩阵：
// S0→S1 +7 天、S1→S2 +21 天、S2→S3 +60 天、S3→S4 +120 天、S4 保持 +120 天。
var reviewPassedStages = [5]int{1, 2, 3, 4, 4}

var reviewPassedIntervals = [5]time.Duration{
	7 * 24 * time.Hour,
	21 * 24 * time.Hour,
	60 * 24 * time.Hour,
	120 * 24 * time.Hour,
	120 * 24 * time.Hour,
}

// ReviewPlanDecisions 返回学生自评的合法取值。
func ReviewPlanDecisions() []string {
	return []string{
		ReviewDecisionMastered,
		ReviewDecisionNeedsReview,
	}
}

// NextReviewSchedule 按冻结文档第 11 节的固定矩阵，计算一次复习结果之后的
// 阶段和间隔。
//
// 通过：S0→S1 +7 天、S1→S2 +21 天、S2→S3 +60 天、S3→S4 +120 天、S4 保持
// S4 再 +120 天；部分掌握：S0 保持 S0 +1 天，S1～S4 保持原阶段 +3 天；失败：
// 任意阶段回到 S0 并 +1 天。阶段或结果越界时 ok 为 false，调用方不得据此
// 写入计划。
func NextReviewSchedule(
	stage int,
	outcome string,
) (int, time.Duration, bool) {
	if !ReviewPlanStageInRange(stage) {
		return 0, 0, false
	}

	switch outcome {
	case ReviewOutcomePassed:
		return reviewPassedStages[stage], reviewPassedIntervals[stage], true

	case ReviewOutcomePartial:
		if stage == ReviewPlanStageNeedsConsolidation {
			return ReviewPlanStageNeedsConsolidation,
				ReviewPlanIntervalNeedsReview,
				true
		}
		return stage, ReviewPlanIntervalPartial, true

	case ReviewOutcomeFailed:
		return ReviewPlanStageNeedsConsolidation,
			ReviewPlanIntervalNeedsReview,
			true

	default:
		return 0, 0, false
	}
}

// NextReviewDecisionSchedule 计算学生自评之后的阶段与间隔。
//
// 需要复习：回到 S0 并 1 天后补测；已经掌握：只有 S0 能进入 S1，S1～S4 不
// 提高阶段，统一在 7 天内验证。没有计划时按 stage 为 S0 计算，因此「已经
// 掌握」首次自评会直接落在 S1 +7 天。判断或阶段越界时 ok 为 false。
func NextReviewDecisionSchedule(
	stage int,
	decision string,
) (int, time.Duration, bool) {
	if !ReviewPlanStageInRange(stage) {
		return 0, 0, false
	}

	switch decision {
	case ReviewDecisionNeedsReview:
		return ReviewPlanStageNeedsConsolidation,
			ReviewPlanIntervalNeedsReview,
			true

	case ReviewDecisionMastered:
		if stage == ReviewPlanStageNeedsConsolidation {
			return ReviewPlanStageInitialMastery,
				ReviewPlanIntervalMastered,
				true
		}
		return stage, ReviewPlanIntervalMastered, true

	default:
		return 0, 0, false
	}
}
