package repository

import (
	"context"      // 传递摘要数据库操作的取消和超时信号。
	"errors"       // 区分记录不存在和并发版本冲突。
	"sort"         // 按稳定来源位置整理摘要任务。
	"strings"      // 验证向量模型元数据是否为空白。
	"time"         // 保存成功问答来源的数据库更新时间。
	"unicode/utf8" // 按 Unicode 字符数匹配 PostgreSQL varchar 长度约束。

	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务和无记录错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。
	"github.com/pgvector/pgvector-go" // 在 PostgreSQL vector(1024) 列读写摘要向量。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 摘要事务提交后失效对应总览缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用统一的分层摘要模型和作用域常量。
)

const (
	contextSummaryDefaultMainCheckEveryTurns = 5
	contextSummaryDefaultSideCheckEveryTurns = 4
	contextSummaryDefaultSegmentMaxTurns     = 10
	contextSummaryDefaultSegmentSourceTokens = 12_000
	contextSummaryDefaultOverviewEveryTurns  = 50
	contextSummaryDefaultScanLimit           = 200
	contextSummaryEmbeddingDimensions        = 1024
)

var (
	// ErrContextSummaryScopeInvalid 表示摘要作用域类型与外键字段不匹配。
	ErrContextSummaryScopeInvalid = errors.New("context summary scope invalid")

	// ErrContextSummaryScopeNotFound 表示作用域不存在、已删除或不可用。
	ErrContextSummaryScopeNotFound = errors.New("context summary scope not found")

	// ErrContextSummaryNotFound 表示指定类型的摘要不存在。
	ErrContextSummaryNotFound = errors.New("context summary not found")

	// ErrContextSummaryConflict 表示摘要版本或范围已被其他任务修改。
	ErrContextSummaryConflict = errors.New("context summary conflict")

	// ErrContextSummarySegmentLimit 表示分段超过冻结的轮数或来源 Token 上限。
	ErrContextSummarySegmentLimit = errors.New("context summary segment limit exceeded")

	// ErrContextSummaryRangeInvalid 表示摘要覆盖了不存在或尚未成功的来源范围。
	ErrContextSummaryRangeInvalid = errors.New("context summary source range invalid")
)

// ContextSummaryScope 标识主线会话或旁路线程的独立摘要作用域。
type ContextSummaryScope struct {
	ScopeType string

	ConversationID string

	SideThreadID string
}

// ContextSummaryWriteInput 是带有行版本和来源覆盖版本的摘要写入参数。
type ContextSummaryWriteInput struct {
	Scope ContextSummaryScope

	StartPosition int64

	EndPosition int64

	Content string

	SourceTokenCount int

	SummaryTokenCount int

	Embedding []float32

	EmbeddingModel *string

	EmbeddingVersion *string

	CoverageVersion int64

	ExpectedVersion int

	ExpectedCoverageVersion int64
}

// ContextSummarySourceTurn 是可进入摘要的成功问答来源。
type ContextSummarySourceTurn struct {
	Position int64

	UserContent string

	AssistantContent string

	UpdatedAt time.Time

	TokenUpperBound int // 以 UTF-8 字节数估算的保守 Token 上界；不与实际 Token 计数相加。
}

// ContextSummarySegmentWork 描述一个待生成或待更新的分段摘要任务。
type ContextSummarySegmentWork struct {
	Scope ContextSummaryScope

	StartPosition int64

	EndPosition int64

	Sources []ContextSummarySourceTurn

	SuccessfulTurnCount int

	SourceTokenUpperBound int // 来源文本的保守 Token 上界。

	CoverageVersion int64

	ExpectedVersion int

	ExpectedCoverageVersion int64

	Rebuild bool

	SuccessfulTurnLimitReached bool

	SourceTokenLimitReached bool

	RebuildGroupID string

	RebuildPartCount int
}

// ContextSummaryScanOptions 配置成功轮检查、分段关闭和后台扫描边界。
type ContextSummaryScanOptions struct {
	MainCheckEveryTurns int

	SideCheckEveryTurns int

	SegmentMaxTurns int

	SegmentSourceMaxTokens int // 来源预算上界，扫描时按 UTF-8 字节保守估计。

	OverviewRebuildEveryTurns int

	Limit int

	AfterScopeType string

	AfterScopeID string
}

// ContextSummarySegmentWorkPage 是一页待处理分段和下一扫描游标。
type ContextSummarySegmentWorkPage struct {
	Items []ContextSummarySegmentWork

	NextScopeType string

	NextScopeID string

	HasMore bool
}

// ContextSummaryOverviewWork 描述一个需要重建的总览摘要及其覆盖边界。
type ContextSummaryOverviewWork struct {
	Scope ContextSummaryScope

	EndPosition int64

	SuccessfulTurnsSinceOverview int

	CoverageVersion int64

	ExpectedVersion int

	ExpectedCoverageVersion int64

	Rebuild bool
}

// ContextSummaryOverviewWorkPage 是一页待重建总览和下一扫描游标。
type ContextSummaryOverviewWorkPage struct {
	Items []ContextSummaryOverviewWork

	NextScopeType string

	NextScopeID string

	HasMore bool
}

type contextSummaryQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type contextSummarySourceSnapshot struct {
	Sources []ContextSummarySourceTurn
}

// ContextSummaryRepository 负责分层摘要的读取、乐观锁写入和恢复扫描。
type ContextSummaryRepository struct {
	db           *pgxpool.Pool
	contextCache cache.ContextCache
}

// NewContextSummaryRepository 创建摘要数据访问对象。
func NewContextSummaryRepository(
	db *pgxpool.Pool,
	contextCaches ...cache.ContextCache,
) *ContextSummaryRepository {
	repository := &ContextSummaryRepository{db: db}
	if len(contextCaches) > 0 {
		repository.contextCache = contextCaches[0]
	}
	return repository
}

// GetOverview 读取指定主线或旁路作用域当前的总览摘要。
func (r *ContextSummaryRepository) GetOverview(
	ctx context.Context,
	scope ContextSummaryScope,
) (*model.ContextSummary, error) {
	where, scopeID, err := contextSummaryScopeWhere(scope, "summary")
	if err != nil {
		return nil, err
	}
	summary, err := scanContextSummary(r.db.QueryRow(
		ctx,
		contextSummarySelect+" WHERE "+where+" AND summary.summary_type = 'overview'",
		scopeID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrContextSummaryNotFound
	}
	return summary, err
}

// ListSegments 读取作用域内与指定位置范围相交的历史分段。
func (r *ContextSummaryRepository) ListSegments(
	ctx context.Context,
	scope ContextSummaryScope,
	startPosition int64,
	endPosition int64,
) ([]model.ContextSummary, error) {
	where, scopeID, err := contextSummaryScopeWhere(scope, "summary")
	if err != nil {
		return nil, err
	}
	if startPosition < 0 || endPosition < 0 ||
		(endPosition > 0 && startPosition > endPosition) {
		return nil, ErrContextSummaryScopeInvalid
	}
	rows, err := r.db.Query(
		ctx,
		contextSummarySelect+
			" WHERE "+where+
			" AND summary.summary_type = 'segment'"+
			" AND ($2::bigint = 0 OR summary.end_position >= $2)"+
			" AND ($3::bigint = 0 OR summary.start_position <= $3)"+
			" ORDER BY summary.start_position, summary.end_position",
		scopeID,
		startPosition,
		endPosition,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	segments := make([]model.ContextSummary, 0)
	for rows.Next() {
		segment, err := scanContextSummary(rows)
		if err != nil {
			return nil, err
		}
		segments = append(segments, *segment)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return segments, nil
}

// SaveOverview 使用摘要行版本和来源覆盖版本保存总览。
func (r *ContextSummaryRepository) SaveOverview(
	ctx context.Context,
	input ContextSummaryWriteInput,
) (*model.ContextSummary, error) {
	return r.save(ctx, input, model.ContextSummaryTypeOverview)
}

// SaveSegment 创建分段或以乐观锁更新尚未封闭的分段。
func (r *ContextSummaryRepository) SaveSegment(
	ctx context.Context,
	input ContextSummaryWriteInput,
) (*model.ContextSummary, error) {
	return r.save(ctx, input, model.ContextSummaryTypeSegment)
}

// SaveSegments 原子保存同一分段重建组，避免重分段只保存前半段后丢失尾段任务。
func (r *ContextSummaryRepository) SaveSegments(
	ctx context.Context,
	rebuildGroupID string,
	expectedPartCount int,
	inputs []ContextSummaryWriteInput,
) ([]*model.ContextSummary, error) {
	if rebuildGroupID == "" || len(inputs) < 2 || expectedPartCount != len(inputs) {
		return nil, ErrContextSummaryScopeInvalid
	}

	orderedInputs := append([]ContextSummaryWriteInput(nil), inputs...)
	sort.Slice(orderedInputs, func(i int, j int) bool {
		return orderedInputs[i].StartPosition < orderedInputs[j].StartPosition
	})
	scope := orderedInputs[0].Scope
	for _, input := range orderedInputs {
		if err := validateContextSummaryWriteInput(input); err != nil {
			return nil, err
		}
		if input.Scope != scope {
			return nil, ErrContextSummaryScopeInvalid
		}
	}
	if err := validateContextSummaryScope(scope); err != nil {
		return nil, err
	}
	if orderedInputs[0].ExpectedVersion < 1 {
		return nil, ErrContextSummaryScopeInvalid
	}
	for _, input := range orderedInputs[1:] {
		if input.ExpectedVersion != 0 || input.ExpectedCoverageVersion != 0 {
			return nil, ErrContextSummaryScopeInvalid
		}
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cacheScope, err := lockContextSummaryScope(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	original, err := getContextSummaryForWrite(
		ctx,
		tx,
		scope,
		model.ContextSummaryTypeSegment,
		orderedInputs[0].StartPosition,
	)
	if err != nil || original.ID != rebuildGroupID {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		return nil, ErrContextSummaryConflict
	}
	if err := validateContextSummaryRebuildGroup(ctx, tx, original, orderedInputs); err != nil {
		return nil, err
	}

	results := make([]*model.ContextSummary, 0, len(orderedInputs))
	for _, input := range orderedInputs {
		result, err := r.saveInTransaction(ctx, tx, input, model.ContextSummaryTypeSegment)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	cache.InvalidateScopeBestEffort(ctx, r.contextCache, cacheScope)
	return results, nil
}

func validateContextSummaryRebuildGroup(
	ctx context.Context,
	tx pgx.Tx,
	original *model.ContextSummary,
	inputs []ContextSummaryWriteInput,
) error {
	if original == nil || len(inputs) < 2 {
		return ErrContextSummaryConflict
	}

	originalRange := ContextSummaryWriteInput{
		Scope: ContextSummaryScope{
			ScopeType: original.ScopeType,
		},
		StartPosition:   original.StartPosition,
		EndPosition:     original.EndPosition,
		CoverageVersion: original.CoverageVersion,
	}
	if original.ScopeType == model.ContextSummaryScopeMain {
		if original.ConversationID == nil {
			return ErrContextSummaryConflict
		}
		originalRange.Scope.ConversationID = *original.ConversationID
	} else {
		if original.SideThreadID == nil {
			return ErrContextSummaryConflict
		}
		originalRange.Scope.SideThreadID = *original.SideThreadID
	}
	originalSuccessfulTurns, err := validateContextSummarySourceRange(ctx, tx, originalRange)
	if err != nil {
		return err
	}

	coveredSuccessfulTurns := 0
	previousEndPosition := original.StartPosition - 1
	for _, input := range inputs {
		if input.Scope != originalRange.Scope ||
			input.StartPosition < original.StartPosition ||
			input.EndPosition > original.EndPosition ||
			input.StartPosition <= previousEndPosition {
			return ErrContextSummaryConflict
		}

		successfulTurns, err := validateContextSummarySourceRange(ctx, tx, input)
		if err != nil {
			return err
		}
		if successfulTurns == 0 {
			return ErrContextSummaryConflict
		}
		coveredSuccessfulTurns += successfulTurns
		previousEndPosition = input.EndPosition
	}
	if coveredSuccessfulTurns != originalSuccessfulTurns {
		return ErrContextSummaryConflict
	}
	return nil
}

func (r *ContextSummaryRepository) save(
	ctx context.Context,
	input ContextSummaryWriteInput,
	summaryType string,
) (*model.ContextSummary, error) {
	if err := validateContextSummaryWriteInput(input); err != nil {
		return nil, err
	}
	if err := validateContextSummaryScope(input.Scope); err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cacheScope, err := lockContextSummaryScope(ctx, tx, input.Scope)
	if err != nil {
		return nil, err
	}
	result, err := r.saveInTransaction(ctx, tx, input, summaryType)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	cache.InvalidateScopeBestEffort(ctx, r.contextCache, cacheScope)
	if summaryType == model.ContextSummaryTypeOverview {
		cache.SetBestEffort(
			ctx,
			r.contextCache,
			cache.ContextCacheKey{
				Scope:       cacheScope,
				DataVersion: int64(result.Version),
			},
			overviewContextCacheValue(result),
		)
	}
	return result, nil
}

func overviewContextCacheValue(
	summary *model.ContextSummary,
) cache.OverviewContextCache {
	return cache.OverviewContextCache{
		SummaryType:     summary.SummaryType,
		StartPosition:   summary.StartPosition,
		EndPosition:     summary.EndPosition,
		Content:         summary.Content,
		CoverageVersion: summary.CoverageVersion,
		Version:         summary.Version,
	}
}

func (r *ContextSummaryRepository) saveInTransaction(
	ctx context.Context,
	tx pgx.Tx,
	input ContextSummaryWriteInput,
	summaryType string,
) (*model.ContextSummary, error) {
	existing, err := getContextSummaryForWrite(
		ctx,
		tx,
		input.Scope,
		summaryType,
		input.StartPosition,
	)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if input.ExpectedVersion != 0 || input.ExpectedCoverageVersion != 0 {
			return nil, ErrContextSummaryConflict
		}
		if summaryType == model.ContextSummaryTypeSegment {
			successfulTurns, err := validateContextSummarySegmentRange(ctx, tx, input, "")
			if err != nil {
				return nil, err
			}
			if successfulTurns == 0 ||
				(input.SourceTokenCount > contextSummaryDefaultSegmentSourceTokens && successfulTurns != 1) {
				return nil, ErrContextSummarySegmentLimit
			}
		} else if err := validateContextSummaryOverviewRange(ctx, tx, input); err != nil {
			return nil, err
		}
		existing, err = insertContextSummary(ctx, tx, input, summaryType)
		if err != nil {
			return nil, err
		}
	} else {
		if contextSummaryInputMatches(input, summaryType, existing) {
			return existing, nil
		}
		if existing.Version != input.ExpectedVersion ||
			existing.CoverageVersion != input.ExpectedCoverageVersion ||
			input.CoverageVersion < existing.CoverageVersion ||
			(summaryType == model.ContextSummaryTypeOverview &&
				input.EndPosition < existing.EndPosition) {
			return nil, ErrContextSummaryConflict
		}
		if summaryType == model.ContextSummaryTypeSegment {
			successfulTurns, err := validateContextSummarySegmentRange(
				ctx,
				tx,
				input,
				existing.ID,
			)
			if err != nil {
				return nil, err
			}
			if successfulTurns == 0 ||
				(input.SourceTokenCount > contextSummaryDefaultSegmentSourceTokens && successfulTurns != 1) {
				return nil, ErrContextSummarySegmentLimit
			}
		} else if err := validateContextSummaryOverviewRange(ctx, tx, input); err != nil {
			return nil, err
		}
		existing, err = updateContextSummary(
			ctx,
			tx,
			input,
			summaryType,
			existing.ID,
			existing.Version,
		)
		if err != nil {
			return nil, err
		}
	}

	return existing, nil
}

// ListPendingSegmentWork 返回待摘要成功范围，并发现旁路的迟到成功重试。
func (r *ContextSummaryRepository) ListPendingSegmentWork(
	ctx context.Context,
	options ContextSummaryScanOptions,
) (ContextSummarySegmentWorkPage, error) {
	options = normalizeContextSummaryScanOptions(options)
	scopes, hasMore, err := r.listActiveContextSummaryScopes(
		ctx,
		options.AfterScopeType,
		options.AfterScopeID,
		options.Limit,
	)
	if err != nil {
		return ContextSummarySegmentWorkPage{}, err
	}
	page := ContextSummarySegmentWorkPage{
		Items:   make([]ContextSummarySegmentWork, 0),
		HasMore: hasMore,
	}
	for _, scope := range scopes {
		items, err := r.listScopePendingSegmentWork(ctx, scope, options)
		if err != nil {
			return ContextSummarySegmentWorkPage{}, err
		}
		page.Items = append(page.Items, items...)
		page.NextScopeType = scope.ScopeType
		if scope.ScopeType == model.ContextSummaryScopeMain {
			page.NextScopeID = scope.ConversationID
		} else {
			page.NextScopeID = scope.SideThreadID
		}
	}
	if len(scopes) == 0 {
		page.NextScopeType = options.AfterScopeType
		page.NextScopeID = options.AfterScopeID
	}
	return page, nil
}

// ListOverviewRebuildCandidates 找出新增约 50 个成功轮或来源迟到的总览。
func (r *ContextSummaryRepository) ListOverviewRebuildCandidates(
	ctx context.Context,
	options ContextSummaryScanOptions,
) (ContextSummaryOverviewWorkPage, error) {
	options = normalizeContextSummaryScanOptions(options)
	scopes, hasMore, err := r.listActiveContextSummaryScopes(
		ctx,
		options.AfterScopeType,
		options.AfterScopeID,
		options.Limit,
	)
	if err != nil {
		return ContextSummaryOverviewWorkPage{}, err
	}
	page := ContextSummaryOverviewWorkPage{
		Items:   make([]ContextSummaryOverviewWork, 0),
		HasMore: hasMore,
	}
	for _, scope := range scopes {
		overview, err := r.GetOverview(ctx, scope)
		if errors.Is(err, ErrContextSummaryNotFound) {
			overview = nil
		} else if err != nil {
			return ContextSummaryOverviewWorkPage{}, err
		}
		snapshot, err := r.loadContextSummarySourceSnapshot(ctx, scope)
		if err != nil {
			return ContextSummaryOverviewWorkPage{}, err
		}
		newTurns := 0
		staleSource := false
		coverageVersion := int64(0)
		endPosition := int64(0)
		expectedVersion := 0
		expectedCoverageVersion := int64(0)
		for _, source := range snapshot.Sources {
			if source.Position > endPosition {
				endPosition = source.Position
			}
			if version := source.UpdatedAt.UnixMicro(); version > coverageVersion {
				coverageVersion = version
			}
			if overview == nil || source.Position > overview.EndPosition {
				newTurns++
				continue
			}
			if source.UpdatedAt.UnixMicro() > overview.CoverageVersion {
				staleSource = true
			}
		}
		if newTurns < options.OverviewRebuildEveryTurns && !staleSource {
			continue
		}
		if len(snapshot.Sources) == 0 || endPosition < 1 || coverageVersion < 1 {
			continue
		}
		if overview != nil {
			expectedVersion = overview.Version
			expectedCoverageVersion = overview.CoverageVersion
		}
		page.Items = append(page.Items, ContextSummaryOverviewWork{
			Scope:                        scope,
			EndPosition:                  endPosition,
			SuccessfulTurnsSinceOverview: newTurns,
			CoverageVersion:              coverageVersion,
			ExpectedVersion:              expectedVersion,
			ExpectedCoverageVersion:      expectedCoverageVersion,
			Rebuild:                      staleSource || newTurns >= options.OverviewRebuildEveryTurns,
		})
	}
	if len(scopes) == 0 {
		page.NextScopeType = options.AfterScopeType
		page.NextScopeID = options.AfterScopeID
	} else {
		lastScope := scopes[len(scopes)-1]
		page.NextScopeType = lastScope.ScopeType
		if lastScope.ScopeType == model.ContextSummaryScopeMain {
			page.NextScopeID = lastScope.ConversationID
		} else {
			page.NextScopeID = lastScope.SideThreadID
		}
	}
	return page, nil
}

func (r *ContextSummaryRepository) listScopePendingSegmentWork(
	ctx context.Context,
	scope ContextSummaryScope,
	options ContextSummaryScanOptions,
) ([]ContextSummarySegmentWork, error) {
	segments, err := r.ListSegments(ctx, scope, 0, 0)
	if err != nil {
		return nil, err
	}
	snapshot, err := r.loadContextSummarySourceSnapshot(ctx, scope)
	if err != nil {
		return nil, err
	}
	if len(snapshot.Sources) == 0 {
		return nil, nil
	}

	work := make([]ContextSummarySegmentWork, 0)
	coveredRanges := make([]model.ContextSummary, 0, len(segments))
	coveredRanges = append(coveredRanges, segments...)
	needsResegmentation := make(map[string]bool, len(segments))

	for _, segment := range segments {
		segmentSources := contextSummarySourcesInRange(
			snapshot.Sources,
			segment.StartPosition,
			segment.EndPosition,
		)
		if len(segmentSources) == 0 {
			continue
		}

		needsRebuild := contextSummaryHasStaleSource(segmentSources, segment.CoverageVersion)
		byteUpperBound := contextSummaryTokenUpperBound(segmentSources)
		if len(segmentSources) > options.SegmentMaxTurns ||
			(byteUpperBound > options.SegmentSourceMaxTokens && len(segmentSources) > 1) {
			needsRebuild = true
			needsResegmentation[segment.ID] = true
		}
		if !needsRebuild {
			continue
		}

		if needsResegmentation[segment.ID] {
			work = append(work, resegmentContextSummarySegment(
				scope,
				segment,
				segmentSources,
				options.SegmentMaxTurns,
				options.SegmentSourceMaxTokens,
			)...)
			continue
		}

		work = append(work, makeContextSummarySegmentWork(
			scope,
			segment.StartPosition,
			segment.EndPosition,
			segmentSources,
			segment.Version,
			segment.CoverageVersion,
			true,
			false,
			contextSummaryTokenUpperBound(segmentSources) >= options.SegmentSourceMaxTokens,
		))
	}

	latestSegment := latestContextSummarySegment(segments)

	checkEvery := options.MainCheckEveryTurns
	if scope.ScopeType == model.ContextSummaryScopeSide {
		checkEvery = options.SideCheckEveryTurns
	}
	if latestSegment != nil && !needsResegmentation[latestSegment.ID] {
		openWork, shouldAppend := extendOpenContextSummarySegment(
			scope,
			*latestSegment,
			snapshot,
			coveredRanges,
			options,
			checkEvery,
		)
		if shouldAppend {
			work = append(work, openWork)
			coveredRanges = append(coveredRanges, model.ContextSummary{
				StartPosition: openWork.StartPosition,
				EndPosition:   openWork.EndPosition,
				SummaryType:   model.ContextSummaryTypeSegment,
			})
		}
	}

	uncovered := make([]ContextSummarySourceTurn, 0)
	for _, source := range snapshot.Sources {
		if !contextSummaryPositionCovered(source.Position, coveredRanges) {
			uncovered = append(uncovered, source)
		}
	}
	for len(uncovered) > 0 {
		group, consumed, tokenBoundaryReached := nextContextSummarySourceGroup(
			uncovered,
			coveredRanges,
			options.SegmentMaxTurns,
			options.SegmentSourceMaxTokens,
		)
		if consumed == 0 {
			break
		}
		uncovered = uncovered[consumed:]
		byteUpperBound := contextSummaryTokenUpperBound(group)
		turnLimitReached := len(group) >= options.SegmentMaxTurns
		tokenLimitReached := tokenBoundaryReached || byteUpperBound >= options.SegmentSourceMaxTokens
		if len(group) < checkEvery && !turnLimitReached && !tokenLimitReached {
			continue
		}
		segmentWork := makeContextSummarySegmentWork(
			scope,
			group[0].Position,
			group[len(group)-1].Position,
			group,
			0,
			0,
			false,
			turnLimitReached,
			tokenLimitReached,
		)
		work = append(work, segmentWork)
		coveredRanges = append(coveredRanges, model.ContextSummary{
			StartPosition: segmentWork.StartPosition,
			EndPosition:   segmentWork.EndPosition,
			SummaryType:   model.ContextSummaryTypeSegment,
		})
	}

	sort.Slice(work, func(i int, j int) bool {
		if work[i].StartPosition == work[j].StartPosition {
			return work[i].EndPosition < work[j].EndPosition
		}
		return work[i].StartPosition < work[j].StartPosition
	})
	return work, nil
}

func extendOpenContextSummarySegment(
	scope ContextSummaryScope,
	segment model.ContextSummary,
	snapshot contextSummarySourceSnapshot,
	coveredRanges []model.ContextSummary,
	options ContextSummaryScanOptions,
	checkEvery int,
) (ContextSummarySegmentWork, bool) {
	segmentSources := contextSummarySourcesInRange(
		snapshot.Sources,
		segment.StartPosition,
		segment.EndPosition,
	)
	if len(segmentSources) == 0 || len(segmentSources) >= options.SegmentMaxTurns {
		return ContextSummarySegmentWork{}, false
	}
	currentByteUpperBound := contextSummaryTokenUpperBound(segmentSources)
	if currentByteUpperBound >= options.SegmentSourceMaxTokens {
		return ContextSummarySegmentWork{}, false
	}
	if contextSummaryHasStaleSource(segmentSources, segment.CoverageVersion) {
		return ContextSummarySegmentWork{}, false
	}

	remainingTurns := options.SegmentMaxTurns - len(segmentSources)
	newSources := make([]ContextSummarySourceTurn, 0, remainingTurns)
	newByteUpperBound := 0
	blockedBySourceLimit := false
	for _, source := range snapshot.Sources {
		if source.Position <= segment.EndPosition ||
			contextSummaryPositionCovered(source.Position, coveredRanges) {
			continue
		}
		if len(newSources) == remainingTurns {
			break
		}
		if currentByteUpperBound+newByteUpperBound+source.TokenUpperBound > options.SegmentSourceMaxTokens {
			blockedBySourceLimit = true
			break
		}
		newSources = append(newSources, source)
		newByteUpperBound += source.TokenUpperBound
		if currentByteUpperBound+newByteUpperBound >= options.SegmentSourceMaxTokens {
			break
		}
	}

	allSources := append(append([]ContextSummarySourceTurn(nil), segmentSources...), newSources...)
	turnLimitReached := len(allSources) >= options.SegmentMaxTurns
	tokenLimitReached := currentByteUpperBound+newByteUpperBound >= options.SegmentSourceMaxTokens
	shouldSummarize := len(newSources) >= checkEvery || turnLimitReached || tokenLimitReached || blockedBySourceLimit
	if !shouldSummarize {
		return ContextSummarySegmentWork{}, false
	}
	endPosition := segment.EndPosition
	if len(newSources) > 0 {
		endPosition = newSources[len(newSources)-1].Position
	}
	if len(allSources) == 0 {
		return ContextSummarySegmentWork{}, false
	}
	return makeContextSummarySegmentWork(
		scope,
		segment.StartPosition,
		endPosition,
		allSources,
		segment.Version,
		segment.CoverageVersion,
		false,
		turnLimitReached,
		tokenLimitReached || blockedBySourceLimit,
	), true
}

func nextContextSummarySourceGroup(
	sources []ContextSummarySourceTurn,
	coveredRanges []model.ContextSummary,
	maxTurns int,
	maxTokenUpperBound int,
) ([]ContextSummarySourceTurn, int, bool) {
	group := make([]ContextSummarySourceTurn, 0, maxTurns)
	tokenUpperBound := 0
	for index, source := range sources {
		if index > 0 && contextSummaryRangeContainsStart(source.Position, sources[0].Position, coveredRanges) {
			return group, index, false
		}
		if len(group) == maxTurns {
			return group, index, false
		}
		if len(group) > 0 && tokenUpperBound+source.TokenUpperBound > maxTokenUpperBound {
			return group, index, true
		}
		group = append(group, source)
		tokenUpperBound += source.TokenUpperBound
		if len(group) == 1 && tokenUpperBound > maxTokenUpperBound {
			return group, index + 1, true
		}
		if len(group) == maxTurns || tokenUpperBound >= maxTokenUpperBound {
			return group, index + 1, tokenUpperBound >= maxTokenUpperBound
		}
	}
	return group, len(group), false
}

func resegmentContextSummarySegment(
	scope ContextSummaryScope,
	segment model.ContextSummary,
	sources []ContextSummarySourceTurn,
	maxTurns int,
	maxTokenUpperBound int,
) []ContextSummarySegmentWork {
	groups := make([][]ContextSummarySourceTurn, 0)
	for remaining := append([]ContextSummarySourceTurn(nil), sources...); len(remaining) > 0; {
		group, consumed, _ := nextContextSummarySourceGroup(remaining, nil, maxTurns, maxTokenUpperBound)
		if consumed == 0 {
			break
		}
		groups = append(groups, group)
		remaining = remaining[consumed:]
	}

	work := make([]ContextSummarySegmentWork, 0, len(groups))
	for index, group := range groups {
		startPosition := group[0].Position
		expectedVersion := 0
		expectedCoverageVersion := int64(0)
		if index == 0 {
			startPosition = segment.StartPosition
			expectedVersion = segment.Version
			expectedCoverageVersion = segment.CoverageVersion
		}
		byteUpperBound := contextSummaryTokenUpperBound(group)
		work = append(work, makeContextSummarySegmentWork(
			scope,
			startPosition,
			group[len(group)-1].Position,
			group,
			expectedVersion,
			expectedCoverageVersion,
			true,
			len(group) >= maxTurns,
			byteUpperBound >= maxTokenUpperBound,
		))
	}
	if len(work) > 1 {
		for index := range work {
			work[index].RebuildGroupID = segment.ID
			work[index].RebuildPartCount = len(work)
		}
	}
	return work
}

func contextSummaryHasStaleSource(
	sources []ContextSummarySourceTurn,
	coverageVersion int64,
) bool {
	for _, source := range sources {
		if source.UpdatedAt.UnixMicro() > coverageVersion {
			return true
		}
	}
	return false
}

func contextSummaryRangeContainsStart(
	position int64,
	groupStart int64,
	ranges []model.ContextSummary,
) bool {
	for _, summary := range ranges {
		if summary.StartPosition > groupStart && summary.StartPosition <= position {
			return true
		}
	}
	return false
}

func (r *ContextSummaryRepository) listActiveContextSummaryScopes(
	ctx context.Context,
	afterScopeType string,
	afterScopeID string,
	limit int,
) ([]ContextSummaryScope, bool, error) {
	rows, err := r.db.Query(
		ctx,
		`WITH scopes AS (
			SELECT 'main'::text AS scope_type, conversation.id::text AS scope_id
			FROM conversations AS conversation
			WHERE conversation.deleted_at IS NULL
			UNION ALL
			SELECT 'side'::text AS scope_type, thread.id::text AS scope_id
			FROM side_threads AS thread
			INNER JOIN conversations AS conversation
				ON conversation.id = thread.conversation_id
			WHERE thread.deleted_at IS NULL
				AND conversation.deleted_at IS NULL
		)
		SELECT scope_type, scope_id
		FROM scopes
		WHERE (scope_type, scope_id) > ($1::text, $2::text)
		ORDER BY scope_type, scope_id
		LIMIT $3`,
		afterScopeType,
		afterScopeID,
		limit+1,
	)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	scopes := make([]ContextSummaryScope, 0)
	hasMore := false
	for rows.Next() {
		var scopeType string
		var scopeID string
		if err := rows.Scan(&scopeType, &scopeID); err != nil {
			return nil, false, err
		}
		if len(scopes) == limit {
			hasMore = true
			break
		}
		scope := ContextSummaryScope{ScopeType: scopeType}
		if scopeType == model.ContextSummaryScopeMain {
			scope.ConversationID = scopeID
		} else {
			scope.SideThreadID = scopeID
		}
		scopes = append(scopes, scope)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return scopes, hasMore, nil
}

func (r *ContextSummaryRepository) loadContextSummarySourceSnapshot(
	ctx context.Context,
	scope ContextSummaryScope,
) (contextSummarySourceSnapshot, error) {
	if err := validateContextSummaryScope(scope); err != nil {
		return contextSummarySourceSnapshot{}, err
	}
	if scope.ScopeType == model.ContextSummaryScopeMain {
		return r.loadMainContextSummarySourceSnapshot(ctx, scope.ConversationID)
	}
	return r.loadSideContextSummarySourceSnapshot(ctx, scope.SideThreadID)
}

func (r *ContextSummaryRepository) loadMainContextSummarySourceSnapshot(
	ctx context.Context,
	conversationID string,
) (contextSummarySourceSnapshot, error) {
	var scopeExists int
	err := r.db.QueryRow(
		ctx,
		`SELECT 1 FROM conversations
		 WHERE id = $1::uuid AND deleted_at IS NULL`,
		conversationID,
	).Scan(&scopeExists)
	if errors.Is(err, pgx.ErrNoRows) {
		return contextSummarySourceSnapshot{}, ErrContextSummaryScopeNotFound
	}
	if err != nil {
		return contextSummarySourceSnapshot{}, err
	}
	rows, err := r.db.Query(
		ctx,
		`WITH attempts AS (
			SELECT
				run.id,
				run.status,
				run.updated_at,
				run.user_message_id,
				run.assistant_message_id,
				ROW_NUMBER() OVER (
					ORDER BY user_message.sequence_number, run.id
				) AS position
			FROM agent_runs AS run
			INNER JOIN messages AS user_message
				ON user_message.id = run.user_message_id
			WHERE run.conversation_id = $1::uuid
				AND run.mode = 'main'
				AND run.user_message_id IS NOT NULL
		)
		SELECT
			attempts.position,
			user_message.content,
			assistant_message.content,
			GREATEST(
				attempts.updated_at,
				user_message.updated_at,
				assistant_message.updated_at
			) AS source_updated_at
		FROM attempts
		INNER JOIN messages AS user_message
			ON user_message.id = attempts.user_message_id
		INNER JOIN messages AS assistant_message
			ON assistant_message.id = attempts.assistant_message_id
		WHERE attempts.status = 'completed'
			AND user_message.role = 'user'
			AND user_message.status = 'completed'
			AND assistant_message.role = 'assistant'
			AND assistant_message.status = 'completed'
			AND char_length(btrim(assistant_message.content)) > 0
		ORDER BY attempts.position`,
		conversationID,
	)
	if err != nil {
		return contextSummarySourceSnapshot{}, err
	}
	defer rows.Close()

	snapshot := contextSummarySourceSnapshot{
		Sources: make([]ContextSummarySourceTurn, 0),
	}
	for rows.Next() {
		var source ContextSummarySourceTurn
		if err := rows.Scan(
			&source.Position,
			&source.UserContent,
			&source.AssistantContent,
			&source.UpdatedAt,
		); err != nil {
			return contextSummarySourceSnapshot{}, err
		}
		source.TokenUpperBound = len([]byte(source.UserContent)) + len([]byte(source.AssistantContent))
		snapshot.Sources = append(snapshot.Sources, source)
	}
	if err := rows.Err(); err != nil {
		return contextSummarySourceSnapshot{}, err
	}
	return snapshot, nil
}

func (r *ContextSummaryRepository) loadSideContextSummarySourceSnapshot(
	ctx context.Context,
	sideThreadID string,
) (contextSummarySourceSnapshot, error) {
	var scopeExists int
	err := r.db.QueryRow(
		ctx,
		`SELECT 1
		 FROM side_threads AS thread
		 WHERE thread.id = $1::uuid
			 AND thread.deleted_at IS NULL`,
		sideThreadID,
	).Scan(&scopeExists)
	if errors.Is(err, pgx.ErrNoRows) {
		return contextSummarySourceSnapshot{}, ErrContextSummaryScopeNotFound
	}
	if err != nil {
		return contextSummarySourceSnapshot{}, err
	}
	rows, err := r.db.Query(
		ctx,
		`SELECT
			interaction.turn_number,
			interaction.question_content,
			interaction.answer_content,
			GREATEST(interaction.updated_at, latest_run.updated_at)
		FROM side_interactions AS interaction
		INNER JOIN side_threads AS thread
			ON thread.id = interaction.side_thread_id
		INNER JOIN conversations AS conversation
			ON conversation.id = thread.conversation_id
		INNER JOIN LATERAL (
			SELECT run.status, run.updated_at
			FROM agent_runs AS run
			WHERE run.side_interaction_id = interaction.id
				AND run.mode = 'side'
			ORDER BY run.created_at DESC, run.id DESC
			LIMIT 1
		) AS latest_run ON latest_run.status = 'completed'
		WHERE interaction.side_thread_id = $1::uuid
			AND thread.deleted_at IS NULL
			AND conversation.deleted_at IS NULL
			AND char_length(btrim(interaction.answer_content)) > 0
		ORDER BY interaction.turn_number`,
		sideThreadID,
	)
	if err != nil {
		return contextSummarySourceSnapshot{}, err
	}
	defer rows.Close()

	snapshot := contextSummarySourceSnapshot{
		Sources: make([]ContextSummarySourceTurn, 0),
	}
	for rows.Next() {
		var source ContextSummarySourceTurn
		if err := rows.Scan(
			&source.Position,
			&source.UserContent,
			&source.AssistantContent,
			&source.UpdatedAt,
		); err != nil {
			return contextSummarySourceSnapshot{}, err
		}
		source.TokenUpperBound = len([]byte(source.UserContent)) + len([]byte(source.AssistantContent))
		snapshot.Sources = append(snapshot.Sources, source)
	}
	if err := rows.Err(); err != nil {
		return contextSummarySourceSnapshot{}, err
	}
	return snapshot, nil
}

func validateContextSummarySegmentRange(
	ctx context.Context,
	tx pgx.Tx,
	input ContextSummaryWriteInput,
	existingID string,
) (int, error) {
	where, scopeID, err := contextSummaryScopeWhere(input.Scope, "summary")
	if err != nil {
		return 0, err
	}
	var overlaps bool
	err = tx.QueryRow(
		ctx,
		`SELECT EXISTS (
			SELECT 1
			FROM context_summaries AS summary
			WHERE `+where+`
				AND summary.summary_type = 'segment'
				AND ($4 = '' OR summary.id <> $4::uuid)
				AND summary.start_position <= $3
				AND summary.end_position >= $2
		)`,
		scopeID,
		input.StartPosition,
		input.EndPosition,
		existingID,
	).Scan(&overlaps)
	if err != nil {
		return 0, err
	}
	if overlaps {
		return 0, ErrContextSummaryConflict
	}
	successfulTurns, err := validateContextSummarySourceRange(ctx, tx, input)
	if err != nil {
		return 0, err
	}
	if successfulTurns > contextSummaryDefaultSegmentMaxTurns {
		return 0, ErrContextSummarySegmentLimit
	}
	return successfulTurns, nil
}

func validateContextSummaryOverviewRange(
	ctx context.Context,
	tx pgx.Tx,
	input ContextSummaryWriteInput,
) error {
	_, err := validateContextSummarySourceRange(ctx, tx, input)
	return err
}

func validateContextSummarySourceRange(
	ctx context.Context,
	tx pgx.Tx,
	input ContextSummaryWriteInput,
) (int, error) {
	var highWaterPosition int64
	var successfulTurns int
	var maxCoverageVersion int64
	var err error
	if input.Scope.ScopeType == model.ContextSummaryScopeMain {
		err = tx.QueryRow(
			ctx,
			`WITH attempts AS (
				SELECT
					run.status,
					run.updated_at,
					run.user_message_id,
					run.assistant_message_id,
					ROW_NUMBER() OVER (
						ORDER BY user_message.sequence_number, run.id
					) AS position
				FROM agent_runs AS run
				INNER JOIN messages AS user_message
					ON user_message.id = run.user_message_id
				WHERE run.conversation_id = $1::uuid
					AND run.mode = 'main'
					AND run.user_message_id IS NOT NULL
			), valid_sources AS (
				SELECT
					attempts.position,
					GREATEST(
						attempts.updated_at,
						user_message.updated_at,
						assistant_message.updated_at
					) AS updated_at
				FROM attempts
				INNER JOIN messages AS user_message
					ON user_message.id = attempts.user_message_id
				INNER JOIN messages AS assistant_message
					ON assistant_message.id = attempts.assistant_message_id
				WHERE attempts.status = 'completed'
					AND user_message.role = 'user'
					AND user_message.status = 'completed'
					AND assistant_message.role = 'assistant'
					AND assistant_message.status = 'completed'
					AND char_length(btrim(assistant_message.content)) > 0
			)
			SELECT
				(SELECT COUNT(*) FROM attempts),
				COUNT(*)::integer,
				COALESCE(MAX((EXTRACT(EPOCH FROM valid_sources.updated_at) * 1000000)::bigint), 1)
			FROM valid_sources
			WHERE valid_sources.position BETWEEN $2 AND $3`,
			input.Scope.ConversationID,
			input.StartPosition,
			input.EndPosition,
		).Scan(&highWaterPosition, &successfulTurns, &maxCoverageVersion)
	} else {
		err = tx.QueryRow(
			ctx,
			`SELECT
				GREATEST(thread.next_turn_number - 1, 0),
				COUNT(interaction.id) FILTER (
					WHERE latest_run.status = 'completed'
						AND char_length(btrim(interaction.answer_content)) > 0
				)::integer,
				COALESCE(
					MAX((EXTRACT(EPOCH FROM GREATEST(interaction.updated_at, latest_run.updated_at)) * 1000000)::bigint)
						FILTER (
							WHERE latest_run.status = 'completed'
								AND char_length(btrim(interaction.answer_content)) > 0
						),
					1
				)
			 FROM side_threads AS thread
			 LEFT JOIN side_interactions AS interaction
				 ON interaction.side_thread_id = thread.id
				 AND interaction.turn_number BETWEEN $2 AND $3
			 LEFT JOIN LATERAL (
				 SELECT run.status, run.updated_at
				 FROM agent_runs AS run
				 WHERE run.side_interaction_id = interaction.id
					 AND run.mode = 'side'
				 ORDER BY run.created_at DESC, run.id DESC
				 LIMIT 1
			 ) AS latest_run ON TRUE
			 WHERE thread.id = $1::uuid
			 GROUP BY thread.next_turn_number`,
			input.Scope.SideThreadID,
			input.StartPosition,
			input.EndPosition,
		).Scan(&highWaterPosition, &successfulTurns, &maxCoverageVersion)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) && input.Scope.ScopeType == model.ContextSummaryScopeSide {
			return 0, ErrContextSummaryScopeNotFound
		}
		return 0, err
	}
	if input.EndPosition > highWaterPosition || successfulTurns == 0 ||
		input.CoverageVersion > maxCoverageVersion {
		return 0, ErrContextSummaryRangeInvalid
	}
	return successfulTurns, nil
}

func lockContextSummaryScope(
	ctx context.Context,
	tx pgx.Tx,
	scope ContextSummaryScope,
) (cache.ContextCacheScope, error) {
	if scope.ScopeType == model.ContextSummaryScopeMain {
		var userID string
		err := tx.QueryRow(
			ctx,
			`SELECT user_id::text
			 FROM conversations
			 WHERE id = $1::uuid AND deleted_at IS NULL
			 FOR UPDATE`,
			scope.ConversationID,
		).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return cache.ContextCacheScope{}, ErrContextSummaryScopeNotFound
		}
		return cache.ContextCacheScope{
			Kind:           cache.ContextCacheKindMainOverview,
			UserID:         userID,
			ConversationID: scope.ConversationID,
		}, err
	}

	var userID string
	var conversationID string
	err := tx.QueryRow(
		ctx,
		`SELECT conversation.user_id::text, conversation.id::text
		 FROM side_threads AS thread
		 INNER JOIN conversations AS conversation
			 ON conversation.id = thread.conversation_id
		 WHERE thread.id = $1::uuid
			 AND thread.deleted_at IS NULL
			 AND conversation.deleted_at IS NULL
		 FOR UPDATE OF thread`,
		scope.SideThreadID,
	).Scan(&userID, &conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return cache.ContextCacheScope{}, ErrContextSummaryScopeNotFound
	}
	return cache.ContextCacheScope{
		Kind:           cache.ContextCacheKindSideOverview,
		UserID:         userID,
		ConversationID: conversationID,
		SideThreadID:   scope.SideThreadID,
	}, err
}

func getContextSummaryForWrite(
	ctx context.Context,
	queryer contextSummaryQueryer,
	scope ContextSummaryScope,
	summaryType string,
	startPosition int64,
) (*model.ContextSummary, error) {
	where, scopeID, err := contextSummaryScopeWhere(scope, "summary")
	if err != nil {
		return nil, err
	}
	query := contextSummarySelect + " WHERE " + where +
		" AND summary.summary_type = $2"
	args := []any{scopeID, summaryType}
	if summaryType == model.ContextSummaryTypeSegment {
		query += " AND summary.start_position = $3"
		args = append(args, startPosition)
	}
	query += " FOR UPDATE"
	return scanContextSummary(queryer.QueryRow(ctx, query, args...))
}

func insertContextSummary(
	ctx context.Context,
	tx pgx.Tx,
	input ContextSummaryWriteInput,
	summaryType string,
) (*model.ContextSummary, error) {
	var query string
	var args []any
	if input.Scope.ScopeType == model.ContextSummaryScopeMain {
		query = `INSERT INTO context_summaries (
			scope_type, conversation_id, summary_type, start_position, end_position,
			content, source_token_count, summary_token_count, embedding,
		embedding_model, embedding_version, coverage_version
		) VALUES (
			'main', $1::uuid, $2, $3, $4, $5, $6, $7, $8::vector, $9, $10, $11
		) RETURNING ` + contextSummaryReturningColumns
		args = []any{
			input.Scope.ConversationID,
			summaryType,
			input.StartPosition,
			input.EndPosition,
			input.Content,
			input.SourceTokenCount,
			input.SummaryTokenCount,
			contextSummaryEmbeddingValue(input.Embedding),
			input.EmbeddingModel,
			input.EmbeddingVersion,
			input.CoverageVersion,
		}
	} else {
		query = `INSERT INTO context_summaries (
			scope_type, side_thread_id, summary_type, start_position, end_position,
			content, source_token_count, summary_token_count, embedding,
			embedding_model, embedding_version, coverage_version
		) VALUES (
			'side', $1::uuid, $2, $3, $4, $5, $6, $7, $8::vector, $9, $10, $11
		) RETURNING ` + contextSummaryReturningColumns
		args = []any{
			input.Scope.SideThreadID,
			summaryType,
			input.StartPosition,
			input.EndPosition,
			input.Content,
			input.SourceTokenCount,
			input.SummaryTokenCount,
			contextSummaryEmbeddingValue(input.Embedding),
			input.EmbeddingModel,
			input.EmbeddingVersion,
			input.CoverageVersion,
		}
	}
	return scanContextSummary(tx.QueryRow(ctx, query, args...))
}

func updateContextSummary(
	ctx context.Context,
	tx pgx.Tx,
	input ContextSummaryWriteInput,
	summaryType string,
	id string,
	expectedVersion int,
) (*model.ContextSummary, error) {
	where, scopeID, err := contextSummaryScopeWhere(input.Scope, "summary")
	if err != nil {
		return nil, err
	}
	query := `UPDATE context_summaries AS summary
		SET start_position = $3,
			end_position = $4,
			content = $5,
			source_token_count = $6,
			summary_token_count = $7,
			embedding = $8::vector,
			embedding_model = $9,
			embedding_version = $10,
			coverage_version = $11,
			version = summary.version + 1,
			updated_at = GREATEST(NOW(), summary.updated_at + INTERVAL '1 microsecond')
		WHERE ` + where + `
			AND summary.id = $2::uuid
			AND summary.summary_type = $12
			AND summary.version = $13
		RETURNING ` + contextSummaryReturningColumns
	return scanContextSummary(tx.QueryRow(
		ctx,
		query,
		scopeID,
		id,
		input.StartPosition,
		input.EndPosition,
		input.Content,
		input.SourceTokenCount,
		input.SummaryTokenCount,
		contextSummaryEmbeddingValue(input.Embedding),
		input.EmbeddingModel,
		input.EmbeddingVersion,
		input.CoverageVersion,
		summaryType,
		expectedVersion,
	))
}

func validateContextSummaryWriteInput(
	input ContextSummaryWriteInput,
) error {
	if input.StartPosition < 1 || input.EndPosition < input.StartPosition ||
		len(input.Content) == 0 || len(input.Content) > 60_000 ||
		input.SourceTokenCount < 0 || input.SummaryTokenCount < 0 ||
		input.CoverageVersion < 1 || input.ExpectedVersion < 0 ||
		input.ExpectedCoverageVersion < 0 {
		return ErrContextSummaryScopeInvalid
	}
	if len(input.Embedding) == 0 {
		if input.EmbeddingModel != nil || input.EmbeddingVersion != nil {
			return ErrContextSummaryScopeInvalid
		}
		return nil
	}
	if len(input.Embedding) != contextSummaryEmbeddingDimensions ||
		input.EmbeddingModel == nil || input.EmbeddingVersion == nil ||
		strings.TrimSpace(*input.EmbeddingModel) == "" ||
		strings.TrimSpace(*input.EmbeddingVersion) == "" ||
		utf8.RuneCountInString(*input.EmbeddingModel) > 100 ||
		utf8.RuneCountInString(*input.EmbeddingVersion) > 100 {
		return ErrContextSummaryScopeInvalid
	}
	return nil
}

func validateContextSummaryScope(
	scope ContextSummaryScope,
) error {
	if scope.ScopeType == model.ContextSummaryScopeMain &&
		scope.ConversationID != "" && scope.SideThreadID == "" {
		return nil
	}
	if scope.ScopeType == model.ContextSummaryScopeSide &&
		scope.SideThreadID != "" && scope.ConversationID == "" {
		return nil
	}
	return ErrContextSummaryScopeInvalid
}

func contextSummaryScopeWhere(
	scope ContextSummaryScope,
	alias string,
) (string, string, error) {
	if err := validateContextSummaryScope(scope); err != nil {
		return "", "", err
	}
	if scope.ScopeType == model.ContextSummaryScopeMain {
		return alias + ".conversation_id = $1::uuid", scope.ConversationID, nil
	}
	return alias + ".side_thread_id = $1::uuid", scope.SideThreadID, nil
}

func contextSummaryEmbeddingValue(
	embedding []float32,
) any {
	if len(embedding) == 0 {
		return nil
	}
	return pgvector.NewVector(embedding).String()
}

const contextSummarySelect = `SELECT
	summary.id::text,
	summary.scope_type,
	summary.conversation_id::text,
	summary.side_thread_id::text,
	summary.summary_type,
	summary.start_position,
	summary.end_position,
	summary.content,
	summary.source_token_count,
	summary.summary_token_count,
	summary.embedding::text,
	summary.embedding_model,
	summary.embedding_version,
	summary.coverage_version,
	summary.version,
	summary.created_at,
	summary.updated_at
FROM context_summaries AS summary`

const contextSummaryReturningColumns = `
	id::text, scope_type, conversation_id::text, side_thread_id::text,
	summary_type, start_position, end_position, content, source_token_count,
	summary_token_count, embedding::text, embedding_model, embedding_version,
	coverage_version, version, created_at, updated_at`

type contextSummaryScanner interface {
	Scan(dest ...any) error
}

func scanContextSummary(
	row contextSummaryScanner,
) (*model.ContextSummary, error) {
	var summary model.ContextSummary
	var embeddingText *string
	err := row.Scan(
		&summary.ID,
		&summary.ScopeType,
		&summary.ConversationID,
		&summary.SideThreadID,
		&summary.SummaryType,
		&summary.StartPosition,
		&summary.EndPosition,
		&summary.Content,
		&summary.SourceTokenCount,
		&summary.SummaryTokenCount,
		&embeddingText,
		&summary.EmbeddingModel,
		&summary.EmbeddingVersion,
		&summary.CoverageVersion,
		&summary.Version,
		&summary.CreatedAt,
		&summary.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if embeddingText != nil {
		var embedding pgvector.Vector
		if err := embedding.Parse(*embeddingText); err != nil {
			return nil, err
		}
		summary.Embedding = embedding.Slice()
	}
	return &summary, nil
}

func contextSummaryInputMatches(
	input ContextSummaryWriteInput,
	summaryType string,
	existing *model.ContextSummary,
) bool {
	if existing == nil ||
		existing.ScopeType != input.Scope.ScopeType ||
		existing.SummaryType != summaryType ||
		existing.StartPosition != input.StartPosition ||
		existing.EndPosition != input.EndPosition ||
		existing.Content != input.Content ||
		existing.SourceTokenCount != input.SourceTokenCount ||
		existing.SummaryTokenCount != input.SummaryTokenCount ||
		existing.CoverageVersion != input.CoverageVersion ||
		!contextSummaryOptionalStringEqual(existing.EmbeddingModel, input.EmbeddingModel) ||
		!contextSummaryOptionalStringEqual(existing.EmbeddingVersion, input.EmbeddingVersion) ||
		len(existing.Embedding) != len(input.Embedding) {
		return false
	}
	for index := range existing.Embedding {
		if existing.Embedding[index] != input.Embedding[index] {
			return false
		}
	}
	return true
}

func contextSummaryOptionalStringEqual(
	left *string,
	right *string,
) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func contextSummarySourcesInRange(
	sources []ContextSummarySourceTurn,
	startPosition int64,
	endPosition int64,
) []ContextSummarySourceTurn {
	result := make([]ContextSummarySourceTurn, 0)
	for _, source := range sources {
		if source.Position >= startPosition && source.Position <= endPosition {
			result = append(result, source)
		}
	}
	return result
}

func contextSummaryTokenUpperBound(
	sources []ContextSummarySourceTurn,
) int {
	total := 0
	for _, source := range sources {
		total += source.TokenUpperBound
	}
	return total
}

func contextSummaryMaxCoverageVersion(
	sources []ContextSummarySourceTurn,
) int64 {
	var coverageVersion int64
	for _, source := range sources {
		if version := source.UpdatedAt.UnixMicro(); version > coverageVersion {
			coverageVersion = version
		}
	}
	if coverageVersion < 1 {
		return 1
	}
	return coverageVersion
}

func makeContextSummarySegmentWork(
	scope ContextSummaryScope,
	startPosition int64,
	endPosition int64,
	sources []ContextSummarySourceTurn,
	expectedVersion int,
	expectedCoverageVersion int64,
	rebuild bool,
	successfulTurnLimitReached bool,
	sourceTokenLimitReached bool,
) ContextSummarySegmentWork {
	copiedSources := append([]ContextSummarySourceTurn(nil), sources...)
	return ContextSummarySegmentWork{
		Scope:                      scope,
		StartPosition:              startPosition,
		EndPosition:                endPosition,
		Sources:                    copiedSources,
		SuccessfulTurnCount:        len(copiedSources),
		SourceTokenUpperBound:      contextSummaryTokenUpperBound(copiedSources),
		CoverageVersion:            contextSummaryMaxCoverageVersion(copiedSources),
		ExpectedVersion:            expectedVersion,
		ExpectedCoverageVersion:    expectedCoverageVersion,
		Rebuild:                    rebuild,
		SuccessfulTurnLimitReached: successfulTurnLimitReached,
		SourceTokenLimitReached:    sourceTokenLimitReached,
	}
}

func contextSummaryPositionCovered(
	position int64,
	ranges []model.ContextSummary,
) bool {
	for _, summary := range ranges {
		if position >= summary.StartPosition && position <= summary.EndPosition {
			return true
		}
	}
	return false
}

func latestContextSummarySegment(
	segments []model.ContextSummary,
) *model.ContextSummary {
	if len(segments) == 0 {
		return nil
	}
	latest := segments[0]
	for _, segment := range segments[1:] {
		if segment.EndPosition > latest.EndPosition {
			latest = segment
		}
	}
	return &latest
}

func normalizeContextSummaryScanOptions(
	options ContextSummaryScanOptions,
) ContextSummaryScanOptions {
	if options.MainCheckEveryTurns <= 0 {
		options.MainCheckEveryTurns = contextSummaryDefaultMainCheckEveryTurns
	}
	if options.SideCheckEveryTurns <= 0 {
		options.SideCheckEveryTurns = contextSummaryDefaultSideCheckEveryTurns
	}
	if options.SegmentMaxTurns <= 0 {
		options.SegmentMaxTurns = contextSummaryDefaultSegmentMaxTurns
	} else if options.SegmentMaxTurns > contextSummaryDefaultSegmentMaxTurns {
		options.SegmentMaxTurns = contextSummaryDefaultSegmentMaxTurns
	}
	if options.SegmentSourceMaxTokens <= 0 {
		options.SegmentSourceMaxTokens = contextSummaryDefaultSegmentSourceTokens
	} else if options.SegmentSourceMaxTokens > contextSummaryDefaultSegmentSourceTokens {
		options.SegmentSourceMaxTokens = contextSummaryDefaultSegmentSourceTokens
	}
	if options.OverviewRebuildEveryTurns <= 0 {
		options.OverviewRebuildEveryTurns = contextSummaryDefaultOverviewEveryTurns
	}
	if options.Limit <= 0 {
		options.Limit = contextSummaryDefaultScanLimit
	}
	return options
}
