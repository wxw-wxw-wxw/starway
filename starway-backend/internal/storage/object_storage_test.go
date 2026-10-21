package storage_test

import (
	"context" // 创建对象存储测试请求上下文。
	"errors"  // 判断模拟存储返回的可识别错误。
	"strings" // 创建上传测试数据流。
	"sync"    // 等待并发模拟上传完成。
	"testing" // 编写和运行 Go 自动化测试。
	"time"    // 校验预签名下载有效期。

	"github.com/wxw-wxw-wxw/starway/internal/storage"             // 使用正式对象存储接口。
	"github.com/wxw-wxw-wxw/starway/internal/storage/storagetest" // 使用无网络模拟实现。
)

func TestFakeObjectStorage_PutStatDelete(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	data := "hello object storage"

	stored, err := store.Put(
		context.Background(),
		storage.PutObjectInput{
			ObjectKey:   "submissions/test/one",
			Reader:      strings.NewReader(data),
			SizeBytes:   int64(len(data)),
			ContentType: "text/plain",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ObjectKey != "submissions/test/one" ||
		stored.SizeBytes != int64(len(data)) ||
		stored.ETag == "" {
		t.Fatalf("上传结果不正确：%+v", stored)
	}

	actualData, exists := store.Object(stored.ObjectKey)
	if !exists || string(actualData) != data {
		t.Fatal("模拟存储没有保存完整内容")
	}

	info, err := store.Stat(
		context.Background(),
		stored.ObjectKey,
	)
	if err != nil {
		t.Fatal(err)
	}
	if info.SizeBytes != int64(len(data)) ||
		info.ContentType != "text/plain" ||
		info.ETag != stored.ETag ||
		info.LastModified.IsZero() {
		t.Fatalf("对象状态不正确：%+v", info)
	}

	if err := store.Delete(
		context.Background(),
		stored.ObjectKey,
	); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(
		context.Background(),
		stored.ObjectKey,
	); err != nil {
		t.Fatalf("重复删除应保持幂等：%v", err)
	}

	_, err = store.Stat(context.Background(), stored.ObjectKey)
	if !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("预期 ErrObjectNotFound，实际为 %v", err)
	}
}

func TestFakeObjectStorage_PutRejectsWrongSize(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()

	_, err := store.Put(
		context.Background(),
		storage.PutObjectInput{
			ObjectKey:   "submissions/test/wrong-size",
			Reader:      strings.NewReader("abc"),
			SizeBytes:   4,
			ContentType: "text/plain",
		},
	)
	if !errors.Is(err, storage.ErrInvalidObjectInput) {
		t.Fatalf("预期 ErrInvalidObjectInput，实际为 %v", err)
	}
}

func TestFakeObjectStorage_List(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	oldTime := time.Date(2026, time.September, 1, 12, 0, 0, 0, time.UTC)
	store.SeedObjectAt("submissions/b", []byte("b"), "text/plain", oldTime)
	store.SeedObjectAt("submissions/a", []byte("a"), "text/plain", oldTime)
	store.SeedObjectAt("other/c", []byte("c"), "text/plain", oldTime)

	objects, err := store.List(
		context.Background(),
		storage.ListObjectsInput{Prefix: "submissions/"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 2 ||
		objects[0].ObjectKey != "submissions/a" ||
		objects[1].ObjectKey != "submissions/b" ||
		!objects[0].LastModified.Equal(oldTime) {
		t.Fatalf("模拟对象列举结果不正确：%+v", objects)
	}
	if len(store.ListCalls()) != 1 || store.ListCalls()[0] != "submissions/" {
		t.Fatal("模拟存储没有记录列举前缀")
	}
}

func TestFakeObjectStorage_FailureInjection(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	putFailure := storagetest.DefaultFailure()
	store.FailPutAt(2, putFailure)

	for i := 1; i <= 2; i++ {
		_, err := store.Put(
			context.Background(),
			storage.PutObjectInput{
				ObjectKey:   "submissions/test/failure-" + string(rune('0'+i)),
				Reader:      strings.NewReader("x"),
				SizeBytes:   1,
				ContentType: "text/plain",
			},
		)
		if i == 1 && err != nil {
			t.Fatalf("第一次上传不应失败：%v", err)
		}
		if i == 2 && !errors.Is(err, putFailure) {
			t.Fatalf("第二次上传应返回注入错误：%v", err)
		}
	}

	deleteFailure := storagetest.DefaultFailure()
	store.SetDeleteFailure(deleteFailure)
	if err := store.Delete(
		context.Background(),
		"submissions/test/failure-1",
	); !errors.Is(err, deleteFailure) {
		t.Fatalf("预期注入的删除错误，实际为 %v", err)
	}

	if len(store.PutCalls()) != 2 || len(store.DeleteCalls()) != 1 {
		t.Fatal("模拟存储调用记录不完整")
	}
}

func TestFakeObjectStorage_PresignDownload(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()

	downloadURL, err := store.PresignDownload(
		context.Background(),
		storage.PresignDownloadInput{
			ObjectKey:        "submissions/test/chinese",
			Expires:          5 * time.Minute,
			DownloadFilename: "作业答案.pdf",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(downloadURL, "https://storage.test/download?") ||
		!strings.Contains(downloadURL, "expires=5m0s") {
		t.Fatalf("模拟预签名地址不正确：%s", downloadURL)
	}

	calls := store.PresignCalls()
	if len(calls) != 1 ||
		calls[0].DownloadFilename != "作业答案.pdf" ||
		calls[0].Expires != 5*time.Minute {
		t.Fatal("预签名调用记录不正确")
	}
}

func TestFakeObjectStorage_ConcurrentPut(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	const objectCount = 20
	var waitGroup sync.WaitGroup

	for i := 0; i < objectCount; i++ {
		waitGroup.Add(1)

		go func(index int) {
			defer waitGroup.Done()

			key := "submissions/concurrent/" + string(rune('a'+index))
			_, err := store.Put(
				context.Background(),
				storage.PutObjectInput{
					ObjectKey:   key,
					Reader:      strings.NewReader("x"),
					SizeBytes:   1,
					ContentType: "text/plain",
				},
			)
			if err != nil {
				t.Errorf("并发上传失败：%v", err)
			}
		}(i)
	}

	waitGroup.Wait()

	if len(store.PutCalls()) != objectCount {
		t.Fatalf(
			"预期 %d 次上传调用，实际为 %d",
			objectCount,
			len(store.PutCalls()),
		)
	}
}

// 编译期断言：假存储必须始终满足扩展后的正式对象存储接口。
var _ storage.ObjectStorage = (*storagetest.FakeObjectStorage)(nil)

// TestFakeObjectStorage_PresignKindsAreSeparate 覆盖三类签名分开记录、输入
// 不串台、返回地址路径可区分，被拒绝的调用不进入调用记录。
func TestFakeObjectStorage_PresignKindsAreSeparate(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	ctx := context.Background()

	downloadURL, err := store.PresignDownload(
		ctx,
		storage.PresignDownloadInput{
			ObjectKey:        "submissions/test/download",
			Expires:          5 * time.Minute,
			DownloadFilename: "answer.pdf",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	previewURL, err := store.PresignPreview(
		ctx,
		storage.PresignPreviewInput{
			ObjectKey:       "ai-images/2026/09/preview.jpg",
			Expires:         10 * time.Minute,
			DisplayFilename: "照片.jpg",
			ContentType:     "image/webp",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	internalURL, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: "ai-images/2026/09/internal.jpg",
			Expires:   2 * time.Minute,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(downloadURL, "https://storage.test/download?") ||
		!strings.HasPrefix(previewURL, "https://storage.test/preview?") ||
		!strings.HasPrefix(internalURL, "https://storage.internal/read?") {

		t.Fatalf(
			"三类签名地址路径必须可区分：%s / %s / %s",
			downloadURL,
			previewURL,
			internalURL,
		)
	}

	downloadCalls := store.PresignDownloadCalls()
	previewCalls := store.PresignPreviewCalls()
	internalCalls := store.PresignInternalReadCalls()

	if len(downloadCalls) != 1 ||
		len(previewCalls) != 1 ||
		len(internalCalls) != 1 {

		t.Fatalf(
			"三类调用必须各记录一次：%d / %d / %d",
			len(downloadCalls),
			len(previewCalls),
			len(internalCalls),
		)
	}

	if downloadCalls[0].ObjectKey != "submissions/test/download" ||
		downloadCalls[0].DownloadFilename != "answer.pdf" ||
		downloadCalls[0].Expires != 5*time.Minute {

		t.Fatalf("附件下载记录串台：%+v", downloadCalls[0])
	}
	if previewCalls[0].ObjectKey != "ai-images/2026/09/preview.jpg" ||
		previewCalls[0].DisplayFilename != "照片.jpg" ||
		previewCalls[0].ContentType != "image/webp" ||
		previewCalls[0].Expires != 10*time.Minute {

		t.Fatalf("图片预览记录串台：%+v", previewCalls[0])
	}
	if internalCalls[0].ObjectKey != "ai-images/2026/09/internal.jpg" ||
		internalCalls[0].Expires != 2*time.Minute {

		t.Fatalf("内部读取记录串台：%+v", internalCalls[0])
	}

	legacyCalls := store.PresignCalls()
	if len(legacyCalls) != 1 ||
		legacyCalls[0].DownloadFilename != "answer.pdf" {

		t.Fatalf("兼容入口应只返回附件下载记录：%+v", legacyCalls)
	}

	if _, err := store.PresignPreview(
		ctx,
		storage.PresignPreviewInput{
			ObjectKey:       "   ",
			Expires:         time.Minute,
			DisplayFilename: "photo.jpg",
			ContentType:     "image/jpeg",
		},
	); !errors.Is(err, storage.ErrInvalidObjectInput) {

		t.Fatalf("预览应拒绝空白对象键：%v", err)
	}
	if _, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: "ai-images/2026/09/internal.jpg",
			Expires:   0,
		},
	); !errors.Is(err, storage.ErrInvalidObjectInput) {

		t.Fatalf("内部读取应拒绝非正有效期：%v", err)
	}

	if len(store.PresignPreviewCalls()) != 1 ||
		len(store.PresignInternalReadCalls()) != 1 {

		t.Fatal("被拒绝的签名调用不应进入调用记录")
	}
}

// TestFakeObjectStorage_PresignPreviewContentTypeMatchesProduction 把假存储和
// 正式实现的图片类型允许列表钉在一起：三种允许类型必须成功；SVG、HTML、空值
// 以及大小写和带空白变体必须被拒绝；被拒绝的调用不进入调用记录。
func TestFakeObjectStorage_PresignPreviewContentTypeMatchesProduction(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	realStore := newS3UnitTestStore(t)
	ctx := context.Background()

	previewInput := func(contentType string) storage.PresignPreviewInput {
		return storage.PresignPreviewInput{
			ObjectKey:       "ai-images/2026/09/preview.bin",
			Expires:         10 * time.Minute,
			DisplayFilename: "preview.bin",
			ContentType:     contentType,
		}
	}

	for _, contentType := range []string{
		"image/jpeg",
		"image/png",
		"image/webp",
	} {
		before := len(store.PresignPreviewCalls())

		previewURL, err := store.PresignPreview(
			ctx,
			previewInput(contentType),
		)
		if err != nil {
			t.Fatalf("允许的图片类型 %s 必须成功：%v", contentType, err)
		}
		if !strings.HasPrefix(
			previewURL,
			"https://storage.test/preview?",
		) {
			t.Fatalf("预览地址不正确：%s", previewURL)
		}

		calls := store.PresignPreviewCalls()
		if len(calls) != before+1 ||
			calls[before].ContentType != contentType {
			t.Fatalf(
				"允许类型 %s 的调用记录不正确：%+v",
				contentType,
				calls,
			)
		}
	}

	recordedBefore := len(store.PresignPreviewCalls())

	for _, contentType := range []string{
		"image/svg+xml",
		"text/html",
		"",
		"IMAGE/PNG",
		"image/png ",
	} {
		if _, err := store.PresignPreview(
			ctx,
			previewInput(contentType),
		); !errors.Is(err, storage.ErrInvalidObjectInput) {
			t.Fatalf(
				"假存储必须拒绝内容类型 %q，实际为 %v",
				contentType,
				err,
			)
		}

		if _, err := realStore.PresignPreview(
			ctx,
			previewInput(contentType),
		); !errors.Is(err, storage.ErrInvalidObjectInput) {
			t.Fatalf(
				"正式实现对内容类型 %q 的判定与假存储不一致：%v",
				contentType,
				err,
			)
		}
	}

	if len(store.PresignPreviewCalls()) != recordedBefore {
		t.Fatalf(
			"被拒绝的内容类型不得进入调用记录：期望 %d，实际 %d",
			recordedBefore,
			len(store.PresignPreviewCalls()),
		)
	}
}

// TestFakeObjectStorage_PresignFailuresAreIsolated 覆盖三类故障分开注入：
// 一种故障不影响另一种，兼容入口只影响附件下载。
func TestFakeObjectStorage_PresignFailuresAreIsolated(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	ctx := context.Background()

	previewFailure := storagetest.DefaultFailure()
	store.SetPresignPreviewFailure(previewFailure)

	if _, err := store.PresignPreview(
		ctx,
		storage.PresignPreviewInput{
			ObjectKey:       "ai-images/2026/09/preview.jpg",
			Expires:         time.Minute,
			DisplayFilename: "photo.jpg",
			ContentType:     "image/jpeg",
		},
	); !errors.Is(err, previewFailure) {
		t.Fatalf("预期注入的预览错误，实际为 %v", err)
	}

	if _, err := store.PresignDownload(
		ctx,
		storage.PresignDownloadInput{
			ObjectKey:        "submissions/test/download",
			Expires:          time.Minute,
			DownloadFilename: "answer.pdf",
		},
	); err != nil {
		t.Fatalf("预览故障不得影响附件下载：%v", err)
	}
	if _, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: "ai-images/2026/09/internal.jpg",
			Expires:   time.Minute,
		},
	); err != nil {
		t.Fatalf("预览故障不得影响内部读取：%v", err)
	}

	internalFailure := storagetest.DefaultFailure()
	store.SetPresignInternalReadFailure(internalFailure)

	if _, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: "ai-images/2026/09/internal.jpg",
			Expires:   time.Minute,
		},
	); !errors.Is(err, internalFailure) {
		t.Fatalf("预期注入的内部读取错误，实际为 %v", err)
	}
	if _, err := store.PresignDownload(
		ctx,
		storage.PresignDownloadInput{
			ObjectKey:        "submissions/test/download",
			Expires:          time.Minute,
			DownloadFilename: "answer.pdf",
		},
	); err != nil {
		t.Fatalf("内部读取故障不得影响附件下载：%v", err)
	}

	downloadFailure := storagetest.DefaultFailure()
	store.SetPresignFailure(downloadFailure)

	if _, err := store.PresignDownload(
		ctx,
		storage.PresignDownloadInput{
			ObjectKey:        "submissions/test/download",
			Expires:          time.Minute,
			DownloadFilename: "answer.pdf",
		},
	); !errors.Is(err, downloadFailure) {
		t.Fatalf("兼容入口应让附件下载失败，实际为 %v", err)
	}
	if _, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: "ai-images/2026/09/internal.jpg",
			Expires:   time.Minute,
		},
	); !errors.Is(err, internalFailure) {
		t.Fatalf("兼容入口不得覆盖内部读取故障：%v", err)
	}
}

// TestFakeObjectStorage_PresignCallsReturnCopies 覆盖调用记录返回副本：
// 外部修改返回值不得影响内部状态。
func TestFakeObjectStorage_PresignCallsReturnCopies(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	ctx := context.Background()

	if _, err := store.PresignPreview(
		ctx,
		storage.PresignPreviewInput{
			ObjectKey:       "ai-images/original.jpg",
			Expires:         time.Minute,
			DisplayFilename: "original.jpg",
			ContentType:     "image/png",
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PresignInternalRead(
		ctx,
		storage.PresignInternalReadInput{
			ObjectKey: "ai-images/original.jpg",
			Expires:   time.Minute,
		},
	); err != nil {
		t.Fatal(err)
	}

	previewCalls := store.PresignPreviewCalls()
	previewCalls[0].ObjectKey = "mutated"
	previewCalls[0].ContentType = "text/html"
	previewCalls = append(
		previewCalls,
		storagetest.PresignPreviewCall{},
	)

	internalCalls := store.PresignInternalReadCalls()
	internalCalls[0].ObjectKey = "mutated"
	internalCalls = append(
		internalCalls,
		storagetest.PresignInternalReadCall{},
	)

	if len(store.PresignCalls()) != 0 {
		t.Fatal("未调用附件下载时不应有记录")
	}

	freshPreview := store.PresignPreviewCalls()
	if len(freshPreview) != 1 ||
		freshPreview[0].ObjectKey != "ai-images/original.jpg" ||
		freshPreview[0].ContentType != "image/png" {

		t.Fatalf(
			"预览记录返回副本被外部修改影响了内部状态：%+v",
			freshPreview,
		)
	}

	freshInternal := store.PresignInternalReadCalls()
	if len(freshInternal) != 1 ||
		freshInternal[0].ObjectKey != "ai-images/original.jpg" {

		t.Fatalf(
			"内部读取记录返回副本被外部修改影响了内部状态：%+v",
			freshInternal,
		)
	}
}

// TestFakeObjectStorage_ConcurrentPresign 覆盖三类签名并发调用；
// 配合 -race 运行时证明共享调用记录没有数据竞争。
func TestFakeObjectStorage_ConcurrentPresign(
	t *testing.T,
) {
	store := storagetest.NewFakeObjectStorage()
	const callCount = 20
	ctx := context.Background()
	var waitGroup sync.WaitGroup

	for i := 0; i < callCount; i++ {
		key := "concurrent/" + string(rune('a'+i))

		waitGroup.Add(3)

		go func(objectKey string) {
			defer waitGroup.Done()

			_, err := store.PresignDownload(
				ctx,
				storage.PresignDownloadInput{
					ObjectKey:        objectKey,
					Expires:          time.Minute,
					DownloadFilename: "answer.pdf",
				},
			)
			if err != nil {
				t.Errorf("并发附件下载签名失败：%v", err)
			}
		}(key)

		go func(objectKey string) {
			defer waitGroup.Done()

			_, err := store.PresignPreview(
				ctx,
				storage.PresignPreviewInput{
					ObjectKey:       objectKey,
					Expires:         time.Minute,
					DisplayFilename: "photo.jpg",
					ContentType:     "image/jpeg",
				},
			)
			if err != nil {
				t.Errorf("并发图片预览签名失败：%v", err)
			}
		}(key)

		go func(objectKey string) {
			defer waitGroup.Done()

			_, err := store.PresignInternalRead(
				ctx,
				storage.PresignInternalReadInput{
					ObjectKey: objectKey,
					Expires:   time.Minute,
				},
			)
			if err != nil {
				t.Errorf("并发内部读取签名失败：%v", err)
			}
		}(key)
	}

	waitGroup.Wait()

	if len(store.PresignDownloadCalls()) != callCount ||
		len(store.PresignPreviewCalls()) != callCount ||
		len(store.PresignInternalReadCalls()) != callCount {

		t.Fatalf(
			"并发记录数量不正确：%d / %d / %d",
			len(store.PresignDownloadCalls()),
			len(store.PresignPreviewCalls()),
			len(store.PresignInternalReadCalls()),
		)
	}
}
