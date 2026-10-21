package service

import (
	"context" // 实现模拟依赖的方法签名。
	"errors"  // 检查业务层返回的错误类型。
	"reflect" // 比较业务层返回值和模拟仓储结果。
	"strings" // 构造超过字段长度限制的测试数据。
	"testing" // 提供 Go 测试能力。
	"time"    // 表达图片绑定的相对有效期。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 断言会话删除清理全部上下文缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户、会话和消息测试数据。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"  // 断言准入替身满足准入接口。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储分页和 Agent 运行结果。
)

const (
	conversationServiceUserID = "11111111-1111-1111-1111-111111111111"

	conversationServiceOtherUserID = "22222222-2222-2222-2222-222222222222"

	conversationServiceID = "33333333-3333-3333-3333-333333333333"

	conversationServiceOtherID = "44444444-4444-4444-4444-444444444444"
)

type fakeConversationUserReader struct {
	called bool

	receivedUserID string

	user *model.User

	err error
}

// fakeAIServiceAdmission 是三个 AI 服务测试共用的准入替身。
//
// 桶映射与摘要由 ratelimit 包的测试保证，这里只回答业务层的问题：什么时候调用、
// 调用几次、用的是哪个用户。
type fakeAIServiceAdmission struct {
	calls int

	receivedUserID string

	err error

	steps *[]string
}

var _ ratelimit.Admission = (*fakeAIServiceAdmission)(nil)

// AllowAI 记录一次 AI 准入判定。
func (f *fakeAIServiceAdmission) AllowAI(
	ctx context.Context,
	userID string,
) error {
	f.calls++
	f.receivedUserID = userID

	if f.steps != nil {
		*f.steps = append(*f.steps, "admit")
	}

	return f.err
}

// AllowLogin 只实现接口：AI 入口不使用登录桶。
func (f *fakeAIServiceAdmission) AllowLogin(
	ctx context.Context,
	clientAddress string,
	username string,
) error {
	return nil
}

// AllowRegister 只实现接口：AI 入口不使用注册桶。
func (f *fakeAIServiceAdmission) AllowRegister(
	ctx context.Context,
	clientAddress string,
) error {
	return nil
}

// AllowRefreshIP 只实现接口：AI 入口不使用刷新 IP 桶。
func (f *fakeAIServiceAdmission) AllowRefreshIP(
	ctx context.Context,
	clientAddress string,
) error {
	return nil
}

// AllowRefreshSession 只实现接口：AI 入口不使用刷新会话桶。
func (f *fakeAIServiceAdmission) AllowRefreshSession(
	ctx context.Context,
	clientAddress string,
	sessionID string,
) error {
	return nil
}

func (f *fakeConversationUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	f.called = true
	f.receivedUserID = userID

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

type fakeConversationRepository struct {
	createCalled bool

	receivedCreateUserID string

	receivedTitle *string

	receivedSubject *string

	receivedEducationStage *string

	created *model.Conversation

	createErr error

	getCalled bool

	receivedConversationID string

	conversation *model.Conversation

	getErr error

	listCalled bool

	receivedListUserID string

	receivedLimit int

	receivedOffset int

	page *repository.ConversationListPage

	listErr error

	deleteCalled bool

	receivedDeleteConversationID string

	receivedDeleteUserID string

	receivedExpectedVersion int

	deleted *model.Conversation

	deleteErr error
}

func (f *fakeConversationRepository) Create(
	ctx context.Context,
	userID string,
	title *string,
	subject *string,
	educationStage *string,
) (*model.Conversation, error) {
	f.createCalled = true
	f.receivedCreateUserID = userID
	f.receivedTitle = title
	f.receivedSubject = subject
	f.receivedEducationStage = educationStage

	if f.createErr != nil {
		return nil, f.createErr
	}

	return f.created, nil
}

func (f *fakeConversationRepository) GetByID(
	ctx context.Context,
	conversationID string,
) (*model.Conversation, error) {
	f.getCalled = true
	f.receivedConversationID = conversationID

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.conversation, nil
}

func (f *fakeConversationRepository) ListByUser(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) (*repository.ConversationListPage, error) {
	f.listCalled = true
	f.receivedListUserID = userID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.page, nil
}

func (f *fakeConversationRepository) SoftDelete(
	ctx context.Context,
	conversationID string,
	userID string,
	expectedVersion int,
) (*model.Conversation, error) {
	f.deleteCalled = true
	f.receivedDeleteConversationID = conversationID
	f.receivedDeleteUserID = userID
	f.receivedExpectedVersion = expectedVersion

	if f.deleteErr != nil {
		return nil, f.deleteErr
	}

	return f.deleted, nil
}

type fakeConversationAgentRunRepository struct {
	createCalled bool

	receivedCreateInput repository.CreatePendingAgentRunInput

	created *repository.AgentRunTurn

	createErr error

	// createIsReplay 表示仓储判定为"同编号重放"：此时**不调用准入**。
	createIsReplay bool

	getCalled bool

	receivedRequestID string

	turn *repository.AgentRunTurn

	getErr error

	retryCalled bool

	receivedRetryInput repository.RetryMainAgentRunInput

	retried *repository.AgentRunTurn

	retryErr error

	// retryIsReplay 同上：重放分支零准入。
	retryIsReplay bool

	listCalled bool

	receivedListConversationID string

	receivedListUserID string

	receivedLimit int

	receivedOffset int

	messagePage *repository.MessageListPage

	listErr error

	// modeByRequestID 预置按编号查询到的运行模式；未预置表示该编号不存在。
	modeByRequestID map[string]string

	getModeCalled bool

	receivedGetModeUserID string

	receivedGetModeRequestID string

	getModeErr error

	// steps 记录调用轨迹，用来断言准入发生在写库之前。
	steps *[]string

	continuationCalled bool

	receivedContinuationInput repository.CreateClarificationContinuationInput

	continued *repository.AgentRunTurn

	continuationErr error
}

// record 追加一次调用轨迹。
func (f *fakeConversationAgentRunRepository) record(step string) {
	if f.steps == nil {
		return
	}

	*f.steps = append(*f.steps, step)
}

func (f *fakeConversationAgentRunRepository) CreatePending(
	ctx context.Context,
	input repository.CreatePendingAgentRunInput,
) (*repository.AgentRunTurn, error) {
	f.createCalled = true
	f.receivedCreateInput = input
	f.record("create")

	// 仓储契约：**预留阶段**的冲突（同编号冲突、会话不存在、活跃冲突）发生在
	// 取得创建资格之前，**不会**调用准入；重放分支同样零准入；只有真正取得资格
	// 的新建分支才调用一次准入，随后才写消息/图片（失败整体回滚）。
	if errors.Is(f.createErr, repository.ErrAgentRunRequestConflict) ||
		errors.Is(f.createErr, repository.ErrConversationNotFound) ||
		errors.Is(f.createErr, repository.ErrAgentRunActiveConflict) {
		return nil, f.createErr
	}

	if !f.createIsReplay {
		if err := admitRepositoryInput(ctx, input.AdmitRequest); err != nil {
			return nil, err
		}
	}

	if f.createErr != nil {
		return nil, f.createErr
	}

	return f.created, nil
}

// admitRepositoryInput 复刻仓储对准入回调的处理：nil 安全。
func admitRepositoryInput(ctx context.Context, admit repository.AdmitFunc) error {
	if admit == nil {
		return nil
	}
	return admit(ctx)
}

func (f *fakeConversationAgentRunRepository) CreateClarificationContinuation(
	ctx context.Context,
	input repository.CreateClarificationContinuationInput,
) (*repository.AgentRunTurn, error) {
	f.record("continuation")

	f.continuationCalled = true
	f.receivedContinuationInput = input

	if f.continuationErr != nil {
		return nil, f.continuationErr
	}

	return f.continued, nil
}

func (f *fakeConversationAgentRunRepository) GetByRequestID(
	ctx context.Context,
	requestID string,
) (*repository.AgentRunTurn, error) {
	f.getCalled = true
	f.receivedRequestID = requestID

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.turn, nil
}

func (f *fakeConversationAgentRunRepository) GetMode(
	ctx context.Context,
	userID string,
	requestID string,
) (string, error) {
	f.record("mode:" + requestID)

	f.getModeCalled = true
	f.receivedGetModeUserID = userID
	f.receivedGetModeRequestID = requestID

	if f.getModeErr != nil {
		return "", f.getModeErr
	}

	if mode, ok := f.modeByRequestID[requestID]; ok {
		return mode, nil
	}

	return "", repository.ErrAgentRunNotFound
}

func (f *fakeConversationAgentRunRepository) RetryMain(
	ctx context.Context,
	input repository.RetryMainAgentRunInput,
) (*repository.AgentRunTurn, error) {
	f.record("retry")

	f.retryCalled = true
	f.receivedRetryInput = input

	if !f.retryIsReplay {
		if err := admitRepositoryInput(ctx, input.AdmitRequest); err != nil {
			return nil, err
		}
	}

	if f.retryErr != nil {
		return nil, f.retryErr
	}

	return f.retried, nil
}

func (f *fakeConversationAgentRunRepository) ListMessagesByConversation(
	ctx context.Context,
	conversationID string,
	userID string,
	limit int,
	offset int,
) (*repository.MessageListPage, error) {
	f.listCalled = true
	f.receivedListConversationID = conversationID
	f.receivedListUserID = userID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.messagePage, nil
}

func TestConversationService_CreateConversation(t *testing.T) {
	title := "  高等数学学习  "
	subject := "  math  "
	educationStage := "  high  "

	expected := &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceUserID,
		ConversationType: model.ConversationTypeMain,
		Version:          1,
	}

	conversationRepository := &fakeConversationRepository{
		created: expected,
	}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		&fakeConversationAgentRunRepository{},
	)

	created, err := service.CreateConversation(
		context.Background(),
		conversationServiceUserID,
		CreateConversationInput{
			Title:          &title,
			Subject:        &subject,
			EducationStage: &educationStage,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(created, expected) {
		t.Fatal("业务层没有返回仓储创建的会话")
	}

	if conversationRepository.receivedTitle == nil ||
		*conversationRepository.receivedTitle != "高等数学学习" {
		t.Fatal("会话标题没有正确清理")
	}

	if conversationRepository.receivedSubject == nil ||
		*conversationRepository.receivedSubject != "math" {
		t.Fatal("学科没有正确清理")
	}

	if conversationRepository.receivedEducationStage == nil ||
		*conversationRepository.receivedEducationStage != "high" {
		t.Fatal("学段没有正确清理")
	}
}

func TestConversationService_CreateConversation_TeacherAllowed(t *testing.T) {
	expected := &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceUserID,
		ConversationType: model.ConversationTypeMain,
	}

	conversationRepository := &fakeConversationRepository{
		created: expected,
	}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleTeacher),
		conversationRepository,
		&fakeConversationAgentRunRepository{},
	)

	created, err := service.CreateConversation(
		context.Background(),
		conversationServiceUserID,
		CreateConversationInput{
			Subject: conversationServiceString("physics"),
			EducationStage: conversationServiceString(
				"middle",
			),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if created != expected ||
		!conversationRepository.createCalled {
		t.Fatal("有效教师应能创建 AI 会话")
	}
}

func TestConversationService_CreateConversation_Guards(t *testing.T) {
	tests := []struct {
		name     string
		user     *model.User
		input    CreateConversationInput
		expected error
	}{
		{
			name: "管理员禁止使用",
			user: &model.User{
				ID:     conversationServiceUserID,
				Role:   model.UserRoleAdmin,
				Status: model.UserStatusActive,
			},
			expected: ErrAIConversationForbidden,
		},
		{
			name: "用户已禁用",
			user: &model.User{
				ID:     conversationServiceUserID,
				Role:   model.UserRoleStudent,
				Status: model.UserStatusDisabled,
			},
			expected: ErrUserDisabled,
		},
		{
			name: "缺少学科",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				EducationStage: conversationServiceString("high"),
			},
			expected: ErrInvalidConversationSubject,
		},
		{
			name: "学科不受支持",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Subject:        conversationServiceString("chemistry"),
				EducationStage: conversationServiceString("high"),
			},
			expected: ErrInvalidConversationSubject,
		},
		{
			name: "学科为空白",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Subject:        conversationServiceString("   "),
				EducationStage: conversationServiceString("high"),
			},
			expected: ErrInvalidConversationSubject,
		},
		{
			name: "缺少学段",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Subject: conversationServiceString("math"),
			},
			expected: ErrInvalidConversationEducationStage,
		},
		{
			name: "学段为空白",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Subject: conversationServiceString("math"),
				EducationStage: conversationServiceString(
					"   ",
				),
			},
			expected: ErrInvalidConversationEducationStage,
		},
		{
			name: "学段不受支持",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Subject: conversationServiceString("physics"),
				EducationStage: conversationServiceString(
					"university",
				),
			},
			expected: ErrInvalidConversationEducationStage,
		},
		{
			name: "标题过长",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Title: conversationServiceString(
					strings.Repeat(
						"题",
						MaxConversationTitleLength+1,
					),
				),
			},
			expected: ErrInvalidConversationTitle,
		},
		{
			name: "学科过长",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Subject: conversationServiceString(
					strings.Repeat(
						"课",
						MaxConversationSubjectLength+1,
					),
				),
			},
			expected: ErrInvalidConversationSubject,
		},
		{
			name: "学段过长",
			user: activeConversationUser(
				model.UserRoleStudent,
			),
			input: CreateConversationInput{
				Subject: conversationServiceString("math"),
				EducationStage: conversationServiceString(
					strings.Repeat(
						"级",
						MaxConversationEducationStageLength+1,
					),
				),
			},
			expected: ErrInvalidConversationEducationStage,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			conversationRepository := &fakeConversationRepository{}

			service := newTestConversationService(
				&fakeConversationUserReader{
					user: test.user,
				},
				conversationRepository,
				&fakeConversationAgentRunRepository{},
			)

			result, err := service.CreateConversation(
				context.Background(),
				conversationServiceUserID,
				test.input,
			)

			if !errors.Is(err, test.expected) {
				t.Fatalf(
					"预期错误 %v，实际为 %v",
					test.expected,
					err,
				)
			}

			if result != nil ||
				conversationRepository.createCalled {
				t.Fatal("校验失败时不应调用创建仓储")
			}
		})
	}
}

func TestConversationService_GetConversation(t *testing.T) {
	expected := &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceUserID,
		ConversationType: model.ConversationTypeMain,
	}

	conversationRepository := &fakeConversationRepository{
		conversation: expected,
	}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		&fakeConversationAgentRunRepository{},
	)

	conversation, err := service.GetConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if conversation != expected ||
		conversationRepository.receivedConversationID !=
			conversationServiceID {
		t.Fatal("会话详情查询结果不正确")
	}

	conversationRepository.conversation = &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceOtherUserID,
		ConversationType: model.ConversationTypeMain,
	}

	conversation, err = service.GetConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
	)
	if !errors.Is(err, repository.ErrConversationNotFound) ||
		conversation != nil {
		t.Fatal("其他用户的会话应按不存在处理")
	}

	conversationRepository.conversation = &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceUserID,
		ConversationType: model.ConversationTypeReview,
	}

	conversation, err = service.GetConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
	)
	if !errors.Is(err, repository.ErrConversationNotFound) ||
		conversation != nil {
		t.Fatal("复习会话不应出现在普通会话详情接口")
	}
}

func TestConversationService_GetConversation_InvalidID(t *testing.T) {
	conversationRepository := &fakeConversationRepository{}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		&fakeConversationAgentRunRepository{},
	)

	result, err := service.GetConversation(
		context.Background(),
		conversationServiceUserID,
		"invalid",
	)
	if !errors.Is(err, ErrInvalidConversationID) ||
		result != nil ||
		conversationRepository.getCalled {
		t.Fatal("非法会话 ID 不应进入仓储层")
	}
}

func TestConversationService_ListConversations(t *testing.T) {
	storedPage := &repository.ConversationListPage{
		Items: []model.Conversation{
			{
				ID:               conversationServiceID,
				UserID:           conversationServiceUserID,
				ConversationType: model.ConversationTypeMain,
			},
		},
		Total: 3,
	}

	conversationRepository := &fakeConversationRepository{
		page: storedPage,
	}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		&fakeConversationAgentRunRepository{},
	)

	page, err := service.ListConversations(
		context.Background(),
		conversationServiceUserID,
		0,
		1,
	)
	if err != nil {
		t.Fatal(err)
	}

	if page.Limit != DefaultConversationListLimit ||
		page.Offset != 1 ||
		page.Total != 3 ||
		!page.HasMore ||
		!reflect.DeepEqual(page.Items, storedPage.Items) {
		t.Fatal("会话分页响应不正确")
	}

	if conversationRepository.receivedListUserID !=
		conversationServiceUserID ||
		conversationRepository.receivedLimit !=
			DefaultConversationListLimit ||
		conversationRepository.receivedOffset != 1 {
		t.Fatal("会话分页参数没有正确传给仓储层")
	}
}

func TestConversationService_ListConversations_InvalidPagination(t *testing.T) {
	tests := []struct {
		limit  int
		offset int
	}{
		{
			limit: -1,
		},
		{
			limit: MaxConversationListLimit + 1,
		},
		{
			limit:  20,
			offset: -1,
		},
	}

	for _, test := range tests {
		conversationRepository := &fakeConversationRepository{}

		service := newTestConversationService(
			activeConversationUserReader(model.UserRoleStudent),
			conversationRepository,
			&fakeConversationAgentRunRepository{},
		)

		page, err := service.ListConversations(
			context.Background(),
			conversationServiceUserID,
			test.limit,
			test.offset,
		)
		if !errors.Is(err, ErrInvalidConversationPagination) ||
			page != nil ||
			conversationRepository.listCalled {
			t.Fatal("非法分页参数不应进入仓储层")
		}
	}
}

func TestConversationService_DeleteConversation(t *testing.T) {
	conversation := &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceUserID,
		ConversationType: model.ConversationTypeMain,
		Version:          2,
	}
	deleted := *conversation
	deleted.Version = 3

	conversationRepository := &fakeConversationRepository{
		conversation: conversation,
		deleted:      &deleted,
	}
	cacheSpy := &contextCacheSpy{}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		&fakeConversationAgentRunRepository{},
		cacheSpy,
	)

	result, err := service.DeleteConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		2,
	)
	if err != nil {
		t.Fatal(err)
	}

	if result != &deleted ||
		!conversationRepository.deleteCalled ||
		conversationRepository.receivedDeleteConversationID !=
			conversationServiceID ||
		conversationRepository.receivedDeleteUserID !=
			conversationServiceUserID ||
		conversationRepository.receivedExpectedVersion != 2 {
		t.Fatal("软删除参数或结果不正确")
	}
	if len(cacheSpy.scopes) != 5 {
		t.Fatalf("会话删除应清理 Pin、主线和全部旁路缓存，实际 %d 个作用域", len(cacheSpy.scopes))
	}
	wantKinds := []string{
		cache.ContextCacheKindPin,
		cache.ContextCacheKindMainOverview,
		cache.ContextCacheKindMainRecent,
		cache.ContextCacheKindSideOverview,
		cache.ContextCacheKindSideRecent,
	}
	for index, scope := range cacheSpy.scopes {
		if scope.UserID != conversationServiceUserID || scope.ConversationID != conversationServiceID {
			t.Fatalf("会话删除清理作用域不匹配：%+v", scope)
		}
		if scope.Kind != wantKinds[index] {
			t.Fatalf("会话删除清理类型错误：got %s, want %s", scope.Kind, wantKinds[index])
		}
	}
}

func TestConversationService_DeleteConversation_ActiveRunConflict(t *testing.T) {
	conversation := &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceUserID,
		ConversationType: model.ConversationTypeMain,
		Version:          2,
	}

	conversationRepository := &fakeConversationRepository{
		conversation: conversation,
		deleteErr:    repository.ErrConversationActiveRunConflict,
	}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		&fakeConversationAgentRunRepository{},
	)

	result, err := service.DeleteConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		conversation.Version,
	)
	if !errors.Is(err, repository.ErrConversationActiveRunConflict) ||
		result != nil {
		t.Fatal("业务层应保留活跃运行删除冲突")
	}
}

func TestConversationService_DeleteConversation_Guards(t *testing.T) {
	tests := []struct {
		name            string
		conversationID  string
		userID          string
		conversation    *model.Conversation
		expectedVersion int
		expected        error
	}{
		{
			name:            "会话编号非法",
			conversationID:  "invalid",
			userID:          conversationServiceUserID,
			expectedVersion: 1,
			expected:        ErrInvalidConversationID,
		},
		{
			name:            "版本非法",
			conversationID:  conversationServiceID,
			userID:          conversationServiceUserID,
			expectedVersion: 0,
			expected:        ErrInvalidConversationVersion,
		},
		{
			name:           "不属于当前用户",
			conversationID: conversationServiceID,
			userID:         conversationServiceUserID,
			conversation: &model.Conversation{
				ID:               conversationServiceID,
				UserID:           conversationServiceOtherUserID,
				ConversationType: model.ConversationTypeMain,
				Version:          1,
			},
			expectedVersion: 1,
			expected:        repository.ErrConversationNotFound,
		},
		{
			name:           "复习会话不属于普通删除接口",
			conversationID: conversationServiceID,
			userID:         conversationServiceUserID,
			conversation: &model.Conversation{
				ID:               conversationServiceID,
				UserID:           conversationServiceUserID,
				ConversationType: model.ConversationTypeReview,
				Version:          1,
			},
			expectedVersion: 1,
			expected:        repository.ErrConversationNotFound,
		},
		{
			name:           "版本已经变化",
			conversationID: conversationServiceID,
			userID:         conversationServiceUserID,
			conversation: &model.Conversation{
				ID:               conversationServiceID,
				UserID:           conversationServiceUserID,
				ConversationType: model.ConversationTypeMain,
				Version:          2,
			},
			expectedVersion: 1,
			expected:        repository.ErrConversationUpdateConflict,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			conversationRepository := &fakeConversationRepository{
				conversation: test.conversation,
			}

			service := newTestConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				conversationRepository,
				&fakeConversationAgentRunRepository{},
			)

			result, err := service.DeleteConversation(
				context.Background(),
				test.userID,
				test.conversationID,
				test.expectedVersion,
			)

			if !errors.Is(err, test.expected) {
				t.Fatalf(
					"预期错误 %v，实际为 %v",
					test.expected,
					err,
				)
			}

			if result != nil ||
				conversationRepository.deleteCalled {
				t.Fatal("删除校验失败时不应调用删除仓储")
			}
		})
	}
}

func TestConversationService_AskConversation(t *testing.T) {
	expected := &repository.AgentRunTurn{
		Run: model.AgentRun{
			ConversationID: conversationServiceID,
			RequestID:      "request-123",
		},
	}

	agentRunRepository := &fakeConversationAgentRunRepository{
		created: expected,
	}
	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		&fakeConversationRepository{
			conversation: conversationTypeFixture(
				conversationServiceUserID,
				model.ConversationTypeMain,
			),
		},
		agentRunRepository,
		cacheSpy,
	)

	result, err := service.AskConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		AskConversationInput{
			RequestID: "  request-123  ",
			Content:   "  请解释动态规划。  ",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if result != expected {
		t.Fatal("没有返回仓储层创建的运行结果")
	}

	wantInput := repository.CreatePendingAgentRunInput{
		ConversationID:   conversationServiceID,
		UserID:           conversationServiceUserID,
		RequestID:        "request-123",
		UserContent:      "请解释动态规划。",
		MemorySearchMode: model.AgentRunMemorySearchModeAuto,
		BoundTTL:         conversationImageOptionFixture().BoundTTL,
	}

	receivedCreate := agentRunRepository.receivedCreateInput
	if receivedCreate.AdmitRequest == nil {
		t.Fatal("新请求必须携带事务内准入回调")
	}
	receivedCreate.AdmitRequest = nil
	if !reflect.DeepEqual(
		receivedCreate,
		wantInput,
	) {
		t.Fatal("请求编号或消息内容没有正确清理")
	}
	if len(cacheSpy.scopes) != 0 {
		t.Fatalf("新主线运行会递增会话版本，不应删除其他版本的近期缓存：%+v", cacheSpy.scopes)
	}
}

func TestConversationService_AskConversation_InvalidInput(t *testing.T) {
	tests := []struct {
		name           string
		conversationID string
		input          AskConversationInput
		expected       error
	}{
		{
			name:           "会话编号非法",
			conversationID: "invalid",
			input: AskConversationInput{
				RequestID: "request-123",
				Content:   "合法问题",
			},
			expected: ErrInvalidConversationID,
		},
		{
			name:           "请求编号为空",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID: "   ",
				Content:   "合法问题",
			},
			expected: ErrInvalidAgentRequestID,
		},
		{
			name:           "请求编号过长",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID: strings.Repeat(
					"a",
					MaxAgentRequestIDLength+1,
				),
				Content: "合法问题",
			},
			expected: ErrInvalidAgentRequestID,
		},
		{
			name:           "消息为空",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID: "request-123",
				Content:   "   ",
			},
			expected: ErrInvalidConversationMessage,
		},
		{
			name:           "消息过长",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID: "request-123",
				Content: strings.Repeat(
					"问",
					MaxConversationMessageLength+1,
				),
			},
			expected: ErrInvalidConversationMessage,
		},
		{
			name:           "记忆检索模式无效",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID:        "request-123",
				Content:          "合法问题",
				MemorySearchMode: "sometimes",
			},
			expected: ErrInvalidMemorySearchMode,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agentRunRepository := &fakeConversationAgentRunRepository{}

			service := newTestConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{},
				agentRunRepository,
			)

			result, err := service.AskConversation(
				context.Background(),
				conversationServiceUserID,
				test.conversationID,
				test.input,
			)

			if !errors.Is(err, test.expected) {
				t.Fatalf(
					"预期错误 %v，实际为 %v",
					test.expected,
					err,
				)
			}

			if result != nil ||
				agentRunRepository.createCalled {
				t.Fatal("输入非法时不应创建运行记录")
			}
		})
	}
}

func TestConversationService_ListMessages(t *testing.T) {
	storedPage := &repository.MessageListPage{
		Items: []repository.MessageHistoryItem{
			{
				Message: model.Message{
					ID:             "message-1",
					ConversationID: conversationServiceID,
				},
				Images: []repository.MessageHistoryImage{
					{
						ID:           "image-1",
						Ordinal:      1,
						Availability: repository.MessageImageAvailabilityAvailable,
					},
				},
				VisionAnalysis: []byte(`{"status":"sufficient"}`),
			},
		},
		Total: 2,
	}

	agentRunRepository := &fakeConversationAgentRunRepository{
		messagePage: storedPage,
	}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleTeacher),
		&fakeConversationRepository{
			conversation: conversationTypeFixture(
				conversationServiceUserID,
				model.ConversationTypeMain,
			),
		},
		agentRunRepository,
	)

	page, err := service.ListMessages(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		0,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}

	if page.Limit != DefaultConversationListLimit ||
		page.Offset != 0 ||
		page.Total != 2 ||
		!page.HasMore ||
		!reflect.DeepEqual(page.Items, storedPage.Items) {
		t.Fatal("消息分页响应不正确")
	}

	// Service 只做权限与分页编排：安全历史项必须原样透传，不能丢弃图片与分析。
	if len(page.Items) != 1 ||
		len(page.Items[0].Images) != 1 ||
		page.Items[0].Images[0].ID != "image-1" ||
		string(page.Items[0].VisionAnalysis) != `{"status":"sufficient"}` {
		t.Fatal("安全历史项没有被原样透传")
	}

	if agentRunRepository.receivedListConversationID !=
		conversationServiceID ||
		agentRunRepository.receivedListUserID !=
			conversationServiceUserID {
		t.Fatal("消息查询没有使用当前用户和目标会话")
	}
}

func TestConversationService_GetAgentRun(t *testing.T) {
	turn := &repository.AgentRunTurn{
		Run: model.AgentRun{
			ConversationID: conversationServiceID,
			RequestID:      "request-123",
		},
	}

	agentRunRepository := &fakeConversationAgentRunRepository{
		turn: turn,
	}
	conversationRepository := &fakeConversationRepository{
		conversation: &model.Conversation{
			ID:               conversationServiceID,
			UserID:           conversationServiceUserID,
			ConversationType: model.ConversationTypeMain,
		},
	}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		agentRunRepository,
	)

	result, err := service.GetAgentRun(
		context.Background(),
		conversationServiceUserID,
		"  request-123  ",
	)
	if err != nil {
		t.Fatal(err)
	}

	if result != turn ||
		agentRunRepository.receivedRequestID != "request-123" {
		t.Fatal("Agent 运行查询结果或请求编号不正确")
	}

	conversationRepository.conversation = &model.Conversation{
		ID:               conversationServiceID,
		UserID:           conversationServiceOtherUserID,
		ConversationType: model.ConversationTypeMain,
	}

	result, err = service.GetAgentRun(
		context.Background(),
		conversationServiceUserID,
		"request-123",
	)
	if !errors.Is(err, repository.ErrAgentRunNotFound) ||
		result != nil {
		t.Fatal("其他用户的 Agent 运行应按不存在处理")
	}
	conversationRepository.getErr =
		repository.ErrConversationNotFound

	result, err = service.GetAgentRun(
		context.Background(),
		conversationServiceUserID,
		"request-123",
	)

	if !errors.Is(
		err,
		repository.ErrAgentRunNotFound,
	) || result != nil {

		t.Fatal(
			"所属会话不存在或已删除的 Agent 运行应按运行不存在处理",
		)
	}
}

func TestConversationService_RetryAgentRun(t *testing.T) {
	expected := &repository.AgentRunTurn{
		Run: model.AgentRun{
			RequestID:      "retry-request",
			ConversationID: conversationServiceID,
		},
	}
	agentRunRepository := &fakeConversationAgentRunRepository{
		retried: expected,

		modeByRequestID: map[string]string{
			"parent-request": model.AgentRunModeMain,
		},
	}
	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}

	service := newTestConversationService(
		activeConversationUserReader(model.UserRoleTeacher),
		&fakeConversationRepository{},
		agentRunRepository,
		cacheSpy,
	)

	result, err := service.RetryAgentRun(
		context.Background(),
		conversationServiceUserID,
		"  parent-request  ",
		RetryAgentRunInput{RequestID: "  retry-request  "},
	)
	if err != nil {
		t.Fatal(err)
	}

	if result != expected || !agentRunRepository.retryCalled {
		t.Fatal("没有返回仓储层创建的重试运行")
	}

	wantInput := repository.RetryMainAgentRunInput{
		UserID:          conversationServiceUserID,
		ParentRequestID: "parent-request",
		RequestID:       "retry-request",
		BoundTTL:        conversationImageOptionFixture().BoundTTL,
	}
	receivedRetry := agentRunRepository.receivedRetryInput
	if receivedRetry.AdmitRequest == nil {
		t.Fatal("重试必须携带事务内准入回调")
	}
	receivedRetry.AdmitRequest = nil
	if !reflect.DeepEqual(receivedRetry, wantInput) {
		t.Fatalf("重试参数没有正确清理：%+v", receivedRetry)
	}
	if len(cacheSpy.scopes) != 0 {
		t.Fatalf("主线重试会递增会话版本，不应删除其他版本的近期缓存：%+v", cacheSpy.scopes)
	}
}

func TestConversationService_RetryAgentRun_InvalidInput(t *testing.T) {
	tests := []struct {
		name            string
		parentRequestID string
		requestID       string
	}{
		{name: "父请求为空", parentRequestID: "   ", requestID: "retry"},
		{name: "新请求为空", parentRequestID: "parent", requestID: "   "},
		{
			name:            "新请求过长",
			parentRequestID: "parent",
			requestID:       strings.Repeat("a", MaxAgentRequestIDLength+1),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repositoryFake := &fakeConversationAgentRunRepository{}
			service := newTestConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{},
				repositoryFake,
			)

			result, err := service.RetryAgentRun(
				context.Background(),
				conversationServiceUserID,
				test.parentRequestID,
				RetryAgentRunInput{RequestID: test.requestID},
			)
			if !errors.Is(err, ErrInvalidAgentRequestID) || result != nil {
				t.Fatal("非法重试请求没有被业务层拦截")
			}
			if repositoryFake.retryCalled {
				t.Fatal("非法重试请求不应访问仓储")
			}
		})
	}
}

// TestConversationService_RejectsReviewConversation 验证普通会话接口只处理
// main：提问、消息和删除都不能碰复习会话。
func TestConversationService_RejectsReviewConversation(t *testing.T) {
	tests := []struct {
		name string

		call func(
			service *ConversationService,
		) error
	}{
		{
			name: "提问",
			call: func(
				service *ConversationService,
			) error {
				_, err := service.AskConversation(
					context.Background(),
					conversationServiceUserID,
					conversationServiceID,
					AskConversationInput{
						RequestID: "request-123",
						Content:   "合法问题",
					},
				)
				return err
			},
		},
		{
			name: "消息列表",
			call: func(
				service *ConversationService,
			) error {
				_, err := service.ListMessages(
					context.Background(),
					conversationServiceUserID,
					conversationServiceID,
					0,
					0,
				)
				return err
			},
		},
		{
			name: "删除",
			call: func(
				service *ConversationService,
			) error {
				_, err := service.DeleteConversation(
					context.Background(),
					conversationServiceUserID,
					conversationServiceID,
					1,
				)
				return err
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agentRunRepository := &fakeConversationAgentRunRepository{}

			service := newTestConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{
					conversation: conversationTypeFixture(
						conversationServiceUserID,
						model.ConversationTypeReview,
					),
				},
				agentRunRepository,
			)

			err := test.call(service)
			if !errors.Is(err, repository.ErrConversationNotFound) {
				t.Fatalf(
					"复习会话应对普通接口按不存在处理，实际为 %v",
					err,
				)
			}

			if agentRunRepository.createCalled ||
				agentRunRepository.listCalled {
				t.Fatal("复习会话不应进入普通 Agent 运行仓储")
			}
		})
	}
}

// newTestConversationService 创建注入了准入替身与合法图片选项的会话服务。
//
// 构造只可能因缺少准入依赖或图片选项非法而失败，那是测试自身缺陷，直接
// panic 暴露。
func newTestConversationService(
	userReader ConversationUserReader,
	conversationRepository ConversationRepository,
	agentRunRepository ConversationAgentRunRepository,
	contextCaches ...cache.ContextCache,
) *ConversationService {
	return newTestConversationServiceWithImageOptions(
		userReader,
		conversationRepository,
		agentRunRepository,
		conversationImageOptionFixture(),
		contextCaches...,
	)
}

// newTestConversationServiceWithImageOptions 用显式图片选项创建会话服务，
// 图片用例据此验证上限与有效期确实来自构造参数而不是业务层的隐含默认值。
func newTestConversationServiceWithImageOptions(
	userReader ConversationUserReader,
	conversationRepository ConversationRepository,
	agentRunRepository ConversationAgentRunRepository,
	imageOptions ConversationImageOptions,
	contextCaches ...cache.ContextCache,
) *ConversationService {
	conversationService, err := NewConversationService(
		userReader,
		conversationRepository,
		agentRunRepository,
		&fakeAIServiceAdmission{},
		imageOptions,
		contextCaches...,
	)
	if err != nil {
		panic("创建测试会话服务失败：" + err.Error())
	}

	return conversationService
}

// conversationImageOptionFixture 返回与生产默认值不同的合法图片选项：
// 上限 3 张、有效期 26 小时，任何"用默认值兜底"的实现都会在断言里暴露。
func conversationImageOptionFixture() ConversationImageOptions {
	return ConversationImageOptions{
		MaxImagesPerMessage: 3,
		BoundTTL:            26 * time.Hour,
	}
}

func activeConversationUserReader(
	role string,
) *fakeConversationUserReader {
	return &fakeConversationUserReader{
		user: activeConversationUser(role),
	}
}

// conversationTypeFixture 返回一条指定类型、属于指定用户的会话夹具。
func conversationTypeFixture(
	userID string,
	conversationType string,
) *model.Conversation {
	return &model.Conversation{
		ID:               conversationServiceID,
		UserID:           userID,
		ConversationType: conversationType,
		Version:          1,
	}
}

func activeConversationUser(
	role string,
) *model.User {
	return &model.User{
		ID:     conversationServiceUserID,
		Role:   role,
		Status: model.UserStatusActive,
	}
}

func conversationServiceString(
	value string,
) *string {
	return &value
}

// errAIServicePrecheck 模拟幂等预检读库失败。
var errAIServicePrecheck = errors.New("precheck database unavailable")

// conversationServiceRateLimitRequestID 是 AI 准入用例使用的新请求编号。
const conversationServiceRateLimitRequestID = "rate-limit-request"

// TestConversationService_AskConversationRateLimit 确认新主线提问的固定顺序：
// 用户作用域幂等预检 -> 必要时一次 AI 准入 -> 原有创建事务。
func TestConversationService_AskConversationRateLimit(t *testing.T) {
	testCases := []struct {
		name string

		admissionErr error

		createErr error

		createIsReplay bool

		expectedAdmissionCalls int

		expectedCreateCalled bool

		expectedSteps []string

		expectedErr error
	}{
		{
			name: "新编号：准入在创建事务内恰好一次",

			expectedAdmissionCalls: 1,

			expectedCreateCalled: true,

			expectedSteps: []string{
				"mode:" + conversationServiceRateLimitRequestID,
				"create",
				"admit",
			},
		},
		{
			name: "额度耗尽不创建运行",

			admissionErr: ratelimit.NewRateLimitedError(30),

			expectedAdmissionCalls: 1,

			expectedCreateCalled: true,

			expectedSteps: []string{
				"mode:" + conversationServiceRateLimitRequestID,
				"create",
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimited,
		},
		{
			name: "限流不可用不创建运行",

			admissionErr: ratelimit.ErrRateLimitUnavailable,

			expectedAdmissionCalls: 1,

			expectedCreateCalled: true,

			expectedSteps: []string{
				"mode:" + conversationServiceRateLimitRequestID,
				"create",
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimitUnavailable,
		},
		{
			name: "同编号重放零准入",

			createIsReplay: true,

			expectedCreateCalled: true,

			expectedSteps: []string{
				"mode:" + conversationServiceRateLimitRequestID,
				"create",
			},
		},
		{
			name: "创建事务失败仍已扣一次额度（fail-closed 计费）",

			createErr: errAIServicePrecheck,

			expectedAdmissionCalls: 1,

			expectedCreateCalled: true,

			expectedSteps: []string{
				"mode:" + conversationServiceRateLimitRequestID,
				"create",
				"admit",
			},

			expectedErr: errAIServicePrecheck,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			steps := make([]string, 0)
			agentRunRepository := &fakeConversationAgentRunRepository{
				created: &repository.AgentRunTurn{
					Run: model.AgentRun{RequestID: conversationServiceRateLimitRequestID},
				},

				createErr: testCase.createErr,

				createIsReplay: testCase.createIsReplay,

				steps: &steps,
			}
			admission := &fakeAIServiceAdmission{
				err: testCase.admissionErr,

				steps: &steps,
			}

			conversationService, err := NewConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{
					conversation: conversationTypeFixture(
						conversationServiceUserID,
						model.ConversationTypeMain,
					),
				},
				agentRunRepository,
				admission,
				conversationImageOptionFixture(),
			)
			if err != nil {
				t.Fatal(err)
			}

			result, err := conversationService.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				AskConversationInput{
					RequestID: conversationServiceRateLimitRequestID,
					Content:   "请解释准入顺序。",
				},
			)

			if testCase.expectedErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if result == nil {
					t.Fatal("准入放行后必须返回创建的运行")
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
			if admission.calls > 0 && admission.receivedUserID != conversationServiceUserID {
				t.Fatalf("准入使用的用户 = %q", admission.receivedUserID)
			}
			if agentRunRepository.createCalled != testCase.expectedCreateCalled {
				t.Fatalf(
					"创建运行 = %v，期望 %v",
					agentRunRepository.createCalled,
					testCase.expectedCreateCalled,
				)
			}
			if !reflect.DeepEqual(steps, testCase.expectedSteps) {
				t.Fatalf("调用顺序 = %v，期望 %v", steps, testCase.expectedSteps)
			}
		})
	}
}

// TestConversationService_RetryAgentRunRateLimit 确认主线主动重试先校验父运行，
// 再做幂等预检与准入，最后才进入原有重试事务。
func TestConversationService_RetryAgentRunRateLimit(t *testing.T) {
	testCases := []struct {
		name string

		admissionErr error

		modeByRequestID map[string]string

		expectedAdmissionCalls int

		expectedRetryCalled bool

		retryIsReplay bool

		expectedSteps []string

		expectedErr error
	}{
		{
			name: "主线父运行先准入再重试",

			modeByRequestID: map[string]string{
				"parent-request": model.AgentRunModeMain,
			},

			expectedAdmissionCalls: 1,

			expectedRetryCalled: true,

			expectedSteps: []string{
				"mode:parent-request",
				"retry",
				"admit",
			},
		},
		{
			name: "非主线父运行不扣额度也不重试",

			modeByRequestID: map[string]string{
				"parent-request": model.AgentRunModeSide,
			},

			expectedSteps: []string{
				"mode:parent-request",
			},

			expectedErr: repository.ErrAgentRunRetryNotAllowed,
		},
		{
			name: "父运行不可见时不扣额度也不重试",

			expectedSteps: []string{
				"mode:parent-request",
			},

			expectedErr: repository.ErrAgentRunNotFound,
		},
		{
			name: "同编号重放跳过准入",

			modeByRequestID: map[string]string{
				"parent-request":   model.AgentRunModeMain,
				"rate-limit-retry": model.AgentRunModeMain,
			},

			expectedRetryCalled: true,

			retryIsReplay: true,

			expectedSteps: []string{
				"mode:parent-request",
				"retry",
			},
		},
		{
			name: "额度耗尽不重试",

			admissionErr: ratelimit.ErrRateLimitUnavailable,

			modeByRequestID: map[string]string{
				"parent-request": model.AgentRunModeMain,
			},

			expectedAdmissionCalls: 1,

			expectedRetryCalled: true,

			expectedSteps: []string{
				"mode:parent-request",
				"retry",
				"admit",
			},

			expectedErr: ratelimit.ErrRateLimitUnavailable,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			steps := make([]string, 0)
			agentRunRepository := &fakeConversationAgentRunRepository{
				retried: &repository.AgentRunTurn{
					Run: model.AgentRun{RequestID: "rate-limit-retry"},
				},

				retryIsReplay: testCase.retryIsReplay,

				modeByRequestID: testCase.modeByRequestID,

				steps: &steps,
			}
			admission := &fakeAIServiceAdmission{
				err: testCase.admissionErr,

				steps: &steps,
			}

			conversationService, err := NewConversationService(
				activeConversationUserReader(model.UserRoleTeacher),
				&fakeConversationRepository{},
				agentRunRepository,
				admission,
				conversationImageOptionFixture(),
			)
			if err != nil {
				t.Fatal(err)
			}

			result, err := conversationService.RetryAgentRun(
				context.Background(),
				conversationServiceUserID,
				"parent-request",
				RetryAgentRunInput{RequestID: "rate-limit-retry"},
			)

			if testCase.expectedErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				if result == nil {
					t.Fatal("准入放行后必须返回重试运行")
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
			if agentRunRepository.retryCalled != testCase.expectedRetryCalled {
				t.Fatalf(
					"重试运行 = %v，期望 %v",
					agentRunRepository.retryCalled,
					testCase.expectedRetryCalled,
				)
			}
			if !reflect.DeepEqual(steps, testCase.expectedSteps) {
				t.Fatalf("调用顺序 = %v，期望 %v", steps, testCase.expectedSteps)
			}
		})
	}
}

// TestConversationService_RateLimitAdmissionRequired 确认生产构造入口拒绝缺少
// 准入依赖：不允许"没传就静默跳过限流"。
func TestConversationService_RateLimitAdmissionRequired(t *testing.T) {
	conversationService, err := NewConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		&fakeConversationRepository{},
		&fakeConversationAgentRunRepository{},
		nil,
		conversationImageOptionFixture(),
	)
	if !errors.Is(err, ErrConversationAdmissionRequired) {
		t.Fatalf("错误 = %v，期望 %v", err, ErrConversationAdmissionRequired)
	}
	if conversationService != nil {
		t.Fatal("缺少准入依赖时不得返回服务实例")
	}
}

// TestConversationService_RateLimitNotAppliedToReadEntries 确认不计额度的入口
// （创建会话、读取会话与历史消息）不触碰 AI 准入。
func TestConversationService_RateLimitNotAppliedToReadEntries(t *testing.T) {
	steps := make([]string, 0)
	admission := &fakeAIServiceAdmission{steps: &steps}

	conversationRepository := &fakeConversationRepository{
		created: &model.Conversation{ID: conversationServiceID},

		conversation: conversationTypeFixture(
			conversationServiceUserID,
			model.ConversationTypeMain,
		),

		page: &repository.ConversationListPage{
			Items: []model.Conversation{{ID: conversationServiceID}},
		},
	}
	agentRunRepository := &fakeConversationAgentRunRepository{
		messagePage: &repository.MessageListPage{
			Items: []repository.MessageHistoryItem{
				{Message: model.Message{ID: conversationServiceID}},
			},
		},

		steps: &steps,
	}

	conversationService, err := NewConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		conversationRepository,
		agentRunRepository,
		admission,
		conversationImageOptionFixture(),
	)
	if err != nil {
		t.Fatal(err)
	}

	title := "限流用例会话"
	subject := "math"
	educationStage := "high"

	if _, err := conversationService.CreateConversation(
		context.Background(),
		conversationServiceUserID,
		CreateConversationInput{
			Title:          &title,
			Subject:        &subject,
			EducationStage: &educationStage,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := conversationService.GetConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := conversationService.ListConversations(
		context.Background(),
		conversationServiceUserID,
		0,
		0,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := conversationService.ListMessages(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		0,
		0,
	); err != nil {
		t.Fatal(err)
	}

	if admission.calls != 0 {
		t.Fatalf("不计额度的入口调用了准入 %d 次", admission.calls)
	}
	if len(steps) != 0 {
		t.Fatalf("不计额度的入口产生了写库或预检调用：%v", steps)
	}
}

// ---------------------------------------------------------------------------
// 任务 7：主线提问与重试的图片语义。
// ---------------------------------------------------------------------------

// conversationImageIDPrefix 是夹具图片编号的前 24 位，加一位数字即得规范
// UUID 文本（版本 4、变体 8），解析后与自身完全一致。
const conversationImageIDPrefix = "00000000-0000-4000-8000-00000000000"

// conversationImageID 返回第 index 个夹具图片编号，index 取 0～9 时互不相同。
func conversationImageID(index int) string {
	return conversationImageIDPrefix + string(rune('0'+index))
}

// conversationImageIDFixture 返回 count 个互不相同的夹具图片编号。
func conversationImageIDFixture(count int) []string {
	imageIDs := make([]string, 0, count)

	for index := 0; index < count; index++ {
		imageIDs = append(imageIDs, conversationImageID(index))
	}

	return imageIDs
}

// conversationImageIDSliceEqual 按顺序逐项比较图片编号切片，nil 与空切片
// 视为相等：调用方切片是否被改写只看元素，不看容量。
func conversationImageIDSliceEqual(left []string, right []string) bool {
	if len(left) != len(right) {
		return false
	}

	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}

	return true
}

// newTestConversationServiceWithAdmission 用显式准入替身与图片选项创建会话
// 服务，让图片用例能断言"非法输入时准入零调用、合法输入时恰好扣一次"。
func newTestConversationServiceWithAdmission(
	userReader ConversationUserReader,
	conversationRepository ConversationRepository,
	agentRunRepository ConversationAgentRunRepository,
	admission *fakeAIServiceAdmission,
	imageOptions ConversationImageOptions,
) *ConversationService {
	conversationService, err := NewConversationService(
		userReader,
		conversationRepository,
		agentRunRepository,
		admission,
		imageOptions,
	)
	if err != nil {
		panic("创建测试会话服务失败：" + err.Error())
	}

	return conversationService
}

// conversationImageAskFixture 装配一次图片提问用例：主线会话、活跃学生、
// 可观测的准入替身与待返回的仓储结果。
type conversationImageAskFixture struct {
	userReader *fakeConversationUserReader

	conversationRepository *fakeConversationRepository

	agentRunRepository *fakeConversationAgentRunRepository

	admission *fakeAIServiceAdmission

	service *ConversationService
}

// newConversationImageAskFixture 按给定图片选项装配图片提问用例。
func newConversationImageAskFixture(
	imageOptions ConversationImageOptions,
) *conversationImageAskFixture {
	userReader := activeConversationUserReader(model.UserRoleStudent)
	conversationRepository := &fakeConversationRepository{
		conversation: conversationTypeFixture(
			conversationServiceUserID,
			model.ConversationTypeMain,
		),
	}
	agentRunRepository := &fakeConversationAgentRunRepository{
		created: &repository.AgentRunTurn{},
	}
	admission := &fakeAIServiceAdmission{}

	return &conversationImageAskFixture{
		userReader:             userReader,
		conversationRepository: conversationRepository,
		agentRunRepository:     agentRunRepository,
		admission:              admission,
		service: newTestConversationServiceWithAdmission(
			userReader,
			conversationRepository,
			agentRunRepository,
			admission,
			imageOptions,
		),
	}
}

// requireNoDependencyCalls 断言非法图片编号没有触碰任何下游依赖。
func (f *conversationImageAskFixture) requireNoDependencyCalls(
	t *testing.T,
) {
	t.Helper()

	if f.userReader.called {
		t.Fatal("非法图片编号不得查询用户")
	}
	if f.conversationRepository.getCalled {
		t.Fatal("非法图片编号不得查询会话")
	}
	if f.agentRunRepository.getModeCalled {
		t.Fatal("非法图片编号不得做准入预检")
	}
	if f.agentRunRepository.createCalled {
		t.Fatal("非法图片编号不得写库")
	}
	if f.agentRunRepository.retryCalled {
		t.Fatal("非法图片编号不得创建重试")
	}
	if f.admission.calls != 0 {
		t.Fatalf("非法图片编号不得扣额度：%d", f.admission.calls)
	}
}

// TestNewConversationService_ImageOptionsGuards 确认图片选项是必填构造参数：
// 缺失、越界或非正有效期都必须失败，不存在静默默认值。
func TestNewConversationService_ImageOptionsGuards(t *testing.T) {
	tests := []struct {
		name string

		options ConversationImageOptions

		wantErr error
	}{
		{
			name: "上限为零",
			options: ConversationImageOptions{
				MaxImagesPerMessage: 0,
				BoundTTL:            26 * time.Hour,
			},
			wantErr: ErrInvalidConversationImageOptions,
		},
		{
			name: "上限为负",
			options: ConversationImageOptions{
				MaxImagesPerMessage: -1,
				BoundTTL:            26 * time.Hour,
			},
			wantErr: ErrInvalidConversationImageOptions,
		},
		{
			name: "上限超过数据库硬上限",
			options: ConversationImageOptions{
				MaxImagesPerMessage: MaxConversationMessageImages + 1,
				BoundTTL:            26 * time.Hour,
			},
			wantErr: ErrInvalidConversationImageOptions,
		},
		{
			name: "有效期为默认零值",
			options: ConversationImageOptions{
				MaxImagesPerMessage: 3,
				BoundTTL:            0,
			},
			wantErr: ErrInvalidConversationImageOptions,
		},
		{
			name: "有效期为负",
			options: ConversationImageOptions{
				MaxImagesPerMessage: 3,
				BoundTTL:            -time.Hour,
			},
			wantErr: ErrInvalidConversationImageOptions,
		},
		{
			name:    "选项整体缺失",
			options: ConversationImageOptions{},
			wantErr: ErrInvalidConversationImageOptions,
		},
		{
			name:    "合法选项",
			options: conversationImageOptionFixture(),
		},
		{
			name: "上限恰好等于数据库硬上限",
			options: ConversationImageOptions{
				MaxImagesPerMessage: MaxConversationMessageImages,
				BoundTTL:            time.Minute,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			conversationService, err := NewConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{},
				&fakeConversationAgentRunRepository{},
				&fakeAIServiceAdmission{},
				test.options,
			)

			if !errors.Is(err, test.wantErr) {
				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					test.wantErr,
				)
			}
			if test.wantErr == nil {
				if conversationService == nil {
					t.Fatal("合法图片选项必须返回服务实例")
				}
				if conversationService.imageOptions != test.options {
					t.Fatalf(
						"图片选项 = %+v，期望 %+v",
						conversationService.imageOptions,
						test.options,
					)
				}

				return
			}

			if conversationService != nil {
				t.Fatal("非法图片选项不得返回服务实例")
			}
		})
	}
}

// TestNewConversationService_ImageOptionsAdmissionPriority 确认原有准入依赖
// 检查仍然优先：两个依赖都非法时先报缺少准入，不改变既有语义。
func TestNewConversationService_ImageOptionsAdmissionPriority(t *testing.T) {
	conversationService, err := NewConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		&fakeConversationRepository{},
		&fakeConversationAgentRunRepository{},
		nil,
		ConversationImageOptions{},
	)
	if !errors.Is(err, ErrConversationAdmissionRequired) {
		t.Fatalf(
			"错误 = %v，期望 %v",
			err,
			ErrConversationAdmissionRequired,
		)
	}
	if conversationService != nil {
		t.Fatal("缺少准入依赖时不得返回服务实例")
	}
}

// TestConversationService_ImageOptionsComeFromConstructor 确认图片选项只有
// 构造参数这一个来源：服务结构体不得出现额外的配置字段或环境变量副本。
func TestConversationService_ImageOptionsComeFromConstructor(t *testing.T) {
	expectedFields := map[string]bool{
		"userReader":             true,
		"conversationRepository": true,
		"agentRunRepository":     true,
		"admission":              true,
		"imageOptions":           true,
		"contextCache":           true,

		"dualPathAdmission":         true,
		"clarificationSourceReader": true,
	}

	serviceType := reflect.TypeOf(ConversationService{})
	for index := 0; index < serviceType.NumField(); index++ {
		fieldName := serviceType.Field(index).Name
		if !expectedFields[fieldName] {
			t.Fatalf("服务出现未预期的字段 %s", fieldName)
		}

		delete(expectedFields, fieldName)
	}
	if len(expectedFields) != 0 {
		t.Fatalf("服务缺少字段 %v", expectedFields)
	}

	imageOptionsField, exists := serviceType.FieldByName("imageOptions")
	if !exists {
		t.Fatal("服务必须保存构造参数传入的图片选项")
	}
	if imageOptionsField.Type != reflect.TypeOf(ConversationImageOptions{}) {
		t.Fatalf("图片选项字段类型 = %v", imageOptionsField.Type)
	}
}

// TestConversationService_AskConversationImageGuards 确认非法图片编号在查询
// 用户、查询会话、准入与仓储之前就被拒绝：四类下游调用次数全部为零。
func TestConversationService_AskConversationImageGuards(t *testing.T) {
	validImageID := conversationImageID(0)

	tests := []struct {
		name string

		imageIDs []string

		maxImages int
	}{
		{
			name:      "编号为空字符串",
			imageIDs:  []string{""},
			maxImages: 3,
		},
		{
			name:      "编号带前导空白",
			imageIDs:  []string{" " + validImageID},
			maxImages: 3,
		},
		{
			name:      "编号带尾随空白",
			imageIDs:  []string{validImageID + "\t"},
			maxImages: 3,
		},
		{
			name:      "编号只有空白",
			imageIDs:  []string{"   "},
			maxImages: 3,
		},
		{
			name:      "编号不是 UUID",
			imageIDs:  []string{"not-a-uuid"},
			maxImages: 3,
		},
		{
			name:      "编号是非法 UTF-8",
			imageIDs:  []string{string([]byte{0xff, 0xfe, 0xfd})},
			maxImages: 3,
		},
		{
			name: "编号超过字节上限",
			imageIDs: []string{
				strings.Repeat("a", MaxConversationImageIDLength+1),
			},
			maxImages: 3,
		},
		{
			name: "条目数超过配置上限",
			imageIDs: conversationImageIDFixture(
				4,
			),
			maxImages: 3,
		},
		{
			name:      "原始条目数超过上限即使内容完全相同",
			imageIDs:  []string{validImageID, validImageID},
			maxImages: 1,
		},
		{
			name: "其中一张编号非法",
			imageIDs: []string{
				validImageID,
				"not-a-uuid",
			},
			maxImages: 3,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newConversationImageAskFixture(
				ConversationImageOptions{
					MaxImagesPerMessage: test.maxImages,
					BoundTTL:            26 * time.Hour,
				},
			)

			result, err := fixture.service.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				AskConversationInput{
					RequestID: "image-guard-request",
					Content:   "请解释这张图片里的题目。",
					ImageIDs:  test.imageIDs,
				},
			)
			if !errors.Is(err, ErrInvalidConversationImageIDs) {
				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					ErrInvalidConversationImageIDs,
				)
			}
			if result != nil {
				t.Fatal("非法图片编号不得返回运行结果")
			}

			fixture.requireNoDependencyCalls(t)
		})
	}
}

// TestConversationService_AskConversationImageValidationOrder 确认校验顺序
// 冻结为：会话编号 → 请求编号 → 内容 → 记忆检索模式 → 图片编号，前面任何
// 一步失败都不触碰图片校验与任何下游依赖。
func TestConversationService_AskConversationImageValidationOrder(t *testing.T) {
	tests := []struct {
		name string

		conversationID string

		input AskConversationInput

		wantErr error
	}{
		{
			name:           "会话编号非法",
			conversationID: "not-a-conversation-id",
			input: AskConversationInput{
				ImageIDs: []string{""},
			},
			wantErr: ErrInvalidConversationID,
		},
		{
			name:           "请求编号非法",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID: "  ",
				ImageIDs:  []string{""},
			},
			wantErr: ErrInvalidAgentRequestID,
		},
		{
			name:           "内容为空",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID: "order-request",
				Content:   "   ",
				ImageIDs:  []string{""},
			},
			wantErr: ErrInvalidConversationMessage,
		},
		{
			name:           "记忆检索模式非法",
			conversationID: conversationServiceID,
			input: AskConversationInput{
				RequestID:        "order-request",
				Content:          "先校验记忆模式。",
				MemorySearchMode: "sometimes",
				ImageIDs:         []string{""},
			},
			wantErr: ErrInvalidMemorySearchMode,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newConversationImageAskFixture(
				conversationImageOptionFixture(),
			)

			_, err := fixture.service.AskConversation(
				context.Background(),
				conversationServiceUserID,
				test.conversationID,
				test.input,
			)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					test.wantErr,
				)
			}

			fixture.requireNoDependencyCalls(t)
		})
	}
}

// TestConversationService_AskConversationImagesRequireContent 确认图片不能
// 替代文本：只带图片、没有内容的请求仍然按内容校验拒绝，且不触碰下游。
func TestConversationService_AskConversationImagesRequireContent(t *testing.T) {
	fixture := newConversationImageAskFixture(
		conversationImageOptionFixture(),
	)

	_, err := fixture.service.AskConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		AskConversationInput{
			RequestID: "images-without-content",
			Content:   "",
			ImageIDs:  conversationImageIDFixture(2),
		},
	)
	if !errors.Is(err, ErrInvalidConversationMessage) {
		t.Fatalf(
			"错误 = %v，期望 %v",
			err,
			ErrInvalidConversationMessage,
		)
	}

	fixture.requireNoDependencyCalls(t)
}

// TestConversationService_AskConversationImageNormalization 确认图片编号的
// 规范化口径：UUID 各种文本形式归一、合法且互不重复的编号保持输入顺序、
// 调用方切片不被修改，并且规范化结果与配置的有效期一起进入仓储入参。
func TestConversationService_AskConversationImageNormalization(t *testing.T) {
	first := conversationImageID(0)
	second := conversationImageID(1)
	third := conversationImageID(2)

	tests := []struct {
		name string

		imageIDs []string

		want []string
	}{
		{
			name:     "纯文本提问保持 nil",
			imageIDs: nil,
			want:     nil,
		},
		{
			name:     "空切片等价于纯文本",
			imageIDs: []string{},
			want:     nil,
		},
		{
			name:     "大写编号归一为小写",
			imageIDs: []string{strings.ToUpper(first)},
			want:     []string{first},
		},
		{
			name:     "带大括号的编号归一",
			imageIDs: []string{"{" + first + "}"},
			want:     []string{first},
		},
		{
			name:     "带 urn 前缀的编号归一",
			imageIDs: []string{"urn:uuid:" + second},
			want:     []string{second},
		},
		{
			name:     "无连字符的三十二位十六进制归一",
			imageIDs: []string{strings.ReplaceAll(third, "-", "")},
			want:     []string{third},
		},
		{
			name:     "顺序保持输入顺序",
			imageIDs: []string{third, first, second},
			want:     []string{third, first, second},
		},
		{
			name:     "三张图片按顺序全部保留",
			imageIDs: []string{first, second, third},
			want:     []string{first, second, third},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			callerImageIDs := append([]string(nil), test.imageIDs...)

			fixture := newConversationImageAskFixture(
				conversationImageOptionFixture(),
			)

			result, err := fixture.service.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				AskConversationInput{
					RequestID: "image-normalize-request",
					Content:   "这两张图片里的解法有什么不同？",
					ImageIDs:  callerImageIDs,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			if result == nil {
				t.Fatal("没有返回仓储层创建的运行结果")
			}

			received := fixture.agentRunRepository.
				receivedCreateInput.ImageIDs
			if !reflect.DeepEqual(received, test.want) {
				t.Fatalf(
					"图片编号 = %v，期望 %v",
					received,
					test.want,
				)
			}

			wantBoundTTL := conversationImageOptionFixture().BoundTTL
			receivedBoundTTL := fixture.agentRunRepository.
				receivedCreateInput.BoundTTL
			if receivedBoundTTL != wantBoundTTL {
				t.Fatalf(
					"绑定有效期 = %v，期望 %v",
					receivedBoundTTL,
					wantBoundTTL,
				)
			}

			if !conversationImageIDSliceEqual(
				callerImageIDs,
				test.imageIDs,
			) {
				t.Fatalf(
					"调用方切片被修改：%v",
					callerImageIDs,
				)
			}

			if fixture.admission.calls != 1 {
				t.Fatalf(
					"新请求必须恰好扣一次额度：%d",
					fixture.admission.calls,
				)
			}
			if !fixture.userReader.called ||
				!fixture.conversationRepository.getCalled ||
				!fixture.agentRunRepository.createCalled {
				t.Fatal("合法图片编号必须走完整链路")
			}
		})
	}
}

// TestConversationService_AskConversationImageDuplicatesRejected 确认重复编号
// 的处理口径是拒绝而不是静默去重。
//
// 冻结语义：完全相同的编号，以及大小写、URN 前缀等仅文本形式不同的同一
// UUID，都算重复。重复必须在查询用户、会话、准入和仓储之前就被发现，因此
// 各依赖的调用次数必须为零，调用方传入的切片也不能被修改。
func TestConversationService_AskConversationImageDuplicatesRejected(
	t *testing.T,
) {
	first := conversationImageID(0)

	tests := []struct {
		name string

		imageIDs []string
	}{
		{
			name:     "完全相同的 UUID 重复",
			imageIDs: []string{first, first},
		},
		{
			name: "同一 UUID 的不同文本形式重复",
			imageIDs: []string{
				strings.ToUpper(first),
				"urn:uuid:" + first,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			callerImageIDs := append([]string(nil), test.imageIDs...)

			fixture := newConversationImageAskFixture(
				conversationImageOptionFixture(),
			)

			result, err := fixture.service.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				AskConversationInput{
					RequestID: "image-duplicate-request",
					Content:   "这两张图片里的题目是同一道吗？",
					ImageIDs:  callerImageIDs,
				},
			)
			if !errors.Is(err, ErrInvalidConversationImageIDs) {
				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					ErrInvalidConversationImageIDs,
				)
			}
			if result != nil {
				t.Fatalf("重复编号不得返回运行结果：%v", result)
			}

			fixture.requireNoDependencyCalls(t)

			if !conversationImageIDSliceEqual(
				callerImageIDs,
				test.imageIDs,
			) {
				t.Fatalf(
					"调用方切片被修改：%v",
					callerImageIDs,
				)
			}
		})
	}
}

// TestConversationService_AskConversationImageMaxImages 确认上限来自构造参数
// 而不是任何隐含默认值：上限为 1 的服务接受一张、拒绝两张。
func TestConversationService_AskConversationImageMaxImages(t *testing.T) {
	tests := []struct {
		name string

		maxImages int

		imageIDs []string

		wantErr error
	}{
		{
			name:      "上限为一接受一张",
			maxImages: 1,
			imageIDs:  []string{conversationImageID(0)},
		},
		{
			name:      "上限为一拒绝两张",
			maxImages: 1,
			imageIDs:  conversationImageIDFixture(2),
			wantErr:   ErrInvalidConversationImageIDs,
		},
		{
			name:      "上限为二接受两张",
			maxImages: 2,
			imageIDs:  conversationImageIDFixture(2),
		},
		{
			name:      "上限为二拒绝三张",
			maxImages: 2,
			imageIDs:  conversationImageIDFixture(3),
			wantErr:   ErrInvalidConversationImageIDs,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newConversationImageAskFixture(
				ConversationImageOptions{
					MaxImagesPerMessage: test.maxImages,
					BoundTTL:            17 * time.Hour,
				},
			)

			_, err := fixture.service.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				AskConversationInput{
					RequestID: "image-limit-request",
					Content:   "按配置上限校验图片数量。",
					ImageIDs:  test.imageIDs,
				},
			)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					test.wantErr,
				)
			}

			if test.wantErr != nil {
				fixture.requireNoDependencyCalls(t)

				return
			}

			if fixture.admission.calls != 1 {
				t.Fatalf(
					"合法请求必须恰好扣一次额度：%d",
					fixture.admission.calls,
				)
			}
			if !reflect.DeepEqual(
				fixture.agentRunRepository.receivedCreateInput.ImageIDs,
				test.imageIDs,
			) {
				t.Fatal("合法图片编号必须按原顺序传给仓储")
			}
		})
	}
}

// TestConversationService_AskConversationImageReplay 确认同编号重放不重复
// 扣额度，但图片编号仍按原顺序交给仓储，由仓储的幂等指纹作最终判定。
func TestConversationService_AskConversationImageReplay(t *testing.T) {
	imageIDs := []string{
		conversationImageID(2),
		conversationImageID(0),
	}

	fixture := newConversationImageAskFixture(
		conversationImageOptionFixture(),
	)
	fixture.agentRunRepository.createIsReplay = true

	result, err := fixture.service.AskConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		AskConversationInput{
			RequestID: "image-replay-request",
			Content:   "同一编号重放同一次提问。",
			ImageIDs:  imageIDs,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("没有返回仓储层创建的运行结果")
	}

	if fixture.admission.calls != 0 {
		t.Fatalf("幂等重放不得重复扣额度：%d", fixture.admission.calls)
	}
	if !reflect.DeepEqual(
		fixture.agentRunRepository.receivedCreateInput.ImageIDs,
		imageIDs,
	) {
		t.Fatal("重放仍须按输入顺序传递图片编号")
	}
	if fixture.agentRunRepository.receivedCreateInput.BoundTTL !=
		conversationImageOptionFixture().BoundTTL {
		t.Fatal("重放仍须带上配置的绑定有效期")
	}
}

// TestConversationService_AskConversationImageRepositoryErrors 确认仓储在绑定
// 阶段返回的图片错误原样透出：服务不包装、不降级，分类只由 HTTP 层统一负责。
func TestConversationService_AskConversationImageRepositoryErrors(t *testing.T) {
	tests := []struct {
		name string

		repositoryErr error
	}{
		{
			name:          "图片不存在或不属于当前用户",
			repositoryErr: repository.ErrAIImageNotFound,
		},
		{
			name:          "仓储非法输入",
			repositoryErr: repository.ErrInvalidAIImageInput,
		},
		{
			name:          "图片已过期",
			repositoryErr: repository.ErrAIImageExpired,
		},
		{
			name:          "图片不可绑定",
			repositoryErr: repository.ErrAIImageNotBindable,
		},
		{
			name:          "图片状态冲突",
			repositoryErr: repository.ErrAIImageStateConflict,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agentRunRepository := &fakeConversationAgentRunRepository{
				createErr: test.repositoryErr,
			}

			conversationService := newTestConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{
					conversation: conversationTypeFixture(
						conversationServiceUserID,
						model.ConversationTypeMain,
					),
				},
				agentRunRepository,
			)

			_, err := conversationService.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				AskConversationInput{
					RequestID: "image-repository-error",
					Content:   "图片绑定失败时错误必须原样透出。",
					ImageIDs: []string{
						conversationImageID(0),
					},
				},
			)
			if !errors.Is(err, test.repositoryErr) {
				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					test.repositoryErr,
				)
			}
			if err != test.repositoryErr {
				t.Fatalf("服务不得包装仓储错误：%v", err)
			}
		})
	}
}

// TestConversationService_RetryAgentRunImageTTL 确认重试只补上配置的绑定
// 有效期，不带任何图片编号，并且仍然恰好扣一次额度。
func TestConversationService_RetryAgentRunImageTTL(t *testing.T) {
	expected := &repository.AgentRunTurn{
		Run: model.AgentRun{
			RequestID:      "retry-image-request",
			ConversationID: conversationServiceID,
		},
	}
	agentRunRepository := &fakeConversationAgentRunRepository{
		retried: expected,

		modeByRequestID: map[string]string{
			"parent-image-request": model.AgentRunModeMain,
		},
	}
	admission := &fakeAIServiceAdmission{}
	imageOptions := ConversationImageOptions{
		MaxImagesPerMessage: 2,
		BoundTTL:            48 * time.Hour,
	}

	conversationService := newTestConversationServiceWithAdmission(
		activeConversationUserReader(model.UserRoleStudent),
		&fakeConversationRepository{},
		agentRunRepository,
		admission,
		imageOptions,
	)

	result, err := conversationService.RetryAgentRun(
		context.Background(),
		conversationServiceUserID,
		"parent-image-request",
		RetryAgentRunInput{RequestID: "retry-image-request"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result != expected {
		t.Fatal("没有返回仓储层创建的重试运行")
	}

	received := agentRunRepository.receivedRetryInput
	if received.BoundTTL != imageOptions.BoundTTL {
		t.Fatalf(
			"重试绑定有效期 = %v，期望 %v",
			received.BoundTTL,
			imageOptions.BoundTTL,
		)
	}
	if received.ParentRequestID != "parent-image-request" ||
		received.RequestID != "retry-image-request" ||
		received.UserID != conversationServiceUserID {
		t.Fatalf("重试入参不正确：%+v", received)
	}
	if admission.calls != 1 {
		t.Fatalf("新重试必须恰好扣一次额度：%d", admission.calls)
	}
}

// TestConversationService_RetryAgentRunImageRepositoryErrors 确认重试路径同样
// 原样透出仓储的图片错误：父运行图片已过期或不可绑定不会被改写成内部错误。
func TestConversationService_RetryAgentRunImageRepositoryErrors(t *testing.T) {
	tests := []struct {
		name string

		repositoryErr error
	}{
		{
			name:          "父运行图片已过期",
			repositoryErr: repository.ErrAIImageExpired,
		},
		{
			name:          "父运行图片不可绑定",
			repositoryErr: repository.ErrAIImageNotBindable,
		},
		{
			name:          "父运行图片状态冲突",
			repositoryErr: repository.ErrAIImageStateConflict,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			agentRunRepository := &fakeConversationAgentRunRepository{
				retryErr: test.repositoryErr,

				modeByRequestID: map[string]string{
					"parent-error-request": model.AgentRunModeMain,
				},
			}

			conversationService := newTestConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{},
				agentRunRepository,
			)

			_, err := conversationService.RetryAgentRun(
				context.Background(),
				conversationServiceUserID,
				"parent-error-request",
				RetryAgentRunInput{RequestID: "retry-error-request"},
			)
			if !errors.Is(err, test.repositoryErr) {
				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					test.repositoryErr,
				)
			}
			if err != test.repositoryErr {
				t.Fatalf("服务不得包装仓储错误：%v", err)
			}
		})
	}
}

// TestConversationService_RetryInputsHaveNoImageFields 确认重试入口在业务层
// 与仓储层都没有图片字段：客户端无法借重试替换、追加或删除父运行的图片。
func TestConversationService_RetryInputsHaveNoImageFields(t *testing.T) {
	inputTypes := []reflect.Type{
		reflect.TypeOf(RetryAgentRunInput{}),
		reflect.TypeOf(repository.RetryMainAgentRunInput{}),
	}

	for _, inputType := range inputTypes {
		for index := 0; index < inputType.NumField(); index++ {
			fieldName := strings.ToLower(
				inputType.Field(index).Name,
			)
			if strings.Contains(fieldName, "image") {
				t.Fatalf(
					"%s 不应包含图片字段 %s",
					inputType.Name(),
					inputType.Field(index).Name,
				)
			}
		}
	}
}

// TestConversationService_DependenciesHaveNoImageMethods 确认会话业务依赖的
// 三个接口没有被注入图片能力：图片校验与绑定只经由仓储的既有原子方法。
func TestConversationService_DependenciesHaveNoImageMethods(t *testing.T) {
	interfaceTypes := []reflect.Type{
		reflect.TypeOf((*ConversationUserReader)(nil)).Elem(),
		reflect.TypeOf((*ConversationRepository)(nil)).Elem(),
		reflect.TypeOf((*ConversationAgentRunRepository)(nil)).Elem(),
	}

	for _, interfaceType := range interfaceTypes {
		for index := 0; index < interfaceType.NumMethod(); index++ {
			methodName := interfaceType.Method(index).Name
			if strings.Contains(
				strings.ToLower(methodName),
				"image",
			) {
				t.Fatalf(
					"%s 不应新增图片方法 %s",
					interfaceType.Name(),
					methodName,
				)
			}
		}
	}
}

// TestNormalizeConversationImageIDsMaxImages 确认两件事都不依赖编号的书写形式：
// 数量上限按原始条目数判定，规范化后出现重复则一律拒绝。
func TestNormalizeConversationImageIDsMaxImages(t *testing.T) {
	first := conversationImageID(0)

	normalized, err := normalizeConversationImageIDs(
		[]string{first, strings.ToUpper(first)},
		1,
	)
	if !errors.Is(err, ErrInvalidConversationImageIDs) {
		t.Fatalf(
			"错误 = %v，期望 %v",
			err,
			ErrInvalidConversationImageIDs,
		)
	}
	if normalized != nil {
		t.Fatalf("拒绝时必须返回 nil 切片：%v", normalized)
	}

	normalized, err = normalizeConversationImageIDs(
		[]string{first, strings.ToUpper(first)},
		2,
	)
	if !errors.Is(err, ErrInvalidConversationImageIDs) {
		t.Fatalf(
			"条目数未超限但规范化后重复，错误 = %v，期望 %v",
			err,
			ErrInvalidConversationImageIDs,
		)
	}
	if normalized != nil {
		t.Fatalf("拒绝时必须返回 nil 切片：%v", normalized)
	}
}

// ---------------------------------------------------------------------------
// 任务 15 收口：Ask 重放不受当前能力开关支配；来源编号必须是通过校验的 UUID
// ---------------------------------------------------------------------------

// fakeDualPathAdmission 用固定开关回答"新能力是否可用"，并记录调用次数。
type fakeDualPathAdmission struct {
	enabled bool

	calls int
}

func (f *fakeDualPathAdmission) Enabled(userID string) bool {
	f.calls++
	return f.enabled
}

// fakeClarificationSourceReader 记录来源预检的调用与入参。
type fakeClarificationSourceReader struct {
	calls int

	receivedSourceRunID string

	err error
}

func (f *fakeClarificationSourceReader) VerifyContinuationSource(
	ctx context.Context,
	userID string,
	conversationID string,
	sourceRunID string,
) error {
	f.calls++
	f.receivedSourceRunID = sourceRunID
	return f.err
}

// TestConversationService_AskReplayIsNotRegovernedByCapability 断言一条**已存在**
// 的请求在重放时不再受当前能力开关支配：
//   - 关闭→开启：原 legacy 请求仍按持久化事实重放，不被算成新路径；
//   - 开启→关闭：原新路径请求仍能重放，不提前报能力不可用。
//
// 两种情形都必须零准入、返回原运行。
func TestConversationService_AskReplayIsNotRegovernedByCapability(t *testing.T) {
	cases := []struct {
		name string

		firstGateEnabled bool
		firstAnswerMode  *string

		secondGateEnabled bool
		secondAnswerMode  *string

		expectedDeclaredMode string
	}{
		{
			name: "关闭到开启：原 legacy 请求按持久化事实重放",

			firstGateEnabled: false,
			firstAnswerMode:  nil,

			secondGateEnabled: true,
			secondAnswerMode:  nil,

			expectedDeclaredMode: model.AnswerModeAuto,
		},
		{
			name: "开启到关闭：原新路径请求仍可重放，不报能力不可用",

			firstGateEnabled: true,
			firstAnswerMode:  conversationServiceString(model.AnswerModeConcise),

			secondGateEnabled: false,
			secondAnswerMode:  conversationServiceString(model.AnswerModeConcise),

			expectedDeclaredMode: model.AnswerModeConcise,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			repo := &fakeConversationAgentRunRepository{
				created: &repository.AgentRunTurn{
					Run: model.AgentRun{
						RequestID: "replay-request",
						Mode:      model.AgentRunModeMain,
					},
				},
			}
			admission := &fakeAIServiceAdmission{}
			gate := &fakeDualPathAdmission{enabled: testCase.firstGateEnabled}

			conversationService, err := NewConversationService(
				activeConversationUserReader(model.UserRoleStudent),
				&fakeConversationRepository{
					conversation: conversationTypeFixture(
						conversationServiceUserID,
						model.ConversationTypeMain,
					),
				},
				repo,
				admission,
				conversationImageOptionFixture(),
			)
			if err != nil {
				t.Fatal(err)
			}
			conversationService = conversationService.WithDualPathAdmission(gate)

			input := AskConversationInput{
				RequestID:  "replay-request",
				Content:    "同一次提问。",
				AnswerMode: testCase.firstAnswerMode,
			}
			if _, err := conversationService.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				input,
			); err != nil {
				t.Fatalf("首次创建失败：%v", err)
			}

			// 第二次同编号：仓储报告为已存在且归属合法 ⇒ 走重放，不跑能力准入。
			repo.modeByRequestID = map[string]string{
				"replay-request": model.AgentRunModeMain,
			}
			repo.createIsReplay = true
			gate.enabled = testCase.secondGateEnabled

			admissionsBefore := admission.calls
			result, err := conversationService.AskConversation(
				context.Background(),
				conversationServiceUserID,
				conversationServiceID,
				AskConversationInput{
					RequestID:  "replay-request",
					Content:    "同一次提问。",
					AnswerMode: testCase.secondAnswerMode,
				},
			)
			if err != nil {
				t.Fatalf("同编号重放必须成功返回原运行，实际 %v", err)
			}
			if result != repo.created {
				t.Fatal("重放必须返回既有运行")
			}
			if admission.calls != admissionsBefore {
				t.Fatalf("重放分支必须零准入，实际新增 %d", admission.calls-admissionsBefore)
			}
			if repo.receivedCreateInput.AnswerMode == nil ||
				*repo.receivedCreateInput.AnswerMode != testCase.expectedDeclaredMode {
				t.Fatalf(
					"重放必须透传**声明**的回答模式（省略按 auto 归一），实际 %v",
					repo.receivedCreateInput.AnswerMode,
				)
			}
		})
	}
}

// TestConversationService_AskReplayStillConflictsOnChangedFacts 断言重放的指纹仍然
// 生效：改了模式或来源，仓储判定冲突，服务原样返回冲突且零准入。
func TestConversationService_AskReplayStillConflictsOnChangedFacts(t *testing.T) {
	repo := &fakeConversationAgentRunRepository{
		createErr: repository.ErrAgentRunRequestConflict,
	}
	admission := &fakeAIServiceAdmission{}
	gate := &fakeDualPathAdmission{enabled: true}

	conversationService, err := NewConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		&fakeConversationRepository{
			conversation: conversationTypeFixture(
				conversationServiceUserID,
				model.ConversationTypeMain,
			),
		},
		repo,
		admission,
		conversationImageOptionFixture(),
	)
	if err != nil {
		t.Fatal(err)
	}
	conversationService = conversationService.WithDualPathAdmission(gate)

	repo.modeByRequestID = map[string]string{
		"replay-request": model.AgentRunModeMain,
	}

	_, err = conversationService.AskConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		AskConversationInput{
			RequestID:  "replay-request",
			Content:    "换了模式的同一次提问。",
			AnswerMode: conversationServiceString(model.AnswerModeDeep),
		},
	)
	if !errors.Is(err, repository.ErrAgentRunRequestConflict) {
		t.Fatalf("同编号改事实必须冲突，实际 %v", err)
	}
	if admission.calls != 0 {
		t.Fatalf("冲突分支必须零准入，实际 %d", admission.calls)
	}
}

// TestConversationService_AskRejectsIllegalSourceRunID 断言来源编号必须是合法 UUID：
// 非法值在能力查询、来源读取与仓储调用**之前**被拒绝。
func TestConversationService_AskRejectsIllegalSourceRunID(t *testing.T) {
	illegalSource := "not-a-uuid"

	repo := &fakeConversationAgentRunRepository{}
	admission := &fakeAIServiceAdmission{}
	gate := &fakeDualPathAdmission{enabled: true}
	reader := &fakeClarificationSourceReader{}

	conversationService, err := NewConversationService(
		activeConversationUserReader(model.UserRoleStudent),
		&fakeConversationRepository{
			conversation: conversationTypeFixture(
				conversationServiceUserID,
				model.ConversationTypeMain,
			),
		},
		repo,
		admission,
		conversationImageOptionFixture(),
	)
	if err != nil {
		t.Fatal(err)
	}
	conversationService = conversationService.
		WithDualPathAdmission(gate).
		WithClarificationSourceReader(reader)

	_, err = conversationService.AskConversation(
		context.Background(),
		conversationServiceUserID,
		conversationServiceID,
		AskConversationInput{
			RequestID:   "illegal-source-request",
			Content:     "带一个非法来源。",
			SourceRunID: &illegalSource,
		},
	)
	if !errors.Is(err, ErrInvalidSourceRunID) {
		t.Fatalf("非法来源编号必须返回固定错误，实际 %v", err)
	}
	if gate.calls != 0 {
		t.Fatalf("非法来源不得触发能力查询，实际 %d", gate.calls)
	}
	if reader.calls != 0 {
		t.Fatalf("非法来源不得触发来源读取，实际 %d", reader.calls)
	}
	if admission.calls != 0 {
		t.Fatalf("非法来源不得扣减额度，实际 %d", admission.calls)
	}
	if repo.createCalled || repo.continuationCalled {
		t.Fatal("非法来源不得触达仓储创建")
	}
}
