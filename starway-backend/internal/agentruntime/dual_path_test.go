package agentruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// 任务 14：协议 1.5 的选择/回答模式/通用继续、主结果载荷与轻量步骤。

func intPtr(value int) *int {
	return &value
}

func strPtr(value string) *AgentCheckStrength {
	strength := AgentCheckStrength(value)
	return &strength
}

func testDualPathRequest() AgentRuntimeRequest {
	request := validAgentRuntimeRequest(AgentRunModeMain)
	request.ExecutionSelection = AgentExecutionSelectionDualPath
	return request
}

func testMainAnswerOutput() *AgentRuntimeMainResultOutput {
	return &AgentRuntimeMainResultOutput{
		RunID:              testRuntimeRunID,
		ResultKind:         AgentRunResultKindAnswer,
		AnswerMode:         AgentAnswerModeAuto,
		ExecutionPath:      ExecutionPathAgent,
		UpgradedFromSimple: false,
		CandidateGeneration: intPtr(1),
		CandidateID:        stringPointer(testRuntimeMessageID),
		CheckStrength:      strPtr(string(AgentCheckStrengthSemantic)),
		TerminationReason:  AgentTerminationReasonAnswerReleased,
		Body:               "答案是 2。",
		ProtocolVersion:    ContractVersion,
	}
}

func TestDualPathRequestSelectionDefaultsAndWire(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)
	if request.selectionOrDefault() != AgentExecutionSelectionLegacy {
		t.Fatal("缺省选择必须是 legacy")
	}

	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "execution_selection") ||
		strings.Contains(string(encoded), "answer_mode") ||
		strings.Contains(string(encoded), "continuation_context") {
		t.Fatalf("缺省字段不得出现在线上字节：%s", encoded)
	}

	dual := testDualPathRequest()
	dual.AnswerMode = AgentAnswerModeDeep
	encoded, err = json.Marshal(dual)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"execution_selection":"dual_path"`) ||
		!strings.Contains(string(encoded), `"answer_mode":"deep"`) {
		t.Fatalf("显式选择与回答模式必须出现在线上字节：%s", encoded)
	}

	if _, err := DecodeRequest(encoded); err != nil {
		t.Fatalf("合法双路径请求被拒绝：%v", err)
	}
}

func TestDualPathSelectionAndAnswerModeAreMainOnly(t *testing.T) {
	side := validAgentRuntimeRequest(AgentRunModeSide)
	side.ExecutionSelection = AgentExecutionSelectionDualPath
	if err := side.Validate(); err == nil {
		t.Fatal("旁路不应接受 dual_path 选择")
	}

	side = validAgentRuntimeRequest(AgentRunModeSide)
	side.AnswerMode = AgentAnswerModeDeep
	if err := side.Validate(); err == nil {
		t.Fatal("旁路不应设置非默认 answer_mode")
	}

	review := validReviewRuntimeRequest(AgentRunModeReviewGenerate)
	review.ExecutionSelection = AgentExecutionSelectionDualPath
	if err := review.Validate(); err == nil {
		t.Fatal("复习模式不应接受 dual_path 选择")
	}
}

func TestMainResultOutputValidationMatrix(t *testing.T) {
	if err := testMainAnswerOutput().Validate(); err != nil {
		t.Fatalf("合法正式答案被拒绝：%v", err)
	}

	// 简化路径不得给语义强度。
	simple := testMainAnswerOutput()
	simple.ExecutionPath = ExecutionPathSimpleWorkflow
	if err := simple.Validate(); err == nil {
		t.Fatal("简化路径不应接受语义强度")
	}

	// 智能体路径必须是语义强度。
	agentStructure := testMainAnswerOutput()
	agentStructure.CheckStrength = strPtr(string(AgentCheckStrengthStructure))
	if err := agentStructure.Validate(); err == nil {
		t.Fatal("智能体路径不应接受结构强度")
	}

	// 正式答案不得携带补问缺项。
	withMissing := testMainAnswerOutput()
	withMissing.MissingInformation = []string{"单位"}
	if err := withMissing.Validate(); err == nil {
		t.Fatal("正式答案不应携带补问缺项")
	}

	clarification := &AgentRuntimeMainResultOutput{
		RunID:             testRuntimeRunID,
		ResultKind:        AgentRunResultKindClarification,
		AnswerMode:        AgentAnswerModeAuto,
		ExecutionPath:     ExecutionPathAgent,
		TerminationReason: AgentTerminationReasonClarificationReleased,
		Body:              "请补充单位。",
		MissingInformation: []string{"单位"},
		ProtocolVersion:   ContractVersion,
	}
	if err := clarification.Validate(); err != nil {
		t.Fatalf("合法通用补问被拒绝：%v", err)
	}

	// 补问不得携带核查强度。
	clarificationWithStrength := *clarification
	clarificationWithStrength.CheckStrength = strPtr(string(AgentCheckStrengthSemantic))
	if err := clarificationWithStrength.Validate(); err == nil {
		t.Fatal("通用补问不应携带核查强度")
	}

	// 补问必须有缺项。
	clarificationNoMissing := *clarification
	clarificationNoMissing.MissingInformation = nil
	if err := clarificationNoMissing.Validate(); err == nil {
		t.Fatal("通用补问必须给出缺项")
	}
}

func TestStepValidation(t *testing.T) {
	action := AgentRunStepActionCallTool
	step := AgentRuntimeStep{
		Sequence:     1,
		Role:         AgentRunStepRoleSolver,
		Stage:        AgentRunStepStageCalculating,
		Action:       &action,
		Status:       AgentRunStepStatusSucceeded,
		DurationMS:   intPtr(12),
		EvidenceRefs: []string{"calc.evidence:1"},
	}
	if err := step.Validate(); err != nil {
		t.Fatalf("合法步骤被拒绝：%v", err)
	}

	if err := (AgentRuntimeStep{
		Sequence: 0,
		Role:     AgentRunStepRoleSolver,
		Stage:    AgentRunStepStageCalculating,
		Status:   AgentRunStepStatusSucceeded,
	}).Validate(); err == nil {
		t.Fatal("步骤编号必须为正")
	}

	if err := (AgentRuntimeStep{
		Sequence: 1,
		Role:     AgentRunStepRole("unknown"),
		Stage:    AgentRunStepStageCalculating,
		Status:   AgentRunStepStatusSucceeded,
	}).Validate(); err == nil {
		t.Fatal("未知角色必须被拒绝")
	}

	badRef := AgentRuntimeStep{
		Sequence:     1,
		Role:         AgentRunStepRoleSolver,
		Stage:        AgentRunStepStageCalculating,
		Status:       AgentRunStepStatusSucceeded,
		EvidenceRefs: []string{"bad ref!"},
	}
	if err := badRef.Validate(); err == nil {
		t.Fatal("非法证据引用必须被拒绝")
	}
}

func TestMainResultCombinationMatrix(t *testing.T) {
	// 简化路径不得声称升级。
	simpleUpgraded := testMainAnswerOutput()
	simpleUpgraded.ExecutionPath = ExecutionPathSimpleWorkflow
	simpleUpgraded.CheckStrength = strPtr(string(AgentCheckStrengthStructure))
	simpleUpgraded.CandidateGeneration = nil
	simpleUpgraded.CandidateID = nil
	simpleUpgraded.UpgradedFromSimple = true
	if err := simpleUpgraded.Validate(); err == nil {
		t.Fatal("简化路径不应声称升级")
	}

	// 简化路径不适用候选身份。
	simpleCandidate := testMainAnswerOutput()
	simpleCandidate.ExecutionPath = ExecutionPathSimpleWorkflow
	simpleCandidate.CheckStrength = strPtr(string(AgentCheckStrengthStructure))
	if err := simpleCandidate.Validate(); err == nil {
		t.Fatal("简化路径不应携带候选身份")
	}

	// 简化路径不适用 deep。
	simpleDeep := testMainAnswerOutput()
	simpleDeep.ExecutionPath = ExecutionPathSimpleWorkflow
	simpleDeep.CheckStrength = strPtr(string(AgentCheckStrengthStructure))
	simpleDeep.CandidateGeneration = nil
	simpleDeep.CandidateID = nil
	simpleDeep.AnswerMode = AgentAnswerModeDeep
	if err := simpleDeep.Validate(); err == nil {
		t.Fatal("简化路径不应接受 deep 回答模式")
	}

	// 候选身份必须成对。
	halfIdentity := testMainAnswerOutput()
	halfIdentity.CandidateID = nil
	if err := halfIdentity.Validate(); err == nil {
		t.Fatal("候选身份不完整必须被拒绝")
	}
}

func TestClarificationCannotBypassSharedCombinations(t *testing.T) {
	base := func() *AgentRuntimeMainResultOutput {
		return &AgentRuntimeMainResultOutput{
			RunID:              testRuntimeRunID,
			ResultKind:         AgentRunResultKindClarification,
			AnswerMode:         AgentAnswerModeConcise,
			ExecutionPath:      ExecutionPathSimpleWorkflow,
			UpgradedFromSimple: false,
			TerminationReason:  AgentTerminationReasonClarificationReleased,
			Body:               "请补充单位。",
			MissingInformation: []string{"单位"},
			ProtocolVersion:    ContractVersion,
		}
	}

	// 合法简化补问。
	if err := base().Validate(); err != nil {
		t.Fatalf("合法简化补问被拒绝：%v", err)
	}

	// simple_workflow + deep：拒绝。
	deep := base()
	deep.AnswerMode = AgentAnswerModeDeep
	if err := deep.Validate(); err == nil {
		t.Fatal("简化补问不得使用 deep")
	}

	// simple_workflow + upgraded_from_simple：拒绝。
	upgraded := base()
	upgraded.UpgradedFromSimple = true
	if err := upgraded.Validate(); err == nil {
		t.Fatal("简化补问不得声称升级")
	}

	// simple_workflow + 候选身份：拒绝。
	withCandidate := base()
	withCandidate.CandidateGeneration = intPtr(1)
	withCandidate.CandidateID = stringPointer(testRuntimeMessageID)
	if err := withCandidate.Validate(); err == nil {
		t.Fatal("简化补问不得携带候选身份")
	}

	// 智能体路径补问：合法。
	agent := base()
	agent.ExecutionPath = ExecutionPathAgent
	agent.AnswerMode = AgentAnswerModeDeep
	if err := agent.Validate(); err != nil {
		t.Fatalf("智能体补问被拒绝：%v", err)
	}
}

func TestCompletedEventMainResultIsNotReEscaped(t *testing.T) {
	// 100000 个 & 字符：若外层再走 HTML 转义编码会膨胀成 &（六字节），
	// 一份合法正文就会在封装后超过单帧字节上限。
	output := testMainAnswerOutput()
	output.Body = strings.Repeat("&", 100_000)

	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventCompleted,
		RequestID: "request-1",
		Output: &AgentRuntimeEventOutput{
			Kind:       AgentRuntimeEventOutputMainResult,
			MainResult: output,
		},
	}

	// 必须走最小转义编码器：json.Marshal 会把 MarshalJSON 的返回值再用
	// HTML 转义重新压缩一遍，合法正文因此膨胀（视觉分析卡片的同一教训）。
	encoded, err := marshalWithoutHTMLEscape(event)
	if err != nil {
		t.Fatal(err)
	}

	// 正确的编码保留原始 & 字符；出现六字节转义序列说明被二次 HTML 转义。
	if !bytes.Contains(encoded, []byte("&")) {
		t.Fatal("主结果帧丢失原始 & 字符")
	}
	if bytes.Contains(encoded, []byte("\\u0026")) ||
		bytes.Contains(encoded, []byte("\\u003c")) {
		t.Fatal("主结果帧被二次 HTML 转义，字节膨胀")
	}
	if len(encoded) > 200_000 {
		t.Fatalf("主结果帧字节数异常：%d", len(encoded))
	}
}

func TestValidateForRequestDualPathBoundaries(t *testing.T) {
	dual := testDualPathRequest()

	// 双路径主线：步骤与主结果被接受。
	stepEvent := AgentRuntimeEvent{
		Type:      AgentRuntimeEventStep,
		RequestID: dual.RequestID,
		Step: &AgentRuntimeStep{
			Sequence: 1,
			Role:     AgentRunStepRoleSolver,
			Stage:    AgentRunStepStageCalculating,
			Status:   AgentRunStepStatusSucceeded,
		},
	}
	if err := stepEvent.ValidateForRequest(dual); err != nil {
		t.Fatalf("双路径步骤被拒绝：%v", err)
	}

	completed := AgentRuntimeEvent{
		Type:      AgentRuntimeEventCompleted,
		RequestID: dual.RequestID,
		Output: &AgentRuntimeEventOutput{
			Kind:       AgentRuntimeEventOutputMainResult,
			MainResult: testMainAnswerOutput(),
		},
	}
	if err := completed.ValidateForRequest(dual); err != nil {
		t.Fatalf("双路径主结果被拒绝：%v", err)
	}

	// legacy 主线不接受步骤与主结果。
	legacy := validAgentRuntimeRequest(AgentRunModeMain)
	if err := stepEvent.ValidateForRequest(legacy); err == nil {
		t.Fatal("legacy 主线不应接受步骤")
	}
	if err := completed.ValidateForRequest(legacy); err == nil {
		t.Fatal("legacy 主线不应接受主结果")
	}

	// 单帧结构层允许空收尾（图片三态例外）；"是否允许"由客户端完整流状态机
	// 判定（见 TestClientStreamDualPathOrder/rejects_missing_main_result）。
	bareCompleted := AgentRuntimeEvent{
		Type:      AgentRuntimeEventCompleted,
		RequestID: dual.RequestID,
	}
	if err := bareCompleted.ValidateForRequest(dual); err != nil {
		t.Fatalf("单帧结构层不应拒绝空收尾：%v", err)
	}

	// 运行身份不得改指。
	wrongRun := testMainAnswerOutput()
	wrongRun.RunID = testRuntimeMessageID
	badRun := AgentRuntimeEvent{
		Type:      AgentRuntimeEventCompleted,
		RequestID: dual.RequestID,
		Output: &AgentRuntimeEventOutput{
			Kind:       AgentRuntimeEventOutputMainResult,
			MainResult: wrongRun,
		},
	}
	if err := badRun.ValidateForRequest(dual); err == nil {
		t.Fatal("主结果改指别的运行必须被拒绝")
	}
}

func TestClientStreamDualPathOrder(t *testing.T) {
	request := testDualPathRequest()

	step := func(sequence int) AgentRuntimeEvent {
		return AgentRuntimeEvent{
			Type:      AgentRuntimeEventStep,
			RequestID: request.RequestID,
			Step: &AgentRuntimeStep{
				Sequence: sequence,
				Role:     AgentRunStepRoleSolver,
				Stage:    AgentRunStepStageCalculating,
				Status:   AgentRunStepStatusSucceeded,
			},
		}
	}
	completed := AgentRuntimeEvent{
		Type:      AgentRuntimeEventCompleted,
		RequestID: request.RequestID,
		Output: &AgentRuntimeEventOutput{
			Kind:       AgentRuntimeEventOutputMainResult,
			MainResult: testMainAnswerOutput(),
		},
	}

	tests := []struct {
		name    string
		events  []AgentRuntimeEvent
		wantErr error
	}{
		{
			name: "accepts_steps_then_main_result",
			events: []AgentRuntimeEvent{
				step(1),
				step(2),
				completed,
			},
		},
		{
			name: "rejects_delta_for_dual_path",
			events: []AgentRuntimeEvent{
				{
					Type:      AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "候选正文",
				},
				completed,
			},
			wantErr: ErrRuntimeEventOrder,
		},
		{
			name: "rejects_out_of_order_steps",
			events: []AgentRuntimeEvent{
				step(2),
				step(1),
				completed,
			},
			wantErr: ErrRuntimeEventOrder,
		},
		{
			name: "rejects_missing_main_result",
			events: []AgentRuntimeEvent{
				step(1),
				{
					Type:      AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
				},
			},
			wantErr: ErrRuntimeEventOrder,
		},
		{
			name: "rejects_step_after_terminal",
			events: []AgentRuntimeEvent{
				completed,
				step(1),
			},
			wantErr: ErrRuntimeEventOrder,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newRuntimeEventServer(t, test.events)
			defer server.Close()

			client, err := NewClient(testRuntimeConfig(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			err = client.Stream(
				context.Background(),
				request,
				func(AgentRuntimeEvent) error { return nil },
			)

			if test.wantErr == nil {
				if err != nil {
					t.Fatalf("合法双路径事件流被拒绝：%v", err)
				}
				return
			}

			if !errors.Is(err, test.wantErr) {
				t.Fatalf("期望 %v，实际 %v", test.wantErr, err)
			}
		})
	}
}
