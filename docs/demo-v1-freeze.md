# demo-v1 冻结与干净发布

日期：2026-10-21。目标是冻结当前可演示源码，开始简历复盘；不继续扩展功能，不调用付费模型。

## 发布方式与安全边界

本机原根仓库及 Python 仓库均保留完整历史、工作树和本地数据；另导出两个全新 Git 历史的发布仓库。不要从原仓库推送 `--all` / `--mirror` 或旧标签。

- 主仓库：`https://github.com/wxw-wxw-wxw/starway.git`
- Python 子模块：`https://github.com/wxw-wxw-wxw/starway-agent.git`
- 两者使用 `main` 分支及 `demo-v1` 标签；主仓库的 `.gitmodules` 指向上述 Python URL，gitlink 固定本次 Python 发布提交。准确 SHA 用 `git rev-parse demo-v1^{commit}` 查询，另由本机冻结结果登记。
- 导出路径：本机 `D:/computer/project/.claude/releases/demo-v1/starway`；子模块位于其中 `starway-agent/`。原 `D:/computer/project` 的索引和 HEAD 不因此改变。

历史发现疑似硬编码 API 密钥、曾跟踪的测试环境文件及大 ZIP。它们不进入新历史；建议作废历史疑似密钥，不把“重新发布”当作密钥轮换。旧 `project.zip` 当前磁盘上已不存在，只剩原 Git 历史对象；不直接删除 `.git/objects`，不改写原历史。

排除真实环境配置、日志、`.claude/`、`.codex/`、临时审查目录、虚拟环境、node_modules/dist、教材原文、Chroma 库、个人笔记及 ZIP/RAR。仅复制存在的源码及技术文档，复制逐文件核对 SHA-256；原本已删除的文件不复活。

安全检查是有界规则扫描和候选人工分类，不是“绝无密钥”的证明。扫描覆盖文本 blob，二进制和超出扫描上限的文件另列；测试中刻意使用的合成密钥/凭据 URL 与模板占位符不等于真实密钥。发布包不含数据库或测试账号，也不代替数据备份。

## 冻结检查

完整命令、退出码、失败尝试与最终结果保存在本机 `.claude/demo-freeze-20261021/`，不把本机日志当作部署依赖。

- 前端：typecheck / test:unit -- --run / build / format:check，通过；49 文件、790 用例。构建仍有大 chunk 提示，不声称完成首屏性能优化。
- Python：最终全量 3340 passed、11 skipped、3 warnings，退出码 0。使用合成 JWT、内存 SQLite、不可达 Redis 和禁用 dotenv 的环境；可选真实 PostgreSQL/Redis 的 Skip 不记作通过。
- Go：`go test -json -count=1 ./...`、`go vet ./...`、`go build ./...` 最终退出码均为 0。真实仓储测试只使用已验证的 `starway_test`；未配置的跨服务依赖可选测试如实 Skip，不对 Docker 业务库写入。仓储包本轮用时 568.99 秒。
- 部署工具：离线 57 项通过；不等于本轮执行 Docker 重建或容器持久化验收。
- 依赖：Python 28 直接固定版本一致、pip check 通过；前端锁文件与 manifest 一致；Go module verify 通过。详见 [配置依赖核对](configuration-and-dependencies.md)。

本轮修正旧数学测试替身和纯数学导入约束；将两个实际诊断控制台 sink 移到 stderr，避免污染 NDJSON stdout，并增加实际子进程回归；课程全局列表测试采用单连接私有临时表，不再假定共享测试库为空，不删除历史合成课程。其他现存业务修补按当前工作树纳入快照。

## 未验证与后续

教材 RAG 此版不做，未来按教材知识档案系统单独规划。Windows TSAN race 仍未验证；本轮不补真实模型质量、付费重放、跨设备/多标签竞争、负载、灾备、公网 TLS 或供应链漏洞扫描。未重启、重建或更新现有展示服务：源码冻结不等于当前运行镜像逐字节一致。

## 推送顺序（用户确认后执行）

在**新发布目录**运行，先 Python 后主仓库，不强推：

```powershell
cd D:/computer/project/.claude/releases/demo-v1/starway/starway-agent
git push -u origin main
git push origin demo-v1
cd ..
git push -u origin main
git push origin demo-v1
```

若远端不是空仓库而拒绝推送，停下核对，不用 `--force` 覆盖。认证请用 Git Credential Manager / 浏览器，不把 PAT 写入 URL 或命令。推送两仓成功后，新机器才可 `git clone --recurse-submodules https://github.com/wxw-wxw-wxw/starway.git`。
