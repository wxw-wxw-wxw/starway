package repository

import (
	"context" // 提供数据库操作需要的上下文。
	"errors"  // 判断数据库错误是否属于 PostgreSQL 错误类型。
	"fmt"     // 生成不会与其他测试冲突的用户名和请求编号。
	"strings" // 构造超过数据库长度限制的测试文本。
	"testing" // 提供 Go 单元测试和子测试能力。
	"time"    // 构造时间约束测试数据。

	"github.com/jackc/pgx/v5/pgconn"  // 读取 PostgreSQL 返回的错误码和约束名称。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的消息和运行状态常量。
)

const missingAISchemaUUID = "00000000-0000-0000-0000-000000000000"

type aiConversationSchemaFixture struct {
	userID         string
	conversationID string
}

// TestAIConversationSchema_ConversationDefaults 验证会话默认值和可空字段。
func TestAIConversationSchema_ConversationDefaults(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)

	var conversation model.Conversation

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			id::text,
			user_id::text,
			title,
			subject,
			education_stage,
			next_message_sequence,
			version,
			created_at,
			updated_at,
			deleted_at
		FROM conversations
		WHERE id = $1
		`,
		fixture.conversationID,
	).Scan(
		&conversation.ID,
		&conversation.UserID,
		&conversation.Title,
		&conversation.Subject,
		&conversation.EducationStage,
		&conversation.NextMessageSequence,
		&conversation.Version,
		&conversation.CreatedAt,
		&conversation.UpdatedAt,
		&conversation.DeletedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	if conversation.ID != fixture.conversationID {
		t.Fatal("读取到了错误的会话")
	}

	if conversation.UserID != fixture.userID {
		t.Fatal("会话所属用户不正确")
	}

	if conversation.Title != nil ||
		conversation.Subject != nil ||
		conversation.EducationStage != nil ||
		conversation.DeletedAt != nil {
		t.Fatal("新会话的可空字段应保持为空")
	}

	if conversation.NextMessageSequence != 1 {
		t.Fatalf(
			"预期下一条消息序号为 1，实际为 %d",
			conversation.NextMessageSequence,
		)
	}

	if conversation.Version != 1 {
		t.Fatalf(
			"预期初始版本为 1，实际为 %d",
			conversation.Version,
		)
	}

	if conversation.CreatedAt.IsZero() ||
		conversation.UpdatedAt.IsZero() {
		t.Fatal("会话创建时间或更新时间没有生成")
	}

	if conversation.UpdatedAt.Before(conversation.CreatedAt) {
		t.Fatal("会话更新时间不能早于创建时间")
	}
}

// TestAIConversationSchema_ConversationConstraints 验证会话字段和外键约束。
func TestAIConversationSchema_ConversationConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	now := time.Now().UTC()

	tests := []struct {
		name       string
		query      string
		args       []any
		code       string
		constraint string
	}{
		{
			name: "标题为空白",
			query: `
				INSERT INTO conversations (user_id, title)
				VALUES ($1, $2)
			`,
			args:       []any{fixture.userID, "   "},
			code:       "23514",
			constraint: "conversations_title_length_check",
		},
		{
			name: "学科为空白",
			query: `
				INSERT INTO conversations (user_id, subject)
				VALUES ($1, $2)
			`,
			args:       []any{fixture.userID, "   "},
			code:       "23514",
			constraint: "conversations_subject_length_check",
		},
		{
			name: "学段为空白",
			query: `
				INSERT INTO conversations (user_id, education_stage)
				VALUES ($1, $2)
			`,
			args:       []any{fixture.userID, "   "},
			code:       "23514",
			constraint: "conversations_education_stage_length_check",
		},
		{
			name: "消息序号为零",
			query: `
				INSERT INTO conversations (
					user_id,
					next_message_sequence
				)
				VALUES ($1, $2)
			`,
			args:       []any{fixture.userID, 0},
			code:       "23514",
			constraint: "conversations_next_message_sequence_check",
		},
		{
			name: "版本为零",
			query: `
				INSERT INTO conversations (user_id, version)
				VALUES ($1, $2)
			`,
			args:       []any{fixture.userID, 0},
			code:       "23514",
			constraint: "conversations_version_check",
		},
		{
			name: "更新时间早于创建时间",
			query: `
				INSERT INTO conversations (
					user_id,
					created_at,
					updated_at
				)
				VALUES ($1, $2, $3)
			`,
			args: []any{
				fixture.userID,
				now,
				now.Add(-time.Second),
			},
			code:       "23514",
			constraint: "conversations_updated_at_check",
		},
		{
			name: "删除时间早于创建时间",
			query: `
				INSERT INTO conversations (
					user_id,
					created_at,
					deleted_at
				)
				VALUES ($1, $2, $3)
			`,
			args: []any{
				fixture.userID,
				now,
				now.Add(-time.Second),
			},
			code:       "23514",
			constraint: "conversations_deleted_at_check",
		},
		{
			name: "用户不存在",
			query: `
				INSERT INTO conversations (user_id)
				VALUES ($1)
			`,
			args:       []any{missingAISchemaUUID},
			code:       "23503",
			constraint: "conversations_user_id_fkey",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := pool.Exec(
				context.Background(),
				test.query,
				test.args...,
			)

			requireAISchemaDBError(
				t,
				err,
				test.code,
				test.constraint,
			)
		})
	}
}

// TestAIConversationSchema_MessageValidStates 验证数据库接受合法的消息状态组合。
func TestAIConversationSchema_MessageValidStates(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)

	tests := []struct {
		role    string
		content string
		status  string
	}{
		{
			role:    model.MessageRoleUser,
			content: "请解释一下二分查找。",
			status:  model.MessageStatusCompleted,
		},
		{
			role:    model.MessageRoleAssistant,
			content: "",
			status:  model.MessageStatusPending,
		},
		{
			role:    model.MessageRoleAssistant,
			content: "二分查找每次排除一半搜索范围。",
			status:  model.MessageStatusCompleted,
		},
		{
			role:    model.MessageRoleAssistant,
			content: "",
			status:  model.MessageStatusFailed,
		},
	}

	for index, test := range tests {
		_, err := pool.Exec(
			context.Background(),
			`
			INSERT INTO messages (
				conversation_id,
				sequence_number,
				role,
				content,
				status
			)
			VALUES ($1, $2, $3, $4, $5)
			`,
			fixture.conversationID,
			index+1,
			test.role,
			test.content,
			test.status,
		)
		if err != nil {
			t.Fatalf(
				"合法消息状态组合写入失败：%v",
				err,
			)
		}
	}
}

// TestAIConversationSchema_MessageConstraints 验证消息字段和状态组合约束。
func TestAIConversationSchema_MessageConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	now := time.Now().UTC()

	tests := []struct {
		name       string
		sequence   int64
		role       string
		content    string
		status     string
		version    int
		createdAt  time.Time
		updatedAt  time.Time
		constraint string
	}{
		{
			name:       "消息序号为零",
			sequence:   0,
			role:       model.MessageRoleUser,
			content:    "合法内容",
			status:     model.MessageStatusCompleted,
			version:    1,
			createdAt:  now,
			updatedAt:  now,
			constraint: "messages_sequence_number_check",
		},
		{
			name:      "消息角色非法",
			sequence:  1,
			role:      "system",
			content:   "合法内容",
			status:    model.MessageStatusCompleted,
			version:   1,
			createdAt: now,
			updatedAt: now,
		},
		{
			name:      "消息状态非法",
			sequence:  1,
			role:      model.MessageRoleUser,
			content:   "合法内容",
			status:    "unknown",
			version:   1,
			createdAt: now,
			updatedAt: now,
		},
		{
			name:       "用户消息为空白",
			sequence:   1,
			role:       model.MessageRoleUser,
			content:    "   ",
			status:     model.MessageStatusCompleted,
			version:    1,
			createdAt:  now,
			updatedAt:  now,
			constraint: "messages_role_status_content_check",
		},
		{
			name:       "用户消息处于等待状态",
			sequence:   1,
			role:       model.MessageRoleUser,
			content:    "合法内容",
			status:     model.MessageStatusPending,
			version:    1,
			createdAt:  now,
			updatedAt:  now,
			constraint: "messages_role_status_content_check",
		},
		{
			name:       "等待中的回答已有内容",
			sequence:   1,
			role:       model.MessageRoleAssistant,
			content:    "不应提前保存",
			status:     model.MessageStatusPending,
			version:    1,
			createdAt:  now,
			updatedAt:  now,
			constraint: "messages_role_status_content_check",
		},
		{
			name:       "完成的回答为空白",
			sequence:   1,
			role:       model.MessageRoleAssistant,
			content:    "   ",
			status:     model.MessageStatusCompleted,
			version:    1,
			createdAt:  now,
			updatedAt:  now,
			constraint: "messages_role_status_content_check",
		},
		{
			name:      "消息内容过长",
			sequence:  1,
			role:      model.MessageRoleUser,
			content:   strings.Repeat("a", 100001),
			status:    model.MessageStatusCompleted,
			version:   1,
			createdAt: now,
			updatedAt: now,
		},
		{
			name:       "消息版本为零",
			sequence:   1,
			role:       model.MessageRoleUser,
			content:    "合法内容",
			status:     model.MessageStatusCompleted,
			version:    0,
			createdAt:  now,
			updatedAt:  now,
			constraint: "messages_version_check",
		},
		{
			name:       "消息更新时间早于创建时间",
			sequence:   1,
			role:       model.MessageRoleUser,
			content:    "合法内容",
			status:     model.MessageStatusCompleted,
			version:    1,
			createdAt:  now,
			updatedAt:  now.Add(-time.Second),
			constraint: "messages_updated_at_check",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := pool.Exec(
				context.Background(),
				`
				INSERT INTO messages (
					conversation_id,
					sequence_number,
					role,
					content,
					status,
					version,
					created_at,
					updated_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				`,
				fixture.conversationID,
				test.sequence,
				test.role,
				test.content,
				test.status,
				test.version,
				test.createdAt,
				test.updatedAt,
			)

			requireAISchemaDBError(
				t,
				err,
				"23514",
				test.constraint,
			)
		})
	}
}

// TestAIConversationSchema_MessageSequenceUnique 验证同一会话不能重复使用消息序号。
func TestAIConversationSchema_MessageSequenceUnique(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)

	createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleUser,
		"第一条消息",
		model.MessageStatusCompleted,
	)

	_, err := pool.Exec(
		context.Background(),
		`
		INSERT INTO messages (
			conversation_id,
			sequence_number,
			role,
			content,
			status
		)
		VALUES ($1, $2, $3, $4, $5)
		`,
		fixture.conversationID,
		1,
		model.MessageRoleAssistant,
		"重复序号",
		model.MessageStatusCompleted,
	)

	requireAISchemaDBError(
		t,
		err,
		"23505",
		"messages_conversation_sequence_key",
	)
}

// TestAIConversationSchema_AgentRunValidStates 验证数据库接受合法的运行状态。
func TestAIConversationSchema_AgentRunValidStates(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()

	tests := []struct {
		status       string
		startedAt    any
		finishedAt   any
		errorCode    any
		errorMessage any
	}{
		{
			status: model.AgentRunStatusPending,
		},
		{
			status:    model.AgentRunStatusRunning,
			startedAt: now,
		},
		{
			status:     model.AgentRunStatusCompleted,
			startedAt:  now,
			finishedAt: now.Add(time.Second),
		},
		{
			status:       model.AgentRunStatusFailed,
			startedAt:    now,
			finishedAt:   now.Add(time.Second),
			errorCode:    "MODEL_ERROR",
			errorMessage: "模型调用失败",
		},
		{
			status:     model.AgentRunStatusCancelled,
			finishedAt: now,
		},
	}

	for index, test := range tests {
		fixture := createAIConversationSchemaFixture(t, pool)

		_, err := pool.Exec(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				request_id,
				status,
				started_at,
				finished_at,
				error_code,
				error_message,
				created_at,
				updated_at
			)
			VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8, $9
			)
			`,
			fixture.conversationID,
			fmt.Sprintf(
				"valid_%d_%s",
				index,
				fixture.conversationID,
			),
			test.status,
			test.startedAt,
			test.finishedAt,
			test.errorCode,
			test.errorMessage,
			now,
			now,
		)
		if err != nil {
			t.Fatalf(
				"合法运行状态写入失败：%v",
				err,
			)
		}
	}
}

// TestAIConversationSchema_AgentRunConstraints 验证运行记录的字段和状态约束。
func TestAIConversationSchema_AgentRunConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	now := time.Now().UTC()

	userMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleUser,
		"用户问题",
		model.MessageStatusCompleted,
	)

	tests := []struct {
		name               string
		requestID          string
		status             string
		userMessageID      any
		assistantMessageID any
		startedAt          any
		finishedAt         any
		errorCode          any
		errorMessage       any
		version            int
		createdAt          time.Time
		updatedAt          time.Time
		constraint         string
	}{
		{
			name:       "请求编号为空白",
			requestID:  "   ",
			status:     model.AgentRunStatusPending,
			version:    1,
			createdAt:  now,
			updatedAt:  now,
			constraint: "agent_runs_request_id_length_check",
		},
		{
			name:      "运行状态非法",
			status:    "unknown",
			version:   1,
			createdAt: now,
			updatedAt: now,
		},
		{
			name:               "两种消息编号相同",
			status:             model.AgentRunStatusPending,
			userMessageID:      userMessageID,
			assistantMessageID: userMessageID,
			version:            1,
			createdAt:          now,
			updatedAt:          now,
			constraint:         "agent_runs_message_ids_check",
		},
		{
			name:         "失败错误码为空白",
			status:       model.AgentRunStatusFailed,
			startedAt:    now,
			finishedAt:   now.Add(time.Second),
			errorCode:    "   ",
			errorMessage: "模型调用失败",
			version:      1,
			createdAt:    now,
			updatedAt:    now,
			constraint:   "agent_runs_error_code_length_check",
		},
		{
			name:         "失败错误信息为空白",
			status:       model.AgentRunStatusFailed,
			startedAt:    now,
			finishedAt:   now.Add(time.Second),
			errorCode:    "MODEL_ERROR",
			errorMessage: "   ",
			version:      1,
			createdAt:    now,
			updatedAt:    now,
			constraint:   "agent_runs_error_message_length_check",
		},
		{
			name:       "运行版本为零",
			status:     model.AgentRunStatusPending,
			version:    0,
			createdAt:  now,
			updatedAt:  now,
			constraint: "agent_runs_version_check",
		},
		{
			name:       "更新时间早于创建时间",
			status:     model.AgentRunStatusPending,
			version:    1,
			createdAt:  now,
			updatedAt:  now.Add(-time.Second),
			constraint: "agent_runs_updated_at_check",
		},
		{
			name:       "结束时间早于开始时间",
			status:     model.AgentRunStatusCompleted,
			startedAt:  now,
			finishedAt: now.Add(-time.Second),
			version:    1,
			createdAt:  now.Add(-time.Minute),
			updatedAt:  now,
			constraint: "agent_runs_finished_at_check",
		},
		{
			name:       "运行中却没有开始时间",
			status:     model.AgentRunStatusRunning,
			version:    1,
			createdAt:  now,
			updatedAt:  now,
			constraint: "agent_runs_state_check",
		},
	}

	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requestID := test.requestID

			if requestID == "" {
				requestID = fmt.Sprintf(
					"invalid_%d_%s",
					index,
					fixture.conversationID,
				)
			}

			_, err := pool.Exec(
				context.Background(),
				`
				INSERT INTO agent_runs (
					conversation_id,
					user_message_id,
					assistant_message_id,
					request_id,
					status,
					started_at,
					finished_at,
					error_code,
					error_message,
					version,
					created_at,
					updated_at
				)
				VALUES (
					$1, $2, $3, $4, $5, $6,
					$7, $8, $9, $10, $11, $12
				)
				`,
				fixture.conversationID,
				test.userMessageID,
				test.assistantMessageID,
				requestID,
				test.status,
				test.startedAt,
				test.finishedAt,
				test.errorCode,
				test.errorMessage,
				test.version,
				test.createdAt,
				test.updatedAt,
			)

			requireAISchemaDBError(
				t,
				err,
				"23514",
				test.constraint,
			)
		})
	}
}

// TestAIConversationSchema_AgentRunUniqueFields 验证请求编号和消息关联不能重复。
func TestAIConversationSchema_AgentRunUniqueFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	now := time.Now().UTC()

	userMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		1,
		model.MessageRoleUser,
		"用户问题",
		model.MessageStatusCompleted,
	)

	assistantMessageID := createAIConversationSchemaMessage(
		t,
		pool,
		fixture.conversationID,
		2,
		model.MessageRoleAssistant,
		"",
		model.MessageStatusPending,
	)

	requestID := "unique_" + fixture.conversationID

	_, err := pool.Exec(
		context.Background(),
		`
		INSERT INTO agent_runs (
			conversation_id,
			user_message_id,
			assistant_message_id,
			request_id,
			status,
			started_at,
			finished_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		`,
		fixture.conversationID,
		userMessageID,
		assistantMessageID,
		requestID,
		model.AgentRunStatusCompleted,
		now,
		now.Add(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name               string
		requestID          string
		userMessageID      any
		assistantMessageID any
		constraint         string
	}{
		{
			name:       "请求编号重复",
			requestID:  requestID,
			constraint: "agent_runs_request_id_key",
		},
		{
			name:          "用户消息重复关联",
			requestID:     requestID + "_user",
			userMessageID: userMessageID,
			constraint:    "idx_agent_runs_user_message_unique",
		},
		{
			name:               "回答消息重复关联",
			requestID:          requestID + "_assistant",
			assistantMessageID: assistantMessageID,
			constraint:         "idx_agent_runs_assistant_message_unique",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := pool.Exec(
				context.Background(),
				`
				INSERT INTO agent_runs (
					conversation_id,
					user_message_id,
					assistant_message_id,
					request_id
				)
				VALUES ($1, $2, $3, $4)
				`,
				fixture.conversationID,
				test.userMessageID,
				test.assistantMessageID,
				test.requestID,
			)

			requireAISchemaDBError(
				t,
				err,
				"23505",
				test.constraint,
			)
		})
	}
}

// TestAIConversationSchema_ConcurrencyIndexes 验证任务运行和旁路线程的并发唯一不变量。
func TestAIConversationSchema_ConcurrencyIndexes(t *testing.T) {
	t.Run("同模式活跃运行冲突但主线和旁路可并行", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createAIConversationSchemaFixture(t, pool)
		now := time.Now().UTC()

		_, err := pool.Exec(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				request_id,
				status,
				mode
			)
			VALUES ($1, $2, $3, $4)
			`,
			fixture.conversationID,
			"active_main_a_"+fixture.conversationID,
			model.AgentRunStatusPending,
			model.AgentRunModeMain,
		)
		if err != nil {
			t.Fatal(err)
		}

		_, err = pool.Exec(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				request_id,
				status,
				mode,
				started_at
			)
			VALUES ($1, $2, $3, $4, $5)
			`,
			fixture.conversationID,
			"active_main_b_"+fixture.conversationID,
			model.AgentRunStatusRunning,
			model.AgentRunModeMain,
			now,
		)
		requireAISchemaDBError(
			t,
			err,
			"23505",
			"idx_agent_runs_conversation_mode_active_unique",
		)

		anchorMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			fixture.conversationID,
			1,
			model.MessageRoleAssistant,
			"已完成的主回答",
			model.MessageStatusCompleted,
		)

		var sideThreadID string
		err = pool.QueryRow(
			context.Background(),
			`
			INSERT INTO side_threads (
				conversation_id,
				anchor_message_id
			)
			VALUES ($1, $2)
			RETURNING id::text
			`,
			fixture.conversationID,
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
			"旁路问题",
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
				status,
				mode,
				side_interaction_id
			)
			VALUES ($1, $2, $3, $4, $5)
			`,
			fixture.conversationID,
			"active_side_a_"+fixture.conversationID,
			model.AgentRunStatusPending,
			model.AgentRunModeSide,
			sideInteractionID,
		)
		if err != nil {
			t.Fatal("主线活跃时旁路运行应允许创建：", err)
		}

		_, err = pool.Exec(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				request_id,
				status,
				mode,
				side_interaction_id,
				started_at
			)
			VALUES ($1, $2, $3, $4, $5, $6)
			`,
			fixture.conversationID,
			"active_side_b_"+fixture.conversationID,
			model.AgentRunStatusRunning,
			model.AgentRunModeSide,
			sideInteractionID,
			now,
		)
		requireAISchemaDBError(
			t,
			err,
			"23505",
			"idx_agent_runs_conversation_mode_active_unique",
		)
	})

	t.Run("同一锚点只允许一个未删除旁路线程", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createAIConversationSchemaFixture(t, pool)
		anchorMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			fixture.conversationID,
			1,
			model.MessageRoleAssistant,
			"可引用的主回答",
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
			fixture.conversationID,
			anchorMessageID,
		).Scan(&sideThreadID)
		if err != nil {
			t.Fatal(err)
		}

		_, err = pool.Exec(
			context.Background(),
			`
			INSERT INTO side_threads (
				conversation_id,
				anchor_message_id
			)
			VALUES ($1, $2)
			`,
			fixture.conversationID,
			anchorMessageID,
		)
		requireAISchemaDBError(
			t,
			err,
			"23505",
			"idx_side_threads_conversation_anchor_active_unique",
		)

		_, err = pool.Exec(
			context.Background(),
			`
			UPDATE side_threads
			SET deleted_at = created_at + INTERVAL '1 microsecond'
			WHERE id = $1
			`,
			sideThreadID,
		)
		if err != nil {
			t.Fatal(err)
		}

		_, err = pool.Exec(
			context.Background(),
			`
			INSERT INTO side_threads (
				conversation_id,
				anchor_message_id
			)
			VALUES ($1, $2)
			`,
			fixture.conversationID,
			anchorMessageID,
		)
		if err != nil {
			t.Fatal("删除旧线程后同一锚点应允许创建新线程：", err)
		}
	})

	t.Run("同一运行只能有一个直接重试子运行", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createAIConversationSchemaFixture(t, pool)
		now := time.Now().UTC()

		var parentRunID string
		err := pool.QueryRow(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				request_id,
				status,
				started_at,
				finished_at,
				created_at,
				updated_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $6)
			RETURNING id::text
			`,
			fixture.conversationID,
			"retry_parent_"+fixture.conversationID,
			model.AgentRunStatusCompleted,
			now,
			now.Add(time.Second),
			now,
		).Scan(&parentRunID)
		if err != nil {
			t.Fatal(err)
		}

		for index, requestID := range []string{
			"retry_child_a_" + fixture.conversationID,
			"retry_child_b_" + fixture.conversationID,
		} {
			_, err = pool.Exec(
				context.Background(),
				`
				INSERT INTO agent_runs (
					conversation_id,
					request_id,
					retry_of_run_id,
					status,
					started_at,
					finished_at,
					created_at,
					updated_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $5, $5)
				`,
				fixture.conversationID,
				requestID,
				parentRunID,
				model.AgentRunStatusCompleted,
				now.Add(time.Duration(index+2)*time.Second),
				now.Add(time.Duration(index+3)*time.Second),
			)

			if index == 0 {
				if err != nil {
					t.Fatal(err)
				}
				continue
			}

			requireAISchemaDBError(
				t,
				err,
				"23505",
				"idx_agent_runs_retry_parent_unique",
			)
		}
	})
}

// TestAIConversationSchema_DeleteRules 验证限制删除、级联删除和外键置空。
func TestAIConversationSchema_DeleteRules(t *testing.T) {
	t.Run("存在会话时不能删除用户", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createAIConversationSchemaFixture(t, pool)

		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM users WHERE id = $1",
			fixture.userID,
		)

		requireAISchemaDBError(
			t,
			err,
			"23001",
			"conversations_user_id_fkey",
		)
	})

	t.Run("删除消息后运行记录外键置空", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createAIConversationSchemaFixture(t, pool)

		userMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			fixture.conversationID,
			1,
			model.MessageRoleUser,
			"用户问题",
			model.MessageStatusCompleted,
		)

		assistantMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			fixture.conversationID,
			2,
			model.MessageRoleAssistant,
			"",
			model.MessageStatusPending,
		)

		var runID string

		err := pool.QueryRow(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				user_message_id,
				assistant_message_id,
				request_id
			)
			VALUES ($1, $2, $3, $4)
			RETURNING id::text
			`,
			fixture.conversationID,
			userMessageID,
			assistantMessageID,
			"set_null_"+fixture.conversationID,
		).Scan(&runID)
		if err != nil {
			t.Fatal(err)
		}

		_, err = pool.Exec(
			context.Background(),
			`
			DELETE FROM messages
			WHERE id = $1 OR id = $2
			`,
			userMessageID,
			assistantMessageID,
		)
		if err != nil {
			t.Fatal(err)
		}

		var storedUserMessageID *string
		var storedAssistantMessageID *string

		err = pool.QueryRow(
			context.Background(),
			`
			SELECT
				user_message_id::text,
				assistant_message_id::text
			FROM agent_runs
			WHERE id = $1
			`,
			runID,
		).Scan(
			&storedUserMessageID,
			&storedAssistantMessageID,
		)
		if err != nil {
			t.Fatal(err)
		}

		if storedUserMessageID != nil ||
			storedAssistantMessageID != nil {
			t.Fatal("消息删除后，运行记录中的消息外键应自动置空")
		}
	})

	t.Run("删除会话时级联删除消息和运行记录", func(t *testing.T) {
		pool := setupTestDB(t)
		fixture := createAIConversationSchemaFixture(t, pool)

		userMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			fixture.conversationID,
			1,
			model.MessageRoleUser,
			"用户问题",
			model.MessageStatusCompleted,
		)

		assistantMessageID := createAIConversationSchemaMessage(
			t,
			pool,
			fixture.conversationID,
			2,
			model.MessageRoleAssistant,
			"",
			model.MessageStatusPending,
		)

		_, err := pool.Exec(
			context.Background(),
			`
			INSERT INTO agent_runs (
				conversation_id,
				user_message_id,
				assistant_message_id,
				request_id
			)
			VALUES ($1, $2, $3, $4)
			`,
			fixture.conversationID,
			userMessageID,
			assistantMessageID,
			"cascade_"+fixture.conversationID,
		)
		if err != nil {
			t.Fatal(err)
		}

		_, err = pool.Exec(
			context.Background(),
			"DELETE FROM conversations WHERE id = $1",
			fixture.conversationID,
		)
		if err != nil {
			t.Fatal(err)
		}

		var messageCount int
		var runCount int

		err = pool.QueryRow(
			context.Background(),
			`
			SELECT
				(
					SELECT COUNT(*)
					FROM messages
					WHERE conversation_id = $1
				),
				(
					SELECT COUNT(*)
					FROM agent_runs
					WHERE conversation_id = $1
				)
			`,
			fixture.conversationID,
		).Scan(
			&messageCount,
			&runCount,
		)
		if err != nil {
			t.Fatal(err)
		}

		if messageCount != 0 || runCount != 0 {
			t.Fatalf(
				"会话删除后仍有数据：消息 %d 条，运行记录 %d 条",
				messageCount,
				runCount,
			)
		}
	})
}

// createAIConversationSchemaFixture 创建相互独立的用户和会话测试数据。
func createAIConversationSchemaFixture(
	t *testing.T,
	pool *pgxpool.Pool,
) aiConversationSchemaFixture {
	t.Helper()

	ctx := context.Background()
	username := fmt.Sprintf(
		"g5_%x",
		time.Now().UnixNano(),
	)

	var userID string

	err := pool.QueryRow(
		ctx,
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

	// 先注册用户清理；Cleanup 按后进先出执行，因此会话会先被删除。
	t.Cleanup(func() {
		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM users WHERE id = $1",
			userID,
		)
		if err != nil {
			t.Errorf("清理 AI 会话测试用户失败：%v", err)
		}
	})

	var conversationID string

	err = pool.QueryRow(
		ctx,
		`
		INSERT INTO conversations (user_id)
		VALUES ($1)
		RETURNING id::text
		`,
		userID,
	).Scan(&conversationID)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM conversations WHERE id = $1",
			conversationID,
		)
		if err != nil {
			t.Errorf("清理 AI 会话测试数据失败：%v", err)
		}
	})

	return aiConversationSchemaFixture{
		userID:         userID,
		conversationID: conversationID,
	}
}

// createAIConversationSchemaMessage 创建一条符合数据库约束的测试消息。
func createAIConversationSchemaMessage(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	sequenceNumber int64,
	role string,
	content string,
	status string,
) string {
	t.Helper()

	var messageID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO messages (
			conversation_id,
			sequence_number,
			role,
			content,
			status
		)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id::text
		`,
		conversationID,
		sequenceNumber,
		role,
		content,
		status,
	).Scan(&messageID)
	if err != nil {
		t.Fatal(err)
	}

	return messageID
}

// requireAISchemaDBError 同时验证数据库错误码和约束名称。
func requireAISchemaDBError(
	t *testing.T,
	err error,
	expectedCode string,
	expectedConstraint string,
) {
	t.Helper()

	var pgErr *pgconn.PgError

	if !errors.As(err, &pgErr) {
		t.Fatalf(
			"预期 PostgreSQL 数据库错误，实际为 %v",
			err,
		)
	}

	if pgErr.Code != expectedCode {
		t.Fatalf(
			"预期数据库错误码 %s，实际为 %s：%v",
			expectedCode,
			pgErr.Code,
			err,
		)
	}

	if expectedConstraint != "" &&
		pgErr.ConstraintName != expectedConstraint {
		t.Fatalf(
			"预期约束 %s，实际为 %s",
			expectedConstraint,
			pgErr.ConstraintName,
		)
	}
}
