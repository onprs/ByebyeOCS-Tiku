package media

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

func makePNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDecodeMediaImageModesAndSecurity(t *testing.T) {
	pngBytes := makePNGBytes(t)
	limits := InlineImageLimits{MaxBytes: 1 << 20, MaxPixels: 1_000_000}

	// 1. base64 直接输入
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	dec, err := DecodeMediaImage(contract.MediaInput{Kind: contract.MediaKindBase64, Data: b64}, limits, false, nil)
	if err != nil || dec.MIME != "image/png" || dec.Width != 2 {
		t.Fatalf("base64 解码异常: dec=%+v err=%v", dec, err)
	}

	// 2. 本地文件路径默认必须被拒绝（防止服务端 LFI）
	tmpPath := filepath.Join(t.TempDir(), "sample.png")
	if err := os.WriteFile(tmpPath, pngBytes, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = DecodeMediaImage(contract.MediaInput{Kind: contract.MediaKindFilePath, Path: tmpPath}, limits, false, nil)
	var structured *contract.Error
	if !errors.As(err, &structured) || structured.Code != contract.CodeLocalFileMediaDisabled {
		t.Fatalf("未启用本地文件媒体时应返回 local_file_media_disabled，得到 %v", err)
	}

	// 3. 显式开启本地文件媒体（移动端/本地 FFI 沙箱场景）时允许流式读取校验
	decFile, err := DecodeMediaImage(contract.MediaInput{Kind: contract.MediaKindFilePath, Path: tmpPath}, limits, true, nil)
	if err != nil || decFile.MIME != "image/png" || len(decFile.Data) != len(pngBytes) {
		t.Fatalf("受信任本地文件媒体读取异常: dec=%+v err=%v", decFile, err)
	}
}

func TestDecodeMediaAudioFilePathAndMagicSniff(t *testing.T) {
	wav := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	tmpPath := filepath.Join(t.TempDir(), "clip.wav")
	if err := os.WriteFile(tmpPath, wav, 0600); err != nil {
		t.Fatal(err)
	}
	limits := InlineAudioLimits{MaxBytes: 1 << 20}
	if _, err := DecodeMediaAudio(contract.MediaInput{Kind: contract.MediaKindFilePath, Path: tmpPath}, limits, false); err == nil {
		t.Fatal("默认应拒绝本地文件音频路径")
	}
	dec, err := DecodeMediaAudio(contract.MediaInput{Kind: contract.MediaKindFilePath, Path: tmpPath}, limits, true)
	if err != nil || dec.Format != "wav" || dec.MIME != "audio/wav" {
		t.Fatalf("本地文件音频解析异常: dec=%+v err=%v", dec, err)
	}

	// 空 data_url 载荷应返回 invalid_audio_format，不误报 media_limit_exceeded。
	_, err = DecodeMediaAudio(contract.MediaInput{Kind: contract.MediaKindDataURL, Data: "data:audio/wav;base64,   "}, limits, false)
	var structured *contract.Error
	if !errors.As(err, &structured) || structured.Code != contract.CodeInvalidAudioFormat {
		t.Fatalf("空音频 data URL 应返回 invalid_audio_format，得到 %v", err)
	}

	// 图片 data_url 首尾空白应自动去除，且目录路径必须被拒绝。
	pngBytes := makePNGBytes(t)
	imgLimits := InlineImageLimits{MaxBytes: 1 << 20, MaxPixels: 1_000_000}
	if _, err := DecodeMediaImage(contract.MediaInput{
		Kind: contract.MediaKindDataURL,
		Data: "data:image/png;base64, " + base64.StdEncoding.EncodeToString(pngBytes) + "\n",
	}, imgLimits, false, nil); err != nil {
		t.Fatalf("带首尾空白的图片 data URL 应正常解码: %v", err)
	}
	if _, err := DecodeMediaImage(contract.MediaInput{Kind: contract.MediaKindFilePath, Path: t.TempDir()}, imgLimits, true, nil); err == nil {
		t.Fatal("非普通文件路径应被拒绝")
	}
}
