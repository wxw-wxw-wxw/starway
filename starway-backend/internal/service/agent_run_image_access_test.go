package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/storage"
)

// 本文件覆盖任务 4 内部图片访问服务的两层证据：
//  1. 单元层：绑定校验（运行、会话、消息、模式、状态、用户）、状态映射、
//     签名时间边界（剩余期限、耗时扣除、逐签复检、中途失败整批不返回地址）；
//  2. 集成层：真实 PostgreSQL（独占 schema，复用 ai_image_cleanup 集成测试
//     的八表复制与十四条集内外键清单），其中"同用户同会话内另一条已存在
//     消息的图片仍拒绝、签名调用为 0"的反例必须真实命中，缺
//     TEST_DATABASE_URL 直接失败，不许 Skip。
const agentRunImageAccessTestUserID = "11111111-1111-4111-8111-111111111111"

const agentRunImageAccessTestConversationID = "22222222-2222-4222-8222-222222222222"

const agentRunImageAccessTestRunID = "33333333-3333-4333-8333-333333333333"

const agentRunImageAccessTestMessageID = "44444444-4444-4444-8444-444444444444"

const agentRunImageAccessTestImageID = "55555555-5555-4555-8555-555555555555"

const agentRunImageAccessTestImageID2 = "66666666-6666-4666-8666-666666666666"

const agentRunImageAccessTestImageID3 = "77777777-7777-4777-8777-777777777777"

const agentRunImageAccessTestTTL = 5 * time.Minute

// agentRunImageAccessRepositoryFake 提供可编排的运行时上下文读取。
type agentRunImageAccessRepositoryFake struct {
	context *repository.AgentRunRuntimeContext

	err error

	calls int

	gotUserID string

	gotRequestID string

	onCall func()
}

func (f *agentRunImageAccessRepositoryFake) GetRuntimeContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*repository.AgentRunRuntimeContext, error) {

	f.calls++

	f.gotUserID = userID
	f.gotRequestID = requestID

	if f.onCall != nil {
		f.onCall()
	}

	if f.err != nil {
		return nil, f.err
	}

	return f.context, nil
}

// agentRunImageAccessSignerFake 记录每一次签名输入。
type agentRunImageAccessSignerFake struct {
	calls int

	inputs []storage.PresignInternalReadInput

	// errOnCall 是第几次调用（从 1 开始）返回错误；0 表示从不失败。
	errOnCall int

	onCall func(callIndex int)
}

func (f *agentRunImageAccessSignerFake) PresignInternalRead(
	ctx context.Context,
	input storage.PresignInternalReadInput,
) (string, error) {

	f.calls++
	f.inputs = append(f.inputs, input)

	if f.onCall != nil {
		f.onCall(f.calls)
	}

	if f.errOnCall != 0 && f.calls == f.errOnCall {
		return "", errors.New("签名器故障")
	}

	return "https://storage.invalid/" + input.ObjectKey + "?signature=test", nil
}

// agentRunImageAccessTestClock 是可控的本机时钟。
type agentRunImageAccessTestClock struct {
	current time.Time
}

func (c *agentRunImageAccessTestClock) now() time.Time {
	return c.current
}

// newAgentRunImageAccessTestImage 构造一张固定形状的图片行。
func newAgentRunImageAccessTestImage(
	id string,
	status string,
	objectKey *string,
	expiresAt time.Time,
	fillByte byte,
) model.AIImage {

	sha256 := make([]byte, 32)
	for index := range sha256 {
		sha256[index] = fillByte
	}

	return model.AIImage{
		ID: id,

		ObjectKey: objectKey,

		MIMEType: "image/png",

		SizeBytes: 2048,

		Width: 640,

		Height: 480,

		SHA256: sha256,

		Status: status,

		ExpiresAt: expiresAt,
	}
}

// newAgentRunImageAccessTestContext 构造一次合法的运行时上下文。
func newAgentRunImageAccessTestContext(
	observedAt time.Time,
	expiresAt time.Time,
) *repository.AgentRunRuntimeContext {

	objectKeyA := "t4access/key-a.png"
	objectKeyB := "t4access/key-b.png"

	return &repository.AgentRunRuntimeContext{
		Turn: repository.AgentRunTurn{
			UserMessage: model.Message{ID: agentRunImageAccessTestMessageID},

			Run: model.AgentRun{
				ID: agentRunImageAccessTestRunID,

				ConversationID: agentRunImageAccessTestConversationID,

				UserMessageID: stringPointerOrNil(agentRunImageAccessTestMessageID),

				Mode: model.AgentRunModeMain,

				Status: model.AgentRunStatusRunning,
			},

			Images: []model.AIImage{
				newAgentRunImageAccessTestImage(
					agentRunImageAccessTestImageID,
					model.AIImageStatusReady,
					&objectKeyA,
					expiresAt,
					0x11,
				),
				newAgentRunImageAccessTestImage(
					agentRunImageAccessTestImageID2,
					model.AIImageStatusReady,
					&objectKeyB,
					expiresAt,
					0x22,
				),
			},
		},

		UserID: agentRunImageAccessTestUserID,

		UserRole: "student",

		UserStatus: model.UserStatusActive,

		ObservedAt: observedAt,
	}
}

// stringPointerOrNil 返回字符串取值的地址。
func stringPointerOrNil(value string) *string {
	return &value
}

// newAgentRunImageAccessTestInput 构造一次默认合法的服务入参。
func newAgentRunImageAccessTestInput(
	imageIDs ...string,
) AgentRunImageAccessInput {

	return AgentRunImageAccessInput{
		UserID: agentRunImageAccessTestUserID,

		ConversationID: agentRunImageAccessTestConversationID,

		RunID: agentRunImageAccessTestRunID,

		RequestID: "t4acc-request",

		MessageID: agentRunImageAccessTestMessageID,

		ImageIDs: imageIDs,
	}
}

// newAgentRunImageAccessTestService 组装带假依赖的服务。
func newAgentRunImageAccessTestService(
	repo *agentRunImageAccessRepositoryFake,
	signer *agentRunImageAccessSignerFake,
	clock *agentRunImageAccessTestClock,
) *AgentRunImageAccessService {

	service := NewAgentRunImageAccessService(
		repo,
		signer,
		AgentRunImageAccessOptions{
			InternalReadTTL: agentRunImageAccessTestTTL,
		},
	)

	if clock != nil {
		service.now = clock.now
	}

	return service
}

func TestAgentRunImageAccessService_RejectsMissingDependencies(
	t *testing.T,
) {
	repo := &agentRunImageAccessRepositoryFake{}
	signer := &agentRunImageAccessSignerFake{}

	cases := []struct {
		name string

		service *AgentRunImageAccessService
	}{
		{
			name:    "仓储为空",
			service: NewAgentRunImageAccessService(nil, signer, AgentRunImageAccessOptions{InternalReadTTL: agentRunImageAccessTestTTL}),
		},
		{
			name:    "签名器为空",
			service: NewAgentRunImageAccessService(repo, nil, AgentRunImageAccessOptions{InternalReadTTL: agentRunImageAccessTestTTL}),
		},
		{
			name:    "读取期限为零",
			service: NewAgentRunImageAccessService(repo, signer, AgentRunImageAccessOptions{}),
		},
		{
			name:    "读取期限为负",
			service: NewAgentRunImageAccessService(repo, signer, AgentRunImageAccessOptions{InternalReadTTL: -time.Second}),
		},
		{
			name:    "服务为空指针",
			service: (*AgentRunImageAccessService)(nil),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := testCase.service.CheckAccess(
				context.Background(),
				newAgentRunImageAccessTestInput(agentRunImageAccessTestImageID),
			)

			if !errors.Is(err, ErrAgentRunImageAccessUnavailable) {
				t.Fatalf("必须失败关闭为依赖不可用：实际 %v", err)
			}

			if result != nil {
				t.Fatal("失败时不得返回结果")
			}
		})
	}
}

func TestAgentRunImageAccessService_RejectsInvalidImageIDCounts(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	cases := []struct {
		name string

		imageIDs []string
	}{
		{
			name:     "一张都没有",
			imageIDs: []string{},
		},
		{
			name: "超过三张",
			imageIDs: []string{
				agentRunImageAccessTestImageID,
				agentRunImageAccessTestImageID2,
				"77777777-7777-4777-8777-777777777777",
				"88888888-8888-4888-8888-888888888888",
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			repo := &agentRunImageAccessRepositoryFake{
				context: newAgentRunImageAccessTestContext(
					observedAt,
					observedAt.Add(time.Hour),
				),
			}

			signer := &agentRunImageAccessSignerFake{}

			service := newAgentRunImageAccessTestService(repo, signer, nil)

			result, err := service.CheckAccess(
				context.Background(),
				newAgentRunImageAccessTestInput(testCase.imageIDs...),
			)

			if !errors.Is(err, ErrAgentRunImageAccessDenied) {
				t.Fatalf("非法图片数量必须拒绝：实际 %v", err)
			}

			if result != nil {
				t.Fatal("拒绝时不得返回结果")
			}

			if signer.calls != 0 {
				t.Fatalf("拒绝时不得签名：实际 %d 次", signer.calls)
			}
		})
	}
}

func TestAgentRunImageAccessService_RejectsBindingMismatches(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	mutate := map[string]func(*repository.AgentRunRuntimeContext){
		"运行编号不符": func(value *repository.AgentRunRuntimeContext) {
			value.Turn.Run.ID = "77777777-7777-4777-8777-777777777777"
		},
		"会话编号不符": func(value *repository.AgentRunRuntimeContext) {
			value.Turn.Run.ConversationID = "77777777-7777-4777-8777-777777777777"
		},
		"消息编号不符": func(value *repository.AgentRunRuntimeContext) {
			value.Turn.UserMessage.ID = "77777777-7777-4777-8777-777777777777"
		},
		"旁路运行": func(value *repository.AgentRunRuntimeContext) {
			value.Turn.Run.Mode = model.AgentRunModeSide
		},
		"运行已完成": func(value *repository.AgentRunRuntimeContext) {
			value.Turn.Run.Status = model.AgentRunStatusCompleted
		},
		"运行已取消": func(value *repository.AgentRunRuntimeContext) {
			value.Turn.Run.Status = model.AgentRunStatusCancelled
		},
		"用户已停用": func(value *repository.AgentRunRuntimeContext) {
			value.UserStatus = "disabled"
		},
	}

	for name, mutateContext := range mutate {
		t.Run(name, func(t *testing.T) {
			contextValue := newAgentRunImageAccessTestContext(
				observedAt,
				observedAt.Add(time.Hour),
			)

			mutateContext(contextValue)

			repo := &agentRunImageAccessRepositoryFake{context: contextValue}

			signer := &agentRunImageAccessSignerFake{}

			service := newAgentRunImageAccessTestService(repo, signer, nil)

			result, err := service.CheckAccess(
				context.Background(),
				newAgentRunImageAccessTestInput(agentRunImageAccessTestImageID),
			)

			if !errors.Is(err, ErrAgentRunImageAccessDenied) {
				t.Fatalf("绑定不符必须拒绝：实际 %v", err)
			}

			if result != nil {
				t.Fatal("拒绝时不得返回结果")
			}

			if signer.calls != 0 {
				t.Fatalf("拒绝时不得签名：实际 %d 次", signer.calls)
			}
		})
	}
}

func TestAgentRunImageAccessService_MapsRepositoryFailures(
	t *testing.T,
) {
	cases := []struct {
		name string

		repoErr error

		context *repository.AgentRunRuntimeContext

		expected error
	}{
		{
			name: "运行不存在或不属于该用户",

			repoErr: repository.ErrAgentRunNotFound,

			expected: ErrAgentRunImageAccessDenied,
		},
		{
			name: "仓储读取失败",

			repoErr: errors.New("数据库故障"),

			expected: ErrAgentRunImageAccessUnavailable,
		},
		{
			name: "仓储返回空上下文",

			context: nil,

			expected: ErrAgentRunImageAccessUnavailable,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			repo := &agentRunImageAccessRepositoryFake{
				context: testCase.context,
				err:     testCase.repoErr,
			}

			signer := &agentRunImageAccessSignerFake{}

			service := newAgentRunImageAccessTestService(repo, signer, nil)

			result, err := service.CheckAccess(
				context.Background(),
				newAgentRunImageAccessTestInput(agentRunImageAccessTestImageID),
			)

			if !errors.Is(err, testCase.expected) {
				t.Fatalf(
					"错误分类不符：期望 %v，实际 %v",
					testCase.expected,
					err,
				)
			}

			if result != nil {
				t.Fatal("失败时不得返回结果")
			}

			if signer.calls != 0 {
				t.Fatalf("失败时不得签名：实际 %d 次", signer.calls)
			}
		})
	}
}

func TestAgentRunImageAccessService_RejectsUnboundImage(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	repo := &agentRunImageAccessRepositoryFake{
		context: newAgentRunImageAccessTestContext(
			observedAt,
			observedAt.Add(time.Hour),
		),
	}

	signer := &agentRunImageAccessSignerFake{}

	service := newAgentRunImageAccessTestService(repo, signer, nil)

	result, err := service.CheckAccess(
		context.Background(),
		newAgentRunImageAccessTestInput(
			"99999999-9999-4999-8999-999999999999",
		),
	)

	if !errors.Is(err, ErrAgentRunImageAccessDenied) {
		t.Fatalf("未绑定图片必须拒绝：实际 %v", err)
	}

	if result != nil || signer.calls != 0 {
		t.Fatal("拒绝时不得返回结果也不得签名")
	}
}

func TestAgentRunImageAccessService_MapsImageStates(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	deletePendingKey := "t4access/pending.png"

	deletedKeyCleared := ""

	futureExpiry := observedAt.Add(time.Hour)

	cases := []struct {
		name string

		image model.AIImage

		expectedState string
	}{
		{
			name: "ready 且对象键与期限完整",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				model.AIImageStatusReady,
				stringPointerOrNil("t4access/ready.png"),
				futureExpiry,
				0x11,
			),

			expectedState: AgentRunImageAccessStateAccessible,
		},
		{
			name: "ready 但保留期已过",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				model.AIImageStatusReady,
				stringPointerOrNil("t4access/expired.png"),
				observedAt,
				0x11,
			),

			expectedState: AgentRunImageAccessStateDeletePending,
		},
		{
			name: "ready 但对象键为空指针",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				model.AIImageStatusReady,
				nil,
				futureExpiry,
				0x11,
			),

			expectedState: AgentRunImageAccessStateDeletePending,
		},
		{
			name: "ready 但对象键为空串",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				model.AIImageStatusReady,
				&deletedKeyCleared,
				futureExpiry,
				0x11,
			),

			expectedState: AgentRunImageAccessStateDeletePending,
		},
		{
			name: "delete_pending 按延迟删除上报",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				model.AIImageStatusDeletePending,
				&deletePendingKey,
				futureExpiry,
				0x11,
			),

			expectedState: AgentRunImageAccessStateDeletePending,
		},
		{
			name: "deleting 按延迟删除上报",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				model.AIImageStatusDeleting,
				&deletePendingKey,
				futureExpiry,
				0x11,
			),

			expectedState: AgentRunImageAccessStateDeletePending,
		},
		{
			name: "deleted 上报为已删除",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				model.AIImageStatusDeleted,
				nil,
				futureExpiry,
				0x11,
			),

			expectedState: AgentRunImageAccessStateDeleted,
		},
		{
			name: "未知状态按不可用失败关闭",

			image: newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID,
				"shredded",
				stringPointerOrNil("t4access/unknown.png"),
				futureExpiry,
				0x11,
			),

			expectedState: AgentRunImageAccessStateDeletePending,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			contextValue := newAgentRunImageAccessTestContext(
				observedAt,
				futureExpiry,
			)

			image := testCase.image
			contextValue.Turn.Images = []model.AIImage{
				newAgentRunImageAccessTestImage(
					agentRunImageAccessTestImageID2,
					model.AIImageStatusReady,
					stringPointerOrNil("t4access/other.png"),
					futureExpiry,
					0x22,
				),
				image,
			}

			repo := &agentRunImageAccessRepositoryFake{context: contextValue}

			signer := &agentRunImageAccessSignerFake{}

			service := newAgentRunImageAccessTestService(repo, signer, nil)

			result, err := service.CheckAccess(
				context.Background(),
				newAgentRunImageAccessTestInput(agentRunImageAccessTestImageID),
			)

			if err != nil {
				t.Fatalf("状态映射查询不应失败：%v", err)
			}

			if result == nil || len(result.Images) != 1 {
				t.Fatal("应返回一条图片事实")
			}

			grant := result.Images[0]

			if grant.State != testCase.expectedState {
				t.Fatalf(
					"状态映射不符：期望 %q，实际 %q",
					testCase.expectedState,
					grant.State,
				)
			}

			// ordinal 是消息绑定事实，来自 turn 内位置（这里排第二）。
			if grant.Ordinal != 2 {
				t.Fatalf("ordinal 应取绑定位置：期望 2，实际 %d", grant.Ordinal)
			}

			if grant.ImageID != agentRunImageAccessTestImageID {
				t.Fatalf("image_id 不符：实际 %q", grant.ImageID)
			}

			if grant.SHA256 != strings.Repeat(
				hex.EncodeToString([]byte{0x11}),
				32,
			) {
				t.Fatalf("sha256 应为小写十六进制：实际 %q", grant.SHA256)
			}

			if grant.MIMEType != "image/png" ||
				grant.SizeBytes != 2048 ||
				grant.Width != 640 ||
				grant.Height != 480 {
				t.Fatalf("元数据应原样透传：实际 %+v", grant)
			}

			if grant.FetchURL != nil || grant.URLExpiresAt != nil {
				t.Fatal("非续签响应不得携带签名地址")
			}

			if signer.calls != 0 {
				t.Fatalf("非续签不得签名：实际 %d 次", signer.calls)
			}
		})
	}
}

func TestAgentRunImageAccessService_SignsAccessibleImages(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	clock := &agentRunImageAccessTestClock{current: observedAt}

	contextValue := newAgentRunImageAccessTestContext(
		observedAt,
		observedAt.Add(150*time.Second),
	)

	// 第二张的剩余期限带小数：签名期限必须向下取整到秒。
	contextValue.Turn.Images[1].ExpiresAt = observedAt.Add(
		90700 * time.Millisecond,
	)

	repo := &agentRunImageAccessRepositoryFake{context: contextValue}

	signer := &agentRunImageAccessSignerFake{}

	service := newAgentRunImageAccessTestService(repo, signer, clock)

	input := newAgentRunImageAccessTestInput(
		agentRunImageAccessTestImageID,
		agentRunImageAccessTestImageID2,
	)
	input.Renew = true

	result, err := service.CheckAccess(context.Background(), input)

	if err != nil {
		t.Fatalf("合法续签不应失败：%v", err)
	}

	if !result.ObservedAt.Equal(observedAt) {
		t.Fatalf("observed_at 应原样透传：实际 %s", result.ObservedAt)
	}

	if len(result.Images) != 2 {
		t.Fatalf("应返回两条图片：实际 %d", len(result.Images))
	}

	if signer.calls != 2 {
		t.Fatalf("每张图片各签一次：实际 %d 次", signer.calls)
	}

	if signer.inputs[0].ObjectKey != "t4access/key-a.png" ||
		signer.inputs[0].Expires != 150*time.Second {
		t.Fatalf(
			"第一张签名期限应为剩余期限 150s：实际 %+v",
			signer.inputs[0],
		)
	}

	if signer.inputs[1].ObjectKey != "t4access/key-b.png" ||
		signer.inputs[1].Expires != 90*time.Second {
		t.Fatalf(
			"第二张签名期限应为向下取整后的 90s：实际 %+v",
			signer.inputs[1],
		)
	}

	for index, grant := range result.Images {
		if grant.State != AgentRunImageAccessStateAccessible {
			t.Fatalf("续签图片必须是 accessible：实际 %q", grant.State)
		}

		if grant.Ordinal != index+1 {
			t.Fatalf("ordinal 不符：期望 %d，实际 %d", index+1, grant.Ordinal)
		}

		if grant.FetchURL == nil || *grant.FetchURL == "" {
			t.Fatal("续签图片必须带签名地址")
		}

		if grant.URLExpiresAt == nil {
			t.Fatal("续签图片必须带地址到期时间")
		}

		if !grant.URLExpiresAt.Truncate(time.Second).Equal(*grant.URLExpiresAt) {
			t.Fatalf("地址到期时间必须是整秒：实际 %s", grant.URLExpiresAt)
		}

		if !grant.URLExpiresAt.After(observedAt) {
			t.Fatal("地址到期时间必须晚于观察时间")
		}

		if grant.URLExpiresAt.Sub(observedAt) > agentRunImageAccessTestTTL {
			t.Fatalf(
				"地址期限不得超过读取期限：实际 %s",
				grant.URLExpiresAt.Sub(observedAt),
			)
		}
	}

	expectedFirstExpiry := observedAt.Truncate(time.Second).Add(150 * time.Second)
	if !result.Images[0].URLExpiresAt.Equal(expectedFirstExpiry) {
		t.Fatalf(
			"第一张地址到期应为 t_sign + 150s：期望 %s，实际 %s",
			expectedFirstExpiry,
			result.Images[0].URLExpiresAt,
		)
	}
}

func TestAgentRunImageAccessService_RenewRequiresAllAccessible(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	contextValue := newAgentRunImageAccessTestContext(
		observedAt,
		observedAt.Add(time.Hour),
	)

	contextValue.Turn.Images[1].Status = model.AIImageStatusDeleted
	contextValue.Turn.Images[1].ObjectKey = nil

	repo := &agentRunImageAccessRepositoryFake{context: contextValue}

	signer := &agentRunImageAccessSignerFake{}

	service := newAgentRunImageAccessTestService(repo, signer, nil)

	input := newAgentRunImageAccessTestInput(
		agentRunImageAccessTestImageID,
		agentRunImageAccessTestImageID2,
	)
	input.Renew = true

	result, err := service.CheckAccess(context.Background(), input)

	if !errors.Is(err, ErrAgentRunImageAccessDenied) {
		t.Fatalf("有图片不可访问时整批拒绝：实际 %v", err)
	}

	if result != nil {
		t.Fatal("拒绝时不得返回部分结果")
	}

	if signer.calls != 0 {
		t.Fatalf("拒绝时必须零签名：实际 %d 次", signer.calls)
	}
}

func TestAgentRunImageAccessService_FailsClosedWhenRetentionLapsed(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	cases := []struct {
		name string

		expiresAt time.Time

		expected error
	}{
		{
			name: "保留期恰好等于观察时间",

			expiresAt: observedAt,

			// 保留期已到：状态映射先折叠为不可访问，整批拒绝（不是签名失败）。
			expected: ErrAgentRunImageAccessDenied,
		},
		{
			name: "保留期已过",

			expiresAt: observedAt.Add(-time.Second),

			expected: ErrAgentRunImageAccessDenied,
		},
		{
			name: "剩余不足一秒向下取整为零",

			expiresAt: observedAt.Add(500 * time.Millisecond),

			// 状态仍算可访问，但签名期限向下取整到 0 秒：失败关闭，
			// 不向上取整扩大权限期限。
			expected: ErrAgentRunImageAccessUnavailable,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			contextValue := newAgentRunImageAccessTestContext(
				observedAt,
				observedAt.Add(time.Hour),
			)

			contextValue.Turn.Images[0].ExpiresAt = testCase.expiresAt

			repo := &agentRunImageAccessRepositoryFake{context: contextValue}

			signer := &agentRunImageAccessSignerFake{}

			service := newAgentRunImageAccessTestService(repo, signer, nil)

			input := newAgentRunImageAccessTestInput(agentRunImageAccessTestImageID)
			input.Renew = true

			result, err := service.CheckAccess(context.Background(), input)

			if !errors.Is(err, testCase.expected) {
				t.Fatalf(
					"失败关闭分类不符：期望 %v，实际 %v",
					testCase.expected,
					err,
				)
			}

			if result != nil {
				t.Fatal("失败时不得返回结果")
			}

			if signer.calls != 0 {
				t.Fatalf("失败关闭时不得签名：实际 %d 次", signer.calls)
			}
		})
	}
}

func TestAgentRunImageAccessService_DeductsElapsedTime(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	clock := &agentRunImageAccessTestClock{current: observedAt}

	contextValue := newAgentRunImageAccessTestContext(
		observedAt,
		observedAt.Add(90*time.Second),
	)

	repo := &agentRunImageAccessRepositoryFake{
		context: contextValue,

		// 读取上下文本身耗时 30 秒：签名期限必须从剩余期限里扣掉。
		onCall: func() {
			clock.current = clock.current.Add(30 * time.Second)
		},
	}

	signer := &agentRunImageAccessSignerFake{}

	service := newAgentRunImageAccessTestService(repo, signer, clock)

	input := newAgentRunImageAccessTestInput(agentRunImageAccessTestImageID)
	input.Renew = true

	result, err := service.CheckAccess(context.Background(), input)

	if err != nil {
		t.Fatalf("合法续签不应失败：%v", err)
	}

	if signer.calls != 1 {
		t.Fatalf("应签名一次：实际 %d 次", signer.calls)
	}

	if signer.inputs[0].Expires != 60*time.Second {
		t.Fatalf(
			"签名期限应扣除已耗时：期望 60s，实际 %s",
			signer.inputs[0].Expires,
		)
	}

	expectedExpiry := observedAt.
		Add(30 * time.Second).
		Truncate(time.Second).
		Add(60 * time.Second)

	if result == nil || len(result.Images) != 1 ||
		!result.Images[0].URLExpiresAt.Equal(expectedExpiry) {
		t.Fatalf(
			"地址到期应为签名时刻加扣除后的期限：期望 %s，实际 %+v",
			expectedExpiry,
			result.Images[0].URLExpiresAt,
		)
	}
}

func TestAgentRunImageAccessService_DiscardsBatchWhenSignatureFails(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	setup := func(
		signer *agentRunImageAccessSignerFake,
		secondExpiry time.Time,
	) *AgentRunImageAccessService {

		contextValue := newAgentRunImageAccessTestContext(
			observedAt,
			observedAt.Add(time.Hour),
		)

		contextValue.Turn.Images[1].ExpiresAt = secondExpiry

		repo := &agentRunImageAccessRepositoryFake{context: contextValue}

		return newAgentRunImageAccessTestService(repo, signer, nil)
	}

	input := func() AgentRunImageAccessInput {
		value := newAgentRunImageAccessTestInput(
			agentRunImageAccessTestImageID,
			agentRunImageAccessTestImageID2,
		)
		value.Renew = true

		return value
	}

	t.Run("第一张就签名失败", func(t *testing.T) {
		signer := &agentRunImageAccessSignerFake{errOnCall: 1}

		service := setup(signer, observedAt.Add(time.Hour))

		result, err := service.CheckAccess(context.Background(), input())

		if !errors.Is(err, ErrAgentRunImageAccessUnavailable) {
			t.Fatalf("签名失败必须依赖不可用：实际 %v", err)
		}

		if result != nil {
			t.Fatal("失败时不得返回部分地址")
		}

		if signer.calls != 1 {
			t.Fatalf("应只尝试一次签名：实际 %d 次", signer.calls)
		}
	})

	t.Run("第二张签名失败", func(t *testing.T) {
		signer := &agentRunImageAccessSignerFake{errOnCall: 2}

		service := setup(signer, observedAt.Add(time.Hour))

		result, err := service.CheckAccess(context.Background(), input())

		if !errors.Is(err, ErrAgentRunImageAccessUnavailable) {
			t.Fatalf("签名失败必须依赖不可用：实际 %v", err)
		}

		if result != nil {
			t.Fatal("已签地址必须整批丢弃")
		}

		if signer.calls != 2 {
			t.Fatalf("应尝试两次签名：实际 %d 次", signer.calls)
		}
	})

	t.Run("签名期间第二张剩余期限耗尽", func(t *testing.T) {
		clock := &agentRunImageAccessTestClock{current: observedAt}

		signer := &agentRunImageAccessSignerFake{
			// 每次签名耗时 60 秒：第二张的剩余期限只有 50 秒。
			onCall: func(callIndex int) {
				clock.current = clock.current.Add(60 * time.Second)
			},
		}

		contextValue := newAgentRunImageAccessTestContext(
			observedAt,
			observedAt.Add(time.Hour),
		)

		contextValue.Turn.Images[1].ExpiresAt = observedAt.Add(50 * time.Second)

		repo := &agentRunImageAccessRepositoryFake{context: contextValue}

		service := newAgentRunImageAccessTestService(repo, signer, clock)

		result, err := service.CheckAccess(context.Background(), input())

		if !errors.Is(err, ErrAgentRunImageAccessUnavailable) {
			t.Fatalf("逐签复检失败必须依赖不可用：实际 %v", err)
		}

		if result != nil {
			t.Fatal("已签地址必须整批丢弃")
		}

		if signer.calls != 1 {
			t.Fatalf(
				"第二张必须在签名前复检失败：实际签名 %d 次",
				signer.calls,
			)
		}
	})
}

func TestAgentRunImageAccessService_RejectsOutOfOrderAndKeepsBoundOrdinals(
	t *testing.T,
) {
	observedAt := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)

	// 倒序请求：整批拒绝，且拒绝发生在任何签名调用之前（签名 0 次）。
	t.Run("倒序整批拒绝且零签名", func(t *testing.T) {
		repo := &agentRunImageAccessRepositoryFake{
			context: newAgentRunImageAccessTestContext(
				observedAt,
				observedAt.Add(time.Hour),
			),
		}

		signer := &agentRunImageAccessSignerFake{}

		service := newAgentRunImageAccessTestService(repo, signer, nil)

		input := newAgentRunImageAccessTestInput(
			agentRunImageAccessTestImageID2,
			agentRunImageAccessTestImageID,
		)
		input.Renew = true

		result, err := service.CheckAccess(context.Background(), input)

		if !errors.Is(err, ErrAgentRunImageAccessDenied) {
			t.Fatalf("倒序请求必须整批拒绝：实际 err=%v", err)
		}

		if result != nil {
			t.Fatalf("拒绝时不得返回任何结果：实际 %+v", result)
		}

		if repo.calls != 1 {
			t.Fatalf("应有且只有一次上下文读取：实际 %d", repo.calls)
		}

		if signer.calls != 0 {
			t.Fatalf("倒序拒绝必须零签名：实际 %d", signer.calls)
		}
	})

	// 合法子集（绑定的第 1、3 张）：ordinal 来自消息绑定位置，
	// 不按请求下标重新编号。
	t.Run("合法子集保留原绑定 ordinal", func(t *testing.T) {
		runtimeContext := newAgentRunImageAccessTestContext(
			observedAt,
			observedAt.Add(time.Hour),
		)

		objectKeyC := "t4access/key-c.png"

		runtimeContext.Turn.Images = append(
			runtimeContext.Turn.Images,
			newAgentRunImageAccessTestImage(
				agentRunImageAccessTestImageID3,
				model.AIImageStatusReady,
				&objectKeyC,
				observedAt.Add(time.Hour),
				0x33,
			),
		)

		repo := &agentRunImageAccessRepositoryFake{context: runtimeContext}

		signer := &agentRunImageAccessSignerFake{}

		service := newAgentRunImageAccessTestService(repo, signer, nil)

		input := newAgentRunImageAccessTestInput(
			agentRunImageAccessTestImageID,
			agentRunImageAccessTestImageID3,
		)
		input.Renew = true

		result, err := service.CheckAccess(context.Background(), input)

		if err != nil {
			t.Fatalf("升序子集是合法请求：%v", err)
		}

		if len(result.Images) != 2 {
			t.Fatalf("应返回两条图片：实际 %d", len(result.Images))
		}

		if result.Images[0].ImageID != agentRunImageAccessTestImageID ||
			result.Images[0].Ordinal != 1 {
			t.Fatalf("第一条应保持原绑定位置 1：实际 %+v", result.Images[0])
		}

		if result.Images[1].ImageID != agentRunImageAccessTestImageID3 ||
			result.Images[1].Ordinal != 3 {
			t.Fatalf(
				"第二条必须保留原绑定位置 3（不得重新编号为 2）：实际 %+v",
				result.Images[1],
			)
		}

		if signer.calls != 2 {
			t.Fatalf("升序子集应逐张签名：实际 %d", signer.calls)
		}

		if signer.inputs[0].ObjectKey != "t4access/key-a.png" ||
			signer.inputs[1].ObjectKey != objectKeyC {
			t.Fatalf(
				"签名必须与所选图片一一对应：实际 %+v",
				signer.inputs,
			)
		}
	})
}

// ===== 真实 PostgreSQL 集成层 =====
//
// 隔离方案复用同包 ai_image_cleanup 集成测试的表清单与集内外键清单：
// 复制八张表、补 14 条集内外键、连接池 search_path 只指向本用例 schema，
// 绝不触碰测试库 public 数据。缺 TEST_DATABASE_URL 直接 t.Fatalf：任务 4
// 的绑定反例必须真实命中，不许 Skip。
const agentRunImageAccessIntegrationSchemaPrefix = "t4access_"

// agentRunImageAccessIntegrationEnv 是一次集成用例的隔离数据库与夹具入口。
type agentRunImageAccessIntegrationEnv struct {
	schema string

	sourcePool *pgxpool.Pool

	pool *pgxpool.Pool

	repo *repository.AgentRunRepository

	userID string

	strangerUserID string

	conversationID string

	messageAID string

	messageBID string

	runID string

	runRequestID string

	imageAID string

	imageBID string

	imageCID string

	imageDID string

	imageAObjectKey string

	imageASHA256 []byte

	now time.Time
}

// insertAgentRunImageAccessIntegrationImage 写入一张图片夹具并返回编号。
func (env *agentRunImageAccessIntegrationEnv) insertImage(
	t *testing.T,
	uploadRequestID string,
	objectKey *string,
	status string,
	deleteReason *string,
	deletedAt *time.Time,
	fillByte byte,
	expiresAt time.Time,
) string {

	t.Helper()

	sha256 := make([]byte, 32)
	for index := range sha256 {
		sha256[index] = fillByte
	}

	// ai_images_state_check 要求 delete_pending / deleted 行同时携带
	// delete_after 与（delete_pending 时）next_cleanup_at，且
	// ai_images_deleted_at_check 要求 deleted_at 不早于 delete_after；
	// 夹具按状态派生这两个时间列，避免每个调用点重复拼装。
	var deleteAfter *time.Time
	var nextCleanupAt *time.Time

	switch status {
	case model.AIImageStatusDeletePending:
		deleteAfterValue := env.now.Add(-30 * time.Minute)
		deleteAfter = &deleteAfterValue
		nextCleanupValue := env.now
		nextCleanupAt = &nextCleanupValue
	case model.AIImageStatusDeleted:
		deleteAfterValue := env.now.Add(-30 * time.Minute)
		deleteAfter = &deleteAfterValue
	}

	var imageID string

	err := env.pool.QueryRow(
		context.Background(),
		`
		INSERT INTO ai_images (
			user_id,
			upload_request_id,
			object_key,
			original_filename,
			mime_type,
			size_bytes,
			width,
			height,
			sha256,
			status,
			expires_at,
			delete_reason,
			deleted_at,
			delete_after,
			next_cleanup_at,
			cleanup_attempt_count,
			created_at,
			updated_at,
			version
		)
		VALUES (
			$1::uuid,
			$2,
			$3,
			'任务4集成夹具.png',
			'image/png',
			2048,
			640,
			480,
			$4,
			$5,
			$6,
			$7,
			$8,
			$9,
			$10,
			0,
			$11,
			$11,
			1
		)
		RETURNING id::text
		`,
		env.userID,
		uploadRequestID,
		objectKey,
		sha256,
		status,
		expiresAt,
		deleteReason,
		deletedAt,
		deleteAfter,
		nextCleanupAt,
		env.now.Add(-time.Hour),
	).Scan(&imageID)

	if err != nil {
		t.Fatalf("写入图片夹具失败：%v", err)
	}

	return imageID
}

// createAgentRunImageAccessIntegrationEnv 建立隔离 schema 与全部夹具。
func createAgentRunImageAccessIntegrationEnv(
	t *testing.T,
) *agentRunImageAccessIntegrationEnv {
	t.Helper()

	databaseURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Fatal(
			"未设置 TEST_DATABASE_URL：任务 4 真实 PostgreSQL 绑定反例必须实际命中，禁止 Skip",
		)
	}

	ctx := context.Background()

	sourcePool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("建立测试库连接池失败：%v", err)
	}
	t.Cleanup(sourcePool.Close)

	schema := agentRunImageAccessIntegrationSchemaPrefix +
		aiCleanupIntegrationRandomHex(t, 6)

	statements := []string{"CREATE SCHEMA " + schema}

	for _, table := range aiCleanupIntegrationTables {
		statements = append(statements, fmt.Sprintf(
			"CREATE TABLE %s.%s (LIKE public.%s INCLUDING ALL)",
			schema,
			table,
			table,
		))
	}

	for _, template := range aiCleanupIntegrationForeignKeys {
		statements = append(statements, fmt.Sprintf(template, schema))
	}

	for _, statement := range statements {
		if _, err := sourcePool.Exec(ctx, statement); err != nil {
			t.Fatalf("搭建隔离 schema 失败：%v", err)
		}
	}

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("解析测试库连接失败：%v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("建立隔离 schema 连接池失败：%v", err)
	}

	t.Cleanup(func() {
		pool.Close()

		if _, err := sourcePool.Exec(
			context.Background(),
			"DROP SCHEMA "+schema+" CASCADE",
		); err != nil {
			t.Errorf("删除隔离 schema 失败：%v", err)
		}
	})

	var currentSchema string
	if err := pool.QueryRow(ctx, "SELECT current_schema()").Scan(&currentSchema); err != nil {
		t.Fatalf("读取当前 schema 失败：%v", err)
	}
	if currentSchema != schema {
		t.Fatalf("search_path 未生效：期望 schema=%s，实际=%s", schema, currentSchema)
	}

	env := &agentRunImageAccessIntegrationEnv{
		schema:     schema,
		sourcePool: sourcePool,
		pool:       pool,
		repo:       repository.NewAgentRunRepository(pool),
	}

	if err := pool.QueryRow(ctx, "SELECT now()").Scan(&env.now); err != nil {
		t.Fatalf("读取数据库时间失败：%v", err)
	}

	if err := pool.QueryRow(
		ctx,
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, 'student')
		RETURNING id::text
		`,
		"t4access_owner_"+aiCleanupIntegrationRandomHex(t, 4),
		"fake_hash",
	).Scan(&env.userID); err != nil {
		t.Fatalf("创建隔离用户失败：%v", err)
	}

	if err := pool.QueryRow(
		ctx,
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, 'student')
		RETURNING id::text
		`,
		"t4access_other_"+aiCleanupIntegrationRandomHex(t, 4),
		"fake_hash",
	).Scan(&env.strangerUserID); err != nil {
		t.Fatalf("创建隔离旁观用户失败：%v", err)
	}

	if err := pool.QueryRow(
		ctx,
		"INSERT INTO conversations (user_id) VALUES ($1::uuid) RETURNING id::text",
		env.userID,
	).Scan(&env.conversationID); err != nil {
		t.Fatalf("创建隔离会话失败：%v", err)
	}

	if err := pool.QueryRow(
		ctx,
		`
		INSERT INTO messages (conversation_id, sequence_number, role, content, status)
		VALUES ($1::uuid, 1, 'user', '任务4 集成夹具提问 A', 'completed')
		RETURNING id::text
		`,
		env.conversationID,
	).Scan(&env.messageAID); err != nil {
		t.Fatalf("创建消息 A 失败：%v", err)
	}

	if err := pool.QueryRow(
		ctx,
		`
		INSERT INTO messages (conversation_id, sequence_number, role, content, status)
		VALUES ($1::uuid, 3, 'user', '任务4 集成夹具提问 B', 'completed')
		RETURNING id::text
		`,
		env.conversationID,
	).Scan(&env.messageBID); err != nil {
		t.Fatalf("创建消息 B 失败：%v", err)
	}

	env.runRequestID = "t4access-run-" + aiCleanupIntegrationRandomHex(t, 6)

	if err := pool.QueryRow(
		ctx,
		`
		INSERT INTO agent_runs (
			conversation_id,
			user_message_id,
			request_id,
			status,
			mode,
			started_at
		)
		VALUES ($1::uuid, $2::uuid, $3, 'running', 'main', $4)
		RETURNING id::text
		`,
		env.conversationID,
		env.messageAID,
		env.runRequestID,
		env.now,
	).Scan(&env.runID); err != nil {
		t.Fatalf("创建运行夹具失败：%v", err)
	}

	expiresAt := env.now.Add(time.Hour)

	env.imageAObjectKey = "t4access/" + aiCleanupIntegrationRandomHex(t, 6) + ".png"
	objectKeyA := env.imageAObjectKey
	env.imageAID = env.insertImage(
		t,
		"t4access-img-a-"+aiCleanupIntegrationRandomHex(t, 4),
		&objectKeyA,
		model.AIImageStatusReady,
		nil,
		nil,
		0x11,
		expiresAt,
	)

	objectKeyB := "t4access/" + aiCleanupIntegrationRandomHex(t, 6) + ".png"
	env.imageBID = env.insertImage(
		t,
		"t4access-img-b-"+aiCleanupIntegrationRandomHex(t, 4),
		&objectKeyB,
		model.AIImageStatusReady,
		nil,
		nil,
		0x22,
		expiresAt,
	)

	objectKeyC := "t4access/" + aiCleanupIntegrationRandomHex(t, 6) + ".png"
	deleteReasonC := "任务4集成夹具延迟删除"
	env.imageCID = env.insertImage(
		t,
		"t4access-img-c-"+aiCleanupIntegrationRandomHex(t, 4),
		&objectKeyC,
		model.AIImageStatusDeletePending,
		&deleteReasonC,
		nil,
		0x33,
		expiresAt,
	)

	deleteReasonD := "任务4集成夹具墓碑"
	env.imageDID = env.insertImage(
		t,
		"t4access-img-d-"+aiCleanupIntegrationRandomHex(t, 4),
		nil,
		model.AIImageStatusDeleted,
		&deleteReasonD,
		&env.now,
		0x44,
		expiresAt,
	)

	bind := func(messageID string, imageID string, ordinal int) {
		t.Helper()

		if _, err := env.pool.Exec(
			ctx,
			`
			INSERT INTO message_images (message_id, image_id, ordinal)
			VALUES ($1::uuid, $2::uuid, $3)
			`,
			messageID,
			imageID,
			ordinal,
		); err != nil {
			t.Fatalf("绑定消息图片失败：%v", err)
		}
	}

	bind(env.messageAID, env.imageAID, 1)
	bind(env.messageAID, env.imageCID, 2)
	bind(env.messageAID, env.imageDID, 3)
	bind(env.messageBID, env.imageBID, 1)

	sha256A := make([]byte, 32)
	for index := range sha256A {
		sha256A[index] = 0x11
	}
	env.imageASHA256 = sha256A

	return env
}

// newAgentRunImageAccessIntegrationInput 构造一次集成入参。
func newAgentRunImageAccessIntegrationInput(
	env *agentRunImageAccessIntegrationEnv,
	messageID string,
	imageIDs ...string,
) AgentRunImageAccessInput {

	return AgentRunImageAccessInput{
		UserID: env.userID,

		ConversationID: env.conversationID,

		RunID: env.runID,

		RequestID: env.runRequestID,

		MessageID: messageID,

		ImageIDs: imageIDs,
	}
}

func TestAgentRunImageAccessServiceIntegration_ReportsStatesAndSigns(
	t *testing.T,
) {
	env := createAgentRunImageAccessIntegrationEnv(t)

	signer := &agentRunImageAccessSignerFake{}

	service := NewAgentRunImageAccessService(
		env.repo,
		signer,
		AgentRunImageAccessOptions{InternalReadTTL: agentRunImageAccessTestTTL},
	)

	input := newAgentRunImageAccessIntegrationInput(
		env,
		env.messageAID,
		env.imageAID,
		env.imageCID,
		env.imageDID,
	)

	result, err := service.CheckAccess(context.Background(), input)

	if err != nil {
		t.Fatalf("读取本消息绑定图片不应失败：%v", err)
	}

	if result.ObservedAt.IsZero() {
		t.Fatal("observed_at 必须来自数据库时间")
	}

	if len(result.Images) != 3 {
		t.Fatalf("应返回三条图片事实：实际 %d", len(result.Images))
	}

	expectedStates := []string{
		AgentRunImageAccessStateAccessible,
		AgentRunImageAccessStateDeletePending,
		AgentRunImageAccessStateDeleted,
	}

	for index, grant := range result.Images {
		if grant.State != expectedStates[index] {
			t.Fatalf(
				"第 %d 条状态不符：期望 %q，实际 %q",
				index,
				expectedStates[index],
				grant.State,
			)
		}

		if grant.Ordinal != index+1 {
			t.Fatalf("第 %d 条 ordinal 不符：实际 %d", index, grant.Ordinal)
		}

		if grant.FetchURL != nil || grant.URLExpiresAt != nil {
			t.Fatal("非续签响应不得携带签名地址")
		}
	}

	grantA := result.Images[0]

	if grantA.ImageID != env.imageAID {
		t.Fatalf("第一条应是最早绑定的图片：实际 %q", grantA.ImageID)
	}

	if grantA.SHA256 != hex.EncodeToString(env.imageASHA256) {
		t.Fatalf("sha256 应为数据库原始摘要的小写十六进制：实际 %q", grantA.SHA256)
	}

	if grantA.MIMEType != "image/png" ||
		grantA.SizeBytes != 2048 ||
		grantA.Width != 640 ||
		grantA.Height != 480 {
		t.Fatalf("元数据应来自数据库：实际 %+v", grantA)
	}

	if signer.calls != 0 {
		t.Fatalf("非续签不得签名：实际 %d 次", signer.calls)
	}

	// 同一批图片续签：只请求第一张，期限取读取期限。
	renewInput := newAgentRunImageAccessIntegrationInput(
		env,
		env.messageAID,
		env.imageAID,
	)
	renewInput.Renew = true

	renewed, err := service.CheckAccess(context.Background(), renewInput)

	if err != nil {
		t.Fatalf("续签不应失败：%v", err)
	}

	if signer.calls != 1 {
		t.Fatalf("续签应签名一次：实际 %d 次", signer.calls)
	}

	if signer.inputs[0].ObjectKey != env.imageAObjectKey ||
		signer.inputs[0].Expires != agentRunImageAccessTestTTL {
		t.Fatalf("签名输入不符：实际 %+v", signer.inputs[0])
	}

	grantRenewed := renewed.Images[0]

	if grantRenewed.FetchURL == nil ||
		!strings.HasPrefix(*grantRenewed.FetchURL, "https://") {
		t.Fatalf("续签必须带 http(s) 签名地址：实际 %v", grantRenewed.FetchURL)
	}

	if grantRenewed.URLExpiresAt == nil {
		t.Fatal("续签必须带地址到期时间")
	}

	if !grantRenewed.URLExpiresAt.After(renewed.ObservedAt) {
		t.Fatal("地址到期时间必须晚于观察时间")
	}

	remaining := grantRenewed.URLExpiresAt.Sub(renewed.ObservedAt)
	if remaining < agentRunImageAccessTestTTL-time.Second ||
		remaining > agentRunImageAccessTestTTL+time.Second {
		t.Fatalf(
			"地址期限应贴近读取期限：实际 %s",
			remaining,
		)
	}

	if !grantRenewed.URLExpiresAt.Truncate(time.Second).Equal(*grantRenewed.URLExpiresAt) {
		t.Fatalf("地址到期时间必须整秒：实际 %s", grantRenewed.URLExpiresAt)
	}
}

func TestAgentRunImageAccessServiceIntegration_RejectsForeignMessageImage(
	t *testing.T,
) {
	env := createAgentRunImageAccessIntegrationEnv(t)

	recorder := &agentRunImageAccessRepositoryRecorder{
		inner: env.repo,
	}

	signer := &agentRunImageAccessSignerFake{}

	service := NewAgentRunImageAccessService(
		recorder,
		signer,
		AgentRunImageAccessOptions{InternalReadTTL: agentRunImageAccessTestTTL},
	)

	// 反例：同用户、同会话内另一条已存在消息（消息 B）的图片，
	// 用它自己的绑定消息去请求本运行的访问端点 —— 必须拒绝且零签名。
	foreignInput := newAgentRunImageAccessIntegrationInput(
		env,
		env.messageBID,
		env.imageBID,
	)
	foreignInput.Renew = true

	result, err := service.CheckAccess(context.Background(), foreignInput)

	if !errors.Is(err, ErrAgentRunImageAccessDenied) {
		t.Fatalf("外消息图片必须拒绝：实际 %v", err)
	}

	if result != nil {
		t.Fatal("拒绝时不得返回结果")
	}

	// 反例必须"真实命中"：上下文读取成功、消息 A 的绑定图片正是
	// 夹具中的三张，图片 B 不在其中。
	if recorder.calls != 1 || recorder.errs[0] != nil {
		t.Fatalf(
			"上下文读取应真实成功：calls=%d errs=%v",
			recorder.calls,
			recorder.errs,
		)
	}

	if recorder.contexts[0] == nil {
		t.Fatal("上下文读取应返回真实数据")
	}

	turnImages := recorder.contexts[0].Turn.Images
	if len(turnImages) != 3 {
		t.Fatalf("消息 A 应绑定三张图片：实际 %d", len(turnImages))
	}

	for _, image := range turnImages {
		if image.ID == env.imageBID {
			t.Fatal("消息 B 的图片不得出现在消息 A 的绑定里")
		}
	}

	if signer.calls != 0 {
		t.Fatalf("反例必须零签名：实际 %d 次", signer.calls)
	}

	// 反例图片本身确实存在且 ready、绑定在消息 B 上：拒绝不是因为数据缺失。
	var status string
	var boundMessageID string

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT image.status, message_image.message_id::text
		FROM ai_images AS image
		INNER JOIN message_images AS message_image
			ON message_image.image_id = image.id
		WHERE image.id = $1::uuid
		`,
		env.imageBID,
	).Scan(&status, &boundMessageID); err != nil {
		t.Fatalf("读取反例图片事实失败：%v", err)
	}

	if status != model.AIImageStatusReady || boundMessageID != env.messageBID {
		t.Fatalf(
			"反例图片应是 ready 且绑定消息 B：实际 status=%s message=%s",
			status,
			boundMessageID,
		)
	}

	// 另一条消息编号请求消息 A 的图片同样拒绝：运行绑定消息就是消息 A。
	otherBinding := newAgentRunImageAccessIntegrationInput(
		env,
		env.messageAID,
		env.imageBID,
	)
	otherBinding.Renew = false

	result, err = service.CheckAccess(context.Background(), otherBinding)

	if !errors.Is(err, ErrAgentRunImageAccessDenied) || result != nil {
		t.Fatalf("消息 A 下请求图片 B 必须拒绝：实际 err=%v", err)
	}

	if signer.calls != 0 {
		t.Fatalf("反例必须零签名：实际 %d 次", signer.calls)
	}

	// 正向对照：同一调用形状换成本消息自己的图片即成功。
	positiveInput := newAgentRunImageAccessIntegrationInput(
		env,
		env.messageAID,
		env.imageAID,
	)
	positiveInput.Renew = true

	positive, err := service.CheckAccess(context.Background(), positiveInput)

	if err != nil {
		t.Fatalf("正向对照应成功：%v", err)
	}

	if positive.Images[0].FetchURL == nil {
		t.Fatal("正向对照应拿到签名地址")
	}

	if signer.calls != 1 {
		t.Fatalf("正向对照应只签名一次：实际 %d 次", signer.calls)
	}
}

func TestAgentRunImageAccessServiceIntegration_RejectsOtherOwner(
	t *testing.T,
) {
	env := createAgentRunImageAccessIntegrationEnv(t)

	signer := &agentRunImageAccessSignerFake{}

	service := NewAgentRunImageAccessService(
		env.repo,
		signer,
		AgentRunImageAccessOptions{InternalReadTTL: agentRunImageAccessTestTTL},
	)

	input := newAgentRunImageAccessIntegrationInput(
		env,
		env.messageAID,
		env.imageAID,
	)
	input.Renew = true
	input.UserID = env.strangerUserID

	result, err := service.CheckAccess(context.Background(), input)

	if !errors.Is(err, ErrAgentRunImageAccessDenied) {
		t.Fatalf("他人运行必须拒绝：实际 %v", err)
	}

	if result != nil || signer.calls != 0 {
		t.Fatal("拒绝时不得返回结果也不得签名")
	}
}

// agentRunImageAccessRepositoryRecorder 记录真实仓储的每次读取结果。
type agentRunImageAccessRepositoryRecorder struct {
	inner AgentRunImageAccessRepository

	calls int

	contexts []*repository.AgentRunRuntimeContext

	errs []error
}

func (r *agentRunImageAccessRepositoryRecorder) GetRuntimeContext(
	ctx context.Context,
	userID string,
	requestID string,
) (*repository.AgentRunRuntimeContext, error) {

	r.calls++

	contextValue, err := r.inner.GetRuntimeContext(ctx, userID, requestID)

	r.contexts = append(r.contexts, contextValue)
	r.errs = append(r.errs, err)

	return contextValue, err
}
