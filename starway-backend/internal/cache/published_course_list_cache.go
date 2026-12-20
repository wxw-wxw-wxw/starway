package cache

import (
	"bytes"           // 判断 courses 是否为真正的 JSON 数组。
	"context"         // 传递课程分页缓存操作的取消信号和超时。
	"encoding/base64" // 用无填充 URL 安全编码生成共享代号。
	"encoding/json"   // 序列化带 schema 版本和分页元数据的缓存信封。
	"errors"          // 定义缓存不可用、键无效和值无效错误。
	"strconv"         // 把分页数字拼进稳定的 Redis 键。
	"strings"         // 拼接 Redis 键并校验命名空间与代号字符集。
	"time"            // 设置分页缓存生存时间并记录信封生成时刻。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 只缓存公开列表所需的课程字段。
)

const (
	// DefaultPublishedCourseListCacheTTL 是页面缓存的默认生存时间上限。
	DefaultPublishedCourseListCacheTTL = 30 * time.Second

	// DefaultPublishedCourseListCacheNamespace 是已发布课程列表的默认键命名空间。
	//
	// 末尾的 v1 是键与序列化协议版本，不复用 G7 上下文缓存的命名空间。
	DefaultPublishedCourseListCacheNamespace = "starway:g8:courses:published:v1"

	publishedCourseListCacheSchemaVersion = 1

	// publishedCourseListGenerationBytes 是共享代号的随机字节数。
	publishedCourseListGenerationBytes = 16

	// publishedCourseListGenerationLength 是 16 字节经 RawURL 编码后的固定长度。
	publishedCourseListGenerationLength = 22

	publishedCourseListNamespaceMaxLength = 128

	// 分页边界与 internal/service 的课程列表保持一致，避免引入反向依赖。
	publishedCourseListMinLimit = 1
	publishedCourseListMaxLimit = 100

	// publishedCourseListGenerationRounds 限制代号竞争的重试轮数，避免无上限循环。
	publishedCourseListGenerationRounds = 3
)

var (
	// ErrPublishedCourseListCacheUnavailable 表示 Redis 不可用或共享代号协调状态不可信。
	ErrPublishedCourseListCacheUnavailable = errors.New("published course list cache unavailable")

	// ErrPublishedCourseListCacheKeyInvalid 表示分页、命名空间或共享代号格式无效。
	ErrPublishedCourseListCacheKeyInvalid = errors.New("published course list cache key invalid")

	// ErrPublishedCourseListCacheValueInvalid 表示只允许写入已发布状态的课程。
	ErrPublishedCourseListCacheValueInvalid = errors.New("published course list cache value invalid")
)

// PublishedCourseListPage 是公开课程列表的一页分页位置。
type PublishedCourseListPage struct {
	Limit int

	Offset int
}

// PublishedCourseListLookup 是一次缓存读取的结果。
type PublishedCourseListLookup struct {
	// Generation 是本次读取使用的共享代号；未命中时仍然返回，供回源后安全回填。
	Generation string

	Courses []model.Course

	// Hit 显式区分“已命中的空页”和“未命中”，不能用 Courses 是否为 nil 猜测。
	Hit bool
}

// PublishedCourseListCache 是已发布课程分页列表的可替换缓存。
//
// 它不承载权限判断：读取失败或未命中都由调用方回源 PostgreSQL。
type PublishedCourseListCache interface {
	Lookup(
		ctx context.Context,
		page PublishedCourseListPage,
	) (PublishedCourseListLookup, error)

	Store(
		ctx context.Context,
		page PublishedCourseListPage,
		generation string,
		courses []model.Course,
	) error

	Invalidate(ctx context.Context) error
}

// publishedCourseListEnvelope 是跨实例共享的版本化缓存值格式。
type publishedCourseListEnvelope struct {
	SchemaVersion int `json:"schema_version"`

	Generation string `json:"generation"`

	Limit int `json:"limit"`

	Offset int `json:"offset"`

	CachedAt time.Time `json:"cached_at"`

	Courses []publishedCourseListEntry `json:"courses"`
}

// publishedCourseListEnvelopeFields 是信封必须包含的全部顶层字段。
//
// 缺任何一个都说明写入路径不完整或值已损坏，不能靠 JSON 零值碰巧通过校验。
var publishedCourseListEnvelopeFields = []string{
	"schema_version",
	"generation",
	"limit",
	"offset",
	"cached_at",
	"courses",
}

// publishedCourseListEntryFields 是每个课程对象必须包含的全部字段。
//
// description 与 capacity 允许为 null，但字段本身不能缺失：缺失与“明确为空”是两种含义。
var publishedCourseListEntryFields = []string{
	"id",
	"teacher_id",
	"title",
	"description",
	"status",
	"capacity",
	"created_at",
	"updated_at",
}

// publishedCourseListEntry 只保存公开课程列表需要的字段，不写入任何私有内容。
type publishedCourseListEntry struct {
	ID string `json:"id"`

	TeacherID string `json:"teacher_id"`

	Title string `json:"title"`

	Description *string `json:"description"`

	Status string `json:"status"`

	Capacity *int `json:"capacity"`

	CreatedAt time.Time `json:"created_at"`

	UpdatedAt time.Time `json:"updated_at"`
}

// publishedCourseListGenerationKey 返回命名空间下的共享代号键。
func publishedCourseListGenerationKey(namespace string) string {
	return namespace + ":generation"
}

// publishedCourseListPageKey 返回某一代下固定分页的键。
//
// 键里只有协议版本、共享代号和分页位置：不含用户、角色或任何课程内容。
func publishedCourseListPageKey(
	namespace string,
	generation string,
	page PublishedCourseListPage,
) string {
	var builder strings.Builder
	builder.WriteString(namespace)
	builder.WriteString(":generation:")
	builder.WriteString(generation)
	builder.WriteString(":limit:")
	builder.WriteString(strconv.Itoa(page.Limit))
	builder.WriteString(":offset:")
	builder.WriteString(strconv.Itoa(page.Offset))
	return builder.String()
}

// validatePublishedCourseListNamespace 校验命名空间只含约定字符。
//
// 允许 ASCII 字母、数字、冒号、下划线和连字符：冒号是键分隔符，必须放行；
// 空白、通配符和路径或查询串字符一律拒绝，避免键空间被外部内容污染。
func validatePublishedCourseListNamespace(namespace string) error {
	if namespace == "" || len(namespace) > publishedCourseListNamespaceMaxLength {
		return ErrPublishedCourseListCacheKeyInvalid
	}
	for index := 0; index < len(namespace); index++ {
		if !isPublishedCourseListNamespaceByte(namespace[index]) {
			return ErrPublishedCourseListCacheKeyInvalid
		}
	}
	return nil
}

// isPublishedCourseListNamespaceByte 判断单个字节是否属于命名空间允许的字符集。
func isPublishedCourseListNamespaceByte(character byte) bool {
	switch {
	case character >= 'a' && character <= 'z':
		return true
	case character >= 'A' && character <= 'Z':
		return true
	case character >= '0' && character <= '9':
		return true
	case character == ':' || character == '_' || character == '-':
		return true
	default:
		return false
	}
}

// validatePublishedCourseListPage 校验分页边界，必须在访问 Redis 之前完成。
func validatePublishedCourseListPage(page PublishedCourseListPage) error {
	if page.Limit < publishedCourseListMinLimit ||
		page.Limit > publishedCourseListMaxLimit {
		return ErrPublishedCourseListCacheKeyInvalid
	}
	if page.Offset < 0 {
		return ErrPublishedCourseListCacheKeyInvalid
	}
	return nil
}

// validatePublishedCourseListGeneration 校验共享代号是 16 字节随机值的 RawURL 编码。
//
// 只接受字母、数字、下划线和连字符，因此分隔符冒号、填充等号和加号都不可能通过。
func validatePublishedCourseListGeneration(generation string) error {
	if len(generation) != publishedCourseListGenerationLength {
		return ErrPublishedCourseListCacheKeyInvalid
	}
	for index := 0; index < len(generation); index++ {
		if !isPublishedCourseListGenerationByte(generation[index]) {
			return ErrPublishedCourseListCacheKeyInvalid
		}
	}

	decoded, err := base64.RawURLEncoding.DecodeString(generation)
	if err != nil || len(decoded) != publishedCourseListGenerationBytes {
		return ErrPublishedCourseListCacheKeyInvalid
	}
	return nil
}

// isPublishedCourseListGenerationByte 判断单个字节是否属于代号允许的字符集。
func isPublishedCourseListGenerationByte(character byte) bool {
	switch {
	case character >= 'a' && character <= 'z':
		return true
	case character >= 'A' && character <= 'Z':
		return true
	case character >= '0' && character <= '9':
		return true
	case character == '_' || character == '-':
		return true
	default:
		return false
	}
}

// encodePublishedCourseListEnvelope 生成只含已发布课程的信封 JSON。
func encodePublishedCourseListEnvelope(
	generation string,
	page PublishedCourseListPage,
	courses []model.Course,
	cachedAt time.Time,
) ([]byte, error) {
	if err := validatePublishedCourseListGeneration(generation); err != nil {
		return nil, err
	}
	if err := validatePublishedCourseListPage(page); err != nil {
		return nil, err
	}

	// nil 切片也要落成 JSON 空数组，空页才能作为“已命中的空列表”被真正缓存。
	entries := make([]publishedCourseListEntry, 0, len(courses))
	for index := range courses {
		course := courses[index]
		if course.Status != model.CourseStatusPublished {
			return nil, ErrPublishedCourseListCacheValueInvalid
		}
		entries = append(
			entries,
			publishedCourseListEntry{
				ID:          course.ID,
				TeacherID:   course.TeacherID,
				Title:       course.Title,
				Description: course.Description,
				Status:      course.Status,
				Capacity:    course.Capacity,
				CreatedAt:   course.CreatedAt,
				UpdatedAt:   course.UpdatedAt,
			},
		)
	}

	return json.Marshal(
		publishedCourseListEnvelope{
			SchemaVersion: publishedCourseListCacheSchemaVersion,
			Generation:    generation,
			Limit:         page.Limit,
			Offset:        page.Offset,
			CachedAt:      cachedAt.UTC(),
			Courses:       entries,
		},
	)
}

// decodePublishedCourseListEnvelope 只在键与值元数据完全匹配时返回命中。
//
// 协议结构必须完整：顶层字段与课程字段缺一不可，courses 必须是真正的 JSON 数组，
// cached_at 不得为零值。损坏、跨代或分页不匹配的数据都返回未命中：
// 这不是 Redis 故障，调用方可以回源覆盖修复。
func decodePublishedCourseListEnvelope(
	generation string,
	page PublishedCourseListPage,
	data []byte,
) ([]model.Course, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, false
	}
	// 空页必须由 "courses":[] 表达，缺字段不能用“键不存在”冒充已命中的空页；
	// 同理，缺少 offset 时零值会碰巧等于首页分页，必须先按字段存在性拦下。
	for _, name := range publishedCourseListEnvelopeFields {
		if _, exists := fields[name]; !exists {
			return nil, false
		}
	}

	// courses 必须是数组：null、对象、字符串或数字都不是合法空页。
	rawCourses := bytes.TrimSpace(fields["courses"])
	if len(rawCourses) == 0 || rawCourses[0] != '[' {
		return nil, false
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(rawCourses, &entries); err != nil {
		return nil, false
	}

	var envelope publishedCourseListEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, false
	}
	if envelope.SchemaVersion != publishedCourseListCacheSchemaVersion ||
		envelope.Generation != generation ||
		envelope.Limit != page.Limit ||
		envelope.Offset != page.Offset {
		return nil, false
	}
	// cached_at 是这份列表何时算出来的凭证，零值说明写入路径不完整。
	if envelope.CachedAt.IsZero() {
		return nil, false
	}

	courses := make([]model.Course, 0, len(entries))
	for index := range entries {
		// 可空字段允许为 null，但不允许缺失：缺字段说明值不是本组件写出的协议格式。
		for _, name := range publishedCourseListEntryFields {
			if _, exists := entries[index][name]; !exists {
				return nil, false
			}
		}
		entry := envelope.Courses[index]
		// 缓存里出现非已发布课程说明数据不可信，按未命中处理并交由回源修复。
		if entry.Status != model.CourseStatusPublished {
			return nil, false
		}
		courses = append(
			courses,
			model.Course{
				ID:          entry.ID,
				TeacherID:   entry.TeacherID,
				Title:       entry.Title,
				Description: entry.Description,
				Status:      entry.Status,
				Capacity:    entry.Capacity,
				CreatedAt:   entry.CreatedAt,
				UpdatedAt:   entry.UpdatedAt,
			},
		)
	}
	return courses, true
}

// publishedCourseListContextError 返回调用方上下文的取消或超时原因。
func publishedCourseListContextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
