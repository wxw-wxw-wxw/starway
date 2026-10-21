package model

import "time"

// AI 图片的生命周期状态，与迁移中 ai_images.status 的取值一一对应。
const (
	// AIImageStatusReady 表示对象已存储、可以被消息引用。
	AIImageStatusReady = "ready"

	// AIImageStatusDeletePending 表示已进入延迟删除，等待清理。
	AIImageStatusDeletePending = "delete_pending"

	// AIImageStatusDeleting 表示清理方已持有租约、正在删除对象。
	AIImageStatusDeleting = "deleting"

	// AIImageStatusDeleted 表示对象已物理删除，行只作为墓碑保留。
	AIImageStatusDeleted = "deleted"
)

// AIImage 表示一张用户图片的持久化事实，字段与迁移字段一一对应。
//
// 只表达数据库能够表达的内容：文件元数据、生命周期状态与清理租约。
// 不含面向 HTTP 的 JSON 标签，也不在模型层暴露安全响应契约；原图对象
// 物理删除后对象键可以被清空，行本身继续作为上传幂等与消息历史的依据。
type AIImage struct {
	ID string

	UserID string

	// UploadRequestID 是同一用户的上传幂等键，进入墓碑后仍然保留。
	UploadRequestID string

	// ObjectKey 在图片进入最终 deleted 后可被清空。
	ObjectKey *string

	OriginalFilename string

	// MIMEType 只允许 image/jpeg、image/png、image/webp。
	MIMEType string

	SizeBytes int64

	Width int

	Height int

	// SHA256 是内容的原始 32 字节摘要。
	SHA256 []byte

	Status string

	// LastEffectiveBoundAt 是最后一次有效绑定的时间。
	LastEffectiveBoundAt *time.Time

	ExpiresAt time.Time

	// DeleteAfter 是延迟删除的计划删除时间。
	DeleteAfter *time.Time

	// DeleteReason 非空表示该行已进入删除流程。
	DeleteReason *string

	CleanupAttemptCount int

	// CleanupLeaseUntil 非空表示清理方已领取并持有租约。
	CleanupLeaseUntil *time.Time

	// NextCleanupAt 非空表示记录正在等待下一次清理。
	NextCleanupAt *time.Time

	CreatedAt time.Time

	UpdatedAt time.Time

	// DeletedAt 非空当且仅当状态为 deleted。
	DeletedAt *time.Time

	Version int
}

// MessageImage 表示一条用户消息与一张图片的有序引用关系。
//
// 消息删除只删除引用关系，图片行本身继续保留。
type MessageImage struct {
	MessageID string

	ImageID string

	// Ordinal 只能是 1、2、3，由数据库约束保证一条消息最多三张图片。
	Ordinal int

	CreatedAt time.Time
}
