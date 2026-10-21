package repository

import (
	"context" // 传递取消信号并构造已取消的调用。
	"errors"  // 断言稳定哨兵与失败语义。
	"strings" // 构造超长与含 NUL 的对象键。
	"testing" // 编写和运行 Go 自动化测试。
	"time"    // 构造到期时间与租约。
)

// 本文件是任务 15 的孤儿扫描仓储测试（`TestAIImageOrphanRepository_` 前缀）。
//
// 只覆盖新增的两个只读方法：数据库观察时间与对象键存在性；完整生命周期矩阵
// 仍由任务 14 的测试文件负责。每个用例复用同包的隔离 schema 助手
// （createAICleanupEnv）：schema 只属于当前用例、search_path 不回退 public，
// 建立后立即 t.Logf 精确名，结束按记录名整片删除。

// TestAIImageOrphanRepository_ScanTimeIsDatabaseTime 证明观察时间来自数据库时钟
// 且落在调用前后的数据库时间之间，而不是 Go 进程本机时间。
func TestAIImageOrphanRepository_ScanTimeIsDatabaseTime(t *testing.T) {
	env := createAICleanupEnv(t)

	before := aiImageRepoDBTime(t, env.pool)

	observedAt, err := env.repo.GetOrphanScanTime(context.Background())
	if err != nil {
		t.Fatalf("读取数据库观察时间失败：%s", describeAIImageRepoError(err))
	}

	after := aiImageRepoDBTime(t, env.pool)

	if observedAt.IsZero() {
		t.Fatalf("数据库观察时间不得为零值")
	}
	if observedAt.Before(before) || observedAt.After(after) {
		t.Fatalf(
			"观察时间必须落在前后两次数据库时间之间：before=%s at=%s after=%s",
			before.Format(time.RFC3339Nano),
			observedAt.Format(time.RFC3339Nano),
			after.Format(time.RFC3339Nano),
		)
	}
}

// TestAIImageOrphanRepository_ExistsByObjectKeyAcrossStatuses 证明存在性查询不过
// 滤任何状态、按原始值精确匹配，且未命中时返回 (false, nil)。
func TestAIImageOrphanRepository_ExistsByObjectKeyAcrossStatuses(t *testing.T) {
	env := createAICleanupEnv(t)

	readyKey := "ai-images/orphan-ready.png"
	pendingKey := "ai-images/orphan-pending.png"
	deletingKey := "ai-images/orphan-deleting.png"
	multibyteKey := "ai-images/图像-orphan.png"
	caseKey := "ai-images/Case-Key.png"

	env.insertImage(t, env.readyRow("orphan-ready", env.now.Add(24*time.Hour)))
	env.insertImage(t, env.deletePendingRow(
		"orphan-pending",
		env.now.Add(-time.Hour),
		env.now.Add(-time.Minute),
	))
	env.insertImage(t, env.deletingRow(
		"orphan-deleting",
		env.now.Add(-time.Hour),
		env.now.Add(time.Minute),
	))
	env.insertImage(t, env.deletedRow(
		"orphan-tombstone",
		env.now.Add(-time.Hour),
		env.now,
	))
	// readyRow 按 "ai-images/" + suffix + ".png" 生成对象键。
	env.insertImage(t, env.readyRow("图像-orphan", env.now.Add(24*time.Hour)))
	env.insertImage(t, env.readyRow("Case-Key", env.now.Add(24*time.Hour)))

	ctx := context.Background()

	for label, key := range map[string]string{
		"ready":          readyKey,
		"delete_pending": pendingKey,
		"deleting":       deletingKey,
		"多字节键":           multibyteKey,
		"大小写精确":          caseKey,
	} {
		exists, err := env.repo.ExistsByObjectKey(ctx, key)
		if err != nil {
			t.Fatalf("%s：存在性查询失败：%s", label, describeAIImageRepoError(err))
		}
		if !exists {
			t.Fatalf("%s：对象键 %q 必须判定为存在", label, key)
		}
	}

	// 墓碑在完成删除时已清空 object_key，不得命中。
	tombstone, err := env.repo.ExistsByObjectKey(
		ctx,
		"ai-images/orphan-tombstone.png",
	)
	if err != nil {
		t.Fatalf("墓碑查询失败：%s", describeAIImageRepoError(err))
	}
	if tombstone {
		t.Fatalf("墓碑行不得命中对象键存在性查询")
	}

	// 大小写不同不得命中：查询按原始值精确比较，不折叠大小写。
	caseVariant, err := env.repo.ExistsByObjectKey(ctx, "ai-images/case-key.png")
	if err != nil {
		t.Fatalf("大小写变体查询失败：%s", describeAIImageRepoError(err))
	}
	if caseVariant {
		t.Fatalf("大小写不同的键不得命中")
	}

	// 未命中必须返回 (false, nil)：只有查询成功且确实不存在才是这个组合。
	missing, err := env.repo.ExistsByObjectKey(
		ctx,
		"ai-images/never-inserted.png",
	)
	if err != nil {
		t.Fatalf("未命中查询必须返回 nil 错误：%s", describeAIImageRepoError(err))
	}
	if missing {
		t.Fatalf("不存在的键必须返回 false")
	}
}

// TestAIImageOrphanRepository_RejectsInvalidInputBeforeDatabase 证明非法对象键
// 在访问数据库之前被拒绝，且返回 (false, ErrInvalidAIImageInput)。
func TestAIImageOrphanRepository_RejectsInvalidInputBeforeDatabase(t *testing.T) {
	env := createAICleanupEnv(t)

	// 已关闭的连接池让“是否访问过数据库”可判定：任何真实查询都会变成池错误，
	// 能返回输入错误就说明校验先于数据库。
	closedPool := openAICleanupSchemaPool(t, env.schema)
	closedPool.Close()

	closedRepo := NewAIImageRepository(closedPool)
	ctx := context.Background()

	invalidKeys := map[string]string{
		"空键":        "",
		"超长 513 字符": strings.Repeat("界", 513),
		"含 NUL 字节":  "ai-images/a\x00b.png",
	}

	for label, key := range invalidKeys {
		exists, err := closedRepo.ExistsByObjectKey(ctx, key)
		if !errors.Is(err, ErrInvalidAIImageInput) {
			t.Fatalf("%s：必须先行拒绝：%s", label, describeAIImageRepoError(err))
		}
		if exists {
			t.Fatalf("%s：非法输入的 exists 必须是 false", label)
		}
	}

	// 边界对照：恰好 512 字符是合法输入，必须通过校验并真正访问数据库，
	// 因此在关闭的池上失败且错误不是输入哨兵。
	boundaryKey := "ai-images/" + strings.Repeat("界", 502)
	if utf8Boundary := len([]rune(boundaryKey)); utf8Boundary != 512 {
		t.Fatalf("边界夹具必须是 512 字符，实际=%d", utf8Boundary)
	}

	exists, err := closedRepo.ExistsByObjectKey(ctx, boundaryKey)
	if err == nil {
		t.Fatalf("合法输入必须访问数据库并在关闭的池上失败")
	}
	if errors.Is(err, ErrInvalidAIImageInput) {
		t.Fatalf("512 字符是合法边界，不得按输入错误拒绝")
	}
	if exists {
		t.Fatalf("数据库访问失败时 exists 必须是 false")
	}
}

// TestAIImageOrphanRepository_DistinguishesFailureFromFalse 证明数据库故障与
// 取消都返回非空错误，绝不伪装成“无记录”的 (false, nil)。
func TestAIImageOrphanRepository_DistinguishesFailureFromFalse(t *testing.T) {
	env := createAICleanupEnv(t)

	closedPool := openAICleanupSchemaPool(t, env.schema)
	closedPool.Close()

	closedRepo := NewAIImageRepository(closedPool)

	exists, err := closedRepo.ExistsByObjectKey(
		context.Background(),
		"ai-images/known-shape.png",
	)
	if err == nil {
		t.Fatalf("数据库故障必须返回非空错误，不能伪装成无记录")
	}
	if exists {
		t.Fatalf("数据库故障时 exists 必须是 false")
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	exists, err = env.repo.ExistsByObjectKey(
		cancelled,
		"ai-images/known-shape.png",
	)
	if err == nil {
		t.Fatalf("已取消的上下文必须返回非空错误")
	}
	if exists {
		t.Fatalf("取消时 exists 必须是 false")
	}
}
