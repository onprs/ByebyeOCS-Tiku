package engine

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// InlineImageLimits 约束请求中的 Base64 图片。
type InlineImageLimits struct {
	// MaxEncodedBytes 是 Base64 文本长度上限。
	MaxEncodedBytes int64
	// MaxBytes 是处理后允许的最大解码体积。
	MaxBytes int64
	// MaxPixels 是解码后的像素总数上限。
	MaxPixels int64
	// ShrinkBytes 以上的图片按规则等比缩小；为 0 时不缩小。
	ShrinkBytes int64
}

// DecodeInlineImage 校验并解码 Base64 图片 data URL，必要时执行等比缩图。
func DecodeInlineImage(raw string, limits InlineImageLimits) ([]byte, error) {
	header, encoded, ok := strings.Cut(raw, ",")
	header = strings.ToLower(header)
	if !ok || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
		return nil, errors.New("需要 Base64 图片 data URL")
	}
	if limits.MaxEncodedBytes <= 0 {
		limits.MaxEncodedBytes = int64(base64.StdEncoding.EncodedLen(20 << 20))
	}
	if int64(len(encoded)) > limits.MaxEncodedBytes {
		return nil, errors.New("图片超过体积上限")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New("Base64 编码无效")
	}
	if limits.MaxBytes > 0 && int64(len(data)) > limits.MaxBytes && limits.ShrinkBytes <= 0 {
		return nil, errors.New("图片超过体积上限")
	}
	// 不信任外部声明的 MIME 前缀，格式以实际图片内容魔数为准。
	if _, err := ImageExtension(data); err != nil {
		return nil, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("图片内容无效")
	}
	if cfg.Width < 1 || cfg.Height < 1 || (limits.MaxPixels > 0 && int64(cfg.Width)*int64(cfg.Height) > limits.MaxPixels) {
		return nil, errors.New("图片尺寸无效")
	}
	if limits.ShrinkBytes > 0 && int64(len(data)) > limits.ShrinkBytes {
		data, err = ShrinkImage(data)
		if err != nil {
			return nil, err
		}
	}
	if limits.MaxBytes > 0 && int64(len(data)) > limits.MaxBytes {
		return nil, errors.New("图片超过体积上限")
	}
	return data, nil
}

// ShrinkImage 将超过 1024 像素边长的图片等比缩小。
func ShrinkImage(data []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width < 1 || cfg.Height < 1 || int64(cfg.Width)*int64(cfg.Height) > 16000000 {
		return nil, errors.New("图片尺寸无效")
	}
	original, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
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
	return b.Bytes(), err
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
		return "", errors.New("不支持的图片格式")
	}
}
