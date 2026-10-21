package repository

import (
	"bytes"           // 精确比较上传指纹与视觉来源指纹的 32 字节摘要。
	"context"         // 传递数据库请求的取消信号和超时。
	"crypto/sha256"   // 计算视觉来源指纹的 SHA-256 摘要。
	"encoding/binary" // 按固定宽度大端编码指纹里的整数与长度前缀。
	"encoding/json"   // 校验并读回分析对象 JSON。
	"errors"          // 定义并识别可由上层判断的仓储错误。
	"io"              // 判断 JSON 值之后是否还有多余内容。
	"sort"            // 复制后按 UUID 升序取得固定行锁顺序。
	"strings"         // 规范化有界文本输入。
	"time"            // 只表达相对周期与模型时间，不决定任何持久化事实。
	"unicode/utf8"    // 按字符计数，与迁移里的 char_length 口径一致。

	"github.com/google/uuid"          // 访问数据库前校验图片与用户编号。
	"github.com/jackc/pgx/v5"         // 使用 PostgreSQL 事务、行锁和无记录错误。
	"github.com/jackc/pgx/v5/pgconn"  // 按 SQLSTATE 和约束名映射稳定错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回图片领域模型。
)

var (
	// ErrAIImageNotFound 表示图片或上传请求不存在，或者当前用户不是所有者。
	// 不存在与越权共用同一个错误，避免形成所有权枚举侧信道。
	ErrAIImageNotFound = errors.New("ai image not found")

	// ErrInvalidAIImageInput 表示编号、元数据、摘要长度、周期或列表明显非法。
	// 这类输入在访问数据库之前就被拒绝。
	ErrInvalidAIImageInput = errors.New("invalid ai image input")

	// ErrAIImageUploadRequestConflict 表示同一用户、同一上传请求编号对应不同
	// 文件指纹。文件展示名与候选对象键不参与指纹，因此不会触发这个错误。
	ErrAIImageUploadRequestConflict = errors.New("ai image upload request conflict")

	// ErrAIImageObjectKeyConflict 表示随机对象键与现有非空对象键冲突。仓储不会
	// 删除任何对象：落败上传产生的对象由上层按错误类型自行清理。
	ErrAIImageObjectKeyConflict = errors.New("ai image object key conflict")

	// ErrAIImageInUse 表示图片已被消息引用，不能进入用户删除流程。
	ErrAIImageInUse = errors.New("ai image in use")

	// ErrAIImageExpired 表示锁定绑定时数据库时间已经不早于到期时间。
	ErrAIImageExpired = errors.New("ai image expired")

	// ErrAIImageNotBindable 表示状态不是 ready，包括 delete_pending、deleting
	// 和 deleted。
	ErrAIImageNotBindable = errors.New("ai image not bindable")

	// ErrAIImageStateConflict 表示单行状态或乐观版本不符合迁移要求。
	ErrAIImageStateConflict = errors.New("ai image state conflict")

	// ErrAIImageCleanupNotDue 表示记录仍未到清理时间，不能开始删除。
	ErrAIImageCleanupNotDue = errors.New("ai image cleanup not due")

	// ErrAIImageCreateResultUncertain 表示新图片记录已经执行写入，但提交返回
	// 错误，无法确认数据库最终结果。
	//
	// 上层遇到这个错误时不得立即删除本次上传产生的对象：该记录可能已经落库，
	// 甚至已被其他并发流程引用，只能保留对象并等待使用同一上传请求编号回查，
	// 或者交给后续的孤儿扫描回收。错误不包装也不暴露底层连接错误文本。
	ErrAIImageCreateResultUncertain = errors.New("ai image create result uncertain")

	// errAIImageMessageReferenceConsistency 表示消息图片引用与写入约定不一致。
	//
	// 这是内部一致性故障，不是调用方能处理的业务错误：既不映射到上面任何一个
	// 哨兵，也不携带图片编号、对象键、文件名或底层 SQL 文本。
	errAIImageMessageReferenceConsistency = errors.New("ai image message reference consistency")

	// ErrInvalidVisionAnalysisInput 表示视觉分析写入输入、来源指纹输入或投影在
	// 访问数据库之前就被判定为非法。
	//
	// 编号不是 UUID、指纹不是 32 字节、状态或版本字段越界、JSON 不是对象、
	// 投影为空或超长都归入这个固定错误：不携带原文、不携带摘要，也不做任何
	// 字符串或零值降级计算。
	ErrInvalidVisionAnalysisInput = errors.New("invalid vision analysis input")

	// ErrVisionAnalysisStateConflict 表示同一消息与源指纹已有内容不同的记录、
	// 同一运行已经产生过另一份分析，或者消息与运行的关系不一致。
	ErrVisionAnalysisStateConflict = errors.New("vision analysis state conflict")

	// ErrVisionAnalysisSaveResultUncertain 表示分析行已经执行写入，但提交返回
	// 错误，无法确认数据库最终结果。
	//
	// 上层遇到这个错误时不得重新生成视觉分析：该行可能已经落库，只能让客户端
	// 重试并复用已落库结果。错误不包装也不暴露底层连接错误文本。
	ErrVisionAnalysisSaveResultUncertain = errors.New("vision analysis save result uncertain")
)

const (
	// 下面这些上限与迁移 20260926000000_create_ai_images.sql 的检查约束保持
	// 同一口径，仓储在访问数据库前先按同样规则拒绝明显非法的输入。
	aiImageUploadRequestIDMaxLength = 100

	aiImageObjectKeyMaxLength = 512

	aiImageOriginalFilenameMaxLength = 255

	aiImageDeleteReasonMaxLength = 100

	aiImageSizeBytesMax = 10485760

	aiImageDimensionMax = 4096

	aiImagePixelCountMax = 16000000

	aiImageSHA256Length = 32

	aiImageBindingMinCount = 1

	aiImageBindingMaxCount = 3

	aiImageObjectKeyUniqueIndex = "idx_ai_images_object_key_unique"

	aiImageUserIDForeignKey = "ai_images_user_id_fkey"

	// 下面四个上界与迁移里 version、cleanup_attempt_count 的 integer 类型对齐
	// （上限 2147483647）。领取必须至少留出两次递增：领取之后还要能完成墓碑或
	// 重排；排入延迟分支之后还要再经历一次领取与完成，所以再多留一位。
	// SQL 常量里写的是同一口径的字面量，两处必须同步修改。
	aiImageCleanupClaimVersionMax = 2147483645

	aiImageCleanupScheduleVersionMax = 2147483644

	aiImageCleanupTerminalVersionMax = 2147483646

	aiImageCleanupAttemptCountMax = 2147483647

	// aiImageCleanupBatchSizeMin 与 aiImageCleanupBatchSizeMax 是单批候选
	// 行数的合法范围，上界与配置层的清理批次上限一致。
	aiImageCleanupBatchSizeMin = 1

	aiImageCleanupBatchSizeMax = 1000

	// 到期清理写入的两个固定原因，满足 varchar(100) 与 btrim 长度检查。
	aiImageDeleteReasonExpired = "expired"

	aiImageDeleteReasonConversationDeleted = "conversation_deleted"

	// visionAnalysisVersionMaxLength 与迁移里三个版本字段的 btrim 长度检查一致。
	visionAnalysisVersionMaxLength = 100

	// visionAnalysisAnalysisJSONMaxBytes 与迁移里 analysis_json 的 64 KiB 检查一致。
	visionAnalysisAnalysisJSONMaxBytes = 65536

	// visionAnalysisCompactProjectionMaxLength 与迁移里投影的 4000 字符检查一致。
	visionAnalysisCompactProjectionMaxLength = 4000

	// visionAnalysisClarificationAnswerMaxLength 是澄清回答的业务上限。
	//
	// 与澄清接口对 answer_content 的 2000 字符上限一致：数据库列是 TEXT，
	// 不会替业务兜底，因此这层校验是唯一的上限来源。
	visionAnalysisClarificationAnswerMaxLength = 2000

	// visionAnalysisAgentRunUniqueIndex 是一次运行只能产生一份分析的唯一索引。
	visionAnalysisAgentRunUniqueIndex = "idx_message_vision_analyses_agent_run_unique"

	// visionAnalysisMessageIDForeignKey 与 visionAnalysisAgentRunIDForeignKey 是
	// 分析表指向消息与运行的外键；关系不一致时映射为稳定状态冲突。
	visionAnalysisMessageIDForeignKey = "message_vision_analyses_message_id_fkey"

	visionAnalysisAgentRunIDForeignKey = "message_vision_analyses_agent_run_id_fkey"
)

// aiImageColumnList 是 ai_images 全部 22 个字段的固定读取顺序，所有返回
// AIImage 的查询都复用它，保证扫描顺序与迁移列顺序一一对应。
const aiImageColumnList = `
		id::text,
		user_id::text,
		upload_request_id,
		object_key,
		original_filename,
		mime_type,
		size_bytes,
		width,
		height,
		sha256,
		status,
		last_effective_bound_at,
		expires_at,
		delete_after,
		delete_reason,
		cleanup_attempt_count,
		cleanup_lease_until,
		next_cleanup_at,
		created_at,
		updated_at,
		deleted_at,
		version
`

// aiImageCreateQuery 按 (user_id, upload_request_id) 幂等插入一张 ready 图片。
//
// 幂等键冲突时 DO NOTHING 不返回行：并发落败方会先等待胜出事务结束，再由调用方
// 读取已提交结果并比较文件指纹，因此不需要"先查再插"，也不会产生 TOCTOU。
// created_at、updated_at 与 expires_at 全部来自同一次 clock_timestamp() 观察，
// 不使用本机时钟，也不依赖列默认值。
const aiImageCreateQuery = `
	WITH observed AS (
		SELECT clock_timestamp() AS now
	)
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
		created_at,
		updated_at
	)
	SELECT
		$1::uuid,
		$2,
		$3,
		$4,
		$5,
		$6,
		$7,
		$8,
		$9,
		'ready',
		observed.now + ($10::bigint * INTERVAL '1 millisecond'),
		observed.now,
		observed.now
	FROM observed
	ON CONFLICT (user_id, upload_request_id)
		DO NOTHING
	RETURNING ` + aiImageColumnList

// aiImageGetByIDQuery 同时按图片编号和所有者读取，包括最终墓碑。
const aiImageGetByIDQuery = `
	SELECT ` + aiImageColumnList + `
	FROM ai_images
	WHERE id = $1::uuid
		AND user_id = $2::uuid
`

// aiImageGetByUploadRequestQuery 按上传幂等键读取该用户的记录。
const aiImageGetByUploadRequestQuery = `
	SELECT ` + aiImageColumnList + `
	FROM ai_images
	WHERE user_id = $1::uuid
		AND upload_request_id = $2
`

// aiImageAccessSnapshotQuery 按所有者读取图片并在同一条 SELECT 里取一次数据库
// 观察时间。只读、不加锁、不改状态；图片字段与时间来自同一行，不会出现两次
// 读取之间的漂移。
const aiImageAccessSnapshotQuery = `
	SELECT ` + aiImageColumnList + `,
		clock_timestamp()
	FROM ai_images
	WHERE id = $1::uuid
		AND user_id = $2::uuid
`

// aiImageLockForUserQuery 在同一个 SELECT 里取行锁与一次数据库观察时间。
// 单行结果只会求值一次 clock_timestamp()，整行动作可以安全复用它。
const aiImageLockForUserQuery = `
	SELECT ` + aiImageColumnList + `,
		clock_timestamp()
	FROM ai_images
	WHERE id = $1::uuid
		AND user_id = $2::uuid
	FOR UPDATE
`

// aiImageLockByIDQuery 供清理路径使用：没有所有者维度，只按图片编号锁行。
const aiImageLockByIDQuery = `
	SELECT ` + aiImageColumnList + `,
		clock_timestamp()
	FROM ai_images
	WHERE id = $1::uuid
	FOR UPDATE
`

// aiImageScheduleDeletionQuery 把未引用的 ready 图片排入延迟删除。
// delete_after 与 next_cleanup_at 使用同一个观察时间，清理租约保持为空。
const aiImageScheduleDeletionQuery = `
	UPDATE ai_images
	SET status = 'delete_pending',
		delete_reason = $2,
		delete_after = $3::timestamptz + ($4::bigint * INTERVAL '1 millisecond'),
		next_cleanup_at = $3::timestamptz + ($4::bigint * INTERVAL '1 millisecond'),
		cleanup_lease_until = NULL,
		version = version + 1,
		updated_at = GREATEST(
			$3::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'ready'
	RETURNING ` + aiImageColumnList

// aiImageBeginDeletionQuery 把到期的 delete_pending 推进到 deleting。
// 两个到期条件在 WHERE 里再确认一次，避免行锁内的判断与写入之间出现漂移。
const aiImageBeginDeletionQuery = `
	UPDATE ai_images
	SET status = 'deleting',
		next_cleanup_at = NULL,
		cleanup_lease_until = $2::timestamptz + ($3::bigint * INTERVAL '1 millisecond'),
		cleanup_attempt_count = cleanup_attempt_count + 1,
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'delete_pending'
		AND delete_after <= $2::timestamptz
		AND next_cleanup_at <= $2::timestamptz
	RETURNING ` + aiImageColumnList

// aiImageCompleteDeletionQuery 完成墓碑：清空对象键与租约，保留幂等键、展示
// 元数据和删除事实。版本与仍然有效的租约共同作为栅栏条件参与匹配，$2 必须是
// 取得行锁之后重新读取的观察时间。
const aiImageCompleteDeletionQuery = `
	UPDATE ai_images
	SET status = 'deleted',
		object_key = NULL,
		deleted_at = $2::timestamptz,
		cleanup_lease_until = NULL,
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'deleting'
		AND version = $3
		AND cleanup_lease_until IS NOT NULL
		AND cleanup_lease_until > $2::timestamptz
		AND version < 2147483647
	RETURNING ` + aiImageColumnList

// aiImageObserveTimeQuery 单独取一次数据库观察时间，供多行动作共用。
const aiImageObserveTimeQuery = `SELECT clock_timestamp()`

// aiImageBindingLockQuery 按 UUID 升序锁住调用方给出的全部图片。
//
// 锁顺序与删除流程一致，后续多图绑定不会形成交叉死锁。查询同时带 user_id，
// 数量不足时调用方统一按不存在处理，不区分越权与真正不存在。
const aiImageBindingLockQuery = `
	SELECT ` + aiImageColumnList + `
	FROM ai_images
	WHERE user_id = $1::uuid
		AND id = ANY($2::text[]::uuid[])
	ORDER BY id
	FOR UPDATE
`

// aiImageBindingExtendQuery 原子延期：到期时间只增不减，版本与更新时间单调推进。
const aiImageBindingExtendQuery = `
	UPDATE ai_images
	SET last_effective_bound_at = $2::timestamptz,
		expires_at = GREATEST(
			expires_at,
			$2::timestamptz + ($3::bigint * INTERVAL '1 millisecond')
		),
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE user_id = $1::uuid
		AND id = ANY($4::text[]::uuid[])
	RETURNING ` + aiImageColumnList

// aiImageMessageReferencesQuery 判断图片是否已被消息引用。
const aiImageMessageReferencesQuery = `
	SELECT EXISTS (
		SELECT 1
		FROM message_images
		WHERE image_id = $1::uuid
	)
`

// aiImageCleanupClaimBatchQuery 选出至多 $3 个到期候选，并在同一语句内按 id
// 升序取行锁。
//
// 候选条件全部用括号显式分组：状态分支决定“何时到期”，活跃运行保护与版本、
// 尝试次数上界作用于全部状态分支，不依赖 AND/OR 优先级。已引用的 ready 图片
// 到期时带着引用直接领取，因此活跃运行保护不能只保护 ready 分支。
//
// 计划形状是 Limit → LockRows → Sort：SKIP LOCKED 发生在 LIMIT 之前，被其他
// 事务锁住的行直接跳过、不占用批次名额，只要还有未锁定的到期行本批就能装满。
// 行锁按 ORDER BY 给出的 id 升序依次取得，与绑定路径同序，不形成交叉死锁。
// 分支含义：
//
//	delete_pending：延迟期限与下次清理时间同时到达（失败重排只推迟后者）；
//	deleting：租约已到期，可以接管；
//	ready：从未引用或存在未删除引用时按 expires_at 到期直接领取；
//	       全部引用会话已软删除时，删除期限取 LEAST(expires_at, MAX(deleted_at)
//	       + $2)，到期领取、未到期且在 expires_at 之前时排入延迟删除。
//
// 上界字面量与 aiImageCleanupClaimVersionMax 等 Go 常量保持同一口径。
const aiImageCleanupClaimBatchQuery = `
	SELECT ` + aiImageColumnList + `
	FROM ai_images AS candidate
	LEFT JOIN (
		SELECT
			mi.image_id AS image_id,
			bool_or(c.deleted_at IS NULL) AS has_live_reference,
			MAX(c.deleted_at) AS max_deleted_at
		FROM message_images AS mi
		JOIN messages AS m ON m.id = mi.message_id
		JOIN conversations AS c ON c.id = m.conversation_id
		GROUP BY mi.image_id
	) AS refs ON refs.image_id = candidate.id
	WHERE (
		(
			candidate.status = 'delete_pending'
			AND candidate.delete_after <= $1::timestamptz
			AND candidate.next_cleanup_at <= $1::timestamptz
		)
		OR (
			candidate.status = 'deleting'
			AND candidate.cleanup_lease_until <= $1::timestamptz
		)
		OR (
			candidate.status = 'ready'
			AND (
				(
					candidate.expires_at <= $1::timestamptz
					AND (
						refs.image_id IS NULL
						OR refs.has_live_reference
					)
				)
				OR (
					refs.image_id IS NOT NULL
					AND NOT refs.has_live_reference
					AND (
						LEAST(
							candidate.expires_at,
							refs.max_deleted_at + ($2::bigint * INTERVAL '1 millisecond')
						) <= $1::timestamptz
						OR (
							refs.max_deleted_at + ($2::bigint * INTERVAL '1 millisecond') > $1::timestamptz
							AND refs.max_deleted_at + ($2::bigint * INTERVAL '1 millisecond') <= candidate.expires_at
						)
					)
				)
			)
		)
	)
	AND NOT EXISTS (
		SELECT 1
		FROM message_images AS active_mi
		JOIN messages AS active_m ON active_m.id = active_mi.message_id
		JOIN conversations AS active_c ON active_c.id = active_m.conversation_id
		JOIN agent_runs AS active_r ON active_r.conversation_id = active_c.id
		WHERE active_mi.image_id = candidate.id
			AND active_c.deleted_at IS NULL
			AND active_r.status IN ('pending', 'running')
	)
	AND candidate.version <= 2147483645
	AND candidate.cleanup_attempt_count < 2147483647
	ORDER BY candidate.id
	LIMIT $3
	FOR UPDATE OF candidate SKIP LOCKED
`

// aiImageCleanupReferenceProfileQuery 在行锁内重算一张图片的引用画像与活跃
// 运行保护状态。
//
// 第一列表示存在未删除会话的引用；第二列是全部引用会话（含已软删除）中最大的
// 删除时间，从未被引用时为 NULL；第三列表示未删除会话里存在 pending/running
// 运行。delete_pending 与 deleting 不天然无引用，因此三个判断对全部状态都
// 要求实时查询，不允许按状态短路。
const aiImageCleanupReferenceProfileQuery = `
	SELECT
		EXISTS (
			SELECT 1
			FROM message_images AS mi
			JOIN messages AS m ON m.id = mi.message_id
			JOIN conversations AS c ON c.id = m.conversation_id
			WHERE mi.image_id = $1::uuid
				AND c.deleted_at IS NULL
		),
		(
			SELECT MAX(c.deleted_at)
			FROM message_images AS mi
			JOIN messages AS m ON m.id = mi.message_id
			JOIN conversations AS c ON c.id = m.conversation_id
			WHERE mi.image_id = $1::uuid
		),
		EXISTS (
			SELECT 1
			FROM message_images AS mi
			JOIN messages AS m ON m.id = mi.message_id
			JOIN conversations AS c ON c.id = m.conversation_id
			JOIN agent_runs AS r ON r.conversation_id = c.id
			WHERE mi.image_id = $1::uuid
				AND c.deleted_at IS NULL
				AND r.status IN ('pending', 'running')
		)
`

// aiImageCleanupScopesQuery 读取一张图片的全部未删除引用会话，供缓存失效使用。
// 作用域一律来自真实引用关系：已引用图片到期后正是带着引用进入 deleting，
// 不得按图片状态返回空集合。
const aiImageCleanupScopesQuery = `
	SELECT DISTINCT
		c.user_id::text,
		c.id::text
	FROM message_images AS mi
	JOIN messages AS m ON m.id = mi.message_id
	JOIN conversations AS c ON c.id = m.conversation_id
	WHERE mi.image_id = $1::uuid
		AND c.deleted_at IS NULL
`

// aiImageCleanupClaimPendingQuery 把到期的 delete_pending 推进到 deleting 并
// 领取租约；尝试次数只在领取时递增。期限、状态与版本条件在 WHERE 里再核对。
const aiImageCleanupClaimPendingQuery = `
	UPDATE ai_images
	SET status = 'deleting',
		next_cleanup_at = NULL,
		cleanup_lease_until = $2::timestamptz + ($3::bigint * INTERVAL '1 millisecond'),
		cleanup_attempt_count = cleanup_attempt_count + 1,
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'delete_pending'
		AND version = $4
		AND delete_after <= $2::timestamptz
		AND next_cleanup_at <= $2::timestamptz
		AND version <= 2147483645
		AND cleanup_attempt_count < 2147483647
	RETURNING ` + aiImageColumnList

// aiImageCleanupTakeoverQuery 接管租约已过期的 deleting 记录：只更换租约并
// 推进尝试次数与版本，不重写期限、原因与对象键。
const aiImageCleanupTakeoverQuery = `
	UPDATE ai_images
	SET cleanup_lease_until = $2::timestamptz + ($3::bigint * INTERVAL '1 millisecond'),
		cleanup_attempt_count = cleanup_attempt_count + 1,
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'deleting'
		AND version = $4
		AND cleanup_lease_until IS NOT NULL
		AND cleanup_lease_until <= $2::timestamptz
		AND version <= 2147483645
		AND cleanup_attempt_count < 2147483647
	RETURNING ` + aiImageColumnList

// aiImageCleanupClaimReadyQuery 把到期的 ready 图片直接领取到 deleting，写入
// 所用删除期限与原因，并领取租约。
const aiImageCleanupClaimReadyQuery = `
	UPDATE ai_images
	SET status = 'deleting',
		delete_reason = $5,
		delete_after = $6::timestamptz,
		next_cleanup_at = NULL,
		cleanup_lease_until = $2::timestamptz + ($3::bigint * INTERVAL '1 millisecond'),
		cleanup_attempt_count = cleanup_attempt_count + 1,
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'ready'
		AND version = $4
		AND version <= 2147483645
		AND cleanup_attempt_count < 2147483647
	RETURNING ` + aiImageColumnList

// aiImageCleanupScheduleReadyQuery 把全部引用会话已删除、删除期限仍在未来的
// ready 图片排入 delete_pending：不领取租约、不递增尝试次数。
const aiImageCleanupScheduleReadyQuery = `
	UPDATE ai_images
	SET status = 'delete_pending',
		delete_reason = $4,
		delete_after = $5::timestamptz,
		next_cleanup_at = $5::timestamptz,
		cleanup_lease_until = NULL,
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'ready'
		AND version = $3
		AND version <= 2147483644
		AND cleanup_attempt_count < 2147483647
	RETURNING ` + aiImageColumnList

// aiImageCleanupValidateQuery 复核一次领取是否仍然有效，同语句返回数据库观察
// 时间。只读、不加锁：租约与版本栅栏已经足以挡住在等待锁之前求值的时间。
const aiImageCleanupValidateQuery = `
	SELECT
		status,
		version,
		object_key,
		cleanup_lease_until,
		clock_timestamp()
	FROM ai_images
	WHERE id = $1::uuid
`

// aiImageRequeueDeletionQuery 把对象删除失败的 deleting 记录退回 delete_pending，
// 保留期限、原因、对象键与尝试次数，只写新的下次清理时间并推进版本。租约条件
// 在 WHERE 里核对，租约到期后晚到的重排必须失败。
const aiImageRequeueDeletionQuery = `
	UPDATE ai_images
	SET status = 'delete_pending',
		next_cleanup_at = $2::timestamptz + ($3::bigint * INTERVAL '1 millisecond'),
		cleanup_lease_until = NULL,
		version = version + 1,
		updated_at = GREATEST(
			$2::timestamptz,
			updated_at + INTERVAL '1 microsecond'
		)
	WHERE id = $1::uuid
		AND status = 'deleting'
		AND version = $4
		AND cleanup_lease_until IS NOT NULL
		AND cleanup_lease_until > $2::timestamptz
		AND version < 2147483647
	RETURNING ` + aiImageColumnList

// CreateAIImageInput 表示创建一张图片元数据所需的最终数据。
//
// 文件内容、对象上传和格式识别都在仓储之外完成；这里的 UnboundTTL 只是相对
// 周期，绝对时间一律由数据库给出。
type CreateAIImageInput struct {
	UserID string

	UploadRequestID string

	ObjectKey string

	OriginalFilename string

	MIMEType string

	SizeBytes int64

	Width int

	Height int

	SHA256 []byte

	UnboundTTL time.Duration
}

// CreateAIImageResult 汇总一次创建的结果。
//
// Replayed 为真表示命中了同一上传请求编号的既有记录，返回的是数据库中的原行，
// 即使原行已经进入 delete_pending、deleting 或 deleted 也不会新建图片。
type CreateAIImageResult struct {
	Image model.AIImage

	Replayed bool
}

// ScheduleAIImageDeletionResult 汇总一次删除排队的结果。
type ScheduleAIImageDeletionResult struct {
	Image model.AIImage

	Replayed bool
}

// AIImageCleanupClaim 是一次成功的到期领取或接管。
//
// 只带执行对象删除与完成、重排所需的最小信息；对象键是领取时数据库中的事实，
// 调用方仍必须自行核对前缀后才能删除。
type AIImageCleanupClaim struct {
	ImageID string

	ObjectKey string

	// Version 是领取后的版本，完成与重排必须原样传回作为栅栏。
	Version int

	// AttemptCount 是领取后的尝试次数，用于计算退避。
	AttemptCount int

	// LeaseUntil 是数据库给出的租约截止时间。
	LeaseUntil time.Time
}

// ClaimAIImageDeletionBatchInput 是一次批量领取的输入。
type ClaimAIImageDeletionBatchInput struct {
	// BatchSize 是候选行数上界，合法范围 1～1000。
	BatchSize int

	// LeaseTTL 是领取后持有的租约时长，必须为正。
	LeaseTTL time.Duration

	// DeleteDelay 是全部引用会话已删除分支使用的删除延迟，必须为正；
	// 默认值与上下限由配置层负责，仓储只拒绝非正值。
	DeleteDelay time.Duration
}

// AIImageCleanupScope 是一个需要失效缓存的作用域，来自真实引用关系。
type AIImageCleanupScope struct {
	UserID string

	ConversationID string
}

// ClaimAIImageDeletionBatchResult 汇总一次批量领取。
//
// Claims 与 InvalidationScopes 只在事务提交成功后才返回；提交失败时不返回任何
// 可执行项。InvalidationScopes 已按 (UserID, ConversationID) 去重并升序排列。
type ClaimAIImageDeletionBatchResult struct {
	Claims []AIImageCleanupClaim

	// Scheduled 统计本批仅排入延迟删除（ready → delete_pending）的数量。
	Scheduled int

	InvalidationScopes []AIImageCleanupScope
}

// ValidateAIImageCleanupClaimResult 是删除对象之前的租约复核结果。
//
// Valid 为假是正常结果而不是错误：记录可能已被接管、已完成或已被重排。
type ValidateAIImageCleanupClaimResult struct {
	Valid bool

	LeaseUntil time.Time

	// RemainingLease 以数据库观察时间为准，租约已过期时截为 0。
	RemainingLease time.Duration
}

// AIImageRepository 是 ai_images 的数据访问对象。
type AIImageRepository struct {
	db *pgxpool.Pool
}

// NewAIImageRepository 创建图片元数据仓储。
func NewAIImageRepository(
	db *pgxpool.Pool,
) *AIImageRepository {
	return &AIImageRepository{
		db: db,
	}
}

// Create 幂等创建一张图片元数据。
//
// 上传指纹只比较 sha256、size_bytes、mime_type、width、height 五项：文件名只是
// 展示信息，并发上传的落败方必然可能生成不同随机对象键，到期时间由首次成功
// 记录冻结，因此这三项都不参与判定。
func (r *AIImageRepository) Create(
	ctx context.Context,
	input CreateAIImageInput,
) (*CreateAIImageResult, error) {
	normalized, err := normalizeCreateAIImageInput(input)
	if err != nil {
		return nil, err
	}

	unboundTTLMilliseconds := durationToDatabaseMilliseconds(normalized.UnboundTTL)

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	image, err := scanAIImage(
		tx.QueryRow(
			ctx,
			aiImageCreateQuery,
			normalized.UserID,
			normalized.UploadRequestID,
			normalized.ObjectKey,
			normalized.OriginalFilename,
			normalized.MIMEType,
			normalized.SizeBytes,
			normalized.Width,
			normalized.Height,
			normalized.SHA256,
			unboundTTLMilliseconds,
		),
	)

	switch {
	case err == nil:
		// 只有提交成功才能报告插入成功。Commit 返回错误时数据库可能已经提交，
		// 上层据此删除对象就会删掉已落库的图片，因此只报告结果不确定。
		if err := tx.Commit(ctx); err != nil {
			return nil, ErrAIImageCreateResultUncertain
		}

		return &CreateAIImageResult{
			Image:    *image,
			Replayed: false,
		}, nil

	case errors.Is(err, pgx.ErrNoRows):
		// 幂等键冲突。这条路径没有任何写入，直接结束只读事务，不制造没有意义
		// 的提交不确定性。
		_ = tx.Rollback(ctx)

		return r.replayAIImageCreate(ctx, normalized)

	default:
		// 写入失败时事务必然已经进入错误状态，由延迟回滚收尾。
		if mapped := mapAIImageWriteError(err); mapped != nil {
			return nil, mapped
		}

		return nil, err
	}
}

// GetByID 按图片编号读取当前用户的图片，包括最终墓碑。
//
// 图片编号与所有者编号在同一条 SQL 里一起限定，不先按编号查出图片再在 Go 里
// 判断归属，避免形成所有权枚举侧信道。
func (r *AIImageRepository) GetByID(
	ctx context.Context,
	userID string,
	imageID string,
) (*model.AIImage, error) {
	normalizedImageID, err := requireAIImageUUID(imageID)
	if err != nil {
		return nil, err
	}

	normalizedUserID, err := requireAIImageUUID(userID)
	if err != nil {
		return nil, err
	}

	return r.queryAIImage(
		ctx,
		aiImageGetByIDQuery,
		normalizedImageID,
		normalizedUserID,
	)
}

// GetByUploadRequestID 按上传请求编号读取当前用户的图片，包括最终墓碑。
func (r *AIImageRepository) GetByUploadRequestID(
	ctx context.Context,
	userID string,
	uploadRequestID string,
) (*model.AIImage, error) {
	normalizedUserID, err := requireAIImageUUID(userID)
	if err != nil {
		return nil, err
	}

	normalizedRequestID, err := requireAIImageUploadRequestID(uploadRequestID)
	if err != nil {
		return nil, err
	}

	return r.queryAIImage(
		ctx,
		aiImageGetByUploadRequestQuery,
		normalizedUserID,
		normalizedRequestID,
	)
}

// AIImageAccessSnapshot 汇总一次按所有者读取的结果。
//
// ObservedAt 与图片字段由同一条 SQL 返回；调用方据此用数据库时间判断到期事实，
// 不依赖应用服务器本机时钟。
type AIImageAccessSnapshot struct {
	Image model.AIImage

	ObservedAt time.Time
}

// GetByIDForAccess 按图片编号读取当前用户的图片，并返回同一条 SQL 观察到的
// 数据库时间。
//
// 图片编号与所有者编号在同一条 SQL 里一起限定，不存在与越权统一返回
// ErrAIImageNotFound。该方法不加写锁，不修改状态、版本或到期时间，也不替换
// GetByID。
func (r *AIImageRepository) GetByIDForAccess(
	ctx context.Context,
	userID string,
	imageID string,
) (*AIImageAccessSnapshot, error) {
	normalizedImageID, err := requireAIImageUUID(imageID)
	if err != nil {
		return nil, err
	}

	normalizedUserID, err := requireAIImageUUID(userID)
	if err != nil {
		return nil, err
	}

	var observedAt time.Time

	image, err := scanAIImageRow(
		r.db.QueryRow(
			ctx,
			aiImageAccessSnapshotQuery,
			normalizedImageID,
			normalizedUserID,
		),
		&observedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAIImageNotFound
	}

	if err != nil {
		return nil, err
	}

	return &AIImageAccessSnapshot{
		Image:      *image,
		ObservedAt: observedAt,
	}, nil
}

// ScheduleDeletion 把未被消息引用的 ready 图片排入延迟删除。
//
// 删除延迟由业务层传入，仓储不硬编码时长。已经在删除流程里的三个非 ready 状态
// 原样返回，不推进版本、不重写原因、时间或对象键。
func (r *AIImageRepository) ScheduleDeletion(
	ctx context.Context,
	userID string,
	imageID string,
	reason string,
	deleteDelay time.Duration,
) (*ScheduleAIImageDeletionResult, error) {
	normalizedUserID, err := requireAIImageUUID(userID)
	if err != nil {
		return nil, err
	}

	normalizedImageID, err := requireAIImageUUID(imageID)
	if err != nil {
		return nil, err
	}

	normalizedReason, err := requireAIImageText(
		reason,
		aiImageDeleteReasonMaxLength,
	)
	if err != nil {
		return nil, err
	}

	if deleteDelay <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	deleteDelayMilliseconds := durationToDatabaseMilliseconds(deleteDelay)

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	image, observedAt, err := lockAIImageForUser(
		ctx,
		tx,
		normalizedUserID,
		normalizedImageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAIImageNotFound
	}
	if err != nil {
		return nil, err
	}

	switch image.Status {
	case model.AIImageStatusReady:

	case model.AIImageStatusDeletePending,
		model.AIImageStatusDeleting,
		model.AIImageStatusDeleted:
		// 已经在删除流程里：原样返回原行，保持幂等。
		return &ScheduleAIImageDeletionResult{
			Image:    *image,
			Replayed: true,
		}, nil

	default:
		return nil, ErrAIImageStateConflict
	}

	// 在持有图片行锁时检查引用。后续绑定事务插入 message_images 时会对本行取
	// 外键共享锁，与这里的 FOR UPDATE 冲突，所以这里看到的引用是稳定的。
	referenced, err := aiImageReferencedByMessage(ctx, tx, image.ID)
	if err != nil {
		return nil, err
	}
	if referenced {
		return nil, ErrAIImageInUse
	}

	updated, err := scanAIImage(
		tx.QueryRow(
			ctx,
			aiImageScheduleDeletionQuery,
			image.ID,
			normalizedReason,
			observedAt,
			deleteDelayMilliseconds,
		),
	)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &ScheduleAIImageDeletionResult{
		Image:    *updated,
		Replayed: false,
	}, nil
}

// BeginDeletion 把到期的 delete_pending 记录推进到 deleting 并领取租约。
//
// 延迟删除期限与下一次清理时间必须同时到达：只检查其中一个，会在将来失败重排
// 数据不一致时提前物理删除对象。
func (r *AIImageRepository) BeginDeletion(
	ctx context.Context,
	imageID string,
	leaseTTL time.Duration,
) (*model.AIImage, error) {
	normalizedImageID, err := requireAIImageUUID(imageID)
	if err != nil {
		return nil, err
	}

	if leaseTTL <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	leaseMilliseconds := durationToDatabaseMilliseconds(leaseTTL)

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	image, observedAt, err := lockAIImage(ctx, tx, normalizedImageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAIImageNotFound
	}
	if err != nil {
		return nil, err
	}

	if image.Status != model.AIImageStatusDeletePending {
		return nil, ErrAIImageStateConflict
	}

	// 状态约束保证 delete_pending 的两个时间字段非空；仍然显式判断，避免以后
	// 约束变化时用零值时间得出"已经到期"的错误结论。
	if image.DeleteAfter == nil || image.NextCleanupAt == nil {
		return nil, ErrAIImageStateConflict
	}

	if image.DeleteAfter.After(observedAt) ||
		image.NextCleanupAt.After(observedAt) {

		return nil, ErrAIImageCleanupNotDue
	}

	updated, err := scanAIImage(
		tx.QueryRow(
			ctx,
			aiImageBeginDeletionQuery,
			normalizedImageID,
			observedAt,
			leaseMilliseconds,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 行锁在手时不可达，仅作为防御：条件在锁内发生变化就按状态冲突处理。
		return nil, ErrAIImageStateConflict
	}
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return updated, nil
}

// CompleteDeletion 完成墓碑写入，调用方必须传入 BeginDeletion 返回的版本。
//
// 判断顺序固定：行不存在按不存在处理；已经是 deleted 直接返回原墓碑，不检查
// 期望版本也不推进版本；其余状态、版本或租约不符按状态冲突处理。租约判定使用
// 取得行锁之后重新读取的数据库观察时间：SELECT ... FOR UPDATE 目标列表里的
// clock_timestamp() 可能在等待行锁之前求值，不能沿用它来声称租约仍然有效。
// 这样"完成删除已经提交但调用方没收到响应"时的重试仍然幂等，而租约到期后
// 同版本的旧工作者无法再提交墓碑。
//
// 对象存储的幂等删除由调用方在事务之外先完成，这里不做任何对象操作。
func (r *AIImageRepository) CompleteDeletion(
	ctx context.Context,
	imageID string,
	expectedVersion int,
) (*model.AIImage, error) {
	normalizedImageID, err := requireAIImageUUID(imageID)
	if err != nil {
		return nil, err
	}

	if expectedVersion <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	image, _, err := lockAIImage(ctx, tx, normalizedImageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAIImageNotFound
	}
	if err != nil {
		return nil, err
	}

	// 行锁在手后单独取一次观察时间：上面的行锁查询可能在等待行锁之前就求值了
	// 时间表达式，只有这一次读取发生在锁就绪之后。
	var observedAt time.Time

	err = tx.QueryRow(ctx, aiImageObserveTimeQuery).Scan(&observedAt)
	if err != nil {
		return nil, err
	}

	switch {
	case image.Status == model.AIImageStatusDeleted:
		return image, nil

	case image.Status != model.AIImageStatusDeleting:
		return nil, ErrAIImageStateConflict

	case image.Version != expectedVersion:
		return nil, ErrAIImageStateConflict

	case image.CleanupLeaseUntil == nil ||
		!image.CleanupLeaseUntil.After(observedAt):
		// 租约已到期：对象可能已经被接管者删除，或者记录已被重排，必须等接管
		// 路径推进版本后再操作，不能让旧工作者提交墓碑。
		return nil, ErrAIImageStateConflict
	}

	updated, err := scanAIImage(
		tx.QueryRow(
			ctx,
			aiImageCompleteDeletionQuery,
			normalizedImageID,
			observedAt,
			expectedVersion,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 行锁在手时不可达，仅作为防御：版本在锁内发生变化就按状态冲突处理。
		return nil, ErrAIImageStateConflict
	}
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return updated, nil
}

// ClaimDeletionBatch 在一次事务里领取一批到期图片。
//
// 候选预筛使用锁等待之前的观察时间，取得行锁后改用重新读取的观察时间做全部
// 判定与写入；只有事务提交成功才返回领取项，提交失败时返回错误且不返回任何
// 可执行项（对象删除只允许发生在提交之后）。扫描本身不调用对象存储。
//
// 领取、接管与排程的写入条件在 SQL 的 WHERE 里再核对一次；锁内复核不再满足的
// 行不会出现在结果里。缓存失效作用域按每个命中行的真实引用关系查询，跨行去重
// 后按 (UserID, ConversationID) 升序返回。
func (r *AIImageRepository) ClaimDeletionBatch(
	ctx context.Context,
	input ClaimAIImageDeletionBatchInput,
) (*ClaimAIImageDeletionBatchResult, error) {
	if input.BatchSize < aiImageCleanupBatchSizeMin ||
		input.BatchSize > aiImageCleanupBatchSizeMax ||
		input.LeaseTTL <= 0 ||
		input.DeleteDelay <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	leaseMilliseconds := durationToDatabaseMilliseconds(input.LeaseTTL)
	deleteDelayMilliseconds := durationToDatabaseMilliseconds(input.DeleteDelay)

	// 期限计算与 SQL 使用同一口径：毫秒向上取整后再换算回周期，避免亚毫秒
	// 差值让候选预筛错过 Go 侧认定的到期行。
	deleteDelay := time.Duration(deleteDelayMilliseconds) * time.Millisecond

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var prefilterAt time.Time

	err = tx.QueryRow(ctx, aiImageObserveTimeQuery).Scan(&prefilterAt)
	if err != nil {
		return nil, err
	}

	locked, err := queryAIImages(
		ctx,
		tx,
		aiImageCleanupClaimBatchQuery,
		prefilterAt,
		deleteDelayMilliseconds,
		input.BatchSize,
	)
	if err != nil {
		return nil, err
	}

	// 行锁就绪之后重新取一次观察时间：本批的期限比较与租约写入只用这个值，
	// 不使用可能在等待行锁之前求值的预筛时间。
	var lockedAt time.Time

	err = tx.QueryRow(ctx, aiImageObserveTimeQuery).Scan(&lockedAt)
	if err != nil {
		return nil, err
	}

	claims := make([]AIImageCleanupClaim, 0, len(locked))
	scopeIndex := make(map[AIImageCleanupScope]struct{}, len(locked))
	scopes := make([]AIImageCleanupScope, 0, len(locked))
	scheduled := 0

	for index := range locked {
		image := &locked[index]

		// 版本余量在锁后重新核对：留出的空间必须够领取之后的完成或重排。
		if image.Version > aiImageCleanupClaimVersionMax ||
			image.CleanupAttemptCount >= aiImageCleanupAttemptCountMax {
			continue
		}

		profile, err := queryAIImageCleanupReferenceProfile(ctx, tx, image.ID)
		if err != nil {
			return nil, err
		}

		// 活跃运行保护作用于全部状态分支，不按图片状态短路。
		if profile.HasActiveRun {
			continue
		}

		claim, scheduledHere, err := claimLockedAIImageRow(
			ctx,
			tx,
			image,
			profile,
			lockedAt,
			leaseMilliseconds,
			deleteDelay,
		)
		if err != nil {
			return nil, err
		}

		if claim == nil && !scheduledHere {
			continue
		}

		if scheduledHere {
			scheduled++
		} else {
			claims = append(claims, *claim)
		}

		rowScopes, err := queryAIImageCleanupScopes(ctx, tx, image.ID)
		if err != nil {
			return nil, err
		}

		for _, scope := range rowScopes {
			if _, exists := scopeIndex[scope]; exists {
				continue
			}

			scopeIndex[scope] = struct{}{}
			scopes = append(scopes, scope)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	sort.Slice(scopes, func(left int, right int) bool {
		if scopes[left].UserID != scopes[right].UserID {
			return scopes[left].UserID < scopes[right].UserID
		}

		return scopes[left].ConversationID < scopes[right].ConversationID
	})

	return &ClaimAIImageDeletionBatchResult{
		Claims:             claims,
		Scheduled:          scheduled,
		InvalidationScopes: scopes,
	}, nil
}

// ValidateCleanupClaim 在删除对象之前复核一次领取仍然有效。
//
// Valid 为假是正常结果而不是错误：记录可能已被接管、已经完成或被重排，调用方
// 据此跳过对象删除即可。只有编号、版本或对象键本身非法才返回输入错误。
func (r *AIImageRepository) ValidateCleanupClaim(
	ctx context.Context,
	imageID string,
	expectedVersion int,
	expectedObjectKey string,
) (*ValidateAIImageCleanupClaimResult, error) {
	normalizedImageID, err := requireAIImageUUID(imageID)
	if err != nil {
		return nil, err
	}

	if expectedVersion <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	objectKey, err := requireAIImageText(
		expectedObjectKey,
		aiImageObjectKeyMaxLength,
	)
	if err != nil {
		return nil, err
	}

	var (
		status         string
		version        int
		objectKeyValue *string
		leaseUntil     *time.Time
		observedAt     time.Time
	)

	err = r.db.QueryRow(
		ctx,
		aiImageCleanupValidateQuery,
		normalizedImageID,
	).Scan(
		&status,
		&version,
		&objectKeyValue,
		&leaseUntil,
		&observedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAIImageNotFound
	}
	if err != nil {
		return nil, err
	}

	result := &ValidateAIImageCleanupClaimResult{}

	if leaseUntil != nil {
		result.LeaseUntil = *leaseUntil

		remaining := leaseUntil.Sub(observedAt)
		if remaining < 0 {
			remaining = 0
		}

		result.RemainingLease = remaining
	}

	result.Valid = status == model.AIImageStatusDeleting &&
		version == expectedVersion &&
		objectKeyValue != nil &&
		*objectKeyValue == objectKey &&
		leaseUntil != nil &&
		leaseUntil.After(observedAt)

	return result, nil
}

// RequeueDeletion 把对象删除失败的 deleting 记录退回 delete_pending，等待退避
// 窗口之后重新领取。
//
// 租约必须在取得行锁之后用重新读取的数据库时间确认仍然有效：租约到期后记录
// 可能已被接管，旧工作者不得覆盖接管者的版本与期限。保留原 delete_after、
// delete_reason、expires_at、对象键及元数据，不退回 ready，尝试次数也不变。
func (r *AIImageRepository) RequeueDeletion(
	ctx context.Context,
	imageID string,
	expectedVersion int,
	retryDelay time.Duration,
) (*model.AIImage, error) {
	normalizedImageID, err := requireAIImageUUID(imageID)
	if err != nil {
		return nil, err
	}

	if expectedVersion <= 0 || retryDelay <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	retryMilliseconds := durationToDatabaseMilliseconds(retryDelay)

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	image, _, err := lockAIImage(ctx, tx, normalizedImageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAIImageNotFound
	}
	if err != nil {
		return nil, err
	}

	// 与 CompleteDeletion 相同：租约判定只用取得行锁之后重新读取的时间。
	var lockedAt time.Time

	err = tx.QueryRow(ctx, aiImageObserveTimeQuery).Scan(&lockedAt)
	if err != nil {
		return nil, err
	}

	if image.Status != model.AIImageStatusDeleting ||
		image.Version != expectedVersion ||
		image.CleanupLeaseUntil == nil ||
		!image.CleanupLeaseUntil.After(lockedAt) {
		return nil, ErrAIImageStateConflict
	}

	updated, err := execAIImageCleanupRow(
		ctx,
		tx,
		aiImageRequeueDeletionQuery,
		normalizedImageID,
		lockedAt,
		retryMilliseconds,
		expectedVersion,
	)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		// 行锁在手时不可达，仅作为防御：条件在锁内发生变化就按状态冲突处理。
		return nil, ErrAIImageStateConflict
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return updated, nil
}

// aiImageCleanupAction 是锁后对一行 ready 图片的决定。
const (
	// aiImageCleanupActionSkip 表示本轮不处理该行。
	aiImageCleanupActionSkip = iota

	// aiImageCleanupActionClaim 表示直接领取（ready → deleting）。
	aiImageCleanupActionClaim

	// aiImageCleanupActionSchedule 表示仅排入延迟删除（ready → delete_pending）。
	aiImageCleanupActionSchedule
)

// aiImageCleanupReferenceProfile 是锁后重算的引用画像与活跃运行状态。
type aiImageCleanupReferenceProfile struct {
	HasLiveReference bool

	MaxDeletedAt *time.Time

	HasActiveRun bool
}

// decideAIImageCleanupReadyAction 判定一行 ready 图片的到期动作。
//
// 从未被引用或存在未删除会话引用时，删除期限就是 expires_at：到期即可领取，
// 不额外加删除延迟。全部引用会话已软删除时，删除期限取 LEAST(expires_at,
// MAX(deleted_at)+DeleteDelay)：期限已到直接领取；期限未到且不晚于自然到期则
// 排入延迟删除；自然到期更早则继续等待。判定基于决定时刻的已提交状态，之后
// 才发生的会话软删除由下一轮扫描接管。
func decideAIImageCleanupReadyAction(
	image *model.AIImage,
	profile *aiImageCleanupReferenceProfile,
	lockedAt time.Time,
	deleteDelay time.Duration,
) (int, time.Time, string) {
	if profile.HasLiveReference || profile.MaxDeletedAt == nil {
		if image.ExpiresAt.After(lockedAt) {
			return aiImageCleanupActionSkip, time.Time{}, ""
		}

		return aiImageCleanupActionClaim, image.ExpiresAt, aiImageDeleteReasonExpired
	}

	delayDeadline := profile.MaxDeletedAt.Add(deleteDelay)

	if !delayDeadline.After(image.ExpiresAt) {
		if !delayDeadline.After(lockedAt) {
			return aiImageCleanupActionClaim, delayDeadline, aiImageDeleteReasonConversationDeleted
		}

		return aiImageCleanupActionSchedule, delayDeadline, aiImageDeleteReasonConversationDeleted
	}

	if !image.ExpiresAt.After(lockedAt) {
		return aiImageCleanupActionClaim, image.ExpiresAt, aiImageDeleteReasonExpired
	}

	return aiImageCleanupActionSkip, time.Time{}, ""
}

// claimLockedAIImageRow 在已持有行锁的条件下对一行候选执行领取或排程。
//
// 返回的 claim 为 nil 且 scheduled 为假表示该行本轮不处理（锁内复核后条件不再
// 满足，或带条件的 UPDATE 没有命中）；scheduled 为真表示仅排入延迟删除。
func claimLockedAIImageRow(
	ctx context.Context,
	tx pgx.Tx,
	image *model.AIImage,
	profile *aiImageCleanupReferenceProfile,
	lockedAt time.Time,
	leaseMilliseconds int64,
	deleteDelay time.Duration,
) (*AIImageCleanupClaim, bool, error) {
	switch image.Status {
	case model.AIImageStatusDeletePending:
		if image.DeleteAfter == nil || image.NextCleanupAt == nil ||
			image.DeleteAfter.After(lockedAt) ||
			image.NextCleanupAt.After(lockedAt) {

			return nil, false, nil
		}

		updated, err := execAIImageCleanupRow(
			ctx,
			tx,
			aiImageCleanupClaimPendingQuery,
			image.ID,
			lockedAt,
			leaseMilliseconds,
			image.Version,
		)
		if err != nil {
			return nil, false, err
		}

		return newAIImageCleanupClaim(updated), false, nil

	case model.AIImageStatusDeleting:
		if image.CleanupLeaseUntil == nil ||
			image.CleanupLeaseUntil.After(lockedAt) {

			return nil, false, nil
		}

		updated, err := execAIImageCleanupRow(
			ctx,
			tx,
			aiImageCleanupTakeoverQuery,
			image.ID,
			lockedAt,
			leaseMilliseconds,
			image.Version,
		)
		if err != nil {
			return nil, false, err
		}

		return newAIImageCleanupClaim(updated), false, nil

	case model.AIImageStatusReady:
		action, deadline, reason := decideAIImageCleanupReadyAction(
			image,
			profile,
			lockedAt,
			deleteDelay,
		)

		switch action {
		case aiImageCleanupActionClaim:
			updated, err := execAIImageCleanupRow(
				ctx,
				tx,
				aiImageCleanupClaimReadyQuery,
				image.ID,
				lockedAt,
				leaseMilliseconds,
				image.Version,
				reason,
				deadline,
			)
			if err != nil {
				return nil, false, err
			}

			return newAIImageCleanupClaim(updated), false, nil

		case aiImageCleanupActionSchedule:
			updated, err := execAIImageCleanupRow(
				ctx,
				tx,
				aiImageCleanupScheduleReadyQuery,
				image.ID,
				lockedAt,
				image.Version,
				reason,
				deadline,
			)
			if err != nil {
				return nil, false, err
			}

			if updated == nil {
				return nil, false, nil
			}

			return nil, true, nil
		}

		return nil, false, nil
	}

	return nil, false, nil
}

// newAIImageCleanupClaim 把领取后的行转成可执行项；缺少对象键或租约时返回
// nil，调用方按跳过处理，绝不返回不可执行的对象删除指令。
func newAIImageCleanupClaim(
	image *model.AIImage,
) *AIImageCleanupClaim {
	if image == nil || image.ObjectKey == nil || image.CleanupLeaseUntil == nil {
		return nil
	}

	return &AIImageCleanupClaim{
		ImageID:      image.ID,
		ObjectKey:    *image.ObjectKey,
		Version:      image.Version,
		AttemptCount: image.CleanupAttemptCount,
		LeaseUntil:   *image.CleanupLeaseUntil,
	}
}

// queryAIImageCleanupReferenceProfile 读取锁后重算的引用画像与活跃运行状态。
func queryAIImageCleanupReferenceProfile(
	ctx context.Context,
	tx pgx.Tx,
	imageID string,
) (*aiImageCleanupReferenceProfile, error) {
	profile := &aiImageCleanupReferenceProfile{}

	err := tx.QueryRow(
		ctx,
		aiImageCleanupReferenceProfileQuery,
		imageID,
	).Scan(
		&profile.HasLiveReference,
		&profile.MaxDeletedAt,
		&profile.HasActiveRun,
	)
	if err != nil {
		return nil, err
	}

	return profile, nil
}

// queryAIImageCleanupScopes 读取一张图片的全部未删除引用会话，供缓存失效使用。
func queryAIImageCleanupScopes(
	ctx context.Context,
	tx pgx.Tx,
	imageID string,
) ([]AIImageCleanupScope, error) {
	rows, err := tx.Query(ctx, aiImageCleanupScopesQuery, imageID)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	scopes := make([]AIImageCleanupScope, 0)

	for rows.Next() {
		var scope AIImageCleanupScope

		err := rows.Scan(&scope.UserID, &scope.ConversationID)
		if err != nil {
			return nil, err
		}

		scopes = append(scopes, scope)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return scopes, nil
}

// execAIImageCleanupRow 执行一条领取、接管、排程或重排 UPDATE 并返回新行；
// 带条件的 UPDATE 未命中时返回 nil，由调用方按跳过处理。
func execAIImageCleanupRow(
	ctx context.Context,
	tx pgx.Tx,
	query string,
	args ...any,
) (*model.AIImage, error) {
	image, err := scanAIImage(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return image, nil
}

// lockAndExtendAIImagesForBinding 在调用方事务内按固定顺序锁住图片并延期。
//
// 只接受 1～3 个互不重复的合法编号，复制输入后按 UUID 升序锁行，返回结果恢复
// 调用方原始顺序。任一图片失败时整个调用返回错误，由外层事务回滚，不会留下
// 部分延期。该函数不写 message_images，正式引用写入属于后续消息绑定任务。
func lockAndExtendAIImagesForBinding(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	imageIDs []string,
	boundTTL time.Duration,
) ([]model.AIImage, error) {
	normalizedUserID, err := requireAIImageUUID(userID)
	if err != nil {
		return nil, err
	}

	if boundTTL <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	lockOrder, callerOrder, err := requireAIImageBindingIDs(imageIDs)
	if err != nil {
		return nil, err
	}

	boundTTLMilliseconds := durationToDatabaseMilliseconds(boundTTL)

	// 多行查询不能依赖逐行求值的 clock_timestamp()：先单独取一次观察时间，
	// 整批延期共用这一个值，避免行间出现微小漂移。
	var observedAt time.Time

	err = tx.QueryRow(ctx, aiImageObserveTimeQuery).Scan(&observedAt)
	if err != nil {
		return nil, err
	}

	locked, err := queryAIImages(
		ctx,
		tx,
		aiImageBindingLockQuery,
		normalizedUserID,
		lockOrder,
	)
	if err != nil {
		return nil, err
	}

	if len(locked) != len(lockOrder) {
		return nil, ErrAIImageNotFound
	}

	// 两遍检查：先整批状态，再整批到期。在一次循环里遇到第一条错误就返回，会让
	// 混合输入的错误类型随 UUID 排序变化，无法保证 NotBindable 优先于 Expired。
	for index := range locked {
		if locked[index].Status != model.AIImageStatusReady {
			return nil, ErrAIImageNotBindable
		}
	}

	for index := range locked {
		if !locked[index].ExpiresAt.After(observedAt) {
			return nil, ErrAIImageExpired
		}
	}

	extended, err := queryAIImages(
		ctx,
		tx,
		aiImageBindingExtendQuery,
		normalizedUserID,
		observedAt,
		boundTTLMilliseconds,
		lockOrder,
	)
	if err != nil {
		return nil, err
	}

	imagesByID := make(map[string]model.AIImage, len(extended))
	for _, image := range extended {
		imagesByID[image.ID] = image
	}

	// 恢复调用方原始顺序，后续消息绑定可以直接按这个顺序写 ordinal。
	result := make([]model.AIImage, 0, len(callerOrder))

	for _, imageID := range callerOrder {
		image, exists := imagesByID[imageID]
		if !exists {
			return nil, ErrAIImageStateConflict
		}

		result = append(result, image)
	}

	return result, nil
}

// normalizeCreateAIImageInput 在访问数据库前按迁移约束的口径校验并规范化创建输入。
//
// 校验与规范化一次完成，返回的结构体是唯一允许落库的取值：用户编号取 UUID 规范
// 文本，请求编号、对象键、文件名取去掉首尾空白后的内容。调用方如果拿原始输入去
// 写库，就会出现"按去空白后的长度校验、却把带空白且更长的原文写进 VARCHAR"的
// 漏判，因此这里把规范化结果作为唯一出口，不做分散的 TrimSpace 补丁。
// MIME 类型、尺寸与摘要是枚举或数值，不参与文本规范化，口径保持严格不变。
func normalizeCreateAIImageInput(
	input CreateAIImageInput,
) (CreateAIImageInput, error) {
	userID, err := requireAIImageUUID(input.UserID)
	if err != nil {
		return CreateAIImageInput{}, err
	}

	uploadRequestID, err := requireAIImageUploadRequestID(input.UploadRequestID)
	if err != nil {
		return CreateAIImageInput{}, err
	}

	objectKey, err := requireAIImageText(
		input.ObjectKey,
		aiImageObjectKeyMaxLength,
	)
	if err != nil {
		return CreateAIImageInput{}, err
	}

	originalFilename, err := requireAIImageText(
		input.OriginalFilename,
		aiImageOriginalFilenameMaxLength,
	)
	if err != nil {
		return CreateAIImageInput{}, err
	}

	if !isSupportedAIImageMIMEType(input.MIMEType) {
		return CreateAIImageInput{}, ErrInvalidAIImageInput
	}

	if input.SizeBytes < 1 || input.SizeBytes > aiImageSizeBytesMax {
		return CreateAIImageInput{}, ErrInvalidAIImageInput
	}

	if input.Width < 1 || input.Width > aiImageDimensionMax {
		return CreateAIImageInput{}, ErrInvalidAIImageInput
	}

	if input.Height < 1 || input.Height > aiImageDimensionMax {
		return CreateAIImageInput{}, ErrInvalidAIImageInput
	}

	if int64(input.Width)*int64(input.Height) > aiImagePixelCountMax {
		return CreateAIImageInput{}, ErrInvalidAIImageInput
	}

	if len(input.SHA256) != aiImageSHA256Length {
		return CreateAIImageInput{}, ErrInvalidAIImageInput
	}

	if input.UnboundTTL <= 0 {
		return CreateAIImageInput{}, ErrInvalidAIImageInput
	}

	input.UserID = userID
	input.UploadRequestID = uploadRequestID
	input.ObjectKey = objectKey
	input.OriginalFilename = originalFilename

	return input, nil
}

// requireAIImageUUID 校验并规范化一个 UUID 文本。
//
// 空白或无法解析的文本属于明显非法的输入，在访问数据库前拒绝；格式正确但不
// 存在或不属于当前用户的图片由调用方统一映射为 ErrAIImageNotFound。
func requireAIImageUUID(
	value string,
) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", ErrInvalidAIImageInput
	}

	parsed, err := uuid.Parse(trimmed)
	if err != nil {
		return "", ErrInvalidAIImageInput
	}

	return parsed.String(), nil
}

// requireAIImageUploadRequestID 校验并返回规范化的上传请求编号。
func requireAIImageUploadRequestID(
	value string,
) (string, error) {
	trimmed := strings.TrimSpace(value)
	length := utf8.RuneCountInString(trimmed)

	if length < 1 || length > aiImageUploadRequestIDMaxLength {
		return "", ErrInvalidAIImageInput
	}

	return trimmed, nil
}

// requireAIImageText 校验一段必填文本的字符数，返回去掉首尾空白后的内容。
func requireAIImageText(
	value string,
	maxLength int,
) (string, error) {
	trimmed := strings.TrimSpace(value)
	length := utf8.RuneCountInString(trimmed)

	if length < 1 || length > maxLength {
		return "", ErrInvalidAIImageInput
	}

	return trimmed, nil
}

// requireAIImageBindingIDs 校验 1～3 个互不重复的图片编号。
//
// 返回两个切片：按 UUID 升序排列的锁行顺序，以及调用方原始顺序的规范化编号。
// 两个切片都是新建的，调用方传入的切片内容不会被修改。
func requireAIImageBindingIDs(
	imageIDs []string,
) ([]string, []string, error) {
	count := len(imageIDs)
	if count < aiImageBindingMinCount || count > aiImageBindingMaxCount {
		return nil, nil, ErrInvalidAIImageInput
	}

	callerOrder := make([]string, 0, count)
	seen := make(map[string]struct{}, count)

	for _, raw := range imageIDs {
		parsed, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			return nil, nil, ErrInvalidAIImageInput
		}

		canonical := parsed.String()
		if _, duplicated := seen[canonical]; duplicated {
			return nil, nil, ErrInvalidAIImageInput
		}

		seen[canonical] = struct{}{}
		callerOrder = append(callerOrder, canonical)
	}

	// 复制后再排序：固定行锁顺序与删除流程一致，不原地修改调用方切片。
	lockOrder := make([]string, len(callerOrder))
	copy(lockOrder, callerOrder)
	sort.Strings(lockOrder)

	return lockOrder, callerOrder, nil
}

// normalizeAIImageBindingInput 在进入事务前校验并规范化图片绑定输入。
//
// 纯文本请求（nil 与空切片等价）直接短路返回 nil；带图请求必须是 1～3 个互不
// 重复的合法 UUID，且绑定周期大于零。返回的是调用方顺序下的规范 UUID 文本，
// 它是后续加锁、写引用与指纹比较的唯一口径：同一 UUID 的不同文本形式（大小写、
// 花括号、urn 前缀、去掉连字符）规范化后必须被识别为同一张图片，不能按原始
// 字符串逐字比较。调用方切片不被修改。
func normalizeAIImageBindingInput(
	imageIDs []string,
	boundTTL time.Duration,
) ([]string, error) {
	if len(imageIDs) == 0 {
		return nil, nil
	}

	if boundTTL <= 0 {
		return nil, ErrInvalidAIImageInput
	}

	_, callerOrder, err := requireAIImageBindingIDs(imageIDs)
	if err != nil {
		return nil, err
	}

	return callerOrder, nil
}

// insertMessageImages 按语义顺序把图片引用写到同一条用户消息上。
//
// ordinal 从 1 连续递增，顺序取调用方给出的语义顺序，而不是加锁时的 UUID 顺序；
// 空入参不写任何行。每条写入都检查影响行数，出现异常立即返回错误，由外层事务
// 整体回滚，不会留下部分引用。该函数只写引用，不延期、不续期。
func insertMessageImages(
	ctx context.Context,
	tx pgx.Tx,
	messageID string,
	images []model.AIImage,
) error {
	if len(images) == 0 {
		return nil
	}

	if len(images) > aiImageBindingMaxCount {
		return ErrInvalidAIImageInput
	}

	const query = `
		INSERT INTO message_images (
			message_id,
			image_id,
			ordinal
		)
		VALUES ($1::uuid, $2::uuid, $3)
	`

	for index, image := range images {
		tag, err := tx.Exec(ctx, query, messageID, image.ID, index+1)
		if err != nil {
			return err
		}

		if tag.RowsAffected() != 1 {
			return errAIImageMessageReferenceConsistency
		}
	}

	return nil
}

// aiImageMessageReferencesSelect 返回按 ordinal 升序读取消息图片引用的查询。
//
// JOIN 两侧都有 created_at，列清单必须带表限定名，否则会被判为歧义。
func aiImageMessageReferencesSelect() string {
	return "SELECT " + qualifiedAIImageColumnList("image") + ",\n" +
		"\t\tref.ordinal\n" +
		"\tFROM message_images AS ref\n" +
		"\tJOIN ai_images AS image\n" +
		"\t\tON image.id = ref.image_id\n" +
		"\tWHERE ref.message_id = $1::uuid\n" +
		"\tORDER BY ref.ordinal"
}

// qualifiedAIImageColumnList 给图片列清单的每一列加上表限定名。
//
// 限定名从唯一的列清单生成，避免再维护一份会与它漂移的 22 列常量。
func qualifiedAIImageColumnList(
	qualifier string,
) string {
	lines := strings.Split(strings.TrimSpace(aiImageColumnList), "\n")

	for index, line := range lines {
		column := strings.TrimSuffix(strings.TrimSpace(line), ",")
		lines[index] = qualifier + "." + column
	}

	return strings.Join(lines, ",\n\t\t")
}

// listMessageImages 按 ordinal 升序读取一条消息绑定的全部图片。
//
// 只读：不写库、不延期、不续期。ordinal 必须严格是 1、2、3… 连续序列，起点不是
// 1 或中间出现空洞都说明引用关系与写入约定不一致，此时返回一致性错误，而不是
// 静默跳过。要说明的边界：仅凭读到的 ordinal 无法发现"尾部引用整体丢失"
// （例如原本 1、2 而只剩 1），那种情况由 message_images.image_id 的外键
// RESTRICT 与唯一写入路径保证不发生，这里不假装能检测它。
//
// 零引用返回空切片；引用行存在但对应图片行读不到时，JOIN 会让该行消失，从而
// 在 ordinal 上留下空洞并被一致性检查拦下，不会静默丢弃。
func listMessageImages(
	ctx context.Context,
	queryer agentRunQueryer,
	messageID string,
) ([]model.AIImage, error) {
	rows, err := queryer.Query(
		ctx,
		aiImageMessageReferencesSelect(),
		messageID,
	)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	images := make([]model.AIImage, 0)

	for rows.Next() {
		var ordinal int

		image, err := scanAIImageRow(rows, &ordinal)
		if err != nil {
			return nil, err
		}

		if ordinal != len(images)+1 {
			return nil, errAIImageMessageReferenceConsistency
		}

		images = append(images, *image)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return images, nil
}

// aiImageIDsOf 取出图片快照按序的编号；没有图片时返回 nil，便于与零值比较。
func aiImageIDsOf(
	images []model.AIImage,
) []string {
	if len(images) == 0 {
		return nil
	}

	ids := make([]string, 0, len(images))

	for _, image := range images {
		ids = append(ids, image.ID)
	}

	return ids
}

// sameOrderedAIImageIDs 比较两组图片编号的数量与顺序是否逐一相同。
func sameOrderedAIImageIDs(
	left []string,
	right []string,
) bool {
	if len(left) != len(right) {
		return false
	}

	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}

	return true
}

// isSupportedAIImageMIMEType 与迁移里的 mime_type 检查约束保持同一允许列表。
func isSupportedAIImageMIMEType(
	mimeType string,
) bool {
	switch mimeType {
	case "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}

// durationToDatabaseMilliseconds 把正周期转成整数毫秒，向上取整。
//
// 调用方必须先确认周期大于零。这里用除法与取余分开判断，而不是先加
// (time.Millisecond - 1) 再除：后者在接近 time.Duration 上限的周期上会溢出。
// 向上取整保证正的极短周期不会退化成零。SQL 侧统一写成
// $n::bigint * INTERVAL '1 millisecond'，不使用浮点秒数。
func durationToDatabaseMilliseconds(
	duration time.Duration,
) int64 {
	milliseconds := int64(duration / time.Millisecond)
	if duration%time.Millisecond != 0 {
		milliseconds++
	}

	return milliseconds
}

// mapAIImageWriteError 把可预期的写入冲突映射成稳定业务错误。
//
// 只映射对象键部分唯一索引与用户外键：其余错误原样返回，不把数据库故障伪装
// 成业务冲突。
func mapAIImageWriteError(
	err error,
) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return nil
	}

	switch {
	case postgresError.Code == "23505" &&
		postgresError.ConstraintName == aiImageObjectKeyUniqueIndex:
		return ErrAIImageObjectKeyConflict

	case postgresError.Code == "23503" &&
		postgresError.ConstraintName == aiImageUserIDForeignKey:
		return ErrUserNotFound
	}

	return nil
}

// aiImageFingerprintMatches 比较重放请求与既有记录的五项文件指纹。
//
// original_filename、object_key 与 expires_at 不参与比较：文件名只是展示信息，
// 并发落败方必然可能生成不同随机键，到期时间由首次成功记录冻结。
func aiImageFingerprintMatches(
	image *model.AIImage,
	input CreateAIImageInput,
) bool {
	return image.SizeBytes == input.SizeBytes &&
		image.MIMEType == input.MIMEType &&
		image.Width == input.Width &&
		image.Height == input.Height &&
		bytes.Equal(image.SHA256, input.SHA256)
}

// replayAIImageCreate 处理幂等键冲突后的重放判定。
//
// 落败方在唯一索引上等待胜出事务结束后才会看到"没有返回行"，因此这里重新读取
// 必然能看到已提交的胜出记录。入参只接受规范化后的输入，按幂等键回查时不会用到
// 带空白的原文。指纹不同返回稳定冲突，不返回任何由本次输入拼出的伪结果；即使原
// 记录已经是墓碑也返回原墓碑，不新建图片。
func (r *AIImageRepository) replayAIImageCreate(
	ctx context.Context,
	input CreateAIImageInput,
) (*CreateAIImageResult, error) {
	image, err := r.queryAIImage(
		ctx,
		aiImageGetByUploadRequestQuery,
		input.UserID,
		input.UploadRequestID,
	)
	if err != nil {
		return nil, err
	}

	if !aiImageFingerprintMatches(image, input) {
		return nil, ErrAIImageUploadRequestConflict
	}

	return &CreateAIImageResult{
		Image:    *image,
		Replayed: true,
	}, nil
}

// queryAIImage 执行只返回一行的查询，并把无记录统一映射为不存在。
func (r *AIImageRepository) queryAIImage(
	ctx context.Context,
	query string,
	args ...any,
) (*model.AIImage, error) {
	image, err := scanAIImage(
		r.db.QueryRow(ctx, query, args...),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrAIImageNotFound
	}
	if err != nil {
		return nil, err
	}

	return image, nil
}

// queryAIImages 执行返回多行的查询，并按行顺序返回全部图片。
func queryAIImages(
	ctx context.Context,
	tx pgx.Tx,
	query string,
	args ...any,
) ([]model.AIImage, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	images := make([]model.AIImage, 0)

	for rows.Next() {
		image, err := scanAIImage(rows)
		if err != nil {
			return nil, err
		}

		images = append(images, *image)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return images, nil
}

// lockAIImageForUser 在所有者维度上锁住一行，并返回同一次数据库观察时间。
func lockAIImageForUser(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	imageID string,
) (*model.AIImage, time.Time, error) {
	var observedAt time.Time

	image, err := scanAIImageRow(
		tx.QueryRow(
			ctx,
			aiImageLockForUserQuery,
			imageID,
			userID,
		),
		&observedAt,
	)
	if err != nil {
		return nil, time.Time{}, err
	}

	return image, observedAt, nil
}

// lockAIImage 只按图片编号锁住一行，供没有所有者维度的清理路径使用。
func lockAIImage(
	ctx context.Context,
	tx pgx.Tx,
	imageID string,
) (*model.AIImage, time.Time, error) {
	var observedAt time.Time

	image, err := scanAIImageRow(
		tx.QueryRow(
			ctx,
			aiImageLockByIDQuery,
			imageID,
		),
		&observedAt,
	)
	if err != nil {
		return nil, time.Time{}, err
	}

	return image, observedAt, nil
}

// aiImageReferencedByMessage 判断图片是否已被任何消息引用。
func aiImageReferencedByMessage(
	ctx context.Context,
	tx pgx.Tx,
	imageID string,
) (bool, error) {
	var referenced bool

	err := tx.QueryRow(
		ctx,
		aiImageMessageReferencesQuery,
		imageID,
	).Scan(&referenced)
	if err != nil {
		return false, err
	}

	return referenced, nil
}

// scanAIImage 扫描 ai_images 的全部 22 个字段。
//
// 参数取 pgx.Row：QueryRow 的返回值可以直接传入，多行遍历时把 pgx.Rows 传进来
// 即可，每次调用都会推进一行。
func scanAIImage(
	row pgx.Row,
) (*model.AIImage, error) {
	return scanAIImageRow(row)
}

// scanAIImageRow 扫描固定 22 列，并允许追加同一行的其它列，例如数据库观察时间。
func scanAIImageRow(
	row pgx.Row,
	extraDestinations ...any,
) (*model.AIImage, error) {
	var image model.AIImage

	destinations := []any{
		&image.ID,
		&image.UserID,
		&image.UploadRequestID,
		&image.ObjectKey,
		&image.OriginalFilename,
		&image.MIMEType,
		&image.SizeBytes,
		&image.Width,
		&image.Height,
		&image.SHA256,
		&image.Status,
		&image.LastEffectiveBoundAt,
		&image.ExpiresAt,
		&image.DeleteAfter,
		&image.DeleteReason,
		&image.CleanupAttemptCount,
		&image.CleanupLeaseUntil,
		&image.NextCleanupAt,
		&image.CreatedAt,
		&image.UpdatedAt,
		&image.DeletedAt,
		&image.Version,
	}

	destinations = append(destinations, extraDestinations...)

	err := row.Scan(destinations...)
	if err != nil {
		return nil, err
	}

	// 摘要不能与驱动可能复用的缓冲区共享，返回前复制一份。
	image.SHA256 = append([]byte(nil), image.SHA256...)

	return &image, nil
}

// ---------------------------------------------------------------------------
// 视觉来源指纹
// ---------------------------------------------------------------------------

// visionSourceFingerprintDomain 是视觉来源指纹的域分隔常量。
//
// 常量自带算法版本：后续若要调整编码方式或增删参与字段，必须换一个新域常量
// 并显式演进版本，不能静默改变已有摘要的含义——否则旧行的指纹会被错误地
// 当成同一份输入而复用，等于跳过一次读图。域常量本身也按可变长字段编码。
const visionSourceFingerprintDomain = "starway:message-vision-analysis:v1"

// visionSourceFingerprintLength 是 SHA-256 摘要的原始字节长度，也是指纹编码里
// 单张图片内容摘要的长度：16 字节 UUID 用解析后的原始字节，图片内容摘要用原始
// 32 字节，两者都不加长度前缀，也不转成十六进制文本。
const visionSourceFingerprintLength = 32

// VisionSourceFingerprintImage 是参与视觉来源指纹的一张图片。
//
// ID 是 UUID 文本，SHA256 是原始 32 字节内容摘要。两者都在编码前严格校验：
// UUID 必须能解析、摘要必须正好 32 字节，任何非法长度或格式都返回固定输入
// 错误，不做字符串拼接、不做零值降级计算。规范 UUID 编码使用解析后的
// 16 字节 UUID；同一编号的带花括号或大写写法得到同一个指纹。
type VisionSourceFingerprintImage struct {
	// Ordinal 是这张图片在用户消息里的序号，必须从 1 开始连续递增。
	Ordinal int

	ID string

	SHA256 []byte
}

// VisionSourceFingerprintInput 是视觉来源指纹的全部输入。
//
// 字段与顺序即算法：域常量、用户消息持久化正文、图片数量、按 ordinal 的每张
// 图片（ordinal、规范 UUID 编码成的 16 字节 UUID、原始 32 字节 sha256）、
// model_name、prompt_version、persistence_schema_version。
type VisionSourceFingerprintInput struct {
	// MessageContent 是用户消息的持久化正文，原样参与编码：既不裁剪也不做
	// 任何规范化，避免两个不同的持久化正文被折叠成同一个指纹。
	MessageContent string

	// Images 按 ordinal 升序给出至少一张图片。
	Images []VisionSourceFingerprintImage

	ModelName string

	PromptVersion string

	SchemaVersion string
}

// ComputeVisionSourceFingerprint 计算视觉来源的 32 字节指纹。
//
// 编码规则只有这一处定义：
//
//   - 每个可变长字段先写 8 字节大端长度，再写它的 UTF-8 字节；
//   - 整数与长度使用固定宽度大端编码，图片数量与 ordinal 都是 8 字节；
//   - 规范 UUID 编码成 16 字节 UUID：严格解析后的原始字节，不加长度前缀；
//   - 图片内容摘要使用原始 32 字节，不转十六进制文本，也不加长度前缀。
//
// 因此字段边界由长度前缀决定，不存在拼接歧义。request_id、run_id、对象键、
// 临时地址、到期时间、文件名、MIME、宽高、字节数、repaired 与数据库版本号
// 都不参与：它们变化不会改变指纹。
func ComputeVisionSourceFingerprint(
	input VisionSourceFingerprintInput,
) ([]byte, error) {
	if strings.TrimSpace(input.MessageContent) == "" {
		return nil, ErrInvalidVisionAnalysisInput
	}

	if len(input.Images) < 1 {
		return nil, ErrInvalidVisionAnalysisInput
	}

	modelName, err := requireVisionSourceVersion(input.ModelName)
	if err != nil {
		return nil, err
	}

	promptVersion, err := requireVisionSourceVersion(input.PromptVersion)
	if err != nil {
		return nil, err
	}

	schemaVersion, err := requireVisionSourceVersion(input.SchemaVersion)
	if err != nil {
		return nil, err
	}

	ordered := make([]uuid.UUID, 0, len(input.Images))

	for index, image := range input.Images {
		if image.Ordinal != index+1 ||
			len(image.SHA256) != visionSourceFingerprintLength {
			return nil, ErrInvalidVisionAnalysisInput
		}

		parsed, err := uuid.Parse(strings.TrimSpace(image.ID))
		if err != nil {
			return nil, ErrInvalidVisionAnalysisInput
		}

		ordered = append(ordered, parsed)
	}

	encoded := make([]byte, 0, 1024)

	encoded = appendVisionFingerprintText(encoded, visionSourceFingerprintDomain)
	encoded = appendVisionFingerprintText(encoded, input.MessageContent)
	encoded = appendVisionFingerprintInteger(encoded, int64(len(ordered)))

	for index, image := range input.Images {
		encoded = appendVisionFingerprintInteger(encoded, int64(image.Ordinal))

		// 16 字节 UUID：规范 UUID 的字节序与文本写法无关，也不加长度前缀。
		encoded = append(encoded, ordered[index][:]...)
		encoded = append(encoded, image.SHA256...)
	}

	encoded = appendVisionFingerprintText(encoded, modelName)
	encoded = appendVisionFingerprintText(encoded, promptVersion)
	encoded = appendVisionFingerprintText(encoded, schemaVersion)

	digest := sha256.Sum256(encoded)

	return digest[:], nil
}

// appendVisionFingerprintText 写入一个可变长字段：8 字节大端长度 + UTF-8 字节。
func appendVisionFingerprintText(
	buffer []byte,
	value string,
) []byte {
	buffer = appendVisionFingerprintInteger(buffer, int64(len(value)))

	return append(buffer, value...)
}

// appendVisionFingerprintInteger 按固定宽度大端写入一个整数或长度。
func appendVisionFingerprintInteger(
	buffer []byte,
	value int64,
) []byte {
	return binary.BigEndian.AppendUint64(buffer, uint64(value))
}

// imageClarificationFingerprintDomain 是澄清继续运行指纹的域分隔常量。
//
// 与普通运行的域常量不同：同一批图片、同一段回答，只要来自不同的运行语义，
// 就不能得到同一个指纹，否则澄清继续会被误认为可以直接复用普通分析。
const imageClarificationFingerprintDomain = "image-clarification-v1"

// VisionAnalysisClarificationSource 是澄清继续运行独有的来源事实。
//
// 三个字段都来自已经提交的澄清行与原分析行：澄清编号、原运行的 32 字节来源
// 指纹、以及规范化后的用户回答。它们与当前有序图片、当前三个版本字段一起
// 决定澄清继续这份读图结果的指纹。
//
// repaired 不在其中：它是模型调用之后才知道的输出事实，候选查询阶段根本无法
// 预知，把它写进指纹会让"同一输入"在修复前后得到两个指纹。
type VisionAnalysisClarificationSource struct {
	ClarificationID string

	// SourceFingerprint 是原运行（产生澄清的那次读图）的 32 字节来源指纹。
	SourceFingerprint []byte

	// AnswerContent 必须是已经规范化的回答：首尾无空白、1～2000 字符。
	AnswerContent string
}

// ComputeImageClarificationFingerprint 计算澄清继续读图结果的 32 字节指纹。
//
// 编码规则与普通来源指纹共用同一组原语，只换域标记与字段序列：
//
//   - 长度前缀编码的域常量 "image-clarification-v1"；
//   - 原 source_fingerprint 原始 32 字节，不加长度前缀；
//   - clarification_id 编码成 16 字节 UUID 原始值，不加长度前缀；
//   - 长度前缀编码的规范化回答；
//   - 图片数量的 8 字节大端整数；
//   - 每张图片：ordinal 的 8 字节大端整数、image_id 的 16 字节原始值、
//     SHA-256 的原始 32 字节；
//   - 长度前缀编码的 model_name、prompt_version、persistence_schema_version。
//
// 因此固定宽度字段没有歧义，可变长字段的边界由长度前缀决定。
func ComputeImageClarificationFingerprint(
	source VisionAnalysisClarificationSource,
	images []VisionSourceFingerprintImage,
	modelName string,
	promptVersion string,
	schemaVersion string,
) ([]byte, error) {
	clarificationID, err := uuid.Parse(
		strings.TrimSpace(source.ClarificationID),
	)
	if err != nil {
		return nil, ErrInvalidVisionAnalysisInput
	}

	if len(source.SourceFingerprint) != visionSourceFingerprintLength {
		return nil, ErrInvalidVisionAnalysisInput
	}

	answer, err := requireClarificationAnswer(source.AnswerContent)
	if err != nil {
		return nil, err
	}

	ordered, err := requireVisionFingerprintImages(images)
	if err != nil {
		return nil, err
	}

	normalizedModel, err := requireVisionSourceVersion(modelName)
	if err != nil {
		return nil, err
	}

	normalizedPrompt, err := requireVisionSourceVersion(promptVersion)
	if err != nil {
		return nil, err
	}

	normalizedSchema, err := requireVisionSourceVersion(schemaVersion)
	if err != nil {
		return nil, err
	}

	encoded := make([]byte, 0, 1024)

	encoded = appendVisionFingerprintText(
		encoded,
		imageClarificationFingerprintDomain,
	)
	encoded = append(encoded, source.SourceFingerprint...)
	encoded = append(encoded, clarificationID[:]...)
	encoded = appendVisionFingerprintText(encoded, answer)
	encoded = appendVisionFingerprintInteger(encoded, int64(len(ordered)))

	for index, image := range images {
		encoded = appendVisionFingerprintInteger(encoded, int64(image.Ordinal))

		// 16 字节 UUID 与原始 32 字节摘要：与普通来源指纹完全相同的写法。
		encoded = append(encoded, ordered[index][:]...)
		encoded = append(encoded, image.SHA256...)
	}

	encoded = appendVisionFingerprintText(encoded, normalizedModel)
	encoded = appendVisionFingerprintText(encoded, normalizedPrompt)
	encoded = appendVisionFingerprintText(encoded, normalizedSchema)

	digest := sha256.Sum256(encoded)

	return digest[:], nil
}

// requireVisionFingerprintImages 校验有序图片并返回解析后的 16 字节 UUID。
//
// 抽取成共用校验：普通来源指纹与澄清指纹对图片的要求完全一致，两处各写一遍
// 迟早会出现一处放宽、一处收紧。
func requireVisionFingerprintImages(
	images []VisionSourceFingerprintImage,
) ([]uuid.UUID, error) {
	if len(images) < 1 {
		return nil, ErrInvalidVisionAnalysisInput
	}

	ordered := make([]uuid.UUID, 0, len(images))

	for index, image := range images {
		if image.Ordinal != index+1 ||
			len(image.SHA256) != visionSourceFingerprintLength {
			return nil, ErrInvalidVisionAnalysisInput
		}

		parsed, err := uuid.Parse(strings.TrimSpace(image.ID))
		if err != nil {
			return nil, ErrInvalidVisionAnalysisInput
		}

		ordered = append(ordered, parsed)
	}

	return ordered, nil
}

// requireClarificationAnswer 校验净化后的澄清回答。
//
// 只接受已经规范化的文本：带首尾空白的回答意味着调用方没走服务层的规范化，
// 这里不替它裁剪——裁剪会让两个不同的回答折叠成同一个指纹。
func requireClarificationAnswer(
	value string,
) (string, error) {
	length := utf8.RuneCountInString(value)

	if length < 1 ||
		length > visionAnalysisClarificationAnswerMaxLength ||
		!utf8.ValidString(value) ||
		value != strings.TrimSpace(value) {
		return "", ErrInvalidVisionAnalysisInput
	}

	return value, nil
}

// requireVisionSourceVersion 校验一个来源版本字段：1～100 个字符，且首尾没有空白。
//
// 与协议层的 _require_vision_source_version 同一口径：带首尾空白意味着写进来的
// 不是协议里那个版本字符串。这里不裁剪后继续使用，裁剪会把两个不同的来源伪装
// 成同一个版本，也会让指纹与实际配置不一致。
func requireVisionSourceVersion(
	value string,
) (string, error) {
	length := utf8.RuneCountInString(value)

	if length < 1 || length > visionAnalysisVersionMaxLength ||
		!utf8.ValidString(value) ||
		value != strings.TrimSpace(value) {
		return "", ErrInvalidVisionAnalysisInput
	}

	return value, nil
}

// requireVisionAnalysisStatus 校验并返回三种合法视觉状态之一。
func requireVisionAnalysisStatus(
	value string,
) (string, error) {
	switch value {
	case model.VisionAnalysisStatusSufficient,
		model.VisionAnalysisStatusNeedsClarification,
		model.VisionAnalysisStatusNeedsReupload:
		return value, nil
	default:
		return "", ErrInvalidVisionAnalysisInput
	}
}

// ---------------------------------------------------------------------------
// 精简投影
// ---------------------------------------------------------------------------

// VisionAnalysisProjectionInput 是精简投影的全部输入。
//
// 只接受已经通过协议校验的结构字段，调用方不得把模型原始响应或未校验的 JSON
// 传进来。Status 必填，其余字段为空表示该段不出现，都不参与指纹。
type VisionAnalysisProjectionInput struct {
	Status string

	CombinedProblemText *string

	ClarificationQuestion *string

	ReuploadReason *string

	// UncertaintyDescriptions 按原顺序给出 uncertainty.description。
	UncertaintyDescriptions []string
}

// BuildVisionAnalysisProjection 生成确定性的精简投影文本。
//
// 格式固定，每段一行，用换行连接：
//
//	视觉状态：<status>
//	题目：<combined_problem_text>
//	澄清问题：<clarification_question>
//	重新上传原因：<reupload_reason>
//	未解决疑点：<按原顺序用中文分号连接的 uncertainty.description>
//
// 每段先去首尾空白、统一换行为 \n，取值为空的可选段整段省略；多条疑点用"；"
// 连接并保持原顺序。最终按 Unicode 字符截断到最多 4000 字符，截断时保留一个
// …，且总长度仍不超过 4000；不截断 UTF-8 字节。
func BuildVisionAnalysisProjection(
	input VisionAnalysisProjectionInput,
) (string, error) {
	status, err := requireVisionAnalysisStatus(input.Status)
	if err != nil {
		return "", err
	}

	segments := []string{"视觉状态：" + status}

	for _, optional := range []struct {
		label string
		value *string
	}{
		{"题目：", input.CombinedProblemText},
		{"澄清问题：", input.ClarificationQuestion},
		{"重新上传原因：", input.ReuploadReason},
	} {
		if optional.value == nil {
			continue
		}

		text := normalizeVisionProjectionText(*optional.value)
		if text == "" {
			continue
		}

		segments = append(segments, optional.label+text)
	}

	uncertainties := make([]string, 0, len(input.UncertaintyDescriptions))

	for _, description := range input.UncertaintyDescriptions {
		text := normalizeVisionProjectionText(description)
		if text == "" {
			continue
		}

		uncertainties = append(uncertainties, text)
	}

	if len(uncertainties) > 0 {
		segments = append(
			segments,
			"未解决疑点："+strings.Join(uncertainties, "；"),
		)
	}

	projection := truncateVisionProjection(strings.Join(segments, "\n"))

	// 状态本身非空，正常不会走到这里；保留分支是为了让任何后续改动都无法
	// 写出一条空投影。
	if strings.TrimSpace(projection) == "" {
		return "", ErrInvalidVisionAnalysisInput
	}

	return projection, nil
}

// normalizeVisionProjectionText 逐段规范化：统一换行后去掉首尾空白。
func normalizeVisionProjectionText(
	value string,
) string {
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	return strings.TrimSpace(normalized)
}

// truncateVisionProjection 按 Unicode 字符截断到最多 4000 字符，截断时保留 …。
func truncateVisionProjection(
	value string,
) string {
	if utf8.RuneCountInString(value) <= visionAnalysisCompactProjectionMaxLength {
		return value
	}

	runes := []rune(value)

	return string(runes[:visionAnalysisCompactProjectionMaxLength-1]) + "…"
}

// requireVisionAnalysisProjection 校验投影非空、不超过 4000 字符且没有 \r。
//
// 换行统一成 \n 是投影的格式约定：数据库只数长度，不会替调用方规范化，
// 因此这里直接拒绝带 \r 的输入，而不是静默写入两种换行混排的文本。
func requireVisionAnalysisProjection(
	value string,
) error {
	if strings.TrimSpace(value) == "" ||
		strings.ContainsRune(value, '\r') {
		return ErrInvalidVisionAnalysisInput
	}

	if utf8.RuneCountInString(value) > visionAnalysisCompactProjectionMaxLength {
		return ErrInvalidVisionAnalysisInput
	}

	return nil
}

// ---------------------------------------------------------------------------
// message_vision_analyses 仓储
// ---------------------------------------------------------------------------

// visionAnalysisColumnExpressions 是 message_vision_analyses 全部 14 个字段的固定
// 读取顺序：repaired 由任务 11 的新迁移追加在最后，与迁移的物理列顺序保持一致。
// 读取顺序必须与 scanMessageVisionAnalysis 的扫描顺序逐列对应。
var visionAnalysisColumnExpressions = []string{
	"id::text",
	"message_id::text",
	"agent_run_id::text",
	"source_fingerprint",
	"status",
	"model_name",
	"prompt_version",
	"schema_version",
	"analysis_json",
	"compact_projection",
	"created_at",
	"updated_at",
	"version",
	"repaired",
}

// visionAnalysisColumns 按给定表别名拼出读取列表。
//
// 候选查询同时连接 agent_runs、conversations、messages 与 message_vision_analyses，
// id、status、created_at 等列名在多张表里重名；裸列名会被 PostgreSQL 判为歧义
// （42702），因此候选查询必须逐列带上 analysis 别名。两种写法都从同一份声明派生，
// 不会出现两处手工维护后悄悄错位。
func visionAnalysisColumns(
	alias string,
) string {
	columns := make([]string, 0, len(visionAnalysisColumnExpressions))

	for _, expression := range visionAnalysisColumnExpressions {
		if alias == "" {
			columns = append(columns, expression)

			continue
		}

		columns = append(columns, alias+"."+expression)
	}

	return "\n\t\t" + strings.Join(columns, ",\n\t\t") + "\n"
}

// visionAnalysisColumnList 是不带表别名的读取列表，供插入返回与按键读取使用。
var visionAnalysisColumnList = visionAnalysisColumns("")

// visionAnalysisInsertQuery 按 (message_id, source_fingerprint) 幂等插入一行分析。
//
// 插入在同一个语句里原子校验消息与运行的真实关系：候选 CTE 要求运行的
// user_message_id 就是这条消息、两者属于同一会话、运行是主线运行、消息角色是
// user。表上那两条独立外键只能证明两行分别存在，证明不了它们属于同一次运行；
// 关系不成立时候选没有产出，任何行都不会被写入。
//
// 幂等键冲突时 DO NOTHING 不返回行：并发落败方会先等待胜出事务结束，再由调用方
// 读取已提交结果并逐字段比较，因此既不需要"先查再插"，也不会用无条件
// DO UPDATE 覆盖模型、版本或分析内容。created_at 与 updated_at 来自同一次
// clock_timestamp() 观察，不使用本机时钟，也不依赖列默认值。
var visionAnalysisInsertQuery = `
	WITH observed AS (
		SELECT clock_timestamp() AS now
	),
	candidate AS (
		SELECT
			message.id AS message_id,
			run.id AS agent_run_id
		FROM messages AS message
		JOIN agent_runs AS run
			ON run.id = $2::uuid
			AND run.user_message_id = message.id
			AND run.mode = 'main'
		WHERE message.id = $1::uuid
			AND message.role = 'user'
			AND message.conversation_id = run.conversation_id
	)
	INSERT INTO message_vision_analyses (
		message_id,
		agent_run_id,
		source_fingerprint,
		status,
		model_name,
		prompt_version,
		schema_version,
		analysis_json,
		compact_projection,
		created_at,
		updated_at,
		repaired
	)
	SELECT
		candidate.message_id,
		candidate.agent_run_id,
		$3::bytea,
		$4,
		$5,
		$6,
		$7,
		$8::jsonb,
		$9,
		observed.now,
		observed.now,
		$10
	FROM candidate
	CROSS JOIN observed
	ON CONFLICT (message_id, source_fingerprint)
		DO NOTHING
	RETURNING ` + visionAnalysisColumnList

// visionAnalysisRelationshipQuery 判定消息与运行的关系是否成立。
//
// 只在插入没有返回行时使用：区分"幂等键冲突"与"消息与运行关系不成立"。它是
// 只读判别，不是写入前的检查——写不写完全由插入语句自己的 JOIN 决定，因此
// 判断出错也不会产生半写状态。
var visionAnalysisRelationshipQuery = `
	SELECT EXISTS (
		SELECT 1
		FROM messages AS message
		JOIN agent_runs AS run
			ON run.id = $2::uuid
			AND run.user_message_id = message.id
			AND run.mode = 'main'
		WHERE message.id = $1::uuid
			AND message.role = 'user'
			AND message.conversation_id = run.conversation_id
	)
`

// visionAnalysisGetByFingerprintQuery 按幂等键读取既有分析行。
var visionAnalysisGetByFingerprintQuery = `
	SELECT ` + visionAnalysisColumnList + `
	FROM message_vision_analyses
	WHERE message_id = $1::uuid
		AND source_fingerprint = $2::bytea
`

// visionAnalysisCandidateReadQuery 读取当前运行可以直接复用的候选分析。
//
// 全部授权与关系条件都在这一条只读 SQL 里：当前运行必须属于给定用户、给定
// 会话且是 main 运行；只有 retry_of_run_id 非空才可能命中，而且只取直接父运行，
// 不沿重试链递归搜索；父运行必须是同一会话的 main 运行；分析必须挂在父运行的
// 用户消息上，并且确实由父运行产生。查询不读对象键、临时地址或任何图片字节。
//
// 读取列表逐列带 analysis 别名：这条查询里 id、status、created_at 等列名在多张
// 已连接的表里重名，裸列名会被 PostgreSQL 判为歧义。
var visionAnalysisCandidateReadQuery = `
	SELECT ` + visionAnalysisColumns("analysis") + `
	FROM agent_runs AS current_run
	JOIN conversations AS conversation
		ON conversation.id = current_run.conversation_id
		AND conversation.user_id = $2::uuid
	JOIN agent_runs AS parent_run
		ON parent_run.id = current_run.retry_of_run_id
		AND parent_run.mode = 'main'
		AND parent_run.conversation_id = current_run.conversation_id
	JOIN messages AS parent_message
		ON parent_message.id = parent_run.user_message_id
		AND parent_message.conversation_id = current_run.conversation_id
		AND parent_message.role = 'user'
	JOIN message_vision_analyses AS analysis
		ON analysis.agent_run_id = parent_run.id
		AND analysis.message_id = parent_message.id
	WHERE current_run.id = $1::uuid
		AND current_run.conversation_id = $3::uuid
		AND current_run.mode = 'main'
		AND current_run.retry_of_run_id IS NOT NULL
`

// SaveMessageVisionAnalysisInput 是一次视觉分析保存的全部输入。
//
// 只接受已经通过协议校验的结构化结果：不接收临时地址、对象键、Base64、
// 图片字节或模型原始响应。Repaired 独立成列，不写进 AnalysisJSON；
// AnalysisJSON 只保存分析对象本身，不是整个协议事件。
type SaveMessageVisionAnalysisInput struct {
	MessageID string

	AgentRunID string

	// SourceFingerprint 必须是原始 32 字节来源指纹。
	//
	// 普通运行由调用方计算后传入；澄清继续运行必须留空并改用 Clarification，
	// 由仓储自己重算，避免同一个指纹有两位作者。
	SourceFingerprint []byte

	// Clarification 非空表示这次读图属于澄清继续运行。
	//
	// 指纹不再由调用方给出：仓储用 ComputeImageClarificationFingerprint 从
	// 澄清编号、原运行指纹、规范化回答与当前有序图片重算，与候选读取路径
	// 共用同一个函数，两条路径不会算出两个指纹。
	Clarification *VisionAnalysisClarificationSource

	// Images 是本次读图的有序图片，仅在 Clarification 非空时使用。
	// 普通运行已在 SourceFingerprint 里固化过图片，这里必须留空。
	Images []VisionSourceFingerprintImage

	Status string

	ModelName string

	PromptVersion string

	SchemaVersion string

	Repaired bool

	AnalysisJSON json.RawMessage

	CompactProjection string
}

// SaveMessageVisionAnalysisResult 是保存结果。
//
// Replayed 为真表示这次调用读回了已经提交的同一行，没有产生新写入。
type SaveMessageVisionAnalysisResult struct {
	Analysis model.MessageVisionAnalysis

	Replayed bool
}

// VisionAnalysisCandidateQuery 是重试候选读取的全部输入。
//
// MessageContent 与 Images 是当前这次运行真正要分析的输入：仓储用候选行自己的
// 三个版本字段重算这份输入的指纹，只有与行里的指纹完全相等才返回候选。
//
// Clarification 非空表示当前运行是澄清继续运行：重算口径随之切换成澄清指纹，
// 与保存路径调用的是同一个函数。此时 MessageContent 不参与指纹（澄清指纹用
// 的是回答原文），但仍保留在结构里，使普通与澄清两条路径的形状一致。
type VisionAnalysisCandidateQuery struct {
	RunID string

	UserID string

	ConversationID string

	MessageContent string

	Images []VisionSourceFingerprintImage

	Clarification *VisionAnalysisClarificationSource
}

// SaveMessageVisionAnalysis 保存一份视觉分析，幂等键是消息与源指纹。
//
// 固定流程：先做全部本地校验，再开启事务插入整行；插入语句自己原子校验消息与
// 运行的真实关系，关系不成立就一行都不写；幂等键冲突时只读取既有行，逐字段
// 比较后判定为幂等重放或稳定状态冲突；提交成功才报告成功，提交返回错误时只
// 报告 ErrVisionAnalysisSaveResultUncertain，不暴露底层文本。
func (r *AIImageRepository) SaveMessageVisionAnalysis(
	ctx context.Context,
	input SaveMessageVisionAnalysisInput,
) (*SaveMessageVisionAnalysisResult, error) {
	normalized, err := normalizeSaveMessageVisionAnalysisInput(input)
	if err != nil {
		return nil, err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	analysis, err := scanMessageVisionAnalysis(
		tx.QueryRow(
			ctx,
			visionAnalysisInsertQuery,
			normalized.MessageID,
			normalized.AgentRunID,
			normalized.SourceFingerprint,
			normalized.Status,
			normalized.ModelName,
			normalized.PromptVersion,
			normalized.SchemaVersion,
			normalized.AnalysisJSON,
			normalized.CompactProjection,
			normalized.Repaired,
		),
	)

	switch {
	case err == nil:
		// 只有提交成功才能报告保存成功。Commit 返回错误时这一行可能已经落库，
		// 上层若据此重新生成分析就会产生第二份结果，因此只报告结果不确定。
		if err := tx.Commit(ctx); err != nil {
			return nil, ErrVisionAnalysisSaveResultUncertain
		}

		return &SaveMessageVisionAnalysisResult{
			Analysis: *analysis,
			Replayed: false,
		}, nil

	case errors.Is(err, pgx.ErrNoRows):
		// 没有返回行有两种可能：幂等键冲突，或消息与运行关系不成立（候选 CTE
		// 没有产出，插入自然没有行）。这条路径没有任何写入，先结束只读事务，
		// 再只读判定是哪种，不制造没有意义的提交不确定性。
		_ = tx.Rollback(ctx)

		related, err := visionAnalysisRelationshipHolds(
			ctx,
			r.db,
			normalized.MessageID,
			normalized.AgentRunID,
		)
		if err != nil {
			return nil, err
		}

		if !related {
			// 关系不成立与幂等键冲突共用同一个稳定冲突：两条外键各自存在与否
			// 属于数据库内部事实，不进入对外错误。
			return nil, ErrVisionAnalysisStateConflict
		}

		return r.replayVisionAnalysisSave(ctx, normalized)

	default:
		// 写入失败时事务必然已经进入错误状态，由延迟回滚收尾。
		if mapped := mapVisionAnalysisWriteError(err); mapped != nil {
			return nil, mapped
		}

		return nil, err
	}
}

// LoadVisionAnalysisCandidate 读取当前运行可以直接复用的视觉分析候选。
//
// 只有当前运行的直接父运行已经产生过一份分析、且用候选行自己的三个版本字段
// 重算出来的当前输入指纹与行里的 32 字节指纹完全相等时才返回它。没有任何
// 候选、候选行自身不完整或指纹不符都返回 (nil, nil)：复用只是省一次读图的
// 优化，不兼容不是用户错误，调用方应当照常下载并按新结果读图。
func (r *AIImageRepository) LoadVisionAnalysisCandidate(
	ctx context.Context,
	query VisionAnalysisCandidateQuery,
) (*model.MessageVisionAnalysis, error) {
	normalized, err := normalizeVisionAnalysisCandidateQuery(query)
	if err != nil {
		return nil, err
	}

	analysis, err := scanMessageVisionAnalysis(
		r.db.QueryRow(
			ctx,
			visionAnalysisCandidateReadQuery,
			normalized.RunID,
			normalized.UserID,
			normalized.ConversationID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	fingerprint, err := computeVisionAnalysisCandidateFingerprint(
		normalized,
		analysis.ModelName,
		analysis.PromptVersion,
		analysis.SchemaVersion,
	)
	if err != nil {
		// 行里的版本字段或当前输入无法构成合法指纹：这一行不是"完整成功
		// 持久化行"，不返回候选，让调用方正常重新读图。当前输入本身是否合法
		// 最终由保存路径把关，这里不猜测、也不做降级比较。
		return nil, nil
	}

	if !bytes.Equal(fingerprint, analysis.SourceFingerprint) {
		// 指纹不符说明这条候选不对应当前输入：不发送候选，绝不"近似复用"。
		return nil, nil
	}

	return analysis, nil
}

// resolveVisionAnalysisFingerprint 决定一次读图使用哪个 32 字节来源指纹。
//
// 普通运行与澄清继续运行的口径在这里分叉：普通运行采用调用方算好的指纹，
// 澄清继续运行由仓储用澄清编号、原运行指纹、规范化回答与当前有序图片重算。
// 保存路径与候选读取路径都经过这一个函数，因此不会出现"保存按澄清口径、
// 候选按普通口径"这种两侧各算一次的偏差。
func resolveVisionAnalysisFingerprint(
	clarification *VisionAnalysisClarificationSource,
	sourceFingerprint []byte,
	images []VisionSourceFingerprintImage,
	modelName string,
	promptVersion string,
	schemaVersion string,
) ([]byte, error) {
	if clarification == nil {
		// 普通运行不接受图片：图片已经固化在调用方给出的指纹里，再传一份
		// 说明调用方以为这里会重算，宁可拒绝也不替它挑一个来源。
		if len(images) != 0 {
			return nil, ErrInvalidVisionAnalysisInput
		}

		if len(sourceFingerprint) != visionSourceFingerprintLength {
			return nil, ErrInvalidVisionAnalysisInput
		}

		return append([]byte(nil), sourceFingerprint...), nil
	}

	// 澄清继续运行的指纹只能有一个作者：这里重算，因此拒绝同时传指纹。
	if len(sourceFingerprint) != 0 {
		return nil, ErrInvalidVisionAnalysisInput
	}

	return ComputeImageClarificationFingerprint(
		*clarification,
		images,
		modelName,
		promptVersion,
		schemaVersion,
	)
}

// computeVisionAnalysisCandidateFingerprint 按候选所属运行的口径重算当前输入指纹。
//
// 普通重试运行用消息内容、当前有序图片与候选行自己的三个版本字段重算；澄清
// 继续运行改用澄清口径，与保存路径调用的是同一个 ComputeImageClarificationFingerprint。
// 两条路径的差异只在"用哪组来源事实"，编码与字段顺序完全共用。
func computeVisionAnalysisCandidateFingerprint(
	query VisionAnalysisCandidateQuery,
	modelName string,
	promptVersion string,
	schemaVersion string,
) ([]byte, error) {
	if query.Clarification != nil {
		return ComputeImageClarificationFingerprint(
			*query.Clarification,
			query.Images,
			modelName,
			promptVersion,
			schemaVersion,
		)
	}

	return ComputeVisionSourceFingerprint(
		VisionSourceFingerprintInput{
			MessageContent: query.MessageContent,
			Images:         query.Images,
			ModelName:      modelName,
			PromptVersion:  promptVersion,
			SchemaVersion:  schemaVersion,
		},
	)
}

// normalizeSaveMessageVisionAnalysisInput 在访问数据库前校验并复制全部输入。
//
// 投影只校验边界与换行，不做截断：截断是投影构造方的职责，写入方宁可拒绝
// 也不静默改写要落库的文本。
func normalizeSaveMessageVisionAnalysisInput(
	input SaveMessageVisionAnalysisInput,
) (SaveMessageVisionAnalysisInput, error) {
	var normalized SaveMessageVisionAnalysisInput

	messageID, err := requireAIImageUUID(input.MessageID)
	if err != nil {
		return normalized, ErrInvalidVisionAnalysisInput
	}

	agentRunID, err := requireAIImageUUID(input.AgentRunID)
	if err != nil {
		return normalized, ErrInvalidVisionAnalysisInput
	}

	status, err := requireVisionAnalysisStatus(input.Status)
	if err != nil {
		return normalized, err
	}

	modelName, err := requireVisionSourceVersion(input.ModelName)
	if err != nil {
		return normalized, err
	}

	promptVersion, err := requireVisionSourceVersion(input.PromptVersion)
	if err != nil {
		return normalized, err
	}

	schemaVersion, err := requireVisionSourceVersion(input.SchemaVersion)
	if err != nil {
		return normalized, err
	}

	if err := requireVisionAnalysisJSONObject(input.AnalysisJSON); err != nil {
		return normalized, err
	}

	if err := requireVisionAnalysisProjection(input.CompactProjection); err != nil {
		return normalized, err
	}

	fingerprint, err := resolveVisionAnalysisFingerprint(
		input.Clarification,
		input.SourceFingerprint,
		input.Images,
		modelName,
		promptVersion,
		schemaVersion,
	)
	if err != nil {
		return normalized, err
	}

	return SaveMessageVisionAnalysisInput{
		MessageID:         messageID,
		AgentRunID:        agentRunID,
		SourceFingerprint: fingerprint,
		Status:            status,
		ModelName:         modelName,
		PromptVersion:     promptVersion,
		SchemaVersion:     schemaVersion,
		Repaired:          input.Repaired,
		AnalysisJSON:      json.RawMessage(append([]byte(nil), input.AnalysisJSON...)),
		CompactProjection: input.CompactProjection,
	}, nil
}

// normalizeVisionAnalysisCandidateQuery 校验候选读取的三个编号。
func normalizeVisionAnalysisCandidateQuery(
	query VisionAnalysisCandidateQuery,
) (VisionAnalysisCandidateQuery, error) {
	var normalized VisionAnalysisCandidateQuery

	runID, err := requireAIImageUUID(query.RunID)
	if err != nil {
		return normalized, ErrInvalidVisionAnalysisInput
	}

	userID, err := requireAIImageUUID(query.UserID)
	if err != nil {
		return normalized, ErrInvalidVisionAnalysisInput
	}

	conversationID, err := requireAIImageUUID(query.ConversationID)
	if err != nil {
		return normalized, ErrInvalidVisionAnalysisInput
	}

	normalized.RunID = runID
	normalized.UserID = userID
	normalized.ConversationID = conversationID
	normalized.MessageContent = query.MessageContent
	normalized.Images = query.Images
	normalized.Clarification = query.Clarification

	return normalized, nil
}

// requireVisionAnalysisJSONObject 校验分析 JSON 是一个对象且不超过 64 KiB。
//
// 只做结构性检查：JSONB 会重排键并规范化空白，因此这里不比较原文，也不假装
// 能替代协议层的内容校验；数据库的 jsonb_typeof 与长度约束仍是最后一道闸门。
func requireVisionAnalysisJSONObject(
	value json.RawMessage,
) error {
	if len(value) == 0 || len(value) > visionAnalysisAnalysisJSONMaxBytes {
		return ErrInvalidVisionAnalysisInput
	}

	var object map[string]json.RawMessage

	if err := json.Unmarshal(value, &object); err != nil {
		return ErrInvalidVisionAnalysisInput
	}

	// 数组、字符串、数字与 null 都能被解码成功，但不会是 JSON 对象。
	if object == nil {
		return ErrInvalidVisionAnalysisInput
	}

	return nil
}

// mapVisionAnalysisWriteError 把可预期的写入冲突映射成稳定业务错误。
//
// 只映射"一次运行一份分析"的唯一索引与两条外键：其余错误原样返回，不把数据库
// 故障伪装成业务冲突。校验约束在本地已经拦过，这里不为它们兜底。
func mapVisionAnalysisWriteError(
	err error,
) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return nil
	}

	switch {
	case postgresError.Code == "23505" &&
		postgresError.ConstraintName == visionAnalysisAgentRunUniqueIndex:
		return ErrVisionAnalysisStateConflict

	case postgresError.Code == "23503" &&
		(postgresError.ConstraintName == visionAnalysisMessageIDForeignKey ||
			postgresError.ConstraintName == visionAnalysisAgentRunIDForeignKey):
		// 消息与运行的真实关系已经在插入语句里原子校验过：走到这里的外键错误
		// 只可能是"候选行成立之后、写入之前"目标行被并发删除的竞态。仍然按
		// 同一个稳定冲突返回，不泄漏哪一侧缺失。
		return ErrVisionAnalysisStateConflict
	}

	return nil
}

// visionAnalysisRelationshipHolds 报告消息与运行的关系是否成立。
//
// 只读判别，只在插入没有返回行之后调用：它决定返回"关系不成立"还是走重放比较，
// 不参与"要不要写"的判断。查询既不返回哪条记录存在，也不返回任何记录内容。
func visionAnalysisRelationshipHolds(
	ctx context.Context,
	db *pgxpool.Pool,
	messageID string,
	agentRunID string,
) (bool, error) {
	var related bool

	err := db.QueryRow(
		ctx,
		visionAnalysisRelationshipQuery,
		messageID,
		agentRunID,
	).Scan(&related)
	if err != nil {
		return false, err
	}

	return related, nil
}

// visionAnalysisReplayMatches 比较重放请求与既有行的全部持久化字段。
//
// analysis_json 不按原文比较：JSONB 会重排键并规范化空白，同一份分析读回来
// 的文本通常与写入时不同。两边都解码成通用值再按排序键重新编码后比较，
// 与 JSONB 的"键无关"语义一致。
func visionAnalysisReplayMatches(
	analysis *model.MessageVisionAnalysis,
	input SaveMessageVisionAnalysisInput,
) bool {
	if analysis.MessageID != input.MessageID ||
		analysis.AgentRunID == nil ||
		*analysis.AgentRunID != input.AgentRunID ||
		!bytes.Equal(analysis.SourceFingerprint, input.SourceFingerprint) ||
		analysis.Status != input.Status ||
		analysis.ModelName != input.ModelName ||
		analysis.PromptVersion != input.PromptVersion ||
		analysis.SchemaVersion != input.SchemaVersion ||
		analysis.Repaired != input.Repaired ||
		analysis.CompactProjection != input.CompactProjection {
		return false
	}

	return visionAnalysisJSONMatches(analysis.AnalysisJSON, input.AnalysisJSON)
}

// visionAnalysisJSONMatches 按"解码后重新编码"的方式比较两份 JSON。
func visionAnalysisJSONMatches(
	left json.RawMessage,
	right json.RawMessage,
) bool {
	leftCanonical, leftErr := canonicalVisionAnalysisJSON(left)
	rightCanonical, rightErr := canonicalVisionAnalysisJSON(right)

	if leftErr != nil || rightErr != nil {
		return false
	}

	return bytes.Equal(leftCanonical, rightCanonical)
}

// canonicalVisionAnalysisJSON 把一份分析 JSON 从头到尾规范化成键有序的紧凑文本。
//
// 顶层必须是对象；对象在每一层都按键排序。JSONB 不只重排顶层键：数组里嵌套
// 对象的键同样会被重排，只规范化顶层会把同一份分析在重放时误判成内容冲突。
// 数组顺序保持原样：图片、观察与不确定项的排列是业务含义，JSONB 也不重排数组。
//
// 这里不做字符串级处理（不去空白、不删字符），只做"解码成通用值再重新编码"。
// 数字用 json.Number 原样保留，避免浮点往返制造假相等或假不等。重编码沿用
// encoding/json 的默认转义规则：两侧都走这一个函数，转义对相等判定没有影响。
func canonicalVisionAnalysisJSON(
	value json.RawMessage,
) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()

	var decoded any

	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}

	// 一个完整的 JSON 值之后不允许再有任何内容：尾巴上还有别的东西就拒绝，
	// 不让"前半段相等"冒充整份分析相等。
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, ErrInvalidVisionAnalysisInput
	}

	// 数组、字符串、数字与 null 都能解码成功，但都不是分析对象。
	if _, isObject := decoded.(map[string]any); !isObject {
		return nil, ErrInvalidVisionAnalysisInput
	}

	return json.Marshal(decoded)
}

// replayVisionAnalysisSave 处理幂等键冲突后的重放判定。
//
// 落败方在唯一索引上等待胜出事务结束后才会看到"没有返回行"，因此这里重新读取
// 必然能看到已提交的胜出记录。只有全部持久化字段完全一致才算幂等重放；任何
// 差异都返回稳定状态冲突，不返回任何由本次输入拼出的伪结果。
func (r *AIImageRepository) replayVisionAnalysisSave(
	ctx context.Context,
	input SaveMessageVisionAnalysisInput,
) (*SaveMessageVisionAnalysisResult, error) {
	analysis, err := scanMessageVisionAnalysis(
		r.db.QueryRow(
			ctx,
			visionAnalysisGetByFingerprintQuery,
			input.MessageID,
			input.SourceFingerprint,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 冲突行在两次读取之间被并发删除（消息级联删除）。这里不猜测结果，
		// 也不重试插入：失败关闭比静默产生第二份分析更安全。
		return nil, ErrVisionAnalysisStateConflict
	}
	if err != nil {
		return nil, err
	}

	if !visionAnalysisReplayMatches(analysis, input) {
		return nil, ErrVisionAnalysisStateConflict
	}

	return &SaveMessageVisionAnalysisResult{
		Analysis: *analysis,
		Replayed: true,
	}, nil
}

// scanMessageVisionAnalysis 扫描 message_vision_analyses 的全部 14 个字段。
func scanMessageVisionAnalysis(
	row pgx.Row,
) (*model.MessageVisionAnalysis, error) {
	var analysis model.MessageVisionAnalysis

	err := row.Scan(
		&analysis.ID,
		&analysis.MessageID,
		&analysis.AgentRunID,
		&analysis.SourceFingerprint,
		&analysis.Status,
		&analysis.ModelName,
		&analysis.PromptVersion,
		&analysis.SchemaVersion,
		&analysis.AnalysisJSON,
		&analysis.CompactProjection,
		&analysis.CreatedAt,
		&analysis.UpdatedAt,
		&analysis.Version,
		&analysis.Repaired,
	)
	if err != nil {
		return nil, err
	}

	// 摘要不能与驱动可能复用的缓冲区共享，返回前复制一份。
	analysis.SourceFingerprint = append([]byte(nil), analysis.SourceFingerprint...)

	return &analysis, nil
}
