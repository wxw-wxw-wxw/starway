package repository

import (
	"context" // 为会话 Pin 仓储测试提供数据库操作上下文。
	"errors"  // 判断仓储返回的稳定错误。
	"sync"    // 并发验证同一持续偏离只触发一次提醒。
	"testing" // 提供 Go 测试能力。
	"time"    // 限制并发测试的最长运行时间。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用消息角色和状态常量。
)

func TestConversationPinRepository_SetGetReplaceRemove(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)
	ctx := context.Background()

	firstMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"第一条完整解答",
		model.MessageStatusCompleted,
	)
	secondMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		2,
		model.MessageRoleAssistant,
		"第二条完整解答",
		model.MessageStatusCompleted,
	)

	created, err := repository.Set(
		ctx,
		SetConversationPinInput{
			UserID:         fixture.userID,
			ConversationID: fixture.conversationID,
			MessageID:      firstMessageID,
			MessageVersion: 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if created.Version != 1 || created.MessageID != firstMessageID {
		t.Fatal("首次固定的消息或初始版本不正确")
	}
	if created.DriftCount != 0 || created.LastDriftNoticeAt != nil {
		t.Fatal("新 Pin 的偏离状态应使用默认值")
	}

	stored, err := repository.GetByConversation(
		ctx,
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ID != created.ID || stored.MessageID != firstMessageID {
		t.Fatal("读取到的 Pin 与创建结果不一致")
	}
	cacheValue, err := repository.GetContextCacheValue(
		ctx,
		fixture.userID,
		fixture.conversationID,
		created.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if cacheValue.ID != created.ID || cacheValue.MessageID != firstMessageID ||
		cacheValue.MessageVersion != 1 || cacheValue.Version != created.Version ||
		cacheValue.MessageContent != "第一条完整解答" {
		t.Fatalf("Pin 缓存读取必须返回固定消息的精确版本正文：%+v", cacheValue)
	}

	_, err = pool.Exec(
		ctx,
		`
		UPDATE conversation_pins
		SET
			drift_count = 2,
			last_drift_notice_at = updated_at
		WHERE conversation_id = $1::uuid
		`,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatal(err)
	}

	replaced, err := repository.Set(
		ctx,
		SetConversationPinInput{
			UserID:          fixture.userID,
			ConversationID:  fixture.conversationID,
			MessageID:       secondMessageID,
			MessageVersion:  1,
			ExpectedVersion: created.Version,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.Version != 2 || replaced.MessageID != secondMessageID {
		t.Fatal("替换 Pin 后消息或版本不正确")
	}
	if replaced.DriftCount != 0 || replaced.LastDriftNoticeAt != nil {
		t.Fatal("替换 Pin 后应重置偏离状态")
	}
	if !replaced.UpdatedAt.After(created.UpdatedAt) {
		t.Fatal("替换 Pin 后更新时间应递增")
	}
	cacheValue, err = repository.GetContextCacheValue(
		ctx,
		fixture.userID,
		fixture.conversationID,
		replaced.ID,
	)
	if err != nil || cacheValue.MessageID != secondMessageID || cacheValue.MessageContent != "第二条完整解答" || cacheValue.Version != replaced.Version {
		t.Fatalf("Pin 替换后应加载新版本的完整消息正文：value=%+v err=%v", cacheValue, err)
	}

	if err := repository.Remove(
		ctx,
		fixture.userID,
		fixture.conversationID,
		replaced.Version,
	); err != nil {
		t.Fatal(err)
	}

	removed, err := repository.GetByConversation(
		ctx,
		fixture.userID,
		fixture.conversationID,
	)
	if !errors.Is(err, ErrConversationPinNotFound) || removed != nil {
		t.Fatal("解除 Pin 后读取应返回稳定的不存在错误")
	}
}

func TestConversationPinRepository_RecordDriftAssessmentTransitions(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)
	ctx := context.Background()

	messageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"当前固定的完整解答",
		model.MessageStatusCompleted,
	)
	if _, err := repository.Set(
		ctx,
		SetConversationPinInput{
			UserID:         fixture.userID,
			ConversationID: fixture.conversationID,
			MessageID:      messageID,
			MessageVersion: 1,
		},
	); err != nil {
		t.Fatal(err)
	}

	shouldNotify, err := repository.RecordDriftAssessment(
		ctx,
		fixture.userID,
		fixture.conversationID,
		true,
	)
	if err != nil || shouldNotify {
		t.Fatalf("首次偏离不应通知：notify=%v err=%v", shouldNotify, err)
	}
	firstDrift, err := repository.GetByConversation(
		ctx,
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil || firstDrift.DriftCount != 1 || firstDrift.LastDriftNoticeAt != nil {
		t.Fatalf("首次偏离状态不正确：pin=%+v err=%v", firstDrift, err)
	}

	shouldNotify, err = repository.RecordDriftAssessment(
		ctx,
		fixture.userID,
		fixture.conversationID,
		true,
	)
	if err != nil || !shouldNotify {
		t.Fatalf("连续第二次偏离应通知：notify=%v err=%v", shouldNotify, err)
	}
	secondDrift, err := repository.GetByConversation(
		ctx,
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil || secondDrift.DriftCount != 2 || secondDrift.LastDriftNoticeAt == nil {
		t.Fatalf("通知后的偏离状态不正确：pin=%+v err=%v", secondDrift, err)
	}

	shouldNotify, err = repository.RecordDriftAssessment(
		ctx,
		fixture.userID,
		fixture.conversationID,
		true,
	)
	if err != nil || shouldNotify {
		t.Fatalf("同一持续偏离不能重复通知：notify=%v err=%v", shouldNotify, err)
	}

	shouldNotify, err = repository.RecordDriftAssessment(
		ctx,
		fixture.userID,
		fixture.conversationID,
		false,
	)
	if err != nil || shouldNotify {
		t.Fatalf("回归相关主题不应通知：notify=%v err=%v", shouldNotify, err)
	}
	reset, err := repository.GetByConversation(
		ctx,
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil || reset.DriftCount != 0 || reset.LastDriftNoticeAt != nil {
		t.Fatalf("回归相关主题后偏离状态应清零：pin=%+v err=%v", reset, err)
	}
}

func TestConversationPinRepository_RecordDriftAssessmentNotifiesOnceConcurrently(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)
	ctx := context.Background()

	messageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"当前固定的完整解答",
		model.MessageStatusCompleted,
	)
	if _, err := repository.Set(
		ctx,
		SetConversationPinInput{
			UserID:         fixture.userID,
			ConversationID: fixture.conversationID,
			MessageID:      messageID,
			MessageVersion: 1,
		},
	); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	var wait sync.WaitGroup
	var notifyCount int
	var notifyMu sync.Mutex
	errorsFound := make(chan error, workers)
	start := make(chan struct{})
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			shouldNotify, err := repository.RecordDriftAssessment(
				ctx,
				fixture.userID,
				fixture.conversationID,
				true,
			)
			if err != nil {
				errorsFound <- err
				return
			}
			if shouldNotify {
				notifyMu.Lock()
				notifyCount++
				notifyMu.Unlock()
			}
		}()
	}
	close(start)
	wait.Wait()
	close(errorsFound)
	for err := range errorsFound {
		t.Fatal(err)
	}
	if notifyCount != 1 {
		t.Fatalf("并发持续偏离应恰好通知一次，实际 %d 次", notifyCount)
	}

	stored, err := repository.GetByConversation(
		ctx,
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil || stored.DriftCount != 2 || stored.LastDriftNoticeAt == nil {
		t.Fatalf("并发偏离状态不正确：pin=%+v err=%v", stored, err)
	}
}

func TestConversationPinRepository_RecordDriftAssessmentWithoutPinIsNoop(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)

	shouldNotify, err := repository.RecordDriftAssessment(
		context.Background(),
		fixture.userID,
		fixture.conversationID,
		true,
	)
	if err != nil || shouldNotify {
		t.Fatalf("没有 Pin 时应跳过偏离状态：notify=%v err=%v", shouldNotify, err)
	}
}

func TestConversationPinRepository_GetByConversation_NotFound(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)

	pin, err := repository.GetByConversation(
		context.Background(),
		fixture.userID,
		fixture.conversationID,
	)
	if !errors.Is(err, ErrConversationPinNotFound) || pin != nil {
		t.Fatal("没有 Pin 时应返回稳定的不存在错误")
	}

	otherFixture := createAIConversationSchemaFixture(t, pool)
	pin, err = repository.GetByConversation(
		context.Background(),
		fixture.userID,
		otherFixture.conversationID,
	)
	if !errors.Is(err, ErrConversationNotFound) || pin != nil {
		t.Fatal("其他用户的会话不应泄漏 Pin 是否存在")
	}
}

func TestConversationPinRepository_Set_RejectsInvalidMessages(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)

	otherConversation, err := NewConversationRepository(pool).Create(
		context.Background(),
		fixture.userID,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM conversations WHERE id = $1::uuid",
			otherConversation.ID,
		)
		if err != nil {
			t.Errorf("清理额外会话测试数据失败：%v", err)
		}
	})

	userMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleUser,
		"用户问题",
		model.MessageStatusCompleted,
	)
	pendingMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		2,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)
	failedMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		3,
		model.MessageRoleAssistant,
		"未完成的回答",
		model.MessageStatusFailed,
	)
	completedMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		4,
		model.MessageRoleAssistant,
		"已完成的回答",
		model.MessageStatusCompleted,
	)
	otherConversationMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		otherConversation.ID,
		1,
		model.MessageRoleAssistant,
		"另一会话的回答",
		model.MessageStatusCompleted,
	)

	tests := []struct {
		name           string
		conversationID string
		messageID      string
		messageVersion int
	}{
		{
			name:           "用户消息",
			conversationID: fixture.conversationID,
			messageID:      userMessageID,
			messageVersion: 1,
		},
		{
			name:           "生成中的助手消息",
			conversationID: fixture.conversationID,
			messageID:      pendingMessageID,
			messageVersion: 1,
		},
		{
			name:           "失败的助手消息",
			conversationID: fixture.conversationID,
			messageID:      failedMessageID,
			messageVersion: 1,
		},
		{
			name:           "版本不匹配",
			conversationID: fixture.conversationID,
			messageID:      completedMessageID,
			messageVersion: 2,
		},
		{
			name:           "消息不属于会话",
			conversationID: fixture.conversationID,
			messageID:      otherConversationMessageID,
			messageVersion: 1,
		},
		{
			name:           "消息版本无效",
			conversationID: fixture.conversationID,
			messageID:      userMessageID,
			messageVersion: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pin, err := repository.Set(
				context.Background(),
				SetConversationPinInput{
					UserID:         fixture.userID,
					ConversationID: test.conversationID,
					MessageID:      test.messageID,
					MessageVersion: test.messageVersion,
				},
			)
			if !errors.Is(err, ErrConversationPinMessageInvalid) || pin != nil {
				t.Fatalf("预期无效 Pin 消息错误，实际结果为 pin=%v, err=%v", pin, err)
			}
		})
	}

	otherFixture := createAIConversationSchemaFixture(t, pool)
	otherUserMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		otherFixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"其他用户的回答",
		model.MessageStatusCompleted,
	)
	_, err = repository.Set(
		context.Background(),
		SetConversationPinInput{
			UserID:         fixture.userID,
			ConversationID: otherFixture.conversationID,
			MessageID:      otherUserMessageID,
			MessageVersion: 1,
		},
	)
	if !errors.Is(err, ErrConversationNotFound) {
		t.Fatal("不属于当前用户的会话应返回会话不存在错误")
	}
}

func TestConversationPinRepository_Set_ConcurrentCreate(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)
	firstMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"候选回答甲",
		model.MessageStatusCompleted,
	)
	secondMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		2,
		model.MessageRoleAssistant,
		"候选回答乙",
		model.MessageStatusCompleted,
	)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type setResult struct {
		messageID string
		pin       *model.ConversationPin
		err       error
	}

	start := make(chan struct{})
	results := make(chan setResult, 2)

	for _, messageID := range []string{
		firstMessageID,
		secondMessageID,
	} {
		go func(messageID string) {
			<-start

			pin, err := repository.Set(
				ctx,
				SetConversationPinInput{
					UserID:         fixture.userID,
					ConversationID: fixture.conversationID,
					MessageID:      messageID,
					MessageVersion: 1,
				},
			)
			results <- setResult{
				messageID: messageID,
				pin:       pin,
				err:       err,
			}
		}(messageID)
	}

	close(start)
	received := []setResult{
		<-results,
		<-results,
	}

	successCount := 0
	conflictCount := 0
	var winningMessageID string

	for _, result := range received {
		switch {
		case result.err == nil:
			successCount++
			if result.pin == nil || result.pin.Version != 1 {
				t.Fatal("首次 Pin 成功时应返回初始版本")
			}
			winningMessageID = result.messageID
		case errors.Is(result.err, ErrConversationPinVersionConflict):
			conflictCount++
			if result.pin != nil {
				t.Fatal("版本冲突时不应返回 Pin")
			}
		default:
			t.Fatalf("出现非预期的并发设置错误：%v", result.err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf(
			"预期一个创建成功、一个版本冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	stored, err := repository.GetByConversation(
		context.Background(),
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Version != 1 || stored.MessageID != winningMessageID {
		t.Fatal("并发首次设置后数据库 Pin 与唯一成功请求不一致")
	}
}

func TestConversationPinRepository_Set_ConcurrentReplace(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)
	originalMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"当前固定回答",
		model.MessageStatusCompleted,
	)
	firstCandidateID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		2,
		model.MessageRoleAssistant,
		"替换回答甲",
		model.MessageStatusCompleted,
	)
	secondCandidateID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		3,
		model.MessageRoleAssistant,
		"替换回答乙",
		model.MessageStatusCompleted,
	)
	original, err := repository.Set(
		context.Background(),
		SetConversationPinInput{
			UserID:         fixture.userID,
			ConversationID: fixture.conversationID,
			MessageID:      originalMessageID,
			MessageVersion: 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type setResult struct {
		messageID string
		pin       *model.ConversationPin
		err       error
	}

	start := make(chan struct{})
	results := make(chan setResult, 2)
	for _, messageID := range []string{
		firstCandidateID,
		secondCandidateID,
	} {
		go func(messageID string) {
			<-start

			pin, err := repository.Set(
				ctx,
				SetConversationPinInput{
					UserID:          fixture.userID,
					ConversationID:  fixture.conversationID,
					MessageID:       messageID,
					MessageVersion:  1,
					ExpectedVersion: original.Version,
				},
			)
			results <- setResult{
				messageID: messageID,
				pin:       pin,
				err:       err,
			}
		}(messageID)
	}

	close(start)
	received := []setResult{
		<-results,
		<-results,
	}

	successCount := 0
	conflictCount := 0
	var winningMessageID string
	for _, result := range received {
		switch {
		case result.err == nil:
			successCount++
			if result.pin == nil || result.pin.Version != original.Version+1 {
				t.Fatal("替换 Pin 成功时应返回递增后的版本")
			}
			winningMessageID = result.messageID
		case errors.Is(result.err, ErrConversationPinVersionConflict):
			conflictCount++
			if result.pin != nil {
				t.Fatal("版本冲突时不应返回 Pin")
			}
		default:
			t.Fatalf("出现非预期的并发 Pin 替换错误：%v", result.err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf(
			"预期一个替换成功、一个版本冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	stored, err := repository.GetByConversation(
		context.Background(),
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Version != original.Version+1 || stored.MessageID != winningMessageID {
		t.Fatal("并发替换后数据库 Pin 与唯一成功请求不一致")
	}
}

func TestConversationPinRepository_Remove_VersionConflict(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewConversationPinRepository(pool)
	messageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"固定回答",
		model.MessageStatusCompleted,
	)
	created, err := repository.Set(
		context.Background(),
		SetConversationPinInput{
			UserID:         fixture.userID,
			ConversationID: fixture.conversationID,
			MessageID:      messageID,
			MessageVersion: 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	err = repository.Remove(
		context.Background(),
		fixture.userID,
		fixture.conversationID,
		created.Version+1,
	)
	if !errors.Is(err, ErrConversationPinVersionConflict) {
		t.Fatal("解除 Pin 时版本过期应返回版本冲突")
	}

	stored, err := repository.GetByConversation(
		context.Background(),
		fixture.userID,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Version != created.Version {
		t.Fatal("解除冲突不应修改 Pin")
	}
}

// TestConversationPinRepository_RejectsReviewConversation 验证普通 Pin 入口
// 不服务复习会话。
func TestConversationPinRepository_RejectsReviewConversation(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewConversationPinRepository(pool)

	ctx := context.Background()

	userID := createConversationRepositoryUser(t, pool, "pin_review")
	reviewConversationID := createReviewConversationRecord(t, pool, userID)

	assistantMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		reviewConversationID,
		1,
		model.MessageRoleAssistant,
		"复习题目回答",
		model.MessageStatusCompleted,
	)

	pin, err := repository.GetByConversation(
		ctx,
		userID,
		reviewConversationID,
	)
	if !errors.Is(err, ErrConversationNotFound) || pin != nil {
		t.Fatalf("普通 Pin 详情不应读取复习会话：%v %+v", err, pin)
	}

	created, err := repository.Set(
		ctx,
		SetConversationPinInput{
			UserID:         userID,
			ConversationID: reviewConversationID,
			MessageID:      assistantMessageID,
			MessageVersion: 1,
		},
	)
	if !errors.Is(err, ErrConversationNotFound) || created != nil {
		t.Fatalf("普通 Pin 创建不应服务复习会话：%v %+v", err, created)
	}

	if err := repository.Remove(
		ctx,
		userID,
		reviewConversationID,
		1,
	); !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf("普通 Pin 解除不应服务复习会话：%v", err)
	}

	notified, err := repository.RecordDriftAssessment(
		ctx,
		userID,
		reviewConversationID,
		true,
	)
	if err != nil || notified {
		t.Fatalf(
			"普通 Pin 偏离记录不应处理复习会话：%v %v",
			err,
			notified,
		)
	}

	// 四个普通入口都被拒绝，复习会话不应留下任何 Pin 记录。
	var pinCount int

	if err := pool.QueryRow(
		ctx,
		`
		SELECT COUNT(*)
		FROM conversation_pins
		WHERE conversation_id = $1
		`,
		reviewConversationID,
	).Scan(&pinCount); err != nil {
		t.Fatal(err)
	}

	if pinCount != 0 {
		t.Fatal("被拒绝的普通 Pin 入口不应写入记录")
	}

	// Runtime 的 Pin 上下文读取也带类型门禁：即使库里存在历史记录，复习
	// 会话的固定内容也不会进入主线上下文。
	var pinID string

	if err := pool.QueryRow(
		ctx,
		`
		INSERT INTO conversation_pins (
			conversation_id,
			message_id,
			message_version
		)
		VALUES ($1, $2, 1)
		RETURNING id::text
		`,
		reviewConversationID,
		assistantMessageID,
	).Scan(&pinID); err != nil {
		t.Fatalf("直接写入复习会话 Pin 失败：%v", err)
	}

	value, err := repository.GetContextCacheValue(
		ctx,
		userID,
		reviewConversationID,
		pinID,
	)
	if !errors.Is(err, ErrConversationPinNotFound) || value != nil {
		t.Fatalf("Runtime 不应读取复习会话的 Pin 上下文：%v %+v", err, value)
	}
}
