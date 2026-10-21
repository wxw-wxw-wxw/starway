package agentruntime

import (
	"encoding/json" // 验证协议的 JSON 编解码行为。
	"fmt"           // 组装边界用例的子测试名称。
	"math"          // 构造非有限数值验证有限性检查。
	"reflect"       // 比较包含指针字段的请求值。
	"strings"       // 构造边界长度和未知字段测试数据。
	"testing"       // 提供 Go 测试能力。
	"time"          // 构造带时区的 Runtime 截止时间。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 校验协议上限与业务上限逐项一致。
)

const (
	testRuntimeRunID           = "11111111-1111-4111-8111-111111111111"
	testRuntimeUserID          = "22222222-2222-4222-8222-222222222222"
	testRuntimeConversationID  = "33333333-3333-4333-8333-333333333333"
	testRuntimeMessageID       = "44444444-4444-4444-8444-444444444444"
	testRuntimeSideThreadID    = "55555555-5555-4555-8555-555555555555"
	testRuntimeAnchorID        = "66666666-6666-4666-8666-666666666666"
	testRuntimeReviewSessionID = "77777777-7777-4777-8777-777777777777"
	testRuntimeReviewItemID    = "88888888-8888-4888-8888-888888888888"
)

// reviewGenerateRequestJSON 是复习出题请求的黄金 JSON。
//
// Python 侧测试用同一份字面量做协议互通验证：这里断言 Go 恰好编出这些
// 字节（不含 message 与 context_policy），Python 断言它能原样解析。
const reviewGenerateRequestJSON = `{"contract_version":"1.5",` +
	`"request_id":"review-generate-1",` +
	`"run_id":"11111111-1111-4111-8111-111111111111",` +
	`"mode":"review_generate",` +
	`"user":{"id":"22222222-2222-4222-8222-222222222222","role":"student"},` +
	`"conversation":{"id":"33333333-3333-4333-8333-333333333333",` +
	`"subject":"physics","education_stage":"high"},` +
	`"side_thread_id":null,` +
	`"anchor_message_id":null,` +
	`"review_session_id":"77777777-7777-4777-8777-777777777777",` +
	`"review_item_id":"88888888-8888-4888-8888-888888888888",` +
	`"locale":"zh-CN",` +
	`"deadline_at":"2026-09-15T20:00:00+08:00"}`

// reviewGenerateCompletedEventJSON 与 reviewEvaluateCompletedEventJSON 是
// Python Runtime 实际写出的黄金事件（字段顺序与 Python 序列化输出一致）。
const reviewGenerateCompletedEventJSON = `{"request_id":"review-generate-1",` +
	`"type":"completed",` +
	`"output":{"question":"解方程 2x + 3 = 7，并写出检验步骤。",` +
	`"standard_answer":"x = 2",` +
	`"grading_rules":{"steps":[{"id":"solve","points":1},` +
	`{"id":"check","points":1}]},` +
	`"difficulty":"medium"}}`

const reviewEvaluateCompletedEventJSON = `{"request_id":"review-evaluate-1",` +
	`"type":"completed",` +
	`"output":{"result":"passed","confidence":0.92,` +
	`"feedback":"解答完整，检验步骤正确。",` +
	`"reason":"两步都正确，可以判定通过。"}}`

func TestDecodeRequest_MainAndSide(t *testing.T) {
	for _, mode := range []AgentRunMode{
		AgentRunModeMain,
		AgentRunModeSide,
	} {
		t.Run(string(mode), func(t *testing.T) {
			request := validAgentRuntimeRequest(mode)

			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}

			decoded, err := DecodeRequest(payload)
			if err != nil {
				t.Fatal(err)
			}

			decodedDeadline := decoded.DeadlineAt
			requestDeadline := request.DeadlineAt
			decoded.DeadlineAt = time.Time{}
			request.DeadlineAt = time.Time{}

			if !reflect.DeepEqual(decoded, request) ||
				!decodedDeadline.Equal(requestDeadline) {
				t.Fatalf("解码后的请求与原请求不一致：%+v", decoded)
			}
		})
	}
}

func TestDecodeRequest_RejectsUnknownField(t *testing.T) {
	payload := []byte(`{
		"contract_version":"1.3",
		"request_id":"request-1",
		"run_id":"11111111-1111-4111-8111-111111111111",
		"mode":"main",
		"user":{"id":"22222222-2222-4222-8222-222222222222","role":"student"},
		"conversation":{"id":"33333333-3333-4333-8333-333333333333","subject":"physics","education_stage":"high"},
		"message":{"id":"44444444-4444-4444-8444-444444444444","sequence_number":1,"content":"问题"},
		"context_policy":{"before_sequence":1,"history_turn_limit":10,"memory_enabled":false},
		"side_thread_id":null,
		"anchor_message_id":null,
		"locale":"zh-CN",
		"deadline_at":"2026-09-10T12:00:00+08:00",
		"unexpected":"must fail"
	}`)

	if _, err := DecodeRequest(payload); err == nil {
		t.Fatal("未知请求字段应被拒绝")
	}
}

func TestAgentRuntimeRequest_ModeConstraints(t *testing.T) {
	tests := []struct {
		name   string
		change func(*AgentRuntimeRequest)
	}{
		{
			name: "main_with_side_thread",
			change: func(request *AgentRuntimeRequest) {
				value := testRuntimeSideThreadID
				request.SideThreadID = &value
			},
		},
		{
			name: "side_without_anchor",
			change: func(request *AgentRuntimeRequest) {
				request.Mode = AgentRunModeSide
				request.SideThreadID = stringPointer(testRuntimeSideThreadID)
				request.AnchorMessageID = nil
				request.ContextPolicy.HistoryTurnLimit = 3
			},
		},
		{
			name: "side_history_too_large",
			change: func(request *AgentRuntimeRequest) {
				request.Mode = AgentRunModeSide
				request.SideThreadID = stringPointer(testRuntimeSideThreadID)
				request.AnchorMessageID = stringPointer(testRuntimeAnchorID)
				request.ContextPolicy.HistoryTurnLimit = 4
			},
		},
		{
			name: "side_question_too_large",
			change: func(request *AgentRuntimeRequest) {
				request.Mode = AgentRunModeSide
				request.SideThreadID = stringPointer(testRuntimeSideThreadID)
				request.AnchorMessageID = stringPointer(testRuntimeAnchorID)
				request.ContextPolicy.HistoryTurnLimit = 3
				request.Message.Content = strings.Repeat("问", MaxSideQuestionLength+1)
			},
		},
		{
			name: "memory_enabled",
			change: func(request *AgentRuntimeRequest) {
				request.ContextPolicy.MemoryEnabled = true
			},
		},
		{
			name: "invalid_memory_search_mode",
			change: func(request *AgentRuntimeRequest) {
				request.MemorySearchMode = "sometimes"
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := validAgentRuntimeRequest(AgentRunModeMain)
			test.change(&request)

			if err := request.Validate(); err == nil {
				t.Fatal("非法请求应校验失败")
			}
		})
	}
}

func TestAgentRuntimeRequest_AcceptsMemorySearchModes(t *testing.T) {
	for _, runMode := range []AgentRunMode{
		AgentRunModeMain,
		AgentRunModeSide,
	} {
		for _, searchMode := range []AgentMemorySearchMode{
			AgentMemorySearchModeOff,
			AgentMemorySearchModeAuto,
			AgentMemorySearchModeForce,
		} {
			t.Run(string(runMode)+"/"+string(searchMode), func(t *testing.T) {
				request := validAgentRuntimeRequest(runMode)
				request.MemorySearchMode = searchMode
				if err := request.Validate(); err != nil {
					t.Fatalf("合法记忆检索模式校验失败：%v", err)
				}
			})
		}
	}
}

func TestDecodeEvent_StrictVariants(t *testing.T) {
	tests := []AgentRuntimeEvent{
		{
			Type:      AgentRuntimeEventProgress,
			RequestID: "request-1",
			Stage:     AgentProgressStagePlanning,
		},
		{
			Type:      AgentRuntimeEventDelta,
			RequestID: "request-1",
			Content:   "回答片段",
		},
		{
			Type:      AgentRuntimeEventNotice,
			RequestID: "request-1",
			Code:      "pin_drift",
		},
		{
			Type:      AgentRuntimeEventNotice,
			RequestID: "request-1",
			Code:      "pin_related",
		},
		{
			Type:      AgentRuntimeEventCompleted,
			RequestID: "request-1",
		},
		{
			Type:      AgentRuntimeEventError,
			RequestID: "request-1",
			Code:      "model_unavailable",
			Message:   "AI 服务暂时不可用",
			Retryable: true,
		},
		{
			Type:      AgentRuntimeEventHeartbeat,
			RequestID: "request-1",
		},
	}

	for _, expected := range tests {
		payload, err := json.Marshal(expected)
		if err != nil {
			t.Fatal(err)
		}

		actual, err := DecodeEvent(payload)
		if err != nil {
			t.Fatal(err)
		}

		if actual != expected {
			t.Fatalf("事件解码不一致：%+v", actual)
		}
	}
}

func TestDecodeEvent_RejectsInvalidPayload(t *testing.T) {
	tests := []struct {
		name    string
		payload string
	}{
		{
			name:    "unknown_field",
			payload: `{"type":"delta","request_id":"request-1","content":"回答","extra":true}`,
		},
		{
			name:    "unknown_stage",
			payload: `{"type":"progress","request_id":"request-1","stage":"hidden_reasoning"}`,
		},
		{
			name:    "unknown_notice_code",
			payload: `{"type":"notice","request_id":"request-1","code":"pin_guess"}`,
		},
		{
			name:    "notice_exposes_score",
			payload: `{"type":"notice","request_id":"request-1","code":"pin_drift","score":0.1}`,
		},
		{
			name: "delta_too_large",
			payload: "{\"type\":\"delta\",\"request_id\":\"request-1\",\"content\":\"" +
				strings.Repeat("字", MaxDeltaBytes) + "\"}",
		},
		{
			name:    "error_without_retryable",
			payload: `{"type":"error","request_id":"request-1","code":"model_error","message":"失败"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DecodeEvent([]byte(test.payload)); err == nil {
				t.Fatal("非法事件应被拒绝")
			}
		})
	}
}

func TestDecodeRequest_ReviewModeGoldenJSON(t *testing.T) {
	decoded, err := DecodeRequest(
		[]byte(reviewGenerateRequestJSON),
	)
	if err != nil {
		t.Fatal(err)
	}

	if decoded.Mode != AgentRunModeReviewGenerate {
		t.Fatalf("复习模式解码错误：%s", decoded.Mode)
	}

	if decoded.ReviewSessionID == nil ||
		*decoded.ReviewSessionID != testRuntimeReviewSessionID ||
		decoded.ReviewItemID == nil ||
		*decoded.ReviewItemID != testRuntimeReviewItemID {
		t.Fatal("复习请求缺少复习会话或题目编号")
	}

	if decoded.Message != (AgentRuntimeMessage{}) ||
		decoded.ContextPolicy != (AgentRuntimeContextPolicy{}) {
		t.Fatal("复习请求不应携带消息或上下文策略")
	}

	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}

	if string(encoded) != reviewGenerateRequestJSON {
		t.Fatalf("复习请求黄金 JSON 不一致：%s", encoded)
	}
}

func TestDecodeRequest_ReviewEvaluateRoundTrip(t *testing.T) {
	request := validReviewRuntimeRequest(
		AgentRunModeReviewEvaluate,
	)

	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := DecodeRequest(payload)
	if err != nil {
		t.Fatal(err)
	}

	decodedDeadline := decoded.DeadlineAt
	requestDeadline := request.DeadlineAt
	decoded.DeadlineAt = time.Time{}
	request.DeadlineAt = time.Time{}

	if !reflect.DeepEqual(decoded, request) ||
		!decodedDeadline.Equal(requestDeadline) {
		t.Fatalf("解码后的复习请求与原请求不一致：%+v", decoded)
	}
}

func TestDecodeRequest_RejectsModeFieldCombinations(t *testing.T) {
	tests := []struct {
		name   string
		mode   AgentRunMode
		mutate func(map[string]any)
	}{
		{
			name: "review_with_message",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				fields["message"] = map[string]any{
					"id":              testRuntimeMessageID,
					"sequence_number": 1,
					"content":         "请出一道题",
				}
			},
		},
		{
			name: "review_with_context_policy",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				fields["context_policy"] = map[string]any{
					"before_sequence":    1,
					"history_turn_limit": 10,
					"memory_enabled":     false,
				}
			},
		},
		{
			name: "review_with_side_thread",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				fields["side_thread_id"] = testRuntimeSideThreadID
			},
		},
		{
			name: "review_with_anchor",
			mode: AgentRunModeReviewEvaluate,
			mutate: func(fields map[string]any) {
				fields["anchor_message_id"] = testRuntimeAnchorID
			},
		},
		{
			name: "review_without_session",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				delete(fields, "review_session_id")
			},
		},
		{
			name: "review_without_item",
			mode: AgentRunModeReviewEvaluate,
			mutate: func(fields map[string]any) {
				delete(fields, "review_item_id")
			},
		},
		{
			name: "review_with_invalid_item",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				fields["review_item_id"] = "not-a-uuid"
			},
		},
		{
			name: "main_with_review_identifiers",
			mode: AgentRunModeMain,
			mutate: func(fields map[string]any) {
				fields["review_session_id"] = testRuntimeReviewSessionID
				fields["review_item_id"] = testRuntimeReviewItemID
			},
		},
		{
			name: "side_with_review_identifiers",
			mode: AgentRunModeSide,
			mutate: func(fields map[string]any) {
				fields["review_session_id"] = testRuntimeReviewSessionID
				fields["review_item_id"] = testRuntimeReviewItemID
			},
		},
		{
			name: "main_without_message",
			mode: AgentRunModeMain,
			mutate: func(fields map[string]any) {
				delete(fields, "message")
			},
		},
		{
			name: "legacy_contract_version",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				fields["contract_version"] = "1.0"
			},
		},
		{
			name: "future_contract_version",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				fields["contract_version"] = "1.6"
			},
		},
		{
			name: "unknown_mode",
			mode: AgentRunModeReviewGenerate,
			mutate: func(fields map[string]any) {
				fields["mode"] = "review_grade"
			},
		},
		{
			name: "unknown_field",
			mode: AgentRunModeReviewEvaluate,
			mutate: func(fields map[string]any) {
				fields["unexpected"] = true
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := mutatedRequestBody(
				t,
				baseRuntimeRequest(test.mode),
				test.mutate,
			)

			if _, err := DecodeRequest(payload); err == nil {
				t.Fatal("非法字段组合应被拒绝")
			}
		})
	}
}

func TestDecodeEvent_ReviewCompletedGoldenJSON(t *testing.T) {
	generation, err := DecodeEvent(
		[]byte(reviewGenerateCompletedEventJSON),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := generation.ValidateForMode(
		AgentRunModeReviewGenerate,
	); err != nil {
		t.Fatal(err)
	}

	if generation.Output == nil ||
		generation.Output.Kind !=
			AgentRuntimeEventOutputReviewGeneration ||
		generation.Output.Generation == nil {
		t.Fatal("出题事件缺少生成结构")
	}

	decodedGeneration := generation.Output.Generation
	if decodedGeneration.Difficulty !=
		AgentRuntimeReviewDifficultyMedium {
		t.Fatalf("难度解码错误：%s", decodedGeneration.Difficulty)
	}

	if decodedGeneration.Question !=
		"解方程 2x + 3 = 7，并写出检验步骤。" ||
		decodedGeneration.StandardAnswer != "x = 2" {
		t.Fatal("出题结构内容解码错误")
	}

	evaluation, err := DecodeEvent(
		[]byte(reviewEvaluateCompletedEventJSON),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := evaluation.ValidateForMode(
		AgentRunModeReviewEvaluate,
	); err != nil {
		t.Fatal(err)
	}

	if evaluation.Output == nil ||
		evaluation.Output.Kind !=
			AgentRuntimeEventOutputReviewEvaluation ||
		evaluation.Output.Evaluation == nil {
		t.Fatal("评价事件缺少评价结构")
	}

	decodedEvaluation := evaluation.Output.Evaluation
	if decodedEvaluation.Result !=
		AgentRuntimeReviewResultPassed ||
		decodedEvaluation.Confidence != 0.92 {
		t.Fatal("评价结构结论解码错误")
	}
}

func TestAgentRuntimeEvent_ValidateForMode(t *testing.T) {
	generation := &AgentRuntimeEventOutput{
		Kind: AgentRuntimeEventOutputReviewGeneration,
		Generation: &AgentRuntimeReviewGenerationOutput{
			Question:       "题目",
			StandardAnswer: "答案",
			GradingRules:   json.RawMessage(`{"steps":[]}`),
			Difficulty:     AgentRuntimeReviewDifficultyMedium,
		},
	}

	evaluation := &AgentRuntimeEventOutput{
		Kind: AgentRuntimeEventOutputReviewEvaluation,
		Evaluation: &AgentRuntimeReviewEvaluationOutput{
			Result:     AgentRuntimeReviewResultPartial,
			Confidence: 0.4,
			Feedback:   "步骤有缺漏。",
			Reason:     "第二步缺少检验。",
		},
	}

	tests := []struct {
		name    string
		mode    AgentRunMode
		output  *AgentRuntimeEventOutput
		wantErr bool
	}{
		{
			name:    "generation_matches_review_generate",
			mode:    AgentRunModeReviewGenerate,
			output:  generation,
			wantErr: false,
		},
		{
			name:    "evaluation_matches_review_evaluate",
			mode:    AgentRunModeReviewEvaluate,
			output:  evaluation,
			wantErr: false,
		},
		{
			name:    "generation_on_review_evaluate",
			mode:    AgentRunModeReviewEvaluate,
			output:  generation,
			wantErr: true,
		},
		{
			name:    "evaluation_on_review_generate",
			mode:    AgentRunModeReviewGenerate,
			output:  evaluation,
			wantErr: true,
		},
		{
			name:    "review_generate_without_output",
			mode:    AgentRunModeReviewGenerate,
			output:  nil,
			wantErr: true,
		},
		{
			name:    "review_evaluate_without_output",
			mode:    AgentRunModeReviewEvaluate,
			output:  nil,
			wantErr: true,
		},
		{
			name:    "main_without_output",
			mode:    AgentRunModeMain,
			output:  nil,
			wantErr: false,
		},
		{
			name:    "side_without_output",
			mode:    AgentRunModeSide,
			output:  nil,
			wantErr: false,
		},
		{
			name:    "main_with_output",
			mode:    AgentRunModeMain,
			output:  generation,
			wantErr: true,
		},
		{
			name:    "side_with_output",
			mode:    AgentRunModeSide,
			output:  evaluation,
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			event := AgentRuntimeEvent{
				Type:      AgentRuntimeEventCompleted,
				RequestID: "request-1",
				Output:    test.output,
			}

			err := event.ValidateForMode(test.mode)
			if test.wantErr && err == nil {
				t.Fatal("模式与输出不匹配时应被拒绝")
			}
			if !test.wantErr && err != nil {
				t.Fatalf("合法事件被拒绝：%v", err)
			}
		})
	}
}

func TestAgentRuntimeEvent_RejectsOutputOnNonCompletedEvents(t *testing.T) {
	output := &AgentRuntimeEventOutput{
		Kind: AgentRuntimeEventOutputReviewGeneration,
		Generation: &AgentRuntimeReviewGenerationOutput{
			Question:       "题目",
			StandardAnswer: "答案",
			GradingRules:   json.RawMessage(`{"steps":[]}`),
			Difficulty:     AgentRuntimeReviewDifficultyMedium,
		},
	}

	for _, eventType := range []AgentRuntimeEventType{
		AgentRuntimeEventProgress,
		AgentRuntimeEventDelta,
		AgentRuntimeEventNotice,
		AgentRuntimeEventError,
		AgentRuntimeEventHeartbeat,
	} {
		t.Run(string(eventType), func(t *testing.T) {
			event := AgentRuntimeEvent{
				Type:      eventType,
				RequestID: "request-1",
				Stage:     AgentProgressStagePlanning,
				Content:   "片段",
				Code:      "model_unavailable",
				Message:   "AI 服务暂时不可用",
				Output:    output,
			}

			if err := event.Validate(); err == nil {
				t.Fatal("非终态事件不应携带结构化输出")
			}
		})
	}
}

func TestDecodeEvent_RejectsInvalidReviewOutput(t *testing.T) {
	envelope := func(output string) string {
		return `{"request_id":"request-1","type":"completed",` +
			`"output":` + output + `}`
	}

	tests := []struct {
		name    string
		payload string
	}{
		{
			name: "unknown_output_field",
			payload: envelope(
				`{"question":"题目","standard_answer":"答案",` +
					`"grading_rules":{},"difficulty":"medium",` +
					`"hidden":true}`,
			),
		},
		{
			name: "missing_difficulty",
			payload: envelope(
				`{"question":"题目","standard_answer":"答案",` +
					`"grading_rules":{}}`,
			),
		},
		{
			name: "blank_question",
			payload: envelope(
				`{"question":"   ","standard_answer":"答案",` +
					`"grading_rules":{},"difficulty":"medium"}`,
			),
		},
		{
			name: "overlong_question",
			payload: envelope(
				`{"question":"` +
					strings.Repeat(
						"题",
						MaxReviewOutputQuestionLength+1,
					) +
					`","standard_answer":"答案",` +
					`"grading_rules":{},"difficulty":"medium"}`,
			),
		},
		{
			name: "invalid_difficulty",
			payload: envelope(
				`{"question":"题目","standard_answer":"答案",` +
					`"grading_rules":{},"difficulty":"hard"}`,
			),
		},
		{
			name: "grading_rules_not_object",
			payload: envelope(
				`{"question":"题目","standard_answer":"答案",` +
					`"grading_rules":[],"difficulty":"medium"}`,
			),
		},
		{
			name: "grading_rules_null",
			payload: envelope(
				`{"question":"题目","standard_answer":"答案",` +
					`"grading_rules":null,"difficulty":"medium"}`,
			),
		},
		{
			name: "invalid_result",
			payload: envelope(
				`{"result":"unknown","confidence":0.5,` +
					`"feedback":"反馈","reason":""}`,
			),
		},
		{
			name: "confidence_out_of_range",
			payload: envelope(
				`{"result":"passed","confidence":1.5,` +
					`"feedback":"反馈","reason":""}`,
			),
		},
		{
			name: "blank_feedback",
			payload: envelope(
				`{"result":"passed","confidence":0.5,` +
					`"feedback":" ","reason":""}`,
			),
		},
		{
			name: "mixed_structures",
			payload: envelope(
				`{"question":"题目","standard_answer":"答案",` +
					`"grading_rules":{},"difficulty":"medium",` +
					`"result":"passed","confidence":0.5,` +
					`"feedback":"反馈","reason":""}`,
			),
		},
		{
			name:    "neither_structure",
			payload: envelope(`{"score":1}`),
		},
		{
			name:    "output_not_object",
			payload: envelope(`"题目"`),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DecodeEvent(
				[]byte(test.payload),
			); err == nil {
				t.Fatal("非法结构化输出应被拒绝")
			}
		})
	}
}

func TestDecodeEvent_AcceptsNullOutput(t *testing.T) {
	// Python 的序列化会为 main/side 明确写出 "output": null。
	event, err := DecodeEvent(
		[]byte(`{"request_id":"request-1","type":"completed",` +
			`"output":null}`),
	)
	if err != nil {
		t.Fatal(err)
	}

	if event.Output != nil {
		t.Fatal("显式 null 不应解析出结构化输出")
	}

	if err := event.ValidateForMode(AgentRunModeMain); err != nil {
		t.Fatal(err)
	}
}

func TestReviewOutputLimitsMatchModel(t *testing.T) {
	limits := map[string][2]int{
		"question": {
			MaxReviewOutputQuestionLength,
			model.ReviewItemMaxQuestionLength,
		},
		"standard_answer": {
			MaxReviewOutputStandardAnswerLength,
			model.ReviewItemMaxStandardAnswerLength,
		},
		"feedback": {
			MaxReviewOutputFeedbackLength,
			model.ReviewItemMaxFeedbackLength,
		},
		"reason": {
			MaxReviewOutputReasonLength,
			model.ReviewItemMaxEvaluationReasonLength,
		},
	}

	for name, pair := range limits {
		if pair[0] != pair[1] {
			t.Fatalf(
				"%s 协议上限 %d 与业务上限 %d 不一致",
				name,
				pair[0],
				pair[1],
			)
		}
	}
}

func validReviewRuntimeRequest(
	mode AgentRunMode,
) AgentRuntimeRequest {
	return AgentRuntimeRequest{
		ContractVersion: ContractVersion,
		RequestID:       "review-request-1",
		RunID:           testRuntimeRunID,
		Mode:            mode,
		User: AgentRuntimeUser{
			ID:   testRuntimeUserID,
			Role: AgentUserRoleStudent,
		},
		Conversation: AgentRuntimeConversation{
			ID:             testRuntimeConversationID,
			Subject:        AgentSubjectPhysics,
			EducationStage: AgentEducationStageHigh,
		},
		ReviewSessionID: stringPointer(testRuntimeReviewSessionID),
		ReviewItemID:    stringPointer(testRuntimeReviewItemID),
		Locale:          AgentLocaleChinese,
		DeadlineAt: time.Date(
			2026,
			time.September,
			15,
			20,
			0,
			0,
			0,
			time.FixedZone("CST", 8*60*60),
		),
	}
}

func baseRuntimeRequest(mode AgentRunMode) AgentRuntimeRequest {
	if isReviewMode(mode) {
		return validReviewRuntimeRequest(mode)
	}

	return validAgentRuntimeRequest(mode)
}

func mutatedRequestBody(
	t *testing.T,
	request AgentRuntimeRequest,
	mutate func(map[string]any),
) []byte {
	t.Helper()

	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	fields := map[string]any{}
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}

	mutate(fields)

	mutated, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	return mutated
}

func validAgentRuntimeRequest(mode AgentRunMode) AgentRuntimeRequest {
	request := AgentRuntimeRequest{
		ContractVersion: ContractVersion,
		RequestID:       "request-1",
		RunID:           testRuntimeRunID,
		Mode:            mode,
		User: AgentRuntimeUser{
			ID:   testRuntimeUserID,
			Role: AgentUserRoleStudent,
		},
		Conversation: AgentRuntimeConversation{
			ID:             testRuntimeConversationID,
			Subject:        AgentSubjectPhysics,
			EducationStage: AgentEducationStageHigh,
		},
		Message: AgentRuntimeMessage{
			ID:             testRuntimeMessageID,
			SequenceNumber: 1,
			Content:        "请解释这个物理问题。",
		},
		ContextPolicy: AgentRuntimeContextPolicy{
			BeforeSequence:   1,
			HistoryTurnLimit: 10,
			MemoryEnabled:    false,
		},
		Locale:     AgentLocaleChinese,
		DeadlineAt: time.Date(2026, time.September, 10, 12, 0, 0, 0, time.FixedZone("CST", 8*60*60)),
	}

	if mode == AgentRunModeSide {
		request.SideThreadID = stringPointer(testRuntimeSideThreadID)
		request.AnchorMessageID = stringPointer(testRuntimeAnchorID)
		request.ContextPolicy.HistoryTurnLimit = 3
	}

	return request
}

func stringPointer(value string) *string {
	return &value
}

const (
	visionImageIDOne   = "99999999-9999-4999-8999-999999999999"
	visionImageIDTwo   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	visionImageIDThree = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

	// 明显虚构的摘要与地址：黄金夹具不允许出现真实密钥或真实对象地址。
	visionImageSHA256 = "0123456789abcdef0123456789abcdef" +
		"0123456789abcdef0123456789abcdef"

	visionImageFetchURL = "https://objects.test/vision/one.png?sig=fixed"
)

// imageMainRequestJSON 是携带一张图片的主线请求黄金 JSON。
//
// Python 侧测试用同一份字面量做协议互通验证：这里断言 Go 恰好编出这些
// 字节（images 位于末尾），Python 断言它能原样解析。
const imageMainRequestJSON = `{"contract_version":"1.5",` +
	`"request_id":"image-main-1",` +
	`"run_id":"11111111-1111-4111-8111-111111111111",` +
	`"mode":"main",` +
	`"memory_search_mode":"off",` +
	`"user":{"id":"22222222-2222-4222-8222-222222222222",` +
	`"role":"student"},` +
	`"conversation":{"id":` +
	`"33333333-3333-4333-8333-333333333333",` +
	`"subject":"physics","education_stage":"high"},` +
	`"message":{"id":` +
	`"44444444-4444-4444-8444-444444444444",` +
	`"sequence_number":7,"content":"请解释这张图片里的题目。"},` +
	`"context_policy":{"before_sequence":7,` +
	`"history_turn_limit":10,"memory_enabled":false},` +
	`"side_thread_id":null,` +
	`"anchor_message_id":null,` +
	`"locale":"zh-CN",` +
	`"deadline_at":"2026-09-15T20:00:00+08:00",` +
	`"images":[{"id":"99999999-9999-4999-8999-999999999999",` +
	`"ordinal":1,"mime_type":"image/png","size_bytes":123456,` +
	`"width":1600,"height":900,` +
	`"sha256":"0123456789abcdef0123456789abcdef` +
	`0123456789abcdef0123456789abcdef",` +
	`"fetch_url":"https://objects.test/vision/one.png?sig=fixed",` +
	`"expires_at":"2099-01-01T00:00:00+08:00"}]}`

// imageSufficientAnalysisJSON 是 Python 写出的黄金视觉分析（字段顺序与
// Python 序列化输出一致）。拆成独立字面量，便于单独断言 Go 编出同样的字节。
const imageSufficientAnalysisJSON = `{"schema_version":"1",` +
	`"status":"sufficient",` +
	`"combined_problem_text":"如图，AB 垂直于 CD，求角 x 的度数。",` +
	`"images":[{"id":` +
	`"99999999-9999-4999-8999-999999999999",` +
	`"ordinal":1,"transcribed_text":"题干与图形转写文本",` +
	`"observations":[` +
	`{"text":"题干写明 AB 垂直于 CD",` +
	`"evidence_source":"explicit_text","confidence":0.95,` +
	`"region":{"image_id":` +
	`"99999999-9999-4999-8999-999999999999",` +
	`"x":0.25,"y":0.25,"width":0.5,"height":0.5}},` +
	`{"text":"图上角 x 处有直角标记",` +
	`"evidence_source":"explicit_marker","confidence":0.9},` +
	`{"text":"两条线段呈正交布局",` +
	`"evidence_source":"visual_layout","confidence":0.8}],` +
	`"quality_issues":["blur"]}],` +
	`"cross_image_notes":[],"uncertainties":[]}`

// imageSufficientEventJSON 是 Python Runtime 写出的黄金视觉事件，Go 侧用
// 同一份字面量做严格解码。
const imageSufficientEventJSON = `{"request_id":"image-main-1",` +
	`"type":"vision_analysis",` +
	`"analysis":` + imageSufficientAnalysisJSON + `,` +
	visionSourceFieldsJSON + `}`

// imageSufficientAnalysisBytes 是同一份黄金分析的紧凑 JSON 字节数：两端各
// 用同一夹具断言同一个数字，证明两侧的大小口径逐字节一致。
const imageSufficientAnalysisBytes = 703

func visionImageExpiry() time.Time {
	return time.Date(
		2099,
		time.January,
		1,
		0,
		0,
		0,
		0,
		time.FixedZone("CST", 8*60*60),
	)
}

func goldenRequestDeadline() time.Time {
	return time.Date(
		2026,
		time.September,
		15,
		20,
		0,
		0,
		0,
		time.FixedZone("CST", 8*60*60),
	)
}

func validRuntimeImage(ordinal int, id string) AgentRuntimeImage {
	return AgentRuntimeImage{
		ID:        id,
		Ordinal:   ordinal,
		MimeType:  AgentRuntimeImageMimeTypePNG,
		SizeBytes: 123456,
		Width:     1600,
		Height:    900,
		SHA256:    visionImageSHA256,
		FetchURL:  visionImageFetchURL,
		ExpiresAt: visionImageExpiry(),
	}
}

func validImageRuntimeRequest() AgentRuntimeRequest {
	request := validAgentRuntimeRequest(AgentRunModeMain)
	request.RequestID = "image-main-1"
	request.MemorySearchMode = AgentMemorySearchModeOff
	request.Message.SequenceNumber = 7
	request.Message.Content = "请解释这张图片里的题目。"
	request.ContextPolicy.BeforeSequence = 7
	request.DeadlineAt = goldenRequestDeadline()
	request.Images = []AgentRuntimeImage{
		validRuntimeImage(1, visionImageIDOne),
	}

	return request
}

func validVisionUncertainty() AgentRuntimeVisionUncertainty {
	return AgentRuntimeVisionUncertainty{
		Description: "图上没有标注角 x 的具体度数",
		ImageIDs:    []string{visionImageIDOne},
	}
}

func validVisionRegion() *AgentRuntimeVisionRegion {
	return &AgentRuntimeVisionRegion{
		ImageID: visionImageIDOne,
		X:       0.25,
		Y:       0.25,
		Width:   0.5,
		Height:  0.5,
	}
}

// validVisionAnalysis 构造三种状态各自的合法分析。
func validVisionAnalysis(status AgentVisionStatus) AgentRuntimeVisionAnalysis {
	problemText := "如图，AB 垂直于 CD，求角 x 的度数。"
	clarification := "请补充题目里缺失的角度条件。"
	reuploadReason := "图片模糊，无法辨认题干文字。"

	analysis := AgentRuntimeVisionAnalysis{
		SchemaVersion: "1",
		Status:        status,
		Images: []AgentRuntimeVisionImageAnalysis{
			{
				ID:              visionImageIDOne,
				Ordinal:         1,
				TranscribedText: "题干与图形转写文本",
				Observations: []AgentRuntimeVisionObservation{
					{
						Text:           "题干写明 AB 垂直于 CD",
						EvidenceSource: AgentVisionEvidenceSourceExplicitText,
						Confidence:     0.95,
						Region:         validVisionRegion(),
					},
				},
				QualityIssues: []AgentVisionQualityIssue{
					AgentVisionQualityIssueBlur,
				},
			},
		},
		CrossImageNotes: []AgentRuntimeVisionCrossImageNote{},
		Uncertainties:   []AgentRuntimeVisionUncertainty{},
	}

	switch status {
	case AgentVisionStatusSufficient:
		analysis.CombinedProblemText = &problemText

	case AgentVisionStatusNeedsClarification:
		analysis.CombinedProblemText = &problemText
		analysis.ClarificationQuestion = &clarification
		analysis.Uncertainties = []AgentRuntimeVisionUncertainty{
			validVisionUncertainty(),
		}

	default:
		analysis.ReuploadReason = &reuploadReason
		analysis.Uncertainties = []AgentRuntimeVisionUncertainty{
			validVisionUncertainty(),
		}
		analysis.Images[0].TranscribedText = ""
		analysis.Images[0].Observations = nil
	}

	return analysis
}

// validTwoImageAnalysis 构造两张图片的分析，编号顺序由参数决定。
func validTwoImageAnalysis(first string, second string) AgentRuntimeVisionAnalysis {
	analysis := validVisionAnalysis(AgentVisionStatusSufficient)
	analysis.Images = []AgentRuntimeVisionImageAnalysis{
		{ID: first, Ordinal: 1},
		{ID: second, Ordinal: 2},
	}

	return analysis
}

func mutateJSON(
	t *testing.T,
	value any,
	mutate func(map[string]any),
) []byte {
	t.Helper()

	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	fields := map[string]any{}
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}

	mutate(fields)

	mutated, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	return mutated
}

func mutatedImageRequest(
	t *testing.T,
	mutate func(map[string]any),
) []byte {
	t.Helper()

	return mutateJSON(t, validImageRuntimeRequest(), mutate)
}

func mutatedAnalysis(
	t *testing.T,
	status AgentVisionStatus,
	mutate func(map[string]any),
) []byte {
	t.Helper()

	return mutateJSON(t, validVisionAnalysis(status), mutate)
}

// firstImage 取出请求携带图片列表的可变视图。
func firstImage(t *testing.T, fields map[string]any) map[string]any {
	t.Helper()

	images, ok := fields["images"].([]any)
	if !ok || len(images) == 0 {
		t.Fatal("请求缺少图片列表")
	}

	image, ok := images[0].(map[string]any)
	if !ok {
		t.Fatal("图片描述符结构错误")
	}

	return image
}

func firstAnalysisImage(
	t *testing.T,
	fields map[string]any,
) map[string]any {
	t.Helper()

	images, ok := fields["images"].([]any)
	if !ok || len(images) == 0 {
		t.Fatal("分析缺少图片列表")
	}

	image, ok := images[0].(map[string]any)
	if !ok {
		t.Fatal("分析图片结构错误")
	}

	return image
}

func TestContractVersionIsOneFour(t *testing.T) {
	if ContractVersion != "1.5" {
		t.Fatalf("协议版本错误：%s", ContractVersion)
	}
}

func TestDecodeRequest_RejectsLegacyContractVersion(t *testing.T) {
	// 版本严格匹配，不维护静默兼容分支：1.4 与更早的 1.3、以及任何未知版本
	// 都必须在请求边界被拒绝。1.4 请求与 1.5 请求的差别只有那个字面量，
	// 因此这条断言就是"不允许两端混跑"的直接证据。
	for _, version := range []string{"1.1", "1.2", "1.3", "1.4", "9.9"} {
		t.Run(version, func(t *testing.T) {
			payload := mutatedImageRequest(
				t,
				func(fields map[string]any) {
					fields["contract_version"] = version
				},
			)

			if _, err := DecodeRequest(payload); err == nil {
				t.Fatal("旧版或未知协议请求应被拒绝")
			}
		})
	}
}

func TestDecodeRequest_ImageModeGoldenJSON(t *testing.T) {
	decoded, err := DecodeRequest([]byte(imageMainRequestJSON))
	if err != nil {
		t.Fatal(err)
	}

	if len(decoded.Images) != 1 {
		t.Fatalf("图片数量解码错误：%d", len(decoded.Images))
	}

	image := decoded.Images[0]
	if image.ID != visionImageIDOne ||
		image.MimeType != AgentRuntimeImageMimeTypePNG ||
		image.SizeBytes != 123456 ||
		image.Width != 1600 ||
		image.Height != 900 ||
		image.SHA256 != visionImageSHA256 ||
		image.FetchURL != visionImageFetchURL {
		t.Fatalf("图片描述符解码错误：%+v", image)
	}

	if !image.ExpiresAt.Equal(visionImageExpiry()) {
		t.Fatalf("图片到期时间解码错误：%s", image.ExpiresAt)
	}

	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}

	if string(encoded) != imageMainRequestJSON {
		t.Fatalf("图片请求黄金 JSON 不一致：%s", encoded)
	}
}

func TestAgentRuntimeRequest_AcceptsOrderedImages(t *testing.T) {
	ids := []string{
		visionImageIDOne,
		visionImageIDTwo,
		visionImageIDThree,
	}

	for count := 1; count <= MaxRuntimeImages; count++ {
		t.Run(fmt.Sprintf("%d", count), func(t *testing.T) {
			request := validAgentRuntimeRequest(AgentRunModeMain)
			for index := 0; index < count; index++ {
				request.Images = append(
					request.Images,
					validRuntimeImage(index+1, ids[index]),
				)
			}

			if err := request.Validate(); err != nil {
				t.Fatalf("合法图片列表校验失败：%v", err)
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsTooManyImages(t *testing.T) {
	ids := []string{
		visionImageIDOne,
		visionImageIDTwo,
		visionImageIDThree,
		"cccccccc-cccc-4ccc-8ccc-cccccccccccc",
	}

	request := validAgentRuntimeRequest(AgentRunModeMain)
	for index, id := range ids {
		request.Images = append(
			request.Images,
			validRuntimeImage(index+1, id),
		)
	}

	if err := request.Validate(); err == nil {
		t.Fatal("超过三张图片应被拒绝")
	}
}

func TestAgentRuntimeRequest_RejectsImagesOutsideMain(t *testing.T) {
	changes := map[string]func(*AgentRuntimeRequest){
		"side": func(request *AgentRuntimeRequest) {
			request.Mode = AgentRunModeSide
			request.SideThreadID = stringPointer(testRuntimeSideThreadID)
			request.AnchorMessageID = stringPointer(testRuntimeAnchorID)
			request.ContextPolicy.HistoryTurnLimit = 3
		},
		"review_generate": func(request *AgentRuntimeRequest) {
			request.Mode = AgentRunModeReviewGenerate
			request.Message = AgentRuntimeMessage{}
			request.ContextPolicy = AgentRuntimeContextPolicy{}
			request.ReviewSessionID = stringPointer(
				testRuntimeReviewSessionID,
			)
			request.ReviewItemID = stringPointer(testRuntimeReviewItemID)
		},
		"review_evaluate": func(request *AgentRuntimeRequest) {
			request.Mode = AgentRunModeReviewEvaluate
			request.Message = AgentRuntimeMessage{}
			request.ContextPolicy = AgentRuntimeContextPolicy{}
			request.ReviewSessionID = stringPointer(
				testRuntimeReviewSessionID,
			)
			request.ReviewItemID = stringPointer(testRuntimeReviewItemID)
		},
	}

	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			request := validImageRuntimeRequest()
			change(&request)

			if err := request.Validate(); err == nil {
				t.Fatal("主线以外的模式携带图片应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsNonCanonicalImageIDs(t *testing.T) {
	tests := map[string]string{
		"uppercase": strings.ToUpper(visionImageIDTwo),
		"urn":       "urn:uuid:" + visionImageIDOne,
		"no_dash":   strings.ReplaceAll(visionImageIDOne, "-", ""),
		"braces":    "{" + visionImageIDOne + "}",
	}

	for name, id := range tests {
		t.Run(name, func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].ID = id

			if err := request.Validate(); err == nil {
				t.Fatal("非规范 UUID 文本应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsDuplicateImageIDs(t *testing.T) {
	request := validImageRuntimeRequest()
	request.Images = append(
		request.Images,
		validRuntimeImage(2, visionImageIDOne),
	)

	if err := request.Validate(); err == nil {
		t.Fatal("重复的图片编号应被拒绝")
	}
}

func TestAgentRuntimeRequest_RejectsInvalidOrdinals(t *testing.T) {
	tests := map[string][]int{
		"zero":          {0},
		"above_maximum": {MaxRuntimeImages + 1},
		"gap":           {2},
		"swapped":       {2, 1},
	}

	for name, ordinals := range tests {
		t.Run(name, func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images = nil

			ids := []string{visionImageIDOne, visionImageIDTwo}
			for index, ordinal := range ordinals {
				request.Images = append(
					request.Images,
					validRuntimeImage(ordinal, ids[index]),
				)
			}

			if err := request.Validate(); err == nil {
				t.Fatal("ordinal 与位置不符应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_AcceptsKnownMimeTypes(t *testing.T) {
	for _, mimeType := range []AgentRuntimeImageMimeType{
		AgentRuntimeImageMimeTypeJPEG,
		AgentRuntimeImageMimeTypePNG,
		AgentRuntimeImageMimeTypeWebP,
	} {
		t.Run(string(mimeType), func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].MimeType = mimeType

			if err := request.Validate(); err != nil {
				t.Fatalf("合法媒体类型校验失败：%v", err)
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsUnknownMimeTypes(t *testing.T) {
	for _, mimeType := range []AgentRuntimeImageMimeType{
		"image/gif",
		"image/svg+xml",
		"IMAGE/PNG",
		"",
	} {
		t.Run(string(mimeType), func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].MimeType = mimeType

			if err := request.Validate(); err == nil {
				t.Fatal("未知媒体类型应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_AcceptsImageSizeBoundaries(t *testing.T) {
	for _, size := range []int64{
		1,
		MaxRuntimeImageSizeBytes,
	} {
		t.Run(fmt.Sprintf("%d", size), func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].SizeBytes = size

			if err := request.Validate(); err != nil {
				t.Fatalf("合法大小校验失败：%v", err)
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsInvalidSizes(t *testing.T) {
	for _, size := range []int64{
		0,
		-1,
		MaxRuntimeImageSizeBytes + 1,
	} {
		t.Run(fmt.Sprintf("%d", size), func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].SizeBytes = size

			if err := request.Validate(); err == nil {
				t.Fatal("非法图片大小应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_AcceptsTotalSizeBoundary(t *testing.T) {
	perImage := int64(MaxRuntimeImagesTotalSizeBytes) / 2

	request := validImageRuntimeRequest()
	request.Images = []AgentRuntimeImage{
		validRuntimeImage(1, visionImageIDOne),
		validRuntimeImage(2, visionImageIDTwo),
	}

	for index := range request.Images {
		request.Images[index].SizeBytes = perImage
	}

	if err := request.Validate(); err != nil {
		t.Fatalf("恰好等于总大小上限应被接受：%v", err)
	}
}

func TestAgentRuntimeRequest_RejectsOversizedTotal(t *testing.T) {
	perImage := int64(MaxRuntimeImagesTotalSizeBytes)/2 + 1

	request := validImageRuntimeRequest()
	request.Images = []AgentRuntimeImage{
		validRuntimeImage(1, visionImageIDOne),
		validRuntimeImage(2, visionImageIDTwo),
	}

	for index := range request.Images {
		request.Images[index].SizeBytes = perImage
	}

	if err := request.Validate(); err == nil {
		t.Fatal("超过图片总大小上限应被拒绝")
	}
}

func TestAgentRuntimeRequest_AcceptsDimensionBoundaries(t *testing.T) {
	tests := [][2]int{
		{1, 1},
		{4000, 4000},
		{MaxRuntimeImageDimension, MaxRuntimeImagePixels / MaxRuntimeImageDimension},
		{MaxRuntimeImagePixels / MaxRuntimeImageDimension, MaxRuntimeImageDimension},
	}

	for _, pair := range tests {
		t.Run(fmt.Sprintf("%dx%d", pair[0], pair[1]), func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].Width = pair[0]
			request.Images[0].Height = pair[1]

			if err := request.Validate(); err != nil {
				t.Fatalf("合法尺寸校验失败：%v", err)
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsInvalidDimensions(t *testing.T) {
	tests := [][2]int{
		{0, 100},
		{100, 0},
		{-1, 100},
		{MaxRuntimeImageDimension + 1, 1},
		{1, MaxRuntimeImageDimension + 1},
		// 4096x4096 的像素总量超过 16_000_000，必须按像素上限拒绝。
		{MaxRuntimeImageDimension, MaxRuntimeImageDimension},
	}

	for _, pair := range tests {
		t.Run(fmt.Sprintf("%dx%d", pair[0], pair[1]), func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].Width = pair[0]
			request.Images[0].Height = pair[1]

			if err := request.Validate(); err == nil {
				t.Fatal("非法尺寸应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsInvalidDigests(t *testing.T) {
	tests := map[string]string{
		"too_short": visionImageSHA256[:63],
		"too_long":  visionImageSHA256 + "0",
		"uppercase": strings.ToUpper(visionImageSHA256),
		"non_hex":   strings.Repeat("z", 64),
		"empty":     "",
	}

	for name, digest := range tests {
		t.Run(name, func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].SHA256 = digest

			if err := request.Validate(); err == nil {
				t.Fatal("非法摘要应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsInvalidFetchURLs(t *testing.T) {
	tests := map[string]string{
		"empty":        "",
		"relative":     "/vision/one.png?sig=fixed",
		"no_host":      "https:///vision/one.png",
		"other_scheme": "ftp://objects.test/vision/one.png",
		"userinfo":     "https://key:secret@objects.test/vision/one.png",
		"fragment":     "https://objects.test/vision/one.png#part",
		"space":        "https://objects.test/vision/one.png?sig=a b",
		"control":      "https://objects.test/vision/one.png?sig=a\x01b",
		"too_long": "https://objects.test/" +
			strings.Repeat("a", MaxRuntimeImageFetchURLLength),
	}

	for name, fetchURL := range tests {
		t.Run(name, func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].FetchURL = fetchURL

			if err := request.Validate(); err == nil {
				t.Fatal("非法读取地址应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_AcceptsSignedFetchURLs(t *testing.T) {
	urls := []string{
		"https://objects.test/vision/one.png?sig=fixed",
		"http://127.0.0.1:9000/vision/one.png?X-Amz-Signature=fixed",
		"https://objects.test:8443/vision/one.png?sig=fixed&part=2",
	}

	for _, fetchURL := range urls {
		t.Run(fetchURL, func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].FetchURL = fetchURL

			if err := request.Validate(); err != nil {
				t.Fatalf("合法读取地址校验失败：%v", err)
			}
		})
	}
}

func TestAgentRuntimeRequest_AcceptsFutureExpiry(t *testing.T) {
	request := validImageRuntimeRequest()

	if !request.Images[0].ExpiresAt.After(time.Now()) {
		t.Fatal("夹具到期时间必须在未来")
	}

	if err := request.Validate(); err != nil {
		t.Fatalf("未来到期时间校验失败：%v", err)
	}
}

func TestAgentRuntimeRequest_RejectsInvalidExpiry(t *testing.T) {
	tests := map[string]time.Time{
		"past": time.Now().Add(-time.Hour),
		"now":  time.Now().Add(-time.Second),
		"zero": {},
	}

	for name, expiresAt := range tests {
		t.Run(name, func(t *testing.T) {
			request := validImageRuntimeRequest()
			request.Images[0].ExpiresAt = expiresAt

			if err := request.Validate(); err == nil {
				t.Fatal("过期或零值到期时间应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsUnknownImageField(t *testing.T) {
	payload := mutatedImageRequest(t, func(fields map[string]any) {
		firstImage(t, fields)["object_key"] = "vision/one.png"
	})

	if _, err := DecodeRequest(payload); err == nil {
		t.Fatal("图片描述符的未知字段应被拒绝")
	}
}

func TestAgentRuntimeRequest_ValidationDoesNotMutateImages(t *testing.T) {
	request := validImageRuntimeRequest()
	request.Images = append(
		request.Images,
		validRuntimeImage(2, visionImageIDTwo),
	)

	before := make([]AgentRuntimeImage, len(request.Images))
	copy(before, request.Images)

	if err := request.Validate(); err != nil {
		t.Fatalf("合法请求校验失败：%v", err)
	}

	if !reflect.DeepEqual(request.Images, before) {
		t.Fatal("校验不应修改输入图片列表")
	}
}

func TestAgentRuntimeRequest_PlainRequestOmitsImages(t *testing.T) {
	payload, err := json.Marshal(
		validAgentRuntimeRequest(AgentRunModeMain),
	)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(payload), "images") {
		t.Fatalf("纯文字请求不应写出 images 字段：%s", payload)
	}
}

func TestAgentRuntimeRequest_ImageRequestKeepsImages(t *testing.T) {
	payload, err := json.Marshal(validImageRuntimeRequest())
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(payload), `"images":[`) {
		t.Fatalf("带图请求必须写出 images 数组：%s", payload)
	}
}

func TestVisionAnalysis_GoldenBytes(t *testing.T) {
	encoded, err := json.Marshal(validGoldenVisionAnalysis(t))
	if err != nil {
		t.Fatal(err)
	}

	if string(encoded) != imageSufficientAnalysisJSON {
		t.Fatalf("黄金视觉分析字节不一致：%s", encoded)
	}

	if len(encoded) != imageSufficientAnalysisBytes {
		t.Fatalf(
			"黄金视觉分析字节数不一致：%d",
			len(encoded),
		)
	}
}

// validGoldenVisionAnalysis 解析黄金事件并取出其中的分析结构。
func validGoldenVisionAnalysis(t *testing.T) AgentRuntimeVisionAnalysis {
	t.Helper()

	event, err := DecodeEvent([]byte(imageSufficientEventJSON))
	if err != nil {
		t.Fatal(err)
	}

	if event.VisionAnalysis == nil {
		t.Fatal("黄金视觉事件缺少分析结构")
	}

	return *event.VisionAnalysis
}

func TestVisionAnalysis_AcceptsThreeStatuses(t *testing.T) {
	for _, status := range []AgentVisionStatus{
		AgentVisionStatusSufficient,
		AgentVisionStatusNeedsClarification,
		AgentVisionStatusNeedsReupload,
	} {
		t.Run(string(status), func(t *testing.T) {
			analysis := validVisionAnalysis(status)
			if err := analysis.Validate(); err != nil {
				t.Fatalf("合法视觉分析校验失败：%v", err)
			}
		})
	}
}

func TestVisionAnalysis_RejectsUnknownEnums(t *testing.T) {
	tests := map[string]func(map[string]any){
		"status": func(fields map[string]any) {
			fields["status"] = "unknown"
		},
		"schema_version": func(fields map[string]any) {
			fields["schema_version"] = "2"
		},
		"evidence_source": func(fields map[string]any) {
			observations := firstAnalysisImage(t, fields)["observations"].([]any)
			observations[0].(map[string]any)["evidence_source"] = "guess"
		},
		"quality_issue": func(fields map[string]any) {
			firstAnalysisImage(t, fields)["quality_issues"] = []any{"blurry"}
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			payload := mutatedAnalysis(
				t,
				AgentVisionStatusSufficient,
				mutate,
			)

			if _, err := DecodeEvent(visionEventPayload(t, payload)); err == nil {
				t.Fatal("未知枚举值应被拒绝")
			}
		})
	}
}

// visionEventPayload 把分析载荷包成一条视觉事件。
func visionEventPayload(t *testing.T, analysis []byte) []byte {
	t.Helper()

	event := map[string]any{
		"type":                       "vision_analysis",
		"request_id":                 "image-main-1",
		"analysis":                   json.RawMessage(analysis),
		"model_name":                 "deepseek-flash",
		"prompt_version":             "vision-v1",
		"persistence_schema_version": "vision-schema-v1",
		"repaired":                   false,
	}

	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}

	return payload
}

func TestVisionAnalysis_RejectsStatusMatrixViolations(t *testing.T) {
	tests := []struct {
		name   string
		status AgentVisionStatus
		mutate func(map[string]any)
	}{
		{
			name:   "sufficient_without_problem_text",
			status: AgentVisionStatusSufficient,
			mutate: func(fields map[string]any) {
				delete(fields, "combined_problem_text")
			},
		},
		{
			name:   "sufficient_with_clarification",
			status: AgentVisionStatusSufficient,
			mutate: func(fields map[string]any) {
				fields["clarification_question"] = "请补充条件。"
			},
		},
		{
			name:   "sufficient_with_reupload_reason",
			status: AgentVisionStatusSufficient,
			mutate: func(fields map[string]any) {
				fields["reupload_reason"] = "图片模糊。"
			},
		},
		{
			name:   "clarification_without_question",
			status: AgentVisionStatusNeedsClarification,
			mutate: func(fields map[string]any) {
				delete(fields, "clarification_question")
			},
		},
		{
			name:   "clarification_without_problem_text",
			status: AgentVisionStatusNeedsClarification,
			mutate: func(fields map[string]any) {
				delete(fields, "combined_problem_text")
			},
		},
		{
			name:   "clarification_without_uncertainties",
			status: AgentVisionStatusNeedsClarification,
			mutate: func(fields map[string]any) {
				fields["uncertainties"] = []any{}
			},
		},
		{
			name:   "clarification_with_reupload_reason",
			status: AgentVisionStatusNeedsClarification,
			mutate: func(fields map[string]any) {
				fields["reupload_reason"] = "图片模糊。"
			},
		},
		{
			name:   "reupload_without_reason",
			status: AgentVisionStatusNeedsReupload,
			mutate: func(fields map[string]any) {
				delete(fields, "reupload_reason")
			},
		},
		{
			name:   "reupload_with_problem_text",
			status: AgentVisionStatusNeedsReupload,
			mutate: func(fields map[string]any) {
				fields["combined_problem_text"] = "如图，求角 x。"
			},
		},
		{
			name:   "reupload_with_clarification",
			status: AgentVisionStatusNeedsReupload,
			mutate: func(fields map[string]any) {
				fields["clarification_question"] = "请补充条件。"
			},
		},
		{
			name:   "reupload_without_uncertainties",
			status: AgentVisionStatusNeedsReupload,
			mutate: func(fields map[string]any) {
				fields["uncertainties"] = []any{}
			},
		},
		{
			name:   "reupload_with_transcribed_text",
			status: AgentVisionStatusNeedsReupload,
			mutate: func(fields map[string]any) {
				firstAnalysisImage(t, fields)["transcribed_text"] = "题干"
			},
		},
		{
			name:   "reupload_with_observations",
			status: AgentVisionStatusNeedsReupload,
			mutate: func(fields map[string]any) {
				firstAnalysisImage(t, fields)["observations"] = []any{
					map[string]any{
						"text":            "题干写明 AB 垂直于 CD",
						"evidence_source": "explicit_text",
						"confidence":      0.9,
					},
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := mutatedAnalysis(t, test.status, test.mutate)

			if _, err := DecodeEvent(
				visionEventPayload(t, payload),
			); err == nil {
				t.Fatal("违反状态矩阵的分析应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_SufficientAllowsUncertainty(t *testing.T) {
	analysis := validVisionAnalysis(AgentVisionStatusSufficient)
	analysis.Uncertainties = []AgentRuntimeVisionUncertainty{
		validVisionUncertainty(),
	}

	if err := analysis.Validate(); err != nil {
		t.Fatalf("sufficient 允许不确定说明：%v", err)
	}
}

func TestVisionAnalysis_OrdersImages(t *testing.T) {
	ordered := validTwoImageAnalysis(visionImageIDOne, visionImageIDTwo)
	if err := ordered.Validate(); err != nil {
		t.Fatalf("有序图片列表校验失败：%v", err)
	}

	duplicated := validTwoImageAnalysis(visionImageIDOne, visionImageIDOne)
	if err := duplicated.Validate(); err == nil {
		t.Fatal("重复图片编号应被拒绝")
	}

	reordered := validTwoImageAnalysis(visionImageIDTwo, visionImageIDOne)
	if err := reordered.Validate(); err != nil {
		t.Fatalf("换序但 ordinal 与位置一致的列表是合法的：%v", err)
	}

	ordinalDrift := validTwoImageAnalysis(visionImageIDOne, visionImageIDTwo)
	ordinalDrift.Images[1].Ordinal = 1
	if err := ordinalDrift.Validate(); err == nil {
		t.Fatal("ordinal 漂移应被拒绝")
	}
}

func TestVisionAnalysis_RejectsInvalidImageLists(t *testing.T) {
	empty := validVisionAnalysis(AgentVisionStatusSufficient)
	empty.Images = nil
	if err := empty.Validate(); err == nil {
		t.Fatal("空图片列表应被拒绝")
	}

	tooMany := validVisionAnalysis(AgentVisionStatusSufficient)
	tooMany.Images = []AgentRuntimeVisionImageAnalysis{
		{ID: visionImageIDOne, Ordinal: 1},
		{ID: visionImageIDTwo, Ordinal: 2},
		{ID: visionImageIDThree, Ordinal: 3},
		{ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Ordinal: 4},
	}
	if err := tooMany.Validate(); err == nil {
		t.Fatal("超过三张图片应被拒绝")
	}
}

func TestVisionAnalysis_LimitsObservations(t *testing.T) {
	analysis := validVisionAnalysis(AgentVisionStatusSufficient)

	observations := make(
		[]AgentRuntimeVisionObservation,
		0,
		MaxVisionObservationsPerImage,
	)
	for index := 0; index < MaxVisionObservationsPerImage; index++ {
		observations = append(observations, AgentRuntimeVisionObservation{
			Text:           "观察文本",
			EvidenceSource: AgentVisionEvidenceSourceExplicitText,
			Confidence:     0.5,
		})
	}

	analysis.Images[0].Observations = observations
	if err := analysis.Validate(); err != nil {
		t.Fatalf("恰好等于观察上限应被接受：%v", err)
	}

	analysis.Images[0].Observations = append(
		observations,
		observations[0],
	)
	if err := analysis.Validate(); err == nil {
		t.Fatal("超过观察上限应被拒绝")
	}
}

func TestVisionAnalysis_LimitsQualityIssues(t *testing.T) {
	analysis := validVisionAnalysis(AgentVisionStatusSufficient)
	analysis.Images[0].QualityIssues = []AgentVisionQualityIssue{
		AgentVisionQualityIssueBlur,
		AgentVisionQualityIssueCropped,
		AgentVisionQualityIssueOccluded,
		AgentVisionQualityIssueGlare,
		AgentVisionQualityIssueRotated,
		AgentVisionQualityIssueLowContrast,
		AgentVisionQualityIssueIncompletePage,
		AgentVisionQualityIssueOther,
	}

	if err := analysis.Validate(); err != nil {
		t.Fatalf("全部质量问题代码应被接受：%v", err)
	}

	// 问题代码只有八种，条数上限先用重复值撑到超限，再由去重规则兜底。
	repeated := make(
		[]AgentVisionQualityIssue,
		0,
		MaxVisionQualityIssuesPerImage+1,
	)
	for index := 0; index <= MaxVisionQualityIssuesPerImage; index++ {
		repeated = append(repeated, AgentVisionQualityIssueBlur)
	}

	analysis.Images[0].QualityIssues = repeated
	if err := analysis.Validate(); err == nil {
		t.Fatal("超过质量问题上限应被拒绝")
	}

	analysis.Images[0].QualityIssues = []AgentVisionQualityIssue{
		AgentVisionQualityIssueBlur,
		AgentVisionQualityIssueBlur,
	}
	if err := analysis.Validate(); err == nil {
		t.Fatal("重复的质量问题应被拒绝")
	}
}

func TestVisionAnalysis_LimitsTexts(t *testing.T) {
	tests := []struct {
		name   string
		limit  int
		mutate func(*AgentRuntimeVisionAnalysis, string)
		status AgentVisionStatus
	}{
		{
			name:   "transcribed_text",
			limit:  MaxVisionTranscribedTextLength,
			status: AgentVisionStatusSufficient,
			mutate: func(analysis *AgentRuntimeVisionAnalysis, value string) {
				analysis.Images[0].TranscribedText = value
			},
		},
		{
			name:   "combined_problem_text",
			limit:  MaxVisionCombinedProblemTextLength,
			status: AgentVisionStatusSufficient,
			mutate: func(analysis *AgentRuntimeVisionAnalysis, value string) {
				analysis.CombinedProblemText = &value
			},
		},
		{
			name:   "clarification_question",
			limit:  MaxVisionClarificationQuestionLength,
			status: AgentVisionStatusNeedsClarification,
			mutate: func(analysis *AgentRuntimeVisionAnalysis, value string) {
				analysis.ClarificationQuestion = &value
			},
		},
		{
			name:   "reupload_reason",
			limit:  MaxVisionReuploadReasonLength,
			status: AgentVisionStatusNeedsReupload,
			mutate: func(analysis *AgentRuntimeVisionAnalysis, value string) {
				analysis.ReuploadReason = &value
			},
		},
		{
			name:   "item_text",
			limit:  MaxVisionItemTextLength,
			status: AgentVisionStatusSufficient,
			mutate: func(analysis *AgentRuntimeVisionAnalysis, value string) {
				analysis.Images[0].Observations[0].Text = value
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			atLimit := validVisionAnalysis(test.status)
			test.mutate(&atLimit, strings.Repeat("字", test.limit))

			if err := atLimit.Validate(); err != nil {
				t.Fatalf("恰好等于字符上限应被接受：%v", err)
			}

			overLimit := validVisionAnalysis(test.status)
			test.mutate(&overLimit, strings.Repeat("字", test.limit+1))

			if err := overLimit.Validate(); err == nil {
				t.Fatal("超过字符上限应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_RejectsBlankTexts(t *testing.T) {
	tests := map[string]func(*AgentRuntimeVisionAnalysis){
		"transcribed_text": func(analysis *AgentRuntimeVisionAnalysis) {
			analysis.Images[0].TranscribedText = "   "
		},
		"problem_text": func(analysis *AgentRuntimeVisionAnalysis) {
			blank := "   "
			analysis.CombinedProblemText = &blank
		},
		"observation_text": func(analysis *AgentRuntimeVisionAnalysis) {
			analysis.Images[0].Observations[0].Text = "\t"
		},
		"item_description": func(analysis *AgentRuntimeVisionAnalysis) {
			analysis.Uncertainties = []AgentRuntimeVisionUncertainty{
				{
					Description: " ",
					ImageIDs:    []string{visionImageIDOne},
				},
			}
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			analysis := validVisionAnalysis(AgentVisionStatusSufficient)
			mutate(&analysis)

			if err := analysis.Validate(); err == nil {
				t.Fatal("纯空白文本应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_AcceptsConfidenceBounds(t *testing.T) {
	for _, confidence := range []float64{0, 0.5, 1} {
		t.Run(fmt.Sprintf("%v", confidence), func(t *testing.T) {
			analysis := validVisionAnalysis(AgentVisionStatusSufficient)
			analysis.Images[0].Observations[0].Confidence = confidence

			if err := analysis.Validate(); err != nil {
				t.Fatalf("合法置信度校验失败：%v", err)
			}
		})
	}
}

func TestVisionAnalysis_RejectsConfidenceOutOfRange(t *testing.T) {
	for _, confidence := range []float64{-0.01, 1.01, 2} {
		t.Run(fmt.Sprintf("%v", confidence), func(t *testing.T) {
			analysis := validVisionAnalysis(AgentVisionStatusSufficient)
			analysis.Images[0].Observations[0].Confidence = confidence

			if err := analysis.Validate(); err == nil {
				t.Fatal("越界置信度应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_RejectsNonFiniteNumbers(t *testing.T) {
	tests := map[string]func(*AgentRuntimeVisionAnalysis){
		"nan_confidence": func(analysis *AgentRuntimeVisionAnalysis) {
			analysis.Images[0].Observations[0].Confidence = math.NaN()
		},
		"inf_confidence": func(analysis *AgentRuntimeVisionAnalysis) {
			analysis.Images[0].Observations[0].Confidence = math.Inf(1)
		},
		"nan_region": func(analysis *AgentRuntimeVisionAnalysis) {
			analysis.Images[0].Observations[0].Region.X = math.NaN()
		},
		"inf_region": func(analysis *AgentRuntimeVisionAnalysis) {
			analysis.Images[0].Observations[0].Region.Height = math.Inf(-1)
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			analysis := validVisionAnalysis(AgentVisionStatusSufficient)
			mutate(&analysis)

			if err := analysis.Validate(); err == nil {
				t.Fatal("非有限数值应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_AcceptsRegionBoundaries(t *testing.T) {
	tests := map[string]AgentRuntimeVisionRegion{
		"full_image": {
			ImageID: visionImageIDOne,
			X:       0,
			Y:       0,
			Width:   1,
			Height:  1,
		},
		"zero_origin": {
			ImageID: visionImageIDOne,
			X:       0,
			Y:       0,
			Width:   0.5,
			Height:  0.5,
		},
		"touching_edge": {
			ImageID: visionImageIDOne,
			X:       0.5,
			Y:       0.5,
			Width:   0.5,
			Height:  0.5,
		},
		"thin_slice": {
			ImageID: visionImageIDOne,
			X:       0.25,
			Y:       0.25,
			Width:   0.01,
			Height:  0.01,
		},
	}

	for name, region := range tests {
		t.Run(name, func(t *testing.T) {
			if err := region.Validate(); err != nil {
				t.Fatalf("合法区域校验失败：%v", err)
			}
		})
	}
}

func TestVisionAnalysis_RejectsInvalidRegions(t *testing.T) {
	tests := map[string]AgentRuntimeVisionRegion{
		"negative_x": {
			ImageID: visionImageIDOne,
			X:       -0.1,
			Width:   0.5,
			Height:  0.5,
		},
		"zero_width": {
			ImageID: visionImageIDOne,
			Width:   0,
			Height:  0.5,
		},
		"width_above_one": {
			ImageID: visionImageIDOne,
			Width:   1.5,
			Height:  0.5,
		},
		"overflows_width": {
			ImageID: visionImageIDOne,
			X:       0.6,
			Width:   0.5,
			Height:  0.5,
		},
		"overflows_height": {
			ImageID: visionImageIDOne,
			Y:       0.9,
			Width:   0.5,
			Height:  0.5,
		},
		"non_canonical_id": {
			ImageID: strings.ToUpper(visionImageIDTwo),
			Width:   0.5,
			Height:  0.5,
		},
	}

	for name, region := range tests {
		t.Run(name, func(t *testing.T) {
			if err := region.Validate(); err == nil {
				t.Fatal("非法区域应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_RejectsRegionOfOtherImage(t *testing.T) {
	analysis := validVisionAnalysis(AgentVisionStatusSufficient)
	analysis.Images = []AgentRuntimeVisionImageAnalysis{
		{
			ID:      visionImageIDOne,
			Ordinal: 1,
			Observations: []AgentRuntimeVisionObservation{
				{
					Text:           "跨图观察",
					EvidenceSource: AgentVisionEvidenceSourceExplicitText,
					Confidence:     0.9,
					Region:         validVisionRegion(),
				},
			},
		},
		{ID: visionImageIDTwo, Ordinal: 2},
	}

	// 图片一的观察引用图片一，合法。
	if err := analysis.Validate(); err != nil {
		t.Fatalf("同图区域校验失败：%v", err)
	}

	// 把这条观察挪到图片二下，区域仍然指向图片一，必须被拒绝。
	analysis.Images[1].Observations = analysis.Images[0].Observations
	analysis.Images[0].Observations = nil

	if err := analysis.Validate(); err == nil {
		t.Fatal("引用其他图片的区域应被拒绝")
	}
}

func TestVisionAnalysis_AcceptsCrossImageNotes(t *testing.T) {
	analysis := validTwoImageAnalysis(visionImageIDOne, visionImageIDTwo)
	analysis.CrossImageNotes = []AgentRuntimeVisionCrossImageNote{
		{
			Text:           "两张图片是同一道题的题干与图形",
			ImageIDs:       []string{visionImageIDOne, visionImageIDTwo},
			EvidenceSource: AgentVisionEvidenceSourceVisualLayout,
			Confidence:     0.8,
		},
	}

	if err := analysis.Validate(); err != nil {
		t.Fatalf("合法跨图说明校验失败：%v", err)
	}
}

func TestVisionAnalysis_RejectsInvalidCrossImageNotes(t *testing.T) {
	tests := map[string][]string{
		"single_reference": {visionImageIDOne},
		"unknown_id": {
			visionImageIDOne,
			"cccccccc-cccc-4ccc-8ccc-cccccccccccc",
		},
		"duplicate_id": {visionImageIDOne, visionImageIDOne},
		"too_many": {
			visionImageIDOne,
			visionImageIDTwo,
			visionImageIDThree,
			"cccccccc-cccc-4ccc-8ccc-cccccccccccc",
		},
	}

	for name, imageIDs := range tests {
		t.Run(name, func(t *testing.T) {
			analysis := validTwoImageAnalysis(
				visionImageIDOne,
				visionImageIDTwo,
			)
			analysis.CrossImageNotes = []AgentRuntimeVisionCrossImageNote{
				{
					Text:           "两张图片关系说明",
					ImageIDs:       imageIDs,
					EvidenceSource: AgentVisionEvidenceSourceVisualLayout,
					Confidence:     0.8,
				},
			}

			if err := analysis.Validate(); err == nil {
				t.Fatal("非法跨图说明应被拒绝")
			}
		})
	}

	tooMany := validTwoImageAnalysis(visionImageIDOne, visionImageIDTwo)
	tooMany.CrossImageNotes = make(
		[]AgentRuntimeVisionCrossImageNote,
		0,
		MaxVisionCrossImageNotes+1,
	)
	for index := 0; index <= MaxVisionCrossImageNotes; index++ {
		tooMany.CrossImageNotes = append(
			tooMany.CrossImageNotes,
			AgentRuntimeVisionCrossImageNote{
				Text: "两张图片关系说明",
				ImageIDs: []string{
					visionImageIDOne,
					visionImageIDTwo,
				},
				EvidenceSource: AgentVisionEvidenceSourceVisualLayout,
				Confidence:     0.8,
			},
		)
	}

	if err := tooMany.Validate(); err == nil {
		t.Fatal("超过跨图说明上限应被拒绝")
	}
}

func TestVisionAnalysis_AcceptsUncertainties(t *testing.T) {
	analysis := validVisionAnalysis(AgentVisionStatusSufficient)
	analysis.Uncertainties = []AgentRuntimeVisionUncertainty{
		{
			Description: "图上没有标注角 x 的具体度数",
			ImageIDs:    []string{visionImageIDOne},
			Region:      validVisionRegion(),
		},
	}

	if err := analysis.Validate(); err != nil {
		t.Fatalf("合法不确定说明校验失败：%v", err)
	}
}

func TestVisionAnalysis_RejectsInvalidUncertainties(t *testing.T) {
	tests := map[string]AgentRuntimeVisionUncertainty{
		"without_images": {
			Description: "缺少图片引用",
			ImageIDs:    []string{},
		},
		"unknown_id": {
			Description: "引用不存在的图片",
			ImageIDs: []string{
				"cccccccc-cccc-4ccc-8ccc-cccccccccccc",
			},
		},
		"duplicate_id": {
			Description: "重复引用",
			ImageIDs:    []string{visionImageIDOne, visionImageIDOne},
		},
		"region_outside_ids": {
			Description: "区域编号不在引用列表里",
			ImageIDs:    []string{visionImageIDTwo},
			Region:      validVisionRegion(),
		},
	}

	for name, uncertainty := range tests {
		t.Run(name, func(t *testing.T) {
			analysis := validTwoImageAnalysis(
				visionImageIDOne,
				visionImageIDTwo,
			)
			analysis.Uncertainties = []AgentRuntimeVisionUncertainty{
				uncertainty,
			}

			if err := analysis.Validate(); err == nil {
				t.Fatal("非法不确定说明应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_RejectsSensitiveFields(t *testing.T) {
	for _, forbidden := range []string{
		"fetch_url",
		"sha256",
		"image_base64",
		"object_key",
		"reasoning",
	} {
		t.Run(forbidden, func(t *testing.T) {
			payload := mutatedAnalysis(
				t,
				AgentVisionStatusSufficient,
				func(fields map[string]any) {
					fields[forbidden] = "x"
				},
			)

			if _, err := DecodeEvent(
				visionEventPayload(t, payload),
			); err == nil {
				t.Fatal("分析结构的禁忌字段应被拒绝")
			}
		})
	}
}

func TestVisionAnalysis_RejectsUnknownField(t *testing.T) {
	payload := mutatedAnalysis(
		t,
		AgentVisionStatusSufficient,
		func(fields map[string]any) {
			fields["unexpected"] = true
		},
	)

	if _, err := DecodeEvent(visionEventPayload(t, payload)); err == nil {
		t.Fatal("分析的未知字段应被拒绝")
	}
}

func TestVisionAnalysis_ErrorDoesNotLeakSensitiveValues(t *testing.T) {
	payload := mutatedAnalysis(
		t,
		AgentVisionStatusSufficient,
		func(fields map[string]any) {
			fields["unexpected_url"] = ("https://objects.test/secret/key?sig=leak")
		},
	)

	_, err := DecodeEvent(visionEventPayload(t, payload))
	if err == nil {
		t.Fatal("未知字段应被拒绝")
	}

	message := err.Error()

	for _, marker := range []string{
		"objects.test",
		"leak",
		"sig=",
		visionImageSHA256,
		visionImageFetchURL,
	} {
		if strings.Contains(message, marker) {
			t.Fatalf("错误文本泄漏敏感取值：%s", message)
		}
	}
}

func TestVisionAnalysis_LeakFreeForInvalidDigestAndURL(t *testing.T) {
	tests := map[string]func(map[string]any){
		"digest": func(fields map[string]any) {
			fields["images"].([]any)[0].(map[string]any)["sha256"] = ("Z" + visionImageSHA256[1:])
		},
		"fragment": func(fields map[string]any) {
			fields["images"].([]any)[0].(map[string]any)["fetch_url"] = ("https://objects.test/vision/one.png#leak")
		},
		"control_character": func(fields map[string]any) {
			fields["images"].([]any)[0].(map[string]any)["fetch_url"] = ("https://objects.test/vision/one.png?sig=a\x01b")
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			payload := mutatedImageRequest(t, mutate)

			_, err := DecodeRequest(payload)
			if err == nil {
				t.Fatal("非法图片描述符应被拒绝")
			}

			message := err.Error()

			for _, marker := range []string{
				"objects.test",
				"leak",
				"Z" + visionImageSHA256[1:],
			} {
				if strings.Contains(message, marker) {
					t.Fatalf(
						"错误文本泄漏敏感取值：%s",
						message,
					)
				}
			}
		})
	}
}

// analysisWithObservationText 把 total 个 ASCII 字符均匀放进观察文本里。
func analysisWithObservationText(
	t *testing.T,
	total int,
) AgentRuntimeVisionAnalysis {
	t.Helper()

	perItem := total / MaxVisionObservationsPerImage
	remainder := total % MaxVisionObservationsPerImage

	if perItem < 1 || perItem+1 > MaxVisionItemTextLength {
		t.Fatalf("观察文本总量 %d 超出可构造范围", total)
	}

	analysis := validVisionAnalysis(AgentVisionStatusSufficient)
	analysis.Images[0].QualityIssues = nil
	analysis.Images[0].TranscribedText = ""
	analysis.Images[0].Observations = make(
		[]AgentRuntimeVisionObservation,
		0,
		MaxVisionObservationsPerImage,
	)

	for index := 0; index < MaxVisionObservationsPerImage; index++ {
		length := perItem
		if index < remainder {
			length++
		}

		analysis.Images[0].Observations = append(
			analysis.Images[0].Observations,
			AgentRuntimeVisionObservation{
				Text:           strings.Repeat("a", length),
				EvidenceSource: AgentVisionEvidenceSourceExplicitText,
				Confidence:     0.5,
			},
		)
	}

	return analysis
}

func compactAnalysisSize(t *testing.T, analysis AgentRuntimeVisionAnalysis) int {
	t.Helper()

	data, err := marshalWithoutHTMLEscape(analysis.wire())
	if err != nil {
		t.Fatal(err)
	}

	return len(data)
}

func TestVisionAnalysis_CompactSizeBoundary(t *testing.T) {
	baseline := analysisWithObservationText(
		t,
		MaxVisionObservationsPerImage,
	)
	baselineSize := compactAnalysisSize(t, baseline)

	target := MaxVisionAnalysisBytes -
		baselineSize +
		MaxVisionObservationsPerImage

	accepted := analysisWithObservationText(t, target)

	if size := compactAnalysisSize(t, accepted); size !=
		MaxVisionAnalysisBytes {
		t.Fatalf("边界分析字节数错误：%d", size)
	}

	if err := accepted.Validate(); err != nil {
		t.Fatalf("恰好等于上限的分析应被接受：%v", err)
	}

	rejected := analysisWithObservationText(t, target+1)

	if err := rejected.Validate(); err == nil {
		t.Fatal("超过一字节的分析应被拒绝")
	}
}

func TestVisionAnalysis_CountsMultibyteText(t *testing.T) {
	baseline := analysisWithObservationText(
		t,
		MaxVisionObservationsPerImage,
	)
	target := MaxVisionAnalysisBytes -
		compactAnalysisSize(t, baseline) +
		MaxVisionObservationsPerImage

	analysis := analysisWithObservationText(t, target)

	if size := compactAnalysisSize(t, analysis); size !=
		MaxVisionAnalysisBytes {
		t.Fatalf("边界分析字节数错误：%d", size)
	}

	first := analysis.Images[0].Observations[0].Text
	analysis.Images[0].Observations[0].Text = "题" + first[1:]

	if err := analysis.Validate(); err == nil {
		t.Fatal("字符数不变但字节数超限的分析应被拒绝")
	}
}

// htmlEscapedMarker 返回标准编码里单个会被转义的字符的转义写法（形如
// 反斜杠 u003c，共六字节）。只用于 <、>、& 这类必定被转义的 ASCII 字符：
// 调用方用它断言紧凑编码里不出现转义、默认编码里出现转义，避免在源码里
// 手写转义文本。
func htmlEscapedMarker(t *testing.T, marker string) string {
	t.Helper()

	encoded, err := json.Marshal(struct {
		Marker string `json:"marker"`
	}{Marker: marker})

	if err != nil {
		t.Fatal(err)
	}

	const prefix = `{"marker":`

	text := string(encoded)

	if !strings.HasPrefix(text, prefix) || !strings.HasSuffix(text, `}`) {
		t.Fatalf("无法从编码结果里取出转义写法：%s", text)
	}

	inner := text[len(prefix)+1 : len(text)-2]

	if len(inner) <= len(marker) {
		t.Fatalf("标准编码未转义 %q：%s", marker, text)
	}

	return inner
}

// escapableVisionText 返回长度恰为 length 的 ASCII 文本，其中 3/7 的字符是会被
// 标准 json.Marshal 转义的 <、>、&（模式 a<b>c&d）。
func escapableVisionText(length int) string {
	const pattern = "a<b>c&d"

	repeats := length / len(pattern)

	return strings.Repeat(pattern, repeats) + pattern[:length%len(pattern)]
}

// analysisWithEscapableText 把 total 个可转义 ASCII 字符均匀放进第一张图片的
// 观察文本里，其余结构与 validVisionAnalysis 一致。
func analysisWithEscapableText(
	t *testing.T,
	total int,
) AgentRuntimeVisionAnalysis {
	t.Helper()

	perItem := total / MaxVisionObservationsPerImage
	remainder := total % MaxVisionObservationsPerImage

	if perItem < 1 || perItem+1 > MaxVisionItemTextLength {
		t.Fatalf("可转义文本总量 %d 超出可构造范围", total)
	}

	analysis := validVisionAnalysis(AgentVisionStatusSufficient)
	analysis.Images[0].QualityIssues = nil
	analysis.Images[0].TranscribedText = ""
	analysis.Images[0].Observations = make(
		[]AgentRuntimeVisionObservation,
		0,
		MaxVisionObservationsPerImage,
	)

	for index := 0; index < MaxVisionObservationsPerImage; index++ {
		length := perItem
		if index < remainder {
			length++
		}

		analysis.Images[0].Observations = append(
			analysis.Images[0].Observations,
			AgentRuntimeVisionObservation{
				Text:           escapableVisionText(length),
				EvidenceSource: AgentVisionEvidenceSourceExplicitText,
				Confidence:     0.5,
			},
		)
	}

	return analysis
}

// TestVisionAnalysis_CompactEncodingAvoidsHTMLEscape 盯住"协议判定的大小"与
// "实际落库的字节"必须是同一份紧凑编码。
//
// 数学题正文里出现 <、>、& 并不罕见。标准 encoding/json 会把它们各自膨胀成
// 六字节的转义写法（小于号写成反斜杠 u003c）：即便值自己实现了 MarshalJSON，
// 外层 json.Marshal 仍会用默认选项把返回值重新转义一遍，同一份分析因此膨胀到
// 超过协议上限，落库时被仓储的字节闸门拒绝。所以协议 64 KiB 校验、事件编码与
// 服务层落库必须共用 MarshalCompactJSON 这一份不转义 HTML、不转义非 ASCII 的
// 口径。
func TestVisionAnalysis_CompactEncodingAvoidsHTMLEscape(t *testing.T) {
	baseline := analysisWithEscapableText(
		t,
		MaxVisionObservationsPerImage,
	)
	target := MaxVisionAnalysisBytes -
		compactAnalysisSize(t, baseline) +
		MaxVisionObservationsPerImage

	analysis := analysisWithEscapableText(t, target)

	compact, err := analysis.MarshalCompactJSON()
	if err != nil {
		t.Fatalf("含 <、>、& 的合法分析不应被拒绝：%v", err)
	}

	if len(compact) != MaxVisionAnalysisBytes {
		t.Fatalf("边界分析字节数错误：%d", len(compact))
	}

	// 转义写法形如反斜杠 u003c；紧凑编码里出现任何一种都说明口径被换了。
	for _, marker := range []string{"<", ">", "&"} {
		escapeText := htmlEscapedMarker(t, marker)

		if !strings.Contains(string(compact), marker) {
			t.Fatalf("紧凑编码不应转义 %q", marker)
		}

		if strings.Contains(string(compact), escapeText) {
			t.Fatalf("紧凑编码出现了 HTML 转义：%q", escapeText)
		}
	}

	// 直接调用 MarshalJSON 必须与紧凑入口逐字节一致：对外只有这一份字节。
	viaMarshalJSON, err := analysis.MarshalJSON()
	if err != nil {
		t.Fatalf("MarshalJSON 应复用紧凑编码：%v", err)
	}

	if string(viaMarshalJSON) != string(compact) {
		t.Fatal("MarshalJSON 与紧凑编码的字节不一致")
	}

	// 反面对照：外面再套一层 json.Marshal，字节就会重新膨胀。标准库对实现了
	// Marshaler 的值会用默认选项把返回值重新压缩一遍，<、>、& 就在这一步被
	// 转义回去——这正是"服务层改用 json.Marshal 落库会被误判超限"的机制。
	wrapped, err := json.Marshal(analysis)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(wrapped), htmlEscapedMarker(t, "<")) {
		t.Fatal("外层 json.Marshal 应重新转义 HTML")
	}

	if len(wrapped) <= MaxVisionAnalysisBytes {
		t.Fatalf(
			"外层 json.Marshal 的字节应超过协议上限：%d",
			len(wrapped),
		)
	}
}

func TestVisionEvent_RequiresImages(t *testing.T) {
	request := validAgentRuntimeRequest(AgentRunModeMain)
	request.RequestID = "image-main-1"

	event := decodedGoldenVisionEvent(t)

	if err := event.ValidateForRequest(request); err == nil {
		t.Fatal("没有图片的请求不应接受视觉事件")
	}
}

func decodedGoldenVisionEvent(t *testing.T) AgentRuntimeEvent {
	t.Helper()

	event, err := DecodeEvent([]byte(imageSufficientEventJSON))
	if err != nil {
		t.Fatal(err)
	}

	return event
}

func TestVisionEvent_AcceptsMatchingRequest(t *testing.T) {
	event := decodedGoldenVisionEvent(t)

	if err := event.ValidateForRequest(
		validImageRuntimeRequest(),
	); err != nil {
		t.Fatalf("匹配请求的视觉事件校验失败：%v", err)
	}
}

func TestVisionEvent_RejectsOtherRequestID(t *testing.T) {
	request := validImageRuntimeRequest()
	request.RequestID = "image-main-2"

	if err := decodedGoldenVisionEvent(t).ValidateForRequest(
		request,
	); err == nil {
		t.Fatal("请求编号不一致的视觉事件应被拒绝")
	}
}

func TestVisionEvent_RejectsImageDrift(t *testing.T) {
	tests := map[string]func(*AgentRuntimeRequest){
		"id_drift": func(request *AgentRuntimeRequest) {
			request.Images[0].ID = visionImageIDTwo
		},
		"count_drift": func(request *AgentRuntimeRequest) {
			request.Images = append(
				request.Images,
				validRuntimeImage(2, visionImageIDTwo),
			)
		},
		"empty_images": func(request *AgentRuntimeRequest) {
			request.Images = nil
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			request := validImageRuntimeRequest()
			mutate(&request)

			if err := decodedGoldenVisionEvent(t).ValidateForRequest(
				request,
			); err == nil {
				t.Fatal("分析结果与请求图片不一致应被拒绝")
			}
		})
	}
}

func TestVisionEvent_RejectsReorderedImages(t *testing.T) {
	request := validImageRuntimeRequest()
	request.Images = append(
		request.Images,
		validRuntimeImage(2, visionImageIDTwo),
	)

	event := decodedGoldenVisionEvent(t)
	event.VisionAnalysis.Images = []AgentRuntimeVisionImageAnalysis{
		{ID: visionImageIDTwo, Ordinal: 1},
		{ID: visionImageIDOne, Ordinal: 2},
	}

	if err := event.ValidateForRequest(request); err == nil {
		t.Fatal("换序的分析结果应被拒绝")
	}
}

// TestVisionEvent_ClarificationContinuationRejectsSecondClarification 验证澄清继续
// 运行再收到 needs_clarification 时被契约层拒绝。
//
// 这条请求已经把原问题、原分析、澄清问题与用户回答一次带全，再返回待澄清就是
// 要把已经问过的问题再问一遍。Python 的转换逻辑是第一层防线，这里是独立的失败
// 关闭边界：不依赖对端实现，也绝不让第二条澄清落库。
func TestVisionEvent_ClarificationContinuationRejectsSecondClarification(
	t *testing.T,
) {
	request := validClarificationRuntimeRequest(t)

	source := AgentRuntimeVisionSource{
		ModelName:                "deepseek-flash",
		PromptVersion:            "vision-v1",
		PersistenceSchemaVersion: "vision-schema-v1",
		Repaired:                 false,
	}

	tests := map[string]struct {
		status AgentVisionStatus

		wantRejected bool
	}{
		"充分":  {status: AgentVisionStatusSufficient},
		"需重传": {status: AgentVisionStatusNeedsReupload},
		"待澄清": {
			status:       AgentVisionStatusNeedsClarification,
			wantRejected: true,
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			analysis := validVisionAnalysis(test.status)

			event := AgentRuntimeEvent{
				Type:           AgentRuntimeEventVisionAnalysis,
				RequestID:      request.RequestID,
				VisionAnalysis: &analysis,
				VisionSource:   &source,
			}

			err := event.ValidateForRequest(request)

			if !test.wantRejected {
				if err != nil {
					t.Fatalf("澄清继续里的合法读图结论不得被拒绝：%v", err)
				}

				return
			}

			if err == nil {
				t.Fatal("澄清继续收到待澄清必须被契约层拒绝")
			}

			// 同一枚事件在没有澄清上下文的请求上必须依然合法：拒绝的理由是
			// "请求已经带全了澄清上下文"，不是这份分析本身有问题。
			plainRequest := validImageRuntimeRequest()
			plainRequest.RequestID = request.RequestID

			if err := event.ValidateForRequest(plainRequest); err != nil {
				t.Fatalf("同一枚待澄清结果在普通请求上必须合法：%v", err)
			}
		})
	}
}

func TestVisionEvent_RejectedOutsideMain(t *testing.T) {
	event := decodedGoldenVisionEvent(t)

	for _, mode := range []AgentRunMode{
		AgentRunModeSide,
		AgentRunModeReviewGenerate,
		AgentRunModeReviewEvaluate,
	} {
		t.Run(string(mode), func(t *testing.T) {
			if err := event.ValidateForMode(mode); err == nil {
				t.Fatal("主线以外的视觉事件应被拒绝")
			}
		})
	}
}

func TestAnalyzingImagesProgress_RejectedOutsideMain(t *testing.T) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventProgress,
		RequestID: "image-main-1",
		Stage:     AgentProgressStageAnalyzingImages,
	}

	if err := event.ValidateForMode(AgentRunModeMain); err != nil {
		t.Fatalf("主线的读图进度校验失败：%v", err)
	}

	for _, mode := range []AgentRunMode{
		AgentRunModeSide,
		AgentRunModeReviewGenerate,
		AgentRunModeReviewEvaluate,
	} {
		t.Run(string(mode), func(t *testing.T) {
			if err := event.ValidateForMode(mode); err == nil {
				t.Fatal("主线以外的读图进度应被拒绝")
			}
		})
	}
}

func TestAnalyzingImagesProgress_RequiresImages(t *testing.T) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventProgress,
		RequestID: "image-main-1",
		Stage:     AgentProgressStageAnalyzingImages,
	}

	request := validAgentRuntimeRequest(AgentRunModeMain)
	request.RequestID = "image-main-1"

	if err := event.ValidateForRequest(request); err == nil {
		t.Fatal("没有图片的请求不应接受读图进度")
	}

	if err := event.ValidateForRequest(
		validImageRuntimeRequest(),
	); err != nil {
		t.Fatalf("带图请求应接受读图进度：%v", err)
	}
}

func TestVisionEvent_RejectsForeignFields(t *testing.T) {
	tests := map[string]string{
		"with_stage": `{"type":"vision_analysis","request_id":"image-main-1",` +
			`"stage":"planning","analysis":null}`,
		"with_content": `{"type":"vision_analysis","request_id":"image-main-1",` +
			`"content":"回答","analysis":null}`,
		"without_analysis": `{"type":"vision_analysis",` +
			`"request_id":"image-main-1"}`,
		"null_analysis": `{"type":"vision_analysis",` +
			`"request_id":"image-main-1","analysis":null}`,
	}

	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeEvent([]byte(payload)); err == nil {
				t.Fatal("视觉事件的越界字段应被拒绝")
			}
		})
	}
}

func TestVisionEvent_RejectsUnknownAnalysisField(t *testing.T) {
	payload := `{"type":"vision_analysis","request_id":"image-main-1",` +
		`"analysis":{"schema_version":"1","status":"sufficient",` +
		`"combined_problem_text":"题目","images":[` +
		`{"id":"99999999-9999-4999-8999-999999999999","ordinal":1,` +
		`"object_key":"vision/one.png"}],` +
		`"cross_image_notes":[],"uncertainties":[]}}`

	if _, err := DecodeEvent([]byte(payload)); err == nil {
		t.Fatal("分析结构的未知字段应被拒绝")
	}
}

func TestNonVisionEvent_RejectsAnalysis(t *testing.T) {
	event := AgentRuntimeEvent{
		Type:      AgentRuntimeEventDelta,
		RequestID: "image-main-1",
		Content:   "回答片段",
		VisionAnalysis: analysisPointer(
			validVisionAnalysis(AgentVisionStatusSufficient),
		),
	}

	if err := event.Validate(); err == nil {
		t.Fatal("非视觉事件不应携带分析结果")
	}
}

func analysisPointer(
	analysis AgentRuntimeVisionAnalysis,
) *AgentRuntimeVisionAnalysis {
	return &analysis
}

// visionSourceFieldsJSON 是视觉来源事实在线上形状里的固定字节段。
//
// 字段顺序与 Go/Python 两侧的序列化顺序一致：model_name、
// prompt_version、persistence_schema_version、repaired。Go 断言自己编出的
// 来源字段逐字节等于它，Python 侧用同一份字面量断言整条事件，跨语言一致性
// 由这两条断言共同保证。
const visionSourceFieldsJSON = `"model_name":"deepseek-flash",` +
	`"prompt_version":"vision-v1",` +
	`"persistence_schema_version":"vision-schema-v1",` +
	`"repaired":false`

// reusableVisionCandidateJSON 是复用候选的线上形状（analysis 在前，来源字段在后）。
const reusableVisionCandidateJSON = `{"analysis":` +
	imageSufficientAnalysisJSON + `,` + visionSourceFieldsJSON + `}`

// legacyVisionEventJSON 是协议 1.2 的视觉事件：没有任何来源字段。
//
// 它必须继续被拒绝：repaired 不能靠缺省 false 掩盖，三个版本字段也不能
// 因为“分析里已经有 schema_version”就被省略。
const legacyVisionEventJSON = `{"request_id":"image-main-1",` +
	`"type":"vision_analysis",` +
	`"analysis":` + imageSufficientAnalysisJSON + `}`

// visionEventWithSource 把分析载荷与来源字段拼成一条完整的视觉事件。
func visionEventWithSource(t *testing.T, source string) []byte {
	t.Helper()

	return []byte(`{"type":"vision_analysis","request_id":"image-main-1",` +
		`"analysis":` + imageSufficientAnalysisJSON + `,` + source + `}`)
}

// mutatedVisionSource 修改来源字段段并重新拼出完整事件。
func mutatedVisionSource(
	t *testing.T,
	mutate func(map[string]any),
) []byte {
	t.Helper()

	fields := map[string]any{}
	if err := json.Unmarshal(
		[]byte(`{`+visionSourceFieldsJSON+`}`),
		&fields,
	); err != nil {
		t.Fatal(err)
	}

	mutate(fields)

	mutated, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	return visionEventWithSource(t, string(mutated[1:len(mutated)-1]))
}

// payloadWithReusableCandidate 把复用候选放进一份请求载荷。
func payloadWithReusableCandidate(
	t *testing.T,
	request AgentRuntimeRequest,
) []byte {
	t.Helper()

	return mutatedRequestBody(t, request, func(fields map[string]any) {
		var candidate map[string]any
		if err := json.Unmarshal(
			[]byte(reusableVisionCandidateJSON),
			&candidate,
		); err != nil {
			t.Fatal(err)
		}

		fields["reusable_vision_analysis"] = candidate
	})
}

func TestVisionEvent_RequiresSourceFields(t *testing.T) {
	if _, err := DecodeEvent([]byte(legacyVisionEventJSON)); err == nil {
		t.Fatal("缺少来源字段的旧版视觉事件应被拒绝")
	}
}

func TestVisionEvent_AcceptsSourceFields(t *testing.T) {
	event, err := DecodeEvent([]byte(imageSufficientEventJSON))
	if err != nil {
		t.Fatal(err)
	}

	if event.VisionSource == nil {
		t.Fatal("黄金视觉事件缺少来源字段")
	}

	if event.VisionSource.ModelName != "deepseek-flash" ||
		event.VisionSource.PromptVersion != "vision-v1" ||
		event.VisionSource.PersistenceSchemaVersion != "vision-schema-v1" ||
		event.VisionSource.Repaired {
		t.Fatalf("来源字段解码错误：%+v", *event.VisionSource)
	}

	// 持久化结构版本与分析自身的 schema_version 是两个概念：
	// 前者是来源事实，后者是分析对象的版本，绝不能互相代替。
	if event.VisionAnalysis == nil {
		t.Fatal("黄金视觉事件缺少分析结构")
	}

	if event.VisionSource.PersistenceSchemaVersion ==
		event.VisionAnalysis.SchemaVersion {
		t.Fatal("持久化结构版本不应等于分析的 schema_version")
	}

	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(encoded), visionSourceFieldsJSON) {
		t.Fatalf("事件来源字段字节不一致：%s", encoded)
	}
}

func TestVisionEvent_RejectsInvalidSourceFields(t *testing.T) {
	tests := map[string]func(map[string]any){
		"missing_model_name": func(fields map[string]any) {
			delete(fields, "model_name")
		},
		"missing_prompt_version": func(fields map[string]any) {
			delete(fields, "prompt_version")
		},
		"missing_persistence_schema_version": func(fields map[string]any) {
			delete(fields, "persistence_schema_version")
		},
		"blank_model_name": func(fields map[string]any) {
			fields["model_name"] = ""
		},
		"whitespace_prompt_version": func(fields map[string]any) {
			fields["prompt_version"] = "   "
		},
		"padded_schema_version": func(fields map[string]any) {
			fields["persistence_schema_version"] = " vision-schema-v1 "
		},
		"overlong_model_name": func(fields map[string]any) {
			fields["model_name"] = strings.Repeat("m", 101)
		},
		"unknown_source_field": func(fields map[string]any) {
			fields["source"] = "vision"
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeEvent(
				mutatedVisionSource(t, mutate),
			); err == nil {
				t.Fatal("非法来源字段应被拒绝")
			}
		})
	}
}

func TestVisionEvent_SourceVersionBoundary(t *testing.T) {
	// 100 个字符是合法上界：边界必须按 Unicode 字符数而不是字节数计算。
	atLimit := mutatedVisionSource(t, func(fields map[string]any) {
		fields["model_name"] = strings.Repeat("m", 100)
	})
	if _, err := DecodeEvent(atLimit); err != nil {
		t.Fatalf("100 字符的来源字段应被接受：%v", err)
	}

	overLimit := mutatedVisionSource(t, func(fields map[string]any) {
		fields["model_name"] = strings.Repeat("模", 101)
	})
	if _, err := DecodeEvent(overLimit); err == nil {
		t.Fatal("超过 100 字符的来源字段应被拒绝")
	}
}

func TestVisionEvent_RequiresExplicitRepaired(t *testing.T) {
	missing := mutatedVisionSource(t, func(fields map[string]any) {
		delete(fields, "repaired")
	})
	if _, err := DecodeEvent(missing); err == nil {
		t.Fatal("缺少 repaired 的视觉事件应被拒绝")
	}

	for _, value := range []bool{true, false} {
		payload := mutatedVisionSource(t, func(fields map[string]any) {
			fields["repaired"] = value
		})

		event, err := DecodeEvent(payload)
		if err != nil {
			t.Fatal(err)
		}

		if event.VisionSource == nil ||
			event.VisionSource.Repaired != value {
			t.Fatalf("repaired 未按原值保留：%+v", event.VisionSource)
		}

		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}

		expected := `"repaired":` + map[bool]string{
			true:  "true",
			false: "false",
		}[value]

		if !strings.Contains(string(encoded), expected) {
			t.Fatalf("repaired 序列化错误：%s", encoded)
		}
	}
}

func TestVisionEvent_SchemaVersionsAreDistinct(t *testing.T) {
	// 两个版本字段是两件事：分析自身的 schema_version 固定是 "1"，
	// 持久化结构版本是部署事实、取值空间独立。把持久化版本塞进
	// analysis.schema_version 必须失败。
	analysisMutated := []byte(`{"type":"vision_analysis",` +
		`"request_id":"image-main-1",` +
		`"analysis":{"schema_version":"vision-schema-v1",` +
		`"status":"sufficient",` +
		`"combined_problem_text":"如图，AB 垂直于 CD，求角 x 的度数。",` +
		`"images":[{"id":"` + visionImageIDOne + `","ordinal":1}],` +
		`"cross_image_notes":[],"uncertainties":[]},` +
		visionSourceFieldsJSON + `}`)

	if _, err := DecodeEvent(analysisMutated); err == nil {
		t.Fatal("分析 schema_version 误用持久化版本时应被拒绝")
	}

	// 反向不构成错误：持久化版本恰好取 "1" 只是取值相同，
	// 不是把两个概念混为一谈。事件必须同时携带两个字段。
	coincidental := mutatedVisionSource(t, func(fields map[string]any) {
		fields["persistence_schema_version"] = "1"
	})

	event, err := DecodeEvent(coincidental)
	if err != nil {
		t.Fatalf("取值相同不等于概念相同：%v", err)
	}

	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(
		string(encoded),
		`"persistence_schema_version":"1"`,
	) {
		t.Fatalf("持久化结构版本未独立保留：%s", encoded)
	}

	if !strings.Contains(string(encoded), `"schema_version":"1"`) {
		t.Fatalf("分析 schema_version 未独立保留：%s", encoded)
	}
}

func TestAgentRuntimeRequest_ReusableCandidateOnlyForImageMain(t *testing.T) {
	accepted := payloadWithReusableCandidate(
		t,
		validImageRuntimeRequest(),
	)
	if _, err := DecodeRequest(accepted); err != nil {
		t.Fatalf("带图主线的复用候选应被接受：%v", err)
	}

	rejected := map[string]AgentRuntimeRequest{
		"无图主线": validAgentRuntimeRequest(AgentRunModeMain),
		"旁路":   validAgentRuntimeRequest(AgentRunModeSide),
		"复习出题": validReviewRuntimeRequest(
			AgentRunModeReviewGenerate,
		),
		"复习评价": validReviewRuntimeRequest(
			AgentRunModeReviewEvaluate,
		),
	}

	for name, request := range rejected {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeRequest(
				payloadWithReusableCandidate(t, request),
			); err == nil {
				t.Fatal("复用候选只允许用于带图主线")
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsReusableCandidateImageDrift(t *testing.T) {
	tests := map[string]func(map[string]any){
		"编号不同": func(fields map[string]any) {
			firstImage(t, fields)["id"] = visionImageIDTwo
		},
		"缺少图片": func(fields map[string]any) {
			delete(fields, "images")
		},
		"ordinal 漂移": func(fields map[string]any) {
			firstImage(t, fields)["ordinal"] = 2
		},
		"分析图片数不同": func(fields map[string]any) {
			candidate, ok := fields["reusable_vision_analysis"].(map[string]any)
			if !ok {
				t.Fatal("请求缺少复用候选")
			}

			analysis, ok := candidate["analysis"].(map[string]any)
			if !ok {
				t.Fatal("复用候选缺少分析结构")
			}

			analysis["images"] = []any{
				map[string]any{
					"id":      visionImageIDOne,
					"ordinal": 1,
				},
				map[string]any{
					"id":      visionImageIDTwo,
					"ordinal": 2,
				},
			}
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			payload := mutatedImageRequest(
				t,
				func(fields map[string]any) {
					var candidate map[string]any
					if err := json.Unmarshal(
						[]byte(reusableVisionCandidateJSON),
						&candidate,
					); err != nil {
						t.Fatal(err)
					}

					fields["reusable_vision_analysis"] = candidate
					mutate(fields)
				},
			)

			if _, err := DecodeRequest(payload); err == nil {
				t.Fatal("候选分析与请求图片不一致时应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_RejectsInvalidReusableCandidate(t *testing.T) {
	tests := map[string]func(map[string]any){
		"缺少 repaired": func(candidate map[string]any) {
			delete(candidate, "repaired")
		},
		"缺少 model_name": func(candidate map[string]any) {
			delete(candidate, "model_name")
		},
		"缺少分析": func(candidate map[string]any) {
			delete(candidate, "analysis")
		},
		"未知字段": func(candidate map[string]any) {
			candidate["source_fingerprint"] = strings.Repeat("ab", 32)
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			payload := mutatedImageRequest(
				t,
				func(fields map[string]any) {
					var candidate map[string]any
					if err := json.Unmarshal(
						[]byte(reusableVisionCandidateJSON),
						&candidate,
					); err != nil {
						t.Fatal(err)
					}

					mutate(candidate)
					fields["reusable_vision_analysis"] = candidate
				},
			)

			if _, err := DecodeRequest(payload); err == nil {
				t.Fatal("非法复用候选应被拒绝")
			}
		})
	}
}

func TestAgentRuntimeRequest_TextRequestHasNoReusableCandidate(t *testing.T) {
	for name, request := range map[string]AgentRuntimeRequest{
		"纯文字主线": validAgentRuntimeRequest(AgentRunModeMain),
		"旁路":    validAgentRuntimeRequest(AgentRunModeSide),
	} {
		t.Run(name, func(t *testing.T) {
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}

			if strings.Contains(
				string(payload),
				"reusable_vision_analysis",
			) {
				t.Fatalf(
					"纯文字请求不应出现复用候选字段：%s",
					payload,
				)
			}
		})
	}
}

// goldenReusableCandidate 构造与黄金候选字面量同值的候选结构。
func goldenReusableCandidate(t *testing.T) AgentRuntimeReusableVisionAnalysis {
	t.Helper()

	return AgentRuntimeReusableVisionAnalysis{
		Analysis: validGoldenVisionAnalysis(t),
		Source: AgentRuntimeVisionSource{
			ModelName:                "deepseek-flash",
			PromptVersion:            "vision-v1",
			PersistenceSchemaVersion: "vision-schema-v1",
			Repaired:                 false,
		},
	}
}

func TestReusableVisionAnalysis_GoldenBytes(t *testing.T) {
	encoded, err := json.Marshal(goldenReusableCandidate(t))
	if err != nil {
		t.Fatal(err)
	}

	if string(encoded) != reusableVisionCandidateJSON {
		t.Fatalf("黄金复用候选字节不一致：%s", encoded)
	}

	// 带上候选的完整请求必须能往返：Go 编出的字节自己解回来要完全一致。
	request := validImageRuntimeRequest()
	request.ReusableVisionAnalysis = analysisCandidatePointer(
		t,
		encoded,
	)

	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := DecodeRequest(payload)
	if err != nil {
		t.Fatal(err)
	}

	if decoded.ReusableVisionAnalysis == nil {
		t.Fatal("请求往返后缺少复用候选")
	}

	roundTripped, err := json.Marshal(decoded.ReusableVisionAnalysis)
	if err != nil {
		t.Fatal(err)
	}

	if string(roundTripped) != reusableVisionCandidateJSON {
		t.Fatalf("复用候选往返后字节不一致：%s", roundTripped)
	}
}

// analysisCandidatePointer 解码一份候选字面量并返回指针。
func analysisCandidatePointer(
	t *testing.T,
	encoded []byte,
) *AgentRuntimeReusableVisionAnalysis {
	t.Helper()

	candidate := AgentRuntimeReusableVisionAnalysis{}
	if err := json.Unmarshal(encoded, &candidate); err != nil {
		t.Fatal(err)
	}

	return &candidate
}

func TestReusableVisionAnalysis_MaxSizeAnalysisFitsRequest(t *testing.T) {
	// 64 KiB 是本协议允许的最大合法分析内容：它必须能通过协议校验，
	// 也能随请求一起编码进 256 KiB 的请求上限内。
	baseline := analysisWithObservationText(
		t,
		MaxVisionObservationsPerImage,
	)
	target := MaxVisionAnalysisBytes -
		compactAnalysisSize(t, baseline) +
		MaxVisionObservationsPerImage

	analysis := analysisWithObservationText(t, target)

	if size := compactAnalysisSize(t, analysis); size !=
		MaxVisionAnalysisBytes {
		t.Fatalf("边界分析字节数错误：%d", size)
	}

	request := validImageRuntimeRequest()
	request.ReusableVisionAnalysis = &AgentRuntimeReusableVisionAnalysis{
		Analysis: analysis,
		Source: AgentRuntimeVisionSource{
			ModelName:                "deepseek-flash",
			PromptVersion:            "vision-v1",
			PersistenceSchemaVersion: "vision-schema-v1",
			Repaired:                 true,
		},
	}

	if err := request.Validate(); err != nil {
		t.Fatalf("最大合法候选应通过协议校验：%v", err)
	}

	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	if len(payload) > 256*1024 {
		t.Fatalf("最大合法候选超出请求上限：%d", len(payload))
	}
}

func TestProgressStage_AcceptsAnalyzingImages(t *testing.T) {
	if !isProgressStage(AgentProgressStageAnalyzingImages) {
		t.Fatal("读图阶段应在进度白名单内")
	}

	payload := `{"type":"progress","request_id":"image-main-1",` +
		`"stage":"analyzing_images"}`

	event, err := DecodeEvent([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}

	if event.Stage != AgentProgressStageAnalyzingImages {
		t.Fatalf("读图阶段解码错误：%s", event.Stage)
	}

	if err := event.ValidateForMode(AgentRunModeMain); err != nil {
		t.Fatalf("主线的读图进度校验失败：%v", err)
	}
}

// --- 澄清继续运行（协议 1.4）---

const (
	// clarificationID 是澄清行编号；来源消息与来源运行分别是原问题消息和
	// 产生这条澄清的带图主线运行。
	clarificationID        = "66666666-6666-4666-8666-666666666666"
	clarificationMessageID = "55555555-5555-4555-8555-555555555555"

	clarificationSourceMessage = "77777777-7777-4777-8777-777777777777"

	clarificationSourceRun = "88888888-8888-4888-8888-888888888888"

	clarificationSourceQuestion = "如图，AB 垂直于 CD，求角 x 的度数。"

	clarificationQuestion = "请补充题目里缺失的角度条件。"

	clarificationAnswer = "题干最后一行写的是求角 ABC 的度数。"
)

// clarificationSourceAnalysisJSON 是原运行已经落库的 needs_clarification
// 分析（字段顺序与 Python 序列化输出一致）。
//
// 它与任务 11 的三个黄金值同源不同状态：澄清继续运行带回来的是这一份原文，
// Python 必须逐字看到上次未解决的疑点，而不是重新猜一遍。
const clarificationSourceAnalysisJSON = `{"schema_version":"1",` +
	`"status":"needs_clarification",` +
	`"combined_problem_text":"如图，AB 垂直于 CD，求角 x 的度数。",` +
	`"images":[{"id":` +
	`"99999999-9999-4999-8999-999999999999",` +
	`"ordinal":1,"transcribed_text":"题干与图形转写文本",` +
	`"observations":[` +
	`{"text":"题干写明 AB 垂直于 CD",` +
	`"evidence_source":"explicit_text","confidence":0.95,` +
	`"region":{"image_id":` +
	`"99999999-9999-4999-8999-999999999999",` +
	`"x":0.25,"y":0.25,"width":0.5,"height":0.5}}],` +
	`"quality_issues":["blur"]}],` +
	`"cross_image_notes":[],` +
	`"uncertainties":[{"description":"图上没有标注角 x 的具体度数",` +
	`"image_ids":["99999999-9999-4999-8999-999999999999"]}],` +
	`"clarification_question":"请补充题目里缺失的角度条件。"}`

// clarificationMainRequestJSON 是澄清继续主线的黄金 JSON。
//
// 澄清上下文位于末尾；没有澄清上下文的请求仍是原来的字节，只把版本字面量
// 从 1.3 换成 1.5。Python 侧用同一份字面量断言它能原样解析并复现序列化。
const clarificationMainRequestJSON = `{"contract_version":"1.5",` +
	`"request_id":"clarification-main-1",` +
	`"run_id":"11111111-1111-4111-8111-111111111111",` +
	`"mode":"main",` +
	`"memory_search_mode":"off",` +
	`"user":{"id":"22222222-2222-4222-8222-222222222222",` +
	`"role":"student"},` +
	`"conversation":{"id":` +
	`"33333333-3333-4333-8333-333333333333",` +
	`"subject":"physics","education_stage":"high"},` +
	`"message":{"id":` +
	`"55555555-5555-4555-8555-555555555555",` +
	`"sequence_number":8,` +
	`"content":"题干最后一行写的是求角 ABC 的度数。"},` +
	`"context_policy":{"before_sequence":8,` +
	`"history_turn_limit":10,"memory_enabled":false},` +
	`"side_thread_id":null,` +
	`"anchor_message_id":null,` +
	`"locale":"zh-CN",` +
	`"deadline_at":"2026-09-15T20:00:00+08:00",` +
	`"images":[{"id":"99999999-9999-4999-8999-999999999999",` +
	`"ordinal":1,"mime_type":"image/png","size_bytes":123456,` +
	`"width":1600,"height":900,` +
	`"sha256":"0123456789abcdef0123456789abcdef` +
	`0123456789abcdef0123456789abcdef",` +
	`"fetch_url":"https://objects.test/vision/one.png?sig=fixed",` +
	`"expires_at":"2099-01-01T00:00:00+08:00"}],` +
	`"clarification_context":{"id":` +
	`"66666666-6666-4666-8666-666666666666",` +
	`"source_message_id":` +
	`"77777777-7777-4777-8777-777777777777",` +
	`"source_run_id":` +
	`"88888888-8888-4888-8888-888888888888",` +
	`"source_question_content":"如图，AB 垂直于 CD，求角 x 的度数。",` +
	`"clarification_question":"请补充题目里缺失的角度条件。",` +
	`"answer_content":"题干最后一行写的是求角 ABC 的度数。",` +
	`"source_vision_analysis":{"analysis":` +
	clarificationSourceAnalysisJSON + `,` +
	visionSourceFieldsJSON + `}}}`

// clarificationSourceAnalysis 解析黄金来源分析。
//
// 分析字节只有一份：请求黄金字节与解码断言都从同一个字面量出发，
// 避免两处各写一遍导致漂移。
func clarificationSourceAnalysis(t *testing.T) AgentRuntimeVisionAnalysis {
	t.Helper()

	analysis, err := decodeVisionAnalysis(
		[]byte(clarificationSourceAnalysisJSON),
	)
	if err != nil {
		t.Fatal(err)
	}

	return *analysis
}

// goldenClarificationContext 构造与黄金字面量同值的澄清上下文。
func goldenClarificationContext(
	t *testing.T,
) AgentRuntimeClarificationContext {
	t.Helper()

	return AgentRuntimeClarificationContext{
		ID: clarificationID,

		SourceMessageID: clarificationSourceMessage,

		SourceRunID: clarificationSourceRun,

		SourceQuestionContent: clarificationSourceQuestion,

		ClarificationQuestion: clarificationQuestion,

		AnswerContent: clarificationAnswer,

		SourceVisionAnalysis: AgentRuntimeReusableVisionAnalysis{
			Analysis: clarificationSourceAnalysis(t),
			Source: AgentRuntimeVisionSource{
				ModelName:                "deepseek-flash",
				PromptVersion:            "vision-v1",
				PersistenceSchemaVersion: "vision-schema-v1",
				Repaired:                 false,
			},
		},
	}
}

// validClarificationRuntimeRequest 构造带澄清上下文的合法主线请求。
func validClarificationRuntimeRequest(t *testing.T) AgentRuntimeRequest {
	t.Helper()

	request := validImageRuntimeRequest()
	request.RequestID = "clarification-main-1"
	request.Message = AgentRuntimeMessage{
		ID:             clarificationMessageID,
		SequenceNumber: 8,
		Content:        clarificationAnswer,
	}
	request.ContextPolicy.BeforeSequence = 8

	context := goldenClarificationContext(t)
	request.ClarificationContext = &context

	return request
}

// TestAgentRuntimeRequest_ClarificationGoldenBytes 验证澄清继续请求的黄金字节，
// 并确认它能被自己的严格解码器原样解回来。
func TestAgentRuntimeRequest_ClarificationGoldenBytes(t *testing.T) {
	request := validClarificationRuntimeRequest(t)

	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	if string(encoded) != clarificationMainRequestJSON {
		t.Fatalf("澄清请求黄金 JSON 不一致：%s", encoded)
	}

	decoded, err := DecodeRequest([]byte(clarificationMainRequestJSON))
	if err != nil {
		t.Fatal(err)
	}

	context := decoded.ClarificationContext
	if context == nil {
		t.Fatal("澄清请求解码后缺少澄清上下文")
	}

	if context.ID != clarificationID ||
		context.SourceMessageID != clarificationSourceMessage ||
		context.SourceRunID != clarificationSourceRun ||
		context.SourceQuestionContent != clarificationSourceQuestion ||
		context.ClarificationQuestion != clarificationQuestion ||
		context.AnswerContent != clarificationAnswer {
		t.Fatalf("澄清上下文字段解码错误：%+v", context)
	}

	if decoded.Message.Content != clarificationAnswer {
		t.Fatalf(
			"继续运行的用户消息必须就是澄清回答：%q",
			decoded.Message.Content,
		)
	}

	source := context.SourceVisionAnalysis
	if source.Source.ModelName != "deepseek-flash" ||
		source.Source.PromptVersion != "vision-v1" ||
		source.Source.PersistenceSchemaVersion != "vision-schema-v1" ||
		source.Source.Repaired {
		t.Fatalf("澄清来源字段解码错误：%+v", source.Source)
	}

	if source.Analysis.Status != AgentVisionStatusNeedsClarification {
		t.Fatalf(
			"来源分析状态必须是 needs_clarification：%s",
			source.Analysis.Status,
		)
	}

	if source.Analysis.ClarificationQuestion == nil ||
		*source.Analysis.ClarificationQuestion != clarificationQuestion {
		t.Fatalf("来源分析必须原样带回澄清问题：%+v", source.Analysis)
	}

	if len(source.Analysis.Uncertainties) != 1 {
		t.Fatalf("来源分析必须保留上次未解决的疑点：%+v", source.Analysis)
	}
}

// TestAgentRuntimeRequest_PlainRequestsOmitClarificationContext 验证没有澄清
// 上下文时字段完全省略，不写 null。
func TestAgentRuntimeRequest_PlainRequestsOmitClarificationContext(
	t *testing.T,
) {
	requests := map[string]AgentRuntimeRequest{
		"纯文字主线": validAgentRuntimeRequest(AgentRunModeMain),
		"旁路":    validAgentRuntimeRequest(AgentRunModeSide),
		"带图主线":  validImageRuntimeRequest(),
	}

	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}

			if strings.Contains(
				string(payload),
				"clarification_context",
			) {
				t.Fatalf(
					"没有澄清上下文时字段必须完全省略：%s",
					payload,
				)
			}
		})
	}
}

// TestAgentRuntimeRequest_RejectsInvalidClarificationContext 逐条验证协议 7.3
// 的两端严格校验：只允许主线、必须带图、消息正文等于回答、来源分析状态与
// 问题一致、图片顺序一致、三个文本非空且在冻结上限内。
func TestAgentRuntimeRequest_RejectsInvalidClarificationContext(
	t *testing.T,
) {
	clarificationView := func(
		tt *testing.T,
		fields map[string]any,
	) map[string]any {
		tt.Helper()

		context, ok := fields["clarification_context"].(map[string]any)
		if !ok {
			tt.Fatal("请求缺少澄清上下文")
		}

		return context
	}

	sourceAnalysisView := func(
		tt *testing.T,
		context map[string]any,
	) map[string]any {
		tt.Helper()

		source, ok := context["source_vision_analysis"].(map[string]any)
		if !ok {
			tt.Fatal("澄清上下文缺少来源分析")
		}

		analysis, ok := source["analysis"].(map[string]any)
		if !ok {
			tt.Fatal("来源分析结构错误")
		}

		return analysis
	}

	tests := map[string]func(*testing.T, map[string]any){
		"旁路模式": func(tt *testing.T, fields map[string]any) {
			fields["mode"] = "side"
			fields["side_thread_id"] = testRuntimeSideThreadID
			fields["anchor_message_id"] = testRuntimeAnchorID
		},
		"复习模式": func(tt *testing.T, fields map[string]any) {
			fields["mode"] = "review_generate"
		},
		"没有图片": func(tt *testing.T, fields map[string]any) {
			delete(fields, "images")
		},
		"消息正文与回答不同": func(tt *testing.T, fields map[string]any) {
			message := fields["message"].(map[string]any)
			message["content"] = "另一个问题"
		},
		"来源分析状态不是需要澄清": func(
			tt *testing.T,
			fields map[string]any,
		) {
			context := clarificationView(tt, fields)
			analysis := sourceAnalysisView(tt, context)
			analysis["status"] = "sufficient"
		},
		"来源分析问题不同": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			analysis := sourceAnalysisView(tt, context)
			analysis["clarification_question"] = "另一个澄清问题"
		},
		"来源分析图片编号不同": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			analysis := sourceAnalysisView(tt, context)

			images, ok := analysis["images"].([]any)
			if !ok || len(images) == 0 {
				tt.Fatal("来源分析缺少图片")
			}

			images[0].(map[string]any)["id"] = visionImageIDTwo
		},
		"来源分析图片 ordinal 漂移": func(
			tt *testing.T,
			fields map[string]any,
		) {
			context := clarificationView(tt, fields)
			analysis := sourceAnalysisView(tt, context)

			images, ok := analysis["images"].([]any)
			if !ok || len(images) == 0 {
				tt.Fatal("来源分析缺少图片")
			}

			images[0].(map[string]any)["ordinal"] = 2
		},
		"来源分析图片数量不同": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			analysis := sourceAnalysisView(tt, context)

			analysis["images"] = []any{
				map[string]any{
					"id":      visionImageIDOne,
					"ordinal": 1,
				},
				map[string]any{
					"id":      visionImageIDTwo,
					"ordinal": 2,
				},
			}
		},
		"原问题为空": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["source_question_content"] = ""
		},
		"澄清问题为空": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["clarification_question"] = ""
		},
		"回答为空": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["answer_content"] = ""

			message := fields["message"].(map[string]any)
			message["content"] = ""
		},
		"原问题超长": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["source_question_content"] = strings.Repeat(
				"题",
				MaxMainQuestionLength+1,
			)
		},
		"澄清问题超长": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["clarification_question"] = strings.Repeat(
				"问",
				MaxVisionClarificationQuestionLength+1,
			)
		},
		"回答超长": func(tt *testing.T, fields map[string]any) {
			answer := strings.Repeat(
				"答",
				MaxClarificationAnswerLength+1,
			)
			context := clarificationView(tt, fields)
			context["answer_content"] = answer

			message := fields["message"].(map[string]any)
			message["content"] = answer
		},
		"澄清编号不是 UUID": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["id"] = "clarification-1"
		},
		"来源消息编号不是 UUID": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["source_message_id"] = "message-1"
		},
		"来源运行编号不是 UUID": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["source_run_id"] = "run-1"
		},
		"来源模型名为空": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			source := context["source_vision_analysis"].(map[string]any)
			source["model_name"] = ""
		},
		"来源缺少 repaired": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			source := context["source_vision_analysis"].(map[string]any)
			delete(source, "repaired")
		},
		"来源缺少分析": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			source := context["source_vision_analysis"].(map[string]any)
			delete(source, "analysis")
		},
		"上下文里有未知字段": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			context["source_fingerprint"] = strings.Repeat("ab", 32)
		},
		"上下文缺少回答": func(tt *testing.T, fields map[string]any) {
			context := clarificationView(tt, fields)
			delete(context, "answer_content")
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			payload := mutateJSON(
				t,
				validClarificationRuntimeRequest(t),
				func(fields map[string]any) {
					mutate(t, fields)
				},
			)

			if _, err := DecodeRequest(payload); err == nil {
				t.Fatal("非法澄清上下文应被拒绝")
			}
		})
	}
}

// TestAgentRuntimeRequest_AcceptsClarificationContextBoundaries 验证三个文本的
// 冻结上限是闭区间：恰好等于上限仍然合法，多一个字符才拒绝。
func TestAgentRuntimeRequest_AcceptsClarificationContextBoundaries(
	t *testing.T,
) {
	answer := strings.Repeat("答", MaxClarificationAnswerLength)
	question := strings.Repeat("问", MaxVisionClarificationQuestionLength)
	source := strings.Repeat("题", MaxMainQuestionLength)

	request := validClarificationRuntimeRequest(t)
	request.ClarificationContext.SourceQuestionContent = source
	request.ClarificationContext.ClarificationQuestion = question
	request.ClarificationContext.AnswerContent = answer
	request.Message.Content = answer

	// 问题两处必须一致：上下文里的问题与来源分析里的问题是同一个事实的
	// 两种出现位置，改一处就必须改另一处，否则请求自相矛盾。
	request.ClarificationContext.SourceVisionAnalysis.Analysis.ClarificationQuestion = &question

	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := DecodeRequest(payload); err != nil {
		t.Fatalf("恰好等于上限的澄清请求应被接受：%v", err)
	}
}
