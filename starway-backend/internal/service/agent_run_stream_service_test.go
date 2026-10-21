package service

import (
	"bytes"         // 比较来源指纹字节，确认专用口径与普通口径不同。
	"context"       // 控制模拟 Runtime 的生命周期并验证取消传播。
	"encoding/json" // 解码落库的分析结果并构造仓储行。
	"errors"        // 判断稳定业务错误和模拟失败。
	"fmt"           // 生成图片编号与对象键。
	"reflect"       // 比较发送给 Runtime 的完整请求。
	"strings"       // 断言错误与投影文本不含敏感内容。
	"testing"       // 提供 Go 测试能力。
	"time"          // 构造稳定的运行时间和短超时配置。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 构造 Runtime 事件和协议错误。
	"github.com/wxw-wxw-wxw/starway/internal/cache"        // 断言主回答完成后失效近期历史缓存。
	"github.com/wxw-wxw-wxw/starway/internal/config"       // 构造编排服务配置。
	"github.com/wxw-wxw-wxw/starway/internal/model"        // 构造会话消息和 AgentRun 模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 使用仓储输入并模拟原子状态更新。
	"github.com/wxw-wxw-wxw/starway/internal/storage"      // 断言签名入参来自数据库快照。
)

const (
	streamServiceUserID         = "11111111-1111-4111-8111-111111111111"
	streamServiceConversationID = "22222222-2222-4222-8222-222222222222"
	streamServiceRunID          = "33333333-3333-4333-8333-333333333333"
	streamServiceUserMessageID  = "44444444-4444-4444-8444-444444444444"
	streamServiceAssistantID    = "55555555-5555-4555-8555-555555555555"
)

type pinDriftRecorderFake struct {
	assessments    []bool
	responses      []bool
	err            error
	userID         string
	conversationID string
}

func (f *pinDriftRecorderFake) RecordDriftAssessment(
	_ context.Context,
	userID string,
	conversationID string,
	drift bool,
) (bool, error) {
	f.userID = userID
	f.conversationID = conversationID
	f.assessments = append(f.assessments, drift)
	if f.err != nil {
		return false, f.err
	}
	if len(f.responses) == 0 {
		return false, nil
	}
	response := f.responses[0]
	f.responses = f.responses[1:]
	return response, nil
}

func TestAgentRunStreamService_StreamSuccess(t *testing.T) {
	baseTime := time.Date(
		2026,
		9,
		10,
		9,
		0,
		0,
		0,
		time.FixedZone("CST", 8*60*60),
	)
	contextRecord := newStreamRuntimeContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeFakeRequestCheck(t, request, contextRecord)

			events := []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventProgress,
					RequestID: request.RequestID,
					Stage:     agentruntime.AgentProgressStagePlanning,
				},
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "先列出已知条件。",
				},
				{
					Type:      agentruntime.AgentRuntimeEventHeartbeat,
					RequestID: request.RequestID,
				},
				{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "再进行公式推导。",
				},
				{
					Type:      agentruntime.AgentRuntimeEventCompleted,
					RequestID: request.RequestID,
				},
			}
			for _, event := range events {
				if err := onEvent(event); err != nil {
					return err
				}
			}

			return nil
		},
	}

	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
	repositoryFake.nextRecentSnapshot = &repository.MainRecentContextSnapshot{
		DataVersion: 7,
		Boundary:    12,
		Value: cache.MainRecentContextCache{
			History: []cache.RuntimeTurnContextCache{{
				UserMessage: cache.RuntimeMessageContextCache{
					ID: "user-message-a", SequenceNumber: 8, Role: "user",
					Content: "上一轮问题", Status: "completed", CreatedAt: baseTime,
				},
				AssistantMessage: cache.RuntimeMessageContextCache{
					ID: "assistant-message-a", SequenceNumber: 9, Role: "assistant",
					Content: "上一轮回答", Status: "completed", CreatedAt: baseTime,
				},
				// 带图的历史轮次在预热值里只能携带精简投影。
				VisionContext: &cache.RuntimeVisionContextCache{
					Status:            cache.RuntimeVisionStatusSufficient,
					CompactProjection: "视觉状态：sufficient\n题目：求角 A 的度数",
				},
			}},
		},
	}
	service := newAgentRunStreamServiceForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		cacheSpy,
	)

	var events []AgentRunStreamEvent
	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if repositoryFake.startCalls != 1 ||
		repositoryFake.completeCalls != 1 ||
		repositoryFake.failCalls != 0 ||
		repositoryFake.cancelCalls != 0 {
		t.Fatalf("成功运行的仓储调用不正确：%+v", repositoryFake)
	}

	if repositoryFake.completeInput.Content != "先列出已知条件。再进行公式推导。" {
		t.Fatalf("完整回答聚合不正确：%q", repositoryFake.completeInput.Content)
	}

	if got := streamEventTypes(events); !reflect.DeepEqual(got, []AgentRunStreamEventType{
		AgentRunStreamEventStarted,
		AgentRunStreamEventProgress,
		AgentRunStreamEventDelta,
		AgentRunStreamEventHeartbeat,
		AgentRunStreamEventDelta,
		AgentRunStreamEventCompleted,
	}) {
		t.Fatalf("成功事件顺序不正确：%v", got)
	}
	if len(cacheSpy.scopes) != 1 {
		t.Fatalf("只有回答提交成功后才应失效近期历史并准备新快照：%+v", cacheSpy.scopes)
	}
	for _, scope := range cacheSpy.scopes {
		if scope.Kind != cache.ContextCacheKindMainRecent ||
			scope.UserID != streamServiceUserID ||
			scope.ConversationID != streamServiceConversationID {
			t.Fatalf("主线缓存失效作用域不正确：%+v", scope)
		}
	}
	if len(cacheSpy.sets) != 1 {
		t.Fatalf("回答成功后应尽力预热下一轮历史，实际缓存写入：%+v", cacheSpy.sets)
	}
	set := cacheSpy.sets[0]
	if set.key.Scope.Kind != cache.ContextCacheKindMainRecent ||
		set.key.DataVersion != 7 || set.key.Boundary != 12 || set.key.Limit != mainRuntimeHistoryTurnLimit {
		t.Fatalf("主线预热键应包含下一轮版本、排他边界和历史数量：%+v", set.key)
	}

	// 预热值必须原样带上仓储给出的视觉投影，不能在服务层被丢掉。
	prewarmed, ok := set.value.(cache.MainRecentContextCache)
	if !ok || len(prewarmed.History) != 1 ||
		prewarmed.History[0].VisionContext == nil ||
		prewarmed.History[0].VisionContext.CompactProjection !=
			"视觉状态：sufficient\n题目：求角 A 的度数" {
		t.Fatalf("预热的近期历史丢失了视觉投影：%+v", set.value)
	}
}

func TestAgentRunStreamService_PinDriftNoticeIsNonterminalAndDeduplicated(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.UTC)
	contextRecord := newStreamRuntimeContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			for _, event := range []agentruntime.AgentRuntimeEvent{
				{Type: agentruntime.AgentRuntimeEventNotice, RequestID: request.RequestID, Code: "pin_drift"},
				{Type: agentruntime.AgentRuntimeEventNotice, RequestID: request.RequestID, Code: "pin_drift"},
				{Type: agentruntime.AgentRuntimeEventDelta, RequestID: request.RequestID, Content: "继续回答"},
				{Type: agentruntime.AgentRuntimeEventCompleted, RequestID: request.RequestID},
			} {
				if err := onEvent(event); err != nil {
					return err
				}
			}
			return nil
		},
	}
	recorder := &pinDriftRecorderFake{
		responses: []bool{false, true},
	}
	service := newAgentRunStreamServiceForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
	)
	service.pinDriftRecorder = recorder
	var events []AgentRunStreamEvent

	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(recorder.assessments) != 2 || !recorder.assessments[0] || !recorder.assessments[1] {
		t.Fatalf("连续偏离信号没有交由仓储累计：%v", recorder.assessments)
	}
	if recorder.userID != streamServiceUserID || recorder.conversationID != streamServiceConversationID {
		t.Fatalf("偏离记录未使用当前用户和会话：%+v", recorder)
	}
	noticeCount := 0
	for index, event := range events {
		if event.Type != AgentRunStreamEventNotice {
			continue
		}
		noticeCount++
		if event.NoticeCode != "pin_drift" || event.NoticeMessage == "" {
			t.Fatalf("对外提醒字段不正确：%+v", event)
		}
		if index == len(events)-1 || events[index+1].Type == AgentRunStreamEventCompleted {
			t.Fatal("notice 不能替代或终结回答事件")
		}
	}
	if noticeCount != 1 || events[len(events)-1].Type != AgentRunStreamEventCompleted {
		t.Fatalf("连续偏离应只提醒一次并正常完成：%+v", events)
	}
}

func TestAgentRunStreamService_PinDriftPersistenceFailureDoesNotFailAnswer(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.UTC)
	contextRecord := newStreamRuntimeContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			for _, event := range []agentruntime.AgentRuntimeEvent{
				{Type: agentruntime.AgentRuntimeEventNotice, RequestID: request.RequestID, Code: "pin_drift"},
				{Type: agentruntime.AgentRuntimeEventDelta, RequestID: request.RequestID, Content: "回答仍然完成"},
				{Type: agentruntime.AgentRuntimeEventCompleted, RequestID: request.RequestID},
			} {
				if err := onEvent(event); err != nil {
					return err
				}
			}
			return nil
		},
	}
	service := newAgentRunStreamServiceForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
	)
	service.pinDriftRecorder = &pinDriftRecorderFake{err: errors.New("database unavailable")}
	var events []AgentRunStreamEvent

	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)
	if err != nil || repositoryFake.completeCalls != 1 {
		t.Fatalf("偏离状态写入失败不能影响回答：completed=%d err=%v", repositoryFake.completeCalls, err)
	}
	if events[len(events)-1].Type != AgentRunStreamEventCompleted {
		t.Fatalf("偏离写入失败时回答仍应正常完成：%+v", events)
	}
}

func TestAgentRunStreamService_RuntimeUnavailableBeforeStart(t *testing.T) {
	baseTime := time.Date(
		2026,
		9,
		10,
		9,
		0,
		0,
		0,
		time.FixedZone("CST", 8*60*60),
	)
	repositoryFake := newAgentRunStreamRepositoryFake(
		newStreamRuntimeContext(baseTime),
	)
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
	service := newAgentRunStreamServiceForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
	)

	var events []AgentRunStreamEvent
	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		repositoryFake.context.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)

	if !errors.Is(err, ErrAgentRuntimeUnavailable) {
		t.Fatalf("预期 Runtime 不可用，实际为 %v", err)
	}
	if repositoryFake.startCalls != 0 {
		t.Fatalf("Runtime 不可用时不应启动运行：%d", repositoryFake.startCalls)
	}
	if runtimeCalled {
		t.Fatal("Runtime 不可用时不应调用流式客户端")
	}
	if len(events) != 0 {
		t.Fatalf("Runtime 不可用时不应输出流事件：%v", events)
	}
}

func TestAgentRunStreamService_StreamRuntimeFailures(t *testing.T) {
	baseTime := time.Date(
		2026,
		9,
		10,
		9,
		0,
		0,
		0,
		time.FixedZone("CST", 8*60*60),
	)

	tests := []struct {
		name       string
		runtimeErr error
		event      *agentruntime.AgentRuntimeEvent
		wantCode   string
	}{
		{
			name: "remote_error",
			event: &agentruntime.AgentRuntimeEvent{
				Type:      agentruntime.AgentRuntimeEventError,
				RequestID: "request-stream",
				Code:      "model_unavailable",
				Message:   "模型暂时不可用",
				Retryable: true,
			},
			runtimeErr: &agentruntime.RuntimeError{
				Code:      "model_unavailable",
				Message:   "模型暂时不可用",
				Retryable: true,
			},
			wantCode: "model_unavailable",
		},
		{
			name:       "protocol_error",
			runtimeErr: agentruntime.ErrRuntimeInvalidResponse,
			wantCode:   agentRunStreamErrorRuntimeProtocol,
		},
		{
			name:       "timeout",
			runtimeErr: agentruntime.ErrRuntimeNoEventTimeout,
			wantCode:   agentRunStreamErrorRuntimeTimeout,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			contextRecord := newStreamRuntimeContext(baseTime)
			repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					if test.event != nil {
						event := *test.event
						event.RequestID = request.RequestID
						if err := onEvent(event); err != nil {
							return err
						}
					}
					return test.runtimeErr
				},
			}
			cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}

			service := newAgentRunStreamServiceForTest(
				repositoryFake,
				runtimeFake,
				baseTime.Add(time.Second),
				cacheSpy,
			)

			var events []AgentRunStreamEvent
			err := service.Stream(
				context.Background(),
				streamServiceUserID,
				contextRecord.Turn.Run.RequestID,
				func(event AgentRunStreamEvent) error {
					events = append(events, event)
					return nil
				},
			)
			if err != nil {
				t.Fatalf("失败运行应通过领域 error 事件结束，实际为 %v", err)
			}

			if repositoryFake.failCalls != 1 ||
				repositoryFake.completeCalls != 0 ||
				repositoryFake.cancelCalls != 0 {
				t.Fatalf("失败运行的仓储调用不正确：%+v", repositoryFake)
			}

			if repositoryFake.failInput.ErrorCode != test.wantCode {
				t.Fatalf("失败错误码不正确：%q", repositoryFake.failInput.ErrorCode)
			}

			if len(events) != 2 ||
				events[0].Type != AgentRunStreamEventStarted ||
				events[1].Type != AgentRunStreamEventError ||
				events[1].ErrorCode != test.wantCode {
				t.Fatalf("失败事件不正确：%+v", events)
			}
			if len(cacheSpy.scopes) != 1 ||
				cacheSpy.scopes[0].Kind != cache.ContextCacheKindMainRecent {
				t.Fatalf("主线失败落库后应失效当前近期历史：%+v", cacheSpy.scopes)
			}
		})
	}
}

func TestAgentRunStreamService_StreamCancellationAndEmitterFailure(
	t *testing.T,
) {
	baseTime := time.Date(
		2026,
		9,
		10,
		9,
		0,
		0,
		0,
		time.FixedZone("CST", 8*60*60),
	)

	t.Run("caller_cancel", func(t *testing.T) {
		contextRecord := newStreamRuntimeContext(baseTime)
		repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
		runtimeStarted := make(chan struct{})
		runtimeFake := &agentRunStreamRuntimeFake{
			streamFunc: func(
				ctx context.Context,
				_ agentruntime.AgentRuntimeRequest,
				_ func(agentruntime.AgentRuntimeEvent) error,
			) error {
				close(runtimeStarted)
				<-ctx.Done()
				return ctx.Err()
			},
		}
		cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}

		service := newAgentRunStreamServiceForTest(
			repositoryFake,
			runtimeFake,
			baseTime.Add(time.Second),
			cacheSpy,
		)

		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			result <- service.Stream(
				ctx,
				streamServiceUserID,
				contextRecord.Turn.Run.RequestID,
				func(AgentRunStreamEvent) error { return nil },
			)
		}()
		<-runtimeStarted
		cancel()

		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("预期调用取消，实际为 %v", err)
		}
		if repositoryFake.cancelCalls != 1 ||
			repositoryFake.failCalls != 0 {
			t.Fatalf("取消后的仓储调用不正确：%+v", repositoryFake)
		}
		if repositoryFake.cancelContextErr != nil {
			t.Fatalf("清理取消不应使用已取消上下文：%v", repositoryFake.cancelContextErr)
		}
		if len(cacheSpy.scopes) != 1 {
			t.Fatalf("主线成功取消后应失效近期历史：%+v", cacheSpy.scopes)
		}
	})

	t.Run("emitter_failure", func(t *testing.T) {
		contextRecord := newStreamRuntimeContext(baseTime)
		repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
		emitterErr := errors.New("客户端连接已断开")
		runtimeFake := &agentRunStreamRuntimeFake{
			streamFunc: func(
				_ context.Context,
				request agentruntime.AgentRuntimeRequest,
				onEvent func(agentruntime.AgentRuntimeEvent) error,
			) error {
				return onEvent(agentruntime.AgentRuntimeEvent{
					Type:      agentruntime.AgentRuntimeEventDelta,
					RequestID: request.RequestID,
					Content:   "部分回答",
				})
			},
		}
		cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}

		service := newAgentRunStreamServiceForTest(
			repositoryFake,
			runtimeFake,
			baseTime.Add(time.Second),
			cacheSpy,
		)

		err := service.Stream(
			context.Background(),
			streamServiceUserID,
			contextRecord.Turn.Run.RequestID,
			func(event AgentRunStreamEvent) error {
				if event.Type == AgentRunStreamEventDelta {
					return emitterErr
				}
				return nil
			},
		)
		if !errors.Is(err, emitterErr) {
			t.Fatalf("预期返回 emitter 错误，实际为 %v", err)
		}
		if repositoryFake.cancelCalls != 1 ||
			repositoryFake.completeCalls != 0 ||
			repositoryFake.failCalls != 0 {
			t.Fatalf("回调失败后的仓储调用不正确：%+v", repositoryFake)
		}
		if len(cacheSpy.scopes) != 1 {
			t.Fatalf("主线回调中断取消后应失效近期历史：%+v", cacheSpy.scopes)
		}
	})
}

func TestAgentRunStreamService_StreamPreflightAndCompleteFailure(
	t *testing.T,
) {
	baseTime := time.Date(
		2026,
		9,
		10,
		9,
		0,
		0,
		0,
		time.FixedZone("CST", 8*60*60),
	)

	tests := []struct {
		name   string
		mutate func(*repository.AgentRunRuntimeContext)
		want   error
	}{
		{
			name: "expired",
			mutate: func(runtimeContext *repository.AgentRunRuntimeContext) {
				runtimeContext.Turn.Run.CreatedAt = baseTime.Add(-2 * time.Minute)
			},
			want: ErrAgentRunExpired,
		},
		{
			name: "side_run",
			mutate: func(runtimeContext *repository.AgentRunRuntimeContext) {
				runtimeContext.Turn.Run.Mode = model.AgentRunModeSide
			},
			want: ErrAgentRunNotStreamable,
		},
		{
			name: "invalid_context",
			mutate: func(runtimeContext *repository.AgentRunRuntimeContext) {
				value := "chemistry"
				runtimeContext.ConversationSubject = &value
			},
			want: ErrAgentRunRuntimeContextInvalid,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			contextRecord := newStreamRuntimeContext(baseTime)
			test.mutate(contextRecord)
			repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					_ agentruntime.AgentRuntimeRequest,
					_ func(agentruntime.AgentRuntimeEvent) error,
				) error {
					t.Fatal("预检失败时不应调用 Runtime")
					return nil
				},
			}

			service := newAgentRunStreamServiceForTest(
				repositoryFake,
				runtimeFake,
				baseTime.Add(time.Second),
			)

			eventCount := 0
			err := service.Stream(
				context.Background(),
				streamServiceUserID,
				contextRecord.Turn.Run.RequestID,
				func(AgentRunStreamEvent) error {
					eventCount++
					return nil
				},
			)
			if !errors.Is(err, test.want) {
				t.Fatalf("预期 %v，实际为 %v", test.want, err)
			}
			if eventCount != 0 || repositoryFake.startCalls != 0 {
				t.Fatal("预检失败时不应发送事件或启动运行")
			}
		})
	}

	t.Run("complete_database_failure", func(t *testing.T) {
		contextRecord := newStreamRuntimeContext(baseTime)
		repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)
		completeErr := errors.New("数据库暂时不可用")
		repositoryFake.completeErr = completeErr
		runtimeFake := &agentRunStreamRuntimeFake{
			streamFunc: func(
				_ context.Context,
				request agentruntime.AgentRuntimeRequest,
				onEvent func(agentruntime.AgentRuntimeEvent) error,
			) error {
				for _, event := range []agentruntime.AgentRuntimeEvent{
					{
						Type:      agentruntime.AgentRuntimeEventDelta,
						RequestID: request.RequestID,
						Content:   "完整回答",
					},
					{
						Type:      agentruntime.AgentRuntimeEventCompleted,
						RequestID: request.RequestID,
					},
				} {
					if err := onEvent(event); err != nil {
						return err
					}
				}
				return nil
			},
		}
		cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}

		service := newAgentRunStreamServiceForTest(
			repositoryFake,
			runtimeFake,
			baseTime.Add(time.Second),
			cacheSpy,
		)
		var events []AgentRunStreamEvent
		err := service.Stream(
			context.Background(),
			streamServiceUserID,
			contextRecord.Turn.Run.RequestID,
			func(event AgentRunStreamEvent) error {
				events = append(events, event)
				return nil
			},
		)
		if !errors.Is(err, completeErr) {
			t.Fatalf("预期返回数据库错误，实际为 %v", err)
		}
		if len(events) != 2 ||
			events[0].Type != AgentRunStreamEventStarted ||
			events[1].Type != AgentRunStreamEventDelta {
			t.Fatalf("数据库提交失败后不应发送 completed：%+v", events)
		}
		if len(cacheSpy.scopes) != 0 {
			t.Fatalf("回答数据库提交失败时不应失效或预热缓存：%+v", cacheSpy.scopes)
		}
	})
}

type agentRunStreamRepositoryFake struct {
	context *repository.AgentRunRuntimeContext

	nextRecentSnapshot *repository.MainRecentContextSnapshot

	nextRecentSnapshotErr error

	startCalls int

	completeCalls int

	failCalls int

	cancelCalls int

	completeInput repository.CompleteAgentRunInput

	failInput repository.FailAgentRunInput

	cancelInput repository.CancelAgentRunInput

	cancelContextErr error

	startErr error

	completeErr error

	failErr error

	cancelErr error
}

func (f *agentRunStreamRepositoryFake) GetNextMainRecentContextSnapshot(
	context.Context,
	string,
	string,
	int,
) (*repository.MainRecentContextSnapshot, error) {
	return f.nextRecentSnapshot, f.nextRecentSnapshotErr
}

func newAgentRunStreamRepositoryFake(
	contextRecord *repository.AgentRunRuntimeContext,
) *agentRunStreamRepositoryFake {
	return &agentRunStreamRepositoryFake{
		context: contextRecord,
	}
}

func (f *agentRunStreamRepositoryFake) GetRuntimeContext(
	context.Context,
	string,
	string,
) (*repository.AgentRunRuntimeContext, error) {
	return f.context, nil
}

func (f *agentRunStreamRepositoryFake) Start(
	_ context.Context,
	runID string,
	expectedVersion int,
	startedAt time.Time,
) (*model.AgentRun, error) {
	f.startCalls++
	if f.startErr != nil {
		return nil, f.startErr
	}

	run := f.context.Turn.Run
	run.ID = runID
	run.Version = expectedVersion + 1
	run.Status = model.AgentRunStatusRunning
	run.StartedAt = &startedAt
	return &run, nil
}

func (f *agentRunStreamRepositoryFake) Complete(
	_ context.Context,
	input repository.CompleteAgentRunInput,
) (*model.AgentRun, error) {
	f.completeCalls++
	f.completeInput = input
	if f.completeErr != nil {
		return nil, f.completeErr
	}

	run := f.context.Turn.Run
	run.Status = model.AgentRunStatusCompleted
	run.Version = input.ExpectedVersion + 1
	return &run, nil
}

func (f *agentRunStreamRepositoryFake) Fail(
	_ context.Context,
	input repository.FailAgentRunInput,
) (*model.AgentRun, error) {
	f.failCalls++
	f.failInput = input
	if f.failErr != nil {
		return nil, f.failErr
	}

	run := f.context.Turn.Run
	run.Status = model.AgentRunStatusFailed
	run.Version = input.ExpectedVersion + 1
	return &run, nil
}

func (f *agentRunStreamRepositoryFake) Cancel(
	ctx context.Context,
	input repository.CancelAgentRunInput,
) (*model.AgentRun, error) {
	f.cancelCalls++
	f.cancelInput = input
	f.cancelContextErr = ctx.Err()
	if f.cancelErr != nil {
		return nil, f.cancelErr
	}

	run := f.context.Turn.Run
	run.Status = model.AgentRunStatusCancelled
	run.Version = input.ExpectedVersion + 1
	return &run, nil
}

type agentRunStreamRuntimeFake struct {
	available *bool

	streamFunc func(
		context.Context,
		agentruntime.AgentRuntimeRequest,
		func(agentruntime.AgentRuntimeEvent) error,
	) error
}

func (f *agentRunStreamRuntimeFake) Available() bool {
	if f.available == nil {
		return true
	}
	return *f.available
}

func (f *agentRunStreamRuntimeFake) Stream(
	ctx context.Context,
	request agentruntime.AgentRuntimeRequest,
	onEvent func(agentruntime.AgentRuntimeEvent) error,
) error {
	return f.streamFunc(ctx, request, onEvent)
}

func boolPointer(value bool) *bool {
	return &value
}

func newAgentRunStreamServiceForTest(
	repositoryFake *agentRunStreamRepositoryFake,
	runtimeFake *agentRunStreamRuntimeFake,
	now time.Time,
	contextCaches ...cache.ContextCache,
) *AgentRunStreamService {
	dependencies := AgentRunStreamDependencies{}
	if len(contextCaches) > 0 {
		dependencies.ContextCache = contextCaches[0]
	}

	return newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		now,
		dependencies,
	)
}

// newAgentRunStreamServiceWithDependenciesForTest 用完整依赖构造服务，
// 供读图链路注入假的视觉仓储与签名器。
func newAgentRunStreamServiceWithDependenciesForTest(
	repositoryFake *agentRunStreamRepositoryFake,
	runtimeFake *agentRunStreamRuntimeFake,
	now time.Time,
	dependencies AgentRunStreamDependencies,
) *AgentRunStreamService {
	service := NewAgentRunStreamService(
		repositoryFake,
		runtimeFake,
		agentRunStreamTestConfig(),
		nil,
		dependencies,
	)
	service.now = func() time.Time { return now }
	return service
}

func newStreamRuntimeContext(
	createdAt time.Time,
) *repository.AgentRunRuntimeContext {
	subject := "physics"
	educationStage := "high"

	return &repository.AgentRunRuntimeContext{
		Turn: repository.AgentRunTurn{
			UserMessage: model.Message{
				ID:             streamServiceUserMessageID,
				ConversationID: streamServiceConversationID,
				SequenceNumber: 1,
				Role:           model.MessageRoleUser,
				Content:        "请解释牛顿第二定律。",
				Status:         model.MessageStatusCompleted,
			},
			AssistantMessage: model.Message{
				ID:             streamServiceAssistantID,
				ConversationID: streamServiceConversationID,
				SequenceNumber: 2,
				Role:           model.MessageRoleAssistant,
				Status:         model.MessageStatusPending,
			},
			Run: model.AgentRun{
				ID:                 streamServiceRunID,
				ConversationID:     streamServiceConversationID,
				UserMessageID:      stringReference(streamServiceUserMessageID),
				AssistantMessageID: stringReference(streamServiceAssistantID),
				Mode:               model.AgentRunModeMain,
				MemorySearchMode:   model.AgentRunMemorySearchModeForce,
				RequestID:          "request-stream",
				Status:             model.AgentRunStatusPending,
				Version:            1,
				CreatedAt:          createdAt,
				UpdatedAt:          createdAt,
			},
		},
		UserID:                     streamServiceUserID,
		UserRole:                   model.UserRoleStudent,
		UserStatus:                 model.UserStatusActive,
		ConversationSubject:        &subject,
		ConversationEducationStage: &educationStage,
	}
}

func agentRunStreamTestConfig() config.AgentRuntimeConfig {
	return config.AgentRuntimeConfig{
		Enabled:          true,
		PendingStartTTL:  time.Minute,
		MainTotalTimeout: time.Minute,
		CleanupTimeout:   time.Second,
	}
}

func runtimeFakeRequestCheck(
	t *testing.T,
	request agentruntime.AgentRuntimeRequest,
	runtimeContext *repository.AgentRunRuntimeContext,
) {
	t.Helper()

	if err := request.Validate(); err != nil {
		t.Fatalf("编排服务构造了非法 Runtime 请求：%v", err)
	}

	if request.RequestID != runtimeContext.Turn.Run.RequestID ||
		request.RunID != runtimeContext.Turn.Run.ID ||
		request.MemorySearchMode != agentruntime.AgentMemorySearchMode(
			runtimeContext.Turn.Run.MemorySearchMode,
		) ||
		request.User.ID != runtimeContext.UserID ||
		request.User.Role != agentruntime.AgentUserRoleStudent ||
		request.Message.ID != runtimeContext.Turn.UserMessage.ID ||
		request.Message.SequenceNumber != runtimeContext.Turn.UserMessage.SequenceNumber ||
		request.Message.Content != runtimeContext.Turn.UserMessage.Content {
		t.Fatalf(
			"Runtime 请求字段不正确：%s",
			agentRunStreamRequestSummary(request),
		)
	}
}

// agentRunStreamRequestSummary 返回可以安全写进失败信息的请求摘要。
//
// 带图请求的描述符里有临时地址与对象键，打印整个结构就会把它们带进测试日志；
// 这里只报编号与每张图片的序号和编号。
func agentRunStreamRequestSummary(
	request agentruntime.AgentRuntimeRequest,
) string {
	summary := fmt.Sprintf(
		"request_id=%s run_id=%s images=%d",
		request.RequestID,
		request.RunID,
		len(request.Images),
	)

	for _, image := range request.Images {
		summary += fmt.Sprintf(
			" [ordinal=%d id=%s]",
			image.Ordinal,
			image.ID,
		)
	}

	return summary
}

func streamEventTypes(
	events []AgentRunStreamEvent,
) []AgentRunStreamEventType {
	result := make([]AgentRunStreamEventType, 0, len(events))
	for _, event := range events {
		result = append(result, event.Type)
	}
	return result
}

func stringReference(value string) *string {
	return &value
}

// ---------------------------------------------------------------------------
// 读图链路：请求构造（卡片 14.5）与持久化屏障（卡片 14.6）
// ---------------------------------------------------------------------------

const (
	streamServiceParentRunID = "66666666-6666-4666-8666-666666666666"

	streamVisionModelName = "deepseek-flash"

	streamVisionPromptVersion = "vision-v1"

	streamVisionSchemaVersion = "vision-schema-v1"

	streamVisionReadTTL = 15 * time.Minute

	streamVisionProblemText    = "如图，AB 垂直于 CD，求角 x 的度数。"
	streamVisionClarification  = "请补充题目里缺失的角度条件。"
	streamVisionReuploadReason = "图片模糊，无法辨认题干文字。"
)

type agentRunStreamImageSignerFake struct {
	err error

	urls []string

	calls []storage.PresignInternalReadInput
}

func (f *agentRunStreamImageSignerFake) PresignInternalRead(
	_ context.Context,
	input storage.PresignInternalReadInput,
) (string, error) {
	f.calls = append(f.calls, input)

	if f.err != nil {
		return "", f.err
	}

	if len(f.urls) >= len(f.calls) {
		return f.urls[len(f.calls)-1], nil
	}

	return fmt.Sprintf(
		"https://objects.test/internal/%d?sig=fixed",
		len(f.calls),
	), nil
}

type agentRunStreamVisionRepositoryFake struct {
	candidate *model.MessageVisionAnalysis

	candidateErr error

	candidateCalls int

	candidateQuery repository.VisionAnalysisCandidateQuery

	saveErr error

	saveCalls int

	saveInput repository.SaveMessageVisionAnalysisInput
}

func (f *agentRunStreamVisionRepositoryFake) LoadVisionAnalysisCandidate(
	_ context.Context,
	query repository.VisionAnalysisCandidateQuery,
) (*model.MessageVisionAnalysis, error) {
	f.candidateCalls++
	f.candidateQuery = query

	return f.candidate, f.candidateErr
}

func (f *agentRunStreamVisionRepositoryFake) SaveMessageVisionAnalysis(
	_ context.Context,
	input repository.SaveMessageVisionAnalysisInput,
) (*repository.SaveMessageVisionAnalysisResult, error) {
	f.saveCalls++
	f.saveInput = input

	if f.saveErr != nil {
		return nil, f.saveErr
	}

	return &repository.SaveMessageVisionAnalysisResult{
		Analysis: model.MessageVisionAnalysis{
			MessageID: input.MessageID,
			Status:    input.Status,
		},
	}, nil
}

// streamClarificationFakeID 是澄清仓储夹具提交后返回的待处理澄清编号。
//
// 它刻意不等于运行编号或消息编号：completed 事件里的 clarification_id 只能
// 来自提交返回的澄清行，任何"顺手用别的编号填上"的实现都会与它不符。
const streamClarificationFakeID = "1f0b7a2c-8d3e-4a5b-9c6d-7e8f9a0b1c2d"

type agentRunStreamClarificationRepositoryFake struct {
	result *repository.CompleteAgentRunWithImageClarificationResult

	err error

	// nilResult 让一次成功调用返回 (nil, nil)：用来证明服务层不会把
	// "没有任何澄清事实"当成完成成功。
	nilResult bool

	calls int

	input repository.CompleteAgentRunWithImageClarificationInput
}

func (f *agentRunStreamClarificationRepositoryFake) CompleteWithImageClarification(
	_ context.Context,
	input repository.CompleteAgentRunWithImageClarificationInput,
) (*repository.CompleteAgentRunWithImageClarificationResult, error) {
	f.calls++
	f.input = input

	if f.err != nil {
		return nil, f.err
	}

	if f.nilResult {
		return nil, nil
	}

	if f.result != nil {
		return f.result, nil
	}

	return &repository.CompleteAgentRunWithImageClarificationResult{
		Run: model.AgentRun{
			ID:      input.RunID,
			Status:  model.AgentRunStatusCompleted,
			Version: input.ExpectedVersion + 1,
		},
		Clarification: model.ImageClarification{
			ID:              streamClarificationFakeID,
			QuestionContent: input.ClarificationQuestion,
			Status:          model.ImageClarificationStatusPending,
			Version:         input.ExpectedVersion + 1,
		},
	}, nil
}

// streamClarificationDependencies 返回带澄清能力的显式依赖。
//
// 单独一个助手而不是改 streamImageDependencies 的签名：读图用例不关心澄清，
// 只有结论是 needs_clarification 的用例才需要注入这个仓储。
func streamClarificationDependencies(
	signer *agentRunStreamImageSignerFake,
	visionRepository *agentRunStreamVisionRepositoryFake,
	clarificationRepository *agentRunStreamClarificationRepositoryFake,
) AgentRunStreamDependencies {
	dependencies := streamImageDependencies(signer, visionRepository)
	dependencies.ClarificationRepository = clarificationRepository

	return dependencies
}

// streamVisionObservedAt 是读图夹具的数据库观察时间。
//
// 固定取未来时刻：协议要求图片到期时间严格晚于真实当前时刻，用历史时间构造
// 的描述符会被协议自身拒绝，就测不到服务层的行为。
func streamVisionObservedAt() time.Time {
	return time.Date(2030, 9, 10, 9, 0, 0, 0, time.UTC)
}

// streamVisionImageDigest 生成一张图片的原始 32 字节内容摘要。
func streamVisionImageDigest(ordinal int) []byte {
	digest := make([]byte, 32)

	for position := range digest {
		digest[position] = byte(ordinal*16 + position%16)
	}

	return digest
}

func streamVisionImageID(ordinal int) string {
	return fmt.Sprintf("a0000000-0000-4000-8000-%012d", ordinal)
}

// streamVisionImage 构造一张已完成绑定、仍可正常读取的图片快照。
func streamVisionImage(ordinal int) model.AIImage {
	objectKey := fmt.Sprintf("vision/message-image-%d.png", ordinal)

	return model.AIImage{
		ID:        streamVisionImageID(ordinal),
		ObjectKey: &objectKey,
		MIMEType:  "image/png",
		SizeBytes: 1024*1024 + int64(ordinal),
		Width:     1600,
		Height:    900,
		SHA256:    streamVisionImageDigest(ordinal),
		Status:    model.AIImageStatusReady,
		ExpiresAt: streamVisionObservedAt().Add(24 * time.Hour),
	}
}

// streamImageRuntimeContext 构造带 count 张图片的已授权运行上下文。
func streamImageRuntimeContext(
	baseTime time.Time,
	count int,
) *repository.AgentRunRuntimeContext {
	contextRecord := newStreamRuntimeContext(baseTime)

	images := make([]model.AIImage, 0, count)
	for ordinal := 1; ordinal <= count; ordinal++ {
		images = append(images, streamVisionImage(ordinal))
	}

	contextRecord.Turn.Images = images
	contextRecord.ObservedAt = streamVisionObservedAt()

	return contextRecord
}

// streamImageDependencies 返回带读图能力的显式依赖。
func streamImageDependencies(
	signer *agentRunStreamImageSignerFake,
	visionRepository *agentRunStreamVisionRepositoryFake,
) AgentRunStreamDependencies {
	return AgentRunStreamDependencies{
		VisionRepository:    visionRepository,
		InternalImageSigner: signer,
		VisionOptions: AgentRunVisionOptions{
			InternalReadTTL: streamVisionReadTTL,
		},
	}
}

// streamVisionAnalysis 构造与本次请求图片逐项一致的合法分析。
//
// 编号与 ordinal 必须与请求描述符完全对应：协议会逐项比较，夹具不能先被结构
// 校验挡下来。
func streamVisionAnalysis(
	images []agentruntime.AgentRuntimeImage,
	status agentruntime.AgentVisionStatus,
) agentruntime.AgentRuntimeVisionAnalysis {
	analysis := agentruntime.AgentRuntimeVisionAnalysis{
		SchemaVersion: "1",
		Status:        status,
		Images: make(
			[]agentruntime.AgentRuntimeVisionImageAnalysis,
			0,
			len(images),
		),
		CrossImageNotes: []agentruntime.AgentRuntimeVisionCrossImageNote{},
		Uncertainties:   []agentruntime.AgentRuntimeVisionUncertainty{},
	}

	for _, image := range images {
		analysis.Images = append(
			analysis.Images,
			agentruntime.AgentRuntimeVisionImageAnalysis{
				ID:              image.ID,
				Ordinal:         image.Ordinal,
				TranscribedText: "题干与图形转写文本",
				Observations: []agentruntime.AgentRuntimeVisionObservation{
					{
						Text:           "题干写明 AB 垂直于 CD",
						EvidenceSource: agentruntime.AgentVisionEvidenceSourceExplicitText,
						Confidence:     0.95,
						Region: &agentruntime.AgentRuntimeVisionRegion{
							ImageID: image.ID,
							X:       0.25,
							Y:       0.25,
							Width:   0.5,
							Height:  0.5,
						},
					},
				},
			},
		)
	}

	problemText := streamVisionProblemText
	clarification := streamVisionClarification
	reuploadReason := streamVisionReuploadReason

	switch status {
	case agentruntime.AgentVisionStatusSufficient:
		analysis.CombinedProblemText = &problemText

	case agentruntime.AgentVisionStatusNeedsClarification:
		analysis.CombinedProblemText = &problemText
		analysis.ClarificationQuestion = &clarification
		analysis.Uncertainties = []agentruntime.AgentRuntimeVisionUncertainty{
			{
				Description: "图上没有标注角 x 的具体度数",
				ImageIDs:    []string{images[0].ID},
			},
		}

	default:
		analysis.ReuploadReason = &reuploadReason
		analysis.Uncertainties = []agentruntime.AgentRuntimeVisionUncertainty{
			{
				Description: "图片整体模糊，无法确认题干文字",
				ImageIDs:    []string{images[0].ID},
			},
		}

		for index := range analysis.Images {
			analysis.Images[index].TranscribedText = ""
			analysis.Images[index].Observations = nil
		}
	}

	return analysis
}

// streamVisionSource 构造来源字段；repaired 是来源事实，必须原样落库并复用。
func streamVisionSource(repaired bool) *agentruntime.AgentRuntimeVisionSource {
	return &agentruntime.AgentRuntimeVisionSource{
		ModelName:                streamVisionModelName,
		PromptVersion:            streamVisionPromptVersion,
		PersistenceSchemaVersion: streamVisionSchemaVersion,
		Repaired:                 repaired,
	}
}

// streamVisionEvent 构造一条来源齐全的视觉事件。
func streamVisionEvent(
	request agentruntime.AgentRuntimeRequest,
	status agentruntime.AgentVisionStatus,
	repaired bool,
) agentruntime.AgentRuntimeEvent {
	analysis := streamVisionAnalysis(request.Images, status)

	return agentruntime.AgentRuntimeEvent{
		Type:           agentruntime.AgentRuntimeEventVisionAnalysis,
		RequestID:      request.RequestID,
		VisionAnalysis: &analysis,
		VisionSource:   streamVisionSource(repaired),
	}
}

// streamImageAnswerEvents 构造一段带图主线的成功事件流。
//
// includeAnswer 为假时只发读图进度、视觉事件和 completed：非充分结论必须在
// 没有任何回答增量的情况下收尾。
func streamImageAnswerEvents(
	request agentruntime.AgentRuntimeRequest,
	status agentruntime.AgentVisionStatus,
	repaired bool,
	includeAnswer bool,
) []agentruntime.AgentRuntimeEvent {
	events := []agentruntime.AgentRuntimeEvent{
		{
			Type:      agentruntime.AgentRuntimeEventProgress,
			RequestID: request.RequestID,
			Stage:     agentruntime.AgentProgressStageAnalyzingImages,
		},
		streamVisionEvent(request, status, repaired),
	}

	if includeAnswer {
		events = append(
			events,
			agentruntime.AgentRuntimeEvent{
				Type:      agentruntime.AgentRuntimeEventProgress,
				RequestID: request.RequestID,
				Stage:     agentruntime.AgentProgressStagePlanning,
			},
			agentruntime.AgentRuntimeEvent{
				Type:      agentruntime.AgentRuntimeEventDelta,
				RequestID: request.RequestID,
				Content:   "图上 AB 垂直于 CD。",
			},
		)
	}

	return append(events, agentruntime.AgentRuntimeEvent{
		Type:      agentruntime.AgentRuntimeEventCompleted,
		RequestID: request.RequestID,
	})
}

// streamRuntimeRunEvents 让模拟 Runtime 按顺序回调事件。
func streamRuntimeRunEvents(
	onEvent func(agentruntime.AgentRuntimeEvent) error,
	events []agentruntime.AgentRuntimeEvent,
) error {
	for _, event := range events {
		if err := onEvent(event); err != nil {
			return err
		}
	}

	return nil
}

// streamRunService 用给定依赖构造服务，返回服务与仓储假件。
func streamRunService(
	t *testing.T,
	runtimeContext *repository.AgentRunRuntimeContext,
	runtimeFake *agentRunStreamRuntimeFake,
	dependencies AgentRunStreamDependencies,
	now time.Time,
) (*AgentRunStreamService, *agentRunStreamRepositoryFake) {
	t.Helper()

	repositoryFake := newAgentRunStreamRepositoryFake(runtimeContext)
	service := newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		now,
		dependencies,
	)

	return service, repositoryFake
}

// streamCollectEvents 跑完一次运行并收集对外事件。
func streamCollectEvents(
	t *testing.T,
	service *AgentRunStreamService,
	requestID string,
	onEmit func(AgentRunStreamEvent) error,
) ([]AgentRunStreamEvent, error) {
	t.Helper()

	var events []AgentRunStreamEvent

	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		requestID,
		func(event AgentRunStreamEvent) error {
			events = append(events, event)

			if onEmit != nil {
				return onEmit(event)
			}

			return nil
		},
	)

	return events, err
}

// streamTextOnlyRuntimeFake 跑完一段纯文字回答，并断言请求里没有图片与候选。
func streamTextOnlyRuntimeFake(
	t *testing.T,
	runtimeContext *repository.AgentRunRuntimeContext,
) *agentRunStreamRuntimeFake {
	t.Helper()

	return &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeFakeRequestCheck(t, request, runtimeContext)

			if len(request.Images) != 0 ||
				request.ReusableVisionAnalysis != nil {
				t.Fatalf(
					"纯文字请求不得携带图片或复用候选：%s",
					agentRunStreamRequestSummary(request),
				)
			}

			return streamRuntimeRunEvents(
				onEvent,
				[]agentruntime.AgentRuntimeEvent{
					{
						Type:      agentruntime.AgentRuntimeEventDelta,
						RequestID: request.RequestID,
						Content:   "先列出已知条件。",
					},
					{
						Type:      agentruntime.AgentRuntimeEventCompleted,
						RequestID: request.RequestID,
					},
				},
			)
		},
	}
}

// streamStoredVisionCandidate 构造一行已经落库的分析结果。
func streamStoredVisionCandidate(
	t *testing.T,
	images []agentruntime.AgentRuntimeImage,
	status agentruntime.AgentVisionStatus,
	repaired bool,
) model.MessageVisionAnalysis {
	t.Helper()

	encoded, err := json.Marshal(streamVisionAnalysis(images, status))
	if err != nil {
		t.Fatal(err)
	}

	agentRunID := streamServiceParentRunID

	return model.MessageVisionAnalysis{
		ID:                "77777777-7777-4777-8777-777777777777",
		MessageID:         streamServiceUserMessageID,
		AgentRunID:        &agentRunID,
		SourceFingerprint: make([]byte, 32),
		Status:            string(status),
		ModelName:         streamVisionModelName,
		PromptVersion:     streamVisionPromptVersion,
		SchemaVersion:     streamVisionSchemaVersion,
		Repaired:          repaired,
		AnalysisJSON:      encoded,
		CompactProjection: "视觉状态：" + string(status),
	}
}

// TestAgentRunStreamService_TextOnlyKeepsBehaviourWithoutVisionDependencies
// 验证纯文字主线的兼容性：读图依赖全空或齐全时行为一致，签名器零调用，
// 候选一次都不查，请求里没有 images 与候选字段。
func TestAgentRunStreamService_TextOnlyKeepsBehaviourWithoutVisionDependencies(
	t *testing.T,
) {
	baseTime := streamVisionObservedAt()
	contextRecord := newStreamRuntimeContext(baseTime)

	tests := []struct {
		name  string
		build func(
			*agentRunStreamImageSignerFake,
			*agentRunStreamVisionRepositoryFake,
		) AgentRunStreamDependencies
	}{
		{
			name: "读图依赖全部为空",
			build: func(
				*agentRunStreamImageSignerFake,
				*agentRunStreamVisionRepositoryFake,
			) AgentRunStreamDependencies {
				return AgentRunStreamDependencies{}
			},
		},
		{
			name:  "读图依赖齐全但本次不带图",
			build: streamImageDependencies,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				streamTextOnlyRuntimeFake(t, contextRecord),
				test.build(signer, visionRepository),
				baseTime.Add(time.Second),
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}

			if len(signer.calls) != 0 {
				t.Fatalf("纯文字运行不得调用签名器：%+v", signer.calls)
			}

			if visionRepository.candidateCalls != 0 ||
				visionRepository.saveCalls != 0 {
				t.Fatalf(
					"纯文字运行不得触碰视觉仓储：%+v",
					visionRepository,
				)
			}

			if repositoryFake.completeCalls != 1 ||
				repositoryFake.failCalls != 0 ||
				repositoryFake.cancelCalls != 0 {
				t.Fatalf("纯文字运行仓储调用不正确：%+v", repositoryFake)
			}

			last := events[len(events)-1]
			if last.Type != AgentRunStreamEventCompleted ||
				last.VisionStatus != "" ||
				last.NextAction != "" ||
				last.Prompt != "" {
				t.Fatalf("纯文字 completed 事件不得带读图字段：%+v", last)
			}
		})
	}
}

// TestAgentRunStreamService_ImageRequestSignsEveryImageInOrder 验证 1、2、3 张
// 图片的签名次数、ordinal 顺序、字段来源与小写十六进制摘要。
func TestAgentRunStreamService_ImageRequestSignsEveryImageInOrder(t *testing.T) {
	for _, count := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("%d 张图片", count), func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamImageRuntimeContext(baseTime, count)
			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}

			var images []agentruntime.AgentRuntimeImage

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					runtimeFakeRequestCheck(t, request, contextRecord)

					images = request.Images

					return streamRuntimeRunEvents(
						onEvent,
						streamImageAnswerEvents(
							request,
							agentruntime.AgentVisionStatusSufficient,
							false,
							true,
						),
					)
				},
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				streamImageDependencies(signer, visionRepository),
				baseTime.Add(time.Second),
			)

			_, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}

			if len(signer.calls) != count {
				t.Fatalf(
					"签名次数 = %d，期望 %d",
					len(signer.calls),
					count,
				)
			}

			if len(images) != count {
				t.Fatalf("请求图片数量 = %d，期望 %d", len(images), count)
			}

			for index, descriptor := range images {
				image := contextRecord.Turn.Images[index]
				expectedURL := fmt.Sprintf(
					"https://objects.test/internal/%d?sig=fixed",
					index+1,
				)

				if signer.calls[index].ObjectKey != *image.ObjectKey ||
					signer.calls[index].Expires != streamVisionReadTTL {
					// 失败信息不带对象键与临时地址。
					t.Fatalf(
						"签名入参不是数据库快照：expires=%v",
						signer.calls[index].Expires,
					)
				}

				if descriptor.ID != image.ID ||
					descriptor.Ordinal != index+1 ||
					descriptor.MimeType != agentruntime.AgentRuntimeImageMimeType(image.MIMEType) ||
					descriptor.SizeBytes != image.SizeBytes ||
					descriptor.Width != image.Width ||
					descriptor.Height != image.Height ||
					descriptor.SHA256 != fmt.Sprintf("%x", image.SHA256) ||
					descriptor.FetchURL != expectedURL {
					t.Fatalf(
						"图片描述符与快照不一致：ordinal=%d id=%s url_from_signer=%t",
						descriptor.Ordinal,
						descriptor.ID,
						descriptor.FetchURL == expectedURL,
					)
				}

				if !descriptor.ExpiresAt.Equal(
					streamVisionObservedAt().Add(streamVisionReadTTL),
				) {
					t.Fatalf("读取地址到期时间不正确：%v", descriptor.ExpiresAt)
				}

				if strings.ToLower(descriptor.SHA256) != descriptor.SHA256 ||
					len(descriptor.SHA256) != 64 {
					t.Fatalf("摘要必须是 64 位小写十六进制：%q", descriptor.SHA256)
				}
			}

			if repositoryFake.completeCalls != 1 {
				t.Fatalf("带图运行应正常完成：%+v", repositoryFake)
			}

			if visionRepository.saveCalls != 1 {
				t.Fatalf(
					"带图运行必须落库一次读图结果：%+v",
					visionRepository,
				)
			}
		})
	}
}

// TestAgentRunStreamService_ImageLifecycleFailureFailsClosedBeforeSigning
// 验证生命周期任一异常都在 Runtime 调用与签名之前失败关闭。
func TestAgentRunStreamService_ImageLifecycleFailureFailsClosedBeforeSigning(
	t *testing.T,
) {
	tests := []struct {
		name   string
		mutate func(images []model.AIImage)
	}{
		{
			name: "图片未就绪",
			mutate: func(images []model.AIImage) {
				images[0].Status = model.AIImageStatusDeletePending
			},
		},
		{
			name: "对象键为空指针",
			mutate: func(images []model.AIImage) {
				images[0].ObjectKey = nil
			},
		},
		{
			name: "对象键为空串",
			mutate: func(images []model.AIImage) {
				empty := ""
				images[0].ObjectKey = &empty
			},
		},
		{
			name: "到期时间等于观察时间",
			mutate: func(images []model.AIImage) {
				images[0].ExpiresAt = streamVisionObservedAt()
			},
		},
		{
			name: "到期时间早于观察时间",
			mutate: func(images []model.AIImage) {
				images[0].ExpiresAt = streamVisionObservedAt().Add(-time.Hour)
			},
		},
		{
			name: "三张里第二张已进入删除",
			mutate: func(images []model.AIImage) {
				images[1].Status = model.AIImageStatusDeleting
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamImageRuntimeContext(baseTime, 3)
			test.mutate(contextRecord.Turn.Images)

			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}
			runtimeCalled := false

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					context.Context,
					agentruntime.AgentRuntimeRequest,
					func(agentruntime.AgentRuntimeEvent) error,
				) error {
					runtimeCalled = true

					return nil
				},
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				streamImageDependencies(signer, visionRepository),
				baseTime.Add(time.Second),
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if !errors.Is(err, ErrAgentRunRuntimeContextInvalid) {
				t.Fatalf("预期固定上下文错误，实际为 %v", err)
			}

			if len(signer.calls) != 0 || runtimeCalled {
				t.Fatal("失败关闭必须发生在签名与 Runtime 调用之前")
			}

			if repositoryFake.startCalls != 0 || len(events) != 0 {
				t.Fatalf(
					"未签名成功前不得启动运行或建立事件流：%+v %+v",
					repositoryFake,
					events,
				)
			}
		})
	}
}

// TestAgentRunStreamService_ImageExpiryUsesDatabaseObservedAt 验证图片生命周期
// 的裁决只来自数据库观察时间：本机时钟偏晚或偏早都不改变结论。
//
// 偏移量受测试配置的 PendingStartTTL（1 分钟）限制：本机时钟与运行创建时间差
// 得太多会先撞上运行启动超时，那与图片生命周期无关。两个用例都让"本机时钟判定"
// 与"数据库判定"给出相反结论，结论必须跟着数据库走。
func TestAgentRunStreamService_ImageExpiryUsesDatabaseObservedAt(t *testing.T) {
	observedAt := streamVisionObservedAt()

	tests := []struct {
		name         string
		serviceNow   time.Time
		runCreatedAt time.Time
		expiresAt    time.Time
		wantSuccess  bool
	}{
		{
			// 图片按本机时钟已经过期，按数据库仍然可用：必须继续读图。
			name:         "本机时钟偏晚时以数据库判定为准",
			serviceNow:   observedAt.Add(30 * time.Second),
			runCreatedAt: observedAt,
			expiresAt:    observedAt.Add(time.Second),
			wantSuccess:  true,
		},
		{
			// 图片按本机时钟仍然有效，按数据库已经过期：必须失败关闭。
			name:         "本机时钟偏早时以数据库判定为准",
			serviceNow:   observedAt.Add(-30 * time.Second),
			runCreatedAt: observedAt.Add(-30 * time.Second),
			expiresAt:    observedAt.Add(-time.Second),
			wantSuccess:  false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			contextRecord := streamImageRuntimeContext(
				test.runCreatedAt,
				1,
			)
			contextRecord.Turn.Images[0].ExpiresAt = test.expiresAt

			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					return streamRuntimeRunEvents(
						onEvent,
						streamImageAnswerEvents(
							request,
							agentruntime.AgentVisionStatusSufficient,
							false,
							true,
						),
					)
				},
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				streamImageDependencies(signer, visionRepository),
				test.serviceNow,
			)

			_, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)

			if !test.wantSuccess {
				if !errors.Is(err, ErrAgentRunRuntimeContextInvalid) {
					t.Fatalf("已过期图片必须失败关闭，实际为 %v", err)
				}

				if len(signer.calls) != 0 {
					t.Fatal("已过期图片不得签名")
				}

				if repositoryFake.startCalls != 0 ||
					repositoryFake.completeCalls != 0 {
					t.Fatalf("已过期图片不得启动运行：%+v", repositoryFake)
				}

				return
			}

			if err != nil {
				t.Fatalf("数据库观察时间判定可用时不得失败：%v", err)
			}

			if len(signer.calls) != 1 ||
				repositoryFake.completeCalls != 1 {
				t.Fatalf(
					"数据库判定可用的图片必须签名并完成运行：%+v %+v",
					signer.calls,
					repositoryFake,
				)
			}
		})
	}
}

// TestAgentRunStreamService_SigningFailureIsStableAndLeakFree 验证签名失败、
// 依赖缺失与期限配置非正数都在建立 SSE 之前返回固定错误，且不泄漏对象键、
// 临时地址或底层错误文本。
func TestAgentRunStreamService_SigningFailureIsStableAndLeakFree(t *testing.T) {
	objectKey := "vision/message-image-1.png"

	tests := []struct {
		name  string
		build func(
			*agentRunStreamImageSignerFake,
			*agentRunStreamVisionRepositoryFake,
		) AgentRunStreamDependencies
	}{
		{
			name: "签名返回错误",
			build: func(
				signer *agentRunStreamImageSignerFake,
				visionRepository *agentRunStreamVisionRepositoryFake,
			) AgentRunStreamDependencies {
				signer.err = errors.New(
					"sign failed for object key " + objectKey,
				)

				return streamImageDependencies(signer, visionRepository)
			},
		},
		{
			name: "签名返回空地址",
			build: func(
				signer *agentRunStreamImageSignerFake,
				visionRepository *agentRunStreamVisionRepositoryFake,
			) AgentRunStreamDependencies {
				signer.urls = []string{""}

				return streamImageDependencies(signer, visionRepository)
			},
		},
		{
			name: "读取期限为零",
			build: func(
				signer *agentRunStreamImageSignerFake,
				visionRepository *agentRunStreamVisionRepositoryFake,
			) AgentRunStreamDependencies {
				dependencies := streamImageDependencies(
					signer,
					visionRepository,
				)
				dependencies.VisionOptions.InternalReadTTL = 0

				return dependencies
			},
		},
		{
			name: "读取期限为负",
			build: func(
				signer *agentRunStreamImageSignerFake,
				visionRepository *agentRunStreamVisionRepositoryFake,
			) AgentRunStreamDependencies {
				dependencies := streamImageDependencies(
					signer,
					visionRepository,
				)
				dependencies.VisionOptions.InternalReadTTL = -time.Minute

				return dependencies
			},
		},
		{
			name: "缺少签名器",
			build: func(
				_ *agentRunStreamImageSignerFake,
				visionRepository *agentRunStreamVisionRepositoryFake,
			) AgentRunStreamDependencies {
				dependencies := streamImageDependencies(
					&agentRunStreamImageSignerFake{},
					visionRepository,
				)
				dependencies.InternalImageSigner = nil

				return dependencies
			},
		},
		{
			name: "缺少视觉仓储",
			build: func(
				signer *agentRunStreamImageSignerFake,
				_ *agentRunStreamVisionRepositoryFake,
			) AgentRunStreamDependencies {
				dependencies := streamImageDependencies(
					signer,
					&agentRunStreamVisionRepositoryFake{},
				)
				dependencies.VisionRepository = nil

				return dependencies
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamImageRuntimeContext(baseTime, 1)
			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}
			runtimeCalled := false

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					context.Context,
					agentruntime.AgentRuntimeRequest,
					func(agentruntime.AgentRuntimeEvent) error,
				) error {
					runtimeCalled = true

					return nil
				},
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				test.build(signer, visionRepository),
				baseTime.Add(time.Second),
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if !errors.Is(err, ErrAgentRunObjectStorageUnavailable) {
				t.Fatalf("预期固定存储错误，实际为 %v", err)
			}

			// 错误对外必须是同一个哨兵：既不包装底层错误，也不带出对象键。
			if err.Error() != ErrAgentRunObjectStorageUnavailable.Error() ||
				strings.Contains(err.Error(), objectKey) {
				t.Fatalf("错误泄漏了底层细节：%v", err)
			}

			if len(signer.calls) > 1 {
				t.Fatalf(
					"签名失败后不得继续签名后续图片：次数=%d",
					len(signer.calls),
				)
			}

			if runtimeCalled ||
				repositoryFake.startCalls != 0 ||
				len(events) != 0 {
				t.Fatal("签名失败必须发生在启动运行与建立 SSE 之前")
			}
		})
	}
}

// TestAgentRunStreamService_ReusableCandidateOnlyForDirectRetry 验证复用候选
// 只出现在直接重试父运行的带图请求里，且坏行一律视为没有候选。
func TestAgentRunStreamService_ReusableCandidateOnlyForDirectRetry(t *testing.T) {
	baseTime := streamVisionObservedAt()

	tests := []struct {
		name  string
		retry bool
		build func(
			t *testing.T,
			contextRecord *repository.AgentRunRuntimeContext,
		) *model.MessageVisionAnalysis
		wantCandidate  bool
		wantQueryCalls int
		wantRepaired   bool
	}{
		{
			name:  "重试父运行且有兼容候选",
			retry: true,
			build: func(
				t *testing.T,
				contextRecord *repository.AgentRunRuntimeContext,
			) *model.MessageVisionAnalysis {
				t.Helper()

				candidate := streamStoredVisionCandidate(
					t,
					streamRequestedImages(contextRecord),
					agentruntime.AgentVisionStatusSufficient,
					true,
				)

				return &candidate
			},
			wantCandidate:  true,
			wantQueryCalls: 1,
			wantRepaired:   true,
		},
		{
			name:  "重试父运行但没有候选",
			retry: true,
			build: func(
				t *testing.T,
				contextRecord *repository.AgentRunRuntimeContext,
			) *model.MessageVisionAnalysis {
				return nil
			},
			wantQueryCalls: 1,
		},
		{
			name:  "重试父运行但候选行解不出来",
			retry: true,
			build: func(
				t *testing.T,
				contextRecord *repository.AgentRunRuntimeContext,
			) *model.MessageVisionAnalysis {
				t.Helper()

				candidate := streamStoredVisionCandidate(
					t,
					streamRequestedImages(contextRecord),
					agentruntime.AgentVisionStatusSufficient,
					false,
				)
				candidate.AnalysisJSON = []byte("{不是合法 JSON")

				return &candidate
			},
			wantQueryCalls: 1,
		},
		{
			name: "非重试运行不查候选",
			build: func(
				t *testing.T,
				contextRecord *repository.AgentRunRuntimeContext,
			) *model.MessageVisionAnalysis {
				t.Helper()

				candidate := streamStoredVisionCandidate(
					t,
					streamRequestedImages(contextRecord),
					agentruntime.AgentVisionStatusSufficient,
					false,
				)

				return &candidate
			},
			wantQueryCalls: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			contextRecord := streamImageRuntimeContext(baseTime, 1)

			if test.retry {
				parentRunID := streamServiceParentRunID
				contextRecord.Turn.Run.RetryOfRunID = &parentRunID
			}

			visionRepository := &agentRunStreamVisionRepositoryFake{
				candidate: test.build(t, contextRecord),
			}
			signer := &agentRunStreamImageSignerFake{}

			var candidate *agentruntime.AgentRuntimeReusableVisionAnalysis

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					candidate = request.ReusableVisionAnalysis

					return streamRuntimeRunEvents(
						onEvent,
						streamImageAnswerEvents(
							request,
							agentruntime.AgentVisionStatusSufficient,
							false,
							true,
						),
					)
				},
			}

			service, _ := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				streamImageDependencies(signer, visionRepository),
				baseTime.Add(time.Second),
			)

			_, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}

			if visionRepository.candidateCalls != test.wantQueryCalls {
				t.Fatalf(
					"候选查询次数 = %d，期望 %d",
					visionRepository.candidateCalls,
					test.wantQueryCalls,
				)
			}

			if !test.wantCandidate {
				if candidate != nil {
					t.Fatalf("不应携带复用候选：%+v", candidate)
				}

				return
			}

			if candidate == nil {
				t.Fatal("应当携带复用候选")
			}

			if candidate.Source.ModelName != streamVisionModelName ||
				candidate.Source.PromptVersion != streamVisionPromptVersion ||
				candidate.Source.PersistenceSchemaVersion != streamVisionSchemaVersion ||
				candidate.Source.Repaired != test.wantRepaired {
				t.Fatalf("复用候选来源字段不正确：%+v", candidate.Source)
			}

			query := visionRepository.candidateQuery
			if query.RunID != contextRecord.Turn.Run.ID ||
				query.UserID != streamServiceUserID ||
				query.ConversationID != streamServiceConversationID ||
				query.MessageContent != contextRecord.Turn.UserMessage.Content ||
				len(query.Images) != len(contextRecord.Turn.Images) {
				t.Fatalf("候选查询输入不正确：%+v", query)
			}
		})
	}
}

// streamRequestedImages 取出上下文里图片对应的请求描述符形状。
//
// 候选行必须与本次请求的图片编号、ordinal 逐项一致，协议才会接受它。
func streamRequestedImages(
	contextRecord *repository.AgentRunRuntimeContext,
) []agentruntime.AgentRuntimeImage {
	images := make(
		[]agentruntime.AgentRuntimeImage,
		0,
		len(contextRecord.Turn.Images),
	)

	for index, image := range contextRecord.Turn.Images {
		images = append(images, agentruntime.AgentRuntimeImage{
			ID:      image.ID,
			Ordinal: index + 1,
		})
	}

	return images
}

// TestAgentRunStreamService_PersistsVisionAnalysisBeforeAnswer 验证屏障：视觉
// 结果先落库，落库字段全部来自校验过的来源事实，repaired 原样保留。
func TestAgentRunStreamService_PersistsVisionAnalysisBeforeAnswer(t *testing.T) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamImageRuntimeContext(baseTime, 1)
	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusSufficient,
					true,
					true,
				),
			)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if visionRepository.saveCalls != 1 {
		t.Fatalf("读图结果必须落库一次：%+v", visionRepository)
	}

	input := visionRepository.saveInput
	if input.MessageID != streamServiceUserMessageID ||
		input.AgentRunID != contextRecord.Turn.Run.ID ||
		len(input.SourceFingerprint) != 32 ||
		input.Status != model.VisionAnalysisStatusSufficient ||
		input.ModelName != streamVisionModelName ||
		input.PromptVersion != streamVisionPromptVersion ||
		input.SchemaVersion != streamVisionSchemaVersion ||
		!input.Repaired {
		t.Fatalf("落库字段不正确：%+v", input)
	}

	if !strings.Contains(input.CompactProjection, "视觉状态：sufficient") {
		t.Fatalf("精简投影不正确：%q", input.CompactProjection)
	}

	var decoded agentruntime.AgentRuntimeVisionAnalysis
	if err := json.Unmarshal(input.AnalysisJSON, &decoded); err != nil {
		t.Fatalf("落库的分析不是合法 JSON：%v", err)
	}

	if decoded.Status != agentruntime.AgentVisionStatusSufficient ||
		decoded.CombinedProblemText == nil ||
		*decoded.CombinedProblemText != streamVisionProblemText ||
		len(decoded.Images) != 1 {
		t.Fatalf("落库的分析内容不正确：%+v", decoded)
	}

	if repositoryFake.completeInput.Content != "图上 AB 垂直于 CD。" {
		t.Fatalf("完整回答不正确：%q", repositoryFake.completeInput.Content)
	}

	last := events[len(events)-1]
	if last.Type != AgentRunStreamEventCompleted ||
		last.VisionStatus != model.VisionAnalysisStatusSufficient ||
		last.NextAction != "completed" ||
		last.Prompt != "" {
		t.Fatalf("sufficient 的 completed 事件不正确：%+v", last)
	}
}

// streamEscapableText 返回长度恰为 length 的 ASCII 文本，其中 3/7 的字符是会被
// 标准 json.Marshal 转义的 <、>、&（模式 a<b>c&d）。
func streamEscapableText(length int) string {
	const pattern = "a<b>c&d"

	repeats := length / len(pattern)

	return strings.Repeat(pattern, repeats) + pattern[:length%len(pattern)]
}

// streamEscapableVisionAnalysis 构造正文里满是 <、>、& 的合法分析。
//
// 每张图片的转写文本都填到 20000 字符上限，其中 3/7 是可转义的 <、>、&：紧凑
// 编码的字节数仍在上限内，按默认编码转义后的字节数则膨胀到明显超限，正好卡在
// "转义膨胀就会被仓储拒绝"的边界上。
func streamEscapableVisionAnalysis(
	t *testing.T,
	images []agentruntime.AgentRuntimeImage,
) agentruntime.AgentRuntimeVisionAnalysis {
	t.Helper()

	analysis := streamVisionAnalysis(
		images,
		agentruntime.AgentVisionStatusSufficient,
	)

	for index := range analysis.Images {
		analysis.Images[index].TranscribedText = streamEscapableText(
			agentruntime.MaxVisionTranscribedTextLength,
		)
	}

	return analysis
}

// TestAgentRunStreamService_PersistsEscapableVisionAnalysis 验证含大量 <、>、&
// 的合法分析能原样进仓储。
//
// 数学题正文里出现比较号并不罕见：旧写法用 json.Marshal 落库时，外层编码会把
// MarshalJSON 的返回值重新转义，同一份分析的字节膨胀到超过 64 KiB，被仓储的
// 字节闸门挡下并返回 vision_analysis_persistence_failed。这里断言落库字节保留
// 原始 <、>、& 且不超过协议上限，并用同一份分析的反面编码做非空证明。
func TestAgentRunStreamService_PersistsEscapableVisionAnalysis(t *testing.T) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamImageRuntimeContext(
		baseTime,
		agentruntime.MaxRuntimeImages,
	)
	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			analysis := streamEscapableVisionAnalysis(t, request.Images)

			return streamRuntimeRunEvents(
				onEvent,
				[]agentruntime.AgentRuntimeEvent{
					{
						Type:      agentruntime.AgentRuntimeEventProgress,
						RequestID: request.RequestID,
						Stage:     agentruntime.AgentProgressStageAnalyzingImages,
					},
					{
						Type:           agentruntime.AgentRuntimeEventVisionAnalysis,
						RequestID:      request.RequestID,
						VisionAnalysis: &analysis,
						VisionSource:   streamVisionSource(true),
					},
					{
						Type:      agentruntime.AgentRuntimeEventProgress,
						RequestID: request.RequestID,
						Stage:     agentruntime.AgentProgressStagePlanning,
					},
					{
						Type:      agentruntime.AgentRuntimeEventDelta,
						RequestID: request.RequestID,
						Content:   "图上 AB 垂直于 CD。",
					},
					{
						Type:      agentruntime.AgentRuntimeEventCompleted,
						RequestID: request.RequestID,
					},
				},
			)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if visionRepository.saveCalls != 1 {
		t.Fatalf("读图结果必须落库一次：%+v", visionRepository)
	}

	analyzed := visionRepository.saveInput.AnalysisJSON

	if len(analyzed) > agentruntime.MaxVisionAnalysisBytes {
		t.Fatalf("落库字节超过协议上限：%d", len(analyzed))
	}

	for _, marker := range []string{"<", ">", "&"} {
		if !strings.Contains(string(analyzed), marker) {
			t.Fatalf("落库字节应保留原始 %q", marker)
		}
	}

	// 转义写法用标准库自己算，避免在源码里手写反斜杠写法。
	escapedMarker, err := json.Marshal("<")
	if err != nil {
		t.Fatal(err)
	}

	escapeText := string(escapedMarker[1 : len(escapedMarker)-1])

	if strings.Contains(string(analyzed), escapeText) {
		t.Fatalf("落库字节出现了 HTML 转义：%q", escapeText)
	}

	// 非空证明：同一份分析按旧写法编码会明显超过协议上限，说明这份样本真的
	// 处在"转义膨胀就会被拒"的边界上，而不是随便一份小分析。
	var decoded agentruntime.AgentRuntimeVisionAnalysis
	if err := json.Unmarshal(analyzed, &decoded); err != nil {
		t.Fatalf("落库的分析不是合法 JSON：%v", err)
	}

	wrapped, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}

	if len(wrapped) <= agentruntime.MaxVisionAnalysisBytes {
		t.Fatalf("旧写法的字节应超过协议上限：%d", len(wrapped))
	}

	for _, event := range events {
		if event.ErrorCode == agentRunStreamErrorVisionPersistence {
			t.Fatalf("不应出现落库失败：%+v", event)
		}
	}

	if repositoryFake.completeInput.Content != "图上 AB 垂直于 CD。" {
		t.Fatalf("完整回答不正确：%q", repositoryFake.completeInput.Content)
	}

	last := events[len(events)-1]
	if last.Type != AgentRunStreamEventCompleted ||
		last.VisionStatus != model.VisionAnalysisStatusSufficient ||
		last.NextAction != "completed" {
		t.Fatalf("sufficient 的 completed 事件不正确：%+v", last)
	}
}

// TestAgentRunStreamService_VisionPersistenceFailureCancelsAndSuppressesDeltas
// 验证落库失败立即取消运行、后续回答增量零次外发、保存结果不确定同样失败。
//
// 事件流里本来有一条回答增量，落到"零外发"有两条路径：客户端按回调错误立刻
// 中止（增量一条都没交出来），或者投递方不理会回调错误继续投（增量交出来了，
// 但服务层仍然不外发）。两条路径都断言，避免"零外发"变成空证明。
func TestAgentRunStreamService_VisionPersistenceFailureCancelsAndSuppressesDeltas(
	t *testing.T,
) {
	tests := []struct {
		name string

		saveErr error

		// continueDelivering 为真时模拟不遵守回调错误的投递方，继续把后续
		// 事件交给服务层。
		continueDelivering bool

		wantDeliveredDeltas int
	}{
		{
			name:    "写入被拒绝",
			saveErr: errors.New("insert vision analysis failed"),
		},
		{
			name:    "提交结果不确定",
			saveErr: repository.ErrVisionAnalysisSaveResultUncertain,
		},
		{
			name:                "投递方不理会回调错误继续投递",
			saveErr:             errors.New("insert vision analysis failed"),
			continueDelivering:  true,
			wantDeliveredDeltas: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamImageRuntimeContext(baseTime, 1)
			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{
				saveErr: test.saveErr,
			}

			runtimeCtx := context.Context(nil)
			cancelledBeforeError := false
			plannedDeltas := 0
			deliveredDeltas := 0

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					ctx context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					runtimeCtx = ctx

					events := streamImageAnswerEvents(
						request,
						agentruntime.AgentVisionStatusSufficient,
						false,
						true,
					)

					// 先对整条事件流数一遍：边投边数的话，客户端在中间
					// 中止就永远数不到后面那条增量。
					for _, event := range events {
						if event.Type ==
							agentruntime.AgentRuntimeEventDelta {
							plannedDeltas++
						}
					}

					for _, event := range events {
						isDelta := event.Type ==
							agentruntime.AgentRuntimeEventDelta

						callbackErr := onEvent(event)

						if isDelta {
							deliveredDeltas++
						}

						if callbackErr != nil && !test.continueDelivering {
							return callbackErr
						}
					}

					return nil
				},
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				streamImageDependencies(signer, visionRepository),
				baseTime.Add(time.Second),
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				func(event AgentRunStreamEvent) error {
					if event.Type == AgentRunStreamEventError {
						cancelledBeforeError = runtimeCtx.Err() != nil
					}

					return nil
				},
			)

			// 与其它失败分支一致：失败已经记录并通过 error 事件外发，
			// Stream 正常返回，错误只从事件里出去。
			if err != nil {
				t.Fatalf("落库失败路径不应再返回错误：%v", err)
			}

			// 夹具本身必须带一条回答增量，否则"零外发"证明不了任何东西。
			if plannedDeltas != 1 {
				t.Fatalf("夹具应包含 1 条回答增量，实际 %d", plannedDeltas)
			}

			if deliveredDeltas != test.wantDeliveredDeltas {
				t.Fatalf(
					"交给服务层的回答增量 = %d，期望 %d",
					deliveredDeltas,
					test.wantDeliveredDeltas,
				)
			}

			emittedDeltas := 0
			for _, event := range events {
				if event.Type == AgentRunStreamEventDelta ||
					event.Type == AgentRunStreamEventCompleted {
					emittedDeltas++
				}
			}

			if emittedDeltas != 0 {
				t.Fatalf("落库失败后回答增量必须零次外发：%+v", events)
			}

			// 事件序列的结构不变量：只允许 started / progress / heartbeat，
			// 最后一条必须是 error，中间不得夹带 delta 或 completed。不写死
			// 长度——started 与 progress 本来就会外发。
			for index, event := range events {
				switch event.Type {
				case AgentRunStreamEventStarted,
					AgentRunStreamEventProgress,
					AgentRunStreamEventHeartbeat:

				case AgentRunStreamEventError:
					if index != len(events)-1 {
						t.Fatalf("error 事件必须是终态：%+v", events)
					}

				default:
					t.Fatalf(
						"落库失败后不得外发 %s：%+v",
						event.Type,
						events,
					)
				}
			}

			if !cancelledBeforeError {
				t.Fatal("落库失败必须立即取消 runtimeCtx")
			}

			if repositoryFake.failCalls != 1 ||
				repositoryFake.cancelCalls != 0 ||
				repositoryFake.completeCalls != 0 {
				t.Fatalf("落库失败必须按失败终结：%+v", repositoryFake)
			}

			failure := repositoryFake.failInput
			if failure.ErrorCode != "vision_analysis_persistence_failed" ||
				failure.ErrorMessage !=
					agentRunStreamMessageVisionPersistence ||
				strings.Contains(
					failure.ErrorMessage,
					test.saveErr.Error(),
				) {
				t.Fatalf("失败记录泄漏了底层错误：%+v", failure)
			}

			last := events[len(events)-1]
			if last.ErrorCode != "vision_analysis_persistence_failed" ||
				!last.Retryable {
				t.Fatalf("落库失败必须以固定可重试错误收尾：%+v", events)
			}
		})
	}
}

// TestAgentRunStreamService_EmitFailureStaysCancelled 验证外部 emit 失败仍然
// 按取消处理，不会被误判成读图落库失败。
func TestAgentRunStreamService_EmitFailureStaysCancelled(t *testing.T) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamImageRuntimeContext(baseTime, 1)
	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusSufficient,
					false,
					true,
				),
			)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	emitErr := errors.New("客户端已断开")
	_, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			if event.Type == AgentRunStreamEventDelta {
				return emitErr
			}

			return nil
		},
	)
	if !errors.Is(err, emitErr) {
		t.Fatalf("预期返回外发错误，实际为 %v", err)
	}

	if repositoryFake.cancelCalls != 1 ||
		repositoryFake.failCalls != 0 ||
		repositoryFake.completeCalls != 0 {
		t.Fatalf("外发失败必须按取消终结：%+v", repositoryFake)
	}

	if visionRepository.saveCalls != 1 {
		t.Fatalf("读图结果已经落库，不应回滚：%+v", visionRepository)
	}
}

// TestAgentRunStreamService_VisionTerminalStates 验证三种读图结论的终态：
// sufficient 继续答题，非充分结论零 delta 完成并把提示写进助手正文；
// 其中只有 needs_clarification 走澄清完成路径并带上澄清编号。
func TestAgentRunStreamService_VisionTerminalStates(t *testing.T) {
	tests := []struct {
		name            string
		status          agentruntime.AgentVisionStatus
		includeAnswer   bool
		wantContent     string
		wantNextAction  string
		wantDeltas      int
		wantPromptEmpty bool
		wantClarified   bool
	}{
		{
			name:            "sufficient 继续答题",
			status:          agentruntime.AgentVisionStatusSufficient,
			includeAnswer:   true,
			wantContent:     "图上 AB 垂直于 CD。",
			wantNextAction:  "completed",
			wantDeltas:      1,
			wantPromptEmpty: true,
		},
		{
			name:           "needs_clarification 零增量完成并创建澄清",
			status:         agentruntime.AgentVisionStatusNeedsClarification,
			wantContent:    streamVisionClarification,
			wantNextAction: "answer_image_clarification",
			wantClarified:  true,
		},
		{
			name:           "needs_reupload 零增量完成",
			status:         agentruntime.AgentVisionStatusNeedsReupload,
			wantContent:    streamVisionReuploadReason,
			wantNextAction: "reupload_images",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamImageRuntimeContext(baseTime, 1)
			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}
			clarificationRepository := &agentRunStreamClarificationRepositoryFake{}

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					return streamRuntimeRunEvents(
						onEvent,
						streamImageAnswerEvents(
							request,
							test.status,
							false,
							test.includeAnswer,
						),
					)
				},
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				streamClarificationDependencies(
					signer,
					visionRepository,
					clarificationRepository,
				),
				baseTime.Add(time.Second),
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}

			deltas := 0
			for _, event := range events {
				if event.Type == AgentRunStreamEventDelta {
					deltas++
				}

				if event.Type == AgentRunStreamEventError {
					t.Fatalf("读图结论不得产生 error 事件：%+v", event)
				}
			}

			if deltas != test.wantDeltas {
				t.Fatalf("回答增量 = %d，期望 %d", deltas, test.wantDeltas)
			}

			if repositoryFake.failCalls != 0 {
				t.Fatalf("读图结论不得失败收尾：%+v", repositoryFake)
			}

			last := events[len(events)-1]
			if last.Type != AgentRunStreamEventCompleted ||
				last.VisionStatus != string(test.status) ||
				last.NextAction != test.wantNextAction {
				t.Fatalf("completed 事件不正确：%+v", last)
			}

			assertStreamClarificationCompletion(
				t,
				test.wantClarified,
				repositoryFake,
				clarificationRepository,
				last,
				contextRecord,
			)

			if !test.wantClarified &&
				repositoryFake.completeInput.Content != test.wantContent {
				t.Fatalf(
					"助手正文 = %q，期望 %q",
					repositoryFake.completeInput.Content,
					test.wantContent,
				)
			}

			if test.wantPromptEmpty {
				if last.Prompt != "" {
					t.Fatalf("sufficient 不得带提示文本：%+v", last)
				}

				return
			}

			if last.Prompt != test.wantContent {
				t.Fatalf("提示必须来自已验证字段：%+v", last)
			}
		})
	}
}

// assertStreamClarificationCompletion 断言澄清完成路径与普通完成路径互斥。
//
// wantClarified 为真时：澄清仓储必须被调用恰好一次，输入是本次运行编号与协议
// 校验过的澄清问题，普通 Complete 一次都不能调用，completed 事件里的
// clarification_id 必须等于提交返回的澄清编号。为假时完全相反，且事件里的
// clarification_id 必须为空，保证纯文字、sufficient 与 needs_reupload 的
// completed 帧与接入澄清之前逐字节一致。
func assertStreamClarificationCompletion(
	t *testing.T,
	wantClarified bool,
	repositoryFake *agentRunStreamRepositoryFake,
	clarificationRepository *agentRunStreamClarificationRepositoryFake,
	last AgentRunStreamEvent,
	runtimeContext *repository.AgentRunRuntimeContext,
) {
	t.Helper()

	if !wantClarified {
		if clarificationRepository.calls != 0 {
			t.Fatalf(
				"非澄清结论不得创建澄清：%+v",
				clarificationRepository,
			)
		}

		if repositoryFake.completeCalls != 1 {
			t.Fatalf("非澄清结论必须走普通完成：%+v", repositoryFake)
		}

		if last.ClarificationID != "" {
			t.Fatalf("completed 事件不得带澄清编号：%+v", last)
		}

		return
	}

	if repositoryFake.completeCalls != 0 {
		t.Fatalf("澄清结论不得走普通完成：%+v", repositoryFake)
	}

	if clarificationRepository.calls != 1 {
		t.Fatalf(
			"澄清结论必须创建一次澄清：%+v",
			clarificationRepository,
		)
	}

	// 运行在 Start 之后版本前进 1，完成时必须提交这个已启动版本，用上下文
	// 里的初始版本去提交会被乐观锁挡下来。
	input := clarificationRepository.input
	if input.RunID != runtimeContext.Turn.Run.ID ||
		input.ExpectedVersion != runtimeContext.Turn.Run.Version+1 ||
		input.ClarificationQuestion != streamVisionClarification {
		t.Fatalf("澄清完成输入不正确：%+v", input)
	}

	if last.ClarificationID != streamClarificationFakeID {
		t.Fatalf(
			"completed 事件必须带提交返回的澄清编号 %q：%+v",
			streamClarificationFakeID,
			last,
		)
	}
}

// TestAgentRunStreamService_ClarificationCompletionFailures 验证澄清完成路径
// 的失败关闭：拿不到已提交的澄清行时既不发送 completed，也不发送带空编号的
// 帧，更不会退回到普通完成路径，避免把学生停在一步走不下去的状态上。
func TestAgentRunStreamService_ClarificationCompletionFailures(t *testing.T) {
	clarificationErr := errors.New("澄清写入失败")

	tests := []struct {
		name          string
		missingStore  bool
		repository    func(*agentRunStreamClarificationRepositoryFake)
		wantErr       error
		wantRepoCalls int
	}{
		{
			name:         "缺少澄清仓储时不落任何写",
			missingStore: true,
			wantErr:      ErrAgentRunRuntimeContextInvalid,
		},
		{
			name: "仓储失败时原样返回",
			repository: func(
				fake *agentRunStreamClarificationRepositoryFake,
			) {
				fake.err = clarificationErr
			},
			wantErr:       clarificationErr,
			wantRepoCalls: 1,
		},
		{
			name: "仓储返回空结果",
			repository: func(
				fake *agentRunStreamClarificationRepositoryFake,
			) {
				fake.nilResult = true
			},
			wantErr:       repository.ErrImageClarificationUnavailable,
			wantRepoCalls: 1,
		},
		{
			name: "仓储返回空澄清编号",
			repository: func(
				fake *agentRunStreamClarificationRepositoryFake,
			) {
				fake.result = &repository.CompleteAgentRunWithImageClarificationResult{
					Run: model.AgentRun{ID: "run-without-clarification"},
				}
			},
			wantErr:       repository.ErrImageClarificationUnavailable,
			wantRepoCalls: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamImageRuntimeContext(baseTime, 1)
			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}
			clarificationRepository := &agentRunStreamClarificationRepositoryFake{}

			if test.repository != nil {
				test.repository(clarificationRepository)
			}

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					return streamRuntimeRunEvents(
						onEvent,
						streamImageAnswerEvents(
							request,
							agentruntime.AgentVisionStatusNeedsClarification,
							false,
							false,
						),
					)
				},
			}

			dependencies := streamClarificationDependencies(
				signer,
				visionRepository,
				clarificationRepository,
			)
			if test.missingStore {
				dependencies.ClarificationRepository = nil
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				dependencies,
				baseTime.Add(time.Second),
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("预期返回 %v，实际为 %v", test.wantErr, err)
			}

			for _, event := range events {
				if event.Type == AgentRunStreamEventCompleted {
					t.Fatalf("澄清未确认时不得发送 completed：%+v", event)
				}
			}

			if repositoryFake.completeCalls != 0 {
				t.Fatalf("澄清结论不得退回普通完成：%+v", repositoryFake)
			}

			if clarificationRepository.calls != test.wantRepoCalls {
				t.Fatalf(
					"澄清仓储调用次数 = %d，期望 %d",
					clarificationRepository.calls,
					test.wantRepoCalls,
				)
			}

			// 读图结论本身已经落库，澄清失败不得回滚它：学生重试回答时还要
			// 依赖这条分析行复用结论。
			if visionRepository.saveCalls != 1 {
				t.Fatalf("读图结果不应回滚：%+v", visionRepository)
			}
		})
	}
}

// TestAgentRunStreamService_RejectsAnswerAfterSettledVision 验证非充分结论之后
// 再收到回答增量时按协议错误终止，不做静默丢弃。
func TestAgentRunStreamService_RejectsAnswerAfterSettledVision(t *testing.T) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamImageRuntimeContext(baseTime, 1)
	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusNeedsClarification,
					false,
					true,
				),
			)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	_, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if !errors.Is(err, agentruntime.ErrRuntimeEventOrder) {
		t.Fatalf("预期时序协议错误，实际为 %v", err)
	}

	if repositoryFake.cancelCalls != 1 ||
		repositoryFake.completeCalls != 0 ||
		visionRepository.saveCalls != 1 {
		t.Fatalf(
			"非充分结论之后的回答必须按取消终结：%+v %+v",
			repositoryFake,
			visionRepository,
		)
	}
}

// TestAgentRunStreamService_KeepsPersistedAnalysisAfterLaterFailure 验证卡片 9.3：
// 视觉分析已经保存之后，规划或回答发生技术失败时，运行按现有规则失败，已保存的
// 分析保留、不回滚也不重写，后续失败错误不会被写进分析行，也不会被误标成读图
// 落库失败。
//
// "不删除、不回滚"在这里是结构性的：视觉仓储接口只有读取候选与保存两个能力，
// 没有删除或更新，失败路径也不可能改到已经写入的行。
func TestAgentRunStreamService_KeepsPersistedAnalysisAfterLaterFailure(t *testing.T) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamImageRuntimeContext(baseTime, 1)
	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			events := streamImageAnswerEvents(
				request,
				agentruntime.AgentVisionStatusSufficient,
				true,
				false,
			)

			// 用一条 Runtime 错误事件替换 completed：读图已经成功入库，
			// 失败发生在后面的规划或回答阶段。
			events[len(events)-1] = agentruntime.AgentRuntimeEvent{
				Type:      agentruntime.AgentRuntimeEventError,
				RequestID: request.RequestID,
				Code:      "runtime_timeout",
				Message:   "AI 回答超时",
				Retryable: true,
			}

			return streamRuntimeRunEvents(onEvent, events)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if visionRepository.saveCalls != 1 {
		t.Fatalf("分析只应保存一次：%+v", visionRepository)
	}

	if !strings.Contains(
		visionRepository.saveInput.CompactProjection,
		"视觉状态：sufficient",
	) {
		t.Fatalf(
			"已保存的分析被后续失败改写：%q",
			visionRepository.saveInput.CompactProjection,
		)
	}

	if repositoryFake.failCalls != 1 ||
		repositoryFake.completeCalls != 0 ||
		repositoryFake.cancelCalls != 0 {
		t.Fatalf("分析后的技术失败必须按失败终结：%+v", repositoryFake)
	}

	if repositoryFake.failInput.ErrorCode != "runtime_timeout" ||
		repositoryFake.failInput.ErrorMessage != "AI 回答超时" {
		t.Fatalf("失败记录不是后续技术失败：%+v", repositoryFake.failInput)
	}

	last := events[len(events)-1]
	if last.Type != AgentRunStreamEventError ||
		last.ErrorCode != "runtime_timeout" ||
		last.ErrorCode == "vision_analysis_persistence_failed" ||
		!last.Retryable {
		t.Fatalf("对外错误帧不正确：%+v", last)
	}
}

// ---------------------------------------------------------------------------
// 任务 12：澄清继续运行的强制上下文
// ---------------------------------------------------------------------------

const (
	// streamClarificationRowID 是澄清行编号：它不等于运行或消息编号，
	// 顺手拿别的编号顶上就会与本夹具不符。
	streamClarificationRowID = "5a7c9e10-2b3d-4c5e-8f90-1a2b3c4d5e6f"

	streamClarificationSourceMessageID = "6b8d0f21-3c4e-4d5f-9a01-2b3c4d5e6f70"

	streamClarificationSourceRunID = "7c9e1022-4d5f-4e60-8b12-3c4d5e6f7081"

	// streamClarificationAnswer 是学生这次的回答，必须等于继续运行的用户消息正文。
	streamClarificationAnswer = "题干最后一行写的是求角 ABC 的度数。"
)

// streamClarificationSourceAnalysisJSON 构造与第 ordinal 张图片对应的待澄清分析原文。
//
// 直接使用协议的紧凑编码：夹具因此一定是合法分析，图片编号与 ordinal 与请求
// 描述符逐项一致，不会被结构校验提前挡下。
func streamClarificationSourceAnalysisJSON(
	t *testing.T,
	ordinal int,
) json.RawMessage {
	t.Helper()

	analysis := streamVisionAnalysis(
		[]agentruntime.AgentRuntimeImage{
			{
				ID:      streamVisionImageID(ordinal),
				Ordinal: ordinal,
			},
		},
		agentruntime.AgentVisionStatusNeedsClarification,
	)

	encoded, err := analysis.MarshalCompactJSON()
	if err != nil {
		t.Fatalf("构造来源分析夹具失败：%v", err)
	}

	return json.RawMessage(encoded)
}

// streamClarificationContext 构造一条已解决的澄清及其来源事实。
func streamClarificationContext(
	t *testing.T,
	ordinal int,
) *repository.AgentRunClarificationContext {
	t.Helper()

	return &repository.AgentRunClarificationContext{
		Clarification: model.ImageClarification{
			ID:              streamClarificationRowID,
			ConversationID:  streamServiceConversationID,
			SourceMessageID: streamClarificationSourceMessageID,
			SourceRunID: stringReference(
				streamClarificationSourceRunID,
			),
			QuestionContent: streamVisionClarification,
			AnswerContent:   stringReference(streamClarificationAnswer),
			Status:          model.ImageClarificationStatusResolved,
		},
		SourceQuestion: streamVisionProblemText,
		SourceAnalysis: model.MessageVisionAnalysis{
			MessageID:         streamClarificationSourceMessageID,
			SourceFingerprint: streamClarificationSourceFingerprint(),
			Status:            model.VisionAnalysisStatusNeedsClarification,
			ModelName:         streamVisionModelName,
			PromptVersion:     streamVisionPromptVersion,
			SchemaVersion:     streamVisionSchemaVersion,
			Repaired:          false,
			AnalysisJSON:      streamClarificationSourceAnalysisJSON(t, ordinal),
		},
	}
}

// streamClarificationRuntimeContext 构造澄清继续运行的已授权上下文。
func streamClarificationRuntimeContext(
	t *testing.T,
	baseTime time.Time,
	ordinal int,
) *repository.AgentRunRuntimeContext {
	t.Helper()

	contextRecord := streamImageRuntimeContext(baseTime, ordinal)
	contextRecord.Turn.UserMessage.Content = streamClarificationAnswer
	contextRecord.Clarification = streamClarificationContext(t, ordinal)

	return contextRecord
}

// TestAgentRunStreamService_ClarificationContinuationCarriesRuntimeContext 验证
// 澄清继续运行的强制上下文完整进入内部请求：原问题、原分析与澄清问答一次带全，
// 且来源字段逐项等于仓储返回的事实。
func TestAgentRunStreamService_ClarificationContinuationCarriesRuntimeContext(
	t *testing.T,
) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamClarificationRuntimeContext(t, baseTime, 1)

	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	var captured *agentruntime.AgentRuntimeClarificationContext
	var encoded []byte

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeFakeRequestCheck(t, request, contextRecord)

			captured = request.ClarificationContext

			marshaled, err := json.Marshal(request)
			if err != nil {
				t.Fatalf("内部请求无法编码：%v", err)
			}

			encoded = marshaled

			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusSufficient,
					false,
					true,
				),
			)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if captured == nil {
		t.Fatal("澄清继续请求缺少 clarification_context")
	}

	stored := contextRecord.Clarification

	if captured.ID != stored.Clarification.ID ||
		captured.SourceMessageID != stored.Clarification.SourceMessageID ||
		captured.SourceRunID != *stored.Clarification.SourceRunID {
		t.Fatalf("澄清编号没有逐项传递：%+v", captured)
	}

	if captured.SourceQuestionContent != stored.SourceQuestion {
		t.Fatalf("原问题没有逐字传递：%q", captured.SourceQuestionContent)
	}

	if captured.ClarificationQuestion != stored.Clarification.QuestionContent {
		t.Fatalf(
			"澄清问题没有逐字传递：%q",
			captured.ClarificationQuestion,
		)
	}

	if captured.AnswerContent != *stored.Clarification.AnswerContent {
		t.Fatalf("澄清回答没有逐字传递：%q", captured.AnswerContent)
	}

	source := captured.SourceVisionAnalysis

	if source.Source.ModelName != stored.SourceAnalysis.ModelName ||
		source.Source.PromptVersion != stored.SourceAnalysis.PromptVersion ||
		source.Source.PersistenceSchemaVersion !=
			stored.SourceAnalysis.SchemaVersion ||
		source.Source.Repaired != stored.SourceAnalysis.Repaired {
		t.Fatalf("来源字段没有原样传递：%+v", source.Source)
	}

	if source.Analysis.Status !=
		agentruntime.AgentVisionStatusNeedsClarification {
		t.Fatalf("来源分析状态不正确：%q", source.Analysis.Status)
	}

	if source.Analysis.ClarificationQuestion == nil ||
		*source.Analysis.ClarificationQuestion !=
			stored.Clarification.QuestionContent {
		t.Fatalf("来源分析里的澄清问题与澄清行不一致")
	}

	// 来源分析的图片描述符必须与本次请求的图片逐项一致。
	if len(source.Analysis.Images) != len(contextRecord.Turn.Images) {
		t.Fatalf("来源分析图片数量不正确：%d", len(source.Analysis.Images))
	}

	for index, image := range source.Analysis.Images {
		if image.ID != contextRecord.Turn.Images[index].ID ||
			image.Ordinal != index+1 {
			t.Fatalf(
				"来源分析图片与请求不一致：ordinal=%d",
				index+1,
			)
		}
	}

	// 原问题与原分析只走这条内部通道：用户消息正文仍然就是学生那句回答。
	if !strings.Contains(string(encoded), `"clarification_context"`) {
		t.Fatal("内部请求缺少 clarification_context 字段")
	}

	if !strings.Contains(string(encoded), streamVisionProblemText) {
		t.Fatal("内部请求没有携带原问题")
	}

	if repositoryFake.completeCalls != 1 ||
		repositoryFake.failCalls != 0 ||
		repositoryFake.cancelCalls != 0 {
		t.Fatalf("澄清继续运行没有正常完成：%+v", repositoryFake)
	}

	last := events[len(events)-1]
	if last.Type != AgentRunStreamEventCompleted {
		t.Fatalf("澄清继续运行没有正常收尾：%+v", last)
	}
}

// TestAgentRunStreamService_PlainRunOmitsClarificationContext 验证普通运行
// 完全不出现 clarification_context：字段保持 nil，编码后连字段名都没有。
func TestAgentRunStreamService_PlainRunOmitsClarificationContext(t *testing.T) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamImageRuntimeContext(baseTime, 1)

	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	var captured *agentruntime.AgentRuntimeClarificationContext

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			captured = request.ClarificationContext

			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusSufficient,
					false,
					true,
				),
			)
		},
	}

	service, _ := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	if _, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	if captured != nil {
		t.Fatalf("普通带图运行不得携带澄清上下文：%+v", captured)
	}
}

// TestAgentRunStreamService_ClarificationContextRejectsBrokenSources 验证来源
// 事实断裂时在第一次 emit 之前就返回稳定错误：不开始运行、不落终态。
func TestAgentRunStreamService_ClarificationContextRejectsBrokenSources(
	t *testing.T,
) {
	sufficientAnalysis := func(t *testing.T, ordinal int) json.RawMessage {
		t.Helper()

		analysis := streamVisionAnalysis(
			[]agentruntime.AgentRuntimeImage{
				{
					ID:      streamVisionImageID(ordinal),
					Ordinal: ordinal,
				},
			},
			agentruntime.AgentVisionStatusSufficient,
		)

		encoded, err := analysis.MarshalCompactJSON()
		if err != nil {
			t.Fatalf("构造来源分析夹具失败：%v", err)
		}

		return json.RawMessage(encoded)
	}

	cases := []struct {
		name string

		mutate func(*testing.T, *repository.AgentRunRuntimeContext)
	}{
		{
			name: "来源分析解不出来",
			mutate: func(
				_ *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				record.Clarification.SourceAnalysis.AnalysisJSON =
					json.RawMessage(`{"schema_version":"1"}`)
			},
		},
		{
			name: "来源分析不是待澄清",
			mutate: func(
				t *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				record.Clarification.SourceAnalysis.AnalysisJSON =
					sufficientAnalysis(t, 1)
			},
		},
		{
			name: "回答与消息正文不一致",
			mutate: func(
				_ *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				record.Clarification.Clarification.AnswerContent =
					stringReference("另一个回答。")
			},
		},
		{
			name: "澄清问题与来源分析不一致",
			mutate: func(
				_ *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				record.Clarification.Clarification.QuestionContent =
					"换一个澄清问题。"
			},
		},
		{
			name: "来源分析指纹缺失",
			mutate: func(
				_ *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				record.Clarification.SourceAnalysis.SourceFingerprint = nil
			},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamClarificationRuntimeContext(
				t,
				baseTime,
				1,
			)
			test.mutate(t, contextRecord)

			signer := &agentRunStreamImageSignerFake{}
			visionRepository := &agentRunStreamVisionRepositoryFake{}

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					_ agentruntime.AgentRuntimeRequest,
					_ func(agentruntime.AgentRuntimeEvent) error,
				) error {
					t.Fatal("来源事实断裂的运行不得进入 Runtime")
					return nil
				},
			}

			service, repositoryFake := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				streamImageDependencies(signer, visionRepository),
				baseTime.Add(time.Second),
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if err == nil {
				t.Fatal("来源事实断裂必须返回稳定错误")
			}

			if len(events) != 0 {
				t.Fatalf("构造失败不得发出任何事件：%+v", events)
			}

			if repositoryFake.startCalls != 0 ||
				repositoryFake.completeCalls != 0 ||
				repositoryFake.failCalls != 0 ||
				repositoryFake.cancelCalls != 0 {
				t.Fatalf(
					"构造失败不得写任何运行状态：%+v",
					repositoryFake,
				)
			}
		})
	}
}

// streamOtherClarificationID 是另一条合法澄清编号。
//
// 只用于"澄清编号变了"的反例：它与夹具里那条澄清的编号必须不同。
const streamOtherClarificationID = "5b2e1c9d-3a4f-4d6b-8e7c-1f2a3b4c5d6e"

// streamClarificationSourceFingerprint 是来源分析行落库时写下的 32 字节指纹。
//
// 必须与本次消息、当前图片无关：澄清继续的指纹取的是原运行那一枚。夹具给出
// 一组可辨认的字节，任何"按当前消息重算一枚"的实现都会与它不符。
func streamClarificationSourceFingerprint() []byte {
	fingerprint := make([]byte, 32)

	for position := range fingerprint {
		fingerprint[position] = byte(0x40 + position%8)
	}

	return fingerprint
}

// streamOtherClarificationSourceFingerprint 是另一枚合法的 32 字节指纹。
func streamOtherClarificationSourceFingerprint() []byte {
	fingerprint := make([]byte, 32)

	for position := range fingerprint {
		fingerprint[position] = byte(0x80 + position%8)
	}

	return fingerprint
}

// streamOrderedFingerprintImages 把上下文里的图片转成有序来源指纹图片。
func streamOrderedFingerprintImages(
	contextRecord *repository.AgentRunRuntimeContext,
) []repository.VisionSourceFingerprintImage {
	images := make(
		[]repository.VisionSourceFingerprintImage,
		0,
		len(contextRecord.Turn.Images),
	)

	for index, image := range contextRecord.Turn.Images {
		images = append(images, repository.VisionSourceFingerprintImage{
			Ordinal: index + 1,
			ID:      image.ID,
			SHA256:  image.SHA256,
		})
	}

	return images
}

// streamClarificationContinuationRuntimeContext 构造"澄清继续的直接重试"上下文。
//
// 直接重试只有在上一轮带澄清上下文时才会带上它，因此这个夹具同时满足"会查
// 候选"与"必须携带专用来源事实"两个前提。
func streamClarificationContinuationRuntimeContext(
	t *testing.T,
	baseTime time.Time,
	ordinal int,
) *repository.AgentRunRuntimeContext {
	t.Helper()

	contextRecord := streamClarificationRuntimeContext(t, baseTime, ordinal)
	parentRunID := streamServiceParentRunID
	contextRecord.Turn.Run.RetryOfRunID = &parentRunID

	return contextRecord
}

// streamClarificationCandidateRow 构造一行按澄清口径落库的复用候选。
//
// 指纹不是随手给的 32 字节：它由公开的重算函数按当前澄清来源、当前有序图片
// 与行的三个版本字段算出，与真仓储写入时用的是同一个函数。来源一变，这枚
// 指纹就不再匹配——候选敏感性用例证明的正是这一点。
func streamClarificationCandidateRow(
	t *testing.T,
	contextRecord *repository.AgentRunRuntimeContext,
) model.MessageVisionAnalysis {
	t.Helper()

	row := streamStoredVisionCandidate(
		t,
		streamRequestedImages(contextRecord),
		agentruntime.AgentVisionStatusSufficient,
		false,
	)

	stored := contextRecord.Clarification

	fingerprint, err := repository.ComputeImageClarificationFingerprint(
		repository.VisionAnalysisClarificationSource{
			ClarificationID:   stored.Clarification.ID,
			SourceFingerprint: stored.SourceAnalysis.SourceFingerprint,
			AnswerContent:     *stored.Clarification.AnswerContent,
		},
		streamOrderedFingerprintImages(contextRecord),
		row.ModelName,
		row.PromptVersion,
		row.SchemaVersion,
	)
	if err != nil {
		t.Fatalf("计算澄清候选指纹失败：%v", err)
	}

	row.SourceFingerprint = fingerprint

	return row
}

// agentRunStreamMatchingVisionRepositoryFake 按仓储的公开口径判定候选能否复用。
//
// 真仓储用 ComputeImageClarificationFingerprint 从查询里的来源事实重算一枚
// 指纹，只有与候选行落库的指纹完全相等才返回候选。这里照抄同一条规则：少了
// 它，服务层用例只能比较结构体，证明不了"来源变一处就不能复用"。
type agentRunStreamMatchingVisionRepositoryFake struct {
	agentRunStreamVisionRepositoryFake

	row model.MessageVisionAnalysis
}

func (f *agentRunStreamMatchingVisionRepositoryFake) LoadVisionAnalysisCandidate(
	_ context.Context,
	query repository.VisionAnalysisCandidateQuery,
) (*model.MessageVisionAnalysis, error) {
	f.candidateCalls++
	f.candidateQuery = query

	if query.Clarification == nil {
		return nil, nil
	}

	fingerprint, err := repository.ComputeImageClarificationFingerprint(
		*query.Clarification,
		query.Images,
		f.row.ModelName,
		f.row.PromptVersion,
		f.row.SchemaVersion,
	)
	if err != nil || !bytes.Equal(fingerprint, f.row.SourceFingerprint) {
		return nil, nil
	}

	candidate := f.row

	return &candidate, nil
}

// TestAgentRunStreamService_ClarificationContinuationSavesWithClarificationSource
// 验证澄清继续运行的落库使用专用来源事实，而不是普通消息指纹：澄清编号、原
// 分析指纹与规范化回答逐项来自已验证的行，来源指纹一格留空，图片按 ordinal
// 有序随行，且专用指纹与同一段消息算出的普通指纹不同。
func TestAgentRunStreamService_ClarificationContinuationSavesWithClarificationSource(
	t *testing.T,
) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamClarificationRuntimeContext(t, baseTime, 1)

	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}
	clarificationRepository := &agentRunStreamClarificationRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeFakeRequestCheck(t, request, contextRecord)

			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusSufficient,
					false,
					true,
				),
			)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamClarificationDependencies(
			signer,
			visionRepository,
			clarificationRepository,
		),
		baseTime.Add(time.Second),
	)

	if _, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	if repositoryFake.completeCalls != 1 {
		t.Fatalf("澄清继续运行没有正常完成：%+v", repositoryFake)
	}

	if visionRepository.saveCalls != 1 {
		t.Fatalf("读图结果必须落库一次：%+v", visionRepository)
	}

	stored := contextRecord.Clarification
	input := visionRepository.saveInput

	if input.Clarification == nil {
		t.Fatal("澄清继续落库必须携带专用来源事实")
	}

	source := *input.Clarification

	if source.ClarificationID != stored.Clarification.ID {
		t.Fatalf("澄清编号没有来自已验证的澄清行：%q", source.ClarificationID)
	}

	if !bytes.Equal(
		source.SourceFingerprint,
		stored.SourceAnalysis.SourceFingerprint,
	) {
		t.Fatalf(
			"原分析指纹没有来自来源分析行：%x",
			source.SourceFingerprint,
		)
	}

	if source.AnswerContent != *stored.Clarification.AnswerContent {
		t.Fatalf("回答没有来自已验证的澄清行：%q", source.AnswerContent)
	}

	if len(input.SourceFingerprint) != 0 {
		t.Fatalf(
			"澄清继续必须留空来源指纹：%x",
			input.SourceFingerprint,
		)
	}

	// 有序图片必须与本次运行逐项一致：仓储要按它们重算指纹，少一张、换个
	// 顺序或换枚摘要都会算出另一枚指纹。
	if len(input.Images) != len(contextRecord.Turn.Images) {
		t.Fatalf("落库图片数量不正确：%d", len(input.Images))
	}

	for index, image := range input.Images {
		expected := contextRecord.Turn.Images[index]

		if image.Ordinal != index+1 ||
			image.ID != expected.ID ||
			!bytes.Equal(image.SHA256, expected.SHA256) {
			t.Fatalf("落库图片与本次运行不一致：%+v", image)
		}
	}

	// 专用来源与普通来源必须是两枚指纹：同一段消息正文、同一批图片算出来的
	// 普通指纹不得等于澄清指纹，否则"专用来源"就只是换了个名字。
	plainFingerprint, err := repository.ComputeVisionSourceFingerprint(
		repository.VisionSourceFingerprintInput{
			MessageContent: contextRecord.Turn.UserMessage.Content,
			Images:         streamOrderedFingerprintImages(contextRecord),
			ModelName:      streamVisionModelName,
			PromptVersion:  streamVisionPromptVersion,
			SchemaVersion:  streamVisionSchemaVersion,
		},
	)
	if err != nil {
		t.Fatalf("计算普通来源指纹失败：%v", err)
	}

	clarificationFingerprint, err := repository.ComputeImageClarificationFingerprint(
		source,
		input.Images,
		streamVisionModelName,
		streamVisionPromptVersion,
		streamVisionSchemaVersion,
	)
	if err != nil {
		t.Fatalf("计算澄清来源指纹失败：%v", err)
	}

	if bytes.Equal(plainFingerprint, clarificationFingerprint) {
		t.Fatal("澄清继续的指纹不得等于普通消息指纹")
	}
}

// TestAgentRunStreamService_ClarificationContinuationCandidateQueryCarriesSource
// 验证直接重试的候选查询携带与已验证行完全一致的澄清来源：编号、原分析指纹
// 与回答逐项相等，图片按 ordinal 有序，查询确实发生过一次。
func TestAgentRunStreamService_ClarificationContinuationCandidateQueryCarriesSource(
	t *testing.T,
) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamClarificationContinuationRuntimeContext(
		t,
		baseTime,
		1,
	)

	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeFakeRequestCheck(t, request, contextRecord)

			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusSufficient,
					false,
					true,
				),
			)
		},
	}

	service, _ := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	if _, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	if visionRepository.candidateCalls != 1 {
		t.Fatalf(
			"澄清继续的直接重试必须查一次候选：%d",
			visionRepository.candidateCalls,
		)
	}

	query := visionRepository.candidateQuery
	stored := contextRecord.Clarification

	if query.Clarification == nil {
		t.Fatal("澄清继续的候选查询缺少专用来源事实")
	}

	source := *query.Clarification

	if source.ClarificationID != stored.Clarification.ID ||
		!bytes.Equal(
			source.SourceFingerprint,
			stored.SourceAnalysis.SourceFingerprint,
		) ||
		source.AnswerContent != *stored.Clarification.AnswerContent {
		t.Fatalf("候选查询的来源事实与已验证行不一致：%+v", source)
	}

	if len(source.SourceFingerprint) != 32 {
		t.Fatalf("来源事实缺少完整指纹：%x", source.SourceFingerprint)
	}

	if len(query.Images) != len(contextRecord.Turn.Images) {
		t.Fatalf("候选查询图片数量不正确：%d", len(query.Images))
	}

	for index, image := range query.Images {
		expected := contextRecord.Turn.Images[index]

		if image.Ordinal != index+1 ||
			image.ID != expected.ID ||
			!bytes.Equal(image.SHA256, expected.SHA256) {
			t.Fatalf("候选查询图片与本次运行不一致：%+v", image)
		}
	}
}

// TestAgentRunStreamService_ClarificationContinuationCandidateRejectsMismatchedSources
// 验证候选复用对澄清来源敏感：来源逐项一致时复用原分析，澄清编号、回答或原
// 分析指纹任一变化都不得复用；同时确认查询里的来源始终来自当前已验证的行。
func TestAgentRunStreamService_ClarificationContinuationCandidateRejectsMismatchedSources(
	t *testing.T,
) {
	tests := []struct {
		name string

		mutate func(
			t *testing.T,
			record *repository.AgentRunRuntimeContext,
		)

		wantReusable bool
	}{
		{
			name:         "来源逐项一致时复用",
			wantReusable: true,
		},
		{
			name: "澄清编号不同",
			mutate: func(
				_ *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				record.Clarification.Clarification.ID =
					streamOtherClarificationID
			},
		},
		{
			name: "回答不同",
			mutate: func(
				_ *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				const otherAnswer = "题干第一行写的是求角 A 的度数。"

				record.Turn.UserMessage.Content = otherAnswer
				record.Clarification.Clarification.AnswerContent =
					stringReference(otherAnswer)
			},
		},
		{
			name: "原分析指纹不同",
			mutate: func(
				_ *testing.T,
				record *repository.AgentRunRuntimeContext,
			) {
				record.Clarification.SourceAnalysis.SourceFingerprint =
					streamOtherClarificationSourceFingerprint()
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			baseTime := streamVisionObservedAt()
			contextRecord := streamClarificationContinuationRuntimeContext(
				t,
				baseTime,
				1,
			)

			// 候选行必须先按未篡改的现场落库：否则篡改会被一起算进指纹，
			// 用例就永远看不到"来源变了"。
			row := streamClarificationCandidateRow(t, contextRecord)

			if test.mutate != nil {
				test.mutate(t, contextRecord)
			}

			signer := &agentRunStreamImageSignerFake{}
			matchingFake := &agentRunStreamMatchingVisionRepositoryFake{
				row: row,
			}

			var candidate *agentruntime.AgentRuntimeReusableVisionAnalysis

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					candidate = request.ReusableVisionAnalysis

					return streamRuntimeRunEvents(
						onEvent,
						streamImageAnswerEvents(
							request,
							agentruntime.AgentVisionStatusSufficient,
							false,
							true,
						),
					)
				},
			}

			// 候选复用必须走"按查询来源重算指纹"的那条路径：把假件装进接口
			// 本身，而不是它的内嵌字段，否则覆盖掉的查询方法永远不会被调到。
			dependencies := streamImageDependencies(
				signer,
				&matchingFake.agentRunStreamVisionRepositoryFake,
			)
			dependencies.VisionRepository = matchingFake

			service, _ := streamRunService(
				t,
				contextRecord,
				runtimeFake,
				dependencies,
				baseTime.Add(time.Second),
			)

			if _, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			); err != nil {
				t.Fatal(err)
			}

			if matchingFake.candidateCalls != 1 {
				t.Fatalf(
					"澄清继续的直接重试必须查一次候选：%d",
					matchingFake.candidateCalls,
				)
			}

			querySource := matchingFake.candidateQuery.Clarification
			if querySource == nil {
				t.Fatal("候选查询缺少澄清来源")
			}

			stored := contextRecord.Clarification

			if querySource.ClarificationID != stored.Clarification.ID ||
				!bytes.Equal(
					querySource.SourceFingerprint,
					stored.SourceAnalysis.SourceFingerprint,
				) ||
				querySource.AnswerContent !=
					*stored.Clarification.AnswerContent {
				t.Fatalf(
					"候选查询的来源事实与当前已验证行不一致：%+v",
					querySource,
				)
			}

			if !test.wantReusable {
				if candidate != nil {
					t.Fatalf("来源变化后不得复用候选：%+v", candidate)
				}

				return
			}

			if candidate == nil {
				t.Fatal("来源逐项一致时必须复用候选")
			}

			if candidate.Analysis.Status !=
				agentruntime.AgentVisionStatusSufficient ||
				candidate.Source.ModelName != streamVisionModelName {
				t.Fatalf("复用候选内容不正确：%+v", candidate)
			}
		})
	}
}

// TestAgentRunStreamService_PlainImageRunKeepsPlainFingerprint 验证普通带图运行
// 的来源口径逐字不变：候选查询与落库都不带澄清来源，落库指纹仍由服务按消息
// 正文与有序图片算好，图片也不在落库输入里重复出现。
func TestAgentRunStreamService_PlainImageRunKeepsPlainFingerprint(
	t *testing.T,
) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamImageRuntimeContext(baseTime, 1)
	parentRunID := streamServiceParentRunID
	contextRecord.Turn.Run.RetryOfRunID = &parentRunID

	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeFakeRequestCheck(t, request, contextRecord)

			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusSufficient,
					false,
					true,
				),
			)
		},
	}

	service, _ := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamImageDependencies(signer, visionRepository),
		baseTime.Add(time.Second),
	)

	if _, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	if visionRepository.candidateCalls != 1 || visionRepository.saveCalls != 1 {
		t.Fatalf("普通带图运行的调用次数不正确：%+v", visionRepository)
	}

	if visionRepository.candidateQuery.Clarification != nil {
		t.Fatalf(
			"普通带图运行的候选查询不得携带澄清来源：%+v",
			visionRepository.candidateQuery.Clarification,
		)
	}

	input := visionRepository.saveInput

	if input.Clarification != nil {
		t.Fatalf(
			"普通带图运行的落库不得携带澄清来源：%+v",
			input.Clarification,
		)
	}

	if len(input.Images) != 0 {
		t.Fatalf("普通带图运行的落库不得重复携带图片：%+v", input.Images)
	}

	want, err := repository.ComputeVisionSourceFingerprint(
		repository.VisionSourceFingerprintInput{
			MessageContent: contextRecord.Turn.UserMessage.Content,
			Images:         streamOrderedFingerprintImages(contextRecord),
			ModelName:      streamVisionModelName,
			PromptVersion:  streamVisionPromptVersion,
			SchemaVersion:  streamVisionSchemaVersion,
		},
	)
	if err != nil {
		t.Fatalf("计算普通来源指纹失败：%v", err)
	}

	if !bytes.Equal(input.SourceFingerprint, want) {
		t.Fatalf(
			"普通带图运行的指纹口径被改变：%x",
			input.SourceFingerprint,
		)
	}
}

// TestAgentRunStreamService_ClarificationContinuationRejectsSecondClarification
// 验证澄清继续运行再收到 needs_clarification 时的失败关闭：视觉分析不落库、
// 不创建第二条澄清，并按既有 Runtime 协议错误路径结束，不外发回答或完成事件。
func TestAgentRunStreamService_ClarificationContinuationRejectsSecondClarification(
	t *testing.T,
) {
	baseTime := streamVisionObservedAt()
	contextRecord := streamClarificationRuntimeContext(t, baseTime, 1)

	signer := &agentRunStreamImageSignerFake{}
	visionRepository := &agentRunStreamVisionRepositoryFake{}
	clarificationRepository := &agentRunStreamClarificationRepositoryFake{}

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return streamRuntimeRunEvents(
				onEvent,
				streamImageAnswerEvents(
					request,
					agentruntime.AgentVisionStatusNeedsClarification,
					false,
					false,
				),
			)
		},
	}

	service, repositoryFake := streamRunService(
		t,
		contextRecord,
		runtimeFake,
		streamClarificationDependencies(
			signer,
			visionRepository,
			clarificationRepository,
		),
		baseTime.Add(time.Second),
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if !errors.Is(err, agentruntime.ErrRuntimeInvalidResponse) {
		t.Fatalf("二次澄清必须按 Runtime 协议错误结束：%v", err)
	}

	if visionRepository.saveCalls != 0 {
		t.Fatalf("协议非法的读图结果不得落库：%+v", visionRepository)
	}

	if clarificationRepository.calls != 0 {
		t.Fatalf(
			"二次澄清不得创建第二条澄清：%+v",
			clarificationRepository,
		)
	}

	if repositoryFake.cancelCalls != 1 ||
		repositoryFake.failCalls != 0 ||
		repositoryFake.completeCalls != 0 {
		t.Fatalf(
			"必须走既有取消路径而不是失败或完成：%+v",
			repositoryFake,
		)
	}

	for _, event := range events {
		if event.Type == AgentRunStreamEventDelta ||
			event.Type == AgentRunStreamEventCompleted {
			t.Fatalf("二次澄清不得外发 %s：%+v", event.Type, events)
		}
	}
}

// ---------------------------------------------------------------------------
// 任务 15：核心发布守卫、步骤写入分类与执行选择快照
// ---------------------------------------------------------------------------

// alwaysEnabledAdmission 表示新能力对任何用户都可用（仅测试使用）。
type alwaysEnabledAdmission struct{}

func (alwaysEnabledAdmission) Enabled(string) bool { return true }

// fakeAgentRunStepWriter 记录轻量步骤写入并返回可注入的错误。
type fakeAgentRunStepWriter struct {
	steps []model.AgentRunStep

	err error
}

func (f *fakeAgentRunStepWriter) AppendStep(
	ctx context.Context,
	step model.AgentRunStep,
) (model.AgentRunStep, bool, error) {
	if f.err != nil {
		return model.AgentRunStep{}, false, f.err
	}
	f.steps = append(f.steps, step)
	return step, true, nil
}

// fakeMainRunFinalizer 记录完成调用并返回可注入的错误。
type fakeMainRunFinalizer struct {
	calls int

	input repository.FinalizeMainRunInput

	err error
}

func (f *fakeMainRunFinalizer) FinalizeMainRun(
	ctx context.Context,
	input repository.FinalizeMainRunInput,
) (*model.AgentRun, error) {
	f.calls++
	f.input = input
	if f.err != nil {
		return nil, f.err
	}
	return &model.AgentRun{ID: input.RunID}, nil
}

// dualPathCompletedEvent 构造一个带主结果的 completed 事件。
func dualPathCompletedEvent(runID string, body string) agentruntime.AgentRuntimeEvent {
	strength := agentruntime.AgentCheckStrengthSemantic
	// 智能体路径的答案必然来自真实释放的候选：协议要求身份完整，
	// 因此正向夹具必须带 candidate_generation 与 candidate_id。
	generation := 1
	candidateID := "c0ffee00-0000-4000-8000-0000000000c1"
	return agentruntime.AgentRuntimeEvent{
		Type: agentruntime.AgentRuntimeEventCompleted,
		Output: &agentruntime.AgentRuntimeEventOutput{
			Kind: agentruntime.AgentRuntimeEventOutputMainResult,
			MainResult: &agentruntime.AgentRuntimeMainResultOutput{
				RunID:               runID,
				ResultKind:          agentruntime.AgentRunResultKindAnswer,
				AnswerMode:          agentruntime.AgentAnswerModeConcise,
				ExecutionPath:       model.ExecutionPathAgent,
				UpgradedFromSimple:  false,
				CandidateGeneration: &generation,
				CandidateID:         &candidateID,
				CheckStrength:       &strength,
				TerminationReason:   agentruntime.AgentTerminationReasonAnswerReleased,
				Body:                body,
				ProtocolVersion:     agentruntime.ContractVersion,
			},
		},
	}
}

// newDualPathStreamContext 构造"已按新能力准入"的运行上下文。
func newDualPathStreamContext(baseTime time.Time) *repository.AgentRunRuntimeContext {
	contextRecord := newStreamRuntimeContext(baseTime)
	answerMode := model.AnswerModeConcise
	contextRecord.Turn.Run.AnswerMode = &answerMode
	return contextRecord
}

// TestAgentRunStreamService_DualPathCoreFailurePublishesNoBody 是**核心发布守卫**
// 的行为用例：完成事务失败时不得发布正式正文，也不得发送 completed。
func TestAgentRunStreamService_DualPathCoreFailurePublishesNoBody(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	const leakedBody = "正式正文不得在核心事务失败后泄漏"

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			events := []agentruntime.AgentRuntimeEvent{
				{
					Type:      agentruntime.AgentRuntimeEventProgress,
					RequestID: request.RequestID,
					Stage:     agentruntime.AgentProgressStagePlanning,
				},
				dualPathCompletedEvent(contextRecord.Turn.Run.ID, leakedBody),
			}
			for _, event := range events {
				if err := onEvent(event); err != nil {
					return err
				}
			}
			return nil
		},
	}

	finalizer := &fakeMainRunFinalizer{err: errors.New("finalize failed")}
	service := newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		AgentRunStreamDependencies{
			DualPathAdmission: alwaysEnabledAdmission{},
			MainRunFinalizer:  finalizer,
			StepRepository:    &fakeAgentRunStepWriter{},
		},
	)

	var events []AgentRunStreamEvent
	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)
	// **先**检查公开发布事实（正文/completed），**再**检查失败是否被上报：
	// 首失败必须是"错误发布行为"，而不是错误码本身。
	for _, event := range events {
		if event.Type == AgentRunStreamEventCompleted {
			t.Fatal("核心完成失败不得发布 completed")
		}
		if event.MainResult != nil || strings.Contains(event.Content, leakedBody) {
			t.Fatal("核心完成失败不得泄漏正式正文")
		}
	}
	if finalizer.calls != 1 {
		t.Fatalf("核心完成必须恰好调用一次，实际 %d", finalizer.calls)
	}

	failureReported := err != nil
	for _, event := range events {
		if event.Type == AgentRunStreamEventError {
			failureReported = true
		}
	}
	if !failureReported {
		t.Fatal("核心完成失败必须被上报（返回错误或错误事件）")
	}
}

// TestAgentRunStreamService_DualPathSuccessPublishesEncodedBody 是上一条的**合法对照**：
// 核心事务成功时按预编码字节发布，且计量与版本逐项落库。
func TestAgentRunStreamService_DualPathSuccessPublishesEncodedBody(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	const body = "正式正文 & 符号 < > 都应原样"

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			if request.ExecutionSelection != agentruntime.AgentExecutionSelectionDualPath ||
				request.AnswerMode != agentruntime.AgentAnswerModeConcise {
				return errors.New("请求必须携带快照确定的执行选择与回答模式")
			}
			return onEvent(dualPathCompletedEvent(contextRecord.Turn.Run.ID, body))
		},
	}

	finalizer := &fakeMainRunFinalizer{}
	service := newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		AgentRunStreamDependencies{
			DualPathAdmission: alwaysEnabledAdmission{},
			MainRunFinalizer:  finalizer,
			StepRepository:    &fakeAgentRunStepWriter{},
		},
	)

	var completed *AgentRunStreamEvent
	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			if event.Type == AgentRunStreamEventCompleted {
				copied := event
				completed = &copied
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if completed == nil || completed.MainResult == nil {
		t.Fatal("核心事务成功必须发布 completed 与主结果")
	}
	if completed.MainResult.Body != body {
		t.Fatalf("公开正文必须逐字保留，实际 %q", completed.MainResult.Body)
	}
	// 预编码字节必须存在，且**不做 HTML 转义膨胀**（& < > 原样保留）。
	if len(completed.PreEncoded) == 0 {
		t.Fatal("completed 必须携带已编码并校验过的字节")
	}
	if !strings.Contains(string(completed.PreEncoded), "&") ||
		!strings.Contains(string(completed.PreEncoded), "<") {
		t.Fatal("公开载荷不得额外做 HTML 转义膨胀")
	}
	if finalizer.input.ChargedTokens != nil || finalizer.input.UsageEstimated != nil {
		t.Fatal("载荷未给出的计量必须保持未知（nil），不得写成零")
	}
	if finalizer.input.SourceRunID != nil {
		t.Fatal("普通提问没有来源运行")
	}
}

// TestAgentRunStreamService_LegacyRunStaysLegacy 断言持久化 NULL 的运行保持 legacy：
// 能力开关打开也不升级，请求里不出现 dual_path。
func TestAgentRunStreamService_LegacyRunStaysLegacy(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newStreamRuntimeContext(baseTime) // AnswerMode 为 nil
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			request agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			if request.ExecutionSelection == agentruntime.AgentExecutionSelectionDualPath {
				return errors.New("legacy 运行不得被升级成 dual_path")
			}
			return onEvent(agentruntime.AgentRuntimeEvent{
				Type:      agentruntime.AgentRuntimeEventDelta,
				RequestID: request.RequestID,
				Content:   "旧路径回答。",
			})
		},
	}

	service := newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		AgentRunStreamDependencies{DualPathAdmission: alwaysEnabledAdmission{}},
	)

	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(AgentRunStreamEvent) error { return nil },
	)
	if err != nil {
		t.Fatal(err)
	}
}

// TestAgentRunStreamService_NewPathWithoutAdmissionFailsClosed 断言按新能力准入的
// 运行在能力不可用时固定失败，**不**回落 legacy 执行。
func TestAgentRunStreamService_NewPathWithoutAdmissionFailsClosed(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	runtimeCalled := false
	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			_ func(agentruntime.AgentRuntimeEvent) error,
		) error {
			runtimeCalled = true
			return nil
		},
	}

	// 未注入能力开关 ⇒ 不可用。
	service := newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		AgentRunStreamDependencies{},
	)

	err := service.Stream(
		context.Background(),
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(AgentRunStreamEvent) error { return nil },
	)
	if !errors.Is(err, ErrDualPathUnavailable) {
		t.Fatalf("新路径运行在能力不可用时必须固定失败，实际 %v", err)
	}
	if runtimeCalled {
		t.Fatal("能力不可用时不得发出 Runtime 请求")
	}
}

// ---------------------------------------------------------------------------
// 任务 15 补修：结果冻结、完成收口与失败分类
// ---------------------------------------------------------------------------

// barrierFinalizer 在完成事务处挂起，直到测试放行。
//
// 它让"收尾等待期间原载荷被改写"成为**可执行**的场景：提交参数在挂起之前
// 就已经取好，挂起期间改写原对象，放行之后提交与发布仍必须是接收时的事实。
type barrierFinalizer struct {
	entered chan struct{}

	release chan struct{}

	calls int

	input repository.FinalizeMainRunInput

	err error
}

func (f *barrierFinalizer) FinalizeMainRun(
	ctx context.Context,
	input repository.FinalizeMainRunInput,
) (*model.AgentRun, error) {
	f.calls++
	f.input = input

	if f.entered != nil {
		close(f.entered)
	}
	if f.release != nil {
		<-f.release
	}

	if f.err != nil {
		return nil, f.err
	}

	return &model.AgentRun{ID: input.RunID}, nil
}

// dualPathAnswerEventWithMetering 构造带计量与版本的智能体语义答案事件，
// 并把结果对象交给调用方，便于在收尾等待期间改写它。
func dualPathAnswerEventWithMetering(
	runID string,
	body string,
) (agentruntime.AgentRuntimeEvent, *agentruntime.AgentRuntimeMainResultOutput) {
	event := dualPathCompletedEvent(runID, body)
	result := event.Output.MainResult

	result.SolverTurnsStarted = intPointerForTest(2)
	result.ModelRequestsStarted = intPointerForTest(3)
	result.ToolCallsStarted = intPointerForTest(4)
	result.VerificationTurnsStarted = intPointerForTest(5)
	result.RevisionCount = intPointerForTest(6)
	result.ChargedTokens = int64PointerForTest(700)
	result.UsageEstimated = boolPointerForTest(true)
	result.ConfigVersion = stringPointerForTest("cfg-receipt")
	result.PromptVersion = stringPointerForTest("prm-receipt")
	result.SchemaVersion = stringPointerForTest("sch-receipt")

	return event, result
}

func intPointerForTest(value int) *int { return &value }

func int64PointerForTest(value int64) *int64 { return &value }

func boolPointerForTest(value bool) *bool { return &value }

func stringPointerForTest(value string) *string { return &value }

// dualPathClarificationEvent 构造带 missing_information 的通用补问事件。
func dualPathClarificationEvent(
	runID string,
	missing []string,
) (agentruntime.AgentRuntimeEvent, *agentruntime.AgentRuntimeMainResultOutput) {
	result := &agentruntime.AgentRuntimeMainResultOutput{
		RunID:              runID,
		ResultKind:         agentruntime.AgentRunResultKindClarification,
		AnswerMode:         agentruntime.AgentAnswerModeConcise,
		ExecutionPath:      model.ExecutionPathSimpleWorkflow,
		TerminationReason:  agentruntime.AgentTerminationReasonClarificationReleased,
		MissingInformation: missing,
		Body:               "请补充条件。",
		ProtocolVersion:    agentruntime.ContractVersion,
	}

	return agentruntime.AgentRuntimeEvent{
		Type: agentruntime.AgentRuntimeEventCompleted,
		Output: &agentruntime.AgentRuntimeEventOutput{
			Kind:       agentruntime.AgentRuntimeEventOutputMainResult,
			MainResult: result,
		},
	}, result
}

func dualPathTestService(
	repositoryFake *agentRunStreamRepositoryFake,
	runtimeFake *agentRunStreamRuntimeFake,
	now time.Time,
	finalizer AgentRunMainFinalizer,
) *AgentRunStreamService {
	return newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		now,
		AgentRunStreamDependencies{
			DualPathAdmission: alwaysEnabledAdmission{},
			MainRunFinalizer:  finalizer,
			StepRepository:    &fakeAgentRunStepWriter{},
		},
	)
}

// TestAgentRunStreamService_FrozenSnapshotSurvivesMutatingPayload 在**收尾等待
// 期间**改写原载荷的正文、计量、版本与候选身份，断言提交参数与对外发布的
// 预编码字节仍是接收时的事实。
func TestAgentRunStreamService_FrozenSnapshotSurvivesMutatingPayload(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	const receiptBody = "接收时的正文"

	event, mutable := dualPathAnswerEventWithMetering(
		contextRecord.Turn.Run.ID,
		receiptBody,
	)

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return onEvent(event)
		},
	}

	finalizer := &barrierFinalizer{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	var completed *AgentRunStreamEvent
	streamErr := make(chan error, 1)

	go func() {
		streamErr <- service.Stream(
			context.Background(),
			streamServiceUserID,
			contextRecord.Turn.Run.RequestID,
			func(event AgentRunStreamEvent) error {
				if event.Type == AgentRunStreamEventCompleted {
					copied := event
					completed = &copied
				}
				return nil
			},
		)
	}()

	released := false
	releaseOnce := func() {
		if !released {
			released = true
			close(finalizer.release)
		}
	}
	t.Cleanup(releaseOnce)

	select {
	case <-finalizer.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("完成事务必须在有界时间内被调用")
	}

	// 改写原载荷的每一个可变位置。
	mutable.Body = "改写后的正文"
	*mutable.SolverTurnsStarted = 99
	*mutable.ChargedTokens = 99
	*mutable.ConfigVersion = "cfg-mutated"
	*mutable.CandidateGeneration = 99
	*mutable.CandidateID = "mutated-candidate"

	releaseOnce()

	select {
	case err := <-streamErr:
		if err != nil {
			t.Fatalf("写出一条成功帧不应报错：%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("收尾必须在有界时间内完成")
	}

	if finalizer.calls != 1 {
		t.Fatalf("完成事务必须恰好一次，实际 %d", finalizer.calls)
	}
	if finalizer.input.Content != receiptBody {
		t.Fatalf("提交正文必须是接收时的事实，实际 %q", finalizer.input.Content)
	}
	if finalizer.input.SolverTurnsStarted == nil || *finalizer.input.SolverTurnsStarted != 2 {
		t.Fatalf("提交计量必须是接收时的事实：%v", finalizer.input.SolverTurnsStarted)
	}
	if finalizer.input.ChargedTokens == nil || *finalizer.input.ChargedTokens != 700 {
		t.Fatalf("提交令牌数必须是接收时的事实：%v", finalizer.input.ChargedTokens)
	}
	if finalizer.input.ConfigVersion == nil || *finalizer.input.ConfigVersion != "cfg-receipt" {
		t.Fatalf("提交版本必须是接收时的事实：%v", finalizer.input.ConfigVersion)
	}

	if completed == nil || completed.MainResult == nil {
		t.Fatal("成功收尾必须发布 completed")
	}
	if completed.MainResult.Body != receiptBody {
		t.Fatalf("发布正文必须是接收时的事实，实际 %q", completed.MainResult.Body)
	}
	if len(completed.PreEncoded) == 0 {
		t.Fatal("completed 必须携带预编码字节")
	}
	if strings.Contains(string(completed.PreEncoded), "改写后的正文") {
		t.Fatal("预编码字节不得包含改写后的正文")
	}
	if completed.MainResult.CandidateGeneration == nil ||
		*completed.MainResult.CandidateGeneration != 1 {
		t.Fatal("发布的候选代次必须是接收时的事实")
	}
}

// TestAgentRunStreamService_FrozenSnapshotKeepsMissingInformation 断言通用补问
// 的 missing_information **元素**在收尾等待期间被改写也不会串进提交与发布。
func TestAgentRunStreamService_FrozenSnapshotKeepsMissingInformation(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	event, mutable := dualPathClarificationEvent(
		contextRecord.Turn.Run.ID,
		[]string{"接收时第一项", "接收时第二项"},
	)

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return onEvent(event)
		},
	}

	finalizer := &barrierFinalizer{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	var completed *AgentRunStreamEvent
	streamErr := make(chan error, 1)

	go func() {
		streamErr <- service.Stream(
			context.Background(),
			streamServiceUserID,
			contextRecord.Turn.Run.RequestID,
			func(event AgentRunStreamEvent) error {
				if event.Type == AgentRunStreamEventCompleted {
					copied := event
					completed = &copied
				}
				return nil
			},
		)
	}()

	released := false
	releaseOnce := func() {
		if !released {
			released = true
			close(finalizer.release)
		}
	}
	t.Cleanup(releaseOnce)

	select {
	case <-finalizer.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("完成事务必须在有界时间内被调用")
	}

	mutable.MissingInformation[0] = "改写后第一项"
	mutable.MissingInformation[1] = "改写后第二项"
	releaseOnce()

	select {
	case err := <-streamErr:
		if err != nil {
			t.Fatalf("写出一条成功帧不应报错：%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("收尾必须在有界时间内完成")
	}

	if completed == nil || completed.MainResult == nil {
		t.Fatal("合法补问必须发布 completed")
	}
	if len(completed.MainResult.MissingInformation) != 2 ||
		completed.MainResult.MissingInformation[0] != "接收时第一项" ||
		completed.MainResult.MissingInformation[1] != "接收时第二项" {
		t.Fatalf(
			"发布的缺失信息必须是接收时的事实：%v",
			completed.MainResult.MissingInformation,
		)
	}
	if strings.Contains(string(completed.PreEncoded), "改写后第一项") {
		t.Fatal("预编码字节不得包含改写后的缺失信息")
	}
}

// TestAgentRunStreamService_DeterministicRollbackFailsRunRetryably 断言完成事务
// **确定回滚**时运行被置为失败（因此可按规定重试），且不发布 completed。
func TestAgentRunStreamService_DeterministicRollbackFailsRunRetryably(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	const body = "确定回滚时不得发布的正文"

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return onEvent(dualPathCompletedEvent(contextRecord.Turn.Run.ID, body))
		},
	}

	finalizer := &fakeMainRunFinalizer{err: errors.New("definite rollback")}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if err != nil {
		t.Fatalf("确定回滚必须走受控失败收口，而不是把裸错误抛回：%v", err)
	}

	for _, event := range events {
		if event.Type == AgentRunStreamEventCompleted ||
			strings.Contains(event.Content, body) {
			t.Fatal("确定回滚不得发布 completed 或正文")
		}
	}

	if repositoryFake.failCalls != 1 {
		t.Fatalf("确定回滚必须把运行置为失败（可重试）：%+v", repositoryFake)
	}
	if repositoryFake.cancelCalls != 0 {
		t.Fatal("确定回滚不得被写成取消")
	}

	code := ""
	for _, event := range events {
		if event.Type == AgentRunStreamEventError {
			code = event.ErrorCode
		}
	}
	if code != "main_result_persist_failed" {
		t.Fatalf("确定回滚必须用固定可重试失败码收口，实际 %q", code)
	}
}

// TestAgentRunStreamService_CommitOutcomeUnknownAppendsNothing 断言**提交结果
// 未知**时既不追加 Fail、也不追加 Cancel、更不发布 completed，只把未知如实上报。
func TestAgentRunStreamService_CommitOutcomeUnknownAppendsNothing(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return onEvent(dualPathCompletedEvent(contextRecord.Turn.Run.ID, "未知结果正文"))
		},
	}

	finalizer := &fakeMainRunFinalizer{
		err: fmt.Errorf("commit uncertain: %w", repository.ErrAgentRunCommitOutcomeUnknown),
	}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if !errors.Is(err, repository.ErrAgentRunCommitOutcomeUnknown) {
		t.Fatalf("结果未知必须如实上报，实际 %v", err)
	}

	for _, event := range events {
		if event.Type == AgentRunStreamEventCompleted {
			t.Fatal("结果未知不得发布 completed")
		}
	}
	if repositoryFake.failCalls != 0 || repositoryFake.cancelCalls != 0 {
		t.Fatalf("结果未知不得追加任何终态写入：%+v", repositoryFake)
	}
}

// TestAgentRunStreamService_TerminalRaceKeepsWinner 断言完成事务遇到终态竞争
// （CAS 冲突）时尊重真实赢家：不改写、不发布 completed，也不追加取消。
func TestAgentRunStreamService_TerminalRaceKeepsWinner(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return onEvent(dualPathCompletedEvent(contextRecord.Turn.Run.ID, "竞争失败者的正文"))
		},
	}

	finalizer := &fakeMainRunFinalizer{err: repository.ErrAgentRunStateConflict}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if !errors.Is(err, repository.ErrAgentRunStateConflict) {
		t.Fatalf("终态竞争必须如实上报冲突，实际 %v", err)
	}

	for _, event := range events {
		if event.Type == AgentRunStreamEventCompleted {
			t.Fatal("竞争失败者不得发布 completed")
		}
	}
	if repositoryFake.failCalls != 0 || repositoryFake.cancelCalls != 0 {
		t.Fatalf("终态竞争不得覆盖赢家：%+v", repositoryFake)
	}
}

// TestAgentRunStreamService_CompletedSurvivesWriteFailure 断言**提交成功后写出
// 失败**不会改写已经落库的完成结果：不追加 Fail、不追加 Cancel。
func TestAgentRunStreamService_CompletedSurvivesWriteFailure(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return onEvent(dualPathCompletedEvent(contextRecord.Turn.Run.ID, "已落库正文"))
		},
	}

	finalizer := &fakeMainRunFinalizer{}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	writeFailure := errors.New("client write failed")
	_, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			if event.Type == AgentRunStreamEventCompleted {
				return writeFailure
			}
			return nil
		},
	)
	if !errors.Is(err, writeFailure) {
		t.Fatalf("写出失败必须如实上报，实际 %v", err)
	}

	if finalizer.calls != 1 {
		t.Fatalf("完成事务必须已经成功提交一次，实际 %d", finalizer.calls)
	}
	if repositoryFake.failCalls != 0 || repositoryFake.cancelCalls != 0 {
		t.Fatalf("已落库的完成结果不得被写出失败改写：%+v", repositoryFake)
	}
}

// TestAgentRunStreamService_MainResultOverLimitPublishesNoSuccessFact 断言主结果
// 编码后超限时**零成功事实**：不提交、不发布 completed，并用固定码收口。
func TestAgentRunStreamService_MainResultOverLimitPublishesNoSuccessFact(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	oversized := strings.Repeat("x", maxMainResultFrameBytes+1)

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			_ context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			return onEvent(dualPathCompletedEvent(contextRecord.Turn.Run.ID, oversized))
		},
	}

	finalizer := &fakeMainRunFinalizer{}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	events, err := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)
	if err != nil {
		t.Fatalf("超限必须走受控失败收口：%v", err)
	}

	if finalizer.calls != 0 {
		t.Fatalf("超限不得提交任何成功事实，实际调用 %d 次", finalizer.calls)
	}
	for _, event := range events {
		if event.Type == AgentRunStreamEventCompleted || event.MainResult != nil {
			t.Fatal("超限不得发布 completed 或主结果")
		}
	}

	code := ""
	for _, event := range events {
		if event.Type == AgentRunStreamEventError {
			code = event.ErrorCode
		}
	}
	if code != "main_result_too_large" {
		t.Fatalf("超限必须用固定码收口，实际 %q", code)
	}
}

// TestAgentRunStreamService_StepProtocolFailureIsFailedNotCancelled 断言步骤写入
// 的协议失败按**失败**收口，绝不写成用户取消，并用步骤固定码对外报错。
func TestAgentRunStreamService_StepProtocolFailureIsFailedNotCancelled(t *testing.T) {
	cases := []struct {
		name     string
		stepErr  error
		wantCode string
	}{
		{
			name:     "步骤协议非法",
			stepErr:  repository.ErrAgentRunStepInvalid,
			wantCode: "step_protocol_invalid",
		},
		{
			name:     "步骤协议冲突",
			stepErr:  repository.ErrAgentRunStepConflict,
			wantCode: "step_protocol_conflict",
		},
		{
			name:     "步骤运行不存在",
			stepErr:  repository.ErrAgentRunStepRunNotFound,
			wantCode: "step_run_not_found",
		},
		{
			name:     "终态之后追加",
			stepErr:  repository.ErrAgentRunStepTerminal,
			wantCode: "step_after_terminal",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
			contextRecord := newDualPathStreamContext(baseTime)
			repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

			runID := contextRecord.Turn.Run.ID

			// 模型调用次数必须可断言：步骤失败**不得**触发重跑模型。
			modelCalls := 0

			runtimeFake := &agentRunStreamRuntimeFake{
				streamFunc: func(
					_ context.Context,
					request agentruntime.AgentRuntimeRequest,
					onEvent func(agentruntime.AgentRuntimeEvent) error,
				) error {
					modelCalls++

					stepEvent := agentruntime.AgentRuntimeEvent{
						Type:      agentruntime.AgentRuntimeEventStep,
						RequestID: request.RequestID,
						Step: &agentruntime.AgentRuntimeStep{
							Sequence: 1,
							Role:     agentruntime.AgentRunStepRoleSolver,
							Stage:    agentruntime.AgentRunStepStageChecking,
							Status:   agentruntime.AgentRunStepStatusSucceeded,
						},
					}
					if err := onEvent(stepEvent); err != nil {
						return err
					}

					return onEvent(dualPathCompletedEvent(runID, "不该发布"))
				},
			}

			service := newAgentRunStreamServiceWithDependenciesForTest(
				repositoryFake,
				runtimeFake,
				baseTime.Add(time.Second),
				AgentRunStreamDependencies{
					DualPathAdmission: alwaysEnabledAdmission{},
					MainRunFinalizer:  &fakeMainRunFinalizer{},
					StepRepository:    &fakeAgentRunStepWriter{err: testCase.stepErr},
				},
			)

			events, err := streamCollectEvents(
				t,
				service,
				contextRecord.Turn.Run.RequestID,
				nil,
			)
			if err != nil {
				t.Fatalf("步骤确定失败必须走受控收口：%v", err)
			}

			if repositoryFake.cancelCalls != 0 {
				t.Fatalf("步骤协议失败不得写成取消：%+v", repositoryFake)
			}
			if repositoryFake.failCalls != 1 {
				t.Fatalf("步骤协议失败必须把运行置为失败：%+v", repositoryFake)
			}

			// 落库的终态事实：错误码必须是步骤固定码，且带可展示文案。
			if repositoryFake.failInput.ErrorCode != testCase.wantCode {
				t.Fatalf(
					"终态错误码必须是步骤固定码 %q，实际 %q",
					testCase.wantCode,
					repositoryFake.failInput.ErrorCode,
				)
			}
			if repositoryFake.failInput.ErrorMessage == "" {
				t.Fatal("终态必须带安全的展示文案")
			}
			if repositoryFake.failInput.RunID != runID {
				t.Fatal("终态必须写在本运行上")
			}

			// 模型调用次数：步骤失败之后不得重跑模型。
			if modelCalls != 1 {
				t.Fatalf("步骤失败不得重跑模型，实际调用 %d 次", modelCalls)
			}

			code := ""
			errorFrameSeen := false
			for _, event := range events {
				if event.Type == AgentRunStreamEventError {
					code = event.ErrorCode
					errorFrameSeen = true
				}
				if event.Type == AgentRunStreamEventCompleted {
					t.Fatal("步骤失败后不得发布 completed")
				}
			}
			if !errorFrameSeen {
				t.Fatal("步骤失败必须对外发出错误事件")
			}
			if code != testCase.wantCode {
				t.Fatalf("必须透出步骤固定码 %q，实际 %q", testCase.wantCode, code)
			}
		})
	}
}

// TestAgentRunStreamService_TotalDeadlineExhaustedBlocksCommitButRequestAlive
// 断言"外部请求仍然有效、但本次运行的总期限已耗尽"时**不得提交**。
//
// 这是与"外部取消"分开的一类：外部 ctx 完全没有取消，只有运行自己的总期限
// 到期，收尾核验必须仍然挡住提交。
func TestAgentRunStreamService_TotalDeadlineExhaustedBlocksCommitButRequestAlive(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	runID := contextRecord.Turn.Run.ID

	// 运行总期限写成一个已经过期的极短值：Runtime 侧阻塞到期限过期之后才
	// 交回主结果，此时外层请求上下文**始终有效**。
	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			ctx context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}

			return onEvent(dualPathCompletedEvent(runID, "超期正文"))
		},
	}

	finalizer := &fakeMainRunFinalizer{}
	service := newAgentRunStreamServiceWithDependenciesForTest(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		AgentRunStreamDependencies{
			DualPathAdmission: alwaysEnabledAdmission{},
			MainRunFinalizer:  finalizer,
			StepRepository:    &fakeAgentRunStepWriter{},
		},
	)
	service.runtimeConfig.MainTotalTimeout = 10 * time.Millisecond

	events, _ := streamCollectEvents(
		t,
		service,
		contextRecord.Turn.Run.RequestID,
		nil,
	)

	if finalizer.calls != 0 {
		t.Fatalf("运行总期限已耗尽时不得提交成功事实，实际调用 %d 次", finalizer.calls)
	}
	for _, event := range events {
		if event.Type == AgentRunStreamEventCompleted {
			t.Fatal("运行总期限已耗尽时不得发布 completed")
		}
	}
	if repositoryFake.cancelCalls != 1 {
		t.Fatalf("超期必须按取消收口：%+v", repositoryFake)
	}
}

// TestAgentRunStreamService_ExternalCancelBlocksCommit 是上一条的对照：
// **外部请求**取消（运行总期限尚未到期）同样必须在提交之前被挡住。
func TestAgentRunStreamService_ExternalCancelBlocksCommit(t *testing.T) {
	baseTime := time.Date(2026, 9, 10, 9, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	contextRecord := newDualPathStreamContext(baseTime)
	repositoryFake := newAgentRunStreamRepositoryFake(contextRecord)

	runID := contextRecord.Turn.Run.ID

	requestCtx, cancelRequest := context.WithCancel(context.Background())

	runtimeFake := &agentRunStreamRuntimeFake{
		streamFunc: func(
			ctx context.Context,
			_ agentruntime.AgentRuntimeRequest,
			onEvent func(agentruntime.AgentRuntimeEvent) error,
		) error {
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}

			return onEvent(dualPathCompletedEvent(runID, "被取消的正文"))
		},
	}

	finalizer := &fakeMainRunFinalizer{}
	service := dualPathTestService(
		repositoryFake,
		runtimeFake,
		baseTime.Add(time.Second),
		finalizer,
	)

	go func() {
		time.Sleep(10 * time.Millisecond)
		cancelRequest()
	}()

	var events []AgentRunStreamEvent
	_ = service.Stream(
		requestCtx,
		streamServiceUserID,
		contextRecord.Turn.Run.RequestID,
		func(event AgentRunStreamEvent) error {
			events = append(events, event)
			return nil
		},
	)

	if finalizer.calls != 0 {
		t.Fatalf("外部取消后不得提交成功事实，实际调用 %d 次", finalizer.calls)
	}
	for _, event := range events {
		if event.Type == AgentRunStreamEventCompleted {
			t.Fatal("外部取消后不得发布 completed")
		}
	}
	if repositoryFake.cancelCalls != 1 {
		t.Fatalf("外部取消必须按取消收口：%+v", repositoryFake)
	}
}
