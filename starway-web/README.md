# starway-web

Starway 前端：**批次 A–G**，覆盖账号认证、AI 工作台、课程作业、学习记录、复习与账号安全。

本机开发/演示用的桌面 Web 前端：通过**真实 Go 接口**完成注册、登录、会话恢复、退出与角色工作台，
并在 AI 工作台里做真实的会话管理、文字/图片提问、通用补问与图片澄清、流式输出接收与运行状态核对。

**没有假登录、没有角色切换按钮。** 用户页面通过既有 Go 接口；自动化测试使用的 HTTP 替身只用于验证前端状态边界，不代表真实后端结果。

2026-10-18 增量：登录/注册增加「我是学生 / 我是老师」入口。注册可明确选择学生或教师，后端校验并持久化，管理员不能公开注册；登录选项只是入口提示，权限仍取自 `/me`。教师已有课程/课时/作业/评分页面。课程广场支持按完整课程 UUID 查询（不是名称模糊搜索或短邀请码）；侧栏「系统状态」读取既有 `/health`，日志只通过本机部署工具查看。

历史失败助手消息下提供「重新尝试」：先只读核对原运行与消息归属，只有仍为失败/取消且符合条件才提交新 request_id。后端继承原题、图片与模式；当前输入草稿不消费，旧失败记录不删除，也不会自动重跑。运行中/核对中/提交结果未知时阻止重复写；换会话或账号作废预检。点击后可能产生真实模型费用。

已有会话可以在标题旁点击「重命名」。编辑前读取服务端版本，保存使用 `PATCH /api/v1/conversations/:id`（`title` + `expected_version`）；冲突或结果未确认时保留输入，必须显式读取最新版本并核对，不自动覆盖。标题更新不会重建会话、删除消息或调用模型。

数学正文兼容 `$...$`、`$$...$$`、`\(...\)` 与 `\[...\]`，括号公式不要求与正文隔空行；闭合后的文字会保留，代码里的公式源码不转义成数学。宽符号表和长结论框在各自区域横向滚动。

完整展示推荐 [根目录 Docker 启动](../README.md)，入口为 `http://localhost:8088`，不需要另起 Vite。本文件以下 `5173` 操作仅用于前端源码开发；两套环境的数据库与配置独立。

## 1. 环境要求

| 项      | 版本                                            |
| ------- | ----------------------------------------------- |
| Node.js | `^20.19.0 \|\| >=22.12.0`（本机验证：v24.19.0） |
| npm     | 11.x（本机验证：11.17.0）                       |

依赖锁定在唯一的 `package-lock.json`（lockfileVersion 3）。

## 2. 安装与启动

本机依赖顺序、Go 健康检查、角色功能矩阵和演示边界见[本机演示与验证范围](docs/本机演示与验证范围.md)。启动或复用后端前，必须确认 PostgreSQL、Redis、MinIO 在 Go `/health` 中均为 `available`；非 AI 页面走查可不启用 Runtime，正常生成答案/复习则需要 Runtime 与真实模型配置。

[.env.example](.env.example) 只列可选的 `VITE_API_BASE`，默认空值走同源代理。不要将任何密钥放进 `VITE_*`，这些值会编译到浏览器；默认启动不用复制或修改它。

```bash
cd starway-web
npm ci
npm run dev
```

然后打开 **http://localhost:5173**。

开发服务器固定端口 5173（`strictPort`），端口被占用会直接失败而**不会**自动跳端口 ——
否则浏览器 `Origin` 会与后端 `AUTH_PUBLIC_ORIGIN` 失配。服务器只绑定本机回环。

> 若确实要换端口，必须同时改后端 `AUTH_PUBLIC_ORIGIN` 与浏览器地址，三者保持一致。

## 3. 后端要求

前端通过 Vite 代理访问 Go：浏览器请求同源的 `/api/v1/...`，代理原样转发到 `http://127.0.0.1:8080`
（**不重写路径、不替换 Origin**）。

```bash
# Windows PowerShell；确认目录中的既有 .env 是本次已批准配置，不要打印或改写密钥。
Set-Location D:/computer/project/starway-backend
$env:AUTH_COOKIE_MODE = 'local'
$env:AUTH_PUBLIC_ORIGIN = 'http://localhost:5173'
$env:APP_PORT = '8080'
go run ./cmd/server
```

其余启动参数（`DATABASE_URL`、`JWT_SECRET`、`REDIS_URL`、`OBJECT_STORAGE_*` 等）由 Go 从已批准的进程环境/`.env` 加载；Redis 和对象存储不能留成示例占位值。不要把密钥写进启动命令、前端环境变量或日志。

启动或复用 Go 后端后，先运行本机[服务启动与就绪检查](../starway-backend/docs/Starway_本机联调_服务启动与就绪检查.md)中引用的 Windows PowerShell 检查，并确认 `http://localhost:8080/health` 的 `database`、`redis`、`object_storage` 均为 `available`。`PONG` 或 MinIO health 只能证明对应进程可响应，不能代替 Go `/health`。任一依赖未就绪就停止正常页面联调，不要反复登录或上传来试错。

- **AI 工作台需要后端配置好 AI 运行时**（`AGENT_RUNTIME_BASE_URL` + `AGENT_RUNTIME_SHARED_SECRET`）。
  没配时 `/agent-runs/:id/stream` 会返回 503，界面按「运行状态未确认」处理，不会伪造答案。
- **图片功能需要可用的对象存储**。未配置时上传返回 503，界面保留草稿并允许显式重试。

### Cookie 与 CSRF（local 模式）

| Cookie            | 可读性                   | 用途                                                   |
| ----------------- | ------------------------ | ------------------------------------------------------ |
| `starway_refresh` | HttpOnly，**前端读不到** | 刷新令牌。不读、不写、不进 localStorage/sessionStorage |
| `starway_csrf`    | 可读                     | 按**完整 Cookie 名**精确取值，填 `X-Starway-CSRF`      |

访问令牌**只存在内存**。用 `http://localhost:5173` 打开，不要和 `127.0.0.1:5173` 混用。

## 4. 脚本

```bash
npm run dev           # 开发服务器（http://localhost:5173）
npm run typecheck     # vue-tsc --noEmit
npm run test:unit -- --run   # Vitest 单测（jsdom）
npm run build         # typecheck + 生产构建
npm run format:check  # Prettier 格式与空白检查
```

测试脚本配置为 `passWithNoTests: false`：**没有测试文件会直接失败**。

## 5. 页面与入口

| 路径                                                                                             | 说明                                                                |
| ------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------- |
| `/login`、`/register`                                                                            | 真实账号登录/注册                                                   |
| `/app`                                                                                           | 按真实角色分流到 `/app/student`、`/app/teacher` 或 `/app/admin`     |
| `/app/ai`                                                                                        | **AI 工作台**（学生与教师可见；管理员没有该入口，权限仍由后端裁决） |
| `/app/account`                                                                                   | 账号信息、修改密码、退出所有设备、退出当前设备                      |
| `/app/courses`、`/app/my-courses`、`/app/my-courses/:courseId`、`/app/assignments/:assignmentId` | 学生课程广场、我的课程、课时学习与作业                              |
| `/app/teaching`、`/app/teaching/courses/:courseId`、`/app/teaching/assignments/:assignmentId`    | 教师课程与作业管理、评分发布                                        |
| `/app/learning-profile`、`/app/learning-records`                                                 | 学生与教师本人的学习画像和记录                                      |
| `/app/reviews`、`/app/reviews/plans/:planId`、`/app/reviews/sessions/:sessionId`                 | 学生复习计划与复习会话；教师/管理员无此入口                         |
| `/403`、`/404`                                                                                   | 受控拒绝与未知路径                                                  |

## 6. AI 工作台要点

- **会话**：新建（题目可选，**学科与学段是后端必填项**：未选择时前端不让提交）、
  分页列表、按真实 `sequence_number` 排序并按消息 ID 去重的历史、带版本号的删除确认。
  版本冲突时**先刷新列表**，不会自动拿新版本号重删；会话有活跃运行时会尊重后端的拒绝。
- **提问**：`Enter` 发送、`Shift+Enter` 换行，中文输入法组字期间的 `Enter` 不发送；
  成功登记前不清草稿；**只要有一张被选中的图片没有确认上传成功，就不会把问题发出去**。
- **幂等与未决意图**：每个写动作（提问/重试/两种补问）在第一次发送前就冻结自己的
  `request_id` 与完整事实；回执未确认时进入「未决」状态，**在重新查询或显式放弃之前不会再发新的写请求**。
  核对一律用**该次动作自己的**编号，并且只接受编号对得上的权威结果。
- **流式**：`POST /agent-runs/:id/stream` + `ReadableStream`，**不是** `EventSource`。
  解析在字节层做（跨块 UTF-8、LF/CRLF、多 `data`、心跳注释都正确），
  默认上限：响应头 15s、无字节进展 60s、总时长 15min、单帧 1MiB（**完整帧也按帧判**），
  终帧之后再留 2s 的**有界收尾窗口**校验尾部。
  EOF 没有终帧、尾部半帧、终帧后还有业务事件都算**没读完**；取消信号会被真正监听，
  上游不配合时也能立刻停下。
- **正式发布**：只有 `completed.main_result` 同时满足
  「`result_kind` ↔ `termination_reason` 匹配（`answer`↔`answer_released`、
  `clarification`↔`clarification_released`）」与路径/强度合法组合才进入答案区；
  `delta` 只作「生成中草稿」，`step` 只进「运行步骤」。
  未识别的核查强度不会被当成 `semantic`；`budget_exhausted` 这类收尾不会被当成正式答案。
  协议矛盾时会**撤销这一流尚未被权威确认的候选展示**，再去核对（权威说完成就恢复）。
- **legacy 与 dual_path 分开**：没有主结果也没有视觉事实的 `completed` 是**合法**的 legacy 收口帧；
  是否该有主结果按**本次运行持久化的选择事实**（`answer_mode`）判断，不看界面下拉框。
- **图片**：最多 3 张、有序；JPEG/PNG/静态 WebP、单张 ≤10MiB 只是前端预检，裁决在后端。
  每张上传有独立编号；失败时保留**同一**意图供显式重试。
  历史图片走对象存储签发的**短期授权预览**：只驻留组件内存、不带 Bearer、`referrerpolicy=no-referrer`、
  不写路由与日志；后端标为 `expired` 的图片不再去要地址。
- **两种补问不混用**：图片澄清走 `/image-clarifications/:id/answers`（只提交本次回答与新编号）；
  通用补问走 `messages` + `source_run_id`（必须是来源运行的 **run.id**，不是 request_id；
  不带 `image_ids` 表示继承来源图组，传新组表示整组替换）。
  历史里已完成的补问**刷新页面后仍有「补充并继续」入口**（来源取自持久化的 `run.run_id`）。
- **历史图片的下一步**：只消费 `vision_analysis` 里契约保证的公开事实（`status` 与
  条件字段 `clarification_question` / `reupload_reason`）用来提示「当时需要补充说明/重新上传」；
  整个对象**不渲染**。
- **安全渲染**：`markdown-it` 关闭原始 HTML，链接只放行 http/https 与站内相对路径，
  模型 Markdown 里的图片**一律不自动加载**；KaTeX 关闭 `trust` 并限制宏展开与尺寸；
  最终 HTML 再经一次白名单清洗才交给 `v-html`。

## 7. 已知限制

- **联调前先看依赖就绪**：`/health` 里 `database` / `redis` / `object_storage` 各自 `available`
  才算就绪（`agent_runtime` 允许 `disabled`）。Redis 没接上时后端会走**严格限流兜底**，
  正常路径会莫名其妙地频繁 429 —— 那是环境问题，不是前端缺陷。
  限流按**用户桶 + 平台总桶**跨入口共享，**不按会话**；429 时尊重 `Retry-After`，
  不要换账号或换 `request_id` 去绕。

- **跨标签页**不共享刷新锁。多标签同时刷新可能收到 `409 refresh_conflict`，按可恢复提示处理。
- **退出未确认**时会话刻意保留并提示重试；此时改密/退出所有设备会明确留在账号页拒绝执行，须先重试当前设备退出；手动刷新页面时，浏览器仍可能用仍然有效的刷新 Cookie 恢复会话。
- KaTeX 产出里的 `<annotation>`（原始 TeX，给读屏用）会被清洗器剥掉，可视化输出不受影响。
- 生产包约 1.8 MB（gzip 约 570 kB），主要来自 Element Plus 与 KaTeX；本机演示足够，未做按需拆包。
- 只做桌面（1280×720 起），无移动端与主题切换。
- `vision_analysis` 历史字段本批只保留原始值、**不渲染**（形状未在契约中确认，宁可不显示也不猜）。
- 账号安全页面的改密和退出全部设备已有真实 API 接线及前端边界测试；本机演示批次未获专用测试账号授权，因此不执行真实改密或全设备撤销，不声称真实安全写链已联调。
- 无公开设备列表或会话列表接口，因此不展示设备管理明细；全部设备撤销是服务端会话动作，不保证其他设备在没有请求时即时收到通知。
- 真实模型质量、教师/管理员专用账号的全链浏览器路径仍需分别授权与验证；Runtime disabled 时不展示虚构答案。

## 8. 目录结构

```text
src/
  api/           # A 的契约与 HTTP 边界；ai/ 下是会话/运行/图片/澄清的 DTO、枚举与严格解析
  auth/          # 唯一会话状态源、单飞刷新、代次隔离、请求作用域、CSRF 读取
  stream/        # 字节级 SSE 解码、事件校验与受控归约、有界读取
  workbench/     # 工作台状态机：会话、历史、发送意图、运行、附件与资源回收
  markdown/      # markdown-it + KaTeX + DOMPurify 的受控渲染
  layouts/       # 应用外壳
  views/         # 登录、注册、角色首页、AI 工作台、账号、管理员说明、403/404
  components/    # 通用状态块、提示条、账号事实；ai/ 下是消息气泡、运行面板、输入区、图片预览
tests/           # Vitest（fetch 替身、可控事件流、整套应用挂载工具）
```
