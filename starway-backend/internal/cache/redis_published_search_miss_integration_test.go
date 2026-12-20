package cache

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestRedisPublishedSearchMissBoundsRecordsAndChecksFingerprint(t *testing.T) {
	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("TEST_REDIS_URL missing")
	}
	client, err := NewRedisClientFromURL(redisURL, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	namespace := fmt.Sprintf("starway:test:search-miss:%d", time.Now().UnixNano())
	searchCache, err := NewRedisPublishedCourseListCache(client, namespace)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var first [32]byte
	var collision [32]byte
	binary.LittleEndian.PutUint32(collision[:4], PublishedSearchMissSlots)
	lookup, err := searchCache.LookupSearchMiss(ctx, first)
	if err != nil || lookup.Hit || lookup.Generation == "" {
		t.Fatalf("empty cache lookup: %+v, %v", lookup, err)
	}

	slots := make([]string, 0, PublishedSearchMissSlots)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
		defer cleanupCancel()
		_ = client.Del(cleanupCtx, append(slots, namespace+":generation")...).Err()
	})
	for i := range 2 * PublishedSearchMissSlots {
		var fingerprint [32]byte
		binary.LittleEndian.PutUint32(fingerprint[:4], uint32(i))
		if i < PublishedSearchMissSlots {
			slots = append(slots, searchCache.searchMissSlotKey(fingerprint))
		}
		if err := searchCache.StoreSearchMiss(ctx, lookup.Generation, fingerprint, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	values, err := client.MGet(ctx, slots...).Result()
	if err != nil {
		t.Fatal(err)
	}
	for i, value := range values {
		if value == nil {
			t.Fatalf("slot %d was not populated", i)
		}
	}
	if ttl, err := client.PTTL(ctx, slots[0]).Result(); err != nil || ttl <= 0 || ttl > PublishedSearchMissTTL {
		t.Fatalf("empty result TTL: %s, %v", ttl, err)
	}
	assertHit := func(fingerprint [32]byte, expected bool) {
		t.Helper()
		result, err := searchCache.LookupSearchMiss(ctx, fingerprint)
		if err != nil || result.Hit != expected {
			t.Fatalf("expected hit %v, got %+v, %v", expected, result, err)
		}
	}
	assertHit(first, true)
	assertHit(collision, false)
	if err := searchCache.Invalidate(ctx); err != nil {
		t.Fatal(err)
	}
	assertHit(first, false)
	t.Log("512 fingerprints reused 256 Redis slots, without treating collisions or old generations as hits")
}
