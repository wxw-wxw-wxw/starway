# 目录整理记录与维护边界

日期：2026-10-18。只做可确认归属的整理，没有删除业务数据、Git 历史、历史报告或日志。

## 本次实际整理

| 原位置（项目根目录相对路径） | 处理 | 可恢复位置 |
| --- | --- | --- |
| `.tmp_starway_image_integration_20261002/` | 旧整合现场 10 个文件、254,195 字节，整目录归档 | `.claude/local-archive/cleanup-20261018/root/.tmp_starway_image_integration_20261002/` |
| `starway-agent/starway-agent.rar` | 未跟踪旧源码压缩包，54,372,127 字节，归档而非删除 | `.claude/local-archive/cleanup-20261018/starway-agent/starway-agent.rar` |
| `.tmp_starway_roadmap_read_20260906/` | 确认空目录后非递归删除 | 需要时重新建空目录即可 |
| `.partition-tools/Contig/` 及空父目录 | 确认均无文件后逐个非递归删除 | 需要时重新建空目录即可 |

移动前后全部 **11 个文件 SHA-256 一致**；清单在本机 `D:/computer/project/.claude/local-archive/cleanup-20261018/manifest.json`，保存每个文件原位置、归档位置、长度和哈希。总计约 52.1 MiB 从工作目录移入本地归档，**不是释放磁盘空间**。

原地历史文档曾引用这个 RAR 的旧位置；历史证据不改写，以本记录的归档映射为准。归档与 `.claude` 中的工作树都不属于交付源码，不加入版本控制或镜像。

## 如何恢复

先确认目标原位置不存在且没有同名新文件，再用 PowerShell `Move-Item -LiteralPath <上表完整归档路径> -Destination <原完整路径>` 恢复。若已存在目标，先核对归属，不覆盖；哈希应与清单一致。没有删除归档内容，恢复不依赖 Git 回滚。

## 明确保留

- 所有 Git 主检出、子模块、已存在的工作树及其未提交改动，不归档、不 reset、不解锁或移除。
- `deploy/.local/`、原生 `.env`、数据库与 MinIO 卷、Redis 内容、账号和课程，全部不动。
- 历史验收日志、执行卡、复盘和学习笔记保留；部分未跟踪文档仍待用户决定是否提交，未擅自删除。
- Python `data/` 教材、`db/` Chroma 数据、虚拟环境，前端 `node_modules`/`dist`，不按“垃圾目录”删除。部分教材/数据库文件是已跟踪资产。
- 现有运行服务不重启、不停止，未重复付费模型验收。

## 防止再次混入

根 `.gitignore` 增加本机 `.claude/`；Python 子模块补忽略虚拟环境、类型/测试缓存、运行日志和真实 `.env.*`，保留公开模板例外。这不会移除已跟踪文件，也不会擦除已有日志。

当前入口见 [项目 README](../README.md) 与 [文档索引](README.md)。不要把“清理项目”扩大为删除本地证据、教学资料或数据库；后续若需真正释放空间，应先另列精确目录、归属与恢复方案。
