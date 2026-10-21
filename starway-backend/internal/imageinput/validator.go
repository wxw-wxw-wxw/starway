// Package imageinput 提供 AI 图片上传的唯一文件校验入口。
//
// 校验顺序固定：有界读取 → 文件名与扩展名 → 声明 MIME（媒体类型）→ 文件魔数
// → 格式专用配置读取与尺寸边界 → 动画标志扫描 → 格式专用完整解码。任何由用户
// 输入内容导致的失败都满足 errors.Is(err, ErrInvalidImage)，错误文本永远不包含
// 图片字节。
//
// 内存预算：单次调用的受控字节快照不超过 Limits.MaxFileBytes（默认 10 MiB）；
// 用于判定“超过上限”的那 1 个探测字节写入 io.Discard，既不进入快照也不进入摘要，
// 因此失败路径上的快照同样不超过上限。像素内存在尺寸与总像素检查通过之后才由
// 解码器分配（默认上限 1600 万像素，RGBA 解码峰值约 64 MiB）。这是“必须完整复核
// 格式与动画，且不允许无界读取”的固定取舍。
package imageinput

import (
	"bytes"           // 保存受上限约束的本次图片字节。
	"crypto/sha256"   // 在读取过程中计算文件摘要。
	"encoding/binary" // 解析 PNG 与 WebP 容器的长度字段和标志位。
	"errors"          // 定义稳定哨兵并支持 errors.Is 判定。
	"image/jpeg"      // JPEG 配置读取与完整解码。
	"image/png"       // PNG 配置读取与完整解码。
	"io"              // 有界读取与复制。
	"mime"            // 解析客户端声明的媒体类型。
	"net/http"        // 仅用于前 512 字节的魔数辅助识别。
	"path"            // 跨平台取显示文件名的基名与扩展名。
	"strings"         // 统一路径分隔符并比较扩展名。
	"unicode/utf8"    // 拒绝非法 UTF-8 文件名。

	"golang.org/x/image/webp" // WebP 配置读取与完整解码。
)

const (
	// magicSniffBytes 是魔数辅助识别会查看的最大前缀长度。
	magicSniffBytes = 512

	// copyBufferBytes 是有界复制使用的固定缓冲区大小。
	copyBufferBytes = 32 * 1024

	// maxOriginalFilenameBytes 与迁移的 original_filename 列上限一致。这里按字节
	// 而不是字符限制，比 PostgreSQL 的字符上限更严格，宁可少收也不让写入失败。
	maxOriginalFilenameBytes = 255

	// pngSignatureBytes 是 PNG 固定签名长度。
	pngSignatureBytes = 8

	// riffHeaderBytes 是 RIFF 容器固定头部长度。
	riffHeaderBytes = 12

	// webpAnimationFlag 是 VP8X 扩展块中的动画标志位。
	webpAnimationFlag = 0x02
)

const (
	mimeTypeJPEG = "image/jpeg"

	mimeTypePNG = "image/png"

	mimeTypeWebP = "image/webp"
)

var (
	// ErrInvalidImage 是所有用户输入内容导致的校验失败的统一哨兵。
	ErrInvalidImage = errors.New("invalid image")

	ErrImageTooLarge = errors.New("image too large")

	ErrImageSizeMismatch = errors.New("image size mismatch")

	ErrUnsupportedImageType = errors.New("unsupported image type")

	ErrImageTypeMismatch = errors.New("image type mismatch")

	ErrImageDecodeFailed = errors.New("image decode failed")

	ErrImageDimensionsExceeded = errors.New("image dimensions exceeded")

	ErrAnimatedImageUnsupported = errors.New("animated image unsupported")

	// ErrInvalidImageFilename 表示显示文件名本身不可用（空名、路径基名退化、
	// 非法 UTF-8、过长或含控制字符）。
	ErrInvalidImageFilename = errors.New("invalid image filename")

	// ErrImageReadFailed 表示读取用户输入本身失败。它不是输入内容问题，因此
	// 不参与 ErrInvalidImage 判定，但保留可判定的底层原因。
	ErrImageReadFailed = errors.New("image read failed")

	// errInvalidLimits 表示调用方给出了非正的上限，属于编程错误而非用户输入问题。
	errInvalidLimits = errors.New("imageinput: limits must be positive")
)

// invalidImageError 让细分哨兵与统一哨兵同时可判定，文本只使用细分哨兵文本，
// 不携带任何图片字节或底层解码器文案。
type invalidImageError struct {
	detail error
}

func (e *invalidImageError) Error() string {
	return e.detail.Error()
}

func (e *invalidImageError) Unwrap() []error {
	return []error{ErrInvalidImage, e.detail}
}

// invalidImage 构造一个满足 errors.Is(err, ErrInvalidImage) 的细分失败。
func invalidImage(detail error) error {
	return &invalidImageError{detail: detail}
}

// readFailureError 保留底层读取原因的 errors.Is 可判定性，但 Error() 只输出
// 固定文案：读取器错误可能带文件路径等环境信息，不能进入最终错误文本。
type readFailureError struct {
	cause error
}

func (e *readFailureError) Error() string {
	return ErrImageReadFailed.Error()
}

func (e *readFailureError) Unwrap() []error {
	return []error{ErrImageReadFailed, e.cause}
}

// Limits 描述一次图片校验允许的上限，全部由调用方注入，本组件不读环境变量。
type Limits struct {
	MaxFileBytes int64

	MaxWidth int

	MaxHeight int

	MaxPixels int64
}

// Input 描述一次待校验的上传内容，Reader 只会被读取一次。
type Input struct {
	OriginalFilename string

	DeclaredMIMEType string

	DeclaredSize int64

	Reader io.Reader
}

// ValidatedImage 是一张校验通过的图片事实。
//
// Content 是本次校验独占的不可变字节快照，只允许用于对象上传，不得序列化、
// 记录日志或写入 PostgreSQL。
type ValidatedImage struct {
	OriginalFilename string

	MIMEType string

	SizeBytes int64

	Width int

	Height int

	SHA256 [sha256.Size]byte

	Content []byte
}

// Validate 校验一次上传内容并返回规范化后的图片事实。
//
// 文件名、扩展名与声明 MIME 先于读取判定，避免为明显非法的请求读取正文；读取
// 上限、魔数、尺寸、动画与完整解码按固定顺序执行。
func Validate(input Input, limits Limits) (*ValidatedImage, error) {
	if limits.MaxFileBytes <= 0 ||
		limits.MaxWidth <= 0 ||
		limits.MaxHeight <= 0 ||
		limits.MaxPixels <= 0 {
		return nil, errInvalidLimits
	}

	displayName, extension, err := normalizeFilename(input.OriginalFilename)
	if err != nil {
		return nil, err
	}

	canonicalType, err := canonicalMIMEType(extension, input.DeclaredMIMEType)
	if err != nil {
		return nil, err
	}

	if input.DeclaredSize <= 0 {
		return nil, invalidImage(ErrImageSizeMismatch)
	}

	if input.DeclaredSize > limits.MaxFileBytes {
		return nil, invalidImage(ErrImageTooLarge)
	}

	if input.Reader == nil {
		return nil, &readFailureError{cause: errors.New("imageinput: nil reader")}
	}

	content, digest, overLimit, err := readBounded(input.Reader, limits.MaxFileBytes)
	if err != nil {
		return nil, err
	}

	// 快照本身不会超过上限，超限由探测结果判定。
	if overLimit || int64(len(content)) > limits.MaxFileBytes {
		return nil, invalidImage(ErrImageTooLarge)
	}

	if len(content) == 0 {
		return nil, invalidImage(ErrImageSizeMismatch)
	}

	if int64(len(content)) != input.DeclaredSize {
		return nil, invalidImage(ErrImageSizeMismatch)
	}

	if err := checkMagic(content, canonicalType); err != nil {
		return nil, err
	}

	width, height, err := decodeConfig(content, canonicalType)
	if err != nil {
		return nil, err
	}

	if err := checkDimensions(width, height, limits); err != nil {
		return nil, err
	}

	if err := checkStatic(content, canonicalType); err != nil {
		return nil, err
	}

	if err := decodeFull(content, canonicalType, width, height); err != nil {
		return nil, err
	}

	return &ValidatedImage{
		OriginalFilename: displayName,
		MIMEType:         canonicalType,
		SizeBytes:        int64(len(content)),
		Width:            width,
		Height:           height,
		SHA256:           digest,
		Content:          content,
	}, nil
}

// readBounded 在一次固定缓冲区复制里同时完成有界保存与摘要计算。
//
// 主快照最多写入 maxBytes 字节，摘要也只覆盖这些字节。之后只额外探测 1 个字节
// 用于判定“超过上限”，探测字节写入 io.Discard，既不进入快照也不进入摘要。因此
// 无论成功还是失败，本次调用持有的字节快照都不会超过 maxBytes。
//
// 返回值 overLimit 为真表示还存在第 maxBytes+1 个字节，由调用方按“文件过大”拒绝。
func readBounded(
	reader io.Reader,
	maxBytes int64,
) ([]byte, [sha256.Size]byte, bool, error) {
	var digest [sha256.Size]byte

	hasher := sha256.New()
	buffer := bytes.NewBuffer(nil)

	if _, err := io.CopyBuffer(
		io.MultiWriter(buffer, hasher),
		io.LimitReader(reader, maxBytes),
		make([]byte, copyBufferBytes),
	); err != nil {
		return nil, digest, false, &readFailureError{cause: err}
	}

	copy(digest[:], hasher.Sum(nil))

	// CopyN 会一直读到 1 个字节或出错，避免单次 Read 返回 (0, nil) 时误判。
	probe, probeErr := io.CopyN(io.Discard, reader, 1)
	if probeErr != nil && !errors.Is(probeErr, io.EOF) {
		return nil, digest, false, &readFailureError{cause: probeErr}
	}

	return buffer.Bytes(), digest, probe == 1, nil
}

// normalizeFilename 去掉客户端路径，只保留基名，并校验扩展名。
func normalizeFilename(raw string) (string, string, error) {
	// Windows 客户端会带反斜杠路径，统一成正斜杠后再取基名。
	base := path.Base(strings.ReplaceAll(raw, "\\", "/"))

	base = strings.TrimSpace(base)

	if base == "" || base == "." || base == ".." || base == "/" {
		return "", "", invalidImage(ErrInvalidImageFilename)
	}

	if !utf8.ValidString(base) {
		return "", "", invalidImage(ErrInvalidImageFilename)
	}

	if len(base) > maxOriginalFilenameBytes {
		return "", "", invalidImage(ErrInvalidImageFilename)
	}

	for _, symbol := range base {
		if symbol < 0x20 || symbol == 0x7f {
			return "", "", invalidImage(ErrInvalidImageFilename)
		}
	}

	extension := strings.ToLower(path.Ext(base))

	switch extension {
	case ".jpg", ".jpeg", ".png", ".webp":
		return base, extension, nil
	default:
		return "", "", invalidImage(ErrUnsupportedImageType)
	}
}

// canonicalMIMEType 把扩展名与声明 MIME 收敛成唯一规范类型。
func canonicalMIMEType(extension string, declared string) (string, error) {
	expected, err := extensionMIMEType(extension)
	if err != nil {
		return "", err
	}

	mediaType, _, err := mime.ParseMediaType(declared)
	if err != nil {
		return "", invalidImage(ErrImageTypeMismatch)
	}

	if mediaType != expected {
		return "", invalidImage(ErrImageTypeMismatch)
	}

	return expected, nil
}

// extensionMIMEType 是扩展名到规范 MIME 的固定映射。
func extensionMIMEType(extension string) (string, error) {
	switch extension {
	case ".jpg", ".jpeg":
		return mimeTypeJPEG, nil
	case ".png":
		return mimeTypePNG, nil
	case ".webp":
		return mimeTypeWebP, nil
	default:
		return "", invalidImage(ErrUnsupportedImageType)
	}
}

// checkMagic 用魔数辅助识别复核内容前缀；它只是判断的一部分，真实格式仍由
// 格式专用解码器确认。
func checkMagic(content []byte, canonicalType string) error {
	prefix := content

	if len(prefix) > magicSniffBytes {
		prefix = prefix[:magicSniffBytes]
	}

	if http.DetectContentType(prefix) != canonicalType {
		return invalidImage(ErrImageTypeMismatch)
	}

	return nil
}

// decodeConfig 用格式专用解码器读取头部尺寸，不分配像素内存。
func decodeConfig(content []byte, canonicalType string) (int, int, error) {
	switch canonicalType {
	case mimeTypeJPEG:
		config, err := jpeg.DecodeConfig(bytes.NewReader(content))
		if err != nil {
			return 0, 0, invalidImage(ErrImageDecodeFailed)
		}

		return config.Width, config.Height, nil

	case mimeTypePNG:
		config, err := png.DecodeConfig(bytes.NewReader(content))
		if err != nil {
			return 0, 0, invalidImage(ErrImageDecodeFailed)
		}

		return config.Width, config.Height, nil

	case mimeTypeWebP:
		config, err := webp.DecodeConfig(bytes.NewReader(content))
		if err != nil {
			return 0, 0, invalidImage(ErrImageDecodeFailed)
		}

		return config.Width, config.Height, nil

	default:
		return 0, 0, invalidImage(ErrUnsupportedImageType)
	}
}

// checkDimensions 在完整解码之前卡住宽、高与总像素；任一边或总像素恰好等于
// 上限允许，超过 1 即拒绝。
func checkDimensions(width int, height int, limits Limits) error {
	if width <= 0 || height <= 0 {
		return invalidImage(ErrImageDimensionsExceeded)
	}

	if width > limits.MaxWidth || height > limits.MaxHeight {
		return invalidImage(ErrImageDimensionsExceeded)
	}

	width64 := int64(width)
	height64 := int64(height)

	// 先做除法比较：任何会溢出 int64 的乘积都必然大于总像素上限，不需要乘法。
	if width64 > limits.MaxPixels/height64 {
		return invalidImage(ErrImageDimensionsExceeded)
	}

	if width64*height64 > limits.MaxPixels {
		return invalidImage(ErrImageDimensionsExceeded)
	}

	return nil
}

// checkStatic 扫描动画标志：PNG 拒绝 acTL，WebP 拒绝 ANIM、ANMF 与 VP8X 动画位。
func checkStatic(content []byte, canonicalType string) error {
	switch canonicalType {
	case mimeTypePNG:
		return checkStaticPNG(content)

	case mimeTypeWebP:
		return checkStaticWebP(content)

	default:
		// JPEG 不存在动画分支，截断由完整解码拒绝。
		return nil
	}
}

// checkStaticPNG 按 PNG 块结构走完整个文件，任一块边界不完整即视为截断。
//
// IEND 必须同时满足三点才算合法结束：数据长度为 0、推进后正好等于文件长度、
// IEND 之后不存在任何尾随内容。不满足即拒绝，避免把“合法 PNG + 追加字节”当成
// 可接受的图片放行。
func checkStaticPNG(content []byte) error {
	if len(content) < pngSignatureBytes {
		return invalidImage(ErrImageDecodeFailed)
	}

	offset := int64(pngSignatureBytes)
	total := int64(len(content))

	for offset+8 <= total {
		length := int64(binary.BigEndian.Uint32(content[offset : offset+4]))
		chunkType := string(content[offset+4 : offset+8])

		if chunkType == "acTL" {
			return invalidImage(ErrAnimatedImageUnsupported)
		}

		// 数据长度必须完整，并留出 4 字节 CRC（循环冗余校验）。
		if offset+8+length+4 > total {
			return invalidImage(ErrImageDecodeFailed)
		}

		offset += 8 + length + 4

		if chunkType == "IEND" {
			if length != 0 {
				return invalidImage(ErrImageDecodeFailed)
			}

			if offset != total {
				return invalidImage(ErrImageDecodeFailed)
			}

			return nil
		}
	}

	return invalidImage(ErrImageDecodeFailed)
}

// checkStaticWebP 校验 RIFF/WEBP 容器边界并拒绝动画扩展块。
//
// 三个不变量都必须成立：奇数长度块必须真的存在填充字节；每个块的推进都不得越过
// 文件长度；循环结束时 offset 必须正好等于文件长度。因此“合法 WebP + 追加少量
// 尾随字节”不会被放行。
func checkStaticWebP(content []byte) error {
	total := int64(len(content))

	if total < riffHeaderBytes {
		return invalidImage(ErrImageDecodeFailed)
	}

	if string(content[0:4]) != "RIFF" || string(content[8:12]) != "WEBP" {
		return invalidImage(ErrImageTypeMismatch)
	}

	declared := int64(binary.LittleEndian.Uint32(content[4:8]))

	if declared+8 != total {
		return invalidImage(ErrImageDecodeFailed)
	}

	offset := int64(riffHeaderBytes)

	for offset < total {
		// 块头必须完整：不足 8 字节的尾随内容不得静默成功。
		if offset+8 > total {
			return invalidImage(ErrImageDecodeFailed)
		}

		fourCC := string(content[offset : offset+4])
		size := int64(binary.LittleEndian.Uint32(content[offset+4 : offset+8]))

		// RIFF 块按偶数字节对齐：长度为奇数时必须真的存在一个填充字节。
		advance := int64(8) + size
		if size%2 == 1 {
			advance++
		}

		if offset+advance > total {
			return invalidImage(ErrImageDecodeFailed)
		}

		switch fourCC {
		case "ANIM", "ANMF":
			return invalidImage(ErrAnimatedImageUnsupported)

		case "VP8X":
			if size < 1 {
				return invalidImage(ErrImageDecodeFailed)
			}

			if content[offset+8]&webpAnimationFlag != 0 {
				return invalidImage(ErrAnimatedImageUnsupported)
			}
		}

		offset += advance
	}

	// 循环只在逐步推进到文件末尾时结束；这里显式复核，避免任何推进偏差漏过。
	if offset != total {
		return invalidImage(ErrImageDecodeFailed)
	}

	return nil
}

// decodeFull 完整解码一次以拒绝截断与损坏，并复核解码尺寸与头部一致；解码出的
// 像素随即丢弃，只保留受控字节快照。
func decodeFull(
	content []byte,
	canonicalType string,
	width int,
	height int,
) error {
	switch canonicalType {
	case mimeTypeJPEG:
		decoded, err := jpeg.Decode(bytes.NewReader(content))
		if err != nil {
			return invalidImage(ErrImageDecodeFailed)
		}

		if err := checkDecodedBounds(decoded.Bounds().Dx(), decoded.Bounds().Dy(), width, height); err != nil {
			return err
		}

		return nil

	case mimeTypePNG:
		decoded, err := png.Decode(bytes.NewReader(content))
		if err != nil {
			return invalidImage(ErrImageDecodeFailed)
		}

		if err := checkDecodedBounds(decoded.Bounds().Dx(), decoded.Bounds().Dy(), width, height); err != nil {
			return err
		}

		return nil

	case mimeTypeWebP:
		decoded, err := webp.Decode(bytes.NewReader(content))
		if err != nil {
			return invalidImage(ErrImageDecodeFailed)
		}

		if err := checkDecodedBounds(decoded.Bounds().Dx(), decoded.Bounds().Dy(), width, height); err != nil {
			return err
		}

		return nil

	default:
		return invalidImage(ErrUnsupportedImageType)
	}
}

// checkDecodedBounds 确认完整解码得到的尺寸与配置读取阶段完全一致。
func checkDecodedBounds(
	decodedWidth int,
	decodedHeight int,
	width int,
	height int,
) error {
	if decodedWidth != width || decodedHeight != height {
		return invalidImage(ErrImageDecodeFailed)
	}

	return nil
}
