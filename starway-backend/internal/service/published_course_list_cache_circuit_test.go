package service

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/cache"
	"github.com/wxw-wxw-wxw/starway/internal/model"
)

type courseListCacheLookupFunc struct {
	cache.PublishedCourseListCache
	lookup func(context.Context) (cache.PublishedCourseListLookup, error)
}

func (c courseListCacheLookupFunc) Lookup(ctx context.Context, _ cache.PublishedCourseListPage) (cache.PublishedCourseListLookup, error) {
	return c.lookup(ctx)
}

func TestPublishedCourseListBypassesStalledRedisAndProbesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cacheCalls atomic.Int32
		probeEntered := make(chan struct{})
		probeRelease := make(chan struct{})
		pageCache := courseListCacheLookupFunc{lookup: func(ctx context.Context) (cache.PublishedCourseListLookup, error) {
			call := cacheCalls.Add(1)
			if call <= publishedCourseListCacheFailureLimit {
				<-ctx.Done()
				return cache.PublishedCourseListLookup{}, ctx.Err()
			}
			if call == publishedCourseListCacheFailureLimit+1 {
				close(probeEntered)
				select {
				case <-probeRelease:
				case <-ctx.Done():
					return cache.PublishedCourseListLookup{}, ctx.Err()
				}
			}
			return cache.PublishedCourseListLookup{Hit: true, Courses: testPublishedCourse("cache")}, nil
		}}
		repository := courseListTestRepository{list: func(context.Context, int, int) ([]model.Course, error) {
			return testPublishedCourse("postgres"), nil
		}}
		service := NewCourseService(courseListTestUsers{}, repository, pageCache)
		requestPage := func(want string) error {
			courses, err := service.ListPublishedCourses(t.Context(), "student", 20, 0)
			return requirePublishedCourse(courses, err, want)
		}
		for range publishedCourseListCacheFailureLimit {
			if err := requestPage("postgres"); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		for range 32 {
			if err := requestPage("postgres"); err != nil {
				t.Fatal(err)
			}
		}
		if cacheCalls.Load() != publishedCourseListCacheFailureLimit || time.Since(start) != 0 {
			t.Fatalf("旁路请求不应接触 Redis 或等待其超时，Redis 调用总数=%d，耗时=%s", cacheCalls.Load(), time.Since(start))
		}
		t.Log("旁路开启后 32 个请求发起 0 次 Redis 读取")

		time.Sleep(publishedCourseListCacheCooldown)
		probeResult := make(chan error, 1)
		go func() { probeResult <- requestPage("cache") }()
		<-probeEntered
		others := make(chan error, 16)
		for range cap(others) {
			go func() { others <- requestPage("postgres") }()
		}
		for range cap(others) {
			if err := <-others; err != nil {
				t.Error(err)
			}
		}
		if cacheCalls.Load() != publishedCourseListCacheFailureLimit+1 {
			t.Fatal("冷却结束后每个实例只能放行一个探测请求")
		}
		close(probeRelease)
		if err := <-probeResult; err != nil {
			t.Fatal(err)
		}
		if err := requestPage("cache"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPublishedCourseListCacheCircuitHandlesFailedProbeAndStaleCompletion(t *testing.T) {
	var circuit publishedCourseListCacheCircuit
	now := time.Now()
	stale, _ := circuit.allow(now)
	for range publishedCourseListCacheFailureLimit {
		attempt, allowed := circuit.allow(now)
		if !allowed {
			t.Fatal("达到失败阈值前应该允许读取")
		}
		circuit.record(now, attempt, false, true)
	}
	circuit.record(now, stale, true, false)
	if _, allowed := circuit.allow(now); allowed {
		t.Fatal("旧请求成功不能提前关闭旁路")
	}

	now = now.Add(publishedCourseListCacheCooldown)
	probe, allowed := circuit.allow(now)
	if !allowed || !probe.probe {
		t.Fatal("冷却结束后应该允许探测")
	}
	circuit.record(now, probe, false, true)
	if _, allowed := circuit.allow(now); allowed {
		t.Fatal("探测失败后应该重新冷却")
	}

	now = now.Add(publishedCourseListCacheCooldown)
	probe, allowed = circuit.allow(now)
	if !allowed || !probe.probe {
		t.Fatal("下一轮冷却结束后应该再次允许探测")
	}
	circuit.record(now, probe, false, false)
	if _, allowed := circuit.allow(now); !allowed {
		t.Fatal("探测请求被取消后应释放探测名额")
	}
}

func TestPublishedCourseListCacheCircuitIgnoresCallerCancellationAndResetsOnMiss(t *testing.T) {
	var service CourseService
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	unavailable := cache.ErrPublishedCourseListCacheUnavailable
	for range publishedCourseListCacheFailureLimit {
		attempt, allowed := service.publishedCourseListCircuit.allow(time.Now())
		if !allowed {
			t.Fatal("调用方取消不应累计 Redis 故障")
		}
		service.recordPublishedCourseListLookup(canceled, attempt, context.Canceled)
	}
	for range 2 {
		for range publishedCourseListCacheFailureLimit - 1 {
			attempt, allowed := service.publishedCourseListCircuit.allow(time.Now())
			if !allowed {
				t.Fatal("成功的空缓存读应该重置失败计数")
			}
			service.recordPublishedCourseListLookup(t.Context(), attempt, unavailable)
		}
		attempt, allowed := service.publishedCourseListCircuit.allow(time.Now())
		if !allowed {
			t.Fatal("正常未命中的读取应被允许")
		}
		service.recordPublishedCourseListLookup(t.Context(), attempt, nil)
	}
}
