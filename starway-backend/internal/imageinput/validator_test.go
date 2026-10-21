package imageinput

import (
	"bytes"           // 比较受控字节快照与摘要。
	"crypto/sha256"   // 独立复核校验器算出的摘要。
	"encoding/base64" // 内嵌固定 WebP 夹具。
	"encoding/binary" // 改写 PNG IHDR 与拼装 WebP 容器。
	"errors"          // 断言哨兵可判定性。
	"hash/crc32"      // 为合成 PNG 块计算合法校验和。
	"image"           // 合成标准库夹具图像。
	"image/color"     // 合成图像的像素颜色。
	"image/jpeg"      // 生成合法 JPEG 夹具。
	"image/png"       // 生成合法 PNG 夹具。
	"io"              // 构造故障与无限数据源。
	"strings"         // 断言错误文本不含敏感片段。
	"testing"         // 测试框架。

	"golang.org/x/image/webp" // 独立复核 WebP 夹具真的可解码。
)

const (
	// webpStaticBase64 是一张 4×4 合成静态 WebP（VP8L，50 字节），
	// 由离线脚本用真实编码器一次性生成后冻结；测试内还会独立复核它能被
	// webp.DecodeConfig 与 webp.Decode 正确读取。
	webpStaticBase64 = "UklGRioAAABXRUJQVlA4TB0AAAAvA8AAAA9wMLRjYB8Mef6DB2raNmDxlXRE9D/OAQA="

	// webpAnimatedBase64 是一张 4×4、两帧的合成动画 WebP
	// （块结构：VP8X + ANIM + ANMF + ANMF，160 字节），同为脚本冻结产出。
	webpAnimatedBase64 = "UklGRpgAAABXRUJQVlA4WAoAAAACAAAAAwAAAwAAQU5JTQYAAAAAAAAAAABBTk1GNgAAAAAAAAAAAAMAAAMAAHgAAAJWUDhMHQAAAC8DwAAAD3AwtGNgHwx5/oMHato2YPGVdET0P84BAEFOTUYuAAAAAAAAAAAAAwAAAwAAeAAAAFZQOEwWAAAALwPAAAAPcAWKK/hegWL+Aw8tiOh/AA=="

	// sensitiveMarker 只出现在注入的底层错误里，用来证明它不会进入错误文本。
	sensitiveMarker = "SECRET-OBJECT-KEY-AND-ENDPOINT"
)

// defaultLimits 与生产默认配置一致：10 MiB、4096×4096、1600 万像素。
func defaultLimits() Limits {
	return Limits{
		MaxFileBytes: 10 * 1024 * 1024,
		MaxWidth:     4096,
		MaxHeight:    4096,
		MaxPixels:    16000000,
	}
}

// syntheticImage 生成确定性的合成图案，不依赖任何真实图片。
func syntheticImage(width int, height int) *image.RGBA {
	picture := image.NewRGBA(image.Rect(0, 0, width, height))

	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			picture.Set(x, y, color.RGBA{
				R: uint8(20 + 3*x),
				G: uint8(40 + 5*y),
				B: uint8(200 - 7*(x+y)),
				A: 255,
			})
		}
	}

	return picture
}

func jpegFixture(t *testing.T, width int, height int) []byte {
	t.Helper()

	buffer := bytes.NewBuffer(nil)

	if err := jpeg.Encode(buffer, syntheticImage(width, height), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("生成 JPEG 夹具失败：%v", err)
	}

	return buffer.Bytes()
}

func pngFixture(t *testing.T, width int, height int) []byte {
	t.Helper()

	buffer := bytes.NewBuffer(nil)

	if err := png.Encode(buffer, syntheticImage(width, height)); err != nil {
		t.Fatalf("生成 PNG 夹具失败：%v", err)
	}

	return buffer.Bytes()
}

func webpStaticFixture(t *testing.T) []byte {
	t.Helper()

	decoded, err := base64.StdEncoding.DecodeString(webpStaticBase64)
	if err != nil {
		t.Fatalf("解码静态 WebP 夹具失败：%v", err)
	}

	return decoded
}

func webpAnimatedFixture(t *testing.T) []byte {
	t.Helper()

	decoded, err := base64.StdEncoding.DecodeString(webpAnimatedBase64)
	if err != nil {
		t.Fatalf("解码动画 WebP 夹具失败：%v", err)
	}

	return decoded
}

func validateFixture(
	t *testing.T,
	filename string,
	mimeType string,
	content []byte,
	limits Limits,
) (*ValidatedImage, error) {
	t.Helper()

	return Validate(
		Input{
			OriginalFilename: filename,
			DeclaredMIMEType: mimeType,
			DeclaredSize:     int64(len(content)),
			Reader:           bytes.NewReader(content),
		},
		limits,
	)
}

// expectImageFailure 断言失败同时满足统一哨兵与细分哨兵，且错误文本安全。
func expectImageFailure(t *testing.T, err error, detail error) {
	t.Helper()

	if err == nil {
		t.Fatalf("期望校验失败（%v），实际通过", detail)
	}

	if !errors.Is(err, ErrInvalidImage) {
		t.Fatalf("期望满足 errors.Is(err, ErrInvalidImage)，实际：%v", err)
	}

	if !errors.Is(err, detail) {
		t.Fatalf("期望满足 errors.Is(err, %v)，实际：%v", detail, err)
	}

	assertSafeErrorText(t, err)
}

// assertSafeErrorText 断言错误文本是固定文案：不含注入的敏感片段，也不含控制
// 字符或图片字节。
func assertSafeErrorText(t *testing.T, err error) {
	t.Helper()

	text := err.Error()

	if strings.Contains(text, sensitiveMarker) {
		t.Fatalf("错误文本泄露了底层敏感的标记：%v", err)
	}

	if strings.ContainsAny(text, "\x00\x01\x02\r\n") {
		t.Fatalf("错误文本包含控制字符：%q", text)
	}
}

func TestValidateAcceptsJPEGWithBothExtensions(t *testing.T) {
	content := jpegFixture(t, 8, 8)

	for _, filename := range []string{"photo.jpg", "photo.jpeg", "PHOTO.JPEG"} {
		validated, err := validateFixture(
			t,
			filename,
			"image/jpeg",
			content,
			defaultLimits(),
		)
		if err != nil {
			t.Fatalf("%s 期望通过，实际：%v", filename, err)
		}

		if validated.MIMEType != "image/jpeg" {
			t.Fatalf("%s 规范 MIME 期望 image/jpeg，实际 %s", filename, validated.MIMEType)
		}

		if validated.Width != 8 || validated.Height != 8 {
			t.Fatalf("%s 尺寸期望 8×8，实际 %d×%d", filename, validated.Width, validated.Height)
		}

		if validated.SizeBytes != int64(len(content)) {
			t.Fatalf("%s 字节数期望 %d，实际 %d", filename, len(content), validated.SizeBytes)
		}

		if !bytes.Equal(validated.Content, content) {
			t.Fatalf("%s 受控字节快照与原始内容不一致", filename)
		}
	}
}

func TestValidateAcceptsPNG(t *testing.T) {
	content := pngFixture(t, 6, 5)

	validated, err := validateFixture(t, "picture.png", "image/png", content, defaultLimits())
	if err != nil {
		t.Fatalf("合法 PNG 期望通过，实际：%v", err)
	}

	if validated.Width != 6 || validated.Height != 5 {
		t.Fatalf("尺寸期望 6×5，实际 %d×%d", validated.Width, validated.Height)
	}
}

// TestValidateAcceptsStaticWebP 同时证明两件事：内嵌夹具是真能被 WebP 解码器
// 完整解码的合法静态图片，且校验器接受它。
func TestValidateAcceptsStaticWebP(t *testing.T) {
	content := webpStaticFixture(t)

	config, err := webp.DecodeConfig(bytes.NewReader(content))
	if err != nil {
		t.Fatalf("夹具必须能通过 webp.DecodeConfig，实际：%v", err)
	}

	if config.Width != 4 || config.Height != 4 {
		t.Fatalf("夹具配置尺寸期望 4×4，实际 %d×%d", config.Width, config.Height)
	}

	decoded, err := webp.Decode(bytes.NewReader(content))
	if err != nil {
		t.Fatalf("夹具必须能通过完整 webp.Decode，实际：%v", err)
	}

	if decoded.Bounds().Dx() != 4 || decoded.Bounds().Dy() != 4 {
		t.Fatalf("夹具解码尺寸期望 4×4，实际 %d×%d", decoded.Bounds().Dx(), decoded.Bounds().Dy())
	}

	validated, err := validateFixture(t, "art.webp", "image/webp", content, defaultLimits())
	if err != nil {
		t.Fatalf("合法静态 WebP 期望通过，实际：%v", err)
	}

	if validated.MIMEType != "image/webp" {
		t.Fatalf("规范 MIME 期望 image/webp，实际 %s", validated.MIMEType)
	}

	if validated.Width != 4 || validated.Height != 4 {
		t.Fatalf("尺寸期望 4×4，实际 %d×%d", validated.Width, validated.Height)
	}
}

// webpWithDeclaredRIFFSize 把 RIFF 长度字段改写成与当前字节长度自洽的值，用来
// 构造“容器自洽、只是内容被追加或截去”的变异夹具。
func webpWithDeclaredRIFFSize(t *testing.T, source []byte) []byte {
	t.Helper()

	if len(source) < riffHeaderBytes {
		t.Fatal("WebP 夹具长度不足以容纳 RIFF 头部")
	}

	result := append([]byte{}, source...)
	binary.LittleEndian.PutUint32(result[4:8], uint32(len(result)-8))

	return result
}

// TestValidateRejectsWebPWithTrailingBytes 证明把 RIFF 长度改成自洽值后追加
// 1～7 字节仍被拒绝：块推进不会越过文件长度，循环结束时 offset 必须正好等于
// 文件长度。
func TestValidateRejectsWebPWithTrailingBytes(t *testing.T) {
	base := webpStaticFixture(t)

	// 对照组：只改写 RIFF 长度、不追加任何字节必须仍然通过，证明拒绝来自尾随
	// 字节本身，而不是改写动作。
	control := webpWithDeclaredRIFFSize(t, base)

	if _, err := validateFixture(t, "art.webp", "image/webp", control, defaultLimits()); err != nil {
		t.Fatalf("对照组（长度自洽且无尾随字节）期望通过，实际：%v", err)
	}

	for extra := 1; extra <= 7; extra++ {
		grown := append(append([]byte{}, base...), bytes.Repeat([]byte{0x41}, extra)...)
		content := webpWithDeclaredRIFFSize(t, grown)

		if int(binary.LittleEndian.Uint32(content[4:8])) != len(content)-8 {
			t.Fatal("RIFF 长度必须与追加后的字节长度一致")
		}

		_, err := validateFixture(t, "art.webp", "image/webp", content, defaultLimits())
		expectImageFailure(t, err, ErrImageDecodeFailed)
	}
}

// TestValidateRejectsWebPWithMissingPadByte 证明奇数长度块的填充字节必须真实
// 存在：去掉末尾填充字节并把 RIFF 长度改成自洽值后，块推进会越过文件长度。
func TestValidateRejectsWebPWithMissingPadByte(t *testing.T) {
	base := webpStaticFixture(t)

	// 夹具只有一个块；长度字段位于块头第 4～8 字节（文件偏移 16～20）。
	chunkSize := int64(binary.LittleEndian.Uint32(base[16:20]))
	if chunkSize%2 != 1 {
		t.Fatalf("夹具块长度期望为奇数，实际 %d", chunkSize)
	}

	if int64(len(base)) != 12+8+chunkSize+1 {
		t.Fatalf("夹具结构期望正好带 1 个填充字节，实际长度 %d", len(base))
	}

	trimmed := append([]byte{}, base[:len(base)-1]...)
	content := webpWithDeclaredRIFFSize(t, trimmed)

	_, err := validateFixture(t, "art.webp", "image/webp", content, defaultLimits())
	expectImageFailure(t, err, ErrImageDecodeFailed)
}

func TestValidateAcceptsUppercaseExtensionAndParameterizedMIME(t *testing.T) {
	content := pngFixture(t, 3, 3)

	validated, err := validateFixture(
		t,
		"IMAGE.PNG",
		"image/png; charset=binary",
		content,
		defaultLimits(),
	)
	if err != nil {
		t.Fatalf("大小写与参数化声明期望通过，实际：%v", err)
	}

	if validated.OriginalFilename != "IMAGE.PNG" {
		t.Fatalf("显示文件名期望 IMAGE.PNG，实际 %s", validated.OriginalFilename)
	}
}

func TestValidateEnforcesMaxFileBytesBoundary(t *testing.T) {
	content := pngFixture(t, 4, 4)

	exact := defaultLimits()
	exact.MaxFileBytes = int64(len(content))

	if _, err := validateFixture(t, "a.png", "image/png", content, exact); err != nil {
		t.Fatalf("恰好等于上限期望通过，实际：%v", err)
	}

	tighter := defaultLimits()
	tighter.MaxFileBytes = int64(len(content)) - 1

	_, err := validateFixture(t, "a.png", "image/png", content, tighter)
	expectImageFailure(t, err, ErrImageTooLarge)
}

func TestValidateEnforcesDimensionAndPixelBoundaries(t *testing.T) {
	content := pngFixture(t, 4, 4)

	widthExact := defaultLimits()
	widthExact.MaxWidth = 4

	if _, err := validateFixture(t, "a.png", "image/png", content, widthExact); err != nil {
		t.Fatalf("宽度恰好等于上限期望通过，实际：%v", err)
	}

	widthTighter := defaultLimits()
	widthTighter.MaxWidth = 3

	_, err := validateFixture(t, "a.png", "image/png", content, widthTighter)
	expectImageFailure(t, err, ErrImageDimensionsExceeded)

	heightTighter := defaultLimits()
	heightTighter.MaxHeight = 3

	_, err = validateFixture(t, "a.png", "image/png", content, heightTighter)
	expectImageFailure(t, err, ErrImageDimensionsExceeded)

	pixelsExact := defaultLimits()
	pixelsExact.MaxPixels = 16

	if _, err := validateFixture(t, "a.png", "image/png", content, pixelsExact); err != nil {
		t.Fatalf("总像素恰好等于上限期望通过，实际：%v", err)
	}

	pixelsTighter := defaultLimits()
	pixelsTighter.MaxPixels = 15

	_, err = validateFixture(t, "a.png", "image/png", content, pixelsTighter)
	expectImageFailure(t, err, ErrImageDimensionsExceeded)
}

func TestValidateRejectsInvalidDeclaredSizes(t *testing.T) {
	content := pngFixture(t, 4, 4)

	limits := defaultLimits()

	cases := []struct {
		name         string
		declaredSize int64
		payload      []byte
	}{
		{name: "声明长度为 0", declaredSize: 0, payload: content},
		{name: "声明长度为负数", declaredSize: -1, payload: content},
		{name: "声明长度大于实际", declaredSize: int64(len(content)) + 1, payload: content},
		{name: "声明长度小于实际", declaredSize: int64(len(content)) - 1, payload: content},
		{name: "空文件", declaredSize: 0, payload: nil},
	}

	for _, testCase := range cases {
		_, err := Validate(
			Input{
				OriginalFilename: "a.png",
				DeclaredMIMEType: "image/png",
				DeclaredSize:     testCase.declaredSize,
				Reader:           bytes.NewReader(testCase.payload),
			},
			limits,
		)

		expectImageFailure(t, err, ErrImageSizeMismatch)
	}
}

// endlessReader 永远返回 0xFF，用于证明读取在 MaxFileBytes+1 处停止。
type endlessReader struct {
	served int64
}

func (r *endlessReader) Read(target []byte) (int, error) {
	for index := range target {
		target[index] = 0xff
	}

	r.served += int64(len(target))

	return len(target), nil
}

func TestValidateStopsReadingBeyondMaxFileBytes(t *testing.T) {
	const maxBytes int64 = 1024

	source := &endlessReader{}

	_, err := Validate(
		Input{
			OriginalFilename: "huge.png",
			DeclaredMIMEType: "image/png",
			DeclaredSize:     maxBytes,
			Reader:           source,
		},
		Limits{
			MaxFileBytes: maxBytes,
			MaxWidth:     4096,
			MaxHeight:    4096,
			MaxPixels:    16000000,
		},
	)

	expectImageFailure(t, err, ErrImageTooLarge)

	if source.served != maxBytes+1 {
		t.Fatalf("读取必须停在 MaxFileBytes+1=%d，实际读取 %d 字节", maxBytes+1, source.served)
	}
}

// failingReader 先吐出一段数据，再返回带敏感片段的错误。
type failingReader struct {
	data []byte
}

func (r *failingReader) Read(target []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, errors.New("open " + sensitiveMarker + ": permission denied")
	}

	served := copy(target, r.data)
	r.data = r.data[served:]

	return served, nil
}

func TestValidateMapsReaderFailureWithoutLeakingCause(t *testing.T) {
	content := pngFixture(t, 4, 4)
	source := &failingReader{data: content[:len(content)/2]}

	_, err := Validate(
		Input{
			OriginalFilename: "a.png",
			DeclaredMIMEType: "image/png",
			DeclaredSize:     int64(len(content)),
			Reader:           source,
		},
		defaultLimits(),
	)

	if err == nil {
		t.Fatal("期望读取失败")
	}

	if !errors.Is(err, ErrImageReadFailed) {
		t.Fatalf("期望满足 errors.Is(err, ErrImageReadFailed)，实际：%v", err)
	}

	if errors.Is(err, ErrInvalidImage) {
		t.Fatalf("读取器自身故障不应判定为用户输入无效：%v", err)
	}

	assertSafeErrorText(t, err)
}

func TestValidateRejectsTypeInconsistencies(t *testing.T) {
	jpegContent := jpegFixture(t, 4, 4)
	pngContent := pngFixture(t, 4, 4)
	webpContent := webpStaticFixture(t)

	cases := []struct {
		name         string
		filename     string
		declaredMIME string
		content      []byte
		detail       error
	}{
		{
			name:         "扩展名与声明 MIME 不一致",
			filename:     "a.png",
			declaredMIME: "image/jpeg",
			content:      pngContent,
			detail:       ErrImageTypeMismatch,
		},
		{
			name:         "扩展名与魔数不一致",
			filename:     "a.jpg",
			declaredMIME: "image/jpeg",
			content:      pngContent,
			detail:       ErrImageTypeMismatch,
		},
		{
			name:         "声明 MIME 与魔数不一致",
			filename:     "a.png",
			declaredMIME: "image/png",
			content:      jpegContent,
			detail:       ErrImageTypeMismatch,
		},
		{
			name:         "WebP 内容伪装成 PNG",
			filename:     "a.png",
			declaredMIME: "image/png",
			content:      webpContent,
			detail:       ErrImageTypeMismatch,
		},
		{
			name:         "不支持的扩展名",
			filename:     "a.gif",
			declaredMIME: "image/gif",
			content:      jpegContent,
			detail:       ErrUnsupportedImageType,
		},
		{
			name:         "无可解析的声明 MIME",
			filename:     "a.png",
			declaredMIME: "not-a-media-type",
			content:      pngContent,
			detail:       ErrImageTypeMismatch,
		},
	}

	for _, testCase := range cases {
		_, err := validateFixture(
			t,
			testCase.filename,
			testCase.declaredMIME,
			testCase.content,
			defaultLimits(),
		)

		expectImageFailure(t, err, testCase.detail)
	}
}

func TestValidateRejectsTruncatedImages(t *testing.T) {
	cases := []struct {
		name    string
		content []byte
	}{
		{name: "截断 JPEG", content: jpegFixture(t, 8, 8)[:40]},
		{name: "截断 PNG", content: pngFixture(t, 8, 8)[:30]},
		{name: "截断 WebP", content: webpStaticFixture(t)[:24]},
	}

	for _, testCase := range cases {
		filename := "a.png"
		declaredMIME := "image/png"

		if bytes.HasPrefix(testCase.content, []byte{0xff, 0xd8}) {
			filename = "a.jpg"
			declaredMIME = "image/jpeg"
		}

		if bytes.HasPrefix(testCase.content, []byte("RIFF")) {
			filename = "a.webp"
			declaredMIME = "image/webp"
		}

		_, err := validateFixture(
			t,
			filename,
			declaredMIME,
			testCase.content,
			defaultLimits(),
		)

		if err == nil {
			t.Fatalf("%s 期望失败", testCase.name)
		}

		if !errors.Is(err, ErrInvalidImage) {
			t.Fatalf("%s 期望满足 ErrInvalidImage，实际：%v", testCase.name, err)
		}

		assertSafeErrorText(t, err)
	}
}

// buildPNGChunk 构造一个独立的合法 PNG 块：长度字段与 CRC 都按块内容真实计算。
func buildPNGChunk(t *testing.T, chunkType string, payload []byte) []byte {
	t.Helper()

	if len(chunkType) != 4 {
		t.Fatal("块类型必须是 4 字节")
	}

	chunk := make([]byte, 0, 12+len(payload))

	header := make([]byte, 8)
	binary.BigEndian.PutUint32(header[0:4], uint32(len(payload)))
	copy(header[4:8], chunkType)

	chunk = append(chunk, header...)
	chunk = append(chunk, payload...)

	checksum := make([]byte, 4)
	binary.BigEndian.PutUint32(checksum, crc32.ChecksumIEEE(chunk[4:]))
	chunk = append(chunk, checksum...)

	return chunk
}

// insertPNGChunk 在 IHDR 之后插入一个带合法长度与校验和的块。
func insertPNGChunk(t *testing.T, source []byte, chunkType string, payload []byte) []byte {
	t.Helper()

	if len(source) < 33 || string(source[12:16]) != "IHDR" {
		t.Fatal("PNG 夹具结构不符合预期")
	}

	ihdrEnd := 8 + 4 + 4 + int(binary.BigEndian.Uint32(source[8:12])) + 4

	chunk := buildPNGChunk(t, chunkType, payload)

	result := append([]byte{}, source[:ihdrEnd]...)
	result = append(result, chunk...)
	result = append(result, source[ihdrEnd:]...)

	return result
}

func TestValidateRejectsAPNGActivityChunk(t *testing.T) {
	content := insertPNGChunk(t, pngFixture(t, 4, 4), "acTL", []byte{
		0x00, 0x00, 0x00, 0x02,
		0x00, 0x00, 0x00, 0x00,
	})

	_, err := validateFixture(t, "animated.png", "image/png", content, defaultLimits())
	expectImageFailure(t, err, ErrAnimatedImageUnsupported)
}

// pngWithTrailingBytes 在合法 PNG 之后追加给定尾随字节。
func pngWithTrailingBytes(t *testing.T, trailing []byte) []byte {
	t.Helper()

	result := append([]byte{}, pngFixture(t, 4, 4)...)

	return append(result, trailing...)
}

// TestValidateRejectsPNGWithTrailingBytes 证明 IEND 之后不允许任何尾随字节：
// 追加 1～7 字节都必须失败，而不是被当成可接受的图片放行。
func TestValidateRejectsPNGWithTrailingBytes(t *testing.T) {
	for extra := 1; extra <= 7; extra++ {
		content := pngWithTrailingBytes(t, bytes.Repeat([]byte{0x41}, extra))

		// 标准库解码到 IEND 就停止，尾随字节不影响它；这正是本用例存在的意义。
		if _, err := png.Decode(bytes.NewReader(content)); err != nil {
			t.Fatalf("追加 %d 字节后期望标准库仍可解码，实际：%v", extra, err)
		}

		_, err := validateFixture(t, "art.png", "image/png", content, defaultLimits())
		expectImageFailure(t, err, ErrImageDecodeFailed)
	}
}

// TestValidateRejectsPNGWithChunkAfterIEND 证明 IEND 之后即便跟的是长度与 CRC
// 都合法的完整块，也不被接受：IEND 必须是最后一个块。
func TestValidateRejectsPNGWithChunkAfterIEND(t *testing.T) {
	content := pngWithTrailingBytes(t, buildPNGChunk(t, "tEXt", []byte("note\x00value")))

	_, err := validateFixture(t, "art.png", "image/png", content, defaultLimits())
	expectImageFailure(t, err, ErrImageDecodeFailed)
}

// TestValidateRejectsPNGWithNonEmptyIEND 证明 IEND 的数据长度必须为 0：把 IEND
// 换成长度为 1 的同名块即被拒绝。
func TestValidateRejectsPNGWithNonEmptyIEND(t *testing.T) {
	base := pngFixture(t, 4, 4)

	if string(base[len(base)-8:len(base)-4]) != "IEND" {
		t.Fatal("PNG 夹具必须以 IEND 结尾")
	}

	// 去掉原有 IEND 块（长度 4 + 类型 4 + CRC 4），换成带 1 字节数据的变体。
	content := append([]byte{}, base[:len(base)-12]...)
	content = append(content, buildPNGChunk(t, "IEND", []byte{0x00})...)

	_, err := validateFixture(t, "art.png", "image/png", content, defaultLimits())
	expectImageFailure(t, err, ErrImageDecodeFailed)
}

func TestValidateRejectsAnimatedWebP(t *testing.T) {
	content := webpAnimatedFixture(t)

	// 先确认夹具本身是真正的动画容器：VP8X 动画位或 ANIM/ANMF 至少命中其一。
	hasAnimationChunk := bytes.Contains(content, []byte("ANIM")) ||
		bytes.Contains(content, []byte("ANMF"))

	if !hasAnimationChunk {
		t.Fatal("动画夹具必须包含 ANIM 或 ANMF 块")
	}

	_, err := validateFixture(t, "animated.webp", "image/webp", content, defaultLimits())
	expectImageFailure(t, err, ErrAnimatedImageUnsupported)
}

// buildWebPWithVP8XAnimationFlag 用静态夹具的 VP8L 块拼出一个只置动画位的容器。
func buildWebPWithVP8XAnimationFlag(t *testing.T, source []byte) []byte {
	t.Helper()

	if len(source) < 20 || string(source[12:16]) != "VP8L" {
		t.Fatal("静态 WebP 夹具结构不符合预期")
	}

	payload := make([]byte, 10)
	payload[0] = webpAnimationFlag

	chunk := append([]byte("VP8X"), 0x0a, 0x00, 0x00, 0x00)
	chunk = append(chunk, payload...)
	chunk = append(chunk, source[12:]...)

	result := append([]byte("RIFF"), make([]byte, 4)...)
	result = append(result, []byte("WEBP")...)
	result = append(result, chunk...)

	binary.LittleEndian.PutUint32(result[4:8], uint32(len(result)-8))

	return result
}

func TestValidateRejectsWebPAnimationFlagOnly(t *testing.T) {
	content := buildWebPWithVP8XAnimationFlag(t, webpStaticFixture(t))

	_, err := validateFixture(t, "flag.webp", "image/webp", content, defaultLimits())
	expectImageFailure(t, err, ErrAnimatedImageUnsupported)
}

// buildExtendedWebP 把静态 VP8L 块包进声明指定画布尺寸的 VP8X 容器。
func buildExtendedWebP(t *testing.T, source []byte, width uint32, height uint32) []byte {
	t.Helper()

	if len(source) < 20 || string(source[12:16]) != "VP8L" {
		t.Fatal("静态 WebP 夹具结构不符合预期")
	}

	payload := make([]byte, 10)
	writeCanvasDimension(payload[4:7], width-1)
	writeCanvasDimension(payload[7:10], height-1)

	chunk := append([]byte("VP8X"), 0x0a, 0x00, 0x00, 0x00)
	chunk = append(chunk, payload...)
	chunk = append(chunk, source[12:]...)

	result := append([]byte("RIFF"), make([]byte, 4)...)
	result = append(result, []byte("WEBP")...)
	result = append(result, chunk...)

	binary.LittleEndian.PutUint32(result[4:8], uint32(len(result)-8))

	return result
}

// writeCanvasDimension 按 VP8X 的三字节小端布局写入“尺寸减一”。
func writeCanvasDimension(target []byte, value uint32) {
	target[0] = byte(value & 0xff)
	target[1] = byte((value >> 8) & 0xff)
	target[2] = byte((value >> 16) & 0xff)
}

func TestValidateRejectsOversizedWebPCanvasHeader(t *testing.T) {
	// 画布声明 10000×10000，远超 4096 上限；容器结构本身完整合法。
	content := buildExtendedWebP(t, webpStaticFixture(t), 10000, 10000)

	_, err := validateFixture(t, "wide.webp", "image/webp", content, defaultLimits())
	expectImageFailure(t, err, ErrImageDimensionsExceeded)
}

// rewriteIHDRSize 改写 PNG 头部声明的宽高并重算 IHDR 校验和。
func rewriteIHDRSize(t *testing.T, source []byte, width uint32, height uint32) []byte {
	t.Helper()

	if len(source) < 33 || string(source[12:16]) != "IHDR" {
		t.Fatal("PNG 夹具结构不符合预期")
	}

	result := append([]byte{}, source...)
	binary.BigEndian.PutUint32(result[16:20], width)
	binary.BigEndian.PutUint32(result[20:24], height)
	binary.BigEndian.PutUint32(result[29:33], crc32.ChecksumIEEE(result[12:29]))

	return result
}

func TestValidateRejectsOversizedHeaderBeforeDecode(t *testing.T) {
	// IDAT 数据仍然只描述 4×4，但头部声明 5000×5000：如果实现先完整解码，
	// 失败原因会是解码错误；这里必须以尺寸哨兵失败，证明尺寸检查在解码之前。
	content := rewriteIHDRSize(t, pngFixture(t, 4, 4), 5000, 5000)

	_, err := validateFixture(t, "bomb.png", "image/png", content, defaultLimits())
	expectImageFailure(t, err, ErrImageDimensionsExceeded)
}

func TestValidateRejectsUnsupportedFormats(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		content  []byte
	}{
		{name: "GIF", filename: "a.gif", content: []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00")},
		{name: "BMP", filename: "a.bmp", content: []byte("BM\x3a\x00\x00\x00\x00\x00")},
		{name: "SVG", filename: "a.svg", content: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")},
		{name: "AVIF", filename: "a.avif", content: []byte("\x00\x00\x00\x1cftypavif")},
	}

	for _, testCase := range cases {
		_, err := validateFixture(
			t,
			testCase.filename,
			"image/png",
			testCase.content,
			defaultLimits(),
		)

		expectImageFailure(t, err, ErrUnsupportedImageType)
	}
}

func TestValidateComputesSHA256OfOriginalBytes(t *testing.T) {
	content := pngFixture(t, 5, 7)
	expected := sha256.Sum256(content)

	validated, err := validateFixture(t, "a.png", "image/png", content, defaultLimits())
	if err != nil {
		t.Fatalf("期望通过，实际：%v", err)
	}

	if validated.SHA256 != expected {
		t.Fatal("摘要必须等于原始字节的 SHA-256")
	}
}

func TestValidateNormalizesDisplayFilename(t *testing.T) {
	content := pngFixture(t, 4, 4)

	cases := []struct {
		name     string
		filename string
		expected string
	}{
		{name: "Windows 路径", filename: `C:\Users\someone\pictures\shot.PNG`, expected: "shot.PNG"},
		{name: "POSIX 路径", filename: "/tmp/uploads/shot.png", expected: "shot.png"},
		{name: "混合分隔符", filename: `..\..\etc\shot.png`, expected: "shot.png"},
		{name: "两端空白", filename: "  shot.png  ", expected: "shot.png"},
	}

	for _, testCase := range cases {
		validated, err := validateFixture(
			t,
			testCase.filename,
			"image/png",
			content,
			defaultLimits(),
		)
		if err != nil {
			t.Fatalf("%s 期望通过，实际：%v", testCase.name, err)
		}

		if validated.OriginalFilename != testCase.expected {
			t.Fatalf(
				"%s 显示文件名期望 %q，实际 %q",
				testCase.name,
				testCase.expected,
				validated.OriginalFilename,
			)
		}
	}
}

func TestValidateRejectsUnusableFilenames(t *testing.T) {
	content := pngFixture(t, 4, 4)

	cases := []struct {
		name     string
		filename string
		detail   error
	}{
		{name: "空名", filename: "", detail: ErrInvalidImageFilename},
		{name: "只有路径分隔符", filename: "/", detail: ErrInvalidImageFilename},
		{name: "退化为点", filename: ".", detail: ErrInvalidImageFilename},
		{name: "退化为点点", filename: "..", detail: ErrInvalidImageFilename},
		{name: "超长名", filename: strings.Repeat("a", 252) + ".png", detail: ErrInvalidImageFilename},
		{name: "含换行", filename: "a\n.png", detail: ErrInvalidImageFilename},
		{name: "非法 UTF-8", filename: "a\xff\xfe.png", detail: ErrInvalidImageFilename},
	}

	for _, testCase := range cases {
		_, err := validateFixture(
			t,
			testCase.filename,
			"image/png",
			content,
			defaultLimits(),
		)

		expectImageFailure(t, err, testCase.detail)
	}
}

func TestValidateRejectsInvalidLimits(t *testing.T) {
	content := pngFixture(t, 2, 2)

	cases := []Limits{
		{MaxFileBytes: 0, MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 16000000},
		{MaxFileBytes: 1024, MaxWidth: 0, MaxHeight: 4096, MaxPixels: 16000000},
		{MaxFileBytes: 1024, MaxWidth: 4096, MaxHeight: 0, MaxPixels: 16000000},
		{MaxFileBytes: 1024, MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 0},
	}

	for _, limits := range cases {
		_, err := validateFixture(t, "a.png", "image/png", content, limits)

		if !errors.Is(err, errInvalidLimits) {
			t.Fatalf("非法上限期望 errInvalidLimits，实际：%v", err)
		}
	}
}

func TestValidateRejectsNilReader(t *testing.T) {
	_, err := Validate(
		Input{
			OriginalFilename: "a.png",
			DeclaredMIMEType: "image/png",
			DeclaredSize:     128,
		},
		defaultLimits(),
	)

	if !errors.Is(err, ErrImageReadFailed) {
		t.Fatalf("缺少读取器期望 ErrImageReadFailed，实际：%v", err)
	}

	assertSafeErrorText(t, err)
}

// TestValidateFailureTextsAreFixedAndSafe 逐个失败路径断言文本不携带图片字节，
// 也不携带注入的敏感标记。
func TestValidateFailureTextsAreFixedAndSafe(t *testing.T) {
	content := jpegFixture(t, 4, 4)

	failures := []func() error{
		func() error {
			_, err := validateFixture(t, "a.png", "image/png", content, defaultLimits())
			return err
		},
		func() error {
			_, err := validateFixture(t, "a.jpg", "image/gif", content, defaultLimits())
			return err
		},
		func() error {
			_, err := validateFixture(t, "a.gif", "image/gif", content, defaultLimits())
			return err
		},
		func() error {
			_, err := validateFixture(t, "", "image/png", content, defaultLimits())
			return err
		},
	}

	for index, build := range failures {
		err := build()
		if err == nil {
			t.Fatalf("第 %d 个失败路径期望报错", index+1)
		}

		assertSafeErrorText(t, err)

		if strings.Contains(err.Error(), string(content)) {
			t.Fatalf("第 %d 个失败路径的错误文本包含图片字节", index+1)
		}
	}
}

// io 在本文件中的用途是把故障读取器接入校验入口时保持显式类型。
var _ io.Reader = (*failingReader)(nil)
