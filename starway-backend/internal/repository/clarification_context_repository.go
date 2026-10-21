package repository

import (
	"context"
	"errors"

	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 通用补问来源读取的固定错误。它们与"创建继续运行"共用同一批对外码：
// 调用方无法据此区分"记录不存在"与"存在但无权访问"。
var (
	// ErrClarificationChainCycle 表示来源链出现环。
	ErrClarificationChainCycle = errors.New("clarification chain cycle")

	// ErrClarificationChainTooDeep 表示必要引用超过协议上限。
	ErrClarificationChainTooDeep = errors.New("clarification chain too deep")

	// ErrClarificationChainOutOfContext 表示链上必要消息不在本次历史窗口内。
	//
	// 这一条**不是**"再试一次就能过"的临时错误：它是"必要来源会被截断"的
	// 确定性拒绝，因此整体拒绝而不是截断后继续。
	ErrClarificationChainOutOfContext = errors.New("clarification chain out of context")
)

// MaxContinuationRequiredMessageIDs 与协议上限保持一致（32）。
//
// 它是**引用数量**上限，不等于"完整请求能容纳这么多轮历史"：
// 实际可用轮数还受 history_turn_limit 与中间插入的其它已完成轮次挤压。
const MaxContinuationRequiredMessageIDs = 32

// 来源链读取的**自身期限**：即使调用方没有给更短的截止，读取与事务收口也都有界。
const (
	continuationLoadTimeout   = 5 * time.Second
	continuationWindowTimeout = 3 * time.Second
)

// ContinuationChainEntry 是来源链上的一跳（由新到旧逐跳收集）。
type ContinuationChainEntry struct {
	RunID string

	UserMessageID string

	AssistantMessageID string

	UserSequence int64

	AssistantSequence int64

	// AnswerContent 是这一跳里用户给出的补充正文。
	AnswerContent string

	// ClarificationContent 是这一跳运行给出的通用补问正文。
	ClarificationContent string
}

// ContinuationSourceFacts 是**只读的来源链事实**，不包含本次补充。
//
// 本次补充由调用方从**已创建运行的权威用户消息**取得（`GetRuntimeContext` 的
// Turn.UserMessage.Content），不在这里产出：来源读取只回答"这次运行是从哪来的"。
type ContinuationSourceFacts struct {
	SourceRunID string

	// SourceMessageID 是来源运行的**用户消息**编号（原题消息）。
	SourceMessageID string

	// SourceQuestionContent 是**链首**运行的用户消息正文（原题逐字）。
	SourceQuestionContent string

	// ClarificationQuestion 是来源运行的权威助手消息正文（被回复的补问逐字）。
	ClarificationQuestion string

	// ChainEntries 由新到旧。
	ChainEntries []ContinuationChainEntry

	// RequiredMessageIDs 是链上全部必要消息编号，按消息序号升序、去重。
	RequiredMessageIDs []string
}

// ClarificationContextRepository 读取通用补问的权威来源链。
type ClarificationContextRepository struct {
	db *pgxpool.Pool
}

// NewClarificationContextRepository 复用现有连接池，不新建第二套连接。
func NewClarificationContextRepository(db *pgxpool.Pool) *ClarificationContextRepository {
	return &ClarificationContextRepository{db: db}
}

// LoadContinuationSource 在**有界 `REPEATABLE READ, READ ONLY` 事务**内读取来源链。
//
// 为什么是只读事务而不是"和创建一样加锁"：读取阶段只做归属与状态核对，不需要
// 写；而 `lockOwnedConversation` 会执行 `FOR UPDATE`，在 READ ONLY 事务里是被
// 禁止的。链上**每一次**查询都走同一个事务，因此是同一个快照，而不是默认的
// READ COMMITTED 逐条读。
//
// 权威判定仍在**创建继续运行的写事务**里（加锁复核）；这里是它的前置读取与
// 请求构造依据。
func (r *ClarificationContextRepository) LoadContinuationSource(
	ctx context.Context,
	userID string,
	conversationID string,
	sourceRunID string,
	maxRefs int,
) (*ContinuationSourceFacts, error) {
	if maxRefs < 1 || maxRefs > MaxContinuationRequiredMessageIDs {
		return nil, ErrClarificationChainTooDeep
	}

	// 自身期限：即使调用方没有给更短的截止，读取与事务收口也都有界。
	loadCtx, cancelLoad := context.WithTimeout(ctx, continuationLoadTimeout)
	defer cancelLoad()
	ctx = loadCtx

	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	// ① URL 聊天会话必须属于当前用户且未软删除（普通 SELECT，不加锁）。
	var conversationOwned bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (
	SELECT 1 FROM conversations
	WHERE id = $1::uuid AND user_id = $2::uuid AND deleted_at IS NULL
)`, conversationID, userID).Scan(&conversationOwned); err != nil {
		return nil, err
	}
	if !conversationOwned {
		return nil, ErrClarificationSourceInvalid
	}

	facts := &ContinuationSourceFacts{SourceRunID: sourceRunID}
	visited := make(map[string]struct{})
	// 回溯方向：从新到旧，用户消息序号必须**严格递减**。
	predecessorUserSequence := int64(0)
	currentRunID := sourceRunID
	firstHop := true

	for {
		if _, seen := visited[currentRunID]; seen {
			return nil, ErrClarificationChainCycle
		}
		visited[currentRunID] = struct{}{}

		entry, sourceOfRun, err := loadContinuationHop(ctx, tx, currentRunID, conversationID)
		if err != nil {
			return nil, err
		}

		if !firstHop && entry.UserSequence >= predecessorUserSequence {
			// 反向序号同样说明链非法（环或错接），受控拒绝。
			return nil, ErrClarificationChainCycle
		}
		predecessorUserSequence = entry.UserSequence

		facts.ChainEntries = append(facts.ChainEntries, *entry)
		if len(facts.ChainEntries)*2 > maxRefs {
			return nil, ErrClarificationChainTooDeep
		}

		if firstHop {
			facts.SourceMessageID = entry.UserMessageID
			facts.ClarificationQuestion = entry.ClarificationContent
		}

		if sourceOfRun == nil || *sourceOfRun == "" {
			// 链首：它的用户消息就是原题。
			facts.SourceQuestionContent = entry.AnswerContent
			break
		}
		currentRunID = *sourceOfRun
		firstHop = false
	}

	// RequiredMessageIDs：按消息序号升序、去重。
	collect := make([]numberedMessage, 0, len(facts.ChainEntries)*2)
	for _, entry := range facts.ChainEntries {
		collect = append(collect,
			numberedMessage{id: entry.UserMessageID, sequence: entry.UserSequence},
			numberedMessage{id: entry.AssistantMessageID, sequence: entry.AssistantSequence},
		)
	}
	sortNumberedMessages(collect)
	seen := make(map[string]struct{}, len(collect))
	for _, message := range collect {
		if _, duplicate := seen[message.id]; duplicate {
			continue
		}
		seen[message.id] = struct{}{}
		facts.RequiredMessageIDs = append(facts.RequiredMessageIDs, message.id)
	}
	if len(facts.RequiredMessageIDs) > maxRefs {
		return nil, ErrClarificationChainTooDeep
	}
	return facts, nil
}

// loadContinuationHop 读取一跳：运行、两条消息与其正文。
func loadContinuationHop(
	ctx context.Context,
	tx pgx.Tx,
	runID string,
	conversationID string,
) (*ContinuationChainEntry, *string, error) {
	// 每跳都要核对到**关联**层面，不能靠"数据库 CHECK 已经保证了"：
	//   - 两条消息都必须属于**来源会话**（不是只看 id 能连上）；
	//   - 角色与状态必须正确；
	//   - `authoritative_message_id` 必须**就是**这一跳的权威助手消息。
	const query = `
		SELECT
			run.source_run_id::text,
			user_message.id::text,
			user_message.sequence_number,
			user_message.content,
			assistant_message.id::text,
			assistant_message.sequence_number,
			assistant_message.content
		FROM agent_runs AS run
		INNER JOIN messages AS user_message
			ON user_message.id = run.user_message_id
			AND user_message.conversation_id = run.conversation_id
			AND user_message.status = 'completed'
			AND user_message.role = 'user'
		INNER JOIN messages AS assistant_message
			ON assistant_message.id = run.assistant_message_id
			AND assistant_message.conversation_id = run.conversation_id
			AND assistant_message.status = 'completed'
			AND assistant_message.role = 'assistant'
		WHERE run.id = $1::uuid
			AND run.conversation_id = $2::uuid
			AND run.mode = 'main'
			AND run.status = 'completed'
			AND run.result_kind = 'clarification'
			AND run.authoritative_message_id IS NOT NULL
			AND run.authoritative_message_id = assistant_message.id
	`

	var sourceRunID *string
	var entry ContinuationChainEntry
	err := tx.QueryRow(ctx, query, runID, conversationID).Scan(
		&sourceRunID,
		&entry.UserMessageID,
		&entry.UserSequence,
		&entry.AnswerContent,
		&entry.AssistantMessageID,
		&entry.AssistantSequence,
		&entry.ClarificationContent,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 不存在、越权、跨会话、非完成、非通用补问：统一不可用，不泄露原因。
		return nil, nil, ErrClarificationSourceInvalid
	}
	if err != nil {
		return nil, nil, err
	}
	entry.RunID = runID
	return &entry, sourceRunID, nil
}

// numberedMessage 是"消息编号 + 会话内序号"的成对事实。
type numberedMessage struct {
	id       string
	sequence int64
}

// sortNumberedMessages 按序号升序、同序号按编号稳定排序（插入排序，n ≤ 64）。
func sortNumberedMessages(messages []numberedMessage) {
	for i := 1; i < len(messages); i++ {
		for j := i; j > 0; j-- {
			left, right := messages[j-1], messages[j]
			if left.sequence < right.sequence ||
				(left.sequence == right.sequence && left.id <= right.id) {
				break
			}
			messages[j-1], messages[j] = right, left
		}
	}
}

// VerifyContinuationWindow 核对必要引用是否落在本次请求**实际会加载**的
// 历史窗口内。
//
// 选取语义与 Python `runtime_context_repository._load_main_history` 的 **PG 兜底
// 分支**一致：当前会话里**最近 N 个已完成的 main 运行**（用户/助手消息均完成、
// 序号小于 before_sequence），按用户消息序号倒序、run.id 倒序取前 N 个。
//
// 它只是**尽力**核对：Python 命中热缓存时可能与本查询不一致，因此权威保证仍是
// Python 在解析必要引用时的硬拒绝（`required_source_missing`），调用方把它映射成
// 同一个 ErrClarificationChainOutOfContext。**不扩窗、不截断、不改协议。**
func (r *ClarificationContextRepository) VerifyContinuationWindow(
	ctx context.Context,
	userID string,
	conversationID string,
	beforeSequence int64,
	historyTurnLimit int,
	requiredMessageIDs []string,
) error {
	if len(requiredMessageIDs) == 0 {
		return nil
	}
	if historyTurnLimit < 1 {
		return ErrClarificationChainOutOfContext
	}

	// 窗口选取需要**自己的**期限，且与会话归属/未删除、消息与会话关联一起核对。
	windowCtx, cancelWindow := context.WithTimeout(ctx, continuationWindowTimeout)
	defer cancelWindow()

	rows, err := r.db.Query(windowCtx, `
		SELECT user_message.id::text, assistant_message.id::text
		FROM agent_runs AS run
		INNER JOIN conversations AS conversation
			ON conversation.id = run.conversation_id
			AND conversation.id = $1::uuid
			AND conversation.user_id = $4::uuid
			AND conversation.deleted_at IS NULL
		INNER JOIN messages AS user_message
			ON user_message.id = run.user_message_id
			AND user_message.conversation_id = conversation.id
			AND user_message.status = 'completed'
			AND user_message.role = 'user'
		INNER JOIN messages AS assistant_message
			ON assistant_message.id = run.assistant_message_id
			AND assistant_message.conversation_id = conversation.id
			AND assistant_message.status = 'completed'
			AND assistant_message.role = 'assistant'
		WHERE run.conversation_id = $1::uuid
			AND run.mode = 'main'
			AND run.status = 'completed'
			AND user_message.sequence_number < $2
		ORDER BY user_message.sequence_number DESC, run.id DESC
		LIMIT $3`,
		conversationID, beforeSequence, historyTurnLimit, userID)
	if err != nil {
		return err
	}
	defer rows.Close()

	window := make(map[string]struct{}, historyTurnLimit*2)
	for rows.Next() {
		var userMessageID, assistantMessageID string
		if err := rows.Scan(&userMessageID, &assistantMessageID); err != nil {
			return err
		}
		window[userMessageID] = struct{}{}
		window[assistantMessageID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, required := range requiredMessageIDs {
		if _, ok := window[required]; !ok {
			return ErrClarificationChainOutOfContext
		}
	}
	return nil
}
