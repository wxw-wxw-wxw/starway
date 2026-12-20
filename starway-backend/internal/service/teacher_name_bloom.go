package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

const (
	courseSearchBloomBitCount        = 1 << 20
	courseSearchBloomHashCount       = 7
	courseSearchBloomMaxEntries      = 100_000
	courseSearchBloomRefreshInterval = time.Second
)

type teacherNameSearchSource interface {
	TeacherNameSearchState(context.Context, string) (string, string, error)
	TeacherNameSearchSnapshot(context.Context, int) (string, []string, error)
}

type teacherNameBloom struct {
	snapshot atomic.Pointer[teacherNameBloomSnapshot]
	refresh  bloomRefresh
}

type bloomRefresh struct {
	mu         sync.Mutex
	refreshing bool
	retryAt    time.Time
}

type teacherNameBloomSnapshot struct {
	generation string
	bits       courseSearchBloomBits
}

// activeTeacherNameSearchState 在同一次查询里核对账号状态和用户名集合代号。
func (s *CourseService) activeTeacherNameSearchState(ctx context.Context, userID string) (string, teacherNameSearchSource, error) {
	if source, ok := s.courseRepository.(teacherNameSearchSource); ok {
		readCtx, cancel := context.WithTimeout(ctx, publishedCourseListQueryTimeout)
		status, generation, err := source.TeacherNameSearchState(readCtx, userID)
		cancel()
		if err == nil {
			if status != model.UserStatusActive {
				return "", nil, ErrUserDisabled
			}
			return generation, source, nil
		}
		if errors.Is(err, repository.ErrUserNotFound) {
			return "", nil, err
		}
	}
	_, err := s.getActiveUser(ctx, userID)
	return "", nil, err
}

func (s *CourseService) authorizeExactTeacherSearch(ctx context.Context, userID string, name string) (bool, error) {
	generation, source, err := s.activeTeacherNameSearchState(ctx, userID)
	if err != nil || generation == "" {
		return false, err
	}
	if snapshot := s.teacherNames.snapshot.Load(); snapshot != nil && snapshot.generation == generation {
		return !snapshot.bits.mightContain(name), nil
	}
	s.teacherNames.refresh.schedule(func(ctx context.Context) {
		generation, names, err := source.TeacherNameSearchSnapshot(ctx, courseSearchBloomMaxEntries+1)
		if err != nil || generation == "" || len(names) > courseSearchBloomMaxEntries {
			return
		}
		snapshot := &teacherNameBloomSnapshot{generation: generation}
		for _, name := range names {
			snapshot.bits.add(name)
		}
		s.teacherNames.snapshot.Store(snapshot)
	})
	return false, nil
}

// schedule 按集合在每个实例内合并重建。重建由独立的截止时间约束。
func (b *bloomRefresh) schedule(rebuild func(context.Context)) {
	b.mu.Lock()
	if b.refreshing || time.Now().Before(b.retryAt) {
		b.mu.Unlock()
		return
	}
	b.refreshing = true
	b.mu.Unlock()

	go func() {
		defer func() {
			b.mu.Lock()
			b.refreshing = false
			b.retryAt = time.Now().Add(courseSearchBloomRefreshInterval)
			b.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), publishedCourseListQueryTimeout)
		defer cancel()
		rebuild(ctx)
	}()
}

type courseSearchBloomBits [courseSearchBloomBitCount / 64]uint64

func (b *courseSearchBloomBits) add(value string) {
	for _, bit := range courseSearchBloomPositions(value) {
		b[bit/64] |= uint64(1) << (bit % 64)
	}
}

func (b *courseSearchBloomBits) mightContain(value string) bool {
	for _, bit := range courseSearchBloomPositions(value) {
		if b[bit/64]&(uint64(1)<<(bit%64)) == 0 {
			return false
		}
	}
	return true
}

func courseSearchBloomPositions(name string) [courseSearchBloomHashCount]uint64 {
	hash := sha256.Sum256([]byte(name))
	first := binary.LittleEndian.Uint64(hash[:8])
	step := binary.LittleEndian.Uint64(hash[8:16]) | 1
	var positions [courseSearchBloomHashCount]uint64
	for i := range positions {
		positions[i] = (first + uint64(i)*step) % courseSearchBloomBitCount
	}
	return positions
}
