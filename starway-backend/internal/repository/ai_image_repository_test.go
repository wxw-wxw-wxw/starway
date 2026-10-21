package repository

import (
	"bytes"           // 精确比较返回记录与夹具记录的 32 字节内容摘要。
	"context"         // 传递测试数据库请求上下文与取消信号。
	"crypto/sha256"   // 手工重建字节流并独立复算黄金摘要。
	"encoding/binary" // 手写 8 字节大端长度前缀与整数编码。
	"encoding/hex"    // 展示完整的 64 位十六进制摘要。
	"encoding/json"   // 构造分析 JSON 原文并比较 JSONB 归一化后的取值。
	"errors"          // 识别业务哨兵错误与 pgx 无记录错误。
	"fmt"             // 拼接测试标签与随机对象键。
	"math"            // 构造 int64 最大周期，验证向上取整不溢出。
	"os"              // 读取生产实现源文件做绝对时间静态检查。
	"reflect"         // 比较文本快照的差异列集合。
	"sort"            // 构造与编号升序相反的输入顺序。
	"strings"         // 静态检查生产 SQL 与源码文本。
	"sync"            // 并发测试的开始屏障与结果收集。
	"testing"         // 编写和运行 Go 自动化测试。
	"time"            // 相对周期、超时与时间夹逼断言。
	"unicode/utf8"    // 按 Unicode 字符数断言投影长度。

	"github.com/google/uuid"          // 生成随机编号与不存在的用户编号。
	"github.com/jackc/pgx/v5"         // 显式事务与无记录错误判断。
	"github.com/jackc/pgx/v5/pgconn"  // 识别底层 PostgreSQL 错误，避免打印原始文本。
	"github.com/jackc/pgx/v5/pgxpool" // 使用测试 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 断言返回的领域常量。
)

// 本文件覆盖执行卡片十二节的自动化测试矩阵，全部测试名以 TestAIImageRepository_ 开头。
//
// 时间断言一律使用数据库时间夹逼：在调用前后各取一次 clock_timestamp()，被写入的
// 时间必须落在两次观察之间。测试不修改系统时间，也不使用固定 Sleep 猜测顺序。
const (
	// aiImageRepoProductionFile 是生产实现的相对路径，测试工作目录即包目录。
	aiImageRepoProductionFile = "ai_image_repository.go"

	// aiImageRepoLocalClockMarker 是生产实现里不允许出现的本机时间调用。
	aiImageRepoLocalClockMarker = "time.Now("

	// aiImageRepoWaitTimeout 是并发与交错测试等待锁证据的上限。
	aiImageRepoWaitTimeout = 10 * time.Second

	// aiImageRepoPollInterval 是等待锁证据时的轮询间隔。
	aiImageRepoPollInterval = 20 * time.Millisecond

	// aiImageRepoShortCtxTimeout 是并发调用自身的上下文超时，避免测试挂死。
	aiImageRepoShortCtxTimeout = 20 * time.Second

	// aiImageRepoCommitProbeLockKey 是串行化提交探针生命周期的会话级咨询锁键。
	aiImageRepoCommitProbeLockKey = int64(2026092601)

	// aiImageRepoCommitProbeFunction 是探针函数名，aiImageRepoCommitProbeTrigger 是
	// 探针触发器名。名字固定，靠咨询锁保证两个测试进程不会互相删除。
	aiImageRepoCommitProbeFunction = "ai_images_t3_commit_probe"

	aiImageRepoCommitProbeTrigger = "ai_images_t3_commit_probe_trigger"

	// aiImageRepoProbeLockTimeoutShort 是隔离测试里"第二个安装流程"的取锁超时：
	// 短到不拖慢测试，又足以确认它确实是在锁上排队而不是因为别的原因失败。
	aiImageRepoProbeLockTimeoutShort = time.Second

	// aiImageRepoProbeCloseTimeout 是销毁专用连接时的关闭超时。
	aiImageRepoProbeCloseTimeout = 5 * time.Second
)

// aiImageRepoRowColumns 把 ai_images 的全部持久化字段转成文本。
//
// 文本快照让"这一行是否被改动"可以逐列精确比较；失败时只报告列名，
// 不打印对象键、摘要或其它可能敏感的取值。
const aiImageRepoRowColumns = `
	user_id::text,
	status,
	COALESCE(object_key, '<NULL>'),
	upload_request_id,
	original_filename,
	mime_type,
	size_bytes::text,
	width::text,
	height::text,
	encode(sha256, 'hex'),
	COALESCE(last_effective_bound_at::text, '<NULL>'),
	expires_at::text,
	COALESCE(delete_after::text, '<NULL>'),
	COALESCE(delete_reason, '<NULL>'),
	cleanup_attempt_count::text,
	COALESCE(cleanup_lease_until::text, '<NULL>'),
	COALESCE(next_cleanup_at::text, '<NULL>'),
	created_at::text,
	updated_at::text,
	COALESCE(deleted_at::text, '<NULL>'),
	version::text
`

// aiImageRepoRowColumnNames 与 aiImageRepoRowColumns 一一对应，只用于报错定位。
var aiImageRepoRowColumnNames = []string{
	"user_id",
	"status",
	"object_key",
	"upload_request_id",
	"original_filename",
	"mime_type",
	"size_bytes",
	"width",
	"height",
	"sha256",
	"last_effective_bound_at",
	"expires_at",
	"delete_after",
	"delete_reason",
	"cleanup_attempt_count",
	"cleanup_lease_until",
	"next_cleanup_at",
	"created_at",
	"updated_at",
	"deleted_at",
	"version",
}

// aiImageRepoFixture 汇总一个测试需要的连接池、仓储与用户。
type aiImageRepoFixture struct {
	pool *pgxpool.Pool

	repo *AIImageRepository

	userID string

	conversationID string
}

// newAIImageRepoFixture 建立测试连接池、仓储和一个 AI 会话夹具。
func newAIImageRepoFixture(
	t *testing.T,
) aiImageRepoFixture {
	t.Helper()

	pool := setupTestDB(t)
	base := createAIImageSchemaFixture(t, pool)

	return aiImageRepoFixture{
		pool:           pool,
		repo:           NewAIImageRepository(pool),
		userID:         base.userID,
		conversationID: base.conversationID,
	}
}

// createAIImageRepoOtherUser 创建第二个用户，用于越权读取与引用测试。
func createAIImageRepoOtherUser(
	t *testing.T,
	pool *pgxpool.Pool,
) string {
	t.Helper()

	return createAIImageSchemaFixture(t, pool).userID
}

// aiImageRepoCreateInput 返回一份合法创建输入，指纹与 aiImageSchemaReadyRow 一致。
func aiImageRepoCreateInput(
	userID string,
	uploadRequestID string,
) CreateAIImageInput {
	return CreateAIImageInput{
		UserID:           userID,
		UploadRequestID:  uploadRequestID,
		ObjectKey:        "ai-images/" + uuid.NewString() + ".png",
		OriginalFilename: "题目截图.png",
		MIMEType:         "image/png",
		SizeBytes:        204800,
		Width:            1280,
		Height:           720,
		SHA256:           aiImageSchemaSHA256(0x2a),
		UnboundTTL:       24 * time.Hour,
	}
}

// aiImageRepoStored 是读取数据库真实取值用的行结构，与仓储返回值相互独立。
type aiImageRepoStored struct {
	userID string

	status string

	objectKey *string

	uploadRequestID string

	originalFilename string

	mimeType string

	sizeBytes int64

	width int

	height int

	sha256 []byte

	lastBoundAt *time.Time

	expiresAt time.Time

	deleteAfter *time.Time

	deleteReason *string

	cleanupAttempts int

	cleanupLease *time.Time

	nextCleanupAt *time.Time

	createdAt time.Time

	updatedAt time.Time

	deletedAt *time.Time

	version int
}

// aiImageRepoLoadStored 直接读取一行的真实取值，ok 为假表示行不存在。
func aiImageRepoLoadStored(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
) (aiImageRepoStored, bool) {
	t.Helper()

	var row aiImageRepoStored

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			user_id::text,
			status,
			object_key,
			upload_request_id,
			original_filename,
			mime_type,
			size_bytes,
			width,
			height,
			sha256,
			last_effective_bound_at,
			expires_at,
			delete_after,
			delete_reason,
			cleanup_attempt_count,
			cleanup_lease_until,
			next_cleanup_at,
			created_at,
			updated_at,
			deleted_at,
			version
		FROM ai_images
		WHERE id = $1::uuid
		`,
		imageID,
	).Scan(
		&row.userID,
		&row.status,
		&row.objectKey,
		&row.uploadRequestID,
		&row.originalFilename,
		&row.mimeType,
		&row.sizeBytes,
		&row.width,
		&row.height,
		&row.sha256,
		&row.lastBoundAt,
		&row.expiresAt,
		&row.deleteAfter,
		&row.deleteReason,
		&row.cleanupAttempts,
		&row.cleanupLease,
		&row.nextCleanupAt,
		&row.createdAt,
		&row.updatedAt,
		&row.deletedAt,
		&row.version,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return aiImageRepoStored{}, false
	}

	if err != nil {
		t.Fatalf("读取图片真实行失败：%s", describeAIImageSchemaError(err))
	}

	return row, true
}

// aiImageRepoRowSnapshot 读取一行的文本快照，便于逐列比较是否被改动。
func aiImageRepoRowSnapshot(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
) []string {
	t.Helper()

	values := make([]string, len(aiImageRepoRowColumnNames))
	destinations := make([]any, len(values))

	for index := range values {
		destinations[index] = &values[index]
	}

	err := pool.QueryRow(
		context.Background(),
		"SELECT "+aiImageRepoRowColumns+" FROM ai_images WHERE id = $1::uuid",
		imageID,
	).Scan(destinations...)
	if err != nil {
		t.Fatalf("读取图片行快照失败：%s", describeAIImageSchemaError(err))
	}

	return values
}

// aiImageRepoChangedColumns 返回两次快照之间发生变化的列名，按固定列顺序排列。
func aiImageRepoChangedColumns(
	before []string,
	after []string,
) []string {
	changed := make([]string, 0)

	for index := range before {
		if before[index] != after[index] {
			changed = append(changed, aiImageRepoRowColumnNames[index])
		}
	}

	return changed
}

// requireAIImageRepoRowUnchanged 断言一行在操作前后逐列完全一致。
func requireAIImageRepoRowUnchanged(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
	before []string,
	label string,
) {
	t.Helper()

	after := aiImageRepoRowSnapshot(t, pool, imageID)
	changed := aiImageRepoChangedColumns(before, after)

	if len(changed) > 0 {
		t.Fatalf("%s：期望数据库行完全不变，实际变化列=%v", label, changed)
	}
}

// requireAIImageRepoRowChangedOnly 断言一行只改动了给定列。
func requireAIImageRepoRowChangedOnly(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
	before []string,
	expected []string,
	label string,
) {
	t.Helper()

	after := aiImageRepoRowSnapshot(t, pool, imageID)
	changed := aiImageRepoChangedColumns(before, after)

	if !reflect.DeepEqual(changed, expected) {
		t.Fatalf("%s：期望变化列=%v，实际=%v", label, expected, changed)
	}
}

// aiImageRepoDBTime 读取一次数据库当前时间。
func aiImageRepoDBTime(
	t *testing.T,
	pool *pgxpool.Pool,
) time.Time {
	t.Helper()

	var now time.Time

	err := pool.QueryRow(
		context.Background(),
		"SELECT clock_timestamp()",
	).Scan(&now)
	if err != nil {
		t.Fatalf("读取数据库时间失败：%s", describeAIImageSchemaError(err))
	}

	return now
}

// aiImageRepoCountAIImages 统计当前用户的图片行数。
func aiImageRepoCountAIImages(
	t *testing.T,
	pool *pgxpool.Pool,
	userID string,
) int {
	t.Helper()

	return aiImageSchemaCount(
		t,
		pool,
		"SELECT COUNT(*)::int FROM ai_images WHERE user_id = $1::uuid",
		userID,
	)
}

// aiImageRepoForceID 把一行改写成指定编号，用来构造确定的 UUID 排序。
func aiImageRepoForceID(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
	targetID string,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		"UPDATE ai_images SET id = $1::uuid WHERE id = $2::uuid",
		targetID,
		imageID,
	)
	if err != nil {
		t.Fatalf("改写图片编号失败：%s", describeAIImageSchemaError(err))
	}
}

// describeAIImageRepoError 只输出安全信息：PostgreSQL 错误退化成 SQLSTATE 与约束名，
// 其余错误输出哨兵文本。对象键、摘要与连接信息不会进入测试输出。
func describeAIImageRepoError(
	err error,
) string {
	if err == nil {
		return "无错误"
	}

	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		return fmt.Sprintf(
			"SQLSTATE=%s 约束=%s",
			postgresError.Code,
			postgresError.ConstraintName,
		)
	}

	return err.Error()
}

// requireAIImageRepoError 断言错误链上包含指定哨兵错误。
func requireAIImageRepoError(
	t *testing.T,
	err error,
	target error,
	label string,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("%s：期望错误 %v，实际没有错误", label, target)
	}

	if !errors.Is(err, target) {
		t.Fatalf(
			"%s：期望错误 %v，实际：%s",
			label,
			target,
			describeAIImageRepoError(err),
		)
	}
}

// requireAIImageRepoNoError 断言调用成功。
func requireAIImageRepoNoError(
	t *testing.T,
	err error,
	label string,
) {
	t.Helper()

	if err != nil {
		t.Fatalf("%s：期望成功，实际：%s", label, describeAIImageRepoError(err))
	}
}

// requireAIImageRepoIndistinguishable 断言两个错误的判定与文本完全一致。
//
// 不存在与越权必须不可区分，因此这里连错误文本一起比较。
func requireAIImageRepoIndistinguishable(
	t *testing.T,
	first error,
	second error,
	label string,
) {
	t.Helper()

	if !errors.Is(first, ErrAIImageNotFound) ||
		!errors.Is(second, ErrAIImageNotFound) {

		t.Fatalf(
			"%s：期望两者都是不存在，实际：%s / %s",
			label,
			describeAIImageRepoError(first),
			describeAIImageRepoError(second),
		)
	}

	if first.Error() != second.Error() {
		t.Fatalf("%s：不存在与越权的错误文本必须一致", label)
	}
}

// requireAIImageRepoBetween 断言取值落在两次数据库观察之间（含端点）。
func requireAIImageRepoBetween(
	t *testing.T,
	value time.Time,
	before time.Time,
	after time.Time,
	label string,
) {
	t.Helper()

	if value.Before(before) || value.After(after) {
		t.Fatalf(
			"%s：取值不在两次数据库观察之间（%s ~ %s）",
			label,
			before.UTC().Format(time.RFC3339Nano),
			after.UTC().Format(time.RFC3339Nano),
		)
	}
}

// requireAIImageRepoPtrBetween 断言可空时间字段非空且落在两次数据库观察之间。
func requireAIImageRepoPtrBetween(
	t *testing.T,
	value *time.Time,
	before time.Time,
	after time.Time,
	label string,
) {
	t.Helper()

	if value == nil {
		t.Fatalf("%s：期望时间字段非空", label)
	}

	requireAIImageRepoBetween(t, *value, before, after, label)
}

// TestAIImageRepository_CreateFirstTime 验证首次创建的返回值与数据库真实行。
func TestAIImageRepository_CreateFirstTime(t *testing.T) {
	fixture := newAIImageRepoFixture(t)
	input := aiImageRepoCreateInput(fixture.userID, "req-create-first")

	before := aiImageRepoDBTime(t, fixture.pool)

	result, err := fixture.repo.Create(context.Background(), input)

	after := aiImageRepoDBTime(t, fixture.pool)
	requireAIImageRepoNoError(t, err, "首次创建")

	if result.Replayed {
		t.Fatalf("首次创建不得标记为重放")
	}

	image := result.Image

	if image.UserID != fixture.userID {
		t.Fatalf("返回的用户编号与输入不一致")
	}

	if image.UploadRequestID != input.UploadRequestID {
		t.Fatalf("返回的上传请求编号与输入不一致")
	}

	if image.ObjectKey == nil || *image.ObjectKey != input.ObjectKey {
		t.Fatalf("返回的对象键与输入不一致")
	}

	if image.OriginalFilename != input.OriginalFilename ||
		image.MIMEType != input.MIMEType {

		t.Fatalf("返回的展示元数据与输入不一致")
	}

	if image.SizeBytes != input.SizeBytes ||
		image.Width != input.Width ||
		image.Height != input.Height {

		t.Fatalf("返回的尺寸元数据与输入不一致")
	}

	if !bytes.Equal(image.SHA256, input.SHA256) {
		t.Fatalf("返回的内容摘要与输入不一致")
	}

	if image.Status != model.AIImageStatusReady {
		t.Fatalf("首次创建的状态应为 ready，实际=%s", image.Status)
	}

	if image.LastEffectiveBoundAt != nil ||
		image.DeleteAfter != nil ||
		image.DeleteReason != nil ||
		image.CleanupLeaseUntil != nil ||
		image.NextCleanupAt != nil ||
		image.DeletedAt != nil {

		t.Fatalf("首次创建不得带有生命周期字段")
	}

	if image.CleanupAttemptCount != 0 {
		t.Fatalf("首次创建的清理尝试次数应为 0，实际=%d", image.CleanupAttemptCount)
	}

	if image.Version != 1 {
		t.Fatalf("首次创建的版本应为 1，实际=%d", image.Version)
	}

	requireAIImageRepoBetween(t, image.CreatedAt, before, after, "created_at")

	requireAIImageRepoBetween(
		t,
		image.ExpiresAt,
		before.Add(input.UnboundTTL),
		after.Add(input.UnboundTTL),
		"expires_at",
	)

	if image.ExpiresAt.Sub(image.CreatedAt) != input.UnboundTTL {
		t.Fatalf("到期时间与创建时间之差应等于未绑定周期")
	}

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, image.ID)
	if !ok {
		t.Fatalf("数据库中找不到刚创建的图片")
	}

	if stored.status != model.AIImageStatusReady ||
		stored.version != 1 ||
		stored.uploadRequestID != input.UploadRequestID {

		t.Fatalf("数据库真实行与返回记录不一致")
	}

	if !stored.expiresAt.Equal(image.ExpiresAt) ||
		!stored.createdAt.Equal(image.CreatedAt) {

		t.Fatalf("数据库真实时间与返回记录不一致")
	}

	if !bytes.Equal(stored.sha256, input.SHA256) {
		t.Fatalf("数据库摘要与输入不一致")
	}

	if aiImageRepoCountAIImages(t, fixture.pool, fixture.userID) != 1 {
		t.Fatalf("首次创建后应恰好有一行")
	}
}

// TestAIImageRepository_CreateTrimsUploadRequestID 验证请求编号首尾空白被规范化后存储。
func TestAIImageRepository_CreateTrimsUploadRequestID(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	input := aiImageRepoCreateInput(fixture.userID, "  req-trim-me  ")

	result, err := fixture.repo.Create(context.Background(), input)
	requireAIImageRepoNoError(t, err, "带空白请求编号创建")

	if result.Image.UploadRequestID != "req-trim-me" {
		t.Fatalf("返回的请求编号没有去掉首尾空白")
	}

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, result.Image.ID)
	if !ok {
		t.Fatalf("数据库中找不到刚创建的图片")
	}

	if stored.uploadRequestID != "req-trim-me" {
		t.Fatalf("数据库里的请求编号没有去掉首尾空白")
	}
}

// TestAIImageRepository_CreatePersistsNormalizedFields 验证四个文本字段按规范化结果落库。
//
// 用户编号用大写加首尾空白：规范化后必须是小写规范文本，否则按它查库会查不到行。
// 同一输入再提交一次仍必须命中同一行，证明规范化结果也用于幂等回查，而不是只用于插入。
func TestAIImageRepository_CreatePersistsNormalizedFields(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	normalizedObjectKey := "ai-images/" + uuid.NewString() + ".png"
	normalizedFilename := "题目截图.png"
	normalizedRequestID := "req-normalize-fields"

	input := aiImageRepoCreateInput(fixture.userID, "  "+normalizedRequestID+"  ")
	input.UserID = "  " + strings.ToUpper(fixture.userID) + "  "
	input.ObjectKey = "  " + normalizedObjectKey + "  "
	input.OriginalFilename = "  " + normalizedFilename + "  "

	result, err := fixture.repo.Create(context.Background(), input)
	requireAIImageRepoNoError(t, err, "带首尾空白创建")

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, result.Image.ID)
	if !ok {
		t.Fatalf("数据库中找不到刚创建的图片")
	}

	if result.Image.UserID != fixture.userID {
		t.Fatalf("返回的用户编号不是 UUID 规范文本")
	}

	if result.Image.UploadRequestID != normalizedRequestID {
		t.Fatalf("返回的请求编号没有去掉首尾空白")
	}

	if result.Image.ObjectKey == nil {
		t.Fatalf("返回的对象键不得为空")
	}

	if *result.Image.ObjectKey != normalizedObjectKey {
		t.Fatalf("返回的对象键没有去掉首尾空白")
	}

	if result.Image.OriginalFilename != normalizedFilename {
		t.Fatalf("返回的文件名没有去掉首尾空白")
	}

	if stored.userID != fixture.userID {
		t.Fatalf("数据库里的用户编号不是 UUID 规范文本")
	}

	if stored.uploadRequestID != normalizedRequestID {
		t.Fatalf("数据库里的请求编号没有去掉首尾空白")
	}

	if stored.objectKey == nil {
		t.Fatalf("数据库里的对象键不得为空")
	}

	if *stored.objectKey != normalizedObjectKey {
		t.Fatalf("数据库里的对象键没有去掉首尾空白")
	}

	if stored.originalFilename != normalizedFilename {
		t.Fatalf("数据库里的文件名没有去掉首尾空白")
	}

	// 带空白的同一幂等键再提交：必须命中同一行，不得新建。
	replayResult, err := fixture.repo.Create(context.Background(), input)
	requireAIImageRepoNoError(t, err, "带首尾空白的重复创建")

	if !replayResult.Replayed {
		t.Fatalf("同一幂等键的第二次创建必须报告为幂等重放")
	}

	if replayResult.Image.ID != result.Image.ID {
		t.Fatalf("带首尾空白的重放必须命中同一行")
	}

	if count := aiImageRepoCountAIImages(t, fixture.pool, fixture.userID); count != 1 {
		t.Fatalf("带首尾空白的重放不得新建图片，实际行数=%d", count)
	}
}

// TestAIImageRepository_CreateTrimsBeforeLengthCheck 验证长度上限按去空白后的内容判定。
//
// 原始文本因首尾空白超过列上限、规范化后合法时必须正常落库，不能把数据库的字符串
// 长度错误泄漏出来；落库值必须是规范化结果，不能残留空白。
func TestAIImageRepository_CreateTrimsBeforeLengthCheck(t *testing.T) {
	expectedObjectKey := strings.Repeat("k", aiImageObjectKeyMaxLength)
	expectedFilename := strings.Repeat("图", aiImageOriginalFilenameMaxLength)

	fixture := newAIImageRepoFixture(t)

	input := aiImageRepoCreateInput(fixture.userID, "req-trim-length")
	input.ObjectKey = " " + expectedObjectKey + " "
	input.OriginalFilename = " " + expectedFilename + " "

	result, err := fixture.repo.Create(context.Background(), input)
	requireAIImageRepoNoError(t, err, "超长原始文本规范化后创建")

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, result.Image.ID)
	if !ok {
		t.Fatalf("数据库中找不到刚创建的图片")
	}

	if stored.objectKey == nil {
		t.Fatalf("数据库里的对象键不得为空")
	}

	if *stored.objectKey != expectedObjectKey {
		t.Fatalf("对象键落库后与规范化结果不一致")
	}

	if stored.originalFilename != expectedFilename {
		t.Fatalf("文件名落库后与规范化结果不一致")
	}

	if result.Image.ObjectKey == nil {
		t.Fatalf("返回的对象键不得为空")
	}

	if *result.Image.ObjectKey != expectedObjectKey {
		t.Fatalf("返回的对象键与规范化结果不一致")
	}

	if result.Image.OriginalFilename != expectedFilename {
		t.Fatalf("返回的文件名与规范化结果不一致")
	}
}

// TestAIImageRepository_CreateRejectsOversizedContentBeforeDatabase 验证内容本身超限
// （首尾空白不属于内容）时仍在访问数据库前返回非法输入错误。
func TestAIImageRepository_CreateRejectsOversizedContentBeforeDatabase(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAIImageRepository(pool)

	userID := uuid.NewString()

	cases := []struct {
		name string

		mutate func(input *CreateAIImageInput)
	}{
		{
			"对象键内容超限且带首尾空白",
			func(input *CreateAIImageInput) {
				input.ObjectKey = " " +
					strings.Repeat("k", aiImageObjectKeyMaxLength+1) + " "
			},
		},
		{
			"文件名内容超限且带首尾空白",
			func(input *CreateAIImageInput) {
				input.OriginalFilename = " " +
					strings.Repeat("图", aiImageOriginalFilenameMaxLength+1) + " "
			},
		},
	}

	// 关闭连接池：只有"访问数据库前就拒绝"才能命中哨兵错误。
	pool.Close()

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			input := aiImageRepoCreateInput(userID, "req-oversized-content")
			testCase.mutate(&input)

			result, err := repo.Create(context.Background(), input)

			if result != nil {
				t.Fatalf("非法输入不得返回结果")
			}

			requireAIImageRepoError(t, err, ErrInvalidAIImageInput, "超限内容")
		})
	}
}

// TestAIImageRepository_CreateReplaySameFingerprint 验证同请求同指纹的重放语义。
func TestAIImageRepository_CreateReplaySameFingerprint(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	first := aiImageRepoCreateInput(fixture.userID, "req-replay-same")

	firstResult, err := fixture.repo.Create(context.Background(), first)
	requireAIImageRepoNoError(t, err, "首次创建")

	// 不同文件名与不同候选对象键都不参与指纹。
	second := first
	second.ObjectKey = "ai-images/" + uuid.NewString() + ".png"
	second.OriginalFilename = "另一个名字.png"

	secondResult, err := fixture.repo.Create(context.Background(), second)
	requireAIImageRepoNoError(t, err, "同指纹重放")

	if !secondResult.Replayed {
		t.Fatalf("同请求同指纹必须标记为重放")
	}

	if secondResult.Image.ID != firstResult.Image.ID {
		t.Fatalf("重放必须返回原行")
	}

	// 重放返回的是数据库原值，不是本次输入拼出的伪结果。
	if secondResult.Image.ObjectKey == nil ||
		*secondResult.Image.ObjectKey != first.ObjectKey {

		t.Fatalf("重放返回的对象键应是首次记录的原值")
	}

	if secondResult.Image.OriginalFilename != first.OriginalFilename {
		t.Fatalf("重放返回的文件名应是首次记录的原值")
	}

	if !secondResult.Image.ExpiresAt.Equal(firstResult.Image.ExpiresAt) {
		t.Fatalf("重放返回的到期时间应是首次记录的原值")
	}

	if aiImageRepoCountAIImages(t, fixture.pool, fixture.userID) != 1 {
		t.Fatalf("重放不得新建行")
	}
}

// TestAIImageRepository_CreateReplayFingerprintMismatch 验证五项指纹任一变化都冲突。
func TestAIImageRepository_CreateReplayFingerprintMismatch(t *testing.T) {
	cases := []struct {
		name string

		mutate func(input *CreateAIImageInput)
	}{
		{
			"摘要不同",
			func(input *CreateAIImageInput) {
				input.SHA256 = aiImageSchemaSHA256(0x3b)
			},
		},
		{
			"大小不同",
			func(input *CreateAIImageInput) {
				input.SizeBytes = 204801
			},
		},
		{
			"MIME 不同",
			func(input *CreateAIImageInput) {
				input.MIMEType = "image/jpeg"
			},
		},
		{
			"宽度不同",
			func(input *CreateAIImageInput) {
				input.Width = 1279
			},
		},
		{
			"高度不同",
			func(input *CreateAIImageInput) {
				input.Height = 719
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			first := aiImageRepoCreateInput(fixture.userID, "req-fingerprint")

			firstResult, err := fixture.repo.Create(context.Background(), first)
			requireAIImageRepoNoError(t, err, "首次创建")

			before := aiImageRepoRowSnapshot(
				t,
				fixture.pool,
				firstResult.Image.ID,
			)

			second := first
			second.ObjectKey = "ai-images/" + uuid.NewString() + ".png"
			testCase.mutate(&second)

			secondResult, err := fixture.repo.Create(context.Background(), second)

			if secondResult != nil {
				t.Fatalf("指纹冲突不得返回结果")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrAIImageUploadRequestConflict,
				"指纹冲突",
			)

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				firstResult.Image.ID,
				before,
				"指纹冲突后原行",
			)

			if aiImageRepoCountAIImages(t, fixture.pool, fixture.userID) != 1 {
				t.Fatalf("指纹冲突不得新建行")
			}
		})
	}
}

// TestAIImageRepository_CreateReplayAfterLifecycleStates 验证原记录进入删除流程后
// 同一上传请求仍返回原墓碑，不新建图片。
func TestAIImageRepository_CreateReplayAfterLifecycleStates(t *testing.T) {
	states := []string{
		model.AIImageStatusDeletePending,
		model.AIImageStatusDeleting,
		model.AIImageStatusDeleted,
	}

	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			requestID := "req-tombstone-" + state
			row := aiImageRepoStateRow(
				fixture.userID,
				requestID,
				"ai-images/fixture-tombstone-"+state+".png",
				state,
				time.Now().Add(-2*time.Hour),
			)

			imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
			requireAIImageRepoNoError(t, err, "插入墓碑夹具")

			before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

			input := aiImageRepoCreateInput(fixture.userID, requestID)

			result, err := fixture.repo.Create(context.Background(), input)
			requireAIImageRepoNoError(t, err, "对墓碑重放")

			if !result.Replayed {
				t.Fatalf("命中既有记录必须标记为重放")
			}

			if result.Image.ID != imageID {
				t.Fatalf("重放必须返回原行")
			}

			if result.Image.Status != state {
				t.Fatalf(
					"重放必须返回原状态 %s，实际=%s",
					state,
					result.Image.Status,
				)
			}

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				imageID,
				before,
				"墓碑重放后原行",
			)

			if aiImageRepoCountAIImages(t, fixture.pool, fixture.userID) != 1 {
				t.Fatalf("墓碑重放不得新建行")
			}
		})
	}
}

// TestAIImageRepository_CreateUnknownUser 验证不存在的用户映射为 ErrUserNotFound。
func TestAIImageRepository_CreateUnknownUser(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	input := aiImageRepoCreateInput(uuid.NewString(), "req-unknown-user")

	result, err := fixture.repo.Create(context.Background(), input)

	if result != nil {
		t.Fatalf("用户不存在不得返回结果")
	}

	requireAIImageRepoError(t, err, ErrUserNotFound, "用户不存在")

	if errors.Is(err, ErrAIImageNotFound) {
		t.Fatalf("用户不存在不能与图片不存在混为一谈")
	}
}

// TestAIImageRepository_CreateObjectKeyConflict 验证对象键唯一冲突的稳定映射。
func TestAIImageRepository_CreateObjectKeyConflict(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	first := aiImageRepoCreateInput(fixture.userID, "req-object-key-first")

	firstResult, err := fixture.repo.Create(context.Background(), first)
	requireAIImageRepoNoError(t, err, "首次创建")

	before := aiImageRepoRowSnapshot(t, fixture.pool, firstResult.Image.ID)

	second := aiImageRepoCreateInput(fixture.userID, "req-object-key-second")
	second.ObjectKey = first.ObjectKey

	result, err := fixture.repo.Create(context.Background(), second)

	if result != nil {
		t.Fatalf("对象键冲突不得返回结果")
	}

	requireAIImageRepoError(t, err, ErrAIImageObjectKeyConflict, "对象键冲突")

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		firstResult.Image.ID,
		before,
		"对象键冲突后原行",
	)

	if aiImageRepoCountAIImages(t, fixture.pool, fixture.userID) != 1 {
		t.Fatalf("对象键冲突不得新建行")
	}
}

// TestAIImageRepository_CeilingMillisecondsConversion 直接验证周期转整数毫秒是向上取整。
//
// 期望值写成字面量而不是用同一条公式回算：实现与断言同错时，回算断言不会失败。
func TestAIImageRepository_CeilingMillisecondsConversion(t *testing.T) {
	cases := []struct {
		name     string
		duration time.Duration
		expected int64
	}{
		{
			name:     "1 纳秒向上取整为 1 毫秒",
			duration: time.Nanosecond,
			expected: 1,
		},
		{
			name:     "999999 纳秒向上取整为 1 毫秒",
			duration: 999999 * time.Nanosecond,
			expected: 1,
		},
		{
			name:     "整毫秒不进位",
			duration: time.Millisecond,
			expected: 1,
		},
		{
			name:     "1 毫秒加 1 纳秒向上取整为 2 毫秒",
			duration: time.Millisecond + time.Nanosecond,
			expected: 2,
		},
		{
			name:     "48 小时换算为 172800000 毫秒",
			duration: 48 * time.Hour,
			expected: 172800000,
		},
		{
			// max int64 纳秒 = 9223372036854775807，除以 1e6 得 9223372036854 余 775807，
			// 向上取整为 9223372036855。先加 (1 毫秒 - 1 纳秒) 再除的写法会在这里溢出成负数。
			name:     "最大周期向上取整不溢出",
			duration: time.Duration(math.MaxInt64),
			expected: 9223372036855,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			actual := durationToDatabaseMilliseconds(testCase.duration)

			if actual != testCase.expected {
				t.Fatalf(
					"毫秒取整结果不一致：期望=%d 实际=%d",
					testCase.expected,
					actual,
				)
			}

			if actual <= 0 {
				t.Fatalf("毫秒取整结果必须为正数，实际=%d", actual)
			}
		})
	}
}

// TestAIImageRepository_CreateCeilingTTL 验证创建路径落库的到期时间是取整后的毫秒周期。
//
// 期望区间直接在数据库里比较，不在 Go 里做"毫秒数乘回纳秒"的乘法：最大周期的毫秒数
// 乘回纳秒会超出 int64。创建路径没有 GREATEST，写入值必然等于创建时间加该周期，
// 因此这里能观察到不足 1 毫秒的周期被向上取整。
func TestAIImageRepository_CreateCeilingTTL(t *testing.T) {
	cases := []struct {
		name       string
		unboundTTL time.Duration
		interval   string
	}{
		{
			name:       "1 纳秒周期向上取整为 1 毫秒",
			unboundTTL: time.Nanosecond,
			interval:   "1 millisecond",
		},
		{
			name:       "最大周期向上取整不溢出",
			unboundTTL: time.Duration(math.MaxInt64),
			interval:   "9223372036855 milliseconds",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			input := aiImageRepoCreateInput(
				fixture.userID,
				"req-create-ceiling-"+uuid.NewString(),
			)
			input.UnboundTTL = testCase.unboundTTL

			result, err := fixture.repo.Create(context.Background(), input)
			requireAIImageRepoNoError(t, err, "创建图片")

			if result.Replayed {
				t.Fatalf("首次创建不得报告为幂等重放")
			}

			stored, ok := aiImageRepoLoadStored(t, fixture.pool, result.Image.ID)
			if !ok {
				t.Fatalf("创建后必须能读到该行")
			}

			var intervalMatches bool
			var expiresAfterCreated bool

			err = fixture.pool.QueryRow(
				context.Background(),
				`
				SELECT
					(expires_at - created_at) = ($2::text)::interval,
					expires_at > created_at
				FROM ai_images
				WHERE id = $1::uuid
				`,
				result.Image.ID,
				testCase.interval,
			).Scan(&intervalMatches, &expiresAfterCreated)
			requireAIImageRepoNoError(t, err, "读取到期时间区间")

			if !intervalMatches {
				t.Fatalf("到期时间与创建时间之差不是 %s", testCase.interval)
			}

			if !expiresAfterCreated {
				t.Fatalf("到期时间必须晚于创建时间")
			}

			// 返回记录必须与数据库真实行一致，避免只比对其中一侧。
			if !result.Image.ExpiresAt.Equal(stored.expiresAt) {
				t.Fatalf("返回的到期时间与数据库真实行不一致")
			}

			if !result.Image.CreatedAt.Equal(stored.createdAt) {
				t.Fatalf("返回的创建时间与数据库真实行不一致")
			}

			if !result.Image.CreatedAt.Before(result.Image.ExpiresAt) {
				t.Fatalf("返回的到期时间必须晚于返回的创建时间")
			}
		})
	}
}

// describeAIImageRepoProbeError 只输出安全的错误描述：PostgreSQL 错误退化成
// SQLSTATE 与约束名，其它错误只输出类型，绝不带出连接串、对象键或摘要。
func describeAIImageRepoProbeError(
	err error,
) string {
	if err == nil {
		return "无错误"
	}

	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) {
		return fmt.Sprintf(
			"SQLSTATE=%s 约束=%s",
			postgresError.Code,
			postgresError.ConstraintName,
		)
	}

	return fmt.Sprintf("错误类型=%T", err)
}

// aiImageRepoProbeInstall 是一次探针安装的执行记录。
//
// LockAcquired 与三个计数只服务于"取锁超时不得拆除对端探针"的隔离测试；
// 正常安装路径只使用 Teardown 与 LockAcquired。
type aiImageRepoProbeInstall struct {
	// Teardown 按固定顺序拆除本次探针：触发器 → 函数 → 咨询锁 → 连接。
	// report 接收每一步失败；重复调用是空操作。
	Teardown func(report func(format string, args ...any))

	// LockAcquired 记录本次安装是否真正取得会话级咨询锁。
	LockAcquired bool

	// TriggerDropRuns、FunctionDropRuns、UnlockAttempts 记录拆除时实际发出的语句数。
	// 未取得锁时必须全部为 0：只有为 0 才能说"没有碰对端的探针"。
	TriggerDropRuns  int
	FunctionDropRuns int
	UnlockAttempts   int
}

// destroyAIImageRepoProbeConn 把专用连接从池里摘下来并关闭底层连接。
//
// 用在"可能仍持有会话锁"的场景：会话级咨询锁只能靠断开连接保证释放，把这种
// 连接放回连接池会让锁一直挂在池里的某条连接上。
//
// 该函数只能调用一次；外层 Teardown 通过 tornDown 保证不会重复调用。
func destroyAIImageRepoProbeConn(conn *pgxpool.Conn) {
	raw := conn.Hijack()
	if raw == nil {
		return
	}

	closeCtx, cancelClose := context.WithTimeout(
		context.Background(),
		aiImageRepoProbeCloseTimeout,
	)
	defer cancelClose()

	_ = raw.Close(closeCtx)
}

// startAIImageRepoProbe 取专用连接、取会话级咨询锁，然后建立探针。
//
// 失败语义（这是探针隔离的关键）：
//   - 取锁超时或失败：本次安装从未持有锁，因此拆除只会销毁专用连接，绝不发出
//     任何 DROP 或 pg_advisory_unlock——那会拆掉另一个进程正在使用的探针。
//     这里销毁连接而不是放回连接池：取锁的取消与授予存在竞态窗口，后端可能已经
//     持有会话锁而客户端只看到错误，断开连接才能让 PostgreSQL 释放会话锁。
//   - 建立探针失败：本函数在返回前自行执行拆除（此时已持锁，会解锁并释放连接），
//     调用方拿到的拆除函数已执行过，再调用是空操作。
//
// 返回指针：拆除函数会递增计数，按值返回会让调用方只看到初始副本。
func startAIImageRepoProbe(
	pool *pgxpool.Pool,
	probeFilename string,
	lockTimeout time.Duration,
) (*aiImageRepoProbeInstall, error) {
	install := &aiImageRepoProbeInstall{
		// 兜底空实现：连连接都没拿到时调用方仍可安全调用 Teardown。
		Teardown: func(func(string, ...any)) {},
	}

	ctx := context.Background()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return install, fmt.Errorf("获取探针专用连接失败：%w", err)
	}

	// lockAcquired 是拆除闸门的唯一真源：它只在本函数真正取到锁时置位，
	// 拆除函数按它决定"只处置连接"还是"删除对象并解锁"。install.LockAcquired
	// 是同刻位的镜像，供隔离测试读取。
	lockAcquired := false
	tornDown := false

	install.Teardown = func(report func(format string, args ...any)) {
		if tornDown {
			return
		}

		tornDown = true

		if report == nil {
			report = func(string, ...any) {}
		}

		// 没有取得锁就只处置这条专用连接：任何 DROP 或解锁语句都可能落到
		// 另一个进程正在使用的探针头上。
		if !lockAcquired {
			destroyAIImageRepoProbeConn(conn)
			return
		}

		teardownCtx, cancelTeardown := context.WithTimeout(ctx, aiImageRepoShortCtxTimeout)
		defer cancelTeardown()

		// 删除失败只报告，不跳过后续的解锁与连接处置。
		install.TriggerDropRuns++

		if _, err := conn.Exec(
			teardownCtx,
			"DROP TRIGGER IF EXISTS "+aiImageRepoCommitProbeTrigger+" ON ai_images",
		); err != nil {
			report("拆除探针触发器失败：%s", describeAIImageRepoProbeError(err))
		}

		install.FunctionDropRuns++

		if _, err := conn.Exec(
			teardownCtx,
			"DROP FUNCTION IF EXISTS "+aiImageRepoCommitProbeFunction+"()",
		); err != nil {
			report("拆除探针函数失败：%s", describeAIImageRepoProbeError(err))
		}

		install.UnlockAttempts++

		var unlocked bool

		err := conn.QueryRow(
			teardownCtx,
			"SELECT pg_advisory_unlock($1::bigint)",
			aiImageRepoCommitProbeLockKey,
		).Scan(&unlocked)

		switch {
		case err != nil:
			report("释放探针咨询锁失败：%s", describeAIImageRepoProbeError(err))
			// 锁可能还在会话上：销毁连接，由 PostgreSQL 在断开时释放。
			destroyAIImageRepoProbeConn(conn)
		case !unlocked:
			report("释放探针咨询锁失败：锁不在当前连接上")
			// 这条连接可能仍持有会话锁，不能正常放回连接池。
			destroyAIImageRepoProbeConn(conn)
		default:
			conn.Release()
		}
	}

	// 取锁带超时：与卡死的并行进程排队时给出明确失败，而不是永久挂住。
	lockCtx, cancelLock := context.WithTimeout(ctx, lockTimeout)
	defer cancelLock()

	if _, err := conn.Exec(
		lockCtx,
		"SELECT pg_advisory_lock($1::bigint)",
		aiImageRepoCommitProbeLockKey,
	); err != nil {
		// 未取到锁：只销毁连接，不发出任何拆除语句。
		install.Teardown(nil)

		return install, fmt.Errorf("获取探针咨询锁失败：%w", err)
	}

	// 取锁成功必须立刻置位：此后拆除才允许删除对象与解锁。
	lockAcquired = true
	install.LockAcquired = true

	buildFailure := func(step string, cause error) (*aiImageRepoProbeInstall, error) {
		// 此时已持锁，交由拆除函数解锁并处置连接，避免把会话锁留在池里。
		install.Teardown(nil)

		return install, fmt.Errorf("%s：%w", step, cause)
	}

	// 持锁期间先清理上一次异常中断可能留下的探针，再从干净状态建立本次探针。
	if _, err := conn.Exec(
		ctx,
		"DROP TRIGGER IF EXISTS "+aiImageRepoCommitProbeTrigger+" ON ai_images",
	); err != nil {
		return buildFailure("清理旧探针触发器失败", err)
	}

	if _, err := conn.Exec(
		ctx,
		"DROP FUNCTION IF EXISTS "+aiImageRepoCommitProbeFunction+"()",
	); err != nil {
		return buildFailure("清理旧探针函数失败", err)
	}

	if _, err := conn.Exec(
		ctx,
		`
		CREATE FUNCTION `+aiImageRepoCommitProbeFunction+`()
		RETURNS trigger
		LANGUAGE plpgsql
		AS $$
		BEGIN
			IF NEW.original_filename = TG_ARGV[0] THEN
				RAISE EXCEPTION 'ai image commit probe';
			END IF;

			RETURN NULL;
		END;
		$$
		`,
	); err != nil {
		return buildFailure("创建提交探针函数失败", err)
	}

	// 触发器参数只能是字面量，因此把已校验字符集的文件名直接拼进语句。
	if _, err := conn.Exec(
		ctx,
		fmt.Sprintf(
			`
			CREATE CONSTRAINT TRIGGER %s
			AFTER INSERT ON ai_images
			DEFERRABLE INITIALLY DEFERRED
			FOR EACH ROW
			EXECUTE FUNCTION %s('%s')
			`,
			aiImageRepoCommitProbeTrigger,
			aiImageRepoCommitProbeFunction,
			probeFilename,
		),
	); err != nil {
		return buildFailure("创建提交探针触发器失败", err)
	}

	return install, nil
}

// installAIImageRepoCommitProbe 安装一个"延迟到提交才报错"的探针。
//
// 约束触发器 DEFERRABLE INITIALLY DEFERRED 只在 COMMIT 时执行，正好复现"插入已成功、
// 提交返回错误"的形态。探针只对唯一文件名生效。
//
// 探针对象名固定，两个并行测试进程会互相 DROP 对方的探针，因此整段生命周期
// ——清理旧探针、创建函数与触发器、跑用例、拆除——都持有一条专用连接上的固定键
// 会话级咨询锁：后来者会阻塞在 pg_advisory_lock 上等前者拆完，而不是删除对方对象。
// 拆除顺序固定为触发器 → 函数 → 咨询锁 → 连接，且无论用例成败都会执行；拆除
// 失败用 t.Errorf 报告，不再静默忽略。
//
// 拆除以 lockAcquired 为闸门：本次安装没有真正取得锁时只销毁专用连接，绝不执行
// 任何 DROP 或 pg_advisory_unlock，因此取锁超时的进程不会拆掉对端仍在使用的探针。
// 连接由 startAIImageRepoProbe 全程负责处置（失败路径在返回前就已销毁或拆除），
// 登记在这里的 t.Cleanup 是成功后的唯一拆除入口，重复调用是空操作。
//
// 它不是网络丢响应注入：真实的丢响应场景属于最终验收项，本测试不声称覆盖。
func installAIImageRepoCommitProbe(
	t *testing.T,
	pool *pgxpool.Pool,
	probeFilename string,
) {
	t.Helper()

	for _, character := range probeFilename {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789-.", character) {
			t.Fatalf("探针文件名只允许小写字母、数字、短横线与点")
		}
	}

	install, err := startAIImageRepoProbe(pool, probeFilename, aiImageRepoShortCtxTimeout)

	// 无论成败都登记拆除：成功时它是唯一拆除入口；失败时连接已在内部处置，
	// 这里再调用是幂等空操作，保证不会留下无人负责的连接。
	t.Cleanup(func() {
		install.Teardown(t.Errorf)
	})

	if err != nil {
		t.Fatalf("安装提交探针失败：%s", describeAIImageRepoProbeError(err))
	}
}

// aiImageRepoIsLockTimeout 判定错误是否来自"取锁等待超时"：客户端超时返回上下文错误，
// 服务端取消则返回 SQLSTATE=57014（query_canceled）。
func aiImageRepoIsLockTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	var postgresError *pgconn.PgError

	return errors.As(err, &postgresError) && postgresError.Code == "57014"
}

// aiImageRepoProbeTriggerDefinition 返回探针触发器的定义文本，不存在时返回 false。
// 定义文本里含对端探针的文件名参数，断言只比较"是否与基线一致"，不回显取值。
func aiImageRepoProbeTriggerDefinition(
	t *testing.T,
	pool *pgxpool.Pool,
) (string, bool) {
	t.Helper()

	var definition string

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT pg_get_triggerdef(oid)
		FROM pg_trigger
		WHERE tgname = $1
			AND tgrelid = 'ai_images'::regclass
			AND NOT tgisinternal
		`,
		aiImageRepoCommitProbeTrigger,
	).Scan(&definition)

	if errors.Is(err, pgx.ErrNoRows) {
		return "", false
	}

	requireAIImageRepoNoError(t, err, "读取探针触发器定义")

	return definition, true
}

// aiImageRepoProbeLockIsFree 在限定时间内等待探针锁键变成可获取。
//
// 不能用"立刻 try 一次"来判残留锁：另一个测试进程可能正在合法持有同一个键，
// 立刻尝试必然失败。合法持有者会在自己的用例结束后释放，只有被永久占住
// ——也就是本进程真的把会话锁漏在了连接池里——才会一直等到超时。
// 验证连接无论成败都不放回连接池，避免把会话锁带回去。
func aiImageRepoProbeLockIsFree(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()

	conn, err := pool.Acquire(context.Background())
	requireAIImageRepoNoError(t, err, "取验证连接")

	defer destroyAIImageRepoProbeConn(conn)

	lockCtx, cancelLock := context.WithTimeout(
		context.Background(),
		aiImageRepoShortCtxTimeout,
	)
	defer cancelLock()

	if _, err := conn.Exec(
		lockCtx,
		"SELECT pg_advisory_lock($1::bigint)",
		aiImageRepoCommitProbeLockKey,
	); err != nil {
		return false
	}

	var unlocked bool

	err = conn.QueryRow(
		context.Background(),
		"SELECT pg_advisory_unlock($1::bigint)",
		aiImageRepoCommitProbeLockKey,
	).Scan(&unlocked)

	if err != nil || !unlocked {
		// 解锁没成功：连接照旧销毁，锁由 PostgreSQL 在断开时释放。
		return false
	}

	return true
}

// aiImageRepoProbeFunctionExists 报告探针函数在当前解析位置下是否存在，
// 口径与拆除时使用的 DROP FUNCTION 一致。
func aiImageRepoProbeFunctionExists(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()

	var exists bool

	err := pool.QueryRow(
		context.Background(),
		"SELECT to_regprocedure($1) IS NOT NULL",
		aiImageRepoCommitProbeFunction+"()",
	).Scan(&exists)
	requireAIImageRepoNoError(t, err, "读取探针函数存在性")

	return exists
}

// TestAIImageRepository_CreateCommitFailureReportsUncertain 验证提交阶段失败只报告结果不确定。
//
// 触发方式：临时安装一个延迟到提交时才执行的约束触发器，让指定文件名的插入在 Commit
// 阶段报错。断言三件事：不返回未确认的图片结果、错误是裸哨兵（不携带底层错误文本）、
// 数据库侧不留半成品行。
func TestAIImageRepository_CreateCommitFailureReportsUncertain(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	probeFilename := "t3-commit-probe-" + uuid.NewString() + ".png"

	installAIImageRepoCommitProbe(t, fixture.pool, probeFilename)

	input := aiImageRepoCreateInput(fixture.userID, "req-create-uncertain")
	input.OriginalFilename = probeFilename

	result, err := fixture.repo.Create(context.Background(), input)

	if result != nil {
		t.Fatalf("提交结果不确定时不得返回未确认的图片结果")
	}

	requireAIImageRepoError(t, err, ErrAIImageCreateResultUncertain, "提交阶段失败")

	if err.Error() != ErrAIImageCreateResultUncertain.Error() {
		t.Fatalf("提交阶段失败必须返回裸哨兵错误，不得携带底层连接或触发器信息")
	}

	if count := aiImageRepoCountAIImages(t, fixture.pool, fixture.userID); count != 0 {
		t.Fatalf("提交失败后不得留下图片行，实际=%d", count)
	}

	// 一次结果不确定的提交不得污染连接池：后续创建照常成功并落库。
	followUp := aiImageRepoCreateInput(fixture.userID, "req-create-uncertain-follow-up")

	followUpResult, err := fixture.repo.Create(context.Background(), followUp)
	requireAIImageRepoNoError(t, err, "提交失败后的再次创建")

	if followUpResult.Replayed {
		t.Fatalf("首次创建不得报告为幂等重放")
	}

	if count := aiImageRepoCountAIImages(t, fixture.pool, fixture.userID); count != 1 {
		t.Fatalf("提交失败后的再次创建必须落库，实际行数=%d", count)
	}
}

// TestAIImageRepository_CommitProbeLockIsolation 验证"取锁超时"这条路径不会伤到
// 另一个进程正在使用的探针。
//
// 场景：一个安装流程真正取得咨询锁并建立探针（模拟先到的测试进程），第二个安装流程
// 在取锁上超时。断言超时流程既不删除对端触发器与函数、也不调用 pg_advisory_unlock；
// 随后对端正常拆除，锁键能被别的会话立刻取到且再次安装探针成功，证明没有残留会话锁。
func TestAIImageRepository_CommitProbeLockIsolation(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	peerFilename := "t3-probe-peer-" + uuid.NewString() + ".png"

	peer, err := startAIImageRepoProbe(fixture.pool, peerFilename, aiImageRepoShortCtxTimeout)
	requireAIImageRepoNoError(t, err, "先到的安装流程建立探针")

	t.Cleanup(func() {
		// 幂等：用例中途失败时也要把对端探针拆干净。
		peer.Teardown(t.Errorf)
	})

	if !peer.LockAcquired {
		t.Fatalf("先到的安装流程必须真正取得咨询锁")
	}

	// 对端探针是"现有触发器"的基线：超时流程运行前后都必须原封不动。
	peerDefinition, peerTriggerExists := aiImageRepoProbeTriggerDefinition(t, fixture.pool)

	if !peerTriggerExists {
		t.Fatalf("先到的安装流程必须留下探针触发器")
	}

	timedOut, err := startAIImageRepoProbe(
		fixture.pool,
		"t3-probe-timeout-"+uuid.NewString()+".png",
		aiImageRepoProbeLockTimeoutShort,
	)

	if err == nil {
		timedOut.Teardown(t.Errorf)

		t.Fatalf("锁定键被占用时第二个安装流程必须取锁失败")
	}

	if !aiImageRepoIsLockTimeout(err) {
		t.Fatalf("第二个安装流程必须以取锁等待超时失败，实际：%s", describeAIImageRepoProbeError(err))
	}

	if timedOut.LockAcquired {
		t.Fatalf("取锁超时的流程不得报告为已取得咨询锁")
	}

	if timedOut.TriggerDropRuns != 0 ||
		timedOut.FunctionDropRuns != 0 ||
		timedOut.UnlockAttempts != 0 {
		t.Fatalf(
			"取锁超时的流程不得发出任何拆除语句：触发器删除=%d 函数删除=%d 解锁=%d",
			timedOut.TriggerDropRuns,
			timedOut.FunctionDropRuns,
			timedOut.UnlockAttempts,
		)
	}

	currentDefinition, currentTriggerExists := aiImageRepoProbeTriggerDefinition(t, fixture.pool)

	if !currentTriggerExists {
		t.Fatalf("取锁超时的流程删除了对端正在使用的探针触发器")
	}

	if currentDefinition != peerDefinition {
		t.Fatalf("取锁超时的流程改动了对端正在使用的探针触发器")
	}

	if !aiImageRepoProbeFunctionExists(t, fixture.pool) {
		t.Fatalf("取锁超时的流程删除了对端正在使用的探针函数")
	}

	// 计数器不是恒零的假证据：对端正常拆除时必须看到三条语句各发出一次。
	peer.Teardown(t.Errorf)

	if peer.TriggerDropRuns != 1 || peer.FunctionDropRuns != 1 || peer.UnlockAttempts != 1 {
		t.Fatalf(
			"持锁流程拆除时必须各发出一次拆除语句：触发器删除=%d 函数删除=%d 解锁=%d",
			peer.TriggerDropRuns,
			peer.FunctionDropRuns,
			peer.UnlockAttempts,
		)
	}

	if _, stillExists := aiImageRepoProbeTriggerDefinition(t, fixture.pool); stillExists {
		t.Fatalf("持锁流程拆除后不得留下探针触发器")
	}

	if aiImageRepoProbeFunctionExists(t, fixture.pool) {
		t.Fatalf("持锁流程拆除后不得留下探针函数")
	}

	// 没有残留会话锁：本进程拆除后，锁键在限定时间内必须重新可获取。
	// 上限比"另一个进程一次合法持有"更长，因此排队等待是正常的，
	// 只有被永久占住（真正的残留会话锁）才会等到超时。
	if !aiImageRepoProbeLockIsFree(t, fixture.pool) {
		t.Fatalf("拆除后不得残留会话锁")
	}

	// 再次安装探针必须成功：既没有残留会话锁，也没有对端对象残留。
	again, err := startAIImageRepoProbe(
		fixture.pool,
		"t3-probe-again-"+uuid.NewString()+".png",
		aiImageRepoShortCtxTimeout,
	)

	if err != nil {
		again.Teardown(t.Errorf)

		t.Fatalf("拆除后再次安装探针必须成功：%s", describeAIImageRepoProbeError(err))
	}

	t.Cleanup(func() {
		again.Teardown(t.Errorf)
	})

	if !again.LockAcquired {
		t.Fatalf("再次安装探针必须真正取得咨询锁")
	}

	if _, exists := aiImageRepoProbeTriggerDefinition(t, fixture.pool); !exists {
		t.Fatalf("再次安装探针必须留下触发器")
	}

	again.Teardown(t.Errorf)
}

// TestAIImageRepository_CreateRejectsInvalidInputBeforeDatabase 用关闭的连接池证明
// 明显非法的创建输入在访问数据库之前就被拒绝。
func TestAIImageRepository_CreateRejectsInvalidInputBeforeDatabase(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAIImageRepository(pool)

	userID := uuid.NewString()

	cases := []struct {
		name string

		mutate func(input *CreateAIImageInput)
	}{
		{"用户编号为空", func(in *CreateAIImageInput) { in.UserID = "   " }},
		{"用户编号非法", func(in *CreateAIImageInput) { in.UserID = "not-a-uuid" }},
		{"请求编号为空", func(in *CreateAIImageInput) { in.UploadRequestID = "  " }},
		{
			"请求编号超长",
			func(in *CreateAIImageInput) {
				in.UploadRequestID = strings.Repeat("a", 101)
			},
		},
		{"对象键为空", func(in *CreateAIImageInput) { in.ObjectKey = "" }},
		{
			"对象键超长",
			func(in *CreateAIImageInput) {
				in.ObjectKey = strings.Repeat("a", 513)
			},
		},
		{"文件名为空", func(in *CreateAIImageInput) { in.OriginalFilename = "" }},
		{
			"文件名为空白",
			func(in *CreateAIImageInput) { in.OriginalFilename = "   " },
		},
		{
			"文件名超长",
			func(in *CreateAIImageInput) {
				in.OriginalFilename = strings.Repeat("图", 256)
			},
		},
		{"MIME 为 svg", func(in *CreateAIImageInput) { in.MIMEType = "image/svg+xml" }},
		{"MIME 为 html", func(in *CreateAIImageInput) { in.MIMEType = "text/html" }},
		{"MIME 为空", func(in *CreateAIImageInput) { in.MIMEType = "" }},
		{"大小为零", func(in *CreateAIImageInput) { in.SizeBytes = 0 }},
		{"大小为负", func(in *CreateAIImageInput) { in.SizeBytes = -1 }},
		{
			"大小超上限",
			func(in *CreateAIImageInput) { in.SizeBytes = 10485761 },
		},
		{"宽度为零", func(in *CreateAIImageInput) { in.Width = 0 }},
		{"宽度超上限", func(in *CreateAIImageInput) { in.Width = 4097 }},
		{"高度为零", func(in *CreateAIImageInput) { in.Height = 0 }},
		{"高度超上限", func(in *CreateAIImageInput) { in.Height = 4097 }},
		{
			"像素总数超上限",
			func(in *CreateAIImageInput) {
				in.Width = 4096
				in.Height = 4096
			},
		},
		{
			"摘要为空",
			func(in *CreateAIImageInput) { in.SHA256 = nil },
		},
		{
			"摘要过短",
			func(in *CreateAIImageInput) { in.SHA256 = aiImageSchemaSHA256(0x2a)[:31] },
		},
		{
			"摘要过长",
			func(in *CreateAIImageInput) {
				in.SHA256 = append(aiImageSchemaSHA256(0x2a), 0x00)
			},
		},
		{"周期为零", func(in *CreateAIImageInput) { in.UnboundTTL = 0 }},
		{
			"周期为负",
			func(in *CreateAIImageInput) { in.UnboundTTL = -time.Second },
		},
	}

	// 关闭连接池：任何真的访问数据库的路径都会失败，只有"查询前拒绝"才能命中哨兵错误。
	pool.Close()

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			input := aiImageRepoCreateInput(userID, "req-invalid-input")
			testCase.mutate(&input)

			result, err := repo.Create(context.Background(), input)

			if result != nil {
				t.Fatalf("非法输入不得返回结果")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrInvalidAIImageInput,
				"非法创建输入",
			)
		})
	}
}

// aiImageRepoStateRow 返回一条指定状态的夹具行，满足迁移的四状态互斥约束。
//
// 所有生命周期测试都通过它构造起点，避免在测试里重复堆叠状态字段。
func aiImageRepoStateRow(
	userID string,
	requestID string,
	objectKey string,
	status string,
	fixtureTime time.Time,
) aiImageSchemaRow {
	row := aiImageSchemaReadyRow(userID, requestID, objectKey, fixtureTime)
	row.mimeType = "image/png"
	row.sizeBytes = 204800
	row.width = 1280
	row.height = 720
	row.sha256 = aiImageSchemaSHA256(0x2a)

	switch status {
	case model.AIImageStatusReady:

	case model.AIImageStatusDeletePending:
		row.status = status
		row.deleteAfter = aiImageSchemaTimePtr(fixtureTime)
		row.deleteReason = aiImageSchemaStringPtr("用户请求删除")
		row.nextCleanupAt = aiImageSchemaTimePtr(fixtureTime)
		row.version = 2

	case model.AIImageStatusDeleting:
		row.status = status
		row.deleteAfter = aiImageSchemaTimePtr(fixtureTime)
		row.deleteReason = aiImageSchemaStringPtr("用户请求删除")
		row.cleanupAttempts = 1
		row.cleanupLease = aiImageSchemaTimePtr(fixtureTime.Add(time.Hour))
		row.version = 3

	case model.AIImageStatusDeleted:
		row.status = status
		row.objectKey = nil
		row.deleteAfter = aiImageSchemaTimePtr(fixtureTime)
		row.deleteReason = aiImageSchemaStringPtr("用户请求删除")
		row.deletedAt = aiImageSchemaTimePtr(fixtureTime.Add(time.Minute))
		row.version = 4
	}

	return row
}

// requireAIImageRepoOptionalStringEqual 比较两个可空字符串字段。
func requireAIImageRepoOptionalStringEqual(
	t *testing.T,
	actual *string,
	expected *string,
	label string,
) {
	t.Helper()

	switch {
	case actual == nil && expected == nil:
		return

	case actual == nil || expected == nil:
		t.Fatalf("%s：可空字段的空值状态不一致", label)

	case *actual != *expected:
		t.Fatalf("%s：可空字段取值不一致", label)
	}
}

// requireAIImageRepoOptionalTimeEqual 比较两个可空时间字段。
func requireAIImageRepoOptionalTimeEqual(
	t *testing.T,
	actual *time.Time,
	expected *time.Time,
	label string,
) {
	t.Helper()

	switch {
	case actual == nil && expected == nil:
		return

	case actual == nil || expected == nil:
		t.Fatalf("%s：可空时间字段的空值状态不一致", label)

	case !actual.Equal(*expected):
		t.Fatalf("%s：可空时间字段取值不一致", label)
	}
}

// requireAIImageRepoMatchesStored 逐字段比较仓储返回值与数据库真实行。
func requireAIImageRepoMatchesStored(
	t *testing.T,
	image *model.AIImage,
	stored aiImageRepoStored,
	label string,
) {
	t.Helper()

	if image == nil {
		t.Fatalf("%s：返回记录为空", label)
	}

	if image.ID == "" {
		t.Fatalf("%s：返回记录缺少编号", label)
	}

	if image.UserID != stored.userID ||
		image.UploadRequestID != stored.uploadRequestID ||
		image.OriginalFilename != stored.originalFilename ||
		image.MIMEType != stored.mimeType ||
		image.Status != stored.status {

		t.Fatalf("%s：文本字段与数据库真实行不一致", label)
	}

	if image.SizeBytes != stored.sizeBytes ||
		image.Width != stored.width ||
		image.Height != stored.height ||
		image.CleanupAttemptCount != stored.cleanupAttempts ||
		image.Version != stored.version {

		t.Fatalf("%s：数值字段与数据库真实行不一致", label)
	}

	if !bytes.Equal(image.SHA256, stored.sha256) {
		t.Fatalf("%s：内容摘要与数据库真实行不一致", label)
	}

	requireAIImageRepoOptionalStringEqual(t, image.ObjectKey, stored.objectKey, label+" 对象键")
	requireAIImageRepoOptionalStringEqual(t, image.DeleteReason, stored.deleteReason, label+" 删除原因")
	requireAIImageRepoOptionalTimeEqual(t, image.LastEffectiveBoundAt, stored.lastBoundAt, label+" 绑定时间")
	requireAIImageRepoOptionalTimeEqual(t, image.DeleteAfter, stored.deleteAfter, label+" 计划删除时间")
	requireAIImageRepoOptionalTimeEqual(t, image.CleanupLeaseUntil, stored.cleanupLease, label+" 清理租约")
	requireAIImageRepoOptionalTimeEqual(t, image.NextCleanupAt, stored.nextCleanupAt, label+" 下次清理时间")
	requireAIImageRepoOptionalTimeEqual(t, image.DeletedAt, stored.deletedAt, label+" 墓碑时间")

	if !image.ExpiresAt.Equal(stored.expiresAt) ||
		!image.CreatedAt.Equal(stored.createdAt) ||
		!image.UpdatedAt.Equal(stored.updatedAt) {

		t.Fatalf("%s：时间字段与数据库真实行不一致", label)
	}
}

// aiImageRepoCreateOutcome 记录一次并发创建的结果，供主协程统一断言。
type aiImageRepoCreateOutcome struct {
	label string

	fingerprint []byte

	result *CreateAIImageResult

	err error
}

// TestAIImageRepository_CreateConcurrentSameFingerprint 验证同一幂等键、相同指纹的
// 并发创建恰好一行，双方返回同一记录且恰好一方标记为重放。
func TestAIImageRepository_CreateConcurrentSameFingerprint(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	const requestID = "req-concurrent-same"

	start := make(chan struct{})
	outcomes := make(chan aiImageRepoCreateOutcome, 2)

	var waitGroup sync.WaitGroup

	for index := 0; index < 2; index++ {
		waitGroup.Add(1)

		go func(slot int) {
			defer waitGroup.Done()

			input := aiImageRepoCreateInput(fixture.userID, requestID)

			ctx, cancel := context.WithTimeout(
				context.Background(),
				aiImageRepoShortCtxTimeout,
			)
			defer cancel()

			// 两个连接在同一时刻开始写入，靠屏障对齐而不是靠睡眠猜测。
			<-start

			result, err := fixture.repo.Create(ctx, input)

			outcomes <- aiImageRepoCreateOutcome{
				label:       fmt.Sprintf("并发创建第 %d 路", slot),
				fingerprint: input.SHA256,
				result:      result,
				err:         err,
			}
		}(index)
	}

	close(start)

	waitGroup.Wait()
	close(outcomes)

	created := 0
	replayed := 0
	imageIDs := make(map[string]struct{}, 2)

	for outcome := range outcomes {
		requireAIImageRepoNoError(t, outcome.err, outcome.label)

		if outcome.result == nil {
			t.Fatalf("%s：成功路径必须返回结果", outcome.label)
		}

		if outcome.result.Replayed {
			replayed++
		} else {
			created++
		}

		imageIDs[outcome.result.Image.ID] = struct{}{}
	}

	if created != 1 || replayed != 1 {
		t.Fatalf(
			"并发创建应恰好一个新建、一个重放，实际新建=%d 重放=%d",
			created,
			replayed,
		)
	}

	if len(imageIDs) != 1 {
		t.Fatalf("并发创建的返回值必须指向同一行，实际行数=%d", len(imageIDs))
	}

	if count := aiImageRepoCountAIImages(t, fixture.pool, fixture.userID); count != 1 {
		t.Fatalf("并发创建后应恰好一行，实际=%d", count)
	}
}

// TestAIImageRepository_CreateConcurrentDifferentFingerprint 验证同一幂等键、不同指纹
// 的并发创建恰好一方成功，另一方得到上传请求冲突。
func TestAIImageRepository_CreateConcurrentDifferentFingerprint(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	const requestID = "req-concurrent-different"

	start := make(chan struct{})
	outcomes := make(chan aiImageRepoCreateOutcome, 2)

	var waitGroup sync.WaitGroup

	for index := 0; index < 2; index++ {
		waitGroup.Add(1)

		go func(slot int) {
			defer waitGroup.Done()

			input := aiImageRepoCreateInput(fixture.userID, requestID)
			input.SHA256 = aiImageSchemaSHA256(byte(0x40 + slot))

			ctx, cancel := context.WithTimeout(
				context.Background(),
				aiImageRepoShortCtxTimeout,
			)
			defer cancel()

			<-start

			result, err := fixture.repo.Create(ctx, input)

			outcomes <- aiImageRepoCreateOutcome{
				label:       fmt.Sprintf("不同指纹并发第 %d 路", slot),
				fingerprint: input.SHA256,
				result:      result,
				err:         err,
			}
		}(index)
	}

	close(start)

	waitGroup.Wait()
	close(outcomes)

	var winner *aiImageRepoCreateOutcome
	conflicts := 0

	for outcome := range outcomes {
		switch {
		case outcome.err == nil:
			if winner != nil {
				t.Fatalf("不同指纹的并发创建只能有一方成功")
			}

			copied := outcome
			winner = &copied

		default:
			requireAIImageRepoError(
				t,
				outcome.err,
				ErrAIImageUploadRequestConflict,
				outcome.label,
			)

			if outcome.result != nil {
				t.Fatalf("%s：冲突路径不得返回结果", outcome.label)
			}

			conflicts++
		}
	}

	if winner == nil || conflicts != 1 {
		t.Fatalf("不同指纹并发应恰好一方成功、一方冲突，实际冲突=%d", conflicts)
	}

	if count := aiImageRepoCountAIImages(t, fixture.pool, fixture.userID); count != 1 {
		t.Fatalf("不同指纹并发后应恰好一行，实际=%d", count)
	}

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, winner.result.Image.ID)
	if !ok {
		t.Fatalf("数据库中找不到胜出记录")
	}

	if !bytes.Equal(stored.sha256, winner.fingerprint) {
		t.Fatalf("数据库里保留的应是胜出方的指纹")
	}
}

// TestAIImageRepository_GetByIDAllStates 验证所有者按编号读取四种状态。
func TestAIImageRepository_GetByIDAllStates(t *testing.T) {
	states := []string{
		model.AIImageStatusReady,
		model.AIImageStatusDeletePending,
		model.AIImageStatusDeleting,
		model.AIImageStatusDeleted,
	}

	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			row := aiImageRepoStateRow(
				fixture.userID,
				"req-get-"+state,
				"ai-images/fixture-get-"+state+".png",
				state,
				time.Now().Add(-2*time.Hour),
			)

			imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
			requireAIImageRepoNoError(t, err, "插入夹具")

			before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

			image, err := fixture.repo.GetByID(
				context.Background(),
				fixture.userID,
				imageID,
			)
			requireAIImageRepoNoError(t, err, "按编号读取")

			if image.ID != imageID {
				t.Fatalf("返回的记录编号与请求不一致")
			}

			if image.Status != state {
				t.Fatalf("返回的状态应为 %s，实际=%s", state, image.Status)
			}

			stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
			if !ok {
				t.Fatalf("数据库中找不到夹具行")
			}

			requireAIImageRepoMatchesStored(t, image, stored, "按编号读取 "+state)

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				imageID,
				before,
				"读取后夹具行",
			)
		})
	}
}

// TestAIImageRepository_GetByUploadRequestIDTombstone 验证按上传请求编号读取墓碑。
func TestAIImageRepository_GetByUploadRequestIDTombstone(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	const requestID = "req-get-tombstone"

	row := aiImageRepoStateRow(
		fixture.userID,
		requestID,
		"ai-images/fixture-get-tombstone.png",
		model.AIImageStatusDeleted,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入墓碑夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	image, err := fixture.repo.GetByUploadRequestID(
		context.Background(),
		fixture.userID,
		requestID,
	)
	requireAIImageRepoNoError(t, err, "按请求编号读取墓碑")

	if image.ID != imageID {
		t.Fatalf("返回的记录编号与夹具不一致")
	}

	if image.Status != model.AIImageStatusDeleted {
		t.Fatalf("应返回墓碑状态，实际=%s", image.Status)
	}

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	requireAIImageRepoMatchesStored(t, image, stored, "按请求编号读取墓碑")

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		imageID,
		before,
		"按请求编号读取后夹具行",
	)
}

// TestAIImageRepository_GetByIDOwnershipIndistinguishable 验证越权与不存在使用同一个
// 错误，并且都无法读到记录。
func TestAIImageRepository_GetByIDOwnershipIndistinguishable(t *testing.T) {
	fixture := newAIImageRepoFixture(t)
	otherUserID := createAIImageRepoOtherUser(t, fixture.pool)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-ownership",
		"ai-images/fixture-ownership.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入夹具")

	missingImageID := uuid.NewString()

	foreignByID, err := fixture.repo.GetByID(
		context.Background(),
		otherUserID,
		imageID,
	)

	if foreignByID != nil {
		t.Fatalf("越权读取不得返回记录")
	}

	missingByID, err2 := fixture.repo.GetByID(
		context.Background(),
		fixture.userID,
		missingImageID,
	)

	if missingByID != nil {
		t.Fatalf("不存在的编号不得返回记录")
	}

	requireAIImageRepoIndistinguishable(t, err, err2, "越权与不存在的按编号读取")

	foreignByRequest, err3 := fixture.repo.GetByUploadRequestID(
		context.Background(),
		otherUserID,
		"req-ownership",
	)

	if foreignByRequest != nil {
		t.Fatalf("越权按请求编号读取不得返回记录")
	}

	missingByRequest, err4 := fixture.repo.GetByUploadRequestID(
		context.Background(),
		fixture.userID,
		"req-not-exists",
	)

	if missingByRequest != nil {
		t.Fatalf("不存在的请求编号不得返回记录")
	}

	requireAIImageRepoIndistinguishable(
		t,
		err3,
		err4,
		"越权与不存在的按请求编号读取",
	)
}

// TestAIImageRepository_GetRejectsInvalidIdentifierBeforeDatabase 用关闭的连接池证明
// 明显非法的编号在访问数据库之前就被拒绝。
func TestAIImageRepository_GetRejectsInvalidIdentifierBeforeDatabase(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAIImageRepository(pool)

	validUserID := uuid.NewString()
	validImageID := uuid.NewString()

	cases := []struct {
		name string

		call func() error
	}{
		{
			"按编号读取：用户编号为空",
			func() error {
				_, err := repo.GetByID(context.Background(), "  ", validImageID)
				return err
			},
		},
		{
			"按编号读取：用户编号非法",
			func() error {
				_, err := repo.GetByID(context.Background(), "not-a-uuid", validImageID)
				return err
			},
		},
		{
			"按编号读取：图片编号为空",
			func() error {
				_, err := repo.GetByID(context.Background(), validUserID, "")
				return err
			},
		},
		{
			"按编号读取：图片编号非法",
			func() error {
				_, err := repo.GetByID(context.Background(), validUserID, "not-a-uuid")
				return err
			},
		},
		{
			"按请求编号读取：用户编号非法",
			func() error {
				_, err := repo.GetByUploadRequestID(context.Background(), "x", "req")
				return err
			},
		},
		{
			"按请求编号读取：请求编号为空",
			func() error {
				_, err := repo.GetByUploadRequestID(context.Background(), validUserID, "   ")
				return err
			},
		},
		{
			"按请求编号读取：请求编号超长",
			func() error {
				_, err := repo.GetByUploadRequestID(
					context.Background(),
					validUserID,
					strings.Repeat("a", 101),
				)
				return err
			},
		},
	}

	pool.Close()

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			requireAIImageRepoError(
				t,
				testCase.call(),
				ErrInvalidAIImageInput,
				testCase.name,
			)
		})
	}
}

// TestAIImageRepository_ScheduleDeletionReady 验证未引用的 ready 图片进入延迟删除。
func TestAIImageRepository_ScheduleDeletionReady(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-schedule-ready",
		"ai-images/fixture-schedule-ready.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 ready 夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	const deleteDelay = 24 * time.Hour

	start := aiImageRepoDBTime(t, fixture.pool)

	result, err := fixture.repo.ScheduleDeletion(
		context.Background(),
		fixture.userID,
		imageID,
		"  用户请求删除  ",
		deleteDelay,
	)

	finish := aiImageRepoDBTime(t, fixture.pool)
	requireAIImageRepoNoError(t, err, "排队删除")

	if result.Replayed {
		t.Fatalf("首次排队不得标记为重放")
	}

	if result.Image.ID != imageID {
		t.Fatalf("返回的记录编号与请求不一致")
	}

	if result.Image.Status != model.AIImageStatusDeletePending {
		t.Fatalf("排队后的状态应为 delete_pending，实际=%s", result.Image.Status)
	}

	if result.Image.DeleteReason == nil ||
		*result.Image.DeleteReason != "用户请求删除" {

		t.Fatalf("删除原因没有按去空白后的取值写入")
	}

	if result.Image.DeleteAfter == nil || result.Image.NextCleanupAt == nil {
		t.Fatalf("排队后两个到期时间都必须非空")
	}

	if !result.Image.DeleteAfter.Equal(*result.Image.NextCleanupAt) {
		t.Fatalf("两个到期时间必须来自同一次数据库观察")
	}

	requireAIImageRepoBetween(
		t,
		*result.Image.DeleteAfter,
		start.Add(deleteDelay),
		finish.Add(deleteDelay),
		"delete_after",
	)

	if result.Image.CleanupLeaseUntil != nil {
		t.Fatalf("排队阶段不得持有清理租约")
	}

	if result.Image.Version != beforeStored.version+1 {
		t.Fatalf(
			"排队后的版本应为 %d，实际=%d",
			beforeStored.version+1,
			result.Image.Version,
		)
	}

	if !result.Image.UpdatedAt.After(beforeStored.updatedAt) {
		t.Fatalf("更新时间必须严格单调推进")
	}

	requireAIImageRepoBetween(t, result.Image.UpdatedAt, start, finish, "updated_at")

	if !result.Image.CreatedAt.Equal(beforeStored.createdAt) ||
		!result.Image.ExpiresAt.Equal(beforeStored.expiresAt) {

		t.Fatalf("排队不得改动创建时间与到期时间")
	}

	requireAIImageRepoRowChangedOnly(
		t,
		fixture.pool,
		imageID,
		before,
		[]string{
			"status",
			"delete_after",
			"delete_reason",
			"next_cleanup_at",
			"updated_at",
			"version",
		},
		"排队删除后的行",
	)

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	requireAIImageRepoMatchesStored(t, &result.Image, stored, "排队删除返回")
}

// TestAIImageRepository_ScheduleDeletionInUse 验证已被消息引用的图片不能被排队删除。
func TestAIImageRepository_ScheduleDeletionInUse(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-schedule-in-use",
		"ai-images/fixture-schedule-in-use.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 ready 夹具")

	messageID := createAIImageSchemaUserMessage(
		t,
		fixture.pool,
		fixture.conversationID,
		1,
	)

	err = insertAIImageSchemaLink(t, fixture.pool, messageID, imageID, 1)
	requireAIImageRepoNoError(t, err, "插入消息图片引用")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	result, err := fixture.repo.ScheduleDeletion(
		context.Background(),
		fixture.userID,
		imageID,
		"用户请求删除",
		24*time.Hour,
	)

	if result != nil {
		t.Fatalf("被引用的图片不得返回排队结果")
	}

	requireAIImageRepoError(t, err, ErrAIImageInUse, "被引用图片排队删除")

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		imageID,
		before,
		"被引用图片的原行",
	)
}

// TestAIImageRepository_ScheduleDeletionReplayStates 验证三个非 ready 状态下的重复
// 调用都是幂等重放，不重写任何字段。
func TestAIImageRepository_ScheduleDeletionReplayStates(t *testing.T) {
	states := []string{
		model.AIImageStatusDeletePending,
		model.AIImageStatusDeleting,
		model.AIImageStatusDeleted,
	}

	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			row := aiImageRepoStateRow(
				fixture.userID,
				"req-schedule-replay-"+state,
				"ai-images/fixture-schedule-replay-"+state+".png",
				state,
				time.Now().Add(-2*time.Hour),
			)

			imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
			requireAIImageRepoNoError(t, err, "插入夹具")

			before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

			// 使用不同的原因与周期，证明重放路径不会重写这些字段。
			result, err := fixture.repo.ScheduleDeletion(
				context.Background(),
				fixture.userID,
				imageID,
				"另一个删除原因",
				48*time.Hour,
			)
			requireAIImageRepoNoError(t, err, "重复排队")

			if !result.Replayed {
				t.Fatalf("非 ready 状态的重复排队必须标记为重放")
			}

			if result.Image.ID != imageID || result.Image.Status != state {
				t.Fatalf("重放必须返回原行与原状态")
			}

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				imageID,
				before,
				"重复排队后的行",
			)
		})
	}
}

// TestAIImageRepository_ScheduleDeletionNotFound 验证越权与不存在不可区分。
func TestAIImageRepository_ScheduleDeletionNotFound(t *testing.T) {
	fixture := newAIImageRepoFixture(t)
	otherUserID := createAIImageRepoOtherUser(t, fixture.pool)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-schedule-foreign",
		"ai-images/fixture-schedule-foreign.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	foreignResult, foreignErr := fixture.repo.ScheduleDeletion(
		context.Background(),
		otherUserID,
		imageID,
		"用户请求删除",
		24*time.Hour,
	)

	if foreignResult != nil {
		t.Fatalf("越权排队不得返回结果")
	}

	missingResult, missingErr := fixture.repo.ScheduleDeletion(
		context.Background(),
		fixture.userID,
		uuid.NewString(),
		"用户请求删除",
		24*time.Hour,
	)

	if missingResult != nil {
		t.Fatalf("不存在的图片不得返回结果")
	}

	requireAIImageRepoIndistinguishable(
		t,
		foreignErr,
		missingErr,
		"越权与不存在的排队删除",
	)

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		imageID,
		before,
		"越权排队后的原行",
	)
}

// TestAIImageRepository_ScheduleDeletionRejectsInvalidInputBeforeDatabase 用关闭的
// 连接池证明非法排队输入在访问数据库之前就被拒绝。
func TestAIImageRepository_ScheduleDeletionRejectsInvalidInputBeforeDatabase(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAIImageRepository(pool)

	validUserID := uuid.NewString()
	validImageID := uuid.NewString()

	cases := []struct {
		name string

		userID string

		imageID string

		reason string

		delay time.Duration
	}{
		{
			"用户编号非法",
			"not-a-uuid",
			validImageID,
			"用户请求删除",
			24 * time.Hour,
		},
		{
			"图片编号为空",
			validUserID,
			"   ",
			"用户请求删除",
			24 * time.Hour,
		},
		{
			"图片编号非法",
			validUserID,
			"not-a-uuid",
			"用户请求删除",
			24 * time.Hour,
		},
		{
			"原因为空",
			validUserID,
			validImageID,
			"",
			24 * time.Hour,
		},
		{
			"原因为空白",
			validUserID,
			validImageID,
			"    ",
			24 * time.Hour,
		},
		{
			"原因超长",
			validUserID,
			validImageID,
			strings.Repeat("因", 101),
			24 * time.Hour,
		},
		{
			"周期为零",
			validUserID,
			validImageID,
			"用户请求删除",
			0,
		},
		{
			"周期为负",
			validUserID,
			validImageID,
			"用户请求删除",
			-time.Second,
		},
	}

	pool.Close()

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := repo.ScheduleDeletion(
				context.Background(),
				testCase.userID,
				testCase.imageID,
				testCase.reason,
				testCase.delay,
			)

			if result != nil {
				t.Fatalf("非法输入不得返回结果")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrInvalidAIImageInput,
				testCase.name,
			)
		})
	}
}

// TestAIImageRepository_ScheduleDeletionConcurrentReplay 验证两个连接并发排队同一
// 图片时只推进一次版本，另一方得到重放结果。
func TestAIImageRepository_ScheduleDeletionConcurrentReplay(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-schedule-concurrent",
		"ai-images/fixture-schedule-concurrent.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 ready 夹具")

	beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	type scheduleOutcome struct {
		label string

		result *ScheduleAIImageDeletionResult

		err error
	}

	start := make(chan struct{})
	outcomes := make(chan scheduleOutcome, 2)

	var waitGroup sync.WaitGroup

	for index := 0; index < 2; index++ {
		waitGroup.Add(1)

		go func(slot int) {
			defer waitGroup.Done()

			ctx, cancel := context.WithTimeout(
				context.Background(),
				aiImageRepoShortCtxTimeout,
			)
			defer cancel()

			<-start

			result, err := fixture.repo.ScheduleDeletion(
				ctx,
				fixture.userID,
				imageID,
				"用户请求删除",
				24*time.Hour,
			)

			outcomes <- scheduleOutcome{
				label:  fmt.Sprintf("并发排队第 %d 路", slot),
				result: result,
				err:    err,
			}
		}(index)
	}

	close(start)

	waitGroup.Wait()
	close(outcomes)

	created := 0
	replayed := 0
	versions := make(map[int]struct{}, 2)

	for outcome := range outcomes {
		requireAIImageRepoNoError(t, outcome.err, outcome.label)

		if outcome.result == nil {
			t.Fatalf("%s：成功路径必须返回结果", outcome.label)
		}

		if outcome.result.Replayed {
			replayed++
		} else {
			created++
		}

		versions[outcome.result.Image.Version] = struct{}{}
	}

	if created != 1 || replayed != 1 {
		t.Fatalf(
			"并发排队应恰好一次推进、一次重放，实际推进=%d 重放=%d",
			created,
			replayed,
		)
	}

	if len(versions) != 1 {
		t.Fatalf("并发排队后双方应看到同一个版本，实际版本数=%d", len(versions))
	}

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	if stored.status != model.AIImageStatusDeletePending {
		t.Fatalf("并发排队后的状态应为 delete_pending，实际=%s", stored.status)
	}

	if stored.version != beforeStored.version+1 {
		t.Fatalf(
			"并发排队只能推进一次版本，期望=%d 实际=%d",
			beforeStored.version+1,
			stored.version,
		)
	}
}

// TestAIImageRepository_BeginDeletionNotDue 验证未到清理时间不能开始删除。
func TestAIImageRepository_BeginDeletionNotDue(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	fixtureTime := time.Now().Add(-2 * time.Hour)
	row := aiImageRepoStateRow(
		fixture.userID,
		"req-begin-not-due",
		"ai-images/fixture-begin-not-due.png",
		model.AIImageStatusDeletePending,
		fixtureTime,
	)

	// 两个到期时间都在未来：记录还在延迟期内。
	future := time.Now().Add(time.Hour)
	row.deleteAfter = aiImageSchemaTimePtr(future)
	row.nextCleanupAt = aiImageSchemaTimePtr(future)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 delete_pending 夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	result, err := fixture.repo.BeginDeletion(
		context.Background(),
		imageID,
		time.Hour,
	)

	if result != nil {
		t.Fatalf("未到清理时间不得返回结果")
	}

	requireAIImageRepoError(t, err, ErrAIImageCleanupNotDue, "未到清理时间")

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		imageID,
		before,
		"未到清理时间后的行",
	)
}

// TestAIImageRepository_BeginDeletionRequiresBothDueTimes 验证延迟删除期限与下一次
// 清理时间必须同时到达，任一未到都不能开始删除。
func TestAIImageRepository_BeginDeletionRequiresBothDueTimes(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	future := time.Now().Add(time.Hour)

	cases := []struct {
		name string

		deleteAfter *time.Time

		nextCleanupAt *time.Time
	}{
		{"只有延迟期限到期", aiImageSchemaTimePtr(past), aiImageSchemaTimePtr(future)},
		{"只有清理时间到期", aiImageSchemaTimePtr(future), aiImageSchemaTimePtr(past)},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			row := aiImageRepoStateRow(
				fixture.userID,
				"req-begin-both-due",
				"ai-images/fixture-begin-both-due.png",
				model.AIImageStatusDeletePending,
				time.Now().Add(-2*time.Hour),
			)
			row.deleteAfter = testCase.deleteAfter
			row.nextCleanupAt = testCase.nextCleanupAt

			imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
			requireAIImageRepoNoError(t, err, "插入 delete_pending 夹具")

			before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

			result, err := fixture.repo.BeginDeletion(
				context.Background(),
				imageID,
				time.Hour,
			)

			if result != nil {
				t.Fatalf("未同时到期不得返回结果")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrAIImageCleanupNotDue,
				testCase.name,
			)

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				imageID,
				before,
				testCase.name+"后的行",
			)
		})
	}
}

// TestAIImageRepository_BeginDeletionDue 验证到期的记录进入 deleting 并领取租约。
func TestAIImageRepository_BeginDeletionDue(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-begin-due",
		"ai-images/fixture-begin-due.png",
		model.AIImageStatusDeletePending,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 delete_pending 夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	const leaseTTL = time.Hour

	start := aiImageRepoDBTime(t, fixture.pool)

	result, err := fixture.repo.BeginDeletion(
		context.Background(),
		imageID,
		leaseTTL,
	)

	finish := aiImageRepoDBTime(t, fixture.pool)
	requireAIImageRepoNoError(t, err, "到期开始删除")

	if result.Status != model.AIImageStatusDeleting {
		t.Fatalf("开始删除后的状态应为 deleting，实际=%s", result.Status)
	}

	if result.NextCleanupAt != nil {
		t.Fatalf("开始删除后必须清空下次清理时间")
	}

	requireAIImageRepoPtrBetween(
		t,
		result.CleanupLeaseUntil,
		start.Add(leaseTTL),
		finish.Add(leaseTTL),
		"cleanup_lease_until",
	)

	if result.CleanupAttemptCount != beforeStored.cleanupAttempts+1 {
		t.Fatalf(
			"清理尝试次数应为 %d，实际=%d",
			beforeStored.cleanupAttempts+1,
			result.CleanupAttemptCount,
		)
	}

	if result.Version != beforeStored.version+1 {
		t.Fatalf(
			"版本应为 %d，实际=%d",
			beforeStored.version+1,
			result.Version,
		)
	}

	if !result.UpdatedAt.After(beforeStored.updatedAt) {
		t.Fatalf("更新时间必须严格单调推进")
	}

	requireAIImageRepoBetween(t, result.UpdatedAt, start, finish, "updated_at")

	requireAIImageRepoOptionalTimeEqual(
		t,
		result.DeleteAfter,
		beforeStored.deleteAfter,
		"开始删除不得改动计划删除时间",
	)

	requireAIImageRepoOptionalStringEqual(
		t,
		result.DeleteReason,
		beforeStored.deleteReason,
		"开始删除不得改动删除原因",
	)

	requireAIImageRepoRowChangedOnly(
		t,
		fixture.pool,
		imageID,
		before,
		[]string{
			"status",
			"cleanup_attempt_count",
			"cleanup_lease_until",
			"next_cleanup_at",
			"updated_at",
			"version",
		},
		"开始删除后的行",
	)

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	requireAIImageRepoMatchesStored(t, result, stored, "开始删除返回")
}

// TestAIImageRepository_BeginDeletionStateConflict 验证非 delete_pending 状态返回状态冲突。
func TestAIImageRepository_BeginDeletionStateConflict(t *testing.T) {
	states := []string{
		model.AIImageStatusReady,
		model.AIImageStatusDeleting,
		model.AIImageStatusDeleted,
	}

	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			row := aiImageRepoStateRow(
				fixture.userID,
				"req-begin-conflict-"+state,
				"ai-images/fixture-begin-conflict-"+state+".png",
				state,
				time.Now().Add(-2*time.Hour),
			)

			imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
			requireAIImageRepoNoError(t, err, "插入夹具")

			before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

			result, err := fixture.repo.BeginDeletion(
				context.Background(),
				imageID,
				time.Hour,
			)

			if result != nil {
				t.Fatalf("%s 状态不得返回结果", state)
			}

			requireAIImageRepoError(
				t,
				err,
				ErrAIImageStateConflict,
				state+" 开始删除",
			)

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				imageID,
				before,
				state+" 状态下的行",
			)
		})
	}
}

// TestAIImageRepository_CompleteDeletion 验证匹配版本的 deleting 记录进入墓碑。
func TestAIImageRepository_CompleteDeletion(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-complete-deletion",
		"ai-images/fixture-complete-deletion.png",
		model.AIImageStatusDeleting,
		aiImageRepoDBTime(t, fixture.pool).Add(-10*time.Minute),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 deleting 夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	start := aiImageRepoDBTime(t, fixture.pool)

	result, err := fixture.repo.CompleteDeletion(
		context.Background(),
		imageID,
		beforeStored.version,
	)

	finish := aiImageRepoDBTime(t, fixture.pool)
	requireAIImageRepoNoError(t, err, "完成删除")

	if result.Status != model.AIImageStatusDeleted {
		t.Fatalf("完成删除后的状态应为 deleted，实际=%s", result.Status)
	}

	if result.ObjectKey != nil {
		t.Fatalf("墓碑必须清空对象键")
	}

	if result.CleanupLeaseUntil != nil {
		t.Fatalf("墓碑必须清空清理租约")
	}

	requireAIImageRepoPtrBetween(t, result.DeletedAt, start, finish, "deleted_at")

	if result.Version != beforeStored.version+1 {
		t.Fatalf(
			"版本应为 %d，实际=%d",
			beforeStored.version+1,
			result.Version,
		)
	}

	if !result.UpdatedAt.After(beforeStored.updatedAt) {
		t.Fatalf("更新时间必须严格单调推进")
	}

	// 墓碑保留上传幂等键与展示元数据，删除事实也继续保留。
	if result.UploadRequestID != beforeStored.uploadRequestID {
		t.Fatalf("墓碑必须保留上传幂等键")
	}

	if result.OriginalFilename != beforeStored.originalFilename ||
		result.MIMEType != beforeStored.mimeType ||
		result.SizeBytes != beforeStored.sizeBytes {

		t.Fatalf("墓碑必须保留展示元数据")
	}

	if !bytes.Equal(result.SHA256, beforeStored.sha256) {
		t.Fatalf("墓碑必须保留内容摘要")
	}

	requireAIImageRepoOptionalTimeEqual(
		t,
		result.DeleteAfter,
		beforeStored.deleteAfter,
		"墓碑必须保留计划删除时间",
	)

	requireAIImageRepoOptionalStringEqual(
		t,
		result.DeleteReason,
		beforeStored.deleteReason,
		"墓碑必须保留删除原因",
	)

	requireAIImageRepoRowChangedOnly(
		t,
		fixture.pool,
		imageID,
		before,
		[]string{
			"status",
			"object_key",
			"cleanup_lease_until",
			"updated_at",
			"deleted_at",
			"version",
		},
		"完成删除后的行",
	)

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	requireAIImageRepoMatchesStored(t, result, stored, "完成删除返回")
}

// TestAIImageRepository_CompleteDeletionVersionMismatch 验证版本不符不能完成删除。
func TestAIImageRepository_CompleteDeletionVersionMismatch(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-complete-mismatch",
		"ai-images/fixture-complete-mismatch.png",
		model.AIImageStatusDeleting,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 deleting 夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	result, err := fixture.repo.CompleteDeletion(
		context.Background(),
		imageID,
		beforeStored.version-1,
	)

	if result != nil {
		t.Fatalf("版本不符不得返回结果")
	}

	requireAIImageRepoError(t, err, ErrAIImageStateConflict, "版本不符完成删除")

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		imageID,
		before,
		"版本不符后的行",
	)
}

// TestAIImageRepository_CompleteDeletionAlreadyDeleted 验证已是墓碑时原样幂等返回，
// 且判断顺序在版本比较之前：任何期望版本都必须返回同一墓碑。
func TestAIImageRepository_CompleteDeletionAlreadyDeleted(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-complete-tombstone",
		"ai-images/fixture-complete-tombstone.png",
		model.AIImageStatusDeleted,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入墓碑夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	versions := []int{1, stored.version, stored.version + 100}

	for _, expectedVersion := range versions {
		result, err := fixture.repo.CompleteDeletion(
			context.Background(),
			imageID,
			expectedVersion,
		)
		requireAIImageRepoNoError(t, err, "重复完成删除")

		if result.Status != model.AIImageStatusDeleted {
			t.Fatalf("重复完成必须返回墓碑状态")
		}

		if result.Version != stored.version {
			t.Fatalf(
				"重复完成不得推进版本，期望=%d 实际=%d",
				stored.version,
				result.Version,
			)
		}

		requireAIImageRepoMatchesStored(t, result, stored, "重复完成返回")
	}

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		imageID,
		before,
		"重复完成后的墓碑行",
	)
}

// TestAIImageRepository_CompleteDeletionStateConflict 验证其它状态与不存在编号的处理。
func TestAIImageRepository_CompleteDeletionStateConflict(t *testing.T) {
	states := []string{
		model.AIImageStatusReady,
		model.AIImageStatusDeletePending,
	}

	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			row := aiImageRepoStateRow(
				fixture.userID,
				"req-complete-conflict-"+state,
				"ai-images/fixture-complete-conflict-"+state+".png",
				state,
				time.Now().Add(-2*time.Hour),
			)

			imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
			requireAIImageRepoNoError(t, err, "插入夹具")

			before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

			result, err := fixture.repo.CompleteDeletion(
				context.Background(),
				imageID,
				row.version,
			)

			if result != nil {
				t.Fatalf("%s 状态不得返回结果", state)
			}

			requireAIImageRepoError(
				t,
				err,
				ErrAIImageStateConflict,
				state+" 完成删除",
			)

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				imageID,
				before,
				state+" 状态下的行",
			)
		})
	}

	t.Run("不存在编号", func(t *testing.T) {
		fixture := newAIImageRepoFixture(t)

		result, err := fixture.repo.CompleteDeletion(
			context.Background(),
			uuid.NewString(),
			1,
		)

		if result != nil {
			t.Fatalf("不存在的编号不得返回结果")
		}

		requireAIImageRepoError(t, err, ErrAIImageNotFound, "不存在编号完成删除")
	})
}

// TestAIImageRepository_StatePrimitivesRejectInvalidInputBeforeDatabase 用关闭的连接池
// 证明两个单行状态原语的非法输入在访问数据库之前就被拒绝。
func TestAIImageRepository_StatePrimitivesRejectInvalidInputBeforeDatabase(t *testing.T) {
	pool := setupTestDB(t)
	repo := NewAIImageRepository(pool)

	validImageID := uuid.NewString()

	cases := []struct {
		name string

		call func() error
	}{
		{
			"开始删除：编号非法",
			func() error {
				_, err := repo.BeginDeletion(context.Background(), "not-a-uuid", time.Hour)
				return err
			},
		},
		{
			"开始删除：编号为空",
			func() error {
				_, err := repo.BeginDeletion(context.Background(), "   ", time.Hour)
				return err
			},
		},
		{
			"开始删除：租约为零",
			func() error {
				_, err := repo.BeginDeletion(context.Background(), validImageID, 0)
				return err
			},
		},
		{
			"开始删除：租约为负",
			func() error {
				_, err := repo.BeginDeletion(context.Background(), validImageID, -time.Second)
				return err
			},
		},
		{
			"完成删除：编号非法",
			func() error {
				_, err := repo.CompleteDeletion(context.Background(), "not-a-uuid", 1)
				return err
			},
		},
		{
			"完成删除：编号为空",
			func() error {
				_, err := repo.CompleteDeletion(context.Background(), "   ", 1)
				return err
			},
		},
		{
			"完成删除：版本为零",
			func() error {
				_, err := repo.CompleteDeletion(context.Background(), validImageID, 0)
				return err
			},
		},
		{
			"完成删除：版本为负",
			func() error {
				_, err := repo.CompleteDeletion(context.Background(), validImageID, -1)
				return err
			},
		},
	}

	pool.Close()

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			requireAIImageRepoError(
				t,
				testCase.call(),
				ErrInvalidAIImageInput,
				testCase.name,
			)
		})
	}
}

// aiImageRepoInsertReadyImages 插入 count 张 ready 图片并返回编号。
func aiImageRepoInsertReadyImages(
	t *testing.T,
	fixture aiImageRepoFixture,
	prefix string,
	count int,
) []string {
	t.Helper()

	imageIDs := make([]string, 0, count)

	for index := 0; index < count; index++ {
		row := aiImageRepoStateRow(
			fixture.userID,
			fmt.Sprintf("%s-%d", prefix, index),
			fmt.Sprintf("ai-images/%s-%d.png", prefix, index),
			model.AIImageStatusReady,
			time.Now().Add(-2*time.Hour),
		)

		imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
		requireAIImageRepoNoError(
			t,
			err,
			fmt.Sprintf("插入第 %d 张 ready 图片", index),
		)

		imageIDs = append(imageIDs, imageID)
	}

	return imageIDs
}

// aiImageRepoReverseIDs 返回按编号升序排列后再倒序的编号列表。
//
// 用于让"输入顺序"与"加锁顺序"必然不同，从而检验返回顺序来自调用方输入。
func aiImageRepoReverseIDs(
	imageIDs []string,
) []string {
	ascending := make([]string, len(imageIDs))
	copy(ascending, imageIDs)
	sort.Strings(ascending)

	reversed := make([]string, 0, len(ascending))
	for index := len(ascending) - 1; index >= 0; index-- {
		reversed = append(reversed, ascending[index])
	}

	return reversed
}

// requireAIImageRepoIDsEqual 断言两组编号逐位相等。
func requireAIImageRepoIDsEqual(
	t *testing.T,
	actual []string,
	expected []string,
	label string,
) {
	t.Helper()

	if len(actual) != len(expected) {
		t.Fatalf("%s：编号数量不一致，期望=%d 实际=%d", label, len(expected), len(actual))
	}

	for index := range expected {
		if actual[index] != expected[index] {
			t.Fatalf("%s：第 %d 个编号不一致", label, index+1)
		}
	}
}

// TestAIImageRepository_BindingExtendsOneToThreeImages 验证 1～3 张图片的绑定延期。
func TestAIImageRepository_BindingExtendsOneToThreeImages(t *testing.T) {
	const boundTTL = 48 * time.Hour

	for _, count := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("%d 张图片", count), func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			imageIDs := aiImageRepoInsertReadyImages(
				t,
				fixture,
				fmt.Sprintf("req-binding-%d", count),
				count,
			)

			// 输入顺序与编号升序相反：返回顺序必须恢复成输入顺序，加锁顺序必须仍为升序。
			inputOrder := aiImageRepoReverseIDs(imageIDs)

			before := make(map[string][]string, count)
			for _, imageID := range imageIDs {
				before[imageID] = aiImageRepoRowSnapshot(t, fixture.pool, imageID)
			}

			start := aiImageRepoDBTime(t, fixture.pool)

			tx, err := fixture.pool.Begin(context.Background())
			requireAIImageRepoNoError(t, err, "开启绑定事务")
			t.Cleanup(func() {
				// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
				_ = tx.Rollback(context.Background())
			})

			bound, err := lockAndExtendAIImagesForBinding(
				context.Background(),
				tx,
				fixture.userID,
				inputOrder,
				boundTTL,
			)
			requireAIImageRepoNoError(t, err, "绑定延期")

			requireAIImageRepoNoError(t, tx.Commit(context.Background()), "提交绑定事务")

			finish := aiImageRepoDBTime(t, fixture.pool)

			if len(bound) != count {
				t.Fatalf("返回记录数应为 %d，实际=%d", count, len(bound))
			}

			returnedIDs := make([]string, 0, count)
			for _, image := range bound {
				returnedIDs = append(returnedIDs, image.ID)
			}

			requireAIImageRepoIDsEqual(t, returnedIDs, inputOrder, "绑定返回顺序")

			var observation *time.Time

			for _, image := range bound {
				if image.LastEffectiveBoundAt == nil {
					t.Fatalf("绑定后必须写入有效绑定时间")
				}

				requireAIImageRepoBetween(
					t,
					*image.LastEffectiveBoundAt,
					start,
					finish,
					"last_effective_bound_at",
				)

				// 一次绑定动作只观察一次数据库时间，全部图片必须共用同一个值。
				if observation == nil {
					observation = image.LastEffectiveBoundAt
				} else if !observation.Equal(*image.LastEffectiveBoundAt) {
					t.Fatalf("同一批绑定的有效绑定时间必须完全相同")
				}

				if image.ExpiresAt.Sub(*image.LastEffectiveBoundAt) != boundTTL {
					t.Fatalf("延期后的到期时间应等于绑定时间加绑定周期")
				}

				if image.Status != model.AIImageStatusReady {
					t.Fatalf("绑定不得改变状态")
				}
			}

			for _, imageID := range imageIDs {
				requireAIImageRepoRowChangedOnly(
					t,
					fixture.pool,
					imageID,
					before[imageID],
					[]string{
						"last_effective_bound_at",
						"expires_at",
						"updated_at",
						"version",
					},
					"绑定延期后的行",
				)
			}
		})
	}
}

// TestAIImageRepository_BindingDoesNotReorderCallerSlice 验证绑定函数不会原地排序调用方切片。
func TestAIImageRepository_BindingDoesNotReorderCallerSlice(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	imageIDs := aiImageRepoInsertReadyImages(t, fixture, "req-binding-copy", 3)
	inputOrder := aiImageRepoReverseIDs(imageIDs)

	callerSlice := make([]string, len(inputOrder))
	copy(callerSlice, inputOrder)

	tx, err := fixture.pool.Begin(context.Background())
	requireAIImageRepoNoError(t, err, "开启绑定事务")
	t.Cleanup(func() {
		// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
		_ = tx.Rollback(context.Background())
	})

	_, err = lockAndExtendAIImagesForBinding(
		context.Background(),
		tx,
		fixture.userID,
		callerSlice,
		48*time.Hour,
	)
	requireAIImageRepoNoError(t, err, "绑定延期")

	requireAIImageRepoNoError(t, tx.Commit(context.Background()), "提交绑定事务")

	if !reflect.DeepEqual(callerSlice, inputOrder) {
		t.Fatalf("绑定函数不得原地修改调用方切片")
	}
}

// TestAIImageRepository_BindingKeepsLaterExpiry 验证已有更晚的到期时间不会被缩短。
func TestAIImageRepository_BindingKeepsLaterExpiry(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	imageIDs := aiImageRepoInsertReadyImages(t, fixture, "req-binding-keep", 1)
	imageID := imageIDs[0]

	beforeStored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	start := aiImageRepoDBTime(t, fixture.pool)

	tx, err := fixture.pool.Begin(context.Background())
	requireAIImageRepoNoError(t, err, "开启绑定事务")
	t.Cleanup(func() {
		// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
		_ = tx.Rollback(context.Background())
	})

	bound, err := lockAndExtendAIImagesForBinding(
		context.Background(),
		tx,
		fixture.userID,
		imageIDs,
		time.Hour,
	)
	requireAIImageRepoNoError(t, err, "绑定延期")

	finish := aiImageRepoDBTime(t, fixture.pool)

	requireAIImageRepoNoError(t, tx.Commit(context.Background()), "提交绑定事务")

	if !bound[0].ExpiresAt.Equal(beforeStored.expiresAt) {
		t.Fatalf("绑定不得缩短已有的更晚到期时间")
	}

	requireAIImageRepoPtrBetween(
		t,
		bound[0].LastEffectiveBoundAt,
		start,
		finish,
		"last_effective_bound_at",
	)

	if bound[0].Version != beforeStored.version+1 {
		t.Fatalf(
			"绑定必须推进版本，期望=%d 实际=%d",
			beforeStored.version+1,
			bound[0].Version,
		)
	}
}

// aiImageRepoTightenExpiry 把一行 ready 图片的到期时间收窄到距数据库当前时间仅
// marginMilliseconds 毫秒，用来让"本次延期必须覆盖旧值"这个前提成立。
func aiImageRepoTightenExpiry(
	t *testing.T,
	pool *pgxpool.Pool,
	imageID string,
	marginMilliseconds int64,
) {
	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE ai_images
		SET expires_at = clock_timestamp() + ($2::bigint * INTERVAL '1 millisecond')
		WHERE id = $1::uuid
		`,
		imageID,
		marginMilliseconds,
	)
	if err != nil {
		t.Fatalf("收窄到期时间失败：%s", describeAIImageSchemaError(err))
	}
}

// TestAIImageRepository_BindingCeilingTTL 验证绑定延期落库的到期时间是取整后的毫秒周期。
//
// 延期用 GREATEST 保持到期时间只增不减，所以只有"本次延期更大"时才能在数据库里观察到
// 取整结果：最大周期必然覆盖旧值；不足 1 毫秒的周期无法在延期路径上被观察到（旧值更大
// 时会被保留），那一侧由创建路径与取整函数的单元测试覆盖。
func TestAIImageRepository_BindingCeilingTTL(t *testing.T) {
	cases := []struct {
		name               string
		boundTTL           time.Duration
		interval           string
		expiryMarginMillis int64
	}{
		{
			name:               "1 秒加 1 纳秒向上取整为 1001 毫秒",
			boundTTL:           time.Second + time.Nanosecond,
			interval:           "1001 milliseconds",
			expiryMarginMillis: 500,
		},
		{
			name:     "最大周期向上取整不溢出",
			boundTTL: time.Duration(math.MaxInt64),
			interval: "9223372036855 milliseconds",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			imageIDs := aiImageRepoInsertReadyImages(
				t,
				fixture,
				"req-binding-ceiling",
				1,
			)

			if testCase.expiryMarginMillis > 0 {
				aiImageRepoTightenExpiry(
					t,
					fixture.pool,
					imageIDs[0],
					testCase.expiryMarginMillis,
				)
			}

			tx, err := fixture.pool.Begin(context.Background())
			requireAIImageRepoNoError(t, err, "开启绑定事务")
			t.Cleanup(func() {
				// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
				_ = tx.Rollback(context.Background())
			})

			bound, err := lockAndExtendAIImagesForBinding(
				context.Background(),
				tx,
				fixture.userID,
				imageIDs,
				testCase.boundTTL,
			)
			requireAIImageRepoNoError(t, err, "绑定延期")

			requireAIImageRepoNoError(
				t,
				tx.Commit(context.Background()),
				"提交绑定事务",
			)

			if len(bound) != 1 {
				t.Fatalf("返回记录数应为 1，实际=%d", len(bound))
			}

			if bound[0].LastEffectiveBoundAt == nil {
				t.Fatalf("绑定后必须写入有效绑定时间")
			}

			var intervalMatches bool
			var expiresAfterCreated bool

			err = fixture.pool.QueryRow(
				context.Background(),
				`
				SELECT
					(expires_at - last_effective_bound_at) = ($2::text)::interval,
					expires_at > created_at
				FROM ai_images
				WHERE id = $1::uuid
				`,
				imageIDs[0],
				testCase.interval,
			).Scan(&intervalMatches, &expiresAfterCreated)
			requireAIImageRepoNoError(t, err, "读取延期后的到期时间区间")

			if !intervalMatches {
				t.Fatalf("到期时间与有效绑定时间之差不是 %s", testCase.interval)
			}

			if !expiresAfterCreated {
				t.Fatalf("到期时间必须晚于创建时间")
			}

			if !bound[0].ExpiresAt.After(*bound[0].LastEffectiveBoundAt) {
				t.Fatalf("返回的到期时间必须晚于返回的有效绑定时间")
			}

			stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageIDs[0])
			if !ok {
				t.Fatalf("绑定后必须仍能读到该行")
			}

			if !bound[0].ExpiresAt.Equal(stored.expiresAt) {
				t.Fatalf("返回的到期时间与数据库真实行不一致")
			}
		})
	}
}

// TestAIImageRepository_BindingRollbackLeavesNoTrace 验证外层事务回滚后延期全部消失。
func TestAIImageRepository_BindingRollbackLeavesNoTrace(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	imageIDs := aiImageRepoInsertReadyImages(t, fixture, "req-binding-rollback", 3)

	before := make(map[string][]string, len(imageIDs))
	for _, imageID := range imageIDs {
		before[imageID] = aiImageRepoRowSnapshot(t, fixture.pool, imageID)
	}

	tx, err := fixture.pool.Begin(context.Background())
	requireAIImageRepoNoError(t, err, "开启绑定事务")
	t.Cleanup(func() {
		// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
		_ = tx.Rollback(context.Background())
	})

	bound, err := lockAndExtendAIImagesForBinding(
		context.Background(),
		tx,
		fixture.userID,
		imageIDs,
		48*time.Hour,
	)
	requireAIImageRepoNoError(t, err, "绑定延期")

	if len(bound) != len(imageIDs) {
		t.Fatalf("事务内绑定应返回全部记录")
	}

	requireAIImageRepoNoError(t, tx.Rollback(context.Background()), "回滚绑定事务")

	for _, imageID := range imageIDs {
		requireAIImageRepoRowUnchanged(
			t,
			fixture.pool,
			imageID,
			before[imageID],
			"回滚后的行",
		)
	}
}

// TestAIImageRepository_BindingRejectsInvalidInputBeforeDatabase 用空的 pgx.Tx 证明
// 非法绑定输入在接触事务之前就被拒绝。
//
// 传入 nil 事务时任何对事务的访问都会 panic，因此这个测试同时证明拒绝路径没有
// 发起任何数据库调用。
func TestAIImageRepository_BindingRejectsInvalidInputBeforeDatabase(t *testing.T) {
	validUserID := uuid.NewString()
	firstID := uuid.NewString()
	secondID := uuid.NewString()

	cases := []struct {
		name string

		userID string

		imageIDs []string

		boundTTL time.Duration
	}{
		{"空列表", validUserID, []string{}, time.Hour},
		{
			"超量列表",
			validUserID,
			[]string{firstID, secondID, uuid.NewString(), uuid.NewString()},
			time.Hour,
		},
		{"重复编号", validUserID, []string{firstID, firstID}, time.Hour},
		{"编号非法", validUserID, []string{"not-a-uuid"}, time.Hour},
		{"编号为空", validUserID, []string{"   "}, time.Hour},
		{"用户编号非法", "not-a-uuid", []string{firstID}, time.Hour},
		{"用户编号为空", "   ", []string{firstID}, time.Hour},
		{"周期为零", validUserID, []string{firstID}, 0},
		{"周期为负", validUserID, []string{firstID}, -time.Second},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			bound, err := lockAndExtendAIImagesForBinding(
				context.Background(),
				nil,
				testCase.userID,
				testCase.imageIDs,
				testCase.boundTTL,
			)

			if bound != nil {
				t.Fatalf("非法输入不得返回记录")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrInvalidAIImageInput,
				testCase.name,
			)
		})
	}
}

// TestAIImageRepository_BindingNotFound 验证越权编号与不存在编号统一返回不存在，
// 并且失败时不会留下部分延期。
func TestAIImageRepository_BindingNotFound(t *testing.T) {
	fixture := newAIImageRepoFixture(t)
	otherUserID := createAIImageRepoOtherUser(t, fixture.pool)

	ownedIDs := aiImageRepoInsertReadyImages(t, fixture, "req-binding-missing", 1)
	ownedID := ownedIDs[0]

	foreignRow := aiImageRepoStateRow(
		otherUserID,
		"req-binding-foreign",
		"ai-images/fixture-binding-foreign.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	foreignID, err := insertAIImageSchemaRow(t, fixture.pool, foreignRow)
	requireAIImageRepoNoError(t, err, "插入其它用户的夹具")

	ownedBefore := aiImageRepoRowSnapshot(t, fixture.pool, ownedID)

	cases := []struct {
		name string

		imageIDs []string
	}{
		{"混入其它用户的编号", []string{ownedID, foreignID}},
		{"混入不存在的编号", []string{ownedID, uuid.NewString()}},
		{"全部属于其它用户", []string{foreignID}},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			tx, err := fixture.pool.Begin(context.Background())
			requireAIImageRepoNoError(t, err, "开启绑定事务")
			t.Cleanup(func() {
				// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
				_ = tx.Rollback(context.Background())
			})

			bound, err := lockAndExtendAIImagesForBinding(
				context.Background(),
				tx,
				fixture.userID,
				testCase.imageIDs,
				48*time.Hour,
			)

			if bound != nil {
				t.Fatalf("编号不可用时不得返回记录")
			}

			requireAIImageRepoError(t, err, ErrAIImageNotFound, testCase.name)

			requireAIImageRepoNoError(
				t,
				tx.Rollback(context.Background()),
				"回滚绑定事务",
			)

			requireAIImageRepoRowUnchanged(
				t,
				fixture.pool,
				ownedID,
				ownedBefore,
				testCase.name+" 后的自有图片",
			)
		})
	}
}

// TestAIImageRepository_BindingExpired 验证数据库时间不早于到期时间时拒绝绑定，
// 并且同一批里的其它图片不会被部分延期。
func TestAIImageRepository_BindingExpired(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	// 夹具时间在两小时前创建、二十四小时后到期，因此现在已经过期。
	expiredRow := aiImageRepoStateRow(
		fixture.userID,
		"req-binding-expired",
		"ai-images/fixture-binding-expired.png",
		model.AIImageStatusReady,
		time.Now().Add(-48*time.Hour),
	)

	expiredID, err := insertAIImageSchemaRow(t, fixture.pool, expiredRow)
	requireAIImageRepoNoError(t, err, "插入已过期夹具")

	validIDs := aiImageRepoInsertReadyImages(t, fixture, "req-binding-expired-valid", 1)
	validID := validIDs[0]

	expiredBefore := aiImageRepoRowSnapshot(t, fixture.pool, expiredID)
	validBefore := aiImageRepoRowSnapshot(t, fixture.pool, validID)

	tx, err := fixture.pool.Begin(context.Background())
	requireAIImageRepoNoError(t, err, "开启绑定事务")
	t.Cleanup(func() {
		// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
		_ = tx.Rollback(context.Background())
	})

	bound, err := lockAndExtendAIImagesForBinding(
		context.Background(),
		tx,
		fixture.userID,
		[]string{expiredID, validID},
		48*time.Hour,
	)

	if bound != nil {
		t.Fatalf("已过期不得返回记录")
	}

	requireAIImageRepoError(t, err, ErrAIImageExpired, "已过期绑定")

	requireAIImageRepoNoError(t, tx.Rollback(context.Background()), "回滚绑定事务")

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		expiredID,
		expiredBefore,
		"已过期图片的行",
	)

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		validID,
		validBefore,
		"同一批中合法图片的行",
	)
}

// TestAIImageRepository_BindingNotBindableBeforeExpired 验证混合输入下状态错误优先于
// 到期错误，且结果不随编号升序位置变化。
//
// 到期图片的编号被刻意安排在升序靠前的位置：一次遍历遇到错误就返回的实现会先
// 看到到期错误，只有先整批检查状态再整批检查到期的实现才会稳定返回不可绑定。
func TestAIImageRepository_BindingNotBindableBeforeExpired(t *testing.T) {
	cases := []struct {
		name string

		expiredID string

		deletedID string
	}{
		{
			"到期编号在升序靠前",
			"00000000-0000-4000-8000-000000000001",
			"00000000-0000-4000-8000-0000000000ff",
		},
		{
			"不可绑定编号在升序靠前",
			"00000000-0000-4000-8000-0000000000ff",
			"00000000-0000-4000-8000-000000000001",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			expiredRow := aiImageRepoStateRow(
				fixture.userID,
				"req-priority-expired",
				"ai-images/fixture-priority-expired.png",
				model.AIImageStatusReady,
				time.Now().Add(-48*time.Hour),
			)

			expiredGeneratedID, err := insertAIImageSchemaRow(
				t,
				fixture.pool,
				expiredRow,
			)
			requireAIImageRepoNoError(t, err, "插入已过期夹具")

			aiImageRepoForceID(
				t,
				fixture.pool,
				expiredGeneratedID,
				testCase.expiredID,
			)

			deletedRow := aiImageRepoStateRow(
				fixture.userID,
				"req-priority-deleted",
				"ai-images/fixture-priority-deleted.png",
				model.AIImageStatusDeleted,
				time.Now().Add(-2*time.Hour),
			)

			deletedGeneratedID, err := insertAIImageSchemaRow(
				t,
				fixture.pool,
				deletedRow,
			)
			requireAIImageRepoNoError(t, err, "插入墓碑夹具")

			aiImageRepoForceID(
				t,
				fixture.pool,
				deletedGeneratedID,
				testCase.deletedID,
			)

			tx, err := fixture.pool.Begin(context.Background())
			requireAIImageRepoNoError(t, err, "开启绑定事务")
			t.Cleanup(func() {
				// 断言失败时兜底回滚，避免未结束的事务让 pool.Close() 永久阻塞。
				_ = tx.Rollback(context.Background())
			})

			bound, err := lockAndExtendAIImagesForBinding(
				context.Background(),
				tx,
				fixture.userID,
				[]string{testCase.expiredID, testCase.deletedID},
				48*time.Hour,
			)

			if bound != nil {
				t.Fatalf("混合输入不得返回记录")
			}

			requireAIImageRepoError(
				t,
				err,
				ErrAIImageNotBindable,
				testCase.name,
			)

			requireAIImageRepoNoError(
				t,
				tx.Rollback(context.Background()),
				"回滚绑定事务",
			)
		})
	}
}

// TestAIImageRepository_BindingLockOrderIsAscending 静态核对绑定使用的加锁查询与排序。
//
// 行锁的逐行获取顺序无法从 pg_locks 观察到具体行，因此这里核对生产实现确实使用
// 带 ORDER BY id 的加锁查询，并且在复制后按编号升序排列；动态的无死锁验证由
// TestAIImageRepository_BindingConcurrentOppositeOrderLockOrder 覆盖。
func TestAIImageRepository_BindingLockOrderIsAscending(t *testing.T) {
	if !strings.Contains(aiImageBindingLockQuery, "ORDER BY id") {
		t.Fatalf("绑定加锁查询必须显式按编号升序")
	}

	if !strings.Contains(aiImageBindingLockQuery, "FOR UPDATE") {
		t.Fatalf("绑定加锁查询必须使用行锁")
	}

	source, err := os.ReadFile(aiImageRepoProductionFile)
	if err != nil {
		t.Fatalf("读取生产实现失败：%v", err)
	}

	content := string(source)

	if !strings.Contains(content, "sort.Strings(lockOrder)") {
		t.Fatalf("绑定必须在复制后按编号升序排列加锁顺序")
	}

	if !strings.Contains(content, "aiImageBindingLockQuery,") {
		t.Fatalf("升序加锁查询必须被绑定函数实际使用")
	}
}

// TestAIImageRepository_BindingConcurrentOppositeOrderLockOrder 验证两个事务以相反输入
// 顺序锁定同一组图片时不发生死锁，并且各自返回自己的输入顺序。
func TestAIImageRepository_BindingConcurrentOppositeOrderLockOrder(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	imageIDs := aiImageRepoInsertReadyImages(t, fixture, "req-binding-lock-order", 3)

	ascending := make([]string, len(imageIDs))
	copy(ascending, imageIDs)
	sort.Strings(ascending)

	descending := aiImageRepoReverseIDs(imageIDs)

	beforeVersions := make(map[string]int, len(imageIDs))
	for _, imageID := range imageIDs {
		stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
		if !ok {
			t.Fatalf("数据库中找不到夹具行")
		}

		beforeVersions[imageID] = stored.version
	}

	type bindOutcome struct {
		label string

		order []string

		returnedIDs []string

		err error
	}

	start := make(chan struct{})
	outcomes := make(chan bindOutcome, 2)

	orders := [][]string{ascending, descending}

	var waitGroup sync.WaitGroup

	for index, order := range orders {
		waitGroup.Add(1)

		go func(slot int, requested []string) {
			defer waitGroup.Done()

			ctx, cancel := context.WithTimeout(
				context.Background(),
				aiImageRepoShortCtxTimeout,
			)
			defer cancel()

			<-start

			tx, err := fixture.pool.Begin(ctx)
			if err != nil {
				outcomes <- bindOutcome{
					label: fmt.Sprintf("相反顺序第 %d 路", slot),
					err:   err,
				}
				return
			}

			bound, err := lockAndExtendAIImagesForBinding(
				ctx,
				tx,
				fixture.userID,
				requested,
				48*time.Hour,
			)
			if err != nil {
				_ = tx.Rollback(ctx)

				outcomes <- bindOutcome{
					label: fmt.Sprintf("相反顺序第 %d 路", slot),
					err:   err,
				}
				return
			}

			if err := tx.Commit(ctx); err != nil {
				outcomes <- bindOutcome{
					label: fmt.Sprintf("相反顺序第 %d 路", slot),
					err:   err,
				}
				return
			}

			returnedIDs := make([]string, 0, len(bound))
			for _, image := range bound {
				returnedIDs = append(returnedIDs, image.ID)
			}

			outcomes <- bindOutcome{
				label:       fmt.Sprintf("相反顺序第 %d 路", slot),
				order:       requested,
				returnedIDs: returnedIDs,
			}
		}(index, order)
	}

	close(start)

	waitGroup.Wait()
	close(outcomes)

	for outcome := range outcomes {
		requireAIImageRepoNoError(t, outcome.err, outcome.label)

		requireAIImageRepoIDsEqual(
			t,
			outcome.returnedIDs,
			outcome.order,
			outcome.label+" 的返回顺序",
		)
	}

	for _, imageID := range imageIDs {
		stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
		if !ok {
			t.Fatalf("数据库中找不到夹具行")
		}

		if stored.version != beforeVersions[imageID]+2 {
			t.Fatalf(
				"两路绑定后版本应推进两次，期望=%d 实际=%d",
				beforeVersions[imageID]+2,
				stored.version,
			)
		}
	}
}

// aiImageRepoLockWaitEvidence 描述一次观察到的锁等待。
//
// 等待中的语句只以"是否带 FOR UPDATE 行锁"这一布尔量参与断言，语句正文不进
// 测试输出，避免把 SQL 文本或其中的取值写进日志。
type aiImageRepoLockWaitEvidence struct {
	waiterPID int32

	blockingPIDs []int32

	waitsForRowLock bool
}

// waitForAIImageRepoLockWait 轮询等待出现被 blockingPID 阻塞的后端。
//
// 证据由 pg_blocking_pids 与 wait_event_type = 'Lock' 共同给出：只有真正阻塞在
// 锁上的后端才会被观察到，因此不需要用固定睡眠猜测执行顺序。
func waitForAIImageRepoLockWait(
	t *testing.T,
	pool *pgxpool.Pool,
	blockingPID int32,
	timeout time.Duration,
) (aiImageRepoLockWaitEvidence, bool) {
	t.Helper()

	deadline := time.Now().Add(timeout)

	for {
		var evidence aiImageRepoLockWaitEvidence

		err := pool.QueryRow(
			context.Background(),
			`
			SELECT
				pid,
				pg_blocking_pids(pid),
				strpos(query, 'FOR UPDATE') > 0
			FROM pg_stat_activity
			WHERE datname = current_database()
				AND wait_event_type = 'Lock'
				AND $1::int4 = ANY(pg_blocking_pids(pid))
			ORDER BY query_start
			LIMIT 1
			`,
			blockingPID,
		).Scan(
			&evidence.waiterPID,
			&evidence.blockingPIDs,
			&evidence.waitsForRowLock,
		)

		if err == nil {
			return evidence, true
		}

		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("读取锁等待证据失败：%s", describeAIImageSchemaError(err))
		}

		if time.Now().After(deadline) {
			return aiImageRepoLockWaitEvidence{}, false
		}

		time.Sleep(aiImageRepoPollInterval)
	}
}

// TestAIImageRepository_BindingDeletionInterleavingBindingFirst 验证绑定事务先锁图片时，
// 删除请求必须等待，并在提交后看到引用而拒绝删除。
func TestAIImageRepository_BindingDeletionInterleavingBindingFirst(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	imageIDs := aiImageRepoInsertReadyImages(t, fixture, "req-interleaving-bind", 1)
	imageID := imageIDs[0]

	messageID := createAIImageSchemaUserMessage(
		t,
		fixture.pool,
		fixture.conversationID,
		1,
	)

	ctx := context.Background()

	tx, err := fixture.pool.Begin(ctx)
	requireAIImageRepoNoError(t, err, "开启绑定事务")

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	var binderPID int32

	err = tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&binderPID)
	requireAIImageRepoNoError(t, err, "读取绑定事务后端编号")

	bound, err := lockAndExtendAIImagesForBinding(
		ctx,
		tx,
		fixture.userID,
		imageIDs,
		48*time.Hour,
	)
	requireAIImageRepoNoError(t, err, "绑定事务锁定并延期")

	if len(bound) != 1 {
		t.Fatalf("绑定事务应锁住一张图片")
	}

	// 在同一个事务内写入测试用引用，模拟后续任务在同一事务里的正式写入。
	_, err = tx.Exec(
		ctx,
		`
		INSERT INTO message_images (message_id, image_id, ordinal)
		VALUES ($1::uuid, $2::uuid, 1)
		`,
		messageID,
		imageID,
	)
	requireAIImageRepoNoError(t, err, "在同一事务内写入测试引用")

	type scheduleOutcome struct {
		result *ScheduleAIImageDeletionResult

		err error
	}

	outcomes := make(chan scheduleOutcome, 1)

	go func() {
		waitCtx, cancel := context.WithTimeout(
			context.Background(),
			aiImageRepoShortCtxTimeout,
		)
		defer cancel()

		result, err := fixture.repo.ScheduleDeletion(
			waitCtx,
			fixture.userID,
			imageID,
			"用户请求删除",
			24*time.Hour,
		)

		outcomes <- scheduleOutcome{result: result, err: err}
	}()

	evidence, observed := waitForAIImageRepoLockWait(
		t,
		fixture.pool,
		binderPID,
		aiImageRepoWaitTimeout,
	)

	if !observed {
		t.Fatalf("未在限定时间内观察到删除请求等待绑定事务的行锁")
	}

	if len(evidence.blockingPIDs) == 0 {
		t.Fatalf("阻塞证据必须给出阻塞方编号")
	}

	if !evidence.waitsForRowLock {
		t.Fatalf("等待中的语句不是预期的加锁删除语句")
	}

	// 绑定事务提交后删除请求才能继续，并且必须看到已提交的引用。
	requireAIImageRepoNoError(t, tx.Commit(ctx), "提交绑定事务")

	select {
	case outcome := <-outcomes:
		if outcome.result != nil {
			t.Fatalf("被引用的图片不得返回排队结果")
		}

		requireAIImageRepoError(t, outcome.err, ErrAIImageInUse, "交错后的排队删除")

	case <-time.After(aiImageRepoWaitTimeout):
		t.Fatalf("绑定事务提交后删除请求仍未结束")
	}
}

// TestAIImageRepository_BindingDeletionInterleavingDeletionFirst 验证删除请求先行提交后，
// 绑定必须看到 delete_pending 并拒绝。
func TestAIImageRepository_BindingDeletionInterleavingDeletionFirst(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	imageIDs := aiImageRepoInsertReadyImages(t, fixture, "req-interleaving-delete", 1)
	imageID := imageIDs[0]

	scheduled, err := fixture.repo.ScheduleDeletion(
		context.Background(),
		fixture.userID,
		imageID,
		"用户请求删除",
		24*time.Hour,
	)
	requireAIImageRepoNoError(t, err, "先排队删除")

	if scheduled.Image.Status != model.AIImageStatusDeletePending {
		t.Fatalf("先行的删除请求必须把图片推进到 delete_pending")
	}

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	ctx := context.Background()

	tx, err := fixture.pool.Begin(ctx)
	requireAIImageRepoNoError(t, err, "开启绑定事务")

	defer func() {
		_ = tx.Rollback(ctx)
	}()

	bound, err := lockAndExtendAIImagesForBinding(
		ctx,
		tx,
		fixture.userID,
		imageIDs,
		48*time.Hour,
	)

	if bound != nil {
		t.Fatalf("delete_pending 状态不得返回绑定记录")
	}

	requireAIImageRepoError(t, err, ErrAIImageNotBindable, "删除先行的绑定")

	requireAIImageRepoNoError(t, tx.Rollback(ctx), "回滚绑定事务")

	requireAIImageRepoRowUnchanged(
		t,
		fixture.pool,
		imageID,
		before,
		"删除先行后的行",
	)
}

// TestAIImageRepository_UsesDatabaseTimeNotFixtureTime 用与真实时间相差二十多年的
// 夹具证明写入的时间只来自数据库观察，而不是夹具时间或调用方传入的绝对时间。
func TestAIImageRepository_UsesDatabaseTimeNotFixtureTime(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	fixtureTime := time.Date(2001, 3, 4, 5, 6, 7, 0, time.UTC)

	const deleteDelay = 24 * time.Hour

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-db-time",
		"ai-images/fixture-db-time.png",
		model.AIImageStatusReady,
		fixtureTime,
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入 2001 年的夹具")

	start := aiImageRepoDBTime(t, fixture.pool)

	scheduled, err := fixture.repo.ScheduleDeletion(
		context.Background(),
		fixture.userID,
		imageID,
		"用户请求删除",
		deleteDelay,
	)

	finish := aiImageRepoDBTime(t, fixture.pool)
	requireAIImageRepoNoError(t, err, "对 2001 年夹具排队删除")

	if scheduled.Image.DeleteAfter == nil {
		t.Fatalf("排队后计划删除时间必须非空")
	}

	requireAIImageRepoBetween(
		t,
		*scheduled.Image.DeleteAfter,
		start.Add(deleteDelay),
		finish.Add(deleteDelay),
		"delete_after",
	)

	requireAIImageRepoBetween(t, scheduled.Image.UpdatedAt, start, finish, "updated_at")

	if !scheduled.Image.CreatedAt.Equal(fixtureTime) {
		t.Fatalf("排队不得改动夹具的创建时间")
	}

	dueRow := aiImageRepoStateRow(
		fixture.userID,
		"req-db-time-lease",
		"ai-images/fixture-db-time-lease.png",
		model.AIImageStatusDeletePending,
		fixtureTime,
	)

	dueID, err := insertAIImageSchemaRow(t, fixture.pool, dueRow)
	requireAIImageRepoNoError(t, err, "插入 2001 年的到期夹具")

	const leaseTTL = time.Hour

	leaseStart := aiImageRepoDBTime(t, fixture.pool)

	deleting, err := fixture.repo.BeginDeletion(
		context.Background(),
		dueID,
		leaseTTL,
	)

	leaseFinish := aiImageRepoDBTime(t, fixture.pool)
	requireAIImageRepoNoError(t, err, "对 2001 年夹具开始删除")

	requireAIImageRepoPtrBetween(
		t,
		deleting.CleanupLeaseUntil,
		leaseStart.Add(leaseTTL),
		leaseFinish.Add(leaseTTL),
		"cleanup_lease_until",
	)

	requireAIImageRepoBetween(
		t,
		deleting.UpdatedAt,
		leaseStart,
		leaseFinish,
		"updated_at",
	)
}

// TestAIImageRepository_ProductionFileAvoidsLocalClock 静态核对生产实现不使用本机时钟。
func TestAIImageRepository_ProductionFileAvoidsLocalClock(t *testing.T) {
	source, err := os.ReadFile(aiImageRepoProductionFile)
	if err != nil {
		t.Fatalf("读取生产实现失败：%v", err)
	}

	content := string(source)

	if count := strings.Count(content, aiImageRepoLocalClockMarker); count != 0 {
		t.Fatalf("生产实现不得出现本机时间调用，实际出现 %d 次", count)
	}

	if !strings.Contains(content, "clock_timestamp()") {
		t.Fatalf("生产实现必须使用数据库时间")
	}
}

// TestAIImageRepository_GetByIDForAccessSnapshotTime 验证快照的图片字段与观察时间
// 来自同一条 SQL：观察时间必须落在调用前后两次数据库时间之间。
func TestAIImageRepository_GetByIDForAccessSnapshotTime(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-access-time",
		"ai-images/fixture-access-time.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)
	observedBefore := aiImageRepoDBTime(t, fixture.pool)

	snapshot, err := fixture.repo.GetByIDForAccess(
		context.Background(),
		fixture.userID,
		imageID,
	)
	requireAIImageRepoNoError(t, err, "按所有者读取快照")

	observedAfter := aiImageRepoDBTime(t, fixture.pool)

	if snapshot.Image.ID != imageID {
		t.Fatalf("快照返回的记录编号与请求不一致")
	}

	if snapshot.ObservedAt.IsZero() {
		t.Fatalf("快照必须返回数据库观察时间")
	}

	requireAIImageRepoBetween(
		t,
		snapshot.ObservedAt,
		observedBefore,
		observedAfter,
		"快照观察时间",
	)

	stored, ok := aiImageRepoLoadStored(t, fixture.pool, imageID)
	if !ok {
		t.Fatalf("数据库中找不到夹具行")
	}

	requireAIImageRepoMatchesStored(t, &snapshot.Image, stored, "快照图片字段")

	requireAIImageRepoRowUnchanged(t, fixture.pool, imageID, before, "只读快照")
}

// TestAIImageRepository_GetByIDForAccessExpiryBoundary 验证快照足以按数据库时间
// 判定到期：到期时刻被压到数据库当前时间的行，其 expires_at 不晚于观察时间。
func TestAIImageRepository_GetByIDForAccessExpiryBoundary(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-access-expiry",
		"ai-images/fixture-access-expiry.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入夹具")

	_, err = fixture.pool.Exec(
		context.Background(),
		"UPDATE ai_images SET expires_at = clock_timestamp() WHERE id = $1::uuid",
		imageID,
	)
	requireAIImageRepoNoError(t, err, "把到期时刻压到数据库当前时间")

	expired, err := fixture.repo.GetByIDForAccess(
		context.Background(),
		fixture.userID,
		imageID,
	)
	requireAIImageRepoNoError(t, err, "读取到期边界快照")

	if expired.Image.ExpiresAt.After(expired.ObservedAt) {
		t.Fatalf("到期时刻等于数据库当前时间时，expires_at 不得晚于观察时间")
	}

	aiImageRepoTightenExpiry(t, fixture.pool, imageID, 60000)

	fresh, err := fixture.repo.GetByIDForAccess(
		context.Background(),
		fixture.userID,
		imageID,
	)
	requireAIImageRepoNoError(t, err, "读取未到期快照")

	if !fresh.ObservedAt.Before(fresh.Image.ExpiresAt) {
		t.Fatalf("未到期图片的观察时间必须早于到期时间")
	}
}

// TestAIImageRepository_GetByIDForAccessHidesOwnership 验证越权与不存在仍不可区分，
// 且越权读取不改动数据库行。
func TestAIImageRepository_GetByIDForAccessHidesOwnership(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	otherUserID := createAIImageRepoOtherUser(t, fixture.pool)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-access-owner",
		"ai-images/fixture-access-owner.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入夹具")

	before := aiImageRepoRowSnapshot(t, fixture.pool, imageID)

	_, crossErr := fixture.repo.GetByIDForAccess(
		context.Background(),
		otherUserID,
		imageID,
	)

	_, missingErr := fixture.repo.GetByIDForAccess(
		context.Background(),
		fixture.userID,
		uuid.NewString(),
	)

	requireAIImageRepoIndistinguishable(t, crossErr, missingErr, "越权与不存在")

	requireAIImageRepoRowUnchanged(t, fixture.pool, imageID, before, "越权读取")
}

// TestAIImageRepository_GetByIDForAccessAllStates 验证快照对四种状态都可读，
// 包括对象键已清空的最终墓碑。
func TestAIImageRepository_GetByIDForAccessAllStates(t *testing.T) {
	states := []string{
		model.AIImageStatusReady,
		model.AIImageStatusDeletePending,
		model.AIImageStatusDeleting,
		model.AIImageStatusDeleted,
	}

	for _, state := range states {
		t.Run(state, func(t *testing.T) {
			fixture := newAIImageRepoFixture(t)

			row := aiImageRepoStateRow(
				fixture.userID,
				"req-access-state-"+state,
				"ai-images/fixture-access-state-"+state+".png",
				state,
				time.Now().Add(-2*time.Hour),
			)

			imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
			requireAIImageRepoNoError(t, err, "插入夹具")

			snapshot, err := fixture.repo.GetByIDForAccess(
				context.Background(),
				fixture.userID,
				imageID,
			)
			requireAIImageRepoNoError(t, err, "读取 "+state+" 快照")

			if snapshot.Image.Status != state {
				t.Fatalf("状态期望 %s，实际 %s", state, snapshot.Image.Status)
			}

			if state == model.AIImageStatusDeleted && snapshot.Image.ObjectKey != nil {
				t.Fatalf("墓碑的对象键必须为空")
			}
		})
	}
}

// TestAIImageRepository_GetByIDForAccessDoesNotWaitForWriteLock 验证快照不加写锁：
// 另一事务已持有该行 FOR UPDATE 时，读取必须立即成功而不是排队等锁。
func TestAIImageRepository_GetByIDForAccessDoesNotWaitForWriteLock(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	row := aiImageRepoStateRow(
		fixture.userID,
		"req-access-lock",
		"ai-images/fixture-access-lock.png",
		model.AIImageStatusReady,
		time.Now().Add(-2*time.Hour),
	)

	imageID, err := insertAIImageSchemaRow(t, fixture.pool, row)
	requireAIImageRepoNoError(t, err, "插入夹具")

	holder, err := fixture.pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("开启持锁事务失败：%s", describeAIImageSchemaError(err))
	}

	t.Cleanup(func() {
		_ = holder.Rollback(context.Background())
	})

	var lockedID string

	err = holder.QueryRow(
		context.Background(),
		"SELECT id::text FROM ai_images WHERE id = $1::uuid FOR UPDATE",
		imageID,
	).Scan(&lockedID)
	requireAIImageRepoNoError(t, err, "持有写锁")

	shortCtx, cancelShort := context.WithTimeout(
		context.Background(),
		5*time.Second,
	)
	defer cancelShort()

	snapshot, err := fixture.repo.GetByIDForAccess(
		shortCtx,
		fixture.userID,
		imageID,
	)

	if err != nil {
		t.Fatalf(
			"快照读取不得等待写锁，实际失败：%s",
			describeAIImageSchemaError(err),
		)
	}

	if snapshot.Image.Version == 0 {
		t.Fatalf("快照必须返回完整的行内容")
	}
}

// ---------- 任务 6：消息图片引用原语 ----------

// insertRunImageReferences 在一个显式事务里写引用并提交，返回提交错误。
//
// 引用原语只接受事务，因此测试也必须显式开启事务，不能用连接池直接调用。
func insertRunImageReferences(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
	images []model.AIImage,
) error {
	t.Helper()

	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	requireAIImageRepoNoError(t, err, "开启引用写入事务")

	if err := insertMessageImages(ctx, tx, messageID, images); err != nil {
		_ = tx.Rollback(ctx)

		return err
	}

	return tx.Commit(ctx)
}

// requireRunImageReferenceCount 直接查库统计一条消息的图片引用条数。
func requireRunImageReferenceCount(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
	expected int,
) {
	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		"SELECT COUNT(*) FROM message_images WHERE message_id = $1::uuid",
		messageID,
	).Scan(&count)
	requireAIImageRepoNoError(t, err, "统计消息图片引用")

	if count != expected {
		t.Fatalf("消息图片引用数 = %d，期望 %d", count, expected)
	}
}

// TestAIImageRepository_MessageImageInsertAndList 验证引用写入的 ordinal 连续性与读取顺序。
//
// 写入只认调用方给出的语义顺序，读取按 ordinal 升序返回；两侧都不延期、不续期，
// 空入参不写任何行。
func TestAIImageRepository_MessageImageInsertAndList(t *testing.T) {
	fixture := newAIImageRepoFixture(t)
	ctx := context.Background()

	t.Run("零引用既不写也不报错", func(t *testing.T) {
		messageID := createAIImageSchemaUserMessage(
			t,
			fixture.pool,
			fixture.conversationID,
			1,
		)

		err := insertRunImageReferences(t, fixture.pool, messageID, nil)
		requireAIImageRepoNoError(t, err, "空入参写入引用")

		requireRunImageReferenceCount(t, fixture.pool, messageID, 0)
		requireRunImageReferences(t, fixture.pool, messageID, nil)

		images, err := listMessageImages(ctx, fixture.pool, messageID)
		requireAIImageRepoNoError(t, err, "读取零引用")

		if len(images) != 0 {
			t.Fatalf("零引用必须返回空结果，实际 %d 条", len(images))
		}

		// 不存在的消息同样返回空结果，不返回错误。
		images, err = listMessageImages(ctx, fixture.pool, uuid.NewString())
		requireAIImageRepoNoError(t, err, "读取不存在消息的引用")

		if len(images) != 0 {
			t.Fatalf("不存在消息必须返回空结果，实际 %d 条", len(images))
		}
	})

	for count := 1; count <= 3; count++ {
		t.Run(fmt.Sprintf("%d 张按语义顺序写入", count), func(t *testing.T) {
			messageID := createAIImageSchemaUserMessage(
				t,
				fixture.pool,
				fixture.conversationID,
				int64(count+1),
			)

			inserted := aiImageRepoInsertReadyImages(
				t,
				fixture,
				fmt.Sprintf("req-message-ref-%d", count),
				count,
			)

			// 语义顺序与 UUID 升序相反：ordinal 必须跟语义顺序走。
			semanticOrder := aiImageRepoReverseIDs(inserted)
			beforeSnapshots := snapshotRunImages(t, fixture.pool, semanticOrder)

			images := make([]model.AIImage, 0, len(semanticOrder))

			for _, imageID := range semanticOrder {
				images = append(images, model.AIImage{ID: imageID})
			}

			err := insertRunImageReferences(t, fixture.pool, messageID, images)
			requireAIImageRepoNoError(t, err, "写入引用")

			// 写入不延期：图片行逐列不变。
			requireRunImagesUnchanged(
				t,
				fixture.pool,
				semanticOrder,
				beforeSnapshots,
				"写入引用后的图片行",
			)

			// 落库的 ordinal 严格是 1..N，顺序等于语义顺序。
			requireRunImageReferences(t, fixture.pool, messageID, semanticOrder)
			requireRunImageReferenceCount(t, fixture.pool, messageID, len(semanticOrder))

			readBack, err := listMessageImages(ctx, fixture.pool, messageID)
			requireAIImageRepoNoError(t, err, "读取引用")

			requireAIImageRepoIDsEqual(
				t,
				aiImageIDsOf(readBack),
				semanticOrder,
				"读取顺序",
			)

			// 读取复用完整列：用户、对象键与创建时间都必须带回来。
			for index, image := range readBack {
				if image.UserID != fixture.userID {
					t.Fatalf("第 %d 条引用的用户不属于夹具", index+1)
				}
				if image.ObjectKey == nil || *image.ObjectKey == "" || image.CreatedAt.IsZero() {
					t.Fatalf("第 %d 条引用缺少完整列数据", index+1)
				}
			}

			// 读取不续期：图片行仍然逐列不变。
			requireRunImagesUnchanged(
				t,
				fixture.pool,
				semanticOrder,
				beforeSnapshots,
				"读取引用后的图片行",
			)
		})
	}
}

// TestAIImageRepository_MessageImageInsertRejectsInvalidInput 验证引用写入的非法输入与部分写入。
//
// 超过上限在任何 SQL 之前被拒绝；重复图片与非法编号由数据库约束拒绝，并且都不
// 会留下部分引用——写入原语不吞错、不跳过。
func TestAIImageRepository_MessageImageInsertRejectsInvalidInput(t *testing.T) {
	fixture := newAIImageRepoFixture(t)

	inserted := aiImageRepoInsertReadyImages(t, fixture, "req-message-ref-invalid", 4)
	beforeSnapshots := snapshotRunImages(t, fixture.pool, inserted)

	t.Run("超过三张", func(t *testing.T) {
		messageID := createAIImageSchemaUserMessage(
			t,
			fixture.pool,
			fixture.conversationID,
			1,
		)

		images := make([]model.AIImage, 0, 4)
		for _, imageID := range inserted {
			images = append(images, model.AIImage{ID: imageID})
		}

		err := insertRunImageReferences(t, fixture.pool, messageID, images)
		requireAIImageRepoError(t, err, ErrInvalidAIImageInput, "超过三张")

		requireRunImageReferenceCount(t, fixture.pool, messageID, 0)
	})

	t.Run("同一张图片重复出现", func(t *testing.T) {
		messageID := createAIImageSchemaUserMessage(
			t,
			fixture.pool,
			fixture.conversationID,
			2,
		)

		err := insertRunImageReferences(
			t,
			fixture.pool,
			messageID,
			[]model.AIImage{{ID: inserted[0]}, {ID: inserted[0]}},
		)

		var postgresError *pgconn.PgError
		if !errors.As(err, &postgresError) || postgresError.Code != "23505" {
			t.Fatalf(
				"期望唯一约束冲突（SQLSTATE 23505），实际：%s",
				describeAIImageSchemaError(err),
			)
		}

		// 第一条插入被事务回滚，不留下部分引用。
		requireRunImageReferenceCount(t, fixture.pool, messageID, 0)
	})

	t.Run("非法编号", func(t *testing.T) {
		messageID := createAIImageSchemaUserMessage(
			t,
			fixture.pool,
			fixture.conversationID,
			3,
		)

		err := insertRunImageReferences(
			t,
			fixture.pool,
			messageID,
			[]model.AIImage{{ID: "不是编号"}},
		)

		if err == nil {
			t.Fatalf("非法编号必须报错")
		}

		requireRunImageReferenceCount(t, fixture.pool, messageID, 0)
	})

	// 上述失败都不允许改动图片行。
	requireRunImagesUnchanged(
		t,
		fixture.pool,
		inserted,
		beforeSnapshots,
		"非法写入后的图片行",
	)
}

// TestAIImageRepository_MessageImageListConsistencyFailure 验证读取端只能识别 ordinal 序列异常。
//
// 读取端能发现的是：ordinal 起点不是 1、中间出现空洞、查询或扫描失败。它无法仅凭
// 剩余的 ordinal 发现"尾部引用整体丢失"，那种情况由 image_id 外键 RESTRICT 与唯一
// 写入路径保证不发生。ordinal 超出 1～3 由数据库检查约束挡住，因此这里改为验证
// 约束本身拒绝越界值——读取端的越界分支只是防御。
func TestAIImageRepository_MessageImageListConsistencyFailure(t *testing.T) {
	fixture := newAIImageRepoFixture(t)
	ctx := context.Background()

	inserted := aiImageRepoInsertReadyImages(t, fixture, "req-message-ref-hole", 3)
	beforeSnapshots := snapshotRunImages(t, fixture.pool, inserted)

	t.Run("中间空洞", func(t *testing.T) {
		messageID := createAIImageSchemaUserMessage(
			t,
			fixture.pool,
			fixture.conversationID,
			1,
		)

		err := insertAIImageSchemaLink(t, fixture.pool, messageID, inserted[0], 1)
		requireAIImageRepoNoError(t, err, "写入第一条引用")

		err = insertAIImageSchemaLink(t, fixture.pool, messageID, inserted[1], 3)
		requireAIImageRepoNoError(t, err, "写入第三条引用")

		images, err := listMessageImages(ctx, fixture.pool, messageID)
		requireAIImageRepoError(
			t,
			err,
			errAIImageMessageReferenceConsistency,
			"ordinal 空洞",
		)

		if images != nil {
			t.Fatalf("一致性故障不得返回部分结果")
		}

		// 一致性错误不得携带图片编号、表名或 SQL 文本。
		for _, fragment := range []string{
			inserted[0],
			inserted[1],
			"ai_images",
			"message_images",
			"SELECT",
			"object_key",
			"sha256",
		} {
			if strings.Contains(err.Error(), fragment) {
				t.Fatalf("一致性错误文本泄露了内部细节")
			}
		}
	})

	t.Run("起点不是一", func(t *testing.T) {
		messageID := createAIImageSchemaUserMessage(
			t,
			fixture.pool,
			fixture.conversationID,
			2,
		)

		err := insertAIImageSchemaLink(t, fixture.pool, messageID, inserted[0], 2)
		requireAIImageRepoNoError(t, err, "写入 ordinal 为二的引用")

		images, err := listMessageImages(ctx, fixture.pool, messageID)
		requireAIImageRepoError(
			t,
			err,
			errAIImageMessageReferenceConsistency,
			"ordinal 起点不是一",
		)

		if images != nil {
			t.Fatalf("一致性故障不得返回部分结果")
		}
	})

	t.Run("越界 ordinal 由检查约束挡住", func(t *testing.T) {
		messageID := createAIImageSchemaUserMessage(
			t,
			fixture.pool,
			fixture.conversationID,
			3,
		)

		err := insertAIImageSchemaLink(t, fixture.pool, messageID, inserted[0], 4)

		var postgresError *pgconn.PgError
		if !errors.As(err, &postgresError) || postgresError.Code != "23514" {
			t.Fatalf(
				"期望检查约束冲突（SQLSTATE 23514），实际：%s",
				describeAIImageSchemaError(err),
			)
		}

		requireRunImageReferenceCount(t, fixture.pool, messageID, 0)
	})

	// 读取与夹具构造都不允许改动图片行。
	requireRunImagesUnchanged(
		t,
		fixture.pool,
		inserted,
		beforeSnapshots,
		"一致性用例后的图片行",
	)
}

// ---------------------------------------------------------------------------
// 任务 11：视觉来源指纹
// ---------------------------------------------------------------------------

// aiImageRepoVisionFingerprintCase 是一组固定指纹输入与它的完整十六进制摘要。
//
// 三组输入覆盖单图、双图与三图；正文分别使用无换行、换行与空行，用来展示
// 长度前缀按 UTF-8 字节计数，而不是按字符或行。
type aiImageRepoVisionFingerprintCase struct {
	name string

	content string

	imageIDs []string

	imageFills []byte

	modelName string

	promptVersion string

	schemaVersion string

	hexDigest string
}

// input 把用例转成指纹输入：ordinal 按切片顺序从 1 开始连续编号。
func (test aiImageRepoVisionFingerprintCase) input() VisionSourceFingerprintInput {
	images := make([]VisionSourceFingerprintImage, 0, len(test.imageIDs))

	for index, imageID := range test.imageIDs {
		images = append(images, VisionSourceFingerprintImage{
			Ordinal: index + 1,
			ID:      imageID,
			SHA256:  aiImageSchemaSHA256(test.imageFills[index]),
		})
	}

	return VisionSourceFingerprintInput{
		MessageContent: test.content,
		Images:         images,
		ModelName:      test.modelName,
		PromptVersion:  test.promptVersion,
		SchemaVersion:  test.schemaVersion,
	}
}

// aiImageRepoVisionFingerprintCases 返回三组固定输入与用最终实现核对过的黄金摘要。
//
// 黄金值由与实现无关的独立编码脚本重新生成，并人工核对了每一组的字节流长度：
// 集合一 207 字节、集合二 267 字节、集合三 325 字节，全部等于长度前缀算术的结果。
// 测试不引用第一闸门里被终端截断的摘要。
func aiImageRepoVisionFingerprintCases() []aiImageRepoVisionFingerprintCase {
	return []aiImageRepoVisionFingerprintCase{
		{
			name:          "集合一：单张图片",
			content:       "角 A 是多少度？",
			imageIDs:      []string{"00112233-4455-6677-8899-aabbccddeeff"},
			imageFills:    []byte{0x2A},
			modelName:     "vision-model-a",
			promptVersion: "vision-prompt-v1",
			schemaVersion: "vision-analysis-v1",
			hexDigest:     "f2307c6b763f2bdc039a4edf353d6131983764ffbd361b8ffa2d69779a73b184",
		},
		{
			name:    "集合二：两张图片，正文带换行",
			content: "第一行\n第二行 角 B",
			imageIDs: []string{
				"11111111-2222-3333-4444-555555555555",
				"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			},
			imageFills:    []byte{0x3B, 0x4C},
			modelName:     "vision-model-b",
			promptVersion: "vision-prompt-v2",
			schemaVersion: "vision-analysis-v2",
			hexDigest:     "c366a04ac8f431310b24a020960108c6894548e6a57004df4dd782f5b707a483",
		},
		{
			name:    "集合三：三张图片，正文含空行",
			content: "求解：\n\n如图 ①②③",
			imageIDs: []string{
				"0f0e0d0c-0b0a-0908-0706-050403020100",
				"1f1e1d1c-1b1a-1918-1716-151413121110",
				"2f2e2d2c-2b2a-2928-2726-252423222120",
			},
			imageFills:    []byte{0x01, 0x02, 0x03},
			modelName:     "vision-model-c",
			promptVersion: "vision-prompt-v3",
			schemaVersion: "vision-analysis-v3",
			hexDigest:     "8ff1ad2bd787855cc3af8b201b6e7703c5c3804255ddf56a1c3ae57d7de2f14f",
		},
	}
}

// TestAIImageRepository_VisionSourceFingerprintGolden 验证三组固定输入的完整摘要。
//
// 第一组还用与实现独立的手写字节流重建一遍：字段顺序、每个可变长字段的 8 字节
// 大端长度前缀、图片数量与 ordinal 的 8 字节大端编码、16 字节 UUID 的原始值
// 与 sha256 的原始 32 字节都在测试里逐字写出，再与黄金摘要比对。
func TestAIImageRepository_VisionSourceFingerprintGolden(t *testing.T) {
	for _, test := range aiImageRepoVisionFingerprintCases() {
		t.Run(test.name, func(t *testing.T) {
			digest, err := ComputeVisionSourceFingerprint(test.input())
			requireAIImageRepoNoError(t, err, "计算视觉来源指纹")

			if len(digest) != visionSourceFingerprintLength {
				t.Fatalf(
					"指纹长度 = %d，期望 %d",
					len(digest),
					visionSourceFingerprintLength,
				)
			}

			if got := hex.EncodeToString(digest); got != test.hexDigest {
				t.Fatalf("指纹 = %s，期望 %s", got, test.hexDigest)
			}
		})
	}

	t.Run("字段顺序与编码方式", func(t *testing.T) {
		test := aiImageRepoVisionFingerprintCases()[0]

		stream := make([]byte, 0, 207)

		appendText := func(value string) {
			// 可变长字段：8 字节大端长度 + UTF-8 字节，长度按字节数计算。
			stream = binary.BigEndian.AppendUint64(stream, uint64(len(value)))
			stream = append(stream, value...)
		}
		appendInteger := func(value int) {
			// 整数固定宽度大端：图片数量与 ordinal 都是 8 字节。
			stream = binary.BigEndian.AppendUint64(stream, uint64(value))
		}

		appendText("starway:message-vision-analysis:v1") // 域分隔常量，34 字节
		appendText(test.content)                         // 用户消息持久化正文，21 字节
		appendInteger(1)                                 // 图片数量
		appendInteger(1)                                 // 第一张图片的 ordinal

		// 16 字节 UUID：规范 UUID 的原始字节，不加长度前缀。
		stream = append(
			stream,
			0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77,
			0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff,
		)

		// 原始 32 字节内容摘要，不转十六进制文本，也不加长度前缀。
		stream = append(stream, aiImageSchemaSHA256(0x2A)...)

		appendText(test.modelName)     // 14 字节
		appendText(test.promptVersion) // 16 字节
		appendText(test.schemaVersion) // 18 字节

		if len(stream) != 207 {
			t.Fatalf(
				"手写字节流长度 = %d，期望 207：长度前缀算术与实现不一致",
				len(stream),
			)
		}

		expected := sha256.Sum256(stream)

		if got := hex.EncodeToString(expected[:]); got != test.hexDigest {
			t.Fatalf("手写字节流摘要 = %s，期望 %s", got, test.hexDigest)
		}
	})

	t.Run("16 字节 UUID 用原始值而不是文本", func(t *testing.T) {
		base := aiImageRepoVisionFingerprintCases()[0]

		variants := []string{
			"00112233-4455-6677-8899-aabbccddeeff",
			"00112233-4455-6677-8899-AABBCCDDEEFF",
			"{00112233-4455-6677-8899-aabbccddeeff}",
		}

		for _, imageID := range variants {
			input := base.input()
			input.Images[0].ID = imageID

			digest, err := ComputeVisionSourceFingerprint(input)
			requireAIImageRepoNoError(t, err, "等价 UUID 写法计算指纹")

			// 三种写法解析后都是同一组 16 字节，因此必须得到同一个黄金摘要。
			if got := hex.EncodeToString(digest); got != base.hexDigest {
				t.Fatalf(
					"UUID 写法 %q 的指纹 = %s，期望 %s",
					imageID,
					got,
					base.hexDigest,
				)
			}
		}
	})
}

// TestAIImageRepository_VisionSourceFingerprintChangesWithInput 验证任何参与字段
// 变化都会改变指纹。
//
// 覆盖正文、图片数量、图片顺序、图片编号、内容摘要、模型版本、提示词版本与
// 结构版本；额外覆盖正文尾随空白被保留（指纹不裁剪正文）。
func TestAIImageRepository_VisionSourceFingerprintChangesWithInput(t *testing.T) {
	base := aiImageRepoVisionFingerprintCases()[1]

	cases := []struct {
		name   string
		mutate func(input *VisionSourceFingerprintInput)
	}{
		{
			name: "正文变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.MessageContent = "第一行\n第二行 角 C"
			},
		},
		{
			name: "正文尾随空白不被裁剪",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.MessageContent = base.content + " "
			},
		},
		{
			name: "图片数量变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images = append(
					input.Images,
					VisionSourceFingerprintImage{
						Ordinal: 3,
						ID:      "cccccccc-cccc-cccc-cccc-cccccccccccc",
						SHA256:  aiImageSchemaSHA256(0x77),
					},
				)
			},
		},
		{
			name: "图片顺序变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0], input.Images[1] = input.Images[1], input.Images[0]
				input.Images[0].Ordinal = 1
				input.Images[1].Ordinal = 2
			},
		},
		{
			name: "图片编号变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].ID = "dddddddd-dddd-dddd-dddd-dddddddddddd"
			},
		},
		{
			name: "图片内容摘要变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[1].SHA256 = aiImageSchemaSHA256(0x99)
			},
		},
		{
			name: "模型版本变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.ModelName = "vision-model-b-next"
			},
		},
		{
			name: "提示词版本变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.PromptVersion = "vision-prompt-v2-next"
			},
		},
		{
			name: "结构版本变化",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.SchemaVersion = "vision-analysis-v2-next"
			},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input := base.input()
			test.mutate(&input)

			digest, err := ComputeVisionSourceFingerprint(input)
			requireAIImageRepoNoError(t, err, "计算变更后的指纹")

			if got := hex.EncodeToString(digest); got == base.hexDigest {
				t.Fatalf("%s 之后指纹没有变化", test.name)
			}
		})
	}
}

// TestAIImageRepository_VisionSourceFingerprintInputIsFrozen 固定指纹输入的字段集合。
//
// 这是"不参与"的可执行口径：request_id、run_id、对象键、临时地址、到期时间、
// 文件名、MIME、宽高、字节数、repaired 与数据库版本号都没有入口，因此它们变化
// 不可能改变指纹。字段被增删或改名都会让本用例失败，必须同时评审算法版本。
func TestAIImageRepository_VisionSourceFingerprintInputIsFrozen(t *testing.T) {
	expected := []string{
		"MessageContent",
		"Images",
		"ModelName",
		"PromptVersion",
		"SchemaVersion",
	}

	inputType := reflect.TypeOf(VisionSourceFingerprintInput{})

	if inputType.NumField() != len(expected) {
		t.Fatalf(
			"指纹输入字段数 = %d，期望 %d",
			inputType.NumField(),
			len(expected),
		)
	}

	for index, name := range expected {
		if got := inputType.Field(index).Name; got != name {
			t.Fatalf("第 %d 个指纹输入字段 = %s，期望 %s", index+1, got, name)
		}
	}

	imageFields := []string{"Ordinal", "ID", "SHA256"}
	imageType := reflect.TypeOf(VisionSourceFingerprintImage{})

	if imageType.NumField() != len(imageFields) {
		t.Fatalf(
			"指纹图片字段数 = %d，期望 %d",
			imageType.NumField(),
			len(imageFields),
		)
	}

	for index, name := range imageFields {
		if got := imageType.Field(index).Name; got != name {
			t.Fatalf("第 %d 个指纹图片字段 = %s，期望 %s", index+1, got, name)
		}
	}
}

// TestAIImageRepository_VisionSourceFingerprintRejectsInvalidInput 验证非法输入在
// 计算前就被拒绝。
//
// 每个用例都要求：返回固定输入错误、不返回任何摘要（更不得零值降级），
// 且错误文本不携带非法取值本身。
func TestAIImageRepository_VisionSourceFingerprintRejectsInvalidInput(t *testing.T) {
	base := func() VisionSourceFingerprintInput {
		return aiImageRepoVisionFingerprintCases()[0].input()
	}

	cases := []struct {
		name   string
		mutate func(input *VisionSourceFingerprintInput)
	}{
		{
			name: "正文为空",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.MessageContent = ""
			},
		},
		{
			name: "正文只有空白",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.MessageContent = "   \n\t"
			},
		},
		{
			name: "没有图片",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images = nil
			},
		},
		{
			name: "ordinal 从 0 开始",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].Ordinal = 0
			},
		},
		{
			name: "ordinal 出现空洞",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images = append(
					input.Images,
					VisionSourceFingerprintImage{
						Ordinal: 3,
						ID:      "cccccccc-cccc-cccc-cccc-cccccccccccc",
						SHA256:  aiImageSchemaSHA256(0x77),
					},
				)
			},
		},
		{
			name: "UUID 不是 UUID",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].ID = "not-a-uuid"
			},
		},
		{
			name: "UUID 少一段",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].ID = "00112233-4455-6677-8899-aabbccddee"
			},
		},
		{
			name: "UUID 为空",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].ID = ""
			},
		},
		{
			name: "内容摘要 31 字节",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].SHA256 = aiImageSchemaSHA256(0x2A)[:31]
			},
		},
		{
			name: "内容摘要 33 字节",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].SHA256 = append(
					aiImageSchemaSHA256(0x2A),
					0x00,
				)
			},
		},
		{
			name: "内容摘要为空",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.Images[0].SHA256 = nil
			},
		},
		{
			name: "模型版本为空",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.ModelName = ""
			},
		},
		{
			name: "模型版本带首尾空白",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.ModelName = " vision-model-a "
			},
		},
		{
			name: "提示词版本带尾随换行",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.PromptVersion = "vision-prompt-v1\n"
			},
		},
		{
			name: "结构版本超过 100 字符",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.SchemaVersion = strings.Repeat("测", 101)
			},
		},
		{
			name: "结构版本不是合法 UTF-8",
			mutate: func(input *VisionSourceFingerprintInput) {
				input.SchemaVersion = string([]byte{0xff, 0xfe})
			},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			input := base()
			test.mutate(&input)

			digest, err := ComputeVisionSourceFingerprint(input)

			requireAIImageRepoError(
				t,
				err,
				ErrInvalidVisionAnalysisInput,
				"非法指纹输入",
			)

			if digest != nil {
				t.Fatalf("%s：非法输入不得返回摘要", test.name)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 任务 11：精简投影
// ---------------------------------------------------------------------------

// TestAIImageRepository_BuildVisionAnalysisProjection 验证投影的确定性文本。
//
// 三段可选内容按固定顺序出现，逐段去掉首尾空白并把换行统一成 \n，
// 多条疑点按原顺序用中文分号连接。
func TestAIImageRepository_BuildVisionAnalysisProjection(t *testing.T) {
	cases := []struct {
		name     string
		input    VisionAnalysisProjectionInput
		expected string
	}{
		{
			name: "充分：题目与疑点",
			input: VisionAnalysisProjectionInput{
				Status:              model.VisionAnalysisStatusSufficient,
				CombinedProblemText: aiImageSchemaStringPtr("求角 A 的度数"),
				UncertaintyDescriptions: []string{
					"图中角度标注较小",
					"辅助线是否已知不明确",
				},
			},
			expected: "视觉状态：sufficient\n" +
				"题目：求角 A 的度数\n" +
				"未解决疑点：图中角度标注较小；辅助线是否已知不明确",
		},
		{
			name: "需要追问：澄清问题",
			input: VisionAnalysisProjectionInput{
				Status:                model.VisionAnalysisStatusNeedsClarification,
				ClarificationQuestion: aiImageSchemaStringPtr("请问要求的是哪一个角？"),
			},
			expected: "视觉状态：needs_clarification\n" +
				"澄清问题：请问要求的是哪一个角？",
		},
		{
			name: "需要重新上传：重传原因",
			input: VisionAnalysisProjectionInput{
				Status:         model.VisionAnalysisStatusNeedsReupload,
				ReuploadReason: aiImageSchemaStringPtr("图片过于模糊，无法辨认题干"),
			},
			expected: "视觉状态：needs_reupload\n" +
				"重新上传原因：图片过于模糊，无法辨认题干",
		},
		{
			name: "空段整段省略且逐段去空白",
			input: VisionAnalysisProjectionInput{
				Status:                model.VisionAnalysisStatusSufficient,
				CombinedProblemText:   aiImageSchemaStringPtr("\r\n  题干\r\n第二行\r\n"),
				ClarificationQuestion: aiImageSchemaStringPtr("   "),
				ReuploadReason:        nil,
				UncertaintyDescriptions: []string{
					"  第一处  ",
					"",
					"第二处",
				},
			},
			expected: "视觉状态：sufficient\n" +
				"题目：题干\n第二行\n" +
				"未解决疑点：第一处；第二处",
		},
		{
			name: "只有状态",
			input: VisionAnalysisProjectionInput{
				Status: model.VisionAnalysisStatusNeedsClarification,
			},
			expected: "视觉状态：needs_clarification",
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			projection, err := BuildVisionAnalysisProjection(test.input)
			requireAIImageRepoNoError(t, err, "构造精简投影")

			if projection != test.expected {
				t.Fatalf("投影 = %q，期望 %q", projection, test.expected)
			}

			// 投影里不允许出现回车符（CR）：换行只允许是换行符（LF）。
			if strings.ContainsRune(projection, '\r') {
				t.Fatalf("投影不得包含回车符")
			}
		})
	}

	t.Run("非法状态", func(t *testing.T) {
		for _, status := range []string{"", "SUFFICIENT", "unknown"} {
			projection, err := BuildVisionAnalysisProjection(
				VisionAnalysisProjectionInput{Status: status},
			)

			requireAIImageRepoError(
				t,
				err,
				ErrInvalidVisionAnalysisInput,
				"非法状态构造投影",
			)

			if projection != "" {
				t.Fatalf("非法状态不得返回投影")
			}
		}
	})
}

// TestAIImageRepository_BuildVisionAnalysisProjectionTruncatesByRunes 验证按字符截断。
//
// 截断按 Unicode 字符进行，不切断 UTF-8 字节；截断时保留一个 …，
// 最终长度仍不超过 4000 字符；正好 4000 字符时不加省略号。
func TestAIImageRepository_BuildVisionAnalysisProjectionTruncatesByRunes(t *testing.T) {
	prefix := "视觉状态：sufficient\n题目："

	t.Run("正好 4000 字符不截断", func(t *testing.T) {
		body := strings.Repeat(
			"测",
			visionAnalysisCompactProjectionMaxLength-len([]rune(prefix)),
		)

		projection, err := BuildVisionAnalysisProjection(
			VisionAnalysisProjectionInput{
				Status:              model.VisionAnalysisStatusSufficient,
				CombinedProblemText: aiImageSchemaStringPtr(body),
			},
		)
		requireAIImageRepoNoError(t, err, "构造 4000 字符投影")

		if utf8.RuneCountInString(projection) != visionAnalysisCompactProjectionMaxLength {
			t.Fatalf(
				"投影长度 = %d，期望 %d",
				utf8.RuneCountInString(projection),
				visionAnalysisCompactProjectionMaxLength,
			)
		}

		if strings.HasSuffix(projection, "…") {
			t.Fatalf("正好 4000 字符时不得截断")
		}
	})

	t.Run("超过 4000 字符按字符截断", func(t *testing.T) {
		body := strings.Repeat("测", visionAnalysisCompactProjectionMaxLength)

		projection, err := BuildVisionAnalysisProjection(
			VisionAnalysisProjectionInput{
				Status:              model.VisionAnalysisStatusSufficient,
				CombinedProblemText: aiImageSchemaStringPtr(body),
			},
		)
		requireAIImageRepoNoError(t, err, "构造超长投影")

		full := []rune(prefix + body)
		expected := string(full[:visionAnalysisCompactProjectionMaxLength-1]) + "…"

		if projection != expected {
			t.Fatalf("截断结果与按字符截断的期望不一致")
		}

		if utf8.RuneCountInString(projection) != visionAnalysisCompactProjectionMaxLength {
			t.Fatalf(
				"截断后长度 = %d，期望 %d",
				utf8.RuneCountInString(projection),
				visionAnalysisCompactProjectionMaxLength,
			)
		}

		if !strings.HasSuffix(projection, "…") {
			t.Fatalf("截断必须保留一个省略号")
		}
	})
}

// ---------------------------------------------------------------------------
// 任务 11：视觉分析仓储夹具
// ---------------------------------------------------------------------------

const (
	// aiImageRepoVisionModelName 是测试用视觉模型版本。
	aiImageRepoVisionModelName = "vision-model-test"

	// aiImageRepoVisionPromptVersion 是测试用视觉提示词版本。
	aiImageRepoVisionPromptVersion = "vision-prompt-v1"

	// aiImageRepoVisionSchemaVersion 是测试用视觉分析结构版本。
	aiImageRepoVisionSchemaVersion = "vision-analysis-v1"
)

// aiImageRepoVisionFixture 汇总视觉分析仓储测试需要的连接池、仓储、会话与一条消息。
type aiImageRepoVisionFixture struct {
	pool *pgxpool.Pool

	repo *AIImageRepository

	userID string

	conversationID string

	messageID string

	runID string
}

// insertAIImageRepoVisionRun 创建一条绑定到指定用户消息的 main 运行。
//
// 生产路径里这条绑定由 attachMessagesToAgentRun 完成；视觉分析的插入语句会在写入
// 前原子校验"运行的用户消息就是这条消息"，所以夹具必须如实绑定，不能留空
// user_message_id。
func insertAIImageRepoVisionRun(
	t *testing.T,
	pool *pgxpool.Pool,
	conversationID string,
	userMessageID string,
	requestID string,
	now time.Time,
) string {
	t.Helper()

	var runID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO agent_runs (
			conversation_id,
			user_message_id,
			request_id,
			status,
			started_at,
			finished_at,
			created_at,
			updated_at
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $5, $6)
		RETURNING id::text
		`,
		conversationID,
		userMessageID,
		requestID,
		model.AgentRunStatusCompleted,
		now,
		now.Add(time.Second),
	).Scan(&runID)
	if err != nil {
		t.Fatalf("创建视觉分析测试运行失败：%s", describeAIImageSchemaError(err))
	}

	return runID
}

// newAIImageRepoVisionFixture 建立视觉分析测试夹具：一个用户、一个会话、一条用户消息
// 与一条绑定到该消息的已完成 main 运行。
func newAIImageRepoVisionFixture(
	t *testing.T,
) aiImageRepoVisionFixture {
	t.Helper()

	base := newAIImageRepoFixture(t)

	messageID := createAIConversationSchemaMessage(
		t,
		base.pool,
		base.conversationID,
		1,
		model.MessageRoleUser,
		"视觉分析问题",
		model.MessageStatusCompleted,
	)

	runID := insertAIImageRepoVisionRun(
		t,
		base.pool,
		base.conversationID,
		messageID,
		"vision_"+uuid.NewString(),
		time.Now(),
	)

	return aiImageRepoVisionFixture{
		pool:           base.pool,
		repo:           base.repo,
		userID:         base.userID,
		conversationID: base.conversationID,
		messageID:      messageID,
		runID:          runID,
	}
}

// addMessage 在夹具会话里追加一条用户消息，用于冲突用例的第二个键。
func (fixture aiImageRepoVisionFixture) addMessage(
	t *testing.T,
	sequenceNumber int64,
) string {
	t.Helper()

	return createAIConversationSchemaMessage(
		t,
		fixture.pool,
		fixture.conversationID,
		sequenceNumber,
		model.MessageRoleUser,
		"视觉分析问题",
		model.MessageStatusCompleted,
	)
}

// addRun 在夹具会话里追加一条已完成运行，并绑定到给定的用户消息。
func (fixture aiImageRepoVisionFixture) addRun(
	t *testing.T,
	userMessageID string,
) string {
	t.Helper()

	return insertAIImageRepoVisionRun(
		t,
		fixture.pool,
		fixture.conversationID,
		userMessageID,
		"vision_"+uuid.NewString(),
		time.Now(),
	)
}

// addForeignConversationMessage 在另一个会话里创建一条用户消息。
//
// 用于"运行与消息都在，但属于不同会话"的关系用例：两个编号都真实存在，
// 只有跨会话的配对不成立。
func (fixture aiImageRepoVisionFixture) addForeignConversationMessage(
	t *testing.T,
) string {
	t.Helper()

	other := createAIImageSchemaFixture(t, fixture.pool)

	return createAIConversationSchemaMessage(
		t,
		fixture.pool,
		other.conversationID,
		1,
		model.MessageRoleUser,
		"另一个会话里的问题",
		model.MessageStatusCompleted,
	)
}

// aiImageRepoVisionImages 返回一组 ordinal 从 1 连续编号的指纹图片输入。
func aiImageRepoVisionImages(
	fills ...byte,
) []VisionSourceFingerprintImage {
	ids := []string{
		"00112233-4455-6677-8899-aabbccddeeff",
		"11111111-2222-3333-4444-555555555555",
		"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
	}

	images := make([]VisionSourceFingerprintImage, 0, len(fills))

	for index, fill := range fills {
		images = append(images, VisionSourceFingerprintImage{
			Ordinal: index + 1,
			ID:      ids[index],
			SHA256:  aiImageSchemaSHA256(fill),
		})
	}

	return images
}

// aiImageRepoVisionFingerprint 按给定题目内容与图片重算 32 字节来源指纹。
func aiImageRepoVisionFingerprint(
	t *testing.T,
	content string,
	images []VisionSourceFingerprintImage,
) []byte {
	t.Helper()

	fingerprint, err := ComputeVisionSourceFingerprint(
		VisionSourceFingerprintInput{
			MessageContent: content,
			Images:         images,
			ModelName:      aiImageRepoVisionModelName,
			PromptVersion:  aiImageRepoVisionPromptVersion,
			SchemaVersion:  aiImageRepoVisionSchemaVersion,
		},
	)
	requireAIImageRepoNoError(t, err, "构造视觉来源指纹")

	return fingerprint
}

// aiImageRepoVisionInput 用固定版本字段构造一份合法保存输入。
//
// 指纹由生产实现计算：测试不自己拼字节流，避免"测试与实现复制同一处错误"。
func aiImageRepoVisionInput(
	t *testing.T,
	messageID string,
	runID string,
	content string,
	images []VisionSourceFingerprintImage,
	analysisJSON string,
	compactProjection string,
	repaired bool,
) SaveMessageVisionAnalysisInput {
	t.Helper()

	return SaveMessageVisionAnalysisInput{
		MessageID:         messageID,
		AgentRunID:        runID,
		SourceFingerprint: aiImageRepoVisionFingerprint(t, content, images),
		Status:            model.VisionAnalysisStatusSufficient,
		ModelName:         aiImageRepoVisionModelName,
		PromptVersion:     aiImageRepoVisionPromptVersion,
		SchemaVersion:     aiImageRepoVisionSchemaVersion,
		Repaired:          repaired,
		AnalysisJSON:      json.RawMessage(analysisJSON),
		CompactProjection: compactProjection,
	}
}

// aiImageRepoVisionBaseInput 返回夹具默认的合法输入。
func aiImageRepoVisionBaseInput(
	t *testing.T,
	fixture aiImageRepoVisionFixture,
) SaveMessageVisionAnalysisInput {
	t.Helper()

	return aiImageRepoVisionInput(
		t,
		fixture.messageID,
		fixture.runID,
		"求角 A 的度数",
		aiImageRepoVisionImages(0x2A, 0x3B),
		`{"schema_version":"vision-analysis-v1","problem":"求角 A 的度数"}`,
		"视觉状态：sufficient\n题目：求角 A 的度数",
		false,
	)
}

// aiImageRepoVisionNestedAnalysisJSON 是一份接近真实读图结果的分析 JSON。
//
// 结构覆盖：顶层对象、images 数组、数组里的嵌套对象（元素本身）、更深一层的
// region 对象，以及顶层 uncertainties 与 cross_image_notes 数组。
//
// 每一层的键序都刻意不是 JSONB 输出时的顺序：JSONB 按键的长度与字节序重排所有
// 层级，读回来的文本一定与这里不同，所以只有它能测到"嵌套层级也必须按语义比较"。
//
// 数字在两个变体里必须写成同一串文本：JSONB 按 numeric 保留标度，0.2 与 0.20
// 会读回不同的字节。
const aiImageRepoVisionNestedAnalysisJSON = `{
	"status": "sufficient",
	"combined_problem_text": "已知三角形 ABC 的三边为 13、14、15，求角 A 的度数。",
	"schema_version": "1",
	"images": [
		{
			"ordinal": 1,
			"transcribed_text": "三角形 ABC，三边分别标注 13、14、15",
			"id": "00112233-4455-6677-8899-aabbccddeeff",
			"quality_issues": [],
			"observations": [
				{
					"text": "题干写明 AB = 13，BC = 14，AC = 15",
					"confidence": 0.95,
					"evidence_source": "explicit_text",
					"region": {
						"image_id": "00112233-4455-6677-8899-aabbccddeeff",
						"height": 0.2,
						"width": 0.6,
						"y": 0.2,
						"x": 0.2
					}
				}
			]
		},
		{
			"id": "11111111-2222-3333-4444-555555555555",
			"ordinal": 2,
			"transcribed_text": "同一道题的第二张图，画了辅助线 CD",
			"observations": [],
			"quality_issues": ["blur"]
		}
	],
	"uncertainties": [
		{
			"description": "顶点字母 B 的标注略有模糊",
			"image_ids": ["00112233-4455-6677-8899-aabbccddeeff"],
			"region": {
				"image_id": "00112233-4455-6677-8899-aabbccddeeff",
				"y": 0.3,
				"x": 0.55,
				"width": 0.15,
				"height": 0.12
			}
		}
	],
	"cross_image_notes": [
		{
			"text": "两张图是同一道题的两个部分",
			"image_ids": [
				"00112233-4455-6677-8899-aabbccddeeff",
				"11111111-2222-3333-4444-555555555555"
			],
			"evidence_source": "visual_layout",
			"confidence": 0.9
		}
	]
}`

// aiImageRepoVisionNestedAnalysisReorderedJSON 是同一份分析的另一种键序。
//
// 取值与上一个夹具逐项相同，只有对象键的书写顺序不同，而且每一层都不同：
// 重放判定必须与键序无关。数组顺序两处都保持不变。
const aiImageRepoVisionNestedAnalysisReorderedJSON = `{
	"schema_version": "1",
	"images": [
		{
			"observations": [
				{
					"evidence_source": "explicit_text",
					"region": {
						"x": 0.2,
						"y": 0.2,
						"width": 0.6,
						"height": 0.2,
						"image_id": "00112233-4455-6677-8899-aabbccddeeff"
					},
					"confidence": 0.95,
					"text": "题干写明 AB = 13，BC = 14，AC = 15"
				}
			],
			"quality_issues": [],
			"id": "00112233-4455-6677-8899-aabbccddeeff",
			"transcribed_text": "三角形 ABC，三边分别标注 13、14、15",
			"ordinal": 1
		},
		{
			"quality_issues": ["blur"],
			"transcribed_text": "同一道题的第二张图，画了辅助线 CD",
			"id": "11111111-2222-3333-4444-555555555555",
			"ordinal": 2,
			"observations": []
		}
	],
	"cross_image_notes": [
		{
			"confidence": 0.9,
			"evidence_source": "visual_layout",
			"image_ids": [
				"00112233-4455-6677-8899-aabbccddeeff",
				"11111111-2222-3333-4444-555555555555"
			],
			"text": "两张图是同一道题的两个部分"
		}
	],
	"uncertainties": [
		{
			"region": {
				"width": 0.15,
				"image_id": "00112233-4455-6677-8899-aabbccddeeff",
				"x": 0.55,
				"height": 0.12,
				"y": 0.3
			},
			"image_ids": ["00112233-4455-6677-8899-aabbccddeeff"],
			"description": "顶点字母 B 的标注略有模糊"
		}
	],
	"status": "sufficient",
	"combined_problem_text": "已知三角形 ABC 的三边为 13、14、15，求角 A 的度数。"
}`

// aiImageRepoVisionNestedAnalysisDecoded 把嵌套夹具解码成通用值。
func aiImageRepoVisionNestedAnalysisDecoded(
	t *testing.T,
) map[string]any {
	t.Helper()

	var decoded any

	if err := json.Unmarshal(
		[]byte(aiImageRepoVisionNestedAnalysisJSON),
		&decoded,
	); err != nil {
		t.Fatalf("嵌套夹具不是合法 JSON：%s", describeAIImageRepoProbeError(err))
	}

	object, isObject := decoded.(map[string]any)
	if !isObject {
		t.Fatalf("嵌套夹具顶层必须是对象")
	}

	return object
}

// aiImageRepoVisionNestedAnalysisEncoded 把通用值编码成紧凑 JSON。
func aiImageRepoVisionNestedAnalysisEncoded(
	t *testing.T,
	value any,
) string {
	t.Helper()

	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("重新编码嵌套夹具失败：%s", describeAIImageRepoProbeError(err))
	}

	return string(encoded)
}

// aiImageRepoVisionNestedAnalysisWith 返回把指定嵌套取值改掉的分析 JSON。
//
// path 由对象键与数组下标组成，例如
// []any{"images", 0, "observations", 0, "region", "height"}。
//
// 返回值与夹具在键序上一致（同样经过"解码成通用值再重新编码"），唯一差别就是
// path 指向的那个取值：这样用例红了就只能是那个取值造成的。
func aiImageRepoVisionNestedAnalysisWith(
	t *testing.T,
	path []any,
	value any,
) string {
	t.Helper()

	updated := aiImageRepoVisionNestedAnalysisSet(
		t,
		aiImageRepoVisionNestedAnalysisDecoded(t),
		path,
		value,
	)

	return aiImageRepoVisionNestedAnalysisEncoded(t, updated)
}

// aiImageRepoVisionNestedAnalysisSet 按路径写入取值，返回顶层值。
//
// 路径每一段必须真实存在：定位失败直接失败，不允许"夹具没改到却报通过"。
func aiImageRepoVisionNestedAnalysisSet(
	t *testing.T,
	root map[string]any,
	path []any,
	value any,
) map[string]any {
	t.Helper()

	if len(path) == 0 {
		t.Fatalf("夹具路径不能为空")
	}

	var current any = root

	for index, step := range path {
		last := index == len(path)-1

		switch key := step.(type) {
		case string:
			object, isObject := current.(map[string]any)
			if !isObject {
				t.Fatalf("夹具路径第 %d 段要求对象", index)
			}

			if _, found := object[key]; !found {
				t.Fatalf("夹具路径第 %d 段的键 %q 不存在", index, key)
			}

			if last {
				object[key] = value
				return root
			}

			current = object[key]

		case int:
			array, isArray := current.([]any)
			if !isArray || key < 0 || key >= len(array) {
				t.Fatalf("夹具路径第 %d 段要求数组下标 %d", index, key)
			}

			if last {
				array[key] = value
				return root
			}

			current = array[key]

		default:
			t.Fatalf("夹具路径第 %d 段既不是键也不是下标", index)
		}
	}

	return root
}

// aiImageRepoVisionNestedAnalysisImagesReversed 返回把 images 数组顺序颠倒后的分析 JSON。
//
// 元素集合完全相同，只有数组顺序不同：图片顺序是业务含义（第一张、第二张），
// 规范化不得对数组排序。
func aiImageRepoVisionNestedAnalysisImagesReversed(
	t *testing.T,
) string {
	t.Helper()

	root := aiImageRepoVisionNestedAnalysisDecoded(t)

	images, isArray := root["images"].([]any)
	if !isArray || len(images) < 2 {
		t.Fatalf("嵌套夹具的 images 必须是至少两个元素的数组")
	}

	reversed := make([]any, 0, len(images))

	for index := len(images) - 1; index >= 0; index-- {
		reversed = append(reversed, images[index])
	}

	root["images"] = reversed

	return aiImageRepoVisionNestedAnalysisEncoded(t, root)
}

// aiImageRepoVisionStored 是直接读库得到的视觉分析行，与仓储返回结构相互独立。
type aiImageRepoVisionStored struct {
	id string

	messageID string

	agentRunID *string

	sourceFingerprint []byte

	status string

	modelName string

	promptVersion string

	schemaVersion string

	analysisJSON string

	compactProjection string

	createdAt time.Time

	updatedAt time.Time

	version int

	repaired bool
}

// aiImageRepoVisionReadStored 按幂等键读取数据库真实取值。
func aiImageRepoVisionReadStored(
	t *testing.T,
	pool *pgxpool.Pool,
	messageID string,
	fingerprint []byte,
) (aiImageRepoVisionStored, bool) {
	t.Helper()

	var stored aiImageRepoVisionStored
	var agentRunID *string

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT
			id::text,
			message_id::text,
			agent_run_id::text,
			source_fingerprint,
			status,
			model_name,
			prompt_version,
			schema_version,
			analysis_json::text,
			compact_projection,
			created_at,
			updated_at,
			version,
			repaired
		FROM message_vision_analyses
		WHERE message_id = $1::uuid
			AND source_fingerprint = $2::bytea
		`,
		messageID,
		fingerprint,
	).Scan(
		&stored.id,
		&stored.messageID,
		&agentRunID,
		&stored.sourceFingerprint,
		&stored.status,
		&stored.modelName,
		&stored.promptVersion,
		&stored.schemaVersion,
		&stored.analysisJSON,
		&stored.compactProjection,
		&stored.createdAt,
		&stored.updatedAt,
		&stored.version,
		&stored.repaired,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return stored, false
	}

	if err != nil {
		t.Fatalf("读取视觉分析行失败：%s", describeAIImageRepoProbeError(err))
	}

	stored.agentRunID = agentRunID

	return stored, true
}

// aiImageRepoVisionCountAll 统计表内全部行，用于"没有留下任何行"的反证。
func aiImageRepoVisionCountAll(
	t *testing.T,
	pool *pgxpool.Pool,
) int {
	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		"SELECT count(*) FROM message_vision_analyses",
	).Scan(&count)
	if err != nil {
		t.Fatalf("统计视觉分析行失败：%s", describeAIImageRepoProbeError(err))
	}

	return count
}

// aiImageRepoVisionCountForRun 统计某次运行名下的分析行数。
//
// "一次运行一份分析"是运行侧的唯一约束，这个计数用来直接断言关系不成立时
// 零写入。
func aiImageRepoVisionCountForRun(
	t *testing.T,
	pool *pgxpool.Pool,
	runID string,
) int {
	t.Helper()

	var count int

	err := pool.QueryRow(
		context.Background(),
		`
		SELECT count(*)
		FROM message_vision_analyses
		WHERE agent_run_id = $1::uuid
		`,
		runID,
	).Scan(&count)
	if err != nil {
		t.Fatalf("统计运行名下分析行失败：%s", describeAIImageRepoProbeError(err))
	}

	return count
}

// requireAIImageRepoVisionJSONEqual 按解码后的取值比较两份分析 JSON。
//
// JSONB 会重排键并规范化空白，因此字符串相等不是正确口径。
func requireAIImageRepoVisionJSONEqual(
	t *testing.T,
	expected string,
	actual string,
	label string,
) {
	t.Helper()

	var expectedValue any
	var actualValue any

	if err := json.Unmarshal([]byte(expected), &expectedValue); err != nil {
		t.Fatalf("%s：期望取值不是合法 JSON：%s", label, describeAIImageRepoProbeError(err))
	}

	if err := json.Unmarshal([]byte(actual), &actualValue); err != nil {
		t.Fatalf("%s：实际取值不是合法 JSON：%s", label, describeAIImageRepoProbeError(err))
	}

	if !reflect.DeepEqual(expectedValue, actualValue) {
		t.Fatalf("%s：分析 JSON 取值不一致", label)
	}
}

// requireAIImageRepoVisionStored 断言读库行与保存结果、输入三方一致。
func requireAIImageRepoVisionStored(
	t *testing.T,
	stored aiImageRepoVisionStored,
	result *SaveMessageVisionAnalysisResult,
	input SaveMessageVisionAnalysisInput,
	label string,
) {
	t.Helper()

	if result == nil {
		t.Fatalf("%s：保存结果为空", label)
	}

	analysis := result.Analysis

	if stored.messageID != input.MessageID ||
		analysis.MessageID != input.MessageID {
		t.Fatalf("%s：消息编号不一致", label)
	}

	if stored.agentRunID == nil || *stored.agentRunID != input.AgentRunID {
		t.Fatalf("%s：运行编号不一致", label)
	}

	if analysis.AgentRunID == nil || *analysis.AgentRunID != input.AgentRunID {
		t.Fatalf("%s：返回的运行编号不一致", label)
	}

	if !bytes.Equal(stored.sourceFingerprint, input.SourceFingerprint) ||
		!bytes.Equal(analysis.SourceFingerprint, input.SourceFingerprint) {
		t.Fatalf("%s：来源指纹不是原始 32 字节输入", label)
	}

	if stored.status != input.Status ||
		stored.modelName != input.ModelName ||
		stored.promptVersion != input.PromptVersion ||
		stored.schemaVersion != input.SchemaVersion {
		t.Fatalf("%s：状态或版本字段与输入不一致", label)
	}

	if stored.compactProjection != input.CompactProjection ||
		analysis.CompactProjection != input.CompactProjection {
		t.Fatalf("%s：精简投影与输入不一致", label)
	}

	if stored.repaired != input.Repaired || analysis.Repaired != input.Repaired {
		t.Fatalf(
			"%s：repaired 必须原样落库，期望 %v",
			label,
			input.Repaired,
		)
	}

	requireAIImageRepoVisionJSONEqual(
		t,
		string(input.AnalysisJSON),
		stored.analysisJSON,
		label+"：落库分析 JSON",
	)

	if stored.version != 1 || analysis.Version != 1 {
		t.Fatalf("%s：新行版本号必须是 1", label)
	}

	if !stored.createdAt.Equal(stored.updatedAt) {
		t.Fatalf("%s：新行 created_at 与 updated_at 必须同刻", label)
	}

	if stored.id != analysis.ID {
		t.Fatalf("%s：返回的行编号与数据库不一致", label)
	}
}

// TestAIImageRepository_SaveMessageVisionAnalysisPersistsAllColumns 验证新鲜分析与
// 复用分析都能把全部字段落库。
//
// repaired 独立成列：新鲜分析写 false，复用分析写 true，两者都必须原样读回。
func TestAIImageRepository_SaveMessageVisionAnalysisPersistsAllColumns(t *testing.T) {
	cases := []struct {
		name     string
		repaired bool
	}{
		{name: "新鲜分析 repaired=false", repaired: false},
		{name: "复用分析 repaired=true", repaired: true},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAIImageRepoVisionFixture(t)

			input := aiImageRepoVisionBaseInput(t, fixture)
			input.Repaired = test.repaired

			before := aiImageRepoDBTime(t, fixture.pool)

			result, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				input,
			)
			requireAIImageRepoNoError(t, err, "保存视觉分析")

			if result.Replayed {
				t.Fatalf("首次保存不得是重放")
			}

			after := aiImageRepoDBTime(t, fixture.pool)

			requireAIImageRepoBetween(
				t,
				result.Analysis.CreatedAt,
				before,
				after,
				"新行创建时间",
			)

			stored, found := aiImageRepoVisionReadStored(
				t,
				fixture.pool,
				input.MessageID,
				input.SourceFingerprint,
			)
			if !found {
				t.Fatalf("保存后必须能按幂等键读到行")
			}

			requireAIImageRepoVisionStored(t, stored, result, input, test.name)

			if count := aiImageRepoVisionCountAll(t, fixture.pool); count != 1 {
				t.Fatalf("表内行数 = %d，期望 1", count)
			}

			// 返回的指纹不能与调用方传入的切片共享底层数组：这里改写输入后再看。
			for index := range input.SourceFingerprint {
				input.SourceFingerprint[index] = 0x00
			}

			if !bytes.Equal(result.Analysis.SourceFingerprint, stored.sourceFingerprint) {
				t.Fatalf("返回的指纹被调用方改写污染")
			}
		})
	}
}

// TestAIImageRepository_SaveMessageVisionAnalysisReplaysIdenticalInput 验证幂等重放。
//
// 同一幂等键与同一份内容重复保存必须读回同一行、不产生第二次写入；分析 JSON 的
// 键顺序与空白差异不算内容差异，因为 JSONB 本来就会重排键并规范化空白。
func TestAIImageRepository_SaveMessageVisionAnalysisReplaysIdenticalInput(t *testing.T) {
	cases := []struct {
		name     string
		repaired bool
		mutate   func(input *SaveMessageVisionAnalysisInput)
	}{
		{name: "完全相同的输入"},
		{
			name: "分析 JSON 键顺序与空白不同",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.AnalysisJSON = json.RawMessage(
					"{ \"problem\" : \"求角 A 的度数\" ,\n\"schema_version\": \"vision-analysis-v1\" }",
				)
			},
		},
		{
			name:     "复用分析重放",
			repaired: true,
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				// 内容相同、写法不同：键顺序与空白都会变，JSONB 归一化后仍是同一份。
				input.AnalysisJSON = json.RawMessage(
					"{\n  \"problem\": \"求角 A 的度数\" ,\n  \"schema_version\": \"vision-analysis-v1\"\n}",
				)
				input.SourceFingerprint = append(
					[]byte(nil),
					input.SourceFingerprint...,
				)
			},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAIImageRepoVisionFixture(t)

			input := aiImageRepoVisionBaseInput(t, fixture)
			input.Repaired = test.repaired

			first, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				input,
			)
			requireAIImageRepoNoError(t, err, "首次保存")

			if first.Replayed {
				t.Fatalf("首次保存不得是重放")
			}

			replay := input

			if test.mutate != nil {
				test.mutate(&replay)
			}

			second, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				replay,
			)
			requireAIImageRepoNoError(t, err, "重放保存")

			if !second.Replayed {
				t.Fatalf("相同内容再次保存必须是幂等重放")
			}

			if second.Analysis.ID != first.Analysis.ID ||
				!second.Analysis.CreatedAt.Equal(first.Analysis.CreatedAt) {
				t.Fatalf("重放必须读回同一行，不得产生新行")
			}

			if count := aiImageRepoVisionCountAll(t, fixture.pool); count != 1 {
				t.Fatalf("表内行数 = %d，期望 1", count)
			}
		})
	}
}

// TestAIImageRepository_SaveMessageVisionAnalysisReplaysNestedKeyOrder 验证嵌套层级
// 的键序不影响幂等判定。
//
// 只规范化顶层键是不够的：JSONB 会重排数组里嵌套对象的键，也会重排更深一层的
// region 对象。这里用一份接近真实读图结果的分析，先按一种键序写入，再按另一种
// 键序（每一层都不同）重放，必须判定为同一份分析，且不新增行。
func TestAIImageRepository_SaveMessageVisionAnalysisReplaysNestedKeyOrder(
	t *testing.T,
) {
	fixture := newAIImageRepoVisionFixture(t)

	if aiImageRepoVisionNestedAnalysisJSON ==
		aiImageRepoVisionNestedAnalysisReorderedJSON {
		t.Fatalf("两种键序必须是不同的文本，否则这条用例空过")
	}

	// 两个变体必须真的是同一份分析：否则下面测到的是内容冲突，不是键序。
	requireAIImageRepoVisionJSONEqual(
		t,
		aiImageRepoVisionNestedAnalysisJSON,
		aiImageRepoVisionNestedAnalysisReorderedJSON,
		"嵌套夹具的两个键序变体",
	)

	input := aiImageRepoVisionInput(
		t,
		fixture.messageID,
		fixture.runID,
		"求角 A 的度数",
		aiImageRepoVisionImages(0x2A, 0x3B),
		aiImageRepoVisionNestedAnalysisJSON,
		"视觉状态：sufficient；题目：求角 A 的度数",
		false,
	)

	first, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		input,
	)
	requireAIImageRepoNoError(t, err, "首次保存嵌套分析")

	if first.Replayed {
		t.Fatalf("首次保存不得是重放")
	}

	stored, found := aiImageRepoVisionReadStored(
		t,
		fixture.pool,
		input.MessageID,
		input.SourceFingerprint,
	)
	if !found {
		t.Fatalf("首次保存后必须能读到行")
	}

	// 前提：JSONB 确实重排了嵌套键，读回来的文本与写入时不同。否则这组用例会在
	// "数据库没有重排"的情况下空过。
	if stored.analysisJSON == string(input.AnalysisJSON) {
		t.Fatalf("JSONB 必须重排嵌套键，测试前提不成立")
	}

	replay := input
	replay.AnalysisJSON = json.RawMessage(
		aiImageRepoVisionNestedAnalysisReorderedJSON,
	)

	second, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		replay,
	)
	requireAIImageRepoNoError(t, err, "按另一种键序重放")

	if !second.Replayed {
		t.Fatalf("同语义、不同层级键序必须判定为幂等重放")
	}

	if second.Analysis.ID != first.Analysis.ID ||
		!second.Analysis.CreatedAt.Equal(first.Analysis.CreatedAt) {
		t.Fatalf("重放必须读回同一行，不得产生新行")
	}

	if count := aiImageRepoVisionCountAll(t, fixture.pool); count != 1 {
		t.Fatalf("重放不得新增行，实际行数 = %d", count)
	}
}

// TestAIImageRepository_SaveMessageVisionAnalysisRejectsNestedChanges 验证嵌套取值的
// 真实变化仍然判定为冲突。
//
// 键序归一化不能把"取值变了"一起归一化掉：数组里嵌套对象的取值、更深一层的
// region 坐标、数组顺序、顶层数组元素的取值，任何一处变化都必须返回稳定冲突，
// 并且零写入、既有行不变。
func TestAIImageRepository_SaveMessageVisionAnalysisRejectsNestedChanges(
	t *testing.T,
) {
	cases := []struct {
		name  string
		build func(t *testing.T) string
	}{
		{
			name: "数组里的观察文本变化",
			build: func(t *testing.T) string {
				return aiImageRepoVisionNestedAnalysisWith(
					t,
					[]any{"images", 0, "observations", 0, "text"},
					"题干写明 AB = 13，BC = 15，AC = 14",
				)
			},
		},
		{
			name: "更深一层的 region 坐标变化",
			build: func(t *testing.T) string {
				return aiImageRepoVisionNestedAnalysisWith(
					t,
					[]any{
						"images", 0, "observations", 0, "region", "height",
					},
					0.25,
				)
			},
		},
		{
			name: "数组元素的取值变化",
			build: func(t *testing.T) string {
				return aiImageRepoVisionNestedAnalysisWith(
					t,
					[]any{"images", 1, "quality_issues"},
					[]any{"cropped"},
				)
			},
		},
		{
			name: "顶层数组元素的取值变化",
			build: func(t *testing.T) string {
				return aiImageRepoVisionNestedAnalysisWith(
					t,
					[]any{"uncertainties", 0, "description"},
					"顶点字母 C 的标注略有模糊",
				)
			},
		},
		{
			name:  "图片数组顺序变化",
			build: aiImageRepoVisionNestedAnalysisImagesReversed,
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAIImageRepoVisionFixture(t)

			input := aiImageRepoVisionInput(
				t,
				fixture.messageID,
				fixture.runID,
				"求角 A 的度数",
				aiImageRepoVisionImages(0x2A, 0x3B),
				aiImageRepoVisionNestedAnalysisJSON,
				"视觉状态：sufficient；题目：求角 A 的度数",
				false,
			)

			first, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				input,
			)
			requireAIImageRepoNoError(t, err, "首次保存嵌套分析")

			storedBefore, found := aiImageRepoVisionReadStored(
				t,
				fixture.pool,
				input.MessageID,
				input.SourceFingerprint,
			)
			if !found {
				t.Fatalf("首次保存后必须能读到行")
			}

			changed := test.build(t)
			if changed == aiImageRepoVisionNestedAnalysisJSON {
				t.Fatalf("用例必须真的改到夹具，否则是空证明")
			}

			conflict := input
			conflict.AnalysisJSON = json.RawMessage(changed)

			result, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				conflict,
			)
			requireAIImageRepoError(
				t,
				err,
				ErrVisionAnalysisStateConflict,
				"嵌套取值变化",
			)

			if result != nil {
				t.Fatalf("冲突保存不得返回结果")
			}

			if count := aiImageRepoVisionCountAll(t, fixture.pool); count != 1 {
				t.Fatalf("冲突保存不得新增行，实际行数 = %d", count)
			}

			storedAfter, _ := aiImageRepoVisionReadStored(
				t,
				fixture.pool,
				input.MessageID,
				input.SourceFingerprint,
			)

			if !reflect.DeepEqual(storedBefore, storedAfter) ||
				first.Analysis.ID != storedAfter.id {
				t.Fatalf("冲突保存不得改动既有行")
			}
		})
	}
}

// TestAIImageRepository_SaveMessageVisionAnalysisRejectsConflicts 验证冲突判定。
//
// 同一幂等键下内容不同的记录、同一运行已经产生过另一份分析、以及消息与运行
// 关系不一致都必须返回稳定状态冲突，并且不覆盖既有行。
func TestAIImageRepository_SaveMessageVisionAnalysisRejectsConflicts(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(
			t *testing.T,
			fixture aiImageRepoVisionFixture,
			input *SaveMessageVisionAnalysisInput,
		)
	}{
		{
			name: "同一键的分析内容不同",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				input.AnalysisJSON = json.RawMessage(
					`{"schema_version":"vision-analysis-v1","problem":"另一个题目"}`,
				)
			},
		},
		{
			name: "同一键的模型版本不同",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				input.ModelName = "vision-model-other"
			},
		},
		{
			name: "同一键的 repaired 不同",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				input.Repaired = true
			},
		},
		{
			name: "同一键的精简投影不同",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				input.CompactProjection = "视觉状态：sufficient\n题目：另一个题目"
			},
		},
		{
			name: "同一会话内运行搭配另一条已存在的用户消息",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				// 同一会话里确实存在第二条用户消息，运行也确实存在，但运行的
				// user_message_id 指向的是那条新消息、而不是本次要写的消息：
				// 两条记录都在、会话也相同，只有绑定关系不成立。
				//
				// 这里刻意换一次全新运行与一个没写过的来源指纹：运行名下的唯一
				// 索引与"消息 + 指纹"唯一键都帮不上忙，只有关系谓词能挡住这次
				// 写入，否则断言会变成"被别的约束兜住"的空证明。
				freshMessageID := fixture.addMessage(t, 2)

				input.AgentRunID = fixture.addRun(t, freshMessageID)
				input.MessageID = fixture.messageID
				input.SourceFingerprint = aiImageRepoVisionFingerprint(
					t,
					"同一会话关系用例的题目",
					aiImageRepoVisionImages(0x4A, 0x5B),
				)
			},
		},
		{
			name: "不同会话之间搭配已存在的运行与消息",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				// 消息在另一个会话里真实存在，运行也真实存在：跨会话配对同样
				// 必须在写入之前被拒绝，而不是靠运行名下的唯一索引兜住，因此
				// 这里同样换一次全新运行与一个没写过的来源指纹。
				freshMessageID := fixture.addMessage(t, 3)

				input.AgentRunID = fixture.addRun(t, freshMessageID)
				input.MessageID = fixture.addForeignConversationMessage(t)
				input.SourceFingerprint = aiImageRepoVisionFingerprint(
					t,
					"跨会话关系用例的题目",
					aiImageRepoVisionImages(0x6C, 0x7D),
				)
			},
		},
		{
			name: "消息编号不存在",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				input.MessageID = uuid.NewString()
			},
		},
		{
			name: "运行编号不存在",
			mutate: func(
				t *testing.T,
				fixture aiImageRepoVisionFixture,
				input *SaveMessageVisionAnalysisInput,
			) {
				input.AgentRunID = uuid.NewString()
			},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAIImageRepoVisionFixture(t)

			input := aiImageRepoVisionBaseInput(t, fixture)

			first, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				input,
			)
			requireAIImageRepoNoError(t, err, "首次保存")

			storedBefore, found := aiImageRepoVisionReadStored(
				t,
				fixture.pool,
				input.MessageID,
				input.SourceFingerprint,
			)
			if !found {
				t.Fatalf("首次保存后必须能读到行")
			}

			conflict := aiImageRepoVisionInput(
				t,
				input.MessageID,
				input.AgentRunID,
				"求角 A 的度数",
				aiImageRepoVisionImages(0x2A, 0x3B),
				string(input.AnalysisJSON),
				input.CompactProjection,
				input.Repaired,
			)

			test.mutate(t, fixture, &conflict)

			result, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				conflict,
			)

			requireAIImageRepoError(
				t,
				err,
				ErrVisionAnalysisStateConflict,
				"冲突保存",
			)

			if result != nil {
				t.Fatalf("冲突保存不得返回结果")
			}

			if count := aiImageRepoVisionCountAll(t, fixture.pool); count != 1 {
				t.Fatalf("冲突保存不得新增行，实际行数 = %d", count)
			}

			// 关系不成立的用例改用了一次全新运行：那笔运行名下必须一行都没有。
			// 复用既有运行的用例则要保持第一次保存的那一行。两种情况都是零新增。
			wantRunRows := 1
			if conflict.AgentRunID != fixture.runID {
				wantRunRows = 0
			}

			if count := aiImageRepoVisionCountForRun(
				t,
				fixture.pool,
				conflict.AgentRunID,
			); count != wantRunRows {
				t.Fatalf(
					"冲突保存后该运行名下分析行数 = %d，期望 %d",
					count,
					wantRunRows,
				)
			}

			storedAfter, _ := aiImageRepoVisionReadStored(
				t,
				fixture.pool,
				input.MessageID,
				input.SourceFingerprint,
			)

			if !reflect.DeepEqual(storedBefore, storedAfter) ||
				first.Analysis.ID != storedAfter.id {
				t.Fatalf("冲突保存不得改动既有行")
			}
		})
	}
}

// TestAIImageRepository_SaveMessageVisionAnalysisRejectsInvalidInputBeforeDatabase
// 验证全部前置校验都在访问数据库之前完成。
//
// 每个用例都要求固定输入错误，并且表内行数保持不变——这同时证明非法输入没有
// 走到数据库约束那一层。
func TestAIImageRepository_SaveMessageVisionAnalysisRejectsInvalidInputBeforeDatabase(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(input *SaveMessageVisionAnalysisInput)
	}{
		{
			name: "消息编号非法",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.MessageID = "not-a-uuid"
			},
		},
		{
			name: "运行编号非法",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.AgentRunID = ""
			},
		},
		{
			name: "来源指纹 31 字节",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.SourceFingerprint = input.SourceFingerprint[:31]
			},
		},
		{
			name: "来源指纹 33 字节",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.SourceFingerprint = append(input.SourceFingerprint, 0x00)
			},
		},
		{
			name: "来源指纹为空",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.SourceFingerprint = nil
			},
		},
		{
			name: "状态非法",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.Status = "reading"
			},
		},
		{
			name: "模型版本为空",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.ModelName = ""
			},
		},
		{
			name: "模型版本带首尾空白",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.ModelName = " vision-model-test "
			},
		},
		{
			name: "提示词版本超过 100 字符",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.PromptVersion = strings.Repeat("测", 101)
			},
		},
		{
			name: "结构版本不是合法 UTF-8",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.SchemaVersion = string([]byte{0xff, 0xfe})
			},
		},
		{
			name: "分析 JSON 为空",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.AnalysisJSON = nil
			},
		},
		{
			name: "分析 JSON 不是对象",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.AnalysisJSON = json.RawMessage(`["sufficient"]`)
			},
		},
		{
			name: "分析 JSON 超过 64 KiB",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.AnalysisJSON = json.RawMessage(
					`{"payload":"` +
						strings.Repeat("a", visionAnalysisAnalysisJSONMaxBytes) +
						`"}`,
				)
			},
		},
		{
			name: "精简投影为空",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.CompactProjection = "   "
			},
		},
		{
			name: "精简投影超过 4000 字符",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.CompactProjection = strings.Repeat(
					"测",
					visionAnalysisCompactProjectionMaxLength+1,
				)
			},
		},
		{
			name: "精简投影含回车符",
			mutate: func(input *SaveMessageVisionAnalysisInput) {
				input.CompactProjection = "视觉状态：sufficient\r\n题目：求角 A"
			},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAIImageRepoVisionFixture(t)

			input := aiImageRepoVisionBaseInput(t, fixture)
			test.mutate(&input)

			before := aiImageRepoVisionCountAll(t, fixture.pool)

			result, err := fixture.repo.SaveMessageVisionAnalysis(
				context.Background(),
				input,
			)

			requireAIImageRepoError(
				t,
				err,
				ErrInvalidVisionAnalysisInput,
				"非法保存输入",
			)

			if result != nil {
				t.Fatalf("非法输入不得返回结果")
			}

			if after := aiImageRepoVisionCountAll(t, fixture.pool); after != before {
				t.Fatalf("非法输入不得触达数据库，行数从 %d 变为 %d", before, after)
			}
		})
	}

	t.Run("接近上限的合法分析可以写入", func(t *testing.T) {
		fixture := newAIImageRepoVisionFixture(t)

		payload := `{"payload":"` + strings.Repeat("a", 65000) + `"}`

		if len(payload) >= visionAnalysisAnalysisJSONMaxBytes {
			t.Fatalf("用例构造有误：期望恰好小于本地上限")
		}

		input := aiImageRepoVisionBaseInput(t, fixture)
		input.AnalysisJSON = json.RawMessage(payload)

		result, err := fixture.repo.SaveMessageVisionAnalysis(
			context.Background(),
			input,
		)
		requireAIImageRepoNoError(t, err, "保存接近上限的分析")

		stored, found := aiImageRepoVisionReadStored(
			t,
			fixture.pool,
			input.MessageID,
			input.SourceFingerprint,
		)
		if !found {
			t.Fatalf("接近上限的分析必须落库")
		}

		requireAIImageRepoVisionJSONEqual(
			t,
			payload,
			stored.analysisJSON,
			"接近上限的分析 JSON",
		)

		if !reflect.DeepEqual(stored.status, result.Analysis.Status) {
			t.Fatalf("返回状态与落库状态不一致")
		}
	})
}

// ---------------------------------------------------------------------------
// 任务 11：视觉分析候选读取
// ---------------------------------------------------------------------------

// aiImageRepoVisionRetryChain 汇总候选读取测试的重试链。
type aiImageRepoVisionRetryChain struct {
	fixture runImageFixture

	images []VisionSourceFingerprintImage

	parent *AgentRunTurn

	retried *AgentRunTurn
}

// aiImageRepoVisionImagesOf 把一次运行的图片快照转成指纹输入。
//
// ordinal 取快照顺序（快照本身按 message_images.ordinal 升序），内容摘要直接用
// 图片行的原始 32 字节：这正是调用方在重试时应当交给仓储的当前输入。
func aiImageRepoVisionImagesOf(
	images []model.AIImage,
) []VisionSourceFingerprintImage {
	ordered := make([]VisionSourceFingerprintImage, 0, len(images))

	for index, image := range images {
		ordered = append(ordered, VisionSourceFingerprintImage{
			Ordinal: index + 1,
			ID:      image.ID,
			SHA256:  image.SHA256,
		})
	}

	return ordered
}

// newAIImageRepoVisionRetryChain 建立"父运行 -> 直接重试"链路。
//
// 父运行是带两张图片的主线运行：先失败再重试。重试复制父运行的消息内容并在同一
// 顺序上重新锁定同一批图片，因此两次运行的视觉来源输入完全一致——这正是复用
// 能够成立的前提，也是本组用例断言不变量的一部分。
func newAIImageRepoVisionRetryChain(t *testing.T) aiImageRepoVisionRetryChain {
	t.Helper()

	fixture := newRunImageFixture(t)

	imageIDs := []string{
		insertRunImageRow(
			t,
			fixture,
			"vision-a",
			model.AIImageStatusReady,
			time.Now(),
		),
		insertRunImageRow(
			t,
			fixture,
			"vision-b",
			model.AIImageStatusReady,
			time.Now(),
		),
	}

	parent, err := createRunImagePending(
		t,
		fixture,
		fixture.images.conversationID,
		"vision_parent_"+uuid.NewString(),
		"求角 A 的度数",
		imageIDs,
		time.Hour,
	)
	requireAIImageRepoNoError(t, err, "创建父运行")

	retried := aiImageRepoVisionFailAndRetry(t, fixture, parent)

	if retried.UserMessage.Content != parent.UserMessage.Content ||
		len(retried.Images) != len(parent.Images) {
		t.Fatalf("重试必须复制父运行正文与图片")
	}

	images := aiImageRepoVisionImagesOf(retried.Images)

	if len(images) != len(parent.Images) {
		t.Fatalf("重试图片快照长度与父运行不一致")
	}

	for index, image := range images {
		if image.ID != parent.Images[index].ID ||
			!bytes.Equal(image.SHA256, parent.Images[index].SHA256) {
			t.Fatalf("重试图片快照与父运行不一致")
		}
	}

	return aiImageRepoVisionRetryChain{
		fixture: fixture,
		images:  images,
		parent:  parent,
		retried: retried,
	}
}

// aiImageRepoVisionFailRun 把一次运行推进到失败。
//
// 失败之后的运行是终态：它自己还没有重试子运行，因此可以安全地充当另一条运行的
// retry_of_run_id 目标（idx_agent_runs_retry_parent_unique 只允许每个父运行持有
// 一个重试子运行，直接拿已经重试过的父运行去挂旁路运行会撞唯一约束）。
func aiImageRepoVisionFailRun(
	t *testing.T,
	fixture runImageFixture,
	from *AgentRunTurn,
) {
	t.Helper()

	ctx := context.Background()

	started, err := fixture.runs.Start(
		ctx,
		from.Run.ID,
		from.Run.Version,
		time.Now(),
	)
	requireAIImageRepoNoError(t, err, "启动运行")

	_, err = fixture.runs.Fail(ctx, FailAgentRunInput{
		RunID:           started.ID,
		ExpectedVersion: started.Version,
		FinishedAt:      time.Now().Add(time.Second),
		ErrorCode:       "MODEL_ERROR",
		ErrorMessage:    "模型调用失败",
	})
	requireAIImageRepoNoError(t, err, "失败运行")
}

// aiImageRepoVisionFailAndRetry 把一次运行推进到失败，再发起一次直接重试。
func aiImageRepoVisionFailAndRetry(
	t *testing.T,
	fixture runImageFixture,
	from *AgentRunTurn,
) *AgentRunTurn {
	t.Helper()

	aiImageRepoVisionFailRun(t, fixture, from)

	retried, err := fixture.runs.RetryMain(
		context.Background(),
		RetryMainAgentRunInput{
			UserID:          fixture.images.userID,
			ParentRequestID: from.Run.RequestID,
			RequestID:       "vision_retry_" + uuid.NewString(),
			BoundTTL:        time.Hour,
		},
	)
	requireAIImageRepoNoError(t, err, "直接重试")

	return retried
}

// aiImageRepoVisionSaveForTurn 在某次运行上保存一份视觉分析。
//
// 分析挂在这次运行自己的用户消息上，并由这次运行产生，满足候选读取的全部关系
// 条件；正文与图片取该运行的当前输入。
func aiImageRepoVisionSaveForTurn(
	t *testing.T,
	chain aiImageRepoVisionRetryChain,
	turn *AgentRunTurn,
	repaired bool,
) *SaveMessageVisionAnalysisResult {
	t.Helper()

	input := aiImageRepoVisionInput(
		t,
		turn.UserMessage.ID,
		turn.Run.ID,
		turn.UserMessage.Content,
		chain.images,
		`{"schema_version":"vision-analysis-v1","problem":"求角 A 的度数"}`,
		"视觉状态：sufficient；题目：求角 A 的度数",
		repaired,
	)

	result, err := chain.fixture.images.repo.SaveMessageVisionAnalysis(
		context.Background(),
		input,
	)
	requireAIImageRepoNoError(t, err, "保存运行上的视觉分析")

	return result
}

// aiImageRepoVisionLoadCandidate 读取候选。
func aiImageRepoVisionLoadCandidate(
	t *testing.T,
	chain aiImageRepoVisionRetryChain,
	runID string,
	userID string,
	conversationID string,
	content string,
	images []VisionSourceFingerprintImage,
) (*model.MessageVisionAnalysis, error) {
	t.Helper()

	return chain.fixture.images.repo.LoadVisionAnalysisCandidate(
		context.Background(),
		VisionAnalysisCandidateQuery{
			RunID:          runID,
			UserID:         userID,
			ConversationID: conversationID,
			MessageContent: content,
			Images:         images,
		},
	)
}

// requireAIImageRepoVisionNoCandidate 断言没有候选。
//
// 没有候选不是错误：调用方应当照常下载并按新结果读图。
func requireAIImageRepoVisionNoCandidate(
	t *testing.T,
	candidate *model.MessageVisionAnalysis,
	err error,
	label string,
) {
	t.Helper()

	requireAIImageRepoNoError(t, err, label)

	if candidate != nil {
		t.Fatalf("%s：期望没有候选，实际返回了 %s", label, candidate.ID)
	}
}

// TestAIImageRepository_LoadVisionAnalysisCandidateReturnsDirectParentAnalysis 验证
// 直接重试父运行已经持久化的分析会被当作候选返回。
//
// 新鲜分析与复用分析（repaired=true）都要覆盖：repaired 必须一路传到复用结果。
func TestAIImageRepository_LoadVisionAnalysisCandidateReturnsDirectParentAnalysis(t *testing.T) {
	cases := []struct {
		name     string
		repaired bool
	}{
		{name: "新鲜分析作为候选", repaired: false},
		{name: "复用分析作为候选", repaired: true},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			chain := newAIImageRepoVisionRetryChain(t)

			saved := aiImageRepoVisionSaveForTurn(
				t,
				chain,
				chain.parent,
				test.repaired,
			)

			candidate, err := aiImageRepoVisionLoadCandidate(
				t,
				chain,
				chain.retried.Run.ID,
				chain.fixture.images.userID,
				chain.retried.Run.ConversationID,
				chain.retried.UserMessage.Content,
				chain.images,
			)
			requireAIImageRepoNoError(t, err, "读取候选")

			if candidate == nil {
				t.Fatalf("直接父运行的已完成分析必须作为候选返回")
			}

			if candidate.ID != saved.Analysis.ID ||
				candidate.MessageID != chain.parent.UserMessage.ID {
				t.Fatalf("候选不是父运行用户消息上的那一行")
			}

			if candidate.AgentRunID == nil ||
				*candidate.AgentRunID != chain.parent.Run.ID {
				t.Fatalf("候选必须由父运行产生")
			}

			if candidate.Repaired != test.repaired {
				t.Fatalf(
					"候选的 repaired = %v，期望 %v",
					candidate.Repaired,
					test.repaired,
				)
			}

			if !bytes.Equal(
				candidate.SourceFingerprint,
				saved.Analysis.SourceFingerprint,
			) {
				t.Fatalf("候选指纹与已保存行不一致")
			}

			if candidate.CompactProjection != saved.Analysis.CompactProjection {
				t.Fatalf("候选精简投影与已保存行不一致")
			}

			requireAIImageRepoVisionJSONEqual(
				t,
				string(saved.Analysis.AnalysisJSON),
				string(candidate.AnalysisJSON),
				"候选分析 JSON",
			)
		})
	}

	t.Run("父运行没有分析时没有候选", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.retried.Run.ID,
			chain.fixture.images.userID,
			chain.retried.Run.ConversationID,
			chain.retried.UserMessage.Content,
			chain.images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "父运行没有分析")
	})
}

// TestAIImageRepository_LoadVisionAnalysisCandidateRequiresExactMatch 验证候选必须
// 同时满足用户、会话、主线运行与来源指纹，任何一项不匹配都不返回候选。
//
// 不返回候选不是错误：版本或输入不兼容时调用方应当正常重新读图。
func TestAIImageRepository_LoadVisionAnalysisCandidateRequiresExactMatch(t *testing.T) {
	t.Run("用户不匹配", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.retried.Run.ID,
			createAIImageRepoOtherUser(t, chain.fixture.pool),
			chain.retried.Run.ConversationID,
			chain.retried.UserMessage.Content,
			chain.images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "用户不匹配")
	})

	t.Run("会话不匹配", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.retried.Run.ID,
			chain.fixture.images.userID,
			createRunImageConversation(t, chain.fixture, "另一个会话"),
			chain.retried.UserMessage.Content,
			chain.images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "会话不匹配")
	})

	t.Run("正文不匹配", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.retried.Run.ID,
			chain.fixture.images.userID,
			chain.retried.Run.ConversationID,
			"求角 B 的度数",
			chain.images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "正文不匹配")
	})

	t.Run("图片内容不匹配", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		images := aiImageRepoVisionImagesOf(chain.retried.Images)
		images[1].SHA256 = aiImageSchemaSHA256(0x99)

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.retried.Run.ID,
			chain.fixture.images.userID,
			chain.retried.Run.ConversationID,
			chain.retried.UserMessage.Content,
			images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "图片内容不匹配")
	})

	t.Run("图片编号不匹配", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		images := aiImageRepoVisionImagesOf(chain.retried.Images)
		images[0].ID = uuid.NewString()

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.retried.Run.ID,
			chain.fixture.images.userID,
			chain.retried.Run.ConversationID,
			chain.retried.UserMessage.Content,
			images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "图片编号不匹配")
	})

	t.Run("图片顺序不匹配", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		images := aiImageRepoVisionImagesOf(chain.retried.Images)
		images[0], images[1] = images[1], images[0]
		images[0].Ordinal = 1
		images[1].Ordinal = 2

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.retried.Run.ID,
			chain.fixture.images.userID,
			chain.retried.Run.ConversationID,
			chain.retried.UserMessage.Content,
			images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "图片顺序不匹配")
	})

	t.Run("当前运行不是重试", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		// 父运行本身没有 retry_of_run_id：复用只允许直接重试，普通运行没有候选。
		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			chain.parent.Run.ID,
			chain.fixture.images.userID,
			chain.parent.Run.ConversationID,
			chain.parent.UserMessage.Content,
			chain.images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "当前运行不是重试")
	})

	t.Run("当前运行是旁路运行", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

		// 旁路运行照样带上重试父运行，反证"光有 retry_of_run_id 不够，当前运行
		// 必须是主线"：先把第一个重试跑到终态，它就不再持有重试子运行；重试
		// 与父运行同会话，因此旁路运行这一侧只剩 mode 一个条件不满足。
		aiImageRepoVisionFailRun(t, chain.fixture, chain.retried)

		sideRunID := aiImageRepoVisionInsertSideRun(
			t,
			chain.fixture,
			chain.parent,
			chain.retried.Run.ID,
		)

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			sideRunID,
			chain.fixture.images.userID,
			chain.parent.Run.ConversationID,
			chain.parent.UserMessage.Content,
			chain.images,
		)
		requireAIImageRepoVisionNoCandidate(t, candidate, err, "旁路运行没有候选")
	})

	t.Run("编号非法", func(t *testing.T) {
		chain := newAIImageRepoVisionRetryChain(t)

		candidate, err := aiImageRepoVisionLoadCandidate(
			t,
			chain,
			"not-a-uuid",
			chain.fixture.images.userID,
			chain.retried.Run.ConversationID,
			chain.retried.UserMessage.Content,
			chain.images,
		)

		requireAIImageRepoError(
			t,
			err,
			ErrInvalidVisionAnalysisInput,
			"非法候选查询",
		)

		if candidate != nil {
			t.Fatalf("非法查询不得返回候选")
		}
	})
}

// aiImageRepoVisionInsertSideRun 插入一条旁路运行，可选的 retryOfRunID 非空时把
// 它挂到那条运行上。
//
// 旁路运行不能持有消息（agent_runs_mode_reference_check），因此只写旁路交互与
// 运行本身；它带着 retry_of_run_id 也仍然不满足"当前运行必须是主线"的条件。
// retryOfRunID 为空串表示不带重试父运行。
func aiImageRepoVisionInsertSideRun(
	t *testing.T,
	fixture runImageFixture,
	parent *AgentRunTurn,
	retryOfRunID string,
) string {
	t.Helper()

	ctx := context.Background()

	var sideThreadID string

	err := fixture.pool.QueryRow(
		ctx,
		`
		INSERT INTO side_threads (conversation_id, anchor_message_id)
		VALUES ($1::uuid, $2::uuid)
		RETURNING id::text
		`,
		parent.Run.ConversationID,
		parent.UserMessage.ID,
	).Scan(&sideThreadID)
	requireAIImageRepoNoError(t, err, "插入旁路线程")

	var sideInteractionID string

	err = fixture.pool.QueryRow(
		ctx,
		`
		INSERT INTO side_interactions (
			side_thread_id,
			turn_number,
			question_content
		)
		VALUES ($1::uuid, $2, $3)
		RETURNING id::text
		`,
		sideThreadID,
		1,
		"旁路问题",
	).Scan(&sideInteractionID)
	requireAIImageRepoNoError(t, err, "插入旁路交互")

	var sideRunID string

	err = fixture.pool.QueryRow(
		ctx,
		`
		INSERT INTO agent_runs (
			conversation_id,
			request_id,
			status,
			mode,
			side_interaction_id,
			retry_of_run_id
		)
		VALUES ($1::uuid, $2, $3, $4, $5::uuid, NULLIF($6, '')::uuid)
		RETURNING id::text
		`,
		parent.Run.ConversationID,
		"vision_side_"+uuid.NewString(),
		model.AgentRunStatusPending,
		model.AgentRunModeSide,
		sideInteractionID,
		retryOfRunID,
	).Scan(&sideRunID)
	requireAIImageRepoNoError(t, err, "插入旁路运行")

	return sideRunID
}

// TestAIImageRepository_LoadVisionAnalysisCandidateDoesNotFollowRetryChain 验证复用
// 只读直接父运行，绝不沿重试链向上递归搜索。
//
// 关键反证：祖父运行上已经有分析，但直接父运行上没有时，第二个重试仍然没有候选。
func TestAIImageRepository_LoadVisionAnalysisCandidateDoesNotFollowRetryChain(t *testing.T) {
	chain := newAIImageRepoVisionRetryChain(t)

	saved := aiImageRepoVisionSaveForTurn(t, chain, chain.parent, false)

	// 第一步：第一个重试的直接父运行（祖父）有分析，可以复用。
	first, err := aiImageRepoVisionLoadCandidate(
		t,
		chain,
		chain.retried.Run.ID,
		chain.fixture.images.userID,
		chain.retried.Run.ConversationID,
		chain.retried.UserMessage.Content,
		chain.images,
	)
	requireAIImageRepoNoError(t, err, "第一个重试读取候选")

	if first == nil || first.ID != saved.Analysis.ID {
		t.Fatalf("第一个重试应当读到父运行的分析")
	}

	second := aiImageRepoVisionFailAndRetry(t, chain.fixture, chain.retried)

	if second.Run.RetryOfRunID == nil ||
		*second.Run.RetryOfRunID != chain.retried.Run.ID {
		t.Fatalf("第二个重试的父运行必须是第一个重试")
	}

	// 第二步：祖父仍有分析，但直接父运行没有 —— 必须没有候选，不得沿链回溯。
	candidate, err := aiImageRepoVisionLoadCandidate(
		t,
		chain,
		second.Run.ID,
		chain.fixture.images.userID,
		second.Run.ConversationID,
		second.UserMessage.Content,
		chain.images,
	)
	requireAIImageRepoVisionNoCandidate(t, candidate, err, "第二个重试不沿链回溯")

	// 第三步：直接父运行自己产生分析后，第二个重试才读到它。
	reused := aiImageRepoVisionSaveForTurn(t, chain, chain.retried, true)

	candidate, err = aiImageRepoVisionLoadCandidate(
		t,
		chain,
		second.Run.ID,
		chain.fixture.images.userID,
		second.Run.ConversationID,
		second.UserMessage.Content,
		chain.images,
	)
	requireAIImageRepoNoError(t, err, "第二个重试读取直接父运行的复用分析")

	if candidate == nil {
		t.Fatalf("直接父运行已产生分析后必须返回候选")
	}

	if candidate.ID != reused.Analysis.ID ||
		candidate.ID == saved.Analysis.ID {
		t.Fatalf("候选必须是直接父运行的分析，而不是祖父那一份")
	}

	if !candidate.Repaired {
		t.Fatalf("复用分析必须带着 repaired=true 返回")
	}
}

// ---------------------------------------------------------------------------
// 任务 11：提交不确定性
// ---------------------------------------------------------------------------

// visionAnalysisCommitProbeLockKey 是安装视觉分析提交探针时使用的会话级咨询锁键。
//
// 与 ai_images 的提交探针使用不同键：两者互不阻塞，同时保证同一张表上的探针
// 安装跨进程串行。
const visionAnalysisCommitProbeLockKey = int64(2026092801)

const (
	visionAnalysisCommitProbeFunction = "message_vision_analyses_commit_probe"

	visionAnalysisCommitProbeTrigger = "message_vision_analyses_commit_probe_trigger"
)

// installAIImageRepoVisionAnalysisCommitProbe 在 message_vision_analyses 上安装一个
// 延迟约束触发器：新行的精简投影等于 marker 时在提交阶段抛错。
//
// 这样就能确定性地构造"插入已经返回行、提交却失败"的路径：错误只可能来自
// COMMIT，不可能来自本地校验或插入本身。marker 由调用方用随机值生成，只含
// 十六进制字符与连字符；PostgreSQL 的 DDL 不接受参数占位符，因此这里把 marker
// 作为字面量拼进 DDL，前提正是它不含引号。
//
// 安装与拆除都走同一条专用连接：咨询锁是会话级的，只有持有它的连接能解开。
// 返回的拆除函数是幂等的，测试里注册到 t.Cleanup。
func installAIImageRepoVisionAnalysisCommitProbe(
	t *testing.T,
	pool *pgxpool.Pool,
	marker string,
) func() {
	t.Helper()

	ctx := context.Background()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("获取提交探针连接失败：%s", describeAIImageRepoProbeError(err))
	}

	tornDown := false

	teardown := func() {
		if tornDown {
			return
		}

		tornDown = true

		teardownCtx, cancel := context.WithTimeout(
			ctx,
			aiImageRepoShortCtxTimeout,
		)
		defer cancel()

		if _, err := conn.Exec(
			teardownCtx,
			"DROP TRIGGER IF EXISTS "+visionAnalysisCommitProbeTrigger+
				" ON message_vision_analyses",
		); err != nil {
			t.Errorf("拆除视觉分析探针触发器失败：%s", describeAIImageRepoProbeError(err))
		}

		if _, err := conn.Exec(
			teardownCtx,
			"DROP FUNCTION IF EXISTS "+visionAnalysisCommitProbeFunction+"()",
		); err != nil {
			t.Errorf("拆除视觉分析探针函数失败：%s", describeAIImageRepoProbeError(err))
		}

		_, _ = conn.Exec(
			teardownCtx,
			"SELECT pg_advisory_unlock($1::bigint)",
			visionAnalysisCommitProbeLockKey,
		)

		conn.Release()
	}

	if _, err := conn.Exec(
		ctx,
		"SELECT pg_advisory_lock($1::bigint)",
		visionAnalysisCommitProbeLockKey,
	); err != nil {
		conn.Release()

		t.Fatalf("获取提交探针咨询锁失败：%s", describeAIImageRepoProbeError(err))
	}

	_, err = conn.Exec(
		ctx,
		`
		CREATE OR REPLACE FUNCTION `+visionAnalysisCommitProbeFunction+`()
		RETURNS trigger AS $probe$
		BEGIN
			IF NEW.compact_projection = TG_ARGV[0] THEN
				RAISE EXCEPTION 'vision analysis commit probe';
			END IF;

			RETURN NEW;
		END
		$probe$ LANGUAGE plpgsql
		`,
	)
	if err != nil {
		teardown()

		t.Fatalf("创建提交探针函数失败：%s", describeAIImageRepoProbeError(err))
	}

	_, err = conn.Exec(
		ctx,
		"DROP TRIGGER IF EXISTS "+visionAnalysisCommitProbeTrigger+
			" ON message_vision_analyses",
	)
	if err != nil {
		teardown()

		t.Fatalf("清理同名提交探针触发器失败：%s", describeAIImageRepoProbeError(err))
	}

	_, err = conn.Exec(
		ctx,
		`
		CREATE CONSTRAINT TRIGGER `+visionAnalysisCommitProbeTrigger+`
		AFTER INSERT ON message_vision_analyses
		DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW
		EXECUTE FUNCTION `+visionAnalysisCommitProbeFunction+`('`+marker+`')
		`,
	)
	if err != nil {
		teardown()

		t.Fatalf("创建提交探针触发器失败：%s", describeAIImageRepoProbeError(err))
	}

	return teardown
}

// TestAIImageRepository_SaveMessageVisionAnalysisCommitUncertain 验证提交失败只报告
// 结果不确定。
//
// 探针让提交阶段抛错，此时插入已经返回过行。保存必须返回固定哨兵错误、不携带
// 任何底层文本，既不报告成功也不报告冲突；表里不得留下这一行；连接池仍可继续
// 使用；拆掉探针之后同一份输入可以正常写入。
func TestAIImageRepository_SaveMessageVisionAnalysisCommitUncertain(t *testing.T) {
	fixture := newAIImageRepoVisionFixture(t)

	marker := "vision-analysis-commit-probe-" + uuid.NewString()

	teardown := installAIImageRepoVisionAnalysisCommitProbe(
		t,
		fixture.pool,
		marker,
	)
	t.Cleanup(teardown)

	input := aiImageRepoVisionInput(
		t,
		fixture.messageID,
		fixture.runID,
		"求角 A 的度数",
		aiImageRepoVisionImages(0x2A),
		`{"schema_version":"vision-analysis-v1","problem":"求角 A 的度数"}`,
		marker,
		false,
	)

	result, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		input,
	)

	requireAIImageRepoError(
		t,
		err,
		ErrVisionAnalysisSaveResultUncertain,
		"提交失败",
	)

	if result != nil {
		t.Fatalf("提交结果不确定时不得返回结果")
	}

	// 错误必须是裸哨兵：任何底层文本都会泄漏数据库细节，也会让上层把不确定
	// 结果误判成可重试的具体错误。
	if err.Error() != ErrVisionAnalysisSaveResultUncertain.Error() {
		t.Fatalf("提交失败的错误文本必须与哨兵一致，实际：%s", err.Error())
	}

	if _, found := aiImageRepoVisionReadStored(
		t,
		fixture.pool,
		input.MessageID,
		input.SourceFingerprint,
	); found {
		t.Fatalf("提交失败的插入不得留下行")
	}

	if count := aiImageRepoVisionCountAll(t, fixture.pool); count != 0 {
		t.Fatalf("提交失败后表内行数 = %d，期望 0", count)
	}

	// 连接池没有被这次失败的提交污染：换一条消息与运行立刻还能写入。
	//
	// 这里必须换键：来源指纹不包含投影，若沿用同一条消息与同一条运行，下面
	// "同一份输入重新写入"的断言会先撞上 (message_id, source_fingerprint) 与
	// agent_run_id 的唯一约束，测出来的就不再是提交失败本身。
	recoveryInput := aiImageRepoVisionBaseInput(t, fixture)
	recoveryMessageID := fixture.addMessage(t, 2)

	recoveryInput.MessageID = recoveryMessageID
	recoveryInput.AgentRunID = fixture.addRun(t, recoveryMessageID)

	recovered, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		recoveryInput,
	)
	requireAIImageRepoNoError(t, err, "提交失败后继续保存")

	if recovered.Replayed {
		t.Fatalf("提交失败后继续保存必须是新写入")
	}

	teardown()

	// 拆掉探针后，同一份输入（同一个 marker 投影）必须能正常写入：这证明刚才的
	// 失败来自探针，而不是数据或校验。
	after := aiImageRepoVisionInput(
		t,
		fixture.messageID,
		fixture.runID,
		"求角 A 的度数",
		aiImageRepoVisionImages(0x2A),
		`{"schema_version":"vision-analysis-v1","problem":"求角 A 的度数"}`,
		marker,
		false,
	)

	written, err := fixture.repo.SaveMessageVisionAnalysis(
		context.Background(),
		after,
	)
	requireAIImageRepoNoError(t, err, "拆掉探针后保存")

	if written.Replayed {
		t.Fatalf("拆掉探针后的保存必须是新写入")
	}

	if _, found := aiImageRepoVisionReadStored(
		t,
		fixture.pool,
		after.MessageID,
		after.SourceFingerprint,
	); !found {
		t.Fatalf("拆掉探针后必须能读到行")
	}
}
