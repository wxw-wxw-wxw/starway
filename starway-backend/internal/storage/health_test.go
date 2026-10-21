package storage_test

import (
	"context" // 创建健康探测与对象操作的测试上下文。
	"errors"  // 构造并判断测试中的存储错误。
	"io"      // 满足对象上传输入的数据流类型。
	"strings" // 创建测试上传使用的文本数据流。
	"testing" // 编写健康跟踪装饰器单元测试。
	"time"    // 提供三种预签名测试的有效期取值。

	"github.com/wxw-wxw-wxw/starway/internal/storage" // 测试正式健康跟踪与存储接口。
)

func TestHealthTrackedObjectStorage_Transitions(
	t *testing.T,
) {
	underlying := &healthTrackedStoreFake{
		checkErr: storage.ErrStorageUnavailable,
	}
	tracked := storage.NewHealthTrackedObjectStorage(underlying)
	if tracked.Available() {
		t.Fatal("完成首次探测前不应报告对象存储可用")
	}

	if err := tracked.CheckBucket(context.Background()); !errors.Is(err, storage.ErrStorageUnavailable) || tracked.Available() {
		t.Fatal("存储桶探测失败后应处于降级状态")
	}

	underlying.checkErr = nil
	if err := tracked.CheckBucket(context.Background()); err != nil ||
		!tracked.Available() {
		t.Fatal("存储桶恢复后应自动回到可用状态")
	}

	underlying.statErr = storage.ErrStorageUnavailable
	if _, err := tracked.Stat(context.Background(), "object"); !errors.Is(err, storage.ErrStorageUnavailable) || tracked.Available() {
		t.Fatal("实时对象操作失败后应立即进入降级状态")
	}

	underlying.statErr = storage.ErrObjectNotFound
	if _, err := tracked.Stat(context.Background(), "missing"); !errors.Is(err, storage.ErrObjectNotFound) || !tracked.Available() {
		t.Fatal("对象不存在说明存储服务仍然可访问")
	}

	underlying.listErr = storage.ErrStorageUnavailable
	if _, err := tracked.List(
		context.Background(),
		storage.ListObjectsInput{Prefix: "submissions/"},
	); !errors.Is(err, storage.ErrStorageUnavailable) || tracked.Available() {
		t.Fatal("对象列举失败后应进入降级状态")
	}
}

func TestHealthTrackedObjectStorage_TextIndependentOperations(
	t *testing.T,
) {
	underlying := &healthTrackedStoreFake{}
	tracked := storage.NewHealthTrackedObjectStorage(underlying)
	if err := tracked.CheckBucket(context.Background()); err != nil {
		t.Fatal(err)
	}

	underlying.putErr = storage.ErrStorageUnavailable
	_, err := tracked.Put(
		context.Background(),
		storage.PutObjectInput{
			ObjectKey:   "object",
			Reader:      strings.NewReader("data"),
			SizeBytes:   4,
			ContentType: "text/plain",
		},
	)
	if !errors.Is(err, storage.ErrStorageUnavailable) || tracked.Available() {
		t.Fatal("上传失败应更新健康状态")
	}

	if _, err := tracked.PresignDownload(
		context.Background(),
		storage.PresignDownloadInput{
			ObjectKey:        "object",
			Expires:          1,
			DownloadFilename: "answer.txt",
		},
	); err != nil {
		t.Fatal(err)
	}
	if tracked.Available() {
		t.Fatal("仅在本地计算预签名地址不应改变存储健康状态")
	}
}

// TestHealthTrackedObjectStorage_PresignDoesNotChangeHealth 覆盖三种本地签名
// 都不改变健康状态：签名成功不得把降级状态改成可用，签名失败也不得把可用
// 状态改成降级，底层误差原样透传。
func TestHealthTrackedObjectStorage_PresignDoesNotChangeHealth(
	t *testing.T,
) {
	ctx := context.Background()

	underlying := &healthTrackedStoreFake{}
	tracked := storage.NewHealthTrackedObjectStorage(underlying)

	underlying.putErr = storage.ErrStorageUnavailable
	if _, err := tracked.Put(
		ctx,
		storage.PutObjectInput{
			ObjectKey:   "object",
			Reader:      strings.NewReader("data"),
			SizeBytes:   4,
			ContentType: "text/plain",
		},
	); !errors.Is(err, storage.ErrStorageUnavailable) ||
		tracked.Available() {

		t.Fatal("上传失败后应处于降级状态")
	}

	underlying.putErr = nil

	presigns := []struct {
		name string

		call func() (string, error)
	}{
		{
			name: "附件下载",
			call: func() (string, error) {
				return tracked.PresignDownload(
					ctx,
					storage.PresignDownloadInput{
						ObjectKey:        "object",
						Expires:          time.Minute,
						DownloadFilename: "answer.txt",
					},
				)
			},
		},
		{
			name: "图片预览",
			call: func() (string, error) {
				return tracked.PresignPreview(
					ctx,
					storage.PresignPreviewInput{
						ObjectKey:       "object",
						Expires:         time.Minute,
						DisplayFilename: "photo.jpg",
						ContentType:     "image/jpeg",
					},
				)
			},
		},
		{
			name: "内部读取",
			call: func() (string, error) {
				return tracked.PresignInternalRead(
					ctx,
					storage.PresignInternalReadInput{
						ObjectKey: "object",
						Expires:   time.Minute,
					},
				)
			},
		},
	}

	for _, presign := range presigns {
		t.Run("降级状态下"+presign.name+"成功不改状态", func(t *testing.T) {
			signedURL, err := presign.call()
			if err != nil {
				t.Fatal(err)
			}
			if signedURL == "" {
				t.Fatal("签名成功必须返回非空地址")
			}
			if tracked.Available() {
				t.Fatal("本地签名不应把存储状态改成可用")
			}
		})
	}

	if err := tracked.CheckBucket(ctx); err != nil {
		t.Fatal(err)
	}
	if !tracked.Available() {
		t.Fatal("探测成功后应处于可用状态")
	}

	underlying.presignDownloadErr = storage.ErrStorageUnavailable
	underlying.presignPreviewErr = storage.ErrStorageUnavailable
	underlying.presignInternalReadErr = storage.ErrStorageUnavailable

	for _, presign := range presigns {
		t.Run("可用状态下"+presign.name+"失败不改状态", func(t *testing.T) {
			if _, err := presign.call(); !errors.Is(
				err,
				storage.ErrStorageUnavailable,
			) {
				t.Fatalf("底层签名错误必须原样透传，实际为 %v", err)
			}
			if !tracked.Available() {
				t.Fatal("本地签名失败不应把存储状态改成降级")
			}
		})
	}
}

type healthTrackedStoreFake struct {
	checkErr error

	putErr error

	statErr error

	listErr error

	presignDownloadErr error

	presignPreviewErr error

	presignInternalReadErr error
}

func (f *healthTrackedStoreFake) CheckBucket(context.Context) error {
	return f.checkErr
}

func (f *healthTrackedStoreFake) Put(
	_ context.Context,
	input storage.PutObjectInput,
) (*storage.StoredObject, error) {
	if f.putErr != nil {
		return nil, f.putErr
	}
	_, _ = io.ReadAll(input.Reader)
	return &storage.StoredObject{
		ObjectKey: input.ObjectKey,
		SizeBytes: input.SizeBytes,
	}, nil
}

func (f *healthTrackedStoreFake) Delete(
	context.Context,
	string,
) error {
	return nil
}

func (f *healthTrackedStoreFake) Stat(
	_ context.Context,
	objectKey string,
) (*storage.ObjectInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return &storage.ObjectInfo{ObjectKey: objectKey}, nil
}

func (f *healthTrackedStoreFake) List(
	context.Context,
	storage.ListObjectsInput,
) ([]storage.ObjectInfo, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return []storage.ObjectInfo{}, nil
}

func (f *healthTrackedStoreFake) PresignDownload(
	context.Context,
	storage.PresignDownloadInput,
) (string, error) {
	if f.presignDownloadErr != nil {
		return "", f.presignDownloadErr
	}
	return "https://storage.test/download", nil
}

func (f *healthTrackedStoreFake) PresignPreview(
	context.Context,
	storage.PresignPreviewInput,
) (string, error) {
	if f.presignPreviewErr != nil {
		return "", f.presignPreviewErr
	}
	return "https://storage.test/preview", nil
}

func (f *healthTrackedStoreFake) PresignInternalRead(
	context.Context,
	storage.PresignInternalReadInput,
) (string, error) {
	if f.presignInternalReadErr != nil {
		return "", f.presignInternalReadErr
	}
	return "https://storage.internal/read", nil
}
