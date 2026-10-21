package cache

import (
	"bytes"         // 严格解码时定位 JSON 字节流并检查尾随内容。
	"context"       // 传递上下文缓存操作的取消信号和超时。
	"encoding/json" // 序列化跨 Go 与 Python 共用的 JSON 信封。
	"errors"        // 定义缓存未命中和缓存键无效错误。
	"fmt"           // 组合包含稳定作用域的 Redis 键。
	"io"            // 判定严格解码后是否还有尾随的第二个 JSON 值。
	"reflect"       // 先解到临时值，非法缓存不向调用方写部分结果。
	"strings"       // 校验 Redis 键组件并匹配失效作用域。
	"time"          // 记录缓存时间并设置缓存生存时间。
	"unicode/utf8"  // 按 Unicode 字符数校验视觉投影上限。
)

const (
	contextCacheKeyNamespace        = "starway:g7:context:v2"
	contextCacheSchemaVersion       = 2
	contextCacheInvalidationTimeout = time.Second
	contextCacheWriteTimeout        = time.Second

	DefaultProfileCacheTTL    = 45 * time.Minute
	DefaultPinCacheTTL        = 45 * time.Minute
	DefaultOverviewCacheTTL   = 30 * time.Minute
	DefaultMainRecentCacheTTL = 20 * time.Minute
	DefaultSideRecentCacheTTL = 20 * time.Minute

	ContextCacheKindProfile      = "profile"
	ContextCacheKindPin          = "pin"
	ContextCacheKindMainOverview = "main:overview"
	ContextCacheKindSideOverview = "side:overview"
	ContextCacheKindMainRecent   = "main:recent"
	ContextCacheKindSideRecent   = "side:recent"

	// RuntimeVisionStatus* 是视觉分析允许进入缓存与历史投影的三态。
	RuntimeVisionStatusSufficient         = "sufficient"
	RuntimeVisionStatusNeedsClarification = "needs_clarification"
	RuntimeVisionStatusNeedsReupload      = "needs_reupload"

	// runtimeVisionProjectionMaxRunes 与数据库 compact_projection 上限一致。
	runtimeVisionProjectionMaxRunes = 4000
)

var (
	// ErrContextCacheMiss 表示缓存不存在、过期或版本元数据不匹配。
	ErrContextCacheMiss = errors.New("context cache miss")

	// ErrContextCacheKeyInvalid 表示缓存键缺少用户、资源或版本边界。
	ErrContextCacheKeyInvalid = errors.New("context cache key invalid")

	// ErrContextCacheUnavailable 表示缓存后端未配置或未连接。
	ErrContextCacheUnavailable = errors.New("context cache unavailable")
)

// ContextCacheScope 标识需要一起读取或失效的用户与资源范围。
type ContextCacheScope struct {
	Kind string

	UserID string

	ConversationID string

	SideThreadID string

	// PinID 使删除后重建的 Pin 不会复用旧缓存键。
	PinID string
}

// ContextCacheKey 描述一个带数据版本和历史边界的独立上下文组件。
type ContextCacheKey struct {
	Scope ContextCacheScope

	DataVersion int64

	Boundary int64

	Limit int
}

// ContextCache 是可替换的上下文缓存接口；读取失败由调用方回退 PostgreSQL。
type ContextCache interface {
	Get(ctx context.Context, key ContextCacheKey, destination any) error

	Set(ctx context.Context, key ContextCacheKey, value any, ttl time.Duration) error

	InvalidateScope(ctx context.Context, scope ContextCacheScope) error
}

// ContextCacheEnvelope 是 Go 与 Python 共享的版本化缓存值格式。
type ContextCacheEnvelope struct {
	SchemaVersion int `json:"schema_version"`

	DataVersion int64 `json:"data_version"`

	UserID string `json:"user_id"`

	ResourceType string `json:"resource_type"`

	ResourceID string `json:"resource_id"`

	ConversationID string `json:"conversation_id,omitempty"`

	SideThreadID string `json:"side_thread_id,omitempty"`

	PinID string `json:"pin_id,omitempty"`

	Boundary int64 `json:"boundary,omitempty"`

	Limit int `json:"limit,omitempty"`

	CachedAt time.Time `json:"cached_at"`

	Data json.RawMessage `json:"data"`
}

// LearningProfileContextCache 保存 Runtime 所需的精简画像字段。
type LearningProfileContextCache struct {
	UserID                 string  `json:"user_id"`
	EducationStage         *string `json:"education_stage,omitempty"`
	GradeLevel             *string `json:"grade_level,omitempty"`
	PrimarySubject         *string `json:"primary_subject,omitempty"`
	LearningGoal           *string `json:"learning_goal,omitempty"`
	DetailLevel            string  `json:"detail_level"`
	GuidanceMode           string  `json:"guidance_mode"`
	PreferExamples         bool    `json:"prefer_examples"`
	PreferFormulas         bool    `json:"prefer_formulas"`
	PreferVisuals          bool    `json:"prefer_visuals"`
	ProactiveCorrection    bool    `json:"proactive_correction"`
	ReviewReminders        bool    `json:"review_reminders"`
	PersonalizationEnabled bool    `json:"personalization_enabled"`
	Version                int     `json:"version"`
}

// PinnedMessageContextCache 保存 Pin 元数据及其固定回答正文。
type PinnedMessageContextCache struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	MessageVersion int    `json:"message_version"`
	MessageContent string `json:"message_content"`
	Version        int    `json:"version"`
}

// OverviewContextCache 保存总览摘要，不包含高维向量字段。
type OverviewContextCache struct {
	SummaryType     string `json:"summary_type"`
	StartPosition   int64  `json:"start_position"`
	EndPosition     int64  `json:"end_position"`
	Content         string `json:"content"`
	CoverageVersion int64  `json:"coverage_version"`
	Version         int    `json:"version"`
}

// RuntimeMessageContextCache 对齐 Python Runtime 的消息字段。
type RuntimeMessageContextCache struct {
	ID             string    `json:"id"`
	SequenceNumber int64     `json:"sequence_number"`
	Role           string    `json:"role"`
	Content        string    `json:"content"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

// RuntimeTurnContextCache 保存一组已完成的主线问答。
type RuntimeTurnContextCache struct {
	UserMessage      RuntimeMessageContextCache `json:"user_message"`
	AssistantMessage RuntimeMessageContextCache `json:"assistant_message"`

	// VisionContext 是该轮用户消息对应的有界视觉投影，纯文字轮次省略。
	VisionContext *RuntimeVisionContextCache `json:"vision_context,omitempty"`
}

// RuntimeVisionContextCache 是主线轮次可选携带的有界视觉投影。
type RuntimeVisionContextCache struct {
	Status string `json:"status"`

	CompactProjection string `json:"compact_projection"`
}

// ValidateRuntimeVisionContext 校验单条视觉投影；nil 表示纯文字轮次，合法。
// 非法值与缓存未命中同义，调用方必须回退 PostgreSQL，不得使用该值。
//
// 长度按原始字符串的 Unicode 字符数计算：去掉首尾空白只用来判断投影是否为
// 空，不能放大四千字符上限；投影文本本身不裁剪、不改写。
func ValidateRuntimeVisionContext(projection *RuntimeVisionContextCache) error {
	if projection == nil {
		return nil
	}
	switch projection.Status {
	case RuntimeVisionStatusSufficient,
		RuntimeVisionStatusNeedsClarification,
		RuntimeVisionStatusNeedsReupload:
	default:
		return ErrContextCacheMiss
	}
	if strings.TrimSpace(projection.CompactProjection) == "" {
		return ErrContextCacheMiss
	}
	if utf8.RuneCountInString(projection.CompactProjection) > runtimeVisionProjectionMaxRunes {
		return ErrContextCacheMiss
	}
	if strings.Contains(projection.CompactProjection, "\r") {
		return ErrContextCacheMiss
	}
	return nil
}

// ValidateRuntimeTurnContextCache 校验主线轮次缓存值，含可选视觉投影。
func ValidateRuntimeTurnContextCache(turn RuntimeTurnContextCache) error {
	return ValidateRuntimeVisionContext(turn.VisionContext)
}

// validateMainRecentContextCache 逐轮校验主线历史里携带的视觉投影。
func validateMainRecentContextCache(value MainRecentContextCache) error {
	for _, turn := range value.History {
		if err := ValidateRuntimeTurnContextCache(turn); err != nil {
			return err
		}
	}
	return nil
}

// validateContextCacheVisionValue 对携带视觉投影的缓存值做逐轮校验：
// 值和指针两种形态都必须覆盖，避免某条写入路径绕过校验。
func validateContextCacheVisionValue(value any) error {
	switch typed := value.(type) {
	case MainRecentContextCache:
		return validateMainRecentContextCache(typed)
	case *MainRecentContextCache:
		if typed == nil {
			return nil
		}
		return validateMainRecentContextCache(*typed)
	default:
		return nil
	}
}

// decodeContextCacheJSONStrict 严格解码 v2 缓存 JSON：拒绝未知字段，
// 并拒绝尾随的第二个 JSON 值或任何多余内容。
func decodeContextCacheJSONStrict(data []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return ErrContextCacheMiss
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ErrContextCacheMiss
	}
	return nil
}

// MainRecentContextCache 保存有界主线历史。
type MainRecentContextCache struct {
	History []RuntimeTurnContextCache `json:"history"`
}

// SideTurnContextCache 保存一组已完成的旁路问答。
type SideTurnContextCache struct {
	TurnNumber      int64  `json:"turn_number"`
	QuestionContent string `json:"question_content"`
	AnswerContent   string `json:"answer_content"`
}

// SideRecentContextCache 保存有界旁路历史。
type SideRecentContextCache struct {
	History []SideTurnContextCache `json:"history"`
}

// ContextCacheTTLs 保存不同上下文组件的缓存生存时间。
type ContextCacheTTLs struct {
	Profile    time.Duration
	Pin        time.Duration
	Overview   time.Duration
	MainRecent time.Duration
	SideRecent time.Duration
}

// DefaultContextCacheTTLs 返回 G7 第一版默认缓存时间。
func DefaultContextCacheTTLs() ContextCacheTTLs {
	return ContextCacheTTLs{
		Profile:    DefaultProfileCacheTTL,
		Pin:        DefaultPinCacheTTL,
		Overview:   DefaultOverviewCacheTTL,
		MainRecent: DefaultMainRecentCacheTTL,
		SideRecent: DefaultSideRecentCacheTTL,
	}
}

// ContextCacheWithTTLs 使用配置的 TTL 包装底层缓存，不改变读取与失效行为。
type ContextCacheWithTTLs struct {
	cache ContextCache
	ttls  ContextCacheTTLs
}

// NewContextCacheWithTTLs 创建带组件级 TTL 的缓存包装器。
func NewContextCacheWithTTLs(
	contextCache ContextCache,
	ttls ContextCacheTTLs,
) *ContextCacheWithTTLs {
	return &ContextCacheWithTTLs{cache: contextCache, ttls: ttls}
}

// Get 将读取交给底层缓存。
func (c *ContextCacheWithTTLs) Get(
	ctx context.Context,
	key ContextCacheKey,
	destination any,
) error {
	if c == nil || c.cache == nil {
		return ErrContextCacheUnavailable
	}
	return c.cache.Get(ctx, key, destination)
}

// Set 按组件类型选择 TTL 后写入底层缓存。
func (c *ContextCacheWithTTLs) Set(
	ctx context.Context,
	key ContextCacheKey,
	value any,
	_ time.Duration,
) error {
	if c == nil || c.cache == nil {
		return ErrContextCacheUnavailable
	}
	ttl := c.ttls.forKind(key.Scope.Kind)
	if ttl <= 0 {
		ttl = DefaultContextCacheTTLs().forKind(key.Scope.Kind)
	}
	if ttl <= 0 {
		return ErrContextCacheKeyInvalid
	}
	return c.cache.Set(ctx, key, value, ttl)
}

// InvalidateScope 将失效请求交给底层缓存。
func (c *ContextCacheWithTTLs) InvalidateScope(
	ctx context.Context,
	scope ContextCacheScope,
) error {
	if c == nil || c.cache == nil {
		return ErrContextCacheUnavailable
	}
	return c.cache.InvalidateScope(ctx, scope)
}

func (ttls ContextCacheTTLs) forKind(kind string) time.Duration {
	switch kind {
	case ContextCacheKindProfile:
		return ttls.Profile
	case ContextCacheKindPin:
		return ttls.Pin
	case ContextCacheKindMainOverview, ContextCacheKindSideOverview:
		return ttls.Overview
	case ContextCacheKindMainRecent:
		return ttls.MainRecent
	case ContextCacheKindSideRecent:
		return ttls.SideRecent
	default:
		return 0
	}
}

// RedisKey 返回跨服务稳定的 Redis 键；键中包含用户、资源及源数据版本。
func (key ContextCacheKey) RedisKey() (string, error) {
	if err := validateContextCacheKey(key); err != nil {
		return "", err
	}

	scope := key.Scope
	resourceID := scope.ConversationID
	if scope.Kind == ContextCacheKindProfile {
		resourceID = scope.UserID
	}
	parts := []string{
		contextCacheKeyNamespace,
		scope.Kind,
		scope.UserID,
		resourceID,
	}
	if scope.SideThreadID != "" {
		parts = append(parts, scope.SideThreadID)
	}
	if scope.Kind == ContextCacheKindPin {
		parts = append(parts, scope.PinID)
	}
	if key.Boundary > 0 {
		parts = append(parts, "before", fmt.Sprint(key.Boundary), "limit", fmt.Sprint(key.Limit))
	}
	parts = append(parts, "v", fmt.Sprint(key.DataVersion))
	return strings.Join(parts, ":"), nil
}

// EncodeContextCacheEnvelope 生成带用户、资源、边界和版本信息的缓存 JSON。
// 写出主线历史前逐轮校验视觉投影：非法值返回非 nil 错误，调用方不得写入 Redis。
func EncodeContextCacheEnvelope(
	key ContextCacheKey,
	value any,
	cachedAt time.Time,
) ([]byte, error) {
	if err := validateContextCacheKey(key); err != nil {
		return nil, err
	}
	if err := validateContextCacheVisionValue(value); err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	envelope := ContextCacheEnvelope{
		SchemaVersion:  contextCacheSchemaVersion,
		DataVersion:    key.DataVersion,
		UserID:         key.Scope.UserID,
		ResourceType:   contextCacheResourceType(key.Scope.Kind),
		ResourceID:     contextCacheResourceID(key.Scope),
		ConversationID: key.Scope.ConversationID,
		SideThreadID:   key.Scope.SideThreadID,
		PinID:          key.Scope.PinID,
		Boundary:       key.Boundary,
		Limit:          key.Limit,
		CachedAt:       cachedAt.UTC(),
		Data:           data,
	}
	return json.Marshal(envelope)
}

// DecodeContextCacheEnvelope 仅接受键与值元数据完全匹配的缓存数据。
// 信封与 data 都严格拒绝未知字段和尾随的第二个 JSON 值；解码主线历史后还要
// 逐轮校验视觉投影。任何非法的 v2 值统一返回 ErrContextCacheMiss，并且不向
// destination 写入部分结果——调用方只能整体回退 PostgreSQL。
func DecodeContextCacheEnvelope(
	key ContextCacheKey,
	data []byte,
	destination any,
) error {
	if err := validateContextCacheKey(key); err != nil {
		return err
	}
	destinationValue := reflect.ValueOf(destination)
	if destinationValue.Kind() != reflect.Pointer || destinationValue.IsNil() {
		return ErrContextCacheMiss
	}
	var envelope ContextCacheEnvelope
	if err := decodeContextCacheJSONStrict(data, &envelope); err != nil {
		return ErrContextCacheMiss
	}
	if envelope.SchemaVersion != contextCacheSchemaVersion ||
		envelope.DataVersion != key.DataVersion ||
		envelope.UserID != key.Scope.UserID ||
		envelope.ResourceType != contextCacheResourceType(key.Scope.Kind) ||
		envelope.ResourceID != contextCacheResourceID(key.Scope) ||
		envelope.ConversationID != key.Scope.ConversationID ||
		envelope.SideThreadID != key.Scope.SideThreadID ||
		envelope.PinID != key.Scope.PinID ||
		envelope.Boundary != key.Boundary ||
		envelope.Limit != key.Limit ||
		len(envelope.Data) == 0 {
		return ErrContextCacheMiss
	}
	// 先解到临时值再整体拷贝：严格解码或语义校验在中途失败时，
	// 调用方的目标变量必须保持原样，不能留下可被使用的部分结果。
	staged := reflect.New(destinationValue.Type().Elem())
	if err := decodeContextCacheJSONStrict(envelope.Data, staged.Interface()); err != nil {
		return ErrContextCacheMiss
	}
	if err := validateContextCacheVisionValue(staged.Interface()); err != nil {
		return ErrContextCacheMiss
	}
	destinationValue.Elem().Set(staged.Elem())
	return nil
}

func contextCacheScopePattern(
	scope ContextCacheScope,
) (string, error) {
	if err := validateContextCacheInvalidationScope(scope); err != nil {
		return "", err
	}
	resourceID := scope.ConversationID
	if scope.Kind == ContextCacheKindProfile {
		resourceID = scope.UserID
	}
	parts := []string{
		contextCacheKeyNamespace,
		scope.Kind,
		scope.UserID,
		resourceID,
	}
	if scope.SideThreadID != "" {
		parts = append(parts, scope.SideThreadID)
	} else if strings.HasPrefix(scope.Kind, "side:") {
		parts = append(parts, "*")
	}
	if scope.Kind == ContextCacheKindPin && scope.PinID != "" {
		parts = append(parts, scope.PinID)
	}
	return strings.Join(parts, ":") + ":*", nil
}

// InvalidateScopeBestEffort 在已完成的数据库写入后有界地尽力失效缓存。
// 缓存不可用时只更新依赖健康状态，不改变已成功的数据库结果。
func InvalidateScopeBestEffort(
	ctx context.Context,
	contextCache ContextCache,
	scope ContextCacheScope,
) {
	if contextCache == nil {
		return
	}
	baseContext := context.Background()
	if ctx != nil {
		baseContext = context.WithoutCancel(ctx)
	}
	invalidationContext, cancel := context.WithTimeout(
		baseContext,
		contextCacheInvalidationTimeout,
	)
	defer cancel()
	_ = contextCache.InvalidateScope(invalidationContext, scope)
}

// SetBestEffort 在数据库成功读取或写入后有界地尽力填充缓存。
func SetBestEffort(
	ctx context.Context,
	contextCache ContextCache,
	key ContextCacheKey,
	value any,
) {
	if contextCache == nil {
		return
	}
	baseContext := context.Background()
	if ctx != nil {
		baseContext = context.WithoutCancel(ctx)
	}
	writeContext, cancel := context.WithTimeout(baseContext, contextCacheWriteTimeout)
	defer cancel()
	_ = contextCache.Set(writeContext, key, value, DefaultContextCacheTTLs().forKind(key.Scope.Kind))
}

// InvalidateConversationBestEffort 清理会话主线上下文及其所有旁路线程缓存。
func InvalidateConversationBestEffort(
	ctx context.Context,
	contextCache ContextCache,
	userID string,
	conversationID string,
) {
	if contextCache == nil {
		return
	}
	baseContext := context.Background()
	if ctx != nil {
		baseContext = context.WithoutCancel(ctx)
	}
	invalidationContext, cancel := context.WithTimeout(
		baseContext,
		contextCacheInvalidationTimeout,
	)
	defer cancel()

	for _, scope := range []ContextCacheScope{
		{Kind: ContextCacheKindPin, UserID: userID, ConversationID: conversationID},
		{Kind: ContextCacheKindMainOverview, UserID: userID, ConversationID: conversationID},
		{Kind: ContextCacheKindMainRecent, UserID: userID, ConversationID: conversationID},
		{Kind: ContextCacheKindSideOverview, UserID: userID, ConversationID: conversationID},
		{Kind: ContextCacheKindSideRecent, UserID: userID, ConversationID: conversationID},
	} {
		_ = contextCache.InvalidateScope(invalidationContext, scope)
		if invalidationContext.Err() != nil {
			return
		}
	}
}

// InvalidateSideThreadBestEffort 清理指定旁路线程的摘要和近期问答缓存。
func InvalidateSideThreadBestEffort(
	ctx context.Context,
	contextCache ContextCache,
	userID string,
	conversationID string,
	sideThreadID string,
) {
	InvalidateScopeBestEffort(
		ctx,
		contextCache,
		ContextCacheScope{
			Kind:           ContextCacheKindSideOverview,
			UserID:         userID,
			ConversationID: conversationID,
			SideThreadID:   sideThreadID,
		},
	)
	InvalidateScopeBestEffort(
		ctx,
		contextCache,
		ContextCacheScope{
			Kind:           ContextCacheKindSideRecent,
			UserID:         userID,
			ConversationID: conversationID,
			SideThreadID:   sideThreadID,
		},
	)
}

func validateContextCacheKey(key ContextCacheKey) error {
	if key.DataVersion < 1 || validateContextCacheScope(key.Scope) != nil {
		return ErrContextCacheKeyInvalid
	}
	switch key.Scope.Kind {
	case ContextCacheKindMainRecent, ContextCacheKindSideRecent:
		if key.Boundary < 1 || key.Limit < 1 {
			return ErrContextCacheKeyInvalid
		}
	case ContextCacheKindProfile,
		ContextCacheKindPin,
		ContextCacheKindMainOverview,
		ContextCacheKindSideOverview:
		if key.Boundary != 0 || key.Limit != 0 {
			return ErrContextCacheKeyInvalid
		}
	default:
		return ErrContextCacheKeyInvalid
	}
	return nil
}

func validateContextCacheScope(scope ContextCacheScope) error {
	return validateContextCacheScopeWithThread(scope, false)
}

func validateContextCacheInvalidationScope(scope ContextCacheScope) error {
	return validateContextCacheScopeWithThread(scope, true)
}

func validateContextCacheScopeWithThread(
	scope ContextCacheScope,
	allowAllSideThreads bool,
) error {
	if !isContextCacheKeyComponent(scope.UserID) {
		return ErrContextCacheKeyInvalid
	}
	switch scope.Kind {
	case ContextCacheKindProfile:
		if scope.ConversationID != "" || scope.SideThreadID != "" || scope.PinID != "" {
			return ErrContextCacheKeyInvalid
		}
	case ContextCacheKindPin:
		if !isContextCacheKeyComponent(scope.ConversationID) ||
			scope.SideThreadID != "" ||
			(!allowAllSideThreads && scope.PinID == "") ||
			(scope.PinID != "" && !isContextCacheKeyComponent(scope.PinID)) {
			return ErrContextCacheKeyInvalid
		}
	case ContextCacheKindMainOverview, ContextCacheKindMainRecent:
		if !isContextCacheKeyComponent(scope.ConversationID) || scope.SideThreadID != "" || scope.PinID != "" {
			return ErrContextCacheKeyInvalid
		}
	case ContextCacheKindSideOverview, ContextCacheKindSideRecent:
		if !isContextCacheKeyComponent(scope.ConversationID) ||
			scope.PinID != "" ||
			(!allowAllSideThreads || scope.SideThreadID != "") &&
				!isContextCacheKeyComponent(scope.SideThreadID) {
			return ErrContextCacheKeyInvalid
		}
	default:
		return ErrContextCacheKeyInvalid
	}
	return nil
}

func isContextCacheKeyComponent(value string) bool {
	if value == "" || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func contextCacheResourceType(kind string) string {
	if kind == ContextCacheKindProfile {
		return "user"
	}
	if strings.HasPrefix(kind, "side:") {
		return "side"
	}
	return "main"
}

func contextCacheResourceID(scope ContextCacheScope) string {
	if scope.Kind == ContextCacheKindProfile {
		return scope.UserID
	}
	if scope.SideThreadID != "" {
		return scope.SideThreadID
	}
	return scope.ConversationID
}
