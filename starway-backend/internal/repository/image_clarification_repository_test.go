package repository

import (
	"bytes"
	"context" // 提供数据库操作与并发用例的上下文。
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

// 本文件是任务 12 的澄清仓储用例。夹具复用任务 6 的带图运行夹具
// （runImageFixture）与任务 11 的视觉分析辅助，不另起一套数据库脚手架。

// clarificationFixture 是"一次带图主线运行 + 一份 needs_clarification 分析"的现场。
//
// turn 是原运行的用户消息、助手消息与运行三件套（此时运行处于 running），
// images 是按 ordinal 排好的图片指纹输入，question 是分析里冻结的澄清问题。
type clarificationFixture struct {
	fixture runImageFixture

	turn *AgentRunTurn

	images []VisionSourceFingerprintImage

	question string
}

// newClarificationFixture 建立现场：两张 ready 图片 → pending 运行 → running →
// 保存一份 needs_clarification 分析。
func newClarificationFixture(
	t *testing.T,
	question string,
) clarificationFixture {
	t.Helper()

	base := newRunImageFixture(t)

	// 图片的创建时间要比"现在"早一段：ai_images_expires_at_check 要求
	// expires_at > created_at，只有创建时间在过去，"收窄到期时间到已过期"
	// 这种边界构造才不会被约束直接拒绝。
	imageTime := time.Now().Add(-time.Hour)

	imageIDs := []string{
		insertRunImageRow(
			t,
			base,
			"clar-a",
			model.AIImageStatusReady,
			imageTime,
		),
		insertRunImageRow(
			t,
			base,
			"clar-b",
			model.AIImageStatusReady,
			imageTime,
		),
	}

	turn, err := base.runs.CreatePending(
		context.Background(),
		CreatePendingAgentRunInput{
			ConversationID:   base.images.conversationID,
			UserID:           base.images.userID,
			RequestID:        "clar_source_" + uuid.NewString(),
			UserContent:      "求角 A 的度数",
			ImageIDs:         imageIDs,
			BoundTTL:         time.Hour,
			MemorySearchMode: model.AgentRunMemorySearchModeForce,
		},
	)
	requireAIImageRepoNoError(t, err, "创建原运行")

	started, err := base.runs.Start(
		context.Background(),
		turn.Run.ID,
		turn.Run.Version,
		time.Now(),
	)
	requireAIImageRepoNoError(t, err, "启动原运行")

	turn.Run = *started

	fixture := clarificationFixture{
		fixture:  base,
		turn:     turn,
		images:   aiImageRepoVisionImagesOf(turn.Images),
		question: question,
	}

	_, err = base.images.repo.SaveMessageVisionAnalysis(
		context.Background(),
		fixture.analysisInput(t, question),
	)
	requireAIImageRepoNoError(t, err, "保存 needs_clarification 分析")

	return fixture
}

// analysisInput 构造一份挂在原运行上的 needs_clarification 分析输入。
func (fixture clarificationFixture) analysisInput(
	t *testing.T,
	question string,
) SaveMessageVisionAnalysisInput {
	t.Helper()

	return SaveMessageVisionAnalysisInput{
		MessageID:  fixture.turn.UserMessage.ID,
		AgentRunID: fixture.turn.Run.ID,
		SourceFingerprint: aiImageRepoVisionFingerprint(
			t,
			fixture.turn.UserMessage.Content,
			fixture.images,
		),
		Status:        model.VisionAnalysisStatusNeedsClarification,
		ModelName:     aiImageRepoVisionModelName,
		PromptVersion: aiImageRepoVisionPromptVersion,
		SchemaVersion: aiImageRepoVisionSchemaVersion,
		AnalysisJSON: json.RawMessage(
			clarificationAnalysisJSON(fixture.turn.Images, question),
		),
		CompactProjection: "视觉状态：needs_clarification\n疑点：题干末行看不清",
	}
}

// complete 调用原子完成方法。
func (fixture clarificationFixture) complete(
	t *testing.T,
	question string,
) (*CompleteAgentRunWithImageClarificationResult, error) {
	t.Helper()

	run, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
	if err != nil {
		t.Fatalf("读取原运行版本失败：%s", describeAIImageRepoError(err))
	}

	return fixture.fixture.runs.CompleteWithImageClarification(
		context.Background(),
		CompleteAgentRunWithImageClarificationInput{
			RunID:                 fixture.turn.Run.ID,
			ExpectedVersion:       run.Version,
			FinishedAt:            aiImageRepoDBTime(t, fixture.fixture.pool),
			ClarificationQuestion: question,
		},
	)
}

// resolve 调用原子回答方法。
func (fixture clarificationFixture) resolve(
	t *testing.T,
	clarificationID string,
	requestID string,
	answer string,
) (*ResolveImageClarificationResult, error) {
	t.Helper()

	return NewImageClarificationRepository(
		fixture.fixture.pool,
	).Resolve(
		context.Background(),
		ResolveImageClarificationInput{
			UserID:          fixture.fixture.images.userID,
			ClarificationID: clarificationID,
			RequestID:       requestID,
			AnswerContent:   answer,
			BoundTTL:        time.Hour,
		},
	)
}

// requireCompleted 断言现场已经原子完成并返回 pending 澄清。
func (fixture clarificationFixture) requireCompleted(
	t *testing.T,
	result *CompleteAgentRunWithImageClarificationResult,
	err error,
) model.ImageClarification {
	t.Helper()

	requireAIImageRepoNoError(t, err, "原子完成原运行")

	if result == nil {
		t.Fatal("原子完成必须返回提交后的运行与澄清")
	}

	if result.Run.Status != model.AgentRunStatusCompleted ||
		result.Run.FinishedAt == nil {
		t.Fatalf("原运行必须已经是终态：%s", result.Run.Status)
	}

	clarification := result.Clarification

	if clarification.Status != model.ImageClarificationStatusPending ||
		clarification.QuestionContent != fixture.question {
		t.Fatalf(
			"澄清必须是 pending 且问题与分析一致：%s / %q",
			clarification.Status,
			clarification.QuestionContent,
		)
	}

	if clarification.AnswerContent != nil ||
		clarification.AnswerRequestID != nil ||
		clarification.ContinuationRequestID != nil ||
		clarification.ResolvedAt != nil {
		t.Fatal("pending 澄清的回答、两个请求编号与终止时间必须全为空")
	}

	// 返回值必须与已提交的行一致，而不是提交前的快照。
	stored, ok := loadClarificationRow(t, fixture.fixture.pool, clarification.ID)
	if !ok {
		t.Fatalf("澄清行没有落库：%s", clarification.ID)
	}

	requireClarificationEqual(t, stored, clarification, "返回的澄清与已提交行")

	return clarification
}

// clarificationAnalysisJSON 构造一份真实形状的 needs_clarification 分析 JSON。
//
// images 数组里的编号与 ordinal 必须与真实图片一致：澄清上下文的加载会拿它
// 与当前运行的有序图片逐个比对。
func clarificationAnalysisJSON(
	images []model.AIImage,
	question string,
) string {
	parts := make([]string, 0, len(images))

	for index, image := range images {
		parts = append(parts, fmt.Sprintf(
			`{"id":%q,"ordinal":%d,"transcribed_text":"题干末行","observations":[],"quality_issues":[]}`,
			image.ID,
			index+1,
		))
	}

	return fmt.Sprintf(
		`{"schema_version":%q,"status":"needs_clarification","images":[%s],`+
			`"cross_image_notes":[],`+
			`"uncertainties":[{"description":"题干末行看不清","image_ids":[%q]}],`+
			`"clarification_question":%q}`,
		aiImageRepoVisionSchemaVersion,
		strings.Join(parts, ","),
		images[0].ID,
		question,
	)
}

// ---------------------------------------------------------------------------
// 独立读取与断言辅助：全部直接查库，不复用生产扫描器，避免"实现错、断言同错"。
// ---------------------------------------------------------------------------

// clarificationRowColumns 是断言用到的澄清列清单，时间戳保持原生类型。
const clarificationRowColumns = `
		id::text,
		conversation_id::text,
		source_message_id::text,
		COALESCE(source_run_id::text, ''),
		question_content,
		COALESCE(answer_content, ''),
		status,
		COALESCE(answer_request_id, ''),
		COALESCE(continuation_request_id, ''),
		resolved_at,
		created_at,
		updated_at,
		version
	`

// 说明：上面的原生时间戳列用于逐字段比较，下面的纯文本列用于"逐列不变"的快照
// 比较；两边列顺序必须一致，列数都是 13。

// clarificationRowTextColumns 是同一批列的纯文本形式，供逐列快照比较。
const clarificationRowTextColumns = `
		id::text,
		conversation_id::text,
		source_message_id::text,
		COALESCE(source_run_id::text, ''),
		question_content,
		COALESCE(answer_content, ''),
		status,
		COALESCE(answer_request_id, ''),
		COALESCE(continuation_request_id, ''),
		COALESCE(resolved_at::text, ''),
		created_at::text,
		updated_at::text,
		version::text
	`

// clarificationRowSnapshot 读取澄清行的整行文本快照。
func clarificationRowSnapshot(
	t *testing.T,
	pool *pgxpool.Pool,
	clarificationID string,
) []string {
	t.Helper()

	values := make([]string, 13)
	destinations := make([]any, len(values))

	for index := range values {
		destinations[index] = &values[index]
	}

	err := pool.QueryRow(
		context.Background(),
		"SELECT "+clarificationRowTextColumns+
			" FROM image_clarifications WHERE id = $1::uuid",
		clarificationID,
	).Scan(destinations...)
	if err != nil {
		t.Fatalf("读取澄清行快照失败：%s", describeAIImageRepoError(err))
	}

	return values
}

// requireClarificationRowUnchanged 断言澄清行逐列未变。
func requireClarificationRowUnchanged(
	t *testing.T,
	pool *pgxpool.Pool,
	clarificationID string,
	before []string,
	label string,
) {
	t.Helper()

	after := clarificationRowSnapshot(t, pool, clarificationID)

	for index := range before {
		if before[index] != after[index] {
			t.Fatalf(
				"%s：第 %d 列发生变化，前=%q 后=%q",
				label,
				index+1,
				before[index],
				after[index],
			)
		}
	}
}

// loadClarificationRow 读取一条澄清行。
func loadClarificationRow(
	t *testing.T,
	pool *pgxpool.Pool,
	clarificationID string,
) (model.ImageClarification, bool) {
	t.Helper()

	var clarification model.ImageClarification
	var answerContent string
	var answerRequestID string
	var continuationRequestID string

	err := pool.QueryRow(
		context.Background(),
		"SELECT "+clarificationRowColumns+
			" FROM image_clarifications WHERE id = $1::uuid",
		clarificationID,
	).Scan(
		&clarification.ID,
		&clarification.ConversationID,
		&clarification.SourceMessageID,
		&clarification.SourceRunID,
		&clarification.QuestionContent,
		&answerContent,
		&clarification.Status,
		&answerRequestID,
		&continuationRequestID,
		&clarification.ResolvedAt,
		&clarification.CreatedAt,
		&clarification.UpdatedAt,
		&clarification.Version,
	)
	if err != nil {
		return clarification, false
	}

	if answerContent != "" {
		clarification.AnswerContent = &answerContent
	}

	if answerRequestID != "" {
		clarification.AnswerRequestID = &answerRequestID
	}

	if continuationRequestID != "" {
		clarification.ContinuationRequestID = &continuationRequestID
	}

	return clarification, true
}

// loadClarificationSourceRunID 读取澄清行的 source_run_id 原始文本。
func loadClarificationSourceRunID(
	t *testing.T,
	pool *pgxpool.Pool,
	clarificationID string,
) string {
	t.Helper()

	snapshot := clarificationRowSnapshot(t, pool, clarificationID)

	return snapshot[3]
}

// loadRunRow 读取一条运行的原始行。
func loadRunRow(
	t *testing.T,
	pool *pgxpool.Pool,
	runID string,
) (model.AgentRun, error) {
	t.Helper()

	var run model.AgentRun

	err := pool.QueryRow(
		context.Background(),
		"SELECT"+agentRunColumns+" FROM agent_runs WHERE id = $1::uuid",
		runID,
	).Scan(
		&run.ID,
		&run.ConversationID,
		&run.UserMessageID,
		&run.AssistantMessageID,
		&run.Mode,
		&run.MemorySearchMode,
		&run.SideInteractionID,
		&run.RetryOfRunID,
		&run.RequestID,
		&run.Status,
		&run.StartedAt,
		&run.FinishedAt,
		&run.ErrorCode,
		&run.ErrorMessage,
		&run.Version,
		&run.CreatedAt,
		&run.UpdatedAt,
		&run.ReviewSessionID,
		&run.ReviewItemID,
	)

	return run, err
}

// loadMessageRow 读取一条消息的正文、状态与版本。
func loadMessageRow(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
) (string, string, int) {
	t.Helper()

	var content string
	var status string
	var version int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT content, status, version
		FROM messages
		WHERE id = $1::uuid
		`,
		messageID,
	).Scan(&content, &status, &version)
	if err != nil {
		t.Fatalf("读取消息行失败：%s", describeAIImageRepoError(err))
	}

	return content, status, version
}

// conversationVersion 读取会话版本。
func conversationVersion(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
) int {
	t.Helper()

	var version int

	err := pool.QueryRow(
		context.Background(),
		"SELECT version FROM conversations WHERE id = $1::uuid",
		conversationID,
	).Scan(&version)
	if err != nil {
		t.Fatalf("读取会话版本失败：%s", describeAIImageRepoError(err))
	}

	return version
}

// countConversationMessages 统计会话里的消息条数。
func countConversationMessages(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
) int {
	t.Helper()

	var total int

	err := pool.QueryRow(
		context.Background(),
		"SELECT COUNT(*) FROM messages WHERE conversation_id = $1::uuid",
		conversationID,
	).Scan(&total)
	if err != nil {
		t.Fatalf("统计消息失败：%s", describeAIImageRepoError(err))
	}

	return total
}

// countConversationRuns 统计会话里的运行条数。
func countConversationRuns(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
) int {
	t.Helper()

	var total int

	err := pool.QueryRow(
		context.Background(),
		"SELECT COUNT(*) FROM agent_runs WHERE conversation_id = $1::uuid",
		conversationID,
	).Scan(&total)
	if err != nil {
		t.Fatalf("统计运行失败：%s", describeAIImageRepoError(err))
	}

	return total
}

// countClarifications 统计会话里的澄清条数。
func countClarifications(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
) int {
	t.Helper()

	var total int

	err := pool.QueryRow(
		context.Background(),
		"SELECT COUNT(*) FROM image_clarifications WHERE conversation_id = $1::uuid",
		conversationID,
	).Scan(&total)
	if err != nil {
		t.Fatalf("统计澄清失败：%s", describeAIImageRepoError(err))
	}

	return total
}

// requireClarificationEqual 逐字段比较两条澄清。
func requireClarificationEqual(
	t *testing.T,
	actual model.ImageClarification,
	expected model.ImageClarification,
	label string,
) {
	t.Helper()

	if actual.ID != expected.ID ||
		actual.ConversationID != expected.ConversationID ||
		actual.SourceMessageID != expected.SourceMessageID ||
		actual.QuestionContent != expected.QuestionContent ||
		actual.Status != expected.Status ||
		actual.Version != expected.Version {
		t.Fatalf("%s：稳定字段不一致", label)
	}

	if !requireOptionalStringEqual(actual.AnswerContent, expected.AnswerContent) ||
		!requireOptionalStringEqual(
			actual.AnswerRequestID,
			expected.AnswerRequestID,
		) ||
		!requireOptionalStringEqual(
			actual.ContinuationRequestID,
			expected.ContinuationRequestID,
		) ||
		!requireOptionalStringEqual(actual.SourceRunID, expected.SourceRunID) {
		t.Fatalf("%s：可空字段不一致", label)
	}
}

// requireOptionalStringEqual 比较两个可空字符串。
func requireOptionalStringEqual(
	left *string,
	right *string,
) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}

	return *left == *right
}

// requireClarificationPending 断言澄清仍是待处理且指定列未变。
func requireClarificationPending(
	t *testing.T,
	pool *pgxpool.Pool,
	clarificationID string,
	label string,
) {
	t.Helper()

	clarification, ok := loadClarificationRow(t, pool, clarificationID)
	if !ok {
		t.Fatalf("%s：澄清行不存在", label)
	}

	if clarification.Status != model.ImageClarificationStatusPending {
		t.Fatalf("%s：澄清状态=%s，期望 pending", label, clarification.Status)
	}
}

// ---------------------------------------------------------------------------
// 5.2 原运行完成与创建 pending 必须原子
// ---------------------------------------------------------------------------

// TestImageClarificationRepository_CompleteAtomicSuccess 验证原子完成的成功路径。
func TestImageClarificationRepository_CompleteAtomicSuccess(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	beforeRun, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
	requireAIImageRepoNoError(t, err, "读取原运行")

	result, err := fixture.complete(t, fixture.question)
	clarification := fixture.requireCompleted(t, result, err)

	if result.Run.Version != beforeRun.Version+1 {
		t.Fatalf(
			"原运行版本应推进 1 步：前=%d 后=%d",
			beforeRun.Version,
			result.Run.Version,
		)
	}

	// 助手消息必须被同一事务写成完成态，正文就是学生看到的澄清问题。
	content, status, version := loadMessageRow(
		t,
		fixture.fixture.pool,
		fixture.turn.AssistantMessage.ID,
	)

	if content != fixture.question ||
		status != model.MessageStatusCompleted {
		t.Fatalf("助手消息必须完成且正文为澄清问题：%q / %s", content, status)
	}

	if version != fixture.turn.AssistantMessage.Version+1 {
		t.Fatalf("助手消息版本应推进 1 步：%d", version)
	}

	// 用户消息不能被改写。
	userContent, userStatus, _ := loadMessageRow(
		t,
		fixture.fixture.pool,
		fixture.turn.UserMessage.ID,
	)

	if userContent != fixture.turn.UserMessage.Content ||
		userStatus != model.MessageStatusCompleted {
		t.Fatalf("原用户消息不得被改写：%q / %s", userContent, userStatus)
	}

	// 来源运行指向原运行与原作者消息，且来源运行被删除时指针才会置空。
	if loadClarificationSourceRunID(
		t,
		fixture.fixture.pool,
		clarification.ID,
	) != fixture.turn.Run.ID {
		t.Fatal("澄清的来源运行必须是产生它的运行")
	}

	if clarification.SourceMessageID != fixture.turn.UserMessage.ID {
		t.Fatal("澄清的来源消息必须是原用户消息")
	}

	if clarification.CreatedAt.After(clarification.UpdatedAt) {
		t.Fatal("澄清的创建时间不得晚于更新时间")
	}

	// 按编号和用户读取能拿到同一行；跨用户读取必须 NotFound。
	repo := NewImageClarificationRepository(fixture.fixture.pool)

	stored, err := repo.GetByIDForUser(
		context.Background(),
		clarification.ID,
		fixture.fixture.images.userID,
	)
	requireAIImageRepoNoError(t, err, "按编号与用户读取澄清")
	requireClarificationEqual(t, *stored, clarification, "按编号读取的澄清")

	otherUserID := createAIImageRepoOtherUser(t, fixture.fixture.pool)

	_, err = repo.GetByIDForUser(
		context.Background(),
		clarification.ID,
		otherUserID,
	)
	requireAIImageRepoError(t, err, ErrImageClarificationNotFound, "跨用户读取")

	// 来源运行本身不是继续运行，不得命中澄清上下文。
	context_, err := repo.LoadContextByRun(
		context.Background(),
		fixture.turn.Run.ID,
		fixture.fixture.images.userID,
	)
	requireAIImageRepoNoError(t, err, "来源运行的澄清上下文")
	if context_ != nil {
		t.Fatal("来源运行不是继续运行，不得携带澄清上下文")
	}
}

// TestImageClarificationRepository_CompleteRollsBackOnBrokenState 验证任一步失败都不留半状态。
func TestImageClarificationRepository_CompleteRollsBackOnBrokenState(t *testing.T) {
	cases := []struct {
		name string

		question string

		breakScene func(t *testing.T, fixture clarificationFixture)

		expected error
	}{
		{
			name:     "缺少视觉分析",
			question: "请问题干最后一行写的是什么？",
			breakScene: func(t *testing.T, fixture clarificationFixture) {
				deleteVisionAnalysis(t, fixture)
			},
			expected: ErrImageClarificationStateConflict,
		},
		{
			name:     "分析状态是 sufficient",
			question: "请问题干最后一行写的是什么？",
			breakScene: func(t *testing.T, fixture clarificationFixture) {
				setVisionAnalysisStatus(
					t,
					fixture,
					model.VisionAnalysisStatusSufficient,
				)
			},
			expected: ErrImageClarificationStateConflict,
		},
		{
			name:     "分析里的问题与传入的不一致",
			question: "题干最后一行写的是什么？",
			expected: ErrImageClarificationStateConflict,
		},
		{
			name:     "助手消息已不是等待中",
			question: "请问题干最后一行写的是什么？",
			breakScene: func(t *testing.T, fixture clarificationFixture) {
				setMessageStatus(
					t,
					fixture,
					fixture.turn.AssistantMessage.ID,
					model.MessageStatusFailed,
				)
			},
			expected: ErrImageClarificationStateConflict,
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

			if test.breakScene != nil {
				test.breakScene(t, fixture)
			}

			runBefore, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
			requireAIImageRepoNoError(t, err, "读取破坏后的原运行")

			messageContentBefore, messageStatusBefore, messageVersionBefore :=
				loadMessageRow(
					t,
					fixture.fixture.pool,
					fixture.turn.AssistantMessage.ID,
				)

			clarificationBefore := countClarifications(
				t,
				fixture.fixture.pool,
				fixture.fixture.images.conversationID,
			)

			result, err := fixture.complete(t, test.question)
			if result != nil {
				t.Fatal("失败路径不得返回半份结果")
			}

			requireAIImageRepoError(t, err, test.expected, "破坏关系后的原子完成")

			// 原运行必须完全没被碰过：失败路径不得留下"运行已完成但没有
			// 澄清行"这种半状态。
			runAfter, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
			requireAIImageRepoNoError(t, err, "重新读取原运行")

			if runAfter.Status != runBefore.Status ||
				runAfter.Version != runBefore.Version ||
				(runAfter.FinishedAt == nil) != (runBefore.FinishedAt == nil) {
				t.Fatalf(
					"失败路径改动了原运行：%s/%d -> %s/%d",
					runBefore.Status,
					runBefore.Version,
					runAfter.Status,
					runAfter.Version,
				)
			}

			messageContentAfter, messageStatusAfter, messageVersionAfter :=
				loadMessageRow(
					t,
					fixture.fixture.pool,
					fixture.turn.AssistantMessage.ID,
				)

			if messageContentAfter != messageContentBefore ||
				messageStatusAfter != messageStatusBefore ||
				messageVersionAfter != messageVersionBefore {
				t.Fatal("失败路径改动了助手消息")
			}

			if countClarifications(
				t,
				fixture.fixture.pool,
				fixture.fixture.images.conversationID,
			) != clarificationBefore {
				t.Fatal("失败路径不得产生澄清行")
			}
		})
	}
}

// TestImageClarificationRepository_CompleteVersionConflict 验证版本不符时不写任何行。
func TestImageClarificationRepository_CompleteVersionConflict(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	run, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
	requireAIImageRepoNoError(t, err, "读取原运行")

	_, err = fixture.fixture.runs.CompleteWithImageClarification(
		context.Background(),
		CompleteAgentRunWithImageClarificationInput{
			RunID:                 fixture.turn.Run.ID,
			ExpectedVersion:       run.Version + 1,
			FinishedAt:            aiImageRepoDBTime(t, fixture.fixture.pool),
			ClarificationQuestion: fixture.question,
		},
	)
	requireAIImageRepoError(
		t,
		err,
		ErrAgentRunStateConflict,
		"版本不符的原子完成",
	)

	requireClarificationPendingCount(t, fixture, 0, "版本不符")
}

// TestImageClarificationRepository_CompleteInputBoundaries 验证问题边界在事务之前失败。
func TestImageClarificationRepository_CompleteInputBoundaries(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	cases := []struct {
		name     string
		question string
	}{
		{name: "空问题", question: ""},
		{name: "只有空白", question: "   "},
		{name: "带首尾空白", question: " 请问题干最后一行写的是什么？ "},
		{name: "超长问题", question: strings.Repeat("问", 1001)},
		{name: "非法 UTF-8", question: string([]byte{0xff, 0xfe})},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			run, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
			requireAIImageRepoNoError(t, err, "读取原运行")

			_, err = fixture.fixture.runs.CompleteWithImageClarification(
				context.Background(),
				CompleteAgentRunWithImageClarificationInput{
					RunID:                 fixture.turn.Run.ID,
					ExpectedVersion:       run.Version,
					FinishedAt:            aiImageRepoDBTime(t, fixture.fixture.pool),
					ClarificationQuestion: test.question,
				},
			)
			requireAIImageRepoError(
				t,
				err,
				ErrInvalidVisionAnalysisInput,
				"非法问题的原子完成",
			)
		})
	}

	// 1000 字符是合法上界，必须真的能完成。问题要与分析里冻结的那一份完全
	// 一致，因此另起一个现场：换问题本身就是"不一致"这一条失败用例。
	boundedQuestion := strings.Repeat("问", 1000)
	boundedFixture := newClarificationFixture(t, boundedQuestion)

	boundedResult, boundedErr := mustCompleteWithQuestion(
		t,
		boundedFixture,
		boundedQuestion,
	)
	boundedFixture.requireCompleted(t, boundedResult, boundedErr)

	if utf8.RuneCountInString("问") != 1 {
		t.Fatal("字符计数口径被破坏")
	}
}

// mustCompleteWithQuestion 用指定问题调用原子完成，失败即终止用例。
func mustCompleteWithQuestion(
	t *testing.T,
	fixture clarificationFixture,
	question string,
) (*CompleteAgentRunWithImageClarificationResult, error) {
	t.Helper()

	run, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
	if err != nil {
		t.Fatalf("读取原运行失败：%s", describeAIImageRepoError(err))
	}

	return fixture.fixture.runs.CompleteWithImageClarification(
		context.Background(),
		CompleteAgentRunWithImageClarificationInput{
			RunID:                 fixture.turn.Run.ID,
			ExpectedVersion:       run.Version,
			FinishedAt:            aiImageRepoDBTime(t, fixture.fixture.pool),
			ClarificationQuestion: question,
		},
	)
}

// requireClarificationPendingCount 断言会话里的 pending 澄清条数。
func requireClarificationPendingCount(
	t *testing.T,
	fixture clarificationFixture,
	expected int,
	label string,
) {
	t.Helper()

	var total int

	err := fixture.fixture.pool.QueryRow(
		context.Background(),
		`
		SELECT COUNT(*)
		FROM image_clarifications
		WHERE conversation_id = $1::uuid
			AND status = 'pending'
		`,
		fixture.fixture.images.conversationID,
	).Scan(&total)
	if err != nil {
		t.Fatalf("%s：统计 pending 澄清失败：%s", label, describeAIImageRepoError(err))
	}

	if total != expected {
		t.Fatalf("%s：pending 澄清=%d，期望 %d", label, total, expected)
	}
}

// deleteVisionAnalysis 删除原运行的分析行，模拟分析缺失。
func deleteVisionAnalysis(
	t *testing.T,
	fixture clarificationFixture,
) {
	t.Helper()

	_, err := fixture.fixture.pool.Exec(
		context.Background(),
		`
		DELETE FROM message_vision_analyses
		WHERE agent_run_id = $1::uuid
		`,
		fixture.turn.Run.ID,
	)
	requireAIImageRepoNoError(t, err, "删除分析行")
}

// setVisionAnalysisStatus 改写分析行状态。
func setVisionAnalysisStatus(
	t *testing.T,
	fixture clarificationFixture,
	status string,
) {
	t.Helper()

	_, err := fixture.fixture.pool.Exec(
		context.Background(),
		`
		UPDATE message_vision_analyses
		SET status = $2
		WHERE agent_run_id = $1::uuid
		`,
		fixture.turn.Run.ID,
		status,
	)
	requireAIImageRepoNoError(t, err, "改写分析状态")
}

// setMessageStatus 改写消息状态。
func setMessageStatus(
	t *testing.T,
	fixture clarificationFixture,
	messageID string,
	status string,
) {
	t.Helper()

	_, err := fixture.fixture.pool.Exec(
		context.Background(),
		`
		UPDATE messages
		SET status = $2
		WHERE id = $1::uuid
		`,
		messageID,
		status,
	)
	requireAIImageRepoNoError(t, err, "改写消息状态")
}

// TestAgentRunRepository_CompleteWithImageClarificationIndependentOfOtherPending
// 验证同会话旧 pending 被原子废弃、新行建立，且不影响其他会话。
func TestAgentRunRepository_CompleteWithImageClarificationAbandonsOtherPending(t *testing.T) {
	first := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	firstResult, err := first.complete(t, first.question)
	firstClarification := first.requireCompleted(t, firstResult, err)

	// 另一个会话里的 pending 澄清：同一次新完成不得碰它。
	otherConversationID := createRunImageConversation(
		t,
		first.fixture,
		"另一个会话",
	)

	otherImages := []string{
		insertRunImageRow(
			t,
			first.fixture,
			"other-a",
			model.AIImageStatusReady,
			time.Now(),
		),
	}

	otherTurn, err := createRunImagePending(
		t,
		first.fixture,
		otherConversationID,
		"clar_other_"+uuid.NewString(),
		"另一个问题",
		otherImages,
		time.Hour,
	)
	requireAIImageRepoNoError(t, err, "另一个会话的提问")

	started, err := first.fixture.runs.Start(
		context.Background(),
		otherTurn.Run.ID,
		otherTurn.Run.Version,
		time.Now(),
	)
	requireAIImageRepoNoError(t, err, "启动另一个会话的运行")

	otherTurn.Run = *started

	otherFixture := clarificationFixture{
		fixture:  first.fixture,
		turn:     otherTurn,
		images:   aiImageRepoVisionImagesOf(otherTurn.Images),
		question: "另一个会话的澄清问题",
	}

	_, err = first.fixture.images.repo.SaveMessageVisionAnalysis(
		context.Background(),
		otherFixture.analysisInput(t, otherFixture.question),
	)
	requireAIImageRepoNoError(t, err, "保存另一个会话的分析")

	otherResult, err := otherFixture.complete(t, otherFixture.question)
	otherClarification := otherFixture.requireCompleted(t, otherResult, err)

	// 同会话的第二条：原运行已经完成，同一会话可以再发起一次提问。
	secondImages := []string{
		insertRunImageRow(
			t,
			first.fixture,
			"clar-c",
			model.AIImageStatusReady,
			time.Now(),
		),
	}

	secondTurn, err := createRunImagePending(
		t,
		first.fixture,
		first.fixture.images.conversationID,
		"clar_second_"+uuid.NewString(),
		"第二个问题",
		secondImages,
		time.Hour,
	)
	requireAIImageRepoNoError(t, err, "同会话第二次提问")

	secondStarted, err := first.fixture.runs.Start(
		context.Background(),
		secondTurn.Run.ID,
		secondTurn.Run.Version,
		time.Now(),
	)
	requireAIImageRepoNoError(t, err, "启动同会话第二次运行")

	secondTurn.Run = *secondStarted

	secondFixture := clarificationFixture{
		fixture:  first.fixture,
		turn:     secondTurn,
		images:   aiImageRepoVisionImagesOf(secondTurn.Images),
		question: "请问题干第一行写的是什么？",
	}

	_, err = first.fixture.images.repo.SaveMessageVisionAnalysis(
		context.Background(),
		secondFixture.analysisInput(t, secondFixture.question),
	)
	requireAIImageRepoNoError(t, err, "保存第二次分析")

	secondResult, err := secondFixture.complete(t, secondFixture.question)
	secondClarification := secondFixture.requireCompleted(t, secondResult, err)

	// 旧行被同一事务转成 abandoned：状态、终止时间与版本都变了。
	abandoned, ok := loadClarificationRow(
		t,
		first.fixture.pool,
		firstClarification.ID,
	)
	if !ok {
		t.Fatal("旧澄清行不见了")
	}

	if abandoned.Status != model.ImageClarificationStatusAbandoned {
		t.Fatalf("旧澄清状态=%s，期望 abandoned", abandoned.Status)
	}

	if abandoned.ResolvedAt == nil {
		t.Fatal("abandoned 必须写入终止时间")
	}

	if abandoned.Version != firstClarification.Version+1 {
		t.Fatalf("旧澄清版本=%d，期望 %d", abandoned.Version, firstClarification.Version+1)
	}

	if abandoned.AnswerRequestID != nil ||
		abandoned.ContinuationRequestID != nil {
		t.Fatal("abandoned 不得带请求编号")
	}

	if secondClarification.Status != model.ImageClarificationStatusPending {
		t.Fatalf("新澄清状态=%s，期望 pending", secondClarification.Status)
	}

	// 其他会话的 pending 澄清不受影响。
	otherStored, ok := loadClarificationRow(
		t,
		first.fixture.pool,
		otherClarification.ID,
	)
	if !ok {
		t.Fatal("其他会话的澄清行不见了")
	}

	if otherStored.Status != model.ImageClarificationStatusPending ||
		otherStored.Version != otherClarification.Version {
		t.Fatalf(
			"其他会话的澄清被改动：%s / %d",
			otherStored.Status,
			otherStored.Version,
		)
	}

	// 已废弃的澄清再回答：稳定冲突，不恢复。
	_, err = first.resolve(
		t,
		firstClarification.ID,
		"clar_answer_"+uuid.NewString(),
		"最后一行写的是求角 B",
	)
	requireAIImageRepoError(t, err, ErrImageClarificationConflict, "回答已废弃的澄清")
}

// TestImageClarificationRepository_CompleteSameSourceMessageConflict
// 验证同来源消息不能创建第二条澄清，且冲突时整体回滚。
func TestImageClarificationRepository_CompleteSameSourceMessageConflict(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	// 手工插入一条占用同一来源消息的 pending 澄清：这条路径不可能由正常流程
	// 产生（一条原消息只有一次运行），因此这里直接构造边界现场。
	inserted := insertPendingClarificationRow(
		t,
		fixture,
		fixture.turn.UserMessage.ID,
		"手工插入的澄清问题",
	)

	run, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
	requireAIImageRepoNoError(t, err, "读取原运行")

	_, err = fixture.fixture.runs.CompleteWithImageClarification(
		context.Background(),
		CompleteAgentRunWithImageClarificationInput{
			RunID:                 fixture.turn.Run.ID,
			ExpectedVersion:       run.Version,
			FinishedAt:            aiImageRepoDBTime(t, fixture.fixture.pool),
			ClarificationQuestion: fixture.question,
		},
	)
	requireAIImageRepoError(
		t,
		err,
		ErrImageClarificationConflict,
		"同来源消息的第二次澄清",
	)

	// 全程回滚：手工插入的行仍是 pending（它的废弃也被回滚了），原运行仍是 running。
	stored, ok := loadClarificationRow(t, fixture.fixture.pool, inserted)
	if !ok {
		t.Fatal("手工插入的澄清行不存在")
	}

	if stored.Status != model.ImageClarificationStatusPending {
		t.Fatalf("回滚后手工行状态=%s，期望 pending", stored.Status)
	}

	reread, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
	requireAIImageRepoNoError(t, err, "重新读取原运行")

	if reread.Status != model.AgentRunStatusRunning {
		t.Fatalf("回滚后原运行状态=%s，期望 running", reread.Status)
	}

	if countClarifications(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	) != 1 {
		t.Fatal("冲突路径不得新增澄清行")
	}
}

// insertPendingClarificationRow 直接插入一条 pending 澄清并返回编号。
func insertPendingClarificationRow(
	t *testing.T,
	fixture clarificationFixture,
	sourceMessageID string,
	question string,
) string {
	t.Helper()

	var clarificationID string

	err := fixture.fixture.pool.QueryRow(
		context.Background(),
		`
		INSERT INTO image_clarifications (
			conversation_id,
			source_message_id,
			source_run_id,
			question_content
		)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4)
		RETURNING id::text
		`,
		fixture.fixture.images.conversationID,
		sourceMessageID,
		fixture.turn.Run.ID,
		question,
	).Scan(&clarificationID)
	requireAIImageRepoNoError(t, err, "插入 pending 澄清")

	return clarificationID
}

// ---------------------------------------------------------------------------
// 5.3 回答澄清与继续运行的副作用现场
// ---------------------------------------------------------------------------

// clarificationSideEffects 是"本应什么都不发生"的用例在调用前留下的现场。
//
// 冲突与失败路径必须让澄清行逐列不变、消息与运行条数不变、会话版本不变、
// 原图不被延期：其中图片延期发生在事务前段、消息与运行写在中段、澄清落库在
// 末段，只有整体回滚才能同时满足。
type clarificationSideEffects struct {
	clarification []string

	messageCount int

	runCount int

	conversationVersion int

	imageIDs []string

	imageSnapshots [][]string
}

// captureClarificationSideEffects 记录现场。
func captureClarificationSideEffects(
	t *testing.T,
	fixture clarificationFixture,
	clarificationID string,
) clarificationSideEffects {
	t.Helper()

	imageIDs := aiImageIDsOf(fixture.turn.Images)

	return clarificationSideEffects{
		clarification: clarificationRowSnapshot(
			t,
			fixture.fixture.pool,
			clarificationID,
		),
		messageCount: countConversationMessages(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		),
		runCount: countConversationRuns(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		),
		conversationVersion: conversationVersion(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		),
		imageIDs:       imageIDs,
		imageSnapshots: snapshotRunImages(t, fixture.fixture.pool, imageIDs),
	}
}

// requireUnchanged 断言现场没有被改动。
func (before clarificationSideEffects) requireUnchanged(
	t *testing.T,
	fixture clarificationFixture,
	clarificationID string,
	label string,
) {
	t.Helper()

	requireClarificationRowUnchanged(
		t,
		fixture.fixture.pool,
		clarificationID,
		before.clarification,
		label+"：澄清行",
	)

	if count := countConversationMessages(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	); count != before.messageCount {
		t.Fatalf(
			"%s：消息条数=%d，期望 %d",
			label,
			count,
			before.messageCount,
		)
	}

	if count := countConversationRuns(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	); count != before.runCount {
		t.Fatalf("%s：运行条数=%d，期望 %d", label, count, before.runCount)
	}

	if version := conversationVersion(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	); version != before.conversationVersion {
		t.Fatalf(
			"%s：会话版本=%d，期望 %d",
			label,
			version,
			before.conversationVersion,
		)
	}

	requireRunImagesUnchanged(
		t,
		fixture.fixture.pool,
		before.imageIDs,
		before.imageSnapshots,
		label+"：原图不得延期",
	)
}

// expireClarificationImage 把一张图片改造成"已过期"。
//
// 不能只收窄到期时间：ai_images_last_effective_bound_at_check 要求最近一次
// 有效绑定早于到期时间，而这张图片刚被提问绑定过。因此到期时间与有效绑定
// 时间要一起回到过去——这正是迁移想表达的约束（绑定不可能发生在过期之后）。
func expireClarificationImage(
	t *testing.T,
	fixture clarificationFixture,
	imageID string,
) {
	t.Helper()

	_, err := fixture.fixture.pool.Exec(
		context.Background(),
		`
		UPDATE ai_images
		SET
			expires_at = clock_timestamp() - INTERVAL '1 second',
			last_effective_bound_at = created_at
		WHERE id = $1::uuid
		`,
		imageID,
	)
	requireAIImageRepoNoError(t, err, "让原图过期")
}

// loadImageExpiryText 读取一张图片到期时间的文本形式，便于比较"是否被延期"。
func loadImageExpiryText(
	t *testing.T,
	fixture clarificationFixture,
	imageID string,
) string {
	t.Helper()

	var expiresAt string

	err := fixture.fixture.pool.QueryRow(
		context.Background(),
		"SELECT expires_at::text FROM ai_images WHERE id = $1::uuid",
		imageID,
	).Scan(&expiresAt)
	if err != nil {
		t.Fatalf("读取图片到期时间失败：%s", describeAIImageRepoError(err))
	}

	return expiresAt
}

// ---------------------------------------------------------------------------
// 5.3 回答澄清并继续主线运行
// ---------------------------------------------------------------------------

// TestImageClarificationRepository_ResolveCreatesContinuationRun 验证回答事务的全部副作用。
func TestImageClarificationRepository_ResolveCreatesContinuationRun(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	completed, err := fixture.complete(t, fixture.question)
	clarification := fixture.requireCompleted(t, completed, err)

	// 先把到期时间收窄，让"本次延期必须覆盖旧值"这个前提成立。
	sourceImageIDs := aiImageIDsOf(fixture.turn.Images)

	expiryBefore := make([]string, len(sourceImageIDs))

	for index, imageID := range sourceImageIDs {
		aiImageRepoTightenExpiry(t, fixture.fixture.pool, imageID, 60000)

		expiryBefore[index] = loadImageExpiryText(t, fixture, imageID)
	}

	messageCountBefore := countConversationMessages(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	)
	runCountBefore := countConversationRuns(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	)
	conversationVersionBefore := conversationVersion(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	)

	requestID := "clar_answer_" + uuid.NewString()
	answer := "最后一行写的是求角 B 的度数"

	result, err := fixture.resolve(t, clarification.ID, requestID, answer)
	requireAIImageRepoNoError(t, err, "回答澄清")

	if result == nil {
		t.Fatal("回答成功必须返回结果")
	}

	if result.Replayed {
		t.Fatal("首次回答不得标记为幂等重放")
	}

	// 澄清行：resolved 要求回答、两个请求编号与终止时间全部非空。
	resolvedClarification := result.Clarification

	if resolvedClarification.Status != model.ImageClarificationStatusResolved {
		t.Fatalf("澄清状态=%s，期望 resolved", resolvedClarification.Status)
	}

	if resolvedClarification.AnswerContent == nil ||
		*resolvedClarification.AnswerContent != answer {
		t.Fatal("澄清行必须保存规范化回答")
	}

	if resolvedClarification.AnswerRequestID == nil ||
		*resolvedClarification.AnswerRequestID != requestID ||
		resolvedClarification.ContinuationRequestID == nil ||
		*resolvedClarification.ContinuationRequestID != requestID {
		t.Fatal("两个请求编号都必须等于本次请求编号")
	}

	if resolvedClarification.ResolvedAt == nil {
		t.Fatal("resolved 必须写入终止时间")
	}

	if resolvedClarification.Version != clarification.Version+1 {
		t.Fatalf(
			"澄清版本=%d，期望 %d",
			resolvedClarification.Version,
			clarification.Version+1,
		)
	}

	stored, ok := loadClarificationRow(
		t,
		fixture.fixture.pool,
		clarification.ID,
	)
	if !ok {
		t.Fatal("澄清行不见了")
	}

	requireClarificationEqual(
		t,
		stored,
		resolvedClarification,
		"回答后返回的澄清与已提交行",
	)

	// 继续运行：与来源运行同会话、同检索模式，且不是重试、不带重试父指针。
	continuation := result.Turn.Run

	if continuation.ConversationID != fixture.fixture.images.conversationID ||
		continuation.RequestID != requestID {
		t.Fatal("继续运行必须落在原会话并复用本次请求编号")
	}

	if continuation.Mode != model.AgentRunModeMain {
		t.Fatalf("继续运行模式=%s，期望 main", continuation.Mode)
	}

	if continuation.RetryOfRunID != nil {
		t.Fatal("继续运行不是重试：retry_of_run_id 必须为空")
	}

	if continuation.Status != model.AgentRunStatusPending {
		t.Fatalf("继续运行状态=%s，期望 pending", continuation.Status)
	}

	if continuation.MemorySearchMode != model.AgentRunMemorySearchModeForce {
		t.Fatalf(
			"继续运行必须继承原运行的检索模式：%s",
			continuation.MemorySearchMode,
		)
	}

	if continuation.UserMessageID == nil ||
		*continuation.UserMessageID != result.Turn.UserMessage.ID ||
		continuation.AssistantMessageID == nil ||
		*continuation.AssistantMessageID != result.Turn.AssistantMessage.ID {
		t.Fatal("继续运行必须绑定新写入的两条消息")
	}

	// 两条消息：用户消息正文就是回答且已完成，助手消息为空且等待中。
	if result.Turn.UserMessage.Content != answer ||
		result.Turn.UserMessage.Status != model.MessageStatusCompleted ||
		result.Turn.UserMessage.Role != model.MessageRoleUser {
		t.Fatalf(
			"继续运行的用户消息不合法：%q / %s",
			result.Turn.UserMessage.Content,
			result.Turn.UserMessage.Status,
		)
	}

	if result.Turn.AssistantMessage.Content != "" ||
		result.Turn.AssistantMessage.Status != model.MessageStatusPending ||
		result.Turn.AssistantMessage.Role != model.MessageRoleAssistant {
		t.Fatal("继续运行的助手消息必须是空正文的等待中消息")
	}

	if result.Turn.AssistantMessage.SequenceNumber !=
		result.Turn.UserMessage.SequenceNumber+1 {
		t.Fatalf(
			"两条消息序号必须相邻：%d / %d",
			result.Turn.UserMessage.SequenceNumber,
			result.Turn.AssistantMessage.SequenceNumber,
		)
	}

	// 图片：按原 ordinal 顺序复制到新的用户消息上，返回快照与来源一致。
	requireRunImageReferences(
		t,
		fixture.fixture.pool,
		result.Turn.UserMessage.ID,
		sourceImageIDs,
	)

	if !sameOrderedAIImageIDs(aiImageIDsOf(result.Turn.Images), sourceImageIDs) {
		t.Fatal("返回的继续运行图片必须与原消息顺序一致")
	}

	// 原图被延期：到期时间必须严格推进。
	for index, imageID := range sourceImageIDs {
		expiresAfter := loadImageExpiryText(t, fixture, imageID)

		if expiresAfter == expiryBefore[index] {
			t.Fatalf(
				"第 %d 张原图到期时间没有推进：%s",
				index+1,
				expiresAfter,
			)
		}

		if expiresAfter < expiryBefore[index] {
			t.Fatalf(
				"第 %d 张原图到期时间倒退：%s -> %s",
				index+1,
				expiryBefore[index],
				expiresAfter,
			)
		}
	}

	// 条数与版本：新增两条消息与一个运行，会话版本推进一次，澄清仍是同一行。
	if count := countConversationMessages(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	); count != messageCountBefore+2 {
		t.Fatalf("消息条数=%d，期望 %d", count, messageCountBefore+2)
	}

	if count := countConversationRuns(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	); count != runCountBefore+1 {
		t.Fatalf("运行条数=%d，期望 %d", count, runCountBefore+1)
	}

	if count := countClarifications(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	); count != 1 {
		t.Fatalf("澄清条数=%d，期望 1", count)
	}

	if version := conversationVersion(
		t,
		fixture.fixture.pool,
		fixture.fixture.images.conversationID,
	); version != conversationVersionBefore+1 {
		t.Fatalf(
			"会话版本=%d，期望 %d（分配一次消息序号只推进一次）",
			version,
			conversationVersionBefore+1,
		)
	}

	// 原运行与来源澄清关系不变：source_run_id 仍指向产生它的运行。
	if loadClarificationSourceRunID(
		t,
		fixture.fixture.pool,
		clarification.ID,
	) != fixture.turn.Run.ID {
		t.Fatal("来源运行指针被改动")
	}

	sourceRun, err := loadRunRow(t, fixture.fixture.pool, fixture.turn.Run.ID)
	requireAIImageRepoNoError(t, err, "读取原运行")

	if sourceRun.Status != model.AgentRunStatusCompleted {
		t.Fatalf("原运行状态=%s，期望仍是 completed", sourceRun.Status)
	}
}

// TestImageClarificationRepository_ResolveReplayIsReadOnly 验证同编号同答案的重复回答只读。
func TestImageClarificationRepository_ResolveReplayIsReadOnly(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	completed, err := fixture.complete(t, fixture.question)
	clarification := fixture.requireCompleted(t, completed, err)

	requestID := "clar_answer_" + uuid.NewString()
	answer := "最后一行写的是求角 B 的度数"

	first, err := fixture.resolve(t, clarification.ID, requestID, answer)
	requireAIImageRepoNoError(t, err, "首次回答")

	snapshot := captureClarificationSideEffects(
		t,
		fixture,
		clarification.ID,
	)

	second, err := fixture.resolve(t, clarification.ID, requestID, answer)
	requireAIImageRepoNoError(t, err, "重复回答")

	if second == nil || !second.Replayed {
		t.Fatal("同编号同答案必须识别为幂等重放")
	}

	if second.Turn.Run.ID != first.Turn.Run.ID ||
		second.Turn.UserMessage.ID != first.Turn.UserMessage.ID ||
		second.Turn.AssistantMessage.ID != first.Turn.AssistantMessage.ID {
		t.Fatal("重放必须返回同一组运行与消息")
	}

	if !sameOrderedAIImageIDs(
		aiImageIDsOf(second.Turn.Images),
		aiImageIDsOf(first.Turn.Images),
	) {
		t.Fatal("重放返回的图片顺序必须与首次一致")
	}

	if second.Clarification.ID != clarification.ID ||
		second.Clarification.Version != first.Clarification.Version {
		t.Fatal("重放不得改动澄清行")
	}

	// 重放不写库：澄清行、条数、版本与图片到期时间全部不变。
	snapshot.requireUnchanged(t, fixture, clarification.ID, "幂等重放")
}

// TestImageClarificationRepository_ResolveConflicts 验证回答路径的稳定冲突与输入边界。
func TestImageClarificationRepository_ResolveConflicts(t *testing.T) {
	t.Run("同编号不同答案", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		requestID := "clar_answer_" + uuid.NewString()

		_, err = fixture.resolve(
			t,
			clarification.ID,
			requestID,
			"最后一行写的是求角 B 的度数",
		)
		requireAIImageRepoNoError(t, err, "首次回答")

		snapshot := captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		_, err = fixture.resolve(
			t,
			clarification.ID,
			requestID,
			"最后一行写的是求角 C 的度数",
		)
		requireAIImageRepoError(t, err, ErrImageClarificationConflict, "换答案重放")

		snapshot.requireUnchanged(t, fixture, clarification.ID, "换答案重放")
	})

	t.Run("不同编号同答案", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		answer := "最后一行写的是求角 B 的度数"

		_, err = fixture.resolve(
			t,
			clarification.ID,
			"clar_answer_"+uuid.NewString(),
			answer,
		)
		requireAIImageRepoNoError(t, err, "首次回答")

		snapshot := captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		_, err = fixture.resolve(
			t,
			clarification.ID,
			"clar_answer_"+uuid.NewString(),
			answer,
		)
		requireAIImageRepoError(t, err, ErrImageClarificationConflict, "换编号重放")

		snapshot.requireUnchanged(t, fixture, clarification.ID, "换编号重放")
	})

	t.Run("他人回答不可见", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		snapshot := captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		otherUserID := createAIImageRepoOtherUser(t, fixture.fixture.pool)

		_, err = NewImageClarificationRepository(
			fixture.fixture.pool,
		).Resolve(
			context.Background(),
			ResolveImageClarificationInput{
				UserID:          otherUserID,
				ClarificationID: clarification.ID,
				RequestID:       "clar_answer_" + uuid.NewString(),
				AnswerContent:   "最后一行写的是求角 B 的度数",
				BoundTTL:        time.Hour,
			},
		)
		requireAIImageRepoError(
			t,
			err,
			ErrImageClarificationNotFound,
			"他人回答",
		)

		snapshot.requireUnchanged(t, fixture, clarification.ID, "他人回答")
	})

	t.Run("非法输入在事务之前失败", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		snapshot := captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		cases := []struct {
			name string

			input ResolveImageClarificationInput

			expected error
		}{
			{
				name: "澄清编号不是 UUID",
				input: ResolveImageClarificationInput{
					UserID:          fixture.fixture.images.userID,
					ClarificationID: "not-a-uuid",
					RequestID:       "clar_answer_" + uuid.NewString(),
					AnswerContent:   "最后一行写的是求角 B 的度数",
					BoundTTL:        time.Hour,
				},
				expected: ErrImageClarificationNotFound,
			},
			{
				name: "请求编号为空",
				input: ResolveImageClarificationInput{
					UserID:          fixture.fixture.images.userID,
					ClarificationID: clarification.ID,
					RequestID:       "   ",
					AnswerContent:   "最后一行写的是求角 B 的度数",
					BoundTTL:        time.Hour,
				},
				expected: ErrInvalidVisionAnalysisInput,
			},
			{
				name: "回答为空",
				input: ResolveImageClarificationInput{
					UserID:          fixture.fixture.images.userID,
					ClarificationID: clarification.ID,
					RequestID:       "clar_answer_" + uuid.NewString(),
					AnswerContent:   "",
					BoundTTL:        time.Hour,
				},
				expected: ErrImageClarificationAnswerInvalid,
			},
			{
				name: "回答带首尾空白",
				input: ResolveImageClarificationInput{
					UserID:          fixture.fixture.images.userID,
					ClarificationID: clarification.ID,
					RequestID:       "clar_answer_" + uuid.NewString(),
					AnswerContent:   " 最后一行写的是求角 B 的度数 ",
					BoundTTL:        time.Hour,
				},
				expected: ErrImageClarificationAnswerInvalid,
			},
			{
				name: "回答超长",
				input: ResolveImageClarificationInput{
					UserID:          fixture.fixture.images.userID,
					ClarificationID: clarification.ID,
					RequestID:       "clar_answer_" + uuid.NewString(),
					AnswerContent:   strings.Repeat("答", 2001),
					BoundTTL:        time.Hour,
				},
				expected: ErrImageClarificationAnswerInvalid,
			},
			{
				name: "绑定周期为零",
				input: ResolveImageClarificationInput{
					UserID:          fixture.fixture.images.userID,
					ClarificationID: clarification.ID,
					RequestID:       "clar_answer_" + uuid.NewString(),
					AnswerContent:   "最后一行写的是求角 B 的度数",
					BoundTTL:        0,
				},
				expected: ErrInvalidAIImageInput,
			},
		}

		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				result, err := NewImageClarificationRepository(
					fixture.fixture.pool,
				).Resolve(context.Background(), test.input)

				if result != nil {
					t.Fatal("非法输入不得返回结果")
				}

				requireAIImageRepoError(t, err, test.expected, test.name)
			})
		}

		// 全部非法输入都不得留下任何痕迹。
		snapshot.requireUnchanged(t, fixture, clarification.ID, "非法输入")

		// 2000 字符是回答的合法上界，必须真的能落库。
		bounded := strings.Repeat("答", 2000)

		result, err := fixture.resolve(
			t,
			clarification.ID,
			"clar_answer_"+uuid.NewString(),
			bounded,
		)
		requireAIImageRepoNoError(t, err, "上界回答")

		if result.Clarification.AnswerContent == nil ||
			*result.Clarification.AnswerContent != bounded {
			t.Fatal("上界回答必须原样保存")
		}
	})
}

// TestImageClarificationRepository_ResolveRollsBackOnUnusableImage 验证任一原图不可用时整事务回滚。
func TestImageClarificationRepository_ResolveRollsBackOnUnusableImage(t *testing.T) {
	t.Run("原图已过期", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		snapshot := captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		expireClarificationImage(t, fixture, fixture.turn.Images[1].ID)

		// 到期时间被收窄属于本用例自己制造的破坏，快照要按破坏后的现场重取。
		snapshot = captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		_, err = fixture.resolve(
			t,
			clarification.ID,
			"clar_answer_"+uuid.NewString(),
			"最后一行写的是求角 B 的度数",
		)
		requireAIImageRepoError(t, err, ErrAIImageExpired, "过期原图")

		snapshot.requireUnchanged(t, fixture, clarification.ID, "过期原图")
	})

	t.Run("原图不属于当前用户", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		otherUserID := createAIImageRepoOtherUser(t, fixture.fixture.pool)

		foreignRow := aiImageRepoStateRow(
			otherUserID,
			"foreign-"+uuid.NewString(),
			"ai-images/foreign-"+uuid.NewString()+".png",
			model.AIImageStatusReady,
			time.Now().Add(-time.Hour),
		)

		foreignID, err := insertAIImageSchemaRow(
			t,
			fixture.fixture.pool,
			foreignRow,
		)
		requireAIImageRepoNoError(t, err, "插入他人图片")

		// 引用与图片都要自己收尾：引用的外键是 RESTRICT，夹具清理他人图片会
		// 被这条引用挡住。Cleanup 后进先出，这里登记的清理排在夹具之前。
		t.Cleanup(func() {
			_, _ = fixture.fixture.pool.Exec(
				context.Background(),
				`
				DELETE FROM message_images
				WHERE message_id = $1::uuid
					AND image_id = $2::uuid
				`,
				fixture.turn.UserMessage.ID,
				foreignID,
			)

			_, _ = fixture.fixture.pool.Exec(
				context.Background(),
				"DELETE FROM ai_images WHERE id = $1::uuid",
				foreignID,
			)
		})

		// 把原消息的第一张引用直接改指到他人图片：正常流程不可能产生这种引用，
		// 这里构造的是"引用与归属不一致"的边界现场。
		_, err = fixture.fixture.pool.Exec(
			context.Background(),
			`
			UPDATE message_images
			SET image_id = $3::uuid
			WHERE message_id = $1::uuid
				AND ordinal = $2
			`,
			fixture.turn.UserMessage.ID,
			1,
			foreignID,
		)
		requireAIImageRepoNoError(t, err, "改写图片引用")

		snapshot := captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		_, err = fixture.resolve(
			t,
			clarification.ID,
			"clar_answer_"+uuid.NewString(),
			"最后一行写的是求角 B 的度数",
		)
		requireAIImageRepoError(t, err, ErrAIImageNotFound, "他人原图")

		snapshot.requireUnchanged(t, fixture, clarification.ID, "他人原图")
	})

	t.Run("原图正在删除", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		// 进入待删除状态必须同时补齐状态检查要求的三个字段：只改 status 会被
		// ai_images_state_check 直接拒绝。
		_, err = fixture.fixture.pool.Exec(
			context.Background(),
			`
			UPDATE ai_images
			SET
				status = $2,
				delete_reason = '用户请求删除',
				delete_after = clock_timestamp(),
				next_cleanup_at = clock_timestamp(),
				version = version + 1
			WHERE id = $1::uuid
			`,
			fixture.turn.Images[0].ID,
			model.AIImageStatusDeletePending,
		)
		requireAIImageRepoNoError(t, err, "把原图置为待删除")

		snapshot := captureClarificationSideEffects(
			t,
			fixture,
			clarification.ID,
		)

		_, err = fixture.resolve(
			t,
			clarification.ID,
			"clar_answer_"+uuid.NewString(),
			"最后一行写的是求角 B 的度数",
		)
		requireAIImageRepoError(t, err, ErrAIImageNotBindable, "待删除原图")

		snapshot.requireUnchanged(t, fixture, clarification.ID, "待删除原图")
	})

	// "对象键缺失"一节无法在真实库上构造：ai_images_state_check 要求
	// ready/delete_pending/deleting 都必须 object_key IS NOT NULL，而
	// ai_images_object_key_check 又要求对象键要么为 NULL、要么 btrim 后
	// 至少 1 个字符。两条约束合起来意味着凡是能通过状态检查的行，对象键
	// 都是非空字符串。回答路径里的对象键检查因此是纵深防御：它在读图之前
	// 再确认一次"对象确实可下载"，但当前 schema 下没有可达的构造方式。
	// 与之等价的"对象已不可读"由上面的待删除状态用例覆盖。
}

// ---------------------------------------------------------------------------
// clarificationAnalysisImageJSON 拼出分析里的单条图片记录：只带编号与 ordinal。
func clarificationAnalysisImageJSON(imageID string, ordinal int) string {
	return fmt.Sprintf(
		`{"id":%q,"ordinal":%d,"transcribed_text":"题干末行",`+
			`"observations":[],"quality_issues":[]}`,
		imageID,
		ordinal,
	)
}

// tamperClarificationAnalysisImages 把来源分析里的图片段换成给定内容。
//
// 只动 images 数组：状态、版本、澄清问题与疑点都保持合法，所以失败只可能来自
// "分析里的图片与来源消息的原图对不上"这一条，不会被别的检查抢先。
func tamperClarificationAnalysisImages(
	t *testing.T,
	fixture clarificationFixture,
	entries []string,
) {
	t.Helper()

	raw := fmt.Sprintf(
		`{"schema_version":%q,"status":"needs_clarification","images":[%s],`+
			`"cross_image_notes":[],`+
			`"uncertainties":[{"description":"题干末行看不清","image_ids":[%q]}],`+
			`"clarification_question":%q}`,
		aiImageRepoVisionSchemaVersion,
		strings.Join(entries, ","),
		fixture.turn.Images[0].ID,
		fixture.question,
	)

	_, err := fixture.fixture.pool.Exec(
		context.Background(),
		`
		UPDATE message_vision_analyses
		SET analysis_json = $2::jsonb
		WHERE agent_run_id = $1::uuid
		`,
		fixture.turn.Run.ID,
		raw,
	)
	requireAIImageRepoNoError(t, err, "篡改来源分析的图片段")
}

// TestImageClarificationRepository_ResolveRejectsAnalysisImageDrift 验证来源分析
// 里的图片编号、ordinal、顺序或数量与原图不一致时，回答在事务里提前失败关闭。
//
// 运行时上下文的加载路径也会比一次，但那已经晚于本事务提交：回答接口必须在
// 延期图片、创建继续运行之前就发现这份分析已经不再适用于原图。
func TestImageClarificationRepository_ResolveRejectsAnalysisImageDrift(
	t *testing.T,
) {
	tests := []struct {
		name string

		entries func(fixture clarificationFixture) []string
	}{
		{
			name: "图片编号不同",
			entries: func(fixture clarificationFixture) []string {
				return []string{
					clarificationAnalysisImageJSON(
						uuid.NewString(),
						1,
					),
					clarificationAnalysisImageJSON(
						fixture.turn.Images[1].ID,
						2,
					),
				}
			},
		},
		{
			name: "ordinal 不同",
			entries: func(fixture clarificationFixture) []string {
				return []string{
					clarificationAnalysisImageJSON(
						fixture.turn.Images[0].ID,
						2,
					),
					clarificationAnalysisImageJSON(
						fixture.turn.Images[1].ID,
						1,
					),
				}
			},
		},
		{
			name: "顺序颠倒",
			entries: func(fixture clarificationFixture) []string {
				return []string{
					clarificationAnalysisImageJSON(
						fixture.turn.Images[1].ID,
						1,
					),
					clarificationAnalysisImageJSON(
						fixture.turn.Images[0].ID,
						2,
					),
				}
			},
		},
		{
			name: "数量不同",
			entries: func(fixture clarificationFixture) []string {
				return []string{
					clarificationAnalysisImageJSON(
						fixture.turn.Images[0].ID,
						1,
					),
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newClarificationFixture(
				t,
				"请问题干最后一行写的是什么？",
			)

			completed, err := fixture.complete(t, fixture.question)
			clarification := fixture.requireCompleted(t, completed, err)

			// 快照只覆盖澄清行、消息数、运行数、会话版本与原图；被篡改的分析
			// 行不在其中，所以下面断言的仍是"除分析行外，什么都没变"。
			snapshot := captureClarificationSideEffects(
				t,
				fixture,
				clarification.ID,
			)

			tamperClarificationAnalysisImages(t, fixture, test.entries(fixture))

			_, err = fixture.resolve(
				t,
				clarification.ID,
				"clar_answer_"+uuid.NewString(),
				"最后一行写的是求角 B 的度数",
			)
			requireAIImageRepoError(
				t,
				err,
				ErrImageClarificationStateConflict,
				test.name,
			)

			// 失败必须整体回滚：澄清仍是 pending，没有新增运行与消息，原图的
			// 到期时间与版本一格未动。
			requireClarificationPending(
				t,
				fixture.fixture.pool,
				clarification.ID,
				test.name,
			)

			snapshot.requireUnchanged(t, fixture, clarification.ID, test.name)
		})
	}
}

// 5.4 请求编号冲突：三种占用都要整体回滚
// ---------------------------------------------------------------------------

// createTextOnlyTurnInNewConversation 在新会话里发起一次纯文本提问并返回该轮次。
//
// 同一个用户可以有多个会话，用它来制造"请求编号已被无关运行占用"的现场。
func createTextOnlyTurnInNewConversation(
	t *testing.T,
	fixture clarificationFixture,
	requestID string,
) *AgentRunTurn {
	t.Helper()

	conversationID := createRunImageConversation(
		t,
		fixture.fixture,
		"占用请求编号的会话",
	)

	turn, err := createRunImagePending(
		t,
		fixture.fixture,
		conversationID,
		requestID,
		"占位提问",
		nil,
		0,
	)
	requireAIImageRepoNoError(t, err, "占位提问")

	return turn
}

// insertResolvedClarificationRow 直接插入一条 resolved 澄清，占用给定的请求编号。
//
// 正常流程不可能产生两条澄清共用请求编号的行，这里构造的是唯一索引边界：
// 回答事务走到最后一步写入请求编号时才会撞上它。
func insertResolvedClarificationRow(
	t *testing.T,
	fixture clarificationFixture,
	conversationID string,
	sourceMessageID string,
	answerRequestID string,
	continuationRequestID string,
) string {
	t.Helper()

	var clarificationID string

	err := fixture.fixture.pool.QueryRow(
		context.Background(),
		`
		INSERT INTO image_clarifications (
			conversation_id,
			source_message_id,
			question_content,
			answer_content,
			status,
			answer_request_id,
			continuation_request_id,
			resolved_at
		)
		VALUES (
			$1::uuid,
			$2::uuid,
			'占位澄清问题',
			'占位回答',
			'resolved',
			$3,
			$4,
			clock_timestamp()
		)
		RETURNING id::text
		`,
		conversationID,
		sourceMessageID,
		answerRequestID,
		continuationRequestID,
	).Scan(&clarificationID)
	requireAIImageRepoNoError(t, err, "插入 resolved 澄清")

	return clarificationID
}

// TestImageClarificationRepository_ResolveRequestIDConflictsRollback
// 验证三种请求编号占用都是稳定冲突且整事务回滚。
func TestImageClarificationRepository_ResolveRequestIDConflictsRollback(t *testing.T) {
	cases := []struct {
		name string

		occupy func(t *testing.T, fixture clarificationFixture, requestID string)
	}{
		{
			name: "已属于无关运行",
			occupy: func(
				t *testing.T,
				fixture clarificationFixture,
				requestID string,
			) {
				createTextOnlyTurnInNewConversation(t, fixture, requestID)
			},
		},
		{
			name: "已属于另一澄清的回答请求编号",
			occupy: func(
				t *testing.T,
				fixture clarificationFixture,
				requestID string,
			) {
				turn := createTextOnlyTurnInNewConversation(
					t,
					fixture,
					"clar_occupy_"+uuid.NewString(),
				)

				insertResolvedClarificationRow(
					t,
					fixture,
					turn.Run.ConversationID,
					turn.UserMessage.ID,
					requestID,
					"clar_other_continuation_"+uuid.NewString(),
				)
			},
		},
		{
			name: "已属于另一澄清的继续运行请求编号",
			occupy: func(
				t *testing.T,
				fixture clarificationFixture,
				requestID string,
			) {
				turn := createTextOnlyTurnInNewConversation(
					t,
					fixture,
					"clar_occupy_"+uuid.NewString(),
				)

				insertResolvedClarificationRow(
					t,
					fixture,
					turn.Run.ConversationID,
					turn.UserMessage.ID,
					"clar_other_answer_"+uuid.NewString(),
					requestID,
				)
			},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

			completed, err := fixture.complete(t, fixture.question)
			clarification := fixture.requireCompleted(t, completed, err)

			requestID := "clar_answer_" + uuid.NewString()

			test.occupy(t, fixture, requestID)

			snapshot := captureClarificationSideEffects(
				t,
				fixture,
				clarification.ID,
			)

			result, err := fixture.resolve(
				t,
				clarification.ID,
				requestID,
				"最后一行写的是求角 B 的度数",
			)

			if result != nil {
				t.Fatal("冲突路径不得返回结果")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrImageClarificationConflict,
				"请求编号冲突",
			)

			// 冲突发生在事务末段（澄清落库）或中段（运行预留）之前都写了不少行：
			// 图片延期、两条消息与运行都必须随事务一起消失。
			snapshot.requireUnchanged(t, fixture, clarification.ID, "请求编号冲突")
		})
	}
}

// TestImageClarificationRepository_ResolveActiveMainConflict 验证同会话已有活跃主线时稳定冲突。
func TestImageClarificationRepository_ResolveActiveMainConflict(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	completed, err := fixture.complete(t, fixture.question)
	clarification := fixture.requireCompleted(t, completed, err)

	// 同会话里再发起一次纯文本提问：它就是一个活跃主线运行。
	occupying, err := createRunImagePending(
		t,
		fixture.fixture,
		fixture.fixture.images.conversationID,
		"clar_occupying_"+uuid.NewString(),
		"另一个还在跑的提问",
		nil,
		0,
	)
	requireAIImageRepoNoError(t, err, "占用活跃主线")

	snapshot := captureClarificationSideEffects(t, fixture, clarification.ID)

	_, err = fixture.resolve(
		t,
		clarification.ID,
		"clar_answer_"+uuid.NewString(),
		"最后一行写的是求角 B 的度数",
	)
	requireAIImageRepoError(t, err, ErrAgentRunActiveConflict, "活跃主线冲突")

	snapshot.requireUnchanged(t, fixture, clarification.ID, "活跃主线冲突")

	// 占用者本身必须还在，且仍是 pending。
	reread, err := loadRunRow(t, fixture.fixture.pool, occupying.Run.ID)
	requireAIImageRepoNoError(t, err, "重新读取占用运行")

	if reread.Status != model.AgentRunStatusPending ||
		reread.RequestID != occupying.Run.RequestID {
		t.Fatalf("占用运行被改动：%s / %s", reread.Status, reread.RequestID)
	}
}

// ---------------------------------------------------------------------------
// 5.4 并发回答：同一请求与不同请求都只能产生一组数据
// ---------------------------------------------------------------------------

// resolveOutcome 是一次并发回答的结果。
type resolveOutcome struct {
	result *ResolveImageClarificationResult

	err error
}

// runConcurrentResolves 用同一道屏障同时发起多个回答调用并收齐结果。
//
// 屏障用关闭的通道实现：所有协程先阻塞在 receive，主协程 close 后同时起跑，
// 真正依赖数据库行锁串行化，而不是靠睡眠制造交错概率。
func runConcurrentResolves(
	t *testing.T,
	fixture clarificationFixture,
	inputs []ResolveImageClarificationInput,
) []resolveOutcome {
	t.Helper()

	repo := NewImageClarificationRepository(fixture.fixture.pool)

	start := make(chan struct{})
	outcomes := make(chan resolveOutcome, len(inputs))

	for _, input := range inputs {
		go func(input ResolveImageClarificationInput) {
			<-start

			result, err := repo.Resolve(context.Background(), input)

			outcomes <- resolveOutcome{result: result, err: err}
		}(input)
	}

	close(start)

	collected := make([]resolveOutcome, 0, len(inputs))

	for len(collected) < len(inputs) {
		select {
		case outcome := <-outcomes:
			collected = append(collected, outcome)
		case <-time.After(aiImageRepoWaitTimeout):
			t.Fatal("等待并发回答结果超时")
		}
	}

	return collected
}

// TestImageClarificationRepository_ResolveConcurrency 验证并发回答的原子性。
func TestImageClarificationRepository_ResolveConcurrency(t *testing.T) {
	t.Run("同编号同答案只产生一组数据", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		requestID := "clar_answer_" + uuid.NewString()
		answer := "最后一行写的是求角 B 的度数"

		messageCountBefore := countConversationMessages(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		)
		runCountBefore := countConversationRuns(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		)

		inputs := []ResolveImageClarificationInput{
			{
				UserID:          fixture.fixture.images.userID,
				ClarificationID: clarification.ID,
				RequestID:       requestID,
				AnswerContent:   answer,
				BoundTTL:        time.Hour,
			},
			{
				UserID:          fixture.fixture.images.userID,
				ClarificationID: clarification.ID,
				RequestID:       requestID,
				AnswerContent:   answer,
				BoundTTL:        time.Hour,
			},
		}

		outcomes := runConcurrentResolves(t, fixture, inputs)

		created := 0
		replayed := 0
		var runID string

		for index, outcome := range outcomes {
			if outcome.err != nil {
				t.Fatalf(
					"第 %d 个并发回答失败：%s",
					index+1,
					describeAIImageRepoError(outcome.err),
				)
			}

			if outcome.result.Replayed {
				replayed++
			} else {
				created++
			}

			if runID == "" {
				runID = outcome.result.Turn.Run.ID
			} else if outcome.result.Turn.Run.ID != runID {
				t.Fatal("并发回答必须落在同一个继续运行上")
			}
		}

		if created != 1 || replayed != 1 {
			t.Fatalf("并发回答应为 1 次新建 + 1 次重放：%d / %d", created, replayed)
		}

		if count := countConversationMessages(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		); count != messageCountBefore+2 {
			t.Fatalf("并发后消息条数=%d，期望 %d", count, messageCountBefore+2)
		}

		if count := countConversationRuns(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		); count != runCountBefore+1 {
			t.Fatalf("并发后运行条数=%d，期望 %d", count, runCountBefore+1)
		}

		if count := countClarifications(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		); count != 1 {
			t.Fatalf("并发后澄清条数=%d，期望 1", count)
		}
	})

	t.Run("不同编号不同答案只有一个胜者", func(t *testing.T) {
		fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

		completed, err := fixture.complete(t, fixture.question)
		clarification := fixture.requireCompleted(t, completed, err)

		messageCountBefore := countConversationMessages(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		)

		inputs := []ResolveImageClarificationInput{
			{
				UserID:          fixture.fixture.images.userID,
				ClarificationID: clarification.ID,
				RequestID:       "clar_answer_" + uuid.NewString(),
				AnswerContent:   "最后一行写的是求角 B 的度数",
				BoundTTL:        time.Hour,
			},
			{
				UserID:          fixture.fixture.images.userID,
				ClarificationID: clarification.ID,
				RequestID:       "clar_answer_" + uuid.NewString(),
				AnswerContent:   "最后一行写的是求角 C 的度数",
				BoundTTL:        time.Hour,
			},
		}

		outcomes := runConcurrentResolves(t, fixture, inputs)

		success := 0
		conflict := 0

		for index, outcome := range outcomes {
			switch {
			case outcome.err == nil && !outcome.result.Replayed:
				success++

			case errors.Is(outcome.err, ErrImageClarificationConflict):
				conflict++

			default:
				t.Fatalf(
					"第 %d 个并发回答得到意外结果：错误=%s",
					index+1,
					describeAIImageRepoError(outcome.err),
				)
			}
		}

		if success != 1 || conflict != 1 {
			t.Fatalf("并发回答应为 1 成功 + 1 冲突：%d / %d", success, conflict)
		}

		if count := countConversationMessages(
			t,
			fixture.fixture.pool,
			fixture.fixture.images.conversationID,
		); count != messageCountBefore+2 {
			t.Fatalf("并发后消息条数=%d，期望 %d", count, messageCountBefore+2)
		}
	})
}

// ---------------------------------------------------------------------------
// 5.5 澄清上下文的读取范围
// ---------------------------------------------------------------------------

// loadOrderedImageFingerprints 直接查库读取一条消息的有序图片指纹输入。
func loadOrderedImageFingerprints(
	t *testing.T,
	fixture clarificationFixture,
	messageID string,
) []VisionSourceFingerprintImage {
	t.Helper()

	rows, err := fixture.fixture.pool.Query(
		context.Background(),
		`
		SELECT ref.ordinal, image.id::text, image.sha256
		FROM message_images AS ref
		JOIN ai_images AS image
			ON image.id = ref.image_id
		WHERE ref.message_id = $1::uuid
		ORDER BY ref.ordinal
		`,
		messageID,
	)
	if err != nil {
		t.Fatalf("读取消息图片失败：%s", describeAIImageRepoError(err))
	}

	defer rows.Close()

	images := make([]VisionSourceFingerprintImage, 0)

	for rows.Next() {
		var image VisionSourceFingerprintImage

		if err := rows.Scan(&image.Ordinal, &image.ID, &image.SHA256); err != nil {
			t.Fatalf("扫描消息图片失败：%s", describeAIImageRepoError(err))
		}

		images = append(images, image)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("遍历消息图片失败：%s", describeAIImageRepoError(err))
	}

	return images
}

// loadVisionAnalysisSourceFingerprint 读取一份分析的 32 字节来源指纹。
func loadVisionAnalysisSourceFingerprint(
	t *testing.T,
	fixture clarificationFixture,
	runID string,
) []byte {
	t.Helper()

	var fingerprint []byte

	err := fixture.fixture.pool.QueryRow(
		context.Background(),
		`
		SELECT source_fingerprint
		FROM message_vision_analyses
		WHERE agent_run_id = $1::uuid
		`,
		runID,
	).Scan(&fingerprint)
	if err != nil {
		t.Fatalf("读取来源指纹失败：%s", describeAIImageRepoError(err))
	}

	return fingerprint
}

// failAndRetry 让一个运行失败并创建它的直接重试。
func failAndRetry(
	t *testing.T,
	fixture clarificationFixture,
	runID string,
) *AgentRunTurn {
	t.Helper()

	run, err := loadRunRow(t, fixture.fixture.pool, runID)
	requireAIImageRepoNoError(t, err, "读取待失败运行")

	_, err = fixture.fixture.runs.Fail(
		context.Background(),
		FailAgentRunInput{
			RunID:           runID,
			ExpectedVersion: run.Version,
			FinishedAt:      aiImageRepoDBTime(t, fixture.fixture.pool),
			ErrorCode:       "runtime_error",
			ErrorMessage:    "运行时失败",
		},
	)
	requireAIImageRepoNoError(t, err, "让运行失败")

	retried, err := fixture.fixture.runs.RetryMain(
		context.Background(),
		RetryMainAgentRunInput{
			UserID:          fixture.fixture.images.userID,
			ParentRequestID: run.RequestID,
			RequestID:       "clar_retry_" + uuid.NewString(),
			BoundTTL:        time.Hour,
		},
	)
	requireAIImageRepoNoError(t, err, "创建直接重试")

	return retried
}

// TestImageClarificationRepository_LoadContextForContinuationAndDirectRetry
// 验证澄清上下文只对继续运行与它的直接重试可见。
func TestImageClarificationRepository_LoadContextForContinuationAndDirectRetry(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	completed, err := fixture.complete(t, fixture.question)
	clarification := fixture.requireCompleted(t, completed, err)

	answer := "最后一行写的是求角 B 的度数"

	resolved, err := fixture.resolve(
		t,
		clarification.ID,
		"clar_answer_"+uuid.NewString(),
		answer,
	)
	requireAIImageRepoNoError(t, err, "回答澄清")

	repo := NewImageClarificationRepository(fixture.fixture.pool)

	requireContext := func(label string, runID string) {
		t.Helper()

		context_, err := repo.LoadContextByRun(
			context.Background(),
			runID,
			fixture.fixture.images.userID,
		)
		requireAIImageRepoNoError(t, err, label)

		if context_ == nil {
			t.Fatalf("%s：必须命中澄清上下文", label)
		}

		if context_.Clarification.ID != clarification.ID ||
			context_.Clarification.Status !=
				model.ImageClarificationStatusResolved ||
			context_.Clarification.AnswerContent == nil ||
			*context_.Clarification.AnswerContent != answer {
			t.Fatalf("%s：澄清快照不正确", label)
		}

		if context_.SourceQuestion != fixture.turn.UserMessage.Content {
			t.Fatalf(
				"%s：原问题=%q，期望 %q",
				label,
				context_.SourceQuestion,
				fixture.turn.UserMessage.Content,
			)
		}

		if context_.SourceAnalysis.Status !=
			model.VisionAnalysisStatusNeedsClarification ||
			context_.SourceAnalysis.AgentRunID == nil ||
			*context_.SourceAnalysis.AgentRunID != fixture.turn.Run.ID {
			t.Fatalf("%s：来源分析不是产生澄清的那一份", label)
		}

		if !strings.Contains(
			string(context_.SourceAnalysis.AnalysisJSON),
			fixture.question,
		) {
			t.Fatalf("%s：来源分析里必须带着澄清问题", label)
		}
	}

	requireContext("继续运行", resolved.Turn.Run.ID)

	// 直接重试：retry_of_run_id 指向继续运行，必须沿同一份澄清上下文派生。
	directRetry := failAndRetry(t, fixture, resolved.Turn.Run.ID)

	if directRetry.Run.RetryOfRunID == nil ||
		*directRetry.Run.RetryOfRunID != resolved.Turn.Run.ID {
		t.Fatal("直接重试必须指向继续运行")
	}

	requireContext("直接重试", directRetry.Run.ID)

	// 间接重试（直接重试的重试）不再命中：上下文只沿一层重试派生。
	indirectRetry := failAndRetry(t, fixture, directRetry.Run.ID)

	indirect, err := repo.LoadContextByRun(
		context.Background(),
		indirectRetry.Run.ID,
		fixture.fixture.images.userID,
	)
	requireAIImageRepoNoError(t, err, "间接重试")

	if indirect != nil {
		t.Fatal("间接重试不得命中澄清上下文")
	}

	// 他人读取同一运行：与不存在不可区分。
	otherUserID := createAIImageRepoOtherUser(t, fixture.fixture.pool)

	foreign, err := repo.LoadContextByRun(
		context.Background(),
		resolved.Turn.Run.ID,
		otherUserID,
	)
	requireAIImageRepoNoError(t, err, "他人读取")

	if foreign != nil {
		t.Fatal("他人不得读到澄清上下文")
	}

	// 纯文本运行不是继续运行，也不命中。
	textTurn := createTextOnlyTurnInNewConversation(
		t,
		fixture,
		"clar_plain_"+uuid.NewString(),
	)

	plain, err := repo.LoadContextByRun(
		context.Background(),
		textTurn.Run.ID,
		fixture.fixture.images.userID,
	)
	requireAIImageRepoNoError(t, err, "普通运行")

	if plain != nil {
		t.Fatal("普通运行不得命中澄清上下文")
	}
}

// ---------------------------------------------------------------------------
// 7.5 澄清指纹黄金向量
// ---------------------------------------------------------------------------

// clarificationGoldenPattern 生成 32 字节的递增图案。
func clarificationGoldenPattern(start int) []byte {
	value := make([]byte, 32)

	for index := range value {
		value[index] = byte((start + index) % 256)
	}

	return value
}

// clarificationGoldenDescending 生成 32、31…1 的递减图案。
func clarificationGoldenDescending() []byte {
	value := make([]byte, 32)

	for index := range value {
		value[index] = byte(32 - index)
	}

	return value
}

// clarificationGoldenUniform 生成 32 字节的同一个值。
func clarificationGoldenUniform(value byte) []byte {
	encoded := make([]byte, 32)

	for index := range encoded {
		encoded[index] = value
	}

	return encoded
}

// TestImageClarificationRepository_ClarificationFingerprintGoldenVectors
// 用独立实现算出的黄金值锁定澄清指纹的字节口径。
//
// 三组期望值来自一份照 §7.5 规格文本另写的 Python 实现（不读 Go 源码），
// 在测试里以字面量固化：只要编码顺序、长度前缀宽度、UUID 原始字节、
// 图片数量或 ordinal 的编码方式有任何变化，摘要就对不上。
func TestImageClarificationRepository_ClarificationFingerprintGoldenVectors(t *testing.T) {
	cases := []struct {
		name string

		source VisionAnalysisClarificationSource

		images []VisionSourceFingerprintImage

		expected string
	}{
		{
			name: "单图与中文回答",
			source: VisionAnalysisClarificationSource{
				ClarificationID:   "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e0f",
				SourceFingerprint: clarificationGoldenPattern(0),
				AnswerContent:     "最后一行是「求角 B 的度数」",
			},
			images: []VisionSourceFingerprintImage{
				{
					Ordinal: 1,
					ID:      "0b7f5c2e-3a4d-4f61-9c8b-2d1e3f4a5b6c",
					SHA256:  clarificationGoldenPattern(32),
				},
			},
			expected: "f08458e2f7e38e02473ace0ab0795cc1dabab4a7cf85abba4601b6b06de45333",
		},
		{
			name: "三图与含换行回答",
			source: VisionAnalysisClarificationSource{
				ClarificationID:   "1a2b3c4d-5e6f-4a1b-8c2d-3e4f5a6b7c8d",
				SourceFingerprint: clarificationGoldenPattern(7),
				AnswerContent:     "第 3 行：\n求角 B 的度数，已知 a=3",
			},
			images: []VisionSourceFingerprintImage{
				{
					Ordinal: 1,
					ID:      "11111111-2222-4333-8444-555555555555",
					SHA256:  clarificationGoldenPattern(1),
				},
				{
					Ordinal: 2,
					ID:      "66666666-7777-4888-8999-aaaaaaaaaaaa",
					SHA256:  clarificationGoldenPattern(64),
				},
				{
					Ordinal: 3,
					ID:      "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff",
					SHA256:  clarificationGoldenPattern(128),
				},
			},
			expected: "0c4f3d707386cf98b045fc2d1ca1eb945843f9e079fea8fe33d5a897807d80d8",
		},
		{
			name: "两图与纯 ASCII 回答",
			source: VisionAnalysisClarificationSource{
				ClarificationID:   "00000000-0000-4000-8000-000000000001",
				SourceFingerprint: clarificationGoldenUniform(0xff),
				AnswerContent:     "line 2 reads: solve for angle B",
			},
			images: []VisionSourceFingerprintImage{
				{
					Ordinal: 1,
					ID:      "deadbeef-dead-4bee-8eef-deadbeefdead",
					SHA256:  clarificationGoldenDescending(),
				},
				{
					Ordinal: 2,
					ID:      "0badc0de-0bad-4c0d-8bad-0badc0de0bad",
					SHA256:  clarificationGoldenUniform(0),
				},
			},
			expected: "b24fba618b48c54f6cd417e12f7410022b27d0eee989f731758e1457612ca771",
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			digest, err := ComputeImageClarificationFingerprint(
				test.source,
				test.images,
				aiImageRepoVisionModelName,
				aiImageRepoVisionPromptVersion,
				aiImageRepoVisionSchemaVersion,
			)
			requireAIImageRepoNoError(t, err, "计算澄清指纹")

			if len(digest) != visionSourceFingerprintLength {
				t.Fatalf("澄清指纹长度=%d，期望 32", len(digest))
			}

			if actual := hex.EncodeToString(digest); actual != test.expected {
				t.Fatalf("澄清指纹不符：\n实际=%s\n期望=%s", actual, test.expected)
			}
		})
	}

	t.Run("单个字段变化必须改变摘要", func(t *testing.T) {
		base := VisionAnalysisClarificationSource{
			ClarificationID:   "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e0f",
			SourceFingerprint: clarificationGoldenPattern(0),
			AnswerContent:     "最后一行是「求角 B 的度数」",
		}
		images := []VisionSourceFingerprintImage{
			{
				Ordinal: 1,
				ID:      "0b7f5c2e-3a4d-4f61-9c8b-2d1e3f4a5b6c",
				SHA256:  clarificationGoldenPattern(32),
			},
		}

		baseline, err := ComputeImageClarificationFingerprint(
			base,
			images,
			aiImageRepoVisionModelName,
			aiImageRepoVisionPromptVersion,
			aiImageRepoVisionSchemaVersion,
		)
		requireAIImageRepoNoError(t, err, "基线指纹")

		mutations := []struct {
			name string

			source VisionAnalysisClarificationSource

			images []VisionSourceFingerprintImage

			modelName string
		}{
			{
				name: "换澄清编号",
				source: VisionAnalysisClarificationSource{
					ClarificationID:   "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e00",
					SourceFingerprint: base.SourceFingerprint,
					AnswerContent:     base.AnswerContent,
				},
				images:    images,
				modelName: aiImageRepoVisionModelName,
			},
			{
				name: "换原运行指纹",
				source: VisionAnalysisClarificationSource{
					ClarificationID:   base.ClarificationID,
					SourceFingerprint: clarificationGoldenPattern(1),
					AnswerContent:     base.AnswerContent,
				},
				images:    images,
				modelName: aiImageRepoVisionModelName,
			},
			{
				name: "换回答",
				source: VisionAnalysisClarificationSource{
					ClarificationID:   base.ClarificationID,
					SourceFingerprint: base.SourceFingerprint,
					AnswerContent:     "最后一行是「求角 C 的度数」",
				},
				images:    images,
				modelName: aiImageRepoVisionModelName,
			},
			{
				name:   "换图片内容摘要",
				source: base,
				images: []VisionSourceFingerprintImage{
					{
						Ordinal: 1,
						ID:      images[0].ID,
						SHA256:  clarificationGoldenPattern(33),
					},
				},
				modelName: aiImageRepoVisionModelName,
			},
			{
				name:   "换图片编号",
				source: base,
				images: []VisionSourceFingerprintImage{
					{
						Ordinal: 1,
						ID:      "0b7f5c2e-3a4d-4f61-9c8b-2d1e3f4a5b6d",
						SHA256:  images[0].SHA256,
					},
				},
				modelName: aiImageRepoVisionModelName,
			},
			{
				name:      "换模型版本",
				source:    base,
				images:    images,
				modelName: "vision-model-other",
			},
		}

		for _, mutation := range mutations {
			t.Run(mutation.name, func(t *testing.T) {
				digest, err := ComputeImageClarificationFingerprint(
					mutation.source,
					mutation.images,
					mutation.modelName,
					aiImageRepoVisionPromptVersion,
					aiImageRepoVisionSchemaVersion,
				)
				requireAIImageRepoNoError(t, err, mutation.name)

				if bytes.Equal(digest, baseline) {
					t.Fatalf("%s：摘要必须改变", mutation.name)
				}
			})
		}
	})

	t.Run("披露语义与普通来源指纹分离", func(t *testing.T) {
		source := VisionAnalysisClarificationSource{
			ClarificationID:   "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e0f",
			SourceFingerprint: clarificationGoldenPattern(0),
			AnswerContent:     "最后一行是「求角 B 的度数」",
		}
		images := []VisionSourceFingerprintImage{
			{
				Ordinal: 1,
				ID:      "0b7f5c2e-3a4d-4f61-9c8b-2d1e3f4a5b6c",
				SHA256:  clarificationGoldenPattern(32),
			},
		}

		clarificationDigest, err := ComputeImageClarificationFingerprint(
			source,
			images,
			aiImageRepoVisionModelName,
			aiImageRepoVisionPromptVersion,
			aiImageRepoVisionSchemaVersion,
		)
		requireAIImageRepoNoError(t, err, "澄清指纹")

		plainDigest, err := ComputeVisionSourceFingerprint(
			VisionSourceFingerprintInput{
				MessageContent: source.AnswerContent,
				Images:         images,
				ModelName:      aiImageRepoVisionModelName,
				PromptVersion:  aiImageRepoVisionPromptVersion,
				SchemaVersion:  aiImageRepoVisionSchemaVersion,
			},
		)
		requireAIImageRepoNoError(t, err, "普通来源指纹")

		if bytes.Equal(clarificationDigest, plainDigest) {
			t.Fatal("澄清指纹不得与普通来源指纹重合")
		}
	})

	t.Run("非法输入被拒绝", func(t *testing.T) {
		base := VisionAnalysisClarificationSource{
			ClarificationID:   "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e0f",
			SourceFingerprint: clarificationGoldenPattern(0),
			AnswerContent:     "最后一行是「求角 B 的度数」",
		}
		images := []VisionSourceFingerprintImage{
			{
				Ordinal: 1,
				ID:      "0b7f5c2e-3a4d-4f61-9c8b-2d1e3f4a5b6c",
				SHA256:  clarificationGoldenPattern(32),
			},
		}

		cases := []struct {
			name string

			source VisionAnalysisClarificationSource

			images []VisionSourceFingerprintImage
		}{
			{
				name: "澄清编号不是 UUID",
				source: VisionAnalysisClarificationSource{
					ClarificationID:   "not-a-uuid",
					SourceFingerprint: base.SourceFingerprint,
					AnswerContent:     base.AnswerContent,
				},
				images: images,
			},
			{
				name: "原运行指纹长度不足",
				source: VisionAnalysisClarificationSource{
					ClarificationID:   base.ClarificationID,
					SourceFingerprint: clarificationGoldenPattern(0)[:31],
					AnswerContent:     base.AnswerContent,
				},
				images: images,
			},
			{
				name: "回答为空",
				source: VisionAnalysisClarificationSource{
					ClarificationID:   base.ClarificationID,
					SourceFingerprint: base.SourceFingerprint,
					AnswerContent:     "",
				},
				images: images,
			},
			{
				name: "回答超长",
				source: VisionAnalysisClarificationSource{
					ClarificationID:   base.ClarificationID,
					SourceFingerprint: base.SourceFingerprint,
					AnswerContent:     strings.Repeat("答", 2001),
				},
				images: images,
			},
			{
				name:   "没有图片",
				source: base,
				images: nil,
			},
			{
				name:   "ordinal 不从 1 开始",
				source: base,
				images: []VisionSourceFingerprintImage{
					{
						Ordinal: 2,
						ID:      images[0].ID,
						SHA256:  images[0].SHA256,
					},
				},
			},
			{
				name:   "内容摘要长度不足",
				source: base,
				images: []VisionSourceFingerprintImage{
					{
						Ordinal: 1,
						ID:      images[0].ID,
						SHA256:  images[0].SHA256[:16],
					},
				},
			},
			{
				name:   "图片编号不是 UUID",
				source: base,
				images: []VisionSourceFingerprintImage{
					{
						Ordinal: 1,
						ID:      "not-a-uuid",
						SHA256:  images[0].SHA256,
					},
				},
			},
		}

		for _, test := range cases {
			t.Run(test.name, func(t *testing.T) {
				digest, err := ComputeImageClarificationFingerprint(
					test.source,
					test.images,
					aiImageRepoVisionModelName,
					aiImageRepoVisionPromptVersion,
					aiImageRepoVisionSchemaVersion,
				)

				if digest != nil {
					t.Fatal("非法输入不得返回摘要")
				}

				requireAIImageRepoError(
					t,
					err,
					ErrInvalidVisionAnalysisInput,
					test.name,
				)
			})
		}
	})
}

// TestImageClarificationRepository_ClarificationCandidateSharesAlgorithm
// 验证保存路径与直接重试的候选读取路径共用同一份澄清指纹算法。
//
// 保存时把 repaired 置为真：候选读取路径根本没有这个输入，却仍能命中，
// 说明 repaired 确实没有进入指纹。
func TestImageClarificationRepository_ClarificationCandidateSharesAlgorithm(t *testing.T) {
	fixture := newClarificationFixture(t, "请问题干最后一行写的是什么？")

	completed, err := fixture.complete(t, fixture.question)
	clarification := fixture.requireCompleted(t, completed, err)

	answer := "最后一行写的是求角 B 的度数"

	resolved, err := fixture.resolve(
		t,
		clarification.ID,
		"clar_answer_"+uuid.NewString(),
		answer,
	)
	requireAIImageRepoNoError(t, err, "回答澄清")

	sourceFingerprint := loadVisionAnalysisSourceFingerprint(
		t,
		fixture,
		fixture.turn.Run.ID,
	)

	if len(sourceFingerprint) != visionSourceFingerprintLength {
		t.Fatalf("来源指纹长度=%d，期望 32", len(sourceFingerprint))
	}

	clarificationSource := VisionAnalysisClarificationSource{
		ClarificationID:   clarification.ID,
		SourceFingerprint: sourceFingerprint,
		AnswerContent:     answer,
	}

	continuationImages := loadOrderedImageFingerprints(
		t,
		fixture,
		resolved.Turn.UserMessage.ID,
	)

	_, err = fixture.fixture.images.repo.SaveMessageVisionAnalysis(
		context.Background(),
		SaveMessageVisionAnalysisInput{
			MessageID:     resolved.Turn.UserMessage.ID,
			AgentRunID:    resolved.Turn.Run.ID,
			Clarification: &clarificationSource,
			Images:        continuationImages,
			Status:        model.VisionAnalysisStatusSufficient,
			ModelName:     aiImageRepoVisionModelName,
			PromptVersion: aiImageRepoVisionPromptVersion,
			SchemaVersion: aiImageRepoVisionSchemaVersion,
			Repaired:      true,
			AnalysisJSON: json.RawMessage(
				`{"schema_version":"vision-analysis-v1","status":"sufficient",` +
					`"images":[{"id":"` + continuationImages[0].ID +
					`","ordinal":1,"transcribed_text":"题干末行","observations":[],` +
					`"quality_issues":[]}],"cross_image_notes":[],` +
					`"uncertainties":[],"combined_problem_text":"求角 B 的度数"}`,
			),
			CompactProjection: "视觉状态：sufficient\n题干末行清晰",
		},
	)
	requireAIImageRepoNoError(t, err, "保存澄清继续分析")

	// 直接重试继续运行：只有重试才走候选读取路径。
	directRetry := failAndRetry(t, fixture, resolved.Turn.Run.ID)

	retryImages := loadOrderedImageFingerprints(
		t,
		fixture,
		directRetry.UserMessage.ID,
	)

	candidate, err := fixture.fixture.images.repo.LoadVisionAnalysisCandidate(
		context.Background(),
		VisionAnalysisCandidateQuery{
			RunID:          directRetry.Run.ID,
			UserID:         fixture.fixture.images.userID,
			ConversationID: fixture.fixture.images.conversationID,
			MessageContent: directRetry.UserMessage.Content,
			Images:         retryImages,
			Clarification:  &clarificationSource,
		},
	)
	requireAIImageRepoNoError(t, err, "读取澄清候选")

	if candidate == nil {
		t.Fatal("保存路径与候选路径必须算出同一个澄清指纹")
	}

	if candidate.AgentRunID == nil ||
		*candidate.AgentRunID != resolved.Turn.Run.ID {
		t.Fatal("候选必须来自继续运行")
	}

	// 换一个回答：候选不再适用，绝不近似复用。
	otherAnswer := clarificationSource
	otherAnswer.AnswerContent = "最后一行写的是求角 C 的度数"

	mismatched, err := fixture.fixture.images.repo.LoadVisionAnalysisCandidate(
		context.Background(),
		VisionAnalysisCandidateQuery{
			RunID:          directRetry.Run.ID,
			UserID:         fixture.fixture.images.userID,
			ConversationID: fixture.fixture.images.conversationID,
			MessageContent: directRetry.UserMessage.Content,
			Images:         retryImages,
			Clarification:  &otherAnswer,
		},
	)
	requireAIImageRepoNoError(t, err, "换回答后读取候选")

	if mismatched != nil {
		t.Fatal("回答不同就不得返回候选")
	}

	// 换一个澄清编号：同样不得命中。
	otherClarification := clarificationSource
	otherClarification.ClarificationID = "6f1d3b1c-1c2b-4c3d-8e4f-5a6b7c8d9e00"

	mismatched, err = fixture.fixture.images.repo.LoadVisionAnalysisCandidate(
		context.Background(),
		VisionAnalysisCandidateQuery{
			RunID:          directRetry.Run.ID,
			UserID:         fixture.fixture.images.userID,
			ConversationID: fixture.fixture.images.conversationID,
			MessageContent: directRetry.UserMessage.Content,
			Images:         retryImages,
			Clarification:  &otherClarification,
		},
	)
	requireAIImageRepoNoError(t, err, "换澄清编号后读取候选")

	if mismatched != nil {
		t.Fatal("澄清编号不同就不得返回候选")
	}

	// 换成普通来源口径（不带澄清）：域不同，不得命中。
	plainCandidate, err := fixture.fixture.images.repo.LoadVisionAnalysisCandidate(
		context.Background(),
		VisionAnalysisCandidateQuery{
			RunID:          directRetry.Run.ID,
			UserID:         fixture.fixture.images.userID,
			ConversationID: fixture.fixture.images.conversationID,
			MessageContent: directRetry.UserMessage.Content,
			Images:         retryImages,
		},
	)
	requireAIImageRepoNoError(t, err, "普通口径读取候选")

	if plainCandidate != nil {
		t.Fatal("普通来源口径不得命中澄清指纹的行")
	}
}
