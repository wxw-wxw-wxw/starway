package repository

import (
	"context"      // 传递数据库请求的取消信号和超时。
	"strings"      // 按原始值拒绝含 NUL 字节的对象键。
	"time"         // 返回数据库观察时间。
	"unicode/utf8" // 按字符数限制对象键长度，与迁移里的 char_length 口径一致。
)

// aiImageOrphanExistsQuery 按原始值精确判断对象键是否仍有图片记录。
//
// 不过滤 ready、delete_pending、deleting 等任何状态：只要该对象键在图片记录中
// 存在，就不属于孤儿。deleted 墓碑在完成删除时已清空 object_key，不会命中；
// 查询只读取存在性，不写状态、不加锁。
const aiImageOrphanExistsQuery = `
	SELECT EXISTS (
		SELECT 1
		FROM ai_images
		WHERE object_key = $1
	)`

// GetOrphanScanTime 读取一次数据库观察时间，供孤儿扫描计算年龄截止点。
//
// 复用与到期清理相同的 clock_timestamp() 口径：多实例时钟有偏差，只有数据库
// 时间可以作为“对象是否已满宽限期”的唯一权威。
func (r *AIImageRepository) GetOrphanScanTime(
	ctx context.Context,
) (time.Time, error) {
	var observedAt time.Time

	err := r.db.QueryRow(ctx, aiImageObserveTimeQuery).Scan(&observedAt)
	if err != nil {
		return time.Time{}, err
	}

	return observedAt, nil
}

// ExistsByObjectKey 按原始值精确查询 ai_images.object_key 是否存在。
//
// 返回语义与调用方的判断顺序是冻结的：
//
//   - 非法输入 → (false, ErrInvalidAIImageInput)，在访问数据库之前拒绝；
//   - 数据库故障 → (false, 非空错误)，绝不把查询失败伪装成“无记录”；
//   - 只有查询成功且确实不存在，才返回 (false, nil)；
//   - 命中 → (true, nil)。
//
// 调用方必须先检查错误，再判断存在性。
//
// 查询使用调用方给出的原始字节：不裁剪首尾空白、不改大小写、不重新编码，
// 也不从文件名猜测图片编号；对象键因随机段碰撞或被复制而产生歧义时，宁可
// 判定为存在（保留对象），不允许误删。
func (r *AIImageRepository) ExistsByObjectKey(
	ctx context.Context,
	objectKey string,
) (bool, error) {
	if !validAIImageOrphanObjectKey(objectKey) {
		return false, ErrInvalidAIImageInput
	}

	var exists bool

	err := r.db.QueryRow(ctx, aiImageOrphanExistsQuery, objectKey).Scan(&exists)
	if err != nil {
		return false, err
	}

	return exists, nil
}

// validAIImageOrphanObjectKey 校验对象键在访问数据库之前是否可接受。
//
// 上界与迁移里 object_key 的 varchar(512) 同口径，按字符数而不是字节数计算；
// PostgreSQL 的 text 不接受 NUL 字节，含 NUL 的输入会直接变成驱动错误，因此
// 提前拒绝。校验只拒绝明显非法的值，不改写其余内容。
func validAIImageOrphanObjectKey(objectKey string) bool {
	if objectKey == "" {
		return false
	}

	if utf8.RuneCountInString(objectKey) > aiImageObjectKeyMaxLength {
		return false
	}

	return strings.IndexByte(objectKey, 0) < 0
}
