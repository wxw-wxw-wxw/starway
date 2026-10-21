# 前端执行卡片 01：工程骨架、真实认证与应用框架

日期：2026-10-16。交给执行者（DeepSeek）的完整指令。只实施批次 A，不实施 AI 工作台或课程作业。

## 一、目标、现场与执行方式

目标：交付一个能在本机启动、通过真实 Go 接口登录/注册/恢复会话/退出、按真实用户角色进入工作台的桌面前端。用户没有前端基础，优先交付；不要要求用户先学习框架或逐组件审批。

已确认的技术：Vue 3 + TypeScript + Vite + Element Plus + Vue Router；npm 与单一 package-lock.json。原生 fetch 足够；不预先引入 Axios、Pinia、Tailwind、SSR、微前端或完整后台模板。测试使用与所选 Vite 兼容的 Vitest，组件测试按需使用 Vue Test Utils 和一种 DOM 环境。

现场参考（开工时重新核对，不重置仓库）：

- 主目录 `D:/computer/project`；根分支 master，最近合并提交 `d02cccb69bb820060a045c55a1026968e48189af`。
- Go：`D:/computer/project/starway-backend`，被根仓库跟踪，不是另一个独立 Git 仓库。
- Python：`D:/computer/project/starway-agent`，当前提交 `ee29a0e449a466c973bf1677248be0a7b987043d`；本卡不修改。
- 前端目标 `D:/computer/project/starway-web`，制卡时尚不存在。若执行时已有目录，先核对并保留，禁止删除重建或强制覆盖。
- 本机 Node v24.19.0、npm 11.17.0；PowerShell 可用 `npm.cmd`，不靠修改执行策略运行 npm.ps1。
- 主目录已有未提交协作规则、未跟踪设计/学习文档、日志及配置，全部属于用户；不得清理或提交它们。

先给简短开工说明，随后在本卡范围内自主实现、测试和集中修补。普通拆分、版本兼容、样式和前端错误自行解决，不为每个导包/签名停下请示。遇到后端缺陷、真实配置/权限扩大或需要修改本卡外文件时，说明证据与最小范围后再请求授权。

## 二、允许范围与明确非目标

可创建/修改 `D:/computer/project/starway-web/**`，包括工程配置、源码、前端单测、README、无秘密的配置示例及锁文件。只增加实际需要的依赖，不套入大量无用页面。

允许在该新工程内安装必要 npm 依赖并生成锁文件。选兼容的稳定版本，核对 engines 后锁定；不要求追最新，不全局安装工具、不改系统 Node，不关闭 TLS/安全校验、不改全局 npm 配置。网络/安装受限时如实报告，不绕过权限。

过程日志和最终简报放 `D:/computer/project/.claude/frontend-batch-a/`，文件名唯一，不覆盖历史记录。不要在那里保存密码、Cookie、令牌或完整登录请求。

不允许：

- 修改 Go/Python 代码、迁移、真实 `.env`、认证规则、数据库角色、用户角色或后端限流。
- 开启双路径开关/名单，调用模型、付费接口，直接连接数据库/Redis/对象存储。
- 实现聊天、图片、课程、作业、复习、记忆、管理员管理、改密或退出全部设备。
- 生产代码使用假登录、固定用户、角色切换按钮或 mock 后端；测试替身只能存在于测试中。
- 自动暂存、提交、推送、合并、删除 worktree、删除/移动历史日志。

本卡执行到最终交付报告即停，不自动进入批次 B。

## 三、必须读取的接口来源（不要重读全部重构报告）

先读 [前端短方案](Starway_前端展示_实施方案.md)。再定向核对：

1. `starway-backend/internal/router/router.go` 的 auth、me 路由；
2. `internal/handler/auth.go` 的请求/响应类型、Register/Login/Refresh/Logout 和错误映射；
3. `internal/handler/auth_cookie.go` 的 Cookie、Origin、CSRF 规则；
4. `internal/handler/me.go` 的真实响应；
5. `internal/middleware/session_auth.go` 的会话/用户状态拒绝；
6. `internal/config/config.go` 的 AUTH_PUBLIC_ORIGIN / AUTH_COOKIE_MODE；[后端 README](../README.md) 的本地认证要求。

以下接口已实读，可作为实现起点；若现场与表不符，以源码为证据说明差异，不能猜接口或改后端配合猜测。

| 方法与地址 | 输入 / 认证 | 成功输出 |
|---|---|---|
| POST /api/v1/auth/register | JSON `{username,password}`；不传 role | 201，直接返回 `{id,username,role,status,created_at}` |
| POST /api/v1/auth/login | JSON `{username,password}`；浏览器 Origin 校验 | 200，直接返回 `{access_token,token_type:"Bearer"}`，另由响应设置 Cookie |
| POST /api/v1/auth/refresh | 浏览器 Cookie + X-Starway-CSRF；Origin 校验；不依赖访问令牌 | 200，同登录令牌结构；刷新令牌轮换 |
| GET /api/v1/me | `Authorization: Bearer <access_token>` | 200，直接返回 `{id,username,role,status,created_at}` |
| POST /api/v1/auth/logout | Bearer + Cookie + X-Starway-CSRF；Origin 校验 | 204，无 JSON 正文；成功后后端清 Cookie |

注意：这些响应没有统一的 data 包装。不能从 login 响应、表单选项或随便解码的 JWT 猜用户角色；登录成功后必须取得真实 `/me`。

表单规则：用户名去首尾空白，3～32 个 Unicode 码点；密码原样提交，不 trim、不做 Unicode 规范化。注册密码 15～128 码点，登录密码 1～128 码点（不要把注册最短限制强加给登录）。JS 不用 UTF-16 `.length` 冒充码点数，可用 `Array.from(value).length`。确认密码只在前端比对，不提交。账号与角色由后端决定，注册页不提供角色选择。

## 四、工程结构与页面

建议结构可在目录内适量调整，不要求逐文件批准：

```text
starway-web/
  package.json / package-lock.json / index.html
  vite.config.ts / tsconfig*.json / vitest.config.*（或合并配置）
  README.md / .gitignore
  src/
    main.ts / App.vue
    router/
    api/            # DTO、响应校验、fetch、固定错误映射
    auth/           # 一个会话状态源、refresh 协调、CSRF 读取
    layouts/        # 侧栏、顶栏、主体
    views/          # 登录、注册、角色首页、账号、403/404
    components/     # 少量真正复用的组件
    styles/
  tests/
```

页面要求：

- `/login`：用户名、密码、提交与注册入口；Enter 提交；pending 时防重复；显示固定错误，密码不进日志。
- `/register`：用户名、密码、确认密码；成功后返回登录页并可带用户名，不能带密码或自动认为已登录。
- `/app`：等待认证恢复后进入对应角色首页，不先闪现受保护页面。
- `/app/student`、`/app/teacher`：复用外壳，显示真实账号及角色和简短欢迎信息；本批只交基础页，不伪造业务数据。
- `/app/account`：只读显示真实 `/me` 信息和当前设备退出；不加本卡外账号管理功能。
- 403/404：有明确返回入口。学生访问教师路由受控拒绝，教师也不得被前端伪装成学生。
- 若真实角色为 admin，本卡不实现管理后台；可给“本展示版未提供管理员工作台”的安全页面及退出入口，不能默认当教师放行。未知/非法角色不能静默赋默认值。

浅色蓝白、左侧导航、顶部账号，1280×720 及以上桌面布局可用。只显示当前批次已实现的可操作导航；AI/课程等未来内容可用简短说明，不放看似可用的假按钮。需要独立呈现启动加载、提交中、空状态、服务不可用、认证失效、路由拒绝，不能无限转圈。

## 五、代理、Cookie 与真实本地环境

固定本批开发入口 `http://localhost:5173`，Vite 绑定本机、端口占用则报错（strictPort），不自动跳端口导致 Origin 失配。不监听所有网卡。

浏览器请求 `/api/v1/...`；Vite 的 `/api` 代理默认指向 `http://127.0.0.1:8080`，不重写路径。保留浏览器真实 Origin，不注入伪造 Origin，不通过 CORS 放行所有来源或修改后端校验求绿。用户如需不同端口，应同步明确 Origin 配置。

Go 需由用户核准后以 `AUTH_COOKIE_MODE=local`、`AUTH_PUBLIC_ORIGIN=http://localhost:5173` 启动。可在执行者自己启动进程的环境中设置这两个值，不写回真实 `.env`，不打印它的内容。已运行 Go 配置不匹配时先报告，不能杀用户进程或偷偷重启。

- local CSRF Cookie 名 `starway_csrf`；production 为 `__Host-starway_csrf`。本批 localhost 使用 local 名称，按完整名称精确提取 CSRF 值，填 `X-Starway-CSRF`；不保存、打印或转发整串 document.cookie。不能用包含关系误取相似 Cookie，也不能随便从两种模式中挑一枚。
- refresh Cookie 分别为 `starway_refresh` / `__Host-starway_refresh`，HttpOnly，前端不可读；不要读取或自行写入，也不要写进 localStorage/sessionStorage。
- fetch 使用正确的 credentials 同源语义，登录/刷新/退出由浏览器处理 Set-Cookie。脚本无法读取 Set-Cookie，不能把“读不到响应头”当认证失败。
- localhost 与 127.0.0.1 不混作浏览器站点；生产 __Host- Cookie 的 Secure 要求不准为本地调试永久关闭。
- VITE_* 是浏览器可见配置，禁止放 JWT 密钥、共享密钥、数据库连接、对象存储凭据或密码。

## 六、认证状态与并发：只实现一套简单协调

至少清晰区分：初始化中、未登录、认证中、已认证、恢复/退出结果待确认。不必固定类名，但不能用单个 isLoggedIn 布尔值吞掉全部错误。认证请求默认用 AbortController 设置 10s 前端超时，finally 释放对应协调状态；排队等待也须可终止，不能因依赖不返回永久锁住登录。超时表示结果未确认，不表示服务端必然没有执行。

1. **内存与真实身份**：access token 与 `/me` 状态仅保存在内存；身份只在登录/刷新响应结构合法且 `/me` 成功后发布。至少校验必需字段与枚举，不能只写 `as User`；非法 200、HTML、坏 JSON 不得变成已登录。不要增加新的 schema 大依赖来代替少量边界校验。
2. **启动恢复**：每个应用启动只初始化一次。有可读 CSRF Cookie 时尝试一次共享 refresh，再取 `/me`；没有时安全进入访客态。恢复期间不导航受保护内容。refresh 明确 401 才按失效处理；网络、409、429、503 或配置错误显示受控恢复提示，不写成“密码错误”或循环刷新。
3. **单飞刷新**：同一页、同一认证代次的并发失效请求共用一个 in-flight promise，完成后清理；失败也不能永久锁死。登录/注册/刷新本身不经自动递归刷新拦截。
4. **重放边界**：本批通用请求封装至多对 GET/HEAD 的认证失败做一次受控刷新后重试；不自动重放任意 POST。不要顺手实现未来 SSE/图片/AI 请求的重试。退出是单独流程：仅在明确 401 时可一次受控刷新后重试退出，网络/5xx/未知结果不能自动再次提交。
5. **防迟到污染**：使用一个简单的认证代次/epoch。开始新登录、退出或清空会话时使旧代次失效；旧 refresh、旧 `/me`、旧登录结果都不得恢复用户、覆盖新账号或触发导航。等待旧刷新者也必须验证代次，不能取到旧 token 重发请求。另需注意：epoch 只能挡 JS 状态，不能阻止浏览器处理旧响应的 Set-Cookie。因此同页 login/refresh/logout 这三类会改 Cookie 的网络操作必须用一个轻量互斥/串行边界，不让它们相互交错；新登录/退出意图可立即作废旧代次，但新 Cookie 操作应在旧操作有界完成/终止后再执行。不要引入庞大的任务队列，也不能只测内存变量就宣称 Cookie 顺序安全。
6. **退出**：pending 阻止重复提交，成功只认后端 204，随后清内存并跳登录页；204 不调用 response.json。退出期间旧响应不得恢复会话。退出失败或网络超时必须说明“退出未确认”、允许显式重试；不宣称服务端已撤销，也不能仅清 UI 后在下次刷新悄悄自动登录。
7. **错误口径**：401 invalid_credentials 只用于登录凭据错误；401 invalid_refresh_credentials/session_invalid 与 403 user_disabled 分开。403 origin_not_allowed / refresh_csrf_mismatch 提示本地来源/校验配置问题，不绕过、不盲试密码。409 refresh_conflict 保留可恢复提示，不清 Cookie、不循环；429 尊重 Retry-After（如有）；503 auth_unavailable 与网络异常不冒充注销成功。
8. **身份与路由**：路由守卫等待 bootstrap；next/redirect 只允许站内已知路径，拒绝绝对 URL、协议相对 URL 及绕过角色边界的回跳。界面按角色隐藏入口仅是体验，不能代替后端授权。

本卡不实现跨标签页刷新锁，不声称实现多标签竞争完整保证。多标签可能收到 refresh_conflict，按受控可恢复提示处理即可，不新增第二套会话协议。

## 七、测试矩阵与验收（集中完成，不机械反复全量）

用 Vitest 的 fetch 替身、deferred promise/事件控制确定性验证竞态，不靠 sleep 赌先后。替身仅用于前端边界测试，不冒充真实 Cookie/浏览器联调。

| 组 | 必须证明的行为 |
|---|---|
| 表单 | 注册/登录不同密码边界、Unicode 码点、用户名 trim、密码空格保留、确认密码；非法输入零请求；双击一次请求 |
| 登录与身份 | login 后真实调用 `/me`，其成功之前不发布身份；错误密码、禁用、503/网络各自提示；非法 200/坏 JSON 不放行 |
| 注册 | 不传 role，不自动当登录；409 用户名占用可见，成功不携带密码进入 URL/页面持久化 |
| Cookie/CSRF | 仅读取准确 CSRF Cookie 名，刷新/退出正确头及 credentials；缺值受控，不打印 Cookie |
| 启动 | 无 Cookie 访客、恢复成功、恢复明确失效、暂不可用；多组件/守卫只触发一次 bootstrap |
| 刷新 | 多个并发 401 只有一次 refresh；读请求最多重试一次，无无限环；refresh 冲突/限流/失败后协调可再次显式使用 |
| 迟到隔离 | A 的 refresh 或 `/me` 等待时开始退出/登录 B，释放 A 后不能恢复 A、覆盖 B 或跳回 A 页面；断言请求与导航行为而非只看变量；会写 Cookie 的操作不得同时在途 |
| 退出 | 204 正确处理、清内存及导航；401 最多一次受控刷新；超时/5xx 不假成功或自动循环，旧响应不复活 |
| 路由与角色 | 未登录不闪受保护页；学生不能进教师页；真实 teacher 正例；admin/未知角色不伪装；恶意回跳拒绝；404 可返回 |
| 隐私 | 密码/token/完整 Cookie 不进入存储、URL、日志、错误展示；可用合成标记断言，禁止使用真实秘密当金丝雀 |
| 页面 | pending、服务失败、加载/空态可操作；键盘与表单标签可用；无“只有截图但按钮未接”的假功能 |

开发期跑对应测试；集中修补后最后一次执行并记录真实命令、退出码和非零用例数：

```powershell
Set-Location D:\computer\project\starway-web
npm.cmd run typecheck
npm.cmd run test:unit -- --run
npm.cmd run build
```

执行者提供上述 scripts；测试脚本不得允许“无测试仍通过”。不得用大量 any、关闭 strict、@ts-nocheck、吞错/删断言或跳过目标测试换绿。检查本次文件格式和空白；根目录 `git diff --check` 不包含未跟踪文件，所以新工程还应由格式检查实际覆盖。

不跑 Go/Python 全量、race、迁移或模型测试。本批未改后端，旧后端测试依据可以引用但不能写成本轮重跑。认证并发 tests 是行为证明，不称为浏览器多标签或后端 race 通过。

### 真实浏览器联调

2026-10-16 启动要求补充：先按 [本机服务启动与就绪检查](Starway_本机联调_服务启动与就绪检查.md) 核对目录/配置/进程归属并启动已有依赖。正常认证联调要求 PG、Redis、MinIO 各自 available；本批不要求 Python Runtime，但必须明确记录未启用。不能只看 `/health` 的 HTTP 200，更不能在 Redis 未连接的严格本地降级下反复登录、等限流求绿。没有通过所需依赖检查就先排环境，不改限流、不新造账号绕过。

至少走查：访客跳转 → 真实登录 → `/me` 显示 → 页面刷新恢复 → 退出 → 受保护页不再放行；再验证一个非法登录/错误来源的可见提示。核实真实浏览器接受 HttpOnly 刷新 Cookie、CSRF Cookie 可读及代理 Origin 正确，不能只用模拟 fetch 宣称 Cookie 联调通过。

只用已批准的本地开发/测试 Go 和账号；学生/教师测试使用已有授权账号，不 SQL 改角色或自动造管理员。注册页面需真实测试时，先明确测试账号归属与所用环境，不能往未知数据库随意写用户。不要读出/粘贴真实账号密码。

允许使用已有浏览器测试能力；不强制安装另一套浏览器/工具，不擅自改系统权限。若没有真实环境、账号或可用浏览器能力，先交付类型/单元/构建结果并明确列出“浏览器联调待用户执行”的具体步骤；不得用 mock、Skip 或 HTTP 脚本冒充该项通过。执行者自己启动的本地进程须记录并有界停止，只处理自己的 PID，不杀占用端口的用户进程。

## 八、实施顺序与最终停点

1. 核基线、目录和已有改动；定向复核本卡接口，确认 Node/npm，简报实际差异。
2. 在不存在或可安全复用的 starway-web 内建立最小工程，锁依赖，先有 typecheck/build/test scripts。
3. 实现单一 API/认证边界与关键测试，再接路由守卫与应用壳；不要把认证重复写进每个页面。
4. 完成登录/注册/账号/角色首页及加载错误态，按矩阵集中补齐竞态和安全用例。
5. 本地真实联调（前置条件满足时），集中处理问题；完成最后一次前端验证与实际文件清单。
6. 写 README：Node/npm、安装/启动、localhost:5173、Go 代理目标与 Origin/Cookie 配置、测试命令、当前只完成 A、已知限制。只给占位值，VITE_* 不含秘密。
7. 交一份当前有效简报后停止：做了什么、实际文件/依赖、真实命令/退出码/数量、浏览器哪些已验哪些未验、范围偏差/限制、未暂存未提交。原始日志另存，不在聊天贴完整长日志。

无需第一闸门逐函数等批。普通实现完成后一次交付即可；发现发布/权限/会话污染等问题应成组修复，不每次只补一个点并重复无关全量。

本卡结束不得开始 B/C，不自动提交或改后端；用户验收后再授权提交。

## 九、资料入口

只按实际需要读官方文档，不继续做框架选型：[Vue 快速开始](https://vuejs.org/guide/quick-start.html)、[Vite](https://vite.dev/guide/)、[Element Plus](https://element-plus.org/en-US/guide/installation)、[Vue Router](https://router.vuejs.org/)、[Vitest](https://vitest.dev/guide/)。官方模板默认脚本不一定等于本卡验收脚本，需要明确补齐。

## 可直接发给执行者

读取本卡及第三节列出的少量真实接口，按 Vue 3 + TypeScript + Vite + Element Plus + Vue Router 实施批次 A，仅创建/修改 D:/computer/project/starway-web。你负责工程、真实认证边界、角色应用框架、前端定向测试和可用环境下的浏览器联调；不要实现 AI/课程，不改 Go/Python、真实环境配置、权限或数据角色，不调用模型。按既有 Origin/Cookie/CSRF 契约处理单飞刷新、迟到隔离和退出失败，不能用假登录换绿。普通问题自主集中解决，缺环境如实列账；最终交实际证据和简报后停止，不暂存、不提交、不进入下一批。
