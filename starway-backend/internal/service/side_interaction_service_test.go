package service

import (
	"context" // 提供旁路业务测试请求的上下文。
	"errors"  // 判断业务层是否返回预期错误。
	"reflect" // 比较清理后的仓储输入和分页结果。
	"strings" // 构造问题长度边界测试数据。
	"testing" // 提供 Go 测试框架。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 断言删除旁路线程后清理对应缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户和旁路返回模型。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 断言 AI 准入与降级错误。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 复用旁路仓储输入、结果和错误。
)

var (
	_ SideInteractionUserReader = (*sideServiceFakeUserReader)(nil)
	_ SideInteractionRepository = (*sideServiceFakeRepository)(nil)
)

const (
	sideServiceUserID = "11111111-1111-1111-1111-111111111111"

	sideServiceConversationID = "22222222-2222-2222-2222-222222222222"

	sideServiceAnchorID = "33333333-3333-3333-3333-333333333333"

	sideServiceThreadID = "44444444-4444-4444-4444-444444444444"

	sideServiceInteractionID = "55555555-5555-5555-5555-555555555555"
)

type sideServiceFakeUserReader struct {
	user *model.User

	err error

	called bool
}

func (f *sideServiceFakeUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	f.called = true
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}

// sideRuntimeContextLookup 表示一次按编号查询旁路运行上下文的预置结果。
type sideRuntimeContextLookup struct {
	context *repository.SideInteractionRuntimeContext

	err error
}

type sideServiceFakeRepository struct {
	createdThread *model.SideThread

	created bool

	createdInteraction *repository.CreatedSideInteraction

	threadPage *repository.SideThreadListPage

	interactionPage *repository.SideInteractionListPage

	interaction *repository.SideInteractionRun

	retried *repository.SideInteractionRun

	createErr error

	threadErr error

	listThreadErr error

	deleteErr error

	createInteractionErr error

	getInteractionErr error

	listInteractionErr error

	retryErr error

	receivedUserID string

	receivedConversationID string

	receivedAnchorID string

	receivedThreadID string

	receivedInteractionID string

	receivedReviewSessionID string

	receivedReviewItemID string

	receivedCreateInput repository.CreateSideInteractionInput

	receivedRetryInput repository.RetrySideInteractionInput

	receivedLimit int

	receivedOffset int

	// runtimeContextsByRequestID 预置按编号查询运行上下文的结果，
	// 未预置表示该编号在旁路运行里不存在。
	runtimeContextsByRequestID map[string]sideRuntimeContextLookup

	// steps 记录调用轨迹，用来断言准入发生在写库之前。
	steps *[]string
}

// record 追加一次调用轨迹。
func (f *sideServiceFakeRepository) record(step string) {
	if f.steps == nil {
		return
	}

	*f.steps = append(*f.steps, step)
}

func (f *sideServiceFakeRepository) CreateOrGetThread(
	ctx context.Context,
	userID string,
	conversationID string,
	anchorMessageID string,
) (*model.SideThread, bool, error) {
	f.receivedUserID = userID
	f.receivedConversationID = conversationID
	f.receivedAnchorID = anchorMessageID
	if f.createErr != nil {
		return nil, false, f.createErr
	}
	return f.createdThread, f.created, nil
}

func (f *sideServiceFakeRepository) CreateOrGetReviewThread(
	ctx context.Context,
	userID string,
	sessionID string,
	itemID string,
) (*model.SideThread, bool, error) {
	f.receivedUserID = userID
	f.receivedReviewSessionID = sessionID
	f.receivedReviewItemID = itemID
	if f.createErr != nil {
		return nil, false, f.createErr
	}
	return f.createdThread, f.created, nil
}

func (f *sideServiceFakeRepository) GetThread(
	ctx context.Context,
	userID string,
	threadID string,
) (*model.SideThread, error) {
	f.record("thread:" + threadID)

	f.receivedUserID = userID
	f.receivedThreadID = threadID
	if f.threadErr != nil {
		return nil, f.threadErr
	}
	return f.createdThread, nil
}

func (f *sideServiceFakeRepository) GetRuntimeContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*repository.SideInteractionRuntimeContext, error) {
	f.record("run:" + requestID)

	f.receivedUserID = userID

	if lookup, ok := f.runtimeContextsByRequestID[requestID]; ok {
		return lookup.context, lookup.err
	}

	return nil, repository.ErrAgentRunNotFound
}

func (f *sideServiceFakeRepository) ListThreads(
	ctx context.Context,
	userID string,
	conversationID string,
	limit int,
	offset int,
) (*repository.SideThreadListPage, error) {
	f.receivedUserID = userID
	f.receivedConversationID = conversationID
	f.receivedLimit = limit
	f.receivedOffset = offset
	if f.listThreadErr != nil {
		return nil, f.listThreadErr
	}
	return f.threadPage, nil
}

func (f *sideServiceFakeRepository) SoftDeleteThread(
	ctx context.Context,
	userID string,
	threadID string,
	expectedVersion int,
) (*model.SideThread, error) {
	f.receivedUserID = userID
	f.receivedThreadID = threadID
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	return f.createdThread, nil
}

func (f *sideServiceFakeRepository) CreateInteraction(
	ctx context.Context,
	input repository.CreateSideInteractionInput,
) (*repository.CreatedSideInteraction, error) {
	f.record("create")

	f.receivedCreateInput = input
	if f.createInteractionErr != nil {
		return nil, f.createInteractionErr
	}
	return f.createdInteraction, nil
}

func (f *sideServiceFakeRepository) GetInteraction(
	ctx context.Context,
	userID string,
	interactionID string,
) (*repository.SideInteractionRun, error) {
	f.receivedUserID = userID
	f.receivedInteractionID = interactionID
	if f.getInteractionErr != nil {
		return nil, f.getInteractionErr
	}
	return f.interaction, nil
}

func (f *sideServiceFakeRepository) ListInteractions(
	ctx context.Context,
	userID string,
	threadID string,
	limit int,
	offset int,
) (*repository.SideInteractionListPage, error) {
	f.receivedUserID = userID
	f.receivedThreadID = threadID
	f.receivedLimit = limit
	f.receivedOffset = offset
	if f.listInteractionErr != nil {
		return nil, f.listInteractionErr
	}
	return f.interactionPage, nil
}

func (f *sideServiceFakeRepository) RetrySideInteraction(
	ctx context.Context,
	input repository.RetrySideInteractionInput,
) (*repository.SideInteractionRun, error) {
	f.record("retry")

	f.receivedRetryInput = input
	if f.retryErr != nil {
		return nil, f.retryErr
	}
	return f.retried, nil
}

func newSideInteractionServiceFixture() (*SideInteractionService, *sideServiceFakeUserReader, *sideServiceFakeRepository) {
	users := &sideServiceFakeUserReader{
		user: &model.User{
			ID:     sideServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
	repositoryFake := &sideServiceFakeRepository{
		// parent-request 是历史用例里那条存在且属于当前用户的父运行：主动
		// 重试先校验父运行归属，再进入幂等预检与准入。
		runtimeContextsByRequestID: map[string]sideRuntimeContextLookup{
			"parent-request": {
				context: &repository.SideInteractionRuntimeContext{},
			},
		},

		createdThread: &model.SideThread{
			ID:              sideServiceThreadID,
			ConversationID:  sideServiceConversationID,
			AnchorMessageID: sideServiceAnchorID,
			Version:         1,
		},
		created: true,
		createdInteraction: &repository.CreatedSideInteraction{
			Thread: model.SideThread{
				ID:             sideServiceThreadID,
				ConversationID: sideServiceConversationID,
			},
			Interaction: model.SideInteraction{
				ID:           sideServiceInteractionID,
				SideThreadID: sideServiceThreadID,
			},
			Run: model.AgentRun{
				RequestID: "side-request",
				Mode:      model.AgentRunModeSide,
			},
		},
		threadPage: &repository.SideThreadListPage{
			Items: []model.SideThread{{ID: sideServiceThreadID}},
			Total: 3,
		},
		interactionPage: &repository.SideInteractionListPage{
			Items: []repository.SideInteractionRun{{
				Interaction: model.SideInteraction{ID: sideServiceInteractionID},
			}},
			Total: 2,
		},
		interaction: &repository.SideInteractionRun{
			Interaction: model.SideInteraction{ID: sideServiceInteractionID},
		},
		retried: &repository.SideInteractionRun{
			Interaction: model.SideInteraction{
				ID:           sideServiceInteractionID,
				SideThreadID: sideServiceThreadID,
			},
			LatestRun: &model.AgentRun{
				ConversationID: sideServiceConversationID,
			},
		},
	}
	sideService, err := NewSideInteractionService(
		users,
		repositoryFake,
		&fakeAIServiceAdmission{},
	)
	if err != nil {
		panic("创建测试旁路服务失败：" + err.Error())
	}

	return sideService, users, repositoryFake
}

func TestSideInteractionService_CreateThread_NormalizesAndDelegates(t *testing.T) {
	service, users, repositoryFake := newSideInteractionServiceFixture()
	thread, created, err := service.CreateThread(context.Background(), sideServiceUserID, CreateSideThreadInput{
		ConversationID:  sideServiceConversationID,
		AnchorMessageID: sideServiceAnchorID,
	})
	if err != nil || thread != repositoryFake.createdThread || !created {
		t.Fatalf("创建旁路线程结果不正确：%v %+v", err, thread)
	}
	if !users.called || repositoryFake.receivedUserID != sideServiceUserID ||
		repositoryFake.receivedConversationID != sideServiceConversationID ||
		repositoryFake.receivedAnchorID != sideServiceAnchorID {
		t.Fatal("创建旁路线程没有使用规范化的当前用户、会话和锚点")
	}
}

func TestSideInteractionService_CreateReviewThread_ValidatesAndDelegates(t *testing.T) {
	service, users, repositoryFake := newSideInteractionServiceFixture()

	thread, created, err := service.CreateReviewThread(
		context.Background(),
		sideServiceUserID,
		CreateReviewSideThreadInput{
			SessionID: sideServiceConversationID,
			ItemID:    sideServiceAnchorID,
		},
	)
	if err != nil || thread != repositoryFake.createdThread || !created {
		t.Fatalf("创建复习追问线程结果不正确：%v %+v %v", err, thread, created)
	}
	if !users.called ||
		repositoryFake.receivedUserID != sideServiceUserID ||
		repositoryFake.receivedReviewSessionID != sideServiceConversationID ||
		repositoryFake.receivedReviewItemID != sideServiceAnchorID {
		t.Fatalf(
			"复习追问没有把复习会话与题目交给仓储：%+v",
			repositoryFake,
		)
	}

	// 受控入口不接受客户端指定锚点：仓储永远按题目解析公开反馈。
	if repositoryFake.receivedAnchorID != "" ||
		repositoryFake.receivedConversationID != "" {
		t.Fatalf(
			"复习追问不应走普通锚点通道：%+v",
			repositoryFake,
		)
	}
}

func TestSideInteractionService_CreateReviewThread_Guards(t *testing.T) {
	tests := []struct {
		name string

		input CreateReviewSideThreadInput

		want error
	}{
		{
			name:  "复习会话编号非法",
			input: CreateReviewSideThreadInput{SessionID: "invalid", ItemID: sideServiceAnchorID},
			want:  ErrInvalidReviewSessionID,
		},
		{
			name:  "复习题目编号非法",
			input: CreateReviewSideThreadInput{SessionID: sideServiceConversationID, ItemID: "invalid"},
			want:  ErrInvalidReviewItemID,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, users, repositoryFake := newSideInteractionServiceFixture()
			thread, created, err := service.CreateReviewThread(
				context.Background(),
				sideServiceUserID,
				test.input,
			)
			if !errors.Is(err, test.want) || thread != nil || created {
				t.Fatalf("预期错误 %v，实际为 %v %+v %v", test.want, err, thread, created)
			}
			if users.called || repositoryFake.receivedReviewSessionID != "" ||
				repositoryFake.receivedReviewItemID != "" {
				t.Fatal("编号校验失败时不应访问用户或写入仓储")
			}
		})
	}
}

func TestSideInteractionService_CreateReviewThread_RejectsDisabledAndForbiddenUsers(t *testing.T) {
	for _, test := range []struct {
		name   string
		status string
		role   string
		want   error
	}{
		{name: "停用用户", status: model.UserStatusDisabled, role: model.UserRoleStudent, want: ErrUserDisabled},
		{name: "管理员", status: model.UserStatusActive, role: model.UserRoleAdmin, want: ErrSideInteractionForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, users, repositoryFake := newSideInteractionServiceFixture()
			users.user.Status = test.status
			users.user.Role = test.role
			thread, created, err := service.CreateReviewThread(
				context.Background(),
				sideServiceUserID,
				CreateReviewSideThreadInput{
					SessionID: sideServiceConversationID,
					ItemID:    sideServiceAnchorID,
				},
			)
			if !errors.Is(err, test.want) || thread != nil || created ||
				repositoryFake.receivedReviewSessionID != "" {
				t.Fatalf("复习追问用户权限校验错误：%v %+v %v", err, thread, created)
			}
		})
	}
}

func TestSideInteractionService_CreateInteraction_NormalizesInput(t *testing.T) {
	service, _, repositoryFake := newSideInteractionServiceFixture()
	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
	service.contextCache = cacheSpy
	result, err := service.CreateInteraction(context.Background(), sideServiceUserID, sideServiceThreadID, CreateSideInteractionInput{
		RequestID: "  side-request  ",
		Content:   "  解释这个公式。  ",
	})
	if err != nil || result != repositoryFake.createdInteraction {
		t.Fatalf("创建旁路轮次结果不正确：%v %+v", err, result)
	}
	want := repository.CreateSideInteractionInput{
		UserID:           sideServiceUserID,
		SideThreadID:     sideServiceThreadID,
		RequestID:        "side-request",
		QuestionContent:  "解释这个公式。",
		MemorySearchMode: model.AgentRunMemorySearchModeAuto,
	}
	if !reflect.DeepEqual(repositoryFake.receivedCreateInput, want) {
		t.Fatalf("旁路输入没有正确清理：%+v", repositoryFake.receivedCreateInput)
	}
	if len(cacheSpy.scopes) != 0 {
		t.Fatalf("新旁路轮次会递增线程版本，不应删除旧版本近期缓存：%+v", cacheSpy.scopes)
	}
}

func TestSideInteractionService_CreateInteraction_ValidatesMemorySearchMode(t *testing.T) {
	service, users, repositoryFake := newSideInteractionServiceFixture()

	_, err := service.CreateInteraction(
		context.Background(),
		sideServiceUserID,
		sideServiceThreadID,
		CreateSideInteractionInput{
			RequestID:        "side-request",
			Content:          "解释这个公式",
			MemorySearchMode: "invalid",
		},
	)
	if !errors.Is(err, ErrInvalidMemorySearchMode) {
		t.Fatalf("非法记忆检索模式应返回专用错误：%v", err)
	}
	if users.called || repositoryFake.receivedCreateInput.RequestID != "" {
		t.Fatal("记忆检索模式校验失败时不应访问用户或写入仓储")
	}

	_, err = service.CreateInteraction(
		context.Background(),
		sideServiceUserID,
		sideServiceThreadID,
		CreateSideInteractionInput{
			RequestID:        "side-request-off",
			Content:          "解释这个公式",
			MemorySearchMode: model.AgentRunMemorySearchModeOff,
		},
	)
	if err != nil {
		t.Fatalf("旁路请求应接受 off 记忆检索模式：%v", err)
	}
	if repositoryFake.receivedCreateInput.MemorySearchMode != model.AgentRunMemorySearchModeOff {
		t.Fatalf("旁路请求未将 off 模式传递给仓储：%+v", repositoryFake.receivedCreateInput)
	}
}

func TestSideInteractionService_RetryInteraction_InvalidatesThreadCache(t *testing.T) {
	service, _, repositoryFake := newSideInteractionServiceFixture()
	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
	service.contextCache = cacheSpy

	result, err := service.RetryInteraction(
		context.Background(),
		sideServiceUserID,
		" parent-request ",
		RetrySideInteractionInput{RequestID: " retry-request "},
	)
	if err != nil || result != repositoryFake.retried {
		t.Fatalf("旁路重试结果不正确：result=%+v err=%v", result, err)
	}
	if repositoryFake.receivedRetryInput.ParentRequestID != "parent-request" ||
		repositoryFake.receivedRetryInput.RequestID != "retry-request" ||
		repositoryFake.receivedRetryInput.MemorySearchMode != "" {
		t.Fatalf("旁路重试参数未规范化：%+v", repositoryFake.receivedRetryInput)
	}
	if len(cacheSpy.scopes) != 0 {
		t.Fatalf("旁路重试不改变已完成历史，不应删除缓存：%+v", cacheSpy.scopes)
	}
}

func TestSideInteractionService_RetryInteractionAllowsExplicitMemorySearchMode(t *testing.T) {
	service, _, repositoryFake := newSideInteractionServiceFixture()
	_, err := service.RetryInteraction(
		context.Background(),
		sideServiceUserID,
		"parent-request",
		RetrySideInteractionInput{
			RequestID:        "retry-request",
			MemorySearchMode: model.AgentRunMemorySearchModeForce,
		},
	)
	if err != nil {
		t.Fatalf("旁路重试应允许显式覆盖记忆检索模式：%v", err)
	}
	if repositoryFake.receivedRetryInput.MemorySearchMode != model.AgentRunMemorySearchModeForce {
		t.Fatalf("旁路重试记忆模式没有传给仓储：%+v", repositoryFake.receivedRetryInput)
	}
}

func TestSideInteractionService_DeleteThread_InvalidatesThreadCache(t *testing.T) {
	service, _, repositoryFake := newSideInteractionServiceFixture()
	cacheSpy := &contextCacheSpy{}
	service.contextCache = cacheSpy

	thread, err := service.DeleteThread(
		context.Background(),
		sideServiceUserID,
		sideServiceThreadID,
		1,
	)
	if err != nil || thread != repositoryFake.createdThread {
		t.Fatalf("删除旁路线程失败：thread=%+v err=%v", thread, err)
	}
	if len(cacheSpy.scopes) != 2 ||
		cacheSpy.scopes[0].Kind != cache.ContextCacheKindSideOverview ||
		cacheSpy.scopes[1].Kind != cache.ContextCacheKindSideRecent ||
		cacheSpy.scopes[0].UserID != sideServiceUserID ||
		cacheSpy.scopes[0].ConversationID != sideServiceConversationID ||
		cacheSpy.scopes[0].SideThreadID != sideServiceThreadID {
		t.Fatalf("删除后应清理旁路线程的摘要和近期缓存：%+v", cacheSpy.scopes)
	}
}

func TestSideInteractionService_Guards(t *testing.T) {
	tests := []struct {
		name string
		call func(*SideInteractionService) error
		want error
	}{
		{
			name: "会话编号非法",
			call: func(service *SideInteractionService) error {
				_, _, err := service.CreateThread(context.Background(), sideServiceUserID, CreateSideThreadInput{ConversationID: "invalid", AnchorMessageID: sideServiceAnchorID})
				return err
			},
			want: ErrInvalidSideConversationID,
		},
		{
			name: "锚点编号非法",
			call: func(service *SideInteractionService) error {
				_, _, err := service.CreateThread(context.Background(), sideServiceUserID, CreateSideThreadInput{ConversationID: sideServiceConversationID, AnchorMessageID: "invalid"})
				return err
			},
			want: ErrInvalidSideAnchorMessageID,
		},
		{
			name: "问题为空",
			call: func(service *SideInteractionService) error {
				_, err := service.CreateInteraction(context.Background(), sideServiceUserID, sideServiceThreadID, CreateSideInteractionInput{RequestID: "request", Content: "  "})
				return err
			},
			want: ErrInvalidSideQuestion,
		},
		{
			name: "问题过长",
			call: func(service *SideInteractionService) error {
				_, err := service.CreateInteraction(context.Background(), sideServiceUserID, sideServiceThreadID, CreateSideInteractionInput{RequestID: "request", Content: strings.Repeat("问", MaxSideQuestionLength+1)})
				return err
			},
			want: ErrInvalidSideQuestion,
		},
		{
			name: "分页非法",
			call: func(service *SideInteractionService) error {
				_, err := service.ListThreads(context.Background(), sideServiceUserID, sideServiceConversationID, MaxSideListLimit+1, 0)
				return err
			},
			want: ErrInvalidSidePagination,
		},
		{
			name: "版本非法",
			call: func(service *SideInteractionService) error {
				_, err := service.DeleteThread(context.Background(), sideServiceUserID, sideServiceThreadID, 0)
				return err
			},
			want: ErrInvalidSideThreadVersion,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _, repositoryFake := newSideInteractionServiceFixture()
			if err := test.call(service); !errors.Is(err, test.want) {
				t.Fatalf("预期错误 %v，实际为 %v", test.want, err)
			}
			if repositoryFake.receivedCreateInput.RequestID != "" || repositoryFake.receivedThreadID != "" {
				t.Fatal("输入校验失败时不应访问旁路写入仓储")
			}
		})
	}
}

func TestSideInteractionService_DisabledAndForbiddenUsers(t *testing.T) {
	for _, test := range []struct {
		name   string
		status string
		role   string
		want   error
	}{
		{name: "停用用户", status: model.UserStatusDisabled, role: model.UserRoleStudent, want: ErrUserDisabled},
		{name: "管理员", status: model.UserStatusActive, role: model.UserRoleAdmin, want: ErrSideInteractionForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, users, repositoryFake := newSideInteractionServiceFixture()
			users.user.Status = test.status
			users.user.Role = test.role
			result, err := service.GetThread(context.Background(), sideServiceUserID, sideServiceThreadID)
			if !errors.Is(err, test.want) || result != nil || repositoryFake.receivedThreadID != "" {
				t.Fatalf("用户权限校验错误：%v %+v", err, result)
			}
		})
	}
}

func TestSideInteractionService_ListAndRetry(t *testing.T) {
	service, _, repositoryFake := newSideInteractionServiceFixture()
	threadPage, err := service.ListThreads(context.Background(), sideServiceUserID, sideServiceConversationID, 0, 1)
	if err != nil || threadPage.Limit != DefaultSideThreadListLimit || threadPage.Offset != 1 || !threadPage.HasMore {
		t.Fatalf("线程分页结果不正确：%v %+v", err, threadPage)
	}
	interactionPage, err := service.ListInteractions(context.Background(), sideServiceUserID, sideServiceThreadID, 0, 0)
	if err != nil || interactionPage.Limit != DefaultSideInteractionListLimit || !interactionPage.HasMore {
		t.Fatalf("轮次分页结果不正确：%v %+v", err, interactionPage)
	}
	result, err := service.RetryInteraction(context.Background(), sideServiceUserID, "  parent-request  ", RetrySideInteractionInput{RequestID: "  retry-request  "})
	if err != nil || result != repositoryFake.retried {
		t.Fatalf("旁路重试结果不正确：%v %+v", err, result)
	}
	want := repository.RetrySideInteractionInput{UserID: sideServiceUserID, ParentRequestID: "parent-request", RequestID: "retry-request"}
	if !reflect.DeepEqual(repositoryFake.receivedRetryInput, want) {
		t.Fatalf("旁路重试参数没有清理：%+v", repositoryFake.receivedRetryInput)
	}
}

// sideServiceRateLimitParentRequestID 是旁路主动重试用例的父运行编号。
const sideServiceRateLimitParentRequestID = "side-rate-limit-parent"

// sideServiceRateLimitRequestID 是旁路准入用例的新请求编号。
const sideServiceRateLimitRequestID = "side-rate-limit-request"

// sideServiceRateLimitUser 构造可用学生，供旁路准入用例使用。
func sideServiceRateLimitUser() *sideServiceFakeUserReader {
	return &sideServiceFakeUserReader{
		user: &model.User{
			ID:     sideServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
}

// TestSideInteractionService_CreateInteractionRateLimit 确认新旁路提问的固定顺序：
// 校验父线程归属 -> 用户作用域幂等预检 -> 必要时一次 AI 准入 -> 原有创建事务。
func TestSideInteractionService_CreateInteractionRateLimit(t *testing.T) {
	testCases := []struct {
		name string

		threadErr error

		admissionErr error

		runtimeContexts map[string]sideRuntimeContextLookup

		expectedAdmissionCalls int

		expectedCreateCalled bool

		expectedSteps []string

		expectedErr error
	}{
		{
			name: "新编号先校验父线程再准入再创建",

			expectedAdmissionCalls: 1,

			expectedCreateCalled: true,

			expectedSteps: []string{
				"thread:" + sideServiceThreadID,
				"run:" + sideServiceRateLimitRequestID,
				"admit",
				"create",
			},
		},
		{
			name: "父线程不可见时不扣额度也不创建",

			threadErr: repository.ErrSideThreadNotFound,

			expectedSteps: []string{
				"thread:" + sideServiceThreadID,
			},

			expectedErr: repository.ErrSideThreadNotFound,
		},
		{
			name: "额度耗尽不创建轮次",

			admissionErr: ratelimit.NewRateLimitedError(30),

			expectedAdmissionCalls: 1,

			expectedSteps: []string{
				"thread:" + sideServiceThreadID,
				"run:" + sideServiceRateLimitRequestID,
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimited,
		},
		{
			name: "限流不可用不创建轮次",

			admissionErr: ratelimit.ErrRateLimitUnavailable,

			expectedAdmissionCalls: 1,

			expectedSteps: []string{
				"thread:" + sideServiceThreadID,
				"run:" + sideServiceRateLimitRequestID,
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimitUnavailable,
		},
		{
			name: "同编号重放跳过准入",

			runtimeContexts: map[string]sideRuntimeContextLookup{
				sideServiceRateLimitRequestID: {
					context: &repository.SideInteractionRuntimeContext{},
				},
			},

			expectedCreateCalled: true,

			expectedSteps: []string{
				"thread:" + sideServiceThreadID,
				"run:" + sideServiceRateLimitRequestID,
				"create",
			},
		},
		{
			name: "预检失败不扣额度也不写库",

			runtimeContexts: map[string]sideRuntimeContextLookup{
				sideServiceRateLimitRequestID: {err: errAIServicePrecheck},
			},

			expectedSteps: []string{
				"thread:" + sideServiceThreadID,
				"run:" + sideServiceRateLimitRequestID,
			},

			expectedErr: errAIServicePrecheck,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			steps := make([]string, 0)
			repositoryFake := &sideServiceFakeRepository{
				createdThread: &model.SideThread{
					ID:              sideServiceThreadID,
					ConversationID:  sideServiceConversationID,
					AnchorMessageID: sideServiceAnchorID,
				},

				createdInteraction: &repository.CreatedSideInteraction{
					Thread: model.SideThread{ID: sideServiceThreadID},

					Interaction: model.SideInteraction{ID: sideServiceInteractionID},
				},

				threadErr: testCase.threadErr,

				runtimeContextsByRequestID: testCase.runtimeContexts,

				steps: &steps,
			}
			admission := &fakeAIServiceAdmission{
				err: testCase.admissionErr,

				steps: &steps,
			}

			sideService, err := NewSideInteractionService(
				sideServiceRateLimitUser(),
				repositoryFake,
				admission,
			)
			if err != nil {
				t.Fatal(err)
			}

			result, err := sideService.CreateInteraction(
				context.Background(),
				sideServiceUserID,
				sideServiceThreadID,
				CreateSideInteractionInput{
					RequestID: sideServiceRateLimitRequestID,
					Content:   "请解释旁路准入顺序。",
				},
			)

			if testCase.expectedErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if result == nil {
					t.Fatal("准入放行后必须返回创建的轮次")
				}
			} else if !errors.Is(err, testCase.expectedErr) {
				t.Fatalf("错误 = %v，期望 %v", err, testCase.expectedErr)
			}

			if admission.calls != testCase.expectedAdmissionCalls {
				t.Fatalf(
					"准入调用 = %d 次，期望 %d 次",
					admission.calls,
					testCase.expectedAdmissionCalls,
				)
			}
			if admission.calls > 0 && admission.receivedUserID != sideServiceUserID {
				t.Fatalf("准入使用的用户 = %q", admission.receivedUserID)
			}
			createCalled := repositoryFake.receivedCreateInput.RequestID != ""
			if createCalled != testCase.expectedCreateCalled {
				t.Fatalf(
					"创建轮次 = %v，期望 %v",
					createCalled,
					testCase.expectedCreateCalled,
				)
			}
			if !reflect.DeepEqual(steps, testCase.expectedSteps) {
				t.Fatalf("调用顺序 = %v，期望 %v", steps, testCase.expectedSteps)
			}
		})
	}
}

// TestSideInteractionService_RetryInteractionRateLimit 确认旁路主动重试先校验父运行
// 归属，再做幂等预检与准入，最后才进入原有重试事务。
func TestSideInteractionService_RetryInteractionRateLimit(t *testing.T) {
	parentContext := sideRuntimeContextLookup{
		context: &repository.SideInteractionRuntimeContext{},
	}

	testCases := []struct {
		name string

		admissionErr error

		runtimeContexts map[string]sideRuntimeContextLookup

		expectedAdmissionCalls int

		expectedRetryCalled bool

		expectedSteps []string

		expectedErr error
	}{
		{
			name: "父运行可见先准入再重试",

			runtimeContexts: map[string]sideRuntimeContextLookup{
				sideServiceRateLimitParentRequestID: parentContext,
			},

			expectedAdmissionCalls: 1,

			expectedRetryCalled: true,

			expectedSteps: []string{
				"run:" + sideServiceRateLimitParentRequestID,
				"run:" + sideServiceRateLimitRequestID,
				"admit",
				"retry",
			},
		},
		{
			name: "父运行不可见时不扣额度也不重试",

			expectedSteps: []string{
				"run:" + sideServiceRateLimitParentRequestID,
			},

			expectedErr: repository.ErrAgentRunNotFound,
		},
		{
			name: "额度耗尽不重试",

			admissionErr: ratelimit.NewRateLimitedError(30),

			runtimeContexts: map[string]sideRuntimeContextLookup{
				sideServiceRateLimitParentRequestID: parentContext,
			},

			expectedAdmissionCalls: 1,

			expectedSteps: []string{
				"run:" + sideServiceRateLimitParentRequestID,
				"run:" + sideServiceRateLimitRequestID,
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimited,
		},
		{
			name: "同编号重放跳过准入",

			runtimeContexts: map[string]sideRuntimeContextLookup{
				sideServiceRateLimitParentRequestID: parentContext,

				sideServiceRateLimitRequestID: parentContext,
			},

			expectedRetryCalled: true,

			expectedSteps: []string{
				"run:" + sideServiceRateLimitParentRequestID,
				"run:" + sideServiceRateLimitRequestID,
				"retry",
			},
		},
		{
			name: "预检失败不扣额度也不重试",

			runtimeContexts: map[string]sideRuntimeContextLookup{
				sideServiceRateLimitParentRequestID: parentContext,

				sideServiceRateLimitRequestID: {err: errAIServicePrecheck},
			},

			expectedSteps: []string{
				"run:" + sideServiceRateLimitParentRequestID,
				"run:" + sideServiceRateLimitRequestID,
			},

			expectedErr: errAIServicePrecheck,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			steps := make([]string, 0)
			repositoryFake := &sideServiceFakeRepository{
				retried: &repository.SideInteractionRun{
					Interaction: model.SideInteraction{
						ID:           sideServiceInteractionID,
						SideThreadID: sideServiceThreadID,
					},

					LatestRun: &model.AgentRun{
						ConversationID: sideServiceConversationID,
					},
				},

				runtimeContextsByRequestID: testCase.runtimeContexts,

				steps: &steps,
			}
			admission := &fakeAIServiceAdmission{
				err: testCase.admissionErr,

				steps: &steps,
			}

			sideService, err := NewSideInteractionService(
				sideServiceRateLimitUser(),
				repositoryFake,
				admission,
			)
			if err != nil {
				t.Fatal(err)
			}

			result, err := sideService.RetryInteraction(
				context.Background(),
				sideServiceUserID,
				sideServiceRateLimitParentRequestID,
				RetrySideInteractionInput{RequestID: sideServiceRateLimitRequestID},
			)

			if testCase.expectedErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if result == nil {
					t.Fatal("准入放行后必须返回重试轮次")
				}
			} else if !errors.Is(err, testCase.expectedErr) {
				t.Fatalf("错误 = %v，期望 %v", err, testCase.expectedErr)
			}

			if admission.calls != testCase.expectedAdmissionCalls {
				t.Fatalf(
					"准入调用 = %d 次，期望 %d 次",
					admission.calls,
					testCase.expectedAdmissionCalls,
				)
			}
			retryCalled := repositoryFake.receivedRetryInput.RequestID != ""
			if retryCalled != testCase.expectedRetryCalled {
				t.Fatalf(
					"重试轮次 = %v，期望 %v",
					retryCalled,
					testCase.expectedRetryCalled,
				)
			}
			if !reflect.DeepEqual(steps, testCase.expectedSteps) {
				t.Fatalf("调用顺序 = %v，期望 %v", steps, testCase.expectedSteps)
			}
		})
	}
}

// TestSideInteractionService_RateLimitAdmissionRequired 确认生产构造入口拒绝缺少
// 准入依赖：不允许"没传就静默跳过限流"。
func TestSideInteractionService_RateLimitAdmissionRequired(t *testing.T) {
	sideService, err := NewSideInteractionService(
		sideServiceRateLimitUser(),
		&sideServiceFakeRepository{},
		nil,
	)
	if !errors.Is(err, ErrSideInteractionAdmissionRequired) {
		t.Fatalf("错误 = %v，期望 %v", err, ErrSideInteractionAdmissionRequired)
	}
	if sideService != nil {
		t.Fatal("缺少准入依赖时不得返回服务实例")
	}
}

// TestSideInteractionService_RateLimitNotAppliedToReadEntries 确认不计额度的入口
// （创建线程、读取线程与轮次）不触碰 AI 准入。
func TestSideInteractionService_RateLimitNotAppliedToReadEntries(t *testing.T) {
	steps := make([]string, 0)
	admission := &fakeAIServiceAdmission{steps: &steps}
	repositoryFake := &sideServiceFakeRepository{
		createdThread: &model.SideThread{ID: sideServiceThreadID},

		threadPage: &repository.SideThreadListPage{
			Items: []model.SideThread{{ID: sideServiceThreadID}},

			Total: 1,
		},

		interaction: &repository.SideInteractionRun{
			Interaction: model.SideInteraction{ID: sideServiceInteractionID},
		},

		interactionPage: &repository.SideInteractionListPage{
			Items: []repository.SideInteractionRun{{
				Interaction: model.SideInteraction{ID: sideServiceInteractionID},
			}},

			Total: 1,
		},

		steps: &steps,
	}

	sideService, err := NewSideInteractionService(
		sideServiceRateLimitUser(),
		repositoryFake,
		admission,
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := sideService.CreateThread(
		context.Background(),
		sideServiceUserID,
		CreateSideThreadInput{
			ConversationID:  sideServiceConversationID,
			AnchorMessageID: sideServiceAnchorID,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sideService.GetThread(
		context.Background(),
		sideServiceUserID,
		sideServiceThreadID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sideService.ListThreads(
		context.Background(),
		sideServiceUserID,
		sideServiceConversationID,
		0,
		0,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sideService.GetInteraction(
		context.Background(),
		sideServiceUserID,
		sideServiceInteractionID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := sideService.ListInteractions(
		context.Background(),
		sideServiceUserID,
		sideServiceThreadID,
		0,
		0,
	); err != nil {
		t.Fatal(err)
	}

	if admission.calls != 0 {
		t.Fatalf("不计额度的入口调用了准入 %d 次", admission.calls)
	}
	expectedSteps := []string{"thread:" + sideServiceThreadID}
	if !reflect.DeepEqual(steps, expectedSteps) {
		t.Fatalf("不计额度的入口产生了额外调用：%v", steps)
	}
}
