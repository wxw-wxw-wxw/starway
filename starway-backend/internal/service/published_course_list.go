package service

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/cache"
	"github.com/wxw-wxw-wxw/starway/internal/distributedlock"
	"github.com/wxw-wxw-wxw/starway/internal/model"
)

const (
	publishedCourseListMaxQueries = 4
	// 搜索最多占用三个共享名额，普通列表可以使用全部空闲名额。
	publishedCourseSearchMaxQueries    = publishedCourseListMaxQueries - 1
	publishedCourseListRedisTimeout    = 200 * time.Millisecond
	publishedCourseListLeaseTTL        = 750 * time.Millisecond
	publishedCourseListRenewInterval   = publishedCourseListLeaseTTL / 3
	publishedCourseListLockWait        = 2250 * time.Millisecond
	publishedCourseListPollMinInterval = 40 * time.Millisecond
	publishedCourseListQueryTimeout    = 2 * time.Second
	publishedCourseListFlightTimeout   = 5 * time.Second
)

// ErrPublishedCourseListBusy 表示当前实例的课程列表回源额度已经用完。
var ErrPublishedCourseListBusy = errors.New("published course list origin busy")

var errPublishedCourseListGenerationChanged = errors.New("published course list generation changed")

type leasedPublishedCourseListCache interface {
	StoreWithLease(context.Context, cache.PublishedCourseListPage, string, []model.Course, *distributedlock.Lease) error
}

func (s *CourseService) readPublishedCourseList(
	ctx context.Context,
	page cache.PublishedCourseListPage,
) ([]model.Course, error) {
	if s.publishedCourseListCache != nil {
		// 允许因切代重新加入一次。持续切代时走有界数据库查询，避免请求反复追赶代号。
		for range 2 {
			lookup, err := s.lookupPublishedCourseList(ctx, page)
			if err != nil {
				break
			}
			if lookup.Hit {
				return lookup.Courses, nil
			}
			courses, err := s.waitForPublishedCourseList(ctx, page, lookup.Generation)
			if !errors.Is(err, errPublishedCourseListGenerationChanged) {
				return courses, err
			}
		}
	}
	return s.waitForPublishedCourseList(ctx, page, "")
}

func (s *CourseService) lookupPublishedCourseList(
	ctx context.Context,
	page cache.PublishedCourseListPage,
) (cache.PublishedCourseListLookup, error) {
	if err := ctx.Err(); err != nil {
		return cache.PublishedCourseListLookup{}, err
	}
	attempt, allowed := s.publishedCourseListCircuit.allow(time.Now())
	if !allowed {
		return cache.PublishedCourseListLookup{}, cache.ErrPublishedCourseListCacheUnavailable
	}
	lookupCtx, cancel := context.WithTimeout(ctx, publishedCourseListRedisTimeout)
	defer cancel()
	lookup, err := s.publishedCourseListCache.Lookup(lookupCtx, page)
	s.recordPublishedCourseListLookup(ctx, attempt, err)
	if lookup.Hit && lookup.Courses == nil {
		lookup.Courses = []model.Course{}
	}
	return lookup, err
}

func (s *CourseService) waitForPublishedCourseList(
	ctx context.Context,
	page cache.PublishedCourseListPage,
	generation string,
) ([]model.Course, error) {
	// 空代号单独合并 Redis 不可用时的查询，且不允许回填。
	key := fmt.Sprintf("%s:limit:%d:offset:%d", generation, page.Limit, page.Offset)
	return s.waitForPublishedCourseFlight(ctx, key, func(flightCtx context.Context) ([]model.Course, error) {
		if generation == "" {
			return s.queryPublishedCourseList(flightCtx, page)
		}
		return s.fillPublishedCourseList(flightCtx, page, generation, key)
	})
}

func (s *CourseService) waitForPublishedCourseFlight(
	ctx context.Context,
	key string,
	query func(context.Context) ([]model.Course, error),
) ([]model.Course, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := s.publishedCourseListFlights.DoChan(key, func() (any, error) {
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishedCourseListFlightTimeout)
		defer cancel()
		return query(flightCtx)
	})

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-result:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result.Err != nil {
			return nil, result.Err
		}
		courses := result.Val.([]model.Course)
		if result.Shared {
			courses = slices.Clone(courses)
		}
		return courses, nil
	}
}

func (s *CourseService) recheckPublishedCourseList(
	ctx context.Context,
	page cache.PublishedCourseListPage,
	generation string,
) (cache.PublishedCourseListLookup, error) {
	lookup, err := s.lookupPublishedCourseList(ctx, page)
	if err == nil && lookup.Generation != generation {
		return cache.PublishedCourseListLookup{}, errPublishedCourseListGenerationChanged
	}
	return lookup, err
}

func (s *CourseService) fillPublishedCourseList(
	ctx context.Context,
	page cache.PublishedCourseListPage,
	generation string,
	key string,
) ([]model.Course, error) {
	lookup, err := s.recheckPublishedCourseList(ctx, page, generation)
	switch {
	case errors.Is(err, errPublishedCourseListGenerationChanged):
		return nil, err
	case err != nil:
		return s.queryPublishedCourseList(ctx, page)
	case lookup.Hit:
		return lookup.Courses, nil
	case s.publishedCourseListLease == nil:
		courses, err := s.queryPublishedCourseList(ctx, page)
		if err == nil {
			storeCtx, cancel := context.WithTimeout(ctx, publishedCourseListRedisTimeout)
			_ = s.publishedCourseListCache.Store(storeCtx, page, generation, courses)
			cancel()
		}
		return courses, err
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, publishedCourseListLockWait)
	defer cancelWait()
	for waitCtx.Err() == nil {
		acquireCtx, cancel := context.WithTimeout(waitCtx, publishedCourseListRedisTimeout)
		result, err := s.publishedCourseListLease.TryAcquire(acquireCtx, key, publishedCourseListLeaseTTL)
		cancel()
		if err != nil {
			break
		}
		if result.Acquired {
			cancelWait()
			return s.fillPublishedCourseListWithLease(ctx, page, generation, result.Lease)
		}

		// 只由本机代表轮询，抖动避免各实例同时重试。
		delay := publishedCourseListPollMinInterval + rand.N(publishedCourseListPollMinInterval)
		timer := time.NewTimer(delay)
		select {
		case <-waitCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if waitCtx.Err() != nil {
			break
		}
		lookup, err := s.recheckPublishedCourseList(waitCtx, page, generation)
		if errors.Is(err, errPublishedCourseListGenerationChanged) {
			return nil, err
		}
		if err != nil {
			break
		}
		if lookup.Hit {
			return lookup.Courses, nil
		}
	}
	if waitCtx.Err() != nil && ctx.Err() == nil {
		// 等待期限边界上可能恰好完成回填，回源前最后确认一次。
		lookup, err := s.recheckPublishedCourseList(ctx, page, generation)
		if errors.Is(err, errPublishedCourseListGenerationChanged) {
			return nil, err
		}
		if err == nil && lookup.Hit {
			return lookup.Courses, nil
		}
	}
	// 锁竞争超时和 Redis 错误都走同一个实例内的回源并发额度。
	return s.queryPublishedCourseList(ctx, page)
}

func (s *CourseService) fillPublishedCourseListWithLease(
	ctx context.Context,
	page cache.PublishedCourseListPage,
	generation string,
	lease *distributedlock.Lease,
) ([]model.Course, error) {
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishedCourseListRedisTimeout)
		defer cancel()
		_, _ = lease.Release(releaseCtx)
	}()

	lookup, err := s.recheckPublishedCourseList(ctx, page, generation)
	if errors.Is(err, errPublishedCourseListGenerationChanged) {
		return nil, err
	}
	if err != nil {
		return s.queryPublishedCourseList(ctx, page)
	}
	if lookup.Hit {
		return lookup.Courses, nil
	}

	renewCtx, cancelRenew := context.WithCancel(ctx)
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		renewPublishedCourseListLease(renewCtx, lease)
	}()
	defer func() {
		cancelRenew()
		<-renewDone
	}()

	courses, err := s.queryPublishedCourseList(ctx, page)
	if err == nil {
		storeCtx, cancel := context.WithTimeout(ctx, publishedCourseListRedisTimeout)
		defer cancel()
		// Redis 原子核对当前持有人；失租的慢查询仍可返回请求结果，但不能覆盖新持有者的回填。
		_ = s.publishedCourseListCache.(leasedPublishedCourseListCache).StoreWithLease(
			storeCtx, page, generation, courses, lease,
		)
	}
	return courses, err
}

func renewPublishedCourseListLease(ctx context.Context, lease *distributedlock.Lease) {
	ticker := time.NewTicker(publishedCourseListRenewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, cancel := context.WithTimeout(ctx, publishedCourseListRedisTimeout)
			renewed, err := lease.Renew(renewCtx, publishedCourseListLeaseTTL)
			cancel()
			if err != nil || !renewed {
				return
			}
		}
	}
}

func (s *CourseService) queryPublishedCourseList(
	ctx context.Context,
	page cache.PublishedCourseListPage,
) ([]model.Course, error) {
	return s.withPublishedCourseQuery(ctx, func(queryCtx context.Context) ([]model.Course, error) {
		return s.courseRepository.ListPublished(queryCtx, page.Limit, page.Offset)
	})
}

func (s *CourseService) withPublishedCourseQuery(
	ctx context.Context,
	query func(context.Context) ([]model.Course, error),
) ([]model.Course, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case s.publishedCourseListSlots <- struct{}{}:
		defer func() { <-s.publishedCourseListSlots }()
	default:
		return nil, ErrPublishedCourseListBusy
	}
	queryCtx, cancel := context.WithTimeout(ctx, publishedCourseListQueryTimeout)
	defer cancel()
	return query(queryCtx)
}

func (s *CourseService) withPublishedCourseSearchQuery(
	ctx context.Context,
	query func(context.Context) ([]model.Course, error),
) ([]model.Course, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case s.publishedCourseSearchSlots <- struct{}{}:
		defer func() { <-s.publishedCourseSearchSlots }()
	default:
		return nil, ErrPublishedCourseListBusy
	}
	return s.withPublishedCourseQuery(ctx, query)
}
