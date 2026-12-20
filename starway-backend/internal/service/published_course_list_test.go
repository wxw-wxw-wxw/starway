package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/cache"
	"github.com/wxw-wxw-wxw/starway/internal/distributedlock"
	"github.com/wxw-wxw-wxw/starway/internal/model"
)

type courseListTestUsers struct{}

func (courseListTestUsers) GetByID(_ context.Context, id string) (*model.User, error) {
	return &model.User{ID: id, Status: model.UserStatusActive}, nil
}

type courseListTestRepository struct {
	CourseRepository
	list func(context.Context, int, int) ([]model.Course, error)
}

func (r courseListTestRepository) ListPublished(ctx context.Context, limit, offset int) ([]model.Course, error) {
	return r.list(ctx, limit, offset)
}

type courseListTestCache struct {
	cache.PublishedCourseListCache
	mu      sync.Mutex
	courses []model.Course
	err     error
}

func (c *courseListTestCache) Lookup(context.Context, cache.PublishedCourseListPage) (cache.PublishedCourseListLookup, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cache.PublishedCourseListLookup{
		Generation: courseCacheTestGeneration,
		Courses:    c.courses,
		Hit:        c.courses != nil,
	}, c.err
}

func (c *courseListTestCache) Store(_ context.Context, _ cache.PublishedCourseListPage, _ string, courses []model.Course) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.courses = courses
	return nil
}

func TestPublishedCourseListSharesQueryAfterRequestCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		repository := courseListTestRepository{list: func(ctx context.Context, _, _ int) ([]model.Course, error) {
			calls.Add(1)
			select {
			case <-release:
				return testPublishedCourse("shared"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		service := NewCourseService(courseListTestUsers{}, repository, &courseListTestCache{})
		firstCtx, cancelFirst := context.WithCancel(t.Context())
		defer cancelFirst()
		first := make(chan error, 1)
		go func() {
			_, err := service.ListPublishedCourses(firstCtx, "student", 20, 0)
			first <- err
		}()
		synctest.Wait()

		const readers = 31
		results := make(chan error, readers)
		for range readers {
			go func() {
				courses, err := service.ListPublishedCourses(t.Context(), "student", 20, 0)
				results <- requirePublishedCourse(courses, err, "shared")
			}()
		}
		synctest.Wait()
		cancelFirst()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("first caller: %v", err)
		}
		close(release)
		for range readers {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("32 overlapping requests should share one query; got %d", calls.Load())
		}
	})
}

func TestPublishedCourseListRedisFailureBoundsAndSharesQueries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		repository := courseListTestRepository{list: func(ctx context.Context, _, offset int) ([]model.Course, error) {
			calls.Add(1)
			select {
			case <-release:
				return testPublishedCourse(fmt.Sprint(offset)), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		service := NewCourseService(
			courseListTestUsers{}, repository, &courseListTestCache{err: cache.ErrPublishedCourseListCacheUnavailable},
		)
		results := make(chan error, publishedCourseListMaxQueries+1)
		for offset := range publishedCourseListMaxQueries {
			go func() {
				courses, err := service.ListPublishedCourses(t.Context(), "student", 20, offset)
				results <- requirePublishedCourse(courses, err, fmt.Sprint(offset))
			}()
		}
		synctest.Wait()
		go func() {
			courses, err := service.ListPublishedCourses(t.Context(), "student", 20, 0)
			results <- requirePublishedCourse(courses, err, "0")
		}()
		synctest.Wait()
		_, err := service.ListPublishedCourses(t.Context(), "student", 20, publishedCourseListMaxQueries)
		if !errors.Is(err, ErrPublishedCourseListBusy) {
			t.Errorf("extra page at capacity: %v", err)
		}
		close(release)
		for range publishedCourseListMaxQueries + 1 {
			if err := <-results; err != nil {
				t.Error(err)
			}
		}
		if calls.Load() != publishedCourseListMaxQueries {
			t.Fatalf("Redis outage triggered %d queries, want %d", calls.Load(), publishedCourseListMaxQueries)
		}
	})
}

type courseQuotaTestRepository struct {
	courseListTestRepository
	query func(context.Context) ([]model.Course, error)
}

func (r courseQuotaTestRepository) SearchPublished(ctx context.Context, _ model.CourseSearch, _, _ int) ([]model.Course, error) {
	return r.query(ctx)
}

func (r courseQuotaTestRepository) ListPublishedAfter(ctx context.Context, _ *model.CourseSearch, _ int, _ model.PublishedCoursePosition) ([]model.Course, error) {
	return r.query(ctx)
}

func TestPublishedCourseSearchReservesBrowseQuerySlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var started atomic.Int32
		query := func(ctx context.Context) ([]model.Course, error) {
			started.Add(1)
			select {
			case <-release:
				return testPublishedCourse("shared"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		repo := courseQuotaTestRepository{
			courseListTestRepository: courseListTestRepository{
				list: func(ctx context.Context, _, _ int) ([]model.Course, error) { return query(ctx) },
			},
			query: query,
		}
		svc := NewCourseService(courseListTestUsers{}, repo, &courseListTestCache{err: cache.ErrPublishedCourseListCacheUnavailable})
		search := func(field model.CourseSearchField, keyword string) error {
			_, err := svc.SearchPublishedCourses(t.Context(), "student", model.CourseSearch{Field: field, Keyword: keyword}, 20, 0)
			return err
		}
		seek := func(filter *model.CourseSearch) error {
			position := model.PublishedCoursePosition{CreatedAt: time.Now(), ID: "10000000-0000-4000-8000-000000000001"}
			_, err := svc.ListPublishedCoursePage(t.Context(), "student", filter, 20, 0, encodePublishedCourseCursor(position, filter))
			return err
		}
		results := make(chan error, publishedCourseListMaxQueries)
		go func() { results <- search(model.CourseSearchByName, "fuzzy") }()
		go func() { results <- search(model.CourseSearchByTeacherID, "10000000-0000-4000-8000-000000000002") }()
		go func() {
			results <- seek(&model.CourseSearch{Field: model.CourseSearchByName, Keyword: "cursor-search"})
		}()
		synctest.Wait()
		if got := started.Load(); got != publishedCourseSearchMaxQueries {
			t.Errorf("blocked searches started %d queries, want %d", got, publishedCourseSearchMaxQueries)
		}
		for _, extra := range []func() error{
			func() error { return search(model.CourseSearchByName, "another name") },
			func() error { return search(model.CourseSearchByTeacherID, "10000000-0000-4000-8000-000000000003") },
			func() error {
				return seek(&model.CourseSearch{Field: model.CourseSearchByName, Keyword: "another cursor"})
			},
		} {
			if err := extra(); !errors.Is(err, ErrPublishedCourseListBusy) {
				t.Errorf("extra search should leave the last slot available for browsing, got %v", err)
			}
		}
		go func() {
			_, err := svc.ListPublishedCourses(t.Context(), "student", 20, 0)
			results <- err
		}()
		synctest.Wait()
		if got := started.Load(); got != publishedCourseListMaxQueries {
			t.Errorf("browse did not receive reserved slot: %d queries started", got)
		}
		if err := seek(nil); !errors.Is(err, ErrPublishedCourseListBusy) {
			t.Errorf("a fourth search slot must not increase total query capacity, got %v", err)
		}
		close(release)
		for range publishedCourseListMaxQueries {
			if err := <-results; err != nil {
				t.Error(err)
			}
		}
		if err := search(model.CourseSearchByName, "after release"); err != nil {
			t.Fatalf("search capacity should be reusable after query completion: %v", err)
		}
	})
}

func TestPublishedCourseListRedisLeaseIntegration(t *testing.T) {
	t.Run("96 requests share one query across three instances and renew a slow query", func(t *testing.T) {
		var calls atomic.Int32
		repository := courseListTestRepository{list: func(ctx context.Context, _, _ int) ([]model.Course, error) {
			calls.Add(1)
			timer := time.NewTimer(publishedCourseListLeaseTTL + 250*time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
				return testPublishedCourse("renewed"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		services, _, _ := newCourseListRedisTestServices(t, 3, repository)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		start := make(chan struct{})
		results := make(chan error, 96)
		for _, service := range services {
			for range 32 {
				go func() {
					<-start
					courses, err := service.ListPublishedCourses(ctx, "student", 20, 0)
					results <- requirePublishedCourse(courses, err, "renewed")
				}()
			}
		}
		close(start)
		for range 96 {
			if err := <-results; err != nil {
				t.Error(err)
			}
		}
		t.Logf("96 concurrent requests triggered %d course queries", calls.Load())
		if calls.Load() != 1 {
			t.Fail()
		}
	})

	t.Run("expired owner is replaced and cannot overwrite the new page", func(t *testing.T) {
		replacementStarted := make(chan struct{})
		releaseReplacement := make(chan struct{})
		repository := courseListTestRepository{list: func(ctx context.Context, _, _ int) ([]model.Course, error) {
			close(replacementStarted)
			select {
			case <-releaseReplacement:
				return testPublishedCourse("replacement"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		services, pageCache, lock := newCourseListRedisTestServices(t, 1, repository)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		page := cache.PublishedCourseListPage{Limit: 20}
		miss, err := pageCache.Lookup(ctx, page)
		if err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%s:limit:20:offset:0", miss.Generation)
		old, err := lock.TryAcquire(ctx, key, publishedCourseListLeaseTTL)
		if err != nil || !old.Acquired {
			t.Fatalf("setup must obtain a lease: %v", err)
		}

		result := make(chan error, 1)
		go func() {
			courses, err := services[0].ListPublishedCourses(ctx, "student", 20, 0)
			result <- requirePublishedCourse(courses, err, "replacement")
		}()
		select {
		case <-replacementStarted:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := pageCache.StoreWithLease(ctx, page, miss.Generation, testPublishedCourse("expired"), old.Lease); err != nil {
			t.Fatal(err)
		}
		before, err := pageCache.Lookup(ctx, page)
		if err != nil || before.Hit {
			t.Fatalf("expired owner published a page before the replacement finished: hit=%v err=%v", before.Hit, err)
		}
		close(releaseReplacement)
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		lookup, err := pageCache.Lookup(ctx, page)
		if !lookup.Hit {
			t.Fatal("replacement must fill the page after acquiring the expired lease")
		}
		if err := requirePublishedCourse(lookup.Courses, err, "replacement"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("lock wait expiry shares a bounded fallback without refilling", func(t *testing.T) {
		var calls atomic.Int32
		repository := courseListTestRepository{list: func(context.Context, int, int) ([]model.Course, error) {
			calls.Add(1)
			return testPublishedCourse("fallback"), nil
		}}
		services, pageCache, lock := newCourseListRedisTestServices(t, 1, repository)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		page := cache.PublishedCourseListPage{Limit: 20}
		miss, err := pageCache.Lookup(ctx, page)
		if err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%s:limit:20:offset:0", miss.Generation)
		owner, err := lock.TryAcquire(ctx, key, publishedCourseListLockWait+time.Second)
		if err != nil || !owner.Acquired {
			t.Fatalf("setup must obtain a lease: %v", err)
		}
		defer func() { _, _ = owner.Lease.Release(ctx) }()

		const readers = 16
		results := make(chan error, readers)
		for range readers {
			go func() {
				courses, err := services[0].ListPublishedCourses(ctx, "student", 20, 0)
				results <- requirePublishedCourse(courses, err, "fallback")
			}()
		}
		for range readers {
			if err := <-results; err != nil {
				t.Error(err)
			}
		}
		after, err := pageCache.Lookup(ctx, page)
		if calls.Load() != 1 || err != nil || after.Hit {
			t.Fatalf("fallback should query once and leave the page for the owner: queries=%d hit=%v err=%v", calls.Load(), after.Hit, err)
		}
	})

	t.Run("generation switch does not join an old query", func(t *testing.T) {
		oldStarted := make(chan struct{})
		releaseOld := make(chan struct{})
		var calls atomic.Int32
		repository := courseListTestRepository{list: func(ctx context.Context, _, _ int) ([]model.Course, error) {
			if calls.Add(1) == 1 {
				close(oldStarted)
				select {
				case <-releaseOld:
					return testPublishedCourse("old"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return testPublishedCourse("new"), nil
		}}
		services, pageCache, _ := newCourseListRedisTestServices(t, 1, repository)
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		oldResult := make(chan error, 1)
		go func() {
			courses, err := services[0].ListPublishedCourses(ctx, "student", 20, 0)
			oldResult <- requirePublishedCourse(courses, err, "old")
		}()
		select {
		case <-oldStarted:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := pageCache.Invalidate(ctx); err != nil {
			t.Fatal(err)
		}
		courses, err := services[0].ListPublishedCourses(ctx, "student", 20, 0)
		if err := requirePublishedCourse(courses, err, "new"); err != nil {
			t.Fatal(err)
		}
		close(releaseOld)
		if err := <-oldResult; err != nil {
			t.Fatal(err)
		}
		courses, err = services[0].ListPublishedCourses(ctx, "student", 20, 0)
		if err := requirePublishedCourse(courses, err, "new"); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected one query per generation, got %d", calls.Load())
		}
	})
}

func newCourseListRedisTestServices(
	t *testing.T,
	instances int,
	repository CourseRepository,
) ([]*CourseService, *cache.RedisPublishedCourseListCache, *distributedlock.RedisLeaseLock) {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("TEST_REDIS_URL missing")
	}

	namespace := fmt.Sprintf("starway:test:course-refill:%d", time.Now().UnixNano())
	services := make([]*CourseService, 0, instances)
	var firstCache *cache.RedisPublishedCourseListCache
	var firstLock *distributedlock.RedisLeaseLock
	for range instances {
		client, err := cache.NewRedisClientFromURL(url, time.Second, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		pageCache, err := cache.NewRedisPublishedCourseListCache(client, namespace)
		if err != nil {
			t.Fatal(err)
		}
		lock, err := distributedlock.NewRedisLeaseLock(client, namespace+":refill")
		if err != nil {
			t.Fatal(err)
		}
		services = append(services, NewCourseServiceWithPublishedListCache(courseListTestUsers{}, repository, pageCache, nil, lock))
		if firstCache == nil {
			firstCache, firstLock = pageCache, lock
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_ = client.Del(ctx, namespace+":generation").Err()
			})
		}
	}
	return services, firstCache, firstLock
}

func testPublishedCourse(id string) []model.Course {
	return []model.Course{{ID: id, Status: model.CourseStatusPublished}}
}

func requirePublishedCourse(courses []model.Course, err error, id string) error {
	if err != nil {
		return err
	}
	if len(courses) != 1 || courses[0].ID != id {
		return fmt.Errorf("expected course %s, got %+v", id, courses)
	}
	return nil
}
