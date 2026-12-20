package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/wxw-wxw-wxw/starway/internal/cache"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/testdbschema"
)

func courseSearchTestDatabase(t *testing.T, ctx context.Context, migrations ...string) *pgxpool.Pool {
	t.Helper()
	if _, err := testdbschema.DSNFromEnv(); err != nil {
		t.Skip("TEST_DATABASE_URL missing")
	}
	env := testdbschema.New(t, "course_search_")
	if _, err := env.Pool.Exec(ctx, "CREATE TABLE courses (LIKE public.courses INCLUDING ALL)"); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		raw, err := os.ReadFile("../../migrations/" + migration)
		if err != nil {
			t.Fatal(err)
		}
		up, _, found := strings.Cut(string(raw), "-- +goose Down")
		if !found {
			t.Fatal("migration must include its Up and Down scripts")
		}
		if _, err := env.Pool.Exec(ctx, up); err != nil {
			t.Fatal(err)
		}
	}
	return env.Pool
}

func courseSearchTestUser(t *testing.T, ctx context.Context, users *repository.UserRepository, username, role string) *model.User {
	t.Helper()
	user, err := users.Create(ctx, username, "synthetic", role)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

type courseUUIDTestRepository struct {
	teacherNameSearchTestRepository
	detailQueries int
}

func (r *courseUUIDTestRepository) GetByID(ctx context.Context, id string) (*model.Course, error) {
	r.detailQueries++
	return r.CourseRepository.GetByID(ctx, id)
}

func TestCourseAndTeacherUUIDBloomIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool := courseSearchTestDatabase(t, ctx, "20261207010000_create_course_uuid_search_generation.sql")
	users := repository.NewUserRepository(pool)
	repo := &courseUUIDTestRepository{
		teacherNameSearchTestRepository: teacherNameSearchTestRepository{
			CourseRepository: repository.NewCourseRepository(pool),
		},
	}
	service := NewCourseService(users, repo)
	reader := courseSearchTestUser(t, ctx, users, "uuid_reader", model.UserRoleStudent)
	owner := courseSearchTestUser(t, ctx, users, "uuid_owner", model.UserRoleTeacher)
	draft, err := service.CreateCourse(ctx, owner.ID, "草稿也必须进入 UUID 集合", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetCourse(ctx, owner.ID, draft.ID); err != nil {
		t.Fatal(err)
	}
	for service.courseUUIDs.snapshot.Load() == nil {
		if err := ctx.Err(); err != nil {
			t.Fatalf("UUID 过滤器未就绪：%v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := service.GetCourse(ctx, reader.ID, draft.ID); !errors.Is(err, ErrCourseAccessForbidden) {
		t.Fatalf("课程存在时仍需要检查可见权限：%v", err)
	}
	detailsBefore, searchBefore := repo.detailQueries, repo.queries
	for i := range 64 {
		id := fmt.Sprintf("abc00100-0000-4000-8000-%012x", i)
		if _, err := service.GetCourse(ctx, reader.ID, id); !errors.Is(err, repository.ErrCourseNotFound) {
			t.Fatalf("不存在的课程编号应返回 404 对应错误：%v", err)
		}
		search := model.CourseSearch{Field: model.CourseSearchByTeacherID, Keyword: id}
		if courses, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0); err != nil || len(courses) != 0 {
			t.Fatalf("不存在的教师编号应返回空页：%v / %v", courses, err)
		}
	}
	if repo.detailQueries != detailsBefore || repo.queries != searchBefore {
		t.Fatalf("无效 UUID 不该查课程表：%d 次详情查询，%d 次搜索查询", repo.detailQueries-detailsBefore, repo.queries-searchBefore)
	}
	t.Log("64 个无效课程 UUID 和 64 个无效教师 UUID 共发起 0 次课程表查询")

	newTeacher := courseSearchTestUser(t, ctx, users, "uuid_new_owner", model.UserRoleTeacher)
	newCourse, err := service.CreateCourse(ctx, newTeacher.ID, "新课程编号", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if course, err := service.GetCourse(ctx, newTeacher.ID, strings.ToUpper(newCourse.ID)); err != nil || course.ID != newCourse.ID {
		t.Fatalf("旧快照存在时也应立即查到新课程：%v / %v", course, err)
	}
	if _, err := service.UpdateCourseStatus(ctx, newTeacher.ID, newCourse.ID, model.CourseStatusPublished); err != nil {
		t.Fatal(err)
	}
	search := model.CourseSearch{Field: model.CourseSearchByTeacherID, Keyword: strings.ToUpper(newTeacher.ID)}
	if courses, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0); err != nil || len(courses) != 1 || courses[0].ID != newCourse.ID {
		t.Fatalf("新教师发布课程后应立即按编号查到：%v / %v", courses, err)
	}
}

func TestNameSearchEmptyCacheIntegration(t *testing.T) {
	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("TEST_REDIS_URL missing")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool := courseSearchTestDatabase(t, ctx, "20261207000000_create_teacher_name_search_generation.sql")
	users := repository.NewUserRepository(pool)
	repo := &teacherNameSearchTestRepository{CourseRepository: repository.NewCourseRepository(pool)}
	client, err := cache.NewRedisClientFromURL(redisURL, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	namespace := fmt.Sprintf("starway:test:name-empty:%d", time.Now().UnixNano())
	pageCache, err := cache.NewRedisPublishedCourseListCache(client, namespace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
		defer cleanupCancel()
		_ = client.Del(cleanupCtx, namespace+":generation").Err()
	})
	primary := NewCourseService(users, repo, pageCache)
	secondary := NewCourseService(users, repo, pageCache)
	reader := courseSearchTestUser(t, ctx, users, "negative_reader", model.UserRoleStudent)
	owner := courseSearchTestUser(t, ctx, users, "陈老师_负缓存", model.UserRoleTeacher)
	draft, err := primary.CreateCourse(ctx, owner.ID, "离散数学", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	course, err := primary.UpdateCourseStatus(ctx, owner.ID, draft.ID, model.CourseStatusPublished)
	if err != nil {
		t.Fatal(err)
	}

	slotCount := func() int {
		t.Helper()
		count := 0
		cursor := uint64(0)
		for {
			keys, next, err := client.Scan(ctx, cursor, namespace+":search-miss:v1:*", 100).Result()
			if err != nil {
				t.Fatal(err)
			}
			count += len(keys)
			if next == 0 {
				return count
			}
			cursor = next
		}
	}
	searchOn := func(service *CourseService, search model.CourseSearch, want int) {
		t.Helper()
		result, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0)
		if err != nil || len(result) != want {
			t.Fatalf("搜索结果不符：%+v，返回 %v，错误 %v", search, result, err)
		}
	}

	titleSearch := model.CourseSearch{Field: model.CourseSearchByName, Keyword: "线性代数"}
	searchOn(primary, titleSearch, 0)
	if repo.queries != 1 || slotCount() != 0 {
		t.Fatal("首次查空只应记在本机")
	}
	searchOn(primary, titleSearch, 0)
	if slotCount() != 1 {
		t.Fatal("重复的首页空搜索应该写入共享 Redis")
	}
	searchOn(secondary, titleSearch, 0)
	if repo.queries != 1 {
		t.Fatalf("两实例重复空查询应合计只查一次，实际 %d", repo.queries)
	}
	t.Log("同一空课名重复查询三次，两个实例合计只执行一次课程查询")

	for i := range 32 {
		searchOn(primary, model.CourseSearch{Field: model.CourseSearchByName, Keyword: fmt.Sprintf("一次性空关键词-%d", i)}, 0)
	}
	if slotCount() != 1 {
		t.Fatal("一次性空关键词不应增添 Redis 缓存记录")
	}
	t.Log("32 个不同的一次性空关键词新增 0 个 Redis 搜索记录")

	title := "线性代数导论"
	if _, err := primary.UpdateCourseDetails(ctx, owner.ID, course.ID, UpdateCourseDetailsInput{
		ExpectedUpdatedAt: course.UpdatedAt, TitleProvided: true, Title: &title,
	}); err != nil {
		t.Fatal(err)
	}
	searchOn(secondary, titleSearch, 1)

	teacherSearch := model.CourseSearch{
		Field: model.CourseSearchByTeacherName, Match: model.TeacherNameMatchPartial, Keyword: "新用户名",
	}
	before := repo.queries
	searchOn(primary, teacherSearch, 0)
	searchOn(primary, teacherSearch, 0)
	searchOn(secondary, teacherSearch, 0)
	if repo.queries != before+1 {
		t.Fatal("两实例重复教师包含搜索应共享空结果")
	}
	if _, err := pool.Exec(ctx, "UPDATE users SET username = $2 WHERE id = $1", owner.ID, "教师新用户名"); err != nil {
		t.Fatal(err)
	}
	searchOn(secondary, teacherSearch, 1)
	t.Log("课程改名及教师改用户名后，原先查空的词立即命中新结果")
}

func TestPublishedNameSearchSharesEmptyQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var queries atomic.Int32
		repo := &fakeCourseRepository{searchPublished: func(ctx context.Context, _ model.CourseSearch, _, _ int) ([]model.Course, error) {
			queries.Add(1)
			select {
			case <-release:
				return []model.Course{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		service := NewCourseService(courseListTestUsers{}, repo)
		search := model.CourseSearch{Field: model.CourseSearchByName, Keyword: "同一个未找到的课程"}
		const readers = 32
		results := make(chan error, readers)
		for range readers {
			go func() {
				courses, err := service.SearchPublishedCourses(t.Context(), "student", search, 20, 0)
				if err == nil && len(courses) != 0 {
					err = fmt.Errorf("expected an empty page, got %d courses", len(courses))
				}
				results <- err
			}()
		}
		synctest.Wait()
		close(release)
		for range readers {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if queries.Load() != 1 {
			t.Fatalf("32 overlapping empty searches should share one query, got %d", queries.Load())
		}
	})
}
