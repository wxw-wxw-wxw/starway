package service

import (
	"errors"
	"fmt"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

func TestPublishedCoursePaginationIntegration(t *testing.T) {
	ctx := t.Context()
	pool := courseSearchTestDatabase(t, ctx,
		"20261207000000_create_teacher_name_search_generation.sql",
		"20261207010000_create_course_uuid_search_generation.sql",
		"20261207020000_index_published_course_pagination.sql",
	)
	users := repository.NewUserRepository(pool)
	reader := courseSearchTestUser(t, ctx, users, "pagination_reader", model.UserRoleStudent)
	owner := courseSearchTestUser(t, ctx, users, "分页课程教师", model.UserRoleTeacher)
	other := courseSearchTestUser(t, ctx, users, "其他教师", model.UserRoleTeacher)
	if _, err := pool.Exec(ctx, `
		INSERT INTO courses (id, teacher_id, title, status, created_at)
		SELECT ('10000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
			CASE WHEN n <= 440 THEN $1::uuid ELSE $2::uuid END,
			CASE WHEN n <= 440 THEN '线性代数' ELSE '离散数学' END,
			CASE WHEN n <= 443 THEN 'published' ELSE 'draft' END,
			'2026-12-07T10:00:00.123456Z'::timestamptz
		FROM generate_series(1, 444) AS n
	`, owner.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	service := NewCourseService(users, repository.NewCourseRepository(pool))
	const limit, lastDirectPageOffset = 20, 380

	for _, tc := range []struct {
		name   string
		search *model.CourseSearch
		total  int
	}{
		{name: "all published", total: 443},
		{name: "course title", search: &model.CourseSearch{Field: model.CourseSearchByName, Keyword: "代数"}, total: 440},
		{name: "teacher ID", search: &model.CourseSearch{Field: model.CourseSearchByTeacherID, Keyword: owner.ID}, total: 440},
		{name: "teacher exact", search: &model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: owner.Username}, total: 440},
		{name: "teacher contains", search: &model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "分页", Match: model.TeacherNameMatchPartial}, total: 440},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(offset int, cursor string) PublishedCoursePage {
				t.Helper()
				page, err := service.ListPublishedCoursePage(ctx, reader.ID, tc.search, limit, offset, cursor)
				if err != nil {
					t.Fatal(err)
				}
				return page
			}
			if _, err := service.ListPublishedCoursePage(ctx, reader.ID, tc.search, limit, 400, ""); !errors.Is(err, ErrPublishedCourseCursorRequired) {
				t.Fatalf("page 21 must require a cursor, got %v", err)
			}
			page := read(lastDirectPageOffset, "")
			if len(page.Courses) != limit || page.NextCursor == "" {
				t.Fatal("page 20 must be directly addressable and issue a cursor")
			}
			seen := lastDirectPageOffset
			for {
				if len(page.Courses) != min(tc.total-seen, limit) {
					t.Fatalf("wrong page size at row %d: %d", seen, len(page.Courses))
				}
				for _, course := range page.Courses {
					want := fmt.Sprintf("10000000-0000-4000-8000-%012d", tc.total-seen)
					if course.ID != want {
						t.Fatalf("row %d: got %s, want %s", seen, course.ID, want)
					}
					seen++
				}
				if page.NextCursor == "" {
					break
				}
				if seen >= tc.total {
					t.Fatal("the last cursor page must omit the next cursor")
				}
				page = read(0, page.NextCursor)
			}
			if seen != tc.total {
				t.Fatalf("stopped at %d of %d rows", seen, tc.total)
			}
		})
	}

	search := &model.CourseSearch{Field: model.CourseSearchByName, Keyword: "代数"}
	page20, err := service.ListPublishedCoursePage(ctx, reader.ID, search, limit, lastDirectPageOffset, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListPublishedCoursePage(ctx, reader.ID, nil, limit, 0, page20.NextCursor); !errors.Is(err, ErrInvalidPublishedCourseCursor) {
		t.Fatalf("a filtered cursor must not be reusable in the unfiltered list: %v", err)
	}
	// 更新别的课程或移走边界课程，游标仍按原来的时间和编号向后查。
	if _, err := pool.Exec(ctx, `
		UPDATE courses SET status = 'archived' WHERE id = $1;
	`, page20.Courses[limit-1].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO courses (teacher_id, title, status, created_at) VALUES ($1, '线性代数新课', 'published', '2026-12-08T10:00:00Z')", owner.ID); err != nil {
		t.Fatal(err)
	}
	page21, err := service.ListPublishedCoursePage(ctx, reader.ID, search, limit, 0, page20.NextCursor)
	if err != nil || len(page21.Courses) != limit || page21.Courses[0].ID != "10000000-0000-4000-8000-000000000040" {
		t.Fatalf("a new course and removal of the anchor must not shift the continuation: %v / %v", page21, err)
	}
}
