package handler

import (
	"bytes"             // 构造小型多部分正文。
	"context"           // 实现业务服务假对象。
	"encoding/json"     // 解析并断言安全响应。
	"errors"            // 构造带哨兵的错误链。
	"fmt"               // 拼多部分字段头。
	"io"                // 读取传入服务的文件内容、构造流式超限正文。
	"mime/multipart"    // 生成真实多部分请求。
	"net/http"          // 执行处理器请求。
	"net/http/httptest" // 记录处理器响应。
	"net/textproto"     // 手工构造多部分字段头。
	"os"                // 检查临时目录残留。
	"strings"           // 构造边界输入与敏感串泄露断言。
	"testing"           // 测试框架。
	"time"              // 固定时间夹具与预览时长。

	"github.com/gin-gonic/gin"         // 构造处理器上下文。
	"go.uber.org/zap"                  // 观察处理器日志。
	"go.uber.org/zap/zapcore"          // 指定日志级别。
	"go.uber.org/zap/zaptest/observer" // 捕获日志记录。

	"github.com/wxw-wxw-wxw/starway/internal/imageinput" // 构造图片过大的细分错误。
	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 写入认证上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造图片记录夹具。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 使用仓储哨兵与删除结果。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 使用业务输入输出与哨兵。
)

const (
	aiImageTestUserID = "3f1c6f0e-8a2e-4a9e-9a3d-1c2b3a4d5e6f"

	// aiImageTestRequestID 是请求方提交的上传请求编号。
	aiImageTestRequestID = "0b3d0f6c-9a1b-4c2d-8e3f-5a6b7c8d9e0f"

	// aiImageTestRecordRequestID 是数据库记录里的上传请求编号：与请求方提交的
	// 值刻意不同，用来证明响应字段来自业务结果而不是原样回显多部分表单。
	aiImageTestRecordRequestID = "5e4d3c2b-1a09-4f8e-8d7c-6b5a4f3e2d1c"

	aiImageTestImageID = "7c9e6679-7425-40de-944b-e07fc1f90ae7"

	// aiImageTestObjectKey 是绝对不能出现在响应或日志里的内部对象键。
	aiImageTestObjectKey = "ai-images/2f9c/secret-object-key-do-not-leak"

	// aiImageTestSensitiveText 模拟底层错误文本，用来验证它不会进响应或日志。
	aiImageTestSensitiveText = "secret:/internal/path?token=do-not-leak"

	aiImageTestFilename = "photo.png"

	aiImageTestMIMEType = "image/png"

	// aiImageTestSpillBytes 超过多部分内存阈值，迫使标准库把文件部分落到临时文件。
	aiImageTestSpillBytes = aiImageMultipartMemoryBytes + 1024

	// aiImageTestSmallMaxFileBytes 用于请求体上限用例：请求体上限因此只有
	// 1 MiB 加 4 KiB，测试不必预分配巨大切片。
	aiImageTestSmallMaxFileBytes int64 = 4096
)

// fakeAIImageService 记录调用与参数，并返回用例预设的结果。
type fakeAIImageService struct {
	uploadCalls int

	previewCalls int

	deleteCalls int

	uploadInput service.UploadAIImageInput

	previewUserID string

	previewImageID string

	deleteUserID string

	deleteImageID string

	uploadResult *service.UploadAIImageResult

	uploadErr error

	previewResult *service.AIImagePreviewResult

	previewErr error

	deleteResult *repository.ScheduleAIImageDeletionResult

	deleteErr error
}

func (f *fakeAIImageService) Upload(
	_ context.Context,
	input service.UploadAIImageInput,
) (*service.UploadAIImageResult, error) {
	f.uploadCalls++
	f.uploadInput = input

	return f.uploadResult, f.uploadErr
}

func (f *fakeAIImageService) Preview(
	_ context.Context,
	userID string,
	imageID string,
) (*service.AIImagePreviewResult, error) {
	f.previewCalls++
	f.previewUserID = userID
	f.previewImageID = imageID

	return f.previewResult, f.previewErr
}

func (f *fakeAIImageService) Delete(
	_ context.Context,
	userID string,
	imageID string,
) (*repository.ScheduleAIImageDeletionResult, error) {
	f.deleteCalls++
	f.deleteUserID = userID
	f.deleteImageID = imageID

	return f.deleteResult, f.deleteErr
}

// aiImageTestPart 描述一个多部分字段。
type aiImageTestPart struct {
	fieldName string

	// isFile 为真时按文件部分发送；FileName 为空字符串表示显式空文件名，
	// 标准库会把它当成文本字段处理。
	isFile bool

	fileName string

	contentType string

	content []byte
}

// newAIImageTestForm 用标准库写入器生成真实的多部分正文。
func newAIImageTestForm(
	t *testing.T,
	parts []aiImageTestPart,
) (string, []byte) {
	t.Helper()

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	for _, part := range parts {
		if !part.isFile {
			if err := writer.WriteField(
				part.fieldName,
				string(part.content),
			); err != nil {
				t.Fatalf("写入多部分文本字段失败: %v", err)
			}
			continue
		}

		header := textproto.MIMEHeader{}
		header.Set(
			"Content-Disposition",
			fmt.Sprintf(
				"form-data; name=%q; filename=%q",
				part.fieldName,
				part.fileName,
			),
		)
		if part.contentType != "" {
			header.Set("Content-Type", part.contentType)
		}

		partWriter, err := writer.CreatePart(header)
		if err != nil {
			t.Fatalf("创建多部分文件字段失败: %v", err)
		}

		if _, err := partWriter.Write(part.content); err != nil {
			t.Fatalf("写入多部分文件字段失败: %v", err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("关闭多部分写入器失败: %v", err)
	}

	return writer.FormDataContentType(), body.Bytes()
}

// aiImageTestUploadParts 返回一组合法字段：一个请求编号与一个文件。
func aiImageTestUploadParts(
	requestID string,
	content []byte,
) []aiImageTestPart {
	return []aiImageTestPart{
		{fieldName: "request_id", content: []byte(requestID)},
		{
			fieldName:   "file",
			isFile:      true,
			fileName:    aiImageTestFilename,
			contentType: aiImageTestMIMEType,
			content:     content,
		},
	}
}

// newAIImageTestContext 构造带请求的 gin 上下文与响应记录器。
func newAIImageTestContext(
	t *testing.T,
	method string,
	target string,
	body []byte,
	contentType string,
) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()

	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}

	c.Request = httptest.NewRequest(method, target, reader)
	if contentType != "" {
		c.Request.Header.Set("Content-Type", contentType)
	}

	return c, recorder
}

// newAIImageTestRouteContext 构造带 image_id 路由参数的请求。
//
// 请求目标固定写成合法路径，编号一律直接写入路由参数：处理器只读取
// c.Param("image_id")，而“前后带空白”“带 urn 前缀”这类非法编号根本放不进
// 真实 URL，直接注入参数才能覆盖到处理器的校验分支。
func newAIImageTestRouteContext(
	t *testing.T,
	method string,
	imageID string,
) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()

	c, recorder := newAIImageTestContext(
		t,
		method,
		"/api/v1/ai-images/route-param-placeholder",
		nil,
		"",
	)
	c.Params = gin.Params{{Key: "image_id", Value: imageID}}

	return c, recorder
}

// countingAIImageTestReader 记录底层正文被读取的次数。
//
// 用来证明“在读到正文之前就拒绝了请求”：Content-Type 与 boundary 的检查
// 必须发生在包装请求体之前，否则缺 boundary 的请求会先被读进内存。
type countingAIImageTestReader struct {
	reader io.Reader

	reads int
}

func (r *countingAIImageTestReader) Read(p []byte) (int, error) {
	r.reads++

	return r.reader.Read(p)
}

// newAIImageTestRawContext 用给定 reader 构造上下文并返回读取计数器。
func newAIImageTestRawContext(
	t *testing.T,
	method string,
	target string,
	body io.Reader,
	contentType string,
) (*gin.Context, *httptest.ResponseRecorder, *countingAIImageTestReader) {
	t.Helper()

	gin.SetMode(gin.TestMode)

	if body == nil {
		body = http.NoBody
	}

	counting := &countingAIImageTestReader{reader: body}

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(method, target, counting)
	if contentType != "" {
		c.Request.Header.Set("Content-Type", contentType)
	}

	return c, recorder, counting
}

// newAIImageTestUploadContext 构造一次完整的上传请求。
func newAIImageTestUploadContext(
	t *testing.T,
	parts []aiImageTestPart,
) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()

	contentType, body := newAIImageTestForm(t, parts)

	return newAIImageTestContext(
		t,
		http.MethodPost,
		"/api/v1/ai-images",
		body,
		contentType,
	)
}

// withAIImageTestUser 写入严格认证中间件会写入的用户编号。
func withAIImageTestUser(c *gin.Context, userID string) {
	c.Set(middleware.ContextUserID, userID)
}

// newAIImageTestHandler 构造处理器并捕获日志。
func newAIImageTestHandler(
	t *testing.T,
	imageService AIImageService,
	maxFileBytes int64,
) (*AIImageHandler, *observer.ObservedLogs) {
	t.Helper()

	core, logs := observer.New(zapcore.DebugLevel)
	imageHandler, err := NewAIImageHandler(
		imageService,
		AIImageHandlerSettings{MaxFileBytes: maxFileBytes},
		zap.New(core),
	)
	if err != nil {
		t.Fatalf("构造图片处理器失败: %v", err)
	}

	return imageHandler, logs
}

// decodeAIImageTestError 解析错误响应体。
func decodeAIImageTestError(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) errorResponseBody {
	t.Helper()

	var body errorResponseBody
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析错误响应失败: %v", err)
	}

	return body
}

// errorResponseBody 是错误响应的断言视图。
type errorResponseBody struct {
	Code string `json:"code"`

	Message string `json:"message"`
}

// aiImageTestErrorMessages 冻结错误码到响应文案的对照表。
//
// 文案是接口契约的一部分（前端可能直接展示），只断言"message 非空"挡不住
// 文案被改坏，所以这里逐条钉死准确值。这张表同时充当白名单：断言到未登记的
// 错误码会直接失败，新增错误码必须连文案一起登记，避免悄悄绕过文案断言。
var aiImageTestErrorMessages = map[string]string{
	"missing_context":                 "用户上下文不存在",
	"invalid_request":                 "图片上传请求格式无效",
	"invalid_ai_image_request_id":     "图片上传请求编号格式无效",
	"invalid_ai_image_id":             "图片编号格式无效",
	"ai_image_request_too_large":      "图片上传请求超过大小限制",
	"invalid_ai_image":                "图片文件无效",
	"image_upload_request_conflict":   "同一上传请求编号已用于其他图片",
	"ai_image_not_found":              "图片不存在",
	"image_in_use":                    "图片已被消息引用，不能删除",
	"ai_image_unavailable":            "图片已过期或当前不可用",
	"ai_image_input_unavailable":      "图片上传暂时不可用，请稍后重试",
	"image_upload_result_uncertain":   "图片上传结果暂时无法确认，请使用相同请求编号重试",
	"object_storage_unavailable":      "图片存储服务暂时不可用，请稍后重试",
	"ai_image_repository_unavailable": "图片数据服务暂时不可用，请稍后重试",
	"ai_image_upload_unavailable":     "图片上传暂时不可用，请稍后重试",
	"internal_error":                  "服务器内部错误",
}

// requireAIImageTestError 断言状态码、错误码与固定文案，并返回错误响应体。
func requireAIImageTestError(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	status int,
	code string,
) errorResponseBody {
	t.Helper()

	if recorder.Code != status {
		t.Fatalf(
			"状态码 = %d，期望 %d，响应=%s",
			recorder.Code,
			status,
			recorder.Body.String(),
		)
	}

	body := decodeAIImageTestError(t, recorder)
	if body.Code != code {
		t.Fatalf("错误码 = %q，期望 %q", body.Code, code)
	}

	expectedMessage, known := aiImageTestErrorMessages[code]
	if !known {
		t.Fatalf("错误码 %q 没有登记固定文案", code)
	}

	if body.Message != expectedMessage {
		t.Fatalf(
			"错误文案 = %q，期望 %q",
			body.Message,
			expectedMessage,
		)
	}

	return body
}

// decodeAIImageTestJSON 把成功响应解析成通用映射。
func decodeAIImageTestJSON(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) map[string]any {
	t.Helper()

	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析成功响应失败: %v", err)
	}

	return body
}

// aiImageTestTime 返回固定的时间夹具。
func aiImageTestTime() time.Time {
	return time.Date(2026, 9, 26, 8, 30, 0, 0, time.UTC)
}

// aiImageTestModel 返回一条内部字段齐全的图片记录。
//
// 夹具刻意填满所有内部字段：安全响应与日志都不允许出现对象键、摘要、
// 删除原因与清理租赁字段，这些值就是泄露断言的探针。
func aiImageTestModel() model.AIImage {
	deleteAfter := aiImageTestTime().Add(5 * time.Minute)
	boundAt := aiImageTestTime().Add(-time.Hour)
	leaseUntil := aiImageTestTime().Add(2 * time.Minute)
	nextCleanup := aiImageTestTime().Add(3 * time.Minute)
	deleteReason := "user_requested"
	objectKey := aiImageTestObjectKey

	return model.AIImage{
		ID:                   aiImageTestImageID,
		UserID:               aiImageTestUserID,
		UploadRequestID:      aiImageTestRecordRequestID,
		ObjectKey:            &objectKey,
		OriginalFilename:     aiImageTestFilename,
		MIMEType:             aiImageTestMIMEType,
		SizeBytes:            int64(aiImageTestSpillBytes),
		Width:                64,
		Height:               32,
		SHA256:               bytes.Repeat([]byte{0xab}, 32),
		Status:               model.AIImageStatusDeletePending,
		LastEffectiveBoundAt: &boundAt,
		ExpiresAt:            aiImageTestTime().Add(24 * time.Hour),
		DeleteAfter:          &deleteAfter,
		DeleteReason:         &deleteReason,
		CleanupAttemptCount:  3,
		CleanupLeaseUntil:    &leaseUntil,
		NextCleanupAt:        &nextCleanup,
		CreatedAt:            aiImageTestTime().Add(-2 * time.Hour),
		UpdatedAt:            aiImageTestTime().Add(-time.Minute),
		Version:              4,
	}
}

// requireAIImageTestNoSensitiveData 断言响应体与日志都不含内部敏感数据。
//
// 两类探针分开检查：字段名探针不区分大小写（直接序列化数据库模型会输出
// SHA256、ObjectKey 这种大写字段名），取值探针本身就带内部信息，是更强的
// 证据。日志里 user_id 是允许出现的固定字段，因此日志只查取值与其余字段名。
func requireAIImageTestNoSensitiveData(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
	logs *observer.ObservedLogs,
) {
	t.Helper()

	forbiddenKeys := []string{
		"object_key",
		"sha256",
		"delete_reason",
		"cleanup_attempt_count",
		"cleanup_lease_until",
		"next_cleanup_at",
		"last_effective_bound_at",
		"cleanup_deferred",
	}

	forbiddenValues := []string{
		aiImageTestObjectKey,
		"abababababababab",
		"user_requested",
		aiImageTestSensitiveText,
	}

	body := recorder.Body.String()
	lowerBody := strings.ToLower(body)

	// 响应里 user_id 也不允许出现：所有权不能靠响应字段推断。
	responseKeys := append([]string{"user_id"}, forbiddenKeys...)

	for _, key := range responseKeys {
		if strings.Contains(lowerBody, key) {
			t.Fatalf("响应体泄露了内部字段: %q，响应=%s", key, body)
		}
	}

	for _, value := range forbiddenValues {
		if strings.Contains(body, value) {
			t.Fatalf("响应体泄露了内部数据: %q，响应=%s", value, body)
		}
	}

	for _, entry := range logs.All() {
		lowerMessage := strings.ToLower(entry.Message)
		context := entry.ContextMap()

		for _, key := range forbiddenKeys {
			if strings.Contains(lowerMessage, key) {
				t.Fatalf("日志消息泄露了内部字段: %q", entry.Message)
			}
		}

		for fieldName, fieldValue := range context {
			lowerFieldName := strings.ToLower(fieldName)

			for _, key := range forbiddenKeys {
				if strings.Contains(lowerFieldName, key) {
					t.Fatalf(
						"日志字段名泄露了内部信息: %q -> %s",
						entry.Message,
						fieldName,
					)
				}
			}

			text, ok := fieldValue.(string)
			if !ok {
				continue
			}

			for _, value := range forbiddenValues {
				if strings.Contains(text, value) {
					t.Fatalf(
						"日志字段泄露了内部数据: %q -> %s",
						entry.Message,
						fieldName,
					)
				}
			}
		}
	}
}

// requireAIImageTestUploadOpenFails 断言业务服务拿到的打开回调已经失效。
//
// 大于内存阈值的文件部分会落到临时文件，处理器返回后还能打开就说明
// MultipartForm.RemoveAll() 没有执行。
func requireAIImageTestUploadOpenFails(
	t *testing.T,
	input service.UploadAIImageInput,
) {
	t.Helper()

	if input.File.Open == nil {
		t.Fatal("业务服务没有收到打开回调，本用例不构成清理证明")
	}

	reader, err := input.File.Open()
	if err == nil {
		_ = reader.Close()
		t.Fatal("处理器返回后文件部分仍能打开：多部分临时文件没有被清理")
	}
}

// requireAIImageTestFormPartsRemoved 断言表单里的落盘文件部分都无法再打开。
//
// 只对确实落盘的文件部分断言：小于内存阈值的部分本来就在内存里，打开成功
// 不能说明清理失败，用它做证明会变成空证明。
func requireAIImageTestFormPartsRemoved(
	t *testing.T,
	c *gin.Context,
) {
	t.Helper()

	if c.Request.MultipartForm == nil {
		t.Fatal("多部分表单没有解析成功，本用例不构成清理证明")
	}

	checked := 0

	for fieldName, entries := range c.Request.MultipartForm.File {
		for _, entry := range entries {
			if entry.Size <= aiImageMultipartMemoryBytes {
				t.Fatalf(
					"字段 %s 的文件部分只有 %d 字节，没有落临时文件，断言无证明力",
					fieldName,
					entry.Size,
				)
			}

			checked++

			reader, err := entry.Open()
			if err == nil {
				_ = reader.Close()
				t.Fatalf(
					"字段 %s 的文件部分在处理器返回后仍能打开：临时文件没有被清理",
					fieldName,
				)
			}
		}
	}

	if checked == 0 {
		t.Fatal("没有检查到任何落盘的文件部分，本用例不构成清理证明")
	}
}

// requireAIImageTestTempDirEmpty 断言本轮使用的临时目录没有残留。
//
// 这是辅助证据：主证据是打开回调已经失效；这里额外确认落盘位置确实在
// 本用例独占的目录里，且处理器返回后目录为空。
func requireAIImageTestTempDirEmpty(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取临时目录失败: %v", err)
	}

	if len(entries) == 0 {
		return
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	t.Fatalf("临时目录仍有本轮残留文件: %v", names)
}

// useAIImageTestTempDir 把本进程的临时目录指到用例独占目录。
//
// 返回的目录在用例开始前一定为空，用来做“本轮没有残留”的前后对比。
func useAIImageTestTempDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	t.Setenv("TMP", dir)
	t.Setenv("TMPDIR", dir)
	t.Setenv("TEMP", dir)

	return dir
}

// ---------------------------------------------------------------------------
// 14.1 处理器构造与上下文
// ---------------------------------------------------------------------------

// TestAIImageHandler_FrozenMultipartConstants 冻结卡片写死的两个多部分常量。
//
// 请求体上限用例是从 aiImageMultipartOverheadBytes 推算期望值的，常量本身被
// 悄悄改大改小时那条用例会跟着一起走，抓不到偏差；这两个值是执行卡片冻结的
// 契约（余量 1 MiB、内存阈值 1 MiB），所以这里直接对着字面量钉死。
func TestAIImageHandler_FrozenMultipartConstants(t *testing.T) {
	if aiImageMultipartOverheadBytes != 1<<20 {
		t.Fatalf(
			"请求体余量必须是卡片冻结的 1 MiB：实际 %d",
			aiImageMultipartOverheadBytes,
		)
	}

	if aiImageMultipartMemoryBytes != 1<<20 {
		t.Fatalf(
			"多部分内存阈值必须是卡片冻结的 1 MiB：实际 %d",
			aiImageMultipartMemoryBytes,
		)
	}
}

func TestNewAIImageHandler_AcceptsValidSettings(t *testing.T) {
	core, _ := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	cases := []struct {
		name         string
		maxFileBytes int64
	}{
		{name: "最小正整数", maxFileBytes: 1},
		{name: "默认上限", maxFileBytes: 10 * 1024 * 1024},
		{
			name:         "溢出边界内最大值",
			maxFileBytes: 1<<63 - 1 - aiImageMultipartOverheadBytes,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageHandler, err := NewAIImageHandler(
				&fakeAIImageService{},
				AIImageHandlerSettings{
					MaxFileBytes: testCase.maxFileBytes,
				},
				logger,
			)
			if err != nil {
				t.Fatalf("合法设置构造失败: %v", err)
			}

			expected := testCase.maxFileBytes +
				aiImageMultipartOverheadBytes

			if imageHandler.maxRequestBodyBytes != expected {
				t.Fatalf(
					"请求体上限 = %d，期望 %d",
					imageHandler.maxRequestBodyBytes,
					expected,
				)
			}

			if aiImageMultipartOverheadBytes != 1<<20 {
				t.Fatalf(
					"请求体余量常量 = %d，期望 1 MiB",
					aiImageMultipartOverheadBytes,
				)
			}

			if aiImageMultipartMemoryBytes != 1<<20 {
				t.Fatalf(
					"多部分内存阈值常量 = %d，期望 1 MiB",
					aiImageMultipartMemoryBytes,
				)
			}
		})
	}
}

func TestNewAIImageHandler_FailsClosed(t *testing.T) {
	core, _ := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	cases := []struct {
		name        string
		service     AIImageService
		logger      *zap.Logger
		maxFileSize int64
	}{
		{
			name:        "业务服务为空",
			service:     nil,
			logger:      logger,
			maxFileSize: 1024,
		},
		{
			name:        "日志器为空",
			service:     &fakeAIImageService{},
			logger:      nil,
			maxFileSize: 1024,
		},
		{
			name:        "上限为零",
			service:     &fakeAIImageService{},
			logger:      logger,
			maxFileSize: 0,
		},
		{
			name:        "上限为负",
			service:     &fakeAIImageService{},
			logger:      logger,
			maxFileSize: -1,
		},
		{
			name:        "上限为 int64 最大值",
			service:     &fakeAIImageService{},
			logger:      logger,
			maxFileSize: 1<<63 - 1,
		},
		{
			name:    "上限刚好越过溢出边界",
			service: &fakeAIImageService{},
			logger:  logger,

			maxFileSize: 1<<63 - 1 - aiImageMultipartOverheadBytes + 1,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageHandler, err := NewAIImageHandler(
				testCase.service,
				AIImageHandlerSettings{
					MaxFileBytes: testCase.maxFileSize,
				},
				testCase.logger,
			)
			if err == nil {
				t.Fatal("非法设置构造成功了")
			}

			if !errors.Is(err, ErrInvalidAIImageHandlerConfig) {
				t.Fatalf("构造错误 = %v，期望哨兵", err)
			}

			if imageHandler != nil {
				t.Fatal("构造失败却返回了处理器")
			}
		})
	}
}

func TestAIImageHandler_MissingUserContext(t *testing.T) {
	cases := []struct {
		name    string
		request func(t *testing.T) (*gin.Context, *httptest.ResponseRecorder)
		invoke  func(*AIImageHandler, *gin.Context)
		calls   func(*fakeAIImageService) int
	}{
		{
			name: "上传",
			request: func(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
				return newAIImageTestUploadContext(
					t,
					aiImageTestUploadParts(
						aiImageTestRequestID,
						[]byte("content"),
					),
				)
			},
			invoke: func(h *AIImageHandler, c *gin.Context) { h.Upload(c) },
			calls:  func(f *fakeAIImageService) int { return f.uploadCalls },
		},
		{
			name: "预览",
			request: func(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
				return newAIImageTestRouteContext(
					t,
					http.MethodGet,
					aiImageTestImageID,
				)
			},
			invoke: func(h *AIImageHandler, c *gin.Context) { h.Preview(c) },
			calls:  func(f *fakeAIImageService) int { return f.previewCalls },
		},
		{
			name: "删除",
			request: func(t *testing.T) (*gin.Context, *httptest.ResponseRecorder) {
				return newAIImageTestRouteContext(
					t,
					http.MethodDelete,
					aiImageTestImageID,
				)
			},
			invoke: func(h *AIImageHandler, c *gin.Context) { h.Delete(c) },
			calls:  func(f *fakeAIImageService) int { return f.deleteCalls },
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{}
			imageHandler, logs := newAIImageTestHandler(
				t,
				imageService,
				1024,
			)

			c, recorder := testCase.request(t)
			testCase.invoke(imageHandler, c)

			requireAIImageTestError(
				t,
				recorder,
				http.StatusInternalServerError,
				"missing_context",
			)

			if calls := testCase.calls(imageService); calls != 0 {
				t.Fatalf("缺少上下文时业务服务被调用了 %d 次", calls)
			}

			if logs.Len() != 1 {
				t.Fatalf("缺少上下文应只记录一条日志，实际 %d 条", logs.Len())
			}

			if entry := logs.All()[0]; entry.Message !=
				"user ID missing from request context" {
				t.Fatalf("日志事件名 = %q", entry.Message)
			}
		})
	}
}

func TestAIImageHandler_UserIDComesFromContextOnly(t *testing.T) {
	const contextUserID = "context-only-user"

	t.Run("上下文的用户编号原样传给业务服务", func(t *testing.T) {
		imageService := &fakeAIImageService{
			uploadResult: &service.UploadAIImageResult{
				Image: aiImageTestModel(),
			},
		}
		imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

		c, _ := newAIImageTestUploadContext(
			t,
			aiImageTestUploadParts(aiImageTestRequestID, []byte("content")),
		)
		withAIImageTestUser(c, contextUserID)

		imageHandler.Upload(c)

		if imageService.uploadInput.UserID != contextUserID {
			t.Fatalf(
				"业务服务收到的用户编号 = %q，期望 %q",
				imageService.uploadInput.UserID,
				contextUserID,
			)
		}
	})

	t.Run("多部分表单里的 user_id 被当成未知字段", func(t *testing.T) {
		imageService := &fakeAIImageService{}
		imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

		parts := append(
			aiImageTestUploadParts(
				aiImageTestRequestID,
				[]byte("content"),
			),
			aiImageTestPart{
				fieldName: "user_id",
				content:   []byte(contextUserID),
			},
		)

		c, recorder := newAIImageTestUploadContext(t, parts)
		withAIImageTestUser(c, contextUserID)

		imageHandler.Upload(c)

		requireAIImageTestError(
			t,
			recorder,
			http.StatusBadRequest,
			"invalid_request",
		)

		if imageService.uploadCalls != 0 {
			t.Fatalf("未知字段请求触发了 %d 次业务调用", imageService.uploadCalls)
		}
	})
}

// ---------------------------------------------------------------------------
// 14.2 multipart 解析
// ---------------------------------------------------------------------------

func TestAIImageHandler_Upload_PassesFormFieldsToService(t *testing.T) {
	const content = "png-bytes-from-client"

	imageService := &fakeAIImageService{
		uploadResult: &service.UploadAIImageResult{
			Image: aiImageTestModel(),
		},
	}
	imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

	// 大写十六进制是合法 uuid 文本，但必须被规范化为小写后再交给业务服务。
	c, recorder := newAIImageTestUploadContext(
		t,
		aiImageTestUploadParts(
			strings.ToUpper(aiImageTestRequestID),
			[]byte(content),
		),
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Upload(c)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"状态码 = %d，期望 201，响应=%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if imageService.uploadCalls != 1 {
		t.Fatalf("业务服务调用次数 = %d", imageService.uploadCalls)
	}

	input := imageService.uploadInput
	if input.UserID != aiImageTestUserID {
		t.Fatalf("用户编号 = %q", input.UserID)
	}

	if input.UploadRequestID != aiImageTestRequestID {
		t.Fatalf(
			"上传请求编号 = %q，期望规范化小写 %q",
			input.UploadRequestID,
			aiImageTestRequestID,
		)
	}

	if input.File.OriginalFilename != aiImageTestFilename {
		t.Fatalf("原始文件名 = %q", input.File.OriginalFilename)
	}

	if input.File.DeclaredMIMEType != aiImageTestMIMEType {
		t.Fatalf("声明内容类型 = %q", input.File.DeclaredMIMEType)
	}

	if input.File.DeclaredSize != int64(len(content)) {
		t.Fatalf("声明大小 = %d", input.File.DeclaredSize)
	}

	if input.File.Open == nil {
		t.Fatal("没有收到打开回调")
	}

	reader, err := input.File.Open()
	if err != nil {
		t.Fatalf("打开文件内容失败: %v", err)
	}

	read, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("读取文件内容失败: %v", err)
	}

	if err := reader.Close(); err != nil {
		t.Fatalf("关闭文件内容失败: %v", err)
	}

	if string(read) != content {
		t.Fatalf("文件内容 = %q，期望 %q", read, content)
	}
}

func TestAIImageHandler_Upload_RejectsInvalidMultipartForm(t *testing.T) {
	validContentType, validBody := newAIImageTestForm(
		t,
		aiImageTestUploadParts(aiImageTestRequestID, []byte("content")),
	)

	cases := []struct {
		name        string
		contentType string
		body        []byte

		// 内容类型检查必须发生在读取正文之前：这几条用例的正文
		// 一次都不允许被读走，否则就说明拒绝是解析阶段才发生的。
		expectBodyUnread bool
	}{
		{
			name:             "非多部分内容类型",
			contentType:      "application/json",
			body:             []byte("{}"),
			expectBodyUnread: true,
		},
		{
			name:             "缺少 boundary",
			contentType:      "multipart/form-data",
			body:             validBody,
			expectBodyUnread: true,
		},
		{
			name:             "boundary 只有空白",
			contentType:      "multipart/form-data; boundary=   ",
			body:             validBody,
			expectBodyUnread: true,
		},
		{
			name:             "内容类型缺少参数分隔符",
			contentType:      "multipart/form-data boundary=abc",
			body:             validBody,
			expectBodyUnread: true,
		},
		{
			// 引号里的空格会被 mime 原样保留，boundary 因此"非空"：
			// 少了显式判定，这条请求会一路走到解析阶段才失败，
			// 正文也就被读走了。
			name:             "boundary 只是引号里的空格",
			contentType:      `multipart/form-data; boundary="   "`,
			body:             validBody,
			expectBodyUnread: true,
		},
		{
			// 表单编码的正文会被标准库的解析路径直接读掉：这条用例
			// 证明拒绝发生在标准库读取正文之前，而不是之后。
			name:             "表单编码内容类型",
			contentType:      "application/x-www-form-urlencoded",
			body:             []byte("request_id=00000000-0000-4000-8000-000000000000"),
			expectBodyUnread: true,
		},
		{
			name:        "空正文",
			contentType: validContentType,
			body:        nil,
		},
		{
			name:        "损坏正文",
			contentType: validContentType,
			body:        []byte("--not-the-boundary\r\nbroken"),
		},
		{
			name:        "截断正文",
			contentType: validContentType,
			body:        validBody[:len(validBody)/2],
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{}
			imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

			c, recorder, bodyReader := newAIImageTestRawContext(
				t,
				http.MethodPost,
				"/api/v1/ai-images",
				bytes.NewReader(testCase.body),
				testCase.contentType,
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Upload(c)

			requireAIImageTestError(
				t,
				recorder,
				http.StatusBadRequest,
				"invalid_request",
			)

			if imageService.uploadCalls != 0 {
				t.Fatalf(
					"非法请求触发了 %d 次业务调用",
					imageService.uploadCalls,
				)
			}

			if testCase.expectBodyUnread && bodyReader.reads != 0 {
				t.Fatalf(
					"内容类型不合法时正文被读取了 %d 次，说明检查发生在解析之后",
					bodyReader.reads,
				)
			}
		})
	}
}

func TestAIImageHandler_Upload_RejectsInvalidRequestID(t *testing.T) {
	cases := []struct {
		name         string
		parts        []aiImageTestPart
		expectedCode string
	}{
		{
			name: "缺少请求编号",
			parts: []aiImageTestPart{
				{
					fieldName:   "file",
					isFile:      true,
					fileName:    aiImageTestFilename,
					contentType: aiImageTestMIMEType,
					content:     []byte("content"),
				},
			},
			expectedCode: "invalid_request",
		},
		{
			name:         "请求编号为空",
			parts:        aiImageTestUploadParts("", []byte("content")),
			expectedCode: "invalid_ai_image_request_id",
		},
		{
			name: "请求编号长度不足",
			parts: aiImageTestUploadParts(
				aiImageTestRequestID[:35],
				[]byte("content"),
			),
			expectedCode: "invalid_ai_image_request_id",
		},
		{
			name: "分隔符位置错误",
			parts: aiImageTestUploadParts(
				"0b3d0f6c9-a1b-4c2d-8e3f-5a6b7c8d9e0f",
				[]byte("content"),
			),
			expectedCode: "invalid_ai_image_request_id",
		},
		{
			name: "主体含非十六进制字符",
			parts: aiImageTestUploadParts(
				"0b3d0f6c-9a1b-4c2d-8e3f-5a6b7c8d9e0g",
				[]byte("content"),
			),
			expectedCode: "invalid_ai_image_request_id",
		},
		{
			name: "前后带空白",
			parts: aiImageTestUploadParts(
				" "+aiImageTestRequestID,
				[]byte("content"),
			),
			expectedCode: "invalid_ai_image_request_id",
		},
		{
			name: "带大括号的 uuid 形式",
			parts: aiImageTestUploadParts(
				"{"+aiImageTestRequestID+"}",
				[]byte("content"),
			),
			expectedCode: "invalid_ai_image_request_id",
		},
		{
			name: "重复的请求编号",
			parts: []aiImageTestPart{
				{
					fieldName: "request_id",
					content:   []byte(aiImageTestRequestID),
				},
				{
					fieldName: "request_id",
					content:   []byte(aiImageTestRecordRequestID),
				},
				{
					fieldName:   "file",
					isFile:      true,
					fileName:    aiImageTestFilename,
					contentType: aiImageTestMIMEType,
					content:     []byte("content"),
				},
			},
			expectedCode: "invalid_request",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{}
			imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

			c, recorder := newAIImageTestUploadContext(t, testCase.parts)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Upload(c)

			requireAIImageTestError(
				t,
				recorder,
				http.StatusBadRequest,
				testCase.expectedCode,
			)

			if imageService.uploadCalls != 0 {
				t.Fatalf(
					"非法编号触发了 %d 次业务调用",
					imageService.uploadCalls,
				)
			}
		})
	}
}

func TestAIImageHandler_Upload_RejectsInvalidFileField(t *testing.T) {
	cases := []struct {
		name         string
		parts        []aiImageTestPart
		expectedCode string
	}{
		{
			name: "缺少文件字段",
			parts: []aiImageTestPart{
				{
					fieldName: "request_id",
					content:   []byte(aiImageTestRequestID),
				},
			},
			expectedCode: "invalid_request",
		},
		{
			name: "文件字段为空文件名",
			parts: []aiImageTestPart{
				{
					fieldName: "request_id",
					content:   []byte(aiImageTestRequestID),
				},
				{
					fieldName: "file",
					isFile:    true,
					fileName:  "",
					content:   []byte("content"),
				},
			},
			expectedCode: "invalid_request",
		},
		{
			name: "重复的文件字段",
			parts: []aiImageTestPart{
				{
					fieldName: "request_id",
					content:   []byte(aiImageTestRequestID),
				},
				{
					fieldName:   "file",
					isFile:      true,
					fileName:    aiImageTestFilename,
					contentType: aiImageTestMIMEType,
					content:     []byte("first"),
				},
				{
					fieldName:   "file",
					isFile:      true,
					fileName:    "second.png",
					contentType: aiImageTestMIMEType,
					content:     []byte("second"),
				},
			},
			expectedCode: "invalid_request",
		},
		{
			name: "把 file 当文本字段",
			parts: []aiImageTestPart{
				{
					fieldName: "request_id",
					content:   []byte(aiImageTestRequestID),
				},
				{fieldName: "file", content: []byte("plain text")},
			},
			expectedCode: "invalid_request",
		},
		{
			name: "把 request_id 当文件字段",
			parts: []aiImageTestPart{
				{
					fieldName:   "request_id",
					isFile:      true,
					fileName:    "request.txt",
					contentType: "text/plain",
					content:     []byte(aiImageTestRequestID),
				},
				{
					fieldName:   "file",
					isFile:      true,
					fileName:    aiImageTestFilename,
					contentType: aiImageTestMIMEType,
					content:     []byte("content"),
				},
			},
			expectedCode: "invalid_request",
		},
		{
			name: "未知文本字段",
			parts: append(
				aiImageTestUploadParts(
					aiImageTestRequestID,
					[]byte("content"),
				),
				aiImageTestPart{
					fieldName: "note",
					content:   []byte("extra"),
				},
			),
			expectedCode: "invalid_request",
		},
		{
			name: "未知文件字段",
			parts: append(
				aiImageTestUploadParts(
					aiImageTestRequestID,
					[]byte("content"),
				),
				aiImageTestPart{
					fieldName:   "attachment",
					isFile:      true,
					fileName:    "extra.png",
					contentType: aiImageTestMIMEType,
					content:     []byte("extra"),
				},
			),
			expectedCode: "invalid_request",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{}
			imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

			c, recorder := newAIImageTestUploadContext(t, testCase.parts)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Upload(c)

			requireAIImageTestError(
				t,
				recorder,
				http.StatusBadRequest,
				testCase.expectedCode,
			)

			if imageService.uploadCalls != 0 {
				t.Fatalf(
					"非法文件字段触发了 %d 次业务调用",
					imageService.uploadCalls,
				)
			}
		})
	}
}

// aiImageTestFillerReader 是无限重复同一个字节的流式 reader。
//
// 用来把请求体撑到任意长度而不在测试里分配对应大小的切片。
type aiImageTestFillerReader struct {
	fill byte
}

func (r aiImageTestFillerReader) Read(p []byte) (int, error) {
	for index := range p {
		p[index] = r.fill
	}

	return len(p), nil
}

// newAIImageTestStreamContext 构造一个长度精确可控的流式多部分请求。
//
// 正文由“表头 + 指定字节数的填充内容 + 结尾边界”拼成，填充内容来自无限
// reader，测试只分配表头与结尾这几百字节。
func newAIImageTestStreamContext(
	t *testing.T,
	boundary string,
	fillerBytes int64,
) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()

	header := fmt.Sprintf(
		"--%s\r\n"+
			"Content-Disposition: form-data; name=\"request_id\"\r\n\r\n"+
			"%s\r\n"+
			"--%s\r\n"+
			"Content-Disposition: form-data; name=\"file\"; "+
			"filename=\"%s\"\r\n"+
			"Content-Type: %s\r\n\r\n",
		boundary,
		aiImageTestRequestID,
		boundary,
		aiImageTestFilename,
		aiImageTestMIMEType,
	)

	trailer := fmt.Sprintf("\r\n--%s--\r\n", boundary)

	body := io.MultiReader(
		strings.NewReader(header),
		io.LimitReader(aiImageTestFillerReader{fill: 'a'}, fillerBytes),
		strings.NewReader(trailer),
	)

	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(
		http.MethodPost,
		"/api/v1/ai-images",
		body,
	)
	c.Request.Header.Set(
		"Content-Type",
		"multipart/form-data; boundary="+boundary,
	)
	// 流式正文的长度由夹具算出，写成请求事实，模拟真实客户端已经声明的长度。
	c.Request.ContentLength = int64(len(header)) + fillerBytes +
		int64(len(trailer))

	return c, recorder
}

// aiImageTestStreamOverhead 返回流式正文里除填充内容外的固定字节数。
func aiImageTestStreamOverhead(t *testing.T, boundary string) int64 {
	t.Helper()

	c, _ := newAIImageTestStreamContext(t, boundary, 0)

	return c.Request.ContentLength
}

func TestAIImageHandler_Upload_RequestBodyBoundary(t *testing.T) {
	const boundary = "ai-image-body-boundary"

	limit := aiImageTestSmallMaxFileBytes + aiImageMultipartOverheadBytes
	overhead := aiImageTestStreamOverhead(t, boundary)
	fillerBytes := limit - overhead

	if fillerBytes <= 0 {
		t.Fatalf("固定表头长度 %d 超过请求体上限 %d", overhead, limit)
	}

	cases := []struct {
		name         string
		fillerBytes  int64
		expectedCode int
		expectCall   bool
	}{
		{
			name:         "恰好达到上限",
			fillerBytes:  fillerBytes,
			expectedCode: http.StatusCreated,
			expectCall:   true,
		},
		{
			name:         "超过一字节",
			fillerBytes:  fillerBytes + 1,
			expectedCode: http.StatusRequestEntityTooLarge,
			expectCall:   false,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{
				uploadResult: &service.UploadAIImageResult{
					Image: aiImageTestModel(),
				},
			}
			imageHandler, _ := newAIImageTestHandler(
				t,
				imageService,
				aiImageTestSmallMaxFileBytes,
			)

			c, recorder := newAIImageTestStreamContext(
				t,
				boundary,
				testCase.fillerBytes,
			)

			expectedLength := limit
			if !testCase.expectCall {
				expectedLength = limit + 1
			}

			if c.Request.ContentLength != expectedLength {
				t.Fatalf(
					"正文长度 = %d，期望 %d",
					c.Request.ContentLength,
					expectedLength,
				)
			}

			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Upload(c)

			if recorder.Code != testCase.expectedCode {
				t.Fatalf(
					"状态码 = %d，期望 %d，响应=%s",
					recorder.Code,
					testCase.expectedCode,
					recorder.Body.String(),
				)
			}

			if testCase.expectCall {
				if imageService.uploadCalls != 1 {
					t.Fatalf(
						"业务服务调用次数 = %d，期望 1",
						imageService.uploadCalls,
					)
				}
				return
			}

			if imageService.uploadCalls != 0 {
				t.Fatalf(
					"超限请求触发了 %d 次业务调用",
					imageService.uploadCalls,
				)
			}

			requireAIImageTestError(
				t,
				recorder,
				http.StatusRequestEntityTooLarge,
				"ai_image_request_too_large",
			)
		})
	}
}

func TestAIImageHandler_Upload_RejectsOversizeFieldValue(t *testing.T) {
	// 非文件字段超过“内存阈值加 10 MiB”时标准库返回 ErrMessageTooLarge；
	// 把 MaxFileBytes 放大到 100 MiB，这个分支才在请求体上限之内可达。
	const maxFileBytes int64 = 100 * 1024 * 1024

	imageService := &fakeAIImageService{}
	imageHandler, _ := newAIImageTestHandler(t, imageService, maxFileBytes)

	contentType, body := newAIImageTestForm(
		t,
		[]aiImageTestPart{
			{
				fieldName: "request_id",
				content: bytes.Repeat(
					[]byte("a"),
					int(aiImageMultipartMemoryBytes)+11*1024*1024,
				),
			},
			{
				fieldName:   "file",
				isFile:      true,
				fileName:    aiImageTestFilename,
				contentType: aiImageTestMIMEType,
				content:     []byte("content"),
			},
		},
	)

	c, recorder := newAIImageTestContext(
		t,
		http.MethodPost,
		"/api/v1/ai-images",
		body,
		contentType,
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Upload(c)

	requireAIImageTestError(
		t,
		recorder,
		http.StatusRequestEntityTooLarge,
		"ai_image_request_too_large",
	)

	if imageService.uploadCalls != 0 {
		t.Fatalf("超限字段触发了 %d 次业务调用", imageService.uploadCalls)
	}
}

func TestAIImageHandler_Upload_MapsOversizeFileError(t *testing.T) {
	// 文件超过 MaxFileBytes 但整个表单没超过 HTTP 余量时，由业务错误
	// 稳定映射成 413：错误链里同时有通用非法错误与“图片过大”细分错误，
	// 必须匹配最具体的那一个。
	imageService := &fakeAIImageService{
		uploadErr: fmt.Errorf(
			"upload rejected: %w",
			errors.Join(
				service.ErrInvalidAIImage,
				imageinput.ErrImageTooLarge,
			),
		),
	}
	imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

	c, recorder := newAIImageTestUploadContext(
		t,
		aiImageTestUploadParts(aiImageTestRequestID, []byte("content")),
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Upload(c)

	requireAIImageTestError(
		t,
		recorder,
		http.StatusRequestEntityTooLarge,
		"ai_image_request_too_large",
	)
}

func TestAIImageHandler_Upload_RemovesMultipartTempFiles(t *testing.T) {
	bigContent := bytes.Repeat([]byte("a"), int(aiImageTestSpillBytes))

	cases := []struct {
		name         string
		parts        []aiImageTestPart
		uploadErr    error
		expectedCode string
		expectedHTTP int
	}{
		{
			name: "上传成功",
			parts: aiImageTestUploadParts(
				aiImageTestRequestID,
				bigContent,
			),
			expectedHTTP: http.StatusCreated,
		},
		{
			name: "字段解析成功后发现未知字段",
			parts: append(
				aiImageTestUploadParts(
					aiImageTestRequestID,
					bigContent,
				),
				aiImageTestPart{
					fieldName: "note",
					content:   []byte("extra"),
				},
			),
			expectedHTTP: http.StatusBadRequest,
			expectedCode: "invalid_request",
		},
		{
			name: "无效请求编号",
			parts: aiImageTestUploadParts(
				"not-a-canonical-uuid",
				bigContent,
			),
			expectedHTTP: http.StatusBadRequest,
			expectedCode: "invalid_ai_image_request_id",
		},
		{
			name: "业务层返回 4xx",
			parts: aiImageTestUploadParts(
				aiImageTestRequestID,
				bigContent,
			),
			uploadErr:    service.ErrInvalidAIImage,
			expectedHTTP: http.StatusBadRequest,
			expectedCode: "invalid_ai_image",
		},
		{
			name: "业务层返回 5xx",
			parts: aiImageTestUploadParts(
				aiImageTestRequestID,
				bigContent,
			),
			uploadErr: fmt.Errorf(
				"repository down: %w",
				service.ErrAIImageRepositoryUnavailable,
			),
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_repository_unavailable",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			tempDir := useAIImageTestTempDir(t)

			imageService := &fakeAIImageService{
				uploadResult: &service.UploadAIImageResult{
					Image: aiImageTestModel(),
				},
				uploadErr: testCase.uploadErr,
			}
			imageHandler, _ := newAIImageTestHandler(
				t,
				imageService,
				int64(aiImageTestSpillBytes)*2,
			)

			c, recorder := newAIImageTestUploadContext(
				t,
				testCase.parts,
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Upload(c)

			if recorder.Code != testCase.expectedHTTP {
				t.Fatalf(
					"状态码 = %d，期望 %d，响应=%s",
					recorder.Code,
					testCase.expectedHTTP,
					recorder.Body.String(),
				)
			}

			if testCase.expectedCode != "" {
				body := decodeAIImageTestError(t, recorder)
				if body.Code != testCase.expectedCode {
					t.Fatalf(
						"错误码 = %q，期望 %q",
						body.Code,
						testCase.expectedCode,
					)
				}
			}

			// 主证据：业务服务拿到的打开回调已经失效。
			if imageService.uploadCalls > 0 {
				requireAIImageTestUploadOpenFails(
					t,
					imageService.uploadInput,
				)
			}

			// 同一事实的第二视角：表单里的落盘文件部分都打不开了。
			requireAIImageTestFormPartsRemoved(t, c)

			// 辅助证据：本用例独占的临时目录没有本轮残留。
			requireAIImageTestTempDirEmpty(t, tempDir)
		})
	}
}

// ---------------------------------------------------------------------------
// 14.3 上传状态与响应
// ---------------------------------------------------------------------------

func TestAIImageHandler_Upload_StatusAndPayload(t *testing.T) {
	cases := []struct {
		name             string
		replayed         bool
		expectedStatus   int
		cleanupDeferred  bool
		expectedLogCount int
	}{
		{
			name:           "首次上传",
			expectedStatus: http.StatusCreated,
		},
		{
			name:             "幂等重放",
			replayed:         true,
			expectedStatus:   http.StatusOK,
			expectedLogCount: 0,
		},
		{
			name:             "清理被延后仍然成功",
			cleanupDeferred:  true,
			expectedStatus:   http.StatusCreated,
			expectedLogCount: 1,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{
				uploadResult: &service.UploadAIImageResult{
					Image:           aiImageTestModel(),
					Replayed:        testCase.replayed,
					CleanupDeferred: testCase.cleanupDeferred,
				},
			}
			imageHandler, logs := newAIImageTestHandler(
				t,
				imageService,
				1024,
			)

			c, recorder := newAIImageTestUploadContext(
				t,
				aiImageTestUploadParts(
					aiImageTestRequestID,
					[]byte("content"),
				),
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Upload(c)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码 = %d，期望 %d",
					recorder.Code,
					testCase.expectedStatus,
				)
			}

			body := decodeAIImageTestJSON(t, recorder)

			if len(body) != 2 {
				t.Fatalf("上传响应字段数 = %d，响应=%s", len(body), recorder.Body.String())
			}

			replayed, ok := body["replayed"].(bool)
			if !ok {
				t.Fatalf("响应缺少 replayed 布尔字段: %s", recorder.Body.String())
			}

			if replayed != testCase.replayed {
				t.Fatalf("replayed = %v，期望 %v", replayed, testCase.replayed)
			}

			image, ok := body["image"].(map[string]any)
			if !ok {
				t.Fatalf("响应缺少 image 对象: %s", recorder.Body.String())
			}

			// 上传请求编号必须来自业务结果的数据库记录，不能回显表单原值。
			if got := image["upload_request_id"]; got !=
				aiImageTestRecordRequestID {
				t.Fatalf(
					"upload_request_id = %v，期望数据库记录里的值 %q",
					got,
					aiImageTestRecordRequestID,
				)
			}

			if got := image["status"]; got !=
				model.AIImageStatusDeletePending {
				t.Fatalf("status = %v", got)
			}

			// 清理被延后时只产生固定运维事件，且不携带对象键与底层错误。
			if logs.Len() != testCase.expectedLogCount {
				t.Fatalf(
					"日志条数 = %d，期望 %d：%v",
					logs.Len(),
					testCase.expectedLogCount,
					logs.All(),
				)
			}

			if testCase.cleanupDeferred {
				entry := logs.All()[0]
				if entry.Message != "ai image upload cleanup deferred" {
					t.Fatalf("日志事件名 = %q", entry.Message)
				}

				context := entry.ContextMap()
				if context["user_id"] != aiImageTestUserID {
					t.Fatalf("日志缺少用户编号: %v", context)
				}

				if context["image_id"] != aiImageTestImageID {
					t.Fatalf("日志缺少图片编号: %v", context)
				}

				if strings.Contains(recorder.Body.String(),
					"cleanup_deferred") {
					t.Fatal("清理延后标记不应该返回给客户端")
				}
			}

			requireAIImageTestNoSensitiveData(t, recorder, logs)
		})
	}
}

func TestAIImageHandler_Upload_MapsErrors(t *testing.T) {
	cleanupCause := errors.New("cleanup failed: " + aiImageTestSensitiveText)

	cases := []struct {
		name         string
		serviceErr   error
		expectedHTTP int
		expectedCode string
		expectLog    bool
	}{
		{
			name:         "图片文件无效",
			serviceErr:   service.ErrInvalidAIImage,
			expectedHTTP: http.StatusBadRequest,
			expectedCode: "invalid_ai_image",
		},
		{
			name: "上传请求编号冲突带清理失败",
			serviceErr: errors.Join(
				repository.ErrAIImageUploadRequestConflict,
				fmt.Errorf(
					"%w: %w",
					service.ErrAIImageCleanupFailed,
					cleanupCause,
				),
			),
			expectedHTTP: http.StatusConflict,
			expectedCode: "image_upload_request_conflict",
		},
		{
			name:         "上传请求编号冲突",
			serviceErr:   repository.ErrAIImageUploadRequestConflict,
			expectedHTTP: http.StatusConflict,
			expectedCode: "image_upload_request_conflict",
		},
		{
			name:         "图片不存在",
			serviceErr:   repository.ErrAIImageNotFound,
			expectedHTTP: http.StatusNotFound,
			expectedCode: "ai_image_not_found",
		},
		{
			name:         "图片已被引用",
			serviceErr:   repository.ErrAIImageInUse,
			expectedHTTP: http.StatusConflict,
			expectedCode: "image_in_use",
		},
		{
			name:         "图片不可用",
			serviceErr:   service.ErrAIImageObjectUnavailable,
			expectedHTTP: http.StatusConflict,
			expectedCode: "ai_image_unavailable",
		},
		{
			name:         "输入读取不可用",
			serviceErr:   service.ErrAIImageInputUnavailable,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_input_unavailable",
			expectLog:    true,
		},
		{
			name:         "提交结果不确定",
			serviceErr:   repository.ErrAIImageCreateResultUncertain,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "image_upload_result_uncertain",
			expectLog:    true,
		},
		{
			name:         "对象存储不可用",
			serviceErr:   service.ErrAIImageStorageUnavailable,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "object_storage_unavailable",
			expectLog:    true,
		},
		{
			name:         "对象存储结果不一致",
			serviceErr:   service.ErrAIImageStorageInconsistent,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "object_storage_unavailable",
			expectLog:    true,
		},
		{
			name: "仓储不可用带清理失败",
			serviceErr: errors.Join(
				service.ErrAIImageRepositoryUnavailable,
				fmt.Errorf(
					"%w: %w",
					service.ErrAIImageCleanupFailed,
					cleanupCause,
				),
			),
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_repository_unavailable",
			expectLog:    true,
		},
		{
			name:         "仓储不可用",
			serviceErr:   service.ErrAIImageRepositoryUnavailable,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_repository_unavailable",
			expectLog:    true,
		},
		{
			name:         "随机源不可用",
			serviceErr:   service.ErrAIImageRandomUnavailable,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_upload_unavailable",
			expectLog:    true,
		},
		{
			name:         "对象键冲突",
			serviceErr:   repository.ErrAIImageObjectKeyConflict,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_upload_unavailable",
			expectLog:    true,
		},
		{
			name: "只有清理失败",
			serviceErr: fmt.Errorf(
				"%w: %w",
				service.ErrAIImageCleanupFailed,
				cleanupCause,
			),
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_upload_unavailable",
			expectLog:    true,
		},
		{
			name: "未识别错误",
			serviceErr: fmt.Errorf(
				"unexpected: %s",
				aiImageTestSensitiveText,
			),
			expectedHTTP: http.StatusInternalServerError,
			expectedCode: "internal_error",
			expectLog:    true,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{
				uploadErr: testCase.serviceErr,
			}
			imageHandler, logs := newAIImageTestHandler(
				t,
				imageService,
				1024,
			)

			c, recorder := newAIImageTestUploadContext(
				t,
				aiImageTestUploadParts(
					aiImageTestRequestID,
					[]byte("content"),
				),
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Upload(c)

			requireAIImageTestError(
				t,
				recorder,
				testCase.expectedHTTP,
				testCase.expectedCode,
			)

			// 4xx 预期业务错误不记 Error 日志；5xx 只记固定字段。
			if testCase.expectLog {
				if logs.Len() != 1 {
					t.Fatalf("5xx 日志条数 = %d，期望 1", logs.Len())
				}

				entry := logs.All()[0]
				if entry.Level != zapcore.ErrorLevel {
					t.Fatalf("5xx 日志级别 = %v", entry.Level)
				}

				context := entry.ContextMap()
				if context["error_code"] != testCase.expectedCode {
					t.Fatalf("日志错误码 = %v", context["error_code"])
				}

				if context["user_id"] != aiImageTestUserID {
					t.Fatalf("日志缺少用户编号: %v", context)
				}

				if context["request_id"] != aiImageTestRequestID {
					t.Fatalf("日志缺少请求编号: %v", context)
				}
			} else if logs.Len() != 0 {
				t.Fatalf("4xx 不应该记 Error 日志: %v", logs.All())
			}

			// 响应与日志都不得出现底层错误文本、对象键与摘要。
			requireAIImageTestNoSensitiveData(t, recorder, logs)
		})
	}
}

func TestAIImageHandler_Upload_RejectsNilResult(t *testing.T) {
	imageService := &fakeAIImageService{}
	imageHandler, logs := newAIImageTestHandler(t, imageService, 1024)

	c, recorder := newAIImageTestUploadContext(
		t,
		aiImageTestUploadParts(aiImageTestRequestID, []byte("content")),
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Upload(c)

	requireAIImageTestError(
		t,
		recorder,
		http.StatusInternalServerError,
		"internal_error",
	)

	if recorder.Body.Len() == 0 {
		t.Fatal("空成功响应")
	}

	if logs.Len() != 1 {
		t.Fatalf("(nil, nil) 结果应记录一条日志，实际 %d 条", logs.Len())
	}

	entry := logs.All()[0]
	if entry.Message != "ai image request failed" {
		t.Fatalf("日志事件名 = %q", entry.Message)
	}

	context := entry.ContextMap()
	if context["error_code"] != "internal_error" {
		t.Fatalf("日志错误码 = %v", context["error_code"])
	}

	if context["request_id"] != aiImageTestRequestID {
		t.Fatalf("日志缺少请求编号: %v", context)
	}
}

// ---------------------------------------------------------------------------
// 14.4 预览
// ---------------------------------------------------------------------------

func TestAIImageHandler_Preview_Success(t *testing.T) {
	const presignURL = "https://storage.example.invalid/presigned"

	imageService := &fakeAIImageService{
		previewResult: &service.AIImagePreviewResult{
			URL: presignURL,
			// 非整数秒：秒数必须向下取整到完整秒，不能有小数进位。
			ExpiresIn: 90*time.Second + 500*time.Millisecond,
		},
	}
	imageHandler, logs := newAIImageTestHandler(t, imageService, 1024)

	c, recorder := newAIImageTestRouteContext(
		t,
		http.MethodGet,
		strings.ToUpper(aiImageTestImageID),
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Preview(c)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"状态码 = %d，期望 200，响应=%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if location := recorder.Header().Get("Location"); location != "" {
		t.Fatalf("预览不应该重定向，Location=%q", location)
	}

	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	if got := recorder.Header().Get("Pragma"); got != "no-cache" {
		t.Fatalf("Pragma = %q", got)
	}

	body := decodeAIImageTestJSON(t, recorder)
	if len(body) != 2 {
		t.Fatalf("预览响应字段数 = %d，响应=%s", len(body), recorder.Body.String())
	}

	if body["url"] != presignURL {
		t.Fatalf("url = %v", body["url"])
	}

	if body["expires_in_seconds"] != float64(90) {
		t.Fatalf(
			"expires_in_seconds = %v，期望 90",
			body["expires_in_seconds"],
		)
	}

	if imageService.previewCalls != 1 {
		t.Fatalf("业务服务调用次数 = %d", imageService.previewCalls)
	}

	if imageService.previewUserID != aiImageTestUserID {
		t.Fatalf("用户编号 = %q", imageService.previewUserID)
	}

	if imageService.previewImageID != aiImageTestImageID {
		t.Fatalf("图片编号 = %q", imageService.previewImageID)
	}

	// 成功路径不记 Error 日志；签名地址绝不进日志。
	if logs.Len() != 0 {
		t.Fatalf("成功预览不应该记日志: %v", logs.All())
	}
}

func TestAIImageHandler_Preview_RejectsInvalidImageID(t *testing.T) {
	cases := []struct {
		name    string
		imageID string
	}{
		{name: "空编号", imageID: ""},
		{name: "长度不足", imageID: aiImageTestImageID[:35]},
		{name: "分隔符位置错误", imageID: "7c9e667974-25-40de-944b-e07fc1f90ae7"},
		{name: "非十六进制字符", imageID: "7c9e6679-7425-40de-944b-e07fc1f90aez"},
		{name: "前后带空白", imageID: " " + aiImageTestImageID},
		{name: "带 urn 前缀", imageID: "urn:uuid:" + aiImageTestImageID},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{}
			imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

			c, recorder := newAIImageTestRouteContext(
				t,
				http.MethodGet,
				testCase.imageID,
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Preview(c)

			requireAIImageTestError(
				t,
				recorder,
				http.StatusBadRequest,
				"invalid_ai_image_id",
			)

			if imageService.previewCalls != 0 {
				t.Fatalf(
					"非法编号触发了 %d 次业务调用",
					imageService.previewCalls,
				)
			}
		})
	}
}

func TestAIImageHandler_Preview_MapsErrors(t *testing.T) {
	cases := []struct {
		name         string
		serviceErr   error
		expectedHTTP int
		expectedCode string
	}{
		{
			name:         "图片不存在",
			serviceErr:   repository.ErrAIImageNotFound,
			expectedHTTP: http.StatusNotFound,
			expectedCode: "ai_image_not_found",
		},
		{
			name: "跨用户查询同样是不存在",
			serviceErr: fmt.Errorf(
				"%w",
				repository.ErrAIImageNotFound,
			),
			expectedHTTP: http.StatusNotFound,
			expectedCode: "ai_image_not_found",
		},
		{
			name:         "编号非法回落到业务错误",
			serviceErr:   service.ErrInvalidAIImage,
			expectedHTTP: http.StatusBadRequest,
			expectedCode: "invalid_ai_image_id",
		},
		{
			name:         "仓储输入非法",
			serviceErr:   repository.ErrInvalidAIImageInput,
			expectedHTTP: http.StatusBadRequest,
			expectedCode: "invalid_ai_image_id",
		},
		{
			// 复合错误：两个哨兵同时命中时必须按最具体的超大错误返回，
			// 与上传路径同一条冻结规则；否则同一个错误在上传是 413、
			// 在预览是 400。
			name: "复合错误按最具体优先",
			serviceErr: errors.Join(
				imageinput.ErrImageTooLarge,
				service.ErrInvalidAIImage,
			),
			expectedHTTP: http.StatusRequestEntityTooLarge,
			expectedCode: "ai_image_request_too_large",
		},
		{
			name:         "图片已过期或删除中",
			serviceErr:   service.ErrAIImageObjectUnavailable,
			expectedHTTP: http.StatusConflict,
			expectedCode: "ai_image_unavailable",
		},
		{
			name: "对象存储不可用",
			serviceErr: fmt.Errorf(
				"%w: %s",
				service.ErrAIImageStorageUnavailable,
				aiImageTestSensitiveText,
			),
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "object_storage_unavailable",
		},
		{
			name:         "仓储不可用",
			serviceErr:   service.ErrAIImageRepositoryUnavailable,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_repository_unavailable",
		},
		{
			name: "未识别错误",
			serviceErr: fmt.Errorf(
				"unexpected: %s",
				aiImageTestSensitiveText,
			),
			expectedHTTP: http.StatusInternalServerError,
			expectedCode: "internal_error",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{
				previewErr: testCase.serviceErr,
			}
			imageHandler, logs := newAIImageTestHandler(
				t,
				imageService,
				1024,
			)

			c, recorder := newAIImageTestRouteContext(
				t,
				http.MethodGet,
				aiImageTestImageID,
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Preview(c)

			requireAIImageTestError(
				t,
				recorder,
				testCase.expectedHTTP,
				testCase.expectedCode,
			)

			if testCase.expectedHTTP >= 500 {
				if logs.Len() != 1 {
					t.Fatalf("5xx 日志条数 = %d", logs.Len())
				}

				context := logs.All()[0].ContextMap()
				if context["image_id"] != aiImageTestImageID {
					t.Fatalf("日志缺少图片编号: %v", context)
				}
			} else if logs.Len() != 0 {
				t.Fatalf("4xx 不应该记 Error 日志: %v", logs.All())
			}

			requireAIImageTestNoSensitiveData(t, recorder, logs)
		})
	}
}

func TestAIImageHandler_Preview_RejectsNilResult(t *testing.T) {
	imageService := &fakeAIImageService{}
	imageHandler, logs := newAIImageTestHandler(t, imageService, 1024)

	c, recorder := newAIImageTestRouteContext(
		t,
		http.MethodGet,
		aiImageTestImageID,
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Preview(c)

	requireAIImageTestError(
		t,
		recorder,
		http.StatusInternalServerError,
		"internal_error",
	)

	if logs.Len() != 1 {
		t.Fatalf("(nil, nil) 结果应记录一条日志，实际 %d 条", logs.Len())
	}

	context := logs.All()[0].ContextMap()
	if context["image_id"] != aiImageTestImageID {
		t.Fatalf("日志缺少图片编号: %v", context)
	}
}

// ---------------------------------------------------------------------------
// 14.5 删除
// ---------------------------------------------------------------------------

func TestAIImageHandler_Delete_StatusAndPayload(t *testing.T) {
	cases := []struct {
		name           string
		replayed       bool
		expectedStatus int
	}{
		{
			name:           "首次调度",
			expectedStatus: http.StatusAccepted,
		},
		{
			name:           "重复调度",
			replayed:       true,
			expectedStatus: http.StatusOK,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{
				deleteResult: &repository.ScheduleAIImageDeletionResult{
					Image:    aiImageTestModel(),
					Replayed: testCase.replayed,
				},
			}
			imageHandler, logs := newAIImageTestHandler(
				t,
				imageService,
				1024,
			)

			c, recorder := newAIImageTestRouteContext(
				t,
				http.MethodDelete,
				strings.ToUpper(aiImageTestImageID),
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Delete(c)

			if recorder.Code != testCase.expectedStatus {
				t.Fatalf(
					"状态码 = %d，期望 %d，响应=%s",
					recorder.Code,
					testCase.expectedStatus,
					recorder.Body.String(),
				)
			}

			body := decodeAIImageTestJSON(t, recorder)
			if len(body) != 2 {
				t.Fatalf(
					"删除响应字段数 = %d，响应=%s",
					len(body),
					recorder.Body.String(),
				)
			}

			replayed, ok := body["replayed"].(bool)
			if !ok || replayed != testCase.replayed {
				t.Fatalf("replayed = %v", body["replayed"])
			}

			image, ok := body["image"].(map[string]any)
			if !ok {
				t.Fatalf("响应缺少 image 对象: %s", recorder.Body.String())
			}

			// 删除只表达生命周期事实：状态与计划删除时间，不含清理内部字段。
			if image["status"] != model.AIImageStatusDeletePending {
				t.Fatalf("status = %v", image["status"])
			}

			if _, exists := image["delete_after"]; !exists {
				t.Fatalf("删除响应缺少 delete_after: %s", recorder.Body.String())
			}

			if imageService.deleteCalls != 1 {
				t.Fatalf("业务服务调用次数 = %d", imageService.deleteCalls)
			}

			if imageService.deleteUserID != aiImageTestUserID {
				t.Fatalf("用户编号 = %q", imageService.deleteUserID)
			}

			if imageService.deleteImageID != aiImageTestImageID {
				t.Fatalf("图片编号 = %q", imageService.deleteImageID)
			}

			if logs.Len() != 0 {
				t.Fatalf("成功删除不应该记日志: %v", logs.All())
			}

			requireAIImageTestNoSensitiveData(t, recorder, logs)
		})
	}
}

func TestAIImageHandler_Delete_RejectsInvalidImageID(t *testing.T) {
	imageService := &fakeAIImageService{}
	imageHandler, _ := newAIImageTestHandler(t, imageService, 1024)

	c, recorder := newAIImageTestRouteContext(
		t,
		http.MethodDelete,
		"not-a-canonical-uuid",
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Delete(c)

	requireAIImageTestError(
		t,
		recorder,
		http.StatusBadRequest,
		"invalid_ai_image_id",
	)

	if imageService.deleteCalls != 0 {
		t.Fatalf("非法编号触发了 %d 次业务调用", imageService.deleteCalls)
	}
}

func TestAIImageHandler_Delete_MapsErrors(t *testing.T) {
	cases := []struct {
		name         string
		serviceErr   error
		expectedHTTP int
		expectedCode string
	}{
		{
			name:         "图片已被引用",
			serviceErr:   repository.ErrAIImageInUse,
			expectedHTTP: http.StatusConflict,
			expectedCode: "image_in_use",
		},
		{
			name:         "图片不存在",
			serviceErr:   repository.ErrAIImageNotFound,
			expectedHTTP: http.StatusNotFound,
			expectedCode: "ai_image_not_found",
		},
		{
			name:         "编号非法",
			serviceErr:   repository.ErrInvalidAIImageInput,
			expectedHTTP: http.StatusBadRequest,
			expectedCode: "invalid_ai_image_id",
		},
		{
			name:         "仓储不可用",
			serviceErr:   service.ErrAIImageRepositoryUnavailable,
			expectedHTTP: http.StatusServiceUnavailable,
			expectedCode: "ai_image_repository_unavailable",
		},
		{
			name: "未识别错误",
			serviceErr: fmt.Errorf(
				"unexpected: %s",
				aiImageTestSensitiveText,
			),
			expectedHTTP: http.StatusInternalServerError,
			expectedCode: "internal_error",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			imageService := &fakeAIImageService{
				deleteErr: testCase.serviceErr,
			}
			imageHandler, logs := newAIImageTestHandler(
				t,
				imageService,
				1024,
			)

			c, recorder := newAIImageTestRouteContext(
				t,
				http.MethodDelete,
				aiImageTestImageID,
			)
			withAIImageTestUser(c, aiImageTestUserID)

			imageHandler.Delete(c)

			requireAIImageTestError(
				t,
				recorder,
				testCase.expectedHTTP,
				testCase.expectedCode,
			)

			if testCase.expectedHTTP >= 500 {
				if logs.Len() != 1 {
					t.Fatalf("5xx 日志条数 = %d", logs.Len())
				}
			} else if logs.Len() != 0 {
				t.Fatalf("4xx 不应该记 Error 日志: %v", logs.All())
			}

			requireAIImageTestNoSensitiveData(t, recorder, logs)
		})
	}
}

func TestAIImageHandler_Delete_RejectsNilResult(t *testing.T) {
	imageService := &fakeAIImageService{}
	imageHandler, logs := newAIImageTestHandler(t, imageService, 1024)

	c, recorder := newAIImageTestRouteContext(
		t,
		http.MethodDelete,
		aiImageTestImageID,
	)
	withAIImageTestUser(c, aiImageTestUserID)

	imageHandler.Delete(c)

	requireAIImageTestError(
		t,
		recorder,
		http.StatusInternalServerError,
		"internal_error",
	)

	if logs.Len() != 1 {
		t.Fatalf("(nil, nil) 结果应记录一条日志，实际 %d 条", logs.Len())
	}
}
