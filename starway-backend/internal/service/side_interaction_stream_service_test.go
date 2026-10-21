package service

import (
	"context" // 构造旁路流取消上下文。
	"errors"  // 判断 Runtime 不可用的稳定业务错误。
	"testing" // 执行旁路流式编排断言。
	"time"    // 构造稳定的运行时间。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 构造 Runtime 事件并校验 side 契约。
	"github.com/wxw-wxw-wxw/starway/internal/cache"        // 断言旁路回答完成后失效线程缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 构造旁路线程、轮次和运行模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 实现旁路流式仓储假对象。
)

const (
	sideStreamUserID       = "11111111-1111-4111-8111-111111111111"
	sideStreamConversation = "22222222-2222-4222-8222-222222222222"
	sideStreamThreadID     = "33333333-3333-4333-8333-333333333333"
	sideStreamAnchorID     = "44444444-4444-4444-8444-444444444444"
	sideStreamInteraction  = "55555555-5555-4555-8555-555555555555"
	sideStreamRunID        = "66666666-6666-4666-8666-666666666666"
)

type sideStreamRepositoryFake struct {
	context               *repository.SideInteractionRuntimeContext
	started               int
	completed             int
	failed                int
	cancelled             int
	nextRecentSnapshot    *repository.SideRecentContextSnapshot
	nextRecentSnapshotErr error
}

func (f *sideStreamRepositoryFake) GetNextSideRecentContextSnapshot(
	context.Context,
	string,
	string,
	int,
) (*repository.SideRecentContextSnapshot, error) {
	return f.nextRecentSnapshot, f.nextRecentSnapshotErr
}

func (f *sideStreamRepositoryFake) GetRuntimeContext(
	context.Context,
	string,
	string,
) (*repository.SideInteractionRuntimeContext, error) {
	return f.context, nil
}

func (f *sideStreamRepositoryFake) StartSideInteraction(
	_ context.Context,
	runID string,
	expectedVersion int,
	startedAt time.Time,
) (*model.AgentRun, error) {
	f.started++
	run := f.context.Run
	run.ID = runID
	run.Version = expectedVersion + 1
	run.Status = model.AgentRunStatusRunning
	run.StartedAt = &startedAt
	return &run, nil
}

func (f *sideStreamRepositoryFake) CompleteSideInteraction(
	_ context.Context,
	input repository.CompleteSideInteractionInput,
) (*repository.SideInteractionRun, error) {
	f.completed++
	run := f.context.Run
	run.Status = model.AgentRunStatusCompleted
	run.Version = input.ExpectedVersion + 1
	interaction := f.context.Interaction
	interaction.AnswerContent = input.AnswerContent
	return &repository.SideInteractionRun{Interaction: interaction, LatestRun: &run}, nil
}

func (f *sideStreamRepositoryFake) FailSideInteraction(
	_ context.Context,
	input repository.FinishSideInteractionInput,
) (*model.AgentRun, error) {
	f.failed++
	run := f.context.Run
	run.Status = model.AgentRunStatusFailed
	run.Version = input.ExpectedVersion + 1
	return &run, nil
}

func (f *sideStreamRepositoryFake) CancelSideInteraction(
	_ context.Context,
	input repository.FinishSideInteractionInput,
) (*model.AgentRun, error) {
	f.cancelled++
	run := f.context.Run
	run.Status = model.AgentRunStatusCancelled
	run.Version = input.ExpectedVersion + 1
	return &run, nil
}

func newSideStreamContext(now time.Time) *repository.SideInteractionRuntimeContext {
	subject := "physics"
	stage := "high"
	return &repository.SideInteractionRuntimeContext{
		UserID:                     sideStreamUserID,
		UserRole:                   model.UserRoleStudent,
		UserStatus:                 model.UserStatusActive,
		ConversationSubject:        &subject,
		ConversationEducationStage: &stage,
		Thread: model.SideThread{
			ID:              sideStreamThreadID,
			ConversationID:  sideStreamConversation,
			AnchorMessageID: sideStreamAnchorID,
			Version:         1,
			NextTurnNumber:  2,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		Interaction: model.SideInteraction{
			ID:              sideStreamInteraction,
			SideThreadID:    sideStreamThreadID,
			TurnNumber:      1,
			QuestionContent: "这个公式为什么成立？",
			AnswerContent:   "",
			Version:         1,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		AnchorMessage: model.Message{
			ID:             sideStreamAnchorID,
			ConversationID: sideStreamConversation,
			SequenceNumber: 2,
			Role:           model.MessageRoleAssistant,
			Content:        "主回答锚点",
			Status:         model.MessageStatusCompleted,
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		Run: model.AgentRun{
			ID:                sideStreamRunID,
			ConversationID:    sideStreamConversation,
			Mode:              model.AgentRunModeSide,
			MemorySearchMode:  model.AgentRunMemorySearchModeAuto,
			SideInteractionID: stringReference(sideStreamInteraction),
			RequestID:         "side-stream-request",
			Status:            model.AgentRunStatusPending,
			Version:           1,
			CreatedAt:         now,
			UpdatedAt:         now,
		},
	}
}

func TestSideInteractionStreamServiceStream(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	repositoryFake := &sideStreamRepositoryFake{
		context: newSideStreamContext(now),
		nextRecentSnapshot: &repository.SideRecentContextSnapshot{
			ConversationID:  sideStreamConversation,
			DataVersion:     4,
			Boundary:        2,
			MainDataVersion: 7,
			MainBoundary:    3,
			Value: cache.SideRecentContextCache{
				History: []cache.SideTurnContextCache{{
					TurnNumber: 1, QuestionContent: "旧旁路问题", AnswerContent: "旧旁路回答",
				}},
			},
		},
	}
	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			if request.Mode != agentruntime.AgentRunModeSide ||
				request.MemorySearchMode != agentruntime.AgentMemorySearchModeAuto ||
				request.SideThreadID == nil || request.AnchorMessageID == nil {
				t.Fatalf("旁路请求未携带记忆模式、线程和锚点")
			}
			for _, event := range []agentruntime.AgentRuntimeEvent{
				{Type: agentruntime.AgentRuntimeEventProgress, RequestID: request.RequestID, Stage: agentruntime.AgentProgressStageGeneratingAnswer},
				{Type: agentruntime.AgentRuntimeEventDelta, RequestID: request.RequestID, Content: "旁路回答"},
				{Type: agentruntime.AgentRuntimeEventCompleted, RequestID: request.RequestID},
			} {
				if err := onEvent(event); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
	service := NewSideInteractionStreamService(repositoryFake, runtimeFake, agentRunStreamTestConfig(), nil, cacheSpy)
	service.now = func() time.Time { return now.Add(time.Second) }

	events := make([]AgentRunStreamEvent, 0)
	err := service.Stream(context.Background(), sideStreamUserID, "side-stream-request", func(event AgentRunStreamEvent) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatalf("旁路流执行失败：%v", err)
	}
	if repositoryFake.started != 1 || repositoryFake.completed != 1 || repositoryFake.failed != 0 || repositoryFake.cancelled != 0 {
		t.Fatalf("旁路终态调用不正确：%+v", repositoryFake)
	}
	if len(events) != 4 || events[0].Type != AgentRunStreamEventStarted || events[1].Type != AgentRunStreamEventProgress || events[2].Type != AgentRunStreamEventDelta || events[3].Type != AgentRunStreamEventCompleted {
		t.Fatalf("旁路事件顺序不正确：%+v", events)
	}
	if len(cacheSpy.scopes) != 2 ||
		cacheSpy.scopes[0].Kind != cache.ContextCacheKindSideOverview ||
		cacheSpy.scopes[1].Kind != cache.ContextCacheKindSideRecent ||
		cacheSpy.scopes[0].UserID != sideStreamUserID ||
		cacheSpy.scopes[0].ConversationID != sideStreamConversation ||
		cacheSpy.scopes[0].SideThreadID != sideStreamThreadID {
		t.Fatalf("旁路回答提交后应只失效一次该线程的缓存：%+v", cacheSpy.scopes)
	}
	if len(cacheSpy.sets) != 2 {
		t.Fatalf("旁路回答成功后应预热旁路历史和锚点主线历史：%+v", cacheSpy.sets)
	}
	set := cacheSpy.sets[0]
	if set.key.Scope.Kind != cache.ContextCacheKindSideRecent ||
		set.key.DataVersion != 4 || set.key.Boundary != 2 ||
		set.key.Limit != sideRecentContextHistoryLimit {
		t.Fatalf("旁路预热键应包含线程版本、下一轮边界和五轮限制：%+v", set.key)
	}
	mainSet := cacheSpy.sets[1]
	if mainSet.key.Scope.Kind != cache.ContextCacheKindMainRecent ||
		mainSet.key.DataVersion != 7 || mainSet.key.Boundary != 3 || mainSet.key.Limit != sideRuntimeMainHistoryTurnLimit {
		t.Fatalf("旁路的锚点主线缓存应使用排他消息边界：%+v", mainSet.key)
	}
}

// sideStreamVisionSnapshot 构造一份携带视觉投影的旁路快照。
//
// 主线历史两轮：首轮带 sufficient 投影，次轮为纯文字（VisionContext == nil）。
// 其余字段与既有旁路快照用例保持一致，便于复用同一套缓存键断言。
func sideStreamVisionSnapshot(created time.Time) *repository.SideRecentContextSnapshot {
	return &repository.SideRecentContextSnapshot{
		ConversationID:  sideStreamConversation,
		DataVersion:     4,
		Boundary:        2,
		MainDataVersion: 7,
		MainBoundary:    3,
		Value: cache.SideRecentContextCache{
			History: []cache.SideTurnContextCache{{
				TurnNumber: 1, QuestionContent: "旧旁路问题", AnswerContent: "旧旁路回答",
			}},
		},
		MainValue: cache.MainRecentContextCache{
			History: []cache.RuntimeTurnContextCache{
				{
					UserMessage: cache.RuntimeMessageContextCache{
						ID:             "77777777-7777-4777-8777-777777777771",
						SequenceNumber: 1,
						Role:           model.MessageRoleUser,
						Content:        "第一轮带图问题",
						Status:         model.MessageStatusCompleted,
						CreatedAt:      created,
					},
					AssistantMessage: cache.RuntimeMessageContextCache{
						ID:             "77777777-7777-4777-8777-777777777772",
						SequenceNumber: 2,
						Role:           model.MessageRoleAssistant,
						Content:        "第一轮带图回答",
						Status:         model.MessageStatusCompleted,
						CreatedAt:      created,
					},
					VisionContext: &cache.RuntimeVisionContextCache{
						Status:            cache.RuntimeVisionStatusSufficient,
						CompactProjection: "视觉状态：sufficient\n题目：第一轮的图",
					},
				},
				{
					UserMessage: cache.RuntimeMessageContextCache{
						ID:             "77777777-7777-4777-8777-777777777773",
						SequenceNumber: 3,
						Role:           model.MessageRoleUser,
						Content:        "第二轮纯文字问题",
						Status:         model.MessageStatusCompleted,
						CreatedAt:      created,
					},
					AssistantMessage: cache.RuntimeMessageContextCache{
						ID:             "77777777-7777-4777-8777-777777777774",
						SequenceNumber: 4,
						Role:           model.MessageRoleAssistant,
						Content:        "第二轮纯文字回答",
						Status:         model.MessageStatusCompleted,
						CreatedAt:      created,
					},
				},
			},
		},
	}
}

// sideStreamRuntimeFake 返回一个按固定三段事件流结束的运行时假对象。
func sideStreamRuntimeFake() *agentRunStreamRuntimeFake {
	return &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			for _, event := range []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventProgress,
					RequestID: request.RequestID,
					Stage:     agentruntime.AgentProgressStageGeneratingAnswer,
				},
				{Type: agentruntime.AgentRuntimeEventDelta, RequestID: request.RequestID, Content: "旁路回答"},
				{Type: agentruntime.AgentRuntimeEventCompleted, RequestID: request.RequestID},
			} {
				if err := onEvent(event); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// TestSideInteractionStreamServiceCachesMainRecentVisionContext
// 验证旁路回答完成后预热的 main:recent 原样保留主线历史里的视觉投影。
//
// 两个场景共用同一份带投影快照：命中写入时逐字段校验记录下来的写入值，服务层
// 丢弃或改写 VisionContext 都会失败；Redis 写失败时校验已提交的数据库结果与
// 事件流不受影响。
func TestSideInteractionStreamServiceCachesMainRecentVisionContext(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)

	t.Run("命中写入值保留投影", func(t *testing.T) {
		repositoryFake := &sideStreamRepositoryFake{
			context:            newSideStreamContext(now),
			nextRecentSnapshot: sideStreamVisionSnapshot(now),
		}
		cacheSpy := &contextCacheSpy{}
		service := NewSideInteractionStreamService(
			repositoryFake,
			sideStreamRuntimeFake(),
			agentRunStreamTestConfig(),
			nil,
			cacheSpy,
		)
		service.now = func() time.Time { return now.Add(time.Second) }

		err := service.Stream(
			context.Background(),
			sideStreamUserID,
			"side-stream-request",
			func(AgentRunStreamEvent) error { return nil },
		)
		if err != nil {
			t.Fatalf("旁路流执行失败：%v", err)
		}

		if len(cacheSpy.sets) != 2 {
			t.Fatalf("旁路回答成功后应预热旁路历史和锚点主线历史：%+v", cacheSpy.sets)
		}

		mainSet := cacheSpy.sets[1]
		if mainSet.key.Scope.Kind != cache.ContextCacheKindMainRecent ||
			mainSet.key.DataVersion != 7 || mainSet.key.Boundary != 3 ||
			mainSet.key.Limit != sideRuntimeMainHistoryTurnLimit {
			t.Fatalf("旁路的锚点主线缓存应使用排他消息边界：%+v", mainSet.key)
		}

		value, ok := mainSet.value.(cache.MainRecentContextCache)
		if !ok {
			t.Fatalf("main:recent 写入值类型不正确：%T", mainSet.value)
		}

		if len(value.History) != 2 {
			t.Fatalf("main:recent 主线历史 = %d 轮，期望 2 轮", len(value.History))
		}

		projection := value.History[0].VisionContext
		if projection == nil {
			t.Fatal("服务层丢弃了带图轮次的视觉投影")
		}

		if projection.Status != cache.RuntimeVisionStatusSufficient ||
			projection.CompactProjection != "视觉状态：sufficient\n题目：第一轮的图" {
			t.Fatalf("视觉投影在写入缓存前被改写：%+v", projection)
		}

		if value.History[1].VisionContext != nil {
			t.Fatalf(
				"纯文字轮次不得携带视觉上下文：%+v",
				value.History[1].VisionContext,
			)
		}

		if repositoryFake.completed != 1 ||
			repositoryFake.failed != 0 || repositoryFake.cancelled != 0 {
			t.Fatalf("旁路终态调用不正确：%+v", repositoryFake)
		}
	})

	t.Run("Redis 写失败不影响已完成的数据库结果", func(t *testing.T) {
		repositoryFake := &sideStreamRepositoryFake{
			context:            newSideStreamContext(now),
			nextRecentSnapshot: sideStreamVisionSnapshot(now),
		}
		cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
		service := NewSideInteractionStreamService(
			repositoryFake,
			sideStreamRuntimeFake(),
			agentRunStreamTestConfig(),
			nil,
			cacheSpy,
		)
		service.now = func() time.Time { return now.Add(time.Second) }

		events := make([]AgentRunStreamEvent, 0)
		err := service.Stream(
			context.Background(),
			sideStreamUserID,
			"side-stream-request",
			func(event AgentRunStreamEvent) error {
				events = append(events, event)
				return nil
			},
		)
		if err != nil {
			t.Fatalf("Redis 写失败不得冒泡为旁路流错误：%v", err)
		}

		if repositoryFake.started != 1 || repositoryFake.completed != 1 ||
			repositoryFake.failed != 0 || repositoryFake.cancelled != 0 {
			t.Fatalf("Redis 写失败改变了已完成的数据库结果：%+v", repositoryFake)
		}

		if len(events) == 0 ||
			events[len(events)-1].Type != AgentRunStreamEventCompleted {
			t.Fatalf("Redis 写失败不应改变已完成的旁路事件流：%+v", events)
		}

		// 缓存写入尝试仍带完整投影：失败只影响缓存，不改变写入内容。
		if len(cacheSpy.sets) != 2 {
			t.Fatalf("Redis 写失败前仍应尝试预热两份缓存：%+v", cacheSpy.sets)
		}

		value, ok := cacheSpy.sets[1].value.(cache.MainRecentContextCache)
		if !ok || len(value.History) != 2 ||
			value.History[0].VisionContext == nil {
			t.Fatalf("预热写入值在失败路径上不完整：%+v", cacheSpy.sets[1].value)
		}
	})
}

func TestSideInteractionStreamServiceEmitsPinDriftNotice(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	repositoryFake := &sideStreamRepositoryFake{
		context: newSideStreamContext(now),
	}
	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			for _, event := range []agentruntime.AgentRuntimeEvent{
				{Type: agentruntime.AgentRuntimeEventNotice, RequestID: request.RequestID, Code: "pin_drift"},
				{Type: agentruntime.AgentRuntimeEventDelta, RequestID: request.RequestID, Content: "旁路回答继续"},
				{Type: agentruntime.AgentRuntimeEventCompleted, RequestID: request.RequestID},
			} {
				if err := onEvent(event); err != nil {
					return err
				}
			}
			return nil
		},
	}
	recorder := &pinDriftRecorderFake{responses: []bool{true}}
	service := NewSideInteractionStreamService(
		repositoryFake,
		runtimeFake,
		agentRunStreamTestConfig(),
		recorder,
	)
	service.now = func() time.Time { return now.Add(time.Second) }
	var events []AgentRunStreamEvent

	err := service.Stream(
		context.Background(),
		sideStreamUserID,
		"side-stream-request",
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if recorder.userID != sideStreamUserID || recorder.conversationID != sideStreamConversation {
		t.Fatalf("旁路偏离状态应绑定到所属主会话：%+v", recorder)
	}
	if len(events) != 4 || events[1].Type != AgentRunStreamEventNotice || events[3].Type != AgentRunStreamEventCompleted {
		t.Fatalf("旁路 notice 应非终态且不阻止回答：%+v", events)
	}
}

func TestSideInteractionStreamService_InvalidatesAfterFailureAndCancellation(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)

	t.Run("runtime_failure", func(t *testing.T) {
		repositoryFake := &sideStreamRepositoryFake{context: newSideStreamContext(now)}
		runtimeFake := &agentRunStreamRuntimeFake{
			streamFunc: func(
				_ context.Context,
				request agentruntime.AgentRuntimeRequest,
				onEvent func(agentruntime.AgentRuntimeEvent) error,
			) error {
				return onEvent(agentruntime.AgentRuntimeEvent{
					Type:      agentruntime.AgentRuntimeEventError,
					RequestID: request.RequestID,
					Code:      "model_unavailable",
					Message:   "模型暂时不可用",
					Retryable: true,
				})
			},
		}
		cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
		service := NewSideInteractionStreamService(
			repositoryFake,
			runtimeFake,
			agentRunStreamTestConfig(),
			nil,
			cacheSpy,
		)
		service.now = func() time.Time { return now.Add(time.Second) }

		err := service.Stream(
			context.Background(),
			sideStreamUserID,
			"side-stream-request",
			func(AgentRunStreamEvent) error { return nil },
		)
		if err != nil || repositoryFake.failed != 1 || repositoryFake.completed != 0 {
			t.Fatalf("旁路失败终态未正确保存：failed=%d completed=%d err=%v", repositoryFake.failed, repositoryFake.completed, err)
		}
		assertSideThreadInvalidations(t, cacheSpy.scopes)
	})

	t.Run("caller_cancel", func(t *testing.T) {
		repositoryFake := &sideStreamRepositoryFake{context: newSideStreamContext(now)}
		ctx, cancel := context.WithCancel(context.Background())
		runtimeFake := &agentRunStreamRuntimeFake{
			streamFunc: func(
				context.Context,
				agentruntime.AgentRuntimeRequest,
				func(agentruntime.AgentRuntimeEvent) error,
			) error {
				cancel()
				return nil
			},
		}
		cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
		service := NewSideInteractionStreamService(
			repositoryFake,
			runtimeFake,
			agentRunStreamTestConfig(),
			nil,
			cacheSpy,
		)
		service.now = func() time.Time { return now.Add(time.Second) }

		err := service.Stream(
			ctx,
			sideStreamUserID,
			"side-stream-request",
			func(AgentRunStreamEvent) error { return nil },
		)
		if !errors.Is(err, context.Canceled) || repositoryFake.cancelled != 1 {
			t.Fatalf("旁路取消终态未正确保存：cancelled=%d err=%v", repositoryFake.cancelled, err)
		}
		assertSideThreadInvalidations(t, cacheSpy.scopes)
	})
}

func assertSideThreadInvalidations(
	t *testing.T,
	scopes []cache.ContextCacheScope,
) {
	t.Helper()
	if len(scopes) != 2 {
		t.Fatalf("旁路失败或取消后应失效总览和近期缓存：%+v", scopes)
	}
	for index, scope := range scopes {
		wantKind := cache.ContextCacheKindSideOverview
		if index%2 == 1 {
			wantKind = cache.ContextCacheKindSideRecent
		}
		if scope.Kind != wantKind ||
			scope.UserID != sideStreamUserID ||
			scope.ConversationID != sideStreamConversation ||
			scope.SideThreadID != sideStreamThreadID {
			t.Fatalf("旁路缓存失效作用域不正确：%+v", scope)
		}
	}
}

func TestSideInteractionStreamService_RuntimeUnavailableBeforeStart(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	repositoryFake := &sideStreamRepositoryFake{
		context: newSideStreamContext(now),
	}
	runtimeCalled := false
	runtimeFake := &agentRunStreamRuntimeFake{
		available: boolPointer(false),
		streamFunc: func(
			context.Context,
			agentruntime.AgentRuntimeRequest,
			func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeCalled = true
			return nil
		},
	}
	service := NewSideInteractionStreamService(
		repositoryFake,
		runtimeFake,
		agentRunStreamTestConfig(),
		nil,
	)
	service.now = func() time.Time { return now.Add(time.Second) }

	var events []AgentRunStreamEvent
	err := service.Stream(
		context.Background(),
		sideStreamUserID,
		"side-stream-request",
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)

	if !errors.Is(err, ErrAgentRuntimeUnavailable) {
		t.Fatalf("预期 Runtime 不可用，实际为 %v", err)
	}
	if repositoryFake.started != 0 {
		t.Fatalf("Runtime 不可用时不应启动旁路运行：%d", repositoryFake.started)
	}
	if runtimeCalled {
		t.Fatal("Runtime 不可用时不应调用流式客户端")
	}
	if len(events) != 0 {
		t.Fatalf("Runtime 不可用时不应输出流事件：%v", events)
	}
}

func TestUnifiedAgentRunStreamServiceRoutesSide(t *testing.T) {
	modeReader := &modeReaderFake{mode: model.AgentRunModeSide}
	called := ""
	mainService := streamServiceFake{call: func() { called = "main" }}
	sideService := streamServiceFake{call: func() { called = "side" }}
	service := NewUnifiedAgentRunStreamService(modeReader, mainService, sideService)
	if err := service.Stream(context.Background(), sideStreamUserID, "request", func(AgentRunStreamEvent) error { return nil }); err != nil {
		t.Fatalf("统一旁路路由失败：%v", err)
	}
	if called != "side" {
		t.Fatalf("旁路请求错误地进入了 %s 服务", called)
	}
}

type modeReaderFake struct{ mode string }

func (f *modeReaderFake) GetMode(context.Context, string, string) (string, error) { return f.mode, nil }

type streamServiceFake struct{ call func() }

func (f streamServiceFake) Stream(context.Context, string, string, func(AgentRunStreamEvent) error) error {
	f.call()
	return nil
}
