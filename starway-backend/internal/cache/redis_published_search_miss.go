package cache

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// PublishedSearchMissSlots limits the number of shared Redis empty-result records.
	PublishedSearchMissSlots = 256
	// PublishedSearchMissTTL bounds reuse from the first completed empty query.
	PublishedSearchMissTTL = 10 * time.Second
)

// PublishedSearchMissLookup identifies the list generation and any confirmed empty search.
type PublishedSearchMissLookup struct {
	Generation string
	Hit        bool
}

func (c *RedisPublishedCourseListCache) LookupSearchMiss(
	ctx context.Context,
	fingerprint [32]byte,
) (PublishedSearchMissLookup, error) {
	if c == nil || c.client == nil {
		return PublishedSearchMissLookup{}, ErrPublishedCourseListCacheUnavailable
	}
	if err := publishedCourseListContextError(ctx); err != nil {
		return PublishedSearchMissLookup{}, err
	}
	generation, err := c.currentGeneration(ctx)
	if err != nil {
		return PublishedSearchMissLookup{}, err
	}
	data, err := c.client.Get(ctx, c.searchMissSlotKey(fingerprint)).Result()
	switch {
	case errors.Is(err, redis.Nil):
		c.markAvailable()
		return PublishedSearchMissLookup{Generation: generation}, nil
	case err != nil:
		return PublishedSearchMissLookup{}, c.failRequest(ctx)
	}
	c.markAvailable()
	return PublishedSearchMissLookup{
		Generation: generation,
		Hit:        data == generation+":"+hex.EncodeToString(fingerprint[:]),
	}, nil
}

// StoreSearchMiss 保留已有记录到期前的槽位，单个命名空间最多有 256 个记录。
func (c *RedisPublishedCourseListCache) StoreSearchMiss(
	ctx context.Context,
	generation string,
	fingerprint [32]byte,
	ttl time.Duration,
) error {
	if c == nil || c.client == nil {
		return ErrPublishedCourseListCacheUnavailable
	}
	if err := validatePublishedCourseListGeneration(generation); err != nil {
		return err
	}
	ttl = min(ttl, PublishedSearchMissTTL).Truncate(time.Millisecond)
	if ttl <= 0 {
		return nil
	}
	if err := c.client.SetNX(ctx, c.searchMissSlotKey(fingerprint),
		generation+":"+hex.EncodeToString(fingerprint[:]), ttl,
	).Err(); err != nil {
		return c.failRequest(ctx)
	}
	c.markAvailable()
	return nil
}

func (c *RedisPublishedCourseListCache) searchMissSlotKey(fingerprint [32]byte) string {
	slot := binary.LittleEndian.Uint32(fingerprint[:4]) % PublishedSearchMissSlots
	return c.namespace + ":search-miss:v1:" + strconv.FormatUint(uint64(slot), 10)
}
