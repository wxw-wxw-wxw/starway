package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/cache"
)

const (
	publishedCourseListCacheFailureLimit = 3
	publishedCourseListCacheCooldown     = time.Second
)

type publishedCourseListCacheCircuit struct {
	mu       sync.Mutex
	epoch    uint64
	failures int
	retryAt  time.Time
	probing  bool
}

type publishedCourseListCacheAttempt struct {
	epoch uint64
	probe bool
}

func (c *publishedCourseListCacheCircuit) allow(now time.Time) (publishedCourseListCacheAttempt, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.retryAt.IsZero() {
		return publishedCourseListCacheAttempt{epoch: c.epoch}, true
	}
	if now.Before(c.retryAt) || c.probing {
		return publishedCourseListCacheAttempt{}, false
	}
	c.probing = true
	return publishedCourseListCacheAttempt{epoch: c.epoch, probe: true}, true
}

func (s *CourseService) recordPublishedCourseListLookup(
	ctx context.Context,
	attempt publishedCourseListCacheAttempt,
	err error,
) {
	// 调用方结束和其它业务错误只释放探测名额，命中和正常未命中都证明读取可用。
	callerActive := ctx.Err() == nil
	success := callerActive && err == nil
	failure := callerActive && (errors.Is(err, cache.ErrPublishedCourseListCacheUnavailable) ||
		errors.Is(err, context.DeadlineExceeded))
	changed := s.publishedCourseListCircuit.record(time.Now(), attempt, success, failure)
	if changed && s.logger != nil {
		if success {
			s.logger.Info("published course list cache resumed")
		} else {
			s.logger.Warn("published course list cache bypass enabled")
		}
	}
}

// record 返回是否在可用和旁路之间切换。切换前发出的请求不能改变新状态。
func (c *publishedCourseListCacheCircuit) record(
	now time.Time,
	attempt publishedCourseListCacheAttempt,
	success bool,
	failure bool,
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if attempt.epoch != c.epoch {
		return false
	}
	if attempt.probe {
		c.probing = false
		switch {
		case success:
			c.retryAt = time.Time{}
			c.failures = 0
			c.epoch++
			return true
		case failure:
			c.retryAt = now.Add(publishedCourseListCacheCooldown)
		}
		return false
	}
	if success {
		c.failures = 0
		return false
	}
	if failure {
		c.failures++
		if c.failures == publishedCourseListCacheFailureLimit {
			c.retryAt = now.Add(publishedCourseListCacheCooldown)
			c.epoch++
			return true
		}
	}
	return false
}
