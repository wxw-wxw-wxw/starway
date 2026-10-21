package repository

import (
	"context"       // 提供数据库操作与并发测试的上下文。
	"encoding/json" // 构造评分规则并比较隐藏字段原文。
	"errors"        // 判断仓储返回的稳定错误。
	"fmt"           // 拼出并发用例的运行请求编号。
	"strings"       // 断言公开消息里不含隐藏字段。
	"sync"          // 并发验证"只成功一次"的写入。
	"testing"       // 提供 Go 单元测试和子测试能力。
	"time"          // 构造到期、失败与结算时间。

	"github.com/jackc/pgx/v5/pgxpool" // 复用项目现有的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用项目统一的复习会话与题目模型。
)

const (
	// reviewRepoQuestion 是测试题目的正文。
	reviewRepoQuestion = "请说明变量作用域与闭包的关系。"

	// reviewRepoStandardAnswer 是隐藏参考答案的标记文本。
	reviewRepoStandardAnswer = "标准答案标记ZWDA9f3c：闭包捕获外层作用域中的变量。"

	// reviewRepoGradingRules 是隐藏评分规则的原文。
	reviewRepoGradingRules = `{"version":1,"items":[{"criterion":"提到闭包","points":5}],"marker":"PGB7b21"}`

	// reviewRepoFeedback 是公开反馈的标记文本。
	reviewRepoFeedback = "反馈FY1：思路正确，补充边界情况。"

	// reviewRepoReason 是内部评价理由的标记文本。
	reviewRepoReason = "内部理由LR2：缺少边界讨论。"
)

// reviewRepoMarker 是隐藏字段里的标记片段，用来验证它们没有进入公开消息。
const reviewRepoMarker = "ZWDA9f3c"

// TestReviewSessionRepository_SaveGeneratedQuestion_PersistsQuestionAndHidesAnswers
// 验证出题落库与隐藏字段的边界。
//
// 题目正文进公开消息，标准答案与评分规则只进 review_items 的隐藏字段：仓储
// 内部读得到隐藏字段，公开消息里一个片段都不能出现。
func TestReviewSessionRepository_SaveGeneratedQuestion_PersistsQuestionAndHidesAnswers(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-generate-1", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyAdvanced,
		now,
	)

	requireReviewRepoState(
		t,
		state,
		model.ReviewSessionStatusAwaitingAnswer,
		model.ReviewItemStatusAwaitingAnswer,
	)

	record := readReviewRepoSession(t, pool, state.Session.ID)

	if record.itemCount != 1 {
		t.Fatalf("题目生成后题数应为 1，实际为 %d", record.itemCount)
	}

	item := readReviewRepoItem(t, pool, state.CurrentItem.ID)

	requireReviewRepoString(t, item.questionSnapshot, reviewRepoQuestion)
	requireReviewRepoContains(t, item.standardAnswer, reviewRepoMarker)
	// jsonb 会重排键顺序，只断言内容仍然完整。
	if !strings.Contains(item.gradingRules, "PGB7b21") {
		t.Fatalf("评分规则必须原样入库，实际为 %q", item.gradingRules)
	}

	var storedRules struct {
		Version int `json:"version"`
	}

	if err := json.Unmarshal([]byte(item.gradingRules), &storedRules); err != nil {
		t.Fatalf("评分规则不是合法 JSON：%v", err)
	}
	if storedRules.Version != 1 {
		t.Fatalf("评分规则版本丢失，实际为 %d", storedRules.Version)
	}

	if item.difficulty != model.ReviewItemDifficultyAdvanced {
		t.Fatalf("预期难度 advanced，实际为 %q", item.difficulty)
	}

	if item.questionMessageID == nil {
		t.Fatalf("题目必须挂消息")
	}

	message := readReviewRepoMessage(t, pool, *item.questionMessageID)

	if message.content != reviewRepoQuestion ||
		message.status != model.MessageStatusCompleted {
		t.Fatalf(
			"题目消息应为已完成的问题，实际为 %q/%q",
			message.status,
			message.content,
		)
	}

	if state.ActiveRun != nil {
		t.Fatalf("题目落库后不应还有活跃运行")
	}

	// 公开消息里不得出现隐藏字段的任何片段。
	for _, message := range state.Messages {
		for _, fragment := range []string{
			reviewRepoMarker,
			"PGB7b21",
			reviewRepoStandardAnswer,
		} {
			if strings.Contains(message.Content, fragment) {
				t.Fatalf(
					"公开消息泄漏了隐藏片段 %q：%q",
					fragment,
					message.Content,
				)
			}
		}
	}

	// 仓储内部读得到隐藏字段：详情与当前题都要带上它们。
	detail, err := fixture.repository.GetDetail(
		context.Background(),
		fixture.userID,
		state.Session.ID,
	)
	if err != nil {
		t.Fatalf("读取复习详情失败：%v", err)
	}
	if len(detail.Items) != 1 {
		t.Fatalf("预期一道题，实际 %d 道", len(detail.Items))
	}
	requireReviewRepoContains(t, detail.Items[0].StandardAnswer, reviewRepoMarker)
	if !strings.Contains(
		string(detail.Items[0].GradingRules),
		"PGB7b21",
	) {
		t.Fatalf("详情必须带出评分规则原文")
	}
	if detail.CurrentItem == nil || detail.ActiveRun != nil {
		t.Fatalf("题目生成后不应还有活跃运行")
	}

	current, err := fixture.repository.GetCurrentItem(
		context.Background(),
		fixture.userID,
		state.Session.ID,
	)
	if err != nil {
		t.Fatalf("读取当前题失败：%v", err)
	}
	requireReviewRepoContains(t, current.StandardAnswer, reviewRepoMarker)

	// 复习运行上下文要带齐授权信息、知识点与隐藏题目。
	runContext, err := fixture.repository.GetRunContext(
		context.Background(),
		fixture.userID,
		"rsr-generate-1",
	)
	if err != nil {
		t.Fatalf("读取复习运行上下文失败：%v", err)
	}

	var (
		expectedRole   string
		expectedStatus string
	)

	if err := pool.QueryRow(
		context.Background(),
		"SELECT role, status FROM users WHERE id = $1::uuid",
		fixture.userID,
	).Scan(&expectedRole, &expectedStatus); err != nil {
		t.Fatalf("读取测试用户失败：%v", err)
	}

	if runContext.UserID != fixture.userID ||
		runContext.UserRole != expectedRole ||
		runContext.UserStatus != expectedStatus {
		t.Fatalf("复习运行上下文里的用户信息不正确")
	}
	if runContext.KnowledgePointID != fixture.pointID {
		t.Fatalf("复习运行上下文必须带知识点编号")
	}
	if runContext.KnowledgePointDisplayName != "作用域验证点" {
		t.Fatalf(
			"复习运行上下文必须带知识点名称，实际为 %q",
			runContext.KnowledgePointDisplayName,
		)
	}
	requireReviewRepoString(
		t,
		runContext.ConversationSubject,
		model.KnowledgePointSubjectPhysics,
	)
	requireReviewRepoString(
		t,
		runContext.ConversationEducationStage,
		model.KnowledgePointEducationStageHigh,
	)
	requireReviewRepoContains(
		t,
		runContext.Item.StandardAnswer,
		reviewRepoMarker,
	)

	run := readReviewRepoRun(t, pool, runContext.Run.ID)

	if run.status != model.AgentRunStatusCompleted {
		t.Fatalf("出题运行应已完成，实际为 %q", run.status)
	}
	if run.startedAt == nil || run.finishedAt == nil {
		t.Fatalf("出题运行必须有开始与结束时间")
	}
	if run.errorCode != nil || run.errorMessage != nil {
		t.Fatalf("成功的运行不应有错误信息")
	}
}

// TestReviewSessionRepository_SaveGeneratedQuestion_RejectsInvalidContent
// 验证内容校验发生在写库之前。
func TestReviewSessionRepository_SaveGeneratedQuestion_RejectsInvalidContent(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()

	tests := []struct {
		name string

		question string

		standardAnswer string

		gradingRules string

		difficulty string

		expected error
	}{
		{
			name:           "题目为空",
			question:       "   ",
			standardAnswer: reviewRepoStandardAnswer,
			gradingRules:   reviewRepoGradingRules,
			difficulty:     model.ReviewItemDifficultyMedium,
			expected:       ErrReviewSessionInvalidContent,
		},
		{
			name:           "题目超长",
			question:       strings.Repeat("题", model.ReviewItemMaxQuestionLength+1),
			standardAnswer: reviewRepoStandardAnswer,
			gradingRules:   reviewRepoGradingRules,
			difficulty:     model.ReviewItemDifficultyMedium,
			expected:       ErrReviewSessionInvalidContent,
		},
		{
			name:           "标准答案超长",
			question:       reviewRepoQuestion,
			standardAnswer: strings.Repeat("答", model.ReviewItemMaxStandardAnswerLength+1),
			gradingRules:   reviewRepoGradingRules,
			difficulty:     model.ReviewItemDifficultyMedium,
			expected:       ErrReviewSessionInvalidContent,
		},
		{
			name:           "评分规则不是 JSON",
			question:       reviewRepoQuestion,
			standardAnswer: reviewRepoStandardAnswer,
			gradingRules:   "not-json",
			difficulty:     model.ReviewItemDifficultyMedium,
			expected:       ErrReviewSessionInvalidContent,
		},
		{
			name:           "评分规则不是对象",
			question:       reviewRepoQuestion,
			standardAnswer: reviewRepoStandardAnswer,
			gradingRules:   `[{"criterion":"提到闭包"}]`,
			difficulty:     model.ReviewItemDifficultyMedium,
			expected:       ErrReviewSessionInvalidContent,
		},
		{
			name:           "难度不在取值域",
			question:       reviewRepoQuestion,
			standardAnswer: reviewRepoStandardAnswer,
			gradingRules:   reviewRepoGradingRules,
			difficulty:     "impossible",
			expected:       ErrReviewSessionInvalidInput,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
			state := startReviewRepoSession(t, fixture, "rsr-generate-invalid", now)

			_, err := fixture.repository.SaveGeneratedQuestion(
				context.Background(),
				SaveGeneratedQuestionInput{
					UserID:         fixture.userID,
					RunID:          state.ActiveRun.ID,
					Question:       test.question,
					StandardAnswer: test.standardAnswer,
					GradingRules:   json.RawMessage(test.gradingRules),
					Difficulty:     test.difficulty,
					CompletedAt:    now,
				},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}

			item := readReviewRepoItem(t, pool, state.CurrentItem.ID)

			if item.status != model.ReviewItemStatusPendingGeneration ||
				item.questionSnapshot != nil ||
				item.standardAnswer != nil {
				t.Fatalf("校验失败时不应写入任何题目字段")
			}

			message := readReviewRepoMessage(t, pool, *item.questionMessageID)

			if message.content != "" || message.status != model.MessageStatusPending {
				t.Fatalf("校验失败时题目消息必须保持占位")
			}
		})
	}
}

// TestReviewSessionRepository_SaveGeneratedQuestion_RejectsWrongRun 验证运行归属。
func TestReviewSessionRepository_SaveGeneratedQuestion_RejectsWrongRun(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	other := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-generate-run-1", now)

	save := func(userID string, runID string) error {
		_, err := fixture.repository.SaveGeneratedQuestion(
			context.Background(),
			SaveGeneratedQuestionInput{
				UserID:         userID,
				RunID:          runID,
				Question:       reviewRepoQuestion,
				StandardAnswer: reviewRepoStandardAnswer,
				GradingRules:   json.RawMessage(reviewRepoGradingRules),
				Difficulty:     model.ReviewItemDifficultyMedium,
				CompletedAt:    now,
			},
		)

		return err
	}

	if err := save(fixture.userID, reviewRepoForeignUUID); !errors.Is(
		err,
		ErrReviewSessionRunConflict,
	) {
		t.Fatalf("不存在的运行应为运行冲突，实际为 %v", err)
	}

	if err := save(other.userID, state.ActiveRun.ID); !errors.Is(
		err,
		ErrReviewSessionRunConflict,
	) {
		t.Fatalf("别人的运行应为运行冲突，实际为 %v", err)
	}

	if err := save(fixture.userID, state.ActiveRun.ID); err != nil {
		t.Fatalf("当前学生的运行应可以落库：%v", err)
	}

	if err := save(fixture.userID, state.ActiveRun.ID); !errors.Is(
		err,
		ErrReviewSessionRunConflict,
	) {
		t.Fatalf("已完成的运行不能重复落库，实际为 %v", err)
	}

	item := readReviewRepoItem(t, pool, state.CurrentItem.ID)

	if item.version != 2 {
		t.Fatalf("重复落库不应推进题目版本，实际为 %d", item.version)
	}
}

// TestReviewSessionRepository_SaveGeneratedQuestion_RollsBackWhenWriteFails
// 验证出题写入的原子性。
//
// 评分规则里的 NUL 转义能被 Go 的 JSON 校验放过，却在写入 jsonb 时被数据库
// 拒绝：此时题目消息的正文已经写过，事务必须整体回滚，不能留下"有题目没有
// 答案"或"正文写了一半"的中间状态。
func TestReviewSessionRepository_SaveGeneratedQuestion_RollsBackWhenWriteFails(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-generate-rollback", now)

	if _, err := fixture.repository.StartRun(
		context.Background(),
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     state.ActiveRun.ID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取出题运行失败：%v", err)
	}

	_, err := fixture.repository.SaveGeneratedQuestion(
		context.Background(),
		SaveGeneratedQuestionInput{
			UserID:         fixture.userID,
			RunID:          state.ActiveRun.ID,
			Question:       reviewRepoQuestion,
			StandardAnswer: reviewRepoStandardAnswer,
			GradingRules:   json.RawMessage(`{"note":"\u0000"}`),
			Difficulty:     model.ReviewItemDifficultyMedium,
			CompletedAt:    now,
		},
	)
	if err == nil {
		t.Fatalf("写入非法评分规则必须失败")
	}
	if errors.Is(err, ErrReviewSessionInvalidContent) {
		t.Fatalf("NUL 转义能通过 Go 校验，失败必须来自数据库：%v", err)
	}

	item := readReviewRepoItem(t, pool, state.CurrentItem.ID)

	if item.status != model.ReviewItemStatusPendingGeneration ||
		item.questionSnapshot != nil {
		t.Fatalf("事务回滚后题目必须保持待生成")
	}

	message := readReviewRepoMessage(t, pool, *item.questionMessageID)

	if message.content != "" || message.status != model.MessageStatusPending {
		t.Fatalf(
			"事务回滚后题目消息必须是空占位，实际为 %q/%q",
			message.status,
			message.content,
		)
	}

	run := readReviewRepoRun(t, pool, state.ActiveRun.ID)

	if run.status != model.AgentRunStatusRunning || run.finishedAt != nil {
		t.Fatalf("事务回滚后运行必须保持进行中，实际为 %q", run.status)
	}

	session := readReviewRepoSession(t, pool, state.Session.ID)

	if session.status != model.ReviewSessionStatusGenerating {
		t.Fatalf("事务回滚后会话必须保持生成中，实际为 %q", session.status)
	}
}

// TestReviewSessionRepository_SubmitAnswer_AllowsSingleOfficialAnswer 验证正式作答。
func TestReviewSessionRepository_SubmitAnswer_AllowsSingleOfficialAnswer(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-answer-1", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-answer-evaluate-1",
		now,
	)

	requireReviewRepoState(
		t,
		state,
		model.ReviewSessionStatusEvaluating,
		model.ReviewItemStatusPendingEvaluation,
	)

	if state.ActiveRun == nil ||
		state.ActiveRun.Mode != model.AgentRunModeReviewEvaluate {
		t.Fatalf("正式作答后必须创建评价运行")
	}

	item := readReviewRepoItem(t, pool, state.CurrentItem.ID)

	if item.answerMessageID == nil || item.feedbackMessageID == nil {
		t.Fatalf("作答必须挂上学生消息与反馈占位")
	}

	answer := readReviewRepoMessage(t, pool, *item.answerMessageID)

	if answer.role != model.MessageRoleUser ||
		answer.status != model.MessageStatusCompleted ||
		answer.content != "闭包捕获外层函数的变量。" {
		t.Fatalf(
			"学生消息不正确：%q/%q/%q",
			answer.role,
			answer.status,
			answer.content,
		)
	}

	feedback := readReviewRepoMessage(t, pool, *item.feedbackMessageID)

	if feedback.role != model.MessageRoleAssistant ||
		feedback.status != model.MessageStatusPending ||
		feedback.content != "" {
		t.Fatalf("反馈必须是空占位")
	}

	if len(state.Messages) != 3 {
		t.Fatalf("一场复习此时应有三条消息，实际 %d 条", len(state.Messages))
	}

	record := readReviewRepoSession(t, pool, state.Session.ID)

	if record.itemCount != 1 {
		t.Fatalf("作答不应改变题数，实际为 %d", record.itemCount)
	}

	run := readReviewRepoRun(t, pool, state.ActiveRun.ID)

	if run.mode != model.AgentRunModeReviewEvaluate ||
		run.status != model.AgentRunStatusPending {
		t.Fatalf("评价运行不正确：%q/%q", run.mode, run.status)
	}
	if run.userMessageID != nil || run.assistantMessageID != nil {
		t.Fatalf("评价运行不得复用主线消息外键")
	}
}

// TestReviewSessionRepository_SubmitAnswer_ConcurrentSingleAnswer 验证并发作答。
//
// 一道题只有一次正式作答机会：并发的四份答案里恰好一份落库，其余返回稳定
// 冲突；数据库里只留一条学生消息和一个评价运行。
func TestReviewSessionRepository_SubmitAnswer_ConcurrentSingleAnswer(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-answer-concurrent", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)

	const concurrency = 4

	answers := make([]string, concurrency)
	errs := make([]error, concurrency)

	for index := 0; index < concurrency; index++ {
		answers[index] = fmt.Sprintf("第 %d 份答案", index)
	}

	var wait sync.WaitGroup

	for index := 0; index < concurrency; index++ {
		wait.Add(1)

		go func(index int) {
			defer wait.Done()

			_, errs[index] = fixture.repository.SubmitAnswer(
				context.Background(),
				SubmitReviewAnswerInput{
					UserID:      fixture.userID,
					SessionID:   state.Session.ID,
					Answer:      answers[index],
					RequestID:   reviewRepoRequestID("rsr-answer", index),
					SubmittedAt: now,
				},
			)
		}(index)
	}

	wait.Wait()

	successes := 0
	winner := ""

	for index := 0; index < concurrency; index++ {
		if errs[index] == nil {
			successes++
			winner = answers[index]

			continue
		}
		if !errors.Is(errs[index], ErrReviewSessionAnswerConflict) {
			t.Fatalf("第 %d 份答案应为冲突，实际为 %v", index, errs[index])
		}
	}

	if successes != 1 {
		t.Fatalf("并发作答只能成功一次，实际成功 %d 次", successes)
	}

	if count := countReviewRepoRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM messages
		WHERE conversation_id = $1::uuid
			AND role = 'user'
		`,
		state.Session.ConversationID,
	); count != 1 {
		t.Fatalf("预期只留一条学生消息，实际 %d 条", count)
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"agent_runs",
		"review_session_id",
		state.Session.ID,
	); count != 2 {
		t.Fatalf("预期一次出题加一次评价共两个运行，实际 %d 个", count)
	}

	var storedAnswer string

	if err := pool.QueryRow(
		context.Background(),
		`
		SELECT content
		FROM messages
		WHERE conversation_id = $1::uuid
			AND role = 'user'
		`,
		state.Session.ConversationID,
	).Scan(&storedAnswer); err != nil {
		t.Fatalf("读取学生消息失败：%v", err)
	}

	if storedAnswer != winner {
		t.Fatalf("落库的答案必须是成功那一份")
	}
}

// TestReviewSessionRepository_SubmitAnswer_RejectsInvalidState 验证作答前置条件。
func TestReviewSessionRepository_SubmitAnswer_RejectsInvalidState(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	other := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-answer-state", now)

	submit := func(userID string, sessionID string, answer string) error {
		_, err := fixture.repository.SubmitAnswer(
			context.Background(),
			SubmitReviewAnswerInput{
				UserID:      userID,
				SessionID:   sessionID,
				Answer:      answer,
				RequestID:   "rsr-answer-state-run",
				SubmittedAt: now,
			},
		)

		return err
	}

	t.Run("题目还没有生成", func(t *testing.T) {
		if err := submit(
			fixture.userID,
			state.Session.ID,
			"提前作答",
		); !errors.Is(err, ErrReviewSessionInvalidState) {
			t.Fatalf("预期状态冲突，实际为 %v", err)
		}
	})

	t.Run("别人的复习按不存在处理", func(t *testing.T) {
		if err := submit(
			other.userID,
			state.Session.ID,
			"越权作答",
		); !errors.Is(err, ErrReviewSessionNotFound) {
			t.Fatalf("预期不存在，实际为 %v", err)
		}
	})

	generated := generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)

	tests := []struct {
		name string

		answer string

		expected error
	}{
		{
			name:     "答案为空",
			answer:   "   ",
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name:     "答案超长",
			answer:   strings.Repeat("答", model.ReviewItemMaxAnswerLength+1),
			expected: ErrReviewSessionInvalidContent,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := submit(
				fixture.userID,
				generated.Session.ID,
				test.answer,
			); !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
		})
	}

	if err := submit(
		fixture.userID,
		generated.Session.ID,
		"正式答案",
	); err != nil {
		t.Fatalf("首次作答应成功：%v", err)
	}

	t.Run("重复提交", func(t *testing.T) {
		if err := submit(
			fixture.userID,
			generated.Session.ID,
			"第二次作答",
		); !errors.Is(err, ErrReviewSessionAnswerConflict) {
			t.Fatalf("预期作答冲突，实际为 %v", err)
		}
	})

	if _, err := fixture.repository.Cancel(
		context.Background(),
		CancelReviewSessionInput{
			UserID:      fixture.userID,
			SessionID:   generated.Session.ID,
			CancelledAt: now,
		},
	); err != nil {
		t.Fatalf("取消复习失败：%v", err)
	}

	t.Run("取消之后不能作答", func(t *testing.T) {
		if err := submit(
			fixture.userID,
			generated.Session.ID,
			"取消后作答",
		); !errors.Is(err, ErrReviewSessionInvalidState) {
			t.Fatalf("预期状态冲突，实际为 %v", err)
		}
	})
}

// TestReviewSessionRepository_SaveEvaluation_AppendsNextItem 验证评价后继续出题。
//
// 评价成功且模型决定继续时，同一个事务里要写完：公开反馈、题目结论、下一题
// 的占位消息、下一题的出题运行。内部评价理由只进隐藏字段。
func TestReviewSessionRepository_SaveEvaluation_AppendsNextItem(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-eval-next-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-eval-next-answer",
		now,
	)

	evaluateRunID := state.ActiveRun.ID

	state = evaluateReviewRepoItem(
		t,
		fixture,
		state,
		ReviewEvaluation{
			ItemStatus: model.ReviewItemStatusCompleted,
			Result:     model.ReviewSessionResultPassed,
			Confidence: reviewRepoConfidence(0.91),
			Reason:     "第一题理由 LR2",
			Feedback:   "答得不错，注意闭包的变量捕获时机。",
			NextItem: &NextReviewItemInput{
				Difficulty: model.ReviewItemDifficultyBasic,
				RequestID:  "rsr-eval-next-generate",
			},
		},
		now,
	)

	requireReviewRepoState(
		t,
		state,
		model.ReviewSessionStatusGenerating,
		model.ReviewItemStatusPendingGeneration,
	)

	if state.CurrentItem.Ordinal != 2 {
		t.Fatalf("下一题题号应为 2，实际为 %d", state.CurrentItem.Ordinal)
	}
	if state.CurrentItem.Difficulty != model.ReviewItemDifficultyBasic {
		t.Fatalf(
			"下一题难度应为 basic，实际为 %q",
			state.CurrentItem.Difficulty,
		)
	}
	if state.ActiveRun == nil ||
		state.ActiveRun.Mode != model.AgentRunModeReviewGenerate ||
		state.ActiveRun.RequestID != "rsr-eval-next-generate" {
		t.Fatalf("会话应挂上下一题的出题运行")
	}

	first := readReviewRepoItem(t, pool, state.Items[0].ID)

	if first.status != model.ReviewItemStatusCompleted {
		t.Fatalf("第一题应已得出结论，实际为 %q", first.status)
	}
	requireReviewRepoString(
		t,
		first.evaluationResult,
		model.ReviewSessionResultPassed,
	)
	requireReviewRepoFloat(t, first.evaluationConfidence, 0.91)
	requireReviewRepoContains(t, first.evaluationReason, "LR2")

	if first.feedbackMessageID == nil {
		t.Fatalf("第一题必须有反馈消息")
	}

	feedback := readReviewRepoMessage(t, pool, *first.feedbackMessageID)

	if feedback.status != model.MessageStatusCompleted ||
		feedback.content != "答得不错，注意闭包的变量捕获时机。" {
		t.Fatalf(
			"反馈消息应为已完成的公开反馈，实际为 %q/%q",
			feedback.status,
			feedback.content,
		)
	}

	run := readReviewRepoRun(t, pool, evaluateRunID)

	if run.status != model.AgentRunStatusCompleted || run.finishedAt == nil {
		t.Fatalf("评价运行应已结束，实际为 %q", run.status)
	}

	if len(state.Messages) != 4 {
		t.Fatalf("此时应有四条消息，实际 %d 条", len(state.Messages))
	}

	record := readReviewRepoSession(t, pool, state.Session.ID)

	if record.itemCount != 1 {
		t.Fatalf("只有正式出过的题才计数，实际为 %d", record.itemCount)
	}

	requireReviewRepoNoHidden(
		t,
		state,
		reviewRepoMarker,
		"PGB7b21",
		"第一题理由 LR2",
	)
}

// TestReviewSessionRepository_SaveEvaluation_CompletesSession 验证评价后结算整场。
func TestReviewSessionRepository_SaveEvaluation_CompletesSession(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-eval-done-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-eval-done-answer",
		now,
	)

	evaluateRunID := state.ActiveRun.ID

	state = evaluateReviewRepoItem(
		t,
		fixture,
		state,
		ReviewEvaluation{
			ItemStatus: model.ReviewItemStatusCompleted,
			Result:     model.ReviewSessionResultPassed,
			Confidence: reviewRepoConfidence(0.88),
			Reason:     "整场理由",
			Feedback:   "这一题掌握得不错。",
			Completion: &ReviewSessionCompletion{
				Result:       model.ReviewSessionResultPassed,
				ResultSource: model.ReviewSessionResultSourceModel,
				Confidence:   reviewRepoConfidence(0.88),
				FinishedAt:   now,
			},
		},
		now,
	)

	requireReviewRepoState(
		t,
		state,
		model.ReviewSessionStatusCompleted,
		model.ReviewItemStatusCompleted,
	)

	if state.ActiveRun != nil {
		t.Fatalf("结算之后不应还有活跃运行")
	}

	session := readReviewRepoSession(t, pool, state.Session.ID)

	if session.status != model.ReviewSessionStatusCompleted {
		t.Fatalf("会话应已结算，实际为 %q", session.status)
	}
	requireReviewRepoString(t, session.result, model.ReviewSessionResultPassed)
	requireReviewRepoString(
		t,
		session.resultSource,
		model.ReviewSessionResultSourceModel,
	)
	requireReviewRepoFloat(t, session.confidence, 0.88)

	if session.finishedAt == nil {
		t.Fatalf("结算必须写入结束时间")
	}

	run := readReviewRepoRun(t, pool, evaluateRunID)

	if run.status != model.AgentRunStatusCompleted {
		t.Fatalf("评价运行应已结束，实际为 %q", run.status)
	}

	// 终态会释放"一个学生一场未结束复习"的唯一位置。
	next := startReviewRepoSession(t, fixture, "rsr-eval-done-start-2", now)

	if next.Session.ID == state.Session.ID {
		t.Fatalf("结算之后必须能开始新的一场复习")
	}
	if count := countReviewRepoSessionRows(
		t,
		pool,
		"review_sessions",
		"user_id",
		fixture.userID,
	); count != 2 {
		t.Fatalf("预期两场复习记录，实际 %d 条", count)
	}
}

// TestReviewSessionRepository_SaveEvaluation_RejectsInvalidInput 验证评价输入约束。
func TestReviewSessionRepository_SaveEvaluation_RejectsInvalidInput(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-eval-invalid-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-eval-invalid-answer",
		now,
	)

	evaluateRunID := state.ActiveRun.ID

	if _, err := fixture.repository.StartRun(
		context.Background(),
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     evaluateRunID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取评价运行失败：%v", err)
	}

	completion := func() *ReviewSessionCompletion {
		return &ReviewSessionCompletion{
			Result:       model.ReviewSessionResultPassed,
			ResultSource: model.ReviewSessionResultSourceModel,
			FinishedAt:   now,
		}
	}

	nextItem := func() *NextReviewItemInput {
		return &NextReviewItemInput{
			Difficulty: model.ReviewItemDifficultyBasic,
			RequestID:  "rsr-eval-invalid-next",
		}
	}

	tests := []struct {
		name string

		evaluation ReviewEvaluation

		expected error
	}{
		{
			name: "既不出下一题也不结算",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "同时出下一题又结算",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
				NextItem:   nextItem(),
				Completion: completion(),
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "等待自评却带了下一题",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
				Result:     model.ReviewSessionResultPartial,
				Feedback:   "反馈",
				NextItem:   nextItem(),
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "等待自评却直接结算",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
				Result:     model.ReviewSessionResultPartial,
				Feedback:   "反馈",
				Completion: completion(),
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "题目状态不在取值域",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusAwaitingAnswer,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "反馈为空",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "   ",
				NextItem:   nextItem(),
			},
			expected: ErrReviewSessionInvalidContent,
		},
		{
			name: "反馈超长",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback: strings.Repeat(
					"馈",
					model.ReviewItemMaxFeedbackLength+1,
				),
				NextItem: nextItem(),
			},
			expected: ErrReviewSessionInvalidContent,
		},
		{
			name: "评价理由超长",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
				Reason: strings.Repeat(
					"由",
					model.ReviewItemMaxEvaluationReasonLength+1,
				),
				NextItem: nextItem(),
			},
			expected: ErrReviewSessionInvalidContent,
		},
		{
			name: "置信度越界",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Confidence: reviewRepoConfidence(1.4),
				Feedback:   "反馈",
				NextItem:   nextItem(),
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "题目结论不在取值域",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     "maybe",
				Feedback:   "反馈",
				NextItem:   nextItem(),
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "下一题难度不在取值域",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
				NextItem: &NextReviewItemInput{
					Difficulty: "impossible",
					RequestID:  "rsr-eval-invalid-next",
				},
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "下一题缺少幂等编号",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
				NextItem: &NextReviewItemInput{
					Difficulty: model.ReviewItemDifficultyBasic,
				},
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "结算缺少结束时间",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
				Completion: &ReviewSessionCompletion{
					Result:       model.ReviewSessionResultPassed,
					ResultSource: model.ReviewSessionResultSourceModel,
				},
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "结算来源不在取值域",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
				Completion: &ReviewSessionCompletion{
					Result:       model.ReviewSessionResultPassed,
					ResultSource: "teacher",
					FinishedAt:   now,
				},
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "缺少完成时间",
			evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Feedback:   "反馈",
				NextItem:   nextItem(),
			},
			expected: ErrReviewSessionInvalidInput,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			evaluation := test.evaluation
			evaluation.CompletedAt = now

			if test.name == "缺少完成时间" {
				evaluation.CompletedAt = time.Time{}
			}

			_, err := fixture.repository.SaveEvaluation(
				context.Background(),
				SaveEvaluationInput{
					UserID:     fixture.userID,
					RunID:      evaluateRunID,
					Evaluation: evaluation,
				},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
		})
	}

	// 所有被拒的输入都不应改动任何一行。
	item := readReviewRepoItem(t, pool, state.Items[0].ID)

	if item.status != model.ReviewItemStatusPendingEvaluation ||
		item.evaluationResult != nil {
		t.Fatalf("校验失败时不应写入题目结论")
	}

	feedback := readReviewRepoMessage(t, pool, *item.feedbackMessageID)

	if feedback.content != "" || feedback.status != model.MessageStatusPending {
		t.Fatalf("校验失败时反馈消息必须保持占位")
	}

	run := readReviewRepoRun(t, pool, evaluateRunID)

	if run.status != model.AgentRunStatusRunning {
		t.Fatalf("校验失败时运行必须保持进行中，实际为 %q", run.status)
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"review_items",
		"review_session_id",
		state.Session.ID,
	); count != 1 {
		t.Fatalf("校验失败时不应追加题目，实际 %d 道", count)
	}
}

// TestReviewSessionRepository_SaveEvaluation_RejectsWrongRun 验证评价运行的归属。
func TestReviewSessionRepository_SaveEvaluation_RejectsWrongRun(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	other := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-eval-run-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-eval-run-answer",
		now,
	)

	evaluateRunID := state.ActiveRun.ID

	evaluation := ReviewEvaluation{
		ItemStatus:  model.ReviewItemStatusCompleted,
		Result:      model.ReviewSessionResultPassed,
		Feedback:    "反馈",
		CompletedAt: now,
		NextItem: &NextReviewItemInput{
			Difficulty: model.ReviewItemDifficultyBasic,
			RequestID:  "rsr-eval-run-next",
		},
	}

	// 出题运行不能被当作评价运行使用。
	var generateRunID string

	if err := pool.QueryRow(
		context.Background(),
		`
		SELECT id::text
		FROM agent_runs
		WHERE request_id = $1
		`,
		"rsr-eval-run-start",
	).Scan(&generateRunID); err != nil {
		t.Fatalf("读取运行失败：%v", err)
	}

	if _, err := fixture.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID:     fixture.userID,
			RunID:      generateRunID,
			Evaluation: evaluation,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("出题运行不能落评价，实际为 %v", err)
	}

	if _, err := fixture.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID:     other.userID,
			RunID:      evaluateRunID,
			Evaluation: evaluation,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("别人的运行应为运行冲突，实际为 %v", err)
	}

	if _, err := fixture.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID:     fixture.userID,
			RunID:      reviewRepoForeignUUID,
			Evaluation: evaluation,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("不存在的运行应为运行冲突，实际为 %v", err)
	}

	evaluateReviewRepoItem(t, fixture, state, evaluation, now)

	// 已经结束的运行不能再写第二次。
	if _, err := fixture.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID:     fixture.userID,
			RunID:      evaluateRunID,
			Evaluation: evaluation,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("已结束的运行不能重复落评价，实际为 %v", err)
	}
}

// TestReviewSessionRepository_SaveEvaluation_RejectsFourthItem 验证最多三题。
//
// 前三题都选择继续出题，第四题必须被拒绝；这次评价的写入必须整体回滚，会话
// 停在"等待评价"，不能留下半条反馈或一个已经结束的评价运行。
func TestReviewSessionRepository_SaveEvaluation_RejectsFourthItem(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-eval-max-start", now)

	for ordinal := 1; ordinal <= model.ReviewSessionMaxItemCount; ordinal++ {
		state = generateReviewRepoQuestion(
			t,
			fixture,
			state,
			reviewRepoQuestion,
			reviewRepoStandardAnswer,
			reviewRepoGradingRules,
			model.ReviewItemDifficultyMedium,
			now,
		)
		state = submitReviewRepoAnswer(
			t,
			fixture,
			state,
			fmt.Sprintf("第 %d 题答案", ordinal),
			reviewRepoRequestID("rsr-eval-max-answer", ordinal),
			now,
		)

		if ordinal < model.ReviewSessionMaxItemCount {
			state = evaluateReviewRepoItem(
				t,
				fixture,
				state,
				ReviewEvaluation{
					ItemStatus: model.ReviewItemStatusCompleted,
					Result:     model.ReviewSessionResultPassed,
					Confidence: reviewRepoConfidence(0.9),
					Feedback:   fmt.Sprintf("第 %d 题反馈", ordinal),
					NextItem: &NextReviewItemInput{
						Difficulty: model.ReviewItemDifficultyMedium,
						RequestID: reviewRepoRequestID(
							"rsr-eval-max-next",
							ordinal,
						),
					},
				},
				now,
			)
		}
	}

	if state.CurrentItem.Ordinal != model.ReviewSessionMaxItemCount {
		t.Fatalf("当前题题号应为 3，实际为 %d", state.CurrentItem.Ordinal)
	}

	evaluateRunID := state.ActiveRun.ID

	if _, err := fixture.repository.StartRun(
		context.Background(),
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     evaluateRunID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取评价运行失败：%v", err)
	}

	_, err := fixture.repository.SaveEvaluation(
		context.Background(),
		SaveEvaluationInput{
			UserID: fixture.userID,
			RunID:  evaluateRunID,
			Evaluation: ReviewEvaluation{
				ItemStatus: model.ReviewItemStatusCompleted,
				Result:     model.ReviewSessionResultPassed,
				Confidence: reviewRepoConfidence(0.9),
				Feedback:   "第四题反馈",
				NextItem: &NextReviewItemInput{
					Difficulty: model.ReviewItemDifficultyMedium,
					RequestID:  "rsr-eval-max-next-4",
				},
				CompletedAt: now,
			},
		},
	)
	if !errors.Is(err, ErrReviewSessionInvalidState) {
		t.Fatalf("第四题必须被拒绝，实际为 %v", err)
	}

	item := readReviewRepoItem(t, pool, state.CurrentItem.ID)

	if item.status != model.ReviewItemStatusPendingEvaluation ||
		item.evaluationResult != nil {
		t.Fatalf("回滚后第三题必须保持等待评价")
	}

	feedback := readReviewRepoMessage(t, pool, *item.feedbackMessageID)

	if feedback.content != "" || feedback.status != model.MessageStatusPending {
		t.Fatalf("回滚后反馈消息必须保持占位")
	}

	run := readReviewRepoRun(t, pool, evaluateRunID)

	if run.status != model.AgentRunStatusRunning || run.finishedAt != nil {
		t.Fatalf("回滚后评价运行必须保持进行中，实际为 %q", run.status)
	}

	session := readReviewRepoSession(t, pool, state.Session.ID)

	if session.status != model.ReviewSessionStatusEvaluating ||
		session.itemCount != model.ReviewSessionMaxItemCount {
		t.Fatalf(
			"回滚后会话应停在等待评价且题数为 3，实际为 %q/%d",
			session.status,
			session.itemCount,
		)
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"review_items",
		"review_session_id",
		state.Session.ID,
	); count != model.ReviewSessionMaxItemCount {
		t.Fatalf("回滚后不应多出第四题，实际 %d 道", count)
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"messages",
		"conversation_id",
		state.Session.ConversationID,
	); count != 9 {
		t.Fatalf("回滚后消息数应为 9，实际 %d 条", count)
	}
}

// TestReviewSessionRepository_SaveSelfAssessment_CompletesSession 验证学生自评结算。
func TestReviewSessionRepository_SaveSelfAssessment_CompletesSession(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-self-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-self-answer",
		now,
	)
	state = evaluateReviewRepoItem(
		t,
		fixture,
		state,
		ReviewEvaluation{
			ItemStatus: model.ReviewItemStatusAwaitingSelfAssessment,
			Result:     model.ReviewSessionResultPartial,
			Confidence: reviewRepoConfidence(0.4),
			Reason:     "模型不确定",
			Feedback:   "再想想闭包的变量捕获时机。",
		},
		now,
	)

	requireReviewRepoState(
		t,
		state,
		model.ReviewSessionStatusAwaitingSelfAssessment,
		model.ReviewItemStatusAwaitingSelfAssessment,
	)

	if state.ActiveRun != nil {
		t.Fatalf("等待自评时不应还有活跃运行")
	}

	assessed, err := fixture.repository.SaveSelfAssessment(
		context.Background(),
		SaveSelfAssessmentInput{
			UserID:         fixture.userID,
			SessionID:      state.Session.ID,
			SelfAssessment: model.ReviewItemSelfAssessmentNeedsReview,
			Completion: ReviewSessionCompletion{
				Result:     model.ReviewSessionResultFailed,
				FinishedAt: now,
			},
		},
	)
	if err != nil {
		t.Fatalf("学生自评失败：%v", err)
	}

	requireReviewRepoState(
		t,
		assessed,
		model.ReviewSessionStatusCompleted,
		model.ReviewItemStatusCompleted,
	)

	session := readReviewRepoSession(t, pool, state.Session.ID)

	requireReviewRepoString(t, session.result, model.ReviewSessionResultFailed)
	// 自评结算的来源由仓储兜底写成 self_assessment。
	requireReviewRepoString(
		t,
		session.resultSource,
		model.ReviewSessionResultSourceSelfAssessment,
	)

	item := readReviewRepoItem(t, pool, state.Items[0].ID)

	requireReviewRepoString(
		t,
		item.selfAssessment,
		model.ReviewItemSelfAssessmentNeedsReview,
	)
}

// TestReviewSessionRepository_SaveSelfAssessment_RejectsInvalidState 验证自评前置条件。
func TestReviewSessionRepository_SaveSelfAssessment_RejectsInvalidState(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	other := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-self-state-start", now)

	assess := func(
		userID string,
		sessionID string,
		selfAssessment string,
	) error {
		_, err := fixture.repository.SaveSelfAssessment(
			context.Background(),
			SaveSelfAssessmentInput{
				UserID:         userID,
				SessionID:      sessionID,
				SelfAssessment: selfAssessment,
				Completion: ReviewSessionCompletion{
					Result:     model.ReviewSessionResultPartial,
					FinishedAt: now,
				},
			},
		)

		return err
	}

	t.Run("没有进入等待自评", func(t *testing.T) {
		if err := assess(
			fixture.userID,
			state.Session.ID,
			model.ReviewItemSelfAssessmentMastered,
		); !errors.Is(err, ErrReviewSessionInvalidState) {
			t.Fatalf("预期状态冲突，实际为 %v", err)
		}
	})

	t.Run("自评取值非法", func(t *testing.T) {
		if err := assess(
			fixture.userID,
			state.Session.ID,
			"maybe",
		); !errors.Is(err, ErrReviewSessionInvalidInput) {
			t.Fatalf("预期输入错误，实际为 %v", err)
		}
	})

	t.Run("别人的复习按不存在处理", func(t *testing.T) {
		if err := assess(
			other.userID,
			state.Session.ID,
			model.ReviewItemSelfAssessmentMastered,
		); !errors.Is(err, ErrReviewSessionNotFound) {
			t.Fatalf("预期不存在，实际为 %v", err)
		}
	})
}

// TestReviewSessionRepository_Cancel_ReleasesSlotAndKeepsCompletedItems 验证取消。
//
// 取消把未完成的题和目标运行一起终结，已经得出过结论的题保持原样；会话进入
// 终态后唯一位置释放，重复取消是幂等的。
func TestReviewSessionRepository_Cancel_ReleasesSlotAndKeepsCompletedItems(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-cancel-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-cancel-answer",
		now,
	)
	state = evaluateReviewRepoItem(
		t,
		fixture,
		state,
		ReviewEvaluation{
			ItemStatus: model.ReviewItemStatusCompleted,
			Result:     model.ReviewSessionResultPassed,
			Confidence: reviewRepoConfidence(0.9),
			Feedback:   "第一题反馈",
			NextItem: &NextReviewItemInput{
				Difficulty: model.ReviewItemDifficultyMedium,
				RequestID:  "rsr-cancel-next",
			},
		},
		now,
	)

	completedItemID := state.Items[0].ID
	openItemID := state.CurrentItem.ID
	generateRunID := state.ActiveRun.ID

	cancelled, err := fixture.repository.Cancel(
		context.Background(),
		CancelReviewSessionInput{
			UserID:      fixture.userID,
			SessionID:   state.Session.ID,
			CancelledAt: now,
		},
	)
	if err != nil {
		t.Fatalf("取消复习失败：%v", err)
	}

	requireReviewRepoState(
		t,
		cancelled,
		model.ReviewSessionStatusCancelled,
		model.ReviewItemStatusFailed,
	)

	if cancelled.ActiveRun != nil {
		t.Fatalf("取消之后不应还有活跃运行")
	}

	record := readReviewRepoSession(t, pool, state.Session.ID)

	if record.status != model.ReviewSessionStatusCancelled {
		t.Fatalf("会话应已取消，实际为 %q", record.status)
	}
	if record.finishedAt == nil {
		t.Fatalf("取消必须写入结束时间")
	}

	completed := readReviewRepoItem(t, pool, completedItemID)

	if completed.status != model.ReviewItemStatusCompleted {
		t.Fatalf("已经得出结论的题不应被改写，实际为 %q", completed.status)
	}
	requireReviewRepoString(
		t,
		completed.evaluationResult,
		model.ReviewSessionResultPassed,
	)

	open := readReviewRepoItem(t, pool, openItemID)

	if open.status != model.ReviewItemStatusFailed {
		t.Fatalf("未完成的题应随取消结束，实际为 %q", open.status)
	}

	run := readReviewRepoRun(t, pool, generateRunID)

	if run.status != model.AgentRunStatusCancelled || run.finishedAt == nil {
		t.Fatalf("活跃运行应随取消结束，实际为 %q", run.status)
	}

	// 重复取消不改写任何一行。
	again, err := fixture.repository.Cancel(
		context.Background(),
		CancelReviewSessionInput{
			UserID:      fixture.userID,
			SessionID:   state.Session.ID,
			CancelledAt: now.Add(time.Minute),
		},
	)
	if err != nil {
		t.Fatalf("重复取消不应报错：%v", err)
	}
	if again.Session.Version != cancelled.Session.Version {
		t.Fatalf(
			"重复取消不应推进版本：%d → %d",
			cancelled.Session.Version,
			again.Session.Version,
		)
	}

	// 终态释放唯一位置。
	next := startReviewRepoSession(t, fixture, "rsr-cancel-start-2", now)

	if next.Session.ID == state.Session.ID {
		t.Fatalf("取消之后必须能开始新的一场复习")
	}

	// 别人的复习按不存在处理。
	other := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	if _, err := fixture.repository.Cancel(
		context.Background(),
		CancelReviewSessionInput{
			UserID:      other.userID,
			SessionID:   state.Session.ID,
			CancelledAt: now,
		},
	); !errors.Is(err, ErrReviewSessionNotFound) {
		t.Fatalf("越权取消应为不存在，实际为 %v", err)
	}
}

// TestReviewSessionRepository_Cancel_RejectsSettledSession 验证结算后不能再取消。
func TestReviewSessionRepository_Cancel_RejectsSettledSession(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-cancel-settled-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-cancel-settled-answer",
		now,
	)
	state = evaluateReviewRepoItem(
		t,
		fixture,
		state,
		ReviewEvaluation{
			ItemStatus: model.ReviewItemStatusCompleted,
			Result:     model.ReviewSessionResultPassed,
			Feedback:   "结算反馈",
			Completion: &ReviewSessionCompletion{
				Result:       model.ReviewSessionResultPassed,
				ResultSource: model.ReviewSessionResultSourceModel,
				FinishedAt:   now,
			},
		},
		now,
	)

	if _, err := fixture.repository.Cancel(
		context.Background(),
		CancelReviewSessionInput{
			UserID:      fixture.userID,
			SessionID:   state.Session.ID,
			CancelledAt: now,
		},
	); !errors.Is(err, ErrReviewSessionInvalidState) {
		t.Fatalf("已结算的复习不能取消，实际为 %v", err)
	}
}

// TestReviewSessionRepository_FailRun_RetryableThenRetry 验证可重试失败与显式重试。
func TestReviewSessionRepository_FailRun_RetryableThenRetry(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-fail-start", now)

	runID := state.ActiveRun.ID

	if _, err := fixture.repository.StartRun(
		context.Background(),
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     runID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取出题运行失败：%v", err)
	}

	failed, err := fixture.repository.FailRun(
		context.Background(),
		FailReviewRunInput{
			UserID:       fixture.userID,
			RunID:        runID,
			ErrorCode:    "review_generate_failed",
			ErrorMessage: "模型没有给出题目",
			Retryable:    true,
			FailedAt:     now,
		},
	)
	if err != nil {
		t.Fatalf("标记运行失败失败：%v", err)
	}

	requireReviewRepoState(
		t,
		failed,
		model.ReviewSessionStatusRetryableFailed,
		model.ReviewItemStatusRetryableFailed,
	)

	run := readReviewRepoRun(t, pool, runID)

	if run.status != model.AgentRunStatusFailed {
		t.Fatalf("运行应记为失败，实际为 %q", run.status)
	}
	requireReviewRepoString(t, run.errorCode, "review_generate_failed")
	requireReviewRepoString(t, run.errorMessage, "模型没有给出题目")
	if run.finishedAt == nil {
		t.Fatalf("失败必须写入结束时间")
	}

	session := readReviewRepoSession(t, pool, state.Session.ID)

	if session.finishedAt != nil {
		t.Fatalf("可重试的失败不算结束，不应写 finished_at")
	}

	// 再失败一次：运行已经不是活跃状态。
	if _, err := fixture.repository.FailRun(
		context.Background(),
		FailReviewRunInput{
			UserID:       fixture.userID,
			RunID:        runID,
			ErrorCode:    "review_generate_failed",
			ErrorMessage: "重复失败",
			Retryable:    true,
			FailedAt:     now,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("已结束的运行不能重复失败，实际为 %v", err)
	}

	retried, err := fixture.repository.RetryRun(
		context.Background(),
		RetryReviewRunInput{
			UserID:    fixture.userID,
			RunID:     runID,
			RequestID: "rsr-fail-retry-1",
			RetriedAt: now,
		},
	)
	if err != nil {
		t.Fatalf("显式重试失败：%v", err)
	}

	if retried.ActiveRun == nil {
		t.Fatalf("重试必须创建新的出题运行")
	}

	childID := retried.ActiveRun.ID

	if childID == runID {
		t.Fatalf("重试必须创建子运行")
	}

	requireReviewRepoState(
		t,
		retried,
		model.ReviewSessionStatusPending,
		model.ReviewItemStatusPendingGeneration,
	)

	child := readReviewRepoRun(t, pool, childID)

	if child.mode != model.AgentRunModeReviewGenerate ||
		child.status != model.AgentRunStatusPending {
		t.Fatalf("子运行应为待执行的出题运行，实际为 %q/%q", child.mode, child.status)
	}
	requireReviewRepoString(t, child.retryOfRunID, runID)
	if child.memorySearchMode != model.AgentRunMemorySearchModeOff {
		t.Fatalf(
			"复习运行必须关闭记忆检索，实际为 %q",
			child.memorySearchMode,
		)
	}

	// 同一次失败最多一个子运行：换一个幂等编号也返回同一个子运行。
	again, err := fixture.repository.RetryRun(
		context.Background(),
		RetryReviewRunInput{
			UserID:    fixture.userID,
			RunID:     runID,
			RequestID: "rsr-fail-retry-2",
			RetriedAt: now,
		},
	)
	if err != nil {
		t.Fatalf("重复重试不应报错：%v", err)
	}
	if again.ActiveRun == nil || again.ActiveRun.ID != childID {
		t.Fatalf("重复重试必须返回同一个子运行")
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"agent_runs",
		"review_session_id",
		state.Session.ID,
	); count != 2 {
		t.Fatalf("一次失败只能有一个子运行，实际运行数为 %d", count)
	}

	// 运行还没领取时不能重试。
	if _, err := fixture.repository.RetryRun(
		context.Background(),
		RetryReviewRunInput{
			UserID:    fixture.userID,
			RunID:     childID,
			RequestID: "rsr-fail-retry-3",
			RetriedAt: now,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("未失败的运行不能重试，实际为 %v", err)
	}
}

// TestReviewSessionRepository_FailRun_NonRetryableEndsSession 验证不可重试失败。
//
// 整场复习以 failed 结束，学生已经提交的答案必须原样保留，失败留痕可以通过
// 错误码与错误信息查出来。
func TestReviewSessionRepository_FailRun_NonRetryableEndsSession(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-fail-hard-start", now)
	state = generateReviewRepoQuestion(
		t,
		fixture,
		state,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	state = submitReviewRepoAnswer(
		t,
		fixture,
		state,
		"闭包捕获外层函数的变量。",
		"rsr-fail-hard-answer",
		now,
	)

	evaluateRunID := state.ActiveRun.ID
	answerMessageID := *state.Items[0].AnswerMessageID

	if _, err := fixture.repository.StartRun(
		context.Background(),
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     evaluateRunID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取评价运行失败：%v", err)
	}

	failed, err := fixture.repository.FailRun(
		context.Background(),
		FailReviewRunInput{
			UserID:       fixture.userID,
			RunID:        evaluateRunID,
			ErrorCode:    "review_evaluate_failed",
			ErrorMessage: "评价模型连续失败",
			Retryable:    false,
			FailedAt:     now,
		},
	)
	if err != nil {
		t.Fatalf("标记运行失败失败：%v", err)
	}

	requireReviewRepoState(
		t,
		failed,
		model.ReviewSessionStatusFailed,
		model.ReviewItemStatusFailed,
	)

	session := readReviewRepoSession(t, pool, state.Session.ID)

	if session.finishedAt == nil {
		t.Fatalf("整场失败必须写入结束时间")
	}

	answer := readReviewRepoMessage(t, pool, answerMessageID)

	if answer.status != model.MessageStatusCompleted ||
		answer.content != "闭包捕获外层函数的变量。" {
		t.Fatalf("失败不能删除学生答案，实际为 %q/%q", answer.status, answer.content)
	}

	item := readReviewRepoItem(t, pool, state.Items[0].ID)

	requireReviewRepoString(t, item.answerMessageID, answerMessageID)

	// 整场已失败，不能再重试。
	if _, err := fixture.repository.RetryRun(
		context.Background(),
		RetryReviewRunInput{
			UserID:    fixture.userID,
			RunID:     evaluateRunID,
			RequestID: "rsr-fail-hard-retry",
			RetriedAt: now,
		},
	); !errors.Is(err, ErrReviewSessionInvalidState) {
		t.Fatalf("整场失败之后不能重试，实际为 %v", err)
	}
}

// TestReviewSessionRepository_RecoverStaleRuns 验证超时运行回收。
func TestReviewSessionRepository_RecoverStaleRuns(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	ctx := context.Background()

	pendingFixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	pendingState := startReviewRepoSession(t, pendingFixture, "rsr-stale-pending", now)
	pendingRunID := pendingState.ActiveRun.ID

	runningFixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	runningState := startReviewRepoSession(t, runningFixture, "rsr-stale-running", now)
	runningState = generateReviewRepoQuestion(
		t,
		runningFixture,
		runningState,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	runningState = submitReviewRepoAnswer(
		t,
		runningFixture,
		runningState,
		"闭包捕获外层函数的变量。",
		"rsr-stale-running-answer",
		now,
	)

	runningRunID := runningState.ActiveRun.ID

	if _, err := runningFixture.repository.StartRun(
		ctx,
		StartReviewRunInput{
			UserID:    runningFixture.userID,
			RunID:     runningRunID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取评价运行失败：%v", err)
	}

	// 把两个运行整体推到截止时间之前。数据库要求 updated_at 不早于
	// created_at，所以三个时间戳一起回填。
	for _, runID := range []string{pendingRunID, runningRunID} {
		if _, err := pool.Exec(
			ctx,
			`
			UPDATE agent_runs
			SET
				created_at = $2::timestamptz,
				started_at = CASE
					WHEN started_at IS NULL THEN NULL
					ELSE $2::timestamptz
				END,
				updated_at = $2::timestamptz
			WHERE id = $1::uuid
			`,
			runID,
			now.Add(-2*time.Hour),
		); err != nil {
			t.Fatalf("回填运行更新时间失败：%v", err)
		}
	}

	if _, err := pendingFixture.repository.RecoverStaleRuns(
		ctx,
		RecoverStaleReviewRunsInput{
			Cutoff:      now,
			RecoveredAt: now,
			Limit:       0,
		},
	); !errors.Is(err, ErrReviewSessionInvalidInput) {
		t.Fatalf("Limit 为 0 应报输入错误，实际为 %v", err)
	}

	count, err := pendingFixture.repository.RecoverStaleRuns(
		ctx,
		RecoverStaleReviewRunsInput{
			Cutoff:      now.Add(-time.Hour),
			RecoveredAt: now,
			Limit:       10,
		},
	)
	if err != nil {
		t.Fatalf("回收超时运行失败：%v", err)
	}
	if count < 2 {
		t.Fatalf("预期至少回收两个运行，实际 %d 个", count)
	}

	pendingRun := readReviewRepoRun(t, pool, pendingRunID)

	if pendingRun.status != model.AgentRunStatusCancelled {
		t.Fatalf("从未开始的运行应记为取消，实际为 %q", pendingRun.status)
	}
	if pendingRun.errorCode != nil || pendingRun.errorMessage != nil {
		t.Fatalf("取消的运行不写错误码")
	}
	if pendingRun.finishedAt == nil {
		t.Fatalf("回收必须写入结束时间")
	}

	runningRun := readReviewRepoRun(t, pool, runningRunID)

	if runningRun.status != model.AgentRunStatusFailed {
		t.Fatalf("已经开始却没跑完的运行应记为失败，实际为 %q", runningRun.status)
	}
	requireReviewRepoString(t, runningRun.errorCode, reviewRunTimeoutErrorCode)
	requireReviewRepoString(t, runningRun.errorMessage, reviewRunTimeoutMessage)

	for _, sessionID := range []string{
		pendingState.Session.ID,
		runningState.Session.ID,
	} {
		session := readReviewRepoSession(t, pool, sessionID)

		if session.status != model.ReviewSessionStatusRetryableFailed {
			t.Fatalf(
				"被回收的会话应可重试，实际为 %q",
				session.status,
			)
		}
	}

	// 重复回收是幂等的：已经终结的运行不再被选中。
	versions := make([]int, 0, 2)

	for _, sessionID := range []string{
		pendingState.Session.ID,
		runningState.Session.ID,
	} {
		versions = append(
			versions,
			readReviewRepoSession(t, pool, sessionID).version,
		)
	}

	if count, err := pendingFixture.repository.RecoverStaleRuns(
		ctx,
		RecoverStaleReviewRunsInput{
			Cutoff:      now.Add(-time.Hour),
			RecoveredAt: now.Add(time.Minute),
			Limit:       10,
		},
	); err != nil {
		t.Fatalf("重复回收失败：%v", err)
	} else if count != 0 {
		t.Fatalf("重复回收不应再终结任何运行，实际 %d 个", count)
	}

	for index, sessionID := range []string{
		pendingState.Session.ID,
		runningState.Session.ID,
	} {
		if version := readReviewRepoSession(t, pool, sessionID).version; version != versions[index] {
			t.Fatalf("重复回收不应推进会话版本：%d → %d", versions[index], version)
		}
	}

	// 回收之后学生可以显式重试。
	retried, err := pendingFixture.repository.RetryRun(
		ctx,
		RetryReviewRunInput{
			UserID:    pendingFixture.userID,
			RunID:     pendingRunID,
			RequestID: "rsr-stale-retry-1",
			RetriedAt: now,
		},
	)
	if err != nil {
		t.Fatalf("回收之后应可以重试：%v", err)
	}
	if retried.ActiveRun == nil ||
		retried.ActiveRun.Status != model.AgentRunStatusPending {
		t.Fatalf("重试应创建待执行的子运行")
	}
}

// TestReviewSessionRepository_OwnershipIsolated 验证越权访问。
//
// 复习会话、当前题、运行上下文和运行收尾都只认主人：别人的编号一律当作不
// 存在，不能读出内容，也不能改写状态。
func TestReviewSessionRepository_OwnershipIsolated(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	ctx := context.Background()

	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	state := startReviewRepoSession(t, fixture, "rsr-own-start", now)

	runID := state.ActiveRun.ID

	other := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	if _, err := fixture.repository.GetDetail(
		ctx,
		other.userID,
		state.Session.ID,
	); !errors.Is(err, ErrReviewSessionNotFound) {
		t.Fatalf("越权读详情应为不存在，实际为 %v", err)
	}

	if _, err := fixture.repository.GetCurrentItem(
		ctx,
		other.userID,
		state.Session.ID,
	); !errors.Is(err, ErrReviewSessionNotFound) {
		t.Fatalf("越权读当前题应为不存在，实际为 %v", err)
	}

	if _, err := fixture.repository.GetRunContext(
		ctx,
		other.userID,
		"rsr-own-start",
	); !errors.Is(err, ErrReviewSessionNotFound) {
		t.Fatalf("越权读运行上下文应为不存在，实际为 %v", err)
	}

	if _, err := fixture.repository.StartRun(
		ctx,
		StartReviewRunInput{
			UserID:    other.userID,
			RunID:     runID,
			StartedAt: now,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("越权领取运行应为运行冲突，实际为 %v", err)
	}

	if _, err := fixture.repository.FailRun(
		ctx,
		FailReviewRunInput{
			UserID:       other.userID,
			RunID:        runID,
			ErrorCode:    "review_generate_failed",
			ErrorMessage: "越权失败",
			FailedAt:     now,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("越权标记失败应为运行冲突，实际为 %v", err)
	}

	if _, err := fixture.repository.RetryRun(
		ctx,
		RetryReviewRunInput{
			UserID:    other.userID,
			RunID:     runID,
			RequestID: "rsr-own-retry",
			RetriedAt: now,
		},
	); !errors.Is(err, ErrReviewSessionRunConflict) {
		t.Fatalf("越权重试应为运行冲突，实际为 %v", err)
	}

	// 越权调用之后本主的运行必须原封不动。
	run := readReviewRepoRun(t, pool, runID)

	if run.status != model.AgentRunStatusPending || run.startedAt != nil {
		t.Fatalf("越权调用不应改动运行状态，实际为 %q", run.status)
	}
}

// TestReviewSessionRepository_GetActiveAndListByPlan 验证活动会话与分页查询。
func TestReviewSessionRepository_GetActiveAndListByPlan(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	ctx := context.Background()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	// 还没有复习时没有活动会话，但也不是错误。
	active, err := fixture.repository.GetActive(ctx, fixture.userID)
	if err != nil {
		t.Fatalf("查询活动复习失败：%v", err)
	}
	if active != nil {
		t.Fatalf("没有复习时不应有活动会话")
	}

	first := startReviewRepoSession(t, fixture, "rsr-list-start-1", now)

	active, err = fixture.repository.GetActive(ctx, fixture.userID)
	if err != nil {
		t.Fatalf("查询活动复习失败：%v", err)
	}
	if active == nil || active.Session.ID != first.Session.ID {
		t.Fatalf("活动会话应是刚创建的那一场")
	}

	// 结算第一场，再取消第二场，于是同一份计划下留下两条历史记录。
	first = generateReviewRepoQuestion(
		t,
		fixture,
		first,
		reviewRepoQuestion,
		reviewRepoStandardAnswer,
		reviewRepoGradingRules,
		model.ReviewItemDifficultyMedium,
		now,
	)
	first = submitReviewRepoAnswer(
		t,
		fixture,
		first,
		"闭包捕获外层函数的变量。",
		"rsr-list-answer-1",
		now,
	)
	first = evaluateReviewRepoItem(
		t,
		fixture,
		first,
		ReviewEvaluation{
			ItemStatus: model.ReviewItemStatusCompleted,
			Result:     model.ReviewSessionResultPassed,
			Feedback:   "第一场反馈",
			Completion: &ReviewSessionCompletion{
				Result:       model.ReviewSessionResultPassed,
				ResultSource: model.ReviewSessionResultSourceModel,
				FinishedAt:   now,
			},
		},
		now,
	)

	second := startReviewRepoSession(t, fixture, "rsr-list-start-2", now.Add(time.Second))

	if _, err := fixture.repository.Cancel(
		ctx,
		CancelReviewSessionInput{
			UserID:      fixture.userID,
			SessionID:   second.Session.ID,
			CancelledAt: now.Add(time.Second),
		},
	); err != nil {
		t.Fatalf("取消第二场复习失败：%v", err)
	}

	page, err := fixture.repository.ListByPlan(
		ctx,
		fixture.userID,
		fixture.planID,
		1,
		0,
	)
	if err != nil {
		t.Fatalf("查询复习历史失败：%v", err)
	}

	if page.Total != 2 || len(page.Items) != 1 || !page.HasMore {
		t.Fatalf(
			"第一页应为 2 条里的 1 条且还有更多，实际为 %d/%d/%v",
			page.Total,
			len(page.Items),
			page.HasMore,
		)
	}
	if page.Items[0].ID != second.Session.ID {
		t.Fatalf("复习历史按时间倒序，最新一场应排在最前")
	}

	page, err = fixture.repository.ListByPlan(
		ctx,
		fixture.userID,
		fixture.planID,
		1,
		1,
	)
	if err != nil {
		t.Fatalf("查询复习历史失败：%v", err)
	}

	if page.HasMore || len(page.Items) != 1 || page.Items[0].ID != first.Session.ID {
		t.Fatalf("第二页应是第一场复习且没有更多")
	}

	if _, err := fixture.repository.ListByPlan(
		ctx,
		fixture.userID,
		fixture.planID,
		0,
		0,
	); !errors.Is(err, ErrReviewSessionInvalidPagination) {
		t.Fatalf("limit 为 0 应报分页错误，实际为 %v", err)
	}

	// 别人的计划查不出任何记录。
	other := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	foreignPage, err := fixture.repository.ListByPlan(
		ctx,
		other.userID,
		fixture.planID,
		10,
		0,
	)
	if err != nil {
		t.Fatalf("查询别人的复习历史不应报错：%v", err)
	}
	if foreignPage.Total != 0 || len(foreignPage.Items) != 0 {
		t.Fatalf("别人的计划不应查出复习记录")
	}
}

// reviewRepoFixture 是一场复习测试需要的用户、知识点、计划与仓储。
type reviewRepoFixture struct {
	userID string

	pointID string

	planID string

	repository *ReviewSessionRepository
}

// reviewRepoPlanRow 返回一条默认已到期的计划写入参数。
//
// 到期判断同时看 next_review_at 与 snoozed_until，默认值把到期时间放在过去，
// 让"到期即可开始"成为测试的起点。
func reviewRepoDuePlanRow(now time.Time) reviewPlanRow {
	row := reviewPlanSchemaRow(now)
	row.nextReviewAt = now.Add(-time.Hour)

	return row
}

// createReviewRepoFixture 创建一条"用户 + 知识点 + 会话 + 计划"的完整夹具。
func createReviewRepoFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	now time.Time,
	row reviewPlanRow,
) reviewRepoFixture {
	t.Helper()

	fixture := createReviewPlanSchemaFixture(t, pool)
	planID := insertReviewPlanRow(
		t,
		pool,
		fixture.userID,
		fixture.pointID,
		row,
	)

	// 仓储自己创建的复习会话没有别的主人：按用户清理会话（题目、消息、运行都
	// 随会话级联）必须早于夹具登记的用户删除执行。
	t.Cleanup(func() {
		if _, err := pool.Exec(
			context.Background(),
			"DELETE FROM conversations WHERE user_id = $1",
			fixture.userID,
		); err != nil {
			t.Errorf("清理复习会话失败：%v", err)
		}
	})

	return reviewRepoFixture{
		userID:     fixture.userID,
		pointID:    fixture.pointID,
		planID:     planID,
		repository: NewReviewSessionRepository(pool),
	}
}

// createReviewRepoSecondPlan 在同一位学生名下再挂一个知识点的到期计划。
//
// 用于验证"一个学生同时只有一场未结束复习"：两场复习必须来自两份不同计划。
func createReviewRepoSecondPlan(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture reviewRepoFixture,
	now time.Time,
	row reviewPlanRow,
) reviewRepoFixture {
	t.Helper()

	pointID := createReviewPlanRepositoryPoint(
		t,
		pool,
		fixture.userID,
		model.KnowledgePointSubjectPhysics,
		model.KnowledgePointEducationStageHigh,
	)
	planID := insertReviewPlanRow(
		t,
		pool,
		fixture.userID,
		pointID,
		row,
	)

	return reviewRepoFixture{
		userID:     fixture.userID,
		pointID:    pointID,
		planID:     planID,
		repository: fixture.repository,
	}
}

// startReviewRepoSession 开始一场复习并断言成功。
func startReviewRepoSession(
	t *testing.T,
	fixture reviewRepoFixture,
	requestID string,
	now time.Time,
) *ReviewSessionState {
	t.Helper()

	state, err := fixture.repository.Start(
		context.Background(),
		StartReviewSessionInput{
			UserID:     fixture.userID,
			PlanID:     fixture.planID,
			RequestID:  requestID,
			Now:        now,
			AllowEarly: true,
		},
	)
	if err != nil {
		t.Fatalf("开始复习失败：%v", err)
	}

	return state
}

// generateReviewRepoQuestion 按真实顺序领取出题运行并落库一道题。
func generateReviewRepoQuestion(
	t *testing.T,
	fixture reviewRepoFixture,
	state *ReviewSessionState,
	question string,
	standardAnswer string,
	gradingRules string,
	difficulty string,
	now time.Time,
) *ReviewSessionState {
	t.Helper()

	ctx := context.Background()

	if state.ActiveRun == nil {
		t.Fatalf("出题前没有活跃运行")
	}

	if _, err := fixture.repository.StartRun(
		ctx,
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     state.ActiveRun.ID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取出题运行失败：%v", err)
	}

	generated, err := fixture.repository.SaveGeneratedQuestion(
		ctx,
		SaveGeneratedQuestionInput{
			UserID:         fixture.userID,
			RunID:          state.ActiveRun.ID,
			Question:       question,
			StandardAnswer: standardAnswer,
			GradingRules:   json.RawMessage(gradingRules),
			Difficulty:     difficulty,
			CompletedAt:    now,
		},
	)
	if err != nil {
		t.Fatalf("题目落库失败：%v", err)
	}

	return generated
}

// submitReviewRepoAnswer 提交一道题的正式答案并断言成功。
func submitReviewRepoAnswer(
	t *testing.T,
	fixture reviewRepoFixture,
	state *ReviewSessionState,
	answer string,
	requestID string,
	now time.Time,
) *ReviewSessionState {
	t.Helper()

	submitted, err := fixture.repository.SubmitAnswer(
		context.Background(),
		SubmitReviewAnswerInput{
			UserID:      fixture.userID,
			SessionID:   state.Session.ID,
			Answer:      answer,
			RequestID:   requestID,
			SubmittedAt: now,
		},
	)
	if err != nil {
		t.Fatalf("提交答案失败：%v", err)
	}

	return submitted
}

// reviewRepoSessionRecord 是直接从数据库读出的会话行。
type reviewRepoSessionRecord struct {
	status string

	itemCount int

	result *string

	resultSource *string

	confidence *float64

	finishedAt *time.Time

	version int

	conversationID string

	conversationType string
}

// readReviewRepoSession 读取一条复习会话及其会话类型。
func readReviewRepoSession(
	t *testing.T,
	pool *pgxpool.Pool,
	sessionID string,
) reviewRepoSessionRecord {
	t.Helper()

	var record reviewRepoSessionRecord

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			session.status,
			session.item_count,
			session.result,
			session.result_source,
			session.confidence,
			session.finished_at,
			session.version,
			session.conversation_id::text,
			conversation.conversation_type
		FROM review_sessions AS session
		INNER JOIN conversations AS conversation
			ON conversation.id = session.conversation_id
		WHERE session.id = $1::uuid
		`,
		sessionID,
	).Scan(
		&record.status,
		&record.itemCount,
		&record.result,
		&record.resultSource,
		&record.confidence,
		&record.finishedAt,
		&record.version,
		&record.conversationID,
		&record.conversationType,
	)
	if err != nil {
		t.Fatalf("读取复习会话失败：%v", err)
	}

	return record
}

// reviewRepoItemRecord 是直接从数据库读出的题目行。
type reviewRepoItemRecord struct {
	ordinal int

	difficulty string

	status string

	questionMessageID *string

	answerMessageID *string

	feedbackMessageID *string

	questionSnapshot *string

	standardAnswer *string

	gradingRules string

	evaluationResult *string

	evaluationConfidence *float64

	evaluationReason *string

	selfAssessment *string

	version int
}

// readReviewRepoItem 读取一道复习题。
func readReviewRepoItem(
	t *testing.T,
	pool *pgxpool.Pool,
	itemID string,
) reviewRepoItemRecord {
	t.Helper()

	var record reviewRepoItemRecord

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			ordinal,
			difficulty,
			status,
			question_message_id::text,
			answer_message_id::text,
			feedback_message_id::text,
			question_snapshot,
			standard_answer,
			COALESCE(grading_rules::text, ''),
			evaluation_result,
			evaluation_confidence,
			evaluation_reason,
			self_assessment,
			version
		FROM review_items
		WHERE id = $1::uuid
		`,
		itemID,
	).Scan(
		&record.ordinal,
		&record.difficulty,
		&record.status,
		&record.questionMessageID,
		&record.answerMessageID,
		&record.feedbackMessageID,
		&record.questionSnapshot,
		&record.standardAnswer,
		&record.gradingRules,
		&record.evaluationResult,
		&record.evaluationConfidence,
		&record.evaluationReason,
		&record.selfAssessment,
		&record.version,
	)
	if err != nil {
		t.Fatalf("读取复习题目失败：%v", err)
	}

	return record
}

// reviewRepoRunRecord 是直接从数据库读出的运行行。
type reviewRepoRunRecord struct {
	mode string

	memorySearchMode string

	status string

	errorCode *string

	errorMessage *string

	startedAt *time.Time

	finishedAt *time.Time

	userMessageID *string

	assistantMessageID *string

	retryOfRunID *string

	reviewSessionID *string

	reviewItemID *string
}

// readReviewRepoRun 读取一条复习运行。
func readReviewRepoRun(
	t *testing.T,
	pool *pgxpool.Pool,
	runID string,
) reviewRepoRunRecord {
	t.Helper()

	var record reviewRepoRunRecord

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			mode,
			memory_search_mode,
			status,
			error_code,
			error_message,
			started_at,
			finished_at,
			user_message_id::text,
			assistant_message_id::text,
			retry_of_run_id::text,
			review_session_id::text,
			review_item_id::text
		FROM agent_runs
		WHERE id = $1::uuid
		`,
		runID,
	).Scan(
		&record.mode,
		&record.memorySearchMode,
		&record.status,
		&record.errorCode,
		&record.errorMessage,
		&record.startedAt,
		&record.finishedAt,
		&record.userMessageID,
		&record.assistantMessageID,
		&record.retryOfRunID,
		&record.reviewSessionID,
		&record.reviewItemID,
	)
	if err != nil {
		t.Fatalf("读取复习运行失败：%v", err)
	}

	return record
}

// reviewRepoMessageRecord 是直接从数据库读出的消息行。
type reviewRepoMessageRecord struct {
	sequenceNumber int64

	role string

	content string

	status string
}

// readReviewRepoMessage 读取一条会话消息。
func readReviewRepoMessage(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
) reviewRepoMessageRecord {
	t.Helper()

	var record reviewRepoMessageRecord

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT sequence_number, role, content, status
		FROM messages
		WHERE id = $1::uuid
		`,
		messageID,
	).Scan(
		&record.sequenceNumber,
		&record.role,
		&record.content,
		&record.status,
	)
	if err != nil {
		t.Fatalf("读取会话消息失败：%v", err)
	}

	return record
}

// countReviewRepoRows 执行计数查询。
func countReviewRepoRows(
	t *testing.T,
	pool *pgxpool.Pool,
	query string,
	args ...any,
) int64 {
	t.Helper()

	var count int64

	if err := pool.QueryRow(
		context.Background(),
		query,
		args...,
	).Scan(&count); err != nil {
		t.Fatalf("统计失败：%v", err)
	}

	return count
}

// countReviewRepoSessionRows 统计一个用户或一场复习上的行数。
func countReviewRepoSessionRows(
	t *testing.T,
	pool *pgxpool.Pool,
	table string,
	column string,
	value string,
) int64 {
	t.Helper()

	return countReviewRepoRows(
		t,
		pool,
		"SELECT COUNT(*) FROM "+table+" WHERE "+column+" = $1::uuid",
		value,
	)
}

// evaluateReviewRepoItem 领取当前题的运行并写入评价结果。
func evaluateReviewRepoItem(
	t *testing.T,
	fixture reviewRepoFixture,
	state *ReviewSessionState,
	evaluation ReviewEvaluation,
	now time.Time,
) *ReviewSessionState {
	t.Helper()

	ctx := context.Background()

	if state.ActiveRun == nil {
		t.Fatalf("评价前没有活跃运行")
	}
	if evaluation.CompletedAt.IsZero() {
		evaluation.CompletedAt = now
	}

	runID := state.ActiveRun.ID

	if _, err := fixture.repository.StartRun(
		ctx,
		StartReviewRunInput{
			UserID:    fixture.userID,
			RunID:     runID,
			StartedAt: now,
		},
	); err != nil {
		t.Fatalf("领取评价运行失败：%v", err)
	}

	evaluated, err := fixture.repository.SaveEvaluation(
		ctx,
		SaveEvaluationInput{
			UserID:     fixture.userID,
			RunID:      runID,
			Evaluation: evaluation,
		},
	)
	if err != nil {
		t.Fatalf("评价落库失败：%v", err)
	}

	return evaluated
}

// reviewRepoConfidence 返回一个置信度指针。
func reviewRepoConfidence(value float64) *float64 {
	return &value
}

// requireReviewRepoNoHidden 断言公开消息里没有隐藏片段的任何残留。
//
// 标准答案、评分规则和内部评价理由只允许出现在仓储的内部读取结果里，任何
// 一条学生可见的消息带上它们都是泄漏。
func requireReviewRepoNoHidden(
	t *testing.T,
	state *ReviewSessionState,
	fragments ...string,
) {
	t.Helper()

	for _, message := range state.Messages {
		for _, fragment := range fragments {
			if strings.Contains(message.Content, fragment) {
				t.Fatalf(
					"公开消息泄漏了隐藏片段 %q：%q",
					fragment,
					message.Content,
				)
			}
		}
	}
}

// requireReviewRepoFloat 比较可空浮点字段。
func requireReviewRepoFloat(
	t *testing.T,
	value *float64,
	expected float64,
) {
	t.Helper()

	if value == nil {
		t.Fatalf("预期置信度 %v，实际为空", expected)
	}
	if *value != expected {
		t.Fatalf("预期置信度 %v，实际为 %v", expected, *value)
	}
}

// requireReviewRepoString 比较可空字符串字段。
func requireReviewRepoString(
	t *testing.T,
	value *string,
	expected string,
) {
	t.Helper()

	if value == nil {
		t.Fatalf("预期字符串 %q，实际为空", expected)
	}
	if *value != expected {
		t.Fatalf("预期字符串 %q，实际为 %q", expected, *value)
	}
}

// requireReviewRepoContains 断言可空字符串字段包含片段。
func requireReviewRepoContains(
	t *testing.T,
	value *string,
	fragment string,
) {
	t.Helper()

	if value == nil {
		t.Fatalf("预期字段包含 %q，实际为空", fragment)
	}
	if !strings.Contains(*value, fragment) {
		t.Fatalf("预期字段包含 %q，实际为 %q", fragment, *value)
	}
}

// requireReviewRepoState 断言仓储返回状态里的会话与当前题状态。
func requireReviewRepoState(
	t *testing.T,
	state *ReviewSessionState,
	sessionStatus string,
	itemStatus string,
) {
	t.Helper()

	if state.Session.Status != sessionStatus {
		t.Fatalf(
			"预期会话状态 %q，实际为 %q",
			sessionStatus,
			state.Session.Status,
		)
	}
	if state.CurrentItem == nil {
		t.Fatalf("预期存在当前题")
	}
	if state.CurrentItem.Status != itemStatus {
		t.Fatalf(
			"预期当前题状态 %q，实际为 %q",
			itemStatus,
			state.CurrentItem.Status,
		)
	}
}

// TestReviewSessionRepository_Start_CreatesFirstQuestion 验证开始复习的第一步。
//
// 一次开始要落地四样东西：独立的复习会话、第一道题占位、题目消息占位和出题
// 运行；题目正文与隐藏答案都还没有，学生看到的是"正在出题"。
func TestReviewSessionRepository_Start_CreatesFirstQuestion(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	state := startReviewRepoSession(t, fixture, "rsr-start-1", now)

	if state.Session.Status != model.ReviewSessionStatusPending {
		t.Fatalf("预期会话状态 pending，实际为 %q", state.Session.Status)
	}
	if state.Session.StartStage != model.ReviewPlanStageInitialMastery {
		t.Fatalf("预期开始阶段 S1，实际为 %d", state.Session.StartStage)
	}
	if state.Session.ItemCount != 0 {
		t.Fatalf("出题前题数应为 0，实际为 %d", state.Session.ItemCount)
	}
	if state.CurrentItem == nil || state.CurrentItem.Ordinal != 1 {
		t.Fatalf("预期第一道题占位")
	}
	if state.CurrentItem.Status != model.ReviewItemStatusPendingGeneration {
		t.Fatalf("预期第一道题待生成，实际为 %q", state.CurrentItem.Status)
	}
	if state.CurrentItem.Difficulty != model.ReviewItemDifficultyMedium {
		t.Fatalf("首题难度应为中等，实际为 %q", state.CurrentItem.Difficulty)
	}

	record := readReviewRepoSession(t, pool, state.Session.ID)

	if record.conversationType != "review" {
		t.Fatalf("预期复习会话类型 review，实际为 %q", record.conversationType)
	}
	if record.conversationID != state.Session.ConversationID {
		t.Fatalf("会话指向的复习会话不一致")
	}

	item := readReviewRepoItem(t, pool, state.CurrentItem.ID)

	if item.standardAnswer != nil || item.questionSnapshot != nil {
		t.Fatalf("出题前不应有题目正文或标准答案")
	}
	if item.questionMessageID == nil {
		t.Fatalf("题目必须挂一条占位消息")
	}

	message := readReviewRepoMessage(t, pool, *item.questionMessageID)

	if message.role != model.MessageRoleAssistant ||
		message.status != model.MessageStatusPending ||
		message.content != "" {
		t.Fatalf(
			"预期待完成的助手消息占位，实际为 %q/%q/%q",
			message.role,
			message.status,
			message.content,
		)
	}

	if state.ActiveRun == nil {
		t.Fatalf("开始复习必须创建出题运行")
	}
	if state.ActiveRun.Mode != model.AgentRunModeReviewGenerate {
		t.Fatalf("预期出题运行，实际为 %q", state.ActiveRun.Mode)
	}
	if state.ActiveRun.Status != model.AgentRunStatusPending {
		t.Fatalf("预期待执行的出题运行，实际为 %q", state.ActiveRun.Status)
	}
	if state.ActiveRun.MemorySearchMode != model.AgentRunMemorySearchModeOff {
		t.Fatalf("复习运行不许检索记忆，实际为 %q", state.ActiveRun.MemorySearchMode)
	}

	run := readReviewRepoRun(t, pool, state.ActiveRun.ID)

	if run.userMessageID != nil || run.assistantMessageID != nil {
		t.Fatalf("复习运行不得复用主线消息外键")
	}
	requireReviewRepoString(t, run.reviewSessionID, state.Session.ID)
	requireReviewRepoString(t, run.reviewItemID, state.CurrentItem.ID)

	if len(state.Messages) != 1 {
		t.Fatalf("开始复习只应有一条占位消息，实际为 %d 条", len(state.Messages))
	}

	// 重复点击必须落到同一场复习：不新建会话、不重复出题。
	repeat := startReviewRepoSession(t, fixture, "rsr-start-1-repeat", now)

	if repeat.Session.ID != state.Session.ID {
		t.Fatalf(
			"重复开始不应创建新会话：%q != %q",
			repeat.Session.ID,
			state.Session.ID,
		)
	}
	if repeat.CurrentItem == nil || repeat.CurrentItem.ID != state.CurrentItem.ID {
		t.Fatalf("重复开始不应创建新题目")
	}

	requireReviewRepoCount(t, pool, fixture.userID, state.Session.ID, 1, 1, 1, 1)
}

// TestReviewSessionRepository_Start_RequiresDueOrEarly 验证开始复习的前置条件。
func TestReviewSessionRepository_Start_RequiresDueOrEarly(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()

	snoozedUntil := now.Add(12 * time.Hour)
	expiredSnooze := now.Add(-time.Minute)

	// 数据库要求 snoozed_until 不早于 created_at，因此"延后已经结束"的计划
	// 必须建在过去，用创建时间表达这条时间线。
	snoozedPlanRow := func() reviewPlanRow {
		row := reviewRepoDuePlanRow(now)
		row.snoozedUntil = expiredSnooze
		row.createdAt = now.Add(-2 * time.Hour)
		row.updatedAt = now.Add(-2 * time.Hour)

		return row
	}

	tests := []struct {
		name string

		row reviewPlanRow

		allowEarly bool

		expected error
	}{
		{
			name:     "未到期且没有声明提前复习",
			row:      reviewPlanSchemaRow(now),
			expected: ErrReviewSessionPlanNotDue,
		},
		{
			name:       "未到期但学生主动提前复习",
			row:        reviewPlanSchemaRow(now),
			allowEarly: true,
		},
		{
			name: "到期但提醒仍在延后中",
			row: func() reviewPlanRow {
				row := reviewRepoDuePlanRow(now)
				row.snoozedUntil = snoozedUntil
				return row
			}(),
			expected: ErrReviewSessionPlanNotDue,
		},
		{
			name: "延后已经结束",
			row:  snoozedPlanRow(),
		},
		{
			name: "已暂停的计划",
			row: func() reviewPlanRow {
				row := reviewRepoDuePlanRow(now)
				row.status = model.ReviewPlanStatusPaused
				return row
			}(),
			allowEarly: true,
			expected:   ErrReviewSessionPlanNotStartable,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := createReviewRepoFixture(t, pool, now, test.row)

			_, err := fixture.repository.Start(
				context.Background(),
				StartReviewSessionInput{
					UserID:     fixture.userID,
					PlanID:     fixture.planID,
					RequestID:  "rsr-start-gate",
					Now:        now,
					AllowEarly: test.allowEarly,
				},
			)
			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}

			if test.expected != nil {
				if count := countReviewRepoSessionRows(
					t,
					pool,
					"review_sessions",
					"user_id",
					fixture.userID,
				); count != 0 {
					t.Fatalf("开始失败时不应写入会话，实际 %d 条", count)
				}
			}
		})
	}
}

// TestReviewSessionRepository_Start_RejectsInvalidInput 验证开始复习的参数校验。
func TestReviewSessionRepository_Start_RejectsInvalidInput(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

	tests := []struct {
		name string

		input StartReviewSessionInput

		expected error
	}{
		{
			name: "缺少复习计划编号",
			input: StartReviewSessionInput{
				UserID:    fixture.userID,
				RequestID: "rsr-start-invalid-1",
				Now:       now,
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "缺少运行请求编号",
			input: StartReviewSessionInput{
				UserID: fixture.userID,
				PlanID: fixture.planID,
				Now:    now,
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "缺少参考时间",
			input: StartReviewSessionInput{
				UserID:    fixture.userID,
				PlanID:    fixture.planID,
				RequestID: "rsr-start-invalid-2",
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "请求编号超长",
			input: StartReviewSessionInput{
				UserID:    fixture.userID,
				PlanID:    fixture.planID,
				RequestID: strings.Repeat("r", reviewRequestIDMaxLength+1),
				Now:       now,
			},
			expected: ErrReviewSessionInvalidInput,
		},
		{
			name: "别人的计划按不存在处理",
			input: StartReviewSessionInput{
				UserID:    fixture.userID,
				PlanID:    reviewRepoForeignUUID,
				RequestID: "rsr-start-invalid-3",
				Now:       now,
			},
			expected: ErrReviewPlanNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := fixture.repository.Start(context.Background(), test.input)
			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
		})
	}
}

// TestReviewSessionRepository_Start_RejectsSecondOpenSession 验证唯一占用位置。
//
// 一位学生在同一时刻只能有一场未结束的复习：另一份计划上的开始请求返回冲突，
// 已经开始的复习不受影响，也不会被新请求覆盖。
func TestReviewSessionRepository_Start_RejectsSecondOpenSession(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	other := createReviewRepoSecondPlan(
		t,
		pool,
		fixture,
		now,
		reviewRepoDuePlanRow(now),
	)

	state := startReviewRepoSession(t, fixture, "rsr-start-open-1", now)

	_, err := other.repository.Start(
		context.Background(),
		StartReviewSessionInput{
			UserID:     other.userID,
			PlanID:     other.planID,
			RequestID:  "rsr-start-open-2",
			Now:        now,
			AllowEarly: true,
		},
	)
	if !errors.Is(err, ErrReviewSessionConflict) {
		t.Fatalf("预期冲突 %v，实际为 %v", ErrReviewSessionConflict, err)
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"review_sessions",
		"user_id",
		fixture.userID,
	); count != 1 {
		t.Fatalf("预期只保留一场复习，实际 %d 场", count)
	}

	active, err := fixture.repository.GetActive(context.Background(), fixture.userID)
	if err != nil {
		t.Fatalf("读取活动复习失败：%v", err)
	}
	if active == nil || active.Session.ID != state.Session.ID {
		t.Fatalf("活动复习必须是已经开始的这一场")
	}
}

// TestReviewSessionRepository_Start_ConcurrentCreatesSingleSession 验证并发开始。
//
// 同一份计划的并发开始都必须落到同一场复习；不同计划的并发开始只能成功一场，
// 其余返回冲突。两种情况下数据库里都只有一场未结束的复习。
func TestReviewSessionRepository_Start_ConcurrentCreatesSingleSession(t *testing.T) {
	t.Run("同一份计划", func(t *testing.T) {
		pool := setupTestDB(t)
		now := time.Now().UTC()
		fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))

		const concurrency = 4

		states := make([]*ReviewSessionState, concurrency)
		errs := make([]error, concurrency)

		var wait sync.WaitGroup

		for index := 0; index < concurrency; index++ {
			wait.Add(1)

			go func(index int) {
				defer wait.Done()

				states[index], errs[index] = fixture.repository.Start(
					context.Background(),
					StartReviewSessionInput{
						UserID:     fixture.userID,
						PlanID:     fixture.planID,
						RequestID:  reviewRepoRequestID("concurrent", index),
						Now:        now,
						AllowEarly: true,
					},
				)
			}(index)
		}

		wait.Wait()

		sessionID := ""

		for index := 0; index < concurrency; index++ {
			if errs[index] != nil {
				t.Fatalf("第 %d 次开始失败：%v", index, errs[index])
			}
			if states[index] == nil {
				t.Fatalf("第 %d 次开始没有返回状态", index)
			}
			if sessionID == "" {
				sessionID = states[index].Session.ID

				continue
			}
			if states[index].Session.ID != sessionID {
				t.Fatalf(
					"并发开始落到了不同会话：%q != %q",
					states[index].Session.ID,
					sessionID,
				)
			}
		}

		requireReviewRepoCount(t, pool, fixture.userID, sessionID, 1, 1, 1, 1)
	})

	t.Run("两份计划", func(t *testing.T) {
		pool := setupTestDB(t)
		now := time.Now().UTC()
		fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
		other := createReviewRepoSecondPlan(
			t,
			pool,
			fixture,
			now,
			reviewRepoDuePlanRow(now),
		)

		const concurrency = 4

		planIDs := make([]string, concurrency)

		for index := 0; index < concurrency; index++ {
			if index%2 == 0 {
				planIDs[index] = fixture.planID

				continue
			}

			planIDs[index] = other.planID
		}

		successes := make([]bool, concurrency)
		errs := make([]error, concurrency)

		var wait sync.WaitGroup

		for index := 0; index < concurrency; index++ {
			wait.Add(1)

			go func(index int) {
				defer wait.Done()

				_, err := fixture.repository.Start(
					context.Background(),
					StartReviewSessionInput{
						UserID:     fixture.userID,
						PlanID:     planIDs[index],
						RequestID:  reviewRepoRequestID("both", index),
						Now:        now,
						AllowEarly: true,
					},
				)

				errs[index] = err
				successes[index] = err == nil
			}(index)
		}

		wait.Wait()

		successCount := 0

		for index := 0; index < concurrency; index++ {
			if successes[index] {
				successCount++

				continue
			}
			if !errors.Is(errs[index], ErrReviewSessionConflict) {
				t.Fatalf(
					"第 %d 次开始应为冲突，实际为 %v",
					index,
					errs[index],
				)
			}
		}

		if successCount == 0 {
			t.Fatalf("并发开始至少要成功一场")
		}

		if count := countReviewRepoSessionRows(
			t,
			pool,
			"review_sessions",
			"user_id",
			fixture.userID,
		); count != 1 {
			t.Fatalf("预期只创建一场复习，实际 %d 场", count)
		}
	})
}

// reviewRepoRequestID 拼出一个合法的运行请求编号。
func reviewRepoRequestID(prefix string, index int) string {
	return fmt.Sprintf("%s-request-%d", prefix, index)
}

// reviewRepoForeignUUID 是一个不存在于测试库里的合法 UUID。
const reviewRepoForeignUUID = "00000000-0000-4000-8000-000000000000"

// requireReviewRepoCount 断言一场复习上的会话、题目、消息与运行数量。
func requireReviewRepoCount(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
	sessionID string,
	sessionCount int64,
	itemCount int64,
	messageCount int64,
	runCount int64,
) {
	t.Helper()

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"review_sessions",
		"user_id",
		userID,
	); count != sessionCount {
		t.Fatalf("预期复习会话 %d 条，实际 %d 条", sessionCount, count)
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"review_items",
		"review_session_id",
		sessionID,
	); count != itemCount {
		t.Fatalf("预期题目 %d 条，实际 %d 条", itemCount, count)
	}

	if count := countReviewRepoSessionRows(
		t,
		pool,
		"agent_runs",
		"review_session_id",
		sessionID,
	); count != runCount {
		t.Fatalf("预期复习运行 %d 条，实际 %d 条", runCount, count)
	}

	if count := countReviewRepoRows(
		t,
		pool,
		`
		SELECT COUNT(*)
		FROM messages AS message
		INNER JOIN review_sessions AS session
			ON session.conversation_id = message.conversation_id
		WHERE session.id = $1::uuid
		`,
		sessionID,
	); count != messageCount {
		t.Fatalf("预期复习消息 %d 条，实际 %d 条", messageCount, count)
	}
}

// TestReviewSessionRepository_RecoverStaleRunsBoundaryAndConcurrency 验证回收边界与并发。
//
// 两个必须成立的边界：
//   - 正常运行不误伤：活跃运行的更新时间晚于截止时间时，一次扫描都不该动它，
//     否则学生正常的复习会在进行中被判失败；
//   - 并发清理不重复：多个实例同时扫描同一批超时运行，靠 FOR UPDATE SKIP LOCKED
//     保证每个运行恰好被回收一次，会话版本只推进一格。
func TestReviewSessionRepository_RecoverStaleRunsBoundaryAndConcurrency(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	ctx := context.Background()

	// 正常运行：刚刚创建的运行更新时间在截止时间之后。
	freshFixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	freshState := startReviewRepoSession(t, freshFixture, "rsr-boundary-fresh", now)
	freshRunID := freshState.ActiveRun.ID

	count, err := freshFixture.repository.RecoverStaleRuns(
		ctx,
		RecoverStaleReviewRunsInput{
			Cutoff:      now.Add(-time.Minute),
			RecoveredAt: now,
			Limit:       10,
		},
	)
	if err != nil {
		t.Fatalf("扫描正常运行失败：%v", err)
	}
	if count != 0 {
		t.Fatalf("还没到期的运行不应被回收，实际 %d 个", count)
	}

	freshRun := readReviewRepoRun(t, pool, freshRunID)

	if freshRun.status != model.AgentRunStatusPending || freshRun.finishedAt != nil {
		t.Fatalf(
			"正常运行被误伤：状态=%q 结束时间=%v",
			freshRun.status,
			freshRun.finishedAt,
		)
	}
	if session := readReviewRepoSession(t, pool, freshState.Session.ID); session.status == model.ReviewSessionStatusRetryableFailed {
		t.Fatal("正常运行所在会话不应变成可重试失败")
	}

	// 同一个运行一旦落到截止时间之前就应被回收，证明前一条断言不是恒真。
	backdateReviewRepoRun(t, pool, freshRunID, now.Add(-2*time.Minute))

	count, err = freshFixture.repository.RecoverStaleRuns(
		ctx,
		RecoverStaleReviewRunsInput{
			Cutoff:      now.Add(-time.Minute),
			RecoveredAt: now,
			Limit:       10,
		},
	)
	if err != nil {
		t.Fatalf("回收超时运行失败：%v", err)
	}
	if count != 1 {
		t.Fatalf("超过截止时间的运行应被回收，实际 %d 个", count)
	}

	// 并发清理：两个实例同时扫描两个超时运行。
	//
	// 一位学生同时只能有一场进行中的复习，所以两个超时运行必须来自两个学生。
	firstFixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	secondFixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	firstState := startReviewRepoSession(t, firstFixture, "rsr-concurrent-1", now)
	secondState := startReviewRepoSession(t, secondFixture, "rsr-concurrent-2", now)

	if firstState.Session.ID == secondState.Session.ID {
		t.Fatal("并发用例需要两场不同的复习")
	}

	backdateReviewRepoRun(t, pool, firstState.ActiveRun.ID, now.Add(-2*time.Minute))
	backdateReviewRepoRun(t, pool, secondState.ActiveRun.ID, now.Add(-2*time.Minute))

	versionsBefore := []int{
		readReviewRepoSession(t, pool, firstState.Session.ID).version,
		readReviewRepoSession(t, pool, secondState.Session.ID).version,
	}

	recovered := make([]int64, 2)
	scanErrors := make([]error, 2)

	var waitGroup sync.WaitGroup

	for index := range recovered {
		waitGroup.Add(1)

		go func(slot int) {
			defer waitGroup.Done()

			recovered[slot], scanErrors[slot] = secondFixture.repository.RecoverStaleRuns(
				ctx,
				RecoverStaleReviewRunsInput{
					Cutoff:      now.Add(-time.Minute),
					RecoveredAt: now,
					Limit:       10,
				},
			)
		}(index)
	}

	waitGroup.Wait()

	for _, scanErr := range scanErrors {
		if scanErr != nil {
			t.Fatalf("并发回收失败：%v", scanErr)
		}
	}
	if total := recovered[0] + recovered[1]; total != 2 {
		t.Fatalf("并发回收应恰好回收两个运行一次，实际 %+v", recovered)
	}

	for index, sessionID := range []string{
		firstState.Session.ID,
		secondState.Session.ID,
	} {
		session := readReviewRepoSession(t, pool, sessionID)

		if session.status != model.ReviewSessionStatusRetryableFailed {
			t.Fatalf("并发回收后会话应可重试，实际 %q", session.status)
		}
		if session.version != versionsBefore[index]+1 {
			t.Fatalf(
				"并发回收重复推进了会话版本：%d → %d",
				versionsBefore[index],
				session.version,
			)
		}
	}
}

// backdateReviewRepoRun 把运行的三个时间戳一起回填到指定时刻。
//
// 数据库约束要求 updated_at 不早于 created_at，所以 created_at、started_at 和
// updated_at 必须同时回填，不能只改 updated_at。
func backdateReviewRepoRun(
	t *testing.T,
	pool *pgxpool.Pool,
	runID string,
	at time.Time,
) {
	t.Helper()

	if _, err := pool.Exec(
		context.Background(),
		`
		UPDATE agent_runs
		SET
			created_at = $2::timestamptz,
			started_at = CASE
				WHEN started_at IS NULL THEN NULL
				ELSE $2::timestamptz
			END,
			updated_at = $2::timestamptz
		WHERE id = $1::uuid
		`,
		runID,
		at,
	); err != nil {
		t.Fatalf("回填运行更新时间失败：%v", err)
	}
}
