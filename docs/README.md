# 文档导航

更新：2026-10-20。优先从当前说明进入，历史执行卡用于复盘，不代表当前运行配置。

## 启动、配置与维护

- [demo-v1 冻结、安全发布与验证边界](demo-v1-freeze.md)
- [项目首页与日常命令](../README.md)
- [Docker 初始化、启动、停机与故障处理](../deploy/README.md)
- [Docker 实跑证据与未验证项](../deploy/VERIFICATION_REPORT.md)
- [Runtime 回答出口诊断与日志查询](../deploy/README.md#runtime-回答出口诊断与日志查询)
- [环境模板与依赖核对](configuration-and-dependencies.md)
- [目录清理、保留项与恢复方式](directory-maintenance.md)
- [Go 原生开发](../starway-backend/README.md)、[Python Runtime](../starway-agent/README.md)、[前端开发](../starway-web/README.md)

## 当前实现与契约

- [系统职责与数据流](architecture/system-design.md)
- [Go ↔ Python 内部协议 1.5](api/agent-contract.md)
- [双路径运行与维护](../starway-backend/docs/Agent双路径重构_运行与维护.md)
- [双路径工程完成报告](../starway-backend/docs/Agent双路径重构_工程完成报告.md)
- [AI 会话公开 API](../starway-backend/docs/ai_conversations.md)
- [提交、附件与评分](../starway-backend/docs/submission_and_grading.md)
- [数据库结构入口（旧 v1 路径）](database/schema-v1.md)：不是当前完整 schema，现状以 `starway-backend/migrations/` 的有序迁移为准。
- [物理建模契约](physics_modeling_contract.md)
- [后续工程路线](roadmap.md)
- [AI 收口顺序与读图诊断日志](ai-reliability-follow-up.md)
- [记忆上下文透传修补执行卡](memory-context-repair-card.md)：先修漏传与出站一致性，不调整阈值。
- [回答出口诊断与 Runtime 日志持久化执行卡](answer-outlet-observability-card.md)：区分真实出口与提交事实，不改解题策略、不做付费复放。
- [双路径模型失败诊断漏口补修执行卡](dual-path-failure-diagnostics-repair-card.md)：补固定错误码、失败阶段和安全尝试摘要；业务根因仍待证据。
- [数学工具契约统一与四项数学缺口修补执行卡](math-tool-input-contract-repair-card.md)：补共享说明、绝对值/原函数适用范围、精确小数及除零守卫，含正反验收标准；输出截断另行处理。
- [符号幂输出闭合修补执行卡](symbolic-power-internal-result-repair-card.md)：方案二已实施；内部数学对象贯通计算与核查，外部幂语法保持受限，离线验收记录见卡片末尾。
- [数学工具修补本机部署](math-tool-deployment.md)：已提交数学链路并仅更新 Runtime，含源码隔离、健康核对及无模型调用的本地断言记录。
- [高中数学表达式兼容性检查](high-school-math-compatibility-report.md)：保留 163 项修补前基线，并追加 162 项最终离线矩阵结果；明确区分已修复项与仍未覆盖的数学边界。

## 历史与复盘

`starway-backend/docs/` 中的 G0–G8、图片输入、Agent 重构、前端 A–G 执行卡、审查报告和学习笔记保留原路径，未批量移动或删除，避免旧链接失效。它们可能记录旧 HEAD、端口、测试账号与尚未完成的计划，使用时先核对日期和当前代码。

本机 `.claude/` 保存验收日志、浏览器装置、旧工作树与可恢复归档，不是应用启动依赖，也不打包入镜像或提交。旧 Word 交接/规划文档仅作历史材料，当前维护入口是本索引及 Markdown 文档。
