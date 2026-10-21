package repository

import (
	"context"      // 传递知识点数据库操作的取消信号和超时。
	"errors"       // 定义并识别知识点仓储错误。
	"strings"      // 去掉知识点名称的首尾空白。
	"unicode"      // 判定归一化时保留的汉字。
	"unicode/utf8" // 按 Unicode 字符数校验名称长度。

	"github.com/jackc/pgx/v5"         // 开启事务并识别无记录结果。
	"github.com/jackc/pgx/v5/pgconn"  // 接收写入语句的执行结果。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。
	"golang.org/x/text/unicode/norm"  // 执行 Unicode NFKC 兼容规范化。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回项目统一的知识点模型。
)

const (
	// knowledgePointNameMaxLength 与 knowledge_points、knowledge_point_aliases
	// 中 VARCHAR(200) 列及其 CHECK 约束保持一致，让超长名称在进入数据库前
	// 就被拒绝，而不是把 22001 当作未知故障抛给调用方。
	knowledgePointNameMaxLength = 200

	// knowledgePointColumns 是读取知识点时统一使用的列清单，保证各处扫描顺序一致。
	knowledgePointColumns = `id,
		subject,
		education_stage,
		canonical_key,
		display_name,
		origin,
		status,
		version,
		created_at,
		updated_at`

	// knowledgePointJoinedColumns 是连接别名表后使用的带前缀列清单。
	knowledgePointJoinedColumns = `point.id,
		point.subject,
		point.education_stage,
		point.canonical_key,
		point.display_name,
		point.origin,
		point.status,
		point.version,
		point.created_at,
		point.updated_at`
)

var (
	// ErrKnowledgePointNotFound 表示指定学科与学段内没有匹配的知识点。
	ErrKnowledgePointNotFound = errors.New("knowledge point not found")

	// ErrKnowledgePointScopeInvalid 表示学科或学段不在冻结取值域内。
	ErrKnowledgePointScopeInvalid = errors.New("knowledge point scope is invalid")

	// ErrKnowledgePointNameInvalid 表示知识点名称归一化后为空或超出长度上限。
	ErrKnowledgePointNameInvalid = errors.New("knowledge point name is invalid")
)

// KnowledgePointRepository 负责 knowledge_points 与 knowledge_point_aliases 的数据访问。
//
// 知识点是全局共享的规范实体，不带用户维度：同一学科、同一学段下同一个名称
// 无论由哪个用户提交都只对应一条记录，因此不同用户会复用同一个知识点编号。
// 用户与知识点的关系由后续的复习计划等表承载，不写在这里。
type KnowledgePointRepository struct {
	db *pgxpool.Pool
}

// NewKnowledgePointRepository 创建知识点数据访问对象。
func NewKnowledgePointRepository(
	db *pgxpool.Pool,
) *KnowledgePointRepository {
	return &KnowledgePointRepository{
		db: db,
	}
}

// NormalizeKnowledgePointAlias 执行目录第 2 节冻结的别名规范化顺序：
// Unicode NFKC 兼容规范化、去掉首尾空白、拉丁字母转小写、删除空格和常见标点、
// 只保留中文、数字、拉丁字母以及必要的数学符号。
//
// 它与生成 knowledge_point_aliases.normalized_alias 的种子迁移使用同一套规则，
// 所以同一名称在运行时一定命中已经落库的别名。规范化只做确定性的字符替换：
// 不做同义词、词形、简繁或拼音猜测，词形相近但不同的名称不会被合并。
func NormalizeKnowledgePointAlias(
	value string,
) string {
	folded := norm.NFKC.String(
		value,
	)

	folded = strings.TrimSpace(
		folded,
	)

	var builder strings.Builder

	builder.Grow(
		len(folded),
	)

	for _, symbol := range folded {
		switch {
		case symbol >= '0' && symbol <= '9':
			builder.WriteRune(symbol)

		case symbol >= 'a' && symbol <= 'z':
			builder.WriteRune(symbol)

		case symbol >= 'A' && symbol <= 'Z':
			builder.WriteRune(
				symbol + ('a' - 'A'),
			)

		case unicode.Is(unicode.Han, symbol):
			builder.WriteRune(symbol)

		// 目录中的 x-t图、F=ma 删除这两个符号会改变含义，因此保留。
		// 其余标点（含全角空格和顿号）都在规范化时删除。
		case symbol == '-' || symbol == '=':
			builder.WriteRune(symbol)
		}
	}

	return builder.String()
}

// GetByID 按编号读取知识点，包含目录项和运行时创建的临时知识点。
func (r *KnowledgePointRepository) GetByID(
	ctx context.Context,
	knowledgePointID string,
) (*model.KnowledgePoint, error) {
	point, err := scanKnowledgePoint(
		r.db.QueryRow(
			ctx,
			`SELECT `+knowledgePointColumns+`
			 FROM knowledge_points
			 WHERE id = $1::uuid`,
			knowledgePointID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrKnowledgePointNotFound
	}
	if err != nil {
		return nil, err
	}

	return point, nil
}

// GetByCanonicalKey 在指定学科与学段内按稳定键读取知识点。
//
// 稳定键只在同一作用域内唯一，因此学科和学段必须一起提供，
// 不能跨学科或跨学段用同一个稳定键取到别的知识点。
func (r *KnowledgePointRepository) GetByCanonicalKey(
	ctx context.Context,
	subject string,
	educationStage string,
	canonicalKey string,
) (*model.KnowledgePoint, error) {
	if err := validateKnowledgePointScope(
		subject,
		educationStage,
	); err != nil {
		return nil, err
	}

	point, err := scanKnowledgePoint(
		r.db.QueryRow(
			ctx,
			`SELECT `+knowledgePointColumns+`
			 FROM knowledge_points
			 WHERE subject = $1
			   AND education_stage = $2
			   AND canonical_key = $3`,
			subject,
			educationStage,
			strings.TrimSpace(canonicalKey),
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrKnowledgePointNotFound
	}
	if err != nil {
		return nil, err
	}

	return point, nil
}

// ListByScope 按学科与学段列出知识点，目录项和临时知识点都会返回。
//
// 结果按稳定键排序，保证同一份数据每次返回的顺序一致。当前目录规模为数百条，
// 因此不分页；调用方需要的是"这个学段有哪些知识点"这种完整视图。
func (r *KnowledgePointRepository) ListByScope(
	ctx context.Context,
	subject string,
	educationStage string,
) ([]model.KnowledgePoint, error) {
	if err := validateKnowledgePointScope(
		subject,
		educationStage,
	); err != nil {
		return nil, err
	}

	rows, err := r.db.Query(
		ctx,
		`SELECT `+knowledgePointColumns+`
		 FROM knowledge_points
		 WHERE subject = $1
		   AND education_stage = $2
		 ORDER BY canonical_key`,
		subject,
		educationStage,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	points := make(
		[]model.KnowledgePoint,
		0,
	)

	for rows.Next() {
		var point model.KnowledgePoint
		if err = rows.Scan(
			&point.ID,
			&point.Subject,
			&point.EducationStage,
			&point.CanonicalKey,
			&point.DisplayName,
			&point.Origin,
			&point.Status,
			&point.Version,
			&point.CreatedAt,
			&point.UpdatedAt,
		); err != nil {
			return nil, err
		}

		points = append(
			points,
			point,
		)
	}

	if err = rows.Err(); err != nil {
		return nil, err
	}

	return points, nil
}

// Lookup 只在目录中查找知识点，不会创建临时知识点。
//
// 查找顺序固定为稳定键、正式名称、别名，并且始终限定在给定的学科与学段内。
// 未命中时返回 ErrKnowledgePointNotFound，调用方据此保留原有文本快照，
// 而不是把未知知识点的名字当作身份写进后续数据。
func (r *KnowledgePointRepository) Lookup(
	ctx context.Context,
	subject string,
	educationStage string,
	name string,
) (*model.KnowledgePoint, error) {
	displayName, normalized, err := validateKnowledgePointName(
		subject,
		educationStage,
		name,
	)
	if err != nil {
		return nil, err
	}

	point, err := matchKnowledgePoint(
		ctx,
		r.db,
		subject,
		educationStage,
		normalized,
		displayName,
	)
	if err != nil {
		return nil, err
	}
	if point == nil {
		return nil, ErrKnowledgePointNotFound
	}

	return point, nil
}

// Resolve 解析名称在指定学科与学段下对应的知识点：先匹配目录，未命中时
// 幂等创建 provisional 临时知识点。
//
// 解析结果不区分用户，跨用户复用同一个规范实体。并发解析同一未知词时，
// 只有一个事务能插入成功，其余事务回读已提交的那一条记录，不会把唯一冲突
// 当成错误返回。整个解析在一个事务内完成，调用方不会看到半成品状态。
func (r *KnowledgePointRepository) Resolve(
	ctx context.Context,
	subject string,
	educationStage string,
	name string,
) (*model.KnowledgePoint, error) {
	displayName, normalized, err := validateKnowledgePointName(
		subject,
		educationStage,
		name,
	)
	if err != nil {
		return nil, err
	}

	// 必须是 READ COMMITTED：并发插入方提交后，回读必须立刻看到那一行。
	// 快照隔离下回读仍然看不到，会把正常竞争误判成失败。
	tx, err := r.db.BeginTx(
		ctx,
		pgx.TxOptions{
			IsoLevel: pgx.ReadCommitted,
		},
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	point, err := resolveKnowledgePoint(
		ctx,
		tx,
		subject,
		educationStage,
		normalized,
		displayName,
	)
	if err != nil {
		return nil, err
	}

	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}

	return point, nil
}

// resolveKnowledgePointInScope 校验学科、学段和名称后在给定的数据库能力上
// 解析知识点，供已经开启事务的调用方复用同一套匹配与创建规则。
//
// 与 Resolve 的唯一区别是不自己开事务：学习事件必须在同一个事务里先解析
// 知识点再写事件，任何一步失败都整体回滚，否则一次失败的写入会留下没有
// 任何事件引用的临时知识点。
func resolveKnowledgePointInScope(
	ctx context.Context,
	querier knowledgePointQuerier,
	subject string,
	educationStage string,
	name string,
) (*model.KnowledgePoint, error) {
	displayName, normalized, err := validateKnowledgePointName(
		subject,
		educationStage,
		name,
	)
	if err != nil {
		return nil, err
	}

	return resolveKnowledgePoint(
		ctx,
		querier,
		subject,
		educationStage,
		normalized,
		displayName,
	)
}

// knowledgePointQuerier 是知识点解析所需的最小数据库能力。
// 连接池和事务都满足它，因此同一套解析逻辑既能独立提交，
// 也能在调用方已经开启的事务内复用，与调用方的写入同生共死。
type knowledgePointQuerier interface {
	QueryRow(
		ctx context.Context,
		sql string,
		args ...any,
	) pgx.Row

	Exec(
		ctx context.Context,
		sql string,
		args ...any,
	) (pgconn.CommandTag, error)
}

// resolveKnowledgePoint 在给定的数据库能力上完成一次完整解析。
//
// 传入 pgx.Tx 时全部写入随调用方的事务一起提交或回滚；传入连接池时
// 每条语句自动提交，只适合确实不需要原子性的场景。
func resolveKnowledgePoint(
	ctx context.Context,
	querier knowledgePointQuerier,
	subject string,
	educationStage string,
	normalized string,
	displayName string,
) (*model.KnowledgePoint, error) {
	matched, err := matchKnowledgePoint(
		ctx,
		querier,
		subject,
		educationStage,
		normalized,
		displayName,
	)
	if err != nil {
		return nil, err
	}
	if matched != nil {
		return matched, nil
	}

	created, err := createProvisionalKnowledgePoint(
		ctx,
		querier,
		subject,
		educationStage,
		normalized,
		displayName,
	)
	if err != nil {
		return nil, err
	}

	if created == nil {
		// 并发解析同一未知词时后到的事务走到这里：唯一冲突已经被
		// ON CONFLICT DO NOTHING 吸收，回读先提交的那一条记录即可。
		existing, err := readbackKnowledgePoint(
			ctx,
			querier,
			subject,
			educationStage,
			normalized,
		)
		if err != nil {
			return nil, err
		}

		return existing, nil
	}

	if err = createKnowledgePointAlias(
		ctx,
		querier,
		created,
		normalized,
	); err != nil {
		return nil, err
	}

	return created, nil
}

// matchKnowledgePoint 按稳定键、正式名称、别名的顺序查找知识点，
// 返回 nil 表示当前作用域内没有匹配项。三步都限定学科与学段，
// 避免把别的学科或学段里写法相同的名称静默合并进来。
func matchKnowledgePoint(
	ctx context.Context,
	querier knowledgePointQuerier,
	subject string,
	educationStage string,
	normalized string,
	displayName string,
) (*model.KnowledgePoint, error) {
	point, err := scanKnowledgePoint(
		querier.QueryRow(
			ctx,
			`SELECT `+knowledgePointColumns+`
			 FROM knowledge_points
			 WHERE subject = $1
			   AND education_stage = $2
			   AND (
			       canonical_key = $3
			       OR display_name = $4
			   )
			 ORDER BY CASE WHEN canonical_key = $3 THEN 0 ELSE 1 END
			 LIMIT 1`,
			subject,
			educationStage,
			normalized,
			displayName,
		),
	)
	if err == nil {
		return point, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	point, err = scanKnowledgePoint(
		querier.QueryRow(
			ctx,
			`SELECT `+knowledgePointJoinedColumns+`
			 FROM knowledge_point_aliases AS alias
			 JOIN knowledge_points AS point
			   ON point.id = alias.knowledge_point_id
			  AND point.subject = alias.subject
			  AND point.education_stage = alias.education_stage
			 WHERE alias.subject = $1
			   AND alias.education_stage = $2
			   AND alias.normalized_alias = $3
			 LIMIT 1`,
			subject,
			educationStage,
			normalized,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// 同一作用域内的别名由唯一约束保证只指向一个知识点，
		// 因此这里不存在多义选择，也不需要人工消歧。
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return point, nil
}

// createProvisionalKnowledgePoint 幂等创建临时知识点，唯一冲突返回 nil 表示
// 另一个事务已经创建了同一个规范实体。
//
// 临时知识点的稳定键直接使用归一化名称：它与别名的归一化值同步，因此长度
// 上限只有一条规则；目录的稳定键形如 subject.stage.domain.slug，含点号，
// 而归一化会删除点号，两者不可能互相占用。
func createProvisionalKnowledgePoint(
	ctx context.Context,
	querier knowledgePointQuerier,
	subject string,
	educationStage string,
	normalized string,
	displayName string,
) (*model.KnowledgePoint, error) {
	point, err := scanKnowledgePoint(
		querier.QueryRow(
			ctx,
			`INSERT INTO knowledge_points (
			     subject,
			     education_stage,
			     canonical_key,
			     display_name,
			     origin,
			     status
			 )
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT ON CONSTRAINT knowledge_points_scope_key_key
			 DO NOTHING
			 RETURNING `+knowledgePointColumns,
			subject,
			educationStage,
			normalized,
			displayName,
			model.KnowledgePointOriginProvisional,
			model.KnowledgePointStatusProvisional,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return point, nil
}

// createKnowledgePointAlias 把新名称写进别名表，让后续解析直接命中别名索引。
//
// 别名唯一约束此刻不可能被占用：能进入创建分支说明稳定键、正式名称和别名
// 三步都没有命中，而别名的归一化值与稳定键相同，命中其一就会提前返回。
// DO NOTHING 只是不让理论上的重复写入变成故障。
func createKnowledgePointAlias(
	ctx context.Context,
	querier knowledgePointQuerier,
	point *model.KnowledgePoint,
	normalized string,
) error {
	_, err := querier.Exec(
		ctx,
		`INSERT INTO knowledge_point_aliases (
		     knowledge_point_id,
		     subject,
		     education_stage,
		     normalized_alias,
		     display_alias
		 )
		 VALUES ($1::uuid, $2, $3, $4, $5)
		 ON CONFLICT ON CONSTRAINT knowledge_point_aliases_scope_alias_key
		 DO NOTHING`,
		point.ID,
		point.Subject,
		point.EducationStage,
		normalized,
		point.DisplayName,
	)

	return err
}

// readbackKnowledgePoint 在唯一冲突后按稳定键回读已经提交的知识点。
//
// 并发事务回滚或记录被删除会让这里读不到；此时返回 ErrKnowledgePointNotFound，
// 调用方可以安全地放弃本次关联，而不是拿到一个空的知识点。
func readbackKnowledgePoint(
	ctx context.Context,
	querier knowledgePointQuerier,
	subject string,
	educationStage string,
	normalized string,
) (*model.KnowledgePoint, error) {
	point, err := scanKnowledgePoint(
		querier.QueryRow(
			ctx,
			`SELECT `+knowledgePointColumns+`
			 FROM knowledge_points
			 WHERE subject = $1
			   AND education_stage = $2
			   AND canonical_key = $3`,
			subject,
			educationStage,
			normalized,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrKnowledgePointNotFound
	}
	if err != nil {
		return nil, err
	}

	return point, nil
}

// validateKnowledgePointName 校验学科、学段和名称，并返回可直接写库的
// 正式名称与归一化名称。归一化后为空的名称（例如只由标点组成）不是
// 有效知识点，必须由调用方拒绝，而不是写出一条无法再次匹配的记录。
func validateKnowledgePointName(
	subject string,
	educationStage string,
	name string,
) (string, string, error) {
	if err := validateKnowledgePointScope(
		subject,
		educationStage,
	); err != nil {
		return "", "", err
	}

	displayName := strings.TrimSpace(
		name,
	)

	if displayName == "" ||
		utf8.RuneCountInString(displayName) > knowledgePointNameMaxLength {
		return "", "", ErrKnowledgePointNameInvalid
	}

	normalized := NormalizeKnowledgePointAlias(
		name,
	)

	if normalized == "" ||
		utf8.RuneCountInString(normalized) > knowledgePointNameMaxLength {
		return "", "", ErrKnowledgePointNameInvalid
	}

	return displayName, normalized, nil
}

// validateKnowledgePointScope 校验学科与学段是否在冻结取值域内。
// 取值域来自数据库 CHECK 约束，提前校验可以让调用方拿到稳定的哨兵错误
// 而不是约束名，同时避免为无效作用域查询数据库。
func validateKnowledgePointScope(
	subject string,
	educationStage string,
) error {
	if !containsKnowledgePointValue(
		model.KnowledgePointSubjects(),
		subject,
	) || !containsKnowledgePointValue(
		model.KnowledgePointEducationStages(),
		educationStage,
	) {
		return ErrKnowledgePointScopeInvalid
	}

	return nil
}

// containsKnowledgePointValue 判断取值是否在冻结取值域内。
func containsKnowledgePointValue(
	values []string,
	target string,
) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}

	return false
}

// scanKnowledgePoint 扫描一行知识点并原样返回 pgx.ErrNoRows。
// 调用方按语义区分"查找未命中"和"插入时发生唯一冲突"，
// 因此这里不把无记录统一映射成某一个哨兵错误。
func scanKnowledgePoint(
	row pgx.Row,
) (*model.KnowledgePoint, error) {
	var point model.KnowledgePoint

	err := row.Scan(
		&point.ID,
		&point.Subject,
		&point.EducationStage,
		&point.CanonicalKey,
		&point.DisplayName,
		&point.Origin,
		&point.Status,
		&point.Version,
		&point.CreatedAt,
		&point.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	return &point, nil
}
