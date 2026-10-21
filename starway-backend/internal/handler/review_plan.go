package handler

import (
	"context"  // 传递复习计划 HTTP 请求的取消信号和超时。
	"errors"   // 将服务与仓储错误映射为稳定响应。
	"net/http" // 返回复习计划接口使用的 HTTP 状态码。
	"strconv"  // 解析列表分页查询参数。
	"time"     // 反序列化复习计划的持久化时间字段。

	"github.com/gin-gonic/gin" // 读取复习计划路由参数并生成 JSON 响应。
	"go.uber.org/zap"          // 记录未分类的复习计划服务错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造不暴露内部字段的复习计划 DTO。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 映射仓储错误并返回分页结构。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用复习计划业务规则。
)

// reviewPlanDuePollIntervalSeconds 是到期接口返回的建议轮询间隔。
//
// 冻结文档第 12 节：前端在页面加载、重新获得焦点和正常每 10 分钟调用一次到期
// 接口，后端返回的建议间隔限制在 60～600 秒。这里返回文档里的正常节奏，轮询
// 频率由后端决定，客户端不能自己缩短。
const reviewPlanDuePollIntervalSeconds = 600

// ReviewPlanService 定义复习计划 HTTP 处理器需要的业务能力。
type ReviewPlanService interface {
	DecideReview(
		ctx context.Context,
		userID string,
		eventID string,
		input service.DecideReviewInput,
	) (*repository.ReviewDecisionResult, error)

	ListReviewPlans(
		ctx context.Context,
		userID string,
		input service.ListReviewPlansInput,
	) (*repository.ReviewPlanListPage, error)

	ListDueReviewPlans(
		ctx context.Context,
		userID string,
		input service.ListDueReviewPlansInput,
	) (*repository.ReviewPlanListPage, error)

	GetReviewPlan(
		ctx context.Context,
		userID string,
		planID string,
	) (*model.ReviewPlan, error)

	PauseReviewPlan(
		ctx context.Context,
		userID string,
		planID string,
		expectedVersion int,
	) (*model.ReviewPlan, error)

	ResumeReviewPlan(
		ctx context.Context,
		userID string,
		planID string,
		expectedVersion int,
	) (*model.ReviewPlan, error)

	SnoozeReviewPlan(
		ctx context.Context,
		userID string,
		planID string,
		expectedVersion int,
	) (*model.ReviewPlan, error)

	DeleteReviewPlan(
		ctx context.Context,
		userID string,
		planID string,
		expectedVersion int,
	) error
}

// ReviewPlanHandler 负责当前学生的复习计划查询、自评和生命周期操作。
type ReviewPlanHandler struct {
	service ReviewPlanService

	logger *zap.Logger
}

// NewReviewPlanHandler 创建复习计划 HTTP 处理器。
func NewReviewPlanHandler(
	reviewPlanService ReviewPlanService,
	logger *zap.Logger,
) *ReviewPlanHandler {
	return &ReviewPlanHandler{
		service: reviewPlanService,
		logger:  logger,
	}
}

type reviewDecisionRequest struct {
	Decision string `json:"decision"`

	EventVersion *int `json:"event_version"`
}

type reviewPlanVersionRequest struct {
	ExpectedVersion *int `json:"expected_version"`
}

type snoozeReviewPlanRequest struct {
	ExpectedVersion *int `json:"expected_version"`

	// Until 只是兼容客户端请求体：延后截止时间固定由服务端时钟加 24 小时
	// 算出，客户端提交的任何时间都不会进入排期，因此这里解出来就不再用。
	Until *time.Time `json:"until"`
}

type reviewPlanResponse struct {
	ID string `json:"id"`

	KnowledgePointID string `json:"knowledge_point_id"`

	Stage int `json:"stage"`

	Status string `json:"status"`

	NextReviewAt time.Time `json:"next_review_at"`

	SnoozedUntil *time.Time `json:"snoozed_until,omitempty"`

	LastReviewedAt *time.Time `json:"last_reviewed_at,omitempty"`

	CreatedFromLearningEventID *string `json:"created_from_learning_event_id,omitempty"`

	LatestTriggerLearningEventID *string `json:"latest_trigger_learning_event_id,omitempty"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type reviewPlanListResponse struct {
	Items []reviewPlanResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

type dueReviewPlanListResponse struct {
	Items []reviewPlanResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`

	PollIntervalSeconds int `json:"poll_interval_seconds"`
}

type reviewDecisionResponse struct {
	DecisionRecorded bool `json:"decision_recorded"`

	PlanCreated bool `json:"plan_created"`

	PlanUpdated bool `json:"plan_updated"`

	KnowledgePointResolved bool `json:"knowledge_point_resolved"`

	AssessmentEventID string `json:"assessment_event_id"`

	Plan *reviewPlanResponse `json:"plan,omitempty"`
}

// DecideReview 记录学生对一条学习事件的自评，并按固定周期创建或重写计划。
func (h *ReviewPlanHandler) DecideReview(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request reviewDecisionRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.EventVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "复习自评请求格式无效或缺少 event_version",
			},
		)
		return
	}

	eventID := c.Param("event_id")
	result, err := h.service.DecideReview(
		c.Request.Context(),
		userID,
		eventID,
		service.DecideReviewInput{
			Decision:     request.Decision,
			EventVersion: *request.EventVersion,
		},
	)
	if err != nil {
		h.writeReviewPlanError(c, userID, eventID, err)
		return
	}
	c.JSON(http.StatusOK, newReviewDecisionResponse(result))
}

// List 查询当前学生的复习计划及分页元数据。
func (h *ReviewPlanHandler) List(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	limit, err := reviewPlanQueryInteger(c, "limit")
	if err != nil {
		h.writeReviewPlanError(c, userID, "", err)
		return
	}
	offset, err := reviewPlanQueryInteger(c, "offset")
	if err != nil {
		h.writeReviewPlanError(c, userID, "", err)
		return
	}

	page, err := h.service.ListReviewPlans(
		c.Request.Context(),
		userID,
		service.ListReviewPlansInput{
			Status: reviewPlanQueryText(c, "status"),
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		h.writeReviewPlanError(c, userID, "", err)
		return
	}
	c.JSON(http.StatusOK, newReviewPlanListResponse(page))
}

// ListDue 查询当前学生已经到期、可以开始复习的计划。
func (h *ReviewPlanHandler) ListDue(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	limit, err := reviewPlanQueryInteger(c, "limit")
	if err != nil {
		h.writeReviewPlanError(c, userID, "", err)
		return
	}
	offset, err := reviewPlanQueryInteger(c, "offset")
	if err != nil {
		h.writeReviewPlanError(c, userID, "", err)
		return
	}

	page, err := h.service.ListDueReviewPlans(
		c.Request.Context(),
		userID,
		service.ListDueReviewPlansInput{
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		h.writeReviewPlanError(c, userID, "", err)
		return
	}
	c.JSON(http.StatusOK, newDueReviewPlanListResponse(page))
}

// Get 返回当前学生自己的计划详情。
func (h *ReviewPlanHandler) Get(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	planID := c.Param("plan_id")
	plan, err := h.service.GetReviewPlan(c.Request.Context(), userID, planID)
	if err != nil {
		h.writeReviewPlanError(c, userID, planID, err)
		return
	}
	c.JSON(http.StatusOK, newReviewPlanResponse(plan))
}

// Pause 暂停计划：不再提醒，阶段和下一次复习时间保持不变。
func (h *ReviewPlanHandler) Pause(c *gin.Context) {
	h.changeReviewPlan(c, h.service.PauseReviewPlan)
}

// Resume 恢复计划：只是回到 active，不推进阶段也不改排期。
func (h *ReviewPlanHandler) Resume(c *gin.Context) {
	h.changeReviewPlan(c, h.service.ResumeReviewPlan)
}

// Snooze 把提醒从服务端当前时间起延后固定 24 小时。
func (h *ReviewPlanHandler) Snooze(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	// 只有 expected_version 参与业务；请求体里的 until 由服务端忽略，
	// 延后截止时间一律由服务端时钟算出。
	var request snoozeReviewPlanRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "延后复习请求格式无效或缺少 expected_version",
			},
		)
		return
	}

	planID := c.Param("plan_id")
	plan, err := h.service.SnoozeReviewPlan(
		c.Request.Context(),
		userID,
		planID,
		*request.ExpectedVersion,
	)
	if err != nil {
		h.writeReviewPlanError(c, userID, planID, err)
		return
	}
	c.JSON(http.StatusOK, newReviewPlanResponse(plan))
}

// Delete 软删除当前学生自己的计划。
func (h *ReviewPlanHandler) Delete(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request reviewPlanVersionRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "删除复习计划请求格式无效或缺少 expected_version",
			},
		)
		return
	}

	planID := c.Param("plan_id")
	if err := h.service.DeleteReviewPlan(
		c.Request.Context(),
		userID,
		planID,
		*request.ExpectedVersion,
	); err != nil {
		h.writeReviewPlanError(c, userID, planID, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type reviewPlanStatusOperation func(
	ctx context.Context,
	userID string,
	planID string,
	expectedVersion int,
) (*model.ReviewPlan, error)

func (h *ReviewPlanHandler) changeReviewPlan(
	c *gin.Context,
	operation reviewPlanStatusOperation,
) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request reviewPlanVersionRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "复习计划状态请求格式无效或缺少 expected_version",
			},
		)
		return
	}

	planID := c.Param("plan_id")
	plan, err := operation(
		c.Request.Context(),
		userID,
		planID,
		*request.ExpectedVersion,
	)
	if err != nil {
		h.writeReviewPlanError(c, userID, planID, err)
		return
	}
	c.JSON(http.StatusOK, newReviewPlanResponse(plan))
}

func reviewPlanQueryInteger(c *gin.Context, name string) (int, error) {
	value := c.Query(name)
	if value == "" {
		return 0, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, repository.ErrReviewPlanInvalidPagination
	}
	return parsed, nil
}

func reviewPlanQueryText(c *gin.Context, name string) *string {
	if _, exists := c.GetQuery(name); !exists {
		return nil
	}
	value := c.Query(name)
	return &value
}

func (h *ReviewPlanHandler) writeMissingContext(c *gin.Context) {
	if h.logger != nil {
		h.logger.Error("user ID missing from request context")
	}
	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "missing_context",
			Message: "用户上下文不存在",
		},
	)
}

func (h *ReviewPlanHandler) writeReviewPlanError(
	c *gin.Context,
	userID string,
	planID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"
	switch {
	case errors.Is(err, service.ErrInvalidReviewDecisionEventID):
		status, code, message = http.StatusBadRequest, "invalid_learning_event_id", "学习事件编号格式无效"
	case errors.Is(err, service.ErrInvalidReviewDecisionVersion):
		status, code, message = http.StatusBadRequest, "invalid_learning_event_version", "学习事件版本必须为正整数"
	case errors.Is(err, service.ErrInvalidReviewDecision):
		status, code, message = http.StatusBadRequest, "invalid_review_decision", "自评取值只能是 mastered 或 needs_review"
	case errors.Is(err, service.ErrInvalidReviewPlanID):
		status, code, message = http.StatusBadRequest, "invalid_review_plan_id", "复习计划编号格式无效"
	case errors.Is(err, service.ErrInvalidReviewPlanVersion):
		status, code, message = http.StatusBadRequest, "invalid_review_plan_version", "复习计划版本必须为正整数"
	case errors.Is(err, repository.ErrReviewPlanInvalidPagination):
		status, code, message = http.StatusBadRequest, "invalid_pagination", "分页参数超出允许范围"
	case errors.Is(err, repository.ErrReviewPlanInvalidFilter):
		status, code, message = http.StatusBadRequest, "invalid_review_plan_filter", "复习计划筛选条件无效"
	case errors.Is(err, service.ErrAIConversationForbidden):
		status, code, message = http.StatusForbidden, "ai_conversation_forbidden", "当前用户角色不能使用 AI 学习功能"
	case errors.Is(err, service.ErrUserDisabled):
		status, code, message = http.StatusForbidden, "user_disabled", "用户已被禁用"
	case errors.Is(err, repository.ErrReviewDecisionKnowledgePointMissing):
		status, code, message = http.StatusConflict, "review_decision_knowledge_point_missing", "该学习事件还没有关联规范知识点，暂时无法安排复习"
	case errors.Is(err, repository.ErrLearningEventVersionConflict):
		status, code, message = http.StatusConflict, "learning_event_version_conflict", "学习事件已被修改，请刷新后重试"
	case errors.Is(err, repository.ErrReviewPlanVersionConflict):
		status, code, message = http.StatusConflict, "review_plan_version_conflict", "复习计划已被修改，请刷新后重试"
	case errors.Is(err, repository.ErrLearningEventNotFound):
		status, code, message = http.StatusNotFound, "learning_event_not_found", "学习事件不存在"
	case errors.Is(err, repository.ErrReviewPlanNotFound),
		errors.Is(err, repository.ErrUserNotFound):
		status, code, message = http.StatusNotFound, "review_plan_not_found", "复习计划不存在"
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"review plan request failed",
			zap.String("user_id", userID),
			zap.String("plan_id", planID),
			zap.Error(err),
		)
	}
	c.JSON(status, errorResponse{Code: code, Message: message})
}

func newReviewPlanResponse(plan *model.ReviewPlan) reviewPlanResponse {
	return reviewPlanResponse{
		ID:                           plan.ID,
		KnowledgePointID:             plan.KnowledgePointID,
		Stage:                        plan.Stage,
		Status:                       plan.Status,
		NextReviewAt:                 plan.NextReviewAt,
		SnoozedUntil:                 plan.SnoozedUntil,
		LastReviewedAt:               plan.LastReviewedAt,
		CreatedFromLearningEventID:   plan.CreatedFromLearningEventID,
		LatestTriggerLearningEventID: plan.LatestTriggerLearningEventID,
		Version:                      plan.Version,
		CreatedAt:                    plan.CreatedAt,
		UpdatedAt:                    plan.UpdatedAt,
	}
}

func newReviewPlanListItems(plans []model.ReviewPlan) []reviewPlanResponse {
	items := make([]reviewPlanResponse, 0, len(plans))
	for i := range plans {
		items = append(items, newReviewPlanResponse(&plans[i]))
	}

	return items
}

func newReviewPlanListResponse(
	page *repository.ReviewPlanListPage,
) reviewPlanListResponse {
	return reviewPlanListResponse{
		Items:   newReviewPlanListItems(page.Items),
		Limit:   page.Limit,
		Offset:  page.Offset,
		Total:   page.Total,
		HasMore: page.HasMore,
	}
}

func newDueReviewPlanListResponse(
	page *repository.ReviewPlanListPage,
) dueReviewPlanListResponse {
	return dueReviewPlanListResponse{
		Items:               newReviewPlanListItems(page.Items),
		Limit:               page.Limit,
		Offset:              page.Offset,
		Total:               page.Total,
		HasMore:             page.HasMore,
		PollIntervalSeconds: reviewPlanDuePollIntervalSeconds,
	}
}

func newReviewDecisionResponse(
	result *repository.ReviewDecisionResult,
) reviewDecisionResponse {
	response := reviewDecisionResponse{
		DecisionRecorded:       result.DecisionRecorded,
		PlanCreated:            result.PlanCreated,
		PlanUpdated:            result.PlanUpdated,
		KnowledgePointResolved: result.KnowledgePointResolved,
	}
	if result.AssessmentEvent != nil {
		response.AssessmentEventID = result.AssessmentEvent.ID
	}
	if result.Plan != nil {
		plan := newReviewPlanResponse(result.Plan)
		response.Plan = &plan
	}

	return response
}
