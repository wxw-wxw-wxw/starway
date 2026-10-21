# Starway 数据库表结构复盘

> 整理日期：2026-09-20  
> 权威来源：`starway-backend/migrations` 中按时间顺序执行后的最终结构。本文描述的是 **Up 全部执行后的结果**，不是某个迁移刚创建表时的中间状态。

## 一、整体规模与边界

- 主检出目录：21 个迁移文件、26 张业务与后台任务表。
- PostgreSQL 扩展：`vector`（pgvector），用于 1024 维向量和 HNSW 近似最近邻索引。
- 知识点种子：373 个数学/物理知识点、1327 条正式名称或别名。
- G8 独立工作树另有尚未合并的认证迁移，增加 2 张表：`auth_sessions`、`auth_refresh_tokens`。本文在最后单独列出，不把它们误算为当前主检出结构。
- Goose 自己维护的 `goose_db_version` 不属于项目业务表，本文不展开。

### 1.1 26 张主线表分组

| 领域 | 表 |
| --- | --- |
| 用户与课程 | `users`、`courses`、`course_enrollments`、`lessons`、`lesson_progress` |
| 作业与提交 | `assignments`、`assignment_submissions`、`assignment_submission_attempts`、`submission_attachments` |
| AI 会话 | `conversations`、`messages`、`agent_runs`、`side_threads`、`side_interactions` |
| 个性化上下文 | `conversation_pins`、`user_learning_profiles`、`context_summaries` |
| 学习记忆与知识点 | `learning_events`、`knowledge_points`、`knowledge_point_aliases` |
| 后台任务 | `learning_event_extraction_state`、`learning_event_extraction_jobs`、`learning_event_embedding_jobs` |
| 复习系统 | `review_plans`、`review_sessions`、`review_items` |

### 1.2 关系主干

```text
users
├─ courses ─ course_enrollments
│  ├─ lessons ─ lesson_progress
│  └─ assignments ─ assignment_submissions
│                    └─ assignment_submission_attempts
│                       └─ submission_attachments
│
├─ conversations ─ messages
│  ├─ agent_runs
│  ├─ side_threads ─ side_interactions ─ agent_runs(side)
│  ├─ conversation_pins
│  ├─ context_summaries
│  └─ learning_events
│
├─ user_learning_profiles
├─ learning_events ─ learning_event_embedding_jobs
│  └─ knowledge_points ─ knowledge_point_aliases
│
└─ review_plans ─ review_sessions ─ review_items
                                  └─ agent_runs(review)

agent_runs ─ learning_event_extraction_jobs
```

### 1.3 通用字段约定

- 大部分实体使用 `UUID` 主键，默认 `gen_random_uuid()`。
- 时间统一使用 `TIMESTAMPTZ`，避免丢失时区信息。
- `created_at`、`updated_at` 通常默认 `NOW()`，较新的表还约束 `updated_at >= created_at`。
- `version >= 1` 是乐观锁版本号，不是业务版本文本。
- `deleted_at` 表示软删除；为空代表仍然可见。
- `ON DELETE CASCADE` 表示父记录删除时子记录一并删除；`SET NULL` 表示保留历史但去掉来源指针；`RESTRICT` 表示存在子记录时禁止删除父记录。

---

## 二、用户与课程

## 2.1 `users`：用户账号

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 用户编号 | 主键，自动生成 |
| `username` | TEXT | 登录用户名 | 非空、全局唯一、长度 3～32 |
| `password_hash` | TEXT | 密码哈希 | 非空，不保存明文密码 |
| `role` | TEXT | 用户角色 | 默认 `student`；`student/teacher/admin` |
| `status` | TEXT | 账号状态 | 默认 `active`；`active/disabled` |
| `created_at` | TIMESTAMPTZ | 创建时间 | 非空，默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 最后更新时间 | 非空，默认当前时间 |

表特征：`username` 的列级 `UNIQUE` 会自动建立唯一索引。教师、学生和管理员共用一张账号表，角色合法性由数据库兜底。

## 2.2 `courses`：课程

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 课程编号 | 主键 |
| `teacher_id` | UUID | 授课教师编号 | 非空，外键到 `users` |
| `title` | VARCHAR(120) | 课程标题 | 去空白后 1～120 字符 |
| `description` | TEXT | 课程描述 | 可空 |
| `status` | TEXT | 课程状态 | 默认 `draft`；`draft/published/archived` |
| `capacity` | INTEGER | 课程容量 | 可空表示不限人数；非空时必须大于 0 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 默认当前时间 |

- 外键：`teacher_id → users.id ON DELETE RESTRICT`，已有课程时不能删除教师。
- 索引：`teacher_id`；`status`。

## 2.3 `course_enrollments`：选课关系

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 选课记录编号 | 主键 |
| `course_id` | UUID | 课程编号 | 非空 |
| `student_id` | UUID | 学生编号 | 非空 |
| `status` | TEXT | 选课状态 | 默认 `active`；`active/withdrawn` |
| `created_at` | TIMESTAMPTZ | 首次选课时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 状态更新时间 | 默认当前时间 |

- 外键：`course_id → courses.id CASCADE`；`student_id → users.id RESTRICT`。
- 唯一约束：`(course_id, student_id)`，同一学生对同一课程只有一条逻辑选课记录。
- 索引：按 `student_id` 查询学生课程；部分索引 `course_id WHERE status='active'` 用于统计有效选课。

## 2.4 `lessons`：课程课时

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 课时编号 | 主键 |
| `course_id` | UUID | 所属课程编号 | 非空 |
| `title` | VARCHAR(120) | 课时标题 | 去空白后 1～120 字符 |
| `description` | TEXT | 课时描述 | 可空 |
| `video_url` | TEXT | 视频地址 | 可空；非空时不能全是空白 |
| `position` | INTEGER | 课程内排序位置 | 必须大于 0 |
| `duration_seconds` | INTEGER | 视频或课时总秒数 | 可空；非空时大于 0 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 默认当前时间 |

- 外键：`course_id → courses.id CASCADE`。
- 唯一约束：`(course_id, position)`，同一课程不能出现两个相同位置。
- 没有额外普通索引；唯一约束已经提供以课程和位置开头的索引。

## 2.5 `lesson_progress`：学生课时进度

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 进度记录编号 | 主键 |
| `lesson_id` | UUID | 课时编号 | 非空 |
| `student_id` | UUID | 学生编号 | 非空 |
| `progress_seconds` | INTEGER | 已学习秒数 | 默认 0，不得为负 |
| `completed_at` | TIMESTAMPTZ | 完成时间 | 可空 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 最后进度更新时间 | 默认当前时间 |

- 外键：`lesson_id → lessons.id CASCADE`；`student_id → users.id RESTRICT`。
- 唯一约束：`(lesson_id, student_id)`，每个学生对每节课只有一条当前进度。
- 索引：`student_id`，用于查询学生全部学习进度。

---

## 三、作业、提交、评分与附件

## 3.1 `assignments`：作业

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 作业编号 | 主键 |
| `course_id` | UUID | 所属课程编号 | 非空 |
| `creator_id` | UUID | 创建教师编号 | 非空 |
| `title` | VARCHAR(120) | 作业标题 | 去空白后 1～120 字符 |
| `description` | TEXT | 作业说明 | 可空 |
| `status` | TEXT | 作业状态 | 默认 `draft`；`draft/published/closed` |
| `due_at` | TIMESTAMPTZ | 截止时间 | 可空 |
| `max_score` | NUMERIC(8,2) | 满分 | 可空；大于 0 且不超过 999999.99 |
| `version` | INTEGER | 乐观锁版本 | 默认 1，至少为 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 默认当前时间 |

- 外键：课程和创建者均为 `ON DELETE RESTRICT`，已有作业时不能删除其课程或教师。
- 索引：`(course_id, status)`；`creator_id`。

## 3.2 `assignment_submissions`：学生对作业的逻辑提交

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 逻辑提交编号 | 主键 |
| `assignment_id` | UUID | 作业编号 | 非空 |
| `student_id` | UUID | 学生编号 | 非空 |
| `latest_attempt_number` | INTEGER | 最新提交次数 | 默认 1，至少为 1 |
| `version` | INTEGER | 乐观锁版本 | 默认 1，至少为 1 |
| `created_at` | TIMESTAMPTZ | 首次提交记录创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 最新重交时间 | 默认当前时间 |

- 外键：作业、学生均为 `RESTRICT`。
- 唯一约束：`(assignment_id, student_id)`，一名学生对一份作业只有一条逻辑提交。
- 索引：`(assignment_id, updated_at DESC, id DESC)` 支持教师提交列表；`(student_id, updated_at DESC, id DESC)` 支持学生历史。

## 3.3 `assignment_submission_attempts`：每一次提交尝试

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 提交尝试编号 | 主键 |
| `submission_id` | UUID | 所属逻辑提交编号 | 非空 |
| `attempt_number` | INTEGER | 第几次提交 | 至少为 1 |
| `content` | TEXT | 文本答案 | 可空；非空时 1～100000 字符 |
| `status` | TEXT | 评分状态 | 默认 `submitted`；`submitted/graded` |
| `submitted_at` | TIMESTAMPTZ | 正式提交时间 | 非空 |
| `score` | NUMERIC(8,2) | 得分 | 可空；0～999999.99 |
| `feedback` | TEXT | 教师反馈 | 可空；非空时 1～10000 字符 |
| `graded_by` | UUID | 评分教师编号 | 可空 |
| `graded_at` | TIMESTAMPTZ | 评分时间 | 可空 |
| `grade_published_at` | TIMESTAMPTZ | 成绩发布时间 | 可空，且不得早于评分时间 |
| `version` | INTEGER | 乐观锁版本 | 默认 1，至少为 1 |
| `created_at` | TIMESTAMPTZ | 记录创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 最后更新时间 | 默认当前时间 |

- 外键：`submission_id → assignment_submissions.id RESTRICT`；`graded_by → users.id SET NULL`。
- 唯一约束：`(submission_id, attempt_number)`。
- 状态约束：`submitted` 时所有评分字段必须为空；`graded` 时 `graded_at` 必须存在，并且分数或反馈至少一个存在。
- 索引：按提交和尝试次数倒序；部分索引查找“已评分但未发布”的尝试。

## 3.4 `submission_attachments`：提交附件元数据

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 附件编号 | 主键 |
| `attempt_id` | UUID | 所属提交尝试编号 | 非空 |
| `original_filename` | VARCHAR(255) | 用户原始文件名 | 去空白后 1～255 字符 |
| `object_key` | VARCHAR(512) | 对象存储键 | 全局唯一，1～512 字符 |
| `content_type` | VARCHAR(255) | MIME 内容类型 | 1～255 字符 |
| `size_bytes` | BIGINT | 文件字节数 | 1～20971520，即最多 20 MiB |
| `sha256` | VARCHAR(64) | 文件 SHA-256 摘要 | 64 位小写十六进制 |
| `created_at` | TIMESTAMPTZ | 元数据创建时间 | 默认当前时间 |

- 外键：`attempt_id → assignment_submission_attempts.id CASCADE`。
- 唯一约束：`object_key`，避免两个附件引用同一对象键。
- 索引：`(attempt_id, created_at, id)`，稳定列出某次提交的附件。

---

## 四、AI 主线会话、旁路与运行状态机

## 4.1 `conversations`：会话容器

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 会话编号 | 主键 |
| `user_id` | UUID | 会话所有者编号 | 非空 |
| `title` | VARCHAR(200) | 会话标题 | 可空；非空时 1～200 字符 |
| `subject` | VARCHAR(100) | 学科快照 | 可空；非空时 1～100 字符 |
| `education_stage` | VARCHAR(100) | 学段快照 | 可空；非空时 1～100 字符 |
| `next_message_sequence` | BIGINT | 下一条消息序号 | 默认 1，至少为 1 |
| `conversation_type` | TEXT | 会话类型 | 默认 `main`；`main/review` |
| `version` | INTEGER | 乐观锁版本 | 默认 1，至少为 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 最近活动时间 | 不早于创建时间 |
| `deleted_at` | TIMESTAMPTZ | 软删除时间 | 可空；不早于创建时间 |

- 外键：`user_id → users.id RESTRICT`。
- 部分索引：`(user_id, updated_at DESC, id DESC) WHERE deleted_at IS NULL`，用于当前用户会话列表。
- `next_message_sequence` 是同一会话内分配消息顺序的数据库计数器。

## 4.2 `messages`：主线与复习会话消息

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 消息编号 | 主键 |
| `conversation_id` | UUID | 所属会话编号 | 非空 |
| `sequence_number` | BIGINT | 会话内顺序号 | 至少为 1 |
| `role` | TEXT | 消息角色 | `user/assistant` |
| `content` | TEXT | 消息正文 | 默认空串，最多 100000 字符 |
| `status` | TEXT | 消息状态 | `pending/completed/failed` |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 外键：`conversation_id → conversations.id CASCADE`。
- 唯一约束：`(conversation_id, sequence_number)`。
- 角色状态约束：用户消息只能是非空 `completed`；AI 可为“空内容 pending”“非空 completed”或 `failed`。
- 索引：`(conversation_id, sequence_number DESC, id DESC)`，用于按顺序读取历史。

## 4.3 `agent_runs`：AI 一次运行的权威状态

这是被后续迁移扩展最多的表。以下是所有迁移执行后的最终字段。

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 运行编号 | 主键 |
| `conversation_id` | UUID | 所属会话编号 | 非空 |
| `user_message_id` | UUID | 主线用户消息编号 | 可空，删除消息时置空 |
| `assistant_message_id` | UUID | 主线 AI 消息编号 | 可空，删除消息时置空 |
| `request_id` | VARCHAR(100) | 客户端幂等请求编号 | 非空、全局唯一、1～100 字符 |
| `status` | TEXT | 运行状态 | `pending/running/completed/failed/cancelled` |
| `mode` | TEXT | 运行模式 | `main/side/review_generate/review_evaluate` |
| `side_interaction_id` | UUID | 旁路问答编号 | 仅旁路模式使用 |
| `retry_of_run_id` | UUID | 被重试的父运行编号 | 可空，不允许指向自己 |
| `memory_search_mode` | TEXT | 记忆搜索策略 | 默认 `off`；`off/auto/force`；复习模式必须 `off` |
| `review_session_id` | UUID | 复习会话编号 | 仅复习模式使用 |
| `review_item_id` | UUID | 当前复习题编号 | 仅复习模式使用 |
| `started_at` | TIMESTAMPTZ | 开始执行时间 | 运行后写入 |
| `finished_at` | TIMESTAMPTZ | 结束时间 | 不早于开始或创建时间 |
| `error_code` | VARCHAR(100) | 稳定错误码 | 失败时必填，1～100 字符 |
| `error_message` | TEXT | 安全错误信息 | 失败时必填，1～2000 字符 |
| `version` | INTEGER | 状态机乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

关键约束与索引：

- 外键：会话 `CASCADE`；主线消息 `SET NULL`；旁路问答、复习会话、复习题 `CASCADE`；父运行 `SET NULL`。
- 状态检查把 `pending/running/completed/failed/cancelled` 与开始时间、结束时间、错误字段绑定，非法组合无法入库。
- 模式引用检查：主线不能带旁路/复习引用；旁路必须带 `side_interaction_id` 且不能带主线消息；复习运行必须同时带会话和题目引用。
- 唯一索引：每条用户消息最多一个运行；每条 AI 消息最多一个运行；同一会话同一模式最多一个 `pending/running` 运行；一个父运行最多一个重试子运行。
- 复习唯一索引：同一复习会话同时只有一个活跃运行；同一道题同时只有一个活跃评价运行。
- 查询索引：会话运行历史、全局活跃运行扫描、旁路运行历史、学习事件抽取扫描。

## 4.4 `side_threads`：旁路小窗口线程

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 旁路线程编号 | 主键 |
| `conversation_id` | UUID | 所属主会话编号 | 非空 |
| `anchor_message_id` | UUID | 锚定的主线消息编号 | 非空 |
| `next_turn_number` | BIGINT | 下一旁路轮次号 | 默认 1，至少为 1 |
| `summary_content` | TEXT | 兼容保留的旁路摘要 | 可空；非空时 1～20000 字符 |
| `summary_through_turn_number` | BIGINT | 摘要覆盖到的轮次 | 默认 0；小于下一轮次号 |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |
| `closed_at` | TIMESTAMPTZ | 主动关闭时间 | 可空，不早于创建时间 |
| `deleted_at` | TIMESTAMPTZ | 软删除时间 | 可空，不早于创建时间 |

- 外键：会话和锚点消息均为 `CASCADE`。
- 唯一部分索引：`(conversation_id, anchor_message_id) WHERE deleted_at IS NULL`，同一锚点只有一个未删除小窗口。
- 索引：当前会话的活跃旁路线程；按锚点查询历史线程。

## 4.5 `side_interactions`：旁路每一轮问答

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 旁路问答编号 | 主键 |
| `side_thread_id` | UUID | 所属旁路线程编号 | 非空 |
| `turn_number` | BIGINT | 线程内轮次 | 至少为 1 |
| `question_content` | TEXT | 学生问题 | 1～5000 字符 |
| `answer_content` | TEXT | AI 回答 | 默认空串；非空时 1～20000 字符 |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 外键：`side_thread_id → side_threads.id CASCADE`。
- 唯一约束：`(side_thread_id, turn_number)`。
- 旁路运行状态不放在本表，而放在关联的 `agent_runs` 中。

---

## 五、个性化上下文与摘要

## 5.1 `conversation_pins`：会话唯一 Pin 记忆

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | Pin 记录编号 | 主键 |
| `conversation_id` | UUID | 会话编号 | 非空且唯一 |
| `message_id` | UUID | 被固定的消息编号 | 非空 |
| `message_version` | INTEGER | 固定时消息版本 | 至少为 1 |
| `version` | INTEGER | Pin 乐观锁版本 | 默认 1 |
| `drift_count` | INTEGER | 偏题累计次数 | 默认 0，不得为负 |
| `last_drift_notice_at` | TIMESTAMPTZ | 最近偏题提醒时间 | 可空，位于记录生命周期内 |
| `created_at` | TIMESTAMPTZ | 固定时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 外键：会话、消息均为 `CASCADE`。
- 唯一约束：`conversation_id`，每个会话同时只有一条 Pin。
- 索引：`message_id`，便于删除消息或反向定位 Pin。

## 5.2 `user_learning_profiles`：用户可编辑学习画像

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `user_id` | UUID | 用户编号 | 主键兼外键 |
| `education_stage` | VARCHAR(50) | 当前学段 | 可空，1～50 字符 |
| `grade_level` | VARCHAR(50) | 当前年级 | 可空，1～50 字符 |
| `primary_subject` | VARCHAR(100) | 主要学习学科 | 可空，1～100 字符 |
| `learning_goal` | TEXT | 学习目标 | 可空，1～1000 字符 |
| `detail_level` | TEXT | 回答详细程度 | 默认 `standard`；`concise/standard/detailed` |
| `guidance_mode` | TEXT | 引导方式 | 默认 `hint_first`；`hint_first/direct` |
| `prefer_examples` | BOOLEAN | 是否偏好例题 | 默认否 |
| `prefer_formulas` | BOOLEAN | 是否偏好公式 | 默认否 |
| `prefer_visuals` | BOOLEAN | 是否偏好图示 | 默认否 |
| `proactive_correction` | BOOLEAN | 是否允许主动纠错 | 默认否 |
| `review_reminders` | BOOLEAN | 是否接收复习提醒 | 默认否 |
| `personalization_enabled` | BOOLEAN | 是否启用个性化 | 默认是 |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 外键：`user_id → users.id CASCADE`。
- 一名用户最多一行画像，因为 `user_id` 本身就是主键。

## 5.3 `context_summaries`：主线与旁路上下文摘要

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 摘要编号 | 主键 |
| `scope_type` | TEXT | 摘要作用域 | `main/side` |
| `conversation_id` | UUID | 主线会话编号 | 主线摘要必填 |
| `side_thread_id` | UUID | 旁路线程编号 | 旁路摘要必填 |
| `summary_type` | TEXT | 摘要类型 | `overview/segment` |
| `start_position` | BIGINT | 覆盖起始消息/轮次 | 至少为 1 |
| `end_position` | BIGINT | 覆盖结束消息/轮次 | 不小于起始位置 |
| `content` | TEXT | 摘要正文 | 1～20000 字符 |
| `source_token_count` | INTEGER | 被压缩原文 Token 数 | 默认 0，不得为负 |
| `summary_token_count` | INTEGER | 摘要 Token 数 | 默认 0，不得为负 |
| `embedding` | vector(1024) | 摘要向量 | 可空 |
| `embedding_model` | VARCHAR(100) | 向量模型名 | 与向量同时有或同时无 |
| `embedding_version` | VARCHAR(100) | 向量版本 | 与向量同时有或同时无 |
| `coverage_version` | BIGINT | 覆盖内容版本 | 默认 1 |
| `version` | INTEGER | 摘要乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 作用域约束保证主线只引用会话、旁路只引用旁路线程。
- 外键：主线会话和旁路线程均为 `CASCADE`。
- 唯一部分索引：每个作用域最多一个 `overview`；同一作用域的同一 `segment` 范围唯一。
- 向量索引：`embedding` 上的 HNSW 余弦索引，仅索引非空向量。
- 迁移曾把 `side_threads` 中已有旁路摘要兼容回填到本表，但旧字段暂时保留。

---

## 六、学习事件、知识点与向量记忆

## 6.1 `learning_events`：可检索的学习事件

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 学习事件编号 | 主键 |
| `user_id` | UUID | 所属用户编号 | 非空 |
| `subject` | VARCHAR(100) | 学科快照 | 可空，1～100 字符 |
| `education_stage` | VARCHAR(100) | 学段快照 | 可空，1～100 字符 |
| `knowledge_point_id` | UUID | 规范知识点编号 | 可空，知识点删除时置空 |
| `knowledge_point_key` | VARCHAR(200) | 知识点稳定键快照 | 非空，1～200 字符 |
| `knowledge_point_label` | VARCHAR(200) | 知识点显示名称快照 | 非空，1～200 字符 |
| `event_type` | VARCHAR(50) | 学习事件类型 | 非空，1～50 字符 |
| `evidence_direction` | TEXT | 证据方向 | `positive/neutral/negative` |
| `evidence_strength` | TEXT | 证据强度 | `low/medium/high` |
| `confidence` | NUMERIC | 模型置信度 | 0～1 |
| `summary` | TEXT | 可公开检索的事件摘要 | 1～4000 字符 |
| `source_type` | VARCHAR(50) | 来源类型 | 非空，1～50 字符 |
| `source_id` | UUID | 来源业务对象编号 | 非空 |
| `conversation_id` | UUID | 来源会话编号 | 可空 |
| `source_agent_run_id` | UUID | 来源 AI 运行编号 | 可空，运行删除时置空 |
| `status` | TEXT | 事件状态 | 默认 `active`；另有用户解决、隐藏、争议、被取代 |
| `occurred_at` | TIMESTAMPTZ | 事件发生时间 | 默认当前时间 |
| `resolved_at` | TIMESTAMPTZ | 事件解决时间 | 可空，位于记录生命周期内 |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `embedding` | vector(1024) | 事件语义向量 | 可空 |
| `embedding_model` | VARCHAR(100) | 向量模型 | 与向量同时存在或同时为空 |
| `embedding_version` | VARCHAR(100) | 向量版本 | 与向量同时存在或同时为空 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

关键设计：

- 外键：用户、会话 `CASCADE`；来源运行、规范知识点 `SET NULL`。知识点删除后，文本快照仍保留历史可读性。
- 幂等唯一约束：`(user_id, source_type, source_id, event_type, knowledge_point_key)`，同一来源不会重复生成相同事件。
- 普通索引：用户＋状态＋发生时间；用户＋学科＋学段＋时间；用户＋知识点键＋状态＋时间；规范知识点＋时间。
- 向量索引：非空 `embedding` 的 HNSW 余弦索引。
- `status` 取值：`active/resolved_by_user/hidden/disputed/superseded`。

## 6.2 `knowledge_points`：规范知识点目录

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 知识点编号 | 主键；种子项使用确定性 UUIDv5 |
| `subject` | TEXT | 学科 | `math/physics` |
| `education_stage` | TEXT | 学段 | `primary/middle/high` |
| `canonical_key` | VARCHAR(200) | 规范稳定键 | 非空，1～200 字符 |
| `display_name` | VARCHAR(200) | 展示名称 | 非空，1～200 字符 |
| `origin` | TEXT | 来源 | `catalog/provisional` |
| `status` | TEXT | 目录状态 | 目录项可 `canonical/retired`；临时项只能 `provisional` |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 唯一约束：`(subject, education_stage, canonical_key)`。
- 额外唯一目标：`(id, subject, education_stage)`，供别名表组合外键使用，确保别名作用域与知识点一致。
- 种子目录：小学/初中/高中数学 64/62/86 个；小学基础/初中/高中物理 21/60/80 个，共 373 个。

## 6.3 `knowledge_point_aliases`：知识点别名

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 别名编号 | 主键 |
| `knowledge_point_id` | UUID | 所属知识点编号 | 非空 |
| `subject` | TEXT | 别名所属学科 | 必须与知识点一致 |
| `education_stage` | TEXT | 别名所属学段 | 必须与知识点一致 |
| `normalized_alias` | VARCHAR(200) | 归一化别名 | 1～200 字符 |
| `display_alias` | VARCHAR(200) | 原始展示别名 | 1～200 字符 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |

- 组合外键：`(knowledge_point_id, subject, education_stage) → knowledge_points`，删除知识点时级联。
- 唯一约束：`(subject, education_stage, normalized_alias)`，同一作用域内一个归一化别名只能指向一个知识点。
- 索引：`knowledge_point_id`。
- 种子共 1327 条别名，正式名称也作为别名写入。

---

## 七、可恢复后台任务

## 7.1 `learning_event_extraction_state`：抽取扫描游标

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `singleton_key` | BOOLEAN | 单例占位键 | 主键，默认且只能为 `TRUE` |
| `scan_after` | TIMESTAMPTZ | 下一次从哪个时间点之后扫描 | 非空 |

这是一张单例表，数据库约束保证最多一行，用于记录学习事件补偿扫描进度。

## 7.2 `learning_event_extraction_jobs`：学习事件抽取任务

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 抽取任务编号 | 主键 |
| `agent_run_id` | UUID | 待抽取的已完成 AI 运行 | 非空且唯一 |
| `status` | TEXT | 任务状态 | `pending/processing/completed/skipped` |
| `attempt_count` | INTEGER | 已领取次数 | 默认 0，不得为负 |
| `available_at` | TIMESTAMPTZ | 可再次领取时间 | 默认当前时间 |
| `lease_token` | UUID | 当前租约令牌 | 仅处理中存在 |
| `lease_expires_at` | TIMESTAMPTZ | 租约到期时间 | 仅处理中存在 |
| `last_error_code` | VARCHAR(100) | 最近稳定错误码 | 可空，1～100 字符 |
| `finished_at` | TIMESTAMPTZ | 完成或跳过时间 | 仅终态存在 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 外键：`agent_run_id → agent_runs.id CASCADE`。
- 状态约束把租约、次数和结束时间绑定：处理中必须有租约；等待中和终态不能残留租约。
- 部分索引：`(available_at,id) WHERE pending`；`(lease_expires_at,id) WHERE processing`。
- `agent_runs` 另有部分索引 `(finished_at,id) WHERE completed`，服务补偿扫描。

## 7.3 `learning_event_embedding_jobs`：学习事件向量补齐任务

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 向量任务编号 | 主键 |
| `learning_event_id` | UUID | 待向量化学习事件编号 | 非空且唯一 |
| `status` | TEXT | 任务状态 | `pending/processing/completed/skipped` |
| `attempt_count` | INTEGER | 已领取次数 | 默认 0，不得为负 |
| `available_at` | TIMESTAMPTZ | 可领取/重试时间 | 默认当前时间 |
| `lease_token` | UUID | 当前租约令牌 | 仅处理中存在 |
| `lease_expires_at` | TIMESTAMPTZ | 租约到期时间 | 仅处理中存在 |
| `last_error_code` | VARCHAR(100) | 最近稳定错误码 | 可空，1～100 字符 |
| `finished_at` | TIMESTAMPTZ | 完成或跳过时间 | 仅终态存在 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

- 外键：`learning_event_id → learning_events.id CASCADE`。
- 唯一约束：一条学习事件最多一条向量任务。
- 状态机与抽取任务相同。
- 部分索引：等待任务的可用时间；处理中任务的租约到期时间。
- 当前专项设计把“核对租约、写事件向量、完成任务”放在同一事务，避免旧租约持有者覆盖新结果；这是代码事务契约，不是额外表约束。

---

## 八、复习计划与复习 Agent

## 8.1 `review_plans`：用户对知识点的复习计划

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 复习计划编号 | 主键 |
| `user_id` | UUID | 用户编号 | 非空 |
| `knowledge_point_id` | UUID | 复习知识点编号 | 非空 |
| `stage` | INTEGER | 当前复习阶段 S0～S4 | 默认 0，范围 0～4 |
| `status` | TEXT | 计划状态 | 默认 `active`；`active/paused` |
| `next_review_at` | TIMESTAMPTZ | 下一次应复习时间 | 非空 |
| `snoozed_until` | TIMESTAMPTZ | 用户延后提醒到何时 | 可空，不早于计划创建时间 |
| `last_reviewed_at` | TIMESTAMPTZ | 最近完成复习时间 | 可空，位于记录生命周期内 |
| `created_from_learning_event_id` | UUID | 首次创建计划的学习事件 | 可空，删除事件时置空 |
| `latest_trigger_learning_event_id` | UUID | 最近触发/收紧计划的事件 | 可空，删除事件时置空 |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |
| `deleted_at` | TIMESTAMPTZ | 软删除时间 | 可空，位于记录生命周期内 |

- 外键：用户 `CASCADE`；知识点 `RESTRICT`；两个来源事件均为 `SET NULL`。
- 部分唯一索引：`(user_id, knowledge_point_id) WHERE deleted_at IS NULL`。暂停计划仍占唯一位置；软删除后可新建。
- 索引：`(user_id,status,next_review_at,id)` 支持到期列表；`knowledge_point_id` 支持反向查询和删除检查。

## 8.2 `review_sessions`：一次复习会话

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 复习会话编号 | 主键 |
| `user_id` | UUID | 用户编号 | 非空 |
| `review_plan_id` | UUID | 对应复习计划编号 | 非空 |
| `conversation_id` | UUID | 独立复习对话编号 | 非空且唯一 |
| `start_stage` | INTEGER | 开始复习时的阶段 | 0～4 |
| `status` | TEXT | 复习会话状态 | 见下方状态机 |
| `result` | TEXT | 最终复习结果 | 可空；`passed/partial/failed` |
| `result_source` | TEXT | 最终结论来源 | 可空；`model/self_assessment` |
| `confidence` | DOUBLE PRECISION | 结论置信度 | 可空；0～1 |
| `item_count` | INTEGER | 已正式生成的题目数 | 默认 0，范围 0～3 |
| `finished_at` | TIMESTAMPTZ | 结束时间 | 可空，位于记录生命周期内 |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |
| `deleted_at` | TIMESTAMPTZ | 软删除时间 | 可空，位于记录生命周期内 |

状态取值：`pending/generating/awaiting_answer/evaluating/awaiting_self_assessment/retryable_failed/completed/failed/cancelled`。

- 外键：用户、计划、独立会话均为 `CASCADE`。
- `result` 与 `result_source` 必须同时为空或同时存在。
- 部分唯一索引：每个用户同时只能有一场未结束、未删除的复习。
- 唯一索引：一个 `conversation_id` 只能对应一场复习。
- 普通索引：`review_plan_id`，查询一个计划的历次复习。

## 8.3 `review_items`：复习会话中的题目

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 复习题编号 | 主键 |
| `review_session_id` | UUID | 所属复习会话编号 | 非空 |
| `ordinal` | INTEGER | 本场第几题 | 1～3 |
| `difficulty` | TEXT | 难度 | 默认 `medium`；`basic/medium/advanced` |
| `status` | TEXT | 题目状态 | 见下方状态机 |
| `question_message_id` | UUID | 学生可见题目消息编号 | 可空 |
| `answer_message_id` | UUID | 学生答案消息编号 | 可空 |
| `feedback_message_id` | UUID | 公开反馈消息编号 | 可空 |
| `question_snapshot` | TEXT | 出题快照 | 隐藏字段，可空，最多 20000 字符 |
| `standard_answer` | TEXT | 标准答案 | 隐藏字段，可空，最多 20000 字符 |
| `grading_rules` | JSONB | 评分规则 | 隐藏字段，可空；必须为 JSON 对象 |
| `evaluation_result` | TEXT | 单题评价结果 | 可空；`passed/partial/failed` |
| `evaluation_confidence` | DOUBLE PRECISION | 单题评价置信度 | 可空；0～1 |
| `evaluation_reason` | TEXT | 内部评价理由 | 可空，最多 4000 字符 |
| `self_assessment` | TEXT | 学生自评 | 可空；`mastered/needs_review` |
| `hint_count` | INTEGER | 已使用提示次数 | 默认 0，不得为负 |
| `version` | INTEGER | 乐观锁版本 | 默认 1 |
| `created_at` | TIMESTAMPTZ | 创建时间 | 默认当前时间 |
| `updated_at` | TIMESTAMPTZ | 更新时间 | 不早于创建时间 |

状态取值：`pending_generation/awaiting_answer/pending_evaluation/awaiting_self_assessment/completed/retryable_failed/failed`。

- 外键：复习会话 `CASCADE`；三种消息引用均为 `SET NULL`。
- 唯一索引：`(review_session_id, ordinal)`，同一场复习中题号唯一。
- 题目快照、标准答案、评分规则和内部理由可以落库，但接口层必须阻止它们返回给学生。

---

## 九、G8 独立工作树中待合并的认证表

> 以下来自独立工作树的 `20260917010000_create_auth_sessions.sql`。主检出目录当前没有该迁移，因此它们是“G8 已实现但尚未合并”的结构，不属于前面的 26 张主线表。

## 9.1 `auth_sessions`：登录设备会话

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 设备会话编号 | 主键 |
| `user_id` | UUID | 登录用户编号 | 非空 |
| `csrf_token_hash` | BYTEA | CSRF 令牌 SHA-256 摘要 | 固定 32 字节，不存明文 |
| `created_at` | TIMESTAMPTZ | 登录时间 | 默认当前时间 |
| `expires_at` | TIMESTAMPTZ | 绝对过期时间 | 必须晚于创建时间 |
| `revoked_at` | TIMESTAMPTZ | 撤销时间 | 可空，不早于创建时间 |

- 外键：`user_id → users.id CASCADE`。
- 部分索引：`user_id WHERE revoked_at IS NULL`，查询账号未撤销会话。
- 刻意不设“每用户仅一个活跃会话”的唯一约束，允许多设备登录。

## 9.2 `auth_refresh_tokens`：刷新令牌轮换历史

| 字段 | 类型 | 中文含义 | 主要约束 |
| --- | --- | --- | --- |
| `id` | UUID | 刷新令牌记录编号 | 主键 |
| `session_id` | UUID | 所属设备会话编号 | 非空 |
| `token_hash` | BYTEA | 刷新令牌 SHA-256 摘要 | 全局唯一、固定 32 字节 |
| `rotated_from_token_id` | UUID | 上一枚刷新令牌编号 | 可空，必须属于同一会话 |
| `issued_at` | TIMESTAMPTZ | 签发时间 | 默认当前时间 |
| `used_at` | TIMESTAMPTZ | 被轮换使用的时间 | 可空，不早于签发时间 |

- 外键：会话 `CASCADE`；`(rotated_from_token_id,session_id)` 组合自外键保证父子令牌属于同一会话。
- 唯一约束：`token_hash`；`(id,session_id)` 作为组合外键目标。
- 部分唯一索引：每个会话最多一枚 `used_at IS NULL` 的当前令牌；一枚旧令牌最多产生一个后继，轮换链不能分叉。
- 索引：`(session_id,issued_at,id)` 查询完整轮换历史。

---

## 十、索引与外键设计复盘

### 10.1 当前索引主要解决五类问题

1. **唯一业务身份**：用户名、学生与课程、学生与作业、会话消息序号、知识点作用域键。
2. **状态机互斥**：同一会话同一模式一个活跃 AI 运行、同一用户一场开放复习、同一会话一枚当前刷新令牌。
3. **时间线分页**：会话、作业提交、运行、学习事件都采用“时间 DESC + UUID DESC”的稳定排序。
4. **后台任务领取**：`pending` 按 `available_at`，过期处理中任务按 `lease_expires_at`，均使用部分索引减少扫描范围。
5. **语义检索**：学习事件和上下文摘要使用 HNSW＋余弦距离，仅索引已有向量的数据。

### 10.2 主线显式索引清单

> 下表只列迁移中显式 `CREATE INDEX`/`CREATE UNIQUE INDEX` 的索引。主键和表级 `UNIQUE` 约束还会由 PostgreSQL 自动建立索引。

| 表 | 索引名 | 列与条件 | 主要用途 |
| --- | --- | --- | --- |
| `courses` | `idx_courses_teacher_id` | `teacher_id` | 教师课程列表、外键定位 |
| `courses` | `idx_courses_status` | `status` | 按课程状态筛选 |
| `course_enrollments` | `idx_course_enrollments_student_id` | `student_id` | 学生选课列表 |
| `course_enrollments` | `idx_course_enrollments_active_course_id` | `course_id WHERE active` | 有效选课统计 |
| `lesson_progress` | `idx_lesson_progress_student_id` | `student_id` | 学生课时进度 |
| `assignments` | `idx_assignments_course_id_status` | `course_id,status` | 课程作业按状态查询 |
| `assignments` | `idx_assignments_creator_id` | `creator_id` | 教师创建的作业 |
| `assignment_submissions` | `idx_assignment_submissions_assignment_updated` | `assignment_id,updated_at DESC,id DESC` | 教师提交列表分页 |
| `assignment_submissions` | `idx_assignment_submissions_student_updated` | `student_id,updated_at DESC,id DESC` | 学生提交历史分页 |
| `assignment_submission_attempts` | `idx_assignment_submission_attempts_submission_number` | `submission_id,attempt_number DESC,id DESC` | 重交历史 |
| `assignment_submission_attempts` | `idx_assignment_submission_attempts_unpublished_graded` | `submission_id WHERE graded AND unpublished` | 批量发布成绩候选 |
| `submission_attachments` | `idx_submission_attachments_attempt_created` | `attempt_id,created_at,id` | 附件稳定排序 |
| `conversations` | `idx_conversations_user_active_updated` | `user_id,updated_at DESC,id DESC WHERE 未删除` | 当前会话列表 |
| `messages` | `idx_messages_conversation_sequence` | `conversation_id,sequence_number DESC,id DESC` | 会话历史 |
| `agent_runs` | `idx_agent_runs_user_message_unique` | `user_message_id WHERE 非空`，唯一 | 一条用户消息一个运行 |
| `agent_runs` | `idx_agent_runs_assistant_message_unique` | `assistant_message_id WHERE 非空`，唯一 | 一条 AI 消息一个运行 |
| `agent_runs` | `idx_agent_runs_conversation_created` | `conversation_id,created_at DESC,id DESC` | 会话运行历史 |
| `agent_runs` | `idx_agent_runs_active_status` | `status,created_at,id WHERE pending/running` | 活跃运行清理扫描 |
| `agent_runs` | `idx_agent_runs_side_interaction_created` | `side_interaction_id,created_at DESC,id DESC WHERE 非空` | 旁路运行历史 |
| `agent_runs` | `idx_agent_runs_conversation_mode_active_unique` | `conversation_id,mode WHERE pending/running`，唯一 | 会话模式级活跃互斥 |
| `agent_runs` | `idx_agent_runs_retry_parent_unique` | `retry_of_run_id WHERE 非空`，唯一 | 一个失败运行最多一次重试 |
| `agent_runs` | `idx_agent_runs_learning_event_extraction_scan` | `finished_at,id WHERE completed` | 学习事件补偿扫描 |
| `agent_runs` | `idx_agent_runs_review_session_active_unique` | `review_session_id WHERE 活跃且非空`，唯一 | 同场复习运行串行 |
| `agent_runs` | `idx_agent_runs_review_item_evaluate_active_unique` | `review_item_id WHERE 活跃评价`，唯一 | 同题不能并行重复评价 |
| `side_threads` | `idx_side_threads_conversation_updated` | `conversation_id,updated_at DESC,id DESC WHERE 未删除` | 活跃小窗口列表 |
| `side_threads` | `idx_side_threads_anchor_created` | `anchor_message_id,created_at DESC,id DESC` | 锚点历史线程 |
| `side_threads` | `idx_side_threads_conversation_anchor_active_unique` | `conversation_id,anchor_message_id WHERE 未删除`，唯一 | 同锚点唯一活跃线程 |
| `conversation_pins` | `idx_conversation_pins_message` | `message_id` | 反向定位 Pin |
| `learning_events` | `idx_learning_events_user_status_occurred` | `user_id,status,occurred_at DESC,id DESC` | 用户有效学习事件时间线 |
| `learning_events` | `idx_learning_events_user_subject_stage_occurred` | `user_id,subject,education_stage,occurred_at DESC,id DESC` | 按学科、学段检索 |
| `learning_events` | `idx_learning_events_user_knowledge_status_occurred` | `user_id,knowledge_point_key,status,occurred_at DESC,id DESC` | 文本知识点历史 |
| `learning_events` | `idx_learning_events_knowledge_point_occurred` | `knowledge_point_id,occurred_at DESC,id DESC` | 规范知识点历史及外键删除定位 |
| `learning_events` | `idx_learning_events_embedding_hnsw` | `embedding vector_cosine_ops WHERE 非空` | 学习事件向量召回 |
| `context_summaries` | `idx_context_summaries_main_overview` | `conversation_id WHERE main overview`，唯一 | 主线唯一总览摘要 |
| `context_summaries` | `idx_context_summaries_side_overview` | `side_thread_id WHERE side overview`，唯一 | 旁路唯一总览摘要 |
| `context_summaries` | `idx_context_summaries_main_segment_range` | `conversation_id,start_position,end_position WHERE main segment`，唯一 | 主线分段去重 |
| `context_summaries` | `idx_context_summaries_side_segment_range` | `side_thread_id,start_position,end_position WHERE side segment`，唯一 | 旁路分段去重 |
| `context_summaries` | `idx_context_summaries_embedding_hnsw` | `embedding vector_cosine_ops WHERE 非空` | 摘要向量召回 |
| `learning_event_extraction_jobs` | `idx_learning_event_extraction_jobs_available` | `available_at,id WHERE pending` | 领取可用任务 |
| `learning_event_extraction_jobs` | `idx_learning_event_extraction_jobs_expired_lease` | `lease_expires_at,id WHERE processing` | 接管过期租约 |
| `knowledge_point_aliases` | `idx_knowledge_point_aliases_point` | `knowledge_point_id` | 知识点别名列表 |
| `review_plans` | `review_plans_user_knowledge_point_live_key` | `user_id,knowledge_point_id WHERE 未删除`，唯一 | 一个知识点一条存续计划 |
| `review_plans` | `idx_review_plans_user_status_next_review` | `user_id,status,next_review_at,id` | 到期复习列表 |
| `review_plans` | `idx_review_plans_knowledge_point` | `knowledge_point_id` | 知识点计划反查 |
| `review_sessions` | `review_sessions_user_open_key` | `user_id WHERE 未删除且未终结`，唯一 | 一名用户一场开放复习 |
| `review_sessions` | `review_sessions_conversation_key` | `conversation_id`，唯一 | 对话与复习会话一一对应 |
| `review_sessions` | `idx_review_sessions_plan` | `review_plan_id` | 计划的复习历史 |
| `review_items` | `review_items_session_ordinal_key` | `review_session_id,ordinal`，唯一 | 同场题号唯一 |
| `learning_event_embedding_jobs` | `idx_learning_event_embedding_jobs_available` | `available_at,id WHERE pending` | 领取向量任务 |
| `learning_event_embedding_jobs` | `idx_learning_event_embedding_jobs_expired_lease` | `lease_expires_at,id WHERE processing` | 接管过期向量任务 |

G8 待合并迁移另有：`idx_auth_sessions_user_active`、`idx_auth_refresh_tokens_session_current_unique`、`idx_auth_refresh_tokens_rotated_from_unique`、`idx_auth_refresh_tokens_session_history`。

### 10.3 删除策略反映的数据价值

| 策略 | 典型关系 | 设计含义 |
| --- | --- | --- |
| `CASCADE` | 会话→消息、用户→画像、学习事件→向量任务 | 子记录没有脱离父对象独立存在的意义 |
| `SET NULL` | 学习事件→来源运行、计划→来源事件、提交尝试→评分教师 | 历史本身要保留，但来源对象可以消失 |
| `RESTRICT` | 课程→作业、用户→课程教师、知识点→复习计划 | 父对象仍被核心业务引用，必须先显式迁移或清理 |

### 10.4 最值得复习的数据库知识点

- `CHECK` 不只是长度校验，还承担状态机合法组合约束。
- 部分唯一索引可以表达“只对活跃数据唯一”，比在表里维护布尔锁更可靠。
- 组合外键可保证“子记录引用的编号和作用域属于同一个父记录”。
- `SET NULL` 适合“保留快照、放弃规范引用”的历史数据。
- 逻辑幂等通常由唯一约束兜底，业务代码负责把数据库冲突映射为稳定错误或已有结果。
- 多实例后台任务依靠 `FOR UPDATE SKIP LOCKED`、租约令牌和状态约束，不依赖某个 Go 进程的内存锁。
- 向量索引解决相似度候选召回，普通 B-Tree 索引仍负责用户、状态、时间和权限过滤；两者不能互相替代。

## 十一、当前结构的几个注意点

### 11.1 演进与兼容边界

1. `users` 是较早的表，尚未统一增加 `updated_at >= created_at` 检查；新表普遍已有。
2. `lessons` 没有单独的 `course_id` 普通索引，但 `(course_id,position)` 唯一索引能服务以课程为前缀的查询。
3. `side_threads` 仍保留旧摘要字段，同时 `context_summaries` 已成为新摘要结构；这是兼容期的双结构，后续重构时应明确唯一权威来源。
4. `learning_events` 同时保存规范知识点外键和文本快照，是为了兼顾规范检索与历史可读性，不是重复字段失误。
5. 后台抽取任务和向量任务结构高度相似，未来若继续增加后台任务，可以评估抽象公共仓储，但不应为了复用牺牲各自状态语义。
6. 当前主检出与 G8 工作树的迁移集合不同；合并 G8 前后要重新生成一次本复盘，避免认证表长期处于“代码已用、主线迁移未见”的认知错位。

### 11.2 数据库没有独自保证的跨表业务规则

这些不是遗漏就一定等于缺陷，而是当前明确由仓储事务、服务校验或权限层承担：

1. `courses.teacher_id`、`course_enrollments.student_id`、`graded_by` 都只外键到 `users`，数据库不检查对应用户是否真是教师或学生。
2. `courses.capacity` 与有效选课人数之间无法用普通 `CHECK` 表达，防超卖依赖仓储事务、课程行锁和并发测试。
3. `lesson_progress.progress_seconds` 只保证非负，不保证不超过 `lessons.duration_seconds`。
4. 提交尝试的 `score` 只保证落在全局数值范围内，不保证小于等于对应作业的 `max_score`。
5. `agent_runs` 的消息外键保证消息存在，但没有组合外键保证这些消息一定属于运行的 `conversation_id`。
6. `review_items` 的题目、答案、反馈消息存在即可；它们是否属于该复习会话对应的独立对话，由复习聚合事务保证。
7. 多数状态表的 `CHECK` 保证“当前这一行字段组合合法”，但不保证状态只能按指定方向迁移；状态迁移方向由带版本条件的更新语句保证。
8. `learning_events.source_id` 是多态来源编号，无法建立到多张来源表的单一外键；幂等唯一约束能防重复，但来源合法性仍由业务代码校验。
