package storage

import (
	"context" // 传递 S3 请求的取消信号和超时。
	"errors"  // 保留上下文错误并识别统一存储错误。
	"fmt"     // 包装 SDK 错误，同时保留错误类型。
	"mime"    // 安全生成附件下载的 Content-Disposition。
	"net/url" // 传递 S3 响应头覆盖参数。
	"strings" // 校验对象键、内容类型和下载文件名。

	"github.com/minio/minio-go/v7"                 // 调用 S3 兼容对象存储 API。
	"github.com/minio/minio-go/v7/pkg/credentials" // 创建静态 V4 签名凭证。
	"github.com/minio/minio-go/v7/pkg/s3utils"     // 校验 S3 Bucket 名称。
)

// S3Config 表示创建 S3 兼容对象存储所需的配置。
type S3Config struct {
	Endpoint string

	PublicEndpoint string

	AccessKey string

	SecretKey string

	Bucket string

	Region string

	UseSSL bool

	PublicUseSSL bool
}

// S3ObjectStorage 使用私有 Bucket 保存提交附件。
type S3ObjectStorage struct {
	client *minio.Client

	publicClient *minio.Client

	bucket string
}

// NewS3ObjectStorage 创建内部操作客户端和公共地址签名客户端。
// 本函数不连接外部服务，也不会自动创建 Bucket。
func NewS3ObjectStorage(
	config S3Config,
) (*S3ObjectStorage, error) {
	if strings.TrimSpace(config.Endpoint) == "" ||
		strings.TrimSpace(config.PublicEndpoint) == "" ||
		strings.TrimSpace(config.AccessKey) == "" ||
		strings.TrimSpace(config.SecretKey) == "" ||
		strings.TrimSpace(config.Region) == "" {
		return nil, ErrInvalidObjectInput
	}
	if !isValidS3Endpoint(config.Endpoint) ||
		!isValidS3Endpoint(config.PublicEndpoint) {
		return nil, fmt.Errorf(
			"%w: endpoint must contain only host and optional port",
			ErrInvalidObjectInput,
		)
	}
	if err := s3utils.CheckValidBucketNameStrict(config.Bucket); err != nil {
		return nil, fmt.Errorf(
			"%w: invalid bucket name",
			ErrInvalidObjectInput,
		)
	}

	credentialsProvider := credentials.NewStaticV4(
		config.AccessKey,
		config.SecretKey,
		"",
	)

	client, err := minio.New(
		config.Endpoint,
		&minio.Options{
			Creds:  credentialsProvider,
			Secure: config.UseSSL,
			Region: config.Region,
		},
	)
	if err != nil {
		return nil, fmt.Errorf(
			"%w: invalid internal endpoint",
			ErrInvalidObjectInput,
		)
	}

	publicClient, err := minio.New(
		config.PublicEndpoint,
		&minio.Options{
			Creds:  credentialsProvider,
			Secure: config.PublicUseSSL,
			Region: config.Region,
		},
	)
	if err != nil {
		return nil, fmt.Errorf(
			"%w: invalid public endpoint",
			ErrInvalidObjectInput,
		)
	}

	return &S3ObjectStorage{
		client:       client,
		publicClient: publicClient,
		bucket:       config.Bucket,
	}, nil
}

// isValidS3Endpoint 防止适配器绕过配置层时接受带协议或路径的地址。
func isValidS3Endpoint(endpoint string) bool {
	return !strings.Contains(endpoint, "://") &&
		!strings.ContainsAny(endpoint, "/?#")
}

// CheckBucket 确认配置的私有 Bucket 已由运维或开发环境预先创建。
func (s *S3ObjectStorage) CheckBucket(
	ctx context.Context,
) error {
	exists, err := s.client.BucketExists(
		ctx,
		s.bucket,
	)
	if err != nil {
		return normalizeS3Error(err)
	}
	if !exists {
		return fmt.Errorf(
			"%w: configured bucket does not exist",
			ErrStorageUnavailable,
		)
	}

	return nil
}

// Put 流式上传一个对象。
func (s *S3ObjectStorage) Put(
	ctx context.Context,
	input PutObjectInput,
) (*StoredObject, error) {
	if strings.TrimSpace(input.ObjectKey) == "" ||
		input.Reader == nil ||
		input.SizeBytes < 0 ||
		strings.TrimSpace(input.ContentType) == "" {
		return nil, ErrInvalidObjectInput
	}

	uploadInfo, err := s.client.PutObject(
		ctx,
		s.bucket,
		input.ObjectKey,
		input.Reader,
		input.SizeBytes,
		minio.PutObjectOptions{
			ContentType: input.ContentType,
		},
	)
	if err != nil {
		return nil, normalizeS3Error(err)
	}

	return &StoredObject{
		ObjectKey: uploadInfo.Key,
		SizeBytes: uploadInfo.Size,
		ETag:      uploadInfo.ETag,
	}, nil
}

// Delete 删除对象；S3 对不存在对象的删除保持幂等。
func (s *S3ObjectStorage) Delete(
	ctx context.Context,
	objectKey string,
) error {
	if strings.TrimSpace(objectKey) == "" {
		return ErrInvalidObjectInput
	}

	err := s.client.RemoveObject(
		ctx,
		s.bucket,
		objectKey,
		minio.RemoveObjectOptions{},
	)
	if err != nil {
		return normalizeS3Error(err)
	}

	return nil
}

// Stat 检查对象是否存在并返回元数据。
func (s *S3ObjectStorage) Stat(
	ctx context.Context,
	objectKey string,
) (*ObjectInfo, error) {
	if strings.TrimSpace(objectKey) == "" {
		return nil, ErrInvalidObjectInput
	}

	info, err := s.client.StatObject(
		ctx,
		s.bucket,
		objectKey,
		minio.StatObjectOptions{},
	)
	if err != nil {
		return nil, normalizeS3Error(err)
	}

	return &ObjectInfo{
		ObjectKey:    info.Key,
		SizeBytes:    info.Size,
		ETag:         info.ETag,
		ContentType:  info.ContentType,
		LastModified: info.LastModified,
	}, nil
}

// List 递归列出指定前缀下的全部对象及其修改时间。
func (s *S3ObjectStorage) List(
	ctx context.Context,
	input ListObjectsInput,
) ([]ObjectInfo, error) {
	if strings.TrimSpace(input.Prefix) == "" {
		return nil, ErrInvalidObjectInput
	}

	objects := make([]ObjectInfo, 0)
	for object := range s.client.ListObjects(
		ctx,
		s.bucket,
		minio.ListObjectsOptions{
			Prefix:    input.Prefix,
			Recursive: true,
		},
	) {
		if object.Err != nil {
			return nil, normalizeS3Error(object.Err)
		}

		objects = append(
			objects,
			ObjectInfo{
				ObjectKey:    object.Key,
				SizeBytes:    object.Size,
				ETag:         object.ETag,
				LastModified: object.LastModified,
			},
		)
	}

	return objects, nil
}

// PresignDownload 使用公共地址生成短期下载链接。
func (s *S3ObjectStorage) PresignDownload(
	ctx context.Context,
	input PresignDownloadInput,
) (string, error) {
	if strings.TrimSpace(input.ObjectKey) == "" ||
		input.Expires <= 0 ||
		strings.TrimSpace(input.DownloadFilename) == "" ||
		strings.ContainsAny(input.DownloadFilename, "\r\n") {
		return "", ErrInvalidObjectInput
	}

	disposition := mime.FormatMediaType(
		"attachment",
		map[string]string{
			"filename": input.DownloadFilename,
		},
	)
	if disposition == "" {
		return "", ErrInvalidObjectInput
	}

	parameters := url.Values{}
	parameters.Set(
		"response-content-disposition",
		disposition,
	)

	signedURL, err := s.publicClient.PresignedGetObject(
		ctx,
		s.bucket,
		input.ObjectKey,
		input.Expires,
		parameters,
	)
	if err != nil {
		return "", normalizeS3Error(err)
	}

	return signedURL.String(), nil
}

// PresignPreview 使用公共地址生成浏览器内联预览图片的短期链接。
//
// 与附件下载的差别有两点：Content-Disposition 固定为 inline，且显式覆盖
// response-content-type。覆盖类型是必要的——对象存储回放的原始 Content-Type
// 若被写成 text/html，内联预览就会变成存储型 XSS 的载体。
func (s *S3ObjectStorage) PresignPreview(
	ctx context.Context,
	input PresignPreviewInput,
) (string, error) {
	if strings.TrimSpace(input.ObjectKey) == "" ||
		input.Expires <= 0 ||
		strings.TrimSpace(input.DisplayFilename) == "" ||
		strings.ContainsAny(input.DisplayFilename, "\r\n") ||
		!isSupportedImageResponseMIME(input.ContentType) {
		return "", ErrInvalidObjectInput
	}

	disposition := mime.FormatMediaType(
		"inline",
		map[string]string{
			"filename": input.DisplayFilename,
		},
	)
	if disposition == "" {
		return "", ErrInvalidObjectInput
	}

	parameters := url.Values{}
	parameters.Set(
		"response-content-disposition",
		disposition,
	)
	parameters.Set(
		"response-content-type",
		input.ContentType,
	)

	signedURL, err := s.publicClient.PresignedGetObject(
		ctx,
		s.bucket,
		input.ObjectKey,
		input.Expires,
		parameters,
	)
	if err != nil {
		// 不包装底层错误：SDK 的签名错误可能带上对象键、端点或凭据。
		return "", ErrStorageUnavailable
	}

	return signedURL.String(), nil
}

// PresignInternalRead 使用内部地址生成服务端组件短时读取图片的链接。
//
// 这里不传入任何响应头覆盖参数，调用方无法借它注入响应头；同时使用内部
// 客户端，Python 运行时只拿到短期签名地址，不接触长期 S3 凭据。
func (s *S3ObjectStorage) PresignInternalRead(
	ctx context.Context,
	input PresignInternalReadInput,
) (string, error) {
	if strings.TrimSpace(input.ObjectKey) == "" || input.Expires <= 0 {
		return "", ErrInvalidObjectInput
	}

	signedURL, err := s.client.PresignedGetObject(
		ctx,
		s.bucket,
		input.ObjectKey,
		input.Expires,
		nil,
	)
	if err != nil {
		// 与预览一致：只返回固定安全错误，不回显 SDK 细节。
		return "", ErrStorageUnavailable
	}

	return signedURL.String(), nil
}

// isSupportedImageResponseMIME 判断预览响应类型是否在允许列表内。
//
// 只允许浏览器按图片渲染、不会被当成可执行内容处理的三种类型，并严格精确
// 匹配：不做大小写或空白兼容，避免调用方以为被规范化了而传入非法类型。
func isSupportedImageResponseMIME(contentType string) bool {
	switch contentType {
	case "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}

// normalizeS3Error 将 SDK 错误转换为业务层可以稳定识别的错误。
func normalizeS3Error(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	response := minio.ToErrorResponse(err)
	switch response.Code {
	case "NoSuchKey", "NoSuchObject", "NotFound":
		return fmt.Errorf(
			"%w: %v",
			ErrObjectNotFound,
			err,
		)
	default:
		return fmt.Errorf(
			"%w: %v",
			ErrStorageUnavailable,
			err,
		)
	}
}
