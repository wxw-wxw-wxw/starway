package service

import (
	"context" // 传递复习自评请求的取消信号和超时。
	"errors"  // 定义复习自评的输入错误。
	"math"    // 校验事件版本落在安全整数范围内。
	"strings" // 清理事件编号与知识点编号。
	"time"    // 通过可注入时钟推进固定复习周期。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用复习周期矩阵与自评取值。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用聚合事务仓储并复用稳定错误。
)

const (
	// ReviewPlanTrustedNegativeMinConfidence 是可信负向事件的最低置信度。
	//
	// 第一版阈值取项目已有的检索置信度阈值 0.7：提取提示词规定「一次普通
	// 提问只能是 neutral、low」，只有明确表达困难、误解或反复混淆才允许给
	// negative。自动收紧学生的复习安排必须宁缺毋滥，所以要求最高强度、达到这
	// 个置信度，并且来源必须是主线或旁路问答。
	ReviewPlanTrustedNegativeMinConfidence = 0.7

	// ReviewPlanSnoozeInterval 是学生延后复习提醒的固定时长。
	//
	// 冻结文档第 12 节把「延后」和「关闭提醒」都定为 24 小时，复杂遗忘模型
	// 留给后续迭代，因此延后截止时间只由服务端时钟加这个固定间隔算出，客户端
	// 提供的时间一律不进入排期。
	ReviewPlanSnoozeInterval = 24 * time.Hour

	// ReviewPlanPageDefaultLimit 是复习列表未显式传 limit 时的默认页大小。
	//
	// 仓储要求 limit 落在 1～100，未传分页参数时不能把 0 透传下去。
	ReviewPlanPageDefaultLimit = 20
)

var (
	// ErrInvalidReviewDecisionEventID 表示来源学习事件编号格式无效。
	ErrInvalidReviewDecisionEventID = errors.New("invalid review decision event ID")

	// ErrInvalidReviewDecisionVersion 表示来源事件版本无效。
	ErrInvalidReviewDecisionVersion = errors.New("invalid review decision event version")

	// ErrInvalidReviewDecision 表示自评取值不是 mastered 或 needs_review。
	ErrInvalidReviewDecision = errors.New("invalid review decision value")

	// ErrInvalidReviewPlanID 表示复习计划编号格式无效。
	ErrInvalidReviewPlanID = errors.New("invalid review plan ID")

	// ErrInvalidReviewPlanVersion 表示复习计划的乐观锁版本无效。
	ErrInvalidReviewPlanVersion = errors.New("invalid review plan version")
)

// ReviewPlanUserReader 定义复习计划业务所需的用户查询能力。
type ReviewPlanUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// ReviewPlanDecisionStore 定义复习自评与事件收紧所需的聚合写能力。
//
// 接口只有领域方法：事务由仓储自己持有，业务层看不到 pgx.Tx，也就无法把
// 「先写事件、再写计划」拆成两次非原子调用。
type ReviewPlanDecisionStore interface {
	ApplyReviewDecision(
		ctx context.Context,
		input repository.ReviewDecisionInput,
	) (*repository.ReviewDecisionResult, error)

	TightenForNegativeEvent(
		ctx context.Context,
		input repository.TightenReviewPlanInput,
	) (*model.ReviewPlan, bool, error)
}

// ReviewPlanLifecycleStore 定义复习计划的读取、暂停、恢复、延后和软删除能力。
//
// 这些方法各自是一条带用户条件与版本条件的语句，不涉及跨表原子性，所以和
// 聚合写能力分开声明：业务层即使拿着这个接口，也没有把「先写事件、再写计划」
// 拆成两次非原子调用的入口。
type ReviewPlanLifecycleStore interface {
	ListByUser(
		ctx context.Context,
		userID string,
		filter repository.ReviewPlanListFilter,
	) (*repository.ReviewPlanListPage, error)

	ListDue(
		ctx context.Context,
		userID string,
		filter repository.ReviewPlanDueFilter,
	) (*repository.ReviewPlanListPage, error)

	GetByID(
		ctx context.Context,
		userID string,
		planID string,
	) (*model.ReviewPlan, error)

	Pause(
		ctx context.Context,
		userID string,
		planID string,
		expectedVersion int,
	) (*model.ReviewPlan, error)

	Resume(
		ctx context.Context,
		userID string,
		planID string,
		expectedVersion int,
	) (*model.ReviewPlan, error)

	Snooze(
		ctx context.Context,
		userID string,
		planID string,
		until time.Time,
		expectedVersion int,
	) (*model.ReviewPlan, error)

	SoftDelete(
		ctx context.Context,
		userID string,
		planID string,
		expectedVersion int,
	) error
}

// ReviewPlanStore 汇总复习计划服务需要的全部数据访问能力。
//
// 生产环境的 *repository.ReviewPlanRepository 同时满足两侧能力；拆开声明是
// 为了让「谁能改事务」这件事留在类型上，而不是只靠注释约束。
type ReviewPlanStore interface {
	ReviewPlanDecisionStore

	ReviewPlanLifecycleStore
}

// ReviewPlanService 负责学生自评到固定复习周期的业务规则。
type ReviewPlanService struct {
	users ReviewPlanUserReader

	plans ReviewPlanDecisionStore

	lifecycle ReviewPlanLifecycleStore

	now func() time.Time
}

// NewReviewPlanService 创建复习计划业务服务。
func NewReviewPlanService(
	userReader ReviewPlanUserReader,
	reviewPlans ReviewPlanStore,
) *ReviewPlanService {
	return &ReviewPlanService{
		users:     userReader,
		plans:     reviewPlans,
		lifecycle: reviewPlans,
		now:       time.Now,
	}
}

// DecideReviewInput 表示学生对一条学习事件做出的自评。
type DecideReviewInput struct {
	// Decision 只允许 mastered（已经掌握）或 needs_review（需要复习）。
	Decision string

	// EventVersion 是学生看到的事件版本，用来挡住过期页面的判断。
	EventVersion int
}

// DecideReview 记录学生对一条学习事件的自评，并按固定周期创建或重写计划。
//
// 已经有计划时：需要复习重置 S0；已经掌握只允许 S0 进入 S1，更高阶段不直接
// 提升。暂停计划只记录判断，不自动恢复。排期时间全部来自服务端时钟，客户端
// 只能提供判断和它看到的事件版本。
func (s *ReviewPlanService) DecideReview(
	ctx context.Context,
	userID string,
	eventID string,
	input DecideReviewInput,
) (*repository.ReviewDecisionResult, error) {
	if !isValidConversationID(eventID) {
		return nil, ErrInvalidReviewDecisionEventID
	}
	if input.EventVersion < 1 || input.EventVersion > math.MaxInt32 {
		return nil, ErrInvalidReviewDecisionVersion
	}
	if !isValidReviewPlanDecision(input.Decision) {
		return nil, ErrInvalidReviewDecision
	}

	user, err := s.getActiveReviewPlanStudent(ctx, userID)
	if err != nil {
		return nil, err
	}

	return s.plans.ApplyReviewDecision(
		ctx,
		repository.ReviewDecisionInput{
			UserID:               user.ID,
			SourceEventID:        eventID,
			Decision:             input.Decision,
			ExpectedEventVersion: input.EventVersion,
			Now:                  s.reviewPlanNow(),
		},
	)
}

// TightenForNegativeEvent 让一条新写入的学习事件按需收紧同知识点的复习计划。
//
// 只有可信负向事件才自动收紧：方向为 negative、强度为 high、置信度达到阈值、
// 来源是主线或旁路问答、且事件处于 active。复习汇总事件、学生自评事件和低
// 强度或低置信度的候选都直接返回，不产生任何写入。
func (s *ReviewPlanService) TightenForNegativeEvent(
	ctx context.Context,
	event model.LearningEvent,
) error {
	if s == nil || s.plans == nil {
		return nil
	}
	if !isTrustedNegativeLearningEvent(event) {
		return nil
	}
	if event.KnowledgePointID == nil ||
		strings.TrimSpace(*event.KnowledgePointID) == "" {
		// 事件还没有规范编号时无法定位计划：这类历史事件在学生自评时会补
		// 解析，但不该在后台悄悄改写任何排期。
		return nil
	}

	_, _, err := s.plans.TightenForNegativeEvent(
		ctx,
		repository.TightenReviewPlanInput{
			UserID:           event.UserID,
			KnowledgePointID: *event.KnowledgePointID,
			TriggerEventID:   event.ID,
			Now:              s.reviewPlanNow(),
		},
	)

	return err
}

// ListReviewPlansInput 表示当前学生复习计划列表的筛选与分页条件。
type ListReviewPlansInput struct {
	// Status 为空表示不按状态过滤；paused 计划仍然属于有效计划。
	Status *string

	Limit int

	Offset int
}

// ListDueReviewPlansInput 表示到期复习计划列表的分页条件。
//
// 这里没有参考时间字段：到期判断只用服务端时钟，客户端无法提前或推迟它。
type ListDueReviewPlansInput struct {
	Limit int

	Offset int
}

// ListReviewPlans 返回当前学生未软删除的复习计划。
func (s *ReviewPlanService) ListReviewPlans(
	ctx context.Context,
	userID string,
	input ListReviewPlansInput,
) (*repository.ReviewPlanListPage, error) {
	store, err := s.getActiveReviewPlanLifecycle(ctx, userID)
	if err != nil {
		return nil, err
	}
	limit, offset, err := normalizeReviewPlanPagination(input.Limit, input.Offset)
	if err != nil {
		return nil, err
	}

	return store.ListByUser(
		ctx,
		userID,
		repository.ReviewPlanListFilter{
			Status: input.Status,
			Limit:  limit,
			Offset: offset,
		},
	)
}

// ListDueReviewPlans 返回当前学生已经到期、可以开始复习的计划。
//
// 到期时间取服务端 UTC 时钟读数，客户端只能传分页参数。
func (s *ReviewPlanService) ListDueReviewPlans(
	ctx context.Context,
	userID string,
	input ListDueReviewPlansInput,
) (*repository.ReviewPlanListPage, error) {
	store, err := s.getActiveReviewPlanLifecycle(ctx, userID)
	if err != nil {
		return nil, err
	}
	limit, offset, err := normalizeReviewPlanPagination(input.Limit, input.Offset)
	if err != nil {
		return nil, err
	}

	return store.ListDue(
		ctx,
		userID,
		repository.ReviewPlanDueFilter{
			Now:    s.reviewPlanNow(),
			Limit:  limit,
			Offset: offset,
		},
	)
}

// GetReviewPlan 返回当前学生自己的计划详情。
//
// 其他学生的计划由仓储一并当作不存在处理，业务层不做额外的存在性探测，
// 避免用 404 和 403 的差别泄露别人有没有这条计划。
func (s *ReviewPlanService) GetReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
) (*model.ReviewPlan, error) {
	if !isValidReviewPlanID(planID) {
		return nil, ErrInvalidReviewPlanID
	}
	store, err := s.getActiveReviewPlanLifecycle(ctx, userID)
	if err != nil {
		return nil, err
	}

	return store.GetByID(ctx, userID, planID)
}

// PauseReviewPlan 暂停计划：不再提醒，阶段和下一次复习时间保持不变。
func (s *ReviewPlanService) PauseReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	if err := validateReviewPlanTransition(planID, expectedVersion); err != nil {
		return nil, err
	}
	store, err := s.getActiveReviewPlanLifecycle(ctx, userID)
	if err != nil {
		return nil, err
	}

	return store.Pause(ctx, userID, planID, expectedVersion)
}

// ResumeReviewPlan 恢复计划：只是回到 active，不推进阶段也不改排期。
func (s *ReviewPlanService) ResumeReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	if err := validateReviewPlanTransition(planID, expectedVersion); err != nil {
		return nil, err
	}
	store, err := s.getActiveReviewPlanLifecycle(ctx, userID)
	if err != nil {
		return nil, err
	}

	return store.Resume(ctx, userID, planID, expectedVersion)
}

// SnoozeReviewPlan 把提醒从服务端当前时间起延后固定 24 小时。
//
// 冻结文档第 12 节：延后只改 snoozed_until，不动阶段和 next_review_at。
// 截止时间由服务端时钟算出，客户端提交的任何时间都不会进入排期。
func (s *ReviewPlanService) SnoozeReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	if err := validateReviewPlanTransition(planID, expectedVersion); err != nil {
		return nil, err
	}
	store, err := s.getActiveReviewPlanLifecycle(ctx, userID)
	if err != nil {
		return nil, err
	}

	return store.Snooze(
		ctx,
		userID,
		planID,
		s.reviewPlanNow().Add(ReviewPlanSnoozeInterval),
		expectedVersion,
	)
}

// DeleteReviewPlan 软删除当前学生自己的计划。
func (s *ReviewPlanService) DeleteReviewPlan(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) error {
	if err := validateReviewPlanTransition(planID, expectedVersion); err != nil {
		return err
	}
	store, err := s.getActiveReviewPlanLifecycle(ctx, userID)
	if err != nil {
		return err
	}

	return store.SoftDelete(ctx, userID, planID, expectedVersion)
}

// getActiveReviewPlanLifecycle 校验当前用户是可用状态的学生，并返回生命周期仓储。
//
// 读取和生命周期接口同样只对学生开放：教师和其他角色按不可见处理，返回值
// 一律是 404 或 403，与学习事件接口的鉴权风格一致。
func (s *ReviewPlanService) getActiveReviewPlanLifecycle(
	ctx context.Context,
	userID string,
) (ReviewPlanLifecycleStore, error) {
	if _, err := s.getActiveReviewPlanStudent(ctx, userID); err != nil {
		return nil, err
	}
	if s.lifecycle == nil {
		return nil, ErrAIConversationForbidden
	}

	return s.lifecycle, nil
}

// validateReviewPlanTransition 校验生命周期操作的计划编号与乐观锁版本。
func validateReviewPlanTransition(planID string, expectedVersion int) error {
	if !isValidReviewPlanID(planID) {
		return ErrInvalidReviewPlanID
	}
	if expectedVersion < 1 || expectedVersion > math.MaxInt32 {
		return ErrInvalidReviewPlanVersion
	}

	return nil
}

// normalizeReviewPlanPagination 规范化复习列表分页参数。
//
// 未传 limit 时补默认页大小，越界则直接拒绝：仓储的下限是 1，把 0 透传下去
// 只会得到一个分页错误，不如在业务层给出明确默认值。
func normalizeReviewPlanPagination(limit int, offset int) (int, int, error) {
	if limit == 0 {
		limit = ReviewPlanPageDefaultLimit
	}
	if limit < 1 || limit > repository.ReviewPlanPageMaxLimit || offset < 0 {
		return 0, 0, repository.ErrReviewPlanInvalidPagination
	}

	return limit, offset, nil
}

// isValidReviewPlanID 复用 UUID 格式校验，统一复习对象的编号边界。
func isValidReviewPlanID(value string) bool {
	return isValidConversationID(value)
}

// getActiveReviewPlanStudent 校验当前用户是可用状态的学生。
//
// 复习计划是学生自己的学习安排，教师和其他角色一律按不可见处理，与任务 8
// 对公开接口的要求一致。
func (s *ReviewPlanService) getActiveReviewPlanStudent(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	if s == nil || s.users == nil || s.plans == nil {
		return nil, ErrAIConversationForbidden
	}
	user, err := s.users.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, repository.ErrUserNotFound
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent {
		return nil, ErrAIConversationForbidden
	}
	return user, nil
}

// reviewPlanNow 返回 UTC 时钟读数。
//
// 统一转 UTC 只改变显示位置、不改变时刻：排期只由服务端时间决定，服务器
// 本地时区不能影响存进数据库的时间点。
func (s *ReviewPlanService) reviewPlanNow() time.Time {
	now := time.Now
	if s.now != nil {
		now = s.now
	}

	return now().UTC()
}

// isTrustedNegativeLearningEvent 判断一条事件是否足以自动收紧复习计划。
func isTrustedNegativeLearningEvent(event model.LearningEvent) bool {
	if event.EvidenceDirection != model.LearningEventEvidenceDirectionNegative {
		return false
	}
	if event.EvidenceStrength != model.LearningEventEvidenceStrengthHigh {
		return false
	}
	if event.Confidence < ReviewPlanTrustedNegativeMinConfidence {
		return false
	}
	if event.SourceType != model.LearningEventSourceMain &&
		event.SourceType != model.LearningEventSourceSide {
		return false
	}

	return event.Status == model.LearningEventStatusActive
}

// isValidReviewPlanDecision 判断自评取值是否合法。
func isValidReviewPlanDecision(decision string) bool {
	for _, candidate := range model.ReviewPlanDecisions() {
		if decision == candidate {
			return true
		}
	}

	return false
}
