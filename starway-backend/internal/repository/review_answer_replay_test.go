package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestReviewAnswerExactReplayDoesNotCreateAnotherAnswer(t *testing.T) {
	pool := setupTestDB(t)
	now := time.Now().UTC()
	fixture := createReviewRepoFixture(t, pool, now, reviewRepoDuePlanRow(now))
	state := startReviewRepoSession(t, fixture, "qa-answer-replay-start", now)
	state = generateReviewRepoQuestion(t, fixture, state, reviewRepoQuestion,
		reviewRepoStandardAnswer, reviewRepoGradingRules, model.ReviewItemDifficultyMedium, now)
	input := SubmitReviewAnswerInput{UserID: fixture.userID, SessionID: state.Session.ID,
		ItemID: state.CurrentItem.ID, Answer: "固定正式答案", RequestID: "qa-answer-replay-evaluation", SubmittedAt: now}
	wrong := input
	wrong.ItemID = "77777777-7777-7777-7777-777777777777"
	if _, err := fixture.repository.SubmitAnswer(context.Background(), wrong); !errors.Is(err, ErrReviewSessionAnswerConflict) {
		t.Fatalf("路径题目与当前题不符必须在写入前拒绝：%v", err)
	}
	first, err := fixture.repository.SubmitAnswer(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := fixture.repository.SubmitAnswer(context.Background(), input)
	if err != nil {
		t.Fatalf("同号同事实必须读回既有作答，不应报冲突：%v", err)
	}
	if replay.Session.Version != first.Session.Version || len(replay.Messages) != len(first.Messages) ||
		replay.ActiveRun == nil || replay.ActiveRun.ID != first.ActiveRun.ID {
		t.Fatal("重放不得新增消息、运行或推进版本")
	}
	changed := input
	changed.Answer = "同号不同答案"
	if _, err := fixture.repository.SubmitAnswer(context.Background(), changed); !errors.Is(err, ErrReviewSessionAnswerConflict) {
		t.Fatalf("同号异事实应冲突：%v", err)
	}
	changed = input
	changed.RequestID = "qa-answer-replay-new-id"
	if _, err := fixture.repository.SubmitAnswer(context.Background(), changed); !errors.Is(err, ErrReviewSessionAnswerConflict) {
		t.Fatalf("新编号仍不得重复正式作答：%v", err)
	}
	wrong = input
	wrong.ItemID = "77777777-7777-7777-7777-777777777777"
	if _, err := fixture.repository.SubmitAnswer(context.Background(), wrong); !errors.Is(err, ErrReviewSessionAnswerConflict) {
		t.Fatalf("重放也必须绑定原题：%v", err)
	}
	completed := evaluateReviewRepoItem(t, fixture, first, ReviewEvaluation{
		ItemStatus: model.ReviewItemStatusCompleted, Result: model.ReviewSessionResultPassed,
		Confidence: reviewRepoConfidence(0.9), Reason: "合成核查", Feedback: "正确",
		Completion: &ReviewSessionCompletion{Result: model.ReviewSessionResultPassed,
			ResultSource: model.ReviewSessionResultSourceModel, Confidence: reviewRepoConfidence(0.9), FinishedAt: now},
	}, now)
	replayedFinal, err := fixture.repository.SubmitAnswer(context.Background(), input)
	if err != nil || replayedFinal.Session.Version != completed.Session.Version || replayedFinal.ActiveRun != nil {
		t.Fatalf("完成后重放只读回终态，不重开评价：%v", err)
	}
}
