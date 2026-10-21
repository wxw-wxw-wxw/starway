package repository

import (
	"context" // 提供数据库操作和并发测试的上下文。
	"errors"  // 判断返回的仓储错误类型。
	"fmt"     // 生成不会与其他测试冲突的用户名。
	"reflect" // 比较仓储返回结果和数据库读取结果。
	"testing" // 提供 Go 测试能力。
	"time"    // 构造排序时间以及并发测试超时。

	"github.com/jackc/pgx/v5/pgxpool" // 使用项目现有的 PostgreSQL 测试连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用会话模型和用户角色常量。
)

func TestConversationRepository_Create(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_create",
	)
	repository := NewConversationRepository(pool)

	title := "二分查找学习"
	subject := "计算机科学"
	educationStage := "大学"

	conversation, err := repository.Create(
		context.Background(),
		userID,
		&title,
		&subject,
		&educationStage,
	)
	if err != nil {
		t.Fatal(err)
	}

	if conversation.ID == "" {
		t.Fatal("数据库没有生成会话 ID")
	}

	if conversation.UserID != userID {
		t.Fatal("会话所属用户不正确")
	}

	if conversation.Title == nil ||
		*conversation.Title != title ||
		conversation.Subject == nil ||
		*conversation.Subject != subject ||
		conversation.EducationStage == nil ||
		*conversation.EducationStage != educationStage {
		t.Fatal("会话元数据没有正确保存")
	}

	if conversation.NextMessageSequence != 1 ||
		conversation.Version != 1 {
		t.Fatal("会话初始序号或版本不正确")
	}

	if conversation.CreatedAt.IsZero() ||
		conversation.UpdatedAt.IsZero() ||
		conversation.DeletedAt != nil {
		t.Fatal("会话时间字段不正确")
	}

	stored, err := repository.GetByID(
		context.Background(),
		conversation.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stored, conversation) {
		t.Fatal("创建返回值与数据库实际记录不一致")
	}
}

func TestConversationRepository_Create_NullableFields(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_create_null",
	)

	conversation, err := NewConversationRepository(pool).Create(
		context.Background(),
		userID,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if conversation.Title != nil ||
		conversation.Subject != nil ||
		conversation.EducationStage != nil {
		t.Fatal("没有提供的可选字段应保持为空")
	}
}

func TestConversationRepository_Create_UserNotFound(t *testing.T) {
	pool := setupTestDB(t)

	conversation, err := NewConversationRepository(pool).Create(
		context.Background(),
		missingAISchemaUUID,
		nil,
		nil,
		nil,
	)

	if !errors.Is(err, ErrUserNotFound) {
		t.Fatalf(
			"预期 ErrUserNotFound，实际为 %v",
			err,
		)
	}

	if conversation != nil {
		t.Fatal("用户不存在时不应返回会话")
	}
}

func TestConversationRepository_GetByID_NotFound(t *testing.T) {
	pool := setupTestDB(t)

	conversation, err := NewConversationRepository(pool).GetByID(
		context.Background(),
		missingAISchemaUUID,
	)

	if !errors.Is(err, ErrConversationNotFound) {
		t.Fatalf(
			"预期 ErrConversationNotFound，实际为 %v",
			err,
		)
	}

	if conversation != nil {
		t.Fatal("会话不存在时不应返回结果")
	}
}

func TestConversationRepository_ListByUser(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewConversationRepository(pool)

	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_list",
	)
	otherUserID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_list_other",
	)

	older := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"较早会话",
	)
	middle := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"中间会话",
	)
	newest := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"最新会话",
	)
	deleted := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"已删除会话",
	)
	other := createConversationRepositoryRecord(
		t,
		repository,
		otherUserID,
		"其他用户会话",
	)

	setConversationRepositoryTime(
		t,
		pool,
		older.ID,
		time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC),
	)
	setConversationRepositoryTime(
		t,
		pool,
		middle.ID,
		time.Date(2026, time.September, 2, 12, 0, 0, 0, time.UTC),
	)
	setConversationRepositoryTime(
		t,
		pool,
		newest.ID,
		time.Date(2026, time.September, 3, 12, 0, 0, 0, time.UTC),
	)
	setConversationRepositoryTime(
		t,
		pool,
		other.ID,
		time.Date(2026, time.September, 4, 12, 0, 0, 0, time.UTC),
	)

	_, err := repository.SoftDelete(
		context.Background(),
		deleted.ID,
		userID,
		deleted.Version,
	)
	if err != nil {
		t.Fatal(err)
	}

	firstPage, err := repository.ListByUser(
		context.Background(),
		userID,
		2,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}

	if firstPage == nil ||
		firstPage.Items == nil ||
		firstPage.Total != 3 ||
		len(firstPage.Items) != 2 {
		t.Fatalf(
			"第一页数量或总数不正确：%+v",
			firstPage,
		)
	}

	if firstPage.Items[0].ID != newest.ID ||
		firstPage.Items[1].ID != middle.ID {
		t.Fatal("第一页没有按更新时间倒序返回")
	}

	secondPage, err := repository.ListByUser(
		context.Background(),
		userID,
		2,
		2,
	)
	if err != nil {
		t.Fatal(err)
	}

	if secondPage.Total != 3 ||
		len(secondPage.Items) != 1 ||
		secondPage.Items[0].ID != older.ID {
		t.Fatal("第二页结果不正确")
	}

	beyond, err := repository.ListByUser(
		context.Background(),
		userID,
		2,
		20,
	)
	if err != nil {
		t.Fatal(err)
	}

	if beyond.Items == nil ||
		beyond.Total != 3 ||
		len(beyond.Items) != 0 {
		t.Fatal("超出总数的分页结果不正确")
	}

	for _, conversation := range firstPage.Items {
		if conversation.UserID != userID {
			t.Fatal("列表中混入了其他用户的会话")
		}

		if conversation.ID == deleted.ID ||
			conversation.ID == other.ID {
			t.Fatal("列表中包含已删除会话或其他用户会话")
		}
	}
}

func TestConversationRepository_ListByUser_Empty(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_list_empty",
	)

	page, err := NewConversationRepository(pool).ListByUser(
		context.Background(),
		userID,
		20,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}

	if page == nil ||
		page.Items == nil ||
		page.Total != 0 ||
		len(page.Items) != 0 {
		t.Fatal("空列表应返回总数为零的非 nil 空切片")
	}
}

func TestConversationRepository_SoftDelete(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_delete",
	)
	repository := NewConversationRepository(pool)

	created := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"准备删除的会话",
	)

	deleted, err := repository.SoftDelete(
		context.Background(),
		created.ID,
		userID,
		created.Version,
	)
	if err != nil {
		t.Fatal(err)
	}

	if deleted.DeletedAt == nil {
		t.Fatal("软删除后 deleted_at 应有值")
	}

	if deleted.Version != created.Version+1 {
		t.Fatal("软删除后版本应增加一次")
	}

	if !deleted.UpdatedAt.After(created.UpdatedAt) {
		t.Fatal("软删除后更新时间应严格递增")
	}

	if !deleted.DeletedAt.Equal(deleted.UpdatedAt) {
		t.Fatal("删除时间和本次更新时间应一致")
	}

	found, err := repository.GetByID(
		context.Background(),
		created.ID,
	)
	if !errors.Is(err, ErrConversationNotFound) ||
		found != nil {
		t.Fatal("软删除会话不应再被普通详情查询返回")
	}

	var storedCount int

	err = pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM conversations
		WHERE id = $1
			AND deleted_at IS NOT NULL
		`,
		created.ID,
	).Scan(&storedCount)
	if err != nil {
		t.Fatal(err)
	}

	if storedCount != 1 {
		t.Fatal("软删除不应物理删除会话记录")
	}
}

func TestConversationRepository_SoftDelete_ActiveRun(t *testing.T) {
	t.Run("pending 主运行", func(t *testing.T) {
		pool := setupTestDB(t)
		userID := createConversationRepositoryUser(t, pool, "cvn_delete_pending")
		conversationRepository := NewConversationRepository(pool)
		conversation := createConversationRepositoryRecord(
			t,
			conversationRepository,
			userID,
			"存在等待运行的会话",
		)

		_, err := NewAgentRunRepository(pool).CreatePending(
			context.Background(),
			CreatePendingAgentRunInput{
				ConversationID: conversation.ID,
				UserID:         userID,
				RequestID:      "delete_pending_" + conversation.ID,
				UserContent:    "等待回答的问题",
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		currentConversation, err := conversationRepository.GetByID(
			context.Background(),
			conversation.ID,
		)
		if err != nil {
			t.Fatal(err)
		}

		deleted, err := conversationRepository.SoftDelete(
			context.Background(),
			conversation.ID,
			userID,
			currentConversation.Version,
		)
		if !errors.Is(err, ErrConversationActiveRunConflict) ||
			deleted != nil {
			t.Fatal("存在 pending 主运行时应拒绝删除会话")
		}

		stored, err := conversationRepository.GetByID(
			context.Background(),
			conversation.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Version != currentConversation.Version ||
			stored.DeletedAt != nil {
			t.Fatal("活跃运行删除冲突不应改变会话")
		}
	})

	t.Run("running 主运行", func(t *testing.T) {
		pool := setupTestDB(t)
		userID := createConversationRepositoryUser(t, pool, "cvn_delete_running")
		conversationRepository := NewConversationRepository(pool)
		conversation := createConversationRepositoryRecord(
			t,
			conversationRepository,
			userID,
			"存在运行中任务的会话",
		)

		created, err := NewAgentRunRepository(pool).CreatePending(
			context.Background(),
			CreatePendingAgentRunInput{
				ConversationID: conversation.ID,
				UserID:         userID,
				RequestID:      "delete_running_" + conversation.ID,
				UserContent:    "正在回答的问题",
			},
		)
		if err != nil {
			t.Fatal(err)
		}

		_, err = NewAgentRunRepository(pool).Start(
			context.Background(),
			created.Run.ID,
			created.Run.Version,
			created.Run.CreatedAt.Add(time.Second),
		)
		if err != nil {
			t.Fatal(err)
		}

		currentConversation, err := conversationRepository.GetByID(
			context.Background(),
			conversation.ID,
		)
		if err != nil {
			t.Fatal(err)
		}

		deleted, err := conversationRepository.SoftDelete(
			context.Background(),
			conversation.ID,
			userID,
			currentConversation.Version,
		)
		if !errors.Is(err, ErrConversationActiveRunConflict) ||
			deleted != nil {
			t.Fatal("存在 running 主运行时应拒绝删除会话")
		}
	})

	t.Run("pending 旁路运行", func(t *testing.T) {
		pool := setupTestDB(t)
		userID := createConversationRepositoryUser(t, pool, "cvn_delete_side")
		conversationRepository := NewConversationRepository(pool)
		conversation := createConversationRepositoryRecord(
			t,
			conversationRepository,
			userID,
			"存在旁路运行的会话",
		)

		anchorMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			conversation.ID,
			1,
			model.MessageRoleAssistant,
			"可引用的回答",
			model.MessageStatusCompleted,
		)

		var sideThreadID string
		err := pool.QueryRow(
			context.Background(),
			`
			INSERT INTO side_threads (
				conversation_id,
				anchor_message_id
			)
			VALUES ($1, $2)
			RETURNING id::text
			`,
			conversation.ID,
			anchorMessageID,
		).Scan(&sideThreadID)
		if err != nil {
			t.Fatal(err)
		}

		var sideInteractionID string
		err = pool.QueryRow(
			context.Background(),
			`
			INSERT INTO side_interactions (
				side_thread_id,
				turn_number,
				question_content
			)
			VALUES ($1, $2, $3)
			RETURNING id::text
			`,
			sideThreadID,
			1,
			"旁路追问",
		).Scan(&sideInteractionID)
		if err != nil {
			t.Fatal(err)
		}

		_, err = pool.Exec(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				request_id,
				mode,
				side_interaction_id
			)
			VALUES ($1, $2, $3, $4)
			`,
			conversation.ID,
			"delete_side_"+conversation.ID,
			model.AgentRunModeSide,
			sideInteractionID,
		)
		if err != nil {
			t.Fatal(err)
		}

		deleted, err := conversationRepository.SoftDelete(
			context.Background(),
			conversation.ID,
			userID,
			conversation.Version,
		)
		if !errors.Is(err, ErrConversationActiveRunConflict) ||
			deleted != nil {
			t.Fatal("存在 pending 旁路运行时应拒绝删除会话")
		}
	})
}

func TestConversationRepository_SoftDelete_Conflict(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewConversationRepository(pool)

	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_del_cft",
	)
	otherUserID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_del_other",
	)

	created := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"不能误删的会话",
	)

	tests := []struct {
		name            string
		conversationID  string
		userID          string
		expectedVersion int
	}{
		{
			name:            "版本不匹配",
			conversationID:  created.ID,
			userID:          userID,
			expectedVersion: created.Version + 1,
		},
		{
			name:            "用户不匹配",
			conversationID:  created.ID,
			userID:          otherUserID,
			expectedVersion: created.Version,
		},
		{
			name:            "会话不存在",
			conversationID:  missingAISchemaUUID,
			userID:          userID,
			expectedVersion: created.Version,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			deleted, err := repository.SoftDelete(
				context.Background(),
				test.conversationID,
				test.userID,
				test.expectedVersion,
			)

			if !errors.Is(
				err,
				ErrConversationUpdateConflict,
			) {
				t.Fatalf(
					"预期 ErrConversationUpdateConflict，实际为 %v",
					err,
				)
			}

			if deleted != nil {
				t.Fatal("删除冲突时不应返回成功结果")
			}

			stored, err := repository.GetByID(
				context.Background(),
				created.ID,
			)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(stored, created) {
				t.Fatal("删除冲突不应改变会话")
			}
		})
	}

	successful, err := repository.SoftDelete(
		context.Background(),
		created.ID,
		userID,
		created.Version,
	)
	if err != nil {
		t.Fatal(err)
	}

	again, err := repository.SoftDelete(
		context.Background(),
		created.ID,
		userID,
		successful.Version,
	)
	if !errors.Is(err, ErrConversationUpdateConflict) ||
		again != nil {
		t.Fatal("重复软删除应返回更新冲突")
	}
}

func TestConversationRepository_SoftDelete_Concurrent(t *testing.T) {
	pool := setupTestDB(t)
	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_del_con", //concurrent
	)
	repository := NewConversationRepository(pool)

	created := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"并发删除会话",
	)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type deleteResult struct {
		conversation *model.Conversation
		err          error
	}

	start := make(chan struct{})
	results := make(chan deleteResult, 2)

	for range 2 {
		go func() {
			<-start

			conversation, err := repository.SoftDelete(
				ctx,
				created.ID,
				userID,
				created.Version,
			)

			results <- deleteResult{
				conversation: conversation,
				err:          err,
			}
		}()
	}

	close(start)

	received := []deleteResult{
		<-results,
		<-results,
	}

	successCount := 0
	conflictCount := 0

	for _, result := range received {
		switch {
		case result.err == nil:
			successCount++

			if result.conversation == nil {
				t.Fatal("成功删除应返回会话")
			}

		case errors.Is(
			result.err,
			ErrConversationUpdateConflict,
		):
			conflictCount++

			if result.conversation != nil {
				t.Fatal("冲突请求不应返回会话")
			}

		default:
			t.Fatalf(
				"出现非预期并发删除错误：%v",
				result.err,
			)
		}
	}

	if successCount != 1 ||
		conflictCount != 1 {
		t.Fatalf(
			"预期一个成功、一个冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	var storedVersion int
	var deletedAt *time.Time

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT version, deleted_at
		FROM conversations
		WHERE id = $1
		`,
		created.ID,
	).Scan(
		&storedVersion,
		&deletedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if storedVersion != created.Version+1 ||
		deletedAt == nil {
		t.Fatal("并发删除只能使版本增加一次")
	}
}

// createConversationRepositoryUser 创建会话仓储测试用户并注册清理逻辑。
func createConversationRepositoryUser(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
) string {
	t.Helper()

	suffix := fmt.Sprintf(
		"%x",
		time.Now().UnixNano(),
	)

	const maxUsernameLength = 32

	prefixRunes := []rune(name)
	maxPrefixLength := maxUsernameLength - 1 - len([]rune(suffix))

	if len(prefixRunes) > maxPrefixLength {
		prefixRunes = prefixRunes[:maxPrefixLength]
	}

	username := fmt.Sprintf(
		"%s_%s",
		string(prefixRunes),
		suffix,
	)

	var userID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO users (
			username,
			password_hash,
			role
		)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		username,
		"fake_hash",
		model.UserRoleStudent,
	).Scan(&userID)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM conversations WHERE user_id = $1",
			userID,
		)
		if err != nil {
			t.Errorf("清理会话失败：%v", err)
		}

		_, err = pool.Exec(
			context.Background(),
			"DELETE FROM users WHERE id = $1",
			userID,
		)
		if err != nil {
			t.Errorf("清理会话测试用户失败：%v", err)
		}
	})

	return userID
}

// createConversationRepositoryRecord 创建一条会话测试记录。
func createConversationRepositoryRecord(
	t *testing.T,
	repository *ConversationRepository,
	userID string,
	title string,
) *model.Conversation {
	t.Helper()

	conversation, err := repository.Create(
		context.Background(),
		userID,
		&title,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	return conversation
}

// setConversationRepositoryTime 设置会话的稳定排序时间。
func setConversationRepositoryTime(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	value time.Time,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE conversations
		SET
			created_at = $2,
			updated_at = $2
		WHERE id = $1
		`,
		conversationID,
		value,
	)
	if err != nil {
		t.Fatal(err)
	}
}

// TestConversationRepository_MainTypeIsolation 验证普通会话仓储只处理 main。
//
// 复习会话（conversation_type=review）只能从复习接口访问：普通列表看不见
// 它，普通删除也改不动它。
func TestConversationRepository_MainTypeIsolation(t *testing.T) {
	pool := setupTestDB(t)
	repository := NewConversationRepository(pool)

	ctx := context.Background()

	userID := createConversationRepositoryUser(
		t,
		pool,
		"cvn_main_only",
	)

	created := createConversationRepositoryRecord(
		t,
		repository,
		userID,
		"普通会话",
	)

	// 创建路径没有类型参数，必须固定写入 main。
	if created.ConversationType != model.ConversationTypeMain {
		t.Fatalf("普通创建必须写入 main，实际为 %q", created.ConversationType)
	}

	reviewConversationID := createReviewConversationRecord(t, pool, userID)

	// GetByID 不做类型过滤（由调用方决定用途），但必须读出真实类型。
	stored, err := repository.GetByID(ctx, reviewConversationID)
	if err != nil {
		t.Fatal(err)
	}

	if stored.ConversationType != model.ConversationTypeReview {
		t.Fatalf("复习会话类型应被读出，实际为 %q", stored.ConversationType)
	}

	page, err := repository.ListByUser(ctx, userID, 20, 0)
	if err != nil {
		t.Fatal(err)
	}

	if page.Total != 1 ||
		len(page.Items) != 1 ||
		page.Items[0].ID != created.ID {
		t.Fatalf("普通会话列表应只返回 main 会话：%+v", page)
	}

	deleted, err := repository.SoftDelete(
		ctx,
		reviewConversationID,
		userID,
		stored.Version,
	)
	if !errors.Is(err, ErrConversationUpdateConflict) || deleted != nil {
		t.Fatalf(
			"普通删除入口不应删除复习会话：%v %+v",
			err,
			deleted,
		)
	}

	// 被拒绝之后复习会话必须保持原样。
	var (
		conversationType string
		version          int
		deletedAt        *time.Time
	)

	err = pool.QueryRow(
		ctx,
		`
		SELECT conversation_type, version, deleted_at
		FROM conversations
		WHERE id = $1
		`,
		reviewConversationID,
	).Scan(&conversationType, &version, &deletedAt)
	if err != nil {
		t.Fatal(err)
	}

	if conversationType != model.ConversationTypeReview ||
		version != stored.Version ||
		deletedAt != nil {
		t.Fatal("普通删除入口改动或删除了复习会话")
	}
}
