package storage

import (
	"context"     // 传递存储探测和对象操作的取消信号。
	"errors"      // 判断存储不可用、对象不存在和超时错误。
	"sync/atomic" // 并发安全地保存最新对象存储可用状态。
)

// BucketObjectStorage 是支持启动探测的完整对象存储。
type BucketObjectStorage interface {
	ObjectStorage
	ObjectLister

	CheckBucket(ctx context.Context) error
}

// HealthTrackedObjectStorage 在不阻断业务调用的情况下记录存储可用状态。
type HealthTrackedObjectStorage struct {
	store BucketObjectStorage

	available atomic.Bool
}

// NewHealthTrackedObjectStorage 创建初始状态为不可用的健康跟踪装饰器。
// 第一次存储桶探测或成功对象操作后，状态会更新为可用。
func NewHealthTrackedObjectStorage(
	store BucketObjectStorage,
) *HealthTrackedObjectStorage {
	return &HealthTrackedObjectStorage{store: store}
}

// Available 返回最近一次有效探测或对象操作观察到的存储状态。
func (s *HealthTrackedObjectStorage) Available() bool {
	return s.available.Load()
}

// CheckBucket 探测存储桶，并更新可用状态。
func (s *HealthTrackedObjectStorage) CheckBucket(
	ctx context.Context,
) error {
	err := s.store.CheckBucket(ctx)
	s.available.Store(err == nil)
	return err
}

// Put 调用实际存储，并根据网络结果更新健康状态。
func (s *HealthTrackedObjectStorage) Put(
	ctx context.Context,
	input PutObjectInput,
) (*StoredObject, error) {
	result, err := s.store.Put(ctx, input)
	s.recordOperation(err)
	return result, err
}

// Delete 调用实际存储，并根据网络结果更新健康状态。
func (s *HealthTrackedObjectStorage) Delete(
	ctx context.Context,
	objectKey string,
) error {
	err := s.store.Delete(ctx, objectKey)
	s.recordOperation(err)
	return err
}

// Stat 调用实际存储，并根据网络结果更新健康状态。
func (s *HealthTrackedObjectStorage) Stat(
	ctx context.Context,
	objectKey string,
) (*ObjectInfo, error) {
	result, err := s.store.Stat(ctx, objectKey)
	s.recordOperation(err)
	return result, err
}

// List 调用实际存储列举对象，并根据网络结果更新健康状态。
func (s *HealthTrackedObjectStorage) List(
	ctx context.Context,
	input ListObjectsInput,
) ([]ObjectInfo, error) {
	result, err := s.store.List(ctx, input)
	s.recordOperation(err)
	return result, err
}

// PresignDownload 生成下载地址；该操作可能不访问网络，因此不改变健康状态。
func (s *HealthTrackedObjectStorage) PresignDownload(
	ctx context.Context,
	input PresignDownloadInput,
) (string, error) {
	return s.store.PresignDownload(ctx, input)
}

// PresignPreview 生成预览地址；本地签名不访问网络，因此不改变健康状态。
func (s *HealthTrackedObjectStorage) PresignPreview(
	ctx context.Context,
	input PresignPreviewInput,
) (string, error) {
	return s.store.PresignPreview(ctx, input)
}

// PresignInternalRead 生成内部读取地址；本地签名不改变健康状态。
func (s *HealthTrackedObjectStorage) PresignInternalRead(
	ctx context.Context,
	input PresignInternalReadInput,
) (string, error) {
	return s.store.PresignInternalRead(ctx, input)
}

func (s *HealthTrackedObjectStorage) recordOperation(err error) {
	switch {
	case err == nil, errors.Is(err, ErrObjectNotFound):
		s.available.Store(true)

	case errors.Is(err, ErrStorageUnavailable),
		errors.Is(err, context.DeadlineExceeded):
		s.available.Store(false)
	}
}
