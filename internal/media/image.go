// Package media 负责图片与音频的魔数嗅探、大小与像素限制、受控解码与等比缩图。
package media

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

// InlineImageLimits 约束请求中的图片字节与像素上限。
type InlineImageLimits struct {
	MaxEncodedBytes int64
	MaxBytes        int64
	MaxPixels       int64
	ShrinkBytes     int64
}

// DecodedImage 是校验与可选缩图后的图片字节与真实元数据。
type DecodedImage struct {
	Data   []byte
	MIME   string
	Width  int64
	Height int64
}

// ImageProcessor 抽象图片校验与缩放实现，便于移动端按需替换为原生硬件解码器。
type ImageProcessor interface {
	ProcessImage(raw []byte, limits InlineImageLimits) (DecodedImage, error)
}

// DefaultImageProcessor 是纯 Go 图片处理器实现（支持 PNG/JPEG/GIF/WebP）。
type DefaultImageProcessor struct{}

func (DefaultImageProcessor) ProcessImage(data []byte, limits InlineImageLimits) (DecodedImage, error) {
	if limits.MaxBytes > 0 && int64(len(data)) > limits.MaxBytes && limits.ShrinkBytes <= 0 {
		return DecodedImage{}, contract.NewError(contract.CodeMediaLimitExceeded, "图片超过体积上限", http.StatusUnprocessableEntity, false)
	}
	// 不信任外部声明的 MIME 前缀，格式以实际图片内容魔数为准。
	if _, err := ImageExtension(data); err != nil {
		return DecodedImage{}, err
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return DecodedImage{}, contract.NewError(contract.CodeInvalidImageFormat, "图片内容无效", http.StatusUnprocessableEntity, false).WithCause(err)
	}
	if cfg.Width < 1 || cfg.Height < 1 || (limits.MaxPixels > 0 && int64(cfg.Width)*int64(cfg.Height) > limits.MaxPixels) {
		return DecodedImage{}, contract.NewError(contract.CodeMediaLimitExceeded, "图片尺寸无效", http.StatusUnprocessableEntity, false)
	}
	if limits.ShrinkBytes > 0 && int64(len(data)) > limits.ShrinkBytes {
		data, err = ShrinkImageWithMaxPixels(data, limits.MaxPixels)
		if err != nil {
			return DecodedImage{}, err
		}
		cfg, format, err = image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return DecodedImage{}, contract.NewError(contract.CodeInvalidImageFormat, "图片内容无效", http.StatusUnprocessableEntity, false).WithCause(err)
		}
	}
	if limits.MaxBytes > 0 && int64(len(data)) > limits.MaxBytes {
		return DecodedImage{}, contract.NewError(contract.CodeMediaLimitExceeded, "图片超过体积上限", http.StatusUnprocessableEntity, false)
	}
	return DecodedImage{
		Data:   data,
		MIME:   "image/" + format,
		Width:  int64(cfg.Width),
		Height: int64(cfg.Height),
	}, nil
}

// DecodeInlineImage 校验并解码 Base64 图片 data URL，必要时执行等比缩图。
func DecodeInlineImage(raw string, limits InlineImageLimits) ([]byte, error) {
	decoded, err := DecodeMediaImage(contract.MediaInput{Kind: contract.MediaKindDataURL, Data: raw}, limits, false, DefaultImageProcessor{})
	if err != nil {
		return nil, err
	}
	return decoded.Data, nil
}

// DecodeMediaImage 支持 data_url、base64 与受控 local file_path 三种图片载体。
func DecodeMediaImage(input contract.MediaInput, limits InlineImageLimits, allowLocalFile bool, processor ImageProcessor) (DecodedImage, error) {
	if processor == nil {
		processor = DefaultImageProcessor{}
	}
	rawBytes, err := readImageInputBytes(input, limits, allowLocalFile)
	if err != nil {
		return DecodedImage{}, err
	}
	return processor.ProcessImage(rawBytes, limits)
}

func readImageInputBytes(input contract.MediaInput, limits InlineImageLimits, allowLocalFile bool) ([]byte, error) {
	maxEncoded := limits.MaxEncodedBytes
	if maxEncoded <= 0 {
		maxEncoded = int64(base64.StdEncoding.EncodedLen(20 << 20))
	}
	kind := strings.ToLower(strings.TrimSpace(input.Kind))
	if kind == "" {
		switch {
		case strings.TrimSpace(input.Path) != "":
			kind = contract.MediaKindFilePath
		case strings.HasPrefix(strings.ToLower(strings.TrimSpace(input.Data)), "data:"):
			kind = contract.MediaKindDataURL
		default:
			kind = contract.MediaKindBase64
		}
	}
	switch kind {
	case contract.MediaKindDataURL:
		header, encoded, ok := strings.Cut(input.Data, ",")
		header = strings.ToLower(strings.TrimSpace(header))
		if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
			return nil, contract.NewError(contract.CodeInvalidImageFormat, "需要 Base64 图片 data URL", http.StatusUnprocessableEntity, false)
		}
		encoded = strings.TrimSpace(encoded)
		if encoded == "" {
			return nil, contract.NewError(contract.CodeInvalidImageFormat, "图片 Base64 数据不能为空", http.StatusUnprocessableEntity, false)
		}
		if int64(len(encoded)) > maxEncoded {
			return nil, contract.NewError(contract.CodeMediaLimitExceeded, "图片超过体积上限", http.StatusUnprocessableEntity, false)
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, contract.NewError(contract.CodeInvalidImageFormat, "Base64 编码无效", http.StatusUnprocessableEntity, false).WithCause(err)
		}
		return data, nil
	case contract.MediaKindBase64:
		encoded := strings.TrimSpace(input.Data)
		if encoded == "" {
			return nil, contract.NewError(contract.CodeInvalidImageFormat, "图片 Base64 数据不能为空", http.StatusUnprocessableEntity, false)
		}
		if int64(len(encoded)) > maxEncoded {
			return nil, contract.NewError(contract.CodeMediaLimitExceeded, "图片超过体积上限", http.StatusUnprocessableEntity, false)
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, contract.NewError(contract.CodeInvalidImageFormat, "Base64 编码无效", http.StatusUnprocessableEntity, false).WithCause(err)
		}
		return data, nil
	case contract.MediaKindFilePath:
		if !allowLocalFile {
			return nil, contract.NewError(contract.CodeLocalFileMediaDisabled, "当前运行时未启用本地文件媒体读取", http.StatusUnprocessableEntity, false)
		}
		maxRead := int64(20 << 20)
		if limits.MaxBytes > 0 && limits.ShrinkBytes <= 0 && limits.MaxBytes < maxRead {
			maxRead = limits.MaxBytes
		}
		return readBoundedFile(input.Path, maxRead, "图片超过体积上限", contract.CodeInvalidImageFormat)
	default:
		return nil, contract.NewError(contract.CodeInvalidImageFormat, "不支持的图片媒体载体类型", http.StatusUnprocessableEntity, false)
	}
}

func readBoundedFile(path string, maxBytes int64, limitMsg, invalidCode string) ([]byte, error) {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return nil, contract.NewError(invalidCode, "媒体文件路径不能为空", http.StatusUnprocessableEntity, false)
	}
	f, err := os.Open(cleaned)
	if err != nil {
		return nil, contract.NewError(invalidCode, "无法读取本地媒体文件", http.StatusUnprocessableEntity, false).WithCause(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, contract.NewError(invalidCode, "媒体文件路径必须指向普通文件", http.StatusUnprocessableEntity, false)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, contract.NewError(contract.CodeMediaLimitExceeded, limitMsg, http.StatusUnprocessableEntity, false)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, contract.NewError(invalidCode, "读取本地媒体文件失败", http.StatusUnprocessableEntity, false).WithCause(err)
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, contract.NewError(contract.CodeMediaLimitExceeded, limitMsg, http.StatusUnprocessableEntity, false)
	}
	return data, nil
}

// ShrinkImage 将超过 1024 像素边长的图片等比缩小（采用默认 1600 万像素上限）。
func ShrinkImage(data []byte) ([]byte, error) {
	return ShrinkImageWithMaxPixels(data, contract.DefaultMaxImagePixels)
}

// ShrinkImageWithMaxPixels 将超过 1024 像素边长的图片等比缩小，按调用方允许的像素上限校验。
func ShrinkImageWithMaxPixels(data []byte, maxPixels int64) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, contract.NewError(contract.CodeInvalidImageFormat, "图片内容无效", http.StatusUnprocessableEntity, false).WithCause(err)
	}
	if maxPixels <= 0 {
		maxPixels = contract.DefaultMaxImagePixels
	}
	if cfg.Width < 1 || cfg.Height < 1 || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, contract.NewError(contract.CodeMediaLimitExceeded, "图片尺寸无效", http.StatusUnprocessableEntity, false)
	}
	original, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, contract.NewError(contract.CodeInvalidImageFormat, "图片解码失败", http.StatusUnprocessableEntity, false).WithCause(err)
	}
	width, height := cfg.Width, cfg.Height
	if width > 1024 || height > 1024 {
		if width >= height {
			height = max(1, height*1024/width)
			width = 1024
		} else {
			width = max(1, width*1024/height)
			height = 1024
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(out, out.Bounds(), original, original.Bounds(), draw.Over, nil)
	var b bytes.Buffer
	if format == "jpeg" {
		err = jpeg.Encode(&b, out, &jpeg.Options{Quality: 85})
	} else {
		err = png.Encode(&b, out)
	}
	if err != nil {
		return nil, contract.NewError(contract.CodeInvalidImageFormat, "图片重编码失败", http.StatusUnprocessableEntity, false).WithCause(err)
	}
	return b.Bytes(), nil
}

// ImageExtension 根据实际图片内容返回受支持的扩展名。
func ImageExtension(data []byte) (string, error) {
	switch http.DetectContentType(data) {
	case "image/jpeg":
		return ".jpg", nil
	case "image/png":
		return ".png", nil
	case "image/gif":
		return ".gif", nil
	case "image/webp":
		return ".webp", nil
	default:
		return "", contract.NewError(contract.CodeInvalidImageFormat, "不支持的图片格式", http.StatusUnprocessableEntity, false)
	}
}
