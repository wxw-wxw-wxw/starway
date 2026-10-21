package repository

import (
	"context" // 传递复习计划数据库操作的取消信号和超时。
	"errors"  // 定义并识别复习计划仓储错误。
	"strconv" // 把来源事件版本拼进自评事件类型。
	"strings" // 校验筛选字段和必填标识。
	"time"    // 表示下一次复习时间与延后截止时间。

	"github.com/jackc/pgx/v5"         // 执行 PostgreSQL 事务并识别无记录结果。
	"github.com/jackc/pgx/v5/pgconn"  // 按约束名映射稳定错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回项目统一的复习计划模型。
)

const (
	// ReviewPlanPageMaxLimit 限制单页复习计划数量，避免仓储读取无界结果。
	ReviewPlanPageMaxLimit = 100
)

var (
	// ErrReviewPlanNotFound 表示计划不存在、已软删除或不属于当前用户。
	ErrReviewPlanNotFound = errors.New("review plan not found")

	// ErrReviewPlanVersionConflict 表示计划版本已经变化。
	ErrReviewPlanVersionConflict = errors.New("review plan version conflict")

	// ErrReviewPlanInvalidPagination 表示分页参数无效。
	ErrReviewPlanInvalidPagination = errors.New("review plan pagination is invalid")

	// ErrReviewPlanInvalidFilter 表示筛选条件无效。
	ErrReviewPlanInvalidFilter = errors.New("review plan filter is invalid")

	// ErrReviewPlanInvalidInput 表示必填的用户或知识点编号缺失。
	ErrReviewPlanInvalidInput = errors.New("review plan input is invalid")

	// ErrReviewPlanInvalidStage 表示阶段不在 S0～S4。
	ErrReviewPlanInvalidStage = errors.New("review plan stage is invalid")

	// ErrReviewPlanInvalidStatus 表示状态不是 active 或 paused。
	ErrReviewPlanInvalidStatus = errors.New("review plan status is invalid")

	// ErrReviewPlanInvalidSchedule 表示排期时间无效。
	ErrReviewPlanInvalidSchedule = errors.New("review plan schedule is invalid")

	// ErrReviewDecisionInvalidInput 表示自评请求缺少用户、来源事件、版本或时间。
	ErrReviewDecisionInvalidInput = errors.New("review decision input is invalid")

	// ErrReviewDecisionInvalidDecision 表示自评取值不是 mastered 或 needs_review。
	ErrReviewDecisionInvalidDecision = errors.New("review decision value is invalid")

	// ErrReviewDecisionKnowledgePointMissing 表示来源事件无法归一化出规范知识点，
	// 因此无法创建或更新复习计划。
	ErrReviewDecisionKnowledgePointMissing = errors.New("review decision knowledge point is missing")

	// ErrReviewPlanTightenInvalidInput 表示收紧计划的输入缺少必填标识或时间。
	ErrReviewPlanTightenInvalidInput = errors.New("review plan tightening input is invalid")
)

// ReviewPlanListFilter 表示当前用户复习计划的筛选和分页条件。
type ReviewPlanListFilter struct {
	// Status 为空表示不按状态过滤；paused 计划仍然属于有效计划。
	Status *string

	Limit  int
	Offset int
}

// ReviewPlanDueFilter 表示到期查询的参考时间和分页条件。
type ReviewPlanDueFilter struct {
	// Now 是到期判断的服务端参考时间，由调用方的时钟给出。
	// 客户端时间不得写进这里，否则用户可以用本地时间提前触发复习。
	Now time.Time

	Limit  int
	Offset int
}

// ReviewPlanListPage 表示复习计划列表、总数和是否仍有下一页。
type ReviewPlanListPage struct {
	Items   []model.ReviewPlan
	Limit   int
	Offset  int
	Total   int64
	HasMore bool
}

// UpsertReviewPlanInput 表示创建或重激活一条复习计划的数据。
//
// Stage、Status 和 NextReviewAt 由业务层按固定周期算出；仓储只负责写入，
// 不判断阶段该不该推进。
type UpsertReviewPlanInput struct {
	UserID string

	KnowledgePointID string

	Stage int

	// Status 为空时按 active 处理。
	Status string

	NextReviewAt time.Time

	// CreatedFromLearningEventID 只在首次创建时生效，重激活不会改写
	// 计划的创建来源。
	CreatedFromLearningEventID *string

	// LatestTriggerLearningEventID 为空时保留既有触发来源。
	LatestTriggerLearningEventID *string
}

// ReviewPlanRepository 负责 review_plans 表的数据访问。
type ReviewPlanRepository struct {
	db *pgxpool.Pool
}

// NewReviewPlanRepository 创建复习计划数据访问对象。
func NewReviewPlanRepository(db *pgxpool.Pool) *ReviewPlanRepository {
	return &ReviewPlanRepository{
		db: db,
	}
}

// Upsert 创建或重激活一名学生在一个知识点上的复习计划。
//
// 同一用户与知识点最多一条未软删除计划：已有计划时按传入的阶段、状态和
// 下一次复习时间重写排期，并清空旧的延后时间（新排期覆盖旧提醒），版本号
// 加一；软删除过的计划不会被复用，会插入新行。并发调用由部分唯一索引和
// ON CONFLICT 收敛到同一条计划上。
func (r *ReviewPlanRepository) Upsert(
	ctx context.Context,
	input UpsertReviewPlanInput,
) (*model.ReviewPlan, error) {
	status, err := validateReviewPlanInput(input)
	if err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	plan, err := upsertReviewPlan(ctx, tx, input, status)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return plan, nil
}

// GetByID 返回当前用户的计划详情，已软删除或其他用户的计划一律当作不存在。
func (r *ReviewPlanRepository) GetByID(
	ctx context.Context,
	userID string,
	planID string,
) (*model.ReviewPlan, error) {
	return getReviewPlan(
		ctx,
		r.db,
		userID,
		planID,
		false,
	)
}

// GetByKnowledgePoint 返回当前用户在一个知识点上的有效计划。
func (r *ReviewPlanRepository) GetByKnowledgePoint(
	ctx context.Context,
	userID string,
	knowledgePointID string,
) (*model.ReviewPlan, error) {
	return getReviewPlanByKnowledgePoint(
		ctx,
		r.db,
		userID,
		knowledgePointID,
		false,
	)
}

// ListByUser 按状态筛选并稳定分页当前用户的全部有效计划。
//
// 排序固定为下一次复习时间升序、编号升序：前者让最快到期的计划排在前面，
// 后者保证同一排期时间的多条计划每次返回顺序一致。
func (r *ReviewPlanRepository) ListByUser(
	ctx context.Context,
	userID string,
	filter ReviewPlanListFilter,
) (*ReviewPlanListPage, error) {
	if err := validateReviewPlanPage(filter.Limit, filter.Offset); err != nil {
		return nil, err
	}
	if filter.Status != nil && !isValidReviewPlanStatus(*filter.Status) {
		return nil, ErrReviewPlanInvalidFilter
	}

	return listReviewPlans(
		ctx,
		r.db,
		`
		SELECT COUNT(*)
		FROM review_plans
		WHERE user_id = $1::uuid
			AND deleted_at IS NULL
			AND ($2::text IS NULL OR status = $2::text)
		`,
		`
		SELECT `+reviewPlanColumns+`
		FROM review_plans
		WHERE user_id = $1::uuid
			AND deleted_at IS NULL
			AND ($2::text IS NULL OR status = $2::text)
		ORDER BY next_review_at, id
		LIMIT $3 OFFSET $4
		`,
		[]any{userID, filter.Status},
		filter.Limit,
		filter.Offset,
	)
}

// ListDue 返回当前用户已经到期、可以开始复习的计划。
//
// 到期条件完全由服务端时间决定：计划处于 active、下一次复习时间不晚于
// 参考时间、没有把提醒延后到参考时间之后，且未被软删除。暂停和软删除的
// 计划都不会出现。除了参考时间，客户端不能影响这里的任何判断。
//
// 冻结文档第 10 节还要求排除"存在未结束复习会话"的计划；复习会话表在任务 9
// 落地，届时由启动复习的事务在同一把计划锁下补齐这一步判断。
func (r *ReviewPlanRepository) ListDue(
	ctx context.Context,
	userID string,
	filter ReviewPlanDueFilter,
) (*ReviewPlanListPage, error) {
	if err := validateReviewPlanPage(filter.Limit, filter.Offset); err != nil {
		return nil, err
	}
	if filter.Now.IsZero() {
		return nil, ErrReviewPlanInvalidFilter
	}

	return listReviewPlans(
		ctx,
		r.db,
		`
		SELECT COUNT(*)
		FROM review_plans
		WHERE user_id = $1::uuid
			AND deleted_at IS NULL
			AND status = $2
			AND next_review_at <= $3::timestamptz
			AND (snoozed_until IS NULL OR snoozed_until <= $3::timestamptz)
		`,
		`
		SELECT `+reviewPlanColumns+`
		FROM review_plans
		WHERE user_id = $1::uuid
			AND deleted_at IS NULL
			AND status = $2
			AND next_review_at <= $3::timestamptz
			AND (snoozed_until IS NULL OR snoozed_until <= $3::timestamptz)
		ORDER BY next_review_at, id
		LIMIT $4 OFFSET $5
		`,
		[]any{userID, model.ReviewPlanStatusActive, filter.Now},
		filter.Limit,
		filter.Offset,
	)
}

// Pause 暂停计划：不再提醒，阶段和下一次复习时间保持不变。
func (r *ReviewPlanRepository) Pause(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	return transitionReviewPlanStatus(
		ctx,
		r.db,
		userID,
		planID,
		expectedVersion,
		model.ReviewPlanStatusPaused,
	)
}

// Resume 恢复计划：只是把状态改回 active，不推进阶段也不改排期。
func (r *ReviewPlanRepository) Resume(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	return transitionReviewPlanStatus(
		ctx,
		r.db,
		userID,
		planID,
		expectedVersion,
		model.ReviewPlanStatusActive,
	)
}

// Snooze 把提醒延后到 until：只写 snoozed_until，不动阶段和下一次复习时间。
func (r *ReviewPlanRepository) Snooze(
	ctx context.Context,
	userID string,
	planID string,
	until time.Time,
	expectedVersion int,
) (*model.ReviewPlan, error) {
	if until.IsZero() {
		return nil, ErrReviewPlanInvalidSchedule
	}
	if expectedVersion < 1 {
		return nil, ErrReviewPlanVersionConflict
	}

	plan, err := scanReviewPlan(
		r.db.QueryRow(
			ctx,
			`
			UPDATE review_plans
			SET
				snoozed_until = $4::timestamptz,
				version = version + 1,
				updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
			WHERE id = $1::uuid
				AND user_id = $2::uuid
				AND deleted_at IS NULL
				AND version = $3
			RETURNING `+reviewPlanColumns,
			planID,
			userID,
			expectedVersion,
			until,
		),
	)
	if err == nil {
		return plan, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, mapReviewPlanWriteError(err)
	}

	return nil, classifyReviewPlanWriteMiss(ctx, r.db, userID, planID)
}

// SoftDelete 软删除计划：保留审计与历史复习记录，只把计划移出所有查询。
//
// 软删除后重新加入同一知识点会创建新计划，不复用这一行。
func (r *ReviewPlanRepository) SoftDelete(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) error {
	if expectedVersion < 1 {
		return ErrReviewPlanVersionConflict
	}

	var deletedPlanID string
	err := r.db.QueryRow(
		ctx,
		`
		UPDATE review_plans
		SET
			deleted_at = NOW(),
			version = version + 1,
			updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
		WHERE id = $1::uuid
			AND user_id = $2::uuid
			AND deleted_at IS NULL
			AND version = $3
		RETURNING id::text
		`,
		planID,
		userID,
		expectedVersion,
	).Scan(&deletedPlanID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return mapReviewPlanWriteError(err)
	}

	return classifyReviewPlanWriteMiss(ctx, r.db, userID, planID)
}

// ReviewDecisionInput 表示学生看完一条学习事件后做出的自评。
//
// Now 由调用方的可注入时钟给出，绝不使用客户端时间：复习排期必须只由服务
// 端时间决定。
type ReviewDecisionInput struct {
	UserID string

	SourceEventID string

	Decision string

	ExpectedEventVersion int

	Now time.Time
}

// ReviewDecisionResult 汇总一次自评实际写入了什么。
//
// DecisionRecorded 为 false 表示这是一次幂等重放：自评事件早就写过，本次没
// 有写入任何数据，计划也没有再被推进。
type ReviewDecisionResult struct {
	Plan *model.ReviewPlan

	AssessmentEvent *model.LearningEvent

	PlanCreated bool

	PlanUpdated bool

	DecisionRecorded bool

	KnowledgePointResolved bool
}

// TightenReviewPlanInput 表示一条可信负向事件收紧复习计划所需的输入。
type TightenReviewPlanInput struct {
	UserID string

	KnowledgePointID string

	TriggerEventID string

	Now time.Time
}

// ApplyReviewDecision 在一个事务里完成学生自评：幂等写入自评事件、按需补
// 解析规范知识点，并按固定周期重写计划。
//
// 学习事件写入、知识点解析和计划创建或更新必须同生共死，所以这三步由一个
// 仓储方法持有 pgx.Tx 完成，而不是让业务层依次调用两个仓储再声称原子。来源
// 事件在校验前先加行锁，同一事件的并发自评因此被串行化：第一条写入自评事件
// 并推进计划，其余请求命中幂等键后原样返回既有结果。
//
// 固定语义（冻结文档第 11、17 节）：
//   - 需要复习：回到 S0，1 天后补测；
//   - 已经掌握：S0 进入 S1，S1～S4 不提高阶段，统一 7 天内验证；
//   - 暂停计划只记录判断，不改排期也不自动恢复；
//   - 没有有效计划时按 S0 起算，已软删除的计划按不存在处理。
func (r *ReviewPlanRepository) ApplyReviewDecision(
	ctx context.Context,
	input ReviewDecisionInput,
) (*ReviewDecisionResult, error) {
	if err := validateReviewDecisionInput(input); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	source, err := getLearningEventForUpdate(
		ctx,
		tx,
		input.UserID,
		input.SourceEventID,
	)
	if err != nil {
		return nil, err
	}

	// 自评事件必须与来源事件指向同一个知识点：来源已经归一化就直接沿用，
	// 只有历史事件缺少规范编号时才按当时的文本快照补解析，并且解析结果与
	// 自评事件、计划在同一个事务里提交。
	knowledgePointID := source.KnowledgePointID
	resolved := false
	if knowledgePointID == nil {
		knowledgePointID, err = learningEventKnowledgePointID(ctx, tx, *source)
		if err != nil {
			return nil, err
		}
		if knowledgePointID == nil {
			return nil, ErrReviewDecisionKnowledgePointMissing
		}
		resolved = true
	}

	// 版本校验放在补解析之后、写入之前：学生看到的事件版本与当前不一致时
	// 整笔请求作废，不能留下任何自评事件或计划改动。
	if source.Version != input.ExpectedEventVersion {
		return nil, ErrLearningEventVersionConflict
	}

	assessment := reviewDecisionAssessmentEvent(*source, input, *knowledgePointID)

	// 自评事件不带向量：它是学生本人的明确判断，不需要语义检索，也不该
	// 假装有嵌入。这里仍走一遍校验，保证嵌入三件套的一致性规则只有一处。
	embedding, err := learningEventEmbeddingValue(
		assessment.Embedding,
		assessment.EmbeddingModel,
		assessment.EmbeddingVersion,
	)
	if err != nil {
		return nil, err
	}

	created, stored, err := insertLearningEventInTx(
		ctx,
		tx,
		assessment,
		model.LearningEventStatusActive,
		knowledgePointID,
		embedding,
	)
	if err != nil {
		return nil, err
	}

	if !created {
		// 幂等重放：自评事件已经存在，计划早就按这次判断写过，本次只回读
		// 当前计划，绝不重复推进版本。
		plan, err := reviewPlanForKnowledgePoint(
			ctx,
			tx,
			input.UserID,
			*knowledgePointID,
		)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return &ReviewDecisionResult{
			Plan:            plan,
			AssessmentEvent: stored,
		}, nil
	}

	existing, err := getReviewPlanByKnowledgePoint(
		ctx,
		tx,
		input.UserID,
		*knowledgePointID,
		true,
	)
	if err != nil && !errors.Is(err, ErrReviewPlanNotFound) {
		return nil, err
	}

	currentStage := model.ReviewPlanStageNeedsConsolidation
	if existing != nil {
		currentStage = existing.Stage
	}

	nextStage, interval, ok := model.NextReviewDecisionSchedule(
		currentStage,
		input.Decision,
	)
	if !ok {
		return nil, ErrReviewDecisionInvalidDecision
	}

	result := &ReviewDecisionResult{
		Plan:                   existing,
		AssessmentEvent:        stored,
		DecisionRecorded:       true,
		KnowledgePointResolved: resolved,
	}

	// 暂停计划只记录判断：不写计划、不改排期、更不自动恢复。
	if existing != nil && existing.Status == model.ReviewPlanStatusPaused {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		return result, nil
	}

	triggerID := stored.ID

	plan, err := upsertReviewPlan(
		ctx,
		tx,
		UpsertReviewPlanInput{
			UserID:                       input.UserID,
			KnowledgePointID:             *knowledgePointID,
			Stage:                        nextStage,
			Status:                       model.ReviewPlanStatusActive,
			NextReviewAt:                 input.Now.Add(interval),
			CreatedFromLearningEventID:   &source.ID,
			LatestTriggerLearningEventID: &triggerID,
		},
		model.ReviewPlanStatusActive,
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	result.Plan = plan
	result.PlanCreated = existing == nil
	result.PlanUpdated = true

	return result, nil
}

// TightenForNegativeEvent 让一条可信负向事件把同知识点的计划收紧回 S0。
//
// 冻结文档第 11 节：计划到期前出现可信的新负向事件时回到 S0，next_review_at
// 取现有时间与 now()+1 天中更早者。已经到期的计划交给复习流程，暂停计划不
// 自动恢复，软删除的计划不存在。单条 UPDATE 自带筛选条件，因此并发的收紧
// 请求会串行执行，重复触发同一个事件也只推进一次版本。
//
// 返回的 tightened 为 false 表示这次没有可收紧的计划（没有计划、已暂停、已
// 软删除、已经到期或同一事件已经收紧过），不是错误。
func (r *ReviewPlanRepository) TightenForNegativeEvent(
	ctx context.Context,
	input TightenReviewPlanInput,
) (*model.ReviewPlan, bool, error) {
	if strings.TrimSpace(input.UserID) == "" ||
		strings.TrimSpace(input.KnowledgePointID) == "" ||
		strings.TrimSpace(input.TriggerEventID) == "" {
		return nil, false, ErrReviewPlanTightenInvalidInput
	}
	if input.Now.IsZero() {
		return nil, false, ErrReviewPlanTightenInvalidInput
	}

	plan, err := scanReviewPlan(
		r.db.QueryRow(
			ctx,
			`
			UPDATE review_plans
			SET
				stage = $3,
				next_review_at = LEAST(
					next_review_at,
					$4::timestamptz + INTERVAL '1 day'
				),
				latest_trigger_learning_event_id = $5::uuid,
				version = version + 1,
				updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
			WHERE user_id = $1::uuid
				AND knowledge_point_id = $2::uuid
				AND deleted_at IS NULL
				AND status = $6
				AND next_review_at > $4::timestamptz
				AND latest_trigger_learning_event_id IS DISTINCT FROM $5::uuid
			RETURNING `+reviewPlanColumns,
			input.UserID,
			input.KnowledgePointID,
			model.ReviewPlanStageNeedsConsolidation,
			input.Now,
			input.TriggerEventID,
			model.ReviewPlanStatusActive,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, mapReviewPlanWriteError(err)
	}

	return plan, true, nil
}

// reviewDecisionAssessmentEvent 构造学生自评对应的派生学习事件。
//
// 事件类型带上来源事件版本：learning_events 的幂等唯一键是（用户、来源类型、
// 来源编号、事件类型、知识点键），把版本放进事件类型才能让「用户 + 来源事件
// + decision + 事件版本」这个四元组与数据库约束一一对应。同一条来源事件在改
// 状态之后的新版本是一次独立判断，不会覆盖旧判断，也不会被旧判断挡住。
//
// 自评是学生本人明确表达的判断，所以方向按判断取正负、强度和置信度取满，
// 与用户斩掉时的正向自评事件保持一致。
func reviewDecisionAssessmentEvent(
	source model.LearningEvent,
	input ReviewDecisionInput,
	knowledgePointID string,
) model.LearningEvent {
	direction := model.LearningEventEvidenceDirectionNegative
	summary := "学生自评需要复习；关联学习事件：" + source.ID
	if input.Decision == model.ReviewDecisionMastered {
		direction = model.LearningEventEvidenceDirectionPositive
		summary = "学生自评已经掌握；关联学习事件：" + source.ID
	}
	pointID := knowledgePointID

	return model.LearningEvent{
		UserID:              source.UserID,
		Subject:             source.Subject,
		EducationStage:      source.EducationStage,
		KnowledgePointKey:   source.KnowledgePointKey,
		KnowledgePointLabel: source.KnowledgePointLabel,
		KnowledgePointID:    &pointID,
		EventType:           reviewDecisionEventType(input.Decision, source.Version),
		EvidenceDirection:   direction,
		EvidenceStrength:    model.LearningEventEvidenceStrengthHigh,
		Confidence:          1,
		Summary:             summary,
		SourceType:          model.LearningEventSourceUserAction,
		SourceID:            source.ID,
		ConversationID:      source.ConversationID,
		SourceAgentRunID:    source.SourceAgentRunID,
		Status:              model.LearningEventStatusActive,
		OccurredAt:          input.Now,
	}
}

// reviewDecisionEventType 拼出自评事件类型。
func reviewDecisionEventType(decision string, sourceVersion int) string {
	return "user_review_decision_" + decision + "_v" +
		strconv.Itoa(sourceVersion)
}

// validateReviewDecisionInput 校验自评请求的业务边界。
func validateReviewDecisionInput(input ReviewDecisionInput) error {
	if strings.TrimSpace(input.UserID) == "" ||
		strings.TrimSpace(input.SourceEventID) == "" {
		return ErrReviewDecisionInvalidInput
	}
	if input.ExpectedEventVersion < 1 || input.Now.IsZero() {
		return ErrReviewDecisionInvalidInput
	}
	if !isValidReviewDecision(input.Decision) {
		return ErrReviewDecisionInvalidDecision
	}

	return nil
}

// isValidReviewDecision 判断自评取值是否合法。
func isValidReviewDecision(decision string) bool {
	for _, candidate := range model.ReviewPlanDecisions() {
		if decision == candidate {
			return true
		}
	}

	return false
}

// getLearningEventForUpdate 读取当前用户的一条学习事件并加行锁。
//
// 自评要先锁来源事件再读计划和写数据，保证同一事件的并发自评严格串行；否则
// 两个请求可能同时通过版本校验，各写一条自评事件。
func getLearningEventForUpdate(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	eventID string,
) (*model.LearningEvent, error) {
	event, err := scanLearningEvent(
		tx.QueryRow(
			ctx,
			`
			SELECT `+learningEventColumns+`
			FROM learning_events
			WHERE user_id = $1::uuid AND id = $2::uuid
			FOR UPDATE
			`,
			userID,
			eventID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLearningEventNotFound
	}
	if err != nil {
		return nil, err
	}

	return event, nil
}

const reviewPlanColumns = `
	id::text,
	user_id::text,
	knowledge_point_id::text,
	stage,
	status,
	next_review_at,
	snoozed_until,
	last_reviewed_at,
	created_from_learning_event_id::text,
	latest_trigger_learning_event_id::text,
	version,
	created_at,
	updated_at,
	deleted_at
`

// reviewPlanQueryer 是读取与写入复习计划所需的最小查询能力。
//
// 抽象出这一层是为了让同一段逻辑既能跑在连接池上，也能跑在调用方持有的
// 事务里，而不必把 pgx.Tx 透传给业务层。
type reviewPlanQueryer interface {
	QueryRow(
		context.Context,
		string,
		...any,
	) pgx.Row
}

// upsertReviewPlan 在调用方事务里创建或重写计划排期。
func upsertReviewPlan(
	ctx context.Context,
	tx pgx.Tx,
	input UpsertReviewPlanInput,
	status string,
) (*model.ReviewPlan, error) {
	plan, err := scanReviewPlan(
		tx.QueryRow(
			ctx,
			`
			INSERT INTO review_plans (
				user_id,
				knowledge_point_id,
				stage,
				status,
				next_review_at,
				created_from_learning_event_id,
				latest_trigger_learning_event_id
			)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5::timestamptz, $6::uuid, $7::uuid)
			ON CONFLICT (user_id, knowledge_point_id) WHERE deleted_at IS NULL
			DO UPDATE SET
				stage = EXCLUDED.stage,
				status = EXCLUDED.status,
				next_review_at = EXCLUDED.next_review_at,
				snoozed_until = NULL,
				latest_trigger_learning_event_id = COALESCE(
					EXCLUDED.latest_trigger_learning_event_id,
					review_plans.latest_trigger_learning_event_id
				),
				version = review_plans.version + 1,
				updated_at = GREATEST(
					NOW(),
					review_plans.updated_at + INTERVAL '1 microsecond'
				)
			RETURNING `+reviewPlanColumns,
			input.UserID,
			input.KnowledgePointID,
			input.Stage,
			status,
			input.NextReviewAt,
			input.CreatedFromLearningEventID,
			input.LatestTriggerLearningEventID,
		),
	)
	if err != nil {
		return nil, mapReviewPlanWriteError(err)
	}

	return plan, nil
}

// transitionReviewPlanStatus 按期望版本原子切换计划状态。
func transitionReviewPlanStatus(
	ctx context.Context,
	queryer reviewPlanQueryer,
	userID string,
	planID string,
	expectedVersion int,
	status string,
) (*model.ReviewPlan, error) {
	if expectedVersion < 1 {
		return nil, ErrReviewPlanVersionConflict
	}
	if !isValidReviewPlanStatus(status) {
		return nil, ErrReviewPlanInvalidStatus
	}

	plan, err := scanReviewPlan(
		queryer.QueryRow(
			ctx,
			`
			UPDATE review_plans
			SET
				status = $4,
				version = version + 1,
				updated_at = GREATEST(NOW(), updated_at + INTERVAL '1 microsecond')
			WHERE id = $1::uuid
				AND user_id = $2::uuid
				AND deleted_at IS NULL
				AND version = $3
			RETURNING `+reviewPlanColumns,
			planID,
			userID,
			expectedVersion,
			status,
		),
	)
	if err == nil {
		return plan, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, mapReviewPlanWriteError(err)
	}

	return nil, classifyReviewPlanWriteMiss(ctx, queryer, userID, planID)
}

// getReviewPlan 读取当前用户的一条有效计划，可选加行锁。
func getReviewPlan(
	ctx context.Context,
	queryer reviewPlanQueryer,
	userID string,
	planID string,
	lock bool,
) (*model.ReviewPlan, error) {
	query := `
		SELECT ` + reviewPlanColumns + `
		FROM review_plans
		WHERE user_id = $1::uuid
			AND deleted_at IS NULL
			AND id = $2::uuid
	`
	if lock {
		query += " FOR UPDATE"
	}

	plan, err := scanReviewPlan(
		queryer.QueryRow(
			ctx,
			query,
			userID,
			planID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewPlanNotFound
	}
	return plan, err
}

// reviewPlanForKnowledgePoint 读取知识点上的有效计划，没有计划时返回 nil。
func reviewPlanForKnowledgePoint(
	ctx context.Context,
	queryer reviewPlanQueryer,
	userID string,
	knowledgePointID string,
) (*model.ReviewPlan, error) {
	plan, err := getReviewPlanByKnowledgePoint(
		ctx,
		queryer,
		userID,
		knowledgePointID,
		false,
	)
	if errors.Is(err, ErrReviewPlanNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return plan, nil
}

// getReviewPlanByKnowledgePoint 读取当前用户在一个知识点上的有效计划，可选加行锁。
func getReviewPlanByKnowledgePoint(
	ctx context.Context,
	queryer reviewPlanQueryer,
	userID string,
	knowledgePointID string,
	lock bool,
) (*model.ReviewPlan, error) {
	query := `
		SELECT ` + reviewPlanColumns + `
		FROM review_plans
		WHERE user_id = $1::uuid
			AND knowledge_point_id = $2::uuid
			AND deleted_at IS NULL
	`
	if lock {
		query += " FOR UPDATE"
	}

	plan, err := scanReviewPlan(
		queryer.QueryRow(
			ctx,
			query,
			userID,
			knowledgePointID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrReviewPlanNotFound
	}
	return plan, err
}

// listReviewPlans 在同一个只读快照里统计总数并分页，保证两者口径一致。
func listReviewPlans(
	ctx context.Context,
	pool *pgxpool.Pool,
	countQuery string,
	listQuery string,
	args []any,
	limit int,
	offset int,
) (*ReviewPlanListPage, error) {
	tx, err := pool.BeginTx(
		ctx,
		pgx.TxOptions{
			IsoLevel:   pgx.RepeatableRead,
			AccessMode: pgx.ReadOnly,
		},
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var total int64
	if err := tx.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, err
	}

	listArgs := append(append([]any{}, args...), limit, offset)

	rows, err := tx.Query(ctx, listQuery, listArgs...)
	if err != nil {
		return nil, err
	}
	items, err := scanReviewPlanRows(rows)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &ReviewPlanListPage{
		Items:   items,
		Limit:   limit,
		Offset:  offset,
		Total:   total,
		HasMore: int64(offset) < total-int64(len(items)),
	}, nil
}

// classifyReviewPlanWriteMiss 区分"计划不存在"和"版本已变化"。
//
// 更新语句同时带上所有权、软删除和版本条件，没有命中时要么资源对当前用户
// 不可见，要么版本过期；已软删除的计划按不存在处理。
func classifyReviewPlanWriteMiss(
	ctx context.Context,
	queryer reviewPlanQueryer,
	userID string,
	planID string,
) error {
	var exists bool
	if err := queryer.QueryRow(
		ctx,
		`
		SELECT EXISTS (
			SELECT 1 FROM review_plans
			WHERE id = $1::uuid
				AND user_id = $2::uuid
				AND deleted_at IS NULL
		)
		`,
		planID,
		userID,
	).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrReviewPlanNotFound
	}
	return ErrReviewPlanVersionConflict
}

// validateReviewPlanInput 校验创建或重激活计划所需的字段。
func validateReviewPlanInput(
	input UpsertReviewPlanInput,
) (string, error) {
	if strings.TrimSpace(input.UserID) == "" ||
		strings.TrimSpace(input.KnowledgePointID) == "" {
		return "", ErrReviewPlanInvalidInput
	}
	if !model.ReviewPlanStageInRange(input.Stage) {
		return "", ErrReviewPlanInvalidStage
	}
	if input.NextReviewAt.IsZero() {
		return "", ErrReviewPlanInvalidSchedule
	}

	status := input.Status
	if status == "" {
		status = model.ReviewPlanStatusActive
	}
	if !isValidReviewPlanStatus(status) {
		return "", ErrReviewPlanInvalidStatus
	}

	return status, nil
}

// validateReviewPlanPage 校验统一的分页参数。
func validateReviewPlanPage(limit int, offset int) error {
	if limit < 1 || limit > ReviewPlanPageMaxLimit || offset < 0 {
		return ErrReviewPlanInvalidPagination
	}
	return nil
}

// isValidReviewPlanStatus 判断状态是否为计划的合法取值。
func isValidReviewPlanStatus(status string) bool {
	switch status {
	case model.ReviewPlanStatusActive,
		model.ReviewPlanStatusPaused:
		return true
	default:
		return false
	}
}

// mapReviewPlanWriteError 把数据库约束错误映射为稳定错误。
func mapReviewPlanWriteError(err error) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return err
	}
	switch postgresError.ConstraintName {
	case "review_plans_user_id_fkey":
		return ErrUserNotFound
	case "review_plans_knowledge_point_id_fkey":
		return ErrKnowledgePointNotFound
	case "review_plans_created_from_learning_event_id_fkey",
		"review_plans_latest_trigger_learning_event_id_fkey":
		return ErrLearningEventNotFound
	default:
		return err
	}
}

func scanReviewPlan(row pgx.Row) (*model.ReviewPlan, error) {
	var plan model.ReviewPlan
	err := row.Scan(
		&plan.ID,
		&plan.UserID,
		&plan.KnowledgePointID,
		&plan.Stage,
		&plan.Status,
		&plan.NextReviewAt,
		&plan.SnoozedUntil,
		&plan.LastReviewedAt,
		&plan.CreatedFromLearningEventID,
		&plan.LatestTriggerLearningEventID,
		&plan.Version,
		&plan.CreatedAt,
		&plan.UpdatedAt,
		&plan.DeletedAt,
	)
	if err != nil {
		return nil, err
	}
	return &plan, nil
}

func scanReviewPlanRows(rows pgx.Rows) ([]model.ReviewPlan, error) {
	defer rows.Close()

	items := make([]model.ReviewPlan, 0)

	for rows.Next() {
		plan, err := scanReviewPlan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *plan)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}
