package handler

import (
	"bytes"         // 扫描原始正文：重复键检测必须与真实解码同源。
	"context"       // 传递 HTTP 请求的取消信号和超时。
	"encoding/json" // 判断重试请求是否显式携带图片字段，并解析新增关键字段。
	"errors"        // 识别业务层和仓储层错误。
	"net/http"      // 使用 HTTP 状态码。
	"strings"       // 规范化重复键检测里的键名。
	"time"          // 表示会话、消息和 Agent 运行的时间字段。

	"github.com/gin-gonic/gin" // 读取请求参数并返回 JSON 响应。
	"go.uber.org/zap"          // 记录服务器内部错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造会话、消息和 Agent 运行响应。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 使用 Agent 运行结果并识别仓储错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用 AI 会话业务服务。
)

// ConversationService 定义 ConversationHandler 需要的业务能力。
type ConversationService interface {
	RenameConversation(ctx context.Context, userID, conversationID, title string, expectedVersion int) (*model.Conversation, error)

	CreateConversation(
		ctx context.Context,
		userID string,
		input service.CreateConversationInput,
	) (*model.Conversation, error)

	GetConversation(
		ctx context.Context,
		userID string,
		conversationID string,
	) (*model.Conversation, error)

	ListConversations(
		ctx context.Context,
		userID string,
		limit int,
		offset int,
	) (*service.ConversationPage, error)

	DeleteConversation(
		ctx context.Context,
		userID string,
		conversationID string,
		expectedVersion int,
	) (*model.Conversation, error)

	AskConversation(
		ctx context.Context,
		userID string,
		conversationID string,
		input service.AskConversationInput,
	) (*repository.AgentRunTurn, error)

	ListMessages(
		ctx context.Context,
		userID string,
		conversationID string,
		limit int,
		offset int,
	) (*service.ConversationMessagePage, error)

	GetAgentRun(
		ctx context.Context,
		userID string,
		requestID string,
	) (*repository.AgentRunTurn, error)

	RetryAgentRun(
		ctx context.Context,
		userID string,
		parentRequestID string,
		input service.RetryAgentRunInput,
	) (*repository.AgentRunTurn, error)
}

// ConversationHandler 负责 AI 会话相关的 HTTP 请求与响应。
type ConversationHandler struct {
	conversationService ConversationService

	logger *zap.Logger
}

// NewConversationHandler 创建 AI 会话 HTTP 处理器。
func NewConversationHandler(
	conversationService ConversationService,
	logger *zap.Logger,
) *ConversationHandler {
	return &ConversationHandler{
		conversationService: conversationService,
		logger:              logger,
	}
}

type createConversationRequest struct {
	Title *string `json:"title"`

	Subject *string `json:"subject"`

	EducationStage *string `json:"education_stage"`
}

type deleteConversationRequest struct {
	ExpectedVersion *int `json:"expected_version"`
}

type renameConversationRequest struct {
	Title           *string `json:"title"`
	ExpectedVersion *int    `json:"expected_version"`
}

// errCriticalFieldInvalid 是新增关键字段的形状错误（省略是合法的，只有
// 显式 null、非字符串与无法解码才是错误）。
var errCriticalFieldInvalid = errors.New("critical request field invalid")

// decodeCriticalString 解析新增关键字段：
//
//   - 字段不存在（长度为 0）⇒ nil，表示"省略"；
//   - 字符串 ⇒ 指向该字符串；
//   - 显式 null、数字、对象、数组、布尔 ⇒ 固定拒绝。
//
// 注意 encoding/json 把 null 解成零值且不报错，因此必须**先**判 null。
func decodeCriticalString(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, errCriticalFieldInvalid
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, errCriticalFieldInvalid
	}
	return &value, nil
}

// criticalRequestKeys 是任务 15 新增的关键字段（固定键名）。
var criticalRequestKeys = []string{"answer_mode", "source_run_id"}

// canonicalCriticalKey 把顶层键名归到**固定关键键名**。
//
// 判定与 `encoding/json` 的结构体字段匹配一致：都用 EqualFold（Unicode 简单
// 大小写折叠），因此 `answer_mode` / `Answer_Mode` / `ANSWER_MODE` 以及带长 s 的
// `anſwer_mode` 都归到同一个键；不认识的键返回空串。
func canonicalCriticalKey(key string) string {
	for _, candidate := range criticalRequestKeys {
		if strings.EqualFold(key, candidate) {
			return candidate
		}
	}
	return ""
}

// scanDuplicateCriticalKeys 用标准库解码器遍历**顶层对象**，找出新增关键字段
// 的重复出现。
//
// 必须与真实解码同源：encoding/json 对结构体字段名的匹配是**大小写不敏感**的，
// 且 key 里的 \uXXXX 转义会被解码。因此这里用 json.Decoder.Token() 取**已解码**
// 的 key，再用 EqualFold 比较——转义同名键（"answer\u005fmode"）与大小写别名
// （"Answer_Mode"）都会被识别成同一个键，不会被后续结构体解码悄悄覆盖。
func scanDuplicateCriticalKeys(raw []byte) (string, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))

	opening, err := decoder.Token()
	if err != nil {
		return "", false
	}
	if delimiter, ok := opening.(json.Delim); !ok || delimiter != '{' {
		return "", false
	}

	counts := map[string]int{}

	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return "", false
		}
		key, ok := token.(string)
		if !ok {
			return "", false
		}

		normalized := canonicalCriticalKey(key)
		if normalized != "" {
			counts[normalized]++
			if counts[normalized] > 1 {
				return normalized, true
			}
		}

		// 跳过该键对应的值（可能是任意嵌套结构）。
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			return "", false
		}
	}
	return "", false
}

type askConversationRequest struct {
	RequestID string `json:"request_id"`

	Content string `json:"content"`

	MemorySearchMode string `json:"memory_search_mode"`

	// ImageIDs 是按语义顺序携带的图片编号；缺失、null 与空数组都表示纯文本
	// 提问，具体校验与规范化由业务层负责。
	ImageIDs []string `json:"image_ids"`

	// AnswerMode 与 SourceRunID 是任务 15 新增的关键字段，都用 RawMessage：
	// 只有原始 JSON 才能区分"省略"（字段不存在）与"显式 null"，而这两者语义不同。
	// 具体形状判定见 decodeCriticalString。
	AnswerMode json.RawMessage `json:"answer_mode"`

	SourceRunID json.RawMessage `json:"source_run_id"`
}

type retryAgentRunRequest struct {
	RequestID string `json:"request_id"`

	// ImageIDs 只用于判断请求是否显式携带图片字段：重试不接受任何图片编号，
	// 原始内容不解析、不规范化、不记录也不回显。
	ImageIDs json.RawMessage `json:"image_ids"`
}

type conversationResponse struct {
	ID string `json:"id"`

	UserID string `json:"user_id"`

	Title *string `json:"title"`

	Subject *string `json:"subject"`

	EducationStage *string `json:"education_stage"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`

	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

type conversationListResponse struct {
	Items []conversationResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

type conversationMessageResponse struct {
	ID string `json:"id"`

	ConversationID string `json:"conversation_id"`

	SequenceNumber int64 `json:"sequence_number"`

	Role string `json:"role"`

	Content string `json:"content"`

	Status string `json:"status"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`

	// Images 只在用户消息确实绑定图片时出现；纯文字消息省略该字段。
	Images []conversationMessageImageResponse `json:"images,omitempty"`

	// VisionAnalysis 原样携带已持久化分析对象；纯文字消息省略该字段。
	VisionAnalysis json.RawMessage `json:"vision_analysis,omitempty"`

	// Run 是该消息所属运行的已持久化事实投影，只挂在助手消息上。
	// 旧运行的未知字段保持 null，不伪装成已知零值。
	Run *runFactsResponse `json:"run,omitempty"`
}

// conversationMessageImageResponse 是历史接口可返回的图片基础元数据。
//
// 对象键、摘要、删除原因、租约和内部生命周期状态都不进入该结构。
type conversationMessageImageResponse struct {
	ID string `json:"id"`

	Ordinal int `json:"ordinal"`

	OriginalFilename string `json:"original_filename"`

	MIMEType string `json:"mime_type"`

	SizeBytes int64 `json:"size_bytes"`

	Width int `json:"width"`

	Height int `json:"height"`

	Availability string `json:"availability"`
}

type conversationMessageListResponse struct {
	Items []conversationMessageResponse `json:"items"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	Total int64 `json:"total"`

	HasMore bool `json:"has_more"`
}

// runFactsResponse 是运行级事实的**公开投影**。
//
// 双路径字段都是指针且**不加 omitempty**：nil 序列化为 null，表示"未知"
// （旧运行、历史无持久化依据的字段），与"已知为零"（0 / false）严格区分。
type runFactsResponse struct {
	// RunID 只在**历史投影**里出现（消息侧需要知道自己属于哪次运行）；
	// 取得该事实的那条查询同时取回它，不额外再查一次。
	RunID string `json:"run_id,omitempty"`

	HasRetry bool `json:"has_retry"`

	RequestID string `json:"request_id"`

	Status string `json:"status"`

	AnswerMode *string `json:"answer_mode"`

	ResultKind *string `json:"result_kind"`

	ExecutionPath *string `json:"execution_path"`

	UpgradedFromSimple *bool `json:"upgraded_from_simple"`

	CheckStrength *string `json:"check_strength"`

	TerminationReason *string `json:"termination_reason"`

	SourceRunID *string `json:"source_run_id"`

	SolverTurnsStarted *int `json:"solver_turns_started"`

	ModelRequestsStarted *int `json:"model_requests_started"`

	ToolCallsStarted *int `json:"tool_calls_started"`

	VerificationTurnsStarted *int `json:"verification_turns_started"`

	RevisionCount *int `json:"revision_count"`

	ChargedTokens *int64 `json:"charged_tokens"`

	UsageEstimated *bool `json:"usage_estimated"`

	ConfigVersion *string `json:"config_version"`

	PromptVersion *string `json:"prompt_version"`

	SchemaVersion *string `json:"schema_version"`

	ProtocolVersion *string `json:"protocol_version"`
}

// newMessageHistoryRunFactsResponse 把仓储的运行事实投影成公开响应。
func newMessageHistoryRunFactsResponse(
	facts *repository.MessageHistoryRunFacts,
) *runFactsResponse {
	if facts == nil {
		return nil
	}
	return &runFactsResponse{
		RunID:                    facts.RunID,
		HasRetry:                 facts.HasRetry,
		RequestID:                facts.RequestID,
		Status:                   facts.Status,
		AnswerMode:               facts.AnswerMode,
		ResultKind:               facts.ResultKind,
		ExecutionPath:            facts.ExecutionPath,
		UpgradedFromSimple:       facts.UpgradedFromSimple,
		CheckStrength:            facts.CheckStrength,
		TerminationReason:        facts.TerminationReason,
		SourceRunID:              facts.SourceRunID,
		SolverTurnsStarted:       facts.SolverTurnsStarted,
		ModelRequestsStarted:     facts.ModelRequestsStarted,
		ToolCallsStarted:         facts.ToolCallsStarted,
		VerificationTurnsStarted: facts.VerificationTurnsStarted,
		RevisionCount:            facts.RevisionCount,
		ChargedTokens:            facts.ChargedTokens,
		UsageEstimated:           facts.UsageEstimated,
		ConfigVersion:            facts.ConfigVersion,
		PromptVersion:            facts.PromptVersion,
		SchemaVersion:            facts.SchemaVersion,
		ProtocolVersion:          facts.ProtocolVersion,
	}
}

type agentRunResponse struct {
	ID string `json:"id"`

	ConversationID string `json:"conversation_id"`

	Mode string `json:"mode"`

	MemorySearchMode string `json:"memory_search_mode"`

	UserMessageID *string `json:"user_message_id"`

	AssistantMessageID *string `json:"assistant_message_id"`

	SideInteractionID *string `json:"side_interaction_id,omitempty"`

	RetryOfRunID *string `json:"retry_of_run_id,omitempty"`

	HasRetry bool `json:"has_retry"`

	RequestID string `json:"request_id"`

	Status string `json:"status"`

	StartedAt *time.Time `json:"started_at"`

	FinishedAt *time.Time `json:"finished_at"`

	ErrorCode *string `json:"error_code"`

	Version int `json:"version"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`

	// 任务 15：实际持久化的双路径事实。
	//
	// 全部为指针且**不加 omitempty**：NULL 序列化为 null＝**未知**（旧运行、
	// 尚未完成的运行），而**已知的 0 / false 原样保留**，不会被误当成未知。
	AnswerMode *string `json:"answer_mode"`

	ResultKind *string `json:"result_kind"`

	ExecutionPath *string `json:"execution_path"`

	UpgradedFromSimple *bool `json:"upgraded_from_simple"`

	CheckStrength *string `json:"check_strength"`

	TerminationReason *string `json:"termination_reason"`

	SourceRunID *string `json:"source_run_id"`

	SolverTurnsStarted *int `json:"solver_turns_started"`

	ModelRequestsStarted *int `json:"model_requests_started"`

	ToolCallsStarted *int `json:"tool_calls_started"`

	VerificationTurnsStarted *int `json:"verification_turns_started"`

	RevisionCount *int `json:"revision_count"`

	ChargedTokens *int64 `json:"charged_tokens"`

	UsageEstimated *bool `json:"usage_estimated"`

	ConfigVersion *string `json:"config_version"`

	PromptVersion *string `json:"prompt_version"`

	SchemaVersion *string `json:"schema_version"`

	ProtocolVersion *string `json:"protocol_version"`
}

// agentRunImageResponse 是主线运行响应里的用户消息图片元数据。
//
// 只暴露展示必需的七个字段：对象键、摘要、内部生命周期状态、到期与删除时间、
// 清理租约、乐观版本以及任何预览或读取地址都不在这里，也不复用图片管理接口
// 的响应结构，避免两处契约一起漂移。
type agentRunImageResponse struct {
	ID string `json:"id"`

	Ordinal int `json:"ordinal"`

	OriginalFilename string `json:"original_filename"`

	MIMEType string `json:"mime_type"`

	SizeBytes int64 `json:"size_bytes"`

	Width int `json:"width"`

	Height int `json:"height"`
}

type agentRunTurnResponse struct {
	UserMessage conversationMessageResponse `json:"user_message"`

	AssistantMessage conversationMessageResponse `json:"assistant_message"`

	Run agentRunResponse `json:"run"`

	// Images 只在用户消息确实带图片时出现；纯文本消息保持省略，响应体与
	// 图片功能上线前完全一致。
	Images []agentRunImageResponse `json:"images,omitempty"`

	// ImageClarification 只在这条运行产生过图片澄清时出现，是 SSE 最后一帧
	// 丢失后恢复澄清编号与状态的唯一入口。没有澄清的运行保持省略，纯文字、
	// sufficient 与 needs_reupload 的响应体与接入澄清之前逐字节一致。
	ImageClarification *imageClarificationSnapshotResponse `json:"image_clarification,omitempty"`
}

// Create 创建当前用户的一条 AI 学习会话。
func (h *ConversationHandler) Create(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	var request createConversationRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "创建会话请求格式无效",
			},
		)
		return
	}

	conversation, err := h.conversationService.CreateConversation(
		c.Request.Context(),
		userID,
		service.CreateConversationInput{
			Title:          request.Title,
			Subject:        request.Subject,
			EducationStage: request.EducationStage,
		},
	)
	if err != nil {
		h.writeConversationError(c, userID, "", err)
		return
	}

	c.JSON(
		http.StatusCreated,
		newConversationResponse(conversation),
	)
}

// Get 查询当前用户拥有的一条 AI 学习会话。
func (h *ConversationHandler) Get(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	conversationID := c.Param("conversation_id")

	conversation, err := h.conversationService.GetConversation(
		c.Request.Context(),
		userID,
		conversationID,
	)
	if err != nil {
		h.writeConversationError(c, userID, conversationID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		newConversationResponse(conversation),
	)
}

// List 分页查询当前用户的 AI 学习会话。
func (h *ConversationHandler) List(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_pagination",
				Message: "分页参数必须是整数",
			},
		)
		return
	}

	page, err := h.conversationService.ListConversations(
		c.Request.Context(),
		userID,
		limit,
		offset,
	)
	if err != nil {
		h.writeConversationError(c, userID, "", err)
		return
	}

	c.JSON(
		http.StatusOK,
		conversationListResponse{
			Items:   newConversationResponses(page.Items),
			Limit:   page.Limit,
			Offset:  page.Offset,
			Total:   page.Total,
			HasMore: page.HasMore,
		},
	)
}

// Delete 根据版本号软删除当前用户的一条 AI 学习会话。
func (h *ConversationHandler) Delete(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	var request deleteConversationRequest
	if err := c.ShouldBindJSON(&request); err != nil ||
		request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "删除会话请求格式无效或缺少 expected_version",
			},
		)
		return
	}

	conversationID := c.Param("conversation_id")

	conversation, err := h.conversationService.DeleteConversation(
		c.Request.Context(),
		userID,
		conversationID,
		*request.ExpectedVersion,
	)
	if err != nil {
		h.writeConversationError(c, userID, conversationID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		newConversationResponse(conversation),
	)
}

// Rename 使用原会话编号与乐观锁版本更新标题。
func (h *ConversationHandler) Rename(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}
	var request renameConversationRequest
	if err := c.ShouldBindJSON(&request); err != nil || request.Title == nil || request.ExpectedVersion == nil {
		c.JSON(http.StatusBadRequest, errorResponse{Code: "invalid_request", Message: "重命名请求必须包含 title 和 expected_version"})
		return
	}
	conversationID := c.Param("conversation_id")
	updated, err := h.conversationService.RenameConversation(c.Request.Context(), userID, conversationID, *request.Title, *request.ExpectedVersion)
	if err != nil {
		h.writeConversationError(c, userID, conversationID, err)
		return
	}
	c.JSON(http.StatusOK, newConversationResponse(updated))
}

// Ask 接收用户问题并创建一条等待执行的 Agent 运行。
func (h *ConversationHandler) Ask(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	// 先取原始正文：新增关键字段**不能**被重复键静默覆盖，而重复检测必须
	// 与真实解码同源（见 scanDuplicateCriticalKeys）。
	raw, err := c.GetRawData()
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "提问请求格式无效",
			},
		)
		return
	}

	if duplicate, found := scanDuplicateCriticalKeys(raw); found {
		_ = duplicate
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "duplicate_request_field",
				Message: "提问请求包含重复字段",
			},
		)
		return
	}

	var request askConversationRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "提问请求格式无效",
			},
		)
		return
	}

	answerMode, err := decodeCriticalString(request.AnswerMode)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_answer_mode",
				Message: "回答模式无效",
			},
		)
		return
	}

	sourceRunID, err := decodeCriticalString(request.SourceRunID)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_source_run_id",
				Message: "来源运行编号无效",
			},
		)
		return
	}

	conversationID := c.Param("conversation_id")

	turn, err := h.conversationService.AskConversation(
		c.Request.Context(),
		userID,
		conversationID,
		service.AskConversationInput{
			RequestID:        request.RequestID,
			Content:          request.Content,
			MemorySearchMode: request.MemorySearchMode,
			ImageIDs:         request.ImageIDs,
			AnswerMode:       answerMode,
			SourceRunID:      sourceRunID,
		},
	)
	if err != nil {
		h.writeConversationError(c, userID, conversationID, err)
		return
	}

	c.JSON(
		http.StatusAccepted,
		newAgentRunTurnResponse(turn),
	)
}

// ListMessages 分页查询一条会话的消息历史。
func (h *ConversationHandler) ListMessages(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	limit, offset, err := parseCoursePagination(c)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_pagination",
				Message: "分页参数必须是整数",
			},
		)
		return
	}

	conversationID := c.Param("conversation_id")

	page, err := h.conversationService.ListMessages(
		c.Request.Context(),
		userID,
		conversationID,
		limit,
		offset,
	)
	if err != nil {
		h.writeConversationError(c, userID, conversationID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		conversationMessageListResponse{
			Items:   newConversationMessageResponses(page.Items),
			Limit:   page.Limit,
			Offset:  page.Offset,
			Total:   page.Total,
			HasMore: page.HasMore,
		},
	)
}

// GetRun 根据 request_id 查询一次 Agent 运行的最新状态。
func (h *ConversationHandler) GetRun(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	requestID := c.Param("request_id")

	turn, err := h.conversationService.GetAgentRun(
		c.Request.Context(),
		userID,
		requestID,
	)
	if err != nil {
		h.writeConversationError(c, userID, requestID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		newAgentRunTurnResponse(turn),
	)
}

// Retry 为失败或取消的主线运行创建一条新的待执行运行。
func (h *ConversationHandler) Retry(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingConversationContext(c)
		return
	}

	var request retryAgentRunRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "重试请求格式无效",
			},
		)
		return
	}

	// 重试不接受图片编号：字段一旦显式出现就拒绝，null、空数组、非数组或任何
	// 其他取值都不例外。只判断是否出现，原始内容既不解析也不回显。
	if len(request.ImageIDs) > 0 {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_image_ids",
				Message: "主动重试不能重新指定图片",
			},
		)
		return
	}

	parentRequestID := c.Param("request_id")
	turn, err := h.conversationService.RetryAgentRun(
		c.Request.Context(),
		userID,
		parentRequestID,
		service.RetryAgentRunInput{
			RequestID: request.RequestID,
		},
	)
	if err != nil {
		h.writeConversationError(c, userID, parentRequestID, err)
		return
	}

	c.JSON(
		http.StatusAccepted,
		newAgentRunTurnResponse(turn),
	)
}

func (h *ConversationHandler) writeMissingConversationContext(
	c *gin.Context,
) {
	h.logger.Error("user ID missing from request context")

	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "missing_context",
			Message: "用户上下文不存在",
		},
	)
}

func (h *ConversationHandler) writeConversationError(
	c *gin.Context,
	userID string,
	resourceID string,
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
	case errors.Is(err, service.ErrInvalidConversationID):
		status = http.StatusBadRequest
		code = "invalid_conversation_id"
		message = "会话编号格式无效"

	case errors.Is(err, service.ErrInvalidConversationTitle),
		errors.Is(err, service.ErrInvalidConversationSubject),
		errors.Is(err, service.ErrInvalidConversationEducationStage):
		status = http.StatusBadRequest
		code = "invalid_conversation_metadata"
		message = "会话标题、学科或学习阶段格式无效"

	case errors.Is(err, service.ErrInvalidConversationPagination):
		status = http.StatusBadRequest
		code = "invalid_pagination"
		message = "分页参数超出允许范围"

	case errors.Is(err, service.ErrInvalidConversationVersion):
		status = http.StatusBadRequest
		code = "invalid_conversation_version"
		message = "会话版本必须是有效的正整数"

	case errors.Is(err, service.ErrInvalidAgentRequestID):
		status = http.StatusBadRequest
		code = "invalid_agent_request_id"
		message = "请求编号格式无效"

	case errors.Is(err, service.ErrInvalidConversationMessage):
		status = http.StatusBadRequest
		code = "invalid_conversation_message"
		message = "问题内容不能为空或超过长度限制"

	case errors.Is(err, service.ErrInvalidMemorySearchMode):
		status = http.StatusBadRequest
		code = "invalid_memory_search_mode"
		message = "记忆检索模式必须是 off、auto 或 force"

	case errors.Is(err, service.ErrInvalidConversationImageIDs),
		errors.Is(err, repository.ErrInvalidAIImageInput):

		// 图片编号非法、超量、重复，以及仓储在访问数据库之前就拒绝的输入，
		// 统一按请求格式错误返回，不回显是哪一个编号或哪一条规则出了问题。
		status = http.StatusBadRequest
		code = "invalid_image_ids"
		message = "图片编号格式无效或超出允许范围"

	case errors.Is(err, service.ErrInvalidAnswerMode):
		status = http.StatusBadRequest
		code = "invalid_answer_mode"
		message = "回答模式必须是 auto、concise 或 deep"

	case errors.Is(err, service.ErrInvalidSourceRunID):
		status = http.StatusBadRequest
		code = "invalid_source_run_id"
		message = "来源运行编号必须是合法的运行编号"

	case errors.Is(err, service.ErrDualPathUnavailable):
		// 请求事实要求双路径新能力，但当前不可用：固定 503，**不**回落旧路径执行。
		status = http.StatusServiceUnavailable
		code = "dual_path_unavailable"
		message = "双路径回答功能暂时不可用，请稍后重试"

	case errors.Is(err, repository.ErrClarificationSourceInvalid):
		// 越权、不存在、跨会话、软删、非补问：统一不可用，
		// 不泄露来源是否存在、属于谁。
		status = http.StatusNotFound
		code = "clarification_source_unavailable"
		message = "所引用的补问来源不可用"

	case errors.Is(err, repository.ErrClarificationChainCycle):
		status = http.StatusBadRequest
		code = "clarification_chain_cycle"
		message = "补问来源关系不合法"

	case errors.Is(err, repository.ErrClarificationChainTooDeep):
		status = http.StatusBadRequest
		code = "clarification_chain_too_deep"
		message = "补问来源层数超出允许范围"

	case errors.Is(err, repository.ErrClarificationChainOutOfContext):
		status = http.StatusBadRequest
		code = "clarification_chain_out_of_context"
		message = "补问来源超出本次可加载的历史范围"

	case errors.Is(err, repository.ErrAgentRunAdmissionTimeout):
		// 创建事务在串行点等待超过有界上限：可重试，带 Retry-After。
		c.Header("Retry-After", "1")
		status = http.StatusServiceUnavailable
		code = "agent_run_admission_timeout"
		message = "请求正在处理中，请稍后重试"

	case errors.Is(err, repository.ErrAgentRunCommitOutcomeUnknown):
		// 提交结果未知：不谎报成功也不谎报失败，交由后续读取权威状态。
		status = http.StatusServiceUnavailable
		code = "run_outcome_unknown"
		message = "本次回答状态暂时无法确认，请稍后在历史中查看"

	case errors.Is(err, service.ErrAIConversationForbidden):
		status = http.StatusForbidden
		code = "ai_conversation_forbidden"
		message = "当前用户角色不能使用 AI 学习功能"

	case errors.Is(err, service.ErrUserDisabled):
		status = http.StatusForbidden
		code = "user_disabled"
		message = "用户已被禁用"

	case errors.Is(err, repository.ErrUserNotFound):
		status = http.StatusNotFound
		code = "user_not_found"
		message = "用户不存在"

	case errors.Is(err, repository.ErrConversationNotFound):
		status = http.StatusNotFound
		code = "conversation_not_found"
		message = "会话不存在"

	case errors.Is(err, repository.ErrAgentRunNotFound):
		status = http.StatusNotFound
		code = "agent_run_not_found"
		message = "Agent 运行记录不存在"

	case errors.Is(err, repository.ErrAIImageNotFound):

		// 图片不存在与图片不属于当前用户共用同一响应：错误详情不得泄露
		// 图片是否属于其他用户，避免形成所有权枚举侧信道。
		status = http.StatusNotFound
		code = "ai_image_not_found"
		message = "图片不存在"

	case errors.Is(err, repository.ErrConversationUpdateConflict):
		status = http.StatusConflict
		code = "conversation_update_conflict"
		message = "会话已被修改或删除，请刷新后重试"

	case errors.Is(err, repository.ErrConversationActiveRunConflict):
		status = http.StatusConflict
		code = "conversation_has_active_run"
		message = "会话仍有进行中的 AI 运行，请等待结束后再删除"

	case errors.Is(err, repository.ErrAgentRunActiveConflict):

		// 会话已有活跃主线运行时用新的 request_id 再次提问：唯一索引拒绝了第二个
		// 运行，这里按业务冲突返回，不落到内部错误，也不回显索引名或数据库报错。
		status = http.StatusConflict
		code = "conversation_has_active_run"
		message = "同一会话已有进行中的 AI 回答，请等待结束后再提问"

	case errors.Is(err, repository.ErrAgentRunRequestConflict):
		status = http.StatusConflict
		code = "agent_request_conflict"
		message = "请求编号已经被其他提问使用"

	case errors.Is(err, repository.ErrAgentRunRetryNotAllowed):
		status = http.StatusConflict
		code = "agent_run_not_retryable"
		message = "该运行当前不可重试"

	case errors.Is(err, repository.ErrAgentRunRetryConflict):
		status = http.StatusConflict
		code = "agent_run_retry_conflict"
		message = "该运行已经创建过重试"

	case errors.Is(err, repository.ErrAIImageExpired):

		// 过期图片是可以用新上传解决的冲突，与"当前状态不允许绑定"分开返回，
		// 让客户端知道该重新上传而不是反复重试同一次提问。
		status = http.StatusConflict
		code = "ai_image_expired"
		message = "图片已过期，请重新上传后再提问"

	case errors.Is(err, repository.ErrAIImageNotBindable),
		errors.Is(err, repository.ErrAIImageStateConflict):
		status = http.StatusConflict
		code = "ai_image_unavailable"
		message = "图片当前不可用于提问"
	}

	if status == http.StatusInternalServerError {
		h.logger.Error(
			"AI conversation request failed",
			zap.String("user_id", userID),
			zap.String("resource_id", resourceID),
			zap.Error(err),
		)
	}

	c.JSON(
		status,
		errorResponse{
			Code:    code,
			Message: message,
		},
	)
}

func newConversationResponse(
	conversation *model.Conversation,
) conversationResponse {
	return conversationResponse{
		ID:             conversation.ID,
		UserID:         conversation.UserID,
		Title:          conversation.Title,
		Subject:        conversation.Subject,
		EducationStage: conversation.EducationStage,
		Version:        conversation.Version,
		CreatedAt:      conversation.CreatedAt,
		UpdatedAt:      conversation.UpdatedAt,
		DeletedAt:      conversation.DeletedAt,
	}
}

func newConversationResponses(
	conversations []model.Conversation,
) []conversationResponse {
	responses := make(
		[]conversationResponse,
		0,
		len(conversations),
	)

	for index := range conversations {
		responses = append(
			responses,
			newConversationResponse(&conversations[index]),
		)
	}

	return responses
}

func newConversationMessageResponse(
	message *model.Message,
) conversationMessageResponse {
	return conversationMessageResponse{
		ID:             message.ID,
		ConversationID: message.ConversationID,
		SequenceNumber: message.SequenceNumber,
		Role:           message.Role,
		Content:        message.Content,
		Status:         message.Status,
		Version:        message.Version,
		CreatedAt:      message.CreatedAt,
		UpdatedAt:      message.UpdatedAt,
	}
}

// newConversationMessageHistoryResponse 把安全历史项映射为对外响应。
//
// 助手消息不返回图片与分析字段；纯文字消息省略这两个可选字段，保持旧响应形状。
func newConversationMessageHistoryResponse(
	item *repository.MessageHistoryItem,
) conversationMessageResponse {
	response := newConversationMessageResponse(&item.Message)
	response.Run = newMessageHistoryRunFactsResponse(item.Run)

	if item.Message.Role != "user" {
		return response
	}

	if len(item.Images) > 0 {
		images := make(
			[]conversationMessageImageResponse,
			0,
			len(item.Images),
		)
		for index := range item.Images {
			image := item.Images[index]
			images = append(
				images,
				conversationMessageImageResponse{
					ID:               image.ID,
					Ordinal:          image.Ordinal,
					OriginalFilename: image.OriginalFilename,
					MIMEType:         image.MIMEType,
					SizeBytes:        image.SizeBytes,
					Width:            image.Width,
					Height:           image.Height,
					Availability:     image.Availability,
				},
			)
		}
		response.Images = images
	}

	if len(item.VisionAnalysis) > 0 {
		response.VisionAnalysis = item.VisionAnalysis
	}

	return response
}

func newConversationMessageResponses(
	messages []repository.MessageHistoryItem,
) []conversationMessageResponse {
	responses := make(
		[]conversationMessageResponse,
		0,
		len(messages),
	)

	for index := range messages {
		responses = append(
			responses,
			newConversationMessageHistoryResponse(&messages[index]),
		)
	}

	return responses
}

func newAgentRunTurnResponse(
	turn *repository.AgentRunTurn,
) agentRunTurnResponse {
	return agentRunTurnResponse{
		UserMessage: newConversationMessageResponse(
			&turn.UserMessage,
		),
		AssistantMessage: newConversationMessageResponse(
			&turn.AssistantMessage,
		),
		Run:    newAgentRunResponse(&turn.Run),
		Images: newAgentRunImageResponses(turn.Images),

		ImageClarification: newImageClarificationSnapshotResponses(
			turn.Clarification,
		),
	}
}

// newAgentRunImageResponses 把用户消息的图片快照转换为安全响应列表。
//
// ordinal 按仓储给出的顺序从 1 开始编号，与 message_images.ordinal 一致；
// 没有图片时返回 nil，让 omitempty 省略整个字段。这里只读取运行结果里已经
// 取回的元数据，不访问对象存储，也不查询任何可用性或预览地址。
func newAgentRunImageResponses(
	images []model.AIImage,
) []agentRunImageResponse {
	if len(images) == 0 {
		return nil
	}

	responses := make([]agentRunImageResponse, 0, len(images))
	for index := range images {
		image := &images[index]

		responses = append(responses, agentRunImageResponse{
			ID:               image.ID,
			Ordinal:          index + 1,
			OriginalFilename: image.OriginalFilename,
			MIMEType:         image.MIMEType,
			SizeBytes:        image.SizeBytes,
			Width:            image.Width,
			Height:           image.Height,
		})
	}

	return responses
}

// newAgentRunResponse 将主线或旁路 AgentRun 转换为统一运行摘要。
func newAgentRunResponse(run *model.AgentRun) agentRunResponse {
	return agentRunResponse{
		ID:                 run.ID,
		ConversationID:     run.ConversationID,
		Mode:               run.Mode,
		MemorySearchMode:   run.MemorySearchMode,
		UserMessageID:      run.UserMessageID,
		AssistantMessageID: run.AssistantMessageID,
		SideInteractionID:  run.SideInteractionID,
		RetryOfRunID:       run.RetryOfRunID,
		HasRetry:           run.HasRetry,
		RequestID:          run.RequestID,
		Status:             run.Status,
		StartedAt:          run.StartedAt,
		FinishedAt:         run.FinishedAt,
		ErrorCode:          run.ErrorCode,
		Version:            run.Version,
		CreatedAt:          run.CreatedAt,
		UpdatedAt:          run.UpdatedAt,

		// 双路径事实逐项直拷：nil 保持 nil（未知），已知的 0/false 原样保留。
		AnswerMode:               run.AnswerMode,
		ResultKind:               run.ResultKind,
		ExecutionPath:            run.ExecutionPath,
		UpgradedFromSimple:       run.UpgradedFromSimple,
		CheckStrength:            run.CheckStrength,
		TerminationReason:        run.TerminationReason,
		SourceRunID:              run.SourceRunID,
		SolverTurnsStarted:       run.SolverTurnsStarted,
		ModelRequestsStarted:     run.ModelRequestsStarted,
		ToolCallsStarted:         run.ToolCallsStarted,
		VerificationTurnsStarted: run.VerificationTurnsStarted,
		RevisionCount:            run.RevisionCount,
		ChargedTokens:            run.ChargedTokens,
		UsageEstimated:           run.UsageEstimated,
		ConfigVersion:            run.ConfigVersion,
		PromptVersion:            run.PromptVersion,
		SchemaVersion:            run.SchemaVersion,
		ProtocolVersion:          run.ProtocolVersion,
	}
}
