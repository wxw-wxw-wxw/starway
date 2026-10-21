# Go ↔ Python Agent Runtime：当前契约 1.5

更新：2026-10-16。这是实现摘要，不另建第三份 schema；正式校验源为 [Go contract.go](../../starway-backend/internal/agentruntime/contract.go) 与 [Python agent_runtime.py](../../starway-agent/contracts/agent_runtime.py)。公开业务接口见 [AI 会话文档](../../starway-backend/docs/ai_conversations.md)。

## 传输与版本

- Go 调用 Python `POST /internal/v1/agent-runs/stream`，携带 `X-Starway-Internal-Token`。密钥只在服务配置中管理，不放入业务正文或客户端。
- 内部流为逐行 JSON（NDJSON）；Go 进行请求范围完整序列校验后，转换为公开 SSE。两者不能混称为同一种传输。
- 两端唯一协议版本均为 `1.5`，请求版本严格匹配；1.4 或未知版本拒绝。legacy 指旧执行路径，不表示允许旧协议。
- `GET /internal/v1/health` 包含核心状态及可选 `dual_path.status` / `assembly_version` / `checked_at`。可选元数据非法只关闭新能力，不把 legacy 健康一并判失败。

## 请求增量

既有 run_id、request_id、用户/会话/消息身份、deadline 与授权图片等字段仍由正式 schema 校验；下表不是一个可独立提交的完整请求。

| 字段 | 口径 |
|---|---|
| execution_selection | 缺省 legacy；dual_path 只用于 main，Go 按已持久化事实固定，不能由公开客户端任意指定 |
| answer_mode | 缺省 auto；auto / concise / deep，不能与预算策略 main/side 混用 |
| continuation_context | 通用补问继续的受控来源，含来源运行/消息、本次澄清文本和必要引用；不等于图片专用 clarification_context |

legacy/side/review 的兼容编码不新增缺省字段；不能因为内部可用默认值就给旧线上载荷硬塞字段。Go 的窗口核对只是 best-effort，Python 必需引用装配是权威拒绝边界；不得扩轮数/截断/忽略来源求成功。

## 事件、主结果与组合

- 既有 started/progress/notice/vision_analysis/终态事件沿用正式枚举；新增 step 表示轻量步骤。序号必须符合完整请求的序列规则，不能重放、乱序或在终态后追加。
- dual_path 正式主结果使用独立 `main_result` 输出联合，不复用 review 的输出联合。它只在完成终态出现；未核查候选与 UpgradeResult 不具发布资格。
- dual_path 主线不发解题正文 delta；legacy/side/review 保持各自增量契约。非充分图片结论可以无主结果完成，完整序列层对此限定，不能把它当答案放行。
- 拒绝混合结果、重复释放、终态后事件、legacy 请求中的 main_result 等非法序列；单帧结构合法不等于整次请求合法。

| 结果 | 路径 / 强度 / 身份 |
|---|---|
| answer + simple_workflow | structure 或 deterministic；不能 deep、不能声称升级、不带候选身份 |
| answer + agent | semantic；有完整 candidate_generation 与 candidate_id；只允许当前候选 |
| clarification | 不带答案核查强度、候选身份；问题正文与唯一非空缺项来自冻结释放事实 |

`run_id` 必须等于请求运行；answer_mode 必须等于启动选择；source_run_id 只镜像已保存关系，不得新指定、换源或清空。答案终止原因是 `answer_released`，补问是 `clarification_released`。

计量字段包括 solver_turns_started、model_requests_started、tool_calls_started、verification_turns_started、revision_count、charged_tokens、usage_estimated；有事实才写，未知不伪造为零。版本包括 config/prompt/schema/protocol，不得存正文。实时候选身份和 missing_information 未单独持久化，不能从历史反向编造。

## 字节、错误与提交

- 主结果终帧上限为真实编码后的 512 KiB，而不是原始正文字符数；两端按正式编码器处理，Go 避免重复 HTML 转义造成字节膨胀。
- Go 完成事务前预编码公开终帧，事务提交成功后再交付成功事件。started 后技术失败走 error，不伪装为 clarification 或已核查答案。
- 确定回滚可走失败收口；提交结果未知不重跑模型、不写第二个终态、不发 completed；最终事实以数据库查询为准。
- HTTP/SSE 写入与 flush 均需成功才标记终帧已交付；不支持可观察、有界写出的 writer 受控拒绝。断连、短写、写期限失败后不追加帧。

## 兼容与验证入口

同源黄金向量由正式双向编码/解码消费：[向量](../../starway-backend/internal/agentruntime/testdata/cross_language_vectors.json)、[Go 黄金测试](../../starway-backend/internal/agentruntime/cross_language_test.go)。任务 17 还通过真实路由、认证、PG/Redis/MinIO 与 Python 正式 Runtime 验证代表性业务链，模型请求边界为本机脚本服务。

配置、测试前置条件和准确的未验证项见 [运行与维护](../../starway-backend/docs/Agent双路径重构_运行与维护.md) / [工程完成报告](../../starway-backend/docs/Agent双路径重构_工程完成报告.md)。版本一致与工程通过不代表已开启或真实效果已验收。
