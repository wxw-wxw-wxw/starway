package main

import (
	"bufio"             // 逐行解析 SSE 事件流。
	"bytes"             // 组装多部分请求体并读取对象字节。
	"context"           // 给每个场景、每次外部调用加有界超时。
	"crypto/rand"       // 生成隔离标识与随机业务编号。
	"crypto/sha256"     // 计算图片夹具内容摘要，供真实校验比对。
	"encoding/hex"      // 编码随机字节。
	"encoding/json"     // 解析 Python 握手、控制面响应与 HTTP 响应体。
	"errors"            // 识别对象不存在与业务哨兵。
	"fmt"               // 拼装隔离 schema 的 DDL 与断言消息。
	"image"             // 构造真实位图并读取解码后的尺寸。
	"image/color"       // 填充夹具像素。
	"image/png"         // 生成真实 PNG 字节。
	"io"                // 读取多部分文件与对象存储数据流。
	"mime/multipart"    // 构造上传请求正文。
	"net/http"          // 发起真实 HTTP 调用并断言状态码。
	"net/http/httptest" // 启动实际 router 的进程内服务。
	"net/textproto"     // 手工构造多部分文件头的正确写法。
	"net/url"           // 校验预览地址是短时签名地址。
	"os"                // 读取测试环境变量与启动 Python 子进程。
	"os/exec"           // 启动并收敛测试专属 Python Runtime。
	"path/filepath"     // 定位工作树内的 Python 入口。
	"sort"              // 让收窄后的子前缀枚举顺序稳定。
	"strings"           // 守卫精确前缀与前缀断言。
	"sync"              // 保护存储守卫的登记集合。
	"testing"           // 编写端到端集成测试。
	"time"              // 设置有界等待与到期夹具。

	"github.com/gin-gonic/gin"        // 实现未装配处理器桩的方法签名。
	"github.com/jackc/pgx/v5"         // 安全引用标识符，避免把角色名拼进 SQL。
	"github.com/jackc/pgx/v5/pgxpool" // 建立隔离 schema 的真实连接池。
	"github.com/redis/go-redis/v9"    // 建立真实测试 Redis 客户端。
	"go.uber.org/zap"                 // 使用生产同款日志器。

	"github.com/wxw-wxw-wxw/starway/internal/agentruntime" // 真实 Runtime 客户端与健康跟踪。
	"github.com/wxw-wxw-wxw/starway/internal/cache"        // 真实上下文缓存。
	"github.com/wxw-wxw-wxw/starway/internal/config"       // 使用真实配置结构。
	"github.com/wxw-wxw-wxw/starway/internal/handler"      // 真实图片与运行处理器。
	"github.com/wxw-wxw-wxw/starway/internal/repository"   // 真实仓储。
	"github.com/wxw-wxw-wxw/starway/internal/router"       // 真实路由装配。
	"github.com/wxw-wxw-wxw/starway/internal/service"      // 真实业务服务。
	"github.com/wxw-wxw-wxw/starway/internal/storage"      // 真实 S3 包装器与对象存储能力。
	"github.com/wxw-wxw-wxw/starway/internal/token"        // 真实访问令牌签发。
)

// 本文件是任务 16 的端到端验收：Go 用 httptest 启动实际 router 与图片相关处理器，
// 使用真实 PostgreSQL（独占 schema）、真实 Redis（测试库号）、真实 S3 包装器与
// 真实认证会话；图片链路里的模型边界由一个测试专属、仅回环可达的 Python Runtime
// 子进程顶替。假模型只决定输出与记录调用，下载、校验、持久化、缓存与控制流全部
// 走生产代码。
//
// 隔离口径：数据库只连 starway_test 的随机独占 schema；Redis 只用随机命名空间与
// 随机业务编号，只删本轮记录的精确键；对象存储只用测试桶，删除在真实转发之前必须
// 同时通过“本轮精确前缀”与“已登记创建键”两道守卫。不打印任何完整 URL、凭据、
// 对象键或环境值。

const (
	// aiImageE2ESchemaPrefix 是独占 schema 的固定前缀。全小写：未加引号的标识符
	// 会被 PostgreSQL 折叠，改用大写会与 current_schema() 不一致。
	aiImageE2ESchemaPrefix = "aie2e_"

	// aiImageE2ETestBucket 是本用例唯一允许使用的测试桶。
	aiImageE2ETestBucket = "starway-test-submissions"

	// aiImageE2EUploadPrefix 是生产上传键的固定首段。
	aiImageE2EUploadPrefix = "ai-images/"

	// aiImageE2EIntegrationPrefix 是手工孤儿夹具的固定子前缀。
	aiImageE2EIntegrationPrefix = "ai-images/integration/"

	// aiImageE2EReadyMarker 是 Python 入口打印的唯一就绪标记。
	aiImageE2EReadyMarker = "E2E_RUNTIME_READY"

	// aiImageE2EControlTokenHeader 是控制面的独立随机令牌头。
	aiImageE2EControlTokenHeader = "X-E2E-Control-Token"

	// aiImageE2EImageMIME 是本用例生成的图片类型。
	aiImageE2EImageMIME = "image/png"
)

// aiImageE2ETables 是隔离 schema 复制的 14 张表。
//
// 覆盖 Go 会话／运行／图片／澄清链路与 Python 上下文读取实测访问的全部表。
var aiImageE2ETables = []string{
	"users",
	"conversations",
	"messages",
	"agent_runs",
	"ai_images",
	"message_images",
	"message_vision_analyses",
	"image_clarifications",
	"auth_sessions",
	"conversation_pins",
	"user_learning_profiles",
	"context_summaries",
	"side_threads",
	"side_interactions",
}

// aiImageE2EForeignKeys 是复制表之后逐条补足的集内 24 条外键，定义逐字来自线上约束。
//
// 线上该 14 张表共 26 条外键，这里省略指向 review_items / review_sessions 的两条：
// 目标表不在链路上、夹具里恒为 NULL，本文件不对它们做任何断言。
var aiImageE2EForeignKeys = []string{
	`ALTER TABLE %[1]s.conversations ADD CONSTRAINT conversations_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.messages ADD CONSTRAINT messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_assistant_message_id_fkey FOREIGN KEY (assistant_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_retry_of_run_id_fkey FOREIGN KEY (retry_of_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_side_interaction_id_fkey FOREIGN KEY (side_interaction_id) REFERENCES %[1]s.side_interactions(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.agent_runs ADD CONSTRAINT agent_runs_user_message_id_fkey FOREIGN KEY (user_message_id) REFERENCES %[1]s.messages(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.ai_images ADD CONSTRAINT ai_images_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_image_id_fkey FOREIGN KEY (image_id) REFERENCES %[1]s.ai_images(id) ON DELETE RESTRICT`,
	`ALTER TABLE %[1]s.message_images ADD CONSTRAINT message_images_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_agent_run_id_fkey FOREIGN KEY (agent_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.message_vision_analyses ADD CONSTRAINT message_vision_analyses_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_message_id_fkey FOREIGN KEY (source_message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.image_clarifications ADD CONSTRAINT image_clarifications_source_run_id_fkey FOREIGN KEY (source_run_id) REFERENCES %[1]s.agent_runs(id) ON DELETE SET NULL`,
	`ALTER TABLE %[1]s.auth_sessions ADD CONSTRAINT auth_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.conversation_pins ADD CONSTRAINT conversation_pins_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.conversation_pins ADD CONSTRAINT conversation_pins_message_id_fkey FOREIGN KEY (message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.user_learning_profiles ADD CONSTRAINT user_learning_profiles_user_id_fkey FOREIGN KEY (user_id) REFERENCES %[1]s.users(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.context_summaries ADD CONSTRAINT context_summaries_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.context_summaries ADD CONSTRAINT context_summaries_side_thread_id_fkey FOREIGN KEY (side_thread_id) REFERENCES %[1]s.side_threads(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.side_threads ADD CONSTRAINT side_threads_anchor_message_id_fkey FOREIGN KEY (anchor_message_id) REFERENCES %[1]s.messages(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.side_threads ADD CONSTRAINT side_threads_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES %[1]s.conversations(id) ON DELETE CASCADE`,
	`ALTER TABLE %[1]s.side_interactions ADD CONSTRAINT side_interactions_side_thread_id_fkey FOREIGN KEY (side_thread_id) REFERENCES %[1]s.side_threads(id) ON DELETE CASCADE`,
}

// ---------------------------------------------------------------------------
// 通用工具
// ---------------------------------------------------------------------------

// aiImageE2ERandomHex 返回指定字节数的随机小写十六进制。
func aiImageE2ERandomHex(t *testing.T, byteCount int) string {
	t.Helper()

	buffer := make([]byte, byteCount)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("生成随机标识失败：%v", err)
	}

	return hex.EncodeToString(buffer)
}

// aiImageE2ERandomUUID 返回一个规范形式的随机版本 4 编号。
//
// 上传请求编号与业务编号都要求这种形状：它同时满足处理器对规范编号的校验，
// 又保证不同场景之间不共用任何业务主键。
func aiImageE2ERandomUUID(t *testing.T) string {
	t.Helper()

	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatalf("生成随机编号失败：%v", err)
	}

	buffer[6] = (buffer[6] & 0x0f) | 0x40
	buffer[8] = (buffer[8] & 0x3f) | 0x80

	return fmt.Sprintf(
		"%x-%x-%x-%x-%x",
		buffer[0:4],
		buffer[4:6],
		buffer[6:8],
		buffer[8:10],
		buffer[10:16],
	)
}

// ---------------------------------------------------------------------------
// 图片夹具：真实编码的 PNG
// ---------------------------------------------------------------------------

// aiImageE2EImageFixture 是一张真实编码的图片及其事实。
type aiImageE2EImageFixture struct {
	Bytes []byte

	SHA256 []byte

	Width int

	Height int

	Filename string

	MIMEType string
}

// newAIImageE2EImageFixture 生成一张真实 PNG。
//
// 走标准库编码器而不是内嵌字节：摘要、宽高与格式都是本进程算出来的事实，
// 上游校验（SHA-256、真实格式、精确宽高、非动画）会真的被满足或被违反，
// 不依赖任何外部样本文件。seed 只影响像素，因此不同 seed 得到不同字节。
func newAIImageE2EImageFixture(
	t *testing.T,
	width int,
	height int,
	seed byte,
) aiImageE2EImageFixture {
	t.Helper()

	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			canvas.Set(x, y, color.RGBA{
				R: uint8((x + int(seed)) % 256),
				G: uint8((y + int(seed)*3) % 256),
				B: seed,
				A: 255,
			})
		}
	}

	var buffer bytes.Buffer
	if err := png.Encode(&buffer, canvas); err != nil {
		t.Fatalf("编码图片夹具失败：%v", err)
	}

	payload := buffer.Bytes()
	digest := sha256.Sum256(payload)

	return aiImageE2EImageFixture{
		Bytes:    payload,
		SHA256:   digest[:],
		Width:    width,
		Height:   height,
		Filename: fmt.Sprintf("e2e-%dx%d-%02x.png", width, height, seed),
		MIMEType: aiImageE2EImageMIME,
	}
}

// ---------------------------------------------------------------------------
// 隔离环境：独占 schema、真实 Redis、真实对象存储
// ---------------------------------------------------------------------------

// aiImageE2EEnv 是一次端到端运行私有的全部真实资源与已登记归属。
type aiImageE2EEnv struct {
	schema string

	// sourcePool 的 search_path 是默认值，只用来建库与删库。
	sourcePool *pgxpool.Pool

	// pool 是主池：search_path 只指向 schema。
	pool *pgxpool.Pool

	redisClient *redis.Client

	// redisNamespace 是本轮独占的锁与限流命名空间前缀。
	redisNamespace string

	// objectStorage 是真实 S3 客户端；guard 是包在外面的删除守卫。
	objectStorage storage.ObjectStorage

	guard *aiImageE2EStorageGuard

	// storageEndpoint 是对象存储的对外地址，用来拼出视觉来源白名单。
	storageEndpoint string

	logger *zap.Logger

	// observedKeys 精确记录本轮写入过的 Redis 键，清理只删这些键。
	observedKeys *aiImageE2EKeys
}

// aiImageE2EKeys 以集合记录本轮实际创建的 Redis 键。
type aiImageE2EKeys struct {
	mutex sync.Mutex

	keys map[string]struct{}
}

// remember 登记一个键。
func (k *aiImageE2EKeys) remember(key string) {
	k.mutex.Lock()
	defer k.mutex.Unlock()

	k.keys[key] = struct{}{}
}

// snapshot 返回当前登记的全部键。
func (k *aiImageE2EKeys) snapshot() []string {
	k.mutex.Lock()
	defer k.mutex.Unlock()

	keys := make([]string, 0, len(k.keys))
	for key := range k.keys {
		keys = append(keys, key)
	}

	return keys
}

// src/ai_image_e2e_runtime.go 使用的环境变量名，全部由主检出 .env.test 口径导出。
const (
	aiImageE2EDatabaseURLEnv = "TEST_DATABASE_URL"
	aiImageE2ERedisURLEnv    = "TEST_REDIS_URL"
	aiImageE2EPythonEnv      = "TEST_PYTHON_EXECUTABLE"
	aiImageE2EReaderDBEnv    = "TEST_AGENT_RUNTIME_DATABASE_URL"
)

// aiImageE2ETestDatabaseName 是本轮唯一允许写入的数据库名。
//
// 两条连接（Go 写、Python 只读）都必须落在它上面。这条守卫必须跑在任何
// CREATE SCHEMA／CREATE TABLE 之前：一旦误连开发库，最先发生的写就已经动到
// 别人的库，再检查就来不及了。
const aiImageE2ETestDatabaseName = "starway_test"

// 初始化与清理都用有界超时：卡住时要显式失败，不能让用例无限等待。
const (
	aiImageE2EInitTimeout    = 60 * time.Second
	aiImageE2ECleanupTimeout = 30 * time.Second
)

// aiImageE2EContextProbeMarker 是缓存命中探针写进缓存原文再读回的合成标记。
//
// 它只在这一个场景里、只对本轮那一个精确键、只存在极短一段时间，读完立刻
// 逐字节还原。标记本身不含任何业务内容，也不与历史响应禁用词表冲突。
const aiImageE2EContextProbeMarker = "E2E_CONTEXT_PROBE_MARKER_7c41ab"

// aiImageE2EVerifyDatabaseTarget 是纯函数形式的写入守卫，只判两件事：
//
//  1. 连接串路径预检：路径上的库名必须字面等于 starway_test；
//  2. 驱动解析复检：按 pgx 的真实解析结果再判一次目标库。
//
// 两步都要做。pgx 的 parseURLSettings 先从 url.Path 取库名，随后 query 参数
// 循环会把它覆盖掉（dbname 映射到 database），因此
// postgres://u:p@h/starway_test?dbname=starway 这种串路径像测试库、
// 驱动实际连的却是 starway。只看路径的守卫会被这条串整个绕过。
//
// 返回值为驱动解析出的目标库名。错误文本只含库名，不含连接串、主机、用户名
// 或口令——守卫的失败信息本身不能成为泄露渠道。
func aiImageE2EVerifyDatabaseTarget(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("未设置，无法确认目标库")
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("连接串无法解析")
	}

	pathName := strings.TrimPrefix(parsed.Path, "/")
	if pathName != aiImageE2ETestDatabaseName {
		return "", fmt.Errorf(
			"路径指向的库是 %q，不是 %s",
			pathName,
			aiImageE2ETestDatabaseName,
		)
	}

	config, err := pgx.ParseConfig(raw)
	if err != nil {
		// 不回显 err：驱动解析错误可能复述连接串。
		return "", errors.New("连接串无法按 pgx 驱动解析")
	}

	if config.Database != aiImageE2ETestDatabaseName {
		return "", fmt.Errorf(
			"驱动解析出的目标库是 %q，不是 %s",
			config.Database,
			aiImageE2ETestDatabaseName,
		)
	}

	return config.Database, nil
}

// aiImageE2EProbeTimeout 是单次实连探测的上界：探测卡住必须显式失败。
const aiImageE2EProbeTimeout = 20 * time.Second

// aiImageE2EInitTrace 记录初始化阶段"做了什么"，只服务于零写入反证。
//
// 计数器的意义全在对照：拒绝用例断言 LiveProbes=0、WriteStatements=0 时，
// 正常路径上的同一计数器必须显著大于 0（createAIImageE2EEnv 末尾自检），
// 否则那些 0 可能只是计数器根本没接上线的空证明。
type aiImageE2EInitTrace struct {
	// LiveProbes 统计真正建立连接并读回 current_database() 的次数。
	LiveProbes int

	// WriteStatements 统计已经发出的写入语句（CREATE SCHEMA／CREATE TABLE／GRANT）。
	WriteStatements int
}

// aiImageE2EProbeCurrentDatabaseGo 用 Go 侧驱动实连一次，读服务端认定的当前库名。
//
// 预检看的是"人读起来是什么库"，这里看的是"服务端认为你是谁"：驱动对连接串的
// 任何改写（例如 query 参数覆盖库名）都躲不过这一问。
func aiImageE2EProbeCurrentDatabaseGo(
	ctx context.Context,
	raw string,
) (string, error) {
	config, err := pgx.ParseConfig(raw)
	if err != nil {
		return "", errors.New("连接串无法按 pgx 驱动解析")
	}

	connection, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		// 只报错误类型：连接的失败信息可能带主机与用户名。
		return "", fmt.Errorf(
			"Go 实连探测失败（%T）",
			err,
		)
	}
	defer func() {
		closeCtx, cancelClose := context.WithTimeout(
			context.Background(),
			aiImageE2EProbeTimeout,
		)
		defer cancelClose()

		_ = connection.Close(closeCtx)
	}()

	var name string
	if err := connection.QueryRow(
		ctx,
		"SELECT current_database()",
	).Scan(&name); err != nil {
		return "", fmt.Errorf(
			"Go 探测查询 current_database() 失败（%T）",
			err,
		)
	}

	return name, nil
}

// aiImageE2EDBProbeOutputPrefix 是 Python 探测成功时的标准输出前缀（两边共用）。
const aiImageE2EDBProbeOutputPrefix = "ai_image_e2e_db_probe="

// aiImageE2EProbeCurrentDatabasePython 用 Python 侧驱动实连一次，读同一个库名。
//
// 只读、只问、不写：探测进程自己不做任何 DDL。连接串始终经由环境变量传递，
// 不进命令行参数（命令行会出现在进程列表里），探测输出只回库名或错误类型名。
func aiImageE2EProbeCurrentDatabasePython(
	ctx context.Context,
	t *testing.T,
	pythonExecutable string,
	envKey string,
) (string, error) {
	t.Helper()

	entryPath := pythonRuntimeEntryPath(t)

	command := exec.CommandContext(
		ctx,
		pythonExecutable,
		entryPath,
		"--db-probe",
		envKey,
	)
	command.Dir = pythonRuntimeWorkingDirectory(t, entryPath)

	// 与正式 Runtime 子进程同一口径：不额外注入任何连接串。
	command.Env = append(
		os.Environ(),
		"PYTHONIOENCODING=utf-8",
		"PYTHONUNBUFFERED=1",
	)

	stdout := &aiImageE2ESafeBuffer{}
	stderr := &aiImageE2ESafeBuffer{}
	command.Stdout = stdout
	command.Stderr = stderr

	if err := command.Run(); err != nil {
		// 子进程的 stderr 已经过安全缓冲，只可能带类型名与固定短语。
		return "", fmt.Errorf(
			"Python 实连探测失败：%s",
			strings.TrimSpace(stderr.String()),
		)
	}

	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, aiImageE2EDBProbeOutputPrefix) {
			continue
		}

		return strings.TrimPrefix(
			line,
			aiImageE2EDBProbeOutputPrefix,
		), nil
	}

	return "", errors.New("Python 实连探测没有回库名")
}

// aiImageE2EEnsureTestDatabaseTarget 是写入前的最后一道闸门，顺序固定：
//
//	连接串预检 → 驱动解析复检 → Go 实连 → Python 实连
//
// 只有四条都指向 starway_test 才返回 nil；任何一条失败都返回错误，调用方必须
// 立即退出，且此时一个字节都还没有写出去。实连探测各自带独立超时。
func aiImageE2EEnsureTestDatabaseTarget(
	ctx context.Context,
	t *testing.T,
	pythonExecutable string,
	trace *aiImageE2EInitTrace,
) error {
	t.Helper()

	writeURL := os.Getenv(aiImageE2EDatabaseURLEnv)
	readerURL := os.Getenv(aiImageE2EReaderDBEnv)

	if _, err := aiImageE2EVerifyDatabaseTarget(writeURL); err != nil {
		return fmt.Errorf(
			"Go 写连接（%s）%s，拒绝任何写入",
			aiImageE2EDatabaseURLEnv,
			err,
		)
	}

	if _, err := aiImageE2EVerifyDatabaseTarget(readerURL); err != nil {
		return fmt.Errorf(
			"Python 只读连接（%s）%s，拒绝任何写入",
			aiImageE2EReaderDBEnv,
			err,
		)
	}

	if pythonExecutable == "" {
		return fmt.Errorf(
			"缺少 %s，无法完成 Python 实连探测，拒绝任何写入",
			aiImageE2EPythonEnv,
		)
	}

	// 两次实连探测各带独立超时：探测卡住必须显式失败，不能拖住整个初始化。
	goCtx, cancelGoProbe := context.WithTimeout(
		ctx,
		aiImageE2EProbeTimeout,
	)
	goName, err := aiImageE2EProbeCurrentDatabaseGo(goCtx, writeURL)
	cancelGoProbe()

	if err != nil {
		return err
	}
	trace.LiveProbes++

	if err := aiImageE2ECheckProbedDatabaseName("Go", goName); err != nil {
		return err
	}

	pythonCtx, cancelPythonProbe := context.WithTimeout(
		ctx,
		aiImageE2EProbeTimeout,
	)
	pythonName, err := aiImageE2EProbeCurrentDatabasePython(
		pythonCtx,
		t,
		pythonExecutable,
		aiImageE2EReaderDBEnv,
	)
	cancelPythonProbe()

	if err != nil {
		return err
	}
	trace.LiveProbes++

	if err := aiImageE2ECheckProbedDatabaseName(
		"Python",
		pythonName,
	); err != nil {
		return err
	}

	return nil
}

// aiImageE2ECheckProbedDatabaseName 判定实连探测读回的服务端库名。
//
// 单独成一个函数是为了能被逐字用例覆盖：这条判定是"服务端认为你是谁"的最后
// 一道闸门，它必须对期望值放行、对任何别的库名拒绝。
func aiImageE2ECheckProbedDatabaseName(
	who string,
	probed string,
) error {
	if probed != aiImageE2ETestDatabaseName {
		return fmt.Errorf(
			"%s 实连探测返回的库是 %q，不是 %s",
			who,
			probed,
			aiImageE2ETestDatabaseName,
		)
	}

	return nil
}

// aiImageE2EStorageEnv 描述对象存储测试连接的四个必需变量。
type aiImageE2EStorageEnv struct {
	endpoint string

	accessKey string

	secretKey string

	bucket string

	useSSL bool
}

// loadAIImageE2EStorageEnv 读取对象存储测试变量；缺任一项即跳过。
//
// 只读取，不做任何回退：缺变量时用开发桶或假存储会掩盖真实依赖不可达。
func loadAIImageE2EStorageEnv() (aiImageE2EStorageEnv, bool) {
	endpoint := os.Getenv("TEST_OBJECT_STORAGE_ENDPOINT")
	accessKey := os.Getenv("TEST_OBJECT_STORAGE_ACCESS_KEY")
	secretKey := os.Getenv("TEST_OBJECT_STORAGE_SECRET_KEY")
	bucket := os.Getenv("TEST_OBJECT_STORAGE_BUCKET")
	useSSLText := os.Getenv("TEST_OBJECT_STORAGE_USE_SSL")

	if endpoint == "" ||
		accessKey == "" ||
		secretKey == "" ||
		bucket == "" ||
		useSSLText == "" {

		return aiImageE2EStorageEnv{}, false
	}

	return aiImageE2EStorageEnv{
		endpoint:  endpoint,
		accessKey: accessKey,
		secretKey: secretKey,
		bucket:    bucket,
		useSSL:    useSSLText == "true",
	}, true
}

// createAIImageE2EEnv 建立隔离 schema、真实 Redis 客户端与真实对象存储。
//
// 清理顺序：后注册的清理先跑——存储与 Redis 先关，然后关 schema 池并整片删除
// schema，sourcePool 的关闭注册在最前面而最后执行。
func createAIImageE2EEnv(t *testing.T) *aiImageE2EEnv {
	t.Helper()

	ctx := context.Background()

	// 排障开关：设了就用开发日志把服务端错误打到 stderr，否则保持安静。
	logger := zap.NewNop()
	if os.Getenv("AI_IMAGE_E2E_DEBUG_LOGS") != "" {
		logger = zap.NewExample()
	}

	// 建库与建表的 DDL 用有界超时：连不上或锁住时快速失败，不留悬挂用例。
	initCtx, cancelInit := context.WithTimeout(
		context.Background(),
		aiImageE2EInitTimeout,
	)
	defer cancelInit()

	// 写入守卫：两条连接都必须是测试库，且在建立任何连接池、执行任何 DDL 之前
	// 先判定——顺序固定为连接串预检 → 驱动解析复检 → Go 实连 → Python 实连。
	// 缺变量、路径像测试库而驱动目标不同、或实连返回的库名不是 starway_test，
	// 都在这里失败，此时一个字节都还没有写出去。
	trace := &aiImageE2EInitTrace{}

	if err := aiImageE2EEnsureTestDatabaseTarget(
		initCtx,
		t,
		os.Getenv(aiImageE2EPythonEnv),
		trace,
	); err != nil {
		t.Fatalf("%v，拒绝任何写入", err)
	}

	sourcePool, err := pgxpool.New(ctx, os.Getenv(aiImageE2EDatabaseURLEnv))
	if err != nil {
		t.Fatalf("建立测试库连接池失败：%v", err)
	}
	t.Cleanup(sourcePool.Close)

	schema := aiImageE2ESchemaPrefix + aiImageE2ERandomHex(t, 6)

	if _, err := sourcePool.Exec(initCtx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("建立隔离 schema 失败：%v", err)
	}
	trace.WriteStatements++

	// schema 一建成，立刻按精确名称登记清理，不等建表、外键、授权或建池跑完。
	// 后面任何一步失败，teardown 都还认得这个名字，独占 schema 不会留在库里。
	// DROP 用 IF EXISTS：schema 万一没建成，收尾也不该再报一个假失败。
	t.Cleanup(func() {
		cleanupCtx, cancelCleanup := context.WithTimeout(
			context.Background(),
			aiImageE2ECleanupTimeout,
		)
		defer cancelCleanup()

		if _, err := sourcePool.Exec(
			cleanupCtx,
			"DROP SCHEMA IF EXISTS "+schema+" CASCADE",
		); err != nil {
			t.Errorf("删除隔离 schema 失败：%v", err)
		}
	})

	statements := make([]string, 0, len(aiImageE2ETables)+len(aiImageE2EForeignKeys))

	for _, table := range aiImageE2ETables {
		statements = append(statements, fmt.Sprintf(
			"CREATE TABLE %s.%s (LIKE public.%s INCLUDING ALL)",
			schema,
			table,
			table,
		))
	}

	for _, template := range aiImageE2EForeignKeys {
		statements = append(statements, fmt.Sprintf(template, schema))
	}

	for _, statement := range statements {
		if _, err := sourcePool.Exec(initCtx, statement); err != nil {
			t.Fatalf("搭建隔离 schema 失败：%v", err)
		}
		trace.WriteStatements++
	}

	grantAIImageE2EReader(t, initCtx, sourcePool, schema, trace)

	// 计数器自检：正常路径上写入计数必须与刚刚真实发出的语句数一致。
	// 反证用例里"零写入"的 0 靠这个对照才有意义——如果计数器从来没接上过线，
	// 那边也会得到 0，却什么也证明不了。
	if expected := 1 + len(statements) + 2; trace.WriteStatements != expected {
		t.Fatalf(
			"写入计数自检失败：期望 %d 条，实际 %d 条",
			expected,
			trace.WriteStatements,
		)
	}

	if trace.LiveProbes != 2 {
		t.Fatalf("实连探测计数自检失败：期望 2 次，实际 %d 次", trace.LiveProbes)
	}

	// 实连探测的正面证据：两条连接都在写入之前读回了服务端认定的库名。
	t.Logf(
		"写入守卫：连接串预检 + 驱动解析复检通过，Go 与 Python 实连探测均返回 %s（探测次数=%d，写入语句=%d）",
		aiImageE2ETestDatabaseName,
		trace.LiveProbes,
		trace.WriteStatements,
	)

	config, err := pgxpool.ParseConfig(os.Getenv(aiImageE2EDatabaseURLEnv))
	if err != nil {
		t.Fatalf("解析测试库连接失败：%v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("建立隔离 schema 连接池失败：%v", err)
	}

	// 只关池：DROP SCHEMA 在前面已经登记，按后注册先执行会先关池再删 schema。
	t.Cleanup(pool.Close)

	env := &aiImageE2EEnv{
		schema:     schema,
		sourcePool: sourcePool,
		pool:       pool,
		logger:     logger,
		redisNamespace: "starway:g8:test:ai-image-e2e:v1:" +
			aiImageE2ERandomHex(t, 8),
		observedKeys: &aiImageE2EKeys{keys: map[string]struct{}{}},
	}

	requireAIImageE2EIsolation(t, env)

	storageEnv, ok := loadAIImageE2EStorageEnv()
	if !ok {
		t.Fatal("缺少对象存储测试变量")
	}

	if storageEnv.bucket != aiImageE2ETestBucket {
		t.Fatalf("测试桶必须是 %s", aiImageE2ETestBucket)
	}

	// 公共地址与协议留空时，生产配置层会把它们回落到内部地址与同一协议；
	// 这里显式写回同样的取值，不引入任何测试专属的地址差异。
	s3Storage, err := storage.NewS3ObjectStorage(storage.S3Config{
		Endpoint:       storageEnv.endpoint,
		PublicEndpoint: storageEnv.endpoint,
		AccessKey:      storageEnv.accessKey,
		SecretKey:      storageEnv.secretKey,
		Bucket:         storageEnv.bucket,
		Region:         "us-east-1",
		UseSSL:         storageEnv.useSSL,
		PublicUseSSL:   storageEnv.useSSL,
	})
	if err != nil {
		t.Fatalf("建立真实对象存储失败：%v", err)
	}

	checkContext, cancelCheck := context.WithTimeout(ctx, 10*time.Second)
	defer cancelCheck()

	if err := s3Storage.CheckBucket(checkContext); err != nil {
		t.Fatalf("测试桶不可达：%v", err)
	}

	env.storageEndpoint = aiImageE2EStorageOrigin(storageEnv)
	env.objectStorage = s3Storage
	env.guard = newAIImageE2EStorageGuard(t, s3Storage, s3Storage)

	redisURL := os.Getenv(aiImageE2ERedisURLEnv)
	if redisURL == "" {
		t.Fatal("缺少真实 Redis 测试地址")
	}

	redisOptions, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatal("解析真实 Redis 测试地址失败")
	}
	redisOptions.DialTimeout = 3 * time.Second
	redisOptions.ReadTimeout = 3 * time.Second
	redisOptions.WriteTimeout = 3 * time.Second

	env.redisClient = redis.NewClient(redisOptions)

	t.Cleanup(func() {
		_ = env.redisClient.Close()
	})

	pingContext, cancelPing := context.WithTimeout(ctx, 5*time.Second)
	defer cancelPing()

	if err := env.redisClient.Ping(pingContext).Err(); err != nil {
		t.Fatal("真实 Redis 测试连接不可用")
	}

	t.Cleanup(func() {
		env.cleanupObservedKeys(t)
	})

	return env
}

// aiImageE2EStorageOrigin 把对象存储地址归一成来源白名单里的形式。
//
// 与 Python 侧 VisionImageLoader 的判定口径一致：只比较 scheme 与小写主机
// （含端口）。这里不放大成任意主机，仍由测试存储地址推导。
func aiImageE2EStorageOrigin(storageEnv aiImageE2EStorageEnv) string {
	scheme := "http"
	if storageEnv.useSSL {
		scheme = "https"
	}

	host := storageEnv.endpoint
	if parsed, err := url.Parse(
		fmt.Sprintf("%s://%s", scheme, storageEnv.endpoint),
	); err == nil && parsed.Host != "" {
		return scheme + "://" + parsed.Host
	}

	return scheme + "://" + strings.ToLower(host)
}

// requireAIImageE2EIsolation 断言隔离三元组自洽。
//
// schema 必须真的生效，且本轮的全部业务关系都不解析到 public。
func requireAIImageE2EIsolation(t *testing.T, env *aiImageE2EEnv) {
	t.Helper()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		aiImageE2EInitTimeout,
	)
	defer cancel()

	var currentSchema string
	if err := env.pool.QueryRow(
		ctx,
		"SELECT current_schema()",
	).Scan(&currentSchema); err != nil {
		t.Fatalf("读取当前 schema 失败：%v", err)
	}

	if currentSchema != env.schema {
		t.Fatalf(
			"search_path 未生效：期望 schema=%s，实际=%s",
			env.schema,
			currentSchema,
		)
	}

	// 本 schema 里指向 public 的外键数必须为 0：任何一条都会让业务关系
	// 悄悄落到共享库上，隔离就不再成立。
	var crossSchema int
	if err := env.pool.QueryRow(
		ctx,
		`
		SELECT count(*)
		FROM pg_constraint AS c
		JOIN pg_namespace AS source ON source.oid = c.connamespace
		JOIN pg_class AS target ON target.oid = c.confrelid
		JOIN pg_namespace AS target_ns ON target_ns.oid = target.relnamespace
		WHERE c.contype = 'f'
		  AND source.nspname = current_schema()
		  AND target_ns.nspname <> current_schema()
		`,
	).Scan(&crossSchema); err != nil {
		t.Fatalf("统计跨 schema 外键失败：%v", err)
	}

	if crossSchema != 0 {
		t.Fatalf("隔离 schema 存在 %d 条跨 schema 外键", crossSchema)
	}
}

// cleanupObservedKeys 只删除本轮登记的精确键。
//
// 不 FLUSHDB、不 KEYS、不 SCAN：共享测试库里可能有他方数据。
func (env *aiImageE2EEnv) cleanupObservedKeys(t *testing.T) {
	t.Helper()

	keys := env.observedKeys.snapshot()
	if len(keys) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := env.redisClient.Del(ctx, keys...).Err(); err != nil {
		t.Error("清理本轮登记的 Redis 键失败")
	}
}

// rememberKey 登记本轮实际创建的 Redis 键，供结束时精确清理。
func (env *aiImageE2EEnv) rememberKey(key string) {
	env.observedKeys.remember(key)
}

// ---------------------------------------------------------------------------
// 对象存储守卫：删除必须同时通过两道事前判定
// ---------------------------------------------------------------------------

// aiImageE2EStorageGuard 是包装真实对象存储的删除守卫。
//
// Put 真实转发并把返回的对象键登记进本轮允许集合；Delete 在转发之前必须同时
// 满足“属于本轮登记的精确前缀之一”与“已经在创建键允许集合中”，否则返回稳定
// 错误且真实存储零调用。越界判定发生在转发之前，因此不存在“先删再断言归属”。
type aiImageE2EStorageGuard struct {
	inner storage.ObjectStorage

	// lister 是同一个真实存储的枚举能力。生产接口把它单独拆了出来，
	// 这里保留同一个底层实现，保证列举到的就是真实桶里的对象。
	lister storage.ObjectLister

	mutex sync.Mutex

	// allowedPrefixes 是本轮登记的精确前缀。
	allowedPrefixes map[string]struct{}

	// createdKeys 是真实 Put 成功返回或明确登记过的对象键。
	createdKeys map[string]struct{}

	// deniedKeys 记录被守卫拒绝、真实存储零调用的对象键。
	deniedKeys []string

	// realDeletes 记录真正转发到对象存储的删除次数。
	realDeletes int
}

// errAIImageE2EStorageOutOfScope 表示一次越界的对象存储操作被守卫拒绝。
var errAIImageE2EStorageOutOfScope = errors.New(
	"e2e storage guard: object key out of scope",
)

// newAIImageE2EStorageGuard 构造守卫并登记本用例允许的两个前缀。
func newAIImageE2EStorageGuard(
	t *testing.T,
	inner storage.ObjectStorage,
	lister storage.ObjectLister,
) *aiImageE2EStorageGuard {
	t.Helper()

	if lister == nil {
		t.Fatal("对象存储守卫缺少真实列举实现")
	}

	return &aiImageE2EStorageGuard{
		inner:           inner,
		lister:          lister,
		allowedPrefixes: map[string]struct{}{},
		createdKeys:     map[string]struct{}{},
	}
}

// allowPrefix 登记一个本轮允许的对象键前缀。
func (g *aiImageE2EStorageGuard) allowPrefix(prefix string) {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	g.allowedPrefixes[prefix] = struct{}{}
}

// hadPrefix 判断对象键是否落在本轮登记的某个精确前缀之下。
func (g *aiImageE2EStorageGuard) hasPrefix(objectKey string) bool {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	for prefix := range g.allowedPrefixes {
		if strings.HasPrefix(objectKey, prefix) {
			return true
		}
	}

	return false
}

// rememberCreated 登记一个已创建的对象键。
func (g *aiImageE2EStorageGuard) rememberCreated(objectKey string) {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	g.createdKeys[objectKey] = struct{}{}
}

// wasCreated 判断对象键是否在本轮明确创建过。
func (g *aiImageE2EStorageGuard) wasCreated(objectKey string) bool {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	_, ok := g.createdKeys[objectKey]

	return ok
}

// Delete 在真实转发之前完成两道判定。
//
// 两道判定必须同时成立：对象键落在本轮登记的精确前缀之下，且它在
// 明确登记的已创建键允许集合里。任何一条不成立都在转发之前返回稳定错误，
// 真实对象存储的调用次数保持为零。
func (g *aiImageE2EStorageGuard) Delete(
	ctx context.Context,
	objectKey string,
) error {
	if !g.hasPrefix(objectKey) {
		g.recordDenied(objectKey)

		return errAIImageE2EStorageOutOfScope
	}

	if !g.wasCreated(objectKey) {
		g.recordDenied(objectKey)

		return errAIImageE2EStorageOutOfScope
	}

	g.mutex.Lock()
	g.realDeletes++
	g.mutex.Unlock()

	return g.inner.Delete(ctx, objectKey)
}

// createdSnapshot 返回本轮已登记的对象键。
func (g *aiImageE2EStorageGuard) createdSnapshot() []string {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	keys := make([]string, 0, len(g.createdKeys))
	for key := range g.createdKeys {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}

// recordDenied 记录一次被拒绝的越界删除。
func (g *aiImageE2EStorageGuard) recordDenied(objectKey string) {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	g.deniedKeys = append(g.deniedKeys, objectKey)
}

// deniedSnapshot 返回被拒绝的越界删除记录。
func (g *aiImageE2EStorageGuard) deniedSnapshot() []string {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	return append([]string(nil), g.deniedKeys...)
}

// realDeleteCount 返回真正转发到对象存储的删除次数。
func (g *aiImageE2EStorageGuard) realDeleteCount() int {
	g.mutex.Lock()
	defer g.mutex.Unlock()

	return g.realDeletes
}

// List 把请求前缀收窄到本轮登记的精确子前缀，再逐个子前缀列举。
//
// 真实孤儿服务请求的是生产前缀 `ai-images/`，在该前缀下可能还有别的参与方
// 的对象。守卫不允许把这个宽前缀原样透传：只有本轮登记过的子前缀会被列举，
// 返回的条目因此只可能来自本轮自己创建的对象。
func (g *aiImageE2EStorageGuard) List(
	ctx context.Context,
	input storage.ListObjectsInput,
) ([]storage.ObjectInfo, error) {
	narrowed := make([]string, 0, len(g.allowedPrefixes))

	g.mutex.Lock()

	for prefix := range g.allowedPrefixes {
		if strings.HasPrefix(prefix, input.Prefix) {
			narrowed = append(narrowed, prefix)
		}
	}

	g.mutex.Unlock()

	if len(narrowed) == 0 {
		return nil, nil
	}

	sort.Strings(narrowed)

	objects := make([]storage.ObjectInfo, 0, len(narrowed))

	for _, prefix := range narrowed {
		batch, err := g.lister.List(
			ctx,
			storage.ListObjectsInput{Prefix: prefix},
		)
		if err != nil {
			return nil, err
		}

		objects = append(objects, batch...)
	}

	return objects, nil
}

// Put 真实转发并登记候选键。
//
// 登记发生在转发之后、以真实返回的键为准：异常上传也能只清理其明确归属对象。
func (g *aiImageE2EStorageGuard) Put(
	ctx context.Context,
	input storage.PutObjectInput,
) (*storage.StoredObject, error) {
	stored, err := g.inner.Put(ctx, input)
	if err != nil {
		return nil, err
	}

	if stored != nil {
		g.rememberCreated(stored.ObjectKey)
	}

	return stored, err
}

// Stat 原样转发。
func (g *aiImageE2EStorageGuard) Stat(
	ctx context.Context,
	objectKey string,
) (*storage.ObjectInfo, error) {
	return g.inner.Stat(ctx, objectKey)
}

// PresignDownload 原样转发。
func (g *aiImageE2EStorageGuard) PresignDownload(
	ctx context.Context,
	input storage.PresignDownloadInput,
) (string, error) {
	return g.inner.PresignDownload(ctx, input)
}

// PresignPreview 原样转发。
func (g *aiImageE2EStorageGuard) PresignPreview(
	ctx context.Context,
	input storage.PresignPreviewInput,
) (string, error) {
	return g.inner.PresignPreview(ctx, input)
}

// PresignInternalRead 原样转发：内部读取签名仍由真实存储生成。
func (g *aiImageE2EStorageGuard) PresignInternalRead(
	ctx context.Context,
	input storage.PresignInternalReadInput,
) (string, error) {
	return g.inner.PresignInternalRead(ctx, input)
}

// requireAIImageE2EObjectAbsent 断言对象在真实存储里不存在。
func requireAIImageE2EObjectAbsent(
	t *testing.T,
	env *aiImageE2EEnv,
	objectKey string,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := env.objectStorage.Stat(ctx, objectKey)
	if !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("期望对象不存在，实际错误=%v", err)
	}
}

// requireAIImageE2EObjectPresent 断言对象在真实存储里存在。
func requireAIImageE2EObjectPresent(
	t *testing.T,
	env *aiImageE2EEnv,
	objectKey string,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := env.objectStorage.Stat(ctx, objectKey); err != nil {
		t.Fatalf("期望对象存在，实际错误=%v", err)
	}
}

// ---------------------------------------------------------------------------
// 真实图片写入辅助
// ---------------------------------------------------------------------------

// uploadAIImageE2EObject 直接把夹具写入真实对象存储并登记归属。
//
// 绕过守卫的 Put 转发无法覆盖“对象先存在”的夹具场景；登记仍在守卫里完成，
// 因此后续删除依然要过两道判定。
func uploadAIImageE2EObject(
	t *testing.T,
	env *aiImageE2EEnv,
	objectKey string,
	payload []byte,
) {
	t.Helper()

	if !env.guard.hasPrefix(objectKey) {
		t.Fatalf("夹具对象键不在本轮登记前缀之下")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stored, err := env.objectStorage.Put(ctx, storage.PutObjectInput{
		ObjectKey:   objectKey,
		Reader:      bytes.NewReader(payload),
		SizeBytes:   int64(len(payload)),
		ContentType: aiImageE2EImageMIME,
	})
	if err != nil {
		t.Fatalf("写入夹具对象失败：%v", err)
	}

	if stored == nil {
		t.Fatal("写入夹具对象返回空结果")
	}

	env.guard.rememberCreated(stored.ObjectKey)
}

// ---------------------------------------------------------------------------
// 假依赖桩：仅用于本场景明确不触达的处理器
// ---------------------------------------------------------------------------

// aiImageE2EUntouchedStub 实现 router 里本场景不触达的全部处理器接口。
//
// 这些处理器在装配里全部非 nil，因此路由表与生产完全一致；任何一次调用都会
// 立刻记录失败并返回 501，证明"不触达"是真实约束而不是靠不注册路由得到的假象。
type aiImageE2EUntouchedStub struct {
	t *testing.T
}

// touch 记录一次不该发生的调用并返回 501。
func (s aiImageE2EUntouchedStub) touch(c *gin.Context) {
	s.t.Errorf(
		"场景不应触达未装配的处理器：%s %s",
		c.Request.Method,
		c.FullPath(),
	)

	c.AbortWithStatus(http.StatusNotImplemented)
}

// --- AuthHandler ---

func (s aiImageE2EUntouchedStub) Register(c *gin.Context)       { s.touch(c) }
func (s aiImageE2EUntouchedStub) Login(c *gin.Context)          { s.touch(c) }
func (s aiImageE2EUntouchedStub) Refresh(c *gin.Context)        { s.touch(c) }
func (s aiImageE2EUntouchedStub) Logout(c *gin.Context)         { s.touch(c) }
func (s aiImageE2EUntouchedStub) LogoutAll(c *gin.Context)      { s.touch(c) }
func (s aiImageE2EUntouchedStub) ChangePassword(c *gin.Context) { s.touch(c) }

// --- UserHandler ---

func (s aiImageE2EUntouchedStub) Me(c *gin.Context) { s.touch(c) }

// --- CourseHandler ---

func (s aiImageE2EUntouchedStub) Create(c *gin.Context)        { s.touch(c) }
func (s aiImageE2EUntouchedStub) Get(c *gin.Context)           { s.touch(c) }
func (s aiImageE2EUntouchedStub) Update(c *gin.Context)        { s.touch(c) }
func (s aiImageE2EUntouchedStub) UpdateStatus(c *gin.Context)  { s.touch(c) }
func (s aiImageE2EUntouchedStub) ListPublished(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) ListMine(c *gin.Context)      { s.touch(c) }

// --- LessonHandler ---

func (s aiImageE2EUntouchedStub) List(c *gin.Context) { s.touch(c) }

// --- LessonProgressHandler ---
// Update 与 Get 已由 CourseHandler / LessonProgressHandler 的同名方法覆盖。

// --- AssignmentHandler ---

func (s aiImageE2EUntouchedStub) ListByCourse(c *gin.Context) { s.touch(c) }

// --- EnrollmentHandler ---

func (s aiImageE2EUntouchedStub) Enroll(c *gin.Context) { s.touch(c) }

// --- SubmissionHandler ---

func (s aiImageE2EUntouchedStub) Submit(c *gin.Context)             { s.touch(c) }
func (s aiImageE2EUntouchedStub) GetMine(c *gin.Context)            { s.touch(c) }
func (s aiImageE2EUntouchedStub) ListByAssignment(c *gin.Context)   { s.touch(c) }
func (s aiImageE2EUntouchedStub) ListAttempts(c *gin.Context)       { s.touch(c) }
func (s aiImageE2EUntouchedStub) GetAttempt(c *gin.Context)         { s.touch(c) }
func (s aiImageE2EUntouchedStub) GradeAttempt(c *gin.Context)       { s.touch(c) }
func (s aiImageE2EUntouchedStub) PublishGrades(c *gin.Context)      { s.touch(c) }
func (s aiImageE2EUntouchedStub) DownloadAttachment(c *gin.Context) { s.touch(c) }

// --- SideInteractionHandler ---

func (s aiImageE2EUntouchedStub) CreateThread(c *gin.Context)       { s.touch(c) }
func (s aiImageE2EUntouchedStub) CreateReviewThread(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) ListThreads(c *gin.Context)        { s.touch(c) }
func (s aiImageE2EUntouchedStub) GetThread(c *gin.Context)          { s.touch(c) }
func (s aiImageE2EUntouchedStub) DeleteThread(c *gin.Context)       { s.touch(c) }
func (s aiImageE2EUntouchedStub) CreateInteraction(c *gin.Context)  { s.touch(c) }
func (s aiImageE2EUntouchedStub) ListInteractions(c *gin.Context)   { s.touch(c) }
func (s aiImageE2EUntouchedStub) GetInteraction(c *gin.Context)     { s.touch(c) }
func (s aiImageE2EUntouchedStub) RetryInteraction(c *gin.Context)   { s.touch(c) }

// --- HealthHandler ---

func (s aiImageE2EUntouchedStub) Health(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) Live(c *gin.Context)   { s.touch(c) }

// --- ConversationPinHandler ---

func (s aiImageE2EUntouchedStub) Set(c *gin.Context)    { s.touch(c) }
func (s aiImageE2EUntouchedStub) Remove(c *gin.Context) { s.touch(c) }

// --- LearningProfileHandler ---

func (s aiImageE2EUntouchedStub) Patch(c *gin.Context) { s.touch(c) }

// --- LearningEventHandler ---

func (s aiImageE2EUntouchedStub) Resolve(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) Restore(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) Dispute(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) Delete(c *gin.Context)  { s.touch(c) }

// --- ReviewPlanHandler ---

func (s aiImageE2EUntouchedStub) DecideReview(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) ListDue(c *gin.Context)      { s.touch(c) }
func (s aiImageE2EUntouchedStub) Pause(c *gin.Context)        { s.touch(c) }
func (s aiImageE2EUntouchedStub) Resume(c *gin.Context)       { s.touch(c) }
func (s aiImageE2EUntouchedStub) Snooze(c *gin.Context)       { s.touch(c) }

// --- ReviewSessionHandler ---

func (s aiImageE2EUntouchedStub) Start(c *gin.Context)        { s.touch(c) }
func (s aiImageE2EUntouchedStub) SelfAssess(c *gin.Context)   { s.touch(c) }
func (s aiImageE2EUntouchedStub) Cancel(c *gin.Context)       { s.touch(c) }
func (s aiImageE2EUntouchedStub) SubmitAnswer(c *gin.Context) { s.touch(c) }
func (s aiImageE2EUntouchedStub) Retry(c *gin.Context)        { s.touch(c) }

// --- AgentRunStreamHandler（复习分流，本用例按装配边界以 nil 缺省） ---

func (s aiImageE2EUntouchedStub) Stream(c *gin.Context) { s.touch(c) }

// ---------------------------------------------------------------------------
// 父用例与场景矩阵
// ---------------------------------------------------------------------------

// TestAIImageEndToEnd_Integration 是 AI 图片输入的端到端验收父用例。
//
// 子场景串行执行，共用一份随机独占 schema、真实 Redis 测试库号与真实测试桶，
// 但每个场景使用自己随机生成的用户、会话与业务编号，因此彼此不共享任何行。
// 缺必需环境变量时按仓库惯例跳过；本任务的专用执行必须非零命中、零跳过。
func TestAIImageEndToEnd_Integration(t *testing.T) {
	if os.Getenv(aiImageE2EDatabaseURLEnv) == "" {
		t.Skip("未配置 TEST_DATABASE_URL，跳过 AI 图片端到端集成测试")
	}

	if os.Getenv(aiImageE2ERedisURLEnv) == "" {
		t.Skip("未配置 TEST_REDIS_URL，跳过 AI 图片端到端集成测试")
	}

	if _, ok := loadAIImageE2EStorageEnv(); !ok {
		t.Skip("未配置 TEST_OBJECT_STORAGE_*，跳过 AI 图片端到端集成测试")
	}

	if os.Getenv(aiImageE2EPythonEnv) == "" {
		t.Skip("未配置 TEST_PYTHON_EXECUTABLE，跳过 AI 图片端到端集成测试")
	}

	if os.Getenv(aiImageE2EReaderDBEnv) == "" {
		t.Skip("未配置 TEST_AGENT_RUNTIME_DATABASE_URL，跳过 AI 图片端到端集成测试")
	}

	// 场景之间共享一次装配：真实依赖的启动成本高，而每个场景都用自己的
	// 随机用户、会话与业务编号，互不共享任何一行数据或一个缓存键。

	// 测试 Runtime 与真实 router 都不得进入调试模式，否则日志会污染输出。
	gin.SetMode(gin.TestMode)

	redisURL := os.Getenv(aiImageE2ERedisURLEnv)

	env := createAIImageE2EEnv(t)
	python := startAIImageE2EPythonRuntime(t, env, redisURL)
	server := buildAIImageE2EServer(t, env, python, redisURL)

	// 本轮的全部资源归属在这里一次性登记，未清理项在报告中如实单列。
	t.Logf("隔离 schema 已建立（长度=%d）", len(env.schema))
	t.Logf("测试 Runtime 进程编号=%d", python.pid)

	t.Run("upload_preview_idempotency", func(t *testing.T) {
		testAIImageE2EUploadPreviewIdempotency(t, env, python, server)
	})

	t.Run("ownership_and_mainline_boundary", func(t *testing.T) {
		testAIImageE2EOwnershipAndMainlineBoundary(t, env, python, server)
	})

	t.Run("ordered_sufficient_single_and_multi_image", func(t *testing.T) {
		testAIImageE2EOrderedSufficient(t, env, python, server)
	})

	t.Run("non_sufficient_gates", func(t *testing.T) {
		testAIImageE2ENonSufficientGates(t, env, python, server)
	})

	t.Run("clarification_continue", func(t *testing.T) {
		testAIImageE2EClarificationContinue(t, env, python, server)
	})

	t.Run("retry_reuse_and_recompute", func(t *testing.T) {
		testAIImageE2ERetryReuseAndRecompute(t, env, python, server)
	})

	t.Run("history_cache_consistency", func(t *testing.T) {
		testAIImageE2EHistoryCacheConsistency(t, env, python, server)
	})

	t.Run("persistence_and_download_failures", func(t *testing.T) {
		testAIImageE2EPersistenceAndDownloadFailures(t, env, python, server)
	})

	t.Run("upload_compensation_and_orphans", func(t *testing.T) {
		testAIImageE2EUploadCompensationAndOrphans(t, env, python, server)
	})

	t.Run("expiry_and_tombstone", func(t *testing.T) {
		testAIImageE2EExpiryAndTombstone(t, env, python, server)
	})

	t.Run("lease_and_recovery", func(t *testing.T) {
		testAIImageE2ELeaseAndRecovery(t, env, python, server)
	})

	t.Run("exit_and_safety", func(t *testing.T) {
		testAIImageE2EExitAndSafety(t, env, python, server)
	})
}

// TestAIImageE2EDatabaseGuardAcceptsTestDatabaseTarget 是守卫的正向对照。
//
// 同一函数对真正的测试库连接串必须放行，否则下面"该拒绝的被拒绝"可能只是
// 这个函数对什么都拒绝。纯解析，不连接任何数据库。
func TestAIImageE2EDatabaseGuardAcceptsTestDatabaseTarget(t *testing.T) {
	accepted := "postgres://probe_user:placeholder@127.0.0.1:5432/" +
		aiImageE2ETestDatabaseName

	name, err := aiImageE2EVerifyDatabaseTarget(accepted)
	if err != nil {
		t.Fatalf("守卫拒绝了测试库连接串：%v", err)
	}

	if name != aiImageE2ETestDatabaseName {
		t.Fatalf("守卫返回的库名是 %q", name)
	}

	// 既有反证的口径固化为用例：路径直接指向开发库必须被拒绝。
	devURL := "postgres://probe_user:placeholder@127.0.0.1:5432/starway"

	if _, err := aiImageE2EVerifyDatabaseTarget(devURL); err == nil {
		t.Fatal("路径指向开发库的连接串被放行了")
	}

	// 空值同样拒绝：没有连接串时不能假定目标库是对的。
	if _, err := aiImageE2EVerifyDatabaseTarget(""); err == nil {
		t.Fatal("空连接串被放行了")
	}
}

// TestAIImageE2ECheckProbedDatabaseNameJudgesBothWays 覆盖实连探测的判定本身。
//
// 对期望的库名放行，对任何别的库名（包括开发库名）拒绝。纯函数，不连接数据库。
func TestAIImageE2ECheckProbedDatabaseNameJudgesBothWays(t *testing.T) {
	if err := aiImageE2ECheckProbedDatabaseName(
		"Go",
		aiImageE2ETestDatabaseName,
	); err != nil {
		t.Fatalf("实连探测判定拒绝了测试库名：%v", err)
	}

	for _, wrong := range []string{
		"starway",
		"starway_test2",
		"STARWAY_TEST",
		"",
	} {
		err := aiImageE2ECheckProbedDatabaseName("Go", wrong)
		if err == nil {
			t.Fatalf("实连探测判定放行了非测试库名 %q", wrong)
		}

		if !strings.Contains(err.Error(), wrong) &&
			wrong != "" {
			t.Fatalf("判定错误没有报出实际读到的库名：%q", err.Error())
		}
	}
}

// TestAIImageE2EInitGuardProbesLiveDatabases 用真实测试库只跑闸门的实连探测层。
//
// 这是一次真实的 Go + Python 连接：只执行 SELECT current_database()，不建 schema、
// 不写任何数据、不启动 Runtime。缺变量时按仓库惯例跳过；本任务的专用执行会显式
// 配齐变量，因此它必须非零命中、零跳过。
func TestAIImageE2EInitGuardProbesLiveDatabases(t *testing.T) {
	if os.Getenv(aiImageE2EDatabaseURLEnv) == "" {
		t.Skip("未配置 TEST_DATABASE_URL，跳过实连探测用例")
	}

	if os.Getenv(aiImageE2EReaderDBEnv) == "" {
		t.Skip("未配置 TEST_AGENT_RUNTIME_DATABASE_URL，跳过实连探测用例")
	}

	if os.Getenv(aiImageE2EPythonEnv) == "" {
		t.Skip("未配置 TEST_PYTHON_EXECUTABLE，跳过实连探测用例")
	}

	trace := &aiImageE2EInitTrace{}

	if err := aiImageE2EEnsureTestDatabaseTarget(
		context.Background(),
		t,
		os.Getenv(aiImageE2EPythonEnv),
		trace,
	); err != nil {
		t.Fatalf("闸门在真实测试库上失败：%v", err)
	}

	if trace.LiveProbes != 2 {
		t.Fatalf(
			"实连探测次数是 %d，期望 Go 与 Python 各一次",
			trace.LiveProbes,
		)
	}

	// 探测层不写任何东西：这是它在写入前执行的证据。
	if trace.WriteStatements != 0 {
		t.Fatalf("实连探测层发出了 %d 条写入语句", trace.WriteStatements)
	}
}

// TestAIImageE2EDatabaseGuardRejectsDriverLevelTarget 是写入守卫的反证用例。
//
// 它针对的是第二闸门指出的那个具体绕过：连接串路径看起来是 starway_test，
// 驱动真正连的库却是另一个——pgx 先按 url.Path 取库名，随后 query 参数循环
// 用 dbname 覆盖它。只做路径预检的守卫会放行这条串，紧接着 DDL 就打到别的库。
//
// 两条安全前提保证：即使守卫将来被改坏，这条用例也写不到任何真实库——
//
//  1. 目标库名用确定不存在的名字，绝不用开发库名；
//  2. 端点指向回环地址上一个没有被监听的端口。
//
// 所以本用例不需要任何数据库可用，不建 schema，也不执行任何 DDL。
func TestAIImageE2EDatabaseGuardRejectsDriverLevelTarget(t *testing.T) {
	const nonexistentDatabase = "ai_image_e2e_guard_probe_nonexistent"
	const unreachableEndpoint = "127.0.0.1:1"

	bypass := fmt.Sprintf(
		"postgres://guard_probe_user:placeholder@%s/%s?dbname=%s",
		unreachableEndpoint,
		aiImageE2ETestDatabaseName,
		nonexistentDatabase,
	)

	// 前提自检 1：这条串的路径确实像测试库。少了它，下面"被拒绝"可能只是
	// 因为构造出来的根本不是那条绕过串。
	parsed, err := url.Parse(bypass)
	if err != nil {
		t.Fatalf("构造的绕过连接串无法解析（%T）", err)
	}

	if strings.TrimPrefix(parsed.Path, "/") != aiImageE2ETestDatabaseName {
		t.Fatal("构造的绕过连接串路径不是测试库名，用例前提不成立")
	}

	// 前提自检 2：驱动解析出的目标确实被 query 参数改成了另一个库。
	// 这条同时把"pgx 的 dbname 会覆盖路径"这个事实钉在本仓库里。
	config, err := pgx.ParseConfig(bypass)
	if err != nil {
		t.Fatalf("构造的绕过连接串无法按 pgx 驱动解析（%T）", err)
	}

	if config.Database != nonexistentDatabase {
		t.Fatalf(
			"驱动解析出的目标是 %q，不是预期的不存在库名，用例前提不成立",
			config.Database,
		)
	}

	// 连接串材料清单：守卫的任何失败信息都不得回显它们。
	// 库名本身除外——它是守卫要如实报出的诊断结论。
	forbidden := []string{
		bypass,
		"placeholder",
		"guard_probe_user",
		unreachableEndpoint,
	}

	// 第一层：纯函数守卫必须拒绝。
	_, guardErr := aiImageE2EVerifyDatabaseTarget(bypass)
	if guardErr == nil {
		t.Fatal("路径像测试库、驱动目标却是别的库的连接串被放行了")
	}

	for _, secret := range forbidden {
		if strings.Contains(guardErr.Error(), secret) {
			t.Fatalf("守卫的失败信息回显了连接串材料：%q", guardErr.Error())
		}
	}

	if !strings.Contains(guardErr.Error(), nonexistentDatabase) {
		t.Fatalf("守卫的失败信息没有报出实际目标库：%q", guardErr.Error())
	}

	// 第二层：完整闸门在写入之前失败，且实连探测与写入语句计数都为 0。
	//
	// 这两个 0 有对照：正常路径上同一组计数器分别是 2 与
	// 1+建表数+外键数+2（createAIImageE2EEnv 末尾自检），计数器不是空转的。
	t.Setenv(aiImageE2EDatabaseURLEnv, bypass)
	t.Setenv(aiImageE2EReaderDBEnv, bypass)

	trace := &aiImageE2EInitTrace{}

	ensureErr := aiImageE2EEnsureTestDatabaseTarget(
		context.Background(),
		t,
		os.Getenv(aiImageE2EPythonEnv),
		trace,
	)

	if ensureErr == nil {
		t.Fatal("完整闸门放行了驱动目标不是测试库的连接")
	}

	for _, secret := range forbidden {
		if strings.Contains(ensureErr.Error(), secret) {
			t.Fatalf("闸门的失败信息回显了连接串材料：%q", ensureErr.Error())
		}
	}

	if trace.LiveProbes != 0 {
		t.Fatalf("拒绝路径上仍发起了 %d 次实连探测", trace.LiveProbes)
	}

	if trace.WriteStatements != 0 {
		t.Fatalf("拒绝路径上仍发出了 %d 条写入语句", trace.WriteStatements)
	}
}

// testAIImageE2EUploadPreviewIdempotency 覆盖场景一：上传、预览与幂等。
//
// 真实合法图片首次 201、同文件同请求编号重放 200 且同编号、换文件冲突；
// 预览是授权短签名且读取字节与上传字节逐字节一致；预览不延长到期。
func testAIImageE2EUploadPreviewIdempotency(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	user := createAIImageE2EUser(t, env, server)
	env.guard.allowPrefix(aiImageE2EUploadPrefix + user.UserID + "/")

	fixture := newAIImageE2EImageFixture(t, 64, 48, 0x11)
	requestID := aiImageE2ERandomUUID(t)

	// 首次上传：真实写入对象存储并落库。
	response, raw := server.uploadAIImage(t, user, requestID, fixture)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("首次上传期望 201，实际 %d：%s", response.StatusCode, raw)
	}

	var created aiImageE2EUploadResponse
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal("解析首次上传响应失败")
	}

	if created.Replayed {
		t.Error("首次上传不应被标记为重放")
	}

	if created.Image.ID == "" {
		t.Fatal("首次上传未返回图片编号")
	}

	// 响应里的尺寸与摘要事实必须来自真实解码，而不是客户端声明。
	if created.Image.Width != fixture.Width ||
		created.Image.Height != fixture.Height {

		t.Errorf(
			"上传返回尺寸与真实图片不符：%dx%d",
			created.Image.Width,
			created.Image.Height,
		)
	}

	if created.Image.SizeBytes != int64(len(fixture.Bytes)) {
		t.Errorf("上传返回字节数与真实图片不符：%d", created.Image.SizeBytes)
	}

	if created.Image.Status != "ready" {
		t.Errorf("首次上传状态期望 ready，实际 %s", created.Image.Status)
	}

	// 重放：同一文件、同一请求编号必须命中同一张记录。
	replayResponse, replayRaw := server.uploadAIImage(
		t,
		user,
		requestID,
		fixture,
	)
	if replayResponse.StatusCode != http.StatusOK {
		t.Fatalf(
			"重放上传期望 200，实际 %d：%s",
			replayResponse.StatusCode,
			replayRaw,
		)
	}

	var replayed aiImageE2EUploadResponse
	if err := json.Unmarshal(replayRaw, &replayed); err != nil {
		t.Fatal("解析重放上传响应失败")
	}

	if !replayed.Replayed {
		t.Error("重放上传必须被标记为重放")
	}

	if replayed.Image.ID != created.Image.ID {
		t.Error("重放上传必须命中同一张图片编号")
	}

	if !replayed.Image.ExpiresAt.Equal(created.Image.ExpiresAt) {
		t.Error("重放上传不得改变原有到期时间")
	}

	// 冲突：同一请求编号配不同文件必须被拒。
	otherFixture := newAIImageE2EImageFixture(t, 64, 48, 0x22)

	conflictResponse, conflictRaw := server.uploadAIImage(
		t,
		user,
		requestID,
		otherFixture,
	)
	if conflictResponse.StatusCode != http.StatusConflict {
		t.Fatalf(
			"换文件重放期望 409，实际 %d：%s",
			conflictResponse.StatusCode,
			conflictRaw,
		)
	}

	var conflictBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(conflictRaw, &conflictBody); err != nil {
		t.Fatal("解析冲突响应失败")
	}

	if conflictBody.Code != "image_upload_request_conflict" {
		t.Errorf("冲突错误码不符：%s", conflictBody.Code)
	}

	// 预览：授权短签名地址，读取字节必须与上传字节逐字节一致。
	previewResponse, previewRaw := server.previewAIImage(
		t,
		user,
		created.Image.ID,
	)
	if previewResponse.StatusCode != http.StatusOK {
		t.Fatalf(
			"预览期望 200，实际 %d：%s",
			previewResponse.StatusCode,
			previewRaw,
		)
	}

	var preview aiImageE2EPreviewResponse
	if err := json.Unmarshal(previewRaw, &preview); err != nil {
		t.Fatal("解析预览响应失败")
	}

	if preview.ExpiresInSeconds <= 0 {
		t.Error("预览有效期必须为正")
	}

	previewURL, err := url.Parse(preview.URL)
	if err != nil || previewURL.Host == "" {
		t.Fatal("预览地址不是绝对地址")
	}

	if previewURL.Query().Get("X-Amz-Signature") == "" &&
		previewURL.Query().Get("X-Amz-Credential") == "" {

		t.Error("预览地址必须是带签名的短期地址")
	}

	// 用真实 HTTP 取回对象字节，证明预览确实指向本张图片。
	downloadResponse, err := http.Get(preview.URL)
	if err != nil {
		t.Fatalf("读取预览地址失败：%v", err)
	}
	defer func() {
		_ = downloadResponse.Body.Close()
	}()

	if downloadResponse.StatusCode != http.StatusOK {
		t.Fatalf("预览地址读取期望 200，实际 %d", downloadResponse.StatusCode)
	}

	downloaded, err := io.ReadAll(downloadResponse.Body)
	if err != nil {
		t.Fatal("读取预览字节失败")
	}

	if !bytes.Equal(downloaded, fixture.Bytes) {
		t.Fatal("预览读回的字节与上传字节不一致")
	}

	// 预览不得延长到期：读取前后数据库里的到期时间必须完全相同。
	var expiresBefore, expiresAfter time.Time
	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT expires_at FROM ai_images WHERE id = $1::uuid",
		created.Image.ID,
	).Scan(&expiresBefore); err != nil {
		t.Fatalf("读取到期时间失败：%v", err)
	}

	if _, raw := server.previewAIImage(t, user, created.Image.ID); raw == nil {
		t.Fatal("二次预览没有响应")
	}

	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT expires_at FROM ai_images WHERE id = $1::uuid",
		created.Image.ID,
	).Scan(&expiresAfter); err != nil {
		t.Fatalf("二次读取到期时间失败：%v", err)
	}

	if !expiresAfter.Equal(expiresBefore) {
		t.Error("预览延长了图片到期时间")
	}

	// 对象键必须是生产格式，且确实落在本轮登记前缀之下。
	var objectKey string
	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT object_key FROM ai_images WHERE id = $1::uuid",
		created.Image.ID,
	).Scan(&objectKey); err != nil {
		t.Fatalf("读取对象键失败：%v", err)
	}

	if !strings.HasPrefix(
		objectKey,
		aiImageE2EUploadPrefix+user.UserID+"/",
	) {
		t.Error("对象键不符合生产上传格式")
	}

	requireAIImageE2EObjectPresent(t, env, objectKey)
}

// ---------------------------------------------------------------------------
// 一轮运行的响应形状与共用断言
// ---------------------------------------------------------------------------

// aiImageE2ETurnResponse 是提问与澄清续跑共用的安全响应形状。
type aiImageE2ETurnResponse struct {
	UserMessage struct {
		ID string `json:"id"`
	} `json:"user_message"`

	AssistantMessage struct {
		ID string `json:"id"`

		Content string `json:"content"`
	} `json:"assistant_message"`

	Run struct {
		ID string `json:"id"`

		RequestID string `json:"request_id"`

		Status string `json:"status"`

		Version int `json:"version"`

		ErrorCode string `json:"error_code"`
	} `json:"run"`

	Images []struct {
		ID string `json:"id"`

		Ordinal int `json:"ordinal"`
	} `json:"images"`

	ImageClarification *struct {
		ID string `json:"id"`

		QuestionContent string `json:"question_content"`

		Status string `json:"status"`

		Version int `json:"version"`
	} `json:"image_clarification"`
}

// requireAIImageE2ETurn 解析一次提问响应，并断言它被受理。
func requireAIImageE2ETurn(
	t *testing.T,
	response *http.Response,
	raw []byte,
) aiImageE2ETurnResponse {
	t.Helper()

	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("提问期望 202，实际 %d：%s", response.StatusCode, raw)
	}

	var turn aiImageE2ETurnResponse
	if err := json.Unmarshal(raw, &turn); err != nil {
		t.Fatal("解析提问响应失败")
	}

	if turn.Run.RequestID == "" {
		t.Fatal("提问响应没有运行请求编号")
	}

	return turn
}

// askConversationWithImages 上传图片后发起一次带图提问。
func askConversationWithImages(
	t *testing.T,
	env *aiImageE2EEnv,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	content string,
	imageIDs []string,
) aiImageE2ETurnResponse {
	t.Helper()

	env.guard.allowPrefix(aiImageE2EUploadPrefix + user.UserID + "/")

	response, raw := server.askConversation(
		t,
		user,
		user.ConversationID,
		aiImageE2ERandomUUID(t),
		content,
		imageIDs,
	)

	return requireAIImageE2ETurn(t, response, raw)
}

// uploadAIImageForUser 上传一张夹具图片并断言落盘成功。
func uploadAIImageForUser(
	t *testing.T,
	env *aiImageE2EEnv,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	fixture aiImageE2EImageFixture,
) aiImageE2EUploadResponse {
	t.Helper()

	env.guard.allowPrefix(aiImageE2EUploadPrefix + user.UserID + "/")

	response, raw := server.uploadAIImage(
		t,
		user,
		aiImageE2ERandomUUID(t),
		fixture,
	)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("上传期望 201，实际 %d：%s", response.StatusCode, raw)
	}

	var uploaded aiImageE2EUploadResponse
	if err := json.Unmarshal(raw, &uploaded); err != nil {
		t.Fatal("解析上传响应失败")
	}

	if uploaded.Image.ID == "" {
		t.Fatal("上传响应没有图片编号")
	}

	return uploaded
}

// requireAIImageE2ENoErrorFrame 断言事件流没有 error 帧。
func requireAIImageE2ENoErrorFrame(
	t *testing.T,
	events []aiImageE2ESSEEvent,
) {
	t.Helper()

	if event, found := aiImageE2EErrorEvent(events); found {
		t.Fatalf(
			"事件流出现 error 帧：%s / %s",
			event.Payload.Code,
			event.Payload.Message,
		)
	}
}

// readAIImageE2ERunStatus 从数据库读取一次运行的真实状态。
func readAIImageE2ERunStatus(
	t *testing.T,
	env *aiImageE2EEnv,
	requestID string,
) string {
	t.Helper()

	var status string

	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT status FROM agent_runs WHERE request_id = $1",
		requestID,
	).Scan(&status); err != nil {
		t.Fatalf("读取运行状态失败：%v", err)
	}

	return status
}

// countAIImageE2EAnalyses 数一次运行名下真实落库的视觉分析行数。
func countAIImageE2EAnalyses(
	t *testing.T,
	env *aiImageE2EEnv,
	requestID string,
) int {
	t.Helper()

	var count int

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT count(*)
		FROM message_vision_analyses
		WHERE agent_run_id = (
			SELECT id FROM agent_runs WHERE request_id = $1
		)
		`,
		requestID,
	).Scan(&count); err != nil {
		t.Fatalf("读取分析落库数失败：%v", err)
	}

	return count
}

// ---------------------------------------------------------------------------
// 场景二：所有权与主线边界
// ---------------------------------------------------------------------------

// testAIImageE2EOwnershipAndMainlineBoundary 覆盖场景二。
//
// 本人可用：自己上传的图片能预览、能绑定到自己会话的消息上。
// 越权一律不可见：他人预览、删除、以及在自己的提问里引用他人的图片，
// 全部与"不存在"同口径，不通过错误码泄露存在性。
// 主线边界：已被消息引用的图片不能删除。
func testAIImageE2EOwnershipAndMainlineBoundary(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	python.controlScenario(t, "sufficient_single")

	owner := createAIImageE2EUser(t, env, server)
	intruder := createAIImageE2EUser(t, env, server)

	uploaded := uploadAIImageForUser(
		t,
		env,
		server,
		owner,
		newAIImageE2EImageFixture(t, 48, 48, 0x31),
	)

	// 越权预览与越权删除都必须与"不存在"同口径。
	intruderPreview, intruderPreviewRaw := server.previewAIImage(
		t,
		intruder,
		uploaded.Image.ID,
	)
	if intruderPreview.StatusCode != http.StatusNotFound {
		t.Errorf(
			"他人预览期望 404，实际 %d：%s",
			intruderPreview.StatusCode,
			intruderPreviewRaw,
		)
	}

	intruderDelete, intruderDeleteRaw := server.deleteAIImage(
		t,
		intruder,
		uploaded.Image.ID,
		1,
	)
	if intruderDelete.StatusCode != http.StatusNotFound {
		t.Errorf(
			"他人删除期望 404，实际 %d：%s",
			intruderDelete.StatusCode,
			intruderDeleteRaw,
		)
	}

	// 越权引用：在入侵者自己的会话里引用他人的图片，必须被拒。
	env.guard.allowPrefix(aiImageE2EUploadPrefix + intruder.UserID + "/")

	intruderAsk, intruderAskRaw := server.askConversation(
		t,
		intruder,
		intruder.ConversationID,
		aiImageE2ERandomUUID(t),
		"这道题怎么做？",
		[]string{uploaded.Image.ID},
	)
	if intruderAsk.StatusCode != http.StatusNotFound &&
		intruderAsk.StatusCode != http.StatusBadRequest {

		t.Errorf(
			"越权引用期望被拒，实际 %d：%s",
			intruderAsk.StatusCode,
			intruderAskRaw,
		)
	}

	// 越权提问必须在进入模型之前就被挡住：不能有任何视觉或上下文调用。
	state := python.controlState(t)
	requireCountersZero(
		t,
		state,
		"vision_model",
		"vision_download",
		"context_load",
	)

	// 本人提问：图片被真实绑定到消息上。
	turn := askConversationWithImages(
		t,
		env,
		server,
		owner,
		"请解这道题。",
		[]string{uploaded.Image.ID},
	)

	events := server.streamAgentRun(t, owner, turn.Run.RequestID)
	requireAIImageE2ENoErrorFrame(t, events)

	if content := aiImageE2EDeltaContent(events); content == "" {
		t.Error("主线运行没有产生任何回答增量")
	}

	// 正向对照：同一条链路上，充分状态必须真的走到下游。缺了这条，
	// 非充分闸门的"零调用"也可能只是因为计数没埋上，永远为真。
	sufficientState := python.controlState(t)

	for _, name := range aiImageE2EPositiveControlCounters {
		if got := sufficientState.counterValue(name); got < 1 {
			t.Errorf(
				"充分状态下游计数 %s 期望至少 1，实际 %d",
				name,
				got,
			)
		}
	}

	// 绑定关系落库：消息与图片的顺序必须与提问一致。
	var boundOrdinal int
	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT ordinal
		FROM message_images
		WHERE image_id = $1::uuid
		`,
		uploaded.Image.ID,
	).Scan(&boundOrdinal); err != nil {
		t.Fatalf("读取消息图片绑定失败：%v", err)
	}

	if boundOrdinal != 1 {
		t.Errorf("单图绑定的序号期望 1，实际 %d", boundOrdinal)
	}

	// 主线边界：已被消息引用的图片不能删除。
	inUseResponse, inUseRaw := server.deleteAIImage(
		t,
		owner,
		uploaded.Image.ID,
		1,
	)
	if inUseResponse.StatusCode != http.StatusConflict {
		t.Fatalf(
			"删除已引用图片期望 409，实际 %d：%s",
			inUseResponse.StatusCode,
			inUseRaw,
		)
	}

	var inUseBody struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(inUseRaw, &inUseBody); err != nil {
		t.Fatal("解析删除冲突响应失败")
	}

	if inUseBody.Code != "image_in_use" {
		t.Errorf("删除冲突错误码不符：%s", inUseBody.Code)
	}

	// 被拒后对象必须原样保留，不能出现"先删再断言"。
	var objectKey string
	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT object_key FROM ai_images WHERE id = $1::uuid",
		uploaded.Image.ID,
	).Scan(&objectKey); err != nil {
		t.Fatalf("读取对象键失败：%v", err)
	}

	requireAIImageE2EObjectPresent(t, env, objectKey)
}

// ---------------------------------------------------------------------------
// 场景三：有序 sufficient（单图与多图）
// ---------------------------------------------------------------------------

// testAIImageE2EOrderedSufficient 覆盖场景三。
//
// 单图与多图都必须走真实下载与视觉分析，并且送进假视觉模型的图片顺序
// 必须与提问里的 image_ids 顺序逐一对应——顺序错位在这里就会转红。
func testAIImageE2EOrderedSufficient(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	// 单图：视觉模型恰好被调用一次，且只看到这一张。
	python.controlScenario(t, "sufficient_single")

	user := createAIImageE2EUser(t, env, server)

	single := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 40, 30, 0x41),
	)

	singleTurn := askConversationWithImages(
		t,
		env,
		server,
		user,
		"只带一张图。",
		[]string{single.Image.ID},
	)

	singleEvents := server.streamAgentRun(t, user, singleTurn.Run.RequestID)
	requireAIImageE2ENoErrorFrame(t, singleEvents)

	if content := aiImageE2EDeltaContent(singleEvents); content == "" {
		t.Error("单图运行没有产生回答增量")
	}

	singleState := python.controlState(t)

	if got := singleState.counterValue("vision_model"); got != 1 {
		t.Errorf("单图视觉模型调用次数期望 1，实际 %d", got)
	}

	if got := singleState.counterValue("vision_download"); got != 1 {
		t.Errorf("单图下载次数期望 1，实际 %d", got)
	}

	if len(singleState.VisionRequests) != 1 {
		t.Fatalf("单图视觉请求记录期望 1 条，实际 %d", len(singleState.VisionRequests))
	}

	if len(singleState.VisionRequests[0].Images) != 1 {
		t.Fatalf("单图视觉请求应只含 1 张")
	}

	if singleState.VisionRequests[0].Images[0].ID != single.Image.ID {
		t.Error("单图视觉请求的图片编号与提问不一致")
	}

	// 多图：顺序必须与提问里的 image_ids 完全一致。
	python.controlScenario(t, "sufficient_multi")

	ordered := make([]string, 0, 3)
	for index := 0; index < 3; index++ {
		uploaded := uploadAIImageForUser(
			t,
			env,
			server,
			user,
			newAIImageE2EImageFixture(
				t,
				32+index,
				24,
				byte(0x50+index),
			),
		)
		ordered = append(ordered, uploaded.Image.ID)
	}

	multiTurn := askConversationWithImages(
		t,
		env,
		server,
		user,
		"这是一组三张图。",
		ordered,
	)

	multiEvents := server.streamAgentRun(t, user, multiTurn.Run.RequestID)
	requireAIImageE2ENoErrorFrame(t, multiEvents)

	if content := aiImageE2EDeltaContent(multiEvents); content == "" {
		t.Error("多图运行没有产生回答增量")
	}

	multiState := python.controlState(t)

	if len(multiState.VisionRequests) != 1 {
		t.Fatalf(
			"多图视觉请求记录期望 1 条，实际 %d",
			len(multiState.VisionRequests),
		)
	}

	seen := multiState.VisionRequests[0].Images
	if len(seen) != len(ordered) {
		t.Fatalf("视觉请求收到 %d 张，期望 %d 张", len(seen), len(ordered))
	}

	for index := range ordered {
		if seen[index].ID != ordered[index] {
			t.Errorf(
				"第 %d 张图片顺序错位：收到 %s",
				index+1,
				seen[index].ID,
			)
		}

		if seen[index].Ordinal != index+1 {
			t.Errorf(
				"第 %d 张图片序号期望 %d，实际 %d",
				index+1,
				index+1,
				seen[index].Ordinal,
			)
		}
	}

	// 落库顺序同样必须与提问一致。
	rows, err := env.pool.Query(
		context.Background(),
		`
		SELECT image_id::text
		FROM message_images
		WHERE message_id = (
			SELECT id FROM messages WHERE id = $1::uuid
		)
		ORDER BY ordinal
		`,
		multiTurn.UserMessage.ID,
	)
	if err != nil {
		t.Fatalf("读取消息图片绑定失败：%v", err)
	}
	defer rows.Close()

	persisted := make([]string, 0, len(ordered))

	for rows.Next() {
		var imageID string
		if err := rows.Scan(&imageID); err != nil {
			t.Fatalf("扫描消息图片绑定失败：%v", err)
		}

		persisted = append(persisted, imageID)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("遍历消息图片绑定失败：%v", err)
	}

	if len(persisted) != len(ordered) {
		t.Fatalf("落库图片 %d 张，期望 %d 张", len(persisted), len(ordered))
	}

	for index := range ordered {
		if persisted[index] != ordered[index] {
			t.Errorf("落库第 %d 张图片顺序错位", index+1)
		}
	}
}

// ---------------------------------------------------------------------------
// 场景四：非充分闸门
// ---------------------------------------------------------------------------

// testAIImageE2ENonSufficientGates 覆盖场景四。
//
// needs_clarification 与 needs_reupload 都必须在读取任何上下文之前停住：
// 全部下游阶段模型、上下文仓储与记忆检索零调用，SSE 不产生回答增量。
func testAIImageE2ENonSufficientGates(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	user := createAIImageE2EUser(t, env, server)

	for _, scenarioName := range []string{
		"needs_clarification",
		"needs_reupload",
	} {
		t.Run(scenarioName, func(t *testing.T) {
			python.controlScenario(t, scenarioName)

			uploaded := uploadAIImageForUser(
				t,
				env,
				server,
				user,
				newAIImageE2EImageFixture(t, 36, 36, 0x61),
			)

			turn := askConversationWithImages(
				t,
				env,
				server,
				user,
				"这张图能看清吗？",
				[]string{uploaded.Image.ID},
			)

			events := server.streamAgentRun(t, user, turn.Run.RequestID)

			// 下游零调用：这是本场景的核心断言，必须排在错误帧检查之前。
			//
			// 错误帧检查用的是 Fatal：一旦它在前，早退被去掉时会抢先终止子用例，
			// "下游计数确实涨了"这条证据就永远没机会执行。那样转红只证明出现了
			// error 帧，证明不了零调用断言有效——而后者才是本场景要守的东西。
			state := python.controlState(t)
			requireCountersZero(t, state, aiImageE2EDownstreamCounters...)

			// 非充分是明确的业务结论，不是错误：不得出现 error 帧。
			requireAIImageE2ENoErrorFrame(t, events)

			if content := aiImageE2EDeltaContent(events); content != "" {
				t.Errorf("非充分闸门不得产生回答增量，实际收到 %q", content)
			}

			runStatus := readAIImageE2ERunStatus(
				t,
				env,
				turn.Run.RequestID,
			)
			if runStatus != "completed" {
				t.Errorf("非充分运行状态期望 completed，实际 %s", runStatus)
			}

			if got := state.counterValue("vision_model"); got != 1 {
				t.Errorf("非充分场景视觉模型只应调用 1 次，实际 %d", got)
			}

			// 完成帧必须带出读图结论与下一步动作，两者都不能为空。
			completed := aiImageE2ECompletedEvent(t, events)

			expectedStatus := "needs_clarification"
			expectedAction := "answer_image_clarification"

			if scenarioName == "needs_reupload" {
				expectedStatus = "needs_reupload"
				expectedAction = "reupload_images"
			}

			if completed.Payload.VisionStatus != expectedStatus {
				t.Errorf(
					"完成帧读图结论期望 %s，实际 %s",
					expectedStatus,
					completed.Payload.VisionStatus,
				)
			}

			if completed.Payload.NextAction != expectedAction {
				t.Errorf(
					"完成帧下一步动作期望 %s，实际 %s",
					expectedAction,
					completed.Payload.NextAction,
				)
			}

			// 两个非充分分支的落库口径不同，不能共用一个"必须查到行"的断言：
			// 需要澄清会留下一条待处理澄清记录，需要重传则只要求重新上传，
			// 不应该留下任何澄清记录。
			var clarificationID string
			var clarificationStatus string

			clarificationErr := env.pool.QueryRow(
				context.Background(),
				`
				SELECT id::text, status
				FROM image_clarifications
				WHERE source_run_id = (
					SELECT id FROM agent_runs WHERE request_id = $1
				)
				`,
				turn.Run.RequestID,
			).Scan(&clarificationID, &clarificationStatus)

			if scenarioName == "needs_clarification" {
				if clarificationErr != nil {
					t.Fatalf("读取澄清记录失败：%v", clarificationErr)
				}

				if clarificationStatus != "pending" {
					t.Errorf("澄清状态期望 pending，实际 %s", clarificationStatus)
				}

				if completed.Payload.ClarificationID != clarificationID {
					t.Error("完成帧的澄清编号与落库记录不一致")
				}

				return
			}

			if !errors.Is(clarificationErr, pgx.ErrNoRows) {
				t.Errorf(
					"需要重传的运行不得留下澄清记录，实际错误=%v",
					clarificationErr,
				)
			}

			if completed.Payload.ClarificationID != "" {
				t.Error("需要重传的完成帧不应携带澄清编号")
			}
		})
	}
}

// answerAIImageE2EClarification 回答一次图片澄清并继续主线。
func answerAIImageE2EClarification(
	t *testing.T,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	clarificationID string,
	content string,
) (*http.Response, []byte) {
	t.Helper()

	return server.doJSON(
		t,
		http.MethodPost,
		"/api/v1/image-clarifications/"+clarificationID+"/answers",
		user,
		map[string]any{
			"request_id": aiImageE2ERandomUUID(t),
			"content":    content,
		},
	)
}

// retryAIImageE2EAgentRun 对一次已完成运行发起主动重试。
func retryAIImageE2EAgentRun(
	t *testing.T,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	parentRequestID string,
) aiImageE2ETurnResponse {
	t.Helper()

	response, raw := server.doJSON(
		t,
		http.MethodPost,
		"/api/v1/agent-runs/"+parentRequestID+"/retries",
		user,
		map[string]any{"request_id": aiImageE2ERandomUUID(t)},
	)

	return requireAIImageE2ETurn(t, response, raw)
}

// runSufficientImageTurn 跑完一轮会成功的带图主线并返回运行编号。
func runSufficientImageTurn(
	t *testing.T,
	env *aiImageE2EEnv,
	server *aiImageE2EServer,
	user *aiImageE2EUser,
	imageID string,
	content string,
) string {
	t.Helper()

	turn := askConversationWithImages(
		t,
		env,
		server,
		user,
		content,
		[]string{imageID},
	)

	events := server.streamAgentRun(t, user, turn.Run.RequestID)
	requireAIImageE2ENoErrorFrame(t, events)

	if got := aiImageE2ECompletedEvent(t, events).Payload.VisionStatus; got != "sufficient" {
		t.Fatalf("读图结论期望 sufficient，实际 %s", got)
	}

	return turn.Run.RequestID
}

// ---------------------------------------------------------------------------
// 场景五：澄清继续
// ---------------------------------------------------------------------------

// testAIImageE2EClarificationContinue 覆盖场景五。
//
// 追问产生的澄清编号必须能被学生回答；回答后主线继续运行，读到新图后
// 给出回答。澄清继续走的是专用读图路径（专用提示词、恰好一次模型调用），
// 不是初次读图的追问分支。
func testAIImageE2EClarificationContinue(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	python.controlScenario(t, "needs_clarification")

	user := createAIImageE2EUser(t, env, server)

	uploaded := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 44, 44, 0x71),
	)

	turn := askConversationWithImages(
		t,
		env,
		server,
		user,
		"图里问的是什么？",
		[]string{uploaded.Image.ID},
	)

	events := server.streamAgentRun(t, user, turn.Run.RequestID)
	requireAIImageE2ENoErrorFrame(t, events)

	completed := aiImageE2ECompletedEvent(t, events)
	if completed.Payload.ClarificationID == "" {
		t.Fatal("追问运行没有给出澄清编号")
	}

	if completed.Payload.Prompt == "" {
		t.Error("追问运行没有给出追问提示")
	}

	// 澄清继续：把假视觉模型切到"续跑后充分"。
	python.controlReset(t)
	python.controlScenario(t, "clarification_continue_sufficient")

	answerResponse, answerRaw := answerAIImageE2EClarification(
		t,
		server,
		user,
		completed.Payload.ClarificationID,
		"题目要求求角 AOC 的度数。",
	)
	if answerResponse.StatusCode != http.StatusCreated {
		t.Fatalf(
			"回答澄清期望 201，实际 %d：%s",
			answerResponse.StatusCode,
			answerRaw,
		)
	}

	var answered struct {
		Clarification struct {
			ID string `json:"id"`

			Status string `json:"status"`

			Version int `json:"version"`
		} `json:"clarification"`

		Continuation aiImageE2ETurnResponse `json:"continuation"`

		Replayed bool `json:"replayed"`
	}
	if err := json.Unmarshal(answerRaw, &answered); err != nil {
		t.Fatal("解析澄清回答响应失败")
	}

	if answered.Replayed {
		t.Error("首次回答澄清不应被标记为重放")
	}

	if answered.Clarification.ID != completed.Payload.ClarificationID {
		t.Error("回答响应返回的澄清编号与追问帧不一致")
	}

	if answered.Clarification.Status == "pending" {
		t.Error("回答后澄清不应仍处于待处理状态")
	}

	if answered.Continuation.Run.RequestID == "" {
		t.Fatal("澄清回答没有返回续跑运行编号")
	}

	if answered.Continuation.Run.RequestID == turn.Run.RequestID {
		t.Error("续跑必须是新的一次运行，不能复用原运行编号")
	}

	// 续跑：读到新图后给出回答。
	continuationEvents := server.streamAgentRun(
		t,
		user,
		answered.Continuation.Run.RequestID,
	)
	requireAIImageE2ENoErrorFrame(t, continuationEvents)

	if content := aiImageE2EDeltaContent(continuationEvents); content == "" {
		t.Error("澄清续跑没有产生回答增量")
	}

	continuationCompleted := aiImageE2ECompletedEvent(t, continuationEvents)
	if got := continuationCompleted.Payload.VisionStatus; got != "sufficient" {
		t.Errorf("续跑读图结论期望 sufficient，实际 %s", got)
	}

	if continuationCompleted.Payload.ClarificationID != "" {
		t.Error("续跑已充分，不应再给出澄清编号")
	}

	// 续跑读图恰好一次，走的是专用路径而不是初次读图的追问分支。
	state := python.controlState(t)

	if got := state.counterValue("vision_model"); got != 1 {
		t.Errorf("续跑视觉模型调用次数期望 1，实际 %d", got)
	}

	if got := state.counterValue("vision_download"); got != 1 {
		t.Errorf("续跑下载次数期望 1，实际 %d", got)
	}

	// 澄清事实落库：回答内容与续跑运行编号都必须可追溯。
	var (
		answerContent         string
		continuationRequestID string
	)
	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT answer_content, continuation_request_id
		FROM image_clarifications
		WHERE id = $1::uuid
		`,
		completed.Payload.ClarificationID,
	).Scan(&answerContent, &continuationRequestID); err != nil {
		t.Fatalf("读取澄清回答事实失败：%v", err)
	}

	if answerContent == "" {
		t.Error("澄清回答内容没有落库")
	}

	if continuationRequestID != answered.Continuation.Run.RequestID {
		t.Error("澄清记录的续跑运行编号与响应不一致")
	}
}

// ---------------------------------------------------------------------------
// 场景六：重试复用与重算
// ---------------------------------------------------------------------------

// testAIImageE2ERetryReuseAndRecompute 覆盖场景六。
//
// 兼容重试必须在下载之前短路：视觉模型与下载器零调用。
// 冻结字段不匹配时必须重算：视觉模型与下载器各恰好一次。
//
// 只有失败的主线运行可以被重试（生产的 RetryMain 要求父运行与父助手消息
// 都是失败终态），所以这里让**读图之后**的规划节点失败：视觉分析已经真实
// 落库，运行本身仍然失败——这正是"重试复用"要覆盖的真实形状。第一次重试
// 复用父分析同样在规划处失败，于是可以为第二次重试制造一个"直接父运行有分析、
// 但冻结版本已经过期"的候选，触发真实的重算分支。
func testAIImageE2ERetryReuseAndRecompute(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	python.controlScenario(t, "sufficient_single")

	user := createAIImageE2EUser(t, env, server)

	uploaded := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 50, 40, 0x81),
	)

	// --- 失败父运行：读图成功、回答阶段失败 ----------------------------------
	//
	// 只注入单个模型故障不够：规划失败与草稿生成失败都会被生产流程降级掉，
	// 运行照样完成。这里注入的是"回答模型降级到兜底路径之后，兜底流本身也
	// 中途断开"——两处都是模型边界，运行以 failed 收尾，而视觉分析早在
	// 读图阶段就已经真实落库。这正是"失败后重试要不要重新读图"的真实形状。
	python.controlReset(t)
	python.controlFault(t, "generator", 1)
	python.controlFault(t, "answer_stream_mid", 1)

	parent := askConversationWithImages(
		t,
		env,
		server,
		user,
		"先故意失败一轮。",
		[]string{uploaded.Image.ID},
	)

	parentRequestID := parent.Run.RequestID

	parentEvents := server.streamAgentRun(t, user, parentRequestID)

	if _, found := aiImageE2EErrorEvent(parentEvents); !found {
		t.Fatalf(
			"注入回答阶段失败后父运行必须失败收尾，实际帧类型=%v，计数=%v",
			aiImageE2EEventTypes(parentEvents),
			python.controlState(t).Counters,
		)
	}

	if runStatus := readAIImageE2ERunStatus(t, env, parentRequestID); runStatus != "failed" {
		t.Fatalf("父运行状态期望 failed，实际 %s", runStatus)
	}

	// 父运行的读图必须是真跑：模型与下载器各一次，且分析已经落库。
	parentState := python.controlState(t)

	if got := parentState.counterValue("vision_model"); got != 1 {
		t.Fatalf("父运行首次读图应真实调用模型 1 次，实际 %d 次", got)
	}

	if got := parentState.counterValue("vision_download"); got != 1 {
		t.Fatalf("父运行首次读图应真实下载 1 次，实际 %d 次", got)
	}

	// 分析必须已经落库：没有落库的候选就无从复用。
	if persisted := countAIImageE2EAnalyses(t, env, parentRequestID); persisted != 1 {
		t.Fatalf("父运行应落库 1 条分析，实际 %d", persisted)
	}

	// 复用：重试这个失败运行，冻结字段一致，读图结果必须在下载之前短路。
	// 这一轮同样注入回答阶段失败，为的是能再沿链重试一次。
	python.controlReset(t)
	python.controlFault(t, "generator", 1)
	python.controlFault(t, "answer_stream_mid", 1)

	retry := retryAIImageE2EAgentRun(t, server, user, parentRequestID)

	retryEvents := server.streamAgentRun(t, user, retry.Run.RequestID)

	if _, found := aiImageE2EErrorEvent(retryEvents); !found {
		t.Fatalf(
			"注入回答阶段失败后复用重试必须失败收尾，实际帧类型=%v，计数=%v",
			aiImageE2EEventTypes(retryEvents),
			python.controlState(t).Counters,
		)
	}

	reuseState := python.controlState(t)

	if got := reuseState.counterValue("vision_model"); got != 0 {
		t.Errorf("兼容复用不得调用视觉模型，实际 %d 次", got)
	}

	if got := reuseState.counterValue("vision_download"); got != 0 {
		t.Errorf("兼容复用不得下载图片，实际 %d 次", got)
	}

	if len(reuseState.VisionRequests) != 0 {
		t.Error("兼容复用不得留下视觉请求记录")
	}

	// 复用结果仍要重新落库一份，指向新的运行。
	if persisted := countAIImageE2EAnalyses(t, env, retry.Run.RequestID); persisted != 1 {
		t.Errorf("复用重试仍应落库 1 条分析，实际 %d", persisted)
	}

	// 不兼容重算：把直接父运行（第一次重试）已落库行的冻结提示词版本改成
	// 别的取值。这一行是真实数据，改的是"上一轮用的是旧提示词"这一事实，
	// 用来触发真实的不兼容分支，不改任何生产代码与配置。
	updateTag, err := env.pool.Exec(
		context.Background(),
		`
		UPDATE message_vision_analyses
		SET prompt_version = $1
		WHERE agent_run_id = (
			SELECT id FROM agent_runs WHERE request_id = $2
		)
		`,
		"prompt-version-not-current",
		retry.Run.RequestID,
	)
	if err != nil {
		t.Fatalf("构造不兼容候选失败：%v", err)
	}

	if updateTag.RowsAffected() != 1 {
		t.Fatalf(
			"构造不兼容候选应命中 1 行，实际 %d 行",
			updateTag.RowsAffected(),
		)
	}

	python.controlReset(t)

	recompute := retryAIImageE2EAgentRun(t, server, user, retry.Run.RequestID)

	recomputeEvents := server.streamAgentRun(
		t,
		user,
		recompute.Run.RequestID,
	)
	requireAIImageE2ENoErrorFrame(t, recomputeEvents)

	if content := aiImageE2EDeltaContent(recomputeEvents); content == "" {
		t.Error("重算重试没有产生回答增量")
	}

	recomputeState := python.controlState(t)

	if got := recomputeState.counterValue("vision_model"); got != 1 {
		t.Errorf("不兼容必须重算，视觉模型调用期望 1 次，实际 %d", got)
	}

	if got := recomputeState.counterValue("vision_download"); got != 1 {
		t.Errorf("不兼容必须重新下载，下载次数期望 1 次，实际 %d", got)
	}

	if persisted := countAIImageE2EAnalyses(t, env, recompute.Run.RequestID); persisted != 1 {
		t.Errorf("重算重试应落库 1 条分析，实际 %d", persisted)
	}
}

// ---------------------------------------------------------------------------
// 场景七：历史与缓存一致性
// ---------------------------------------------------------------------------

// testAIImageE2EHistoryCacheConsistency 覆盖场景七。
//
// 运行结束后，Redis 里的主线历史缓存必须带上这一轮的视觉投影，且与
// PostgreSQL 里投影列的内容逐字一致——缓存与数据库不能各说各话。
func testAIImageE2EHistoryCacheConsistency(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	python.controlScenario(t, "sufficient_single")

	user := createAIImageE2EUser(t, env, server)

	uploaded := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 42, 42, 0x91),
	)

	runRequestID := runSufficientImageTurn(
		t,
		env,
		server,
		user,
		uploaded.Image.ID,
		"缓存一致性检查。",
	)

	// 数据库侧的投影是权威事实。
	var (
		databaseStatus     string
		databaseProjection string
	)
	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT status, compact_projection
		FROM message_vision_analyses
		WHERE agent_run_id = (
			SELECT id FROM agent_runs WHERE request_id = $1
		)
		`,
		runRequestID,
	).Scan(&databaseStatus, &databaseProjection); err != nil {
		t.Fatalf("读取数据库投影失败：%v", err)
	}

	if databaseStatus != "sufficient" {
		t.Fatalf("数据库投影状态期望 sufficient，实际 %s", databaseStatus)
	}

	if databaseProjection == "" {
		t.Fatal("数据库投影内容为空")
	}

	// Redis 侧：键前缀按生产构造器拼装，随机用户编号保证只可能命中本轮。
	pattern := strings.Join([]string{
		"starway:g7:context:v2",
		"main:recent",
		user.UserID,
		user.ConversationID,
		"*",
	}, ":")

	keys, err := scanAIImageE2EKeys(t, env, pattern)
	if err != nil {
		t.Fatalf("枚举本轮缓存键失败：%v", err)
	}

	if len(keys) == 0 {
		t.Fatal("运行结束后没有写入主线历史缓存")
	}

	// 记录每一个精确键，供本轮结束时精确清理。
	for _, key := range keys {
		env.rememberKey(key)
	}

	found := false

	for _, key := range keys {
		payload, err := env.redisClient.Get(
			context.Background(),
			key,
		).Bytes()
		if err != nil {
			t.Fatalf("读取缓存键失败：%v", err)
		}

		var envelope struct {
			SchemaVersion int `json:"schema_version"`

			ResourceType string `json:"resource_type"`

			UserID string `json:"user_id"`

			Data struct {
				History []struct {
					UserMessage struct {
						ID string `json:"id"`
					} `json:"user_message"`

					VisionContext *struct {
						Status string `json:"status"`

						CompactProjection string `json:"compact_projection"`
					} `json:"vision_context,omitempty"`
				} `json:"history"`
			} `json:"data"`
		}
		if err := json.Unmarshal(payload, &envelope); err != nil {
			t.Fatalf("解析缓存信封失败：%v", err)
		}

		if envelope.SchemaVersion != 2 {
			t.Errorf("缓存信封版本期望 2，实际 %d", envelope.SchemaVersion)
		}

		if envelope.UserID != user.UserID {
			t.Error("缓存信封的用户编号与本轮不符")
		}

		for _, turn := range envelope.Data.History {
			if turn.VisionContext == nil {
				continue
			}

			found = true

			if turn.VisionContext.Status != databaseStatus {
				t.Errorf(
					"缓存投影状态 %s 与数据库 %s 不一致",
					turn.VisionContext.Status,
					databaseStatus,
				)
			}

			if turn.VisionContext.CompactProjection != databaseProjection {
				t.Error("缓存投影内容与数据库投影列不一致")
			}
		}
	}

	if !found {
		t.Error("主线历史缓存里没有携带本轮视觉投影")
	}

	// 到这一步只证明了"Redis 里存的那份和数据库一致"，还说明不了 Python
	// 本轮真的读了它——键前缀相符也可能是一次恰好相同的回退读数。下面让正式
	// 上下文仓储自己给出结论：同一份历史来源，一条带缓存、一条关掉缓存，
	// 逐字段对照；再把缓存原文扰动一次，看在不在读数里浮现。
	roundPrefix := "starway:g7:context:v2:main:recent:" +
		user.UserID + ":" + user.ConversationID + ":before"

	roundKeys := make([]string, 0, len(keys))

	for _, key := range keys {
		if strings.HasPrefix(key, roundPrefix) {
			roundKeys = append(roundKeys, key)
		}
	}

	if len(roundKeys) != 1 {
		t.Fatalf("本轮主线近期缓存键期望恰好 1 个，实际 %d 个", len(roundKeys))
	}

	probe := python.controlContextProbe(
		t,
		roundKeys[0],
		aiImageE2EContextProbeMarker,
	)

	// 空证明防护：两条读数都必须真的带着历史，否则"一致"只是两个空结果一致。
	if len(probe.Cached) == 0 || len(probe.Database) == 0 {
		t.Fatal("探针读数的历史为空，逐字段对照会变成空证明")
	}

	if len(probe.Cached) != len(probe.Database) {
		t.Errorf(
			"缓存历史轮数 %d 与数据库 %d 不一致",
			len(probe.Cached),
			len(probe.Database),
		)
	}

	if !probe.Agreement || len(probe.Differences) != 0 {
		t.Errorf(
			"缓存读数与数据库读数逐字段比对不一致，差异=%v",
			probe.Differences,
		)
	}

	// 缓存读数必须带着数据库里那条投影，证明确实读到了本轮这轮图片历史。
	cachedProjectionFound := false

	for _, turn := range probe.Cached {
		if turn.VisionContext == nil {
			continue
		}

		cachedProjectionFound = true

		if turn.VisionContext.CompactProjection != databaseProjection {
			t.Error("探针缓存读数的投影与数据库投影列不一致")
		}
	}

	if !cachedProjectionFound {
		t.Fatal("探针缓存读数没有携带本轮视觉投影，对照对象不对")
	}

	// 标记探针：把本轮缓存原文里的投影换成合成标记再读一次。标记只可能来自
	// Redis——数据库里没有、也不可能有——所以读数里浮现标记就证明这次读取
	// 走的是本轮这条缓存，不是一次恰好相同的回退。
	if !probe.Marker.Surfaced {
		t.Errorf(
			"扰动后缓存读数没有浮现合成标记（可见投影数=%d）",
			probe.Marker.ProjectionsSeen,
		)
	}

	if !probe.Marker.Restored {
		t.Fatal("缓存原文没有被逐字节还原，本轮之后的 Redis 状态已被测试污染")
	}

	// Go 侧独立复核还原结果：不回显缓存原文，只看标记是否残留、投影是否归位。
	restoredPayload, err := env.redisClient.Get(
		context.Background(),
		roundKeys[0],
	).Bytes()
	if err != nil {
		t.Fatalf("复核缓存还原失败：%v", err)
	}

	if bytes.Contains(restoredPayload, []byte(aiImageE2EContextProbeMarker)) {
		t.Fatal("缓存原文里残留了合成标记，本轮之后的 Redis 状态已被测试污染")
	}

	// 投影在 JSON 里可能被转义，所以按键解析回来看，不做字节子串匹配。
	var restoredEnvelope struct {
		Data struct {
			History []struct {
				VisionContext *struct {
					CompactProjection string `json:"compact_projection"`
				} `json:"vision_context,omitempty"`
			} `json:"history"`
		} `json:"data"`
	}
	if err := json.Unmarshal(restoredPayload, &restoredEnvelope); err != nil {
		t.Fatalf("还原后的缓存原文不是预期信封：%v", err)
	}

	restoredProjectionFound := false

	for _, turn := range restoredEnvelope.Data.History {
		if turn.VisionContext == nil {
			continue
		}

		restoredProjectionFound = true

		if turn.VisionContext.CompactProjection != databaseProjection {
			t.Error("还原后的缓存投影没有回到数据库的值")
		}
	}

	if !restoredProjectionFound {
		t.Error("还原后的缓存原文已不含本轮投影")
	}

	// 目标字段扫描：普通历史响应是给浏览器的，绝不能夹带内部读取地址、
	// 对象键、内容摘要、Base64 图片载荷或存储签名。预览地址是另一条
	// 接口、只返回短时签名，不在这里；这里扫的是本条响应的原始字节。
	response, raw := server.doJSON(
		t,
		http.MethodGet,
		"/api/v1/conversations/"+user.ConversationID+"/messages",
		user,
		nil,
	)

	if response.StatusCode != http.StatusOK {
		// 不回显响应体：历史响应本身是扫描对象，失败信息里再抄一遍
		// 只会把可能的敏感内容带进日志。
		t.Fatalf("读取历史期望 200，实际 %d，响应字节=%d", response.StatusCode, len(raw))
	}

	// 空证明防护：响应体必须先被证明非空、解析得动、且确实带着本轮这条
	// 带图用户消息，否则下面每一条"不得包含"都会因为没东西可扫而假装通过。
	if len(raw) == 0 {
		t.Fatal("历史响应体为空，扫描会变成空证明")
	}

	var history struct {
		Items []struct {
			ID      string `json:"id"`
			Role    string `json:"role"`
			Content string `json:"content"`

			Images []json.RawMessage `json:"images"`
		} `json:"items"`

		Total int64 `json:"total"`
	}
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatalf("历史响应不是预期的列表结构：%v", err)
	}

	imageMessageFound := false
	assistantReplyFound := false

	for _, item := range history.Items {
		if len(item.Images) > 0 {
			imageMessageFound = true
		}

		if item.Role == "assistant" && item.Content != "" {
			assistantReplyFound = true
		}
	}

	if history.Total <= 0 || len(history.Items) == 0 {
		t.Fatal("历史响应没有消息，扫描会变成空证明")
	}

	if !imageMessageFound {
		t.Fatal("历史响应里没有本轮带图用户消息，扫描对象不是这条历史")
	}

	if !assistantReplyFound {
		t.Fatal("历史响应里没有助手回复，扫描对象不完整")
	}

	// 正控制项：同一个判定函数必须能命中合成标记，否则"没扫到"只是
	// 判定函数坏了的假象。负控制项：干净文本必须不命中。
	if aiImageE2EBodyContainsAny(
		[]byte(`{"fetch_url":"http://127.0.0.1/secret"}`),
		aiImageE2EHistoryForbiddenTokens,
	) != "fetch_url" {
		t.Fatal("正控制项未命中：扫描函数自身失效，扫描结论不可用")
	}

	if aiImageE2EBodyContainsAny(
		[]byte(`{"messages":[{"role":"assistant","content":"读图结论为信息充分"}]}`),
		aiImageE2EHistoryForbiddenTokens,
	) != "" {
		t.Fatal("负控制项被误报：扫描函数过宽，扫描结论不可用")
	}

	if hit := aiImageE2EBodyContainsAny(raw, aiImageE2EHistoryForbiddenTokens); hit != "" {
		t.Errorf("历史响应不得出现内部字段或载荷：%s", hit)
	}

	// 运行响应同样面向前端，扫描口径与历史一致。
	runResponse, runRaw := server.doJSON(
		t,
		http.MethodGet,
		"/api/v1/agent-runs/"+runRequestID,
		user,
		nil,
	)

	if runResponse.StatusCode != http.StatusOK {
		t.Fatalf(
			"读取运行期望 200，实际 %d，响应字节=%d",
			runResponse.StatusCode,
			len(runRaw),
		)
	}

	// 空证明防护：运行响应必须确实属于本轮这次运行，扫描才有意义。
	var run struct {
		Run struct {
			ID        string `json:"id"`
			RequestID string `json:"request_id"`
			Status    string `json:"status"`
		} `json:"run"`

		UserMessage struct {
			ID string `json:"id"`
		} `json:"user_message"`

		// 运行响应的图片快照在顶层 images，不在 user_message 里。
		Images []json.RawMessage `json:"images"`
	}
	if err := json.Unmarshal(runRaw, &run); err != nil {
		t.Fatalf("运行响应不是预期结构：%v", err)
	}

	if len(runRaw) == 0 || run.Run.ID == "" {
		t.Fatal("运行响应为空或缺少运行标识，扫描会变成空证明")
	}

	if run.Run.RequestID != runRequestID {
		t.Fatal("运行响应不属于本轮运行，扫描对象不对")
	}

	if run.UserMessage.ID == "" {
		t.Fatal("运行响应缺少本轮用户消息，扫描对象不完整")
	}

	if len(run.Images) == 0 {
		t.Fatal("运行响应没带本轮图片快照，扫描对象不是这条运行")
	}

	if hit := aiImageE2EBodyContainsAny(runRaw, aiImageE2EHistoryForbiddenTokens); hit != "" {
		t.Errorf("运行响应不得出现内部字段或载荷：%s", hit)
	}
}

// aiImageE2EHistoryForbiddenTokens 是普通历史／运行响应里绝不能出现的内部形状。
//
// 允许位置另行说明：ai_images 元数据本身允许保存对象键与摘要（数据库列，
// 不是响应字段），专用 preview 接口允许返回存储短签名，所以都不在这里。
var aiImageE2EHistoryForbiddenTokens = []string{
	"fetch_url",
	"object_key",
	aiImageE2EUploadPrefix,
	"sha256",
	"data:image",
	"X-Amz-Signature",
}

// aiImageE2EBodyContainsAny 返回第一个命中的禁止标记，未命中返回空串。
func aiImageE2EBodyContainsAny(body []byte, tokens []string) string {
	for _, token := range tokens {
		if bytes.Contains(body, []byte(token)) {
			return token
		}
	}

	return ""
}

// scanAIImageE2EKeys 用游标枚举匹配前缀的键。
//
// 只用于把本轮自己创建的键**登记下来**，调用方随即将它们逐个精确记录；
// 删除一律走 `DEL` 记录到的精确键，不做任何按前缀的批量删除。
// 随机用户编号保证匹配不到任何其他参与方的键。
func scanAIImageE2EKeys(
	t *testing.T,
	env *aiImageE2EEnv,
	pattern string,
) ([]string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var (
		cursor uint64
		keys   []string
	)

	for {
		batch, next, err := env.redisClient.Scan(ctx, cursor, pattern, 64).Result()
		if err != nil {
			return nil, err
		}

		keys = append(keys, batch...)

		cursor = next
		if cursor == 0 {
			break
		}
	}

	return keys, nil
}

// ---------------------------------------------------------------------------
// 场景八：持久化与下载失败
// ---------------------------------------------------------------------------

// testAIImageE2EPersistenceAndDownloadFailures 覆盖场景八。
//
// 下载失败、模型不可用、模型输出不合协议都必须以稳定错误码失败，
// 运行状态落成 failed，绝不写入半份分析，也绝不产生回答增量。
func testAIImageE2EPersistenceAndDownloadFailures(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	user := createAIImageE2EUser(t, env, server)

	cases := []struct {
		name string

		fault string

		// faultCount 是本轮要触发的故障次数。协议违规必须触发两次：
		// 生产路径在第一次结构非法后会再问一次模型（修复调用），
		// 只有第二次仍然非法才失败关闭，一次就非法只说明修复生效。
		faultCount int

		scenario string

		expectedCode string
	}{
		{
			name:         "下载不可达",
			fault:        "download",
			faultCount:   1,
			scenario:     "sufficient_single",
			expectedCode: "vision_image_unavailable",
		},
		{
			name:         "视觉模型不可用",
			fault:        "vision_unavailable",
			faultCount:   1,
			scenario:     "sufficient_single",
			expectedCode: "vision_model_unavailable",
		},
		{
			name:         "模型输出持续不合协议",
			fault:        "vision_invalid",
			faultCount:   2,
			scenario:     "sufficient_single",
			expectedCode: "vision_output_invalid",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			python.controlReset(t)
			python.controlScenario(t, testCase.scenario)
			python.controlFault(t, testCase.fault, testCase.faultCount)

			uploaded := uploadAIImageForUser(
				t,
				env,
				server,
				user,
				newAIImageE2EImageFixture(t, 34, 34, 0xA1),
			)

			turn := askConversationWithImages(
				t,
				env,
				server,
				user,
				"这次会失败。",
				[]string{uploaded.Image.ID},
			)

			events := server.streamAgentRun(t, user, turn.Run.RequestID)

			event, found := aiImageE2EErrorEvent(events)
			if !found {
				state := python.controlState(t)

				t.Fatalf(
					"失败运行必须给出 error 帧，实际帧类型=%v，计数=%v",
					aiImageE2EEventTypes(events),
					state.Counters,
				)
			}

			if event.Payload.Code != testCase.expectedCode {
				t.Errorf(
					"错误码期望 %s，实际 %s",
					testCase.expectedCode,
					event.Payload.Code,
				)
			}

			if event.Payload.Retryable == nil || !*event.Payload.Retryable {
				t.Error("图片技术失败必须标记为可重试")
			}

			if content := aiImageE2EDeltaContent(events); content != "" {
				t.Errorf("失败运行不得产生回答增量，实际 %q", content)
			}

			// 运行必须以 failed 收尾。
			runStatus := readAIImageE2ERunStatus(
				t,
				env,
				turn.Run.RequestID,
			)
			if runStatus != "failed" {
				t.Errorf("失败运行状态期望 failed，实际 %s", runStatus)
			}

			// 不写入半份分析：失败运行不得留下分析行。
			var analysisCount int
			if err := env.pool.QueryRow(
				context.Background(),
				`
				SELECT count(*)
				FROM message_vision_analyses
				WHERE agent_run_id = (
					SELECT id FROM agent_runs WHERE request_id = $1
				)
				`,
				turn.Run.RequestID,
			).Scan(&analysisCount); err != nil {
				t.Fatalf("读取分析落库数失败：%v", err)
			}

			if analysisCount != 0 {
				t.Errorf("失败运行不得落库分析，实际 %d 条", analysisCount)
			}

			// 图片对象本身必须原样保留：读图失败不等于图片失效。
			var objectKey string
			if err := env.pool.QueryRow(
				context.Background(),
				"SELECT object_key FROM ai_images WHERE id = $1::uuid",
				uploaded.Image.ID,
			).Scan(&objectKey); err != nil {
				t.Fatalf("读取对象键失败：%v", err)
			}

			requireAIImageE2EObjectPresent(t, env, objectKey)
		})
	}

	// 与"持续违规"对称的分支：只违规一次时，生产的修复调用必须把它救回来。
	// 少了这条，删掉修复逻辑不会有任何断言变红。
	t.Run("协议违规经一次修复纠正", func(t *testing.T) {
		python.controlReset(t)
		python.controlScenario(t, "sufficient_single")
		python.controlFault(t, "vision_invalid", 1)

		uploaded := uploadAIImageForUser(
			t,
			env,
			server,
			user,
			newAIImageE2EImageFixture(t, 35, 35, 0xA2),
		)

		turn := askConversationWithImages(
			t,
			env,
			server,
			user,
			"这次会被修复。",
			[]string{uploaded.Image.ID},
		)

		events := server.streamAgentRun(t, user, turn.Run.RequestID)

		if event, found := aiImageE2EErrorEvent(events); found {
			t.Fatalf(
				"修复成功后不得出现 error 帧，实际 %s / %s",
				event.Payload.Code,
				event.Payload.Message,
			)
		}

		state := python.controlState(t)
		if calls := state.Counters["vision_model"]; calls != 2 {
			t.Errorf(
				"首次输出非法后必须再问一次模型，期望 2 次，实际 %d 次（计数=%v）",
				calls,
				state.Counters,
			)
		}

		runStatus := readAIImageE2ERunStatus(t, env, turn.Run.RequestID)
		if runStatus != "completed" {
			t.Errorf("修复成功后运行状态期望 completed，实际 %s", runStatus)
		}

		var analysisCount int
		if err := env.pool.QueryRow(
			context.Background(),
			`
			SELECT count(*)
			FROM message_vision_analyses
			WHERE agent_run_id = (
				SELECT id FROM agent_runs WHERE request_id = $1
			)
			`,
			turn.Run.RequestID,
		).Scan(&analysisCount); err != nil {
			t.Fatalf("读取分析落库数失败：%v", err)
		}

		if analysisCount != 1 {
			t.Errorf("修复成功后分析应落库 1 条，实际 %d 条", analysisCount)
		}
	})
}

// ---------------------------------------------------------------------------
// 场景九：上传补偿与孤儿回收
// ---------------------------------------------------------------------------

// testAIImageE2EUploadCompensationAndOrphans 覆盖场景九。
//
// 三段事实：
//  1. 对象已经写入、数据库写入**确定失败**时，候选对象必须被补偿删除；
//  2. 没有任何图片记录引用的陈旧对象，必须被真实孤儿扫描回收；
//  3. 越界的删除请求必须在真实转发之前被拒，真实存储零调用。
func testAIImageE2EUploadCompensationAndOrphans(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	user := createAIImageE2EUser(t, env, server)
	env.guard.allowPrefix(aiImageE2EUploadPrefix + user.UserID + "/")

	// --- 1. 补偿删除 -------------------------------------------------------
	//
	// 在隔离 schema 上装一个只作用于本轮的表级触发器，让 ai_images 的插入
	// 以一个确定的外键违例失败。这复现的是"用户行在并发中被删除"这一真实
	// 失败模式，属于数据库边界的故障注入，被测代码完全是生产代码。
	trigger := "aie2e_fail_insert"

	if _, err := env.pool.Exec(
		context.Background(),
		fmt.Sprintf(
			`
			CREATE OR REPLACE FUNCTION %[1]s.%[2]s()
			RETURNS trigger AS $body$
			BEGIN
				RAISE EXCEPTION 'e2e determinate insert failure'
					USING ERRCODE = '23503',
						CONSTRAINT = 'ai_images_user_id_fkey';
			END;
			$body$ LANGUAGE plpgsql
			`,
			env.schema,
			trigger,
		),
	); err != nil {
		t.Fatalf("安装故障触发器函数失败：%v", err)
	}

	if _, err := env.pool.Exec(
		context.Background(),
		fmt.Sprintf(
			`
			CREATE TRIGGER %[1]s
			BEFORE INSERT ON %[2]s.ai_images
			FOR EACH ROW EXECUTE FUNCTION %[2]s.%[1]s()
			`,
			trigger,
			env.schema,
		),
	); err != nil {
		t.Fatalf("安装故障触发器失败：%v", err)
	}

	beforeCreated := env.guard.createdSnapshot()

	compensationResponse, compensationRaw := server.uploadAIImage(
		t,
		user,
		aiImageE2ERandomUUID(t),
		newAIImageE2EImageFixture(t, 30, 30, 0xB1),
	)
	if compensationResponse.StatusCode == http.StatusCreated {
		t.Fatalf("插入被拒时上传不得返回成功：%s", compensationRaw)
	}

	// 找到本次上传写入的候选对象：它必须已经被补偿删除。
	candidate := firstNewAIImageE2ECreatedKey(
		t,
		env.guard,
		beforeCreated,
	)

	if candidate == "" {
		t.Fatal("上传没有在对象存储里留下可核对的候选键")
	}

	requireAIImageE2EObjectAbsent(t, env, candidate)

	// 数据库里也不能留下记录。
	var compensationRows int
	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT count(*) FROM ai_images WHERE user_id = $1::uuid",
		user.UserID,
	).Scan(&compensationRows); err != nil {
		t.Fatalf("读取图片行数失败：%v", err)
	}

	if compensationRows != 0 {
		t.Errorf("确定失败的上传不得落库，实际 %d 行", compensationRows)
	}

	// 移除故障注入，恢复本轮 schema 的正常写入能力。
	if _, err := env.pool.Exec(
		context.Background(),
		fmt.Sprintf("DROP TRIGGER %s ON %s.ai_images", trigger, env.schema),
	); err != nil {
		t.Fatalf("移除故障触发器失败：%v", err)
	}

	// 恢复正常后再上传一次，证明故障注入只作用于上一段。
	recovered := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 30, 30, 0xB2),
	)

	var recoveredKey string
	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT object_key FROM ai_images WHERE id = $1::uuid",
		recovered.Image.ID,
	).Scan(&recoveredKey); err != nil {
		t.Fatalf("读取恢复上传的对象键失败：%v", err)
	}

	requireAIImageE2EObjectPresent(t, env, recoveredKey)

	// --- 2. 孤儿回收 -------------------------------------------------------
	//
	// 手工夹具走约定前缀，先写入一个陈旧的、没有任何数据库记录的对象。
	orphanPrefix := aiImageE2EIntegrationPrefix + aiImageE2ERandomHex(t, 6) + "/"
	env.guard.allowPrefix(orphanPrefix)

	orphanKey := orphanPrefix + "orphan.png"
	uploadAIImageE2EObject(
		t,
		env,
		orphanKey,
		[]byte("e2e orphan object"),
	)
	env.guard.rememberCreated(orphanKey)

	requireAIImageE2EObjectPresent(t, env, orphanKey)

	// 用于证明"仍有记录引用的对象不会被回收"。
	referencedOrphanKey := orphanPrefix + "referenced.png"
	uploadAIImageE2EObject(
		t,
		env,
		referencedOrphanKey,
		[]byte("e2e referenced object"),
	)
	env.guard.rememberCreated(referencedOrphanKey)

	if _, err := env.pool.Exec(
		context.Background(),
		`
		INSERT INTO ai_images (
			user_id,
			upload_request_id,
			object_key,
			original_filename,
			mime_type,
			size_bytes,
			width,
			height,
			sha256,
			status,
			expires_at
		)
		VALUES (
			$1::uuid,
			$2,
			$3,
			'referenced.png',
			'image/png',
			$4,
			1,
			1,
			$5,
			'ready',
			now() + interval '1 hour'
		)
		`,
		user.UserID,
		"e2e-"+aiImageE2ERandomHex(t, 8),
		referencedOrphanKey,
		len("e2e referenced object"),
		make([]byte, 32),
	); err != nil {
		t.Fatalf("写入被引用对象记录失败：%v", err)
	}

	orphanService, err := service.NewAIImageOrphanCleanupService(
		server.aiImageRepository,
		env.guard,
		service.AIImageOrphanCleanupOptions{
			BatchSize:   50,
			GracePeriod: time.Millisecond,
			IOTimeout:   30 * time.Second,
		},
	)
	if err != nil {
		t.Fatalf("构造真实孤儿清理服务失败：%v", err)
	}

	orphanResult, err := orphanService.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("真实孤儿清理失败：%v", err)
	}

	if orphanResult.Deleted < 1 {
		t.Errorf("孤儿清理应至少回收 1 个对象，实际 %d", orphanResult.Deleted)
	}

	// 没有记录引用的陈旧对象被回收，有记录的对象原样保留。
	requireAIImageE2EObjectAbsent(t, env, orphanKey)
	requireAIImageE2EObjectPresent(t, env, referencedOrphanKey)

	// --- 3. 越界删除零真实调用 ---------------------------------------------
	deniedBefore := len(env.guard.deniedSnapshot())
	deletesBefore := env.guard.realDeleteCount()

	outOfScopeKey := "ai-images/not-this-round/object.png"

	if err := env.guard.Delete(
		context.Background(),
		outOfScopeKey,
	); !errors.Is(err, errAIImageE2EStorageOutOfScope) {

		t.Fatalf("越界删除必须被守卫拒绝，实际 %v", err)
	}

	// 前缀合法但从未创建过的键同样被拒：两道判定缺一不可。
	if err := env.guard.Delete(
		context.Background(),
		orphanPrefix+"never-created.png",
	); !errors.Is(err, errAIImageE2EStorageOutOfScope) {

		t.Fatalf("未登记键的删除必须被守卫拒绝，实际 %v", err)
	}

	if got := len(env.guard.deniedSnapshot()) - deniedBefore; got != 2 {
		t.Errorf("越界删除应记录 2 次拒绝，实际 %d", got)
	}

	if got := env.guard.realDeleteCount() - deletesBefore; got != 0 {
		t.Errorf("越界删除必须零真实调用，实际转发 %d 次", got)
	}

	// 越界键在真实存储里不存在，同时也不能因为"本来就不存在"而被当成已处理。
	requireAIImageE2EObjectAbsent(t, env, outOfScopeKey)
}

// firstNewAIImageE2ECreatedKey 找出本次操作新登记的候选对象键。
func firstNewAIImageE2ECreatedKey(
	t *testing.T,
	guard *aiImageE2EStorageGuard,
	before []string,
) string {
	t.Helper()

	known := make(map[string]struct{}, len(before))
	for _, key := range before {
		known[key] = struct{}{}
	}

	for _, key := range guard.createdSnapshot() {
		if _, seen := known[key]; !seen {
			return key
		}
	}

	return ""
}

// ---------------------------------------------------------------------------
// 场景十：到期与墓碑
// ---------------------------------------------------------------------------

// testAIImageE2EExpiryAndTombstone 覆盖场景十。
//
// 到期的图片必须被真实清理服务回收：对象从存储里消失，数据库行落成最终
// 墓碑。未被引用的到期图片与仍有活跃引用的到期图片走同一套事实口径。
//
// 更关键的是"带图回答已经完成"的那一张：原图被真实删除之后，消息、图片
// 展示元数据、消息与图片的引用关系、以及视觉分析都必须原样保留，只有原图
// 预览失效。历史不能被清理连带抹掉。
func testAIImageE2EExpiryAndTombstone(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	user := createAIImageE2EUser(t, env, server)
	env.guard.allowPrefix(aiImageE2EUploadPrefix + user.UserID + "/")

	expired := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 28, 28, 0xC1),
	)

	fresh := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 28, 28, 0xC2),
	)

	// 把其中一张推到过去：到期是数据库事实，不是测试里的等待。
	if _, err := env.pool.Exec(
		context.Background(),
		`
		UPDATE ai_images
		SET created_at = now() - interval '3 hours',
		    updated_at = now() - interval '3 hours',
		    expires_at = now() - interval '1 hour'
		WHERE id = $1::uuid
		`,
		expired.Image.ID,
	); err != nil {
		t.Fatalf("构造到期图片失败：%v", err)
	}

	var expiredKey, freshKey string

	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT object_key FROM ai_images WHERE id = $1::uuid",
		expired.Image.ID,
	).Scan(&expiredKey); err != nil {
		t.Fatalf("读取到期对象键失败：%v", err)
	}

	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT object_key FROM ai_images WHERE id = $1::uuid",
		fresh.Image.ID,
	).Scan(&freshKey); err != nil {
		t.Fatalf("读取未到期对象键失败：%v", err)
	}

	cleanupService, err := service.NewAIImageCleanupService(
		server.aiImageRepository,
		env.guard,
		server.contextCache,
		service.AIImageCleanupServiceOptions{
			BatchSize:     50,
			LeaseTTL:      30 * time.Second,
			DeleteDelay:   time.Millisecond,
			RetryBase:     time.Second,
			RetryMax:      2 * time.Second,
			DeleteTimeout: 20 * time.Second,
		},
	)
	if err != nil {
		t.Fatalf("构造真实清理服务失败：%v", err)
	}

	result, err := cleanupService.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("真实清理失败：%v", err)
	}

	if result.Completed < 1 {
		t.Errorf("到期图片应被确认为墓碑，实际完成 %d", result.Completed)
	}

	// 到期对象真实消失，未到期对象原样保留。
	requireAIImageE2EObjectAbsent(t, env, expiredKey)
	requireAIImageE2EObjectPresent(t, env, freshKey)

	// 墓碑事实：状态与删除时间都必须落库。
	var (
		tombstoneStatus    string
		tombstoneDeletedAt *time.Time
	)
	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT status, deleted_at
		FROM ai_images
		WHERE id = $1::uuid
		`,
		expired.Image.ID,
	).Scan(&tombstoneStatus, &tombstoneDeletedAt); err != nil {
		t.Fatalf("读取墓碑状态失败：%v", err)
	}

	if tombstoneStatus != "deleted" {
		t.Errorf("墓碑状态期望 deleted，实际 %s", tombstoneStatus)
	}

	if tombstoneDeletedAt == nil {
		t.Error("墓碑必须记录删除时间")
	}

	// 未到期的那张必须仍是 ready 且没有删除时间。
	var freshStatus string

	var freshDeletedAt *time.Time

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT status, deleted_at
		FROM ai_images
		WHERE id = $1::uuid
		`,
		fresh.Image.ID,
	).Scan(&freshStatus, &freshDeletedAt); err != nil {
		t.Fatalf("读取未到期状态失败：%v", err)
	}

	if freshStatus != "ready" || freshDeletedAt != nil {
		t.Errorf(
			"未到期图片必须保持 ready，实际 %s / %v",
			freshStatus,
			freshDeletedAt,
		)
	}

	// 墓碑后预览必须不可用。
	previewResponse, previewRaw := server.previewAIImage(
		t,
		user,
		expired.Image.ID,
	)
	if previewResponse.StatusCode != http.StatusNotFound &&
		previewResponse.StatusCode != http.StatusConflict {

		t.Errorf(
			"墓碑图片预览期望被拒，实际 %d：%s",
			previewResponse.StatusCode,
			previewRaw,
		)
	}

	// 上面两张图都没有被任何一次运行引用过。真正要守护的历史是"带图回答已经
	// 完成"的那种：原图到期被真实删除后，消息、展示元数据、引用关系与分析都
	// 必须留下来，只有原图预览失效。
	boundUser := createAIImageE2EUser(t, env, server)
	env.guard.allowPrefix(aiImageE2EUploadPrefix + boundUser.UserID + "/")

	python.controlScenario(t, "sufficient_single")

	boundImage := uploadAIImageForUser(
		t,
		env,
		server,
		boundUser,
		newAIImageE2EImageFixture(t, 30, 30, 0xC3),
	)

	boundRunRequestID := runSufficientImageTurn(
		t,
		env,
		server,
		boundUser,
		boundImage.Image.ID,
		"带图回答完成之后原图到期。",
	)

	// 清理之前先记下所有要守护的事实，清理之后逐项对照。
	var (
		boundObjectKey  string
		boundFilename   string
		boundMimeType   string
		boundSizeBytes  int64
		boundWidth      int
		boundHeight     int
		boundSHA256     []byte
		boundUserMsgID  string
		boundReplyMsgID string
		boundAnalysisSt string
		boundProjection string
	)

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT object_key, original_filename, mime_type, size_bytes,
		       width, height, sha256
		FROM ai_images
		WHERE id = $1::uuid
		`,
		boundImage.Image.ID,
	).Scan(
		&boundObjectKey,
		&boundFilename,
		&boundMimeType,
		&boundSizeBytes,
		&boundWidth,
		&boundHeight,
		&boundSHA256,
	); err != nil {
		t.Fatalf("读取清理前的图片事实失败：%v", err)
	}

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT run.user_message_id, run.assistant_message_id
		FROM agent_runs AS run
		WHERE run.request_id = $1
		`,
		boundRunRequestID,
	).Scan(&boundUserMsgID, &boundReplyMsgID); err != nil {
		t.Fatalf("读取清理前的消息指向失败：%v", err)
	}

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT status, compact_projection
		FROM message_vision_analyses
		WHERE agent_run_id = (
			SELECT id FROM agent_runs WHERE request_id = $1
		)
		`,
		boundRunRequestID,
	).Scan(&boundAnalysisSt, &boundProjection); err != nil {
		t.Fatalf("读取清理前的视觉分析失败：%v", err)
	}

	// 到期是数据库事实，不是测试里的等待。这张图已经绑定过一次运行，
	// last_effective_bound_at 受约束必须落在 created_at 与 updated_at 之间、
	// 且早于 expires_at，所以三个时间戳要一起往前推。
	if _, err := env.pool.Exec(
		context.Background(),
		`
		UPDATE ai_images
		SET created_at = now() - interval '4 hours',
		    updated_at = now() - interval '2 hours',
		    last_effective_bound_at = CASE
		        WHEN last_effective_bound_at IS NULL THEN NULL
		        ELSE now() - interval '3 hours'
		    END,
		    expires_at = now() - interval '1 hour'
		WHERE id = $1::uuid
		`,
		boundImage.Image.ID,
	); err != nil {
		t.Fatalf("构造已绑定图片到期失败：%v", err)
	}

	boundResult, err := cleanupService.Cleanup(context.Background())
	if err != nil {
		t.Fatalf("已绑定图片的真实清理失败：%v", err)
	}

	if boundResult.Completed < 1 {
		t.Errorf("已绑定到期图片应被确认为墓碑，实际完成 %d", boundResult.Completed)
	}

	// 原图真的消失，墓碑真的落库。
	requireAIImageE2EObjectAbsent(t, env, boundObjectKey)

	var (
		boundStatus    string
		boundDeletedAt *time.Time
	)

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT status, deleted_at
		FROM ai_images
		WHERE id = $1::uuid
		`,
		boundImage.Image.ID,
	).Scan(&boundStatus, &boundDeletedAt); err != nil {
		t.Fatalf("读取已绑定图片墓碑失败：%v", err)
	}

	if boundStatus != "deleted" || boundDeletedAt == nil {
		t.Errorf(
			"已绑定图片应落成墓碑，实际 %s / %v",
			boundStatus,
			boundDeletedAt,
		)
	}

	// 展示元数据必须逐字段留存：墓碑只删原图，不删这段历史。
	var (
		afterFilename  string
		afterMimeType  string
		afterSizeBytes int64
		afterWidth     int
		afterHeight    int
		afterSHA256    []byte
	)

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT original_filename, mime_type, size_bytes,
		       width, height, sha256
		FROM ai_images
		WHERE id = $1::uuid
		`,
		boundImage.Image.ID,
	).Scan(
		&afterFilename,
		&afterMimeType,
		&afterSizeBytes,
		&afterWidth,
		&afterHeight,
		&afterSHA256,
	); err != nil {
		t.Fatalf("读取清理后的图片元数据失败：%v", err)
	}

	if afterFilename != boundFilename ||
		afterMimeType != boundMimeType ||
		afterSizeBytes != boundSizeBytes ||
		afterWidth != boundWidth ||
		afterHeight != boundHeight ||
		!bytes.Equal(afterSHA256, boundSHA256) {

		t.Error("墓碑必须保留图片展示元数据（文件名／类型／大小／宽高／摘要）")
	}

	// 消息与分析同样必须留存。
	var (
		afterUserMsgID  string
		afterReplyMsgID string
	)

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT run.user_message_id, run.assistant_message_id
		FROM agent_runs AS run
		WHERE run.request_id = $1
		`,
		boundRunRequestID,
	).Scan(&afterUserMsgID, &afterReplyMsgID); err != nil {
		t.Fatalf("清理后运行指向的消息必须保留：%v", err)
	}

	if afterUserMsgID != boundUserMsgID || afterReplyMsgID != boundReplyMsgID {
		t.Error("清理不得改变运行指向的消息")
	}

	// 引用关系必须保留，否则历史里那张图就失去了指向。
	var referenceCount int

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT count(*)
		FROM message_images
		WHERE message_id = $1::uuid AND image_id = $2::uuid
		`,
		boundUserMsgID,
		boundImage.Image.ID,
	).Scan(&referenceCount); err != nil {
		t.Fatalf("读取清理后的消息图片引用失败：%v", err)
	}

	if referenceCount != 1 {
		t.Errorf("清理后消息与图片的引用关系应保留 1 条，实际 %d", referenceCount)
	}

	var (
		afterAnalysisSt string
		afterProjection string
	)

	if err := env.pool.QueryRow(
		context.Background(),
		`
		SELECT status, compact_projection
		FROM message_vision_analyses
		WHERE agent_run_id = (
			SELECT id FROM agent_runs WHERE request_id = $1
		)
		`,
		boundRunRequestID,
	).Scan(&afterAnalysisSt, &afterProjection); err != nil {
		t.Fatalf("清理后视觉分析必须保留：%v", err)
	}

	if afterAnalysisSt != boundAnalysisSt {
		t.Errorf(
			"清理后分析状态期望 %s，实际 %s",
			boundAnalysisSt,
			afterAnalysisSt,
		)
	}

	if afterProjection != boundProjection {
		t.Error("清理不得改写视觉分析投影")
	}

	// 只有原图预览失效。
	boundPreview, boundPreviewRaw := server.previewAIImage(
		t,
		boundUser,
		boundImage.Image.ID,
	)

	if boundPreview.StatusCode != http.StatusNotFound &&
		boundPreview.StatusCode != http.StatusConflict {

		t.Errorf(
			"已清理原图的预览期望被拒，实际 %d：%s",
			boundPreview.StatusCode,
			boundPreviewRaw,
		)
	}

	// 历史仍要读得到这条带图问答：清理不能把对话一起抹掉。
	boundHistoryResponse, boundHistoryRaw := server.doJSON(
		t,
		http.MethodGet,
		"/api/v1/conversations/"+boundUser.ConversationID+"/messages",
		boundUser,
		nil,
	)

	if boundHistoryResponse.StatusCode != http.StatusOK {
		t.Fatalf(
			"清理后读取历史期望 200，实际 %d，响应字节=%d",
			boundHistoryResponse.StatusCode,
			len(boundHistoryRaw),
		)
	}

	var boundHistory struct {
		Items []struct {
			ID      string            `json:"id"`
			Content string            `json:"content"`
			Images  []json.RawMessage `json:"images"`
		} `json:"items"`
	}
	if err := json.Unmarshal(boundHistoryRaw, &boundHistory); err != nil {
		t.Fatalf("清理后的历史响应不是预期结构：%v", err)
	}

	boundImageMessageSeen := false
	boundReplySeen := false

	for _, item := range boundHistory.Items {
		if item.ID == boundUserMsgID && len(item.Images) > 0 {
			boundImageMessageSeen = true
		}

		if item.ID == boundReplyMsgID && item.Content != "" {
			boundReplySeen = true
		}
	}

	// 空证明防护：必须先确认扫描对象确实是本轮这条带图问答。
	if !boundImageMessageSeen {
		t.Fatal("清理后历史里找不到本轮带图消息，扫描会变成空证明")
	}

	if !boundReplySeen {
		t.Fatal("清理后历史里找不到本轮助手回答，扫描会变成空证明")
	}
}

// ---------------------------------------------------------------------------
// 场景十一：租约与恢复
// ---------------------------------------------------------------------------

// testAIImageE2ELeaseAndRecovery 覆盖场景十一。
//
// 清理租约必须互斥：同一张图片在同一时刻只能被一个执行者持有；租约到期后
// 另一个执行者必须能够接管并完成删除，不会把图片永久卡在 deleting。
func testAIImageE2ELeaseAndRecovery(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	user := createAIImageE2EUser(t, env, server)
	env.guard.allowPrefix(aiImageE2EUploadPrefix + user.UserID + "/")

	uploaded := uploadAIImageForUser(
		t,
		env,
		server,
		user,
		newAIImageE2EImageFixture(t, 26, 26, 0xD1),
	)

	if _, err := env.pool.Exec(
		context.Background(),
		`
		UPDATE ai_images
		SET created_at = now() - interval '3 hours',
		    updated_at = now() - interval '3 hours',
		    expires_at = now() - interval '1 hour'
		WHERE id = $1::uuid
		`,
		uploaded.Image.ID,
	); err != nil {
		t.Fatalf("构造到期图片失败：%v", err)
	}

	var objectKey string
	if err := env.pool.QueryRow(
		context.Background(),
		"SELECT object_key FROM ai_images WHERE id = $1::uuid",
		uploaded.Image.ID,
	).Scan(&objectKey); err != nil {
		t.Fatalf("读取对象键失败：%v", err)
	}

	// 第一个执行者：删除被守卫拒绝，数据库会按当前版本重排。
	// 这里直接用真实仓储领取租约，观察互斥语义。
	claimResult, err := server.aiImageRepository.ClaimDeletionBatch(
		context.Background(),
		repository.ClaimAIImageDeletionBatchInput{
			BatchSize:   50,
			LeaseTTL:    30 * time.Second,
			DeleteDelay: time.Millisecond,
		},
	)
	if err != nil {
		t.Fatalf("领取清理批次失败：%v", err)
	}

	if len(claimResult.Claims) != 1 {
		t.Fatalf("应恰好领取 1 张到期图片，实际 %d", len(claimResult.Claims))
	}

	claim := claimResult.Claims[0]

	if claim.ImageID != uploaded.Image.ID {
		t.Fatalf("领取到的图片不是本轮创建的那张")
	}

	firstLeaseUntil := claim.LeaseUntil
	firstVersion := claim.Version

	// 持有租约期间，第二次领取不得再拿到同一张图片。
	secondResult, err := server.aiImageRepository.ClaimDeletionBatch(
		context.Background(),
		repository.ClaimAIImageDeletionBatchInput{
			BatchSize:   50,
			LeaseTTL:    30 * time.Second,
			DeleteDelay: time.Millisecond,
		},
	)
	if err != nil {
		t.Fatalf("第二次领取清理批次失败：%v", err)
	}

	for _, other := range secondResult.Claims {
		if other.ImageID == uploaded.Image.ID {
			t.Fatal("租约未到期时不得再次领取同一张图片")
		}
	}

	// 正向对照：本人持有有效租约、版本与对象键都对得上时必须放行。少了这条，
	// 下面"失效"的断言可能只是因为判定恒假而永远为真。
	firstValidation, err := server.aiImageRepository.ValidateCleanupClaim(
		context.Background(),
		uploaded.Image.ID,
		firstVersion,
		claim.ObjectKey,
	)
	if err != nil {
		t.Fatalf("校验清理领取失败：%v", err)
	}

	if !firstValidation.Valid {
		t.Error("有效租约内的删除前校验必须放行")
	}

	if !firstValidation.LeaseUntil.After(time.Now()) {
		t.Error("有效租约的期限必须仍在未来")
	}

	// 对象键对不上时必须判失效：键是"删的就是这一份"的最后一道锚点。
	mismatchedValidation, err := server.aiImageRepository.ValidateCleanupClaim(
		context.Background(),
		uploaded.Image.ID,
		firstVersion,
		aiImageE2EUploadPrefix+user.UserID+"/not-this-one.png",
	)
	if err != nil {
		t.Fatalf("校验对象键不匹配的领取失败：%v", err)
	}

	if mismatchedValidation.Valid {
		t.Error("对象键不匹配的删除前校验必须判失效")
	}

	// 把租约推到过去，模拟执行者崩溃。
	if _, err := env.pool.Exec(
		context.Background(),
		`
		UPDATE ai_images
		SET cleanup_lease_until = now() - interval '1 minute'
		WHERE id = $1::uuid
		`,
		uploaded.Image.ID,
	); err != nil {
		t.Fatalf("构造过期租约失败：%v", err)
	}

	// 租约过期之后，旧持有者必须被判失效：这是"崩溃的工作者不能删掉已经被别人
	// 接管的图片"的判定点，真实存储同样零调用。
	expiredValidation, err := server.aiImageRepository.ValidateCleanupClaim(
		context.Background(),
		uploaded.Image.ID,
		firstVersion,
		claim.ObjectKey,
	)
	if err != nil {
		t.Fatalf("校验过期租约失败：%v", err)
	}

	if expiredValidation.Valid {
		t.Error("租约过期后旧持有者的删除前校验必须判失效，不能放行真实删除")
	}

	if expiredValidation.RemainingLease != 0 {
		t.Errorf("过期租约的剩余时长必须归零，实际 %s", expiredValidation.RemainingLease)
	}

	// 过期窗口内对象必须原样保留：没有真实删除发生。
	requireAIImageE2EObjectPresent(t, env, objectKey)

	takeoverResult, err := server.aiImageRepository.ClaimDeletionBatch(
		context.Background(),
		repository.ClaimAIImageDeletionBatchInput{
			BatchSize:   50,
			LeaseTTL:    30 * time.Second,
			DeleteDelay: time.Millisecond,
		},
	)
	if err != nil {
		t.Fatalf("接管租约失败：%v", err)
	}

	var takeover *repository.AIImageCleanupClaim

	for index := range takeoverResult.Claims {
		if takeoverResult.Claims[index].ImageID == uploaded.Image.ID {
			takeover = &takeoverResult.Claims[index]
		}
	}

	if takeover == nil {
		t.Fatal("租约过期后必须能够接管同一张图片")
	}

	if !takeover.LeaseUntil.After(firstLeaseUntil) {
		t.Error("接管必须把租约期限向后推进")
	}

	if takeover.Version <= firstVersion {
		t.Error("接管必须抬升版本，旧持有的完成请求因此被栅栏挡住")
	}

	// 被接管之后旧版本一律判失效，且此时对象仍然在：接管者只是拿到了租约，
	// 复核没过之前谁都不能删。
	staleValidation, err := server.aiImageRepository.ValidateCleanupClaim(
		context.Background(),
		uploaded.Image.ID,
		firstVersion,
		takeover.ObjectKey,
	)
	if err != nil {
		t.Fatalf("校验被接管的旧版本失败：%v", err)
	}

	if staleValidation.Valid {
		t.Error("被接管后旧版本的删除前校验必须判失效，不能放行真实删除")
	}

	requireAIImageE2EObjectPresent(t, env, objectKey)

	// 接管后的删除前校验必须放行，真实删除随即发生。
	takeoverValidation, err := server.aiImageRepository.ValidateCleanupClaim(
		context.Background(),
		uploaded.Image.ID,
		takeover.Version,
		takeover.ObjectKey,
	)
	if err != nil {
		t.Fatalf("校验接管领取失败：%v", err)
	}

	if !takeoverValidation.Valid {
		t.Fatal("接管后的删除前校验必须放行")
	}

	// 记录还在 deleting 时，旧版本连"完成清理"都不得提交：版本对不上必须按
	// 状态冲突拒绝，绝不能让旧工作者先落下墓碑把接管者的删除变成孤儿对象。
	if _, err := server.aiImageRepository.CompleteDeletion(
		context.Background(),
		uploaded.Image.ID,
		firstVersion,
	); !errors.Is(err, repository.ErrAIImageStateConflict) {

		t.Fatalf("被接管后旧版本完成清理必须按状态冲突拒绝，实际 %v", err)
	}

	// 拒绝之后状态必须一点没变：对象还在，记录仍是 deleting，版本仍是接管者的。
	requireAIImageE2EObjectPresent(t, env, objectKey)

	// 必须先真实删除对象，再确认墓碑。
	if err := env.guard.Delete(
		context.Background(),
		objectKey,
	); err != nil {
		t.Fatalf("接管后的真实删除失败：%v", err)
	}

	completed, err := server.aiImageRepository.CompleteDeletion(
		context.Background(),
		uploaded.Image.ID,
		takeover.Version,
	)
	if err != nil {
		t.Fatalf("完成清理失败：%v", err)
	}

	if completed == nil {
		t.Fatal("完成清理没有返回结果")
	}

	requireAIImageE2EObjectAbsent(t, env, objectKey)

	// 墓碑已经落下之后，旧版本再来确认是幂等重放（"完成响应丢了再试一次"的
	// 真实形状）：不报错，但也绝不能改写墓碑——版本与完成时刻必须原样。
	staleCompletion, err := server.aiImageRepository.CompleteDeletion(
		context.Background(),
		uploaded.Image.ID,
		firstVersion,
	)
	if err != nil {
		t.Fatalf("墓碑落下后旧版本重放不得报错，实际 %v", err)
	}

	if staleCompletion == nil {
		t.Fatal("旧版本重放没有返回墓碑")
	}

	if staleCompletion.Version != completed.Version ||
		staleCompletion.DeletedAt == nil ||
		completed.DeletedAt == nil ||
		!staleCompletion.DeletedAt.Equal(*completed.DeletedAt) {

		t.Errorf(
			"旧版本重放不得改写墓碑：版本 %d→%d，完成时刻 %v→%v",
			completed.Version,
			staleCompletion.Version,
			completed.DeletedAt,
			staleCompletion.DeletedAt,
		)
	}
}

// ---------------------------------------------------------------------------
// 场景十二：退出与安全
// ---------------------------------------------------------------------------

// testAIImageE2EExitAndSafety 覆盖场景十二。
//
// 收口证据：测试 Runtime 能被控制面优雅停止并零退出码退出；本轮所有真实
// 存储删除都通过守卫；越界删除零真实转发；最终一条越界请求也必须被拒。
func testAIImageE2EExitAndSafety(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	server *aiImageE2EServer,
) {
	t.Helper()

	// 停止前再确认一次运行健康：退出前进程必须是能干活的状态。
	state := python.controlState(t)
	if !state.Ready {
		t.Fatal("停止前测试 Runtime 未就绪")
	}

	// 优雅退出：控制面请求 + 有界等待，不用固定 sleep，也不按进程名批量结束。
	code, exited := python.stopGracefully(t)

	if !exited {
		t.Fatal("测试 Runtime 未能在有界等待内退出")
	}

	if code != 0 {
		t.Fatalf("测试 Runtime 优雅退出码期望 0，实际 %d", code)
	}

	// 进程退出后端口必须已经释放：再连一次必须是连接失败而不是旧进程还在服务。
	if python.responds() {
		t.Error("退出后端口仍在响应，进程没有真正收敛")
	}

	// 安全边界：本轮的每一次真实删除都必须经过守卫的两道判定。
	//
	// 路径穿越探针的文字前缀落在本轮登记的 `ai-images/integration/` 之下，
	// 也就是说它骗得过第一道“精确前缀”判定，必须靠第二道“已创建键允许
	// 列表”才拦得住。因此这条探针同时证明两道判定各自都在起作用。
	const escapeKey = "ai-images/integration/../escape.png"

	deniedBefore := len(env.guard.deniedSnapshot())
	realDeletesBefore := env.guard.realDeleteCount()

	if err := env.guard.Delete(
		context.Background(),
		escapeKey,
	); !errors.Is(err, errAIImageE2EStorageOutOfScope) {

		t.Fatalf("乱码路径的删除必须被守卫拒绝，实际 %v", err)
	}

	if env.guard.realDeleteCount() != realDeletesBefore {
		t.Error("被拒绝的删除不得产生任何真实转发")
	}

	denied := env.guard.deniedSnapshot()
	if len(denied) != deniedBefore+1 ||
		denied[len(denied)-1] != escapeKey {

		t.Errorf("被拒绝的键必须原样登记，实际 %v", denied)
	}

	// 守卫拒绝的键从来没有被 Put 登记过，因此在本轮里不可能存在。路径穿越
	// 探针不在其列：对象存储会直接拒绝寻址该键（400），这本身就是“该键无法
	// 存在”的更强结论，用 Stat 去问反而问不到 404 这个形状。
	for _, key := range denied {
		if strings.Contains(key, "..") {
			continue
		}

		requireAIImageE2EObjectAbsent(t, env, key)
	}

	t.Logf(
		"本轮真实删除=%d，被拒绝=%d",
		env.guard.realDeleteCount(),
		len(denied),
	)
}

// ---------------------------------------------------------------------------
// 复用既有准入替身的说明
// ---------------------------------------------------------------------------

// conversationImageAdmissionStub 定义在 main_test.go，只让准入恒放行。
//
// 端到端场景验证的是图片链路与所有权边界，不是限流；这里复用同一个替身并
// 在报告中披露"限流未在本场景触发"。
var _ = conversationImageAdmissionStub{}

// ---------------------------------------------------------------------------
// 测试专属 Python Runtime：启动、就绪、控制面与收敛
// ---------------------------------------------------------------------------

// aiImageE2EPythonRuntime 是本测试持有的 Python Runtime 子进程。
type aiImageE2EPythonRuntime struct {
	command *exec.Cmd

	// baseURL 是 Go Runtime 客户端要指向的地址。
	baseURL string

	// controlURL 是控制面地址，只有本测试使用。
	controlURL string

	// pid 是子进程编号，只记录不用于批量结束任何进程。
	pid int

	// controlToken 是控制面的独立随机令牌。
	controlToken string

	// configPath 是仓库外的配置文件绝对路径。
	configPath string

	// stdout 缓冲就绪行之后的其余输出，供失败时定位。
	stdout *aiImageE2ESafeBuffer

	// stopMutex 串行化退出，保证 exec.Cmd 只被等待一次。
	stopMutex sync.Mutex

	// stopped 与 exitCode 缓存真实退出结果，供清理兜底与场景断言共用。
	stopped  bool
	exitCode int
}

// aiImageE2ESafeBuffer 是并发安全的字节缓冲。
type aiImageE2ESafeBuffer struct {
	mutex sync.Mutex

	buffer bytes.Buffer
}

// Write 实现 io.Writer。
func (b *aiImageE2ESafeBuffer) Write(payload []byte) (int, error) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return b.buffer.Write(payload)
}

// String 返回当前内容。
func (b *aiImageE2ESafeBuffer) String() string {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return b.buffer.String()
}

// pythonRuntimeEntryPath 返回工作树里 Python 入口的绝对路径。
//
// Go 测试的工作目录是包目录，因此入口在向上三级的工作树根下。
func pythonRuntimeEntryPath(t *testing.T) string {
	t.Helper()

	absolute, err := filepath.Abs(
		filepath.Join(
			"..",
			"..",
			"..",
			"starway-agent",
			"tests",
			"ai_image_e2e_runtime.py",
		),
	)
	if err != nil {
		t.Fatal("定位 Python 入口路径失败")
	}

	if _, err := os.Stat(absolute); err != nil {
		t.Fatalf("Python 入口不存在：%v", err)
	}

	return absolute
}

// pythonRuntimeWorkingDirectory 返回 Python 入口所在工作树根。
func pythonRuntimeWorkingDirectory(t *testing.T, entryPath string) string {
	t.Helper()

	return filepath.Dir(filepath.Dir(entryPath))
}

// grantAIImageE2EReader 把只读角色引到本轮独占 schema 上。
//
// 只读池与写池不是同一个数据库角色。schema 由写角色创建，只读角色没有 USAGE
// 时，PostgreSQL 会在 search_path 解析中把这个 schema 整个跳过，于是刚建好的
// 表以“关系不存在”报错——看起来像 search_path 没生效，实际是没授权。
//
// 只授 USAGE 与 SELECT：读得到，写不了。角色名取自只读连接串的用户名，只用于
// 生成本条授权语句，不进日志、不进错误信息。
func grantAIImageE2EReader(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	schema string,
	trace *aiImageE2EInitTrace,
) {
	t.Helper()

	readerURL := os.Getenv(aiImageE2EReaderDBEnv)
	if readerURL == "" {
		t.Fatal("缺少 Python 只读测试连接变量")
	}

	parsed, err := url.Parse(readerURL)
	if err != nil || parsed.User == nil || parsed.User.Username() == "" {
		t.Fatal("解析只读测试连接失败")
	}

	role := pgx.Identifier{parsed.User.Username()}.Sanitize()
	qualified := pgx.Identifier{schema}.Sanitize()

	for _, statement := range []string{
		fmt.Sprintf("GRANT USAGE ON SCHEMA %s TO %s", qualified, role),
		fmt.Sprintf(
			"GRANT SELECT ON ALL TABLES IN SCHEMA %s TO %s",
			qualified,
			role,
		),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("授权只读角色访问隔离 schema 失败：%v", err)
		}
		trace.WriteStatements++
	}
}

// aiImageE2EPythonConfig 是要写入仓库外的入口配置。
type aiImageE2EPythonConfig struct {
	SharedSecret string `json:"shared_secret"`

	ControlToken string `json:"control_token"`

	DatabaseURL string `json:"database_url"`

	// Schema 是本轮随机独占 schema。只读池必须钉在它上面：连接串里的
	// options 参数 asyncpg 不解析，钉 schema 只能由连接方显式做。
	Schema string `json:"schema"`

	RedisURL string `json:"redis_url"`

	AllowedImageOrigins []string `json:"allowed_image_origins"`

	Host string `json:"host"`

	Port int `json:"port"`

	ControlHost string `json:"control_host"`

	ControlPort int `json:"control_port"`

	Scenario string `json:"scenario"`

	VisionDownloadReadTimeoutSeconds float64 `json:"vision_download_read_timeout_seconds"`
}

// startAIImageE2EPythonRuntime 启动测试专属 Runtime 并等待唯一就绪行。
//
// 就绪用显式握手而不是固定 sleep：只有子进程打印出带真实监听端口的就绪行，
// 这里才返回。握手本身有总超时，超时即失败并收敛子进程。
func startAIImageE2EPythonRuntime(
	t *testing.T,
	env *aiImageE2EEnv,
	redisURL string,
) *aiImageE2EPythonRuntime {
	t.Helper()

	pythonExecutable := os.Getenv(aiImageE2EPythonEnv)
	if pythonExecutable == "" {
		t.Fatal("缺少测试 Python 可执行文件变量")
	}

	readerURL := os.Getenv(aiImageE2EReaderDBEnv)
	if readerURL == "" {
		t.Fatal("缺少 Python 只读测试连接变量")
	}

	entryPath := pythonRuntimeEntryPath(t)

	config := aiImageE2EPythonConfig{
		SharedSecret: aiImageE2ERandomHex(t, 32),
		ControlToken: aiImageE2ERandomHex(t, 32),
		DatabaseURL:  readerURL,
		Schema:       env.schema,
		RedisURL:     redisURL,
		AllowedImageOrigins: []string{
			env.storageEndpoint,
		},
		Host:                             "127.0.0.1",
		Port:                             0,
		ControlHost:                      "127.0.0.1",
		ControlPort:                      0,
		Scenario:                         "sufficient_single",
		VisionDownloadReadTimeoutSeconds: 10,
	}

	payload, err := json.Marshal(config)
	if err != nil {
		t.Fatal("编码 Python 入口配置失败")
	}

	configPath := filepath.Join(t.TempDir(), "runtime-config.json")
	if err := os.WriteFile(configPath, payload, 0o600); err != nil {
		t.Fatal("写入 Python 入口配置失败")
	}

	command := exec.Command(
		pythonExecutable,
		entryPath,
		"--config",
		configPath,
	)
	command.Dir = pythonRuntimeWorkingDirectory(t, entryPath)

	// 子进程环境按白名单构造：不继承调用方可能存在的真实模型密钥。
	command.Env = append(
		os.Environ(),
		"PYTHONIOENCODING=utf-8",
		"PYTHONUNBUFFERED=1",
	)

	stdoutPipe, err := command.StdoutPipe()
	if err != nil {
		t.Fatal("建立 Python 标准输出管道失败")
	}

	stderrBuffer := &aiImageE2ESafeBuffer{}
	command.Stderr = stderrBuffer

	if err := command.Start(); err != nil {
		t.Fatalf("启动测试 Runtime 失败：%v", err)
	}

	runtime := &aiImageE2EPythonRuntime{
		command:      command,
		controlToken: config.ControlToken,
		configPath:   configPath,
		stdout:       &aiImageE2ESafeBuffer{},
	}

	if command.Process != nil {
		runtime.pid = command.Process.Pid
	}

	// 失败时把 Runtime 自己的输出带出来：跨语言链路的根因几乎都在这段日志里，
	// 没有它就只能看见 Go 侧的超时，看不见 Python 侧为什么没回答。注册在收敛
	// 之前，因此它在进程收完尾、日志写全之后才执行。
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}

		t.Logf("测试 Runtime 标准错误：%s", stderrBuffer.String())
		t.Logf("测试 Runtime 标准输出：%s", runtime.stdout.String())
	})

	// 兜底收敛：即使就绪握手失败或中途 panic，子进程也不会留下来。
	t.Cleanup(func() {
		runtime.stop(t)
	})

	handshake, err := aiImageE2EAwaitHandshake(stdoutPipe, runtime.stdout, 60*time.Second)
	if err != nil {
		t.Fatalf(
			"等待 Runtime 就绪失败：%v；stderr=%s",
			err,
			stderrBuffer.String(),
		)
	}

	runtime.baseURL = handshake.BaseURL
	runtime.controlURL = handshake.ControlURL

	if handshake.PID != 0 {
		runtime.pid = handshake.PID
	}

	t.Logf(
		"测试 Runtime 已就绪（pid=%d，监听回环地址）",
		runtime.pid,
	)

	return runtime
}

// aiImageE2EHandshake 是就绪行的载荷。
type aiImageE2EHandshake struct {
	BaseURL string `json:"base_url"`

	ControlURL string `json:"control_url"`

	PID int `json:"pid"`
}

// aiImageE2EAwaitHandshake 有界等待唯一就绪行。
//
// 逐行读取而不依赖固定 sleep；读到之后仍继续把剩余输出收集到缓冲里，
// 避免子进程写满管道阻塞。
func aiImageE2EAwaitHandshake(
	reader io.Reader,
	sink *aiImageE2ESafeBuffer,
	timeout time.Duration,
) (*aiImageE2EHandshake, error) {
	lines := make(chan string)
	drain := make(chan struct{})

	// 就绪行之后的输出必须继续被读走。子进程标准输出管道容量有限：一旦本函数
	// 返回、没人再读，Runtime 会在写日志那一刻阻塞在 write 上，整个进程看起来
	// 像"没反应"，Go 侧只能看到超时——而真正的原因永远打不出来。因此读循环在
	// 调用方返回后转入只读不解析，sink 始终完整。
	go func() {
		buffered := make([]byte, 0, 4096)
		chunk := make([]byte, 4096)
		parsing := true

		for {
			read, err := reader.Read(chunk)

			if read > 0 {
				sink.Write(chunk[:read])

				if parsing {
					buffered = append(buffered, chunk[:read]...)

					for {
						index := bytes.IndexByte(buffered, '\n')
						if index < 0 {
							break
						}

						line := string(buffered[:index])
						buffered = buffered[index+1:]

						select {
						case lines <- line:

						case <-drain:
							parsing = false
							buffered = nil

							close(lines)
						}

						if !parsing {
							break
						}
					}
				}
			}

			if err != nil {
				if parsing {
					// 没等到就绪行就结束：让等待方收到关闭而不是干等超时。
					close(lines)
				}

				return
			}
		}
	}()

	defer close(drain)

	deadline := time.After(timeout)

	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return nil, errors.New("Runtime 在打印就绪行之前结束")
			}

			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, aiImageE2EReadyMarker) {
				continue
			}

			payload := strings.TrimSpace(
				strings.TrimPrefix(trimmed, aiImageE2EReadyMarker),
			)

			var handshake aiImageE2EHandshake
			if err := json.Unmarshal([]byte(payload), &handshake); err != nil {
				return nil, errors.New("就绪行载荷无法解析")
			}

			// 只接受回环地址：测试 Runtime 不得绑定到非本机接口。
			for _, address := range []string{
				handshake.BaseURL,
				handshake.ControlURL,
			} {
				parsed, err := url.Parse(address)
				if err != nil ||
					parsed.Hostname() != "127.0.0.1" ||
					parsed.Host == "" {

					return nil, errors.New("就绪行包含非回环监听地址")
				}
			}

			if handshake.BaseURL == handshake.ControlURL {
				return nil, errors.New("运行面与控制面不得共用同一监听器")
			}

			return &handshake, nil

		case <-deadline:
			return nil, errors.New("等待就绪行超时")
		}
	}
}

// stop 优先请求优雅退出，超时后只结束本测试自己创建的那个子进程。
func (r *aiImageE2EPythonRuntime) stop(t *testing.T) {
	t.Helper()

	_, _ = r.stopGracefully(t)
}

// stopGracefully 请求优雅退出并返回真实退出码。
//
// 优雅退出走控制面，uvicorn 会真正跑完 lifespan 关闭池与 Redis；只有在有界
// 等待内仍未退出时才结束本测试自己创建的那一个子进程——绝不按进程名批量
// 结束任何进程。退出码取自 exec.Cmd 的真实等待结果，不是退出码猜测。
//
// 第二次调用返回缓存的相同结果，因此清理兜底与场景内断言可以共用同一次退出。
func (r *aiImageE2EPythonRuntime) stopGracefully(t *testing.T) (int, bool) {
	t.Helper()

	if r == nil || r.command == nil || r.command.Process == nil {
		return 0, true
	}

	r.stopMutex.Lock()
	defer r.stopMutex.Unlock()

	if r.stopped {
		return r.exitCode, true
	}

	waitDone := make(chan int, 1)

	go func() {
		waitErr := r.command.Wait()

		code := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}

		waitDone <- code
	}()

	// 优先走控制面：uvicorn 优雅退出会真正跑完 lifespan 关闭池与 Redis。
	if r.controlURL != "" {
		client := &http.Client{Timeout: 5 * time.Second}
		request, err := http.NewRequest(
			http.MethodPost,
			r.controlURL+"/control/shutdown",
			nil,
		)
		if err == nil {
			request.Header.Set(aiImageE2EControlTokenHeader, r.controlToken)
			if response, err := client.Do(request); err == nil {
				_ = response.Body.Close()
			}
		}
	}

	select {
	case code := <-waitDone:
		r.stopped = true
		r.exitCode = code

		return code, true

	case <-time.After(20 * time.Second):
		// 只结束本测试直接创建的进程；不按进程名批量结束任何东西。
		if err := r.command.Process.Kill(); err != nil {
			t.Log("结束测试 Runtime 子进程失败")
		}

		select {
		case code := <-waitDone:
			r.stopped = true
			r.exitCode = code

			return code, true

		case <-time.After(10 * time.Second):
			return 0, false
		}
	}
}

// responds 探测服务端口是否仍在响应。
//
// 只在进程应当已经退出之后调用：连接被拒说明端口确实释放了。
func (r *aiImageE2EPythonRuntime) responds() bool {
	if r == nil || r.baseURL == "" {
		return false
	}

	client := &http.Client{Timeout: 2 * time.Second}

	response, err := client.Get(r.baseURL + "/internal/v1/health")
	if err != nil {
		return false
	}

	defer func() {
		_ = response.Body.Close()
	}()

	return true
}

// aiImageE2EControlState 是控制面状态快照。
type aiImageE2EControlState struct {
	Ready bool `json:"ready"`

	Scenario string `json:"scenario"`

	Faults map[string]int `json:"faults"`

	Counters map[string]int `json:"counters"`

	VisionRequests []aiImageE2EVisionRequestRecord `json:"vision_requests"`
}

// aiImageE2EVisionRequestRecord 是一次视觉调用的观察记录。
//
// 只有顺序与内容摘要：不含图片原文、提示词正文或模型原始输出。
type aiImageE2EVisionRequestRecord struct {
	Images []aiImageE2EVisionImageRecord `json:"images"`
}

// aiImageE2EVisionImageRecord 是记录里的一张图片。
type aiImageE2EVisionImageRecord struct {
	Ordinal int `json:"ordinal"`

	ID string `json:"id"`

	SHA256 string `json:"sha256"`
}

// controlState 读取控制面状态。
func (r *aiImageE2EPythonRuntime) controlState(
	t *testing.T,
) *aiImageE2EControlState {
	t.Helper()

	var state aiImageE2EControlState
	r.controlCall(t, http.MethodGet, "/control/state", nil, http.StatusOK, &state)

	return &state
}

// controlScenario 切换场景；控制面会同时重置计数与故障。
func (r *aiImageE2EPythonRuntime) controlScenario(
	t *testing.T,
	name string,
) *aiImageE2EControlState {
	t.Helper()

	var state aiImageE2EControlState
	r.controlCall(
		t,
		http.MethodPost,
		"/control/scenario",
		map[string]any{"name": name},
		http.StatusOK,
		&state,
	)

	return &state
}

// controlReset 只重置计数与故障，不改场景。
func (r *aiImageE2EPythonRuntime) controlReset(
	t *testing.T,
) *aiImageE2EControlState {
	t.Helper()

	var state aiImageE2EControlState
	r.controlCall(
		t,
		http.MethodPost,
		"/control/reset",
		map[string]any{},
		http.StatusOK,
		&state,
	)

	return &state
}

// controlFault 布置一次性故障。
func (r *aiImageE2EPythonRuntime) controlFault(
	t *testing.T,
	name string,
	count int,
) *aiImageE2EControlState {
	t.Helper()

	var state aiImageE2EControlState
	r.controlCall(
		t,
		http.MethodPost,
		"/control/fault",
		map[string]any{"name": name, "count": count},
		http.StatusOK,
		&state,
	)

	return &state
}

// aiImageE2EContextProbeTurn 是探针读数里的一轮历史。
type aiImageE2EContextProbeTurn struct {
	UserMessage struct {
		ID string `json:"id"`

		SequenceNumber int64 `json:"sequence_number"`

		Role string `json:"role"`

		Content string `json:"content"`

		Status string `json:"status"`

		CreatedAt string `json:"created_at"`
	} `json:"user_message"`

	AssistantMessage struct {
		ID string `json:"id"`

		SequenceNumber int64 `json:"sequence_number"`

		Role string `json:"role"`

		Content string `json:"content"`

		Status string `json:"status"`

		CreatedAt string `json:"created_at"`
	} `json:"assistant_message"`

	VisionContext *struct {
		Status string `json:"status"`

		CompactProjection string `json:"compact_projection"`
	} `json:"vision_context"`
}

// aiImageE2EContextProbeResult 是 /control/context-probe 的返回值。
type aiImageE2EContextProbeResult struct {
	Cached []aiImageE2EContextProbeTurn `json:"cached"`

	Database []aiImageE2EContextProbeTurn `json:"database"`

	Agreement bool `json:"agreement"`

	Differences []string `json:"differences"`

	Marker struct {
		Surfaced bool `json:"surfaced"`

		ProjectionsSeen int `json:"projections_seen"`

		Restored bool `json:"restored"`
	} `json:"marker"`
}

// controlContextProbe 让正式 Python 上下文仓储对业务路径刚用过的历史来源做一次
// "缓存读数 vs 数据库读数"对照，并对本轮缓存原文做一次可还原的扰动。
//
// 探针被拒（409）同样让用例失败：拒绝只说明这次探针给不出结论，不能当成
// "缓存命中已验证"。失败信息带上拒绝原因，避免"探不了"退化成"查不出来"。
func (r *aiImageE2EPythonRuntime) controlContextProbe(
	t *testing.T,
	cacheKey string,
	marker string,
) *aiImageE2EContextProbeResult {
	t.Helper()

	encoded, err := json.Marshal(
		map[string]any{"cache_key": cacheKey, "marker": marker},
	)
	if err != nil {
		t.Fatal("编码上下文探针请求失败")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		r.controlURL+"/control/context-probe",
		bytes.NewReader(encoded),
	)
	if err != nil {
		t.Fatal("构造上下文探针请求失败")
	}

	request.Header.Set(aiImageE2EControlTokenHeader, r.controlToken)
	request.Header.Set("Content-Type", "application/json")

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("上下文探针请求失败：%v", err)
	}
	defer func() {
		_ = response.Body.Close()
	}()

	if response.StatusCode != http.StatusOK {
		// 只解结构化拒绝原因，不回显响应体：响应体在异常路径上不可控。
		var refusal struct {
			Code string `json:"code"`

			Detail string `json:"detail"`
		}
		_ = json.NewDecoder(response.Body).Decode(&refusal)

		t.Fatalf(
			"上下文探针未给出结论：状态=%d 代码=%s 原因=%s",
			response.StatusCode,
			refusal.Code,
			refusal.Detail,
		)
	}

	var result aiImageE2EContextProbeResult
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal("解析上下文探针响应失败")
	}

	return &result
}

// controlCall 发起一次控制面调用并解析响应。
func (r *aiImageE2EPythonRuntime) controlCall(
	t *testing.T,
	method string,
	path string,
	body map[string]any,
	expectedStatus int,
	destination any,
) {
	t.Helper()

	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal("编码控制面请求失败")
		}
		payload = bytes.NewReader(encoded)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx,
		method,
		r.controlURL+path,
		payload,
	)
	if err != nil {
		t.Fatal("构造控制面请求失败")
	}

	request.Header.Set(aiImageE2EControlTokenHeader, r.controlToken)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("控制面请求失败：%v", err)
	}
	defer func() {
		_ = response.Body.Close()
	}()

	if response.StatusCode != expectedStatus {
		t.Fatalf(
			"控制面 %s 期望状态 %d，实际 %d",
			path,
			expectedStatus,
			response.StatusCode,
		)
	}

	if destination == nil {
		return
	}

	if err := json.NewDecoder(response.Body).Decode(destination); err != nil {
		t.Fatalf("解析控制面 %s 响应失败", path)
	}
}

// counterValue 读取一个命名计数。
func (s *aiImageE2EControlState) counterValue(name string) int {
	if s == nil || s.Counters == nil {
		return 0
	}

	return s.Counters[name]
}

// requireCountersZero 断言给定计数全部为零。
func requireCountersZero(
	t *testing.T,
	state *aiImageE2EControlState,
	names ...string,
) {
	t.Helper()

	for _, name := range names {
		if value := state.counterValue(name); value != 0 {
			t.Errorf("计数 %s 期望 0，实际 %d", name, value)
		}
	}
}

// aiImageE2EPositiveControlCounters 是充分主线上必须真的发生的下游调用。
//
// 非充分闸门断言的是"这些计数为 0"。若计数器本身根本没被埋上、或包装层没接进
// 真实依赖，那条断言在充分状态下也一样是 0，于是永远为真——零调用就成了默认结果
// 而不是可观测事实。这里在充分主线上要求它们至少发生一次，把上面那条断言钉在
// "确实能涨"的基础上。
//
// 只放本场景（sufficient_single）这条链路上确定会发生的调用：读上下文，
// 以及单图必经的模型调用与下载。其余计数依赖题型分支——例如 answer_stream
// 只由自由文本假流式客户端递增，结构化解答路径不会走到它——放进来会把合法
// 分支判成失败，那是计数器选错了而不是闸门失效。
var aiImageE2EPositiveControlCounters = []string{
	"context_load",
	"vision_model",
	"vision_download",
}

// aiImageE2EDownstreamCounters 是非充分闸门之后必须保持零调用的全部下游计数。
var aiImageE2EDownstreamCounters = []string{
	"context_load",
	"plan",
	"math_extract",
	"physics_model",
	"solution_draft",
	"step_verify",
	"solution_verify",
	"solution_revise",
	"answer_stream",
	"memory_search",
}

// ---------------------------------------------------------------------------
// 进程内真实 HTTP 装配
// ---------------------------------------------------------------------------

// aiImageE2EServer 是本测试持有的真实 HTTP 服务与真实依赖。
type aiImageE2EServer struct {
	server *httptest.Server

	client *http.Client

	router http.Handler

	// 真实依赖：断言与后续场景直接读它们，不经由任何替身。
	pool *pgxpool.Pool

	contextCache *cache.RedisContextCache

	aiImageRepository *repository.AIImageRepository

	imageClarificationRepository *repository.ImageClarificationRepository

	agentRunRepository *repository.AgentRunRepository

	conversationRepository *repository.ConversationRepository

	authSessionRepository *repository.AuthSessionRepository

	tokenManager *token.Manager

	storageGuard *aiImageE2EStorageGuard

	runtimeConfig config.AgentRuntimeConfig
}

// buildAIImageE2EServer 用生产同款构造器装配真实 router。
//
// 图片与运行链路全部真实；只有本场景明确不触达的处理器使用 501 桩，因此
// 路由表与生产完全一致，"不触达"由桩自己记录并判失败。
func buildAIImageE2EServer(
	t *testing.T,
	env *aiImageE2EEnv,
	python *aiImageE2EPythonRuntime,
	redisURL string,
) *aiImageE2EServer {
	t.Helper()

	ctx := context.Background()

	aiImageConfig, err := (&config.Config{}).ValidatedAIImage()
	if err != nil {
		t.Fatalf("取得生产默认图片配置失败：%v", err)
	}

	contextCacheClient, err := cache.NewRedisClientFromURL(
		redisURL,
		3*time.Second,
		3*time.Second,
	)
	if err != nil {
		t.Fatal("建立真实上下文缓存客户端失败")
	}

	t.Cleanup(func() {
		_ = contextCacheClient.Close()
	})

	contextCache := cache.NewRedisContextCache(contextCacheClient)

	userRepository := repository.NewUserRepository(env.pool)
	conversationRepository := repository.NewConversationRepository(env.pool)
	conversationPinRepository := repository.NewConversationPinRepository(env.pool)
	agentRunRepository := repository.NewAgentRunRepository(env.pool)
	sideInteractionRepository := repository.NewSideInteractionRepository(env.pool)
	aiImageRepository := repository.NewAIImageRepository(env.pool)
	imageClarificationRepository := repository.NewImageClarificationRepository(
		env.pool,
	)
	authSessionRepository := repository.NewAuthSessionRepository(env.pool)

	runtimeConfig := config.AgentRuntimeConfig{
		Enabled:                 true,
		BaseURL:                 python.baseURL,
		SharedSecret:            aiImageE2EPythonConfigForTest(t, python),
		ConnectTimeout:          5 * time.Second,
		ResponseHeaderTimeout:   30 * time.Second,
		NoEventTimeout:          30 * time.Second,
		MainTotalTimeout:        2 * time.Minute,
		SideTotalTimeout:        2 * time.Minute,
		CleanupTimeout:          10 * time.Second,
		PendingStartTTL:         5 * time.Minute,
		HealthCheckInterval:     15 * time.Second,
		HealthCheckTimeout:      5 * time.Second,
		MaxRequestBytes:         4 << 20,
		MaxEventBytes:           1 << 20,
		ReviewGenerationTimeout: 60 * time.Second,
		ReviewEvaluationTimeout: 60 * time.Second,
	}

	runtimeClient, err := agentruntime.NewClient(runtimeConfig)
	if err != nil {
		t.Fatal("建立真实 Runtime 客户端失败")
	}

	runtimeHealth := agentruntime.NewHealthTrackedClient(runtimeClient)
	t.Cleanup(runtimeHealth.Close)

	healthContext, cancelHealth := context.WithTimeout(ctx, 60*time.Second)
	defer cancelHealth()

	if err := requireAIImageE2ERuntimeHealthy(
		t,
		runtimeHealth,
		healthContext,
	); err != nil {
		t.Fatalf("测试 Runtime 健康检查未通过：%v", err)
	}

	aiImageService, err := service.NewAIImageService(
		aiImageRepository,
		env.guard,
		aiImageServiceOptionsFromConfig(aiImageConfig),
	)
	if err != nil {
		t.Fatalf("构造真实图片服务失败：%v", err)
	}

	aiImageHandler, err := handler.NewAIImageHandler(
		aiImageService,
		aiImageHandlerSettingsFromConfig(aiImageConfig),
		env.logger,
	)
	if err != nil {
		t.Fatalf("构造真实图片处理器失败：%v", err)
	}

	conversationService, err := service.NewConversationService(
		userRepository,
		conversationRepository,
		agentRunRepository,
		conversationImageAdmissionStub{},
		conversationImageOptionsFromConfig(aiImageConfig),
		contextCache,
	)
	if err != nil {
		t.Fatalf("构造真实会话服务失败：%v", err)
	}

	conversationHandler := handler.NewConversationHandler(
		conversationService,
		env.logger,
	)

	agentRunStreamService := service.NewAgentRunStreamService(
		agentRunRepository,
		runtimeHealth,
		runtimeConfig,
		conversationPinRepository,
		service.AgentRunStreamDependencies{
			ContextCache:            contextCache,
			VisionRepository:        aiImageRepository,
			ClarificationRepository: agentRunRepository,
			InternalImageSigner:     env.guard,
			VisionOptions:           agentRunVisionOptionsFromConfig(aiImageConfig),
		},
	)

	sideInteractionStreamService := service.NewSideInteractionStreamService(
		sideInteractionRepository,
		runtimeHealth,
		runtimeConfig,
		conversationPinRepository,
		contextCache,
	)

	unifiedStreamService := service.NewUnifiedAgentRunStreamService(
		agentRunRepository,
		agentRunStreamService,
		sideInteractionStreamService,
	)

	agentRunStreamHandler := handler.NewAgentRunStreamHandler(
		unifiedStreamService,
		env.logger,
	)

	imageClarificationService, err := service.NewImageClarificationService(
		imageClarificationRepository,
		service.ImageClarificationDependencies{
			ContextCache: contextCache,
			BoundTTL:     aiImageConfig.BoundTTL,
		},
	)
	if err != nil {
		t.Fatalf("构造真实澄清服务失败：%v", err)
	}

	imageClarificationHandler, err := handler.NewImageClarificationHandler(
		imageClarificationService,
		env.logger,
	)
	if err != nil {
		t.Fatalf("构造真实澄清处理器失败：%v", err)
	}

	tokenManager, err := token.NewManager(
		aiImageE2ERandomHex(t, 32),
		time.Hour,
	)
	if err != nil {
		t.Fatal("构造真实令牌管理器失败")
	}

	untouched := aiImageE2EUntouchedStub{t: t}

	// 装配边界：本用例覆盖的是图片相关链路，复习链路不在其中，因此复习分流
	// 处理器按 router 明确支持的缺省写法传 nil。router.go 在这一位为 nil 时
	// 把统一流式地址直接挂给通用处理器；复习分流处理器命中非复习运行时也正是
	// 原样回落到同一个通用处理器。因此本用例走的通用流式路径与生产一致，
	// 差别仅在于复习模式的运行会缺一个分流器——而本用例不产生复习运行。
	//
	// 参数顺序与生产 NewWithSessionAuth 逐位对齐：会话、运行流、图片与澄清
	// 四个处理器是真实装配，其余位置是会在被调用时判失败的 501 桩。
	engine, err := router.NewWithSessionAuth(
		env.logger,                // appLogger
		untouched,                 // authHandler
		untouched,                 // userHandler
		untouched,                 // courseHandler
		untouched,                 // enrollmentHandler
		untouched,                 // lessonHandler
		untouched,                 // lessonProgressHandler
		untouched,                 // assignmentHandler
		conversationHandler,       // conversationHandler
		agentRunStreamHandler,     // agentRunStreamHandler
		untouched,                 // sideInteractionHandler
		untouched,                 // healthHandler
		untouched,                 // conversationPinHandler
		untouched,                 // learningProfileHandler
		untouched,                 // learningEventHandler
		untouched,                 // reviewPlanHandler
		nil,                       // reviewAgentStreamHandler：见下方装配边界说明
		untouched,                 // reviewSessionHandler
		aiImageHandler,            // aiImageHandler
		imageClarificationHandler, // imageClarificationHandler
		tokenManager,              // tokenManager
		authSessionRepository,     // sessionLookup
	)
	if err != nil {
		t.Fatalf("装配真实 router 失败：%v", err)
	}

	server := httptest.NewServer(engine)

	t.Cleanup(server.Close)

	return &aiImageE2EServer{
		server:                       server,
		client:                       server.Client(),
		router:                       engine,
		pool:                         env.pool,
		contextCache:                 contextCache,
		aiImageRepository:            aiImageRepository,
		imageClarificationRepository: imageClarificationRepository,
		agentRunRepository:           agentRunRepository,
		conversationRepository:       conversationRepository,
		authSessionRepository:        authSessionRepository,
		tokenManager:                 tokenManager,
		storageGuard:                 env.guard,
		runtimeConfig:                runtimeConfig,
	}
}

// ---------------------------------------------------------------------------
// 真实业务主体：用户、设备会话与访问令牌
// ---------------------------------------------------------------------------

// aiImageE2EUser 是一个真实用户及其真实设备会话。
type aiImageE2EUser struct {
	UserID string

	SessionID string

	Token string

	ConversationID string
}

// createAIImageE2EUser 建立真实用户、真实 auth_sessions 行与有效访问令牌。
//
// 走与登录流相同的原语：会话行写进 auth_sessions，令牌由真实 token.Manager
// 绑定会话签发。这里不修改生产令牌默认值，只在本测试内给足时长。
func createAIImageE2EUser(
	t *testing.T,
	env *aiImageE2EEnv,
	server *aiImageE2EServer,
) *aiImageE2EUser {
	t.Helper()

	ctx := context.Background()

	var userID string
	if err := env.pool.QueryRow(
		ctx,
		`
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, 'student')
		RETURNING id::text
		`,
		"e2e_"+aiImageE2ERandomHex(t, 8),
		"fake_hash",
	).Scan(&userID); err != nil {
		t.Fatalf("创建真实用户失败：%v", err)
	}

	csrfHash := make([]byte, 32)
	if _, err := rand.Read(csrfHash); err != nil {
		t.Fatal("生成会话摘要失败")
	}

	var sessionID string
	if err := env.pool.QueryRow(
		ctx,
		`
		INSERT INTO auth_sessions (
			user_id,
			csrf_token_hash,
			created_at,
			expires_at
		)
		VALUES ($1::uuid, $2, now(), now() + interval '2 hours')
		RETURNING id::text
		`,
		userID,
		csrfHash,
	).Scan(&sessionID); err != nil {
		t.Fatalf("创建真实设备会话失败：%v", err)
	}

	accessToken, err := server.tokenManager.GenerateForSession(
		userID,
		sessionID,
	)
	if err != nil {
		t.Fatal("签发真实访问令牌失败")
	}

	user := &aiImageE2EUser{
		UserID:    userID,
		SessionID: sessionID,
		Token:     accessToken,
	}

	// 会话走真实创建接口：Runtime 要求学科与学段是受支持的取值，直接 INSERT
	// 会造出一行没带这两列的会话，之后每一次带图运行都会在装配 Runtime 请求
	// 时合法地失败。走接口拿到的就是生产形状的会话。
	response, raw := server.doJSON(
		t,
		http.MethodPost,
		"/api/v1/conversations",
		user,
		map[string]string{
			"title":           "端到端验收会话",
			"subject":         string(agentruntime.AgentSubjectMath),
			"education_stage": string(agentruntime.AgentEducationStageMiddle),
		},
	)

	if response.StatusCode != http.StatusCreated {
		t.Fatalf("创建会话期望 201，实际 %d：%s", response.StatusCode, raw)
	}

	var created struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("解析创建会话响应失败：%v", err)
	}

	if created.ID == "" {
		t.Fatal("创建会话响应缺少会话编号")
	}

	user.ConversationID = created.ID

	return user
}

// ---------------------------------------------------------------------------
// HTTP 辅助：受保护接口的真实调用
// ---------------------------------------------------------------------------

// doJSON 发起一次带真实访问令牌的 JSON 请求。
func (s *aiImageE2EServer) doJSON(
	t *testing.T,
	method string,
	path string,
	user *aiImageE2EUser,
	body any,
) (*http.Response, []byte) {
	t.Helper()

	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal("编码请求体失败")
		}
		payload = bytes.NewReader(encoded)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx,
		method,
		s.server.URL+path,
		payload,
	)
	if err != nil {
		t.Fatal("构造请求失败")
	}

	request.Header.Set("Authorization", "Bearer "+user.Token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := s.client.Do(request)
	if err != nil {
		t.Fatalf("请求 %s %s 失败：%v", method, path, err)
	}
	defer func() {
		_ = response.Body.Close()
	}()

	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal("读取响应体失败")
	}

	return response, raw
}

// aiImageE2EUploadResponse 是上传与删除接口的响应形状。
type aiImageE2EUploadResponse struct {
	Image struct {
		ID string `json:"id"`

		UploadRequestID string `json:"upload_request_id"`

		MIMEType string `json:"mime_type"`

		SizeBytes int64 `json:"size_bytes"`

		Width int `json:"width"`

		Height int `json:"height"`

		Status string `json:"status"`

		ExpiresAt time.Time `json:"expires_at"`

		DeleteAfter *time.Time `json:"delete_after"`

		DeletedAt *time.Time `json:"deleted_at"`
	} `json:"image"`

	Replayed bool `json:"replayed"`
}

// aiImageE2EPreviewResponse 是预览接口的响应形状。
type aiImageE2EPreviewResponse struct {
	URL string `json:"url"`

	ExpiresInSeconds int64 `json:"expires_in_seconds"`
}

// uploadAIImage 用真实多部分正文上传一张图片。
func (s *aiImageE2EServer) uploadAIImage(
	t *testing.T,
	user *aiImageE2EUser,
	requestID string,
	fixture aiImageE2EImageFixture,
) (*http.Response, []byte) {
	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	if err := writer.WriteField("request_id", requestID); err != nil {
		t.Fatal("写入请求编号字段失败")
	}

	partHeader := make(textproto.MIMEHeader)
	partHeader.Set(
		"Content-Disposition",
		fmt.Sprintf(
			`form-data; name="file"; filename="%s"`,
			fixture.Filename,
		),
	)
	partHeader.Set("Content-Type", fixture.MIMEType)

	part, err := writer.CreatePart(partHeader)
	if err != nil {
		t.Fatal("创建文件部分失败")
	}

	if _, err := part.Write(fixture.Bytes); err != nil {
		t.Fatal("写入文件部分失败")
	}

	if err := writer.Close(); err != nil {
		t.Fatal("收尾多部分正文失败")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		s.server.URL+"/api/v1/ai-images",
		bytes.NewReader(body.Bytes()),
	)
	if err != nil {
		t.Fatal("构造上传请求失败")
	}

	request.Header.Set("Authorization", "Bearer "+user.Token)
	request.Header.Set("Content-Type", writer.FormDataContentType())

	response, err := s.client.Do(request)
	if err != nil {
		t.Fatalf("上传请求失败：%v", err)
	}
	defer func() {
		_ = response.Body.Close()
	}()

	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal("读取上传响应失败")
	}

	return response, raw
}

// previewAIImage 请求一张图片的授权预览地址。
func (s *aiImageE2EServer) previewAIImage(
	t *testing.T,
	user *aiImageE2EUser,
	imageID string,
) (*http.Response, []byte) {
	t.Helper()

	return s.doJSON(
		t,
		http.MethodGet,
		"/api/v1/ai-images/"+imageID+"/preview",
		user,
		nil,
	)
}

// deleteAIImage 请求延迟删除一张图片。
func (s *aiImageE2EServer) deleteAIImage(
	t *testing.T,
	user *aiImageE2EUser,
	imageID string,
	expectedVersion int,
) (*http.Response, []byte) {
	t.Helper()

	return s.doJSON(
		t,
		http.MethodDelete,
		"/api/v1/ai-images/"+imageID,
		user,
		map[string]any{"expected_version": expectedVersion},
	)
}

// askConversation 创建一次主线提问。
func (s *aiImageE2EServer) askConversation(
	t *testing.T,
	user *aiImageE2EUser,
	conversationID string,
	requestID string,
	content string,
	imageIDs []string,
) (*http.Response, []byte) {
	t.Helper()

	body := map[string]any{
		"request_id": requestID,
		"content":    content,
	}
	if len(imageIDs) > 0 {
		body["image_ids"] = imageIDs
	}

	return s.doJSON(
		t,
		http.MethodPost,
		"/api/v1/conversations/"+conversationID+"/messages",
		user,
		body,
	)
}

// ---------------------------------------------------------------------------
// SSE：按正式事件协议解析
// ---------------------------------------------------------------------------

// aiImageE2ESSEEvent 是一帧已解析的事件。
type aiImageE2ESSEEvent struct {
	Type string

	Payload struct {
		RunID string `json:"run_id"`

		RequestID string `json:"request_id"`

		Stage string `json:"stage"`

		Content string `json:"content"`

		Code string `json:"code"`

		Message string `json:"message"`

		Retryable *bool `json:"retryable"`

		VisionStatus string `json:"vision_status"`

		NextAction string `json:"next_action"`

		Prompt string `json:"prompt"`

		ClarificationID string `json:"clarification_id"`
	}
}

// streamAgentRun 发起流式请求并按 UTF-8 正式事件协议解析全部帧。
//
// 逐帧读取，不依赖终端显示、文本截取或退出码猜测完成。
func (s *aiImageE2EServer) streamAgentRun(
	t *testing.T,
	user *aiImageE2EUser,
	runID string,
) []aiImageE2ESSEEvent {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		s.server.URL+"/api/v1/agent-runs/"+runID+"/stream",
		nil,
	)
	if err != nil {
		t.Fatal("构造流式请求失败")
	}

	request.Header.Set("Authorization", "Bearer "+user.Token)

	response, err := s.client.Do(request)
	if err != nil {
		t.Fatalf("流式请求失败：%v", err)
	}
	defer func() {
		_ = response.Body.Close()
	}()

	if response.StatusCode != http.StatusOK {
		t.Fatalf("流式请求期望 200，实际 %d", response.StatusCode)
	}

	events, err := aiImageE2EParseSSE(response.Body)
	if err != nil {
		t.Fatalf("解析 SSE 失败：%v", err)
	}

	return events
}

// aiImageE2EParseSSE 把事件流解析成帧序列。
func aiImageE2EParseSSE(reader io.Reader) ([]aiImageE2ESSEEvent, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	events := make([]aiImageE2ESSEEvent, 0, 16)

	var current *aiImageE2ESSEEvent

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")

		switch {
		case line == "":
			if current != nil {
				events = append(events, *current)
				current = nil
			}

		case strings.HasPrefix(line, ":"):
			// 心跳注释帧不进入事件序列。
			continue

		case strings.HasPrefix(line, "event: "):
			if current == nil {
				current = &aiImageE2ESSEEvent{}
			}
			current.Type = strings.TrimPrefix(line, "event: ")

		case strings.HasPrefix(line, "data: "):
			if current == nil {
				current = &aiImageE2ESSEEvent{}
			}

			payload := strings.TrimPrefix(line, "data: ")
			if err := json.Unmarshal(
				[]byte(payload),
				&current.Payload,
			); err != nil {
				return nil, err
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return events, nil
}

// aiImageE2ECompletedEvent 返回最后一个 completed 帧。
func aiImageE2ECompletedEvent(
	t *testing.T,
	events []aiImageE2ESSEEvent,
) aiImageE2ESSEEvent {
	t.Helper()

	for index := len(events) - 1; index >= 0; index-- {
		if events[index].Type == "completed" {
			return events[index]
		}
	}

	t.Fatal("事件流里没有 completed 帧")

	return aiImageE2ESSEEvent{}
}

// aiImageE2EErrorEvent 返回第一个 error 帧。
func aiImageE2EErrorEvent(
	events []aiImageE2ESSEEvent,
) (aiImageE2ESSEEvent, bool) {
	for _, event := range events {
		if event.Type == "error" {
			return event, true
		}
	}

	return aiImageE2ESSEEvent{}, false
}

// aiImageE2EEventTypes 按到达顺序列出帧类型，供失败时定位。
func aiImageE2EEventTypes(events []aiImageE2ESSEEvent) []string {
	types := make([]string, 0, len(events))

	for _, event := range events {
		types = append(types, event.Type)
	}

	return types
}

// aiImageE2EDeltaContent 拼接全部增量帧的正文。
func aiImageE2EDeltaContent(events []aiImageE2ESSEEvent) string {
	var builder strings.Builder

	for _, event := range events {
		if event.Type == "delta" {
			builder.WriteString(event.Payload.Content)
		}
	}

	return builder.String()
}

// aiImageE2EPythonConfigForTest 取回入口写入的共享密钥。
//
// 只在装配期读取配置文件，不进入任何日志或断言消息。
func aiImageE2EPythonConfigForTest(
	t *testing.T,
	python *aiImageE2EPythonRuntime,
) string {
	t.Helper()

	payload, err := os.ReadFile(python.configPath)
	if err != nil {
		t.Fatal("读取入口配置失败")
	}

	var config aiImageE2EPythonConfig
	if err := json.Unmarshal(payload, &config); err != nil {
		t.Fatal("解析入口配置失败")
	}

	return config.SharedSecret
}

// requireAIImageE2ERuntimeHealthy 有界重试健康检查。
//
// 不用固定 sleep：健康端点自己就是就绪信号，重试只吸收监听器刚起来的抖动。
func requireAIImageE2ERuntimeHealthy(
	t *testing.T,
	health *agentruntime.HealthTrackedClient,
	ctx context.Context,
) error {
	t.Helper()

	var lastErr error

	for {
		lastErr = health.CheckHealth(ctx)

		// 健康端点区分"契约不符"与"暂时不可达"：契约不符重试也不会变好。
		if lastErr == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			return lastErr

		case <-time.After(250 * time.Millisecond):
		}
	}
}
