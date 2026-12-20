package service

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

type courseUUIDSearchSource interface {
	CourseUUIDSearchState(context.Context, string) (*model.User, string, error)
	CourseUUIDSearchSnapshot(context.Context, int) (string, []repository.CourseUUIDs, error)
}

type courseUUIDBloom struct {
	snapshot atomic.Pointer[courseUUIDBloomSnapshot]
	refresh  bloomRefresh
}

type courseUUIDBloomSnapshot struct {
	generation string
	courseIDs  courseSearchBloomBits
	teacherIDs courseSearchBloomBits
}

// authorizeCourseUUIDSearch 只有数据库的课程集合代号与本地快照一致才可提前返回空结果。
func (s *CourseService) authorizeCourseUUIDSearch(
	ctx context.Context, userID string, id string, searchTeacher bool,
) (*model.User, bool, error) {
	if source, ok := s.courseRepository.(courseUUIDSearchSource); ok {
		readCtx, cancel := context.WithTimeout(ctx, publishedCourseListQueryTimeout)
		user, generation, err := source.CourseUUIDSearchState(readCtx, userID)
		cancel()
		if err == nil {
			if user.Status != model.UserStatusActive {
				return nil, false, ErrUserDisabled
			}
			if generation != "" {
				snapshot := s.courseUUIDs.snapshot.Load()
				if snapshot != nil && snapshot.generation == generation {
					filter := &snapshot.courseIDs
					if searchTeacher {
						filter = &snapshot.teacherIDs
					}
					return user, !filter.mightContain(strings.ToLower(id)), nil
				}
				s.courseUUIDs.refresh.schedule(func(ctx context.Context) {
					generation, ids, err := source.CourseUUIDSearchSnapshot(ctx, courseSearchBloomMaxEntries+1)
					if err != nil || generation == "" || len(ids) > courseSearchBloomMaxEntries {
						return
					}
					snapshot := &courseUUIDBloomSnapshot{generation: generation}
					for _, entry := range ids {
						snapshot.courseIDs.add(entry.CourseID)
						snapshot.teacherIDs.add(entry.TeacherID)
					}
					s.courseUUIDs.snapshot.Store(snapshot)
				})
			}
			return user, false, nil
		}
		if errors.Is(err, repository.ErrUserNotFound) {
			return nil, false, err
		}
	}
	user, err := s.getActiveUser(ctx, userID)
	return user, false, err
}
