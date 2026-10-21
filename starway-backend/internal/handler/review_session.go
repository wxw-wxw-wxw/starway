package handler

import (
	"context"  // 传递复习会话 HTTP 请求的取消信号和超时。
	"errors"   // 将服务与仓储错误映射为稳定响应。
	"net/http" // 返回复习会话接口使用的 HTTP 状态码。
	"strconv"  // 解析历史列表分页查询参数。
	"time"     // 序列化复习会话与运行的持久化时间。

	"github.com/gin-gonic/gin" // 读取复习路由参数并生成 JSON 响应。
	"go.uber.org/zap"          // 记录未分类的复习会话服务错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 按状态给出下一步动作并投影公开字段。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 分页结构、聚合状态与稳定错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用复习生命周期业务规则。
)

// 复习接口的 404 错误码按资源种类分开。
//
// 冻结文档第 17 节要求"资源不存在或属于其他用户时统一返回 404"：状态码和
// 归属判断都不能泄漏别人有没有这场复习，这里的差别只是资源名词，客户端据此
// 知道是计划、会话、题目还是运行需要刷新。
const (
	reviewSessionPlanNotFoundCode = "review_plan_not_found"

	reviewSessionNotFoundCode = "review_session_not_found"

	reviewSessionItemNotFoundCode = "review_item_not_found"

	reviewSessionRunNotFoundCode = "review_run_not_found"
)

// 会话级下一步动作。
//
// answer、self_assessment 和 completed 与复习流式事件共用一套词汇表，直接复用
// 服务层常量；这里只补两个只有会话视图才会出现的动作：消费活跃运行的流式结果，
// 以及显式重试失败的运行。
const (
	// reviewSessionActionStream 表示下一步是订阅 active_run 的流式结果。
	reviewSessionActionStream = "stream"

	// reviewSessionActionRetry 表示下一步是显式重试失败运行。
	reviewSessionActionRetry = "retry"
)

// ReviewSessionService 定义复习会话 HTTP 处理器需要的业务能力。
type ReviewSessionService interface {
	StartReviewSession(
		ctx context.Context,
		userID string,
		input service.StartReviewInput,
	) (*repository.ReviewSessionState, error)

	GetReviewSessionDetail(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*repository.ReviewSessionState, error)

	ListReviewSessions(
		ctx context.Context,
		userID string,
		planID string,
		limit int,
		offset int,
	) (*repository.ReviewSessionPage, error)

	SubmitReviewAnswerForItem(
		ctx context.Context,
		userID string,
		itemID string,
		input service.SubmitReviewAnswerInput,
	) (*repository.ReviewSessionState, error)

	SaveReviewSelfAssessment(
		ctx context.Context,
		userID string,
		sessionID string,
		selfAssessment string,
	) (*repository.ReviewSessionState, error)

	CancelReviewSession(
		ctx context.Context,
		userID string,
		sessionID string,
	) (*repository.ReviewSessionState, error)

	RetryReviewRunByRequestID(
		ctx context.Context,
		userID string,
		parentRequestID string,
		requestID string,
	) (*repository.ReviewSessionState, error)
}

// ReviewSessionHandler 负责学生复习会话的启动、作答、结算、取消、重试和历史。
//
// 冻结文档第 17 节的复习资源全部挂在这里：启动与作答只创建状态和运行，模型结果
// 一律通过统一 AgentRun 流式入口消费，所以这两个接口返回 202 和"下一步动作"，
// 而不是等待模型完成。复习会话有自己的 conversation_type=review 会话（任务 9
// 负责的类型隔离），这里既不创建也不列出普通会话，也不接受任何会话编号参数。
type ReviewSessionHandler struct {
	service ReviewSessionService

	logger *zap.Logger
}

// NewReviewSessionHandler 创建复习会话 HTTP 处理器。
func NewReviewSessionHandler(
	reviewSessionService ReviewSessionService,
	logger *zap.Logger,
) *ReviewSessionHandler {
	return &ReviewSessionHandler{
		service: reviewSessionService,
		logger:  logger,
	}
}

type startReviewSessionRequest struct {
	// RequestID 是本次出题运行的幂等编号，由客户端生成。
	RequestID string `json:"request_id"`

	// AllowEarly 表示学生主动提前复习：计划未到期也允许开始。
	AllowEarly bool `json:"allow_early"`
}

type submitReviewAnswerRequest struct {
	// RequestID 是本次评价运行的幂等编号，由客户端生成。
	RequestID string `json:"request_id"`

	Answer string `json:"answer"`
}

type reviewSelfAssessmentRequest struct {
	SelfAssessment string `json:"self_assessment"`
}

type retryReviewRunRequest struct {
	// RequestID 是子运行（重试运行）的幂等编号，由客户端生成。
	RequestID string `json:"request_id"`
}

// reviewSessionResponse 是一场复习对外公开的全部字段。
//
// 只投影学生可见内容：题目、自己的答案、公开反馈、结论、自评和下一步动作。
// 参考答案、评分规则、评价置信度和模型内部理由在内部聚合里存在，但在这个
// 结构里没有对应的字段，也就没有序列化出去的路径。
type reviewSessionResponse struct {
	ID string `json:"id"`

	PlanID string `json:"plan_id"`

	Status string `json:"status"`

	StartStage int `json:"start_stage"`

	Result string `json:"result,omitempty"`

	ResultSource string `json:"result_source,omitempty"`

	ItemCount int `json:"item_count"`

	// CurrentItem 是学生当前要看的题；还没有题目时为空。
	CurrentItem *reviewItemResponse `json:"current_item,omitempty"`

	Items []reviewItemResponse `json:"items"`

	// ActiveRun 是正在出题或评价的运行，客户端订阅它的流式结果。
	ActiveRun *reviewRunResponse `json:"active_run,omitempty"`

	// NextAction 与 NextRequestID 告诉客户端下一步做什么；动作取值与流式
	// 事件的 next_action 共用一个词汇表。
	NextAction string `json:"next_action,omitempty"`

	NextRequestID string `json:"next_request_id,omitempty"`

	FinishedAt *time.Time `json:"finished_at,omitempty"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// reviewSessionSummaryResponse 是历史列表里的一场复习。
//
// 历史只回答"什么时候复习过、结论是什么"：题目内容、答案和反馈不随列表
// 返回，避免一次分页把全部历史作答都拉到首屏。
type reviewSessionSummaryResponse struct {
	ID string `json:"id"`

	PlanID string `json:"plan_id"`

	Status string `json:"status"`

	StartStage int `json:"start_stage"`

	Result string `json:"result,omitempty"`

	ResultSource string `json:"result_source,omitempty"`

	ItemCount int `json:"item_count"`

	FinishedAt *time.Time `json:"finished_at,omitempty"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// reviewItemResponse 是一道题对外公开的全部字段。
type reviewItemResponse struct {
	ID string `json:"id"`

	SessionID string `json:"session_id"`

	Ordinal int `json:"ordinal"`

	Difficulty string `json:"difficulty"`

	Status string `json:"status"`

	// Question 是题目文本，出题成功之前为空。
	Question string `json:"question,omitempty"`

	// Answer 是学生自己写的正式答案，评价开始之前为空。
	Answer string `json:"answer,omitempty"`

	// Feedback 是面向学生的公开反馈，评价成功之前为空。
	Feedback string `json:"feedback,omitempty"`

	Result string `json:"result,omitempty"`

	SelfAssessment string `json:"self_assessment,omitempty"`

	HintCount int `json:"hint_count"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// reviewRunResponse 是客户端要消费的那条运行。
type reviewRunResponse struct {
	ID string `json:"id"`

	RequestID string `json:"request_id"`

	Mode string `json:"mode"`

	Status string `json:"status"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

type reviewSessionListResponse struct {
	Items []reviewSessionSummaryResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

// Start 开始一场复习：只创建会话、第一题占位和出题运行。
//
// 冻结文档第 18 节的重复点击语义由仓储保证：同一计划上已经有活跃复习时返回
// 那一场，不重复创建第一题，所以同一个 request_id 也不会重复建运行。
func (h *ReviewSessionHandler) Start(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request startReviewSessionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "开始复习请求格式无效或缺少 request_id",
			},
		)
		return
	}

	planID := c.Param("plan_id")
	state, err := h.service.StartReviewSession(
		c.Request.Context(),
		userID,
		service.StartReviewInput{
			PlanID:     planID,
			RequestID:  request.RequestID,
			AllowEarly: request.AllowEarly,
		},
	)
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			planID,
			reviewSessionPlanNotFoundCode,
			err,
		)
		return
	}

	// 202：这是一个异步开始——题目由统一 AgentRun 流式接口产出。
	c.JSON(http.StatusAccepted, newReviewSessionResponse(state))
}

// List 按计划分页返回历史复习场次，最新的一场排在最前。
func (h *ReviewSessionHandler) List(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	limit, err := reviewSessionQueryInteger(c, "limit")
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			"",
			reviewSessionPlanNotFoundCode,
			err,
		)
		return
	}
	offset, err := reviewSessionQueryInteger(c, "offset")
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			"",
			reviewSessionPlanNotFoundCode,
			err,
		)
		return
	}

	planID := c.Param("plan_id")
	page, err := h.service.ListReviewSessions(
		c.Request.Context(),
		userID,
		planID,
		limit,
		offset,
	)
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			planID,
			reviewSessionPlanNotFoundCode,
			err,
		)
		return
	}

	c.JSON(http.StatusOK, newReviewSessionListResponse(page))
}

// Get 返回一场复习的详情：当前题、全部题目与下一步动作。
func (h *ReviewSessionHandler) Get(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	sessionID := c.Param("session_id")
	state, err := h.service.GetReviewSessionDetail(
		c.Request.Context(),
		userID,
		sessionID,
	)
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			sessionID,
			reviewSessionNotFoundCode,
			err,
		)
		return
	}

	c.JSON(http.StatusOK, newReviewSessionResponse(state))
}

// SubmitAnswer 提交一道题的正式答案并发起评价。
//
// 作答按题目编号寻址，但一道题只接受一次正式答案：重复提交、越权或状态不对
// 都由业务层按稳定错误拒绝，评价失败只能重试评价，不能改写原答案。
func (h *ReviewSessionHandler) SubmitAnswer(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request submitReviewAnswerRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "提交答案请求格式无效",
			},
		)
		return
	}

	itemID := c.Param("item_id")
	state, err := h.service.SubmitReviewAnswerForItem(
		c.Request.Context(),
		userID,
		itemID,
		service.SubmitReviewAnswerInput{
			Answer:    request.Answer,
			RequestID: request.RequestID,
		},
	)
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			itemID,
			reviewSessionItemNotFoundCode,
			err,
		)
		return
	}

	c.JSON(http.StatusAccepted, newReviewSessionResponse(state))
}

// SelfAssess 写入学生自评并结算整场复习。
//
// 自评是同步结算：写进去就已经有整场结论和下次复习时间，所以直接返回 200
// 和结算后的会话状态。
func (h *ReviewSessionHandler) SelfAssess(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request reviewSelfAssessmentRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "复习自评请求格式无效",
			},
		)
		return
	}

	sessionID := c.Param("session_id")
	state, err := h.service.SaveReviewSelfAssessment(
		c.Request.Context(),
		userID,
		sessionID,
		request.SelfAssessment,
	)
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			sessionID,
			reviewSessionNotFoundCode,
			err,
		)
		return
	}

	c.JSON(http.StatusOK, newReviewSessionResponse(state))
}

// Cancel 取消一场复习：终态，唯一复习位置随即释放。
//
// 取消不需要请求体：它没有版本、没有幂等编号，重复取消由仓储按状态拒绝。
func (h *ReviewSessionHandler) Cancel(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	sessionID := c.Param("session_id")
	state, err := h.service.CancelReviewSession(
		c.Request.Context(),
		userID,
		sessionID,
	)
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			sessionID,
			reviewSessionNotFoundCode,
			err,
		)
		return
	}

	c.JSON(http.StatusOK, newReviewSessionResponse(state))
}

// Retry 重试一条失败的复习运行。
//
// 路径上是失败运行的幂等编号（客户端从流式错误事件里拿到的那个），请求体里是
// 子运行的幂等编号：父运行决定补的是出题还是评价，学生不能借重试改写答案。
func (h *ReviewSessionHandler) Retry(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request retryReviewRunRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "复习重试请求格式无效或缺少 request_id",
			},
		)
		return
	}

	parentRequestID := c.Param("request_id")
	state, err := h.service.RetryReviewRunByRequestID(
		c.Request.Context(),
		userID,
		parentRequestID,
		request.RequestID,
	)
	if err != nil {
		h.writeReviewSessionError(
			c,
			userID,
			parentRequestID,
			reviewSessionRunNotFoundCode,
			err,
		)
		return
	}

	c.JSON(http.StatusAccepted, newReviewSessionResponse(state))
}

// reviewSessionQueryInteger 解析分页查询参数，缺省按 0 交给业务层补默认值。
func reviewSessionQueryInteger(c *gin.Context, name string) (int, error) {
	value := c.Query(name)
	if value == "" {
		return 0, nil
	}

	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, repository.ErrReviewSessionInvalidPagination
	}

	return parsed, nil
}

func (h *ReviewSessionHandler) writeMissingContext(c *gin.Context) {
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

// writeReviewSessionError 把复习会话业务错误映射成稳定 HTTP 响应。
//
// notFoundCode 由调用方按路由给出：越权、不存在和已删除都走同一个 404，
// 差别只在客户端看到的资源名词。
func (h *ReviewSessionHandler) writeReviewSessionError(
	c *gin.Context,
	userID string,
	resourceID string,
	notFoundCode string,
	err error,
) {
	// 准入失败先分流：额度耗尽与依赖不可用各有专属响应，既不能落进内部
	// 错误，也不能被下面的业务错误映射覆盖。
	if isAdmissionError(err) {
		writeAdmissionError(c, err)

		return
	}

	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"

	switch {
	case errors.Is(err, service.ErrInvalidReviewPlanID):
		status, code, message = http.StatusBadRequest, "invalid_review_plan_id", "复习计划编号格式无效"

	case errors.Is(err, service.ErrInvalidReviewSessionID):
		status, code, message = http.StatusBadRequest, "invalid_review_session_id", "复习会话编号格式无效"

	case errors.Is(err, service.ErrInvalidReviewItemID):
		status, code, message = http.StatusBadRequest, "invalid_review_item_id", "复习题目编号格式无效"

	case errors.Is(err, service.ErrInvalidReviewRunID):
		status, code, message = http.StatusBadRequest, "invalid_review_run_id", "复习运行编号格式无效"

	case errors.Is(err, service.ErrInvalidReviewRequestID):
		status, code, message = http.StatusBadRequest, "invalid_review_request_id", "请求编号格式无效"

	case errors.Is(err, service.ErrInvalidReviewAnswer):
		status, code, message = http.StatusBadRequest, "invalid_review_answer", "答案不能为空"

	case errors.Is(err, service.ErrInvalidReviewSelfAssessment):
		status, code, message = http.StatusBadRequest, "invalid_review_self_assessment", "自评取值只能是 mastered 或 needs_review"

	case errors.Is(err, repository.ErrReviewSessionInvalidContent):
		status, code, message = http.StatusBadRequest, "review_answer_too_large", "答案超出长度上限"

	case errors.Is(err, repository.ErrReviewSessionInvalidPagination):
		status, code, message = http.StatusBadRequest, "invalid_pagination", "分页参数超出允许范围"

	case errors.Is(err, repository.ErrReviewSessionInvalidInput):
		status, code, message = http.StatusBadRequest, "invalid_review_session_input", "复习请求参数无效"

	case errors.Is(err, service.ErrAIConversationForbidden):
		status, code, message = http.StatusForbidden, "ai_conversation_forbidden", "当前用户角色不能使用 AI 学习功能"

	case errors.Is(err, service.ErrUserDisabled):
		status, code, message = http.StatusForbidden, "user_disabled", "用户已被禁用"

	case errors.Is(err, repository.ErrReviewSessionPlanNotStartable):
		status, code, message = http.StatusConflict, "review_plan_not_startable", "复习计划已暂停，暂时不能开始复习"

	case errors.Is(err, repository.ErrReviewSessionPlanNotDue):
		status, code, message = http.StatusConflict, "review_plan_not_due", "复习计划还没有到期"

	case errors.Is(err, repository.ErrReviewSessionConflict):
		status, code, message = http.StatusConflict, "review_session_conflict", "已经有一场未结束的复习"

	case errors.Is(err, repository.ErrReviewSessionAnswerConflict):
		status, code, message = http.StatusConflict, "review_answer_conflict", "这道题已经提交过正式答案"

	case errors.Is(err, repository.ErrReviewSessionRunConflict):
		status, code, message = http.StatusConflict, "review_run_conflict", "该复习运行当前不能重试"

	case errors.Is(err, repository.ErrReviewSessionInvalidState):
		status, code, message = http.StatusConflict, "review_session_invalid_state", "当前复习状态不允许这次操作"

	case errors.Is(err, repository.ErrReviewSessionNotFound),
		errors.Is(err, repository.ErrReviewPlanNotFound),
		errors.Is(err, repository.ErrUserNotFound):
		status = http.StatusNotFound
		code = notFoundCode
		message = reviewSessionNotFoundMessage(notFoundCode)
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"review session request failed",
			zap.String("user_id", userID),
			zap.String("resource_id", resourceID),
			zap.Error(err),
		)
	}

	c.JSON(status, errorResponse{Code: code, Message: message})
}

// reviewSessionNotFoundMessage 给出与资源名词匹配的 404 提示。
func reviewSessionNotFoundMessage(code string) string {
	switch code {
	case reviewSessionPlanNotFoundCode:
		return "复习计划不存在"

	case reviewSessionItemNotFoundCode:
		return "复习题目不存在"

	case reviewSessionRunNotFoundCode:
		return "复习运行不存在"

	default:
		return "复习会话不存在"
	}
}

// newReviewSessionResponse 把内部聚合投影成公开的会话载荷。
func newReviewSessionResponse(
	state *repository.ReviewSessionState,
) reviewSessionResponse {
	if state == nil {
		return reviewSessionResponse{}
	}

	items := make([]reviewItemResponse, 0, len(state.Items))
	for index := range state.Items {
		items = append(items, newReviewItemResponse(
			&state.Items[index],
			state.Messages,
		))
	}

	response := reviewSessionResponse{
		ID:         state.Session.ID,
		PlanID:     state.Session.ReviewPlanID,
		Status:     state.Session.Status,
		StartStage: state.Session.StartStage,
		ItemCount:  state.Session.ItemCount,
		Items:      items,
		FinishedAt: state.Session.FinishedAt,
		Version:    state.Session.Version,
		CreatedAt:  state.Session.CreatedAt,
		UpdatedAt:  state.Session.UpdatedAt,
	}

	if state.Session.Result != nil {
		response.Result = *state.Session.Result
	}
	if state.Session.ResultSource != nil {
		response.ResultSource = *state.Session.ResultSource
	}

	for index := range items {
		if state.CurrentItem != nil && items[index].ID == state.CurrentItem.ID {
			current := items[index]
			response.CurrentItem = &current
		}
	}

	if state.ActiveRun != nil {
		run := newReviewRunResponse(state.ActiveRun)
		response.ActiveRun = &run
	}

	response.NextAction, response.NextRequestID = reviewSessionNextAction(state)

	return response
}

// newReviewItemResponse 投影一道题：题目、学生答案和公开反馈都从消息里取。
//
// 题目快照、参考答案、评分规则和内部理由留在聚合里，不进入载荷。
func newReviewItemResponse(
	item *model.ReviewItem,
	messages []model.Message,
) reviewItemResponse {
	response := reviewItemResponse{
		ID:         item.ID,
		SessionID:  item.ReviewSessionID,
		Ordinal:    item.Ordinal,
		Difficulty: item.Difficulty,
		Status:     item.Status,
		Question:   reviewMessageContent(messages, item.QuestionMessageID),
		Answer:     reviewMessageContent(messages, item.AnswerMessageID),
		Feedback:   reviewMessageContent(messages, item.FeedbackMessageID),
		HintCount:  item.HintCount,
		CreatedAt:  item.CreatedAt,
		UpdatedAt:  item.UpdatedAt,
	}

	if item.EvaluationResult != nil {
		response.Result = *item.EvaluationResult
	}
	if item.SelfAssessment != nil {
		response.SelfAssessment = *item.SelfAssessment
	}

	return response
}

// reviewMessageContent 按消息编号取公开文本。
//
// 未完成的题目和反馈是空内容的占位消息：占位消息存在的意义是消息序号与
// 指针关系稳定，内容为空就如实返回空，客户端据此显示"等待出题"。
func reviewMessageContent(
	messages []model.Message,
	messageID *string,
) string {
	if messageID == nil {
		return ""
	}

	for index := range messages {
		if messages[index].ID == *messageID {
			return messages[index].Content
		}
	}

	return ""
}

// newReviewRunResponse 投影运行：只给客户端订阅流所需的最小字段。
func newReviewRunResponse(run *model.AgentRun) reviewRunResponse {
	return reviewRunResponse{
		ID:        run.ID,
		RequestID: run.RequestID,
		Mode:      run.Mode,
		Status:    run.Status,
		CreatedAt: run.CreatedAt,
		UpdatedAt: run.UpdatedAt,
	}
}

// newReviewSessionListResponse 投影一页历史复习。
func newReviewSessionListResponse(
	page *repository.ReviewSessionPage,
) reviewSessionListResponse {
	items := make([]reviewSessionSummaryResponse, 0, len(page.Items))
	for index := range page.Items {
		session := page.Items[index]
		item := reviewSessionSummaryResponse{
			ID:         session.ID,
			PlanID:     session.ReviewPlanID,
			Status:     session.Status,
			StartStage: session.StartStage,
			ItemCount:  session.ItemCount,
			FinishedAt: session.FinishedAt,
			CreatedAt:  session.CreatedAt,
			UpdatedAt:  session.UpdatedAt,
		}
		if session.Result != nil {
			item.Result = *session.Result
		}
		if session.ResultSource != nil {
			item.ResultSource = *session.ResultSource
		}

		items = append(items, item)
	}

	return reviewSessionListResponse{
		Items:   items,
		Limit:   page.Limit,
		Offset:  page.Offset,
		Total:   page.Total,
		HasMore: page.HasMore,
	}
}

// reviewSessionNextAction 按会话与当前题的状态给出客户端的下一步动作。
//
// 有活跃运行（出题或评价）时下一步一定是消费它的流：题目和评价结论都只在流里
// 产出。没有活跃运行再看当前题：等待作答就作答、等待自评就自评。最后按会话状态
// 收尾：终态是完成，可重试失败要显式重试——重试的运行编号只有流式错误事件里有，
// 所以这个动作不带 next_request_id。
func reviewSessionNextAction(
	state *repository.ReviewSessionState,
) (string, string) {
	if state == nil {
		return "", ""
	}

	if state.ActiveRun != nil {
		return reviewSessionActionStream, state.ActiveRun.RequestID
	}

	if state.CurrentItem != nil {
		switch state.CurrentItem.Status {
		case model.ReviewItemStatusAwaitingAnswer:
			return service.ReviewNextActionAnswer, ""
		case model.ReviewItemStatusAwaitingSelfAssessment:
			return service.ReviewNextActionSelfAssessment, ""
		}
	}

	switch state.Session.Status {
	case model.ReviewSessionStatusCompleted,
		model.ReviewSessionStatusFailed,
		model.ReviewSessionStatusCancelled:
		return service.ReviewNextActionCompleted, ""

	case model.ReviewSessionStatusRetryableFailed:
		return reviewSessionActionRetry, ""
	}

	return "", ""
}
