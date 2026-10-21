package cache

import (
	"context"       // 为模拟缓存读写提供操作上下文。
	"encoding/json" // 解析缓存信封字段与版本元数据。
	"errors"        // 断言缓存未命中和无效键错误。
	"os"            // 读取独立的测试 Redis 连接地址。
	"path"          // 按 Redis 键的分段通配模式匹配失效范围。
	"strconv"       // 为严格校验用例生成互不冲突的作用域标识。
	"strings"       // 校验键包含必要的隔离边界。
	"testing"       // 验证缓存键、信封和接口替身。
	"time"          // 验证模拟缓存 TTL 到期。

	"github.com/redis/go-redis/v9" // 向真实 Redis 写入非法 v2 原始值验证未命中。
)

func TestContextCacheKey_RedisKeyContainsScopeAndVersion(t *testing.T) {
	tests := []struct {
		name string
		key  ContextCacheKey
		want []string
	}{
		{
			name: "用户画像",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindProfile, UserID: "user-a"},
				DataVersion: 3,
			},
			want: []string{"profile", "user-a", "v:3"},
		},
		{
			name: "Pin 按会话与唯一记录隔离",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindPin, UserID: "user-a", ConversationID: "conversation-a", PinID: "pin-a"},
				DataVersion: 2,
			},
			want: []string{"pin", "user-a", "conversation-a", "pin-a", "v:2"},
		},
		{
			name: "主线近期历史",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindMainRecent, UserID: "user-a", ConversationID: "conversation-a"},
				DataVersion: 18,
				Boundary:    20,
				Limit:       5,
			},
			want: []string{"main:recent", "user-a", "conversation-a", "before:20:limit:5", "v:18"},
		},
		{
			name: "旁路近期历史",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindSideRecent, UserID: "user-a", ConversationID: "conversation-a", SideThreadID: "side-a"},
				DataVersion: 4,
				Boundary:    5,
				Limit:       3,
			},
			want: []string{"side:recent", "user-a", "conversation-a", "side-a", "before:5:limit:3", "v:4"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			key, err := test.key.RedisKey()
			if err != nil {
				t.Fatal(err)
			}
			for _, component := range test.want {
				if !strings.Contains(key, component) {
					t.Fatalf("缓存键缺少隔离组件 %q：%s", component, key)
				}
			}
		})
	}
}

func TestContextCacheKey_RejectsInvalidScopeAndBoundary(t *testing.T) {
	tests := []struct {
		name string
		key  ContextCacheKey
	}{
		{
			name: "缺少用户",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindProfile},
				DataVersion: 1,
			},
		},
		{
			name: "Pin 缺少唯一记录编号",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindPin, UserID: "user-a", ConversationID: "conversation-a"},
				DataVersion: 1,
			},
		},
		{
			name: "用户画像误带 Pin 编号",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindProfile, UserID: "user-a", PinID: "pin-a"},
				DataVersion: 1,
			},
		},
		{
			name: "用户标识包含分隔符",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindProfile, UserID: "user:other"},
				DataVersion: 1,
			},
		},
		{
			name: "主线缓存误带旁路作用域",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindMainOverview, UserID: "user-a", ConversationID: "conversation-a", SideThreadID: "side-a"},
				DataVersion: 1,
			},
		},
		{
			name: "近期历史缺少边界",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindMainRecent, UserID: "user-a", ConversationID: "conversation-a"},
				DataVersion: 1,
				Limit:       5,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.key.RedisKey(); !errors.Is(err, ErrContextCacheKeyInvalid) {
				t.Fatalf("无效缓存键应被拒绝，实际为：%v", err)
			}
		})
	}
}

func TestContextCacheEnvelope_RejectsStaleAndCrossUserValues(t *testing.T) {
	key := ContextCacheKey{
		Scope:       ContextCacheScope{Kind: ContextCacheKindProfile, UserID: "user-a"},
		DataVersion: 7,
	}
	encoded, err := EncodeContextCacheEnvelope(
		key,
		cacheTestValue{Content: "画像内容"},
		time.Date(2026, time.September, 12, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60)),
	)
	if err != nil {
		t.Fatal(err)
	}
	var decoded cacheTestValue
	if err := DecodeContextCacheEnvelope(key, encoded, &decoded); err != nil {
		t.Fatalf("匹配用户和版本的信封应可读取：%v", err)
	}
	if decoded.Content != "画像内容" {
		t.Fatalf("缓存信封数据解码错误：%+v", decoded)
	}

	wrongUserKey := key
	wrongUserKey.Scope.UserID = "user-b"
	if err := DecodeContextCacheEnvelope(wrongUserKey, encoded, &decoded); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("其他用户的缓存应视为未命中，实际为：%v", err)
	}
	wrongVersionKey := key
	wrongVersionKey.DataVersion++
	if err := DecodeContextCacheEnvelope(wrongVersionKey, encoded, &decoded); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("旧版本缓存应视为未命中，实际为：%v", err)
	}
}

func TestContextCacheKey_GoldenKeysMatchPython(t *testing.T) {
	tests := []struct {
		name string
		key  ContextCacheKey
		want string
	}{
		{
			name: "主线近期历史",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindMainRecent, UserID: "user-a", ConversationID: "conversation-a"},
				DataVersion: 18,
				Boundary:    20,
				Limit:       5,
			},
			want: "starway:g7:context:v2:main:recent:user-a:conversation-a:before:20:limit:5:v:18",
		},
		{
			name: "旁路总览",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindSideOverview, UserID: "user-a", ConversationID: "conversation-a", SideThreadID: "side-a"},
				DataVersion: 3,
			},
			want: "starway:g7:context:v2:side:overview:user-a:conversation-a:side-a:v:3",
		},
		{
			name: "旁路近期历史",
			key: ContextCacheKey{
				Scope:       ContextCacheScope{Kind: ContextCacheKindSideRecent, UserID: "user-a", ConversationID: "conversation-a", SideThreadID: "side-a"},
				DataVersion: 4,
				Boundary:    5,
				Limit:       3,
			},
			want: "starway:g7:context:v2:side:recent:user-a:conversation-a:side-a:before:5:limit:3:v:4",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.key.RedisKey()
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf(
					"缓存键与跨语言规范逐字符不一致：\n得到 %s\n期望 %s",
					got,
					test.want,
				)
			}
		})
	}
}

func TestContextCacheEnvelope_UsesSchemaVersionTwo(t *testing.T) {
	key := ContextCacheKey{
		Scope:       ContextCacheScope{Kind: ContextCacheKindMainRecent, UserID: "user-a", ConversationID: "conversation-a"},
		DataVersion: 3,
		Boundary:    10,
		Limit:       4,
	}

	encoded, err := EncodeContextCacheEnvelope(
		key,
		cacheTestValue{Content: "内容"},
		time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}

	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &envelope); err != nil {
		t.Fatal(err)
	}

	if string(envelope["schema_version"]) != "2" {
		t.Fatalf("缓存信封版本必须是 2，实际为 %s", envelope["schema_version"])
	}

	// v1 信封即使其它元数据完全匹配也必须视为未命中，绝不双读旧版本。
	stale, err := json.Marshal(map[string]any{
		"schema_version":  1,
		"data_version":    key.DataVersion,
		"user_id":         key.Scope.UserID,
		"resource_type":   contextCacheResourceType(key.Scope.Kind),
		"resource_id":     contextCacheResourceID(key.Scope),
		"conversation_id": key.Scope.ConversationID,
		"side_thread_id":  key.Scope.SideThreadID,
		"pin_id":          key.Scope.PinID,
		"boundary":        key.Boundary,
		"limit":           key.Limit,
		"cached_at":       time.Now().UTC(),
		"data":            map[string]string{"content": "旧缓存"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var decoded cacheTestValue
	if err := DecodeContextCacheEnvelope(key, stale, &decoded); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("v1 缓存必须视为未命中，实际为：%v", err)
	}
}

func TestRuntimeVisionContext_Validation(t *testing.T) {
	tests := []struct {
		name       string
		projection *RuntimeVisionContextCache
		wantErr    bool
	}{
		{name: "纯文字轮次省略投影", projection: nil},
		{
			name: "充分状态",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: "视觉状态：sufficient",
			},
		},
		{
			name: "需要澄清状态",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusNeedsClarification,
				CompactProjection: "需要澄清",
			},
		},
		{
			name: "需要重传状态",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusNeedsReupload,
				CompactProjection: "需要重新上传",
			},
		},
		{
			name: "四千字符边界内",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: strings.Repeat("题", 4000),
			},
		},
		{
			name: "未知状态",
			projection: &RuntimeVisionContextCache{
				Status:            "failed",
				CompactProjection: "文本",
			},
			wantErr: true,
		},
		{
			name: "缺少状态",
			projection: &RuntimeVisionContextCache{
				CompactProjection: "文本",
			},
			wantErr: true,
		},
		{
			name: "投影为空",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: "   ",
			},
			wantErr: true,
		},
		{
			name: "投影超过四千字符",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: strings.Repeat("题", 4001),
			},
			wantErr: true,
		},
		{
			// 去除首尾空白只用于判断是否为空，上限按原始字符串计算：
			// 四千字符加一个空格是 4001 个字符，必须拒绝。
			name: "四千字符加尾随空格",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: strings.Repeat("题", 4000) + " ",
			},
			wantErr: true,
		},
		{
			name: "四千字符加前导空格",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: " " + strings.Repeat("题", 4000),
			},
			wantErr: true,
		},
		{
			// 多字节字符按 Unicode 字符计数，不按字节数。
			name: "多字节字符按字符计数仍在上限内",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: strings.Repeat("中", 2000) + strings.Repeat("a", 2000),
			},
		},
		{
			name: "投影含回车",
			projection: &RuntimeVisionContextCache{
				Status:            RuntimeVisionStatusSufficient,
				CompactProjection: "第一行\r\n第二行",
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateRuntimeVisionContext(test.projection)
			if test.wantErr && !errors.Is(err, ErrContextCacheMiss) {
				t.Fatalf("非法投影必须按缓存未命中处理，实际为：%v", err)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("合法投影不应报错：%v", err)
			}
		})
	}
}

func TestContextCacheEnvelope_RoundTripsVisionContext(t *testing.T) {
	key := ContextCacheKey{
		Scope:       ContextCacheScope{Kind: ContextCacheKindMainRecent, UserID: "user-a", ConversationID: "conversation-a"},
		DataVersion: 5,
		Boundary:    8,
		Limit:       2,
	}

	turn := RuntimeTurnContextCache{
		UserMessage:      RuntimeMessageContextCache{ID: "user-message", SequenceNumber: 1},
		AssistantMessage: RuntimeMessageContextCache{ID: "assistant-message", SequenceNumber: 2},
		VisionContext: &RuntimeVisionContextCache{
			Status:            RuntimeVisionStatusSufficient,
			CompactProjection: "视觉状态：sufficient\n题目：求角 A 的度数",
		},
	}

	encoded, err := EncodeContextCacheEnvelope(
		key,
		MainRecentContextCache{History: []RuntimeTurnContextCache{turn}},
		time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}

	var decoded MainRecentContextCache
	if err := DecodeContextCacheEnvelope(key, encoded, &decoded); err != nil {
		t.Fatal(err)
	}

	if len(decoded.History) != 1 {
		t.Fatalf("历史轮次数量不正确：%d", len(decoded.History))
	}

	got := decoded.History[0].VisionContext
	if got == nil ||
		got.Status != RuntimeVisionStatusSufficient ||
		got.CompactProjection != turn.VisionContext.CompactProjection {
		t.Fatalf("视觉投影往返后不一致：%+v", got)
	}
	if err := ValidateRuntimeTurnContextCache(decoded.History[0]); err != nil {
		t.Fatalf("往返后的轮次必须合法：%v", err)
	}

	// 纯文字轮次省略该字段，旧形状逐字节保持兼容。
	plain, err := EncodeContextCacheEnvelope(
		key,
		MainRecentContextCache{History: []RuntimeTurnContextCache{
			{UserMessage: turn.UserMessage, AssistantMessage: turn.AssistantMessage},
		}},
		time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(plain), "vision_context") {
		t.Fatal("纯文字轮次不得写出 vision_context 字段")
	}
}

// cacheTestMainRecentKey 返回严格校验用例共用的主线近期键。
func cacheTestMainRecentKey() ContextCacheKey {
	return ContextCacheKey{
		Scope:       ContextCacheScope{Kind: ContextCacheKindMainRecent, UserID: "user-a", ConversationID: "conversation-a"},
		DataVersion: 5,
		Boundary:    8,
		Limit:       2,
	}
}

// cacheTestVisionTurn 构造带视觉投影的单轮历史。
func cacheTestVisionTurn(status string, projection string) RuntimeTurnContextCache {
	return RuntimeTurnContextCache{
		UserMessage:      RuntimeMessageContextCache{ID: "user-message", SequenceNumber: 1},
		AssistantMessage: RuntimeMessageContextCache{ID: "assistant-message", SequenceNumber: 2},
		VisionContext:    &RuntimeVisionContextCache{Status: status, CompactProjection: projection},
	}
}

// cacheTestTurnJSON 拼出主线历史 data 的原始 JSON；visionJSON 为空表示纯文字轮次。
func cacheTestTurnJSON(visionJSON string) string {
	turn := `{"user_message":{"id":"u","sequence_number":1,"role":"user","content":"q","status":"completed","created_at":"2026-09-10T04:00:00Z"},` +
		`"assistant_message":{"id":"a","sequence_number":2,"role":"assistant","content":"r","status":"completed","created_at":"2026-09-10T04:00:00Z"}`
	if visionJSON != "" {
		turn += `,"vision_context":` + visionJSON
	}
	turn += `}`
	return `{"history":[` + turn + `]}`
}

// cacheTestRawEnvelope 绕过 Encode 的写入校验，直接拼出原始 v2 信封字节，
// 用来证明 Decode 路径自身也严格拒绝非法值。
func cacheTestRawEnvelope(t *testing.T, key ContextCacheKey, data string) []byte {
	t.Helper()
	raw, err := json.Marshal(ContextCacheEnvelope{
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
		CachedAt:       time.Now().UTC(),
		Data:           json.RawMessage(data),
	})
	if err != nil {
		t.Fatalf("构造原始信封失败：%v", err)
	}
	return raw
}

// TestContextCacheEnvelope_EncodeValidatesVisionContextBeforeWrite 证明 Encode
// 真实写入路径逐轮校验主线历史：值与指针两种形态都拦下非法视觉投影，
// 非法值返回非 nil 错误且不会写入缓存。
func TestContextCacheEnvelope_EncodeValidatesVisionContextBeforeWrite(t *testing.T) {
	key := cacheTestMainRecentKey()
	illegal := []struct {
		name string
		turn RuntimeTurnContextCache
	}{
		{name: "非法视觉状态", turn: cacheTestVisionTurn("failed", "视觉状态：failed")},
		{name: "空白投影", turn: cacheTestVisionTurn(RuntimeVisionStatusSufficient, "   ")},
		{name: "含回车投影", turn: cacheTestVisionTurn(RuntimeVisionStatusSufficient, "第一行\r\n第二行")},
		{name: "超过四千字符", turn: cacheTestVisionTurn(RuntimeVisionStatusSufficient, strings.Repeat("题", 4001))},
		{name: "四千字符加尾随空格", turn: cacheTestVisionTurn(RuntimeVisionStatusSufficient, strings.Repeat("题", 4000)+" ")},
	}
	for _, test := range illegal {
		t.Run(test.name, func(t *testing.T) {
			history := MainRecentContextCache{History: []RuntimeTurnContextCache{
				cacheTestVisionTurn(RuntimeVisionStatusSufficient, "视觉状态：sufficient"),
				test.turn,
			}}
			for _, value := range []any{history, &history} {
				if _, err := EncodeContextCacheEnvelope(key, value, time.Now()); !errors.Is(err, ErrContextCacheMiss) {
					t.Fatalf("非法视觉投影必须让 Encode 返回 %v，实际为：%v", ErrContextCacheMiss, err)
				}
			}
			fake := newContextCacheFake()
			if err := fake.Set(context.Background(), key, history, time.Minute); !errors.Is(err, ErrContextCacheMiss) {
				t.Fatalf("非法视觉投影不得写入缓存，实际为：%v", err)
			}
			if len(fake.items) != 0 {
				t.Fatalf("非法值不得在缓存里留下条目：%d", len(fake.items))
			}
			var decoded MainRecentContextCache
			if err := fake.Get(context.Background(), key, &decoded); !errors.Is(err, ErrContextCacheMiss) {
				t.Fatalf("非法值写入失败后读取必须未命中：%v", err)
			}
		})
	}

	for _, status := range []string{
		RuntimeVisionStatusSufficient,
		RuntimeVisionStatusNeedsClarification,
		RuntimeVisionStatusNeedsReupload,
	} {
		turn := cacheTestVisionTurn(status, "视觉状态："+status+"\n题目：求角 A 的度数")
		history := MainRecentContextCache{History: []RuntimeTurnContextCache{turn}}
		encoded, err := EncodeContextCacheEnvelope(key, history, time.Now())
		if err != nil {
			t.Fatalf("合法三状态必须可写入 %s：%v", status, err)
		}
		var decoded MainRecentContextCache
		if err := DecodeContextCacheEnvelope(key, encoded, &decoded); err != nil {
			t.Fatalf("合法三状态必须可回读 %s：%v", status, err)
		}
		got := decoded.History[0].VisionContext
		if got == nil || got.Status != status || got.CompactProjection != turn.VisionContext.CompactProjection {
			t.Fatalf("往返后视觉投影不一致：%+v", got)
		}
	}
}

// TestContextCacheEnvelope_StrictDecodeRejectsMalformedV2 逐项证明 Decode 真实
// 路径严格拒绝：未知字段（信封与 data 两级）、尾随第二个 JSON 值、语义非法的
// 视觉投影；任何一项失败都返回 ErrContextCacheMiss 且不写部分结果。
func TestContextCacheEnvelope_StrictDecodeRejectsMalformedV2(t *testing.T) {
	key := cacheTestMainRecentKey()
	validVision := `{"status":"sufficient","compact_projection":"视觉状态：sufficient"}`

	envelopeWithUnknownField := func() []byte {
		t.Helper()
		raw, err := json.Marshal(struct {
			ContextCacheEnvelope
			Unexpected string `json:"unexpected_field"`
		}{ContextCacheEnvelope: ContextCacheEnvelope{
			SchemaVersion:  contextCacheSchemaVersion,
			DataVersion:    key.DataVersion,
			UserID:         key.Scope.UserID,
			ResourceType:   contextCacheResourceType(key.Scope.Kind),
			ResourceID:     contextCacheResourceID(key.Scope),
			ConversationID: key.Scope.ConversationID,
			Boundary:       key.Boundary,
			Limit:          key.Limit,
			CachedAt:       time.Now().UTC(),
			Data:           json.RawMessage(cacheTestTurnJSON(validVision)),
		}, Unexpected: "x"})
		if err != nil {
			t.Fatalf("构造含未知字段的信封失败：%v", err)
		}
		return raw
	}

	// data 尾随第二个 JSON 值无法经 json.Marshal 构造（RawMessage 会先校验）：
	// 取合法信封，把 data 自身收尾后、信封收尾前的位置注入第二个值。
	validEnvelope := cacheTestRawEnvelope(t, key, cacheTestTurnJSON(validVision))
	trailingInData := append([]byte{}, validEnvelope[:len(validEnvelope)-1]...)
	trailingInData = append(trailingInData, []byte(` 7}`)...)

	cases := []struct {
		name string
		data []byte
	}{
		{name: "非法视觉状态", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"failed","compact_projection":"视觉状态：failed"}`))},
		{name: "空白投影", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"sufficient","compact_projection":"   "}`))},
		{name: "含回车投影", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"sufficient","compact_projection":"第一行\r\n第二行"}`))},
		{name: "超过四千字符", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"sufficient","compact_projection":"`+strings.Repeat("题", 4001)+`"}`))},
		{name: "四千字符加尾随空格", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"sufficient","compact_projection":"`+strings.Repeat("题", 4000)+` "}`))},
		{name: "vision_context 未知字段", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"sufficient","compact_projection":"文本","analysis_json":"{\"secret\":true}"}`))},
		{name: "vision_context 夹带对象键", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"sufficient","compact_projection":"文本","object_key":"uploads/a.png"}`))},
		{name: "vision_context 夹带读取地址", data: cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(`{"status":"sufficient","compact_projection":"文本","read_url":"https://example.invalid/a.png"}`))},
		{name: "信封未知字段", data: envelopeWithUnknownField()},
		{name: "信封尾随第二个 JSON 值", data: append(cacheTestRawEnvelope(t, key,
			cacheTestTurnJSON(validVision)), []byte(`{"second":true}`)...)},
		{name: "data 尾随第二个 JSON 值", data: trailingInData},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			marker := MainRecentContextCache{History: []RuntimeTurnContextCache{
				{UserMessage: RuntimeMessageContextCache{ID: "marker-user"}, AssistantMessage: RuntimeMessageContextCache{ID: "marker-assistant"}},
			}}
			decoded := marker
			if err := DecodeContextCacheEnvelope(key, test.data, &decoded); !errors.Is(err, ErrContextCacheMiss) {
				t.Fatalf("非法 v2 缓存必须返回 %v，实际为：%v", ErrContextCacheMiss, err)
			}
			if len(decoded.History) != 1 || decoded.History[0].UserMessage.ID != "marker-user" {
				t.Fatalf("非法缓存不得留下可被使用的部分结果：%+v", decoded)
			}
		})
	}
}

// TestContextCacheEnvelope_StrictDecodeAcceptsPlainAndValidTurns 是严格解码的
// 对照面：纯文字轮次与合法三状态都必须照常命中。
func TestContextCacheEnvelope_StrictDecodeAcceptsPlainAndValidTurns(t *testing.T) {
	key := cacheTestMainRecentKey()

	var plain MainRecentContextCache
	if err := DecodeContextCacheEnvelope(key, cacheTestRawEnvelope(t, key, cacheTestTurnJSON("")), &plain); err != nil {
		t.Fatalf("纯文字轮次必须可读：%v", err)
	}
	if len(plain.History) != 1 || plain.History[0].VisionContext != nil {
		t.Fatalf("纯文字轮次不得带出视觉投影：%+v", plain.History)
	}

	for _, status := range []string{
		RuntimeVisionStatusSufficient,
		RuntimeVisionStatusNeedsClarification,
		RuntimeVisionStatusNeedsReupload,
	} {
		raw := cacheTestRawEnvelope(t, key, cacheTestTurnJSON(
			`{"status":"`+status+`","compact_projection":"视觉状态：`+status+`"}`))
		var decoded MainRecentContextCache
		if err := DecodeContextCacheEnvelope(key, raw, &decoded); err != nil {
			t.Fatalf("合法状态 %s 必须可读：%v", status, err)
		}
		if got := decoded.History[0].VisionContext; got == nil || got.Status != status {
			t.Fatalf("合法状态解析错误：%+v", got)
		}
	}
}

// TestRedisContextCache_IllegalV2ValuesAreMisses 在真实 Redis 上验证：
// 非法主线历史经 Set 被拒绝且键不存在；绕过 Set 直接写入的非法 v2 原始值
// 被读取路径视为未命中，调用方保持原有值并回退 PostgreSQL。
func TestRedisContextCache_IllegalV2ValuesAreMisses(t *testing.T) {
	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过真实 Redis 集成测试")
	}
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatal("解析 TEST_REDIS_URL 失败，请检查是否为有效 Redis URL")
	}
	options.DialTimeout = 2 * time.Second
	options.ReadTimeout = 2 * time.Second
	options.WriteTimeout = 2 * time.Second
	client := redis.NewClient(options)
	t.Cleanup(func() {
		_ = client.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("连接 TEST_REDIS_URL 指向的 Redis 失败：%v", err)
	}
	contextCache := NewRedisContextCache(client)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	scope := ContextCacheScope{
		Kind:           ContextCacheKindMainRecent,
		UserID:         "strict-user-" + suffix,
		ConversationID: "strict-conversation-" + suffix,
	}
	key := ContextCacheKey{Scope: scope, DataVersion: 7, Boundary: 9, Limit: 3}
	t.Cleanup(func() {
		cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
		defer cleanupCancel()
		_ = contextCache.InvalidateScope(cleanupContext, scope)
	})
	redisKey, err := key.RedisKey()
	if err != nil {
		t.Fatal(err)
	}

	// 1) 非法值经真实 Set 被拒绝，Redis 中不得出现该键。
	invalid := MainRecentContextCache{History: []RuntimeTurnContextCache{
		cacheTestVisionTurn(RuntimeVisionStatusSufficient, strings.Repeat("题", 4001)),
	}}
	if err := contextCache.Set(ctx, key, invalid, time.Minute); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("非法主线历史必须让 Set 失败，实际为：%v", err)
	}
	if exists, err := client.Exists(ctx, redisKey).Result(); err != nil || exists != 0 {
		t.Fatalf("非法值不得写入 Redis：exists=%d err=%v", exists, err)
	}

	// 2) 绕过 Set 直接落非法 v2 原始值：读取必须未命中，且不覆盖调用方已有值。
	illegalRaws := [][]byte{
		cacheTestRawEnvelope(t, key, cacheTestTurnJSON(
			`{"status":"sufficient","compact_projection":"文本","object_key":"uploads/a.png"}`)),
		append(cacheTestRawEnvelope(t, key, cacheTestTurnJSON(
			`{"status":"sufficient","compact_projection":"视觉状态：sufficient"}`)),
			[]byte(`{"second":true}`)...),
	}
	for index, raw := range illegalRaws {
		if err := client.Set(ctx, redisKey, raw, time.Minute).Err(); err != nil {
			t.Fatalf("写入非法原始值失败：%v", err)
		}
		decoded := MainRecentContextCache{History: []RuntimeTurnContextCache{
			cacheTestVisionTurn(RuntimeVisionStatusSufficient, "调用方已有的旧值"),
		}}
		if err := contextCache.Get(ctx, key, &decoded); !errors.Is(err, ErrContextCacheMiss) {
			t.Fatalf("第 %d 个非法 v2 值必须视为未命中，实际为：%v", index+1, err)
		}
		if decoded.History[0].VisionContext == nil ||
			decoded.History[0].VisionContext.CompactProjection != "调用方已有的旧值" {
			t.Fatalf("第 %d 个非法值不得留下部分结果：%+v", index+1, decoded.History)
		}
	}

	// 3) 对照：合法值仍然真实命中。
	valid := MainRecentContextCache{History: []RuntimeTurnContextCache{
		cacheTestVisionTurn(RuntimeVisionStatusSufficient, "视觉状态：sufficient\n题目：对照"),
	}}
	if err := contextCache.Set(ctx, key, valid, time.Minute); err != nil {
		t.Fatalf("合法值必须可写入真实 Redis：%v", err)
	}
	var decoded MainRecentContextCache
	if err := contextCache.Get(ctx, key, &decoded); err != nil {
		t.Fatalf("合法值必须命中：%v", err)
	}
	if got := decoded.History[0].VisionContext; got == nil || got.CompactProjection != "视觉状态：sufficient\n题目：对照" {
		t.Fatalf("合法值命中内容错误：%+v", got)
	}
}

func TestContextCacheFake_GetSetInvalidateAndTTL(t *testing.T) {
	ctx := context.Background()
	cache := newContextCacheFake()
	scope := ContextCacheScope{
		Kind:           ContextCacheKindMainRecent,
		UserID:         "user-a",
		ConversationID: "conversation-a",
	}
	key := ContextCacheKey{
		Scope:       scope,
		DataVersion: 12,
		Boundary:    18,
		Limit:       5,
	}
	if err := cache.Set(ctx, key, cacheTestValue{Content: "近期内容"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	var got cacheTestValue
	if err := cache.Get(ctx, key, &got); err != nil || got.Content != "近期内容" {
		t.Fatalf("写入后的缓存应命中：value=%+v err=%v", got, err)
	}

	otherUserKey := key
	otherUserKey.Scope.UserID = "user-b"
	if err := cache.Get(ctx, otherUserKey, &got); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("不同用户不得命中同一历史缓存：%v", err)
	}
	if err := cache.InvalidateScope(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if err := cache.Get(ctx, key, &got); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("失效作用域后应返回缓存未命中：%v", err)
	}

	shortTTLKey := key
	shortTTLKey.DataVersion++
	if err := cache.Set(ctx, shortTTLKey, cacheTestValue{Content: "短期内容"}, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if err := cache.Get(ctx, shortTTLKey, &got); !errors.Is(err, ErrContextCacheMiss) {
		t.Fatalf("TTL 到期后应返回缓存未命中：%v", err)
	}
}

func TestContextCacheInvalidationScope_AllSideThreadsForConversation(t *testing.T) {
	cache := newContextCacheFake()
	for _, threadID := range []string{"side-a", "side-b"} {
		key := ContextCacheKey{
			Scope: ContextCacheScope{
				Kind:           ContextCacheKindSideRecent,
				UserID:         "user-a",
				ConversationID: "conversation-a",
				SideThreadID:   threadID,
			},
			DataVersion: 1,
			Boundary:    1,
			Limit:       3,
		}
		if err := cache.Set(context.Background(), key, cacheTestValue{Content: threadID}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := cache.InvalidateScope(context.Background(), ContextCacheScope{
		Kind:           ContextCacheKindSideRecent,
		UserID:         "user-a",
		ConversationID: "conversation-a",
	}); err != nil {
		t.Fatal(err)
	}
	for _, threadID := range []string{"side-a", "side-b"} {
		key := ContextCacheKey{
			Scope: ContextCacheScope{
				Kind:           ContextCacheKindSideRecent,
				UserID:         "user-a",
				ConversationID: "conversation-a",
				SideThreadID:   threadID,
			},
			DataVersion: 1,
			Boundary:    1,
			Limit:       3,
		}
		var got cacheTestValue
		if err := cache.Get(context.Background(), key, &got); !errors.Is(err, ErrContextCacheMiss) {
			t.Fatalf("会话级失效应清理旁路线程 %s，实际为：%v", threadID, err)
		}
	}
}

func TestInvalidateConversationBestEffort_IsolatesUserAndConversation(t *testing.T) {
	cache := newContextCacheFake()
	targetUser := "user-a"
	targetConversation := "conversation-a"
	targetKeys := []ContextCacheKey{
		{Scope: ContextCacheScope{Kind: ContextCacheKindPin, UserID: targetUser, ConversationID: targetConversation, PinID: "pin-a"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindPin, UserID: targetUser, ConversationID: targetConversation, PinID: "pin-b"}, DataVersion: 2},
		{Scope: ContextCacheScope{Kind: ContextCacheKindMainOverview, UserID: targetUser, ConversationID: targetConversation}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindMainRecent, UserID: targetUser, ConversationID: targetConversation}, DataVersion: 1, Boundary: 1, Limit: 3},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideOverview, UserID: targetUser, ConversationID: targetConversation, SideThreadID: "side-a"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideRecent, UserID: targetUser, ConversationID: targetConversation, SideThreadID: "side-a"}, DataVersion: 1, Boundary: 1, Limit: 3},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideOverview, UserID: targetUser, ConversationID: targetConversation, SideThreadID: "side-b"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideRecent, UserID: targetUser, ConversationID: targetConversation, SideThreadID: "side-b"}, DataVersion: 1, Boundary: 1, Limit: 3},
	}
	retainedKeys := []ContextCacheKey{
		{Scope: ContextCacheScope{Kind: ContextCacheKindProfile, UserID: targetUser}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindMainOverview, UserID: targetUser, ConversationID: "conversation-b"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideOverview, UserID: targetUser, ConversationID: "conversation-b", SideThreadID: "side-c"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideRecent, UserID: targetUser, ConversationID: "conversation-b", SideThreadID: "side-c"}, DataVersion: 1, Boundary: 1, Limit: 3},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideOverview, UserID: "user-b", ConversationID: targetConversation, SideThreadID: "side-d"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindSideRecent, UserID: "user-b", ConversationID: targetConversation, SideThreadID: "side-d"}, DataVersion: 1, Boundary: 1, Limit: 3},
	}

	for _, key := range append(targetKeys, retainedKeys...) {
		if err := cache.Set(context.Background(), key, cacheTestValue{Content: "cached"}, time.Minute); err != nil {
			t.Fatalf("写入测试缓存失败：%v", err)
		}
	}

	InvalidateConversationBestEffort(
		context.Background(),
		cache,
		targetUser,
		targetConversation,
	)

	for _, test := range []struct {
		name    string
		keys    []ContextCacheKey
		wantHit bool
	}{
		{name: "目标用户会话缓存应失效", keys: targetKeys},
		{name: "其他用户或会话缓存应保留", keys: retainedKeys, wantHit: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, key := range test.keys {
				var got cacheTestValue
				err := cache.Get(context.Background(), key, &got)
				if test.wantHit && (err != nil || got.Content != "cached") {
					t.Errorf("无关作用域缓存应保留：key=%+v value=%+v err=%v", key, got, err)
				}
				if !test.wantHit && !errors.Is(err, ErrContextCacheMiss) {
					t.Errorf("目标会话缓存应失效：key=%+v err=%v", key, err)
				}
			}
		})
	}
}

func TestInvalidateScopeBestEffort_DoesNotReturnCacheFailure(t *testing.T) {
	cache := &contextCacheFailureFake{err: errors.New("Redis unavailable")}
	InvalidateScopeBestEffort(
		context.Background(),
		cache,
		ContextCacheScope{Kind: ContextCacheKindProfile, UserID: "user-a"},
	)
	if cache.calls != 1 {
		t.Fatalf("应尽力执行一次失效，实际为：%d", cache.calls)
	}
}

func TestContextCacheFake_MatchesConversationWildcard(t *testing.T) {
	pattern, err := contextCacheScopePattern(ContextCacheScope{
		Kind:           ContextCacheKindSideRecent,
		UserID:         "user-a",
		ConversationID: "conversation-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	key := contextCacheKeyNamespace + ":side:recent:user-a:conversation-a:side-a:before:4:limit:3:v:1"
	matched, err := path.Match(pattern, key)
	if err != nil || !matched {
		t.Fatalf("会话通配作用域应匹配旁路线程键：pattern=%s matched=%t err=%v", pattern, matched, err)
	}
}

func TestContextCacheInvalidation_PinScopesByConversationAndPin(t *testing.T) {
	contextCache := newContextCacheFake()
	keys := []ContextCacheKey{
		{Scope: ContextCacheScope{Kind: ContextCacheKindPin, UserID: "user-a", ConversationID: "conversation-a", PinID: "pin-a"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindPin, UserID: "user-a", ConversationID: "conversation-a", PinID: "pin-b"}, DataVersion: 1},
		{Scope: ContextCacheScope{Kind: ContextCacheKindPin, UserID: "user-a", ConversationID: "conversation-b", PinID: "pin-c"}, DataVersion: 1},
	}
	for _, key := range keys {
		if err := contextCache.Set(context.Background(), key, cacheTestValue{Content: "cached"}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if err := contextCache.InvalidateScope(context.Background(), ContextCacheScope{
		Kind: ContextCacheKindPin, UserID: "user-a", ConversationID: "conversation-a",
	}); err != nil {
		t.Fatal(err)
	}
	for index, key := range keys {
		var got cacheTestValue
		err := contextCache.Get(context.Background(), key, &got)
		if index < 2 && !errors.Is(err, ErrContextCacheMiss) {
			t.Fatalf("会话级 Pin 失效应删除该会话所有 Pin：%+v err=%v", key.Scope, err)
		}
		if index == 2 && (err != nil || got.Content != "cached") {
			t.Fatalf("其他会话的 Pin 缓存应保留：value=%+v err=%v", got, err)
		}
	}
}

func TestContextCacheWithTTLs_UsesPerKindTTL(t *testing.T) {
	underlying := newContextCacheFake()
	wrapped := NewContextCacheWithTTLs(underlying, ContextCacheTTLs{
		Profile: 2 * time.Minute,
	})
	key := ContextCacheKey{
		Scope:       ContextCacheScope{Kind: ContextCacheKindProfile, UserID: "user-a"},
		DataVersion: 1,
	}
	if err := wrapped.Set(context.Background(), key, cacheTestValue{Content: "cached"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	redisKey, err := key.RedisKey()
	if err != nil {
		t.Fatal(err)
	}
	item := underlying.items[redisKey]
	remaining := time.Until(item.expiresAt)
	if remaining <= time.Minute || remaining > 2*time.Minute {
		t.Fatalf("包装缓存应使用配置的两分钟 TTL，剩余时间为 %s", remaining)
	}
}

type cacheTestValue struct {
	Content string `json:"content"`
}

type contextCacheFake struct {
	items map[string]contextCacheFakeItem
}

type contextCacheFakeItem struct {
	data      []byte
	expiresAt time.Time
}

func newContextCacheFake() *contextCacheFake {
	return &contextCacheFake{items: make(map[string]contextCacheFakeItem)}
}

func (f *contextCacheFake) Get(
	_ context.Context,
	key ContextCacheKey,
	destination any,
) error {
	redisKey, err := key.RedisKey()
	if err != nil {
		return err
	}
	item, exists := f.items[redisKey]
	if !exists || !item.expiresAt.After(time.Now()) {
		delete(f.items, redisKey)
		return ErrContextCacheMiss
	}
	return DecodeContextCacheEnvelope(key, item.data, destination)
}

func (f *contextCacheFake) Set(
	_ context.Context,
	key ContextCacheKey,
	value any,
	ttl time.Duration,
) error {
	if ttl <= 0 {
		return ErrContextCacheKeyInvalid
	}
	redisKey, err := key.RedisKey()
	if err != nil {
		return err
	}
	data, err := EncodeContextCacheEnvelope(key, value, time.Now())
	if err != nil {
		return err
	}
	f.items[redisKey] = contextCacheFakeItem{
		data:      data,
		expiresAt: time.Now().Add(ttl),
	}
	return nil
}

func (f *contextCacheFake) InvalidateScope(
	ctx context.Context,
	scope ContextCacheScope,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pattern, err := contextCacheScopePattern(scope)
	if err != nil {
		return err
	}
	for key := range f.items {
		matched, err := path.Match(pattern, key)
		if err != nil {
			return err
		}
		if matched {
			delete(f.items, key)
		}
	}
	return nil
}

type contextCacheFailureFake struct {
	err   error
	calls int
}

func (*contextCacheFailureFake) Get(context.Context, ContextCacheKey, any) error {
	return ErrContextCacheMiss
}

func (*contextCacheFailureFake) Set(context.Context, ContextCacheKey, any, time.Duration) error {
	return nil
}

func (f *contextCacheFailureFake) InvalidateScope(context.Context, ContextCacheScope) error {
	f.calls++
	return f.err
}
