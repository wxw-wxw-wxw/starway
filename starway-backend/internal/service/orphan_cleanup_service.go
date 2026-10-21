package service

import (
	"context" // 传递对象列举、数据库查询和删除操作的取消信号。
	"errors"  // 定义孤儿对象清理配置错误。
	"fmt"     // 包装清理阶段错误并保留原始错误类型。
	"strings" // 防御性确认待处理对象仍位于提交附件前缀下。
	"time"    // 计算对象进入安全清理窗口的截止时间。

	"github.com/wxw-wxw-wxw/starway/internal/storage" // 使用对象列举、删除及元数据结构。
)

const submissionObjectPrefix = "submissions/"

// ErrInvalidOrphanCleanupConfig 表示清理依赖或宽限期不合法。
var ErrInvalidOrphanCleanupConfig = errors.New(
	"invalid orphan cleanup configuration",
)

// OrphanObjectStore 定义孤儿对象清理需要的存储能力。
type OrphanObjectStore interface {
	storage.ObjectLister

	Delete(ctx context.Context, objectKey string) error
}

// SubmissionAttachmentReferenceReader 判断对象键是否仍被数据库引用。
type SubmissionAttachmentReferenceReader interface {
	ExistsByObjectKey(
		ctx context.Context,
		objectKey string,
	) (bool, error)
}

// OrphanCleanupResult 汇总一轮扫描和清理结果。
type OrphanCleanupResult struct {
	Scanned int

	Eligible int

	Referenced int

	RecentSkipped int

	Deleted int
}

// OrphanCleanupService 清理超过宽限期且没有附件元数据引用的提交对象。
type OrphanCleanupService struct {
	objectStore OrphanObjectStore

	attachmentReader SubmissionAttachmentReferenceReader

	gracePeriod time.Duration

	now func() time.Time
}

// NewOrphanCleanupService 创建孤儿对象清理服务。
func NewOrphanCleanupService(
	objectStore OrphanObjectStore,
	attachmentReader SubmissionAttachmentReferenceReader,
	gracePeriod time.Duration,
) (*OrphanCleanupService, error) {
	if objectStore == nil ||
		attachmentReader == nil ||
		gracePeriod <= 0 {
		return nil, ErrInvalidOrphanCleanupConfig
	}

	return &OrphanCleanupService{
		objectStore:      objectStore,
		attachmentReader: attachmentReader,
		gracePeriod:      gracePeriod,
		now:              time.Now,
	}, nil
}

// Cleanup 扫描提交前缀，并在所有数据库引用检查成功后删除孤儿对象。
// 先完成全部引用检查再开始删除，确保数据库查询失败时本轮不会删除任何对象。
func (s *OrphanCleanupService) Cleanup(
	ctx context.Context,
) (OrphanCleanupResult, error) {
	result := OrphanCleanupResult{}

	// 显式取消边界：列举、每次引用检查、进入删除阶段与每次删除之前都先检查上下文。
	// 取消后不再发起新的数据库或对象存储调用；已经发出的调用无法撤回，也不会回滚。
	if err := ctx.Err(); err != nil {
		return result, err
	}

	objects, err := s.objectStore.List(
		ctx,
		storage.ListObjectsInput{Prefix: submissionObjectPrefix},
	)
	if err != nil {
		return result, fmt.Errorf("list submission objects: %w", err)
	}

	cutoff := s.now().UTC().Add(-s.gracePeriod)
	orphanKeys := make([]string, 0)
	for _, object := range objects {
		result.Scanned++
		if !strings.HasPrefix(object.ObjectKey, submissionObjectPrefix) {
			continue
		}
		if object.LastModified.IsZero() ||
			!object.LastModified.Before(cutoff) {
			result.RecentSkipped++
			continue
		}

		result.Eligible++

		if err := ctx.Err(); err != nil {
			return result, err
		}

		exists, err := s.attachmentReader.ExistsByObjectKey(
			ctx,
			object.ObjectKey,
		)
		if err != nil {
			return result, fmt.Errorf("check attachment reference: %w", err)
		}
		if exists {
			result.Referenced++
			continue
		}

		orphanKeys = append(orphanKeys, object.ObjectKey)
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}

	for _, objectKey := range orphanKeys {
		if err := ctx.Err(); err != nil {
			return result, err
		}

		if err := s.objectStore.Delete(ctx, objectKey); err != nil {
			return result, fmt.Errorf("delete orphan object: %w", err)
		}
		result.Deleted++
	}

	return result, nil
}
