package service

import (
	"context" // 传递业务调用上下文并断言缓存失效上下文。
	"errors"  // 构造并判定模拟仓储错误。
	"strings" // 构造超长、空白与非法 UTF-8 输入。
	"testing" // 提供 Go 测试能力。
	"time"    // 断言传给仓储的图片延期周期。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 断言失效作用域的种类常量。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造澄清与运行事实。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储输入输出与稳定哨兵。
)

const (
	// imageClarificationTestUserID 等三个编号都是固定规范 UUID：断言规范化结果
	// 时不需要再经过随机数，失败输出也保持可复现。
	imageClarificationTestUserID = "9a7f0f4c-6b1e-4f2a-9c3d-5e8b7a6c5d41"

	imageClarificationTestClarificationID = "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e0f"

	imageClarificationTestConversationID = "2b3c4d5e-6f70-4a1b-8c2d-3e4f5a6b7c8d"

	imageClarificationTestRequestID = "clar-answer-request-1"

	imageClarificationTestAnswer = "题干最后一行写的是求 ∠ABC"

	// imageClarificationTestBoundTTL 是服务必须原样传给仓储的图片延期周期。
	imageClarificationTestBoundTTL = 72 * time.Hour
)

// fakeImageClarificationStore 记录每次仓储调用并返回固定结果。
//
// 它同时充当"输入边界是否在仓储之前收口"的证据：断言 calls 为空就说明服务
// 没有把非法输入交下去，而不是靠错误类型反推。
type fakeImageClarificationStore struct {
	calls []repository.ResolveImageClarificationInput

	result *repository.ResolveImageClarificationResult

	err error
}

func (f *fakeImageClarificationStore) Resolve(
	_ context.Context,
	input repository.ResolveImageClarificationInput,
) (*repository.ResolveImageClarificationResult, error) {
	f.calls = append(f.calls, input)

	if f.err != nil {
		return nil, f.err
	}

	if f.result == nil {
		return nil, errors.New("测试夹具缺少仓储结果")
	}

	return f.result, nil
}

// newImageClarificationServiceFixture 构造带固定 BoundTTL 的澄清服务。
func newImageClarificationServiceFixture(
	t *testing.T,
	store ImageClarificationStore,
	spy *contextCacheSpy,
) *ImageClarificationService {
	t.Helper()

	clarificationService, err := NewImageClarificationService(
		store,
		ImageClarificationDependencies{
			ContextCache: spy,
			BoundTTL:     imageClarificationTestBoundTTL,
		},
	)
	if err != nil {
		t.Fatalf("构造澄清服务失败: %v", err)
	}

	return clarificationService
}

// imageClarificationTestResult 构造一次已经解决的澄清与继续运行。
func imageClarificationTestResult() *repository.ResolveImageClarificationResult {
	answer := imageClarificationTestAnswer
	resolvedAt := time.Date(2026, 9, 29, 10, 0, 0, 0, time.UTC)
	runID := "7c8d9e0f-1a2b-4c3d-9e4f-5a6b7c8d9e0f"

	return &repository.ResolveImageClarificationResult{
		Clarification: model.ImageClarification{
			ID:                    imageClarificationTestClarificationID,
			ConversationID:        imageClarificationTestConversationID,
			SourceMessageID:       "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f",
			SourceRunID:           &runID,
			QuestionContent:       "请问题干最后一行写的是什么？",
			AnswerContent:         &answer,
			Status:                model.ImageClarificationStatusResolved,
			AnswerRequestID:       imageClarificationStringPointer(imageClarificationTestRequestID),
			ContinuationRequestID: imageClarificationStringPointer(imageClarificationTestRequestID),
			ResolvedAt:            &resolvedAt,
			CreatedAt:             resolvedAt.Add(-time.Hour),
			UpdatedAt:             resolvedAt,
			Version:               2,
		},
		Turn: repository.AgentRunTurn{
			UserMessage: model.Message{
				ID:             "4d5e6f70-8a9b-4c1d-9e2f-3a4b5c6d7e8f",
				ConversationID: imageClarificationTestConversationID,
				SequenceNumber: 3,
				Role:           model.MessageRoleUser,
				Content:        imageClarificationTestAnswer,
				Status:         model.MessageStatusCompleted,
				Version:        1,
			},
			AssistantMessage: model.Message{
				ID:             "5e6f7081-9a0b-4c2d-8e3f-4a5b6c7d8e9f",
				ConversationID: imageClarificationTestConversationID,
				SequenceNumber: 4,
				Role:           model.MessageRoleAssistant,
				Status:         model.MessageStatusPending,
				Version:        1,
			},
			Run: model.AgentRun{
				ID:             runID,
				ConversationID: imageClarificationTestConversationID,
				Status:         model.AgentRunStatusPending,
				Version:        1,
			},
			Images: []model.AIImage{
				{
					ID:               "6f708192-a0b1-4c3d-9e4f-5a6b7c8d9e0f",
					Status:           model.AIImageStatusReady,
					OriginalFilename: "题干.png",
				},
			},
		},
	}
}

// imageClarificationStringPointer 返回字符串指针，供可空字段构造使用。
func imageClarificationStringPointer(value string) *string {
	return &value
}

// validImageClarificationAnswerInput 返回一份合法输入，测试按需覆盖单字段。
func validImageClarificationAnswerInput() ImageClarificationAnswerInput {
	return ImageClarificationAnswerInput{
		ClarificationID: imageClarificationTestClarificationID,
		RequestID:       imageClarificationTestRequestID,
		Answer:          imageClarificationTestAnswer,
	}
}

// invalidUTF8Text 是一段非法 UTF-8 文本，用于验证编码边界。
func invalidUTF8Text() string {
	return string([]byte{0xff, 0xfe, 0xfd})
}

func TestImageClarificationService_AnswerRejectsInvalidInputs(t *testing.T) {
	tooLongAnswer := strings.Repeat("字", MaxImageClarificationAnswerLength+1)
	tooLongRequestID := strings.Repeat("a", MaxAgentRequestIDLength+1)

	cases := []struct {
		name     string
		userID   string
		input    ImageClarificationAnswerInput
		expected error
	}{
		{
			name:     "用户编号为空",
			userID:   "",
			input:    validImageClarificationAnswerInput(),
			expected: ErrImageClarificationUnavailable,
		},
		{
			name:     "用户编号不是 UUID",
			userID:   "not-a-user-id",
			input:    validImageClarificationAnswerInput(),
			expected: ErrImageClarificationUnavailable,
		},
		{
			name:     "用户编号非法 UTF-8",
			userID:   invalidUTF8Text(),
			input:    validImageClarificationAnswerInput(),
			expected: ErrImageClarificationUnavailable,
		},
		{
			name:   "澄清编号为空",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: "",
				RequestID:       imageClarificationTestRequestID,
				Answer:          imageClarificationTestAnswer,
			},
			expected: ErrInvalidImageClarificationID,
		},
		{
			name:   "澄清编号不是 UUID",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: "clarification-1",
				RequestID:       imageClarificationTestRequestID,
				Answer:          imageClarificationTestAnswer,
			},
			expected: ErrInvalidImageClarificationID,
		},
		{
			name:   "澄清编号非法 UTF-8",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: invalidUTF8Text(),
				RequestID:       imageClarificationTestRequestID,
				Answer:          imageClarificationTestAnswer,
			},
			expected: ErrInvalidImageClarificationID,
		},
		{
			name:   "请求编号为空",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: imageClarificationTestClarificationID,
				RequestID:       "",
				Answer:          imageClarificationTestAnswer,
			},
			expected: ErrInvalidAgentRequestID,
		},
		{
			name:   "请求编号超长",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: imageClarificationTestClarificationID,
				RequestID:       tooLongRequestID,
				Answer:          imageClarificationTestAnswer,
			},
			expected: ErrInvalidAgentRequestID,
		},
		{
			name:   "请求编号非法 UTF-8",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: imageClarificationTestClarificationID,
				RequestID:       invalidUTF8Text(),
				Answer:          imageClarificationTestAnswer,
			},
			expected: ErrInvalidAgentRequestID,
		},
		{
			name:   "回答为空",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: imageClarificationTestClarificationID,
				RequestID:       imageClarificationTestRequestID,
				Answer:          "",
			},
			expected: ErrInvalidImageClarificationAnswer,
		},
		{
			name:   "回答只有空白",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: imageClarificationTestClarificationID,
				RequestID:       imageClarificationTestRequestID,
				Answer:          " \t\n ",
			},
			expected: ErrInvalidImageClarificationAnswer,
		},
		{
			name:   "回答超长",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: imageClarificationTestClarificationID,
				RequestID:       imageClarificationTestRequestID,
				Answer:          tooLongAnswer,
			},
			expected: ErrInvalidImageClarificationAnswer,
		},
		{
			name:   "回答非法 UTF-8",
			userID: imageClarificationTestUserID,
			input: ImageClarificationAnswerInput{
				ClarificationID: imageClarificationTestClarificationID,
				RequestID:       imageClarificationTestRequestID,
				Answer:          invalidUTF8Text(),
			},
			expected: ErrInvalidImageClarificationAnswer,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &fakeImageClarificationStore{result: imageClarificationTestResult()}
			spy := &contextCacheSpy{}
			clarificationService := newImageClarificationServiceFixture(t, store, spy)

			result, err := clarificationService.Answer(
				context.Background(),
				testCase.userID,
				testCase.input,
			)

			if !errors.Is(err, testCase.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", testCase.expected, err)
			}
			if result != nil {
				t.Fatalf("非法输入不应返回结果：%+v", result)
			}
			if len(store.calls) != 0 {
				t.Fatalf("非法输入不应调用仓储：%+v", store.calls)
			}
			if len(spy.scopes) != 0 || len(spy.sets) != 0 {
				t.Fatalf(
					"失败路径不应触碰缓存：%+v %+v",
					spy.scopes,
					spy.sets,
				)
			}
		})
	}
}

func TestImageClarificationService_AnswerNormalizesBeforeRepository(t *testing.T) {
	answer := "  " + imageClarificationTestAnswer + "  "
	paddedInput := ImageClarificationAnswerInput{
		ClarificationID: " " + strings.ToUpper(imageClarificationTestClarificationID) + " ",
		RequestID:       "  " + imageClarificationTestRequestID + "  ",
		Answer:          answer,
	}

	store := &fakeImageClarificationStore{result: imageClarificationTestResult()}
	spy := &contextCacheSpy{}
	clarificationService := newImageClarificationServiceFixture(t, store, spy)

	if _, err := clarificationService.Answer(
		context.Background(),
		strings.ToUpper(imageClarificationTestUserID),
		paddedInput,
	); err != nil {
		t.Fatalf("规范化输入应当成功：%v", err)
	}

	if len(store.calls) != 1 {
		t.Fatalf("预期一次仓储调用，实际为 %d", len(store.calls))
	}

	call := store.calls[0]
	if call.UserID != imageClarificationTestUserID {
		t.Fatalf("用户编号没有规范化为小写规范 UUID：%s", call.UserID)
	}
	if call.ClarificationID != imageClarificationTestClarificationID {
		t.Fatalf("澄清编号没有规范化：%s", call.ClarificationID)
	}
	if call.RequestID != imageClarificationTestRequestID {
		t.Fatalf("请求编号没有去掉首尾空白：%q", call.RequestID)
	}
	if call.AnswerContent != imageClarificationTestAnswer {
		t.Fatalf("回答没有规范化：%q", call.AnswerContent)
	}
	if call.BoundTTL != imageClarificationTestBoundTTL {
		t.Fatalf("图片延期周期没有原样传入：%s", call.BoundTTL)
	}

	// 调用方字符串是不可变值：规范化只产生新字符串，不会就地修改入参。
	if paddedInput.Answer != answer ||
		!strings.HasPrefix(paddedInput.Answer, "  ") ||
		!strings.HasSuffix(paddedInput.Answer, "  ") {
		t.Fatalf("服务修改了调用方的回答字符串：%q", paddedInput.Answer)
	}
}

func TestImageClarificationService_AnswerReturnsFirstSuccess(t *testing.T) {
	expected := imageClarificationTestResult()
	store := &fakeImageClarificationStore{result: expected}
	spy := &contextCacheSpy{}
	clarificationService := newImageClarificationServiceFixture(t, store, spy)

	result, err := clarificationService.Answer(
		context.Background(),
		imageClarificationTestUserID,
		validImageClarificationAnswerInput(),
	)
	if err != nil {
		t.Fatalf("首次回答应当成功：%v", err)
	}
	if result == nil {
		t.Fatal("首次回答必须返回结果")
	}
	if result.Replayed {
		t.Fatal("首次回答不是幂等重放")
	}
	if result.Clarification.ID != expected.Clarification.ID ||
		result.Clarification.Version != expected.Clarification.Version ||
		result.Turn.Run.ID != expected.Turn.Run.ID {
		t.Fatalf("返回结果不是仓储提交后的事实：%+v", result)
	}

	// 提交后必须按用户与会话失效主线近期上下文，且不预热任何缓存。
	if len(spy.scopes) != 1 {
		t.Fatalf("预期一次缓存失效，实际为 %d", len(spy.scopes))
	}
	scope := spy.scopes[0]
	if scope.Kind != cache.ContextCacheKindMainRecent ||
		scope.UserID != imageClarificationTestUserID ||
		scope.ConversationID != imageClarificationTestConversationID {
		t.Fatalf("缓存失效作用域不正确：%+v", scope)
	}
	if len(spy.sets) != 0 {
		t.Fatalf("成功路径不应预热缓存：%+v", spy.sets)
	}
}

func TestImageClarificationService_AnswerReturnsReplay(t *testing.T) {
	expected := imageClarificationTestResult()
	expected.Replayed = true

	store := &fakeImageClarificationStore{result: expected}
	spy := &contextCacheSpy{}
	clarificationService := newImageClarificationServiceFixture(t, store, spy)

	result, err := clarificationService.Answer(
		context.Background(),
		imageClarificationTestUserID,
		validImageClarificationAnswerInput(),
	)
	if err != nil {
		t.Fatalf("幂等重放应当成功：%v", err)
	}
	if result == nil || !result.Replayed {
		t.Fatal("幂等重放必须原样返回 Replayed 标记")
	}

	// 重放没有写入数据库，但读取的仍是同一会话的最新状态，同样要失效一次。
	if len(spy.scopes) != 1 {
		t.Fatalf("重放后预期一次缓存失效，实际为 %d", len(spy.scopes))
	}
}

func TestImageClarificationService_AnswerPreservesRepositorySentinels(t *testing.T) {
	sentinels := []error{
		repository.ErrImageClarificationNotFound,
		repository.ErrImageClarificationConflict,
		repository.ErrImageClarificationAnswerInvalid,
		repository.ErrImageClarificationStateConflict,
		repository.ErrImageClarificationUnavailable,
		repository.ErrAgentRunActiveConflict,
		repository.ErrAgentRunNotFound,
		repository.ErrAIImageExpired,
		repository.ErrAIImageNotBindable,
		repository.ErrAIImageNotFound,
	}

	for _, sentinel := range sentinels {
		t.Run(sentinel.Error(), func(t *testing.T) {
			store := &fakeImageClarificationStore{err: sentinel}
			spy := &contextCacheSpy{}
			clarificationService := newImageClarificationServiceFixture(
				t,
				store,
				spy,
			)

			result, err := clarificationService.Answer(
				context.Background(),
				imageClarificationTestUserID,
				validImageClarificationAnswerInput(),
			)

			if !errors.Is(err, sentinel) {
				t.Fatalf("仓储哨兵不可判定：%v", err)
			}
			if result != nil {
				t.Fatal("失败路径不应返回结果")
			}
			if err.Error() != sentinel.Error() {
				t.Fatalf("对外文案必须是稳定哨兵文本：%q", err.Error())
			}
			if len(spy.scopes) != 0 || len(spy.sets) != 0 {
				t.Fatalf("失败路径不应触碰缓存：%+v", spy.sets)
			}
		})
	}
}

func TestImageClarificationService_AnswerWrapsUnknownRepositoryFailure(t *testing.T) {
	// 底层驱动错误可能带 SQL 片段、约束名或参数值，绝不能进入对外文案。
	driverError := errors.New(
		`ERROR: duplicate key value violates unique constraint "image_clarifications_pkey" (SQLSTATE 23505)`,
	)

	store := &fakeImageClarificationStore{err: driverError}
	spy := &contextCacheSpy{}
	clarificationService := newImageClarificationServiceFixture(t, store, spy)

	result, err := clarificationService.Answer(
		context.Background(),
		imageClarificationTestUserID,
		validImageClarificationAnswerInput(),
	)

	if !errors.Is(err, ErrImageClarificationUnavailable) {
		t.Fatalf("未知仓储失败应映射为依赖不可用：%v", err)
	}
	if result != nil {
		t.Fatal("失败路径不应返回结果")
	}
	if !errors.Is(err, driverError) {
		t.Fatal("底层原因必须留在错误链里，便于服务端判定")
	}
	for _, leak := range []string{
		"SQLSTATE",
		"duplicate key",
		"image_clarifications_pkey",
		"constraint",
	} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("对外文案泄露了底层细节 %q：%s", leak, err.Error())
		}
	}
	if len(spy.scopes) != 0 || len(spy.sets) != 0 {
		t.Fatalf("失败路径不应触碰缓存：%+v", spy.sets)
	}
}

func TestImageClarificationService_AnswerSkipsCacheOnFailure(t *testing.T) {
	for _, sentinel := range []error{
		repository.ErrImageClarificationConflict,
		repository.ErrImageClarificationUnavailable,
	} {
		store := &fakeImageClarificationStore{err: sentinel}
		spy := &contextCacheSpy{}
		clarificationService := newImageClarificationServiceFixture(t, store, spy)

		if _, err := clarificationService.Answer(
			context.Background(),
			imageClarificationTestUserID,
			validImageClarificationAnswerInput(),
		); err == nil {
			t.Fatal("预期失败")
		}

		if len(spy.scopes) != 0 {
			t.Fatalf("非成功路径必须没有失效写入：%+v", spy.scopes)
		}
		if len(spy.sets) != 0 {
			t.Fatalf("非成功路径必须没有预热写入：%+v", spy.sets)
		}
	}
}

func TestImageClarificationService_AnswerSurvivesCacheFailure(t *testing.T) {
	// 数据库提交已经成功，缓存失效是尽力而为：失效失败不得伪装成回滚。
	store := &fakeImageClarificationStore{result: imageClarificationTestResult()}
	spy := &contextCacheSpy{err: errors.New("缓存后端不可用")}
	clarificationService := newImageClarificationServiceFixture(t, store, spy)

	result, err := clarificationService.Answer(
		context.Background(),
		imageClarificationTestUserID,
		validImageClarificationAnswerInput(),
	)
	if err != nil {
		t.Fatalf("缓存失效失败不应让回答失败：%v", err)
	}
	if result == nil || result.Clarification.ID != imageClarificationTestClarificationID {
		t.Fatalf("缓存失效失败不应影响返回结果：%+v", result)
	}
	if len(spy.scopes) != 1 {
		t.Fatalf("预期仍然尝试失效一次，实际为 %d", len(spy.scopes))
	}
}

func TestImageClarificationService_ConstructorRejectsInvalidConfig(t *testing.T) {
	store := &fakeImageClarificationStore{result: imageClarificationTestResult()}

	cases := []struct {
		name     string
		store    ImageClarificationStore
		boundTTL time.Duration
		expected error
	}{
		{
			name:     "缺少仓储",
			store:    nil,
			boundTTL: imageClarificationTestBoundTTL,
			expected: ErrImageClarificationStoreRequired,
		},
		{
			name:     "延期周期为零",
			store:    store,
			boundTTL: 0,
			expected: ErrInvalidImageClarificationOptions,
		},
		{
			name:     "延期周期为负",
			store:    store,
			boundTTL: -time.Hour,
			expected: ErrInvalidImageClarificationOptions,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clarificationService, err := NewImageClarificationService(
				testCase.store,
				ImageClarificationDependencies{
					ContextCache: &contextCacheSpy{},
					BoundTTL:     testCase.boundTTL,
				},
			)

			if !errors.Is(err, testCase.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", testCase.expected, err)
			}
			if clarificationService != nil {
				t.Fatal("构造失败不应返回服务")
			}
		})
	}
}

func TestImageClarificationService_AnswerGuardsNilDependencies(t *testing.T) {
	cases := []struct {
		name  string
		build func() *ImageClarificationService
	}{
		{
			name: "服务为空",
			build: func() *ImageClarificationService {
				return nil
			},
		},
		{
			name: "仓储在零值服务里为空",
			build: func() *ImageClarificationService {
				return &ImageClarificationService{}
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clarificationService := testCase.build()

			result, err := clarificationService.Answer(
				context.Background(),
				imageClarificationTestUserID,
				validImageClarificationAnswerInput(),
			)

			if !errors.Is(err, ErrImageClarificationUnavailable) {
				t.Fatalf("缺少依赖必须失败关闭：%v", err)
			}
			if result != nil {
				t.Fatal("缺少依赖不应返回结果")
			}
		})
	}
}
