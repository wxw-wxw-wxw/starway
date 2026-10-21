package service

import (
	"bytes"           // 构造确定性的图片夹具与随机源数据。
	"context"         // 传递测试上下文与取消信号。
	"crypto/sha256"   // 断言仓储输入里的摘要与原始字节一致。
	"encoding/base64" // 解码静态 WebP 夹具。
	"encoding/hex"    // 断言对象键随机段是十六进制。
	"errors"          // 断言稳定哨兵仍可判定。
	"fmt"             // 构造带敏感前缀的包装错误。
	"image"           // 生成小型合成图片夹具。
	"image/color"     // 为夹具填充确定性像素。
	"image/jpeg"      // 生成合法 JPEG 夹具。
	"image/png"       // 生成合法 PNG 夹具。
	"io"              // 构造受控读取器与随机源。
	"math/rand"       // 仅为夹具像素生成确定性噪声，不用于安全用途。
	"os"              // 读取生产文件源码做结构性约束检查。
	"reflect"         // 断言预览不修改记录。
	"regexp"          // 断言对象键格式。
	"strings"         // 断言错误文本不包含敏感信息。
	"sync"            // 让并发假依赖线程安全。
	"testing"         // 测试框架。
	"time"            // 生命周期与超时配置。

	"github.com/wxw-wxw-wxw/starway/internal/imageinput"          // 复用校验哨兵做断言。
	"github.com/wxw-wxw-wxw/starway/internal/model"               // 构造图片记录。
	"github.com/wxw-wxw-wxw/starway/internal/repository"          // 复用仓储输入与稳定哨兵。
	"github.com/wxw-wxw-wxw/starway/internal/storage"             // 复用对象存储结构与哨兵。
	"github.com/wxw-wxw-wxw/starway/internal/storage/storagetest" // 复用线程安全的现有测试替身。
)

const (
	// aiImageTestUserID 与 aiImageTestOtherUserID 是两个不同的所有者编号。
	aiImageTestUserID = "3f1c2b4a-5d6e-4f70-8912-a3b4c5d6e7f8"

	aiImageTestOtherUserID = "7a8b9c0d-1e2f-4a3b-8c4d-5e6f708192a3"

	// aiImageTestRequestID 是测试使用的上传幂等键。
	aiImageTestRequestID = "1b2c3d4e-5f60-4718-8293-a4b5c6d7e8f9"

	// aiImageTestOtherRequestID 是第二个上传幂等键。
	aiImageTestOtherRequestID = "8c9d0e1f-2a3b-4c5d-8e6f-708192a3b4c5"

	// aiImageTestImageID 是夹具图片编号。
	aiImageTestImageID = "2c3d4e5f-6071-4829-93a4-b5c6d7e8f901"

	// aiImageTestSensitiveMarker 是注入到失败依赖里的敏感标记，用于证明它
	// 不会出现在对外错误文本中。
	aiImageTestSensitiveMarker = "SECRET-OBJECT-KEY-ENDPOINT-AND-PATH"

	// aiImageTestWebPBase64 是一张 4x4 的合法静态 WebP，与 imageinput 的
	// 夹具同源；服务层需要它证明规范 MIME 与对象键链路对 WebP 同样成立。
	aiImageTestWebPBase64 = "UklGRioAAABXRUJQVlA4TB0AAAAvA8AAAA9wMLRjYB8Mef6DB2raNmDxlXRE9D/OAQA="
)

// aiImageTestOptions 返回一组合法的服务配置。
func aiImageTestOptions() AIImageServiceOptions {
	return AIImageServiceOptions{
		MaxFileBytes: 1 << 20,
		MaxWidth:     4096,
		MaxHeight:    4096,
		MaxPixels:    16000000,
		UnboundTTL:   7 * 24 * time.Hour,
		DeleteDelay:  24 * time.Hour,
		PreviewTTL:   10 * time.Minute,
	}
}

// aiImageTestPNG 生成一张确定性的合法 PNG。
func aiImageTestPNG(t *testing.T, width int, height int) []byte {
	t.Helper()

	return aiImageTestEncode(t, "image/png", aiImageTestImage(width, height))
}

// aiImageTestJPEG 生成一张确定性的合法 JPEG。
func aiImageTestJPEG(t *testing.T, width int, height int) []byte {
	t.Helper()

	return aiImageTestEncode(t, "image/jpeg", aiImageTestImage(width, height))
}

// aiImageTestImage 生成一张像素确定的合成图片，保证同一用例内摘要稳定。
func aiImageTestImage(width int, height int) image.Image {
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	noise := rand.New(rand.NewSource(20260926))

	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			picture.Set(x, y, color.RGBA{
				R: uint8(noise.Intn(256)),
				G: uint8((x*37 + y*17) % 256),
				B: uint8((x*11 + y*53) % 256),
				A: 0xff,
			})
		}
	}

	return picture
}

// aiImageTestEncode 按媒体类型编码合成图片。
func aiImageTestEncode(t *testing.T, mimeType string, picture image.Image) []byte {
	t.Helper()

	buffer := bytes.NewBuffer(nil)

	switch mimeType {
	case "image/png":
		if err := png.Encode(buffer, picture); err != nil {
			t.Fatalf("生成 PNG 夹具失败：%s", err)
		}

	case "image/jpeg":
		if err := jpeg.Encode(buffer, picture, &jpeg.Options{Quality: 90}); err != nil {
			t.Fatalf("生成 JPEG 夹具失败：%s", err)
		}

	default:
		t.Fatalf("不支持的夹具类型")
	}

	return buffer.Bytes()
}

// aiImageTestWebP 解码静态 WebP 夹具。
func aiImageTestWebP(t *testing.T) []byte {
	t.Helper()

	decoded, err := base64.StdEncoding.DecodeString(aiImageTestWebPBase64)
	if err != nil {
		t.Fatalf("解码 WebP 夹具失败：%s", err)
	}

	return decoded
}

// aiImageTestStoredRow 构造一行与给定内容指纹一致的记录。
func aiImageTestStoredRow(
	userID string,
	requestID string,
	objectKey string,
	mimeType string,
	content []byte,
	width int,
	height int,
) model.AIImage {
	sum := sha256.Sum256(content)
	storedKey := objectKey

	return model.AIImage{
		ID:               aiImageTestImageID,
		UserID:           userID,
		UploadRequestID:  requestID,
		ObjectKey:        &storedKey,
		OriginalFilename: "fixture.png",
		MIMEType:         mimeType,
		SizeBytes:        int64(len(content)),
		Width:            width,
		Height:           height,
		SHA256:           append([]byte(nil), sum[:]...),
		Status:           model.AIImageStatusReady,
		ExpiresAt:        time.Unix(1900000000, 0).UTC(),
		CreatedAt:        time.Unix(1800000000, 0).UTC(),
		UpdatedAt:        time.Unix(1800000000, 0).UTC(),
		Version:          1,
	}
}

// aiImageTestMutateRow 复制一行记录后施加变更。
func aiImageTestMutateRow(
	row model.AIImage,
	mutate func(*model.AIImage),
) model.AIImage {
	mutate(&row)

	return row
}

// aiImageTestRowPointsAt 判断一行记录是否恰好引用给定对象键。
func aiImageTestRowPointsAt(row model.AIImage, objectKey string) bool {
	if row.ObjectKey == nil {
		return false
	}

	return *row.ObjectKey == objectKey
}

// aiImageTestAccessSnapshot 构造一次按所有者读取的快照。
func aiImageTestAccessSnapshot(
	row model.AIImage,
	observedAt time.Time,
) *repository.AIImageAccessSnapshot {
	return &repository.AIImageAccessSnapshot{
		Image:      row,
		ObservedAt: observedAt,
	}
}

// aiImageTestReadCloser 是可控关闭行为与计数的读取器。
type aiImageTestReadCloser struct {
	reader *bytes.Reader

	closeErr error

	// onClose 让文件来源也能记录关闭次数，避免只统计打开而漏掉关闭。
	onClose func()

	closeCalls int
}

func (r *aiImageTestReadCloser) Read(into []byte) (int, error) {
	return r.reader.Read(into)
}

func (r *aiImageTestReadCloser) Close() error {
	r.closeCalls++

	if r.onClose != nil {
		r.onClose()
	}

	return r.closeErr
}

// aiImageTestFailingReadCloser 先给出全部字节，再在后续读取上返回错误。
type aiImageTestFailingReadCloser struct {
	content []byte

	readErr error

	served bool
}

func (r *aiImageTestFailingReadCloser) Read(into []byte) (int, error) {
	if !r.served {
		r.served = true

		return copy(into, r.content), nil
	}

	return 0, r.readErr
}

func (r *aiImageTestFailingReadCloser) Close() error {
	return nil
}

// aiImageTestFileHarness 记录一次上传文件来源的打开与关闭次数。
type aiImageTestFileHarness struct {
	mu sync.Mutex

	openCalls int

	closeCalls int

	input AIImageFileInput
}

// newAIImageTestFile 生成一个正常打开、正常关闭的文件来源。
func newAIImageTestFile(
	t *testing.T,
	content []byte,
	mimeType string,
	filename string,
) *aiImageTestFileHarness {
	t.Helper()

	harness := &aiImageTestFileHarness{}

	harness.input = AIImageFileInput{
		OriginalFilename: filename,
		DeclaredMIMEType: mimeType,
		DeclaredSize:     int64(len(content)),
		Open: func() (io.ReadCloser, error) {
			harness.mu.Lock()
			harness.openCalls++
			harness.mu.Unlock()

			return &aiImageTestReadCloser{
				reader:  bytes.NewReader(content),
				onClose: harness.noteClose,
			}, nil
		},
	}

	return harness
}

// noteClose 记录一次关闭。
func (h *aiImageTestFileHarness) noteClose() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.closeCalls++
}

// counts 返回打开与关闭次数。
func (h *aiImageTestFileHarness) counts() (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.openCalls, h.closeCalls
}

// aiImageTestRandomSource 是确定性的随机源替身。
type aiImageTestRandomSource struct {
	mu sync.Mutex

	chunks [][]byte

	err error

	reads int
}

// newAIImageTestRandomSource 用给定片段依次填充读取请求。
func newAIImageTestRandomSource(chunks ...[]byte) *aiImageTestRandomSource {
	return &aiImageTestRandomSource{chunks: chunks}
}

func (r *aiImageTestRandomSource) Read(into []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.reads++

	if r.err != nil {
		return 0, r.err
	}

	if len(r.chunks) == 0 {
		return 0, io.EOF
	}

	chunk := r.chunks[0]
	r.chunks = r.chunks[1:]

	return copy(into, chunk), nil
}

// readCount 返回已被读取的次数。
func (r *aiImageTestRandomSource) readCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.reads
}

// aiImageTestRendezvous 是固定参与人数的屏障：每个参与者调用一次 wait，
// 全部到齐后一起继续，用来固定并发交错而不使用 sleep。
type aiImageTestRendezvous struct {
	gate chan struct{}

	mu sync.Mutex

	expected int

	arrived int
}

func newAIImageTestRendezvous(expected int) *aiImageTestRendezvous {
	return &aiImageTestRendezvous{
		gate:     make(chan struct{}),
		expected: expected,
	}
}

// wait 阻塞到全部参与者到齐。每个参与者必须恰好调用一次。
func (r *aiImageTestRendezvous) wait() {
	r.mu.Lock()
	r.arrived++

	if r.arrived == r.expected {
		close(r.gate)
	}
	r.mu.Unlock()

	<-r.gate
}

// aiImageTestGetCall 记录一次上传前查询。
type aiImageTestGetCall struct {
	UserID string

	RequestID string
}

// aiImageTestAccessCall 记录一次按所有者读取。
type aiImageTestAccessCall struct {
	UserID string

	ImageID string
}

// aiImageTestScheduleCall 记录一次延迟删除排队。
type aiImageTestScheduleCall struct {
	UserID string

	ImageID string

	Reason string

	DeleteDelay time.Duration
}

// aiImageStoreFake 是线程安全的图片仓储替身。
//
// Create 复刻仓储语义：首次插入返回 Replayed=false；幂等键冲突时按五项指纹比较，
// 一致返回既有行且 Replayed=true，不一致返回 ErrAIImageUploadRequestConflict。
type aiImageStoreFake struct {
	mu sync.Mutex

	records []model.AIImage

	getCalls []aiImageTestGetCall

	createCalls []repository.CreateAIImageInput

	accessCalls []aiImageTestAccessCall

	scheduleCalls []aiImageTestScheduleCall

	observedAt time.Time

	getErr error

	createErr error

	createResult *repository.CreateAIImageResult

	// nilCreateResult 让 Create 返回 (nil, nil)，用来模拟仓储给出自相矛盾的
	// 成功信号；只把 createResult 留空达不到这个效果，那会走正常分支。
	nilCreateResult bool

	// nilGetResult 让 GetByUploadRequestID 返回 (nil, nil)：既不是“没有记录”，
	// 也不是冲突，属于仓储协议异常。
	nilGetResult bool

	// nilAccessSnapshot 让 GetByIDForAccess 返回 (nil, nil)。
	nilAccessSnapshot bool

	accessErr error

	accessSnapshot *repository.AIImageAccessSnapshot

	scheduleErr error

	scheduleResult *repository.ScheduleAIImageDeletionResult

	beforeGet func()

	beforeCreate func()
}

// GetByUploadRequestID 按幂等键返回已存在的记录。
func (f *aiImageStoreFake) GetByUploadRequestID(
	ctx context.Context,
	userID string,
	requestID string,
) (*model.AIImage, error) {
	f.mu.Lock()
	f.getCalls = append(
		f.getCalls,
		aiImageTestGetCall{UserID: userID, RequestID: requestID},
	)
	hook := f.beforeGet
	f.mu.Unlock()

	if hook != nil {
		hook()
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.getErr != nil {
		return nil, f.getErr
	}

	if f.nilGetResult {
		return nil, nil
	}

	for index := range f.records {
		record := f.records[index]

		if record.UserID == userID && record.UploadRequestID == requestID {
			return &record, nil
		}
	}

	return nil, repository.ErrAIImageNotFound
}

// Create 复刻仓储的首次插入与重放语义。
func (f *aiImageStoreFake) Create(
	ctx context.Context,
	input repository.CreateAIImageInput,
) (*repository.CreateAIImageResult, error) {
	f.mu.Lock()
	f.createCalls = append(f.createCalls, input)
	hook := f.beforeCreate
	injected := f.createErr
	override := f.createResult
	nilResult := f.nilCreateResult
	f.mu.Unlock()

	if hook != nil {
		hook()
	}

	if injected != nil {
		return nil, injected
	}

	if nilResult {
		return nil, nil
	}

	if override != nil {
		return override, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	for index := range f.records {
		record := f.records[index]

		if record.UserID != input.UserID ||
			record.UploadRequestID != input.UploadRequestID {
			continue
		}

		if !aiImageTestCreateFingerprintMatches(record, input) {
			return nil, repository.ErrAIImageUploadRequestConflict
		}

		return &repository.CreateAIImageResult{
			Image:    record,
			Replayed: true,
		}, nil
	}

	row := aiImageTestRowFromInput(input)
	f.records = append(f.records, row)

	return &repository.CreateAIImageResult{
		Image:    row,
		Replayed: false,
	}, nil
}

// GetByIDForAccess 返回配置好的快照，或在未配置时按记录构造。
func (f *aiImageStoreFake) GetByIDForAccess(
	ctx context.Context,
	userID string,
	imageID string,
) (*repository.AIImageAccessSnapshot, error) {
	f.mu.Lock()
	f.accessCalls = append(
		f.accessCalls,
		aiImageTestAccessCall{UserID: userID, ImageID: imageID},
	)
	snapshot := f.accessSnapshot
	injected := f.accessErr
	observedAt := f.observedAt

	var matched *model.AIImage

	for index := range f.records {
		record := f.records[index]

		if record.UserID == userID && record.ID == imageID {
			matched = &record

			break
		}
	}
	f.mu.Unlock()

	if injected != nil {
		return nil, injected
	}

	if f.nilAccessSnapshot {
		return nil, nil
	}

	if snapshot != nil {
		return snapshot, nil
	}

	if matched == nil {
		return nil, repository.ErrAIImageNotFound
	}

	return aiImageTestAccessSnapshot(*matched, observedAt), nil
}

// ScheduleDeletion 记录延迟删除请求并返回配置结果。
func (f *aiImageStoreFake) ScheduleDeletion(
	ctx context.Context,
	userID string,
	imageID string,
	reason string,
	deleteDelay time.Duration,
) (*repository.ScheduleAIImageDeletionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.scheduleCalls = append(
		f.scheduleCalls,
		aiImageTestScheduleCall{
			UserID:      userID,
			ImageID:     imageID,
			Reason:      reason,
			DeleteDelay: deleteDelay,
		},
	)

	if f.scheduleErr != nil {
		return nil, f.scheduleErr
	}

	if f.scheduleResult != nil {
		return f.scheduleResult, nil
	}

	return &repository.ScheduleAIImageDeletionResult{
		Image:    model.AIImage{ID: imageID, UserID: userID},
		Replayed: false,
	}, nil
}

// recordCount 返回当前记录条数。
func (f *aiImageStoreFake) recordCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.records)
}

// record 返回指定记录的值。
func (f *aiImageStoreFake) record(t *testing.T, index int) model.AIImage {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	if index < 0 || index >= len(f.records) {
		t.Fatalf("记录下标越界：%d", index)
	}

	return f.records[index]
}

// getCallCount 返回上传前查询次数。
func (f *aiImageStoreFake) getCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.getCalls)
}

// createCallCount 返回创建次数。
func (f *aiImageStoreFake) createCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.createCalls)
}

// createdInput 返回第 index 次创建的输入。
func (f *aiImageStoreFake) createdInput(
	t *testing.T,
	index int,
) repository.CreateAIImageInput {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	if index < 0 || index >= len(f.createCalls) {
		t.Fatalf("创建调用下标越界：%d", index)
	}

	return f.createCalls[index]
}

// accessCallCount 返回按所有者读取次数。
func (f *aiImageStoreFake) accessCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.accessCalls)
}

// scheduleCallsCopy 返回延迟删除调用记录的副本。
func (f *aiImageStoreFake) scheduleCallsCopy() []aiImageTestScheduleCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]aiImageTestScheduleCall(nil), f.scheduleCalls...)
}

// aiImageTestCreateFingerprintMatches 复刻 repository.replayAIImageCreate 的
// 五项指纹比较，让替身与真实仓储同义。
func aiImageTestCreateFingerprintMatches(
	record model.AIImage,
	input repository.CreateAIImageInput,
) bool {
	return bytes.Equal(record.SHA256, input.SHA256) &&
		record.SizeBytes == input.SizeBytes &&
		record.MIMEType == input.MIMEType &&
		record.Width == input.Width &&
		record.Height == input.Height
}

// aiImageTestRowFromInput 从创建输入推导一行记录。
func aiImageTestRowFromInput(
	input repository.CreateAIImageInput,
) model.AIImage {
	objectKey := input.ObjectKey

	return model.AIImage{
		ID:               aiImageTestImageID,
		UserID:           input.UserID,
		UploadRequestID:  input.UploadRequestID,
		ObjectKey:        &objectKey,
		OriginalFilename: input.OriginalFilename,
		MIMEType:         input.MIMEType,
		SizeBytes:        input.SizeBytes,
		Width:            input.Width,
		Height:           input.Height,
		SHA256:           append([]byte(nil), input.SHA256...),
		Status:           model.AIImageStatusReady,
		ExpiresAt:        time.Unix(1900000000, 0).UTC(),
		CreatedAt:        time.Unix(1800000000, 0).UTC(),
		UpdatedAt:        time.Unix(1800000000, 0).UTC(),
		Version:          1,
	}
}

// aiImageBarrierStorage 在真实测试替身上加一道上传屏障。
type aiImageBarrierStorage struct {
	*storagetest.FakeObjectStorage

	barrier *aiImageTestRendezvous
}

// Put 等待全部参与者到齐后再执行真实替身上传。
func (s *aiImageBarrierStorage) Put(
	ctx context.Context,
	input storage.PutObjectInput,
) (*storage.StoredObject, error) {
	if s.barrier != nil {
		s.barrier.wait()
	}

	return s.FakeObjectStorage.Put(ctx, input)
}

// aiImageHijackStorage 在真实测试替身之上篡改上传返回值，用来模拟结构矛盾。
type aiImageHijackStorage struct {
	*storagetest.FakeObjectStorage

	returnNil bool

	hijack func(*storage.StoredObject)
}

// Put 先执行真实替身上传，再按配置制造矛盾结果。
func (s *aiImageHijackStorage) Put(
	ctx context.Context,
	input storage.PutObjectInput,
) (*storage.StoredObject, error) {
	stored, err := s.FakeObjectStorage.Put(ctx, input)
	if err != nil {
		return stored, err
	}

	if s.returnNil {
		return nil, nil
	}

	if s.hijack != nil {
		s.hijack(stored)
	}

	return stored, nil
}

// aiImageBlankPresignStorage 让预览签名返回空白地址与 nil 错误，模拟依赖给出
// 自相矛盾的成功信号。
type aiImageBlankPresignStorage struct {
	*storagetest.FakeObjectStorage
}

// PresignPreview 先走真实替身的校验与记录，再返回空白地址。
func (s *aiImageBlankPresignStorage) PresignPreview(
	ctx context.Context,
	input storage.PresignPreviewInput,
) (string, error) {
	if _, err := s.FakeObjectStorage.PresignPreview(ctx, input); err != nil {
		return "", err
	}

	return "   ", nil
}

// newAIImageTestService 用替身构造服务。
func newAIImageTestService(
	t *testing.T,
	store AIImageStore,
	objects storage.ObjectStorage,
	dependencies ...AIImageServiceDependencies,
) *AIImageService {
	t.Helper()

	created, err := NewAIImageService(
		store,
		objects,
		aiImageTestOptions(),
		dependencies...,
	)
	if err != nil {
		t.Fatalf("构造图片业务服务失败：%s", err)
	}

	return created
}

// aiImageTestOptionsWith 复制配置后施加变更。
func aiImageTestOptionsWith(
	mutate func(*AIImageServiceOptions),
) AIImageServiceOptions {
	options := aiImageTestOptions()
	mutate(&options)

	return options
}

// aiImageTestSensitiveField 描述一个不得出现在错误文本里的字段。
type aiImageTestSensitiveField struct {
	Label string

	Value string
}

// requireAIImageTestNoSensitiveText 断言错误文本不包含任何敏感字段。
//
// 失败信息只报字段标签，不重复敏感值本身，避免把敏感信息写进测试日志。
func requireAIImageTestNoSensitiveText(
	t *testing.T,
	err error,
	fields ...aiImageTestSensitiveField,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("期望错误，实际为 nil")
	}

	text := err.Error()

	for _, field := range fields {
		if field.Value == "" {
			continue
		}

		if strings.Contains(text, field.Value) {
			t.Fatalf("错误文本不得包含敏感字段：%s", field.Label)
		}
	}
}

// requireAIImageTestStableText 断言错误文本恰好是给定的固定稳定文案之一。
//
// 这是最强的“不泄露”断言：文本里不可能夹带任何动态内容。
func requireAIImageTestStableText(
	t *testing.T,
	err error,
	allowed ...string,
) {
	t.Helper()

	if err == nil {
		t.Fatalf("期望错误，实际为 nil")
	}

	text := err.Error()

	for _, candidate := range allowed {
		if text == candidate {
			return
		}
	}

	t.Fatalf("错误文本必须是固定稳定文案")
}

// requireAIImageTestNoError 断言没有错误。
func requireAIImageTestNoError(t *testing.T, err error, label string) {
	t.Helper()

	if err != nil {
		t.Fatalf("%s 失败：%s", label, err)
	}
}

// requireAIImageTestIs 断言错误链中可判定到给定哨兵。
func requireAIImageTestIs(t *testing.T, err error, target error, label string) {
	t.Helper()

	if !errors.Is(err, target) {
		t.Fatalf("%s 必须可由 errors.Is 判定", label)
	}
}

// requireAIImageTestNotIs 断言错误链中不含给定哨兵。
func requireAIImageTestNotIs(t *testing.T, err error, target error, label string) {
	t.Helper()

	if errors.Is(err, target) {
		t.Fatalf("%s 不得出现在错误链中", label)
	}
}

// requireAIImageTestNoStorageCalls 断言对象存储零调用。
func requireAIImageTestNoStorageCalls(
	t *testing.T,
	objects *storagetest.FakeObjectStorage,
) {
	t.Helper()

	if len(objects.PutCalls()) != 0 ||
		len(objects.DeleteCalls()) != 0 ||
		len(objects.StatCalls()) != 0 ||
		len(objects.PresignPreviewCalls()) != 0 ||
		len(objects.PresignInternalReadCalls()) != 0 ||
		len(objects.PresignDownloadCalls()) != 0 ||
		len(objects.ListCalls()) != 0 {
		t.Fatalf("对象存储必须是零调用")
	}
}

// TestAIImageService_Upload_RejectsInvalidIdentifiers 覆盖卡片 14.3-1 的编号部分：
// 非法用户编号或请求编号必须在打开文件之前失败。
func TestAIImageService_Upload_RejectsInvalidIdentifiers(t *testing.T) {
	cases := []struct {
		name string

		userID string

		requestID string
	}{
		{"用户编号为空", "", aiImageTestRequestID},
		{"用户编号非法", "not-a-uuid", aiImageTestRequestID},
		{"用户编号带空白", " " + aiImageTestUserID, aiImageTestRequestID},
		{"请求编号为空", aiImageTestUserID, ""},
		{"请求编号非法", aiImageTestUserID, "不是编号"},
		{"请求编号超长", aiImageTestUserID, strings.Repeat("a", 65)},
		{"请求编号非法 UTF-8", aiImageTestUserID, string([]byte{0xff, 0xfe})},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &aiImageStoreFake{}
			objects := storagetest.NewFakeObjectStorage()

			harness := newAIImageTestFile(
				t,
				aiImageTestPNG(t, 4, 4),
				"image/png",
				"fixture.png",
			)

			service := newAIImageTestService(t, store, objects)

			_, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          testCase.userID,
					UploadRequestID: testCase.requestID,
					File:            harness.input,
				},
			)

			requireAIImageTestIs(t, err, ErrInvalidAIImage, "编号校验失败")
			requireAIImageTestStableText(t, err, ErrInvalidAIImage.Error())

			opened, _ := harness.counts()
			if opened != 0 {
				t.Fatalf("编号非法时不得打开文件")
			}

			if store.getCallCount() != 0 || store.createCallCount() != 0 {
				t.Fatalf("编号非法时仓储必须零调用")
			}

			requireAIImageTestNoStorageCalls(t, objects)
		})
	}
}

// TestAIImageService_Upload_FileAccessFailures 覆盖卡片 14.3-1 的打开、读取与
// 关闭失败：三者都不得继续访问对象存储或写数据库。
// aiImageTestSuccessRandomSource 返回确定性的随机源，用于断言“零调用”。
func aiImageTestSuccessRandomSource() *aiImageTestRandomSource {
	return newAIImageTestRandomSource(bytes.Repeat([]byte{0x5a}, 32))
}

// requireAIImageTestInputUnavailable 断言服务端输入故障的判定边界：必须满足
// ErrAIImageInputUnavailable，且不得被误判成用户内容非法，文本只输出固定文案。
func requireAIImageTestInputUnavailable(t *testing.T, err error, label string) {
	t.Helper()

	requireAIImageTestIs(t, err, ErrAIImageInputUnavailable, label)
	requireAIImageTestNotIs(
		t,
		err,
		ErrInvalidAIImage,
		label+"不得判定为用户内容非法",
	)
	requireAIImageTestNotIs(
		t,
		err,
		imageinput.ErrInvalidImage,
		label+"不得判定为输入内容非法",
	)
	requireAIImageTestStableText(t, err, ErrAIImageInputUnavailable.Error())
}

// requireAIImageTestNoDependencyCalls 断言仓储、随机源与对象存储都是零调用。
func requireAIImageTestNoDependencyCalls(
	t *testing.T,
	store *aiImageStoreFake,
	random *aiImageTestRandomSource,
	objects *storagetest.FakeObjectStorage,
) {
	t.Helper()

	if store.getCallCount() != 0 || store.createCallCount() != 0 {
		t.Fatalf("仓储必须零调用")
	}

	if random.readCount() != 0 {
		t.Fatalf("随机源必须零调用")
	}

	requireAIImageTestNoStorageCalls(t, objects)
}

// TestAIImageService_Upload_FileAccessFailures 覆盖卡片 14.3：文件的打开、读取、
// 关闭失败都属于服务端输入故障，必须与“用户内容非法”可用 errors.Is 区分，且三种
// 故障下仓储、随机源与对象存储都是零调用。
func TestAIImageService_Upload_FileAccessFailures(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)

	t.Run("打开失败", func(t *testing.T) {
		store := &aiImageStoreFake{}
		objects := storagetest.NewFakeObjectStorage()
		random := aiImageTestSuccessRandomSource()
		service := newAIImageTestService(
			t,
			store,
			objects,
			AIImageServiceDependencies{Random: random},
		)

		_, err := service.Upload(
			context.Background(),
			UploadAIImageInput{
				UserID:          aiImageTestUserID,
				UploadRequestID: aiImageTestRequestID,
				File: AIImageFileInput{
					OriginalFilename: "fixture.png",
					DeclaredMIMEType: "image/png",
					DeclaredSize:     int64(len(content)),
					Open: func() (io.ReadCloser, error) {
						return nil, errors.New(aiImageTestSensitiveMarker)
					},
				},
			},
		)

		requireAIImageTestInputUnavailable(t, err, "打开失败")
		requireAIImageTestNoSensitiveText(
			t,
			err,
			aiImageTestSensitiveField{
				Label: "文件打开错误原文",
				Value: aiImageTestSensitiveMarker,
			},
		)

		requireAIImageTestNoDependencyCalls(t, store, random, objects)
	})

	t.Run("读取中途失败", func(t *testing.T) {
		store := &aiImageStoreFake{}
		objects := storagetest.NewFakeObjectStorage()
		random := aiImageTestSuccessRandomSource()
		service := newAIImageTestService(
			t,
			store,
			objects,
			AIImageServiceDependencies{Random: random},
		)

		_, err := service.Upload(
			context.Background(),
			UploadAIImageInput{
				UserID:          aiImageTestUserID,
				UploadRequestID: aiImageTestRequestID,
				File: AIImageFileInput{
					OriginalFilename: "fixture.png",
					DeclaredMIMEType: "image/png",
					DeclaredSize:     int64(len(content)),
					Open: func() (io.ReadCloser, error) {
						return &aiImageTestFailingReadCloser{
							content: content,
							readErr: errors.New(aiImageTestSensitiveMarker),
						}, nil
					},
				},
			},
		)

		requireAIImageTestInputUnavailable(t, err, "读取失败")
		requireAIImageTestIs(
			t,
			err,
			imageinput.ErrImageReadFailed,
			"读取失败哨兵",
		)
		requireAIImageTestNoSensitiveText(
			t,
			err,
			aiImageTestSensitiveField{
				Label: "读取错误原文",
				Value: aiImageTestSensitiveMarker,
			},
		)

		requireAIImageTestNoDependencyCalls(t, store, random, objects)
	})

	t.Run("关闭失败", func(t *testing.T) {
		store := &aiImageStoreFake{}
		objects := storagetest.NewFakeObjectStorage()
		random := aiImageTestSuccessRandomSource()
		service := newAIImageTestService(
			t,
			store,
			objects,
			AIImageServiceDependencies{Random: random},
		)

		closer := &aiImageTestReadCloser{
			reader:   bytes.NewReader(content),
			closeErr: errors.New(aiImageTestSensitiveMarker),
		}

		_, err := service.Upload(
			context.Background(),
			UploadAIImageInput{
				UserID:          aiImageTestUserID,
				UploadRequestID: aiImageTestRequestID,
				File: AIImageFileInput{
					OriginalFilename: "fixture.png",
					DeclaredMIMEType: "image/png",
					DeclaredSize:     int64(len(content)),
					Open: func() (io.ReadCloser, error) {
						return closer, nil
					},
				},
			},
		)

		requireAIImageTestInputUnavailable(t, err, "关闭失败")
		requireAIImageTestNoSensitiveText(
			t,
			err,
			aiImageTestSensitiveField{
				Label: "关闭错误原文",
				Value: aiImageTestSensitiveMarker,
			},
		)

		if closer.closeCalls != 1 {
			t.Fatalf("文件必须被关闭一次，实际 %d 次", closer.closeCalls)
		}

		requireAIImageTestNoDependencyCalls(t, store, random, objects)
	})
}

// TestAIImageService_Upload_ValidationFailureSkipsDependencies 覆盖卡片 14.3-2：
// 文件校验失败时仓储与对象存储都是零调用。
func TestAIImageService_Upload_ValidationFailureSkipsDependencies(t *testing.T) {
	cases := []struct {
		name string

		filename string

		mimeType string

		content []byte
	}{
		{
			name:     "扩展名不支持",
			filename: "fixture.gif",
			mimeType: "image/gif",
			content:  aiImageTestPNG(t, 4, 4),
		},
		{
			name:     "声明类型与扩展名不一致",
			filename: "fixture.png",
			mimeType: "image/jpeg",
			content:  aiImageTestPNG(t, 4, 4),
		},
		{
			name:     "内容被截断",
			filename: "fixture.png",
			mimeType: "image/png",
			content:  aiImageTestPNG(t, 4, 4)[:20],
		},
		{
			name:     "内容为空",
			filename: "fixture.png",
			mimeType: "image/png",
			content:  nil,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &aiImageStoreFake{}
			objects := storagetest.NewFakeObjectStorage()

			harness := newAIImageTestFile(
				t,
				testCase.content,
				testCase.mimeType,
				testCase.filename,
			)

			random := aiImageTestSuccessRandomSource()
			service := newAIImageTestService(
				t,
				store,
				objects,
				AIImageServiceDependencies{Random: random},
			)

			_, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          aiImageTestUserID,
					UploadRequestID: aiImageTestRequestID,
					File:            harness.input,
				},
			)

			requireAIImageTestIs(t, err, ErrInvalidAIImage, "校验失败")
			requireAIImageTestStableText(t, err, ErrInvalidAIImage.Error())
			requireAIImageTestIs(
				t,
				err,
				imageinput.ErrInvalidImage,
				"统一校验哨兵",
			)
			// 用户内容非法必须与服务端输入故障可区分。
			requireAIImageTestNotIs(
				t,
				err,
				ErrAIImageInputUnavailable,
				"用户内容非法不得判定为服务端输入故障",
			)

			requireAIImageTestNoDependencyCalls(t, store, random, objects)
		})
	}
}

// TestAIImageService_Upload_ReplaysIdenticalFingerprint 覆盖卡片 14.3-3：上传前
// 命中相同指纹时随机源、对象存储与 Create 都是零调用。
func TestAIImageService_Upload_ReplaysIdenticalFingerprint(t *testing.T) {
	content := aiImageTestPNG(t, 5, 3)
	existingKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("11", 32)

	store := &aiImageStoreFake{
		records: []model.AIImage{
			aiImageTestStoredRow(
				aiImageTestUserID,
				aiImageTestRequestID,
				existingKey,
				"image/png",
				content,
				5,
				3,
			),
		},
	}
	objects := storagetest.NewFakeObjectStorage()
	random := newAIImageTestRandomSource(bytes.Repeat([]byte{0xAB}, 32))

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: random},
	)

	result, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)
	requireAIImageTestNoError(t, err, "上传前重放")

	if !result.Replayed {
		t.Fatalf("上传前命中相同指纹必须返回 Replayed=true")
	}

	if result.CleanupDeferred {
		t.Fatalf("上传前命中时没有候选对象，CleanupDeferred 必须为 false")
	}

	if result.Image.ID != store.record(t, 0).ID {
		t.Fatalf("必须返回数据库原记录")
	}

	if !aiImageTestRowPointsAt(result.Image, existingKey) {
		t.Fatalf("必须返回原记录的对象键")
	}

	if random.readCount() != 0 {
		t.Fatalf("上传前命中时随机源必须零调用")
	}

	if store.getCallCount() != 1 || store.createCallCount() != 0 {
		t.Fatalf("上传前命中时仓储只能有一次查询且不得创建")
	}

	requireAIImageTestNoStorageCalls(t, objects)

	opened, closed := harness.counts()
	if opened != 1 || closed != 1 {
		t.Fatalf("文件必须被打开并关闭各一次")
	}
}

// TestAIImageService_Upload_PreCheckConflictOnDifferentFingerprint 覆盖卡片
// 14.3-4：上传前命中不同指纹时对象存储零调用。
func TestAIImageService_Upload_PreCheckConflictOnDifferentFingerprint(t *testing.T) {
	storedContent := aiImageTestPNG(t, 5, 3)
	uploadedContent := aiImageTestPNG(t, 6, 3)

	existingKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("22", 32)

	store := &aiImageStoreFake{
		records: []model.AIImage{
			aiImageTestStoredRow(
				aiImageTestUserID,
				aiImageTestRequestID,
				existingKey,
				"image/png",
				storedContent,
				5,
				3,
			),
		},
	}
	objects := storagetest.NewFakeObjectStorage()
	random := newAIImageTestRandomSource(bytes.Repeat([]byte{0xAB}, 32))

	harness := newAIImageTestFile(
		t,
		uploadedContent,
		"image/png",
		"fixture.png",
	)
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: random},
	)

	_, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)

	requireAIImageTestIs(
		t,
		err,
		repository.ErrAIImageUploadRequestConflict,
		"上传前冲突",
	)
	requireAIImageTestStableText(
		t,
		err,
		repository.ErrAIImageUploadRequestConflict.Error(),
	)
	requireAIImageTestNotIs(t, err, ErrAIImageCleanupFailed, "补偿失败哨兵")

	if random.readCount() != 0 {
		t.Fatalf("上传前冲突时随机源必须零调用")
	}

	if store.createCallCount() != 0 {
		t.Fatalf("上传前冲突时不得创建")
	}

	requireAIImageTestNoStorageCalls(t, objects)

	if store.recordCount() != 1 {
		t.Fatalf("上传前冲突不得新增记录")
	}
}

// TestAIImageService_Upload_CreatesExactlyOnce 覆盖卡片 14.3-5：首次上传成功后
// 上传元数据与仓储输入全部准确。
// TestAIImageService_Upload_RejectsNilExistingRecord 覆盖卡片 16：幂等键查询返回
// (nil, nil) 既不是“没有记录”，也不是冲突，属于仓储协议异常，必须失败关闭，并且
// 不得继续访问随机源与对象存储。
func TestAIImageService_Upload_RejectsNilExistingRecord(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)

	store := &aiImageStoreFake{nilGetResult: true}
	objects := storagetest.NewFakeObjectStorage()
	random := aiImageTestSuccessRandomSource()

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")

	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: random},
	)

	result, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)

	if result != nil {
		t.Fatalf("协议异常时不得返回上传结果")
	}

	requireAIImageTestIs(t, err, ErrAIImageRepositoryUnavailable, "空记录")
	requireAIImageTestStableText(t, err, ErrAIImageRepositoryUnavailable.Error())
	requireAIImageTestNotIs(
		t,
		err,
		repository.ErrAIImageUploadRequestConflict,
		"不得判定为幂等键冲突",
	)
	requireAIImageTestNotIs(
		t,
		err,
		ErrInvalidAIImage,
		"不得判定为用户内容非法",
	)

	if store.getCallCount() != 1 {
		t.Fatalf("必须恰好读取一次幂等键，实际 %d 次", store.getCallCount())
	}

	if store.createCallCount() != 0 {
		t.Fatalf("协议异常时不得创建记录")
	}

	openCalls, closeCalls := harness.counts()
	if openCalls != 1 || closeCalls != 1 {
		t.Fatalf("文件必须被打开并关闭各一次，实际 %d/%d", openCalls, closeCalls)
	}

	// 这里只用幂等键查询之前就已存在的“零调用”断言：查询本身允许发生一次。
	if random.readCount() != 0 {
		t.Fatalf("协议异常时不得读取随机源")
	}

	requireAIImageTestNoStorageCalls(t, objects)
}

func TestAIImageService_Upload_CreatesExactlyOnce(t *testing.T) {
	content := aiImageTestPNG(t, 7, 4)
	sum := sha256.Sum256(content)

	randomSegment := bytes.Repeat([]byte{0x5A}, aiImageRandomSegmentBytes)
	expectedKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(randomSegment)

	store := &aiImageStoreFake{}
	objects := storagetest.NewFakeObjectStorage()
	random := newAIImageTestRandomSource(randomSegment)

	harness := newAIImageTestFile(t, content, "image/png", "目录/我的图.PNG")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: random},
	)

	result, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)
	requireAIImageTestNoError(t, err, "首次上传")

	if result.Replayed {
		t.Fatalf("首次上传必须返回 Replayed=false")
	}

	if result.CleanupDeferred {
		t.Fatalf("首次上传不得置 CleanupDeferred")
	}

	if random.readCount() != 1 {
		t.Fatalf("首次上传必须读取一次随机源，实际 %d 次", random.readCount())
	}

	putCalls := objects.PutCalls()
	if len(putCalls) != 1 {
		t.Fatalf("必须恰好上传一次，实际 %d 次", len(putCalls))
	}

	if putCalls[0].ObjectKey != expectedKey {
		t.Fatalf("上传对象键必须等于按规范用户编号生成的固定格式键")
	}

	if putCalls[0].SizeBytes != int64(len(content)) {
		t.Fatalf("上传字节数必须等于实际字节数")
	}

	if putCalls[0].ContentType != "image/png" {
		t.Fatalf("上传内容类型必须是规范 MIME")
	}

	stored, exists := objects.Object(expectedKey)
	if !exists {
		t.Fatalf("上传后的对象必须存在")
	}

	if !bytes.Equal(stored, content) {
		t.Fatalf("上传的对象字节必须与受控快照一致")
	}

	created := store.createdInput(t, 0)

	if created.UserID != aiImageTestUserID {
		t.Fatalf("仓储输入用户编号必须规范化")
	}

	if created.UploadRequestID != aiImageTestRequestID {
		t.Fatalf("仓储输入请求编号必须规范化")
	}

	if created.ObjectKey != expectedKey {
		t.Fatalf("仓储输入对象键必须与上传对象键一致")
	}

	if created.OriginalFilename != "我的图.PNG" {
		t.Fatalf("仓储输入必须使用安全基名，实际 %q", created.OriginalFilename)
	}

	if created.MIMEType != "image/png" {
		t.Fatalf("仓储输入必须是规范 MIME")
	}

	if created.SizeBytes != int64(len(content)) {
		t.Fatalf("仓储输入字节数必须等于实际字节数")
	}

	if created.Width != 7 || created.Height != 4 {
		t.Fatalf("仓储输入宽高必须来自解码结果")
	}

	if !bytes.Equal(created.SHA256, sum[:]) {
		t.Fatalf("仓储输入摘要必须与原始字节一致")
	}

	if created.UnboundTTL != aiImageTestOptions().UnboundTTL {
		t.Fatalf("仓储输入未绑定寿命必须来自服务配置")
	}

	if len(objects.DeleteCalls()) != 0 {
		t.Fatalf("首次上传成功不得删除任何对象")
	}

	if result.Image.ID != store.record(t, 0).ID {
		t.Fatalf("必须返回仓储创建结果")
	}

	if store.recordCount() != 1 {
		t.Fatalf("必须只新增一条记录")
	}
}

// TestAIImageService_Upload_PlumbsJPEGAndWebP 证明 JPEG 与静态 WebP 走的链路
// 与 PNG 完全一致，规范 MIME、对象键与仓储输入都被正确填充。
func TestAIImageService_Upload_PlumbsJPEGAndWebP(t *testing.T) {
	cases := []struct {
		name string

		filename string

		mimeType string

		content func(*testing.T) []byte

		width int

		height int
	}{
		{
			name:     "JPEG",
			filename: "photo.JPG",
			mimeType: "image/jpeg",
			content:  func(t *testing.T) []byte { return aiImageTestJPEG(t, 6, 5) },
			width:    6,
			height:   5,
		},
		{
			name:     "静态 WebP",
			filename: "picture.webp",
			mimeType: "image/webp",
			content:  aiImageTestWebP,
			width:    4,
			height:   4,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			content := testCase.content(t)

			store := &aiImageStoreFake{}
			objects := storagetest.NewFakeObjectStorage()
			random := newAIImageTestRandomSource(
				bytes.Repeat([]byte{0x3C}, aiImageRandomSegmentBytes),
			)

			harness := newAIImageTestFile(
				t,
				content,
				testCase.mimeType,
				testCase.filename,
			)
			service := newAIImageTestService(
				t,
				store,
				objects,
				AIImageServiceDependencies{Random: random},
			)

			result, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          aiImageTestUserID,
					UploadRequestID: aiImageTestRequestID,
					File:            harness.input,
				},
			)
			requireAIImageTestNoError(t, err, testCase.name+" 上传")

			if result.Replayed {
				t.Fatalf("首次上传必须返回 Replayed=false")
			}

			created := store.createdInput(t, 0)

			if created.MIMEType != testCase.mimeType {
				t.Fatalf("仓储输入 MIME 必须是规范类型")
			}

			if created.Width != testCase.width ||
				created.Height != testCase.height {
				t.Fatalf("仓储输入宽高必须来自解码结果")
			}

			putCalls := objects.PutCalls()
			if len(putCalls) != 1 ||
				putCalls[0].ContentType != testCase.mimeType {
				t.Fatalf("上传内容类型必须是规范 MIME")
			}
		})
	}
}

// TestAIImageService_Upload_RandomSourceFailure 覆盖卡片 14.3-6：随机源失败时
// 不产生任何对象调用。
func TestAIImageService_Upload_RandomSourceFailure(t *testing.T) {
	cases := []struct {
		name string

		random *aiImageTestRandomSource
	}{
		{
			name: "随机源直接报错",
			random: &aiImageTestRandomSource{
				err: errors.New(aiImageTestSensitiveMarker),
			},
		},
		{
			name:   "随机源提前结束",
			random: newAIImageTestRandomSource([]byte{0x01, 0x02, 0x03}),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &aiImageStoreFake{}
			objects := storagetest.NewFakeObjectStorage()

			harness := newAIImageTestFile(
				t,
				aiImageTestPNG(t, 4, 4),
				"image/png",
				"fixture.png",
			)

			service := newAIImageTestService(
				t,
				store,
				objects,
				AIImageServiceDependencies{Random: testCase.random},
			)

			_, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          aiImageTestUserID,
					UploadRequestID: aiImageTestRequestID,
					File:            harness.input,
				},
			)

			requireAIImageTestIs(
				t,
				err,
				ErrAIImageRandomUnavailable,
				"随机源失败",
			)
			requireAIImageTestStableText(
				t,
				err,
				ErrAIImageRandomUnavailable.Error(),
			)
			requireAIImageTestNoSensitiveText(
				t,
				err,
				aiImageTestSensitiveField{
					Label: "随机源错误原文",
					Value: aiImageTestSensitiveMarker,
				},
			)

			if store.createCallCount() != 0 {
				t.Fatalf("随机源失败时不得创建记录")
			}

			requireAIImageTestNoStorageCalls(t, objects)
		})
	}
}

// TestAIImageService_Upload_ObjectKeyFormat 覆盖卡片 14.3-7：对象键格式固定、
// 按用户隔离、不可预测，且不含文件名、扩展名或请求编号。
func TestAIImageService_Upload_ObjectKeyFormat(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)

	pattern := regexp.MustCompile(`^ai-images/[0-9a-f-]{36}/[0-9a-f]{64}$`)

	upload := func(
		t *testing.T,
		userID string,
		requestID string,
		filename string,
		segment byte,
	) string {
		t.Helper()

		store := &aiImageStoreFake{}
		objects := storagetest.NewFakeObjectStorage()

		harness := newAIImageTestFile(t, content, "image/png", filename)
		service := newAIImageTestService(
			t,
			store,
			objects,
			AIImageServiceDependencies{
				Random: newAIImageTestRandomSource(
					bytes.Repeat([]byte{segment}, aiImageRandomSegmentBytes),
				),
			},
		)

		_, err := service.Upload(
			context.Background(),
			UploadAIImageInput{
				UserID:          userID,
				UploadRequestID: requestID,
				File:            harness.input,
			},
		)
		requireAIImageTestNoError(t, err, "对象键格式用例上传")

		return store.createdInput(t, 0).ObjectKey
	}

	first := upload(
		t,
		aiImageTestUserID,
		aiImageTestRequestID,
		"机密文件名.png",
		0x11,
	)

	if !pattern.MatchString(first) {
		t.Fatalf("对象键必须匹配固定格式")
	}

	if first != "ai-images/"+aiImageTestUserID+"/"+strings.Repeat("11", 32) {
		t.Fatalf("对象键的规范化用户编号与十六进制随机段必须准确")
	}

	for _, forbidden := range []string{
		"机密文件名",
		".png",
		aiImageTestRequestID,
	} {
		if strings.Contains(first, forbidden) {
			t.Fatalf("对象键不得包含文件名、扩展名或请求编号")
		}
	}

	second := upload(
		t,
		aiImageTestUserID,
		aiImageTestOtherRequestID,
		"机密文件名.png",
		0x22,
	)

	if first == second {
		t.Fatalf("不同请求必须得到不同对象键")
	}

	other := upload(
		t,
		aiImageTestOtherUserID,
		aiImageTestRequestID,
		"机密文件名.png",
		0x11,
	)

	if !strings.HasPrefix(other, "ai-images/"+aiImageTestOtherUserID+"/") {
		t.Fatalf("对象键必须按用户隔离在各自前缀下")
	}

	if strings.HasPrefix(other, "ai-images/"+aiImageTestUserID+"/") {
		t.Fatalf("对象键不得落在其他用户的前缀下")
	}
}

// TestAIImageService_Upload_PutFailures 覆盖卡片 14.3-8：Put 失败与返回值不一致
// 时既不写数据库，也不删除可能未成功保存的对象。
func TestAIImageService_Upload_PutFailures(t *testing.T) {
	segment := bytes.Repeat([]byte{0x44}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	cases := []struct {
		name string

		objects func() storage.ObjectStorage

		sensitive bool

		expected error
	}{
		{
			name: "Put 明确失败",
			objects: func() storage.ObjectStorage {
				objects := storagetest.NewFakeObjectStorage()
				objects.FailPutAt(1, errors.New(aiImageTestSensitiveMarker))

				return objects
			},
			sensitive: true,
			expected:  ErrAIImageStorageUnavailable,
		},
		{
			name: "Put 返回 nil 结果",
			objects: func() storage.ObjectStorage {
				return &aiImageHijackStorage{
					FakeObjectStorage: storagetest.NewFakeObjectStorage(),
					returnNil:         true,
				}
			},
			expected: ErrAIImageStorageInconsistent,
		},
		{
			name: "Put 返回对象键不一致",
			objects: func() storage.ObjectStorage {
				return &aiImageHijackStorage{
					FakeObjectStorage: storagetest.NewFakeObjectStorage(),
					hijack: func(stored *storage.StoredObject) {
						stored.ObjectKey = "ai-images/other/" +
							strings.Repeat("f", aiImageRandomSegmentBytes*2)
					},
				}
			},
			expected: ErrAIImageStorageInconsistent,
		},
		{
			name: "Put 返回字节数不一致",
			objects: func() storage.ObjectStorage {
				return &aiImageHijackStorage{
					FakeObjectStorage: storagetest.NewFakeObjectStorage(),
					hijack: func(stored *storage.StoredObject) {
						stored.SizeBytes++
					},
				}
			},
			expected: ErrAIImageStorageInconsistent,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			content := aiImageTestPNG(t, 4, 4)

			store := &aiImageStoreFake{}
			objects := testCase.objects()

			harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
			service := newAIImageTestService(
				t,
				store,
				objects,
				AIImageServiceDependencies{
					Random: newAIImageTestRandomSource(segment),
				},
			)

			_, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          aiImageTestUserID,
					UploadRequestID: aiImageTestRequestID,
					File:            harness.input,
				},
			)

			requireAIImageTestIs(t, err, testCase.expected, testCase.name)
			requireAIImageTestStableText(t, err, testCase.expected.Error())

			fields := []aiImageTestSensitiveField{
				{Label: "对象键", Value: candidateKey},
			}

			if testCase.sensitive {
				fields = append(fields, aiImageTestSensitiveField{
					Label: "对象存储错误原文",
					Value: aiImageTestSensitiveMarker,
				})
			}

			requireAIImageTestNoSensitiveText(t, err, fields...)

			if store.createCallCount() != 0 {
				t.Fatalf("Put 未成功时不得写数据库")
			}

			if store.recordCount() != 0 {
				t.Fatalf("Put 未成功时不得新增记录")
			}

			base := requireAIImageTestBaseStorage(t, objects)

			if base != nil && len(base.DeleteCalls()) != 0 {
				t.Fatalf("Put 结果不可靠时不得补偿删除")
			}
		})
	}
}

// requireAIImageTestBaseStorage 取出包装测试替身里的基础替身。
func requireAIImageTestBaseStorage(
	t *testing.T,
	objects storage.ObjectStorage,
) *storagetest.FakeObjectStorage {
	t.Helper()

	switch typed := objects.(type) {
	case *storagetest.FakeObjectStorage:
		return typed

	case *aiImageHijackStorage:
		return typed.FakeObjectStorage

	case *aiImageBarrierStorage:
		return typed.FakeObjectStorage

	default:
		t.Fatalf("未知的对象存储替身")
	}

	return nil
}

// TestAIImageService_Upload_CompensatesDespiteCancelledContext 覆盖卡片 14.3-9：
// 确定数据库失败后补偿删除，且原请求上下文已取消仍然执行。
func TestAIImageService_Upload_CompensatesDespiteCancelledContext(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	segment := bytes.Repeat([]byte{0x66}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	cancelled, cancel := context.WithCancel(context.Background())

	// 在仓储创建阶段取消请求上下文：模拟用户断开导致数据库写入失败。
	store := &aiImageStoreFake{
		createErr:    context.Canceled,
		beforeCreate: cancel,
	}
	objects := storagetest.NewFakeObjectStorage()

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: newAIImageTestRandomSource(segment)},
	)

	_, err := service.Upload(
		cancelled,
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)

	requireAIImageTestIs(
		t,
		err,
		ErrAIImageRepositoryUnavailable,
		"确定数据库失败",
	)
	requireAIImageTestNotIs(t, err, ErrAIImageCleanupFailed, "补偿失败哨兵")

	deleteCalls := objects.DeleteCalls()
	if len(deleteCalls) != 1 {
		t.Fatalf("必须补偿删除一次，实际 %d 次", len(deleteCalls))
	}

	if deleteCalls[0] != candidateKey {
		t.Fatalf("补偿删除的必须是本次候选对象键")
	}

	if _, exists := objects.Object(candidateKey); exists {
		t.Fatalf("补偿删除后候选对象必须消失")
	}

	if store.recordCount() != 0 {
		t.Fatalf("确定失败后不得留下记录")
	}
}

// TestAIImageService_Upload_ReportsCleanupFailure 覆盖卡片 14.3-10：补偿删除失败
// 时原错误与 ErrAIImageCleanupFailed 均可判定，且文本不泄露对象键。
func TestAIImageService_Upload_ReportsCleanupFailure(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	segment := bytes.Repeat([]byte{0x77}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	store := &aiImageStoreFake{
		createErr: repository.ErrInvalidAIImageInput,
	}
	objects := storagetest.NewFakeObjectStorage()
	objects.SetDeleteFailure(errors.New(aiImageTestSensitiveMarker))

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: newAIImageTestRandomSource(segment)},
	)

	_, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)

	requireAIImageTestIs(
		t,
		err,
		ErrAIImageRepositoryUnavailable,
		"原仓储失败",
	)
	requireAIImageTestIs(t, err, ErrAIImageCleanupFailed, "补偿失败哨兵")
	requireAIImageTestStableText(
		t,
		err,
		ErrAIImageRepositoryUnavailable.Error(),
	)
	requireAIImageTestNoSensitiveText(
		t,
		err,
		aiImageTestSensitiveField{Label: "对象键", Value: candidateKey},
		aiImageTestSensitiveField{
			Label: "删除错误原文",
			Value: aiImageTestSensitiveMarker,
		},
		aiImageTestSensitiveField{
			Label: "存储端点",
			Value: "storage.test",
		},
		aiImageTestSensitiveField{
			Label: "签名地址",
			Value: "https://",
		},
	)

	if len(objects.DeleteCalls()) != 1 {
		t.Fatalf("必须尝试补偿删除一次")
	}

	if _, exists := objects.Object(candidateKey); !exists {
		t.Fatalf("补偿失败时对象必须仍然存在，交由孤儿扫描回收")
	}
}

// TestAIImageService_Upload_KeepsCandidateOnUncertainOrConflictingCreate 覆盖卡片
// 14.3-11 与 14.3-12：结果不确定与对象键冲突都禁止补偿删除。
func TestAIImageService_Upload_KeepsCandidateOnUncertainOrConflictingCreate(t *testing.T) {
	cases := []struct {
		name string

		createErr error
	}{
		{
			name:      "提交结果不确定",
			createErr: repository.ErrAIImageCreateResultUncertain,
		},
		{
			name:      "对象键冲突",
			createErr: repository.ErrAIImageObjectKeyConflict,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			content := aiImageTestPNG(t, 4, 4)
			segment := bytes.Repeat([]byte{0x88}, aiImageRandomSegmentBytes)
			candidateKey := "ai-images/" + aiImageTestUserID + "/" +
				hex.EncodeToString(segment)

			store := &aiImageStoreFake{createErr: testCase.createErr}
			objects := storagetest.NewFakeObjectStorage()

			harness := newAIImageTestFile(
				t,
				content,
				"image/png",
				"fixture.png",
			)
			service := newAIImageTestService(
				t,
				store,
				objects,
				AIImageServiceDependencies{
					Random: newAIImageTestRandomSource(segment),
				},
			)

			_, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          aiImageTestUserID,
					UploadRequestID: aiImageTestRequestID,
					File:            harness.input,
				},
			)

			requireAIImageTestIs(t, err, testCase.createErr, testCase.name)
			requireAIImageTestNotIs(
				t,
				err,
				ErrAIImageCleanupFailed,
				"补偿失败哨兵",
			)
			requireAIImageTestNoSensitiveText(
				t,
				err,
				aiImageTestSensitiveField{Label: "对象键", Value: candidateKey},
			)

			if len(objects.DeleteCalls()) != 0 {
				t.Fatalf("该场景禁止补偿删除")
			}

			if _, exists := objects.Object(candidateKey); !exists {
				t.Fatalf("候选对象必须保留")
			}
		})
	}
}

// TestAIImageService_Upload_ConflictFromCreateCompensates 覆盖卡片十一的
// ErrAIImageUploadRequestConflict 行：补偿删除本次候选对象。
func TestAIImageService_Upload_ConflictFromCreateCompensates(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	segment := bytes.Repeat([]byte{0x99}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	store := &aiImageStoreFake{
		createErr: repository.ErrAIImageUploadRequestConflict,
	}
	objects := storagetest.NewFakeObjectStorage()

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: newAIImageTestRandomSource(segment)},
	)

	_, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)

	requireAIImageTestIs(
		t,
		err,
		repository.ErrAIImageUploadRequestConflict,
		"创建阶段冲突",
	)
	requireAIImageTestStableText(
		t,
		err,
		repository.ErrAIImageUploadRequestConflict.Error(),
	)
	requireAIImageTestNotIs(t, err, ErrAIImageCleanupFailed, "补偿失败哨兵")
	requireAIImageTestNoSensitiveText(
		t,
		err,
		aiImageTestSensitiveField{Label: "对象键", Value: candidateKey},
	)

	deleteCalls := objects.DeleteCalls()
	if len(deleteCalls) != 1 || deleteCalls[0] != candidateKey {
		t.Fatalf("必须补偿删除本次候选对象一次")
	}
}

// TestAIImageService_Upload_ReplayDeletesOnlyLoser 覆盖卡片十一的重放行：并发落败
// 时只删除本次候选对象，绝不删除胜出对象。
func TestAIImageService_Upload_ReplayDeletesOnlyLoser(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)

	winnerKey := "ai-images/" + aiImageTestUserID + "/" +
		strings.Repeat("aa", aiImageRandomSegmentBytes)

	segment := bytes.Repeat([]byte{0xBB}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	winner := aiImageTestStoredRow(
		aiImageTestUserID,
		aiImageTestRequestID,
		winnerKey,
		"image/png",
		content,
		4,
		4,
	)

	store := &aiImageStoreFake{
		createResult: &repository.CreateAIImageResult{
			Image:    winner,
			Replayed: true,
		},
	}
	objects := storagetest.NewFakeObjectStorage()
	objects.SeedObject(winnerKey, content, "image/png")

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: newAIImageTestRandomSource(segment)},
	)

	result, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)
	requireAIImageTestNoError(t, err, "并发重放")

	if !result.Replayed {
		t.Fatalf("重放必须返回 Replayed=true")
	}

	if result.CleanupDeferred {
		t.Fatalf("补偿成功时不得置 CleanupDeferred")
	}

	if result.Image.ID != winner.ID {
		t.Fatalf("必须返回胜出记录")
	}

	deleteCalls := objects.DeleteCalls()
	if len(deleteCalls) != 1 {
		t.Fatalf("必须恰好删除落败候选一次，实际 %d 次", len(deleteCalls))
	}

	if deleteCalls[0] != candidateKey {
		t.Fatalf("删除的必须是本次候选对象键")
	}

	for _, deleted := range deleteCalls {
		if deleted == winnerKey {
			t.Fatalf("任何情况下都不得删除胜出对象")
		}
	}

	if _, exists := objects.Object(winnerKey); !exists {
		t.Fatalf("胜出对象必须仍然存在")
	}
}

// TestAIImageService_Upload_ReplayKeepsObjectWhenKeyEqualsWinner 是上一条的防御性
// 补充：仓储返回的重放行若恰好指向本次候选对象键，也不得删除。
func TestAIImageService_Upload_ReplayKeepsObjectWhenKeyEqualsWinner(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)

	segment := bytes.Repeat([]byte{0xCC}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	winner := aiImageTestStoredRow(
		aiImageTestUserID,
		aiImageTestRequestID,
		candidateKey,
		"image/png",
		content,
		4,
		4,
	)

	store := &aiImageStoreFake{
		createResult: &repository.CreateAIImageResult{
			Image:    winner,
			Replayed: true,
		},
	}
	objects := storagetest.NewFakeObjectStorage()

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: newAIImageTestRandomSource(segment)},
	)

	result, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)
	requireAIImageTestNoError(t, err, "重放命中候选对象键")

	if !result.Replayed {
		t.Fatalf("必须返回 Replayed=true")
	}

	if len(objects.DeleteCalls()) != 0 {
		t.Fatalf("候选对象就是胜出对象时不得删除")
	}

	if _, exists := objects.Object(candidateKey); !exists {
		t.Fatalf("胜出对象必须仍然存在")
	}
}

// TestAIImageService_Upload_ReplayCleanupFailureDefers 覆盖卡片 14.3-14：并发落败
// 清理失败仍返回胜出记录并置 CleanupDeferred=true。
func TestAIImageService_Upload_ReplayCleanupFailureDefers(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)

	winnerKey := "ai-images/" + aiImageTestUserID + "/" +
		strings.Repeat("dd", aiImageRandomSegmentBytes)

	segment := bytes.Repeat([]byte{0xEE}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	winner := aiImageTestStoredRow(
		aiImageTestUserID,
		aiImageTestRequestID,
		winnerKey,
		"image/png",
		content,
		4,
		4,
	)

	store := &aiImageStoreFake{
		createResult: &repository.CreateAIImageResult{
			Image:    winner,
			Replayed: true,
		},
	}
	objects := storagetest.NewFakeObjectStorage()
	objects.SeedObject(winnerKey, content, "image/png")
	objects.SetDeleteFailure(errors.New(aiImageTestSensitiveMarker))

	harness := newAIImageTestFile(t, content, "image/png", "fixture.png")
	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{Random: newAIImageTestRandomSource(segment)},
	)

	result, err := service.Upload(
		context.Background(),
		UploadAIImageInput{
			UserID:          aiImageTestUserID,
			UploadRequestID: aiImageTestRequestID,
			File:            harness.input,
		},
	)
	requireAIImageTestNoError(t, err, "落败清理失败仍返回胜出记录")

	if !result.Replayed {
		t.Fatalf("必须返回 Replayed=true")
	}

	if !result.CleanupDeferred {
		t.Fatalf("落败清理失败必须置 CleanupDeferred=true")
	}

	if result.Image.ID != winner.ID {
		t.Fatalf("必须返回胜出记录")
	}

	if len(objects.DeleteCalls()) != 1 {
		t.Fatalf("必须尝试清理落败候选一次")
	}

	for _, deleted := range objects.DeleteCalls() {
		if deleted == winnerKey {
			t.Fatalf("任何情况下都不得删除胜出对象")
		}
	}

	if _, exists := objects.Object(winnerKey); !exists {
		t.Fatalf("胜出对象必须仍然存在")
	}

	if _, exists := objects.Object(candidateKey); !exists {
		t.Fatalf("清理失败时候选对象必须仍然存在")
	}
}

// TestAIImageService_Upload_RejectsContradictoryCreateResult 覆盖卡片 14.3-15：
// 仓储返回与候选对象或指纹矛盾的成功结果时失败关闭且不删除任何对象。
func TestAIImageService_Upload_RejectsContradictoryCreateResult(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	otherContent := aiImageTestPNG(t, 5, 4)

	segment := bytes.Repeat([]byte{0x12}, aiImageRandomSegmentBytes)
	candidateKey := "ai-images/" + aiImageTestUserID + "/" +
		hex.EncodeToString(segment)

	winnerKey := "ai-images/" + aiImageTestUserID + "/" +
		strings.Repeat("34", aiImageRandomSegmentBytes)

	winnerRow := func() model.AIImage {
		return aiImageTestStoredRow(
			aiImageTestUserID,
			aiImageTestRequestID,
			winnerKey,
			"image/png",
			content,
			4,
			4,
		)
	}

	cases := []struct {
		name string

		result *repository.CreateAIImageResult

		nilResult bool
	}{
		{
			name:      "返回 nil 结果",
			nilResult: true,
		},
		{
			name: "摘要矛盾",
			result: &repository.CreateAIImageResult{
				Image: aiImageTestStoredRow(
					aiImageTestUserID,
					aiImageTestRequestID,
					winnerKey,
					"image/png",
					otherContent,
					5,
					4,
				),
				Replayed: true,
			},
		},
		{
			name: "字节数矛盾",
			result: &repository.CreateAIImageResult{
				Image: aiImageTestMutateRow(
					winnerRow(),
					func(row *model.AIImage) { row.SizeBytes++ },
				),
				Replayed: true,
			},
		},
		{
			name: "MIME 矛盾",
			result: &repository.CreateAIImageResult{
				Image: aiImageTestMutateRow(
					winnerRow(),
					func(row *model.AIImage) { row.MIMEType = "image/jpeg" },
				),
				Replayed: true,
			},
		},
		{
			name: "宽高矛盾",
			result: &repository.CreateAIImageResult{
				Image: aiImageTestMutateRow(
					winnerRow(),
					func(row *model.AIImage) { row.Width = 9 },
				),
				Replayed: true,
			},
		},
		{
			name: "首次创建却指向别的对象键",
			result: &repository.CreateAIImageResult{
				Image:    winnerRow(),
				Replayed: false,
			},
		},
		{
			name: "首次创建却没有对象键",
			result: &repository.CreateAIImageResult{
				Image: aiImageTestMutateRow(
					winnerRow(),
					func(row *model.AIImage) { row.ObjectKey = nil },
				),
				Replayed: false,
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &aiImageStoreFake{
				createResult:    testCase.result,
				nilCreateResult: testCase.nilResult,
			}
			objects := storagetest.NewFakeObjectStorage()
			objects.SeedObject(winnerKey, content, "image/png")

			harness := newAIImageTestFile(
				t,
				content,
				"image/png",
				"fixture.png",
			)
			service := newAIImageTestService(
				t,
				store,
				objects,
				AIImageServiceDependencies{
					Random: newAIImageTestRandomSource(segment),
				},
			)

			_, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          aiImageTestUserID,
					UploadRequestID: aiImageTestRequestID,
					File:            harness.input,
				},
			)

			requireAIImageTestIs(
				t,
				err,
				ErrAIImageStorageInconsistent,
				testCase.name,
			)
			requireAIImageTestStableText(
				t,
				err,
				ErrAIImageStorageInconsistent.Error(),
			)

			if len(objects.DeleteCalls()) != 0 {
				t.Fatalf("矛盾结果不得触发任何删除")
			}

			if _, exists := objects.Object(winnerKey); !exists {
				t.Fatalf("不得删除可能已被引用的对象")
			}

			if _, exists := objects.Object(candidateKey); !exists {
				t.Fatalf("矛盾结果下候选对象也必须保留")
			}
		})
	}
}

// TestAIImageService_Upload_ConcurrentSameRequest 覆盖卡片 14.3-13 与十一的并发
// 断言：两个受控协程都查询到不存在、都完成不同候选对象上传，再竞争同一仓储
// 请求；只清理落败候选，绝不删除胜出对象。屏障固定交错，不使用 sleep。
func TestAIImageService_Upload_ConcurrentSameRequest(t *testing.T) {
	content := aiImageTestPNG(t, 8, 6)

	queryBarrier := newAIImageTestRendezvous(2)
	putBarrier := newAIImageTestRendezvous(2)
	createBarrier := newAIImageTestRendezvous(2)

	store := &aiImageStoreFake{
		beforeGet:    queryBarrier.wait,
		beforeCreate: createBarrier.wait,
	}

	objects := &aiImageBarrierStorage{
		FakeObjectStorage: storagetest.NewFakeObjectStorage(),
		barrier:           putBarrier,
	}

	service := newAIImageTestService(
		t,
		store,
		objects,
		AIImageServiceDependencies{
			Random: newAIImageTestRandomSource(
				bytes.Repeat([]byte{0x0A}, aiImageRandomSegmentBytes),
				bytes.Repeat([]byte{0x0B}, aiImageRandomSegmentBytes),
			),
		},
	)

	type outcome struct {
		result *UploadAIImageResult

		err error
	}

	outcomes := make([]outcome, 2)

	var group sync.WaitGroup
	group.Add(2)

	for index := 0; index < 2; index++ {
		go func(slot int) {
			defer group.Done()

			harness := newAIImageTestFile(
				t,
				content,
				"image/png",
				"fixture.png",
			)

			results, err := service.Upload(
				context.Background(),
				UploadAIImageInput{
					UserID:          aiImageTestUserID,
					UploadRequestID: aiImageTestRequestID,
					File:            harness.input,
				},
			)

			outcomes[slot] = outcome{result: results, err: err}
		}(index)
	}

	group.Wait()

	for _, current := range outcomes {
		requireAIImageTestNoError(t, current.err, "并发上传")
	}

	if store.recordCount() != 1 {
		t.Fatalf("数据库业务记录必须只有一条，实际 %d 条", store.recordCount())
	}

	if store.createCallCount() != 2 {
		t.Fatalf("两个调用都必须竞争同一仓储请求")
	}

	putCalls := objects.PutCalls()
	if len(putCalls) != 2 {
		t.Fatalf("两个调用都必须各自完成一次上传")
	}

	if putCalls[0].ObjectKey == putCalls[1].ObjectKey {
		t.Fatalf("两个候选对象键必须不同")
	}

	winnerKey := store.record(t, 0).ObjectKey
	if winnerKey == nil {
		t.Fatalf("胜出记录必须有对象键")
	}

	deleteCalls := objects.DeleteCalls()
	if len(deleteCalls) != 1 {
		t.Fatalf("落败对象必须被删除一次，实际 %d 次", len(deleteCalls))
	}

	if deleteCalls[0] == *winnerKey {
		t.Fatalf("任何情况下都不得删除胜出对象")
	}

	loserKey := ""

	for _, call := range putCalls {
		if call.ObjectKey != *winnerKey {
			loserKey = call.ObjectKey
		}
	}

	if loserKey == "" {
		t.Fatalf("必须存在一个与胜出对象键不同的候选对象")
	}

	if deleteCalls[0] != loserKey {
		t.Fatalf("删除的必须是落败候选对象键")
	}

	if _, exists := objects.Object(*winnerKey); !exists {
		t.Fatalf("胜出对象必须仍然存在")
	}

	if _, exists := objects.Object(loserKey); exists {
		t.Fatalf("落败对象必须已被清理")
	}

	replayCount := 0
	firstCreateCount := 0
	winnerIDs := make([]string, 0, 2)

	for _, current := range outcomes {
		if current.result == nil {
			t.Fatalf("成功的调用必须返回结果")
		}

		if current.result.Replayed {
			replayCount++
		} else {
			firstCreateCount++
		}

		if current.result.CleanupDeferred {
			t.Fatalf("补偿成功时不得置 CleanupDeferred")
		}

		winnerIDs = append(winnerIDs, current.result.Image.ID)
	}

	if firstCreateCount != 1 || replayCount != 1 {
		t.Fatalf("必须恰好一个 Replayed=false、一个 Replayed=true")
	}

	if winnerIDs[0] != winnerIDs[1] {
		t.Fatalf("两个调用必须指向同一图片编号")
	}
}

// TestAIImageService_Preview_AuthAndState 覆盖卡片 14.3-16 的所有权与状态分支。
func TestAIImageService_Preview_AuthAndState(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	objectKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("55", 32)

	ready := aiImageTestStoredRow(
		aiImageTestUserID,
		aiImageTestRequestID,
		objectKey,
		"image/png",
		content,
		4,
		4,
	)

	cases := []struct {
		name string

		row func() model.AIImage

		accessErr error

		expected error
	}{
		{
			name:      "越权或不存在",
			accessErr: repository.ErrAIImageNotFound,
			expected:  repository.ErrAIImageNotFound,
		},
		{
			name: "未就绪状态",
			row: func() model.AIImage {
				return aiImageTestMutateRow(ready, func(row *model.AIImage) {
					row.Status = model.AIImageStatusDeletePending
				})
			},
			expected: ErrAIImageObjectUnavailable,
		},
		{
			name: "删除中状态",
			row: func() model.AIImage {
				return aiImageTestMutateRow(ready, func(row *model.AIImage) {
					row.Status = model.AIImageStatusDeleting
				})
			},
			expected: ErrAIImageObjectUnavailable,
		},
		{
			name: "墓碑状态",
			row: func() model.AIImage {
				return aiImageTestMutateRow(ready, func(row *model.AIImage) {
					row.Status = model.AIImageStatusDeleted
					row.ObjectKey = nil
				})
			},
			expected: ErrAIImageObjectUnavailable,
		},
		{
			name: "对象键为空",
			row: func() model.AIImage {
				return aiImageTestMutateRow(ready, func(row *model.AIImage) {
					row.ObjectKey = nil
				})
			},
			expected: ErrAIImageObjectUnavailable,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			row := ready
			if testCase.row != nil {
				row = testCase.row()
			}

			store := &aiImageStoreFake{
				accessErr: testCase.accessErr,
				accessSnapshot: aiImageTestAccessSnapshot(
					row,
					time.Unix(1850000000, 0).UTC(),
				),
			}
			objects := storagetest.NewFakeObjectStorage()
			objects.SeedObject(objectKey, content, "image/png")

			service := newAIImageTestService(t, store, objects)

			_, err := service.Preview(
				context.Background(),
				aiImageTestUserID,
				row.ID,
			)

			requireAIImageTestIs(t, err, testCase.expected, testCase.name)
			requireAIImageTestStableText(t, err, testCase.expected.Error())
			requireAIImageTestNoSensitiveText(
				t,
				err,
				aiImageTestSensitiveField{Label: "对象键", Value: objectKey},
			)

			if len(objects.PresignPreviewCalls()) != 0 {
				t.Fatalf("禁止签名的情况不得签发预览地址")
			}

			if len(objects.StatCalls()) != 0 {
				t.Fatalf("状态不允许时不得检查对象")
			}
		})
	}
}

// TestAIImageService_Preview_ExpiryBoundary 覆盖卡片 14.3-16 的到期边界：
// expires_at <= observed_at 即不可用，判定只用数据库时间。
func TestAIImageService_Preview_ExpiryBoundary(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	objectKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("66", 32)

	observedAt := time.Unix(1850000000, 0).UTC()

	cases := []struct {
		name string

		expiresAt time.Time

		expected error
	}{
		{
			name:      "恰好到期",
			expiresAt: observedAt,
			expected:  ErrAIImageObjectUnavailable,
		},
		{
			name:      "已过期",
			expiresAt: observedAt.Add(-time.Second),
			expected:  ErrAIImageObjectUnavailable,
		},
		{
			name:      "尚未到期",
			expiresAt: observedAt.Add(time.Second),
			expected:  nil,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			row := aiImageTestStoredRow(
				aiImageTestUserID,
				aiImageTestRequestID,
				objectKey,
				"image/png",
				content,
				4,
				4,
			)
			row.ExpiresAt = testCase.expiresAt

			store := &aiImageStoreFake{
				accessSnapshot: aiImageTestAccessSnapshot(row, observedAt),
			}
			objects := storagetest.NewFakeObjectStorage()
			objects.SeedObject(objectKey, content, "image/png")

			service := newAIImageTestService(t, store, objects)

			_, err := service.Preview(
				context.Background(),
				aiImageTestUserID,
				row.ID,
			)

			if testCase.expected == nil {
				requireAIImageTestNoError(t, err, "未到期预览")

				return
			}

			requireAIImageTestIs(t, err, testCase.expected, testCase.name)

			if len(objects.StatCalls()) != 0 {
				t.Fatalf("到期时不得检查对象")
			}
		})
	}
}

// TestAIImageService_Preview_ObjectFailures 覆盖卡片 14.3-16 的对象不存在、
// 元数据不一致、Stat 故障与签名故障。
func TestAIImageService_Preview_ObjectFailures(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	objectKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("77", 32)
	observedAt := time.Unix(1850000000, 0).UTC()

	cases := []struct {
		name string

		prepare func(*storagetest.FakeObjectStorage)

		expected error
	}{
		{
			name:     "对象不存在",
			prepare:  func(objects *storagetest.FakeObjectStorage) {},
			expected: ErrAIImageObjectUnavailable,
		},
		{
			name: "对象字节数不一致",
			prepare: func(objects *storagetest.FakeObjectStorage) {
				objects.SeedObject(objectKey, append(content, 0x00), "image/png")
			},
			expected: ErrAIImageStorageInconsistent,
		},
		{
			name: "对象内容类型不一致",
			prepare: func(objects *storagetest.FakeObjectStorage) {
				objects.SeedObject(objectKey, content, "image/jpeg")
			},
			expected: ErrAIImageStorageInconsistent,
		},
		{
			name: "Stat 故障",
			prepare: func(objects *storagetest.FakeObjectStorage) {
				objects.SeedObject(objectKey, content, "image/png")
				objects.SetStatFailure(errors.New(aiImageTestSensitiveMarker))
			},
			expected: ErrAIImageStorageUnavailable,
		},
		{
			name: "签名故障",
			prepare: func(objects *storagetest.FakeObjectStorage) {
				objects.SeedObject(objectKey, content, "image/png")
				objects.SetPresignPreviewFailure(
					errors.New(aiImageTestSensitiveMarker),
				)
			},
			expected: ErrAIImageStorageUnavailable,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			row := aiImageTestStoredRow(
				aiImageTestUserID,
				aiImageTestRequestID,
				objectKey,
				"image/png",
				content,
				4,
				4,
			)
			row.ExpiresAt = observedAt.Add(time.Hour)

			store := &aiImageStoreFake{
				accessSnapshot: aiImageTestAccessSnapshot(row, observedAt),
			}
			objects := storagetest.NewFakeObjectStorage()
			testCase.prepare(objects)

			service := newAIImageTestService(t, store, objects)

			_, err := service.Preview(
				context.Background(),
				aiImageTestUserID,
				row.ID,
			)

			requireAIImageTestIs(t, err, testCase.expected, testCase.name)
			requireAIImageTestStableText(t, err, testCase.expected.Error())
			requireAIImageTestNoSensitiveText(
				t,
				err,
				aiImageTestSensitiveField{Label: "对象键", Value: objectKey},
				aiImageTestSensitiveField{
					Label: "存储故障原文",
					Value: aiImageTestSensitiveMarker,
				},
				aiImageTestSensitiveField{
					Label: "存储端点",
					Value: "storage.test",
				},
				aiImageTestSensitiveField{
					Label: "签名地址",
					Value: "https://",
				},
			)

			if len(objects.PresignInternalReadCalls()) != 0 {
				t.Fatalf("预览不得调用内部读取签名")
			}

			if store.accessCallCount() != 1 {
				t.Fatalf("预览必须只读取一次快照")
			}

			if store.createCallCount() != 0 {
				t.Fatalf("预览不得调用创建")
			}

			if len(store.scheduleCallsCopy()) != 0 {
				t.Fatalf("预览不得调用仓储写方法")
			}
		})
	}
}

// TestAIImageService_Preview_SucceedsWithoutRenewal 覆盖卡片 14.3-16 的成功分支与
// 14.3-17：只调用 PresignPreview，不调用内部读取签名，不修改图片记录。
// TestAIImageService_Preview_RequiresCanonicalObjectContentType 覆盖卡片 14.5：
// 对象类型必须与数据库里的规范 MIME 逐字一致；同名类型带参数、空值、参数无法解析
// 都算不一致，不能静默视为同义。
func TestAIImageService_Preview_RequiresCanonicalObjectContentType(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	objectKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("78", 32)
	observedAt := time.Unix(1850000000, 0).UTC()

	cases := []struct {
		name string

		contentType string

		consistent bool
	}{
		{name: "规范类型", contentType: "image/png", consistent: true},
		{name: "同名类型带参数", contentType: "image/png; charset=utf-8"},
		{name: "完全不同的类型", contentType: "text/plain"},
		{name: "空类型", contentType: ""},
		{name: "参数无法解析", contentType: "image/png; =broken"},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			row := aiImageTestStoredRow(
				aiImageTestUserID,
				aiImageTestRequestID,
				objectKey,
				"image/png",
				content,
				4,
				4,
			)
			row.ExpiresAt = observedAt.Add(time.Hour)

			store := &aiImageStoreFake{
				accessSnapshot: aiImageTestAccessSnapshot(row, observedAt),
			}
			objects := storagetest.NewFakeObjectStorage()
			objects.SeedObject(objectKey, content, testCase.contentType)

			service := newAIImageTestService(t, store, objects)

			result, err := service.Preview(
				context.Background(),
				aiImageTestUserID,
				row.ID,
			)

			if testCase.consistent {
				requireAIImageTestNoError(t, err, testCase.name)

				if result == nil || strings.TrimSpace(result.URL) == "" {
					t.Fatalf("类型一致时必须返回非空预览地址")
				}

				if len(objects.PresignPreviewCalls()) != 1 {
					t.Fatalf("类型一致时必须恰好生成一次预览签名")
				}

				return
			}

			if result != nil {
				t.Fatalf("类型不一致时不得返回预览结果")
			}

			requireAIImageTestIs(
				t,
				err,
				ErrAIImageStorageInconsistent,
				testCase.name,
			)
			requireAIImageTestStableText(
				t,
				err,
				ErrAIImageStorageInconsistent.Error(),
			)
			requireAIImageTestNoSensitiveText(
				t,
				err,
				aiImageTestSensitiveField{Label: "对象键", Value: objectKey},
				aiImageTestSensitiveField{
					Label: "对象类型",
					Value: testCase.contentType,
				},
				aiImageTestSensitiveField{
					Label: "存储端点",
					Value: "storage.test",
				},
			)

			if len(objects.PresignPreviewCalls()) != 0 {
				t.Fatalf("类型不一致时不得生成预览签名")
			}
		})
	}
}

// TestAIImageService_Preview_RejectsAnomalousSnapshot 覆盖卡片 16：快照返回
// (nil, nil) 或观察时间为零值都是仓储协议异常，必须失败关闭，且不得访问对象存储。
func TestAIImageService_Preview_RejectsAnomalousSnapshot(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	objectKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("79", 32)
	observedAt := time.Unix(1850000000, 0).UTC()

	cases := []struct {
		name string

		prepare func(*aiImageStoreFake)
	}{
		{
			name: "快照为 nil",
			prepare: func(store *aiImageStoreFake) {
				store.nilAccessSnapshot = true
			},
		},
		{
			name: "观察时间为零值",
			prepare: func(store *aiImageStoreFake) {
				row := aiImageTestStoredRow(
					aiImageTestUserID,
					aiImageTestRequestID,
					objectKey,
					"image/png",
					content,
					4,
					4,
				)
				row.ExpiresAt = observedAt.Add(time.Hour)

				store.accessSnapshot = aiImageTestAccessSnapshot(
					row,
					time.Time{},
				)
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &aiImageStoreFake{}
			testCase.prepare(store)

			objects := storagetest.NewFakeObjectStorage()
			objects.SeedObject(objectKey, content, "image/png")

			service := newAIImageTestService(t, store, objects)

			result, err := service.Preview(
				context.Background(),
				aiImageTestUserID,
				aiImageTestImageID,
			)

			if result != nil {
				t.Fatalf("协议异常时不得返回预览结果")
			}

			requireAIImageTestIs(
				t,
				err,
				ErrAIImageRepositoryUnavailable,
				testCase.name,
			)
			requireAIImageTestStableText(
				t,
				err,
				ErrAIImageRepositoryUnavailable.Error(),
			)
			requireAIImageTestNotIs(
				t,
				err,
				repository.ErrAIImageNotFound,
				"协议异常不得判定为不存在",
			)

			if len(objects.StatCalls()) != 0 {
				t.Fatalf("协议异常时不得读取对象状态")
			}

			requireAIImageTestNoStorageCalls(t, objects)
		})
	}
}

// TestAIImageService_Preview_RejectsBlankPresignURL 覆盖卡片 16：空白地址配上
// nil 错误是矛盾的成功信号，必须失败关闭，而不是当成成功返回。
func TestAIImageService_Preview_RejectsBlankPresignURL(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	objectKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("7a", 32)
	observedAt := time.Unix(1850000000, 0).UTC()

	row := aiImageTestStoredRow(
		aiImageTestUserID,
		aiImageTestRequestID,
		objectKey,
		"image/png",
		content,
		4,
		4,
	)
	row.ExpiresAt = observedAt.Add(time.Hour)

	store := &aiImageStoreFake{
		accessSnapshot: aiImageTestAccessSnapshot(row, observedAt),
	}

	objects := storagetest.NewFakeObjectStorage()
	objects.SeedObject(objectKey, content, "image/png")

	service := newAIImageTestService(
		t,
		store,
		&aiImageBlankPresignStorage{FakeObjectStorage: objects},
	)

	result, err := service.Preview(
		context.Background(),
		aiImageTestUserID,
		row.ID,
	)

	if result != nil {
		t.Fatalf("空白签名地址不得返回成功结果")
	}

	requireAIImageTestIs(t, err, ErrAIImageStorageInconsistent, "空白签名地址")
	requireAIImageTestStableText(t, err, ErrAIImageStorageInconsistent.Error())
	requireAIImageTestNoSensitiveText(
		t,
		err,
		aiImageTestSensitiveField{Label: "对象键", Value: objectKey},
		aiImageTestSensitiveField{Label: "存储端点", Value: "storage.test"},
	)

	if len(objects.PresignPreviewCalls()) != 1 {
		t.Fatalf("必须确认预览签名被调用一次")
	}
}

func TestAIImageService_Preview_SucceedsWithoutRenewal(t *testing.T) {
	content := aiImageTestPNG(t, 9, 7)
	objectKey := "ai-images/" + aiImageTestUserID + "/" + strings.Repeat("88", 32)
	observedAt := time.Unix(1850000000, 0).UTC()

	row := aiImageTestStoredRow(
		aiImageTestUserID,
		aiImageTestRequestID,
		objectKey,
		"image/png",
		content,
		9,
		7,
	)
	row.ExpiresAt = observedAt.Add(time.Hour)
	row.OriginalFilename = "预览图.png"

	// records 里放同一行，便于调用前后逐字段比较，证明预览是纯只读路径。
	store := &aiImageStoreFake{
		records:        []model.AIImage{row},
		accessSnapshot: aiImageTestAccessSnapshot(row, observedAt),
	}
	objects := storagetest.NewFakeObjectStorage()
	objects.SeedObject(objectKey, content, "image/png")

	service := newAIImageTestService(t, store, objects)

	beforeRow := store.record(t, 0)

	result, err := service.Preview(
		context.Background(),
		aiImageTestUserID,
		row.ID,
	)
	requireAIImageTestNoError(t, err, "预览成功")

	options := aiImageTestOptions()

	if result.ExpiresIn != options.PreviewTTL {
		t.Fatalf("预览有效时长必须来自服务配置")
	}

	previewCalls := objects.PresignPreviewCalls()
	if len(previewCalls) != 1 {
		t.Fatalf("必须恰好签发一次预览地址")
	}

	if previewCalls[0].ObjectKey != objectKey {
		t.Fatalf("预览必须使用记录里的对象键")
	}

	if previewCalls[0].Expires != options.PreviewTTL {
		t.Fatalf("预览时长必须来自服务配置")
	}

	if previewCalls[0].DisplayFilename != "预览图.png" {
		t.Fatalf("预览必须传入原显示文件名")
	}

	if previewCalls[0].ContentType != "image/png" {
		t.Fatalf("预览必须传入规范 MIME")
	}

	if !strings.HasPrefix(result.URL, "https://storage.test/preview?") {
		t.Fatalf("返回地址必须是预览签名地址")
	}

	if !strings.Contains(result.URL, "expires=10m0s") {
		t.Fatalf("返回地址必须携带配置的预览时长")
	}

	if strings.Contains(result.URL, "/read?") {
		t.Fatalf("返回地址不得是内部读取地址")
	}

	if len(objects.PresignInternalReadCalls()) != 0 {
		t.Fatalf("不得调用内部读取签名")
	}

	if len(objects.PresignDownloadCalls()) != 0 {
		t.Fatalf("不得调用附件下载签名")
	}

	if len(objects.StatCalls()) != 1 {
		t.Fatalf("必须恰好检查一次对象")
	}

	if store.accessCallCount() != 1 {
		t.Fatalf("必须恰好读取一次快照")
	}

	if len(store.scheduleCallsCopy()) != 0 {
		t.Fatalf("预览不得调用仓储写方法")
	}

	afterRow := store.record(t, 0)

	if !reflect.DeepEqual(beforeRow, afterRow) {
		t.Fatalf("预览不得修改图片记录")
	}

	if afterRow.ExpiresAt != row.ExpiresAt {
		t.Fatalf("预览不得延长到期时间")
	}

	if afterRow.Version != row.Version {
		t.Fatalf("预览不得推进版本")
	}
}

// TestAIImageService_Delete_Transitions 覆盖卡片 14.3-18：首次、重放、正在使用、
// 不存在与仓储故障。
func TestAIImageService_Delete_Transitions(t *testing.T) {
	cases := []struct {
		name string

		scheduleErr error

		replayed bool

		expected error
	}{
		{name: "首次删除", replayed: false, expected: nil},
		{name: "重复删除", replayed: true, expected: nil},
		{
			name:        "正在被引用",
			scheduleErr: repository.ErrAIImageInUse,
			expected:    repository.ErrAIImageInUse,
		},
		{
			name:        "不存在或越权",
			scheduleErr: repository.ErrAIImageNotFound,
			expected:    repository.ErrAIImageNotFound,
		},
		{
			name:        "输入非法",
			scheduleErr: repository.ErrInvalidAIImageInput,
			expected:    repository.ErrInvalidAIImageInput,
		},
		{
			name:        "仓储故障",
			scheduleErr: errors.New(aiImageTestSensitiveMarker),
			expected:    ErrAIImageRepositoryUnavailable,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			store := &aiImageStoreFake{
				scheduleErr: testCase.scheduleErr,
				scheduleResult: &repository.ScheduleAIImageDeletionResult{
					Image:    model.AIImage{ID: aiImageTestImageID},
					Replayed: testCase.replayed,
				},
			}
			objects := storagetest.NewFakeObjectStorage()

			service := newAIImageTestService(t, store, objects)

			result, err := service.Delete(
				context.Background(),
				aiImageTestUserID,
				aiImageTestImageID,
			)

			if testCase.expected != nil {
				requireAIImageTestIs(t, err, testCase.expected, testCase.name)
				requireAIImageTestStableText(
					t,
					err,
					testCase.expected.Error(),
				)
				requireAIImageTestNoSensitiveText(
					t,
					err,
					aiImageTestSensitiveField{
						Label: "仓储故障原文",
						Value: aiImageTestSensitiveMarker,
					},
				)
			} else {
				requireAIImageTestNoError(t, err, testCase.name)

				if result.Replayed != testCase.replayed {
					t.Fatalf(
						"Replayed 期望 %v，实际 %v",
						testCase.replayed,
						result.Replayed,
					)
				}
			}

			calls := store.scheduleCallsCopy()
			if len(calls) != 1 {
				t.Fatalf("必须恰好调用一次延迟删除")
			}

			if calls[0].Reason != aiImageDeleteReasonUserRequested {
				t.Fatalf("删除原因必须是用户请求")
			}

			if calls[0].DeleteDelay != aiImageTestOptions().DeleteDelay {
				t.Fatalf("删除延迟必须来自服务配置")
			}

			if calls[0].UserID != aiImageTestUserID {
				t.Fatalf("删除必须按规范化用户编号")
			}

			if calls[0].ImageID != aiImageTestImageID {
				t.Fatalf("删除必须按规范化图片编号")
			}

			requireAIImageTestNoStorageCalls(t, objects)
		})
	}
}

// TestAIImageService_Delete_RejectsInvalidIdentifier 覆盖卡片 13 的前置校验：
// 非法编号在调用仓储之前失败。
// TestAIImageService_Delete_WrapsRepositorySentinelsWithoutLeaking 覆盖卡片 14.4：
// 仓储用带敏感前缀的包装错误返回业务哨兵时，errors.Is 仍须判定到业务哨兵，而对
// 外文本只能等于该哨兵的固定文案，前缀不得泄露。
func TestAIImageService_Delete_WrapsRepositorySentinelsWithoutLeaking(t *testing.T) {
	sentinels := []error{
		repository.ErrAIImageNotFound,
		repository.ErrAIImageInUse,
		repository.ErrInvalidAIImageInput,
	}

	for _, sentinel := range sentinels {
		t.Run(sentinel.Error(), func(t *testing.T) {
			store := &aiImageStoreFake{
				scheduleErr: fmt.Errorf(
					"%s: %w",
					aiImageTestSensitiveMarker,
					sentinel,
				),
			}
			objects := storagetest.NewFakeObjectStorage()

			service := newAIImageTestService(t, store, objects)

			result, err := service.Delete(
				context.Background(),
				aiImageTestUserID,
				aiImageTestImageID,
			)

			if result != nil {
				t.Fatalf("删除失败时不得返回结果")
			}

			requireAIImageTestIs(t, err, sentinel, sentinel.Error())
			requireAIImageTestStableText(t, err, sentinel.Error())
			requireAIImageTestNoSensitiveText(
				t,
				err,
				aiImageTestSensitiveField{
					Label: "仓储错误前缀",
					Value: aiImageTestSensitiveMarker,
				},
			)
			requireAIImageTestNotIs(
				t,
				err,
				ErrAIImageRepositoryUnavailable,
				"业务哨兵不得被降级为仓储不可用",
			)

			if len(store.scheduleCallsCopy()) != 1 {
				t.Fatalf("必须恰好调用一次延迟删除")
			}

			requireAIImageTestNoStorageCalls(t, objects)
		})
	}
}

func TestAIImageService_Delete_RejectsInvalidIdentifier(t *testing.T) {
	store := &aiImageStoreFake{}
	objects := storagetest.NewFakeObjectStorage()
	service := newAIImageTestService(t, store, objects)

	_, err := service.Delete(
		context.Background(),
		aiImageTestUserID,
		"不是图片编号",
	)

	requireAIImageTestIs(t, err, ErrInvalidAIImage, "非法图片编号")
	requireAIImageTestStableText(t, err, ErrInvalidAIImage.Error())

	if len(store.scheduleCallsCopy()) != 0 {
		t.Fatalf("编号非法时不得调用仓储")
	}

	requireAIImageTestNoStorageCalls(t, objects)
}

// TestAIImageService_NewAIImageService_RejectsInvalidConfig 覆盖卡片 9.1 的失败关闭。
func TestAIImageService_NewAIImageService_RejectsInvalidConfig(t *testing.T) {
	cases := []struct {
		name string

		store AIImageStore

		objects storage.ObjectStorage

		options AIImageServiceOptions
	}{
		{
			name:    "仓储为空",
			store:   nil,
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptions(),
		},
		{
			name:    "对象存储为空",
			store:   &aiImageStoreFake{},
			objects: nil,
			options: aiImageTestOptions(),
		},
		{
			name:    "文件上限非正",
			store:   &aiImageStoreFake{},
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptionsWith(func(o *AIImageServiceOptions) {
				o.MaxFileBytes = 0
			}),
		},
		{
			name:    "宽度上限非正",
			store:   &aiImageStoreFake{},
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptionsWith(func(o *AIImageServiceOptions) {
				o.MaxWidth = -1
			}),
		},
		{
			name:    "高度上限非正",
			store:   &aiImageStoreFake{},
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptionsWith(func(o *AIImageServiceOptions) {
				o.MaxHeight = 0
			}),
		},
		{
			name:    "像素上限非正",
			store:   &aiImageStoreFake{},
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptionsWith(func(o *AIImageServiceOptions) {
				o.MaxPixels = 0
			}),
		},
		{
			name:    "未绑定寿命非正",
			store:   &aiImageStoreFake{},
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptionsWith(func(o *AIImageServiceOptions) {
				o.UnboundTTL = 0
			}),
		},
		{
			name:    "删除延迟非正",
			store:   &aiImageStoreFake{},
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptionsWith(func(o *AIImageServiceOptions) {
				o.DeleteDelay = 0
			}),
		},
		{
			name:    "预览时长非正",
			store:   &aiImageStoreFake{},
			objects: storagetest.NewFakeObjectStorage(),
			options: aiImageTestOptionsWith(func(o *AIImageServiceOptions) {
				o.PreviewTTL = 0
			}),
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			created, err := NewAIImageService(
				testCase.store,
				testCase.objects,
				testCase.options,
			)

			if created != nil {
				t.Fatalf("非法配置必须返回 nil 服务")
			}

			requireAIImageTestIs(
				t,
				err,
				ErrInvalidAIImageServiceConfig,
				testCase.name,
			)
			requireAIImageTestStableText(
				t,
				err,
				ErrInvalidAIImageServiceConfig.Error(),
			)
		})
	}
}

// TestAIImageService_FingerprintHelper 覆盖卡片十的“比较辅助函数必须有测试”：
// 五项指纹逐项变化都必须判定为不匹配。
// TestAIImageService_NewAIImageService_RejectsExtraDependencies 覆盖卡片 16：可选
// 依赖最多接受一个，多传必须失败关闭，不得静默忽略后面的参数。
func TestAIImageService_NewAIImageService_RejectsExtraDependencies(t *testing.T) {
	store := &aiImageStoreFake{}
	objects := storagetest.NewFakeObjectStorage()

	cases := []struct {
		name string

		dependencies []AIImageServiceDependencies

		accepted bool
	}{
		{name: "不传依赖", dependencies: nil, accepted: true},
		{
			name: "恰好一个依赖",
			dependencies: []AIImageServiceDependencies{
				{Random: aiImageTestSuccessRandomSource()},
			},
			accepted: true,
		},
		{
			name: "两个依赖",
			dependencies: []AIImageServiceDependencies{
				{Random: aiImageTestSuccessRandomSource()},
				{CleanupTimeout: time.Second},
			},
		},
		{
			name: "三个依赖",
			dependencies: []AIImageServiceDependencies{
				{Random: aiImageTestSuccessRandomSource()},
				{CleanupTimeout: time.Second},
				{CleanupTimeout: 2 * time.Second},
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			created, err := NewAIImageService(
				store,
				objects,
				aiImageTestOptions(),
				testCase.dependencies...,
			)

			if testCase.accepted {
				requireAIImageTestNoError(t, err, testCase.name)

				if created == nil {
					t.Fatalf("合法依赖数量必须返回可用服务")
				}

				return
			}

			if created != nil {
				t.Fatalf("多传依赖必须返回 nil 服务")
			}

			requireAIImageTestIs(
				t,
				err,
				ErrInvalidAIImageServiceConfig,
				testCase.name,
			)
			requireAIImageTestStableText(
				t,
				err,
				ErrInvalidAIImageServiceConfig.Error(),
			)
		})
	}
}

func TestAIImageService_FingerprintHelper(t *testing.T) {
	content := aiImageTestPNG(t, 4, 4)
	sum := sha256.Sum256(content)

	validated := &imageinput.ValidatedImage{
		OriginalFilename: "fixture.png",
		MIMEType:         "image/png",
		SizeBytes:        int64(len(content)),
		Width:            4,
		Height:           4,
		SHA256:           sum,
		Content:          content,
	}

	base := aiImageTestStoredRow(
		aiImageTestUserID,
		aiImageTestRequestID,
		"ai-images/"+aiImageTestUserID+"/"+strings.Repeat("99", 32),
		"image/png",
		content,
		4,
		4,
	)

	if !aiImageFingerprintMatches(base, validated) {
		t.Fatalf("完全一致的指纹必须匹配")
	}

	// 文件名、对象键与到期时间都不参与指纹比较。
	ignored := aiImageTestMutateRow(base, func(row *model.AIImage) {
		row.OriginalFilename = "别的名字.png"
		other := "ai-images/other/" + strings.Repeat("00", 32)
		row.ObjectKey = &other
		row.ExpiresAt = row.ExpiresAt.Add(72 * time.Hour)
		row.Status = model.AIImageStatusDeletePending
	})

	if !aiImageFingerprintMatches(ignored, validated) {
		t.Fatalf("文件名、对象键与到期时间不得参与指纹比较")
	}

	cases := []struct {
		name string

		mutate func(*model.AIImage)
	}{
		{
			name:   "摘要不同",
			mutate: func(row *model.AIImage) { row.SHA256 = make([]byte, sha256.Size) },
		},
		{
			name:   "摘要长度不同",
			mutate: func(row *model.AIImage) { row.SHA256 = row.SHA256[:16] },
		},
		{
			name:   "字节数不同",
			mutate: func(row *model.AIImage) { row.SizeBytes++ },
		},
		{
			name:   "MIME 不同",
			mutate: func(row *model.AIImage) { row.MIMEType = "image/jpeg" },
		},
		{
			name:   "宽度不同",
			mutate: func(row *model.AIImage) { row.Width++ },
		},
		{
			name:   "高度不同",
			mutate: func(row *model.AIImage) { row.Height++ },
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			mutated := aiImageTestMutateRow(base, testCase.mutate)

			if aiImageFingerprintMatches(mutated, validated) {
				t.Fatalf("%s 必须判定为不匹配", testCase.name)
			}
		})
	}

	if aiImageFingerprintMatches(base, nil) {
		t.Fatalf("空校验结果必须判定为不匹配")
	}
}

// TestAIImageService_ProductionFileAvoidsLocalClock 断言生产文件不使用本机时间：
// 到期与删除时刻一律由数据库给出，服务不做本地时间判断。
func TestAIImageService_ProductionFileAvoidsLocalClock(t *testing.T) {
	source, err := os.ReadFile("ai_image_service.go")
	requireAIImageTestNoError(t, err, "读取生产文件")

	text := string(source)

	if strings.Contains(text, "time.Now(") {
		t.Fatalf("图片业务服务不得读取本机时间")
	}

	// errors.Join 的 Error() 会拼接全部原因文本，可能把对象键、文件路径、端点或
	// 桶名带进对外文案；本文件只允许使用只输出固定哨兵文本的包装错误。
	if strings.Contains(text, "errors.Join(") {
		t.Fatalf("图片业务服务不得用 errors.Join 拼接底层错误文本")
	}
}
