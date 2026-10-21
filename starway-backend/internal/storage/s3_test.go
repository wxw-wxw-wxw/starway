package storage_test

import (
	"context"  // 创建 S3 兼容存储测试请求上下文。
	"errors"   // 判断统一的存储输入和对象不存在错误。
	"io"       // 限量读取通过预签名地址下载的响应内容。
	"net/http" // 使用真实 HTTP 请求验证预签名下载地址。
	"net/url"  // 解析并检查预签名下载地址。
	"os"       // 读取可选 S3 集成测试环境配置。
	"strconv"  // 解析可选集成测试的 SSL 开关。
	"strings"  // 创建上传数据流并检查响应参数。
	"testing"  // 编写和运行 Go 自动化测试。
	"time"     // 生成隔离对象键和下载有效期。

	"github.com/wxw-wxw-wxw/starway/internal/storage" // 使用 S3 兼容存储实现。
)

func TestS3ObjectStorage_PresignUsesPublicEndpoint(
	t *testing.T,
) {
	store, err := storage.NewS3ObjectStorage(
		storage.S3Config{
			Endpoint:       "minio:9000",
			PublicEndpoint: "localhost:9001",
			AccessKey:      "test-access",
			SecretKey:      "test-secret",
			Bucket:         "starway-submissions",
			Region:         "us-east-1",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	downloadURL, err := store.PresignDownload(
		context.Background(),
		storage.PresignDownloadInput{
			ObjectKey:        "submissions/test/answer",
			Expires:          5 * time.Minute,
			DownloadFilename: "作业答案.pdf",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := url.Parse(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Host != "localhost:9001" || parsed.Scheme != "http" {
		t.Fatalf("预签名地址没有使用公共端点：%s", downloadURL)
	}
	disposition := parsed.Query().Get("response-content-disposition")
	if !strings.Contains(disposition, "attachment") ||
		!strings.Contains(disposition, "filename*=utf-8''") {
		t.Fatalf("预签名地址缺少下载响应头：%s", downloadURL)
	}
}

func TestS3ObjectStorage_InvalidConfiguration(
	t *testing.T,
) {
	tests := []storage.S3Config{
		{},
		{
			Endpoint:       "localhost:9000",
			PublicEndpoint: "localhost:9000",
			AccessKey:      "access",
			SecretKey:      "secret",
			Bucket:         "Invalid_Bucket",
			Region:         "us-east-1",
		},
		{
			Endpoint:       "http://localhost:9000",
			PublicEndpoint: "localhost:9000",
			AccessKey:      "access",
			SecretKey:      "secret",
			Bucket:         "starway-submissions",
			Region:         "us-east-1",
		},
	}

	for _, config := range tests {
		store, err := storage.NewS3ObjectStorage(config)
		if !errors.Is(err, storage.ErrInvalidObjectInput) {
			t.Fatalf("预期 ErrInvalidObjectInput，实际为 %v", err)
		}
		if store != nil {
			t.Fatal("配置无效时不应返回存储客户端")
		}
	}
}

func TestS3ObjectStorage_InvalidMethodInput(
	t *testing.T,
) {
	store := newS3UnitTestStore(t)

	_, err := store.Put(
		context.Background(),
		storage.PutObjectInput{},
	)
	if !errors.Is(err, storage.ErrInvalidObjectInput) {
		t.Fatalf("上传参数应被拒绝：%v", err)
	}

	if err := store.Delete(
		context.Background(),
		"",
	); !errors.Is(err, storage.ErrInvalidObjectInput) {
		t.Fatalf("删除参数应被拒绝：%v", err)
	}

	_, err = store.Stat(context.Background(), "")
	if !errors.Is(err, storage.ErrInvalidObjectInput) {
		t.Fatalf("检查参数应被拒绝：%v", err)
	}

	_, err = store.List(
		context.Background(),
		storage.ListObjectsInput{},
	)
	if !errors.Is(err, storage.ErrInvalidObjectInput) {
		t.Fatalf("空列举前缀应被拒绝：%v", err)
	}

	_, err = store.PresignDownload(
		context.Background(),
		storage.PresignDownloadInput{
			ObjectKey:        "submissions/test/answer",
			Expires:          time.Minute,
			DownloadFilename: "answer.pdf\r\nX-Test: injected",
		},
	)
	if !errors.Is(err, storage.ErrInvalidObjectInput) {
		t.Fatalf("恶意下载文件名应被拒绝：%v", err)
	}
}

// presignedQuery 保存从预签名地址解析出来的关键字段。
type presignedQuery struct {
	host string

	expires string

	disposition string

	contentType string

	signature string
}

func parsePresignedQuery(
	t *testing.T,
	rawURL string,
) presignedQuery {
	t.Helper()

	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}

	query := parsed.Query()

	return presignedQuery{
		host:        parsed.Host,
		expires:     query.Get("X-Amz-Expires"),
		disposition: query.Get("response-content-disposition"),
		contentType: query.Get("response-content-type"),
		signature:   query.Get("X-Amz-Signature"),
	}
}

func newS3DualEndpointStore(
	t *testing.T,
) *storage.S3ObjectStorage {
	t.Helper()

	store, err := storage.NewS3ObjectStorage(
		storage.S3Config{
			Endpoint:       "minio:9000",
			PublicEndpoint: "localhost:9001",
			AccessKey:      "test-access",
			SecretKey:      "test-secret",
			Bucket:         "starway-submissions",
			Region:         "us-east-1",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	return store
}

// TestS3ObjectStorage_PresignIsolation 覆盖三种签名相互隔离：附件下载与图片
// 预览走公共端点，内部读取走内部端点；只有预览覆盖响应类型，内部读取完全不
// 携带响应头覆盖；三种地址的有效期各自独立。
func TestS3ObjectStorage_PresignIsolation(
	t *testing.T,
) {
	store := newS3DualEndpointStore(t)
	ctx := context.Background()
	objectKey := "ai-images/2026/09/isolation.jpg"

	downloadURL, err := store.PresignDownload(
		ctx,
		storage.PresignDownloadInput{
			ObjectKey:        objectKey,
			Expires:          5 * time.Minute,
			DownloadFilename: "photo.jpg",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	previewURL, err := store.PresignPreview(
		ctx,
		storage.PresignPreviewInput{
			ObjectKey:       objectKey,
			Expires:         10 * time.Minute,
			DisplayFilename: "photo.jpg",
			ContentType:     "image/jpeg",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	internalURL, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: objectKey,
			Expires:   2 * time.Minute,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	download := parsePresignedQuery(t, downloadURL)
	preview := parsePresignedQuery(t, previewURL)
	internal := parsePresignedQuery(t, internalURL)

	if download.host != "localhost:9001" ||
		preview.host != "localhost:9001" {
		t.Fatalf(
			"下载与预览必须使用公共端点：%s / %s",
			download.host,
			preview.host,
		)
	}
	if internal.host != "minio:9000" {
		t.Fatalf("内部读取必须使用内部端点：%s", internal.host)
	}

	if download.expires != "300" ||
		preview.expires != "600" ||
		internal.expires != "120" {
		t.Fatalf(
			"三种签名有效期必须相互区分：%s / %s / %s",
			download.expires,
			preview.expires,
			internal.expires,
		)
	}

	if download.signature == "" ||
		preview.signature == "" ||
		internal.signature == "" {
		t.Fatal("三种签名都必须带签名参数")
	}

	if !strings.Contains(download.disposition, "attachment") ||
		strings.Contains(download.disposition, "inline") {
		t.Fatalf("下载地址必须是 attachment：%s", download.disposition)
	}
	if !strings.Contains(preview.disposition, "inline") ||
		strings.Contains(preview.disposition, "attachment") {
		t.Fatalf("预览地址必须是 inline：%s", preview.disposition)
	}
	if preview.contentType != "image/jpeg" {
		t.Fatalf(
			"预览地址必须覆盖响应类型：%s",
			preview.contentType,
		)
	}
	if download.contentType != "" {
		t.Fatalf(
			"下载地址不应覆盖响应类型：%s",
			download.contentType,
		)
	}
	if internal.disposition != "" || internal.contentType != "" {
		t.Fatalf(
			"内部读取不得携带响应头覆盖：%s / %s",
			internal.disposition,
			internal.contentType,
		)
	}
}

// TestS3ObjectStorage_PresignRejectsInvalidInput 覆盖两种新方法的输入拒绝，
// 并以合法基线作为正对照，证明失败来自被改动的那个字段。
func TestS3ObjectStorage_PresignRejectsInvalidInput(
	t *testing.T,
) {
	store := newS3UnitTestStore(t)
	ctx := context.Background()

	if _, err := store.PresignPreview(
		ctx,
		storage.PresignPreviewInput{
			ObjectKey:       "ai-images/2026/09/valid.jpg",
			Expires:         time.Minute,
			DisplayFilename: "photo.jpg",
			ContentType:     "image/jpeg",
		},
	); err != nil {
		t.Fatalf("基线预览输入必须合法：%v", err)
	}
	if _, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: "ai-images/2026/09/valid.jpg",
			Expires:   time.Minute,
		},
	); err != nil {
		t.Fatalf("基线内部读取输入必须合法：%v", err)
	}

	validPreview := storage.PresignPreviewInput{
		ObjectKey:       "ai-images/2026/09/valid.jpg",
		Expires:         time.Minute,
		DisplayFilename: "photo.jpg",
		ContentType:     "image/jpeg",
	}

	previewCases := []struct {
		name string

		change func(*storage.PresignPreviewInput)
	}{
		{
			name: "空白对象键",
			change: func(input *storage.PresignPreviewInput) {
				input.ObjectKey = "   "
			},
		},
		{
			name: "零有效期",
			change: func(input *storage.PresignPreviewInput) {
				input.Expires = 0
			},
		},
		{
			name: "负有效期",
			change: func(input *storage.PresignPreviewInput) {
				input.Expires = -time.Minute
			},
		},
		{
			name: "空白展示文件名",
			change: func(input *storage.PresignPreviewInput) {
				input.DisplayFilename = "   "
			},
		},
		{
			name: "文件名字段注入响应头",
			change: func(input *storage.PresignPreviewInput) {
				input.DisplayFilename = "photo.jpg\r\nX-Test: injected"
			},
		},
		{
			name: "空内容类型",
			change: func(input *storage.PresignPreviewInput) {
				input.ContentType = ""
			},
		},
		{
			name: "HTML 内容类型",
			change: func(input *storage.PresignPreviewInput) {
				input.ContentType = "text/html"
			},
		},
		{
			name: "SVG 内容类型",
			change: func(input *storage.PresignPreviewInput) {
				input.ContentType = "image/svg+xml"
			},
		},
		{
			name: "大小写不同的内容类型",
			change: func(input *storage.PresignPreviewInput) {
				input.ContentType = "IMAGE/JPEG"
			},
		},
		{
			name: "带空白的内容类型",
			change: func(input *storage.PresignPreviewInput) {
				input.ContentType = "image/jpeg "
			},
		},
	}

	for _, testCase := range previewCases {
		t.Run("预览_"+testCase.name, func(t *testing.T) {
			input := validPreview
			testCase.change(&input)

			signedURL, err := store.PresignPreview(ctx, input)
			if !errors.Is(err, storage.ErrInvalidObjectInput) {
				t.Fatalf("预期 ErrInvalidObjectInput，实际为 %v", err)
			}
			if signedURL != "" {
				t.Fatalf("输入非法时不得返回地址：%s", signedURL)
			}
		})
	}

	internalCases := []struct {
		name string

		objectKey string

		expires time.Duration
	}{
		{name: "空白对象键", objectKey: "   ", expires: time.Minute},
		{name: "制表符对象键", objectKey: " \t ", expires: time.Minute},
		{name: "零有效期", objectKey: "ai-images/valid.jpg", expires: 0},
		{
			name:      "负有效期",
			objectKey: "ai-images/valid.jpg",
			expires:   -time.Second,
		},
	}

	for _, testCase := range internalCases {
		t.Run("内部读取_"+testCase.name, func(t *testing.T) {
			signedURL, err := store.PresignInternalRead(
				ctx,
				storage.PresignInternalReadInput{
					ObjectKey: testCase.objectKey,
					Expires:   testCase.expires,
				},
			)
			if !errors.Is(err, storage.ErrInvalidObjectInput) {
				t.Fatalf("预期 ErrInvalidObjectInput，实际为 %v", err)
			}
			if signedURL != "" {
				t.Fatalf("输入非法时不得返回地址：%s", signedURL)
			}
		})
	}
}

// TestS3ObjectStorage_PresignFailureIsFixedAndSafe 覆盖两种新方法的失败路径。
//
// 触发方式是确定性的：有效期 8 天超过 SDK 允许的最大 7 天，签名在本地校验阶段
// 稳定失败，不依赖真实对象存储，也不依赖运行结果放宽断言。
func TestS3ObjectStorage_PresignFailureIsFixedAndSafe(
	t *testing.T,
) {
	store := newS3UnitTestStore(t)

	const objectKeySentinel = "sentinel-object-key-4a7c/photo.jpg"

	beyondMaxExpiry := 8 * 24 * time.Hour

	cases := []struct {
		name string

		call func() (string, error)
	}{
		{
			name: "图片预览",
			call: func() (string, error) {
				return store.PresignPreview(
					context.Background(),
					storage.PresignPreviewInput{
						ObjectKey:       objectKeySentinel,
						Expires:         beyondMaxExpiry,
						DisplayFilename: "photo.jpg",
						ContentType:     "image/jpeg",
					},
				)
			},
		},
		{
			name: "内部读取",
			call: func() (string, error) {
				return store.PresignInternalRead(
					context.Background(),
					storage.PresignInternalReadInput{
						ObjectKey: objectKeySentinel,
						Expires:   beyondMaxExpiry,
					},
				)
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			signedURL, err := testCase.call()
			if signedURL != "" {
				t.Fatalf("签名失败必须返回空地址：%s", signedURL)
			}
			if !errors.Is(err, storage.ErrStorageUnavailable) {
				t.Fatalf(
					"预期 ErrStorageUnavailable，实际为 %v",
					err,
				)
			}

			message := err.Error()
			if message != storage.ErrStorageUnavailable.Error() {
				t.Fatalf(
					"必须返回固定安全错误而不是包装后的 SDK 错误：%v",
					err,
				)
			}

			for _, forbidden := range []string{
				objectKeySentinel,
				"sentinel-object-key",
				"localhost",
				"9000",
				"minio",
				"test-access",
				"test-secret",
				"http",
				"X-Amz",
				"Expires cannot be greater than 7 days",
			} {
				if strings.Contains(message, forbidden) {
					t.Fatalf(
						"错误文本不得包含 %q：%v",
						forbidden,
						err,
					)
				}
			}
		})
	}
}

func TestS3ObjectStorage_Integration(
	t *testing.T,
) {
	endpoint := os.Getenv("TEST_OBJECT_STORAGE_ENDPOINT")
	accessKey := os.Getenv("TEST_OBJECT_STORAGE_ACCESS_KEY")
	secretKey := os.Getenv("TEST_OBJECT_STORAGE_SECRET_KEY")
	bucket := os.Getenv("TEST_OBJECT_STORAGE_BUCKET")
	if endpoint == "" || accessKey == "" || secretKey == "" || bucket == "" {
		t.Skip("未配置 TEST_OBJECT_STORAGE_*，跳过可选 S3 集成测试")
	}

	useSSL, err := strconv.ParseBool(
		getOptionalEnvironment("TEST_OBJECT_STORAGE_USE_SSL", "false"),
	)
	if err != nil {
		t.Fatal("TEST_OBJECT_STORAGE_USE_SSL 必须是 true 或 false")
	}

	store, err := storage.NewS3ObjectStorage(
		storage.S3Config{
			Endpoint:       endpoint,
			PublicEndpoint: endpoint,
			AccessKey:      accessKey,
			SecretKey:      secretKey,
			Bucket:         bucket,
			Region:         "us-east-1",
			UseSSL:         useSSL,
			PublicUseSSL:   useSSL,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CheckBucket(context.Background()); err != nil {
		t.Fatal(err)
	}

	data := "starway S3 integration test"
	objectKey := "integration/" + strconv.FormatInt(
		time.Now().UnixNano(),
		10,
	)

	stored, err := store.Put(
		context.Background(),
		storage.PutObjectInput{
			ObjectKey:   objectKey,
			Reader:      strings.NewReader(data),
			SizeBytes:   int64(len(data)),
			ContentType: "text/plain",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = store.Delete(context.Background(), objectKey)
	})

	info, err := store.Stat(context.Background(), objectKey)
	if err != nil {
		t.Fatal(err)
	}
	if info.SizeBytes != int64(len(data)) || stored.ObjectKey != objectKey {
		t.Fatal("S3 上传或状态结果不正确")
	}

	objects, err := store.List(
		context.Background(),
		storage.ListObjectsInput{Prefix: "integration/"},
	)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, object := range objects {
		if object.ObjectKey == objectKey {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("S3 对象列举没有返回刚上传的测试对象")
	}

	downloadURL, err := store.PresignDownload(
		context.Background(),
		storage.PresignDownloadInput{
			ObjectKey:        objectKey,
			Expires:          time.Minute,
			DownloadFilename: "integration.txt",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	httpClient := &http.Client{
		Timeout: 5 * time.Second,
	}
	response, err := httpClient.Get(downloadURL)
	if err != nil {
		t.Fatalf("无法通过预签名地址下载对象：%v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		t.Fatalf(
			"预签名下载状态码不正确：%d",
			response.StatusCode,
		)
	}

	downloadedData, err := io.ReadAll(
		io.LimitReader(
			response.Body,
			int64(len(data)+1),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	if string(downloadedData) != data {
		t.Fatalf(
			"预签名下载内容不正确：：%q",
			string(downloadedData),
		)
	}

	contentDisposition := response.Header.Get(
		"Content-Disposition",
	)
	if !strings.Contains(contentDisposition, "attachment") ||
		!strings.Contains(contentDisposition, "integration.txt") {
		t.Fatalf(
			"预签名下载响应头不正确：%s",
			contentDisposition,
		)
	}

	previewURL, err := store.PresignPreview(
		context.Background(),
		storage.PresignPreviewInput{
			ObjectKey:       objectKey,
			Expires:         time.Minute,
			DisplayFilename: "integration.txt",
			ContentType:     "image/png",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	previewResponse, err := httpClient.Get(previewURL)
	if err != nil {
		t.Fatalf("无法通过预览地址读取对象：%v", err)
	}
	defer previewResponse.Body.Close()

	if previewResponse.StatusCode != http.StatusOK {
		t.Fatalf(
			"预览地址状态码不正确：%d",
			previewResponse.StatusCode,
		)
	}

	previewDisposition := previewResponse.Header.Get(
		"Content-Disposition",
	)
	if !strings.Contains(previewDisposition, "inline") ||
		strings.Contains(previewDisposition, "attachment") {
		t.Fatalf(
			"预览响应头必须是 inline：%s",
			previewDisposition,
		)
	}
	if contentType := previewResponse.Header.Get("Content-Type"); contentType != "image/png" {
		t.Fatalf(
			"预览响应类型必须是覆盖后的图片类型：%s",
			contentType,
		)
	}

	internalURL, err := store.PresignInternalRead(
		context.Background(),
		storage.PresignInternalReadInput{
			ObjectKey: objectKey,
			Expires:   time.Minute,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	internalResponse, err := httpClient.Get(internalURL)
	if err != nil {
		t.Fatalf("无法通过内部读取地址读取对象：%v", err)
	}
	defer internalResponse.Body.Close()

	if internalResponse.StatusCode != http.StatusOK {
		t.Fatalf(
			"内部读取地址状态码不正确：%d",
			internalResponse.StatusCode,
		)
	}
	if disposition := internalResponse.Header.Get(
		"Content-Disposition",
	); strings.Contains(disposition, "attachment") {
		t.Fatalf("内部读取不得强制下载：%s", disposition)
	}

	internalData, err := io.ReadAll(
		io.LimitReader(
			internalResponse.Body,
			int64(len(data)+1),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	if string(internalData) != data {
		t.Fatalf(
			"内部读取内容不正确：%q",
			string(internalData),
		)
	}

	// 有效期必须真的生效：三种签名地址都签成 1 秒有效期，等待 2 秒后
	// 三类地址都必须被拒绝。只等一轮，避免每类地址各睡一次。
	expiringURLs := map[string]string{}

	downloadExpiringURL, err := store.PresignDownload(
		context.Background(),
		storage.PresignDownloadInput{
			ObjectKey:        objectKey,
			Expires:          time.Second,
			DownloadFilename: "integration.txt",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	expiringURLs["下载"] = downloadExpiringURL

	previewExpiringURL, err := store.PresignPreview(
		context.Background(),
		storage.PresignPreviewInput{
			ObjectKey:       objectKey,
			Expires:         time.Second,
			DisplayFilename: "integration.txt",
			ContentType:     "image/png",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	expiringURLs["预览"] = previewExpiringURL

	internalExpiringURL, err := store.PresignInternalRead(
		context.Background(),
		storage.PresignInternalReadInput{
			ObjectKey: objectKey,
			Expires:   time.Second,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	expiringURLs["内部读取"] = internalExpiringURL

	time.Sleep(2 * time.Second)

	for name, expiringURL := range expiringURLs {
		expiredResponse, err := httpClient.Get(expiringURL)
		if err != nil {
			t.Fatalf("无法请求已过期的%s地址：%v", name, err)
		}

		expiredStatus := expiredResponse.StatusCode
		_ = expiredResponse.Body.Close()

		if expiredStatus != http.StatusForbidden {
			t.Fatalf(
				"过期的%s地址必须被拒绝，实际状态码：%d",
				name,
				expiredStatus,
			)
		}
	}

	if err := store.Delete(context.Background(), objectKey); err != nil {
		t.Fatal(err)
	}

	_, err = store.Stat(context.Background(), objectKey)
	if !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("删除后预期 ErrObjectNotFound，实际为 %v", err)
	}
}

func newS3UnitTestStore(
	t *testing.T,
) *storage.S3ObjectStorage {
	t.Helper()

	store, err := storage.NewS3ObjectStorage(
		storage.S3Config{
			Endpoint:       "localhost:9000",
			PublicEndpoint: "localhost:9000",
			AccessKey:      "test-access",
			SecretKey:      "test-secret",
			Bucket:         "starway-submissions",
			Region:         "us-east-1",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	return store
}

func getOptionalEnvironment(
	key string,
	fallback string,
) string {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}

	return value
}
