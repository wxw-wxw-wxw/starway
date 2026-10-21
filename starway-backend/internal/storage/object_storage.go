package storage

import (
	"context" // 传递对象存储请求的取消信号和超时。
	"errors"  // 定义可由业务层识别的对象存储错误。
	"io"      // 以数据流方式上传文件，避免整文件进入内存。
	"time"    // 表示对象修改时间和预签名地址有效期。
)

var (
	// ErrObjectNotFound 表示对象存储中不存在指定对象。
	ErrObjectNotFound = errors.New(
		"object not found",
	)

	// ErrStorageUnavailable 表示对象存储暂时无法完成请求。
	ErrStorageUnavailable = errors.New(
		"object storage unavailable",
	)

	// ErrInvalidObjectInput 表示对象键、大小或内容类型等参数不合法。
	ErrInvalidObjectInput = errors.New(
		"invalid object storage input",
	)
)

// PutObjectInput 表示流式上传一个对象所需的数据。
type PutObjectInput struct {
	ObjectKey string

	Reader io.Reader

	SizeBytes int64

	ContentType string
}

// StoredObject 表示一次成功上传的对象结果。
type StoredObject struct {
	ObjectKey string

	SizeBytes int64

	ETag string
}

// ObjectInfo 表示对象存储中的对象状态。
type ObjectInfo struct {
	ObjectKey string

	SizeBytes int64

	ETag string

	ContentType string

	LastModified time.Time
}

// ListObjectsInput 表示按对象键前缀列出对象所需的数据。
type ListObjectsInput struct {
	Prefix string
}

// PresignDownloadInput 表示生成临时下载地址所需的数据。
type PresignDownloadInput struct {
	ObjectKey string

	Expires time.Duration

	DownloadFilename string
}

// PresignPreviewInput 表示生成浏览器内联图片预览地址所需的数据。
type PresignPreviewInput struct {
	ObjectKey string

	Expires time.Duration

	DisplayFilename string

	ContentType string
}

// PresignInternalReadInput 表示生成内部读取地址所需的数据。
//
// 内部读取只用于服务端组件短时取回对象原始字节，因此没有展示文件名和响应头
// 覆盖字段：调用方无法借它注入任意响应头。
type PresignInternalReadInput struct {
	ObjectKey string

	Expires time.Duration
}

// ObjectStorage 定义提交附件和 AI 图片需要的对象存储能力。
// 业务层只依赖本接口，不直接依赖具体的 S3 或 MinIO 客户端。
type ObjectStorage interface {
	Put(
		ctx context.Context,
		input PutObjectInput,
	) (*StoredObject, error)

	Delete(
		ctx context.Context,
		objectKey string,
	) error

	Stat(
		ctx context.Context,
		objectKey string,
	) (*ObjectInfo, error)

	PresignDownload(
		ctx context.Context,
		input PresignDownloadInput,
	) (string, error)

	PresignPreview(
		ctx context.Context,
		input PresignPreviewInput,
	) (string, error)

	PresignInternalRead(
		ctx context.Context,
		input PresignInternalReadInput,
	) (string, error)
}

// ObjectLister 定义孤儿对象清理需要的对象枚举能力。
// 它与常规上传下载接口分离，避免不需要扫描能力的实现被迫依赖它。
type ObjectLister interface {
	List(
		ctx context.Context,
		input ListObjectsInput,
	) ([]ObjectInfo, error)
}
