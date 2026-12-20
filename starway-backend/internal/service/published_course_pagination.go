package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

const publishedCourseDirectPages = 20

var ErrPublishedCourseCursorRequired = errors.New("published course cursor required")
var ErrInvalidPublishedCourseCursor = errors.New("invalid published course cursor")

type PublishedCoursePage struct {
	Courses    []model.Course
	NextCursor string
}

func normalizePublishedCoursePagination(limit, offset int) (int, int, error) {
	limit, offset, err := normalizeCoursePagination(limit, offset)
	if err == nil && offset >= publishedCourseDirectPages*limit {
		err = ErrPublishedCourseCursorRequired
	}
	return limit, offset, err
}

// ListPublishedCoursePage supplies a continuation cursor at the end of the offset window.
func (s *CourseService) ListPublishedCoursePage(
	ctx context.Context, userID string, search *model.CourseSearch, limit, offset int, cursor string,
) (PublishedCoursePage, error) {
	limit, offset, err := normalizePublishedCoursePagination(limit, offset)
	if err != nil {
		return PublishedCoursePage{}, err
	}
	if search != nil {
		normalized, err := normalizeCourseSearch(*search)
		if err != nil {
			return PublishedCoursePage{}, err
		}
		search = &normalized
	}
	var after *model.PublishedCoursePosition
	if cursor != "" {
		if offset != 0 {
			return PublishedCoursePage{}, ErrInvalidPublishedCourseCursor
		}
		position, err := decodePublishedCourseCursor(cursor, search)
		if err != nil {
			return PublishedCoursePage{}, err
		}
		after = &position
	}

	var courses []model.Course
	switch {
	case search != nil:
		courses, err = s.searchPublishedCourses(ctx, userID, *search, limit, offset, after)
	case after != nil:
		if _, err := s.getActiveUser(ctx, userID); err != nil {
			return PublishedCoursePage{}, err
		}
		courses, err = s.readPublishedCoursesAfter(ctx, nil, limit, *after)
	default:
		courses, err = s.ListPublishedCourses(ctx, userID, limit, offset)
	}
	if err != nil {
		return PublishedCoursePage{}, err
	}
	page := PublishedCoursePage{Courses: courses}
	// 前 20 页复用原有偏移分页缓存。游标页多读一条，只在确有下一页时发游标。
	if after != nil && len(courses) > limit ||
		after == nil && len(courses) == limit && offset+limit >= publishedCourseDirectPages*limit {
		last := courses[limit-1]
		page.Courses = courses[:limit]
		page.NextCursor = encodePublishedCourseCursor(model.PublishedCoursePosition{CreatedAt: last.CreatedAt, ID: last.ID}, search)
	}
	return page, nil
}

func (s *CourseService) readPublishedCoursesAfter(
	ctx context.Context, search *model.CourseSearch, limit int, after model.PublishedCoursePosition,
) ([]model.Course, error) {
	key := fmt.Sprintf("cursor:%d:%s", limit, encodePublishedCourseCursor(after, search))
	withQuerySlot := s.withPublishedCourseQuery
	if search != nil {
		withQuerySlot = s.withPublishedCourseSearchQuery
	}
	return s.waitForPublishedCourseFlight(ctx, key, func(flightCtx context.Context) ([]model.Course, error) {
		return withQuerySlot(flightCtx, func(queryCtx context.Context) ([]model.Course, error) {
			return s.courseRepository.ListPublishedAfter(queryCtx, search, limit+1, after)
		})
	})
}

func encodePublishedCourseCursor(after model.PublishedCoursePosition, search *model.CourseSearch) string {
	payload := strings.Join([]string{"1", after.CreatedAt.UTC().Format(time.RFC3339Nano), after.ID, publishedCourseSearchScope(search)}, "|")
	return base64.RawURLEncoding.EncodeToString([]byte(payload))
}

func decodePublishedCourseCursor(cursor string, search *model.CourseSearch) (model.PublishedCoursePosition, error) {
	if len(cursor) > 256 {
		return model.PublishedCoursePosition{}, ErrInvalidPublishedCourseCursor
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return model.PublishedCoursePosition{}, ErrInvalidPublishedCourseCursor
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 4 || parts[0] != "1" || !isValidCourseID(parts[2]) || parts[3] != publishedCourseSearchScope(search) {
		return model.PublishedCoursePosition{}, ErrInvalidPublishedCourseCursor
	}
	createdAt, err := time.Parse(time.RFC3339Nano, parts[1])
	if err != nil || createdAt.IsZero() {
		return model.PublishedCoursePosition{}, ErrInvalidPublishedCourseCursor
	}
	return model.PublishedCoursePosition{CreatedAt: createdAt, ID: strings.ToLower(parts[2])}, nil
}

func publishedCourseSearchScope(search *model.CourseSearch) string {
	if search == nil {
		return "all"
	}
	digest := sha256.Sum256([]byte(string(search.Field) + "\x00" + string(search.Match) + "\x00" + search.Keyword))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}
