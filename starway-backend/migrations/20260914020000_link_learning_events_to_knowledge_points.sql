-- +goose Up

-- 冻结文档第 9 节：学习事件增加可空的规范知识点外键。
--
-- 可空是兼容要求而不是偷懒：迁移前的历史事件只有 knowledge_point_key 与
-- knowledge_point_label 文本快照，允许暂时为空；此后由 Go 写入的新事件在
-- 学科、学段和名称都能归一化时必须带上规范编号。
--
-- 只引用 knowledge_points 的单列主键，刻意不用
-- (id, subject, education_stage) 组合外键：组合外键的 ON DELETE SET NULL
-- 会把 subject 和 education_stage 一起置空，等于改写事件发生时的快照，
-- 而学科和学段是检索与复习计划的作用域，不能被知识点变更连带清掉。
--
-- ON DELETE SET NULL：知识点被删除（例如合并或清理临时知识点）不能让历史
-- 事件一起消失，事件仍然靠文本快照保持可读，只失去规范指针。
ALTER TABLE learning_events
    ADD COLUMN knowledge_point_id UUID,

    ADD CONSTRAINT learning_events_knowledge_point_id_fkey
        FOREIGN KEY (knowledge_point_id)
        REFERENCES knowledge_points (id)
        ON DELETE SET NULL;

-- 两个用途共用一条索引：外键删除知识点时按引用列定位事件，以及冻结文档
-- 第 12 节点名的"某知识点的近期事件"查询。缺少它时，SET NULL 会退化成
-- 全表扫描。
CREATE INDEX idx_learning_events_knowledge_point_occurred
    ON learning_events (
        knowledge_point_id,
        occurred_at DESC,
        id DESC
    );


-- G7_COMPAT_BACKFILL_BEGIN
WITH legacy AS (
    SELECT
        event.id AS event_id,
        event.subject,
        event.education_stage,

        -- 下面这段表达式与 Go 的 NormalizeKnowledgePointAlias 是同一套规则，
        -- 由 learning_event_repository_test.go 从迁移文件里逐字符取出比对，
        -- 因此：一、只引用裸列名 knowledge_point_label，让测试能在自己的值
        -- 列表上复用同一段文本；二、改动它必须让逐字符比对测试继续通过。
        --
        -- 顺序与 Go 一致：NFKC 兼容规范化、去掉首尾空白、只对拉丁字母做
        -- ASCII 小写折叠、最后删除不在保留集内的字符。translate 只处理
        -- A-Z，与 Go 的逐字符小写完全等价。
        --
        -- 保留集同样与 Go 一致：数字、小写拉丁字母、汉字、连字符和等号。
        -- 目录里的 x-t图、F=ma 删除这两个符号会改变含义，因此保留。
        --
        -- 汉字区间逐条对应 Go unicode.Han 表的 R16 与 R32 区间，全部写成
        -- 八位十六进制转义（\U00002e80 这种写法已在本项目的 PostgreSQL 上
        -- 验证可用），避免肉眼难辨的汉字字面量写错码位。非 BMP 区间按整段
        -- 书写，其中夹杂的码位在当前 Unicode 版本里未分配，不会出现在真实
        -- 标签中：保留集是 Go 保留集的超集，多保留一个码位只会让结果变长、
        -- 无法等于任何规范化过的目录键，只会漏配，不会错配。
        -- G7_NORMALIZATION_BEGIN
        regexp_replace(
            translate(
                btrim(normalize(knowledge_point_label, NFKC)),
                'ABCDEFGHIJKLMNOPQRSTUVWXYZ',
                'abcdefghijklmnopqrstuvwxyz'
            ),
            '[^0-9a-z\U00002e80-\U00002fd5\U00003005\U00003007\U00003021-\U00003029\U00003038-\U0000303b\U00003400-\U00004dbf\U00004e00-\U00009fff\U0000f900-\U0000fa6d\U0000fa70-\U0000fad9\U00016fe2-\U00016fe3\U00016ff0-\U00016ff1\U00020000-\U0002ebe0\U0002f800-\U0002fa1d\U00030000-\U000323af=-]',
            '',
            'g'
        )
        -- G7_NORMALIZATION_END
        AS canonical_label
    FROM learning_events AS event
    WHERE event.knowledge_point_id IS NULL

      -- 学科和学段是解析作用域，缺任意一项都无法判断同名知识点属于谁，
      -- 因此这类历史事件保持空值等待后续处理。
      AND event.subject IS NOT NULL
      AND event.education_stage IS NOT NULL
),
candidate AS (
    -- 临时知识点的稳定键就是归一化名称；目录项的稳定键是
    -- subject.stage.domain.slug 形式的英文键，不可能与中文名称抢占同一行。
    SELECT
        legacy.event_id,
        point.id AS knowledge_point_id
    FROM legacy
    INNER JOIN knowledge_points AS point
        ON point.subject = legacy.subject
       AND point.education_stage = legacy.education_stage
       AND point.canonical_key = legacy.canonical_label

    UNION

    -- 目录项的正式名称和别名都写在别名表里（种子迁移保证每个正式名称
    -- 至少有一行别名），同一作用域内的规范化别名由唯一约束保证只指向
    -- 一个知识点。
    SELECT
        legacy.event_id,
        alias.knowledge_point_id
    FROM legacy
    INNER JOIN knowledge_point_aliases AS alias
        ON alias.subject = legacy.subject
       AND alias.education_stage = legacy.education_stage
       AND alias.normalized_alias = legacy.canonical_label
),
unique_match AS (
    -- 只有恰好命中一个知识点的标签才回填；未知名称和跨分支多义的名称
    -- 都保留空值，由后续的人工 Review 或运行时解析处理。
    SELECT
        event_id,
        (array_agg(DISTINCT knowledge_point_id))[1] AS knowledge_point_id
    FROM candidate
    GROUP BY event_id
    HAVING count(DISTINCT knowledge_point_id) = 1
)
UPDATE learning_events AS event
SET knowledge_point_id = unique_match.knowledge_point_id
FROM unique_match
WHERE event.id = unique_match.event_id
  AND event.knowledge_point_id IS NULL;
-- G7_COMPAT_BACKFILL_END


-- +goose Down

DROP INDEX idx_learning_events_knowledge_point_occurred;

ALTER TABLE learning_events
    DROP CONSTRAINT learning_events_knowledge_point_id_fkey,
    DROP COLUMN knowledge_point_id;
