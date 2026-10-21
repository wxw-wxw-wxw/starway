package repository

import (
	"context" // 在摘要仓储集成测试中执行数据库操作。
	"errors"  // 检查摘要乐观锁和范围冲突。
	"fmt"     // 为并发测试构造彼此不同的摘要正文。
	"sync"    // 并发验证同一摘要版本只能被一个任务更新。
	"testing" // 定义摘要仓储集成测试。
	"time"    // 实现缓存替身的 TTL 参数。

	"github.com/jackc/pgx/v5/pgxpool" // 复用 PostgreSQL 测试连接池。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 记录摘要写入触发的缓存失效。
	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用消息、运行和摘要作用域常量。
)

func TestContextSummaryRepository_ReadWriteAndIdempotency(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 5)
	cacheSpy := &contextSummaryRepositoryCacheSpy{err: errors.New("Redis unavailable")}
	repo := NewContextSummaryRepository(pool, cacheSpy)
	ctx := context.Background()
	scope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: fixture.conversationID,
	}

	if _, err := repo.GetOverview(ctx, scope); !errors.Is(err, ErrContextSummaryNotFound) {
		t.Fatalf("空作用域读取总览应返回未找到，实际为：%v", err)
	}

	vector := make([]float32, contextSummaryEmbeddingDimensions)
	vector[0] = 0.25
	embeddingModel := "text-embedding-v4"
	embeddingVersion := "1"
	input := ContextSummaryWriteInput{
		Scope:                   scope,
		StartPosition:           1,
		EndPosition:             5,
		Content:                 "主线总览摘要",
		SourceTokenCount:        400,
		SummaryTokenCount:       50,
		Embedding:               vector,
		EmbeddingModel:          &embeddingModel,
		EmbeddingVersion:        &embeddingVersion,
		ExpectedVersion:         0,
		ExpectedCoverageVersion: 0,
	}
	snapshot, err := repo.loadContextSummarySourceSnapshot(ctx, input.Scope)
	if err != nil {
		t.Fatalf("读取初始摘要来源版本失败：%v", err)
	}
	input.CoverageVersion = contextSummaryMaxCoverageVersion(snapshot.Sources)
	created, err := repo.SaveOverview(ctx, input)
	if err != nil {
		t.Fatalf("创建总览失败：%v", err)
	}
	if len(cacheSpy.scopes) != 1 ||
		cacheSpy.scopes[0].Kind != cache.ContextCacheKindMainOverview ||
		cacheSpy.scopes[0].UserID != fixture.userID ||
		cacheSpy.scopes[0].ConversationID != fixture.conversationID {
		t.Fatalf("摘要数据库写入成功后应尽力失效对应总览缓存：%+v", cacheSpy.scopes)
	}
	if len(cacheSpy.sets) != 1 {
		t.Fatalf("总览摘要提交后应刷新缓存，实际写入次数：%d", len(cacheSpy.sets))
	}
	cacheSet := cacheSpy.sets[0]
	cacheValue, ok := cacheSet.value.(cache.OverviewContextCache)
	if !ok || cacheSet.key.Scope.Kind != cache.ContextCacheKindMainOverview ||
		cacheSet.key.DataVersion != int64(created.Version) ||
		cacheValue.Content != input.Content || cacheValue.CoverageVersion != created.CoverageVersion {
		t.Fatalf("总览缓存应使用提交版本和不含向量的专用 DTO：%+v", cacheSet)
	}
	if created.Version != 1 || created.CoverageVersion != input.CoverageVersion {
		t.Fatalf("新总览版本不正确：version=%d coverage=%d", created.Version, created.CoverageVersion)
	}
	if len(created.Embedding) != contextSummaryEmbeddingDimensions || created.Embedding[0] != 0.25 {
		t.Fatal("摘要向量未正确写入或读取")
	}
	duplicate, err := repo.SaveOverview(ctx, input)
	if err != nil {
		t.Fatalf("重复任务未幂等返回：%v", err)
	}
	if duplicate.ID != created.ID || duplicate.Version != created.Version {
		t.Fatal("重复写入创建了新总览或增加了版本")
	}
	loaded, err := repo.GetOverview(ctx, scope)
	if err != nil {
		t.Fatalf("读取总览失败：%v", err)
	}
	if loaded.ID != created.ID || loaded.Content != input.Content {
		t.Fatal("读取到的总览不是刚刚保存的记录")
	}

	segmentInput := ContextSummaryWriteInput{
		Scope:                   scope,
		StartPosition:           1,
		EndPosition:             5,
		Content:                 "第一段摘要",
		SourceTokenCount:        2_000,
		SummaryTokenCount:       300,
		CoverageVersion:         input.CoverageVersion,
		ExpectedVersion:         0,
		ExpectedCoverageVersion: 0,
	}
	segment, err := repo.SaveSegment(ctx, segmentInput)
	if err != nil {
		t.Fatalf("创建分段摘要失败：%v", err)
	}
	if _, err := repo.SaveSegment(ctx, segmentInput); err != nil {
		t.Fatalf("重复分段任务未幂等返回：%v", err)
	}
	updatedInput := segmentInput
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 5)
	snapshot, err = repo.loadContextSummarySourceSnapshot(ctx, scope)
	if err != nil {
		t.Fatalf("读取扩展分段的来源版本失败：%v", err)
	}
	updatedInput.EndPosition = 10
	updatedInput.Content = "扩展后的第一段摘要"
	updatedInput.SourceTokenCount = 4_000
	updatedInput.SummaryTokenCount = 350
	updatedInput.CoverageVersion = contextSummaryMaxCoverageVersion(snapshot.Sources)
	updatedInput.ExpectedVersion = segment.Version
	updatedInput.ExpectedCoverageVersion = segment.CoverageVersion
	updated, err := repo.SaveSegment(ctx, updatedInput)
	if err != nil {
		t.Fatalf("更新开放分段失败：%v", err)
	}
	if updated.Version != 2 || updated.EndPosition != 10 {
		t.Fatalf("开放分段没有使用乐观锁扩展：version=%d end=%d", updated.Version, updated.EndPosition)
	}

	segments, err := repo.ListSegments(ctx, scope, 6, 10)
	if err != nil {
		t.Fatalf("按范围读取分段失败：%v", err)
	}
	if len(segments) != 1 || segments[0].ID != segment.ID {
		t.Fatalf("范围读取未返回相交分段：%+v", segments)
	}

	staleInput := input
	staleInput.Content = "迟到旧任务"
	staleInput.CoverageVersion = input.CoverageVersion - 1
	staleInput.ExpectedVersion = created.Version
	staleInput.ExpectedCoverageVersion = created.CoverageVersion
	if _, err := repo.SaveOverview(ctx, staleInput); !errors.Is(err, ErrContextSummaryConflict) {
		t.Fatalf("旧覆盖任务应冲突，实际为：%v", err)
	}
	if _, err := repo.SaveSegment(ctx, ContextSummaryWriteInput{
		Scope: scope, StartPosition: 4, EndPosition: 5,
		Content: "重叠分段", CoverageVersion: input.CoverageVersion,
	}); !errors.Is(err, ErrContextSummaryConflict) {
		t.Fatalf("重叠分段应冲突，实际为：%v", err)
	}
	overLimitFixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, overLimitFixture.conversationID, 11)
	overLimitScope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: overLimitFixture.conversationID,
	}
	overLimitSnapshot, err := repo.loadContextSummarySourceSnapshot(ctx, overLimitScope)
	if err != nil {
		t.Fatalf("读取超限分段来源失败：%v", err)
	}
	if _, err := repo.SaveSegment(ctx, ContextSummaryWriteInput{
		Scope: overLimitScope, StartPosition: 1, EndPosition: 11,
		Content: "超过十个成功问答的分段", CoverageVersion: contextSummaryMaxCoverageVersion(overLimitSnapshot.Sources),
	}); !errors.Is(err, ErrContextSummarySegmentLimit) {
		t.Fatalf("超过十个成功问答的分段应被拒绝，实际为：%v", err)
	}
}

type contextSummaryRepositoryCacheSpy struct {
	scopes []cache.ContextCacheScope
	sets   []contextSummaryCacheSetCall

	err error
}

type contextSummaryCacheSetCall struct {
	key   cache.ContextCacheKey
	value any
	ttl   time.Duration
}

func (*contextSummaryRepositoryCacheSpy) Get(
	context.Context,
	cache.ContextCacheKey,
	any,
) error {
	return cache.ErrContextCacheMiss
}

func (s *contextSummaryRepositoryCacheSpy) Set(
	_ context.Context,
	key cache.ContextCacheKey,
	value any,
	ttl time.Duration,
) error {
	s.sets = append(s.sets, contextSummaryCacheSetCall{key: key, value: value, ttl: ttl})
	return nil
}

func (s *contextSummaryRepositoryCacheSpy) InvalidateScope(
	_ context.Context,
	scope cache.ContextCacheScope,
) error {
	s.scopes = append(s.scopes, scope)
	return s.err
}

func TestContextSummaryRepository_RejectsInvalidEmbeddingMetadata(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 1)
	repo := NewContextSummaryRepository(pool)
	scope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: fixture.conversationID,
	}
	snapshot, err := repo.loadContextSummarySourceSnapshot(context.Background(), scope)
	if err != nil {
		t.Fatalf("读取向量摘要来源失败：%v", err)
	}
	validInput := ContextSummaryWriteInput{
		Scope: scope, StartPosition: 1, EndPosition: 1,
		Content: "用于校验向量元数据的摘要", SourceTokenCount: 20, SummaryTokenCount: 10,
		CoverageVersion: contextSummaryMaxCoverageVersion(snapshot.Sources),
	}
	embeddingModel := "text-embedding-v4"
	embeddingVersion := "1"

	tests := []struct {
		name  string
		input ContextSummaryWriteInput
	}{
		{
			name: "wrong_dimension",
			input: func() ContextSummaryWriteInput {
				input := validInput
				input.Embedding = make([]float32, contextSummaryEmbeddingDimensions-1)
				input.EmbeddingModel = &embeddingModel
				input.EmbeddingVersion = &embeddingVersion
				return input
			}(),
		},
		{
			name: "missing_model_metadata",
			input: func() ContextSummaryWriteInput {
				input := validInput
				input.Embedding = make([]float32, contextSummaryEmbeddingDimensions)
				return input
			}(),
		},
		{
			name: "blank_model_name",
			input: func() ContextSummaryWriteInput {
				input := validInput
				input.Embedding = make([]float32, contextSummaryEmbeddingDimensions)
				blankModel := " "
				input.EmbeddingModel = &blankModel
				input.EmbeddingVersion = &embeddingVersion
				return input
			}(),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := repo.SaveOverview(context.Background(), test.input); !errors.Is(err, ErrContextSummaryScopeInvalid) {
				t.Fatalf("无效向量应在仓储层拒绝，实际为：%v", err)
			}
		})
	}
}

func TestContextSummaryRepository_PendingBoundaries(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewContextSummaryRepository(pool)
	options := ContextSummaryScanOptions{}

	tests := []struct {
		turns          int
		wantWorkItems  int
		wantFirstCount int
	}{
		{turns: 4, wantWorkItems: 0},
		{turns: 5, wantWorkItems: 1, wantFirstCount: 5},
		{turns: 10, wantWorkItems: 1, wantFirstCount: 10},
		{turns: 50, wantWorkItems: 5, wantFirstCount: 10},
		{turns: 100, wantWorkItems: 10, wantFirstCount: 10},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("%d_rounds", test.turns), func(t *testing.T) {
			fixture := createAIConversationSchemaFixture(t, pool)
			createContextSummaryMainTurns(t, pool, fixture.conversationID, test.turns)
			workPage, err := repo.ListPendingSegmentWork(context.Background(), options)
			if err != nil {
				t.Fatalf("扫描待摘要分段失败：%v", err)
			}
			conversationWork := filterContextSummarySegmentWork(
				workPage.Items,
				ContextSummaryScope{ScopeType: model.ContextSummaryScopeMain, ConversationID: fixture.conversationID},
			)
			if len(conversationWork) != test.wantWorkItems {
				t.Fatalf("预期 %d 个分段任务，实际 %d：%+v", test.wantWorkItems, len(conversationWork), conversationWork)
			}
			if len(conversationWork) > 0 &&
				conversationWork[0].SuccessfulTurnCount != test.wantFirstCount {
				t.Fatalf("首个分段成功轮数应为 %d，实际 %d", test.wantFirstCount, conversationWork[0].SuccessfulTurnCount)
			}
			for _, item := range conversationWork {
				if item.EndPosition-item.StartPosition+1 > contextSummaryDefaultSegmentMaxTurns {
					t.Fatalf("分段范围超过十个位置：%+v", item)
				}
			}
		})
	}
}

func TestContextSummaryRepository_ScopePagination(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewContextSummaryRepository(pool)
	targetConversations := make([]string, 0, 3)
	for index := 0; index < 3; index++ {
		fixture := createAIConversationSchemaFixture(t, pool)
		createContextSummaryMainTurns(t, pool, fixture.conversationID, 5)
		targetConversations = append(targetConversations, fixture.conversationID)
	}

	ctx := context.Background()
	expectedScopes, _, err := repo.listActiveContextSummaryScopes(ctx, "", "", 10_000)
	if err != nil {
		t.Fatalf("读取分页对照作用域列表失败：%v", err)
	}
	if len(expectedScopes) < 3 {
		t.Fatalf("分页对照作用域数量不足：%d", len(expectedScopes))
	}
	for _, conversationID := range targetConversations {
		found := false
		for _, scope := range expectedScopes {
			if scope.ScopeType == model.ContextSummaryScopeMain && scope.ConversationID == conversationID {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("新建主线会话未进入活跃作用域扫描：%s", conversationID)
		}
	}

	var afterType string
	var afterID string
	for index := 0; index < 3; index++ {
		pageScopes, hasMore, err := repo.listActiveContextSummaryScopes(ctx, afterType, afterID, 1)
		if err != nil {
			t.Fatalf("分页读取摘要作用域失败：%v", err)
		}
		if len(pageScopes) != 1 {
			t.Fatalf("每个单项分页应返回一个作用域：%+v", pageScopes)
		}
		if pageScopes[0] != expectedScopes[index] {
			t.Fatalf("分页游标漏项或重复：第%d页预期%+v，实际%+v", index+1, expectedScopes[index], pageScopes[0])
		}
		if hasMore != (index+1 < len(expectedScopes)) {
			t.Fatalf("分页 has_more 不正确：index=%d hasMore=%t total=%d", index, hasMore, len(expectedScopes))
		}
		afterType = pageScopes[0].ScopeType
		if pageScopes[0].ScopeType == model.ContextSummaryScopeMain {
			afterID = pageScopes[0].ConversationID
		} else {
			afterID = pageScopes[0].SideThreadID
		}
	}

	for _, conversationID := range targetConversations {
		targetIndex := -1
		for index, scope := range expectedScopes {
			if scope.ScopeType == model.ContextSummaryScopeMain && scope.ConversationID == conversationID {
				targetIndex = index
				break
			}
		}
		if targetIndex < 0 {
			t.Fatalf("找不到目标会话作用域：%s", conversationID)
		}
		options := ContextSummaryScanOptions{Limit: 1}
		if targetIndex > 0 {
			previousScope := expectedScopes[targetIndex-1]
			options.AfterScopeType = previousScope.ScopeType
			if previousScope.ScopeType == model.ContextSummaryScopeMain {
				options.AfterScopeID = previousScope.ConversationID
			} else {
				options.AfterScopeID = previousScope.SideThreadID
			}
		}
		page, err := repo.ListPendingSegmentWork(ctx, options)
		if err != nil {
			t.Fatalf("分页扫描会话待处理分段失败：%v", err)
		}
		if page.NextScopeType != model.ContextSummaryScopeMain ||
			page.NextScopeID != conversationID || len(page.Items) != 1 ||
			page.Items[0].SuccessfulTurnCount != 5 {
			t.Fatalf("游标扫描应处理目标会话及其待处理五轮：%+v", page)
		}
	}
}

func TestContextSummaryRepository_OverviewDoesNotCoverMissingSegments(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 10)
	repo := NewContextSummaryRepository(pool)
	scope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: fixture.conversationID,
	}
	snapshot, err := repo.loadContextSummarySourceSnapshot(context.Background(), scope)
	if err != nil {
		t.Fatalf("读取总览和分段的来源版本失败：%v", err)
	}
	coverageVersion := contextSummaryMaxCoverageVersion(snapshot.Sources)
	segmentCoverageVersion := contextSummaryMaxCoverageVersion(
		contextSummarySourcesInRange(snapshot.Sources, 6, 10),
	)
	if _, err := repo.SaveOverview(context.Background(), ContextSummaryWriteInput{
		Scope: scope, StartPosition: 1, EndPosition: 10,
		Content: "覆盖前十轮的总览", SourceTokenCount: 200, SummaryTokenCount: 50,
		CoverageVersion: coverageVersion,
	}); err != nil {
		t.Fatalf("保存覆盖前十轮的总览失败：%v", err)
	}
	if _, err := repo.SaveSegment(context.Background(), ContextSummaryWriteInput{
		Scope: scope, StartPosition: 6, EndPosition: 10,
		Content: "后五轮的分段", SourceTokenCount: 100, SummaryTokenCount: 25,
		CoverageVersion: segmentCoverageVersion,
	}); err != nil {
		t.Fatalf("保存后五轮分段失败：%v", err)
	}

	page, err := repo.ListPendingSegmentWork(context.Background(), ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("扫描总览覆盖范围内的分段缺口失败：%v", err)
	}
	items := filterContextSummarySegmentWork(page.Items, scope)
	if len(items) != 1 || items[0].StartPosition != 1 || items[0].EndPosition != 5 {
		t.Fatalf("总览不得代替历史分段覆盖，前五轮缺口应继续待处理：%+v", items)
	}
}

func TestContextSummaryRepository_ExtendOpenSegmentAtTenSuccessfulTurns(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 5)
	repo := NewContextSummaryRepository(pool)
	ctx := context.Background()
	scope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: fixture.conversationID,
	}

	page, err := repo.ListPendingSegmentWork(ctx, ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("扫描首个五轮分段失败：%v", err)
	}
	items := filterContextSummarySegmentWork(page.Items, scope)
	if len(items) != 1 || items[0].SuccessfulTurnCount != 5 {
		t.Fatalf("首批五轮应形成一个摘要工作项：%+v", items)
	}
	segment, err := repo.SaveSegment(ctx, ContextSummaryWriteInput{
		Scope: scope, StartPosition: items[0].StartPosition, EndPosition: items[0].EndPosition,
		Content: "前五轮摘要", SourceTokenCount: 100, SummaryTokenCount: 25,
		CoverageVersion: items[0].CoverageVersion,
	})
	if err != nil {
		t.Fatalf("保存初始开放分段失败：%v", err)
	}

	createContextSummaryMainTurns(t, pool, fixture.conversationID, 5)
	page, err = repo.ListPendingSegmentWork(ctx, ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("扫描开放分段的后续五轮失败：%v", err)
	}
	items = filterContextSummarySegmentWork(page.Items, scope)
	if len(items) != 1 || items[0].StartPosition != segment.StartPosition ||
		items[0].EndPosition != 10 || items[0].SuccessfulTurnCount != 10 ||
		items[0].ExpectedVersion != segment.Version || !items[0].SuccessfulTurnLimitReached {
		t.Fatalf("第十个成功轮次应关闭并以乐观锁扩展分段：%+v", items)
	}
}

func TestContextSummaryRepository_ResegmentAfterLateSuccessfulAttempts(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	for attempt := 1; attempt <= 30; attempt++ {
		if attempt >= 2 && attempt <= 21 {
			var sequenceStart int64
			err := pool.QueryRow(
				context.Background(),
				`SELECT COALESCE(MAX(sequence_number), 0) + 1
				 FROM messages WHERE conversation_id = $1`,
				fixture.conversationID,
			).Scan(&sequenceStart)
			if err != nil {
				t.Fatalf("读取失败尝试的下一消息位置失败：%v", err)
			}
			createContextSummaryMainNonSuccessAttempt(
				t,
				pool,
				fixture.conversationID,
				sequenceStart,
				"failed",
			)
			continue
		}
		createContextSummaryMainTurns(t, pool, fixture.conversationID, 1)
	}

	repo := NewContextSummaryRepository(pool)
	ctx := context.Background()
	scope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: fixture.conversationID,
	}
	page, err := repo.ListPendingSegmentWork(ctx, ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("扫描迟到成功前的分段失败：%v", err)
	}
	items := filterContextSummarySegmentWork(page.Items, scope)
	if len(items) != 1 || items[0].SuccessfulTurnCount != 10 || items[0].EndPosition != 30 {
		t.Fatalf("成功轮次应忽略失败尝试的位置空洞：%+v", items)
	}
	segment, err := repo.SaveSegment(ctx, ContextSummaryWriteInput{
		Scope: scope, StartPosition: items[0].StartPosition, EndPosition: items[0].EndPosition,
		Content: "十轮成功问答摘要", SourceTokenCount: 300, SummaryTokenCount: 80,
		CoverageVersion: items[0].CoverageVersion,
	})
	if err != nil {
		t.Fatalf("保存初始十轮分段失败：%v", err)
	}

	_, err = pool.Exec(
		ctx,
		`UPDATE messages AS assistant_message
		 SET status = 'completed', content = '迟到重试成功的回答',
			 updated_at = NOW() + INTERVAL '2 minutes'
		 FROM agent_runs AS run
		 WHERE run.conversation_id = $1::uuid
			 AND run.status = 'failed'
			 AND run.assistant_message_id = assistant_message.id`,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatalf("把失败尝试的回答补为成功失败：%v", err)
	}
	_, err = pool.Exec(
		ctx,
		`UPDATE agent_runs
		 SET status = 'completed', finished_at = NOW() + INTERVAL '2 minutes',
			 error_code = NULL, error_message = NULL,
			 updated_at = NOW() + INTERVAL '2 minutes'
		 WHERE conversation_id = $1::uuid AND status = 'failed'`,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatalf("把失败运行补为成功失败：%v", err)
	}

	page, err = repo.ListPendingSegmentWork(ctx, ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("迟到成功后扫描分段重分组失败：%v", err)
	}
	items = filterContextSummarySegmentWork(page.Items, scope)
	if len(items) != 3 || items[0].StartPosition != segment.StartPosition ||
		items[0].EndPosition != 10 || items[0].SuccessfulTurnCount != 10 ||
		items[0].ExpectedVersion != segment.Version || !items[0].Rebuild ||
		items[1].StartPosition != 11 || items[1].EndPosition != 20 ||
		items[1].SuccessfulTurnCount != 10 || items[1].ExpectedVersion != 0 ||
		items[2].StartPosition != 21 || items[2].EndPosition != 30 ||
		items[2].SuccessfulTurnCount != 10 || items[2].ExpectedVersion != 0 ||
		items[0].RebuildGroupID == "" ||
		items[0].RebuildGroupID != items[1].RebuildGroupID ||
		items[0].RebuildGroupID != items[2].RebuildGroupID ||
		items[0].RebuildPartCount != 3 || items[1].RebuildPartCount != 3 ||
		items[2].RebuildPartCount != 3 {
		t.Fatalf("迟到成功应把超限历史范围重分为三个十轮分段：%+v", items)
	}
	inputs := make([]ContextSummaryWriteInput, len(items))
	for index, item := range items {
		inputs[index] = ContextSummaryWriteInput{
			Scope: scope, StartPosition: item.StartPosition, EndPosition: item.EndPosition,
			Content:          fmt.Sprintf("重分组摘要第%d段", index+1),
			SourceTokenCount: 300, SummaryTokenCount: 80,
			CoverageVersion:         item.CoverageVersion,
			ExpectedVersion:         item.ExpectedVersion,
			ExpectedCoverageVersion: item.ExpectedCoverageVersion,
		}
	}
	invalidSecondInput := inputs[1]
	invalidSecondInput.StartPosition = 10
	if _, err := repo.SaveSegments(
		ctx,
		items[0].RebuildGroupID,
		items[0].RebuildPartCount,
		[]ContextSummaryWriteInput{inputs[0], invalidSecondInput, inputs[2]},
	); !errors.Is(err, ErrContextSummaryConflict) {
		t.Fatalf("批量分段的第二部分冲突时应回滚整体写入，实际为：%v", err)
	}
	for name, incompleteInputs := range map[string][]ContextSummaryWriteInput{
		"缺少中间段": {inputs[0], inputs[2]},
		"缺少末段":  {inputs[0], inputs[1]},
		"重复分段":  {inputs[0], inputs[1], inputs[1]},
	} {
		if _, err := repo.SaveSegments(
			ctx,
			items[0].RebuildGroupID,
			len(incompleteInputs),
			incompleteInputs,
		); !errors.Is(err, ErrContextSummaryConflict) {
			t.Fatalf("重建组%s时应因未完整覆盖原来源而冲突，实际为：%v", name, err)
		}
	}
	segments, err := repo.ListSegments(ctx, scope, 0, 0)
	if err != nil {
		t.Fatalf("读取原始分段验证批量回滚失败：%v", err)
	}
	if len(segments) != 1 || segments[0].EndPosition != 30 || segments[0].Version != segment.Version {
		t.Fatalf("批量失败后旧分段必须保持原样：%+v", segments)
	}

	if _, err := repo.SaveSegments(
		ctx,
		items[0].RebuildGroupID,
		items[0].RebuildPartCount,
		[]ContextSummaryWriteInput{inputs[2], inputs[1], inputs[0]},
	); err != nil {
		t.Fatalf("逆序提供重建结果时应原子按位置保存：%v", err)
	}
	segments, err = repo.ListSegments(ctx, scope, 0, 0)
	if err != nil || len(segments) != 3 ||
		segments[0].StartPosition != 1 || segments[0].EndPosition != 10 ||
		segments[1].StartPosition != 11 || segments[1].EndPosition != 20 ||
		segments[2].StartPosition != 21 || segments[2].EndPosition != 30 {
		t.Fatalf("原子重建后的三个分段边界不正确：segments=%+v err=%v", segments, err)
	}
}

func TestContextSummaryRepository_SourceTokenAndPendingFilters(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 2)
	createContextSummaryMainNonSuccessAttempt(t, pool, fixture.conversationID, 5, "failed")
	createContextSummaryMainNonSuccessAttempt(t, pool, fixture.conversationID, 7, "pending")

	repo := NewContextSummaryRepository(pool)
	workPage, err := repo.ListPendingSegmentWork(context.Background(), ContextSummaryScanOptions{
		MainCheckEveryTurns:    5,
		SideCheckEveryTurns:    4,
		SegmentMaxTurns:        10,
		SegmentSourceMaxTokens: 40,
	})
	if err != nil {
		t.Fatalf("读取待摘要来源失败：%v", err)
	}
	scope := ContextSummaryScope{ScopeType: model.ContextSummaryScopeMain, ConversationID: fixture.conversationID}
	if len(filterContextSummarySegmentWork(workPage.Items, scope)) != 0 {
		t.Fatal("不足五轮的主线来源不应触发摘要，失败或 pending 内容也不得计入")
	}

	createContextSummaryMainTurns(t, pool, fixture.conversationID, 3)
	workPage, err = repo.ListPendingSegmentWork(context.Background(), ContextSummaryScanOptions{
		MainCheckEveryTurns:    5,
		SegmentMaxTurns:        10,
		SegmentSourceMaxTokens: 40,
	})
	if err != nil {
		t.Fatalf("读取 Token 上限待摘要来源失败：%v", err)
	}
	items := filterContextSummarySegmentWork(workPage.Items, scope)
	if len(items) == 0 {
		t.Fatalf("达到来源 Token 估算上限时应提前产生分段任务：%+v", items)
	}
	var summarizedTurns int
	for _, item := range items {
		summarizedTurns += item.SuccessfulTurnCount
		if !item.SourceTokenLimitReached {
			t.Fatalf("来源 Token 上界触发的分段应标记限额：%+v", item)
		}
	}
	if summarizedTurns < 4 || summarizedTurns > 5 {
		t.Fatalf("来源 Token 边界附近的分段轮数异常：%d", summarizedTurns)
	}
}

func TestContextSummaryRepository_OversizedSingleSourceCanBeSummarized(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 1)
	_, err := pool.Exec(
		context.Background(),
		`UPDATE messages AS assistant_message
		 SET content = repeat('长', 13000), updated_at = NOW() + INTERVAL '1 minute'
		 FROM agent_runs AS run
		 WHERE run.conversation_id = $1::uuid
			 AND run.mode = 'main'
			 AND run.assistant_message_id = assistant_message.id`,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatalf("扩展单轮回答用于验证超长来源失败：%v", err)
	}

	repo := NewContextSummaryRepository(pool)
	ctx := context.Background()
	scope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: fixture.conversationID,
	}
	page, err := repo.ListPendingSegmentWork(ctx, ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("扫描单轮超长来源失败：%v", err)
	}
	items := filterContextSummarySegmentWork(page.Items, scope)
	if len(items) != 1 || items[0].SuccessfulTurnCount != 1 || !items[0].SourceTokenLimitReached {
		t.Fatalf("超长单轮应单独形成分段，以便摘要层分块处理：%+v", items)
	}
	if _, err := repo.SaveSegment(ctx, ContextSummaryWriteInput{
		Scope: scope, StartPosition: items[0].StartPosition, EndPosition: items[0].EndPosition,
		Content: "超长单轮的分块摘要", SourceTokenCount: contextSummaryDefaultSegmentSourceTokens + 1,
		SummaryTokenCount: 100, CoverageVersion: items[0].CoverageVersion,
	}); err != nil {
		t.Fatalf("超长单轮形成摘要后应允许保存，以避免扫描永远重复：%v", err)
	}
	page, err = repo.ListPendingSegmentWork(ctx, ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("保存单轮超长摘要后重新扫描失败：%v", err)
	}
	if len(filterContextSummarySegmentWork(page.Items, scope)) != 0 {
		t.Fatal("单轮超长来源已被摘要后，不应无限重复生成相同工作项")
	}
}

func TestContextSummaryRepository_RejectsCoverageBeyondSourceSnapshot(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 1)
	repo := NewContextSummaryRepository(pool)
	ctx := context.Background()
	scope := ContextSummaryScope{
		ScopeType:      model.ContextSummaryScopeMain,
		ConversationID: fixture.conversationID,
	}
	snapshot, err := repo.loadContextSummarySourceSnapshot(ctx, scope)
	if err != nil {
		t.Fatalf("读取来源范围校验快照失败：%v", err)
	}
	coverageVersion := contextSummaryMaxCoverageVersion(snapshot.Sources)
	validInput := ContextSummaryWriteInput{
		Scope: scope, StartPosition: 1, EndPosition: 1,
		Content: "有效来源摘要", SourceTokenCount: 20, SummaryTokenCount: 10,
		CoverageVersion: coverageVersion,
	}
	futureEnd := validInput
	futureEnd.EndPosition = 2
	if _, err := repo.SaveSegment(ctx, futureEnd); !errors.Is(err, ErrContextSummaryRangeInvalid) {
		t.Fatalf("仓储应拒绝超过来源快照的 end_position，实际为：%v", err)
	}
	futureCoverage := validInput
	futureCoverage.CoverageVersion++
	if _, err := repo.SaveOverview(ctx, futureCoverage); !errors.Is(err, ErrContextSummaryRangeInvalid) {
		t.Fatalf("仓储应拒绝超出来源更新时间的 coverage_version，实际为：%v", err)
	}
	if _, err := repo.SaveOverview(ctx, validInput); err != nil {
		t.Fatalf("当前来源位置和覆盖版本应能正常保存：%v", err)
	}
}

func TestContextSummaryRepository_MainSideIsolationAndLateSideRetry(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 5)
	threadID := createContextSummarySideThread(t, pool, fixture)
	createContextSummarySideTurns(t, pool, fixture.conversationID, threadID, []string{
		"completed", "completed", "failed", "completed", "completed",
	})
	createContextSummaryDuplicateSideRun(t, pool, fixture.conversationID, threadID, 1)

	repo := NewContextSummaryRepository(pool)
	workPage, err := repo.ListPendingSegmentWork(context.Background(), ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("扫描主线和旁路摘要失败：%v", err)
	}
	mainScope := ContextSummaryScope{ScopeType: model.ContextSummaryScopeMain, ConversationID: fixture.conversationID}
	sideScope := ContextSummaryScope{ScopeType: model.ContextSummaryScopeSide, SideThreadID: threadID}
	mainWork := filterContextSummarySegmentWork(workPage.Items, mainScope)
	sideWork := filterContextSummarySegmentWork(workPage.Items, sideScope)
	if len(mainWork) != 1 || len(sideWork) != 1 {
		t.Fatalf("主线与旁路应分别产生摘要任务：main=%d side=%d", len(mainWork), len(sideWork))
	}
	if mainWork[0].SuccessfulTurnCount != 5 || sideWork[0].SuccessfulTurnCount != 4 {
		t.Fatalf("失败轮次或重复运行被错误计数：main=%d side=%d", mainWork[0].SuccessfulTurnCount, sideWork[0].SuccessfulTurnCount)
	}
	if mainWork[0].Scope.SideThreadID != "" || sideWork[0].Scope.ConversationID != "" {
		t.Fatal("主线与旁路作用域字段发生混用")
	}

	sideWorkInput := ContextSummaryWriteInput{
		Scope:                   sideScope,
		StartPosition:           sideWork[0].StartPosition,
		EndPosition:             sideWork[0].EndPosition,
		Content:                 "旁路历史摘要",
		SourceTokenCount:        200,
		SummaryTokenCount:       40,
		CoverageVersion:         sideWork[0].CoverageVersion,
		ExpectedVersion:         sideWork[0].ExpectedVersion,
		ExpectedCoverageVersion: sideWork[0].ExpectedCoverageVersion,
	}
	segment, err := repo.SaveSegment(context.Background(), sideWorkInput)
	if err != nil {
		t.Fatalf("保存旁路摘要失败：%v", err)
	}
	completeLateSideTurn(t, pool, fixture.conversationID, threadID, 3)
	workPage, err = repo.ListPendingSegmentWork(context.Background(), ContextSummaryScanOptions{})
	if err != nil {
		t.Fatalf("迟到旁路重试后重新扫描失败：%v", err)
	}
	sideWork = filterContextSummarySegmentWork(workPage.Items, sideScope)
	if len(sideWork) != 1 || !sideWork[0].Rebuild || sideWork[0].ExpectedVersion != segment.Version {
		t.Fatalf("摘要扫描未发现同范围的迟到成功重试：%+v", sideWork)
	}

	createContextSummaryLatestFailedSideRun(t, pool, fixture.conversationID, threadID, 3)
	snapshot, err := repo.loadContextSummarySourceSnapshot(context.Background(), sideScope)
	if err != nil {
		t.Fatalf("读取旁路最新运行来源失败：%v", err)
	}
	for _, source := range snapshot.Sources {
		if source.Position == 3 {
			t.Fatal("旁路较早成功运行之后若最新重试失败，该轮不应继续作为成功摘要来源")
		}
	}
}

func TestContextSummaryRepository_OverviewEveryFiftySuccessfulTurns(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewContextSummaryRepository(pool)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 49)
	workPage, err := repo.ListOverviewRebuildCandidates(context.Background(), ContextSummaryScanOptions{
		OverviewRebuildEveryTurns: 50,
	})
	if err != nil {
		t.Fatalf("扫描四十九轮总览失败：%v", err)
	}
	if len(filterContextSummaryOverviewWork(workPage.Items, fixture.conversationID)) != 0 {
		t.Fatal("四十九个成功輪次不应触发总览重建")
	}
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 1)
	workPage, err = repo.ListOverviewRebuildCandidates(context.Background(), ContextSummaryScanOptions{
		OverviewRebuildEveryTurns: 50,
	})
	if err != nil {
		t.Fatalf("扫描五十轮总览失败：%v", err)
	}
	items := filterContextSummaryOverviewWork(workPage.Items, fixture.conversationID)
	if len(items) != 1 || items[0].SuccessfulTurnsSinceOverview != 50 || items[0].EndPosition != 50 {
		t.Fatalf("五十个成功轮次应触发总览重建：%+v", items)
	}

	_, err = repo.SaveOverview(context.Background(), ContextSummaryWriteInput{
		Scope:                   ContextSummaryScope{ScopeType: model.ContextSummaryScopeMain, ConversationID: fixture.conversationID},
		StartPosition:           1,
		EndPosition:             items[0].EndPosition,
		Content:                 "覆盖前五十轮的总览",
		SourceTokenCount:        2_000,
		SummaryTokenCount:       500,
		CoverageVersion:         items[0].CoverageVersion,
		ExpectedVersion:         items[0].ExpectedVersion,
		ExpectedCoverageVersion: items[0].ExpectedCoverageVersion,
	})
	if err != nil {
		t.Fatalf("保存五十轮总览失败：%v", err)
	}
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 49)
	workPage, err = repo.ListOverviewRebuildCandidates(context.Background(), ContextSummaryScanOptions{
		OverviewRebuildEveryTurns: 50,
	})
	if err != nil {
		t.Fatalf("扫描总览后的四十九轮失败：%v", err)
	}
	if len(filterContextSummaryOverviewWork(workPage.Items, fixture.conversationID)) != 0 {
		t.Fatal("总览之后新增四十九轮不应触发重建")
	}
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 1)
	workPage, err = repo.ListOverviewRebuildCandidates(context.Background(), ContextSummaryScanOptions{
		OverviewRebuildEveryTurns: 50,
	})
	if err != nil {
		t.Fatalf("扫描总览后的五十轮失败：%v", err)
	}
	items = filterContextSummaryOverviewWork(workPage.Items, fixture.conversationID)
	if len(items) != 1 || items[0].SuccessfulTurnsSinceOverview != 50 || items[0].ExpectedVersion != 1 {
		t.Fatalf("总览后新增五十轮边界不正确：%+v", items)
	}
}

func TestContextSummaryRepository_ConcurrentOptimisticLock(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	createContextSummaryMainTurns(t, pool, fixture.conversationID, 1)
	repo := NewContextSummaryRepository(pool)
	ctx := context.Background()
	input := ContextSummaryWriteInput{
		Scope: ContextSummaryScope{
			ScopeType:      model.ContextSummaryScopeMain,
			ConversationID: fixture.conversationID,
		},
		StartPosition: 1,
		EndPosition:   1,
		Content:       "原始总览",
	}
	snapshot, err := repo.loadContextSummarySourceSnapshot(ctx, input.Scope)
	if err != nil {
		t.Fatalf("读取并发摘要来源版本失败：%v", err)
	}
	input.CoverageVersion = contextSummaryMaxCoverageVersion(snapshot.Sources)
	created, err := repo.SaveOverview(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(
		ctx,
		`UPDATE messages AS assistant_message
		 SET updated_at = assistant_message.updated_at + INTERVAL '1 minute'
		 FROM agent_runs AS run
		 WHERE run.conversation_id = $1::uuid
			 AND run.mode = 'main'
			 AND run.assistant_message_id = assistant_message.id`,
		fixture.conversationID,
	)
	if err != nil {
		t.Fatalf("为并发覆盖版本准备更新来源失败：%v", err)
	}
	snapshot, err = repo.loadContextSummarySourceSnapshot(ctx, input.Scope)
	if err != nil {
		t.Fatalf("读取并发更新后的摘要来源版本失败：%v", err)
	}
	updatedCoverageVersion := contextSummaryMaxCoverageVersion(snapshot.Sources)

	start := make(chan struct{})
	results := make(chan error, 2)
	var wait sync.WaitGroup
	for _, content := range []string{"并发摘要甲", "并发摘要乙"} {
		wait.Add(1)
		go func(content string) {
			defer wait.Done()
			<-start
			update := input
			update.Content = content
			update.CoverageVersion = updatedCoverageVersion
			update.ExpectedVersion = created.Version
			update.ExpectedCoverageVersion = created.CoverageVersion
			_, err := repo.SaveOverview(ctx, update)
			results <- err
		}(content)
	}
	close(start)
	wait.Wait()
	close(results)
	var succeeded int
	var conflicted int
	for err := range results {
		if err == nil {
			succeeded++
		} else if errors.Is(err, ErrContextSummaryConflict) {
			conflicted++
		} else {
			t.Fatalf("并发摘要更新返回非预期错误：%v", err)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("乐观锁应只允许一个并发写入成功：success=%d conflict=%d", succeeded, conflicted)
	}
}

func createContextSummaryMainTurns(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	count int,
) {
	t.Helper()
	if count < 1 {
		return
	}
	var lastSequence int64
	err := pool.QueryRow(
		context.Background(),
		`SELECT COALESCE(MAX(sequence_number), 0)
		 FROM messages WHERE conversation_id = $1`,
		conversationID,
	).Scan(&lastSequence)
	if err != nil {
		t.Fatalf("读取现有消息序号失败：%v", err)
	}
	_, err = pool.Exec(
		context.Background(),
		`WITH inserted_messages AS (
			INSERT INTO messages (
				conversation_id, sequence_number, role, content, status
			)
			SELECT
				$1::uuid,
				$3 + (turn_number * 2) - message_part.sequence_offset,
				message_part.role,
				message_part.content_prefix || turn_number::text,
				'completed'
			FROM generate_series(1, $2) AS turns(turn_number)
			CROSS JOIN (
				VALUES (1::bigint, 'user'::text, '问题 '::text),
					(0::bigint, 'assistant'::text, '回答 '::text)
			) AS message_part(sequence_offset, role, content_prefix)
			RETURNING id, sequence_number, role
		), paired_messages AS (
			SELECT
				user_message.id AS user_message_id,
				assistant_message.id AS assistant_message_id
			FROM inserted_messages AS user_message
			INNER JOIN inserted_messages AS assistant_message
				ON assistant_message.sequence_number = user_message.sequence_number + 1
			WHERE user_message.role = 'user'
				AND assistant_message.role = 'assistant'
		)
		INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id,
			request_id, status, started_at, finished_at, mode
		)
		SELECT
			$1::uuid,
			paired_messages.user_message_id,
			paired_messages.assistant_message_id,
			'context-summary-' || gen_random_uuid()::text,
			'completed', NOW(), NOW(), 'main'
		FROM paired_messages`,
		conversationID,
		count,
		lastSequence,
	)
	if err != nil {
		t.Fatalf("批量创建主线成功轮失败：%v", err)
	}
}

func createContextSummaryMainNonSuccessAttempt(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	sequenceStart int64,
	status string,
) {
	t.Helper()
	ctx := context.Background()
	userMessageID := createAIConversationSchemaMessage(
		t, pool, conversationID, sequenceStart, model.MessageRoleUser,
		"未完成前的问题", model.MessageStatusCompleted,
	)
	assistantStatus := model.MessageStatusFailed
	if status == "pending" {
		assistantStatus = model.MessageStatusPending
	}
	assistantMessageID := createAIConversationSchemaMessage(
		t, pool, conversationID, sequenceStart+1, model.MessageRoleAssistant,
		"", assistantStatus,
	)
	if status == "failed" {
		_, err := pool.Exec(
			ctx,
			`INSERT INTO agent_runs (
				conversation_id, user_message_id, assistant_message_id,
				request_id, status, started_at, finished_at, error_code, error_message, mode
			) VALUES ($1, $2, $3, 'context-summary-failed-' || gen_random_uuid()::text,
				'failed', NOW(), NOW(), 'runtime_failed', 'test failure', 'main')`,
			conversationID, userMessageID, assistantMessageID,
		)
		if err != nil {
			t.Fatalf("创建失败主线运行失败：%v", err)
		}
		return
	}
	_, err := pool.Exec(
		ctx,
		`INSERT INTO agent_runs (
			conversation_id, user_message_id, assistant_message_id,
			request_id, status, mode
		) VALUES ($1, $2, $3, 'context-summary-pending-' || gen_random_uuid()::text,
			'pending', 'main')`,
		conversationID, userMessageID, assistantMessageID,
	)
	if err != nil {
		t.Fatalf("创建 pending 主线运行失败：%v", err)
	}
}

func createContextSummarySideThread(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture aiConversationSchemaFixture,
) string {
	t.Helper()
	var anchorSequence int64
	err := pool.QueryRow(
		context.Background(),
		`SELECT COALESCE(MAX(sequence_number), 0) + 1
		 FROM messages WHERE conversation_id = $1`,
		fixture.conversationID,
	).Scan(&anchorSequence)
	if err != nil {
		t.Fatalf("读取旁路锚点消息序号失败：%v", err)
	}
	anchorID := createAIConversationSchemaMessage(
		t, pool, fixture.conversationID, anchorSequence, model.MessageRoleAssistant,
		"旁路锚点", model.MessageStatusCompleted,
	)
	var threadID string
	err = pool.QueryRow(
		context.Background(),
		`INSERT INTO side_threads (conversation_id, anchor_message_id)
		 VALUES ($1, $2)
		 RETURNING id::text`,
		fixture.conversationID,
		anchorID,
	).Scan(&threadID)
	if err != nil {
		t.Fatalf("创建旁路线程失败：%v", err)
	}
	return threadID
}

func createContextSummarySideTurns(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	threadID string,
	statuses []string,
) {
	t.Helper()
	ctx := context.Background()
	for index, status := range statuses {
		turnNumber := index + 1
		answer := "旁路回答 " + fmt.Sprint(turnNumber)
		if status != "completed" {
			answer = ""
		}
		var interactionID string
		err := pool.QueryRow(
			ctx,
			`INSERT INTO side_interactions (
				side_thread_id, turn_number, question_content, answer_content
			) VALUES ($1, $2, $3, $4)
			RETURNING id::text`,
			threadID,
			turnNumber,
			"旁路问题 "+fmt.Sprint(turnNumber),
			answer,
		).Scan(&interactionID)
		if err != nil {
			t.Fatalf("创建旁路轮次失败：%v", err)
		}
		if status == "completed" {
			_, err = pool.Exec(
				ctx,
				`INSERT INTO agent_runs (
					conversation_id, side_interaction_id, request_id,
					status, started_at, finished_at, mode
				) VALUES ($1, $2, 'context-summary-side-' || gen_random_uuid()::text,
					'completed', NOW(), NOW(), 'side')`,
				conversationID,
				interactionID,
			)
		} else if status == "failed" {
			_, err = pool.Exec(
				ctx,
				`INSERT INTO agent_runs (
					conversation_id, side_interaction_id, request_id,
					status, started_at, finished_at, error_code, error_message, mode
				) VALUES ($1, $2, 'context-summary-side-' || gen_random_uuid()::text,
					'failed', NOW(), NOW(), 'runtime_failed', 'test failure', 'side')`,
				conversationID,
				interactionID,
			)
		} else {
			_, err = pool.Exec(
				ctx,
				`INSERT INTO agent_runs (
					conversation_id, side_interaction_id, request_id, status, mode
				) VALUES ($1, $2, 'context-summary-side-' || gen_random_uuid()::text,
					'pending', 'side')`,
				conversationID,
				interactionID,
			)
		}
		if err != nil {
			t.Fatalf("创建旁路运行失败：%v", err)
		}
	}
	_, err := pool.Exec(
		ctx,
		`UPDATE side_threads SET next_turn_number = $2 WHERE id = $1`,
		threadID,
		len(statuses)+1,
	)
	if err != nil {
		t.Fatalf("更新旁路线程轮次边界失败：%v", err)
	}
}

func createContextSummaryDuplicateSideRun(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	threadID string,
	turnNumber int,
) {
	t.Helper()
	var interactionID string
	err := pool.QueryRow(
		context.Background(),
		`SELECT id::text FROM side_interactions
		 WHERE side_thread_id = $1 AND turn_number = $2`,
		threadID,
		turnNumber,
	).Scan(&interactionID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(
		context.Background(),
		`INSERT INTO agent_runs (
			conversation_id, side_interaction_id, request_id,
			status, started_at, finished_at, mode
		) VALUES ($1, $2, 'context-summary-side-duplicate-' || gen_random_uuid()::text,
			'completed', NOW(), NOW(), 'side')`,
		conversationID,
		interactionID,
	)
	if err != nil {
		t.Fatalf("创建旁路重试运行失败：%v", err)
	}
}

func completeLateSideTurn(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	threadID string,
	turnNumber int,
) {
	t.Helper()
	ctx := context.Background()
	var interactionID string
	err := pool.QueryRow(
		ctx,
		`SELECT id::text FROM side_interactions
		 WHERE side_thread_id = $1 AND turn_number = $2`,
		threadID,
		turnNumber,
	).Scan(&interactionID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(
		ctx,
		`UPDATE side_interactions
		 SET answer_content = '迟到重试后成功的回答',
			 updated_at = NOW() + INTERVAL '1 minute'
		 WHERE id = $1`,
		interactionID,
	)
	if err != nil {
		t.Fatalf("更新迟到旁路回答失败：%v", err)
	}
	_, err = pool.Exec(
		ctx,
		`INSERT INTO agent_runs (
			conversation_id, side_interaction_id, request_id,
			status, started_at, finished_at, mode, updated_at
		) VALUES ($1, $2, 'context-summary-side-late-' || gen_random_uuid()::text,
			'completed', NOW(), NOW(), 'side', NOW() + INTERVAL '1 minute')`,
		conversationID,
		interactionID,
	)
	if err != nil {
		t.Fatalf("创建迟到旁路成功运行失败：%v", err)
	}
}

func createContextSummaryLatestFailedSideRun(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	threadID string,
	turnNumber int,
) {
	t.Helper()
	ctx := context.Background()
	var interactionID string
	err := pool.QueryRow(
		ctx,
		`SELECT id::text FROM side_interactions
		 WHERE side_thread_id = $1 AND turn_number = $2`,
		threadID,
		turnNumber,
	).Scan(&interactionID)
	if err != nil {
		t.Fatalf("读取待创建失败运行的旁路问答失败：%v", err)
	}
	_, err = pool.Exec(
		ctx,
		`INSERT INTO agent_runs (
			conversation_id, side_interaction_id, request_id,
			status, started_at, finished_at, error_code, error_message, mode,
			created_at, updated_at
		) VALUES ($1, $2, 'context-summary-side-latest-failed-' || gen_random_uuid()::text,
			'failed', NOW() + INTERVAL '5 minutes', NOW() + INTERVAL '5 minutes',
			'runtime_failed', 'latest retry failed', 'side',
			NOW() + INTERVAL '5 minutes', NOW() + INTERVAL '5 minutes')`,
		conversationID,
		interactionID,
	)
	if err != nil {
		t.Fatalf("创建最新失败旁路运行失败：%v", err)
	}
}

func filterContextSummarySegmentWork(
	work []ContextSummarySegmentWork,
	scope ContextSummaryScope,
) []ContextSummarySegmentWork {
	filtered := make([]ContextSummarySegmentWork, 0)
	for _, item := range work {
		if item.Scope == scope {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func filterContextSummaryOverviewWork(
	work []ContextSummaryOverviewWork,
	conversationID string,
) []ContextSummaryOverviewWork {
	filtered := make([]ContextSummaryOverviewWork, 0)
	for _, item := range work {
		if item.Scope.ScopeType == model.ContextSummaryScopeMain &&
			item.Scope.ConversationID == conversationID {
			filtered = append(filtered, item)
		}
	}
	return filtered
}
