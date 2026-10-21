// Package storagetest 提供不访问网络的对象存储测试替身。
package storagetest

import (
	"context"       // 与正式对象存储接口保持相同的请求上下文。
	"crypto/sha256" // 为模拟上传生成稳定 ETag。
	"encoding/hex"  // 将 ETag 摘要转换为十六进制字符串。
	"errors"        // 为未指定的注入失败提供默认错误。
	"io"            // 读取测试输入数据流。
	"net/url"       // 安全编码模拟预签名地址的查询参数。
	"sort"          // 让模拟列举结果按对象键稳定排序。
	"strings"       // 校验对象键、内容类型和下载文件名。
	"sync"          // 保护对象和调用记录，支持并发测试。
	"time"          // 记录模拟对象修改时间和签名有效期。

	"github.com/wxw-wxw-wxw/starway/internal/storage" // 实现正式对象存储接口及数据结构。
)

// PutCall 记录一次模拟上传调用。
type PutCall struct {
	ObjectKey string

	SizeBytes int64

	ContentType string
}

// PresignCall 记录一次模拟附件下载预签名调用。
type PresignCall struct {
	ObjectKey string

	Expires time.Duration

	DownloadFilename string
}

// PresignPreviewCall 记录一次模拟图片预览预签名调用。
type PresignPreviewCall struct {
	ObjectKey string

	Expires time.Duration

	DisplayFilename string

	ContentType string
}

// PresignInternalReadCall 记录一次模拟内部读取预签名调用。
type PresignInternalReadCall struct {
	ObjectKey string

	Expires time.Duration
}

type fakeObject struct {
	data []byte

	info storage.ObjectInfo
}

// FakeObjectStorage 是并发安全、支持失败注入的内存模拟存储。
type FakeObjectStorage struct {
	mu sync.Mutex

	objects map[string]fakeObject

	putCalls []PutCall

	deleteCalls []string

	statCalls []string

	listCalls []string

	presignDownloadCalls []PresignCall

	presignPreviewCalls []PresignPreviewCall

	presignInternalReadCalls []PresignInternalReadCall

	putFailureCall int

	putFailure error

	deleteFailure error

	statFailure error

	listFailure error

	presignDownloadFailure error

	presignPreviewFailure error

	presignInternalReadFailure error
}

// NewFakeObjectStorage 创建一个空的对象存储测试替身。
func NewFakeObjectStorage() *FakeObjectStorage {
	return &FakeObjectStorage{
		objects: make(map[string]fakeObject),
	}
}

// Put 将数据流保存到内存，并记录调用参数。
func (f *FakeObjectStorage) Put(
	ctx context.Context,
	input storage.PutObjectInput,
) (*storage.StoredObject, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.ObjectKey) == "" ||
		input.Reader == nil ||
		input.SizeBytes < 0 ||
		strings.TrimSpace(input.ContentType) == "" {
		return nil, storage.ErrInvalidObjectInput
	}

	f.mu.Lock()
	f.putCalls = append(
		f.putCalls,
		PutCall{
			ObjectKey:   input.ObjectKey,
			SizeBytes:   input.SizeBytes,
			ContentType: input.ContentType,
		},
	)
	callNumber := len(f.putCalls)
	failureCall := f.putFailureCall
	failure := f.putFailure
	f.mu.Unlock()

	if failureCall > 0 && callNumber == failureCall {
		if failure == nil {
			failure = storage.ErrStorageUnavailable
		}
		return nil, failure
	}

	data, err := io.ReadAll(input.Reader)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != input.SizeBytes {
		return nil, storage.ErrInvalidObjectInput
	}

	sum := sha256.Sum256(data)
	etag := hex.EncodeToString(sum[:])
	now := time.Now().UTC()
	storedData := append([]byte(nil), data...)

	f.mu.Lock()
	f.objects[input.ObjectKey] = fakeObject{
		data: storedData,
		info: storage.ObjectInfo{
			ObjectKey:    input.ObjectKey,
			SizeBytes:    input.SizeBytes,
			ETag:         etag,
			ContentType:  input.ContentType,
			LastModified: now,
		},
	}
	f.mu.Unlock()

	return &storage.StoredObject{
		ObjectKey: input.ObjectKey,
		SizeBytes: input.SizeBytes,
		ETag:      etag,
	}, nil
}

// Delete 删除模拟对象；对象不存在时保持幂等成功。
func (f *FakeObjectStorage) Delete(
	ctx context.Context,
	objectKey string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(objectKey) == "" {
		return storage.ErrInvalidObjectInput
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleteCalls = append(f.deleteCalls, objectKey)
	if f.deleteFailure != nil {
		return f.deleteFailure
	}

	delete(f.objects, objectKey)
	return nil
}

// Stat 查询模拟对象状态。
func (f *FakeObjectStorage) Stat(
	ctx context.Context,
	objectKey string,
) (*storage.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(objectKey) == "" {
		return nil, storage.ErrInvalidObjectInput
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.statCalls = append(f.statCalls, objectKey)
	if f.statFailure != nil {
		return nil, f.statFailure
	}

	object, exists := f.objects[objectKey]
	if !exists {
		return nil, storage.ErrObjectNotFound
	}

	info := object.info
	return &info, nil
}

// List 返回指定前缀下的模拟对象，并按对象键稳定排序。
func (f *FakeObjectStorage) List(
	ctx context.Context,
	input storage.ListObjectsInput,
) ([]storage.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Prefix) == "" {
		return nil, storage.ErrInvalidObjectInput
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.listCalls = append(f.listCalls, input.Prefix)
	if f.listFailure != nil {
		return nil, f.listFailure
	}

	objects := make([]storage.ObjectInfo, 0)
	for objectKey, object := range f.objects {
		if !strings.HasPrefix(objectKey, input.Prefix) {
			continue
		}

		objects = append(objects, object.info)
	}
	sort.Slice(objects, func(left int, right int) bool {
		return objects[left].ObjectKey < objects[right].ObjectKey
	})

	return objects, nil
}

// PresignDownload 生成只供测试断言使用的稳定 HTTPS 地址。
func (f *FakeObjectStorage) PresignDownload(
	ctx context.Context,
	input storage.PresignDownloadInput,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(input.ObjectKey) == "" ||
		input.Expires <= 0 ||
		strings.TrimSpace(input.DownloadFilename) == "" {
		return "", storage.ErrInvalidObjectInput
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.presignDownloadCalls = append(
		f.presignDownloadCalls,
		PresignCall{
			ObjectKey:        input.ObjectKey,
			Expires:          input.Expires,
			DownloadFilename: input.DownloadFilename,
		},
	)
	if f.presignDownloadFailure != nil {
		return "", f.presignDownloadFailure
	}

	values := url.Values{}
	values.Set("expires", input.Expires.String())
	values.Set("filename", input.DownloadFilename)
	values.Set("key", input.ObjectKey)

	return "https://storage.test/download?" + values.Encode(), nil
}

// PresignPreview 生成只供测试断言使用的稳定预览地址。
//
// 入参校验与正式实现保持一致：只接受 image/jpeg、image/png、image/webp，
// 其余类型返回 storage.ErrInvalidObjectInput 且不记录调用。假存储若放宽
// 这一步，业务层用假存储测试时就会把生产必然拒绝的类型当成通过。
func (f *FakeObjectStorage) PresignPreview(
	ctx context.Context,
	input storage.PresignPreviewInput,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(input.ObjectKey) == "" ||
		input.Expires <= 0 ||
		strings.TrimSpace(input.DisplayFilename) == "" ||
		strings.ContainsAny(input.DisplayFilename, "\r\n") ||
		!isSupportedPreviewContentType(input.ContentType) {
		return "", storage.ErrInvalidObjectInput
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.presignPreviewCalls = append(
		f.presignPreviewCalls,
		PresignPreviewCall{
			ObjectKey:       input.ObjectKey,
			Expires:         input.Expires,
			DisplayFilename: input.DisplayFilename,
			ContentType:     input.ContentType,
		},
	)
	if f.presignPreviewFailure != nil {
		return "", f.presignPreviewFailure
	}

	values := url.Values{}
	values.Set("content_type", input.ContentType)
	values.Set("expires", input.Expires.String())
	values.Set("filename", input.DisplayFilename)
	values.Set("key", input.ObjectKey)

	return "https://storage.test/preview?" + values.Encode(), nil
}

// isSupportedPreviewContentType 复刻正式实现的图片响应类型允许列表。
//
// 与 s3.go 的 isSupportedImageResponseMIME 保持一致；两处都不可导出，
// 由 object_storage_test.go 的三类型通过/两类拒绝用例把两者钉在一起，
// 一旦漂移就会有用例失败。
func isSupportedPreviewContentType(contentType string) bool {
	switch contentType {
	case "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}

// PresignInternalRead 生成只供测试断言使用的稳定内部读取地址。
func (f *FakeObjectStorage) PresignInternalRead(
	ctx context.Context,
	input storage.PresignInternalReadInput,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(input.ObjectKey) == "" || input.Expires <= 0 {
		return "", storage.ErrInvalidObjectInput
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.presignInternalReadCalls = append(
		f.presignInternalReadCalls,
		PresignInternalReadCall{
			ObjectKey: input.ObjectKey,
			Expires:   input.Expires,
		},
	)
	if f.presignInternalReadFailure != nil {
		return "", f.presignInternalReadFailure
	}

	values := url.Values{}
	values.Set("expires", input.Expires.String())
	values.Set("key", input.ObjectKey)

	return "https://storage.internal/read?" + values.Encode(), nil
}

// FailPutAt 设置指定序号的上传调用失败，序号从 1 开始。
func (f *FakeObjectStorage) FailPutAt(
	callNumber int,
	err error,
) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.putFailureCall = callNumber
	f.putFailure = err
}

// SetDeleteFailure 设置所有删除调用返回的错误。
func (f *FakeObjectStorage) SetDeleteFailure(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.deleteFailure = err
}

// SetStatFailure 设置所有对象检查调用返回的错误。
func (f *FakeObjectStorage) SetStatFailure(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.statFailure = err
}

// SetListFailure 设置所有对象列举调用返回的错误。
func (f *FakeObjectStorage) SetListFailure(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.listFailure = err
}

// SetPresignDownloadFailure 设置附件下载签名调用返回的错误。
func (f *FakeObjectStorage) SetPresignDownloadFailure(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.presignDownloadFailure = err
}

// SetPresignPreviewFailure 设置图片预览签名调用返回的错误。
func (f *FakeObjectStorage) SetPresignPreviewFailure(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.presignPreviewFailure = err
}

// SetPresignInternalReadFailure 设置内部读取签名调用返回的错误。
func (f *FakeObjectStorage) SetPresignInternalReadFailure(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.presignInternalReadFailure = err
}

// SetPresignFailure 保留为附件下载签名的兼容入口；新测试请使用全名方法。
func (f *FakeObjectStorage) SetPresignFailure(err error) {
	f.SetPresignDownloadFailure(err)
}

// SeedObject 直接放入一个模拟对象，便于下载测试准备数据。
func (f *FakeObjectStorage) SeedObject(
	objectKey string,
	data []byte,
	contentType string,
) {
	f.SeedObjectAt(
		objectKey,
		data,
		contentType,
		time.Now().UTC(),
	)
}

// SeedObjectAt 直接放入一个带指定修改时间的模拟对象。
func (f *FakeObjectStorage) SeedObjectAt(
	objectKey string,
	data []byte,
	contentType string,
	lastModified time.Time,
) {
	f.mu.Lock()
	defer f.mu.Unlock()

	storedData := append([]byte(nil), data...)
	sum := sha256.Sum256(storedData)
	f.objects[objectKey] = fakeObject{
		data: storedData,
		info: storage.ObjectInfo{
			ObjectKey:    objectKey,
			SizeBytes:    int64(len(storedData)),
			ETag:         hex.EncodeToString(sum[:]),
			ContentType:  contentType,
			LastModified: lastModified,
		},
	}
}

// Object 返回模拟对象内容的副本。
func (f *FakeObjectStorage) Object(
	objectKey string,
) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	object, exists := f.objects[objectKey]
	if !exists {
		return nil, false
	}

	return append([]byte(nil), object.data...), true
}

// PutCalls 返回上传调用记录的副本。
func (f *FakeObjectStorage) PutCalls() []PutCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]PutCall(nil), f.putCalls...)
}

// DeleteCalls 返回删除调用记录的副本。
func (f *FakeObjectStorage) DeleteCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.deleteCalls...)
}

// StatCalls 返回对象检查调用记录的副本。
func (f *FakeObjectStorage) StatCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.statCalls...)
}

// ListCalls 返回对象列举前缀记录的副本。
func (f *FakeObjectStorage) ListCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.listCalls...)
}

// PresignDownloadCalls 返回附件下载签名调用记录的副本。
func (f *FakeObjectStorage) PresignDownloadCalls() []PresignCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]PresignCall(nil), f.presignDownloadCalls...)
}

// PresignPreviewCalls 返回图片预览签名调用记录的副本。
func (f *FakeObjectStorage) PresignPreviewCalls() []PresignPreviewCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append(
		[]PresignPreviewCall(nil),
		f.presignPreviewCalls...,
	)
}

// PresignInternalReadCalls 返回内部读取签名调用记录的副本。
func (f *FakeObjectStorage) PresignInternalReadCalls() []PresignInternalReadCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append(
		[]PresignInternalReadCall(nil),
		f.presignInternalReadCalls...,
	)
}

// PresignCalls 返回附件下载签名调用记录的副本。
//
// 保留旧名称作为兼容入口，避免既有提交附件测试被迫改动；
// 新测试请使用 PresignDownloadCalls。
func (f *FakeObjectStorage) PresignCalls() []PresignCall {
	return f.PresignDownloadCalls()
}

// DefaultFailure 返回模拟测试可以复用的存储不可用错误。
func DefaultFailure() error {
	return errors.New("simulated object storage failure")
}
