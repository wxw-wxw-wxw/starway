package repository

// 本文件用真实网络层故障注入验证：数据库已经处理 COMMIT，但客户端没有收到提交响应。
//
// 注入点：本测试自建 pgxpool 的 ConnConfig.DialFunc，只包装该连接池里的连接。
// 协议约定：PostgreSQL 普通消息都是 1 字节类型 + 4 字节大端长度（长度包含自身那 4 字节），
// 因此一切判断都基于按长度字段切出的完整帧，不对原始字节流做字符串包含判断。
//
// 服务端方向的交付规则：
//  1. 尚未发现客户端 COMMIT：直接透传，不改变交付时序；
//  2. 发现客户端 COMMIT 后：先放入内部缓冲区，按帧结构决定是否交给 pgx；
//  3. CommandComplete(COMMIT) 帧整帧丢弃，其后到达的字节一律丢弃并关闭连接；
//  4. 该帧之前已经解析出的普通帧可以先交付，保存的网络错误留到下一次 Read；
//  5. 任何路径都不返回 (0, nil)；
//  6. 底层连接在 CommandComplete(COMMIT) 之前结束，测试必须失败（末尾断言命中证据）。
//
// 只有预热后完成握手的指定连接会被武装：其它连接（含回查用的新连接）纯透传，
// 因此 StartupMessage 永远不会进入按帧解析的路径，故障也只可能触发一次。
// 测试专用连接显式使用明文 PostgreSQL 协议；先在只读前置检查里确认目标是本机
// starway_test，否则立即停止，绝不修改任何 SSL 配置或环境变量。

import (
	"bytes"           // 比较幂等指纹字节。
	"context"         // 建立夹具、预热与故障注入调用的上下文。
	"encoding/binary" // 按 PostgreSQL 长度字段解析协议帧。
	"errors"          // 判断稳定错误文本、错误链与网络错误类型。
	"io"              // 处理底层连接提前结束时的读取错误。
	"net"             // 包装测试专用连接并按连接编号注入故障。
	"net/url"         // 解析测试数据库地址并只在本地副本上设置明文连接。
	"os"              // 读取测试数据库地址，不修改任何环境变量。
	"strings"         // 规范化 SQL 文本与连接参数。
	"sync"            // 保护包装连接与注入器的观察状态。
	"sync/atomic"     // 让武装状态与跨连接计数无锁可读。
	"testing"         // 编写与运行 Go 自动化测试。
	"time"            // 限定预热、故障注入与读取的有界超时。

	"github.com/google/uuid"          // 为真实数据库测试生成互不冲突的请求编号和夹具后缀。
	"github.com/jackc/pgx/v5/pgconn"  // 区分服务端错误与传输层错误。
	"github.com/jackc/pgx/v5/pgxpool" // 创建只包裹一条连接的测试连接池。
)

const (
	// 故障注入的有界超时：预热、事务调用与最终复核都必须在此时间内完成。
	submissionCommitLostTimeout = 30 * time.Second

	// PostgreSQL 协议里与本故障相关的消息类型与命令标签。
	postgresMessageQuery           = 'Q'
	postgresMessageParse           = 'P'
	postgresMessageCommandComplete = 'C'

	postgresCommandTagCommit = "COMMIT"

	// 故障注入要求测试数据库恰好是它，且必须是本机地址。
	submissionCommitLostDatabase = "starway_test"
)

var (
	// errPostgresFrameIncomplete 表示缓冲区里的字节还不够一个完整帧（TCP 拆包）。
	errPostgresFrameIncomplete = errors.New("协议帧尚未收全")

	// errPostgresFrameMalformed 表示长度字段非法，不能继续按协议解析。
	errPostgresFrameMalformed = errors.New("协议帧长度字段非法")
)

// postgresFrame 表示一个已经按长度字段切出的完整 PostgreSQL 协议帧。
type postgresFrame struct {
	messageType byte

	raw []byte

	payload []byte
}

// splitPostgresFrame 从缓冲区头部切出一个完整帧，并返回它占用的字节数。
//
// 数据不足时返回 errPostgresFrameIncomplete：调用方必须继续累积，不能按半个帧判断；
// 多帧粘连时由调用方循环调用本函数逐帧处理。
func splitPostgresFrame(
	buffer []byte,
) (postgresFrame, int, error) {

	if len(buffer) < 5 {
		return postgresFrame{}, 0, errPostgresFrameIncomplete
	}

	length := int(
		binary.BigEndian.Uint32(buffer[1:5]),
	)
	if length < 4 {
		return postgresFrame{}, 0, errPostgresFrameMalformed
	}
	if len(buffer) < 1+length {
		return postgresFrame{}, 0, errPostgresFrameIncomplete
	}

	total := 1 + length
	raw := make([]byte, total)
	copy(raw, buffer[:total])

	payload := make([]byte, length-4)
	copy(payload, buffer[5:total])

	return postgresFrame{
		messageType: buffer[0],
		raw:         raw,
		payload:     payload,
	}, total, nil
}

// firstCString 取出 PostgreSQL 载荷里第一个以 0 结尾的字符串。
func firstCString(payload []byte) string {

	end := len(payload)
	if index := indexOfZero(payload); index >= 0 {
		end = index
	}

	return string(payload[:end])
}

// cutCString 跳过载荷里的第一个 C 字符串，返回它之后的剩余字节。
func cutCString(payload []byte) ([]byte, bool) {

	index := indexOfZero(payload)
	if index < 0 || index+1 > len(payload) {
		return nil, false
	}

	return payload[index+1:], true
}

func indexOfZero(payload []byte) int {

	for index, value := range payload {
		if value == 0 {
			return index
		}
	}

	return -1
}

// commitFrameSQL 从 Q 或 P 帧里取出将被执行的 SQL 文本；其它帧返回 false。
//
// Q 载荷就是一条 SQL；P 载荷是「语句名 + SQL + 参数类型数量」，
// 因此必须先跳过第一个 C 字符串再取第二个。
func commitFrameSQL(frame postgresFrame) (string, bool) {

	switch frame.messageType {
	case postgresMessageQuery:
		return firstCString(frame.payload), true

	case postgresMessageParse:
		rest, ok := cutCString(frame.payload)
		if !ok {
			return "", false
		}

		return firstCString(rest), true
	}

	return "", false
}

// normalizeCommitSQL 规范化 SQL 文本，用于判断是否恰好是一条 commit。
// 只处理 SQL 文本本身，不接触任何参数。
func normalizeCommitSQL(sql string) string {

	trimmed := strings.TrimSpace(sql)
	trimmed = strings.TrimSuffix(trimmed, ";")

	return strings.ToLower(strings.TrimSpace(trimmed))
}

// isCommitCommandComplete 判断一个帧是否恰好是 CommandComplete(COMMIT)。
func isCommitCommandComplete(frame postgresFrame) bool {

	return frame.messageType == postgresMessageCommandComplete &&
		firstCString(frame.payload) == postgresCommandTagCommit
}

// isKnownPostgresMessageType 判断字节是否可能是明文 PostgreSQL 后端消息类型。
//
// 启用 TLS 时包装器看到的会是加密记录（例如 0x16/0x17 开头），
// 这个判断因此也是「确实看到明文协议」的直接证据。
func isKnownPostgresMessageType(messageType byte) bool {

	switch messageType {
	case 'R', 'K', 'S', 'Z', 'T', 'D', 'C', 'E', 'N',
		'1', '2', '3', 'A', 'I', 'n', 't', 's', 'V',
		'W', 'G', 'H', 'd', 'c', 'v':
		return true
	}

	return false
}

// commitLostObservation 汇总一次故障注入的观察结果，供末尾断言使用。
type commitLostObservation struct {
	connCount int

	armCalls int

	armedConnID uint64

	prewarmConnID uint64

	clientCommitFrameType byte

	clientCommitSeen bool

	commandCompleteCommitSeen bool

	droppedCommitResponseFrames int

	connClosedAfterFault bool

	faultFiredCount int

	plaintextServerFrameSeen bool

	firstServerMessageType byte

	unknownServerMessageTypeSeen bool

	underlyingEndBeforeCommit int64
}

// commitLostInjector 是测试专用的故障注入控制器。
//
// 它给每条经过 DialFunc 建立的连接分配唯一编号并包装，但只武装被显式指定的那条
// 已经完成握手的连接；未武装的连接完全透传。
type commitLostInjector struct {
	mutex sync.Mutex

	nextConnID uint64

	conns []*commitLostConn

	armedConnID uint64

	prewarmConnID uint64

	armCalls int

	// 独立加锁：命中故障时连接锁已被持有，回调不能再去抢连接清单的锁。
	callbackMutex sync.Mutex

	faultCallback func()

	underlyingEndBeforeCommit atomic.Int64
}

// commitLostConn 是测试专用的连接包装器。
//
// 客户端方向的字节始终完整转发（COMMIT 必须真正到达 PostgreSQL），只在副本里
// 按帧累积；服务端方向的字节在被武装且已经发现客户端 COMMIT 之后改为缓冲交付。
type commitLostConn struct {
	net.Conn

	injector *commitLostInjector

	id uint64

	// 武装状态会被 Read/Write 与测试协程分别访问，用原子量避免竞态。
	armed atomic.Bool

	mutex sync.Mutex

	clientBuffer []byte

	serverBuffer []byte

	clientCommitSeen bool

	clientCommitFrameType byte

	commandCompleteCommitSeen bool

	droppedCommitResponseFrames int

	connClosedAfterFault bool

	faultFired bool

	faultFiredCount int

	plaintextServerFrameSeen bool

	firstServerMessageType byte

	unknownServerMessageTypeSeen bool

	underlyingEnded bool

	underlyingEndedErr error

	pendingBytes []byte

	pendingErr error

	scratch []byte
}

func newCommitLostInjector() *commitLostInjector {

	return &commitLostInjector{}
}

// dial 是测试专用连接池的拨号函数：只在这里包装新连接。
func (injector *commitLostInjector) dial(
	ctx context.Context,
	network string,
	address string,
) (net.Conn, error) {

	dialer := &net.Dialer{Timeout: submissionCommitLostTimeout}

	rawConn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}

	return injector.wrap(rawConn), nil
}

func (injector *commitLostInjector) wrap(
	rawConn net.Conn,
) *commitLostConn {

	injector.mutex.Lock()
	defer injector.mutex.Unlock()

	injector.nextConnID++
	wrapped := &commitLostConn{
		Conn:     rawConn,
		injector: injector,
		id:       injector.nextConnID,
		scratch:  make([]byte, 4096),
	}
	injector.conns = append(injector.conns, wrapped)

	return wrapped
}

// setPrewarmConnID 记录预热后确认过的空闲连接编号。
func (injector *commitLostInjector) setPrewarmConnID(connID uint64) {

	injector.mutex.Lock()
	defer injector.mutex.Unlock()

	injector.prewarmConnID = connID
}

// setFaultCallback 注册命中故障时的回调（分支 B 用它取消本次调用上下文）。
func (injector *commitLostInjector) setFaultCallback(callback func()) {

	injector.callbackMutex.Lock()
	defer injector.callbackMutex.Unlock()

	injector.faultCallback = callback
}

// arm 只武装指定编号的、已经完成握手的连接；重复武装直接失败。
func (injector *commitLostInjector) arm(
	t *testing.T,
	connID uint64,
) {

	t.Helper()

	injector.mutex.Lock()
	defer injector.mutex.Unlock()

	injector.armCalls++
	if injector.armCalls != 1 {
		t.Fatal("故障注入只能武装一条连接，不允许重复武装")
	}

	for _, conn := range injector.conns {
		if conn.id == connID {
			conn.armed.Store(true)
			injector.armedConnID = connID

			return
		}
	}

	t.Fatal("要武装的连接不是本测试创建的连接")
}

func (injector *commitLostInjector) snapshot() commitLostObservation {

	injector.mutex.Lock()
	defer injector.mutex.Unlock()

	observation := commitLostObservation{
		connCount:                 len(injector.conns),
		armCalls:                  injector.armCalls,
		armedConnID:               injector.armedConnID,
		prewarmConnID:             injector.prewarmConnID,
		underlyingEndBeforeCommit: injector.underlyingEndBeforeCommit.Load(),
	}

	for _, conn := range injector.conns {
		if conn.id != injector.armedConnID {
			continue
		}

		conn.mutex.Lock()

		observation.clientCommitSeen = conn.clientCommitSeen
		observation.clientCommitFrameType = conn.clientCommitFrameType
		observation.commandCompleteCommitSeen = conn.commandCompleteCommitSeen
		observation.droppedCommitResponseFrames = conn.droppedCommitResponseFrames
		observation.connClosedAfterFault = conn.connClosedAfterFault
		observation.faultFiredCount = conn.faultFiredCount
		observation.plaintextServerFrameSeen = conn.plaintextServerFrameSeen
		observation.firstServerMessageType = conn.firstServerMessageType
		observation.unknownServerMessageTypeSeen = conn.unknownServerMessageTypeSeen

		conn.mutex.Unlock()
	}

	return observation
}

// faultCallbackOf 读取回调时只拿专用的回调锁：命中路径上连接锁已被持有，
// 不能再去抢连接清单的锁，否则与观察快照形成反向加锁。
func (injector *commitLostInjector) faultCallbackOf() func() {

	injector.callbackMutex.Lock()
	defer injector.callbackMutex.Unlock()

	return injector.faultCallback
}

// closeAll 关闭本测试创建过的所有包装连接（含已命中的那条）。
func (injector *commitLostInjector) closeAll() {

	injector.mutex.Lock()
	conns := make([]*commitLostConn, len(injector.conns))
	copy(conns, injector.conns)
	injector.mutex.Unlock()

	for _, conn := range conns {
		_ = conn.Close()
	}
}

// Read 实现 net.Conn：未武装的连接纯透传，武装的连接在客户端 COMMIT 之后缓冲交付。
func (conn *commitLostConn) Read(target []byte) (int, error) {

	conn.mutex.Lock()
	defer conn.mutex.Unlock()

	if !conn.armed.Load() {
		return conn.Conn.Read(target)
	}

	return conn.readArmedLocked(target)
}

func (conn *commitLostConn) readArmedLocked(
	target []byte,
) (int, error) {

	for {
		// 1. 已经解析出的普通帧优先交付；保存的网络错误留到这些数据交付之后。
		if len(conn.pendingBytes) > 0 {
			count := copy(target, conn.pendingBytes)
			conn.pendingBytes = conn.pendingBytes[count:]

			return count, nil
		}
		if conn.faultFired {
			return 0, conn.pendingErr
		}
		if conn.underlyingEnded {
			return 0, conn.underlyingEndedErr
		}

		count, err := conn.Conn.Read(conn.scratch)
		if count > 0 {
			conn.serverBuffer = append(conn.serverBuffer, conn.scratch[:count]...)

			if parseErr := conn.parseServerFramesLocked(); parseErr != nil {
				return 0, parseErr
			}

			// 交付顺序由循环头部统一决定，这里不直接返回。
			continue
		}

		if err != nil {
			// 底层连接提前结束：如实返回错误；若始终没有读到 CommandComplete(COMMIT)，
			// 末尾的命中断言会让测试失败，不会把这次调用算作成功注入。
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}

			conn.underlyingEnded = true
			conn.underlyingEndedErr = err
			conn.noteUnderlyingEndLocked()

			return 0, err
		}

		// count == 0 且 err == nil 时绝不返回 (0, nil)：继续读取，由有界超时兜底。
	}
}

// Write 实现 net.Conn：客户端字节始终完整转发给 PostgreSQL，只在副本里按帧识别 COMMIT。
func (conn *commitLostConn) Write(payload []byte) (int, error) {

	count, err := conn.Conn.Write(payload)

	conn.mutex.Lock()
	defer conn.mutex.Unlock()

	if conn.armed.Load() && count > 0 {
		conn.clientBuffer = append(conn.clientBuffer, payload[:count]...)
		conn.parseClientFramesLocked()
	}

	return count, err
}

// Close 实现 net.Conn：关闭底层连接，重复关闭返回的错误由调用方忽略。
func (conn *commitLostConn) Close() error {

	conn.mutex.Lock()
	defer conn.mutex.Unlock()

	return conn.Conn.Close()
}

// parseClientFramesLocked 按帧累积客户端字节，识别 Q 或 P 里 SQL 恰好为 commit 的帧。
func (conn *commitLostConn) parseClientFramesLocked() {

	for {
		frame, consumed, err := splitPostgresFrame(conn.clientBuffer)
		if err != nil {
			// 不完整或损坏：等待后续字节，不猜测、不提前判定。
			return
		}

		conn.clientBuffer = conn.clientBuffer[consumed:]

		sql, ok := commitFrameSQL(frame)
		if !ok {
			continue
		}
		if normalizeCommitSQL(sql) != "commit" {
			continue
		}

		conn.clientCommitSeen = true
		conn.clientCommitFrameType = frame.messageType
	}
}

// parseServerFramesLocked 按帧累积服务端字节，只有完整帧才会被考虑交付给 pgx。
func (conn *commitLostConn) parseServerFramesLocked() error {

	for {
		frame, consumed, err := splitPostgresFrame(conn.serverBuffer)
		if errors.Is(err, errPostgresFrameIncomplete) {
			return nil
		}
		if err != nil {
			return err
		}

		conn.serverBuffer = conn.serverBuffer[consumed:]

		if !conn.plaintextServerFrameSeen {
			conn.plaintextServerFrameSeen = true
			conn.firstServerMessageType = frame.messageType
		}
		if !isKnownPostgresMessageType(frame.messageType) {
			conn.unknownServerMessageTypeSeen = true

			return errors.New(
				"服务端返回了无法识别的协议帧，连接可能不是明文 PostgreSQL，停止故障注入",
			)
		}

		// 命中之后到达的字节（例如 ReadyForQuery）全部丢弃，不再交付。
		if conn.faultFired {
			continue
		}

		if isCommitCommandComplete(frame) {
			conn.commandCompleteCommitSeen = true
			conn.fireFaultLocked()

			continue
		}

		conn.pendingBytes = append(conn.pendingBytes, frame.raw...)
	}
}

// fireFaultLocked 在确认 CommandComplete(COMMIT) 之后命中故障。
//
// 该帧本身不写入待交付缓冲区，本缓冲区里它之后的字节也一并丢弃，随后关闭连接，
// 使 pgx 的 tx.Commit 得到真实网络错误；保存的错误留到下一次 Read 返回。
func (conn *commitLostConn) fireFaultLocked() {

	conn.faultFired = true
	conn.faultFiredCount++
	conn.droppedCommitResponseFrames++

	closeErr := conn.Conn.Close()
	conn.connClosedAfterFault = true

	if closeErr != nil {
		conn.pendingErr = closeErr
	} else {
		conn.pendingErr = net.ErrClosed
	}

	callback := conn.injector.faultCallbackOf()
	if callback != nil {
		callback()
	}
}

func (conn *commitLostConn) noteUnderlyingEndLocked() {

	if conn.commandCompleteCommitSeen {
		return
	}

	conn.injector.underlyingEndBeforeCommit.Add(1)
}

// requirePlaintextLocalTestDatabase 做故障注入前的只读前置检查，并返回
// 只用于本测试连接池的明文地址。
//
// 断言：协议是 postgres、数据库恰好是 starway_test、主机是本机。只有全部成立才在
// 本地副本上把 sslmode 设为 disable：不修改环境变量，也不影响其它连接池。
// 任何一项不成立都立即停止；本机拒绝明文连接时同样失败并如实报告。
func requirePlaintextLocalTestDatabase(
	t *testing.T,
) string {

	t.Helper()

	rawURL := os.Getenv("TEST_DATABASE_URL")
	if rawURL == "" {
		t.Fatal("TEST_DATABASE_URL is not set")
	}

	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal("TEST_DATABASE_URL 不是合法 URL，停止故障注入（内容不打印）")
	}

	switch strings.ToLower(parsed.Scheme) {
	case "postgres", "postgresql":
	default:
		t.Fatal("测试数据库必须使用 postgres 协议，停止故障注入")
	}

	databaseName := strings.TrimPrefix(parsed.Path, "/")
	if databaseName == "" {
		databaseName = parsed.Query().Get("dbname")
	}
	if databaseName != submissionCommitLostDatabase {
		t.Fatal("测试数据库必须是 starway_test，停止故障注入")
	}

	switch parsed.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		t.Fatal("测试数据库必须是本机地址，停止故障注入")
	}

	query := parsed.Query()
	query.Set("sslmode", "disable")
	parsed.RawQuery = query.Encode()

	return parsed.String()
}

// newCommitLostPool 建立只包裹一条连接的测试专用连接池。
//
// MaxConns=1 保证同一次事务的读取与提交都走同一条连接；MinConns=0 保证连接按需建立，
// 新连接未经武装就只是透传。
func newCommitLostPool(
	t *testing.T,
	databaseURL string,
) (*pgxpool.Pool, *commitLostInjector) {

	t.Helper()

	injector := newCommitLostInjector()

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("测试专用连接池配置解析失败，停止故障注入（内容不打印）")
	}

	config.MaxConns = 1
	config.MinConns = 0
	config.ConnConfig.DialFunc = injector.dial

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal("建立测试专用连接池失败：" + describeConnectFailure(err))
	}

	t.Cleanup(func() {
		pool.Close()
		injector.closeAll()
	})

	return pool, injector
}

// prewarmCommitLostPool 先让连接完成认证与初始化，再确认池内就是这条空闲连接。
//
// 这样武装的连接一定已经完成握手，包装器不会看到没有类型头的 StartupMessage；
// 同时确认目标库与明文协议，避免包装器只看到密文。
func prewarmCommitLostPool(
	t *testing.T,
	pool *pgxpool.Pool,
	injector *commitLostInjector,
) uint64 {

	t.Helper()

	ctx, cancel := context.WithTimeout(
		context.Background(),
		submissionCommitLostTimeout,
	)
	defer cancel()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("预热测试连接失败：" + describeConnectFailure(err))
	}

	wrapped, ok := conn.Conn().PgConn().Conn().(*commitLostConn)
	if !ok {
		conn.Release()

		t.Fatal("测试连接没有被故障注入包装器包裹，无法按连接武装")
	}

	var databaseName string
	var sslEnabled bool

	err = conn.QueryRow(
		ctx,
		`
		SELECT
			current_database(),
			COALESCE(
				(SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()),
				false
			)
		`,
	).Scan(
		&databaseName,
		&sslEnabled,
	)
	if err != nil {
		conn.Release()

		t.Fatal("预热连接自检失败：" + describeConnectFailure(err))
	}
	if databaseName != submissionCommitLostDatabase {
		conn.Release()

		t.Fatal("测试连接不是 starway_test，停止故障注入")
	}
	if sslEnabled {
		conn.Release()

		t.Fatal("测试连接启用了 TLS，包装器只能看到密文，停止故障注入")
	}

	prewarmConnID := wrapped.id
	conn.Release()

	// 再取一次：池里必须还是同一条已经完成握手的空闲连接。
	confirm, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("确认空闲连接失败：" + describeConnectFailure(err))
	}

	confirmed, ok := confirm.Conn().PgConn().Conn().(*commitLostConn)
	if !ok {
		confirm.Release()

		t.Fatal("确认空闲连接时连接没有被包装器包裹")
	}

	confirmConnID := confirmed.id
	confirm.Release()

	if confirmConnID != prewarmConnID {
		t.Fatal("池中的空闲连接不是预热的那条，无法保证只注入一条连接")
	}

	injector.setPrewarmConnID(prewarmConnID)

	return prewarmConnID
}

// describeConnectFailure 把连接失败归类成不含连接串的说明。
//
// 服务端拒绝（例如要求 TLS）时错误码来自数据库，可以如实报告；
// 其它情况只报告失败的类别，避免把连接信息带进测试输出。
func describeConnectFailure(err error) string {

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "数据库拒绝连接，错误码 " + pgErr.Code + "（服务端消息已省略）"
	}

	if errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrDeadlineExceeded) {

		return "连接超时"
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "连接超时"
	}

	return "网络层连接失败（错误文本已省略，避免带出连接信息）"
}

// requireCommitFaultHit 断言故障注入确实命中了 COMMIT 响应阶段。
//
// 注入没有真正命中时测试必须失败，不能静默走正常提交。
func requireCommitFaultHit(
	t *testing.T,
	injector *commitLostInjector,
	armedConnID uint64,
) {

	t.Helper()

	observation := injector.snapshot()

	if observation.armCalls != 1 || observation.armedConnID != armedConnID {
		t.Fatal("故障注入必须只武装预热后的指定连接")
	}
	if observation.prewarmConnID != armedConnID {
		t.Fatal("武装的连接不是预热后确认过的那条空闲连接")
	}
	if !observation.clientCommitSeen ||
		(observation.clientCommitFrameType != postgresMessageQuery &&
			observation.clientCommitFrameType != postgresMessageParse) {

		t.Fatal("没有观察到客户端完整发送 SQL 恰好为 commit 的 Q 或 P 帧")
	}
	if !observation.commandCompleteCommitSeen {
		t.Fatal("服务端没有返回完整的 CommandComplete(COMMIT)")
	}
	if observation.droppedCommitResponseFrames != 1 {
		t.Fatal("CommandComplete(COMMIT) 帧必须且只能整帧丢弃，不能交给 pgx")
	}
	if !observation.connClosedAfterFault {
		t.Fatal("命中故障后必须关闭被注入的连接")
	}
	if observation.faultFiredCount != 1 {
		t.Fatal("故障必须只触发一次")
	}
	if observation.underlyingEndBeforeCommit != 0 {
		t.Fatal("底层连接在 CommandComplete(COMMIT) 之前就结束，故障没有真正注入")
	}
	if !observation.plaintextServerFrameSeen ||
		observation.unknownServerMessageTypeSeen {

		t.Fatal("没有在明文 PostgreSQL 协议帧上完成观测")
	}
}

// requireCommitLostRowCounts 校验指定作业下只有一条提交与一次提交尝试。
func requireCommitLostRowCounts(
	t *testing.T,
	pool *pgxpool.Pool,
	assignmentID string,
	wantSubmissions int,
	wantAttempts int,
) {

	t.Helper()

	var submissions int
	var attempts int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			(
				SELECT COUNT(*)
				FROM assignment_submissions
				WHERE assignment_id = $1
			),
			(
				SELECT COUNT(*)
				FROM assignment_submission_attempts AS attempt
				INNER JOIN assignment_submissions AS submission
					ON submission.id = attempt.submission_id
				WHERE submission.assignment_id = $1
			)
		`,
		assignmentID,
	).Scan(
		&submissions,
		&attempts,
	)
	if err != nil {
		t.Fatal(err)
	}

	if submissions != wantSubmissions || attempts != wantAttempts {
		t.Fatalf(
			"提交记录数量不正确：submission=%d attempt=%d",
			submissions,
			attempts,
		)
	}
}

// TestSubmissionRepository_CreateAttemptIdempotent_CommitResponseLost 用真实网络故障
// 覆盖两种提交响应丢失分支：回查成功返回已落库结果，回查不可用返回提交结果不确定。
// newCommitLostRequestIdentity 为一次子测试生成互不冲突的请求编号与夹具短后缀。
//
// request_id 是全局主键，固定编号会让重复运行之间互相污染；users.username 上有
// UNIQUE 与 char_length(username) BETWEEN 3 AND 32 约束，因此夹具名必须保证
// 「前缀_短后缀_角色」拼起来仍不超过 32 个字符。
func newCommitLostRequestIdentity() (requestID string, suffix string) {

	requestID = uuid.NewString()

	return requestID, strings.ReplaceAll(requestID, "-", "")[:6]
}

func TestSubmissionRepository_CreateAttemptIdempotent_CommitResponseLost(
	t *testing.T,
) {

	// 前置：只注入本机 starway_test 的明文连接，否则立即停止。
	plainDatabaseURL := requirePlaintextLocalTestDatabase(t)

	// 1. 注入本身的效果：提交响应被拦截后，事务提交必须得到真实网络错误。
	t.Run("注入命中后事务提交返回真实网络错误", func(t *testing.T) {

		pool, injector := newCommitLostPool(t, plainDatabaseURL)
		armedConnID := prewarmCommitLostPool(t, pool, injector)
		injector.arm(t, armedConnID)

		ctx, cancel := context.WithTimeout(
			context.Background(),
			submissionCommitLostTimeout,
		)
		defer cancel()

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal("开启测试事务失败")
		}
		defer func() {
			_ = tx.Rollback(ctx)
		}()

		if _, err := tx.Exec(ctx, "SELECT 1"); err != nil {
			t.Fatal("事务内读取失败")
		}

		commitErr := tx.Commit(ctx)
		if commitErr == nil {
			t.Fatal("提交响应被拦截后 tx.Commit 必须返回错误")
		}

		var pgErr *pgconn.PgError
		if errors.As(commitErr, &pgErr) {
			t.Fatal("此处必须是传输层错误，不能是数据库返回的错误")
		}
		if !errors.Is(commitErr, net.ErrClosed) &&
			!errors.Is(commitErr, io.ErrUnexpectedEOF) {

			t.Fatalf(
				"tx.Commit 的错误必须是关闭连接产生的网络错误，实际分类：%s",
				describeCommitError(commitErr),
			)
		}

		requireCommitFaultHit(t, injector, armedConnID)
	})

	// 2. 分支 A：提交已经生效、响应丢失，回查成功。
	t.Run("提交响应丢失但回查成功返回已落库结果", func(t *testing.T) {

		// 每个子测试各自生成请求编号与夹具短后缀，重复运行之间互不干扰。
		requestID, suffix := newCommitLostRequestIdentity()

		verifyPool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(
			t,
			verifyPool,
			"sub_lost_replay_"+suffix,
		)

		pool, injector := newCommitLostPool(t, plainDatabaseURL)
		armedConnID := prewarmCommitLostPool(t, pool, injector)
		injector.arm(t, armedConnID)

		ctx, cancel := context.WithTimeout(
			context.Background(),
			submissionCommitLostTimeout,
		)
		defer cancel()

		fingerprint := submissionIdempotencyFingerprint(0x31)
		content := "提交响应丢失后回查成功-" + suffix

		repository := NewSubmissionRepository(pool)

		result, err := repository.CreateAttemptIdempotent(
			ctx,
			submissionIdempotencyInput(
				fixture,
				requestID,
				fingerprint,
				0,
				content,
				nil,
			),
		)
		if err != nil {
			t.Fatalf(
				"提交响应丢失但回查成功后不得返回错误，实际分类：%s",
				describeRepositoryError(err),
			)
		}
		if result == nil || !result.Replayed {
			t.Fatal("回查成功的分支必须返回已经存在的提交结果")
		}
		if !bytes.Equal(
			result.Request.RequestFingerprint,
			fingerprint,
		) {
			t.Fatal("回查返回的请求指纹与本次调用不一致")
		}

		// 注入命中的全部证据：只武装预热连接、只触发一次、成功帧没有交给 pgx。
		requireCommitFaultHit(t, injector, armedConnID)

		observation := injector.snapshot()
		if observation.connCount < 2 {
			t.Fatal("回查必须使用注入之外的新连接")
		}

		// 只有一条逻辑提交：一条提交、一次尝试、一条幂等记录。
		requireCommitLostRowCounts(t, verifyPool, fixture.assignmentID, 1, 1)
		requireSubmissionRequestCount(
			t,
			verifyPool,
			fixture.assignmentID,
			1,
		)
		requireSubmissionRequestRow(
			t,
			verifyPool,
			requestID,
			fingerprint,
			result.Attempt.ID,
		)
		requireSubmissionRequestAttempt(
			t,
			verifyPool,
			requestID,
			result.Attempt.ID,
		)

		// 相同编号、相同指纹：仍返回同一次提交尝试，也不新增记录。
		replayed, err := NewSubmissionRepository(verifyPool).
			CreateAttemptIdempotent(
				context.Background(),
				submissionIdempotencyInput(
					fixture,
					requestID,
					fingerprint,
					0,
					content,
					nil,
				),
			)
		if err != nil {
			t.Fatal("同编号同指纹重放不应返回错误")
		}
		if replayed.Attempt.ID != result.Attempt.ID {
			t.Fatal("同编号同指纹必须返回同一次提交尝试")
		}
		if !replayed.Replayed {
			t.Fatal("重放必须标记为重放")
		}

		// 相同编号、不同指纹：在仓储层断言请求冲突（HTTP 409 映射由处理器测试负责）。
		conflictFingerprint := submissionIdempotencyFingerprint(0x32)

		_, err = NewSubmissionRepository(verifyPool).
			CreateAttemptIdempotent(
				context.Background(),
				submissionIdempotencyInput(
					fixture,
					requestID,
					conflictFingerprint,
					0,
					"同编号异指纹-"+suffix,
					nil,
				),
			)
		if !errors.Is(err, ErrSubmissionRequestConflict) {
			t.Fatal("同编号异指纹必须在仓储层返回请求冲突")
		}

		requireCommitLostRowCounts(t, verifyPool, fixture.assignmentID, 1, 1)
		requireSubmissionRequestCount(
			t,
			verifyPool,
			fixture.assignmentID,
			1,
		)
	})

	// 3. 分支 B：提交已经生效、响应丢失，回查也不可用。
	t.Run("提交响应丢失且回查不可用返回提交结果不确定", func(t *testing.T) {

		// 分支 B 使用与分支 A 不同的随机编号与夹具后缀，两次子测试互不干扰。
		requestID, suffix := newCommitLostRequestIdentity()

		verifyPool := setupTestDB(t)
		fixture := setupSubmissionRepositoryFixture(
			t,
			verifyPool,
			"sub_lost_unavail_"+suffix,
		)

		pool, injector := newCommitLostPool(t, plainDatabaseURL)
		armedConnID := prewarmCommitLostPool(t, pool, injector)
		injector.arm(t, armedConnID)

		ctx, cancel := context.WithTimeout(
			context.Background(),
			submissionCommitLostTimeout,
		)
		defer cancel()

		// 命中故障时取消本次调用上下文：让仓储的回查确定性不可用。
		injector.setFaultCallback(cancel)

		fingerprint := submissionIdempotencyFingerprint(0x41)
		content := "提交响应丢失且回查不可用-" + suffix

		repository := NewSubmissionRepository(pool)

		result, err := repository.CreateAttemptIdempotent(
			ctx,
			submissionIdempotencyInput(
				fixture,
				requestID,
				fingerprint,
				0,
				content,
				nil,
			),
		)
		if result != nil {
			t.Fatal("提交结果不确定时不得返回业务结果")
		}
		if !errors.Is(err, ErrSubmissionCommitUncertain) {
			t.Fatal("回查不可用必须返回提交结果不确定")
		}
		if err.Error() != ErrSubmissionCommitUncertain.Error() {
			t.Fatal("对外错误文本必须是稳定文本，不能带底层网络错误或连接信息")
		}
		requireCommitUncertainKeepsCause(t, err)

		requireCommitFaultHit(t, injector, armedConnID)

		// 独立、未注入故障的连接池：提交确实已经落库，且最多只有一个结果。
		requireCommitLostRowCounts(t, verifyPool, fixture.assignmentID, 1, 1)
		requireSubmissionRequestCount(
			t,
			verifyPool,
			fixture.assignmentID,
			1,
		)
		requireSubmissionRequestFingerprint(
			t,
			verifyPool,
			requestID,
			fingerprint,
		)
		requireSubmissionRequestAttempt(
			t,
			verifyPool,
			requestID,
			"",
		)
	})
}

// requireSubmissionRequestFingerprint 校验幂等记录保存的请求指纹与本次调用一致。
func requireSubmissionRequestFingerprint(
	t *testing.T,
	pool *pgxpool.Pool,
	requestID string,
	wantFingerprint []byte,
) {

	t.Helper()

	var fingerprint []byte

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT request_fingerprint
		FROM assignment_submission_requests
		WHERE request_id = $1
		`,
		requestID,
	).Scan(&fingerprint)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(fingerprint, wantFingerprint) {
		t.Fatal("幂等记录保存的请求指纹与预期不一致")
	}
}

// requireSubmissionRequestAttempt 校验幂等记录关联的提交尝试确实存在于本作业下。
func requireSubmissionRequestAttempt(
	t *testing.T,
	pool *pgxpool.Pool,
	requestID string,
	wantAttemptID string,
) {

	t.Helper()

	var attemptID string
	var matches int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			request.attempt_id::text,
			(
				SELECT COUNT(*)
				FROM assignment_submission_attempts AS attempt
				WHERE attempt.id = request.attempt_id
			)
		FROM assignment_submission_requests AS request
		WHERE request.request_id = $1
		`,
		requestID,
	).Scan(
		&attemptID,
		&matches,
	)
	if err != nil {
		t.Fatal(err)
	}

	if matches != 1 {
		t.Fatal("幂等记录关联的提交尝试必须存在且唯一")
	}
	if wantAttemptID != "" && attemptID != wantAttemptID {
		t.Fatal("幂等记录关联的提交尝试与返回值不一致")
	}
}

// requireCommitUncertainKeepsCause 校验提交结果不确定的错误仍然保留原始提交错误。
func requireCommitUncertainKeepsCause(
	t *testing.T,
	err error,
) {

	t.Helper()

	var unwrapper interface{ Unwrap() []error }
	if !errors.As(err, &unwrapper) {
		t.Fatal("提交结果不确定的错误必须保留原始提交错误")
	}

	causes := unwrapper.Unwrap()
	if len(causes) != 2 {
		t.Fatal("提交结果不确定的错误必须同时保留标记与原始提交错误")
	}
	if !errors.Is(causes[1], net.ErrClosed) &&
		!errors.Is(causes[1], io.ErrUnexpectedEOF) &&
		!errors.Is(causes[1], context.Canceled) {

		t.Fatalf(
			"原始提交错误必须是关闭连接或取消上下文造成的错误，实际分类：%s",
			describeCommitError(causes[1]),
		)
	}
}

// describeCommitError 把提交错误归类成不含连接信息的说明。
func describeCommitError(err error) string {

	switch {
	case errors.Is(err, net.ErrClosed):
		return "连接已关闭"

	case errors.Is(err, io.ErrUnexpectedEOF):
		return "响应未收全"

	case errors.Is(err, context.Canceled):
		return "上下文已取消"

	case errors.Is(err, context.DeadlineExceeded):
		return "上下文超时"
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "数据库错误 " + pgErr.Code
	}

	return "其它"
}

// describeRepositoryError 把仓储错误归类成不含标识符的说明。
func describeRepositoryError(err error) string {

	switch {
	case err == nil:
		return "无错误"

	case errors.Is(err, ErrSubmissionCommitUncertain):
		return "提交结果不确定"

	case errors.Is(err, ErrSubmissionRequestConflict):
		return "请求编号冲突"

	case errors.Is(err, ErrSubmissionRequestNotFound):
		return "幂等记录不存在"
	}

	return "其它"
}
