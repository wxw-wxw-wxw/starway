package repository

import (
	"context"
	"errors"
	"reflect" // 比较完整作业记录，检查保存结果和失败后数据是否保持不变。
	"sort"    // 对测试中的作业编号排序，计算同一创建时间下的预期顺序。
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestAssignmentRepository_Create(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_create")
	repo := NewAssignmentRepository(pool)

	description := "完成课程中的 Go 基础练习"
	dueAt := time.Date(2026, time.September, 20, 12, 0, 0, 0, time.UTC)
	maxScore := "99.50"

	assignment, err := repo.Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"Go 基础作业",
		&description,
		&dueAt,
		&maxScore,
	)
	if err != nil {
		t.Fatal(err)
	}

	if assignment.ID == "" {
		t.Fatal("数据库没有生成作业 ID")
	}

	if assignment.CourseID != fixture.course.ID {
		t.Fatalf("课程 ID 不匹配：%s", assignment.CourseID)
	}

	if assignment.CreatorID != fixture.creatorID {
		t.Fatalf("创建人 ID 不匹配：%s", assignment.CreatorID)
	}

	if assignment.Title != "Go 基础作业" {
		t.Fatalf("作业标题不匹配：%s", assignment.Title)
	}

	if assignment.Description == nil ||
		*assignment.Description != description {
		t.Fatal("作业描述不匹配")
	}

	if assignment.DueAt == nil ||
		!assignment.DueAt.Equal(dueAt) {
		t.Fatal("截止时间不匹配")
	}

	if assignment.MaxScore == nil ||
		*assignment.MaxScore != maxScore {
		t.Fatal("满分未能精确读写")
	}

	if assignment.Status != model.AssignmentStatusDraft {
		t.Fatalf("预期草稿状态，实际为 %s", assignment.Status)
	}

	if assignment.Version != 1 {
		t.Fatalf("预期初始版本为 1，实际为 %d", assignment.Version)
	}

	if assignment.CreatedAt.IsZero() ||
		assignment.UpdatedAt.IsZero() {
		t.Fatal("创建时间或更新时间没有生成")
	}
}

func TestAssignmentRepository_Create_NullableFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_null")
	repo := NewAssignmentRepository(pool)

	assignment, err := repo.Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"未设置可选字段的作业",
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	if assignment.Description != nil {
		t.Fatal("预期描述为空")
	}

	if assignment.DueAt != nil {
		t.Fatal("预期截止时间为空")
	}

	if assignment.MaxScore != nil {
		t.Fatal("预期满分为空")
	}

	if assignment.Status != model.AssignmentStatusDraft ||
		assignment.Version != 1 {
		t.Fatal("默认状态或版本号不正确")
	}
}

func TestAssignmentRepository_Create_MaxScore(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_score")
	repo := NewAssignmentRepository(pool)

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "minimum",
			input:    "0.01",
			expected: "0.01",
		},
		{
			name:     "integer",
			input:    "100",
			expected: "100.00",
		},
		{
			name:     "maximum",
			input:    "999999.99",
			expected: "999999.99",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assignment, err := repo.Create(
				context.Background(),
				fixture.course.ID,
				fixture.creatorID,
				"分数边界测试",
				nil,
				nil,
				&test.input,
			)
			if err != nil {
				t.Fatal(err)
			}

			if assignment.MaxScore == nil ||
				*assignment.MaxScore != test.expected {
				t.Fatalf("预期满分 %s，实际未匹配", test.expected)
			}
		})
	}
}

func TestAssignmentRepository_Create_ForeignKeys(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_fk")
	repo := NewAssignmentRepository(pool)

	const missingID = "00000000-0000-0000-0000-000000000000"

	tests := []struct {
		name      string
		courseID  string
		creatorID string
		expected  error
	}{
		{
			name:      "course_not_found",
			courseID:  missingID,
			creatorID: fixture.creatorID,
			expected:  ErrCourseNotFound,
		},
		{
			name:      "creator_not_found",
			courseID:  fixture.course.ID,
			creatorID: missingID,
			expected:  ErrUserNotFound,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := repo.Create(
				context.Background(),
				test.courseID,
				test.creatorID,
				"外键测试作业",
				nil,
				nil,
				nil,
			)

			if !errors.Is(err, test.expected) {
				t.Fatalf("预期错误 %v，实际为 %v", test.expected, err)
			}
		})
	}
}

func TestAssignmentRepository_Create_InvalidFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_fields")
	repo := NewAssignmentRepository(pool)

	tests := []struct {
		name       string
		title      string
		maxScore   string
		code       string
		constraint string
	}{
		{
			name:       "blank_title",
			title:      "   ",
			maxScore:   "100",
			code:       "23514",
			constraint: "assignments_title_length_check",
		},
		{
			name:     "long_title",
			title:    strings.Repeat("课", 121),
			maxScore: "100",
			code:     "22001",
		},
		{
			name:       "zero_score",
			title:      "分数测试",
			maxScore:   "0",
			code:       "23514",
			constraint: "assignments_max_score_check",
		},
		{
			name:       "negative_score",
			title:      "分数测试",
			maxScore:   "-1",
			code:       "23514",
			constraint: "assignments_max_score_check",
		},
		{
			name:       "nan_score",
			title:      "分数测试",
			maxScore:   "NaN",
			code:       "23514",
			constraint: "assignments_max_score_check",
		},
		{
			name:     "score_overflow",
			title:    "分数测试",
			maxScore: "1000000.00",
			code:     "22003",
		},
		{
			name:     "invalid_numeric_text",
			title:    "分数测试",
			maxScore: "abc",
			code:     "22P02",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := repo.Create(
				context.Background(),
				fixture.course.ID,
				fixture.creatorID,
				test.title,
				nil,
				nil,
				&test.maxScore,
			)

			requireAssignmentDBError(
				t,
				err,
				test.code,
				test.constraint,
			)
		})
	}
}

func TestAssignmentRepository_StatusAndVersionConstraints(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_defaults")

	tests := []struct {
		name       string
		status     string
		version    int
		constraint string
	}{
		{
			name:       "invalid_status",
			status:     "invalid",
			version:    1,
			constraint: "assignments_status_check",
		},
		{
			name:       "zero_version",
			status:     model.AssignmentStatusDraft,
			version:    0,
			constraint: "assignments_version_check",
		},
		{
			name:       "negative_version",
			status:     model.AssignmentStatusDraft,
			version:    -1,
			constraint: "assignments_version_check",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Create 不接收状态和版本，因此直接写 SQL 验证数据库防线。
			_, err := pool.Exec(
				context.Background(),
				`
				INSERT INTO assignments (
					course_id,
					creator_id,
					title,
					status,
					version
				)
				VALUES ($1, $2, $3, $4, $5)
				`,
				fixture.course.ID,
				fixture.creatorID,
				"状态版本约束测试",
				test.status,
				test.version,
			)

			requireAssignmentDBError(
				t,
				err,
				"23514",
				test.constraint,
			)
		})
	}
}

func TestAssignmentRepository_DeleteRestricted(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_delete")
	repo := NewAssignmentRepository(pool)

	_, err := repo.Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"删除保护测试",
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("course", func(t *testing.T) {
		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM courses WHERE id = $1",
			fixture.course.ID,
		)

		requireAssignmentDBError(
			t,
			err,
			"23001",
			"assignments_course_id_fkey",
		)
	})

	t.Run("creator", func(t *testing.T) {
		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM users WHERE id = $1",
			fixture.creatorID,
		)

		requireAssignmentDBError(
			t,
			err,
			"23001",
			"assignments_creator_id_fkey",
		)
	})
}

func TestAssignmentRepository_GetByID(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_get")
	repo := NewAssignmentRepository(pool)

	description := "检查作业详情的完整字段"
	dueAt := time.Date(2026, time.September, 21, 12, 0, 0, 0, time.UTC)
	maxScore := "97.25"

	createdAssignment, err := repo.Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"Go 作业详情",
		&description,
		&dueAt,
		&maxScore,
	)
	if err != nil {
		t.Fatal(err)
	}

	// 预置非默认状态和版本，确保查询返回数据库中的实际值。
	updatedAt := createdAssignment.UpdatedAt.Add(time.Second)

	_, err = pool.Exec(
		context.Background(),
		`
		UPDATE assignments
		SET
			status = $2,
			version = $3,
			updated_at = $4
		WHERE id = $1
		`,
		createdAssignment.ID,
		model.AssignmentStatusPublished,
		2,
		updatedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	assignment, err := repo.GetByID(
		context.Background(),
		createdAssignment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if assignment == nil {
		t.Fatal("查询成功时不应返回空作业")
	}

	if assignment.ID != createdAssignment.ID {
		t.Fatalf("作业 ID 不匹配：%s", assignment.ID)
	}

	if assignment.CourseID != fixture.course.ID {
		t.Fatalf("课程 ID 不匹配：%s", assignment.CourseID)
	}

	if assignment.CreatorID != fixture.creatorID {
		t.Fatalf("创建人 ID 不匹配：%s", assignment.CreatorID)
	}

	if assignment.Title != "Go 作业详情" {
		t.Fatalf("标题不匹配：%s", assignment.Title)
	}

	if assignment.Description == nil ||
		*assignment.Description != description {
		t.Fatal("描述不匹配")
	}

	if assignment.DueAt == nil ||
		!assignment.DueAt.Equal(dueAt) {
		t.Fatal("截止时间不匹配")
	}

	if assignment.MaxScore == nil ||
		*assignment.MaxScore != maxScore {
		t.Fatal("满分未能精确读取")
	}

	if assignment.Status != model.AssignmentStatusPublished {
		t.Fatalf("预期已发布状态，实际为 %s", assignment.Status)
	}

	if assignment.Version != 2 {
		t.Fatalf("预期版本为 2，实际为 %d", assignment.Version)
	}

	if !assignment.CreatedAt.Equal(createdAssignment.CreatedAt) {
		t.Fatal("创建时间不匹配")
	}

	if !assignment.UpdatedAt.Equal(updatedAt) {
		t.Fatal("更新时间不匹配")
	}
}

func TestAssignmentRepository_GetByID_NullableFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_get_null")
	repo := NewAssignmentRepository(pool)

	createdAssignment, err := repo.Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"可空字段查询测试",
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	assignment, err := repo.GetByID(
		context.Background(),
		createdAssignment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if assignment == nil {
		t.Fatal("查询成功时不应返回空作业")
	}

	if assignment.ID != createdAssignment.ID {
		t.Fatal("查询到了错误的作业")
	}

	if assignment.Description != nil {
		t.Fatal("预期描述为空")
	}

	if assignment.DueAt != nil {
		t.Fatal("预期截止时间为空")
	}

	if assignment.MaxScore != nil {
		t.Fatal("预期满分为空")
	}

	if assignment.Status != model.AssignmentStatusDraft ||
		assignment.Version != 1 {
		t.Fatal("草稿状态或初始版本读取不正确")
	}
}

func TestAssignmentRepository_GetByID_NotFound(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_get_missing")
	repo := NewAssignmentRepository(pool)

	// 表里有其他作业，也不能把它当成目标作业返回。
	_, err := repo.Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"另一份已有作业",
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	assignment, err := repo.GetByID(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
	)

	if !errors.Is(err, ErrAssignmentNotFound) {
		t.Fatalf("预期 ErrAssignmentNotFound，实际为 %v", err)
	}

	if assignment != nil {
		t.Fatal("作业不存在时应返回空结果")
	}
}

type assignmentTestFixture struct {
	course    *model.Course
	creatorID string
}

// createAssignmentTestFixture 创建独立的教师、管理员和课程测试数据。
func createAssignmentTestFixture(
	t *testing.T,
	pool *pgxpool.Pool,
	name string,
) assignmentTestFixture {
	t.Helper()

	teacherID := createTestTeacher(t, pool, name+"_teacher")

	t.Cleanup(func() {
		cleanupTestTeacher(t, pool, teacherID)
	})

	// 创建人使用另一个管理员，避免与课程所有者混为一谈。
	var creatorID string

	err := pool.QueryRow(
		context.Background(),
		`
		INSERT INTO users (
			username,
			password_hash,
			role
		)
		VALUES ($1, $2, $3)
		RETURNING id::text
		`,
		name+"_creator",
		"fake_hash",
		model.UserRoleAdmin,
	).Scan(&creatorID)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_, err := pool.Exec(
			context.Background(),
			"DELETE FROM users WHERE id = $1",
			creatorID,
		)
		if err != nil {
			t.Errorf("清理作业创建人失败：%v", err)
		}
	})

	course, err := NewCourseRepository(pool).Create(
		context.Background(),
		teacherID,
		"作业测试课程",
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanupTestCourse(t, pool, course.ID)
	})

	// 最后注册、最先执行，必须先清理作业才能删除课程和创建人。
	// 只清理本测试新生成的课程或创建人关联的作业。
	t.Cleanup(func() {
		_, err := pool.Exec(
			context.Background(),
			`
			DELETE FROM assignments
			WHERE course_id = $1
				OR creator_id = $2
			`,
			course.ID,
			creatorID,
		)
		if err != nil {
			t.Errorf("清理作业失败：%v", err)
		}
	})

	return assignmentTestFixture{
		course:    course,
		creatorID: creatorID,
	}
}

// requireAssignmentDBError 同时验证数据库错误码和约束名称。
func requireAssignmentDBError(
	t *testing.T,
	err error,
	expectedCode string,
	expectedConstraint string,
) {
	t.Helper()

	var pgErr *pgconn.PgError

	if !errors.As(err, &pgErr) {
		t.Fatalf("预期 PostgreSQL 错误，实际为 %v", err)
	}

	if pgErr.Code != expectedCode {
		t.Fatalf(
			"预期数据库错误码 %s，实际为 %s：%v",
			expectedCode,
			pgErr.Code,
			err,
		)
	}

	if expectedConstraint != "" &&
		pgErr.ConstraintName != expectedConstraint {
		t.Fatalf(
			"预期约束 %s，实际为 %s",
			expectedConstraint,
			pgErr.ConstraintName,
		)
	}
}

func TestAssignmentRepository_ListByCourse_Fields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_list_fields")
	repo := NewAssignmentRepository(pool)

	description := "验证列表中的完整作业信息"
	dueAt := time.Date(2026, time.September, 21, 12, 0, 0, 0, time.UTC)
	maxScore := "97.25"

	created, err := repo.Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"列表字段测试",
		&description,
		&dueAt,
		&maxScore,
	)
	if err != nil {
		t.Fatal(err)
	}

	// 使用非默认状态、版本和更新时间，检查查询是否真实读取这些字段。
	updatedAt := created.UpdatedAt.Add(time.Second)

	_, err = pool.Exec(
		context.Background(),
		`
		UPDATE assignments
		SET status = $2, version = $3, updated_at = $4
		WHERE id = $1
		`,
		created.ID,
		model.AssignmentStatusPublished,
		2,
		updatedAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	assignments, err := repo.ListByCourse(
		context.Background(),
		fixture.course.ID,
		[]string{model.AssignmentStatusPublished},
		10,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}

	requireAssignmentListIDs(t, assignments, []string{created.ID})
	got := assignments[0]

	if got.CourseID != fixture.course.ID ||
		got.CreatorID != fixture.creatorID ||
		got.Title != created.Title {
		t.Fatalf("课程、创建人或标题不匹配：%+v", got)
	}

	if got.Description == nil || *got.Description != description {
		t.Fatal("描述读取不正确")
	}

	if got.DueAt == nil || !got.DueAt.Equal(dueAt) {
		t.Fatal("截止时间读取不正确")
	}

	if got.MaxScore == nil || *got.MaxScore != maxScore {
		t.Fatal("满分未能精确读取")
	}

	if got.Status != model.AssignmentStatusPublished || got.Version != 2 {
		t.Fatal("状态或版本读取不正确")
	}

	if !got.CreatedAt.Equal(created.CreatedAt) {
		t.Fatal("创建时间读取不正确")
	}

	if !got.UpdatedAt.Equal(updatedAt) {
		t.Fatal("更新时间读取不正确")
	}
}

func TestAssignmentRepository_ListByCourse_Filter(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_list_filter")
	otherFixture := createAssignmentTestFixture(t, pool, "as_list_other")
	emptyFixture := createAssignmentTestFixture(t, pool, "as_list_empty")
	repo := NewAssignmentRepository(pool)

	baseTime := time.Date(2026, time.September, 4, 8, 0, 0, 0, time.UTC)

	draftID := createAssignmentListTestRecord(
		t, pool, fixture, "草稿作业",
		model.AssignmentStatusDraft, baseTime,
	)
	publishedID := createAssignmentListTestRecord(
		t, pool, fixture, "已发布作业",
		model.AssignmentStatusPublished, baseTime.Add(time.Minute),
	)
	closedID := createAssignmentListTestRecord(
		t, pool, fixture, "已关闭作业",
		model.AssignmentStatusClosed, baseTime.Add(2*time.Minute),
	)
	otherID := createAssignmentListTestRecord(
		t, pool, otherFixture, "其他课程作业",
		model.AssignmentStatusPublished, baseTime.Add(3*time.Minute),
	)

	allStatuses := []string{
		model.AssignmentStatusDraft,
		model.AssignmentStatusPublished,
		model.AssignmentStatusClosed,
	}

	tests := []struct {
		name     string
		courseID string
		statuses []string
		wantIDs  []string
	}{
		{
			name:     "全部状态且不混入其他课程",
			courseID: fixture.course.ID,
			statuses: allStatuses,
			wantIDs:  []string{closedID, publishedID, draftID},
		},
		{
			name:     "只查草稿",
			courseID: fixture.course.ID,
			statuses: []string{model.AssignmentStatusDraft},
			wantIDs:  []string{draftID},
		},
		{
			name:     "只查已发布",
			courseID: fixture.course.ID,
			statuses: []string{model.AssignmentStatusPublished},
			wantIDs:  []string{publishedID},
		},
		{
			name:     "只查已关闭",
			courseID: fixture.course.ID,
			statuses: []string{model.AssignmentStatusClosed},
			wantIDs:  []string{closedID},
		},
		{
			name:     "同时查询已发布和已关闭",
			courseID: fixture.course.ID,
			statuses: []string{
				model.AssignmentStatusPublished,
				model.AssignmentStatusClosed,
			},
			wantIDs: []string{closedID, publishedID},
		},
		{
			name:     "未传状态时返回空列表",
			courseID: fixture.course.ID,
			statuses: nil,
		},
		{
			name:     "空状态切片返回空列表",
			courseID: fixture.course.ID,
			statuses: []string{},
		},
		{
			name:     "没有匹配状态",
			courseID: fixture.course.ID,
			statuses: []string{"unknown"},
		},
		{
			name:     "查询另一个课程",
			courseID: otherFixture.course.ID,
			statuses: allStatuses,
			wantIDs:  []string{otherID},
		},
		{
			name:     "课程尚无作业",
			courseID: emptyFixture.course.ID,
			statuses: allStatuses,
		},
		{
			name:     "课程不存在时没有匹配记录",
			courseID: "00000000-0000-0000-0000-000000000000",
			statuses: allStatuses,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assignments, err := repo.ListByCourse(
				context.Background(),
				tt.courseID,
				tt.statuses,
				10,
				0,
			)
			if err != nil {
				t.Fatal(err)
			}

			requireAssignmentListIDs(t, assignments, tt.wantIDs)

			// 本测试创建的作业均未填写可选字段。
			for _, assignment := range assignments {
				if assignment.Description != nil ||
					assignment.DueAt != nil ||
					assignment.MaxScore != nil {
					t.Fatal("未填写的可选字段应保持为空")
				}
			}
		})
	}
}

func TestAssignmentRepository_ListByCourse_Pagination(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_list_page")
	repo := NewAssignmentRepository(pool)

	baseTime := time.Date(2026, time.September, 4, 8, 0, 0, 0, time.UTC)

	olderID := createAssignmentListTestRecord(
		t, pool, fixture, "较早的作业",
		model.AssignmentStatusPublished, baseTime,
	)

	// 三份作业创建时间相同，需要依靠编号确定先后。
	tiedIDs := make([]string, 0, 3)

	for _, title := range []string{"并列作业甲", "并列作业乙", "并列作业丙"} {
		id := createAssignmentListTestRecord(
			t, pool, fixture, title,
			model.AssignmentStatusPublished, baseTime.Add(time.Minute),
		)
		tiedIDs = append(tiedIDs, id)
	}

	sort.Slice(tiedIDs, func(i, j int) bool {
		return tiedIDs[i] > tiedIDs[j]
	})

	wantIDs := append(tiedIDs, olderID)

	tests := []struct {
		name    string
		limit   int
		offset  int
		wantIDs []string
	}{
		{
			name:    "完整排序",
			limit:   10,
			offset:  0,
			wantIDs: wantIDs,
		},
		{
			name:    "第一页",
			limit:   2,
			offset:  0,
			wantIDs: wantIDs[:2],
		},
		{
			name:    "第二页",
			limit:   2,
			offset:  2,
			wantIDs: wantIDs[2:],
		},
		{
			name:    "跳过一条后取一条",
			limit:   1,
			offset:  1,
			wantIDs: wantIDs[1:2],
		},
		{
			name:   "跳过全部记录",
			limit:  10,
			offset: 4,
		},
		{
			name:   "返回条数为零",
			limit:  0,
			offset: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assignments, err := repo.ListByCourse(
				context.Background(),
				fixture.course.ID,
				[]string{model.AssignmentStatusPublished},
				tt.limit,
				tt.offset,
			)
			if err != nil {
				t.Fatal(err)
			}

			requireAssignmentListIDs(t, assignments, tt.wantIDs)
		})
	}
}

// createAssignmentListTestRecord 创建列表查询所需的测试作业。
func createAssignmentListTestRecord(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture assignmentTestFixture,
	title string,
	status string,
	createdAt time.Time,
) string {
	t.Helper()

	assignment, err := NewAssignmentRepository(pool).Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		title,
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	// 只调整刚创建的这份测试作业。
	_, err = pool.Exec(
		context.Background(),
		`
		UPDATE assignments
		SET
			status = $2,
			created_at = $3,
			updated_at = $3
		WHERE id = $1
		`,
		assignment.ID,
		status,
		createdAt,
	)
	if err != nil {
		t.Fatal(err)
	}

	return assignment.ID
}

// requireAssignmentListIDs 检查列表非空切片约定、数量及编号顺序。
func requireAssignmentListIDs(
	t *testing.T,
	assignments []model.Assignment,
	wantIDs []string,
) {
	t.Helper()

	if assignments == nil {
		t.Fatal("列表查询成功时应返回切片，不能返回 nil")
	}

	if len(assignments) != len(wantIDs) {
		t.Fatalf(
			"预期返回 %d 条作业，实际为 %d 条",
			len(wantIDs),
			len(assignments),
		)
	}

	for i, wantID := range wantIDs {
		if assignments[i].ID != wantID {
			t.Fatalf(
				"第 %d 条作业不匹配：预期 %s，实际 %s",
				i+1,
				wantID,
				assignments[i].ID,
			)
		}
	}
}

// createAssignmentUpdateTestRecord 创建所有可选字段均有值的测试作业。
func createAssignmentUpdateTestRecord(
	t *testing.T,
	pool *pgxpool.Pool,
	fixture assignmentTestFixture,
) *model.Assignment {
	t.Helper()

	description := "原始作业描述"
	dueAt := time.Date(
		2026, time.September, 20,
		12, 0, 0, 0, time.UTC,
	)
	maxScore := "80.00"

	assignment, err := NewAssignmentRepository(pool).Create(
		context.Background(),
		fixture.course.ID,
		fixture.creatorID,
		"原始作业",
		&description,
		&dueAt,
		&maxScore,
	)
	if err != nil {
		t.Fatal(err)
	}

	return assignment
}

func TestAssignmentRepository_UpdateDetails(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_update")
	repo := NewAssignmentRepository(pool)

	created := createAssignmentUpdateTestRecord(t, pool, fixture)
	other := createAssignmentUpdateTestRecord(t, pool, fixture)

	// 预置非默认状态，并把旧更新时间往后调，验证更新时间仍能递增。
	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE assignments
		SET status = $2, updated_at = $3
		WHERE id = $1
		`,
		created.ID,
		model.AssignmentStatusPublished,
		created.UpdatedAt.Add(time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}

	before, err := repo.GetByID(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}

	description := "修改后的作业描述"
	dueAt := time.Date(
		2026, time.September, 25,
		18, 0, 0, 0, time.UTC,
	)
	maxScore := "97.25"

	updated, err := repo.UpdateDetails(
		context.Background(),
		before.ID,
		before.Version,
		"修改后的作业",
		&description,
		&dueAt,
		&maxScore,
	)
	if err != nil {
		t.Fatal(err)
	}
	if updated == nil {
		t.Fatal("更新成功时应返回完整作业")
	}

	if updated.ID != before.ID ||
		updated.CourseID != before.CourseID ||
		updated.CreatorID != before.CreatorID ||
		updated.Status != before.Status {
		t.Fatal("更新内容不应改变编号、所属课程、创建人或状态")
	}

	if updated.Title != "修改后的作业" {
		t.Fatal("标题没有更新")
	}
	if updated.Description == nil || *updated.Description != description {
		t.Fatal("描述没有更新")
	}
	if updated.DueAt == nil || !updated.DueAt.Equal(dueAt) {
		t.Fatal("截止时间没有更新")
	}
	if updated.MaxScore == nil || *updated.MaxScore != maxScore {
		t.Fatal("满分没有精确更新")
	}

	if updated.Version != before.Version+1 {
		t.Fatal("更新成功后版本应增加一次")
	}
	if !updated.CreatedAt.Equal(before.CreatedAt) {
		t.Fatal("创建时间不应改变")
	}
	if !updated.UpdatedAt.After(before.UpdatedAt) {
		t.Fatal("更新时间应严格递增")
	}

	stored, err := repo.GetByID(context.Background(), before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, updated) {
		t.Fatal("返回结果与数据库实际保存的记录不一致")
	}

	otherStored, err := repo.GetByID(context.Background(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(otherStored, other) {
		t.Fatal("更新目标作业不应影响其他作业")
	}
}

func TestAssignmentRepository_UpdateDetails_NullableFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_up_null")
	repo := NewAssignmentRepository(pool)

	original := createAssignmentUpdateTestRecord(t, pool, fixture)

	cleared, err := repo.UpdateDetails(
		context.Background(),
		original.ID,
		original.Version,
		"清空可选字段后的作业",
		nil,
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if cleared == nil {
		t.Fatal("更新成功时应返回作业")
	}

	if cleared.Description != nil ||
		cleared.DueAt != nil ||
		cleared.MaxScore != nil {
		t.Fatal("传入 nil 时，可选字段应被清空")
	}
	if cleared.Version != original.Version+1 {
		t.Fatal("清空字段也应递增版本")
	}

	stored, err := repo.GetByID(context.Background(), original.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, cleared) {
		t.Fatal("字段清空结果没有正确保存")
	}

	refilled, err := repo.UpdateDetails(
		context.Background(),
		original.ID,
		cleared.Version,
		original.Title,
		original.Description,
		original.DueAt,
		original.MaxScore,
	)
	if err != nil {
		t.Fatal(err)
	}
	if refilled == nil {
		t.Fatal("重新填写成功时应返回作业")
	}

	if !refilled.UpdatedAt.After(cleared.UpdatedAt) {
		t.Fatal("第二次更新时间应继续递增")
	}

	want := *original
	want.Version = original.Version + 2
	want.UpdatedAt = refilled.UpdatedAt

	if !reflect.DeepEqual(refilled, &want) {
		t.Fatal("重新填写后的字段、版本或其他保留字段不正确")
	}
}

func TestAssignmentRepository_UpdateDetails_Conflict(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_up_conflict")
	repo := NewAssignmentRepository(pool)

	original := createAssignmentUpdateTestRecord(t, pool, fixture)

	saved, err := repo.UpdateDetails(
		context.Background(),
		original.ID,
		original.Version,
		"已经成功保存的内容",
		original.Description,
		original.DueAt,
		original.MaxScore,
	)
	if err != nil {
		t.Fatal(err)
	}
	if saved == nil {
		t.Fatal("第一次更新应成功返回作业")
	}

	tests := []struct {
		name            string
		id              string
		expectedVersion int
	}{
		{
			name:            "使用过期版本",
			id:              original.ID,
			expectedVersion: original.Version,
		},
		{
			name:            "使用不匹配的未来版本",
			id:              original.ID,
			expectedVersion: saved.Version + 100,
		},
		{
			name:            "作业不存在",
			id:              "00000000-0000-0000-0000-000000000000",
			expectedVersion: saved.Version,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := repo.UpdateDetails(
				context.Background(),
				tt.id,
				tt.expectedVersion,
				"这次修改不应保存",
				nil,
				nil,
				nil,
			)

			if !errors.Is(err, ErrAssignmentUpdateConflict) {
				t.Fatalf("预期更新冲突，实际为 %v", err)
			}
			if got != nil {
				t.Fatal("更新冲突时不应返回成功结果")
			}

			stored, err := repo.GetByID(context.Background(), original.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, saved) {
				t.Fatal("冲突后不应改变已保存内容、版本或更新时间")
			}
		})
	}
}

func TestAssignmentRepository_UpdateDetails_InvalidFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_up_fields")
	repo := NewAssignmentRepository(pool)

	original := createAssignmentUpdateTestRecord(t, pool, fixture)

	tests := []struct {
		name       string
		title      string
		maxScore   string
		code       string
		constraint string
	}{
		{
			name:       "空白标题",
			title:      "   ",
			maxScore:   "100",
			code:       "23514",
			constraint: "assignments_title_length_check",
		},
		{
			name:     "标题过长",
			title:    strings.Repeat("课", 121),
			maxScore: "100",
			code:     "22001",
		},
		{
			name:       "满分为零",
			title:      "不应保存的标题",
			maxScore:   "0",
			code:       "23514",
			constraint: "assignments_max_score_check",
		},
		{
			name:       "满分为负数",
			title:      "不应保存的标题",
			maxScore:   "-1",
			code:       "23514",
			constraint: "assignments_max_score_check",
		},
		{
			name:     "满分超过精度范围",
			title:    "不应保存的标题",
			maxScore: "1000000.00",
			code:     "22003",
		},
		{
			name:     "满分不是数字",
			title:    "不应保存的标题",
			maxScore: "abc",
			code:     "22P02",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := repo.UpdateDetails(
				context.Background(),
				original.ID,
				original.Version,
				tt.title,
				nil,
				nil,
				&tt.maxScore,
			)

			requireAssignmentDBError(
				t,
				err,
				tt.code,
				tt.constraint,
			)

			if got != nil {
				t.Fatal("数据库拒绝更新时，不应返回成功结果")
			}

			stored, err := repo.GetByID(context.Background(), original.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, original) {
				t.Fatal("更新失败时，内容、版本和时间都应保持不变")
			}
		})
	}
}

func TestAssignmentRepository_UpdateDetails_Concurrent(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_up_concurrent")
	repo := NewAssignmentRepository(pool)

	original := createAssignmentUpdateTestRecord(t, pool, fixture)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type updateResult struct {
		title      string
		assignment *model.Assignment
		err        error
	}

	start := make(chan struct{})
	results := make(chan updateResult, 2)

	for _, title := range []string{"页面甲的修改", "页面乙的修改"} {
		go func(title string) {
			<-start

			assignment, err := repo.UpdateDetails(
				ctx,
				original.ID,
				original.Version,
				title,
				original.Description,
				original.DueAt,
				original.MaxScore,
			)

			results <- updateResult{
				title:      title,
				assignment: assignment,
				err:        err,
			}
		}(title)
	}

	// 同时放行两个保存请求。
	close(start)

	// 先收齐结果，确保两个请求都结束，再执行可能终止测试的断言。
	received := []updateResult{
		<-results,
		<-results,
	}

	successCount := 0
	conflictCount := 0
	var winner *model.Assignment

	for _, result := range received {
		switch {
		case result.err == nil:
			successCount++

			if result.assignment == nil {
				t.Fatal("成功请求应返回作业")
			}
			if result.assignment.Title != result.title {
				t.Fatal("成功请求返回的内容与自身提交内容不一致")
			}

			winner = result.assignment

		case errors.Is(result.err, ErrAssignmentUpdateConflict):
			conflictCount++

			if result.assignment != nil {
				t.Fatal("冲突请求不应返回成功结果")
			}

		default:
			t.Fatalf("出现非预期的并发更新错误：%v", result.err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf(
			"预期一个成功、一个冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	stored, err := repo.GetByID(context.Background(), original.ID)
	if err != nil {
		t.Fatal(err)
	}

	if stored.Version != original.Version+1 {
		t.Fatal("两个请求竞争同一版本时，版本只能增加一次")
	}
	if !reflect.DeepEqual(stored, winner) {
		t.Fatal("数据库最终内容应与成功请求一致")
	}
}

func TestAssignmentRepository_UpdateStatus(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_status")
	repo := NewAssignmentRepository(pool)

	created := createAssignmentUpdateTestRecord(t, pool, fixture)

	// 把旧更新时间调到未来，验证仓储层仍会生成严格递增的新时间。
	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE assignments
		SET updated_at = $2
		WHERE id = $1
		`,
		created.ID,
		created.UpdatedAt.Add(time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}

	beforePublish, err := repo.GetByID(
		context.Background(),
		created.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	published, err := repo.UpdateStatus(
		context.Background(),
		beforePublish.ID,
		beforePublish.Version,
		model.AssignmentStatusDraft,
		model.AssignmentStatusPublished,
	)
	if err != nil {
		t.Fatal(err)
	}
	if published == nil {
		t.Fatal("发布成功时应返回完整作业")
	}

	wantPublished := *beforePublish
	wantPublished.Status = model.AssignmentStatusPublished
	wantPublished.Version = beforePublish.Version + 1
	wantPublished.UpdatedAt = published.UpdatedAt

	if !reflect.DeepEqual(published, &wantPublished) {
		t.Fatalf(
			"发布后除状态、版本和更新时间外不应改变其他字段：%+v",
			published,
		)
	}

	if !published.UpdatedAt.After(beforePublish.UpdatedAt) {
		t.Fatal("发布成功后更新时间应严格递增")
	}

	closed, err := repo.UpdateStatus(
		context.Background(),
		published.ID,
		published.Version,
		model.AssignmentStatusPublished,
		model.AssignmentStatusClosed,
	)
	if err != nil {
		t.Fatal(err)
	}
	if closed == nil {
		t.Fatal("关闭成功时应返回完整作业")
	}

	wantClosed := *published
	wantClosed.Status = model.AssignmentStatusClosed
	wantClosed.Version = published.Version + 1
	wantClosed.UpdatedAt = closed.UpdatedAt

	if !reflect.DeepEqual(closed, &wantClosed) {
		t.Fatalf(
			"关闭后除状态、版本和更新时间外不应改变其他字段：%+v",
			closed,
		)
	}

	if !closed.UpdatedAt.After(published.UpdatedAt) {
		t.Fatal("关闭成功后更新时间应继续递增")
	}

	stored, err := repo.GetByID(
		context.Background(),
		created.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stored, closed) {
		t.Fatal("仓储层返回结果应与数据库最终记录一致")
	}
}

func TestAssignmentRepository_UpdateStatus_Conflict(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_st_conflict")
	repo := NewAssignmentRepository(pool)

	original := createAssignmentUpdateTestRecord(t, pool, fixture)

	published, err := repo.UpdateStatus(
		context.Background(),
		original.ID,
		original.Version,
		model.AssignmentStatusDraft,
		model.AssignmentStatusPublished,
	)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name            string
		assignmentID    string
		expectedVersion int
		expectedStatus  string
		newStatus       string
	}{
		{
			name:            "使用过期版本",
			assignmentID:    original.ID,
			expectedVersion: original.Version,
			expectedStatus:  model.AssignmentStatusDraft,
			newStatus:       model.AssignmentStatusPublished,
		},
		{
			name:            "当前状态与预期不一致",
			assignmentID:    original.ID,
			expectedVersion: published.Version,
			expectedStatus:  model.AssignmentStatusDraft,
			newStatus:       model.AssignmentStatusClosed,
		},
		{
			name:            "使用不匹配的未来版本",
			assignmentID:    original.ID,
			expectedVersion: published.Version + 100,
			expectedStatus:  model.AssignmentStatusPublished,
			newStatus:       model.AssignmentStatusClosed,
		},
		{
			name:            "预期状态不存在",
			assignmentID:    original.ID,
			expectedVersion: published.Version,
			expectedStatus:  "unknown",
			newStatus:       model.AssignmentStatusClosed,
		},
		{
			name:            "作业不存在",
			assignmentID:    "00000000-0000-0000-0000-000000000000",
			expectedVersion: published.Version,
			expectedStatus:  model.AssignmentStatusPublished,
			newStatus:       model.AssignmentStatusClosed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := repo.UpdateStatus(
				context.Background(),
				tt.assignmentID,
				tt.expectedVersion,
				tt.expectedStatus,
				tt.newStatus,
			)

			if !errors.Is(err, ErrAssignmentStatusConflict) {
				t.Fatalf("预期状态冲突，实际为 %v", err)
			}

			if got != nil {
				t.Fatal("状态冲突时不应返回成功结果")
			}

			stored, err := repo.GetByID(
				context.Background(),
				original.ID,
			)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(stored, published) {
				t.Fatal("冲突请求不应改变状态、版本、时间或作业内容")
			}
		})
	}
}

func TestAssignmentRepository_UpdateStatus_InvalidStatus(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_st_invalid")
	repo := NewAssignmentRepository(pool)

	original := createAssignmentUpdateTestRecord(t, pool, fixture)

	got, err := repo.UpdateStatus(
		context.Background(),
		original.ID,
		original.Version,
		model.AssignmentStatusDraft,
		"unknown",
	)

	requireAssignmentDBError(
		t,
		err,
		"23514",
		"assignments_status_check",
	)

	if got != nil {
		t.Fatal("数据库拒绝状态时不应返回成功结果")
	}

	stored, err := repo.GetByID(
		context.Background(),
		original.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stored, original) {
		t.Fatal("非法状态不应改变作业、版本或更新时间")
	}
}

func TestAssignmentRepository_UpdateStatus_Concurrent(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAssignmentTestFixture(t, pool, "as_st_race")
	repo := NewAssignmentRepository(pool)

	original := createAssignmentUpdateTestRecord(t, pool, fixture)

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type updateResult struct {
		assignment *model.Assignment
		err        error
	}

	start := make(chan struct{})
	results := make(chan updateResult, 2)

	for range 2 {
		go func() {
			<-start

			assignment, err := repo.UpdateStatus(
				ctx,
				original.ID,
				original.Version,
				model.AssignmentStatusDraft,
				model.AssignmentStatusPublished,
			)

			results <- updateResult{
				assignment: assignment,
				err:        err,
			}
		}()
	}

	// 尽量让两个请求同时使用相同的状态和版本执行更新。
	close(start)

	received := []updateResult{
		<-results,
		<-results,
	}

	successCount := 0
	conflictCount := 0
	var winner *model.Assignment

	for _, result := range received {
		switch {
		case result.err == nil:
			successCount++

			if result.assignment == nil {
				t.Fatal("成功请求应返回作业")
			}

			winner = result.assignment

		case errors.Is(result.err, ErrAssignmentStatusConflict):
			conflictCount++

			if result.assignment != nil {
				t.Fatal("冲突请求不应返回成功结果")
			}

		default:
			t.Fatalf("出现非预期的并发状态更新错误：%v", result.err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf(
			"预期一个成功、一个冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	if winner.Status != model.AssignmentStatusPublished {
		t.Fatal("成功请求应把作业更新为已发布")
	}

	if winner.Version != original.Version+1 {
		t.Fatal("两个请求竞争时，版本只能增加一次")
	}

	stored, err := repo.GetByID(
		context.Background(),
		original.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(stored, winner) {
		t.Fatal("数据库最终记录应与唯一成功的请求一致")
	}
}
