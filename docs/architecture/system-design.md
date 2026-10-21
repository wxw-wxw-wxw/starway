# Starway 系统职责与双路径现状

更新：2026-10-18。下述双路径不变量以已提交工程实现为基线，新路径默认关闭。前端 A–G 已交付，本机 Docker 已完成独立数据库启动、图片上传/预览、一次真实文本问答及保留数据重启；不代表双路径真实效果或公网生产部署已验收。日常入口与验证边界见 [项目首页](../../README.md) 和 [部署报告](../../deploy/VERIFICATION_REPORT.md)。

## 服务与权威边界

| 组件 | 职责 | 不负责什么 |
|---|---|---|
| Vue 前端 / 本机 Nginx | 页面状态、认证恢复、草稿与未确认意图、受控 SSE 展示；Nginx 同源反代 | 不持有模型密钥，不用本地状态替代权威完成事实 |
| Go HTTP / 服务 / 仓储 | 认证、所有权、幂等准入、运行状态、事务、消息与主结果、步骤落库、公开 SSE | 不信任模型自报通过，不把断流当数据库回滚 |
| Python Runtime | 授权只读上下文、分角色模型调用、工具、单运行预算、候选/核查/修正、可信释放 | 不写业务 PG，不代替 Go 做公开授权 |
| PostgreSQL | 权威业务与状态事实；行锁/CAS/约束保证竞争与终态一致 | 不依赖 Redis 保存唯一事实 |
| Redis | 缓存、共享限流、租约等可重建状态 | 不代替 PG 所有权和完成事务 |
| 私有对象存储 | 原图/附件字节；Go 授权后签发短期访问 | 对象键或签名不作为公开回答、日志内容 |

Python 使用独立只读 PG/Redis 凭据；Go 使用与职责对应的写权限。测试写库和 Python 只读连接必须指向明确的测试库，不能拿业务写账号代替只读边界。

## 主线数据流

```text
公开提问 / 通用补问继续 / 主动重试
  → Go：归属、幂等、图片核验、准入与 pending 事务
  → stream：读取持久化选择并冻结，Start 后不再读取当前开关
  → 内部契约 1.5 → Python 请求工厂（同一预算、请求范围收口）
      ├─ 有图先初读；非充分结论提前停止
      ├─ auto / concise → classifier → 补问 / simple / agent
      └─ deep → agent（零 classifier 请求）
  → simple：受控生成与数学核查；必要时将原预算/执行器交接 agent
  → agent：逐轮重新装配 solver → 候选 → independent checker
  → 最多两次合法修正（最多三次核查）；旧候选不得发布
  → 真实领域签发释放 → 桥接核身份与终态 → Go 完成事务
  → 仅完成事务成功后发布正式 completed.main_result
```

legacy、side、review 保留各自路径，不随新能力开关被隐式改写。`answer_mode` 是回答偏好，不是预算策略维度，也不等于保证模型质量。

## 预算与发布不变量

- 一个请求只有一个 RunBudget；模型实际开始前 confirm，开始后结算一次；未开始预留只释放。工具内模型复用组合预留，不再算第二次请求/费用。
- 默认上限为 solver 12 轮、模型物理请求 18 次、工具 20 次、verification 3 轮、120000 tokens；下一次核查的保护量包含在总额内，不是额外额度。所有重试/格式修复也占同一余额。
- 预算按代码既有真实/保守结算规则记录；无 usage 不等于零消耗。`charged_tokens` 是工程台账，不是供应商账单或人民币价格。
- 预算仅承诺同一事件循环内一致性，不宣称可跨线程共享。模型客户端角色版本隔离，共享原预算与执行器。
- 候选独立重物化、规范正文指纹和代次身份逐层核验；“同类型、同 run_id”不能冒充已签发释放。成功消费与终止失败撤销和弱引用回收各有职责。
- 取消/总期限/失败均有请求范围归属，迟到任务只能回收，不安排新行动。收口有界；未退出任务继续在册，不能清空登记宣称清理完成。
- 发布前最后一次等待之后复核原预算和真实执行器。完成事务采用终态 CAS；冲突尊重真实赢家，提交未知不再追加 Fail/Cancel。

## 健康与启用

Go 的开关、规范 UUID 名单、Python `dual_path` 就绪快照和装配版本必须同时通过；默认关闭。快照新鲜度按 Go 的 ObservedAt 单调时间计算，默认配置为 65 秒；旧探测不能覆盖更新代次。远端 checked_at 允许最多领先 1 秒，以容纳跨实现时钟偏差，**不延长新鲜度 TTL**。

Python 分角色模型能力记录按型号×模式冻结，环境仅提供候选配置，不授予“能力已证实”身份。当前 thinking 输出约束语义未知则拒绝启用；不为测试求绿修改默认思考模式。

## 代码导航

- Go：[准入](../../starway-backend/internal/service/dual_path_admission.go)、[主结果映射](../../starway-backend/internal/service/main_run_result.go)、[流服务](../../starway-backend/internal/service/agent_run_stream_service.go)、[完成事务](../../starway-backend/internal/repository/dual_path_run_repository.go)。
- Python：[请求工厂](../../starway-agent/agent/dual_path/runtime_factory.py)、[循环](../../starway-agent/agent/dual_path/agent_loop.py)、[核查](../../starway-agent/agent/dual_path/checker.py)、[修正控制器](../../starway-agent/agent/dual_path/revision_controller.py)、[预算](../../starway-agent/agent/dual_path/budget.py)、[桥接](../../starway-agent/services/dual_path_runtime_bridge.py)。
- [协议](../api/agent-contract.md)、[运行与维护](../../starway-backend/docs/Agent双路径重构_运行与维护.md)、[完成报告及限制](../../starway-backend/docs/Agent双路径重构_工程完成报告.md)。
