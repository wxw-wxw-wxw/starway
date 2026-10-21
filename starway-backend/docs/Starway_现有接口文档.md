# Starway 现有 HTTP 接口文档

> 文档快照：2026-09-20
> 依据：internal/router/router.go、各 HTTP Handler/Service，以及已有 AI、提交评分文档。
> 主线范围：当前主检出中的接口，共 73 条路由。
> 说明：.claude/worktrees/g8-task1-auth-sessions 是 G8 独立工作树，包含认证会话相关的 4 条新增路由，但尚未合并到主检出；它们在本文末尾单独列出，不能当作主线已上线接口。

## 1. 通用约定

### 1.1 地址、认证和编码

- 本地 Go 服务默认地址：http://localhost:8080。
- 健康检查不带 /api/v1：GET /live、GET /health。
- 业务接口前缀：/api/v1。
- 主检出中的受保护接口使用：

~~~http
Authorization: Bearer <access_token>
~~~

- 请求体通常使用 application/json; charset=utf-8；提交作业附件时使用 multipart/form-data。
- 时间字段使用 RFC 3339/ISO 8601；编号通常是 UUID。
- 注册接口不允许客户端指定角色，新注册用户默认为学生；教师和管理员由后端/管理流程创建。

### 1.2 统一错误响应

大多数错误响应都是：

~~~json
{
  "code": "error_code",
  "message": "面向客户端的中文说明"
}
~~~

常见状态含义：

| HTTP 状态 | 含义 |
| --- | --- |
| 400 | 请求体、路径参数、查询参数或字段值无效 |
| 401 | 缺少、过期或无效的访问令牌 |
| 403 | 用户身份有效，但无权访问该资源 |
| 404 | 资源不存在、已删除，或当前用户不可见 |
| 409 | 版本冲突、幂等编号冲突、活跃运行冲突或状态机冲突 |
| 413 | 上传请求超过大小限制 |
| 422 | 某些运行时/字段校验无法通过 |
| 500 | 未分类的后端错误 |
| 503 | 可选依赖不可用或服务暂时不可用 |

### 1.3 分页

支持分页的接口一般接受：

~~~text
?limit=20&offset=0
~~~

AI 会话、旁路、学习事件和复习接口返回：

~~~json
{
  "items": [],
  "limit": 20,
  "offset": 0,
  "total": 0,
  "has_more": false
}
~~~

课程、作业和课时的部分列表响应目前只返回 items、limit、offset，不要假设它们一定带 total。

### 1.4 版本与幂等

- 会话、消息、运行、旁路和学习事件等对象会返回 version。
- 修改或删除带版本的对象时，按接口要求提交 expected_version；课程详情修改使用 expected_updated_at。
- AI 主线、旁路和复习运行由客户端生成 request_id。相同 request_id 重复请求应返回原运行；相同编号但内容不同会返回冲突。
- 失败运行不会自动重试，客户端应调用对应的显式重试接口。

## 2. 健康检查和认证

### 2.1 健康检查

| 方法 | 路径 | 认证 | 成功响应 |
| --- | --- | --- | --- |
| GET | /live | 无 | 200，进程存活信息 |
| GET | /health | 无 | 通常 200，返回整体状态和依赖状态 |

/live 只证明 Go 进程仍能响应，不探测数据库、对象存储或 Python Runtime。/health 会返回类似：

~~~json
{
  "status": "ok",
  "dependencies": {
    "database": "available",
    "object_storage": "available",
    "agent_runtime": "available",
    "redis": "available"
  }
}
~~~

可选依赖不可用时整体可能是 degraded；数据库不可用时会反映为不可就绪。

### 2.2 注册、登录和当前用户

| 方法 | 路径 | 认证 | 成功 |
| --- | --- | --- | --- |
| POST | /api/v1/auth/register | 无 | 201 |
| POST | /api/v1/auth/login | 无 | 200 |
| GET | /api/v1/me | Bearer | 200 |

注册请求：

~~~json
{
  "username": "student01",
  "password": "满足当前密码策略的密码"
}
~~~

注册成功返回 id、username、role、status、created_at。登录请求同样使用 username、password，成功返回：

~~~json
{
  "access_token": "<token>",
  "token_type": "Bearer"
}
~~~

GET /api/v1/me 返回 id、username、role、status、created_at。角色值为 student、teacher、admin；用户状态为 active 或 disabled。

## 3. 传统学堂接口

### 3.1 课程

| 方法 | 路径 | 主要权限 | 成功 |
| --- | --- | --- | --- |
| GET | /api/v1/courses | 已认证用户 | 200，已发布课程列表 |
| GET | /api/v1/courses/mine | 教师 | 200，本人创建的课程 |
| POST | /api/v1/courses | 教师 | 201，创建草稿课程 |
| GET | /api/v1/courses/:course_id | 按课程状态和身份判断 | 200 |
| PATCH | /api/v1/courses/:course_id | 课程教师或管理员 | 200 |
| PATCH | /api/v1/courses/:course_id/status | 课程教师或管理员 | 200 |

创建课程：

~~~json
{
  "title": "高中物理力学",
  "description": "课程简介，可为 null",
  "capacity": 50
}
~~~

创建后的状态为 draft。课程响应字段为 id、teacher_id、title、description、status、capacity、created_at、updated_at。

修改课程详情：

~~~json
{
  "expected_updated_at": "2026-09-20T10:00:00+08:00",
  "title": "修改后的标题",
  "description": "修改后的简介",
  "capacity": 60
}
~~~

详情字段采用三态语义：省略表示保留，显式 null 表示清空，提供值表示覆盖。状态修改请求：

~~~json
{
  "status": "published"
}
~~~

课程状态：draft -> published -> archived；草稿也允许直接归档。课程列表使用 limit、offset。

### 3.2 选课

| 方法 | 路径 | 主要权限 | 成功 |
| --- | --- | --- | --- |
| POST | /api/v1/courses/:course_id/enrollments | 学生 | 201 |
| GET | /api/v1/enrollments/mine | 学生 | 200 |

报名接口不需要请求体。成功响应包含 enrollment 和 course 两个对象。选课状态主要为 active、withdrawn；并发最后一个名额由数据库原子条件和唯一约束保证。

### 3.3 课时与学习进度

| 方法 | 路径 | 主要权限 | 成功 |
| --- | --- | --- | --- |
| POST | /api/v1/courses/:course_id/lessons | 课程教师或管理员 | 201 |
| GET | /api/v1/courses/:course_id/lessons | 课程管理者或已选课学生 | 200 |
| PUT | /api/v1/lessons/:lesson_id/progress | 已选课学生 | 200 |
| GET | /api/v1/lessons/:lesson_id/progress | 已选课学生 | 200 |

创建课时：

~~~json
{
  "title": "牛顿第二定律",
  "description": "课时说明",
  "video_url": "https://example.com/video",
  "position": 1,
  "duration_seconds": 1800
}
~~~

课时响应字段：id、course_id、title、description、video_url、position、duration_seconds、created_at、updated_at。

更新进度：

~~~json
{
  "progress_seconds": 420,
  "completed": false
}
~~~

进度响应字段：id、lesson_id、student_id、progress_seconds、completed、completed_at、created_at、updated_at。

### 3.4 作业

| 方法 | 路径 | 主要权限 | 成功 |
| --- | --- | --- | --- |
| POST | /api/v1/courses/:course_id/assignments | 课程教师或管理员 | 201 |
| GET | /api/v1/courses/:course_id/assignments | 课程管理者或已选课学生 | 200 |
| GET | /api/v1/assignments/:assignment_id | 有课程访问权的用户 | 200 |
| PATCH | /api/v1/assignments/:assignment_id | 课程教师或管理员 | 200 |
| PATCH | /api/v1/assignments/:assignment_id/status | 课程教师或管理员 | 200 |

创建作业：

~~~json
{
  "title": "力学综合题",
  "description": "作业要求",
  "due_at": "2026-10-01T23:59:59+08:00",
  "max_score": "100.00"
}
~~~

作业创建为 draft。作业状态允许 draft、published、closed，状态只能按 draft -> published -> closed 推进。详情修改只能作用于草稿，并提交 expected_version 以及要修改的字段：

~~~json
{
  "expected_version": 1,
  "title": "修改后的作业标题",
  "description": "修改后的要求",
  "due_at": "2026-10-02T23:59:59+08:00",
  "max_score": "100.00"
}
~~~

状态修改：

~~~json
{
  "expected_version": 1,
  "status": "published"
}
~~~

作业响应字段：id、course_id、creator_id、title、description、status、due_at、max_score、version、created_at、updated_at。

## 4. 提交、附件和评分

详细规则见 submission_and_grading.md。接口汇总如下：

| 方法 | 路径 | 主要权限 | 成功 |
| --- | --- | --- | --- |
| POST | /api/v1/assignments/:assignment_id/submissions | 学生 | 201 |
| GET | /api/v1/assignments/:assignment_id/submissions/mine | 学生本人 | 200 |
| GET | /api/v1/assignments/:assignment_id/submissions | 任课教师或管理员 | 200 |
| GET | /api/v1/submissions/:submission_id/attempts | 任课教师或管理员 | 200 |
| GET | /api/v1/submission-attempts/:attempt_id | 任课教师或管理员 | 200 |
| PUT | /api/v1/submission-attempts/:attempt_id/grade | 任课教师或管理员 | 200 |
| POST | /api/v1/assignments/:assignment_id/grades/publish | 任课教师或管理员 | 200 |
| GET | /api/v1/submission-attachments/:attachment_id/download | 所属学生、任课教师或管理员 | 302 |

学生提交必须使用 multipart/form-data：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| expected_submission_version | 整数 | 首次为 0，重新提交使用最新逻辑提交 version |
| content | 文本，可选 | 文本答案 |
| files | 文件，可重复 | 附件；文件元数据入库，内容进入对象存储 |

每个学生对每份作业只有一个逻辑 submission，重新提交会新增 attempt。评分请求：

~~~json
{
  "expected_version": 1,
  "score": "90.00",
  "feedback": "论证清楚"
}
~~~

score、feedback 支持省略（保留）或显式 null（清空）。发布成绩无请求体，返回：

~~~json
{
  "published_count": 12
}
~~~

附件下载先做数据库授权，再返回短期 302 Location；接口不会把对象键或密钥返回给客户端。

## 5. AI 会话、主线运行和流式回答

AI 会话接口的完整示例见 ai_conversations.md。

| 方法 | 路径 | 成功 | 作用 |
| --- | --- | --- | --- |
| POST | /api/v1/conversations | 201 | 创建会话 |
| GET | /api/v1/conversations | 200 | 查询自己的会话列表 |
| GET | /api/v1/conversations/:conversation_id | 200 | 查询会话 |
| DELETE | /api/v1/conversations/:conversation_id | 200 | 按版本软删除 |
| POST | /api/v1/conversations/:conversation_id/messages | 202 | 创建主线问题和 pending 运行 |
| GET | /api/v1/conversations/:conversation_id/messages | 200 | 查询消息历史 |
| GET | /api/v1/agent-runs/:request_id | 200 | 查询运行、用户消息和助手消息 |
| POST | /api/v1/agent-runs/:request_id/retries | 202 | 重试失败或取消的主线运行 |

创建会话：

~~~json
{
  "title": "物理压轴题讨论",
  "subject": "physics",
  "education_stage": "high"
}
~~~

提交主线问题：

~~~json
{
  "request_id": "<client_generated_request_id>",
  "content": "请解释牛顿第二定律",
  "memory_search_mode": "auto"
}
~~~

memory_search_mode 可取 off、auto、force，省略时按服务默认值处理。响应包含 user_message、空内容的 assistant_message 和 run。运行状态包括 pending、running、completed、failed、cancelled。

删除会话：

~~~json
{
  "expected_version": 2
}
~~~

### 5.1 统一 SSE 流式入口

主线、旁路和复习运行共用：

~~~http
POST /api/v1/agent-runs/:request_id/stream
Authorization: Bearer <access_token>
Accept: text/event-stream
~~~

标准事件顺序为 started -> 若干 progress/heartbeat/delta -> completed 或 error：

~~~text
event: started
data: {"run_id":"...","request_id":"..."}

event: progress
data: {"run_id":"...","request_id":"...","stage":"planning"}

event: delta
data: {"run_id":"...","request_id":"...","content":"答案片段"}

event: completed
data: {"run_id":"...","request_id":"...","content":"完整答案"}
~~~

heartbeat 是没有 JSON 数据的 SSE 注释帧，例如 : heartbeat。失败时发送 error 事件，并携带 code、message、retryable。前端收到 error 后应清除临时流文本并展示重试按钮。

## 6. 旁路回答

| 方法 | 路径 | 成功 | 作用 |
| --- | --- | --- | --- |
| POST | /api/v1/conversations/:conversation_id/side-threads | 201/200 | 创建或幂等取得锚点线程 |
| GET | /api/v1/conversations/:conversation_id/side-threads | 200 | 查询会话旁路线程 |
| GET | /api/v1/side-threads/:side_thread_id | 200 | 查询线程 |
| DELETE | /api/v1/side-threads/:side_thread_id | 200 | 按版本软删除线程 |
| POST | /api/v1/me/review-sessions/:session_id/items/:item_id/side-threads | 201/200 | 从复习题建立旁路 |
| POST | /api/v1/side-threads/:side_thread_id/interactions | 202 | 创建旁路问题和 pending 运行 |
| GET | /api/v1/side-threads/:side_thread_id/interactions | 200 | 查询旁路历史 |
| GET | /api/v1/side-interactions/:interaction_id | 200 | 查询一轮旁路及最新运行 |
| POST | /api/v1/agent-runs/:request_id/side-retries | 202 | 重试失败/取消的旁路运行 |

创建主线旁路线程：

~~~json
{
  "anchor_message_id": "<completed_assistant_message_id>"
}
~~~

创建旁路轮次：

~~~json
{
  "request_id": "<client_generated_request_id>",
  "content": "为什么这个公式成立？",
  "memory_search_mode": "auto"
}
~~~

线程列表和互动列表使用 limit、offset，返回 total、has_more。同一会话允许一个主线运行和一个旁路运行并行，但同一种模式同时只能有一个活跃运行。旁路回答完成后仍通过统一 SSE 地址消费。

## 7. Pin、学习画像和学习事件

### 7.1 Pin

| 方法 | 路径 | 成功 |
| --- | --- | --- |
| GET | /api/v1/conversations/:conversation_id/pin | 200 |
| PUT | /api/v1/conversations/:conversation_id/pin | 201 或 200 |
| DELETE | /api/v1/conversations/:conversation_id/pin | 204 |

设置或替换 Pin：

~~~json
{
  "message_id": "<completed_assistant_message_id>",
  "message_version": 2,
  "expected_version": 1
}
~~~

Pin 是会话唯一的、完整保留的助手回答锚点，不参与普通摘要压缩。删除时提交当前 Pin 的 expected_version。

### 7.2 学习画像

| 方法 | 路径 | 成功 |
| --- | --- | --- |
| GET | /api/v1/me/learning-profile | 200 |
| PATCH | /api/v1/me/learning-profile | 200 |

画像可更新字段包括 education_stage、grade_level、primary_subject、learning_goal、detail_level、guidance_mode、prefer_examples、prefer_formulas、prefer_visuals、proactive_correction、review_reminders、personalization_enabled。修改时带 expected_version；省略字段保留原值，显式 null 用于清空可空字段。

### 7.3 学习事件

| 方法 | 路径 | 成功 |
| --- | --- | --- |
| GET | /api/v1/me/learning-events | 200 |
| POST | /api/v1/me/learning-events/:event_id/resolve | 200 |
| POST | /api/v1/me/learning-events/:event_id/restore | 200 |
| POST | /api/v1/me/learning-events/:event_id/dispute | 200 |
| DELETE | /api/v1/me/learning-events/:event_id | 204 |

查询支持 subject、education_stage、knowledge_point_key、status、limit、offset。状态变更请求：

~~~json
{
  "expected_version": 1
}
~~~

学习事件响应包括知识点、证据方向/强度、置信度、摘要、来源类型/编号、关联会话和运行编号、状态、发生时间及版本。常见状态：active、resolved_by_user、hidden、disputed、superseded。

## 8. 复习计划和复习会话

### 8.1 复习计划

| 方法 | 路径 | 成功 |
| --- | --- | --- |
| POST | /api/v1/me/learning-events/:event_id/review-decision | 200 |
| GET | /api/v1/me/reviews/due | 200 |
| GET | /api/v1/me/review-plans | 200 |
| GET | /api/v1/me/review-plans/:plan_id | 200 |
| POST | /api/v1/me/review-plans/:plan_id/pause | 200 |
| POST | /api/v1/me/review-plans/:plan_id/resume | 200 |
| POST | /api/v1/me/review-plans/:plan_id/snooze | 200 |
| DELETE | /api/v1/me/review-plans/:plan_id | 204 |

记录学生决定：

~~~json
{
  "decision": "needs_review",
  "event_version": 3
}
~~~

decision 取 needs_review 或 mastered。复习计划列表支持 status、limit、offset；到期列表额外返回 poll_interval_seconds。计划字段包括 knowledge_point_id、stage、status、next_review_at、snoozed_until、last_reviewed_at、来源事件编号和 version。

暂停、恢复、延后和删除都要求：

~~~json
{
  "expected_version": 1
}
~~~

延后固定由服务端从当前时间推迟 24 小时；客户端传入的 until 仅作兼容字段，不决定排期。

### 8.2 复习会话

| 方法 | 路径 | 成功 |
| --- | --- | --- |
| POST | /api/v1/me/review-plans/:plan_id/sessions | 202 |
| GET | /api/v1/me/review-plans/:plan_id/sessions | 200 |
| GET | /api/v1/me/review-sessions/:session_id | 200 |
| POST | /api/v1/me/review-sessions/:session_id/self-assessment | 200 |
| POST | /api/v1/me/review-sessions/:session_id/cancel | 200 |
| POST | /api/v1/me/review-items/:item_id/answer | 202 |
| POST | /api/v1/agent-runs/:request_id/review-retries | 202 |

开始复习：

~~~json
{
  "request_id": "<generate_request_id>",
  "allow_early": false
}
~~~

它只创建会话、题目占位和出题运行，题目通过统一 SSE 入口生成。提交答案：

~~~json
{
  "request_id": "<evaluate_request_id>",
  "answer": "我的答案"
}
~~~

自评：

~~~json
{
  "self_assessment": "mastered"
}
~~~

自评值为 mastered 或 needs_review。复习会话响应会返回 status、result、result_source、items、active_run、next_action、next_request_id 等字段。常见 next_action：

| 值 | 含义 |
| --- | --- |
| stream | 使用 next_request_id 连接统一 SSE |
| answer | 当前题已生成，提交答案 |
| stream_next_question | 当前题评价后需要生成下一题 |
| self_assessment | 需要学生自评 |
| retry | 当前运行失败，可调用复习重试 |
| completed | 整场复习已结束 |

公开的复习题目只包含题面、自己的答案、公开反馈、结论和自评；参考答案、评分规则、模型内部理由不会通过这些接口返回。

## 9. 前端串联顺序

### 9.1 主线 AI

1. 登录，保存 access_token。
2. POST /api/v1/conversations 创建会话。
3. POST /api/v1/conversations/:id/messages 得到 run.request_id。
4. POST /api/v1/agent-runs/:request_id/stream 读取 SSE，累积 delta。
5. 收到 completed 后刷新消息；收到 error 后显示重试按钮。
6. 页面刷新时可用 GET /api/v1/agent-runs/:request_id 恢复状态。

### 9.2 旁路 AI

1. 选择已完成的助手消息，创建/取得 side thread。
2. 创建 interaction，得到新的 request_id。
3. 复用统一 SSE。
4. 失败时调用 POST /api/v1/agent-runs/:request_id/side-retries，不要重复创建新的旁路线程。

### 9.3 复习

1. 查 GET /api/v1/me/reviews/due。
2. 开始一个复习 session。
3. 按响应中的 next_action 在连接 SSE、提交答案、自评、显式重试、结束之间推进。
4. 主动取消时调用 cancel，页面关闭前不要假设数据库已经自动结算。

## 10. 主线尚未合并的 G8 认证接口

以下接口存在于独立工作树 D:\computer\project\.claude\worktrees\g8-task1-auth-sessions，不属于当前主检出已上线接口。合并前不要让前端依赖它们：

| 方法 | 路径 | 认证 | 说明 |
| --- | --- | --- | --- |
| POST | /api/v1/auth/refresh | 无 Bearer；依赖刷新 Cookie 和 CSRF | 刷新访问令牌并轮换会话令牌 |
| POST | /api/v1/auth/logout | Bearer | 退出当前设备/当前会话 |
| POST | /api/v1/auth/logout-all | Bearer | 撤销该用户所有会话 |
| POST | /api/v1/me/password | Bearer | 校验旧密码后修改密码并撤销旧会话 |

该工作树还把访问令牌绑定到数据库会话，并在登录/刷新时写入 HttpOnly 刷新 Cookie 与 CSRF Cookie。主检出当前仍是旧的 Bearer 认证路径；两套行为不能混写为同一份已上线契约。

## 11. 相关详细文档

- AI 会话、主线 SSE、旁路：ai_conversations.md
- 作业提交、附件、评分：submission_and_grading.md
- 数据库表和迁移复盘：Starway_数据库表结构复盘.md
- 复习设计：G7.1_复习子Agent_设计冻结与面试知识.md
- G8 认证会话执行卡片：G8_执行卡片06_任务5_认证HTTP与Cookie切换.md
