package repository

import (
	"context"
	"errors"
	"slices"
	"strings" // 识别需要暂停的课程行锁查询。
	"sync"    // 确保测试中的暂停信号只释放一次。
	"testing"
	"time"

	"github.com/jackc/pgx/v5" // 使用查询跟踪器在取得行锁后设置同步点。
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestCourseRepository_Create(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_create_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	description := "Go 后端工程课程"

	capacity := 30

	course, err := repo.Create(
		context.Background(),
		teacherID,
		"Go Backend",
		&description,
		&capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				course.ID,
			)
		},
	)

	if course.ID == "" {
		t.Fatal(
			"expected database-generated course ID",
		)
	}

	if course.TeacherID != teacherID {
		t.Fatalf(
			"expected teacher ID %s, got %s",
			teacherID,
			course.TeacherID,
		)
	}

	if course.Title != "Go Backend" {
		t.Fatalf(
			"expected title Go Backend, got %s",
			course.Title,
		)
	}

	if course.Description == nil ||
		*course.Description != description {

		t.Fatal(
			"unexpected course description",
		)
	}

	if course.Capacity == nil ||
		*course.Capacity != capacity {

		t.Fatal(
			"unexpected course capacity",
		)
	}

	if course.Status != model.CourseStatusDraft {
		t.Fatalf(
			"expected status draft, got %s",
			course.Status,
		)
	}

	if course.CreatedAt.IsZero() {
		t.Fatal(
			"expected created time",
		)
	}

	if course.UpdatedAt.IsZero() {
		t.Fatal(
			"expected updated time",
		)
	}
}

func TestCourseRepository_Create_NullableFields(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_nullable_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	course, err := repo.Create(
		context.Background(),
		teacherID,
		"Unlimited Course",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				course.ID,
			)
		},
	)

	if course.Description != nil {
		t.Fatal(
			"expected nil description",
		)
	}

	if course.Capacity != nil {
		t.Fatal(
			"expected nil capacity",
		)
	}

	if course.Status != model.CourseStatusDraft {
		t.Fatalf(
			"expected status draft, got %s",
			course.Status,
		)
	}
}

func TestCourseRepository_Create_TeacherNotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	_, err := repo.Create(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
		"Missing Teacher Course",
		nil,
		nil,
	)

	if !errors.Is(
		err,
		ErrCourseTeacherNotFound,
	) {
		t.Fatalf(
			"expected ErrCourseTeacherNotFound, got %v",
			err,
		)
	}
}

func TestCourseRepository_Create_InvalidCapacity(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_capacity_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	invalidCapacity := 0

	_, err := repo.Create(
		context.Background(),
		teacherID,
		"Invalid Capacity Course",
		nil,
		&invalidCapacity,
	)

	if err == nil {
		t.Fatal(
			"expected capacity constraint error",
		)
	}

	var pgErr *pgconn.PgError

	if !errors.As(
		err,
		&pgErr,
	) {
		t.Fatalf(
			"expected PostgreSQL error, got %v",
			err,
		)
	}

	if pgErr.ConstraintName != "courses_capacity_check" {
		t.Fatalf(
			"expected courses_capacity_check, got %s",
			pgErr.ConstraintName,
		)
	}
}

func TestCourseRepository_GetByID(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_get_by_id_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	description := "根据 ID 查询的课程"

	capacity := 50

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Course Query",
		&description,
		&capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	course, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if course.ID != createdCourse.ID {
		t.Fatalf(
			"expected course ID %s, got %s",
			createdCourse.ID,
			course.ID,
		)
	}

	if course.TeacherID != teacherID {
		t.Fatalf(
			"expected teacher ID %s, got %s",
			teacherID,
			course.TeacherID,
		)
	}

	if course.Title != "Course Query" {
		t.Fatalf(
			"expected title Course Query, got %s",
			course.Title,
		)
	}

	if course.Description == nil ||
		*course.Description != description {

		t.Fatal(
			"unexpected course description",
		)
	}

	if course.Capacity == nil ||
		*course.Capacity != capacity {

		t.Fatal(
			"unexpected course capacity",
		)
	}

	if course.Status != model.CourseStatusDraft {
		t.Fatalf(
			"expected status draft, got %s",
			course.Status,
		)
	}

	if !course.CreatedAt.Equal(
		createdCourse.CreatedAt,
	) {
		t.Fatal(
			"unexpected created time",
		)
	}

	if !course.UpdatedAt.Equal(
		createdCourse.UpdatedAt,
	) {
		t.Fatal(
			"unexpected updated time",
		)
	}
}

func TestCourseRepository_GetByID_NullableFields(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_get_nullable_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Nullable Query Course",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	course, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if course.Description != nil {
		t.Fatal(
			"expected nil description",
		)
	}

	if course.Capacity != nil {
		t.Fatal(
			"expected nil capacity",
		)
	}
}

func TestCourseRepository_GetByID_NotFound(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	_, err := repo.GetByID(
		context.Background(),
		"00000000-0000-0000-0000-000000000000",
	)

	if !errors.Is(
		err,
		ErrCourseNotFound,
	) {
		t.Fatalf(
			"expected ErrCourseNotFound, got %v",
			err,
		)
	}
}

func TestCourseRepository_ListByTeacher(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_list_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	otherTeacherID := createTestTeacher(
		t,
		pool,
		"course_list_other_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				otherTeacherID,
			)
		},
	)

	olderCourse := createTestCourseForList(
		t,
		pool,
		repo,
		teacherID,
		"Older Course",
	)

	middleCourse := createTestCourseForList(
		t,
		pool,
		repo,
		teacherID,
		"Middle Course",
	)

	newestCourse := createTestCourseForList(
		t,
		pool,
		repo,
		teacherID,
		"Newest Course",
	)

	otherCourse := createTestCourseForList(
		t,
		pool,
		repo,
		otherTeacherID,
		"Other Teacher Course",
	)

	setTestCourseCreatedAt(
		t,
		pool,
		olderCourse.ID,
		time.Date(
			2026,
			time.August,
			1,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestCourseCreatedAt(
		t,
		pool,
		middleCourse.ID,
		time.Date(
			2026,
			time.August,
			2,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestCourseCreatedAt(
		t,
		pool,
		newestCourse.ID,
		time.Date(
			2026,
			time.August,
			3,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestCourseCreatedAt(
		t,
		pool,
		otherCourse.ID,
		time.Date(
			2026,
			time.August,
			4,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	firstPage, err := repo.ListByTeacher(
		context.Background(),
		teacherID,
		2,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(firstPage) != 2 {
		t.Fatalf(
			"expected 2 courses, got %d",
			len(firstPage),
		)
	}

	if firstPage[0].ID != newestCourse.ID {
		t.Fatalf(
			"expected newest course first, got %s",
			firstPage[0].Title,
		)
	}

	if firstPage[1].ID != middleCourse.ID {
		t.Fatalf(
			"expected middle course second, got %s",
			firstPage[1].Title,
		)
	}

	secondPage, err := repo.ListByTeacher(
		context.Background(),
		teacherID,
		2,
		2,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(secondPage) != 1 {
		t.Fatalf(
			"expected 1 course, got %d",
			len(secondPage),
		)
	}

	if secondPage[0].ID != olderCourse.ID {
		t.Fatalf(
			"expected older course on second page, got %s",
			secondPage[0].Title,
		)
	}

	for _, course := range firstPage {

		if course.TeacherID != teacherID {
			t.Fatalf(
				"unexpected teacher ID %s",
				course.TeacherID,
			)
		}
	}
}

func TestCourseRepository_ListByTeacher_Empty(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_empty_list_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	courses, err := repo.ListByTeacher(
		context.Background(),
		teacherID,
		20,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if courses == nil {
		t.Fatal(
			"expected empty non-nil course slice",
		)
	}

	if len(courses) != 0 {
		t.Fatalf(
			"expected no courses, got %d",
			len(courses),
		)
	}
}

func TestCourseRepository_SearchPublished(t *testing.T) {
	pool := setupCourseListTestDB(t)
	repo := NewCourseRepository(pool)
	chenID := createTestTeacher(t, pool, "陈老师_Alpha")
	otherID := createTestTeacher(t, pool, "陈老师XAlpha")
	older := createTestCourseForList(t, pool, repo, chenID, "Go_100% 入门")
	newer := createTestCourseForList(t, pool, repo, chenID, "高等数学")
	other := createTestCourseForList(t, pool, repo, otherID, "GoX100Y 入门")
	draft := createTestCourseForList(t, pool, repo, chenID, "Go_100% 草稿")
	archived := createTestCourseForList(t, pool, repo, chenID, "Go_100% 归档")
	created := time.Now().UTC()
	setTestCourseCreatedAt(t, pool, older.ID, created.Add(-time.Minute))
	setTestCourseCreatedAt(t, pool, newer.ID, created)
	for _, course := range []*model.Course{older, newer, other} {
		setTestCourseStatus(t, pool, course.ID, model.CourseStatusPublished)
	}
	setTestCourseStatus(t, pool, draft.ID, model.CourseStatusDraft)
	setTestCourseStatus(t, pool, archived.ID, model.CourseStatusArchived)

	for _, test := range []struct {
		name   string
		search model.CourseSearch
		offset int
		want   []string
	}{
		{"course title and literal wildcards", model.CourseSearch{Field: model.CourseSearchByName, Keyword: "gO_100%"}, 0, []string{older.ID}},
		{"partial teacher username, case and ordering", model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "陈老师_aLp", Match: model.TeacherNameMatchPartial}, 0, []string{newer.ID, older.ID}},
		{"exact teacher username", model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "陈老师_Alpha", Match: model.TeacherNameMatchExact}, 0, []string{newer.ID, older.ID}},
		{"exact username does not match a prefix", model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "陈老师", Match: model.TeacherNameMatchExact}, 0, nil},
		{"exact username is case sensitive", model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "陈老师_alpha", Match: model.TeacherNameMatchExact}, 0, nil},
		{"teacher ID and pagination", model.CourseSearch{Field: model.CourseSearchByTeacherID, Keyword: strings.ToUpper(chenID)}, 1, []string{older.ID}},
		{"missing course title", model.CourseSearch{Field: model.CourseSearchByName, Keyword: "不存在的课程"}, 0, nil},
		{"missing teacher username", model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "不存在的老师"}, 0, nil},
		{"missing teacher ID", model.CourseSearch{Field: model.CourseSearchByTeacherID, Keyword: "00000000-0000-0000-0000-000000000001"}, 0, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			courses, err := repo.SearchPublished(t.Context(), test.search, 20, test.offset)
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 0, len(courses))
			for _, course := range courses {
				ids = append(ids, course.ID)
			}
			if !slices.Equal(ids, test.want) {
				t.Fatalf("got course IDs %v, want %v", ids, test.want)
			}
		})
	}
}

func TestCourseRepository_ListPublished(
	t *testing.T,
) {

	pool := setupCourseListTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	firstTeacherID := createTestTeacher(
		t,
		pool,
		"published_list_teacher_one",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				firstTeacherID,
			)
		},
	)

	secondTeacherID := createTestTeacher(
		t,
		pool,
		"published_list_teacher_two",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				secondTeacherID,
			)
		},
	)

	olderPublished := createTestCourseForList(
		t,
		pool,
		repo,
		firstTeacherID,
		"Older Published Course",
	)

	middlePublished := createTestCourseForList(
		t,
		pool,
		repo,
		secondTeacherID,
		"Middle Published Course",
	)

	newestPublished := createTestCourseForList(
		t,
		pool,
		repo,
		firstTeacherID,
		"Newest Published Course",
	)

	draftCourse := createTestCourseForList(
		t,
		pool,
		repo,
		firstTeacherID,
		"Draft Course",
	)

	archivedCourse := createTestCourseForList(
		t,
		pool,
		repo,
		secondTeacherID,
		"Archived Course",
	)

	setTestCourseStatus(
		t,
		pool,
		olderPublished.ID,
		model.CourseStatusPublished,
	)

	setTestCourseStatus(
		t,
		pool,
		middlePublished.ID,
		model.CourseStatusPublished,
	)

	setTestCourseStatus(
		t,
		pool,
		newestPublished.ID,
		model.CourseStatusPublished,
	)

	setTestCourseStatus(
		t,
		pool,
		archivedCourse.ID,
		model.CourseStatusArchived,
	)

	setTestCourseCreatedAt(
		t,
		pool,
		olderPublished.ID,
		time.Date(
			2026,
			time.August,
			1,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestCourseCreatedAt(
		t,
		pool,
		middlePublished.ID,
		time.Date(
			2026,
			time.August,
			2,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestCourseCreatedAt(
		t,
		pool,
		newestPublished.ID,
		time.Date(
			2026,
			time.August,
			3,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestCourseCreatedAt(
		t,
		pool,
		draftCourse.ID,
		time.Date(
			2026,
			time.August,
			4,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	setTestCourseCreatedAt(
		t,
		pool,
		archivedCourse.ID,
		time.Date(
			2026,
			time.August,
			5,
			12,
			0,
			0,
			0,
			time.UTC,
		),
	)

	firstPage, err := repo.ListPublished(
		context.Background(),
		2,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(firstPage) != 2 {
		t.Fatalf(
			"expected 2 courses, got %d",
			len(firstPage),
		)
	}

	if firstPage[0].ID != newestPublished.ID {
		t.Fatalf(
			"expected newest published course first, got %s",
			firstPage[0].Title,
		)
	}

	if firstPage[1].ID != middlePublished.ID {
		t.Fatalf(
			"expected middle published course second, got %s",
			firstPage[1].Title,
		)
	}

	secondPage, err := repo.ListPublished(
		context.Background(),
		2,
		2,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(secondPage) != 1 {
		t.Fatalf(
			"expected 1 course, got %d",
			len(secondPage),
		)
	}

	if secondPage[0].ID != olderPublished.ID {
		t.Fatalf(
			"expected older published course, got %s",
			secondPage[0].Title,
		)
	}

	allPublished := append(
		firstPage,
		secondPage...,
	)

	for _, course := range allPublished {

		if course.Status != model.CourseStatusPublished {
			t.Fatalf(
				"unexpected course status %s",
				course.Status,
			)
		}
	}
}

func TestCourseRepository_ListPublished_Empty(
	t *testing.T,
) {

	pool := setupCourseListTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"published_empty_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	createTestCourseForList(
		t,
		pool,
		repo,
		teacherID,
		"Draft Only Course",
	)

	archivedCourse := createTestCourseForList(
		t,
		pool,
		repo,
		teacherID,
		"Archived Only Course",
	)

	setTestCourseStatus(
		t,
		pool,
		archivedCourse.ID,
		model.CourseStatusArchived,
	)

	courses, err := repo.ListPublished(
		context.Background(),
		20,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if courses == nil {
		t.Fatal(
			"expected empty non-nil course slice",
		)
	}

	if len(courses) != 0 {
		t.Fatalf(
			"expected no published courses, got %d",
			len(courses),
		)
	}
}

// These two global-list tests need an empty relation, not an empty shared DB.
// One connection keeps both temporary tables on that connection; other tests
// and existing demo courses remain untouched. Constraints are not under test
// here: LIKE preserves columns/checks/indexes; no fake rows enter public.
func setupCourseListTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	source := setupTestDB(t)
	config := source.Config().Copy()
	config.MaxConns = 1
	config.MinConns = 0
	previous := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if previous != nil {
			if err := previous(ctx, conn); err != nil {
				return err
			}
		}
		_, err := conn.Exec(ctx, `
			CREATE TEMP TABLE users (LIKE public.users INCLUDING ALL);
			CREATE TEMP TABLE courses (LIKE public.courses INCLUDING ALL)`)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("open isolated course list pool failed")
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("initialize isolated course list pool failed")
	}
	return pool
}

func setTestCourseStatus(
	t *testing.T,
	pool *pgxpool.Pool,
	courseID string,
	status string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE courses
		SET status = $2
		WHERE id = $1
		`,
		courseID,
		status,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func createTestCourseForList(
	t *testing.T,
	pool *pgxpool.Pool,
	repo *CourseRepository,
	teacherID string,
	title string,
) *model.Course {

	t.Helper()

	course, err := repo.Create(
		context.Background(),
		teacherID,
		title,
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				course.ID,
			)
		},
	)

	return course
}

func setTestCourseCreatedAt(
	t *testing.T,
	pool *pgxpool.Pool,
	courseID string,
	createdAt time.Time,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE courses
		SET created_at = $2
		WHERE id = $1
		`,
		courseID,
		createdAt,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func setTestCourseUpdatedAt(
	t *testing.T,
	pool *pgxpool.Pool,
	courseID string,
	updatedAt time.Time,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		UPDATE courses
		SET updated_at = $2
		WHERE id = $1
		`,
		courseID,
		updatedAt,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func createTestTeacher(
	t *testing.T,
	pool *pgxpool.Pool,
	username string,
) string {

	t.Helper()

	var teacherID string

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
		username,
		"fake_hash",
		"teacher",
	).Scan(
		&teacherID,
	)

	if err != nil {
		t.Fatal(err)
	}

	return teacherID
}

func cleanupTestCourse(
	t *testing.T,
	pool *pgxpool.Pool,
	courseID string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		DELETE FROM courses
		WHERE id = $1
		`,
		courseID,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func cleanupTestTeacher(
	t *testing.T,
	pool *pgxpool.Pool,
	teacherID string,
) {

	t.Helper()

	_, err := pool.Exec(
		context.Background(),
		`
		DELETE FROM users
		WHERE id = $1
		`,
		teacherID,
	)

	if err != nil {
		t.Fatal(err)
	}
}

func TestCourseRepository_UpdateStatus(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_update_status_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	description := "待发布课程"
	capacity := 30

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Publish Course",
		&description,
		&capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	previousUpdatedAt := time.Date(
		2000,
		time.January,
		1,
		0,
		0,
		0,
		0,
		time.UTC,
	)

	setTestCourseUpdatedAt(
		t,
		pool,
		createdCourse.ID,
		previousUpdatedAt,
	)

	updatedCourse, err := repo.UpdateStatus(
		context.Background(),
		createdCourse.ID,
		model.CourseStatusDraft,
		model.CourseStatusPublished,
	)

	if err != nil {
		t.Fatal(err)
	}

	if updatedCourse.ID != createdCourse.ID {
		t.Fatalf(
			"expected course ID %s, got %s",
			createdCourse.ID,
			updatedCourse.ID,
		)
	}

	if updatedCourse.TeacherID != teacherID {
		t.Fatalf(
			"expected teacher ID %s, got %s",
			teacherID,
			updatedCourse.TeacherID,
		)
	}

	if updatedCourse.Status != model.CourseStatusPublished {
		t.Fatalf(
			"expected status published, got %s",
			updatedCourse.Status,
		)
	}

	if updatedCourse.Title != "Publish Course" {
		t.Fatalf(
			"expected title Publish Course, got %s",
			updatedCourse.Title,
		)
	}

	if updatedCourse.Description == nil ||
		*updatedCourse.Description != description {

		t.Fatal(
			"unexpected course description",
		)
	}

	if updatedCourse.Capacity == nil ||
		*updatedCourse.Capacity != capacity {

		t.Fatal(
			"unexpected course capacity",
		)
	}

	if !updatedCourse.UpdatedAt.After(
		previousUpdatedAt,
	) {
		t.Fatal(
			"expected updated_at to change",
		)
	}

	storedCourse, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if storedCourse.Status != model.CourseStatusPublished {
		t.Fatalf(
			"expected stored status published, got %s",
			storedCourse.Status,
		)
	}
}

func TestCourseRepository_UpdateStatus_Conflict(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_status_conflict_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Conflict Course",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	previousUpdatedAt := time.Date(
		2000,
		time.January,
		1,
		0,
		0,
		0,
		0,
		time.UTC,
	)

	setTestCourseUpdatedAt(
		t,
		pool,
		createdCourse.ID,
		previousUpdatedAt,
	)

	_, err = repo.UpdateStatus(
		context.Background(),
		createdCourse.ID,
		model.CourseStatusPublished,
		model.CourseStatusArchived,
	)

	if !errors.Is(
		err,
		ErrCourseStatusConflict,
	) {
		t.Fatalf(
			"expected ErrCourseStatusConflict, got %v",
			err,
		)
	}

	storedCourse, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if storedCourse.Status != model.CourseStatusDraft {
		t.Fatalf(
			"expected status to remain draft, got %s",
			storedCourse.Status,
		)
	}

	if !storedCourse.UpdatedAt.Equal(
		previousUpdatedAt,
	) {
		t.Fatal(
			"updated_at must not change after conflict",
		)
	}
}

func TestCourseRepository_UpdateStatus_InvalidStatus(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_invalid_status_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Invalid Status Course",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	_, err = repo.UpdateStatus(
		context.Background(),
		createdCourse.ID,
		model.CourseStatusDraft,
		"deleted",
	)

	if err == nil {
		t.Fatal(
			"expected status constraint error",
		)
	}

	var pgErr *pgconn.PgError

	if !errors.As(
		err,
		&pgErr,
	) {
		t.Fatalf(
			"expected PostgreSQL error, got %v",
			err,
		)
	}

	if pgErr.ConstraintName != "courses_status_check" {
		t.Fatalf(
			"expected courses_status_check, got %s",
			pgErr.ConstraintName,
		)
	}

	storedCourse, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if storedCourse.Status != model.CourseStatusDraft {
		t.Fatalf(
			"expected status to remain draft, got %s",
			storedCourse.Status,
		)
	}
}

func TestCourseRepository_UpdateDetails(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_update_details_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	oldDescription := "Original description"
	oldCapacity := 20

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Original Course",
		&oldDescription,
		&oldCapacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	previousUpdatedAt := time.Date(
		2000,
		time.January,
		1,
		0,
		0,
		0,
		0,
		time.UTC,
	)

	setTestCourseUpdatedAt(
		t,
		pool,
		createdCourse.ID,
		previousUpdatedAt,
	)

	newDescription := "Updated description"
	newCapacity := 50

	updatedCourse, err := repo.UpdateDetails(
		context.Background(),
		createdCourse.ID,
		previousUpdatedAt,
		"Updated Course",
		&newDescription,
		&newCapacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	if updatedCourse.ID != createdCourse.ID {
		t.Fatalf(
			"expected course ID %s, got %s",
			createdCourse.ID,
			updatedCourse.ID,
		)
	}

	if updatedCourse.TeacherID != teacherID {
		t.Fatalf(
			"expected teacher ID %s, got %s",
			teacherID,
			updatedCourse.TeacherID,
		)
	}

	if updatedCourse.Title != "Updated Course" {
		t.Fatalf(
			"expected title Updated Course, got %s",
			updatedCourse.Title,
		)
	}

	if updatedCourse.Description == nil ||
		*updatedCourse.Description != newDescription {

		t.Fatal(
			"unexpected updated description",
		)
	}

	if updatedCourse.Capacity == nil ||
		*updatedCourse.Capacity != newCapacity {

		t.Fatal(
			"unexpected updated capacity",
		)
	}

	if updatedCourse.Status != model.CourseStatusDraft {
		t.Fatalf(
			"expected status draft, got %s",
			updatedCourse.Status,
		)
	}

	if !updatedCourse.UpdatedAt.After(
		previousUpdatedAt,
	) {
		t.Fatal(
			"expected updated_at to increase",
		)
	}

	storedCourse, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if storedCourse.Title != "Updated Course" {
		t.Fatalf(
			"expected stored title Updated Course, got %s",
			storedCourse.Title,
		)
	}

	if storedCourse.Description == nil ||
		*storedCourse.Description != newDescription {

		t.Fatal(
			"unexpected stored description",
		)
	}

	if storedCourse.Capacity == nil ||
		*storedCourse.Capacity != newCapacity {

		t.Fatal(
			"unexpected stored capacity",
		)
	}
}

func TestCourseRepository_UpdateDetails_NullableFields(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_update_nullable_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	description := "Description to clear"
	capacity := 30

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Nullable Course",
		&description,
		&capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	previousUpdatedAt := time.Date(
		2000,
		time.January,
		2,
		0,
		0,
		0,
		0,
		time.UTC,
	)

	setTestCourseUpdatedAt(
		t,
		pool,
		createdCourse.ID,
		previousUpdatedAt,
	)

	updatedCourse, err := repo.UpdateDetails(
		context.Background(),
		createdCourse.ID,
		previousUpdatedAt,
		"Nullable Course Updated",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	if updatedCourse.Description != nil {
		t.Fatal(
			"expected description to be nil",
		)
	}

	if updatedCourse.Capacity != nil {
		t.Fatal(
			"expected capacity to be nil",
		)
	}

	storedCourse, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if storedCourse.Description != nil {
		t.Fatal(
			"expected stored description to be nil",
		)
	}

	if storedCourse.Capacity != nil {
		t.Fatal(
			"expected stored capacity to be nil",
		)
	}
}

func TestCourseRepository_UpdateDetails_Conflict(
	t *testing.T,
) {

	pool := setupTestDB(t)

	repo := NewCourseRepository(
		pool,
	)

	teacherID := createTestTeacher(
		t,
		pool,
		"course_update_conflict_teacher",
	)

	t.Cleanup(
		func() {
			cleanupTestTeacher(
				t,
				pool,
				teacherID,
			)
		},
	)

	description := "Original description"
	capacity := 40

	createdCourse, err := repo.Create(
		context.Background(),
		teacherID,
		"Original Course",
		&description,
		&capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(
		func() {
			cleanupTestCourse(
				t,
				pool,
				createdCourse.ID,
			)
		},
	)

	staleUpdatedAt := time.Date(
		2000,
		time.January,
		1,
		0,
		0,
		0,
		0,
		time.UTC,
	)

	actualUpdatedAt := time.Date(
		2000,
		time.January,
		2,
		0,
		0,
		0,
		0,
		time.UTC,
	)

	setTestCourseUpdatedAt(
		t,
		pool,
		createdCourse.ID,
		actualUpdatedAt,
	)

	newDescription := "Should not be stored"
	newCapacity := 100

	_, err = repo.UpdateDetails(
		context.Background(),
		createdCourse.ID,
		staleUpdatedAt,
		"Should Not Be Stored",
		&newDescription,
		&newCapacity,
	)

	if !errors.Is(
		err,
		ErrCourseUpdateConflict,
	) {
		t.Fatalf(
			"expected ErrCourseUpdateConflict, got %v",
			err,
		)
	}

	storedCourse, err := repo.GetByID(
		context.Background(),
		createdCourse.ID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if storedCourse.Title != "Original Course" {
		t.Fatalf(
			"expected title to remain unchanged, got %s",
			storedCourse.Title,
		)
	}

	if storedCourse.Description == nil ||
		*storedCourse.Description != description {

		t.Fatal(
			"description must remain unchanged after conflict",
		)
	}

	if storedCourse.Capacity == nil ||
		*storedCourse.Capacity != capacity {

		t.Fatal(
			"capacity must remain unchanged after conflict",
		)
	}

	if !storedCourse.UpdatedAt.Equal(
		actualUpdatedAt,
	) {
		t.Fatal(
			"updated_at must remain unchanged after conflict",
		)
	}
}

func TestCourseRepository_UpdateDetails_CapacityWithEnrollment(
	t *testing.T,
) {
	pool := setupTestDB(t)
	ctx := context.Background()

	initialCapacity := 3
	fixture := setupEnrollmentTest(
		t,
		pool,
		"cap_update_teacher",
		[]string{
			"cap_update_student_1",
			"cap_update_student_2",
			"cap_update_student_3",
		},
		&initialCapacity,
		model.CourseStatusPublished,
	)

	courseRepository := NewCourseRepository(pool)
	enrollmentRepository := NewEnrollmentRepository(pool)

	for _, studentID := range fixture.studentIDs[:2] {
		if _, err := enrollmentRepository.Enroll(
			ctx,
			fixture.course.ID,
			studentID,
		); err != nil {
			t.Fatal(err)
		}
	}

	current, err := courseRepository.GetByID(ctx, fixture.course.ID)
	if err != nil {
		t.Fatal(err)
	}

	description := "Capacity boundary test"
	largerCapacity := 4
	expanded, err := courseRepository.UpdateDetails(
		ctx,
		current.ID,
		current.UpdatedAt,
		"Expanded Course",
		&description,
		&largerCapacity,
	)
	if err != nil {
		t.Fatal(err)
	}

	equalCapacity := 2
	equal, err := courseRepository.UpdateDetails(
		ctx,
		current.ID,
		expanded.UpdatedAt,
		"Equal Capacity Course",
		&description,
		&equalCapacity,
	)
	if err != nil {
		t.Fatal(err)
	}
	if equal.Capacity == nil || *equal.Capacity != 2 {
		t.Fatalf("expected capacity 2, got %v", equal.Capacity)
	}

	_, err = enrollmentRepository.Enroll(
		ctx,
		current.ID,
		fixture.studentIDs[2],
	)
	if !errors.Is(err, ErrCourseCapacityReached) {
		t.Fatalf("expected capacity reached, got %v", err)
	}

	tooSmallCapacity := 1
	rejected, err := courseRepository.UpdateDetails(
		ctx,
		current.ID,
		equal.UpdatedAt,
		"Must Not Be Stored",
		&description,
		&tooSmallCapacity,
	)
	if rejected != nil ||
		!errors.Is(err, ErrCourseCapacityBelowEnrollment) {
		t.Fatalf(
			"expected capacity conflict and nil course, got course=%v, err=%v",
			rejected,
			err,
		)
	}

	stored, err := courseRepository.GetByID(ctx, current.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Title != equal.Title ||
		stored.Capacity == nil ||
		*stored.Capacity != equalCapacity ||
		!stored.UpdatedAt.Equal(equal.UpdatedAt) {
		t.Fatal("capacity conflict must leave the course unchanged")
	}

	_, err = courseRepository.UpdateDetails(
		ctx,
		current.ID,
		current.UpdatedAt,
		"Stale Update",
		&description,
		&tooSmallCapacity,
	)
	if !errors.Is(err, ErrCourseUpdateConflict) {
		t.Fatalf("expected version conflict first, got %v", err)
	}

	result, err := pool.Exec(
		ctx,
		`
		UPDATE course_enrollments
		SET status = $3
		WHERE course_id = $1
			AND student_id = $2
		`,
		current.ID,
		fixture.studentIDs[1],
		model.EnrollmentStatusWithdrawn,
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowsAffected() != 1 {
		t.Fatalf("expected one withdrawn enrollment, got %d", result.RowsAffected())
	}

	reduced, err := courseRepository.UpdateDetails(
		ctx,
		current.ID,
		equal.UpdatedAt,
		"Reduced Course",
		&description,
		&tooSmallCapacity,
	)
	if err != nil {
		t.Fatal(err)
	}
	if reduced.Capacity == nil || *reduced.Capacity != 1 {
		t.Fatalf("expected capacity 1, got %v", reduced.Capacity)
	}
	if count := countTestActiveEnrollments(t, pool, current.ID); count != 1 {
		t.Fatalf("expected one active enrollment, got %d", count)
	}

	unlimited, err := courseRepository.UpdateDetails(
		ctx,
		current.ID,
		reduced.UpdatedAt,
		"Unlimited Course",
		&description,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if unlimited.Capacity != nil {
		t.Fatalf("expected unlimited capacity, got %v", *unlimited.Capacity)
	}

	if _, err := enrollmentRepository.Enroll(
		ctx,
		current.ID,
		fixture.studentIDs[2],
	); err != nil {
		t.Fatalf("expected enrollment in unlimited course, got %v", err)
	}
}

func TestCourseRepository_UpdateDetails_ConcurrentEnroll(
	t *testing.T,
) {
	pool := setupTestDB(t)

	initialCapacity := 2
	fixture := setupEnrollmentTest(
		t,
		pool,
		"cap_race_teacher",
		[]string{"cap_race_student_1", "cap_race_student_2"},
		&initialCapacity,
		model.CourseStatusPublished,
	)

	courses := NewCourseRepository(pool)
	enrollments := NewEnrollmentRepository(pool)

	if _, err := enrollments.Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[0],
	); err != nil {
		t.Fatal(err)
	}

	before, err := courses.GetByID(
		context.Background(),
		fixture.course.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	type updateResult struct {
		course *model.Course
		err    error
	}

	start := make(chan struct{})
	updates := make(chan updateResult, 1)
	enrollmentErrors := make(chan error, 1)
	newCapacity := 1

	go func() {
		<-start
		course, err := courses.UpdateDetails(
			ctx,
			before.ID,
			before.UpdatedAt,
			"Concurrent Capacity",
			nil,
			&newCapacity,
		)
		updates <- updateResult{course: course, err: err}
	}()

	go func() {
		<-start
		_, err := enrollments.Enroll(
			ctx,
			before.ID,
			fixture.studentIDs[1],
		)
		enrollmentErrors <- err
	}()

	close(start)
	update := <-updates
	enrollmentErr := <-enrollmentErrors

	switch {
	case update.err == nil &&
		errors.Is(enrollmentErr, ErrCourseCapacityReached):
		// 缩容先完成，第二名学生看到满额。

	case errors.Is(update.err, ErrCourseCapacityBelowEnrollment) &&
		enrollmentErr == nil:
		// 报名先完成，教师不能缩到已选人数以下。

	default:
		t.Fatalf(
			"unexpected results: update=%v, enrollment=%v",
			update.err,
			enrollmentErr,
		)
	}

	stored, err := courses.GetByID(ctx, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	activeCount := countTestActiveEnrollments(t, pool, before.ID)

	if stored.Capacity == nil || activeCount > *stored.Capacity {
		t.Fatalf(
			"course exceeded capacity: active=%d, capacity=%v",
			activeCount,
			stored.Capacity,
		)
	}
}

// g9CourseLockTraceKey 标记当前查询是否取得了课程行锁。
type g9CourseLockTraceKey struct{}

// g9CourseLockTracer 在课程行锁查询完成后暂停事务。
// 此时数据库行锁仍由该事务持有，测试可以启动另一条真正等待锁的请求。
type g9CourseLockTracer struct {
	locked      chan struct{}
	release     chan struct{}
	lockedOnce  sync.Once
	releaseOnce sync.Once
}

func newG9CourseLockTracer() *g9CourseLockTracer {
	return &g9CourseLockTracer{
		locked:  make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (tracer *g9CourseLockTracer) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	if strings.Contains(data.SQL, "FROM courses") &&
		strings.Contains(data.SQL, "FOR UPDATE") {
		return context.WithValue(ctx, g9CourseLockTraceKey{}, true)
	}

	return ctx
}

func (tracer *g9CourseLockTracer) TraceQueryEnd(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryEndData,
) {
	if ctx.Value(g9CourseLockTraceKey{}) != true || data.Err != nil {
		return
	}

	tracer.lockedOnce.Do(func() {
		close(tracer.locked)
		<-tracer.release
	})
}

func (tracer *g9CourseLockTracer) resume() {
	tracer.releaseOnce.Do(func() {
		close(tracer.release)
	})
}

// newG9CourseTestPool 为某条测试请求创建独立数据库连接池。
// application_name 用于从 PostgreSQL 确认第二条请求确实正在等待锁。
func newG9CourseTestPool(
	t *testing.T,
	base *pgxpool.Pool,
	applicationName string,
	tracer pgx.QueryTracer,
) *pgxpool.Pool {
	t.Helper()

	config := base.Config()
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	config.ConnConfig.RuntimeParams["application_name"] = applicationName
	config.ConnConfig.Tracer = tracer

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}

	return pool
}

// waitForG9CourseLockWait 根据数据库实际状态等待，不按固定睡眠时间猜测顺序。
func waitForG9CourseLockWait(
	t *testing.T,
	pool *pgxpool.Pool,
	ctx context.Context,
	applicationName string,
) {
	t.Helper()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		var waiting bool
		err := pool.QueryRow(
			ctx,
			`
			SELECT EXISTS (
				SELECT 1
				FROM pg_stat_activity
				WHERE application_name = $1
					AND state = 'active'
					AND wait_event_type = 'Lock'
			)
			`,
			applicationName,
		).Scan(&waiting)
		if err != nil {
			t.Fatalf("查询数据库锁等待状态失败：%v", err)
		}
		if waiting {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("第二条请求未进入数据库锁等待：%v", ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestCourseRepository_UpdateDetails_ControlledLockOrders(
	t *testing.T,
) {
	scenarios := []struct {
		name            string
		suffix          string
		enrollmentFirst bool
		waiterName      string
	}{
		{
			name:            "报名先取得课程行锁",
			suffix:          "enroll",
			enrollmentFirst: true,
			waiterName:      "g9_update_waiter",
		},
		{
			name:            "缩容先取得课程行锁",
			suffix:          "update",
			enrollmentFirst: false,
			waiterName:      "g9_enroll_waiter",
		},
	}

	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			base := setupTestDB(t)

			initialCapacity := 2
			fixture := setupEnrollmentTest(
				t,
				base,
				"g9_order_"+scenario.suffix+"_teacher",
				[]string{
					"g9_order_" + scenario.suffix + "_student1",
					"g9_order_" + scenario.suffix + "_student2",
				},
				&initialCapacity,
				model.CourseStatusPublished,
			)

			baseEnrollments := NewEnrollmentRepository(base)
			if _, err := baseEnrollments.Enroll(
				context.Background(),
				fixture.course.ID,
				fixture.studentIDs[0],
			); err != nil {
				t.Fatal(err)
			}

			before, err := NewCourseRepository(base).GetByID(
				context.Background(),
				fixture.course.ID,
			)
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(
				context.Background(),
				10*time.Second,
			)
			defer cancel()

			tracer := newG9CourseLockTracer()
			firstPool := newG9CourseTestPool(
				t,
				base,
				"g9_first_"+scenario.suffix,
				tracer,
			)
			t.Cleanup(func() {
				tracer.resume()
				firstPool.Close()
			})

			waiterPool := newG9CourseTestPool(
				t,
				base,
				scenario.waiterName,
				nil,
			)
			t.Cleanup(func() {
				tracer.resume()
				waiterPool.Close()
			})

			type enrollmentOutcome struct {
				enrollment *model.CourseEnrollment
				err        error
			}
			type updateOutcome struct {
				course *model.Course
				err    error
			}

			enrollmentResults := make(chan enrollmentOutcome, 1)
			updateResults := make(chan updateOutcome, 1)
			newCapacity := 1

			startEnrollment := func(pool *pgxpool.Pool) {
				go func() {
					enrollment, err := NewEnrollmentRepository(pool).Enroll(
						ctx,
						before.ID,
						fixture.studentIDs[1],
					)
					enrollmentResults <- enrollmentOutcome{
						enrollment: enrollment,
						err:        err,
					}
				}()
			}

			startUpdate := func(pool *pgxpool.Pool) {
				go func() {
					course, err := NewCourseRepository(pool).UpdateDetails(
						ctx,
						before.ID,
						before.UpdatedAt,
						"G9 并发缩容",
						nil,
						&newCapacity,
					)
					updateResults <- updateOutcome{
						course: course,
						err:    err,
					}
				}()
			}

			if scenario.enrollmentFirst {
				startEnrollment(firstPool)
			} else {
				startUpdate(firstPool)
			}

			select {
			case <-tracer.locked:
				// 第一条请求已取得课程行锁，事务尚未继续。
			case <-ctx.Done():
				t.Fatalf("第一条请求未取得课程行锁：%v", ctx.Err())
			}

			if scenario.enrollmentFirst {
				startUpdate(waiterPool)
			} else {
				startEnrollment(waiterPool)
			}

			waitForG9CourseLockWait(
				t,
				base,
				ctx,
				scenario.waiterName,
			)
			tracer.resume()

			var enrollment enrollmentOutcome
			select {
			case enrollment = <-enrollmentResults:
			case <-ctx.Done():
				t.Fatalf("报名请求未结束：%v", ctx.Err())
			}

			var update updateOutcome
			select {
			case update = <-updateResults:
			case <-ctx.Done():
				t.Fatalf("缩容请求未结束：%v", ctx.Err())
			}

			wantCapacity := 1
			wantActive := 1

			if scenario.enrollmentFirst {
				if enrollment.err != nil || enrollment.enrollment == nil {
					t.Fatalf("先取得锁的报名应成功：%v", enrollment.err)
				}
				if update.course != nil ||
					!errors.Is(
						update.err,
						ErrCourseCapacityBelowEnrollment,
					) {
					t.Fatalf("后续缩容应被拒绝：%v", update.err)
				}

				wantCapacity = 2
				wantActive = 2
			} else {
				if update.err != nil ||
					update.course == nil ||
					update.course.Capacity == nil ||
					*update.course.Capacity != 1 {
					t.Fatalf("先取得锁的缩容应成功：%v", update.err)
				}
				if enrollment.enrollment != nil ||
					!errors.Is(
						enrollment.err,
						ErrCourseCapacityReached,
					) {
					t.Fatalf("后续报名应收到满额错误：%v", enrollment.err)
				}
			}

			stored, err := NewCourseRepository(base).GetByID(
				context.Background(),
				before.ID,
			)
			if err != nil {
				t.Fatal(err)
			}
			active := countTestActiveEnrollments(t, base, before.ID)

			if stored.Capacity == nil ||
				*stored.Capacity != wantCapacity ||
				active != wantActive {
				t.Fatalf(
					"最终课程状态错误：容量=%v，有效人数=%d",
					stored.Capacity,
					active,
				)
			}
		})
	}
}

func TestCourseRepository_UpdateDetails_CancelledAfterLockRollsBack(
	t *testing.T,
) {
	base := setupTestDB(t)

	initialCapacity := 2
	fixture := setupEnrollmentTest(
		t,
		base,
		"g9_cancel_teacher",
		[]string{"g9_cancel_student"},
		&initialCapacity,
		model.CourseStatusPublished,
	)

	if _, err := NewEnrollmentRepository(base).Enroll(
		context.Background(),
		fixture.course.ID,
		fixture.studentIDs[0],
	); err != nil {
		t.Fatal(err)
	}

	before, err := NewCourseRepository(base).GetByID(
		context.Background(),
		fixture.course.ID,
	)
	if err != nil {
		t.Fatal(err)
	}

	tracer := newG9CourseLockTracer()
	tracedPool := newG9CourseTestPool(
		t,
		base,
		"g9_cancel_update",
		tracer,
	)
	t.Cleanup(func() {
		tracer.resume()
		tracedPool.Close()
	})

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type updateOutcome struct {
		course *model.Course
		err    error
	}
	results := make(chan updateOutcome, 1)

	newCapacity := 1
	go func() {
		course, err := NewCourseRepository(tracedPool).UpdateDetails(
			ctx,
			before.ID,
			before.UpdatedAt,
			"不应保存的标题",
			nil,
			&newCapacity,
		)
		results <- updateOutcome{course: course, err: err}
	}()

	select {
	case <-tracer.locked:
		// 已在事务内取得课程行锁，但还未执行人数查询或更新。
	case <-ctx.Done():
		t.Fatalf("更新请求未取得课程行锁：%v", ctx.Err())
	}

	cancel()
	tracer.resume()

	select {
	case outcome := <-results:
		if outcome.course != nil || outcome.err == nil {
			t.Fatalf(
				"取消后不应返回成功结果：course=%v err=%v",
				outcome.course,
				outcome.err,
			)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消后的事务未结束")
	}

	// 能重新取得该行的锁，说明先前事务没有遗留未释放的行锁。
	checkCtx, stopCheck := context.WithTimeout(
		context.Background(),
		5*time.Second,
	)
	defer stopCheck()

	var lockedID string
	err = base.QueryRow(
		checkCtx,
		`
		SELECT id::text
		FROM courses
		WHERE id = $1
		FOR UPDATE
		`,
		before.ID,
	).Scan(&lockedID)
	if err != nil {
		t.Fatalf("取消后课程行锁未正常释放：%v", err)
	}

	stored, err := NewCourseRepository(base).GetByID(
		checkCtx,
		before.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Title != before.Title ||
		stored.Capacity == nil ||
		*stored.Capacity != *before.Capacity ||
		!stored.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("取消后的事务不应修改课程字段")
	}
}
