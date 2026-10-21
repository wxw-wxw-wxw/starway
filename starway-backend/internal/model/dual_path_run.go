package model

import "time" // 表示轻量步骤的创建时间。

// 任务 11–14：主路径运行元数据与轻量步骤的受控常量。
//
// 这些字面量与迁移 `20261011000000_extend_agent_runs_for_dual_path.sql` 里的
// CHECK 约束、以及 Python 端 `agent/dual_path/types.py` 的受控字面量一一对应：
// 回答模式是表达偏好，与 mode（main/side/review_*）和预算的 main/side 是三个
// 互不顶替的维度。
const (
	// AnswerModeAuto 表示按题目需要展开的默认表达偏好。
	AnswerModeAuto = "auto"

	// AnswerModeConcise 表示尽量精简篇幅的表达偏好。
	AnswerModeConcise = "concise"

	// AnswerModeDeep 表示完整推导与充分解释的表达偏好。
	AnswerModeDeep = "deep"

	// ExecutionPathSimpleWorkflow 表示本次运行实际走简化路径。
	ExecutionPathSimpleWorkflow = "simple_workflow"

	// ExecutionPathAgent 表示本次运行实际走完整智能体路径。
	ExecutionPathAgent = "agent"

	// AgentRunResultKindAnswer 表示本次运行真实发布了正式答案。
	AgentRunResultKindAnswer = "answer"

	// AgentRunResultKindClarification 表示本次运行真实产出了通用补问。
	AgentRunResultKindClarification = "clarification"

	// CheckStrengthStructure 表示只完成结构级检查。
	CheckStrengthStructure = "structure"

	// CheckStrengthDeterministic 表示完成程序确定性核对。
	CheckStrengthDeterministic = "deterministic"

	// CheckStrengthSemantic 表示完成真实语义核查（只可能来自完整智能体路径）。
	CheckStrengthSemantic = "semantic"

	// TerminationReasonAnswerReleased 表示运行以正式答案结束。
	TerminationReasonAnswerReleased = "answer_released"

	// TerminationReasonClarificationReleased 表示运行以通用补问结束。
	TerminationReasonClarificationReleased = "clarification_released"

	// TerminationReasonBudgetExhausted 表示运行因预算耗尽终止。
	TerminationReasonBudgetExhausted = "budget_exhausted"

	// TerminationReasonDeadlineReached 表示运行因总期限到达终止。
	TerminationReasonDeadlineReached = "deadline_reached"

	// TerminationReasonUpstreamFailure 表示运行因上游受控失败终止。
	TerminationReasonUpstreamFailure = "upstream_failure"

	// TerminationReasonCancelled 表示运行被取消。
	TerminationReasonCancelled = "cancelled"

	// TerminationReasonRunClosed 表示运行因运行被关闭终止。
	TerminationReasonRunClosed = "run_closed"
)

// 轻量步骤的受控角色、阶段、动作与状态（与 Python `ProgressRole`／
// `ProgressStage` 及行动判别联合的字面量一致）。
const (
	AgentRunStepRoleClassifier = "classifier"

	AgentRunStepRoleSimpleGenerator = "simple_generator"

	AgentRunStepRoleSolver = "solver"

	AgentRunStepRoleChecker = "checker"

	AgentRunStepRoleSystem = "system"

	AgentRunStepStageClassifying = "classifying"

	AgentRunStepStageRetrieving = "retrieving"

	AgentRunStepStageObservingImage = "observing_image"

	AgentRunStepStageCalculating = "calculating"

	AgentRunStepStageGeneratingCandidate = "generating_candidate"

	AgentRunStepStageChecking = "checking"

	AgentRunStepStageRevising = "revising"

	AgentRunStepActionCallTool = "call_tool"

	AgentRunStepActionUpdateState = "update_state"

	AgentRunStepActionSubmitCandidate = "submit_candidate"

	AgentRunStepActionRequestClarification = "request_clarification"

	AgentRunStepActionSubmitVerification = "submit_verification"

	AgentRunStepStatusStarted = "started"

	AgentRunStepStatusSucceeded = "succeeded"

	AgentRunStepStatusFailed = "failed"

	AgentRunStepStatusSkipped = "skipped"
)

// AgentRunStep 是一次运行内的轻量步骤事实。
//
// 只承载受控角色／阶段／动作／状态、耗时、固定 code 与必要证据引用：这里没有
// 也不允许出现原始推理、完整工具正文、候选轨迹、模型原始错误、签名地址或
// Base64。耗时未知时 DurationMS 为 nil——"未知"不写成 0。
type AgentRunStep struct {
	ID string

	RunID string

	StepNo int

	Role string

	Stage string

	Action *string

	Status string

	DurationMS *int

	Code *string

	EvidenceRefs []string

	CreatedAt time.Time
}

// AgentRunCompletion 是一次运行真实完成时的终态元数据。
//
// 所有可选字段用指针表达"未知/未适用"：旧运行与旁路/复习运行保持 nil，
// 绝不用零值冒充已知。ResultKind 为 answer 时 CheckStrength 必须有值且
// 只可能是 structure／deterministic（简化路径）或 semantic（智能体路径）。
type AgentRunCompletion struct {
	ResultKind string

	CheckStrength *string

	TerminationReason string

	AuthoritativeMessageID string

	AnswerMode string

	ExecutionPath string

	UpgradedFromSimple *bool

	SourceRunID *string

	SolverTurnsStarted *int

	ModelRequestsStarted *int

	ToolCallsStarted *int

	VerificationTurnsStarted *int

	RevisionCount *int

	ChargedTokens *int64

	UsageEstimated *bool

	ConfigVersion *string

	PromptVersion *string

	SchemaVersion *string

	ProtocolVersion *string
}

// IsAnswerMode 判断回答模式字面量是否受控。
func IsAnswerMode(value string) bool {
	return value == AnswerModeAuto ||
		value == AnswerModeConcise ||
		value == AnswerModeDeep
}

// IsExecutionPath 判断执行路径字面量是否受控。
func IsExecutionPath(value string) bool {
	return value == ExecutionPathSimpleWorkflow || value == ExecutionPathAgent
}

// IsAgentRunResultKind 判断结果类别字面量是否受控。
func IsAgentRunResultKind(value string) bool {
	return value == AgentRunResultKindAnswer ||
		value == AgentRunResultKindClarification
}

// IsCheckStrength 判断核查强度字面量是否受控（not_checked 不落库）。
func IsCheckStrength(value string) bool {
	return value == CheckStrengthStructure ||
		value == CheckStrengthDeterministic ||
		value == CheckStrengthSemantic
}

// IsTerminationReason 判断固定终止原因字面量是否受控。
func IsTerminationReason(value string) bool {
	switch value {
	case TerminationReasonAnswerReleased,
		TerminationReasonClarificationReleased,
		TerminationReasonBudgetExhausted,
		TerminationReasonDeadlineReached,
		TerminationReasonUpstreamFailure,
		TerminationReasonCancelled,
		TerminationReasonRunClosed:
		return true
	default:
		return false
	}
}

// IsAgentRunStepRole 判断轻量步骤角色是否受控。
func IsAgentRunStepRole(value string) bool {
	switch value {
	case AgentRunStepRoleClassifier,
		AgentRunStepRoleSimpleGenerator,
		AgentRunStepRoleSolver,
		AgentRunStepRoleChecker,
		AgentRunStepRoleSystem:
		return true
	default:
		return false
	}
}

// IsAgentRunStepStage 判断轻量步骤阶段是否受控。
func IsAgentRunStepStage(value string) bool {
	switch value {
	case AgentRunStepStageClassifying,
		AgentRunStepStageRetrieving,
		AgentRunStepStageObservingImage,
		AgentRunStepStageCalculating,
		AgentRunStepStageGeneratingCandidate,
		AgentRunStepStageChecking,
		AgentRunStepStageRevising:
		return true
	default:
		return false
	}
}

// IsAgentRunStepAction 判断轻量步骤动作是否受控；空动作（仅阶段）合法。
func IsAgentRunStepAction(value string) bool {
	switch value {
	case AgentRunStepActionCallTool,
		AgentRunStepActionUpdateState,
		AgentRunStepActionSubmitCandidate,
		AgentRunStepActionRequestClarification,
		AgentRunStepActionSubmitVerification:
		return true
	default:
		return false
	}
}

// IsAgentRunStepStatus 判断轻量步骤状态是否受控。
func IsAgentRunStepStatus(value string) bool {
	switch value {
	case AgentRunStepStatusStarted,
		AgentRunStepStatusSucceeded,
		AgentRunStepStatusFailed,
		AgentRunStepStatusSkipped:
		return true
	default:
		return false
	}
}
