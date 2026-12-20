package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

type teacherNameSearchTestRepository struct {
	*repository.CourseRepository
	queries int
}

func (r *teacherNameSearchTestRepository) SearchPublished(
	ctx context.Context, search model.CourseSearch, limit int, offset int,
) ([]model.Course, error) {
	r.queries++
	return r.CourseRepository.SearchPublished(ctx, search, limit, offset)
}

func TestExactTeacherNameSearchBloomIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := courseSearchTestDatabase(t, ctx, "20261207000000_create_teacher_name_search_generation.sql")
	users := repository.NewUserRepository(pool)
	courses := &teacherNameSearchTestRepository{CourseRepository: repository.NewCourseRepository(pool)}
	service := NewCourseService(users, courses)
	reader, err := users.Create(ctx, "bloom_search_reader", "synthetic", model.UserRoleStudent)
	if err != nil {
		t.Fatal(err)
	}
	publishTeacherCourse := func(username string) string {
		t.Helper()
		teacher, err := users.Create(ctx, username, "synthetic", model.UserRoleTeacher)
		if err != nil {
			t.Fatal(err)
		}
		draft, err := courses.Create(ctx, teacher.ID, username+" 的课", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		course, err := courses.UpdateStatus(ctx, draft.ID, model.CourseStatusDraft, model.CourseStatusPublished)
		if err != nil {
			t.Fatal(err)
		}
		return course.ID
	}
	partialCourseID := publishTeacherCourse("陈老师_数学")
	search := model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "陈老师"}

	if result, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0); err != nil || len(result) != 0 {
		t.Fatalf("default should be an exact miss while the filter warms up: result=%v err=%v", result, err)
	}
	for service.teacherNames.snapshot.Load() == nil {
		if err := ctx.Err(); err != nil {
			t.Fatalf("teacher name filter never became ready: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	queries := courses.queries
	if result, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0); err != nil || len(result) != 0 || courses.queries != queries {
		t.Fatalf("a warm filter should skip the course query for a missing exact name: result=%v err=%v queries=%d", result, err, courses.queries)
	}
	t.Log("默认精确匹配的不存在用户名被过滤，课程查询次数为 0")

	search.Match = model.TeacherNameMatchPartial
	if result, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0); err != nil || len(result) != 1 || result[0].ID != partialCourseID {
		t.Fatalf("partial mode should still find the longer username: result=%v err=%v", result, err)
	}
	previousGeneration := service.teacherNames.snapshot.Load().generation
	exactCourseID := publishTeacherCourse("陈老师")
	if _, generation, err := courses.TeacherNameSearchState(ctx, reader.ID); err != nil || generation == previousGeneration {
		t.Fatalf("committing the new teacher should move the database generation: generation=%q err=%v", generation, err)
	}
	search.Match = model.TeacherNameMatchExact
	if result, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0); err != nil || len(result) != 1 || result[0].ID != exactCourseID {
		t.Fatalf("a new teacher must be searchable before the filter refreshes: result=%v err=%v", result, err)
	}
	t.Log("新注册教师即使在旧过滤器快照仍存在时，也能立即按完整用户名查到")

	if _, err := pool.Exec(ctx, "UPDATE users SET status = 'disabled' WHERE id = $1", reader.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SearchPublishedCourses(ctx, reader.ID, search, 20, 0); !errors.Is(err, ErrUserDisabled) {
		t.Fatalf("disabled reader should be rejected: %v", err)
	}
}
