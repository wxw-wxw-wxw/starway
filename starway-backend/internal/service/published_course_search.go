package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/cache"
	"github.com/wxw-wxw-wxw/starway/internal/model"
)

type publishedSearchMissCache interface {
	LookupSearchMiss(context.Context, [32]byte) (cache.PublishedSearchMissLookup, error)
	StoreSearchMiss(context.Context, string, [32]byte, time.Duration) error
}

type recentSearchMisses struct {
	mu    sync.Mutex
	slots [cache.PublishedSearchMissSlots]recentSearchMiss
}

type recentSearchMiss struct {
	fingerprint [32]byte
	generation  string
	expires     time.Time
	promoted    bool
}

func (m *recentSearchMisses) remember(fingerprint [32]byte, generation string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	slot := binary.LittleEndian.Uint32(fingerprint[:4]) % cache.PublishedSearchMissSlots
	m.slots[slot] = recentSearchMiss{
		fingerprint: fingerprint,
		generation:  generation,
		expires:     now.Add(cache.PublishedSearchMissTTL),
	}
}

// reuse returns the remaining TTL for the first promotion of a repeated empty query.
func (m *recentSearchMisses) reuse(fingerprint [32]byte, generation string, now time.Time) (bool, time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	slot := binary.LittleEndian.Uint32(fingerprint[:4]) % cache.PublishedSearchMissSlots
	entry := &m.slots[slot]
	if entry.fingerprint != fingerprint || entry.generation != generation || !now.Before(entry.expires) {
		return false, 0
	}
	if entry.promoted {
		return true, 0
	}
	entry.promoted = true
	return true, entry.expires.Sub(now)
}

func (s *CourseService) searchPublishedByName(
	ctx context.Context, search model.CourseSearch, limit int, offset int, teacherGeneration string,
) ([]model.Course, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 教师改名会改变 teacherGeneration，课程发布或改名会改变 Redis 中的课程代号。
	fingerprint := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%d:%d:%s:%s",
		search.Field, search.Match, limit, offset, teacherGeneration, search.Keyword)))
	searchCache, cached := s.publishedCourseListCache.(publishedSearchMissCache)
	var generation string
	if cached && offset == 0 && (search.Field != model.CourseSearchByTeacherName || teacherGeneration != "") {
		if attempt, allowed := s.publishedCourseListCircuit.allow(time.Now()); allowed {
			lookupCtx, cancel := context.WithTimeout(ctx, publishedCourseListRedisTimeout)
			lookup, err := searchCache.LookupSearchMiss(lookupCtx, fingerprint)
			cancel()
			s.recordPublishedCourseListLookup(ctx, attempt, err)
			if err == nil {
				generation = lookup.Generation
				if lookup.Hit {
					return []model.Course{}, nil
				}
			}
		}
	}

	key := "search:" + generation + ":" + hex.EncodeToString(fingerprint[:])
	return s.waitForPublishedCourseFlight(ctx, key, func(flightCtx context.Context) ([]model.Course, error) {
		if generation != "" {
			reused, ttl := s.searchMisses.reuse(fingerprint, generation, time.Now())
			if reused {
				if ttl > 0 {
					storeCtx, cancel := context.WithTimeout(flightCtx, publishedCourseListRedisTimeout)
					_ = searchCache.StoreSearchMiss(storeCtx, generation, fingerprint, ttl)
					cancel()
				}
				return []model.Course{}, nil
			}
		}

		courses, err := s.withPublishedCourseSearchQuery(flightCtx, func(queryCtx context.Context) ([]model.Course, error) {
			return s.courseRepository.SearchPublished(queryCtx, search, limit, offset)
		})
		if err == nil && len(courses) == 0 && generation != "" {
			// 首次查空只记在本机的有界表里，重复出现后才写共享 Redis。
			s.searchMisses.remember(fingerprint, generation, time.Now())
		}
		return courses, err
	})
}
