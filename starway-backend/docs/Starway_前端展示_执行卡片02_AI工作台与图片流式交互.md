# Starway 前端展示 · 批次 B：AI 工作台与图片流式交互

日期：2026-10-16。供 DeepSeek 直接实施。批次 A 已验收并提交，根仓库基线 `fe2b5fba123622d81578802e895e7d4c59d77740`。

## 1. 目标、范围与交付方式

在现有 `D:/computer/project/starway-web` 上完成一个桌面 AI 工作台：真实会话列表/创建/历史，文字与图片提问，回答偏好，轻量步骤与正式结果，通用补问及图片澄清，主动重试、停止接收和断流后的权威状态核对。优先能用、能展示，不做新一轮架构工程。

- 学生和教师显示“AI 工作台”入口；管理员沿用现有说明页，不伪装获得 AI 权限。后台仍是授权裁决者。
- 沿用 Vue 3、TypeScript、Vite、Element Plus、Vue Router、Vitest、npm 和唯一 package-lock.json。复用 A 的认证、导航、错误态和样式。
- 普通问题自主解决，开发期跑定向测试，集中修补；交最终报告后停下，不逐组件、函数签名或导包等人工审批。
- 本卡不授权提交、推送、开启双路径开关、付费模型请求、修改真实环境配置或数据库权限。**不做课程作业 C、旁路、复习、Pin/记忆管理、模型设置、云部署。**
- 不清理已有合成账号、历史日志或临时 worktree，不在测试中批量创建账号。环境缺失如实列账，不用假接口替代正式产品。

## 2. 现场与允许修改范围

先读 `D:/computer/project/Starway_开发协作与学习规则.md`，核对当前 HEAD、工作区和前端基线。主目录有其他用户修改、未跟踪 docs、`.claude/` 证据以及 Python 日志，全部保留；不要称整个仓库洁净。

**工程修改仅限 `D:/computer/project/starway-web/**`。** 可新增 API 契约/客户端、流解析、工作台状态、页面/组件/渲染器及对应测试；可最小修改 A 的认证边界、路由、导航、样式、README、package.json/lock。不要为文件数量凑实现，不要求先批准每个文件名。

建议拆分职责而非照抄固定目录：

- API：会话/运行/图片的类型、严格边界解析和受认证请求。
- 流：增量 SSE 解码与受控事件归约，不把两者混在大页面里。
- 工作台：当前会话、请求意图、运行、来源及附件状态和资源关闭。
- 视图：工作台、消息、输入框、步骤面板、图片列表、结果 Markdown/公式。

不改 Go/Python/迁移/真实 `.env`；发现后端缺陷先报告具体接口与证据，不能扩大范围自行修改。如果执行环境要求工作树隔离，可在工具管理的工作树实现，但最终必须交付到上述路径，先确认无用户新改动，按明确文件同步、验证一致，不覆盖/重建目录。不要在另一棵树提交或把那个 HEAD 冒充主目录 HEAD。

过程证据放 `D:/computer/project/.claude/frontend-batch-b/`，唯一文件名，不覆盖历史。只保留一份当前有效简报。禁止存真实密码、Bearer、Cookie、签名预览 URL、图片 Base64、完整请求正文或完整敏感响应。

## 3. 最小只读依据

读完成目标需要的部分，不重读 Agent 重构全部历史：

1. `starway-web/src/auth/sessionStore.ts`、`src/api/http.ts`、`src/router/index.ts`、现有测试 helper。
2. `starway-backend/docs/ai_conversations.md` 第六、十一、十八、十九节（旧阶段示例不能覆盖最新契约）。
3. `starway-backend/internal/router/router.go` 对应路由；`internal/handler/conversation.go` 请求/响应、`agent_run_stream.go` SSE 写出。
4. `internal/service/agent_run_stream_service.go` 的 `AgentRunSSEPayload`、`AgentRunMainResultPayload`、`AgentRunSSEStepPayload`；`internal/model/dual_path_run.go` 枚举。
5. `internal/handler/ai_image.go`、`image_clarification.go` 对应接口；必要时核对 service 边界，不扫描整个后端。

实际代码优先：例如图片 DELETE 首次真实返回 **202**、重放 **200**，旧文档表格的“200/200”不准确；不要为此改后端或把合法 202 误判失败。

## 4. 页面与正常用户路径

新增受保护 `/app/ai`（可用查询参数或子路由定位会话，选择一种即可）。桌面左侧会话列表、右侧对话，输入区底部固定；窄桌面可折叠列表，不做完整移动端体系。

- 列表：分页/加载更多、空态、新建、选中态、明确删除确认；删除带最新 `expected_version`。版本冲突先刷新，不自动用新版版本号再删；有活跃运行时尊重拒绝。
- 新建：题目可选，学科选择数学/物理（`math/physics`），学段小学/初中/高中（`primary/middle/high`）。这些是真实枚举，不添加“大学”假选项。历史缺少学科/学段时给明确不可执行提示，不偷偷改成默认值。
- 历史：按服务端 sequence_number 排序、按消息 ID 去重；分页语义读真实 SQL/测试确认，不把首次第一页当作必然最新。必要时取最新页/定位最新运行，不能“新问题已创建却被旧第一页覆盖”。历史刷新合并，不重复插入用户或助手消息。
- 输入：Enter 发送、Shift+Enter 换行，中文输入法 composition 期间 Enter 不发送。发送前验证、pending 防双击，成功登记前不要清掉草稿。
- 回答偏好：默认 auto；concise/deep 是篇幅/解题偏好，不承诺必走某条路径。新能力不可用时明确显示拒绝，不自动改成 auto 重发。不能以 auto 标签暗示 legacy 也做过独立核查。
- 消息：用户正文、图片缩略图；助手分别显示正式答案、待补充问题、图片需重传、失败、结果待确认。步骤面板可折叠，叫“运行步骤”而不是“完整思维链”。
- 事实小面板：仅显示已知模式/路径/核查强度/升级事实/用量与修正次数。未知显示“未提供”，已知 0、false 原样保留。semantic 不是“保证正确”。不伪造历史没有持久化的候选身份、缺项或步骤。

## 5. 真实 API 与身份不变量

以下全为 Go 同源 `/api/v1`，带当前内存访问令牌；浏览器不请求 Python、Redis、PG、MinIO 管理接口或模型 API。

| 操作 | 接口 / 正文 | 成功与关键口径 |
|---|---|---|
| 新建/列表 | POST `/conversations`；GET `/conversations?limit=&offset=` | 201 / 200；列表为 items/limit/offset/total/has_more |
| 详情/删除 | GET、DELETE `/conversations/:conversation_id`；删除 `{expected_version}` | 200；版本冲突不静默重删 |
| 提问/通用继续 | POST `/conversations/:conversation_id/messages` | 202；返回 user_message / assistant_message / run，可能还有 images/image_clarification |
| 历史 | GET `/conversations/:conversation_id/messages?limit=&offset=` | 200；消息可含 images、vision_analysis，助手可含 run |
| 运行核对 | GET `/agent-runs/:request_id` | 200；返回完整 turn，非内部 UUID 路由 |
| 启动输出 | POST `/agent-runs/:request_id/stream`，Accept: text/event-stream | 200 流或开始前 JSON 错误；不能用 EventSource GET |
| 主动重试 | POST `/agent-runs/:parent_request_id/retries`，**只发 `{request_id: 新UUID}`** | 202；仅失败/取消父运行，不重指定正文/模式/来源/图片 |
| 上传 | POST `/ai-images`，FormData **恰好 request_id + file** | 首次 201 / 重放 200，`{image,replayed}` |
| 预览 | GET `/ai-images/:image_id/preview` | 200 `{url,expires_in_seconds}`，仅短期展示 |
| 撤销未引用上传 | DELETE `/ai-images/:image_id`，不造版本正文 | 首次 202 / 重放 200；被引用拒绝，不代表对象已物理删除 |
| 回答图片澄清 | POST `/image-clarifications/:clarification_id/answers`，`{request_id,content}` | 201/200，返回 clarification / continuation / replayed |

普通提问示例：`{request_id, content, answer_mode:'auto', image_ids?:[...]}`。通用补问另加 `source_run_id`，它是来源的 **run.id / 历史 run.run_id**，不是 request_id；正文只填本次澄清回答，原题由服务端重建。

每个动作在第一次发送前生成并冻结独立 UUID、正文、模式、来源、有序图组及会话 ID。request_id 与 run.id 分开存储/命名，不以都像 UUID 为由混用。一次结果不确定的动作保留原 request_id 和原事实，不生成新 ID 自动再次提交。

### 认证最小扩展

A 的 `httpRequest()` 会读完 JSON，不能原样拿来读无限 SSE，也不支持直接 JSON.stringify(FormData)。允许最小扩展认证请求边界，支持 JSON 写操作、FormData 及返回流式 Response；**不把 accessToken 公开给组件，不在页面另造第二套 refresh/缓存令牌**。

- GET 继续沿用最多一次单飞刷新；Mutation 与 stream POST 不自动刷新后重发。已知 401 可协调恢复认证，但再次提交必须用户明确动作，且先核对上次运行/保留幂等事实。
- 刷新、登录、退出保留 A 的 Cookie 串行边界与代次守卫；新请求不允许任意 headers 覆盖程序生成的 Authorization。
- 为工作台提供简单、公开且只读/受控的认证代次归属机制（如请求作用域及 isCurrent/取消信号），不读 store 私有字段。以认证代次 + 页面/会话代次 + request_id 隔离**所有**异步结果，包括错误、图片上传/预览、核对、列表和 finally 的 pending 标记，不只隔离 SSE 正文。
- 登录切换/退出、页面卸载或会话切换：立即作废旧 UI 归属并取消自己的读取；迟到响应只回收，不覆盖新页面、不清新账号状态、不触发旧导航。A 的 187 条测试保留；修正确认错误预期可说明，不能删除承重断言求绿。

## 6. SSE、正式发布与有界读取

### 网络与解析

- 使用带认证 POST fetch + ReadableStream。接收响应后先判 HTTP 状态及 Content-Type；401/429/503 的 JSON 不是 SSE 成功，200 HTML 也不算。
- 普通 JSON/上传有明确超时；SSE 单独设置响应头/无字节进展/总读取上限，不复用 A 的整个交换 10 秒。默认可采用头 15s、无字节 60s、总计 15min，作为可测前端常量；这只是前端等待策略，不声称修改了后端运行期限。定时器与监听器在正常/异常/取消全路径释放。
- 用 TextDecoder streaming 正确处理跨块 UTF-8（中文/emoji）；跨块保留行和帧边界，支持 LF/CRLF、空行分帧、多条 data 合并、注释心跳；不能 `chunk.split('\n\n')` 就直接 parse。
- 对未完成帧设字节上限（如 1MiB，必须容纳合法 512KiB 主结果载荷及帧开销）；超限受控停止并核对状态。Reader.read 失败、无终帧 EOF、尾部半帧、解析异常都不冒充完成；取消 reader 和释放锁自身失败不覆盖主故障。
- 允许的公开事件：started / progress / delta / notice / step / completed / error；`: heartbeat` 只更新存活，不是消息。校验运行/request 归属、必要字段和类型；非法帧、身份不符、未知业务事件受控停止并核对，不把任意字段渲染出来。
- 终帧至多一个；扫描已经收到的完整序列，不静默忽略重复终帧、终帧后业务事件或错误。发现矛盾显示协议异常并核对权威状态，不能重新触发生成。

### 显示语义

- `step` 为 `{run_id,request_id,step:{sequence,role,stage,action?,status,duration_ms?,code?,evidence_refs}}`。沿真实枚举给中文标签；校验正整数及递增序号/重复，允许跳号（轨迹不完整不等于答案必败）。步骤不能带出工具原文或当作答案。没有公开历史步骤查询接口，本批不虚构它。
- legacy 可收 delta，只显示为“生成中草稿”，不能标成独立核查通过。dual_path 不应收到正文 delta；以已持久化 answer_mode 非 null 等真实选择事实判断，不用 UI 当前下拉值猜本次路径。
- dual_path 正式正文只读 completed.main_result.body，校验 `result_kind/execution_path/check_strength/termination_reason` 合法组合，再进入对应答案/补问区域。没有 main_result 不能拿最后一个 step 拼答案。
- answer：simple_workflow 对应 structure/deterministic；agent 对应 semantic；不允许把 unknown 当 semantic。clarification：不附答案强度，显示完整 body 与已知 missing_information。
- `completed` 还可能是图片非充分结束：`vision_status=needs_clarification/needs_reupload`、next_action、prompt、clarification_id。前者显示图片澄清输入，后者要求重新上传；两者都不能显示“答案生成成功”。sufficient 不是单独正式答案。
- notice（如 trajectory_incomplete）可与合法答案并存，显示轨迹告警，不假造缺失步骤，也不把告警文字拼入答案。
- legacy completed 以累计草稿结合随后的权威消息核对收口；重载页面以历史为准。实时主结果和历史事实不完全相同，不伪造缺失的 missing_information/candidate_id。

## 7. 停止、未知结果与幂等恢复

必须区分“请求意图”“本地读取状态”“服务端运行状态”“正式结果类别”，不要用一个 isLoading/failed 布尔值代替。

| 边界 | UI 与网络动作 |
|---|---|
| 202 已登记 | 保存 turn 和原 request_id，再显式启动一次 stream；202 不代表已生成 |
| 创建/上传/继续回执丢失、run_outcome_unknown | 保留意图，提示“结果待确认”；运行用原 request_id GET 核对。不自动换号/重跑 |
| stream 断网、解析失败、超时、EOF 无终帧 | 停止本地读取，查询原运行及必要历史；pending/running 显示等待，不伪造 failed |
| 用户“停止接收” | 取消自己 fetch/reader，核对原运行；文案是“已停止接收，正在确认运行状态”，不是“已取消服务端运行” |
| completed / 权威 completed | 按真实结果与助手消息更新，无重复气泡；即使 SSE 曾报错，数据库完成事实也不能被覆盖成失败 |
| failed / cancelled | 显示真实错误与允许的主动重试；新重试动作才生成新 request_id |
| 确认暂不可用/404 | 说明当前未取得结果；单次 404 不证明原 POST 永远不会提交。不自动再次写入或清掉原意图 |
| 活跃冲突/幂等冲突 | 解释冲突，查询已知原请求/刷新历史；不换号循环试，不清掉用户草稿 |

首次故障可自动做一次只读核对，之后提供显式“重新查询”；如采用短轮询，固定次数、有界间隔、支持取消，结束仍未知就停。**禁止自动重连 stream POST**；已 running 的运行不能假设重新 POST 可续传。pending 是否需要开始由显式用户操作及服务端响应决定。

业务状态恢复只需本页内存 + 合法会话路由/历史，不新增 IndexedDB/离线发送队列；不把图片、正文、令牌写进浏览器持久化。刷新页面重建真实列表/历史和最近运行即可，不承诺跨浏览器故障完全恢复。

## 8. 图片与两种补问

- 最多三张、有序组；格式 JPEG/PNG/静态 WebP，默认每张不超过 10MiB。前端提示仅是预检，后端配置可更严，以服务端校验为准；拒绝 SVG/GIF/动画及伪造内容仍由后端裁决。
- 选图创建本地 ObjectURL，移除/切会话/卸载时 revoke；不把 Base64 放日志、存储或请求 JSON。上传 FormData 不手设 Content-Type，避免破坏 boundary。
- 每个上传独立 request_id；上传失败/结果未知保持文件与同一意图，可由用户明确重试原上传，不能不断换号制造对象。只把已确认可用、属于当前会话草稿的 image.id 发给提问。上传进行中不能把“缺几张图”的问题偷偷发出去。
- 新普通问题默认不继承上一条图片；通用补问继续时不带 image_ids 表示继承来源，选择新图表示整组替换，显示明确提示。需要替换时必须传非空有效新组；不把 [] 当作“清空来源图组”。重试请求绝不带 image_ids，连 null/[] 都不能带。
- 移除待提交图片先移除本地引用，不静默对任意图片 DELETE；如提供“删除已上传但未引用附件”，必须明确用户动作和本轮拥有 image.id，正确处理 image_in_use/202 延迟删除。未知上传不要猜 ID 删除，退出时不批量清对象。
- 历史按授权 preview 取得短期 URL，仅驻留组件内存、referrerpolicy=no-referrer，不写路由/日志/全局持久化；链接过期可有界重新签发，失败显示占位，不删除历史消息或无限循环。不要通过 Vite 任意代理陌生 URL，也不给预览 URL附加 Bearer。
- 图片澄清走 `/image-clarifications/:clarification_id/answers`，只提交本次回答与新意图编号，取 continuation 后启动其运行。通用补问走 messages + source_run_id，两种入口不混用。
- SSE 终帧丢失时可从 GET run.image_clarification 恢复图片澄清；通用补问来源从已知 run.id / 历史 run.run_id 恢复，必要时 GET run 验证。来源超窗等受控错误可提示重新发完整新问题，但不能自动去掉 source_run_id 静默重发。

## 9. Markdown 与公式安全

允许增加一套成熟 Markdown 解析器（建议 markdown-it）及 KaTeX，并选择一款兼容的公式插件；需要时可加一个维护中的清洗器。按实际官方文档核兼容并锁定依赖，不追“最新”、不用 CDN，不再引入第二组件库/编辑器/高亮大包。

- 明确关闭原始 HTML；模型和历史文本均是不可信输入。`v-html` 只能吃受控渲染器的结果，不能直接绑定 API 字符串。代码围栏转义，不执行代码。
- 链接仅允许明确的 http/https（站内链接如支持需同源限制）；拒绝 javascript/data/file 等，外链加 noopener/noreferrer。模型 Markdown 的外部图片禁自动加载，避免跟踪/泄露；用户图片仅走上述授权预览。
- KaTeX `trust:false`、有限 maxExpand/maxSize，坏公式回退可读文字，不导致整页崩溃。不要全局共享可变 macros 污染不同消息；不要把包含原公式的警告/错误对象写日志。代码块中的 `$` 不作公式处理。
- 最少支持常见段落、列表、代码、表格和行内/块公式，支持 `$...$`/`$$...$$`，尽量兼容常见 `\(...\)`/`\[...\]`；不支持的语法如实展示，不实现 LaTeX 引擎。

依据：[markdown-it 官方文档](https://markdown-it.github.io/markdown-it/)、[KaTeX 参数](https://katex.org/docs/options.html)（不信任输入及资源上限）、[SSE 帧格式](https://developer.mozilla.org/en-US/docs/Web/API/Server-sent_events/Using_server-sent_events)。版本/插件由实施时兼容验证决定，本卡未安装依赖。

## 10. 必需行为测试（集中实现，不按用例数凑报告）

沿用 Vitest、jsdom、Vue Test Utils、fetch 替身与 deferred 屏障。可用本地脚本流服务完成浏览器适配测试，但不能在生产包、路由参数或 VITE 开关里加入假登录/假 AI。受控假流与真实 Go/真实模型的证据分别记账。

| 组 | 必须承重的断言 |
|---|---|
| 认证回归 | 原 A 用例保留；新 JSON/FormData/stream 正确带身份，不绕过 epoch；401 写操作零自动重发 |
| 解析 | 按字节切分中文/emoji、CRLF 边界、多个帧/多 data、心跳、坏 JSON、超大/半帧 EOF、read 失败都有行为断言 |
| 身份与序列 | 错 run_id/request_id、非法类型、重复终帧/终帧后事件拒绝，步骤重复/逆序受控，不把 progress 当答案 |
| 发布 | 合法 legacy 草稿到完成；dual_path answer/clarification；无 main_result 的非充分视觉；不合法路径/强度不得发布 |
| 幂等与未知 | 双击只有一次创建；响应丢失保留原 ID/事实，只 GET 核对；unknown commit 后查询 completed 能恢复权威答案 |
| 重试 | 仅显式动作且父运行合法；正文恰为新 request_id；模式/来源/图片不可由 UI 偷改；重试响应未知不自动再建 |
| 跨会话/账号 | A 流/历史/核对/图片等等待时切 B，释放 A 后 B 状态、pending、列表、导航均不变；同账号重新登录也以代次隔离 |
| 停止与资源 | stop/unmount/退出期间吞取消、迟到响应不得发布；自己 reader/timer/监听/ObjectURL 收口，不影响别的请求 |
| 通用补问 | 传 run.id 而非 request_id；继承/整组替换；刷新后从历史可恢复入口；来源错误不自动转普通新问题 |
| 图片澄清 | 恰用 clarification_id 专用入口；回执丢失查询恢复；needs_reupload 无答案假成功 |
| 图片 | 3 张顺序、非法文件零请求、上传未完成不发送；预览失败/过期不循环；旧上传不混入新会话草稿 |
| UI 可用 | 中文输入法、Enter/Shift+Enter、加载/空/错误/禁用/恢复，历史去重与分页、已知 0/false/未知显示 |
| 渲染安全 | HTML/script/onerror、危险链接、模型远程图片、恶意公式/宏、代码块中的公式标记均有正负对照 |
| 隐私 | 合成金丝雀证明正文/图/签名/令牌/Cookie 不进 URL、存储、日志和错误展示；日志汇总也扫描 |

关键反证只做两类（不对每个按钮打补丁）：①摘掉旧流归属守卫，旧结果污染 B 的目标必须行为转红、合法 B 对照绿；②放宽正式结果发布守卫，step/非法主结果不得进入正式答案的目标必须行为转红、合法答案对照绿。构建失败/零命中不算红，按字节恢复后复绿。不要在用户的其他修改上打临时补丁。

## 11. 联调授权与最终验证

### 必须先过服务就绪检查

按 [本机服务启动与就绪检查](Starway_本机联调_服务启动与就绪检查.md) 从正确检出目录准备已有 PG/Redis/MinIO、按需启动 Python，再启动 Go 和前端，保留用户现有进程。真实浏览器正常走查前，必须运行其中的有界检查，要求 database、redis、object_storage 各自 available；完整 AI 链还要求 agent_runtime available 及原有装配条件。只测基础链可明确不启 Runtime，但不得称真实 AI 已验收。HTTP 200、Redis PONG、MinIO 控制台可开均不能单独替代后端依赖就绪。

**检查失败先处理环境，不进入正常浏览器走查，不反复登录/提问/等待严格降级限流。** 不为恢复额度改限流、清 Redis、换账号/会话或请求号。AI 用户桶跨会话/主线/旁路/复习共用。前端只走 Go 图片接口，不需要读取 MinIO 密钥；上传 503 应先核对后端桶探测和配置，而不是直接列为“前端没有凭据所以无法验证”。专门的 503/429 故障注入仍可进行，但与正常基线分开记录。

### 不收费的实际走查

复用本机已装 Chrome/Edge 和现有工具，不为方便再搭大型浏览器平台。真实 Go 登录后至少走通会话创建/列表/历史、无权/不存在错误以及可用时图片上传预览；仅使用已明确授权的测试环境和账号，不从其他配置猜账号口令。不自动再注册学生、教师或管理员；没有凭据就请求配置路径或如实列账，不打印配置值。

运行器必须使用进程级测试配置，不写回真实 `.env`。测试服务只监听回环，记录并停止自己启动的精确进程，不按端口号粗杀别人的服务。

**没有付费调用授权：不能为了演示点击真实生成或把 dual_path 开关打开。** AI 完整链用可控本机流服务/现有脚本模型，在物理模型边界无付费地验证；有条件可复用既有 E2E 思路但不复制整套后端测试工程。真实 Go 路由是否贯通、脚本 AI 是否贯通、真实模型质量是否未测分别说明。仅录制替身不宣称完成真实 AI 联调；环境受限不装假产品数据求绿。

浏览器断言必须检查具体行为/状态码/URL/正文归属，不以“按钮点过”“出现过某段文本”“新建或已存在都行”计通过。日志只记录存在性、固定码、合成 case_id 与统计，不保存 Cookie 值或真实提示。

### 一次最终前端验证

开发期仅定向回归；集中修齐后，在**最终交付目录、最终代码**统一执行并落真实退出码：

```powershell
Set-Location D:/computer/project/starway-web
npm.cmd run typecheck
npm.cmd run test:unit -- --run
npm.cmd run build
npm.cmd run format:check
```

脚本逐条捕获退出码，不能因最后格式命令成功掩盖单测失败。passWithNoTests:false 保留。新增依赖时用单锁安装并验证可复现，不能不必要地反复重装；纯前端改动不跑 Go/Python 全量、race 或迁移。

关键时序组可重复三轮，最终全套只跑一次；冻结后又改生产逻辑则按影响补跑，不用旧日志冒充新字节通过。测试文件变更跑新增和受影响套件，如实说明旧全量覆盖范围。

## 12. 完成与停止条件

交 README 的启动/配置占位值/本机演示流程、实际可用范围与限制。最终简报短报：改了什么、实际依赖/文件范围、真实命令与退出码/用例数、两类反证、浏览器哪些真实哪些替身、未完成和资源归属、当前 Git 状态。详细证据保留入口即可，不回传整段终端或反复重写历史。

批次 A 已提交；本批不再创建自己的提交。完成后在第二次人工验收点停下：**不暂存、不提交、不推送、不自动做 C，不清理账号、旧日志或 worktree。** 普通实现中途不要停下来逐项求批准；只有超出本卡的权限、费用、环境安装或后端变更需要说明并等待。

## 可直接交给执行者的启动指令

读取本卡和第三节最小真实接口，在已提交的批次 A 上实现批次 B，只修改 D:/computer/project/starway-web。按真实 Go API 接通 AI 工作台、图片与两种补问；重点一次覆盖认证代次、流身份、正式发布、幂等未知结果和资源退出，不为求展示偷偷付费、开启新路径或修改后端。普通问题自主集中解决，开发期定向测试，最后统一跑前端四项验收和必要浏览器走查。证据按真实/替身分开，未验证不冒充通过；完成交报告后停下，不暂存、不提交、不进入 C。
