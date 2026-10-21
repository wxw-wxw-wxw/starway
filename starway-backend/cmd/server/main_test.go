package main

import (
	"context" // 实现准入替身的方法签名。
	"errors"  // 识别业务构造器返回的选项错误。
	"os"      // 读取装配源码，核对只取得一次图片配置。
	"strings" // 统计源码里的配置校验调用次数。
	"testing" // 编写生产映射函数的单元测试。
	"time"    // 构造互不相同的时长，暴露错位映射。

	"github.com/wxw-wxw-wxw/starway/internal/config"          // 使用真实配置结构。
	"github.com/wxw-wxw-wxw/starway/internal/distributedlock" // 冻结监控复用的生产默认租期。
	"github.com/wxw-wxw-wxw/starway/internal/handler"         // 使用真实处理器设置结构。
	"github.com/wxw-wxw-wxw/starway/internal/ratelimit"       // 满足业务构造器的准入依赖。
	"github.com/wxw-wxw-wxw/starway/internal/repository"      // 断言图片仓储满足读图能力接口。
	"github.com/wxw-wxw-wxw/starway/internal/service"         // 使用真实业务选项结构。
	"github.com/wxw-wxw-wxw/starway/internal/storage"         // 断言健康跟踪存储满足签名接口。
)

// testAIImageMappingConfig 返回一份每一项都互不相同的图片配置。
//
// 逐项对应只有在这份输入下才可能被证明：如果两个字段取相同的值，映射写错
// （比如 Duration 取成了另一项）在断言里看起来仍然是对的。这里连不参与映射的
// 字段也取了不同的值，因此"业务选项拿了 BoundTTL 或 InternalReadTTL"这类错位
// 一定会让断言失败。
func testAIImageMappingConfig() config.AIImageConfig {
	return config.AIImageConfig{
		MaxImagesPerMessage: 3,

		MaxFileBytes: 5*1024*1024 + 1,

		MaxWidth: 2049,

		MaxHeight: 2047,

		MaxPixels: 4000001,

		UnboundTTL: 25 * time.Hour,

		BoundTTL: 26 * time.Hour,

		DeleteDelay: 27 * time.Hour,

		CleanupInterval: 28 * time.Minute,

		CleanupBatchSize: 9,

		CleanupLeaseTTL: 29 * time.Minute,

		CleanupRetryBase: 30 * time.Minute,

		CleanupRetryMax: 31 * time.Hour,

		PreviewTTL: 32 * time.Minute,

		InternalReadTTL: 33 * time.Minute,
	}
}

// TestAIImageServiceOptionsFromConfig_MapsSevenFields 逐项验证七项映射。
//
// 七项都必须来自同名的配置字段：任务 4 的构造器只接受这七项，任何一项映射错位
// 都会让运行时校验、生命周期或预览有效期与配置不符。时长另外断言"不等于不该取
// 的那一项"，防止借用了名字相近的字段。
func TestAIImageServiceOptionsFromConfig_MapsSevenFields(
	t *testing.T,
) {

	input := testAIImageMappingConfig()

	options := aiImageServiceOptionsFromConfig(input)

	if options.MaxFileBytes != input.MaxFileBytes {

		t.Fatalf(
			"MaxFileBytes 映射错误：预期 %d，实际 %d",
			input.MaxFileBytes,
			options.MaxFileBytes,
		)
	}

	if options.MaxWidth != input.MaxWidth {

		t.Fatalf(
			"MaxWidth 映射错误：预期 %d，实际 %d",
			input.MaxWidth,
			options.MaxWidth,
		)
	}

	if options.MaxHeight != input.MaxHeight {

		t.Fatalf(
			"MaxHeight 映射错误：预期 %d，实际 %d",
			input.MaxHeight,
			options.MaxHeight,
		)
	}

	if options.MaxPixels != input.MaxPixels {

		t.Fatalf(
			"MaxPixels 映射错误：预期 %d，实际 %d",
			input.MaxPixels,
			options.MaxPixels,
		)
	}

	if options.UnboundTTL != input.UnboundTTL ||
		options.UnboundTTL == input.BoundTTL {

		t.Fatalf(
			"UnboundTTL 映射错误：预期 %s，实际 %s",
			input.UnboundTTL,
			options.UnboundTTL,
		)
	}

	if options.DeleteDelay != input.DeleteDelay {

		t.Fatalf(
			"DeleteDelay 映射错误：预期 %s，实际 %s",
			input.DeleteDelay,
			options.DeleteDelay,
		)
	}

	if options.PreviewTTL != input.PreviewTTL ||
		options.PreviewTTL == input.InternalReadTTL {

		t.Fatalf(
			"PreviewTTL 映射错误：预期 %s，实际 %s",
			input.PreviewTTL,
			options.PreviewTTL,
		)
	}
}

// TestAIImageServiceOptionsFromConfig_DoesNotInventDefaults 验证映射是纯映射。
//
// 默认值只能来自已经校验过的配置：映射函数自己补默认值会让"配置为空"这件事
// 在装配阶段看不出来，测试因此冻结"零值进、零值出"。
func TestAIImageServiceOptionsFromConfig_DoesNotInventDefaults(
	t *testing.T,
) {

	options := aiImageServiceOptionsFromConfig(config.AIImageConfig{})

	if options != (service.AIImageServiceOptions{}) {

		t.Fatalf(
			"空配置不得映射出非零业务选项：%+v",
			options,
		)
	}
}

// TestAIImageHandlerSettingsFromConfig_UsesSameValidatedFileBytes 验证处理器设置。
//
// 处理器只需要最大文件字节数，而且必须与业务服务取同一份已校验配置里的值：
// 两处取不同来源会让请求体上限和业务校验上限对不上。
func TestAIImageHandlerSettingsFromConfig_UsesSameValidatedFileBytes(
	t *testing.T,
) {

	input := testAIImageMappingConfig()

	settings := aiImageHandlerSettingsFromConfig(input)

	if settings.MaxFileBytes != input.MaxFileBytes {

		t.Fatalf(
			"处理器设置的 MaxFileBytes 必须来自已校验配置：预期 %d，实际 %d",
			input.MaxFileBytes,
			settings.MaxFileBytes,
		)
	}

	if settings.MaxFileBytes !=
		aiImageServiceOptionsFromConfig(input).MaxFileBytes {

		t.Fatal(
			"处理器与业务服务必须取同一份配置里的最大文件字节数",
		)
	}
}

// TestAIImageHandlerSettingsFromConfig_DoesNotInventDefaults 验证纯映射。
func TestAIImageHandlerSettingsFromConfig_DoesNotInventDefaults(
	t *testing.T,
) {

	settings := aiImageHandlerSettingsFromConfig(config.AIImageConfig{})

	if settings.MaxFileBytes != 0 {

		t.Fatalf(
			"空配置不得映射出非零处理器设置：%d",
			settings.MaxFileBytes,
		)
	}
}

// TestAIImageMappingFromValidatedDefaults_IsUsable 验证默认配置能通过构造前置条件。
//
// 走真实校验入口而不是手写配置：默认值一旦被改坏（比如最大文件字节数变成 0），
// 这里先红，而不是等到启动进程才在构造器里失败。
func TestAIImageMappingFromValidatedDefaults_IsUsable(
	t *testing.T,
) {

	validated, err := (&config.Config{}).ValidatedAIImage()

	if err != nil {

		t.Fatalf(
			"默认图片配置必须通过校验：%v",
			err,
		)
	}

	options := aiImageServiceOptionsFromConfig(validated)

	if options.MaxFileBytes <= 0 ||
		options.MaxWidth <= 0 ||
		options.MaxHeight <= 0 ||
		options.MaxPixels <= 0 ||
		options.UnboundTTL <= 0 ||
		options.DeleteDelay <= 0 ||
		options.PreviewTTL <= 0 {

		t.Fatalf(
			"默认配置映射出的业务选项不满足构造前置条件：%+v",
			options,
		)
	}

	settings := aiImageHandlerSettingsFromConfig(validated)

	if settings.MaxFileBytes <= 0 {

		t.Fatalf(
			"默认配置映射出的处理器设置不满足构造前置条件：%d",
			settings.MaxFileBytes,
		)
	}
}

// TestAIImageHandlerSettings_AcceptedByProductionConstructor 验证设置可被生产构造器接受。
//
// 这条用例的价值在编译期：它固定"配置映射出的设置"就是处理器构造器接受的类型，
// 一旦构造签名或设置字段改名，这里先编译失败，而不是等到 main.go 才发现。
func TestAIImageHandlerSettings_AcceptedByProductionConstructor(
	t *testing.T,
) {

	settings := aiImageHandlerSettingsFromConfig(
		testAIImageMappingConfig(),
	)

	// 空依赖必然被拒绝：这里只取"设置类型能传进构造器"这一编译事实，
	// 具体拒绝原因由处理器自己的测试覆盖。
	imageHandler, err := handler.NewAIImageHandler(
		nil,
		settings,
		nil,
	)

	if err == nil {

		t.Fatal("空依赖必须被处理器构造器拒绝")
	}

	if imageHandler != nil {

		t.Fatal("构造失败时不得返回可用处理器")
	}
}

// ---------------------------------------------------------------------------
// 任务 7：会话图片选项的生产映射。
// ---------------------------------------------------------------------------

// conversationImageAdmissionStub 只满足准入接口，用来验证生产映射出的图片
// 选项能被真实业务构造器接受；用例不触发任何真实限流逻辑。
type conversationImageAdmissionStub struct{}

var _ ratelimit.Admission = conversationImageAdmissionStub{}

func (conversationImageAdmissionStub) AllowAI(
	ctx context.Context,
	userID string,
) error {
	return nil
}

func (conversationImageAdmissionStub) AllowLogin(
	ctx context.Context,
	clientAddress string,
	username string,
) error {
	return nil
}

func (conversationImageAdmissionStub) AllowRegister(
	ctx context.Context,
	clientAddress string,
) error {
	return nil
}

func (conversationImageAdmissionStub) AllowRefreshIP(
	ctx context.Context,
	clientAddress string,
) error {
	return nil
}

func (conversationImageAdmissionStub) AllowRefreshSession(
	ctx context.Context,
	clientAddress string,
	sessionID string,
) error {
	return nil
}

// TestConversationImageOptionsFromConfig_MapsTwoFields 逐项验证两项映射。
//
// 条数上限与绑定有效期都必须来自同名的配置字段：时长另外断言"不等于名字
// 相近的 UnboundTTL 与 InternalReadTTL"，避免借用相邻字段。
func TestConversationImageOptionsFromConfig_MapsTwoFields(
	t *testing.T,
) {

	input := testAIImageMappingConfig()

	options := conversationImageOptionsFromConfig(input)

	if options.MaxImagesPerMessage != input.MaxImagesPerMessage {

		t.Fatalf(
			"MaxImagesPerMessage 映射错误：预期 %d，实际 %d",
			input.MaxImagesPerMessage,
			options.MaxImagesPerMessage,
		)
	}

	if options.BoundTTL != input.BoundTTL ||
		options.BoundTTL == input.UnboundTTL ||
		options.BoundTTL == input.InternalReadTTL ||
		options.BoundTTL == input.DeleteDelay {

		t.Fatalf(
			"BoundTTL 映射错误：预期 %s，实际 %s",
			input.BoundTTL,
			options.BoundTTL,
		)
	}
}

// TestConversationImageOptionsFromConfig_DoesNotInventDefaults 验证映射是纯映射。
//
// 默认值只能来自已经校验过的配置：映射函数自己补默认值会让"配置为空"这件事
// 在装配阶段看不出来，测试因此冻结"零值进、零值出"。
func TestConversationImageOptionsFromConfig_DoesNotInventDefaults(
	t *testing.T,
) {

	options := conversationImageOptionsFromConfig(config.AIImageConfig{})

	if options != (service.ConversationImageOptions{}) {

		t.Fatalf(
			"空配置不得映射出非零图片选项：%+v",
			options,
		)
	}
}

// TestConversationImageOptionsFromConfig_AcceptedByProductionConstructor 验证
// 生产映射出的选项确实能被会话业务构造器接受。
//
// 这条用例的价值一半在编译期：它固定"配置映射出的选项"就是构造器接受的类型，
// 构造签名或选项字段一旦改名，这里先编译失败，而不是等到 main.go 才发现。
func TestConversationImageOptionsFromConfig_AcceptedByProductionConstructor(
	t *testing.T,
) {

	options := conversationImageOptionsFromConfig(
		testAIImageMappingConfig(),
	)

	conversationService, err := service.NewConversationService(
		nil,
		nil,
		nil,
		conversationImageAdmissionStub{},
		options,
	)

	if err != nil {

		t.Fatalf(
			"生产映射出的图片选项必须被业务构造器接受：%v",
			err,
		)
	}

	if conversationService == nil {

		t.Fatal("构造成功必须返回服务实例")
	}
}

// TestConversationImageOptionsFromConfig_RejectsInvalidConfiguration 验证
// 越界配置在装配阶段就被拒绝，而不是启动后才在提问路径上暴露。
func TestConversationImageOptionsFromConfig_RejectsInvalidConfiguration(
	t *testing.T,
) {

	tests := []struct {
		name string

		mutate func(*config.AIImageConfig)
	}{
		{
			name: "条数上限超过数据库硬上限",

			mutate: func(input *config.AIImageConfig) {
				input.MaxImagesPerMessage = 4
			},
		},
		{
			name: "条数上限为零",

			mutate: func(input *config.AIImageConfig) {
				input.MaxImagesPerMessage = 0
			},
		},
		{
			name: "绑定有效期为零",

			mutate: func(input *config.AIImageConfig) {
				input.BoundTTL = 0
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := testAIImageMappingConfig()
			test.mutate(&input)

			conversationService, err := service.NewConversationService(
				nil,
				nil,
				nil,
				conversationImageAdmissionStub{},
				conversationImageOptionsFromConfig(input),
			)

			if !errors.Is(
				err,
				service.ErrInvalidConversationImageOptions,
			) {

				t.Fatalf(
					"错误 = %v，期望 %v",
					err,
					service.ErrInvalidConversationImageOptions,
				)
			}

			if conversationService != nil {

				t.Fatal("非法配置不得返回服务实例")
			}
		})
	}
}

// TestConversationImageOptionsFromConfig_UsesValidatedDefaults 验证默认配置
// 映射出的选项可直接用于生产构造。
//
// 走真实校验入口而不是手写配置：默认值一旦被改坏（比如上限变成 0），这里先红，
// 而不是等到启动进程才在构造器里失败。
func TestConversationImageOptionsFromConfig_UsesValidatedDefaults(
	t *testing.T,
) {

	validated, err := (&config.Config{}).ValidatedAIImage()

	if err != nil {

		t.Fatalf(
			"默认图片配置必须通过校验：%v",
			err,
		)
	}

	options := conversationImageOptionsFromConfig(validated)

	if options.MaxImagesPerMessage < 1 ||
		options.MaxImagesPerMessage > service.MaxConversationMessageImages ||
		options.BoundTTL <= 0 {

		t.Fatalf(
			"默认配置映射出的图片选项不满足构造前置条件：%+v",
			options,
		)
	}

	conversationService, err := service.NewConversationService(
		nil,
		nil,
		nil,
		conversationImageAdmissionStub{},
		options,
	)

	if err != nil {

		t.Fatalf(
			"默认配置映射出的图片选项必须被业务构造器接受：%v",
			err,
		)
	}

	if conversationService == nil {

		t.Fatal("构造成功必须返回服务实例")
	}
}

// TestMain_AcquiresValidatedAIImageOnce 确认装配层只取得一次图片配置。
//
// 会话图片选项必须复用图片服务那一份 AIImageConfig：再次调用
// ValidatedAIImage() 会引入第二个配置来源，可能读出与图片服务不同的上限。
func TestMain_AcquiresValidatedAIImageOnce(t *testing.T) {

	source, err := os.ReadFile("main.go")

	if err != nil {

		t.Fatal(err)
	}

	callCount := strings.Count(
		string(source),
		".ValidatedAIImage()",
	)

	if callCount != 1 {

		t.Fatalf(
			"main.go 中 ValidatedAIImage() 调用次数 = %d，期望 1",
			callCount,
		)
	}
}

// 生产装配使用的具体类型必须在编译期就满足读图能力接口：类型写错不该等到运行期
// 才在带图请求上暴露。
var (
	_ service.AgentRunVisionRepository = (*repository.AIImageRepository)(nil)

	_ service.AgentRunInternalImageSigner = (*storage.HealthTrackedObjectStorage)(nil)
)

// TestAgentRunVisionOptionsFromConfig_MapsReadTTL 验证读取有效期只来自配置里的
// 同名字段，不会借用名字相近的另外两项有效期。
func TestAgentRunVisionOptionsFromConfig_MapsReadTTL(t *testing.T) {
	input := testAIImageMappingConfig()

	options := agentRunVisionOptionsFromConfig(input)

	if options.InternalReadTTL != 33*time.Minute {
		t.Fatalf(
			"InternalReadTTL = %v，期望 33m",
			options.InternalReadTTL,
		)
	}

	for name, other := range map[string]time.Duration{
		"预览有效期":  input.PreviewTTL,
		"绑定有效期":  input.BoundTTL,
		"未绑定有效期": input.UnboundTTL,
	} {
		if options.InternalReadTTL == other {
			t.Fatalf("InternalReadTTL 取成了%s", name)
		}
	}
}

// TestAgentRunVisionOptionsFromConfig_DoesNotInventDefaults 验证零值配置映射出
// 零值选项：装配层不替业务补默认值。
func TestAgentRunVisionOptionsFromConfig_DoesNotInventDefaults(t *testing.T) {
	options := agentRunVisionOptionsFromConfig(config.AIImageConfig{})

	if options.InternalReadTTL != 0 {
		t.Fatalf(
			"零值配置不得映射出非零读取有效期：%v",
			options.InternalReadTTL,
		)
	}
}

// TestAgentRunVisionOptionsFromConfig_UsesValidatedDefaults 走真实校验入口：
// 默认配置映射出的读取有效期必须为正，否则带图请求会全部失败关闭。
func TestAgentRunVisionOptionsFromConfig_UsesValidatedDefaults(t *testing.T) {
	validated, err := (&config.Config{}).ValidatedAIImage()
	if err != nil {
		t.Fatalf("默认图片配置必须通过校验：%v", err)
	}

	options := agentRunVisionOptionsFromConfig(validated)

	if options.InternalReadTTL <= 0 {
		t.Fatalf("默认读取有效期必须为正：%v", options.InternalReadTTL)
	}
}

// TestMain_WiresVisionDependenciesWithoutSecondStorageClient 核对生产装配的
// 读图接线：三个依赖都接上了，且对象存储客户端与包装器各只构造一次。
//
// 先把源码里的空白全部去掉再比对，避免被 gofmt 的对齐差异影响。
func TestMain_WiresVisionDependenciesWithoutSecondStorageClient(
	t *testing.T,
) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}

	compact := strings.Join(strings.Fields(string(source)), "")

	for _, expected := range []string{
		"VisionRepository:aiImageRepository",
		"InternalImageSigner:objectStorage",
		"VisionOptions:agentRunVisionOptionsFromConfig(aiImageConfig)",
		"service.NewAIImageService(aiImageRepository,objectStorage,",
	} {
		if !strings.Contains(compact, expected) {
			t.Fatalf("生产装配缺少 %q", expected)
		}
	}

	if count := strings.Count(
		compact,
		"storage.NewS3ObjectStorage(",
	); count != 1 {
		t.Fatalf("S3 客户端构造次数 = %d，期望 1", count)
	}

	if count := strings.Count(
		compact,
		"storage.NewHealthTrackedObjectStorage(",
	); count != 1 {
		t.Fatalf("对象存储包装器构造次数 = %d，期望 1", count)
	}
}

// ---------------------------------------------------------------------------
// 任务 15：图片清理监控的生产映射与装配冻结。
// ---------------------------------------------------------------------------

// TestAIImageCleanupServiceOptionsFromConfig_MapsSixFields 逐项验证六项映射。
//
// 六项里五项直映同名配置：批量上限、清理租约、删除延迟与两条重试退避各取
// 互不相同的值，任何一项映射错位（比如取到名字相近的清理间隔）都会让断言
// 失败。删除超时是唯一派生项：29 分钟的租约与 30 秒上界取较小者，必须得到
// 上界本身，且严格小于租约。
func TestAIImageCleanupServiceOptionsFromConfig_MapsSixFields(
	t *testing.T,
) {
	input := testAIImageMappingConfig()

	options := aiImageCleanupServiceOptionsFromConfig(input)

	if options.BatchSize != input.CleanupBatchSize {

		t.Fatalf(
			"BatchSize 映射错误：预期 %d，实际 %d",
			input.CleanupBatchSize,
			options.BatchSize,
		)
	}

	if options.LeaseTTL != input.CleanupLeaseTTL ||
		options.LeaseTTL == input.CleanupInterval {

		t.Fatalf(
			"LeaseTTL 映射错误：预期 %s，实际 %s",
			input.CleanupLeaseTTL,
			options.LeaseTTL,
		)
	}

	if options.DeleteDelay != input.DeleteDelay ||
		options.DeleteDelay == input.BoundTTL ||
		options.DeleteDelay == input.UnboundTTL {

		t.Fatalf(
			"DeleteDelay 映射错误：预期 %s，实际 %s",
			input.DeleteDelay,
			options.DeleteDelay,
		)
	}

	if options.RetryBase != input.CleanupRetryBase ||
		options.RetryBase == input.CleanupInterval {

		t.Fatalf(
			"RetryBase 映射错误：预期 %s，实际 %s",
			input.CleanupRetryBase,
			options.RetryBase,
		)
	}

	if options.RetryMax != input.CleanupRetryMax ||
		options.RetryMax == input.CleanupLeaseTTL {

		t.Fatalf(
			"RetryMax 映射错误：预期 %s，实际 %s",
			input.CleanupRetryMax,
			options.RetryMax,
		)
	}

	if options.DeleteTimeout != aiImageCleanupDeleteTimeoutCap {

		t.Fatalf(
			"DeleteTimeout 派生错误：预期上界 %s，实际 %s",
			aiImageCleanupDeleteTimeoutCap,
			options.DeleteTimeout,
		)
	}

	if options.DeleteTimeout >= options.LeaseTTL {

		t.Fatalf(
			"删除超时必须严格小于清理租约：%s >= %s",
			options.DeleteTimeout,
			options.LeaseTTL,
		)
	}
}

// TestAIImageCleanupServiceOptionsFromConfig_MinimumLegalLeaseHalvesDeleteTimeout
// 验证短租约下删除超时取租约一半：30 秒租约只允许 15 秒删除预算，保证单次
// 删除不会在租约过半后仍在进行。
func TestAIImageCleanupServiceOptionsFromConfig_MinimumLegalLeaseHalvesDeleteTimeout(
	t *testing.T,
) {
	tests := []struct {
		name string

		lease time.Duration

		want time.Duration
	}{
		{
			name: "30 秒租约取一半",

			lease: 30 * time.Second,

			want: 15 * time.Second,
		},
		{
			name: "40 秒租约取一半",

			lease: 40 * time.Second,

			want: 20 * time.Second,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := testAIImageMappingConfig()
			input.CleanupLeaseTTL = test.lease

			options := aiImageCleanupServiceOptionsFromConfig(input)

			if options.DeleteTimeout != test.want {

				t.Fatalf(
					"DeleteTimeout = %s，期望 %s",
					options.DeleteTimeout,
					test.want,
				)
			}

			if options.DeleteTimeout >= options.LeaseTTL {

				t.Fatalf(
					"删除超时必须严格小于租约：%s >= %s",
					options.DeleteTimeout,
					options.LeaseTTL,
				)
			}
		})
	}
}

// TestAIImageCleanupServiceOptionsFromConfig_DoesNotInventDefaults 验证五项直映
// 是纯映射：零值配置下批量上限、租约、删除延迟与两条退避都保持零，由业务层
// 的校验与默认值兜底，装配层不得悄悄补齐。
//
// 唯一例外是 DeleteTimeout：它是"删除不得越过租约"的安全上界（上界来自
// aiImageCleanupDeleteTimeoutCap），不是业务默认值，因此零租约时仍取上界。
func TestAIImageCleanupServiceOptionsFromConfig_DoesNotInventDefaults(
	t *testing.T,
) {
	options := aiImageCleanupServiceOptionsFromConfig(config.AIImageConfig{})

	if options != (service.AIImageCleanupServiceOptions{

		DeleteTimeout: aiImageCleanupDeleteTimeoutCap,
	}) {

		t.Fatalf(
			"零值配置不得映射出业务默认值：%+v",
			options,
		)
	}
}

// TestAIImageCleanupServiceOptionsFromConfig_UsesValidatedDefaults 走真实校验
// 入口：默认配置映射出的六项必须满足业务层的选项前置条件（批量在 1..1000、
// 全部时长为正、删除超时严格小于租约）。
func TestAIImageCleanupServiceOptionsFromConfig_UsesValidatedDefaults(
	t *testing.T,
) {
	validated, err := (&config.Config{}).ValidatedAIImage()

	if err != nil {

		t.Fatalf(
			"默认图片配置必须通过校验：%v",
			err,
		)
	}

	options := aiImageCleanupServiceOptionsFromConfig(validated)

	if options.BatchSize < 1 || options.BatchSize > 1000 {

		t.Fatalf(
			"默认批量上限越界：%d",
			options.BatchSize,
		)
	}

	if options.LeaseTTL <= 0 ||
		options.DeleteDelay <= 0 ||
		options.RetryBase <= 0 ||
		options.RetryMax <= 0 ||
		options.DeleteTimeout <= 0 {

		t.Fatalf(
			"默认配置映射出的时长必须为正：%+v",
			options,
		)
	}

	if options.DeleteTimeout >= options.LeaseTTL {

		t.Fatalf(
			"删除超时必须严格小于租约：%s >= %s",
			options.DeleteTimeout,
			options.LeaseTTL,
		)
	}
}

// TestAIImageOrphanCleanupOptionsFromConfig_FixedProductionParameters 验证孤儿
// 扫描的三项里只有批量上限来自配置，宽限期与单次 I/O 超时是固定生产参数。
//
// 宽限期一旦跟随配置（比如取删除延迟或未绑定有效期），配置调小后就会误删
// 正在写入的新图片；这里冻结 24 小时宽限期与 30 秒 I/O 超时，并确认它们
// 确实没有从配置里的相邻时长漂移而来。
func TestAIImageOrphanCleanupOptionsFromConfig_FixedProductionParameters(
	t *testing.T,
) {
	input := testAIImageMappingConfig()

	options := aiImageOrphanCleanupServiceOptionsFromConfig(input)

	if options.BatchSize != input.CleanupBatchSize {

		t.Fatalf(
			"BatchSize 映射错误：预期 %d，实际 %d",
			input.CleanupBatchSize,
			options.BatchSize,
		)
	}

	if aiImageOrphanGracePeriod != 24*time.Hour {

		t.Fatalf(
			"宽限期常量被改坏：%s",
			aiImageOrphanGracePeriod,
		)
	}

	if options.GracePeriod != aiImageOrphanGracePeriod {

		t.Fatalf(
			"GracePeriod = %s，期望固定 24 小时",
			options.GracePeriod,
		)
	}

	if options.GracePeriod == input.DeleteDelay ||
		options.GracePeriod == input.CleanupInterval ||
		options.GracePeriod == input.UnboundTTL {

		t.Fatalf(
			"宽限期不得跟随配置时长漂移：%s",
			options.GracePeriod,
		)
	}

	if aiImageOrphanIOTimeout != 30*time.Second {

		t.Fatalf(
			"I/O 超时常量被改坏：%s",
			aiImageOrphanIOTimeout,
		)
	}

	if options.IOTimeout != aiImageOrphanIOTimeout {

		t.Fatalf(
			"IOTimeout = %s，期望固定 30 秒",
			options.IOTimeout,
		)
	}
}

// TestAIImageOrphanCleanupOptionsFromConfig_UsesValidatedDefaults 走真实校验
// 入口：默认配置映射出的三项必须满足孤儿服务的构造前置条件，且固定生产参数
// 不因配置默认值变化而漂移。
func TestAIImageOrphanCleanupOptionsFromConfig_UsesValidatedDefaults(
	t *testing.T,
) {
	validated, err := (&config.Config{}).ValidatedAIImage()

	if err != nil {

		t.Fatalf(
			"默认图片配置必须通过校验：%v",
			err,
		)
	}

	options := aiImageOrphanCleanupServiceOptionsFromConfig(validated)

	if options.BatchSize < 1 || options.BatchSize > 1000 ||
		options.GracePeriod <= 0 || options.IOTimeout <= 0 {

		t.Fatalf(
			"默认配置映射出的孤儿选项不满足构造前置条件：%+v",
			options,
		)
	}

	if options.GracePeriod != aiImageOrphanGracePeriod ||
		options.IOTimeout != aiImageOrphanIOTimeout {

		t.Fatalf(
			"默认配置不得改变固定生产参数：%+v",
			options,
		)
	}
}

// TestAIImageCleanupMonitorConfigFromConfig_ProductionDefaults 验证监控配置：
// 周期与资源名来自调用方，租期、续租间隔与释放超时复用附件孤儿监控的同一组
// 生产默认值，单轮预算固定为 aiImageCleanupRoundTimeout，且整份配置必须通过
// 监控自身的校验。
func TestAIImageCleanupMonitorConfigFromConfig_ProductionDefaults(
	t *testing.T,
) {
	validated, err := (&config.Config{}).ValidatedAIImage()

	if err != nil {

		t.Fatalf(
			"默认图片配置必须通过校验：%v",
			err,
		)
	}

	resource := aiImageCleanupLockResource(
		"s3.internal.example",
		"starway-images",
		"us-east-1",
		true,
	)

	monitorConfig := aiImageCleanupMonitorConfigFromConfig(
		validated,
		resource,
	)

	if monitorConfig.cleanupInterval != validated.CleanupInterval {

		t.Fatalf(
			"清理周期必须来自已校验配置：预期 %s，实际 %s",
			validated.CleanupInterval,
			monitorConfig.cleanupInterval,
		)
	}

	if monitorConfig.resource != resource {

		t.Fatalf(
			"资源名必须原样传入：%q",
			monitorConfig.resource,
		)
	}

	if monitorConfig.leaseTTL != distributedlock.DefaultLeaseTTL {

		t.Fatalf(
			"租期必须复用生产默认：%s",
			monitorConfig.leaseTTL,
		)
	}

	if monitorConfig.renewInterval != distributedlock.DefaultRenewInterval {

		t.Fatalf(
			"续租间隔必须复用生产默认：%s",
			monitorConfig.renewInterval,
		)
	}

	if monitorConfig.releaseTimeout != orphanCleanupReleaseTimeout {

		t.Fatalf(
			"释放超时必须复用附件监控的同一参数：%s",
			monitorConfig.releaseTimeout,
		)
	}

	if aiImageCleanupRoundTimeout != 10*time.Minute {

		t.Fatalf(
			"单轮预算常量被改坏：%s",
			aiImageCleanupRoundTimeout,
		)
	}

	if monitorConfig.roundTimeout != aiImageCleanupRoundTimeout {

		t.Fatalf(
			"单轮预算 = %s，期望固定 %s",
			monitorConfig.roundTimeout,
			aiImageCleanupRoundTimeout,
		)
	}

	if err := validateAIImageCleanupMonitorConfig(monitorConfig); err != nil {

		t.Fatalf(
			"生产监控配置必须通过校验：%v",
			err,
		)
	}
}

// TestMain_WiresAIImageCleanupWithoutSecondClients 核对图片清理的生产接线。
//
// 图片清理监控与附件孤儿监控共用同一个 Redis 锁构造器与同一个对象存储包装器，
// 不受附件清理开关控制，退出等待先等监控（含释放租约）再关共享客户端。
// 先把源码里的空白全部去掉再比对，避免被 gofmt 的对齐差异影响。
func TestMain_WiresAIImageCleanupWithoutSecondClients(
	t *testing.T,
) {
	source, err := os.ReadFile("main.go")

	if err != nil {

		t.Fatal(err)
	}

	compact := strings.Join(strings.Fields(string(source)), "")

	for _, expected := range []string{
		"service.NewAIImageCleanupService(aiImageRepository,objectStorage,contextCache,",

		"service.NewAIImageOrphanCleanupService(aiImageRepository,objectStorage,",

		"aiImageCleanupWorkerDone=make(chanstruct{})",

		"<-aiImageCleanupWorkerDone",

		"aiimagecleanuppaused;sharedRedislockisunavailable",

		"objectStorageConfig.Endpoint,objectStorageConfig.Bucket,objectStorageConfig.Region,objectStorageConfig.UseSSL,",
	} {
		if !strings.Contains(compact, expected) {

			t.Fatalf("生产装配缺少 %q", expected)
		}
	}

	// 监控只启动一次：数据库清理与孤儿扫描都在这一轮里顺序执行。
	if count := strings.Count(
		compact,
		"monitorAIImageCleanup(",
	); count != 1 {

		t.Fatalf("图片清理监控启动次数 = %d，期望 1", count)
	}

	// 锁构造器恰好两次调用：附件孤儿监控一次、图片清理监控一次。
	if count := strings.Count(
		compact,
		":=newOrphanCleanupLocker(",
	); count != 2 {

		t.Fatalf("共享锁构造器调用次数 = %d，期望 2", count)
	}

	// 不得引入第二个 Redis 客户端：图片监控复用共享客户端。
	if count := strings.Count(
		compact,
		"cache.NewRedisClientFromURL(",
	); count != 1 {

		t.Fatalf("Redis 客户端构造次数 = %d，期望 1", count)
	}

	if count := strings.Count(
		compact,
		"redis.NewClient(",
	); count != 0 {

		t.Fatalf("main.go 不得直接构造 Redis 客户端，出现 %d 次", count)
	}

	// 对象存储客户端与包装器也各只构造一次，两个清理服务共用。
	if count := strings.Count(
		compact,
		"storage.NewS3ObjectStorage(",
	); count != 1 {

		t.Fatalf("S3 客户端构造次数 = %d，期望 1", count)
	}

	if count := strings.Count(
		compact,
		"storage.NewHealthTrackedObjectStorage(",
	); count != 1 {

		t.Fatalf("对象存储包装器构造次数 = %d，期望 1", count)
	}

	// 附件清理开关只控制附件监控：图片清理监控不得被它跳过。
	if count := strings.Count(
		compact,
		"objectStorageConfig.OrphanCleanupEnabled",
	); count != 1 {

		t.Fatalf("附件清理开关出现次数 = %d，期望 1", count)
	}
}

// 生产装配把运行仓储当作澄清完成能力注入，两者的接口必须在编译期就相容：
// 构造器换了具体类型，或接口签名漂移，都不该等到线上带图请求才暴露。
var _ service.AgentRunClarificationRepository = (*repository.AgentRunRepository)(nil)

// TestMain_WiresClarificationRepositoryForAtomicCompletion 冻结生产装配里的
// 澄清完成接线。
//
// 端到端用例自己装配这份依赖，保护不了 main.go：把这一行删掉，端到端仍然全绿，
// 而线上的 needs_clarification 分支会失败关闭——学生永远拿不到澄清编号。
// 这里直接读装配源码，把这一行钉住。
func TestMain_WiresClarificationRepositoryForAtomicCompletion(
	t *testing.T,
) {
	source, err := os.ReadFile("main.go")

	if err != nil {

		t.Fatal(err)
	}

	compact := strings.Join(strings.Fields(string(source)), "")

	const wiring = "ClarificationRepository:agentRunRepository"

	if !strings.Contains(compact, wiring) {

		t.Fatalf(
			"生产装配缺少 %q：澄清完成路径会失败关闭，"+
				"学生拿不到澄清编号",
			wiring,
		)
	}

	// 只检查键存在还不够：换成别的仓储也能通过，语义已经错了。等式右边必须
	// 是运行仓储，因此这里同时钉住它的构造来源。
	if count := strings.Count(compact, wiring); count != 1 {

		t.Fatalf("澄清接线出现次数 = %d，期望 1", count)
	}

	if !strings.Contains(
		compact,
		"agentRunRepository:=repository.NewAgentRunRepository(",
	) {

		t.Fatal(
			"澄清接线的等式右边不再是运行仓储构造器的产物，" +
				"该接线已不能保证复用运行仓储",
		)
	}
}
