package cache

import (
	"context"       // 验证入参校验发生在访问 Redis 之前。
	"crypto/rand"   // 断言构造函数写入的生产随机源。
	"encoding/json" // 解析信封以固定跨实例的键名与字段名。
	"errors"        // 断言稳定错误类型。
	"strings"       // 构造非法命名空间与代号用例。
	"testing"       // 编写纯契约层测试。
	"time"          // 断言固定 TTL 与信封时间。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 构造公开课程列表夹具。
)

func TestPublishedCourseListCache_GenerationKeyLayout(t *testing.T) {
	namespace := "starway:g8:courses:published:v1"

	key := publishedCourseListGenerationKey(namespace)
	if want := namespace + ":generation"; key != want {
		t.Fatalf("代号键不符合约定：%q / %q", key, want)
	}
}

func TestPublishedCourseListCache_PageKeyLayout(t *testing.T) {
	namespace := "starway:g8:courses:published:v1"
	generation := "AAAAAAAAAAAAAAAAAAAAAA"

	cases := []struct {
		name string

		page PublishedCourseListPage

		want string
	}{
		{
			name: "首页",
			page: PublishedCourseListPage{Limit: 20, Offset: 0},
			want: namespace + ":generation:" + generation + ":limit:20:offset:0",
		},
		{
			name: "翻页",
			page: PublishedCourseListPage{Limit: 20, Offset: 40},
			want: namespace + ":generation:" + generation + ":limit:20:offset:40",
		},
		{
			name: "不同页面尺寸是不同键",
			page: PublishedCourseListPage{Limit: 50, Offset: 0},
			want: namespace + ":generation:" + generation + ":limit:50:offset:0",
		},
	}

	for _, test := range cases {
		test := test
		t.Run(test.name, func(t *testing.T) {
			key := publishedCourseListPageKey(namespace, generation, test.page)
			if key != test.want {
				t.Fatalf("页面键不符合约定：%q / %q", key, test.want)
			}
			if strings.Contains(key, "user") ||
				strings.Contains(key, "role") ||
				strings.Contains(key, "teacher") {
				t.Fatalf("页面键不得包含用户、角色或教师维度：%q", key)
			}
		})
	}
}

func TestPublishedCourseListCache_NamespaceValidation(t *testing.T) {
	t.Run("默认命名空间可以成功构造", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		cache, err := NewRedisPublishedCourseListCache(
			client,
			DefaultPublishedCourseListCacheNamespace,
		)
		if err != nil {
			t.Fatalf("默认命名空间必须可用：%v", err)
		}
		if cache.namespace != DefaultPublishedCourseListCacheNamespace {
			t.Fatalf("命名空间不应被改写：%q", cache.namespace)
		}
	})

	cases := []struct {
		name string

		namespace string

		valid bool
	}{
		{name: "字母数字冒号下划线连字符", namespace: "starway:g8-courses_published:v1", valid: true},
		{name: "最短单字符", namespace: "a", valid: true},
		{name: "长度边界 128", namespace: strings.Repeat("a", 128), valid: true},
		{name: "空", namespace: "", valid: false},
		{name: "超长 129", namespace: strings.Repeat("a", 129), valid: false},
		{name: "空格", namespace: "starway g8", valid: false},
		{name: "制表符", namespace: "starway\tg8", valid: false},
		{name: "换行", namespace: "starway\ng8", valid: false},
		{name: "星号通配", namespace: "starway:*", valid: false},
		{name: "问号通配", namespace: "starway:?", valid: false},
		{name: "斜杠", namespace: "starway/g8", valid: false},
		{name: "反斜杠", namespace: "starway\\g8", valid: false},
		{name: "加号", namespace: "starway+g8", valid: false},
		{name: "等号", namespace: "starway=g8", valid: false},
		{name: "方括号", namespace: "starway[0]", valid: false},
		{name: "点号", namespace: "starway.g8", valid: false},
		{name: "非 ASCII", namespace: "星际:g8", valid: false},
	}

	for _, test := range cases {
		test := test
		t.Run(test.name, func(t *testing.T) {
			client := newPublishedCourseListRedisFake()
			status := &publishedCourseListStatusFake{}
			cache, err := NewRedisPublishedCourseListCache(
				client,
				test.namespace,
				status,
			)

			if test.valid {
				if err != nil || cache == nil {
					t.Fatalf("应接受合法命名空间：%v", err)
				}
				if available, unavailable := status.snapshot(); available != 0 || unavailable != 0 {
					t.Fatalf("构造不应改变健康状态：%d/%d", available, unavailable)
				}
				return
			}

			if !errors.Is(err, ErrPublishedCourseListCacheKeyInvalid) {
				t.Fatalf("应拒绝非法命名空间：%v", err)
			}
			if cache != nil {
				t.Fatal("非法命名空间不得返回可用对象")
			}
			if calls := client.snapshot(); calls.get+calls.set+calls.setNX != 0 {
				t.Fatalf("构造期不得访问 Redis：%+v", calls)
			}
		})
	}
}

func TestPublishedCourseListCache_GenerationValidation(t *testing.T) {
	cases := []struct {
		name string

		generation string

		valid bool
	}{
		{name: "16 字节 RawURL 编码", generation: "AAAAAAAAAAAAAAAAAAAAAA", valid: true},
		{name: "URL 安全字符集", generation: "aB0_-aB0_-aB0_-aB0_-aB", valid: true},
		{name: "空", generation: "", valid: false},
		{name: "过短", generation: "AAAAAAAAAAAAAAAAAAAAA", valid: false},
		{name: "过长", generation: "AAAAAAAAAAAAAAAAAAAAAAA", valid: false},
		{name: "含分隔符冒号", generation: "AAAAAAAAAAAAAAAAAAAAA:", valid: false},
		{name: "含填充等号", generation: "AAAAAAAAAAAAAAAAAAAAA=", valid: false},
		{name: "含标准 Base64 加号", generation: "AAAAAAAAAAAAAAAAAAAAA+", valid: false},
		{name: "含标准 Base64 斜杠", generation: "AAAAAAAAAAAAAAAAAAAAA/", valid: false},
		{name: "含空格", generation: "AAAAAAAAAAAAAAAAAAAAA ", valid: false},
		{name: "全等号", generation: strings.Repeat("=", 22), valid: false},
	}

	for _, test := range cases {
		test := test
		t.Run(test.name, func(t *testing.T) {
			err := validatePublishedCourseListGeneration(test.generation)
			if test.valid && err != nil {
				t.Fatalf("应接受合法代号 %q：%v", test.generation, err)
			}
			if !test.valid && !errors.Is(err, ErrPublishedCourseListCacheKeyInvalid) {
				t.Fatalf("应拒绝非法代号 %q：%v", test.generation, err)
			}
		})
	}
}

func TestPublishedCourseListCache_PageValidation(t *testing.T) {
	cases := []struct {
		name string

		page PublishedCourseListPage

		valid bool
	}{
		{name: "最小页", page: PublishedCourseListPage{Limit: 1, Offset: 0}, valid: true},
		{name: "最大页", page: PublishedCourseListPage{Limit: 100, Offset: 10000}, valid: true},
		{name: "limit 为零", page: PublishedCourseListPage{Limit: 0, Offset: 0}, valid: false},
		{name: "limit 为负", page: PublishedCourseListPage{Limit: -1, Offset: 0}, valid: false},
		{name: "limit 超上限", page: PublishedCourseListPage{Limit: 101, Offset: 0}, valid: false},
		{name: "offset 为负", page: PublishedCourseListPage{Limit: 20, Offset: -1}, valid: false},
	}

	for _, test := range cases {
		test := test
		t.Run(test.name, func(t *testing.T) {
			err := validatePublishedCourseListPage(test.page)
			if test.valid && err != nil {
				t.Fatalf("应接受合法分页 %+v：%v", test.page, err)
			}
			if !test.valid && !errors.Is(err, ErrPublishedCourseListCacheKeyInvalid) {
				t.Fatalf("应拒绝非法分页 %+v：%v", test.page, err)
			}
		})
	}
}

func TestPublishedCourseListCache_RoundTrip(t *testing.T) {
	page := PublishedCourseListPage{Limit: 20, Offset: 40}
	cachedAt := time.Date(2026, time.September, 22, 10, 0, 0, 0, time.UTC)
	courses := publishedCourseListTestCourses()

	data, err := encodePublishedCourseListEnvelope(
		publishedCourseListTestGeneration,
		page,
		courses,
		cachedAt,
	)
	if err != nil {
		t.Fatalf("编码失败：%v", err)
	}
	decoded, hit := decodePublishedCourseListEnvelope(
		publishedCourseListTestGeneration,
		page,
		data,
	)
	if !hit {
		t.Fatal("同代号同分页应命中")
	}
	requirePublishedCourseListCourses(t, decoded, courses)
}

func TestPublishedCourseListCache_EnvelopeWireFormat(t *testing.T) {
	page := PublishedCourseListPage{Limit: 20, Offset: 0}
	cachedAt := time.Date(2026, time.September, 22, 10, 0, 0, 0, time.UTC)

	data, err := encodePublishedCourseListEnvelope(
		publishedCourseListTestGeneration,
		page,
		publishedCourseListTestCourses(),
		cachedAt,
	)
	if err != nil {
		t.Fatalf("编码失败：%v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatalf("信封必须是 JSON 对象：%v", err)
	}
	wantFields := []string{
		"cached_at",
		"courses",
		"generation",
		"limit",
		"offset",
		"schema_version",
	}
	if len(fields) != len(wantFields) {
		t.Fatalf("信封字段数量不符合约定：%v", fields)
	}
	for _, want := range wantFields {
		if _, exists := fields[want]; !exists {
			t.Fatalf("信封缺少字段 %q：%v", want, fields)
		}
	}

	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(fields["courses"], &entries); err != nil {
		t.Fatalf("courses 必须是数组：%v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("课程数量不符：%d", len(entries))
	}
	wantEntryFields := []string{
		"capacity",
		"created_at",
		"description",
		"id",
		"status",
		"teacher_id",
		"title",
		"updated_at",
	}
	if len(entries[0]) != len(wantEntryFields) {
		t.Fatalf("课程字段数量不符合约定：%v", entries[0])
	}
	for _, want := range wantEntryFields {
		if _, exists := entries[0][want]; !exists {
			t.Fatalf("课程缺少字段 %q：%v", want, entries[0])
		}
	}

	// 缓存值不得带上任何用户态或私有字段。
	text := string(data)
	for _, forbidden := range []string{
		"password",
		"role",
		"permission",
		"seat",
		"email",
		"phone",
		"enrolled",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("信封不得包含 %q：%s", forbidden, text)
		}
	}

	var schema struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("解析 schema_version 失败：%v", err)
	}
	if schema.SchemaVersion != publishedCourseListCacheSchemaVersion {
		t.Fatalf("schema 版本不符合约定：%d", schema.SchemaVersion)
	}
}

func TestPublishedCourseListCache_EmptyPageEnvelope(t *testing.T) {
	page := PublishedCourseListPage{Limit: 20, Offset: 0}

	data, err := encodePublishedCourseListEnvelope(
		publishedCourseListTestGeneration,
		page,
		nil,
		time.Now(),
	)
	if err != nil {
		t.Fatalf("编码空页失败：%v", err)
	}
	if !strings.Contains(string(data), `"courses":[]`) {
		t.Fatalf("nil 切片必须落成 JSON 空数组：%s", data)
	}

	decoded, hit := decodePublishedCourseListEnvelope(
		publishedCourseListTestGeneration,
		page,
		data,
	)
	if !hit {
		t.Fatal("空页信封必须命中")
	}
	if decoded == nil || len(decoded) != 0 {
		t.Fatalf("空页应解码为长度 0 的非 nil 列表：%#v", decoded)
	}
}

func TestPublishedCourseListCache_NullableFieldsAreAllowed(t *testing.T) {
	page := PublishedCourseListPage{Limit: 20, Offset: 0}
	// 可空字段显式为 null 但字段齐全：这是本组件自己写出的合法值，必须命中。
	value := publishedCourseListTestEnvelope(
		`[{"id":"course-1","teacher_id":"teacher-1","title":"高等数学",` +
			`"description":null,"status":"published","capacity":null,` +
			`"created_at":"2026-09-20T08:00:00Z","updated_at":"2026-09-20T09:00:00Z"}]`,
	)

	decoded, hit := decodePublishedCourseListEnvelope(
		publishedCourseListTestGeneration,
		page,
		[]byte(value),
	)
	if !hit {
		t.Fatal("字段齐全、可空字段为 null 的课程必须命中")
	}
	if len(decoded) != 1 {
		t.Fatalf("课程数量不符：%d", len(decoded))
	}
	if decoded[0].Description != nil || decoded[0].Capacity != nil {
		t.Fatalf("可空字段应解码为 nil：%+v", decoded[0])
	}
	if decoded[0].ID != "course-1" || decoded[0].Status != model.CourseStatusPublished {
		t.Fatalf("公开字段应完整解码：%+v", decoded[0])
	}
}

func TestPublishedCourseListCache_EncodeRejectsNonPublished(t *testing.T) {
	page := PublishedCourseListPage{Limit: 20, Offset: 0}
	statuses := []string{
		model.CourseStatusDraft,
		model.CourseStatusArchived,
		"",
		"unknown",
	}

	for _, status := range statuses {
		status := status
		t.Run("状态 "+status, func(t *testing.T) {
			courses := publishedCourseListTestCourses()
			courses[0].Status = status

			_, err := encodePublishedCourseListEnvelope(
				publishedCourseListTestGeneration,
				page,
				courses,
				time.Now(),
			)
			if !errors.Is(err, ErrPublishedCourseListCacheValueInvalid) {
				t.Fatalf("非已发布课程应被拒绝：%v", err)
			}
		})
	}
}

func TestPublishedCourseListCache_InvalidInputSkipsRedis(t *testing.T) {
	cases := []struct {
		name string

		lookup func(*RedisPublishedCourseListCache) error
	}{
		{
			name: "读取非法分页",
			lookup: func(cache *RedisPublishedCourseListCache) error {
				_, err := cache.Lookup(
					context.Background(),
					PublishedCourseListPage{Limit: 0, Offset: 0},
				)
				return err
			},
		},
		{
			name: "写入非法分页",
			lookup: func(cache *RedisPublishedCourseListCache) error {
				return cache.Store(
					context.Background(),
					PublishedCourseListPage{Limit: 0, Offset: 0},
					publishedCourseListTestGeneration,
					publishedCourseListTestCourses(),
				)
			},
		},
		{
			name: "写入非法代号",
			lookup: func(cache *RedisPublishedCourseListCache) error {
				return cache.Store(
					context.Background(),
					publishedCourseListTestPage(),
					"含冒号的非法代号:AAAAAAAAAA",
					publishedCourseListTestCourses(),
				)
			},
		},
		{
			name: "写入非已发布课程",
			lookup: func(cache *RedisPublishedCourseListCache) error {
				courses := publishedCourseListTestCourses()
				courses[0].Status = model.CourseStatusDraft
				return cache.Store(
					context.Background(),
					publishedCourseListTestPage(),
					publishedCourseListTestGeneration,
					courses,
				)
			},
		},
	}

	for _, test := range cases {
		test := test
		t.Run(test.name, func(t *testing.T) {
			client := newPublishedCourseListRedisFake()
			status := &publishedCourseListStatusFake{}
			cache := newPublishedCourseListTestCache(t, client, status)

			err := test.lookup(cache)
			if !errors.Is(err, ErrPublishedCourseListCacheKeyInvalid) &&
				!errors.Is(err, ErrPublishedCourseListCacheValueInvalid) {
				t.Fatalf("应返回稳定的入参错误：%v", err)
			}
			if calls := client.snapshot(); calls.get+calls.set+calls.setNX != 0 {
				t.Fatalf("入参非法时不得访问 Redis：%+v", calls)
			}
			if _, unavailable := status.snapshot(); unavailable != 0 {
				t.Fatal("入参非法不是 Redis 故障")
			}
		})
	}
}

func TestPublishedCourseListCache_ConstructorDefaults(t *testing.T) {
	t.Run("nil 客户端被拒绝", func(t *testing.T) {
		cache, err := NewRedisPublishedCourseListCache(
			nil,
			publishedCourseListTestNamespace,
		)
		if !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("nil 客户端应返回稳定不可用：%v", err)
		}
		if cache != nil {
			t.Fatal("nil 客户端不得返回对象")
		}
	})

	t.Run("生产默认值是固定 30 秒与密码安全随机源", func(t *testing.T) {
		cache := newPublishedCourseListTestCache(
			t,
			newPublishedCourseListRedisFake(),
			nil,
		)
		if cache.cacheTTL() != 30*time.Second {
			t.Fatalf("默认 TTL 必须是 30 秒：%s", cache.cacheTTL())
		}
		if cache.cacheTTL() != DefaultPublishedCourseListCacheTTL {
			t.Fatalf("默认 TTL 必须与应用常量一致：%s", cache.cacheTTL())
		}
		if cache.random != rand.Reader {
			t.Fatal("默认随机源必须是 crypto/rand.Reader")
		}
	})

	t.Run("零值对象安全退化为默认值", func(t *testing.T) {
		cache := &RedisPublishedCourseListCache{}
		if cache.cacheTTL() != DefaultPublishedCourseListCacheTTL {
			t.Fatalf("零值 TTL 应退化为默认值：%s", cache.cacheTTL())
		}
		if cache.randomSource() != rand.Reader {
			t.Fatal("零值随机源应退化为 crypto/rand.Reader")
		}
	})

	t.Run("零值对象不 panic 且返回稳定错误", func(t *testing.T) {
		cache := &RedisPublishedCourseListCache{}
		if _, err := cache.Lookup(
			context.Background(),
			publishedCourseListTestPage(),
		); !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("零值读取应返回稳定错误：%v", err)
		}
		if err := cache.Store(
			context.Background(),
			publishedCourseListTestPage(),
			publishedCourseListTestGeneration,
			publishedCourseListTestCourses(),
		); !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("零值写入应返回稳定错误：%v", err)
		}
		if err := cache.Invalidate(
			context.Background(),
		); !errors.Is(err, ErrPublishedCourseListCacheUnavailable) {
			t.Fatalf("零值失效应返回稳定错误：%v", err)
		}
	})

	t.Run("未提供健康上报者也能工作", func(t *testing.T) {
		client := newPublishedCourseListRedisFake()
		cache := newPublishedCourseListTestCache(t, client, nil)

		lookup, err := cache.Lookup(context.Background(), publishedCourseListTestPage())
		if err != nil || lookup.Hit {
			t.Fatalf("无健康上报者时读取应正常：hit=%t err=%v", lookup.Hit, err)
		}
	})
}

// 编译期断言：Redis 适配器必须实现公开的 PublishedCourseListCache 接口。
var _ PublishedCourseListCache = (*RedisPublishedCourseListCache)(nil)
