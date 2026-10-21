package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

const mainResultRunID = "c0ffee00-0000-4000-8000-0000000000a1"

const mainResultRequestID = "c0ffee00-0000-4000-8000-0000000000f1"

func mainResultString(value string) *string { return &value }

func mainResultInt(value int) *int { return &value }

func mainResultInt64(value int64) *int64 { return &value }

func mainResultBool(value bool) *bool { return &value }

// mainResultAnswerFixture 构造一条**合法**的智能体语义答案。
func mainResultAnswerFixture() *agentruntime.AgentRuntimeMainResultOutput {
	strength := agentruntime.AgentCheckStrengthSemantic
	return &agentruntime.AgentRuntimeMainResultOutput{
		RunID:               mainResultRunID,
		ResultKind:          agentruntime.AgentRunResultKindAnswer,
		AnswerMode:          agentruntime.AgentAnswerModeConcise,
		ExecutionPath:       model.ExecutionPathAgent,
		UpgradedFromSimple:  false,
		CandidateGeneration: mainResultInt(1),
		CandidateID:         mainResultString("c0ffee00-0000-4000-8000-0000000000c1"),
		CheckStrength:       &strength,
		TerminationReason:   agentruntime.AgentTerminationReasonAnswerReleased,
		Body:                "正式正文",
		ProtocolVersion:     agentruntime.ContractVersion,
	}
}

func mapFixture(
	result *agentruntime.AgentRuntimeMainResultOutput,
	answerMode string,
	sourceRunID *string,
) (repository.FinalizeMainRunInput, error) {
	return mapMainResultToFinalize(
		mainResultRunID,
		3,
		answerMode,
		sourceRunID,
		result,
		fixedMapFinishedAt(),
	)
}

func fixedMapFinishedAt() time.Time {
	return time.Unix(0, 0).UTC()
}

// TestMapMainResult_LegalCombinationsAreAccepted 断言合法组合被接受，并**逐项
// 核对**映射结果：正文、身份、路径/强度、终止原因、以及计量与版本"有值才写"。
func TestMapMainResult_LegalCombinationsAreAccepted(t *testing.T) {
	strength := agentruntime.AgentCheckStrengthSemantic
	finishedAt := fixedMapFinishedAt()

	result := mainResultAnswerFixture()
	result.UpgradedFromSimple = true
	result.SolverTurnsStarted = mainResultInt(2)
	result.ModelRequestsStarted = mainResultInt(3)
	result.ToolCallsStarted = mainResultInt(1)
	result.VerificationTurnsStarted = mainResultInt(1)
	result.RevisionCount = mainResultInt(4)
	result.ChargedTokens = mainResultInt64(1234)
	result.UsageEstimated = mainResultBool(true)
	result.ConfigVersion = mainResultString("cfg-7")
	result.PromptVersion = mainResultString("prm-9")
	result.SchemaVersion = mainResultString("sch-2")

	input, err := mapMainResultToFinalize(
		mainResultRunID,
		3,
		model.AnswerModeConcise,
		nil,
		result,
		finishedAt,
	)
	if err != nil {
		t.Fatalf("智能体语义答案必须被接受：%v", err)
	}

	if input.RunID != mainResultRunID {
		t.Fatalf("运行编号必须原样映射：%q", input.RunID)
	}
	if input.ExpectedVersion != 3 {
		t.Fatalf("期望版本必须取自接收时的运行版本：%d", input.ExpectedVersion)
	}
	if !input.FinishedAt.Equal(finishedAt) {
		t.Fatalf("完成时刻必须原样映射：%v", input.FinishedAt)
	}
	if input.Content != "正式正文" {
		t.Fatalf("正文必须原样映射：%q", input.Content)
	}
	if input.AnswerMode != model.AnswerModeConcise {
		t.Fatalf("回答模式必须取已固定值：%q", input.AnswerMode)
	}
	if input.ExecutionPath != model.ExecutionPathAgent {
		t.Fatalf("执行路径必须原样映射：%q", input.ExecutionPath)
	}
	if input.UpgradedFromSimple == nil || !*input.UpgradedFromSimple {
		t.Fatal("升级标记必须真实映射（true 不能丢成 false/nil）")
	}
	if input.ResultKind != model.AgentRunResultKindAnswer {
		t.Fatalf("结果类别必须原样映射：%q", input.ResultKind)
	}
	if input.CheckStrength == nil || *input.CheckStrength != string(strength) {
		t.Fatal("核查强度必须原样映射")
	}
	if input.TerminationReason != model.TerminationReasonAnswerReleased {
		t.Fatalf("终止原因必须原样映射：%q", input.TerminationReason)
	}
	if input.SourceRunID != nil {
		t.Fatal("本次不是继续运行，来源必须保持未知")
	}
	if input.ProtocolVersion == nil || *input.ProtocolVersion != agentruntime.ContractVersion {
		t.Fatal("协议版本必须原样映射")
	}

	// 计量与版本：**有值才写**，且值必须逐项对上（不是"看着非空就算过"）。
	if input.SolverTurnsStarted == nil || *input.SolverTurnsStarted != 2 {
		t.Fatalf("求解轮次映射错误：%v", input.SolverTurnsStarted)
	}
	if input.ModelRequestsStarted == nil || *input.ModelRequestsStarted != 3 {
		t.Fatalf("模型请求数映射错误：%v", input.ModelRequestsStarted)
	}
	if input.ToolCallsStarted == nil || *input.ToolCallsStarted != 1 {
		t.Fatalf("工具调用数映射错误：%v", input.ToolCallsStarted)
	}
	if input.VerificationTurnsStarted == nil || *input.VerificationTurnsStarted != 1 {
		t.Fatalf("核查轮次映射错误：%v", input.VerificationTurnsStarted)
	}
	if input.RevisionCount == nil || *input.RevisionCount != 4 {
		t.Fatalf("修正次数映射错误：%v", input.RevisionCount)
	}
	if input.ChargedTokens == nil || *input.ChargedTokens != 1234 {
		t.Fatalf("计费令牌映射错误：%v", input.ChargedTokens)
	}
	if input.UsageEstimated == nil || !*input.UsageEstimated {
		t.Fatal("用量估计标记映射错误")
	}
	if input.ConfigVersion == nil || *input.ConfigVersion != "cfg-7" {
		t.Fatalf("配置版本映射错误：%v", input.ConfigVersion)
	}
	if input.PromptVersion == nil || *input.PromptVersion != "prm-9" {
		t.Fatalf("提示版本映射错误：%v", input.PromptVersion)
	}
	if input.SchemaVersion == nil || *input.SchemaVersion != "sch-2" {
		t.Fatalf("模式版本映射错误：%v", input.SchemaVersion)
	}

	// 未知保持 nil：不把未知写成 0。
	unknown, err := mapFixture(mainResultAnswerFixture(), model.AnswerModeConcise, nil)
	if err != nil {
		t.Fatalf("缺计量版本的合法结果必须被接受：%v", err)
	}
	if unknown.SolverTurnsStarted != nil ||
		unknown.ModelRequestsStarted != nil ||
		unknown.ToolCallsStarted != nil ||
		unknown.VerificationTurnsStarted != nil ||
		unknown.RevisionCount != nil ||
		unknown.ChargedTokens != nil ||
		unknown.UsageEstimated != nil ||
		unknown.ConfigVersion != nil ||
		unknown.PromptVersion != nil ||
		unknown.SchemaVersion != nil {
		t.Fatalf("未知的计量与版本必须保持未知，不得写成 0：%+v", unknown)
	}
	if unknown.UpgradedFromSimple == nil || *unknown.UpgradedFromSimple {
		t.Fatal("false 必须真实保留，不得塌成未知")
	}

	// 简化路径 + structure 同样合法。
	structure := agentruntime.AgentCheckStrengthStructure
	simple := mainResultAnswerFixture()
	simple.ExecutionPath = model.ExecutionPathSimpleWorkflow
	simple.CheckStrength = &structure
	simple.CandidateGeneration = nil
	simple.CandidateID = nil
	if _, err := mapFixture(simple, model.AnswerModeConcise, nil); err != nil {
		t.Fatalf("简化路径结构强度必须被接受：%v", err)
	}
}

// TestMapMainResult_Rejections 断言身份、模式、路径/强度、来源与协议版本
// 任一不符都固定拒绝。
func TestMapMainResult_Rejections(t *testing.T) {
	otherSource := "c0ffee00-0000-4000-8000-0000000000b2"

	cases := []struct {
		name       string
		mutate     func(result *agentruntime.AgentRuntimeMainResultOutput)
		answerMode string
		source     *string
		want       error
	}{
		{
			name:       "运行编号不符",
			mutate:     func(r *agentruntime.AgentRuntimeMainResultOutput) { r.RunID = "other-run" },
			answerMode: model.AnswerModeConcise,
			want:       ErrMainResultInvalid,
		},
		{
			name:       "回答模式与已固定值不符",
			mutate:     func(*agentruntime.AgentRuntimeMainResultOutput) {},
			answerMode: model.AnswerModeDeep,
			want:       ErrMainResultInvalid,
		},
		{
			name:       "协议版本不符",
			mutate:     func(r *agentruntime.AgentRuntimeMainResultOutput) { r.ProtocolVersion = "1.4" },
			answerMode: model.AnswerModeConcise,
			want:       ErrMainResultInvalid,
		},
		{
			name: "智能体路径强度不是语义",
			mutate: func(r *agentruntime.AgentRuntimeMainResultOutput) {
				wrong := agentruntime.AgentCheckStrengthDeterministic
				r.CheckStrength = &wrong
			},
			answerMode: model.AnswerModeConcise,
			want:       ErrMainResultInvalid,
		},
		{
			name: "简化路径强度是语义",
			mutate: func(r *agentruntime.AgentRuntimeMainResultOutput) {
				r.ExecutionPath = model.ExecutionPathSimpleWorkflow
			},
			answerMode: model.AnswerModeConcise,
			want:       ErrMainResultInvalid,
		},
		{
			name: "答案缺少核查强度",
			mutate: func(r *agentruntime.AgentRuntimeMainResultOutput) {
				r.CheckStrength = nil
			},
			answerMode: model.AnswerModeConcise,
			want:       ErrMainResultInvalid,
		},
		{
			name:       "载荷凭空指定来源",
			mutate:     func(r *agentruntime.AgentRuntimeMainResultOutput) { r.SourceRunID = &otherSource },
			answerMode: model.AnswerModeConcise,
			want:       ErrMainResultSourceMismatch,
		},
		{
			name: "载荷清空已保存的来源",
			mutate: func(r *agentruntime.AgentRuntimeMainResultOutput) {
				r.SourceRunID = nil
			},
			answerMode: model.AnswerModeConcise,
			source:     &otherSource,
			want:       ErrMainResultSourceMismatch,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result := mainResultAnswerFixture()
			testCase.mutate(result)
			_, err := mapFixture(result, testCase.answerMode, testCase.source)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("必须固定拒绝（%v），实际 %v", testCase.want, err)
			}
		})
	}
}

// TestMapMainResult_ClarificationCarriesNoStrength 断言通用补问的强度必须为空、
// 终止原因必须是 clarification_released。
func TestMapMainResult_ClarificationCarriesNoStrength(t *testing.T) {
	clarification := &agentruntime.AgentRuntimeMainResultOutput{
		RunID:              mainResultRunID,
		ResultKind:         agentruntime.AgentRunResultKindClarification,
		AnswerMode:         agentruntime.AgentAnswerModeConcise,
		ExecutionPath:      model.ExecutionPathSimpleWorkflow,
		TerminationReason:  agentruntime.AgentTerminationReasonClarificationReleased,
		MissingInformation: []string{"缺一个条件"},
		Body:               "请补充条件。",
		ProtocolVersion:    agentruntime.ContractVersion,
	}
	if _, err := mapFixture(clarification, model.AnswerModeConcise, nil); err != nil {
		t.Fatalf("合法补问必须被接受：%v", err)
	}

	withStrength := *clarification
	strength := agentruntime.AgentCheckStrengthStructure
	withStrength.CheckStrength = &strength
	if _, err := mapFixture(&withStrength, model.AnswerModeConcise, nil); !errors.Is(err, ErrMainResultInvalid) {
		t.Fatal("补问不得携带核查强度")
	}
}

// TestFreezeMainResult_DeepCopiesEveryMutableReference 断言收尾快照是**深拷贝**：
// 改写原载荷的每个可变位置（正文、计量、版本、强度、候选身份、来源与
// missing_information 元素）都不会污染快照。
//
// 这条直接对应"预编码字节、提交参数与公开事实必须同源"：只有快照独立，
// 收尾等待期间对原对象的改写才不可能串进提交与发布。
func TestFreezeMainResult_DeepCopiesEveryMutableReference(t *testing.T) {
	candidateID := "c0ffee00-0000-4000-8000-0000000000c1"
	sourceRunID := "c0ffee00-0000-4000-8000-0000000000b1"
	strength := agentruntime.AgentCheckStrengthSemantic

	original := &agentruntime.AgentRuntimeMainResultOutput{
		RunID:                    mainResultRunID,
		ResultKind:               agentruntime.AgentRunResultKindClarification,
		AnswerMode:               agentruntime.AgentAnswerModeConcise,
		ExecutionPath:            model.ExecutionPathSimpleWorkflow,
		UpgradedFromSimple:       false,
		CandidateGeneration:      mainResultInt(1),
		CandidateID:              &candidateID,
		CheckStrength:            &strength,
		TerminationReason:        agentruntime.AgentTerminationReasonClarificationReleased,
		Body:                     "原始正文",
		MissingInformation:       []string{"第一项", "第二项"},
		SourceRunID:              &sourceRunID,
		SolverTurnsStarted:       mainResultInt(2),
		ModelRequestsStarted:     mainResultInt(3),
		ToolCallsStarted:         mainResultInt(4),
		VerificationTurnsStarted: mainResultInt(5),
		RevisionCount:            mainResultInt(6),
		ChargedTokens:            mainResultInt64(7),
		UsageEstimated:           mainResultBool(true),
		ConfigVersion:            mainResultString("cfg-1"),
		PromptVersion:            mainResultString("prm-1"),
		SchemaVersion:            mainResultString("sch-1"),
		ProtocolVersion:          agentruntime.ContractVersion,
	}

	frozen := freezeMainResult(original)
	if frozen == nil {
		t.Fatal("快照不得为空")
	}
	if frozen == original {
		t.Fatal("快照必须是新对象")
	}

	// 逐地址断言：每个指针字段都是新地址。
	pointerFields := []struct {
		name           string
		frozen, origin interface{}
	}{
		{"candidate_generation", frozen.CandidateGeneration, original.CandidateGeneration},
		{"candidate_id", frozen.CandidateID, original.CandidateID},
		{"check_strength", frozen.CheckStrength, original.CheckStrength},
		{"source_run_id", frozen.SourceRunID, original.SourceRunID},
		{"solver_turns_started", frozen.SolverTurnsStarted, original.SolverTurnsStarted},
		{"model_requests_started", frozen.ModelRequestsStarted, original.ModelRequestsStarted},
		{"tool_calls_started", frozen.ToolCallsStarted, original.ToolCallsStarted},
		{"verification_turns_started", frozen.VerificationTurnsStarted, original.VerificationTurnsStarted},
		{"revision_count", frozen.RevisionCount, original.RevisionCount},
		{"charged_tokens", frozen.ChargedTokens, original.ChargedTokens},
		{"usage_estimated", frozen.UsageEstimated, original.UsageEstimated},
		{"config_version", frozen.ConfigVersion, original.ConfigVersion},
		{"prompt_version", frozen.PromptVersion, original.PromptVersion},
		{"schema_version", frozen.SchemaVersion, original.SchemaVersion},
	}
	for _, field := range pointerFields {
		if field.frozen == field.origin {
			t.Fatalf("%s 仍与原载荷共用地址，改写会串进快照", field.name)
		}
	}
	if &frozen.MissingInformation[0] == &original.MissingInformation[0] {
		t.Fatal("missing_information 仍与原载荷共用底层数组")
	}

	// 改写原对象的每个可变位置。
	*original.CandidateGeneration = 99
	*original.CandidateID = "改写候选"
	*original.CheckStrength = agentruntime.AgentCheckStrengthDeterministic
	*original.SourceRunID = "改写来源"
	*original.SolverTurnsStarted = 99
	*original.ModelRequestsStarted = 99
	*original.ToolCallsStarted = 99
	*original.VerificationTurnsStarted = 99
	*original.RevisionCount = 99
	*original.ChargedTokens = 99
	*original.UsageEstimated = false
	*original.ConfigVersion = "改写配置"
	*original.PromptVersion = "改写提示"
	*original.SchemaVersion = "改写模式"
	original.Body = "改写正文"
	original.MissingInformation[0] = "改写第一项"
	original.MissingInformation[1] = "改写第二项"

	// 快照必须**逐字**保持接收时的事实。
	// 断言基准必须是**字面量**：candidateID / sourceRunID 这两个局部变量自己
	// 就是原对象的指向目标，改写会连它们一起改，拿它们当基准等于拿被改写值
	// 去比被改写值。
	if *frozen.CandidateGeneration != 1 ||
		*frozen.CandidateID != "c0ffee00-0000-4000-8000-0000000000c1" {
		t.Fatal("候选身份被污染")
	}
	if *frozen.CheckStrength != agentruntime.AgentCheckStrengthSemantic {
		t.Fatal("核查强度被污染")
	}
	if *frozen.SourceRunID != "c0ffee00-0000-4000-8000-0000000000b1" {
		t.Fatal("来源关系被污染")
	}
	if *frozen.SolverTurnsStarted != 2 || *frozen.ModelRequestsStarted != 3 ||
		*frozen.ToolCallsStarted != 4 || *frozen.VerificationTurnsStarted != 5 ||
		*frozen.RevisionCount != 6 || *frozen.ChargedTokens != 7 {
		t.Fatal("计量被污染")
	}
	if !*frozen.UsageEstimated {
		t.Fatal("用量估计标记被污染")
	}
	if *frozen.ConfigVersion != "cfg-1" || *frozen.PromptVersion != "prm-1" ||
		*frozen.SchemaVersion != "sch-1" {
		t.Fatal("版本被污染")
	}
	if frozen.Body != "原始正文" {
		t.Fatal("正文被污染")
	}
	if frozen.MissingInformation[0] != "第一项" || frozen.MissingInformation[1] != "第二项" {
		t.Fatal("missing_information 元素被污染")
	}
}

// TestMainResultFrameBudgetBoundary 用**真实编码器**找出一帧载荷的字节边界：
// 恰好不超预算的正文可以通过，再多一个字节就超限。
//
// 这条把"512 KiB 单帧预算"钉在真实编码结果上，而不是钉在常量上。
func TestMainResultFrameBudgetBoundary(t *testing.T) {
	encodedLength := func(bodyLength int) int {
		t.Helper()

		result := mainResultAnswerFixture()
		result.Body = strings.Repeat("x", bodyLength)

		encoded, err := EncodeAgentRunSSEPayload(AgentRunStreamEvent{
			Type:       AgentRunStreamEventCompleted,
			RunID:      mainResultRunID,
			RequestID:  mainResultRequestID,
			MainResult: buildMainResultPayload(result),
		})
		if err != nil {
			t.Fatalf("编码失败：%v", err)
		}

		return len(encoded)
	}

	if got := encodedLength(1); got > maxMainResultFrameBytes {
		t.Fatalf("空载荷就已经超限，边界测试前提不成立：%d", got)
	}

	// 二分：lo 是"恰好不超限"的最大正文长度。
	lo, hi := 1, maxMainResultFrameBytes+2048
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if encodedLength(mid) <= maxMainResultFrameBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}

	if got := encodedLength(lo); got > maxMainResultFrameBytes {
		t.Fatalf("边界内载荷不应超限：%d", got)
	}
	if got := encodedLength(lo + 1); got <= maxMainResultFrameBytes {
		t.Fatalf("边界外载荷应超限：%d", got)
	}
}
