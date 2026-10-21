package service

import (
	"errors"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

// 主结果映射的固定错误：只携带固定码，不含正文或模型输出。
var (
	// ErrMainResultInvalid 表示协议主结果与本次运行的身份/组合不自洽。
	ErrMainResultInvalid = errors.New("agent runtime main result invalid")

	// ErrMainResultSourceMismatch 表示载荷试图新指定、换源或清空来源关系。
	ErrMainResultSourceMismatch = errors.New("agent runtime main result source mismatch")
)

// mapMainResultToFinalize 把**已通过请求级严格校验**的协议主结果映射成
// 一次运行的权威完成事实。
//
// 映射纪律：
//   - 逐项映射，**未知保持 nil**，不把未知写成 0；
//   - 只有真实结果类别、路径/强度组合、终止原因与权威消息关联都自洽时才接受；
//   - `source_run_id` 以数据库已保存关系为**权威**：载荷不能新指定、换源或清空，
//     这里只做只读核对。
func mapMainResultToFinalize(
	runID string,
	expectedVersion int,
	fixedAnswerMode string,
	expectedSourceRunID *string,
	result *agentruntime.AgentRuntimeMainResultOutput,
	finishedAt time.Time,
) (repository.FinalizeMainRunInput, error) {
	if result == nil {
		return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
	}

	// 身份：必须是本次运行、本次已固定的回答模式。
	if result.RunID != runID || string(result.AnswerMode) != fixedAnswerMode {
		return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
	}
	if result.ProtocolVersion != agentruntime.ContractVersion {
		return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
	}

	resultKind := string(result.ResultKind)
	executionPath := result.ExecutionPath
	terminationReason := string(result.TerminationReason)

	if executionPath != model.ExecutionPathSimpleWorkflow && executionPath != model.ExecutionPathAgent {
		return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
	}

	switch resultKind {
	case model.AgentRunResultKindAnswer:
		// 答案必须带**与路径匹配**的合法强度，并以 answer_released 结束。
		if result.CheckStrength == nil || terminationReason != model.TerminationReasonAnswerReleased {
			return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
		}
		strength := string(*result.CheckStrength)
		switch executionPath {
		case model.ExecutionPathSimpleWorkflow:
			if strength != model.CheckStrengthStructure && strength != model.CheckStrengthDeterministic {
				return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
			}
		case model.ExecutionPathAgent:
			// 正式协议要求：完整智能体路径的答案只能来自语义核查。
			if strength != model.CheckStrengthSemantic {
				return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
			}
		}
	case model.AgentRunResultKindClarification:
		// 通用补问不是答案：不带核查强度，并以 clarification_released 结束。
		if result.CheckStrength != nil || terminationReason != model.TerminationReasonClarificationReleased {
			return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
		}
	default:
		return repository.FinalizeMainRunInput{}, ErrMainResultInvalid
	}

	// 来源关系只读核对：载荷给了就必须与已保存关系逐字一致；载荷为空表示
	// "本次不是继续运行"，而已保存关系非空时同样视为不一致（不得清空）。
	if !sameSourceRelation(expectedSourceRunID, result.SourceRunID) {
		return repository.FinalizeMainRunInput{}, ErrMainResultSourceMismatch
	}

	upgradedFromSimple := result.UpgradedFromSimple
	protocolVersion := result.ProtocolVersion

	var checkStrength *string
	if result.CheckStrength != nil {
		value := string(*result.CheckStrength)
		checkStrength = &value
	}

	return repository.FinalizeMainRunInput{
		RunID:              runID,
		ExpectedVersion:    expectedVersion,
		FinishedAt:         finishedAt,
		Content:            result.Body,
		AnswerMode:         string(result.AnswerMode),
		ExecutionPath:      executionPath,
		UpgradedFromSimple: &upgradedFromSimple,
		ResultKind:         resultKind,
		CheckStrength:      checkStrength,
		TerminationReason:  terminationReason,
		SourceRunID:        expectedSourceRunID,
		// 计量与版本：**有值才保存**，未知保持 nil（不把未知写成 0）。
		SolverTurnsStarted:       result.SolverTurnsStarted,
		ModelRequestsStarted:     result.ModelRequestsStarted,
		ToolCallsStarted:         result.ToolCallsStarted,
		VerificationTurnsStarted: result.VerificationTurnsStarted,
		RevisionCount:            result.RevisionCount,
		ChargedTokens:            result.ChargedTokens,
		UsageEstimated:           result.UsageEstimated,
		ConfigVersion:            result.ConfigVersion,
		PromptVersion:            result.PromptVersion,
		SchemaVersion:            result.SchemaVersion,
		ProtocolVersion:          &protocolVersion,
	}, nil
}

// freezeMainResult 重建一份**独立**的主结果快照。
//
// 收发双方共享的可变引用必须逐个复制：候选身份、核查强度、来源、计量与版本
// 指针、missing_information 序列本身，以及顺带复制"来源指针"（权威来源关系
// 同样不能与载荷共用同一个地址）。只做结构体赋值是不够的——那种浅拷贝仍然
// 与载荷共用同一个底层数组和同一批指针，载荷在收尾等待期间被改写就会污染
// 提交参数与对外发布的事实。
func freezeMainResult(
	result *agentruntime.AgentRuntimeMainResultOutput,
) *agentruntime.AgentRuntimeMainResultOutput {
	if result == nil {
		return nil
	}

	frozen := *result

	// 所有指针字段逐项复制到新地址。
	frozen.CandidateGeneration = copyIntPointer(result.CandidateGeneration)
	frozen.CandidateID = copyStringPointer(result.CandidateID)
	frozen.SourceRunID = copyStringPointer(result.SourceRunID)
	frozen.SolverTurnsStarted = copyIntPointer(result.SolverTurnsStarted)
	frozen.ModelRequestsStarted = copyIntPointer(result.ModelRequestsStarted)
	frozen.ToolCallsStarted = copyIntPointer(result.ToolCallsStarted)
	frozen.VerificationTurnsStarted = copyIntPointer(result.VerificationTurnsStarted)
	frozen.RevisionCount = copyIntPointer(result.RevisionCount)
	frozen.ChargedTokens = copyInt64Pointer(result.ChargedTokens)
	frozen.UsageEstimated = copyBoolPointer(result.UsageEstimated)
	frozen.ConfigVersion = copyStringPointer(result.ConfigVersion)
	frozen.PromptVersion = copyStringPointer(result.PromptVersion)
	frozen.SchemaVersion = copyStringPointer(result.SchemaVersion)

	if result.CheckStrength != nil {
		strength := *result.CheckStrength
		frozen.CheckStrength = &strength
	}

	// 序列必须连底层数组一起复制，否则元素级改写仍会串到快照里。
	if result.MissingInformation != nil {
		missing := make([]string, len(result.MissingInformation))
		copy(missing, result.MissingInformation)
		frozen.MissingInformation = missing
	}

	return &frozen
}

func copyIntPointer(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func copyInt64Pointer(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func copyBoolPointer(value *bool) *bool {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func copyStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// sameSourceRelation 只读核对"本次运行的来源关系"与"载荷声称的来源"。
func sameSourceRelation(expected *string, claimed *string) bool {
	switch {
	case expected == nil && claimed == nil:
		return true
	case expected == nil || claimed == nil:
		return false
	default:
		return *expected == *claimed
	}
}
