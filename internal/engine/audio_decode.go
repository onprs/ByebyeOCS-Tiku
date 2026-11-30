package engine

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
)

// InlineAudioLimits 约束请求中的 Base64 音频。
type InlineAudioLimits struct {
	// MaxEncodedBytes 是 Base64 文本长度上限。
	MaxEncodedBytes int64
	// MaxBytes 是解码后的最大字节数。
	MaxBytes int64
}

// SniffAudioFormat 按文件头魔数判定受支持的音频容器格式，不信任外部声明的 MIME。
func SniffAudioFormat(data []byte) (mime string, format string, err error) {
	if len(data) < 12 {
		return "", "", errors.New("音频内容过短或无效")
	}
	switch {
	case bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE")):
		return "audio/wav", "wav", nil
	case bytes.HasPrefix(data, []byte("ID3")):
		return "audio/mpeg", "mp3", nil
	case bytes.HasPrefix(data, []byte("OggS")):
		return "audio/ogg", "ogg", nil
	case bytes.HasPrefix(data, []byte("fLaC")):
		return "audio/flac", "flac", nil
	case bytes.Equal(data[4:8], []byte("ftyp")):
		return "audio/mp4", "m4a", nil
	case bytes.HasPrefix(data, []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return "audio/webm", "webm", nil
	case data[0] == 0xFF && (data[1]&0xF6) == 0xF0:
		// AAC ADTS 同步头：layer 固定为 00，先于通用 MPEG 音频帧判断。
		return "audio/aac", "aac", nil
	case isMPEGAudioFrame(data):
		return "audio/mpeg", "mp3", nil
	default:
		return "", "", errors.New("音频内容无效或格式不受支持")
	}
}

func isMPEGAudioFrame(data []byte) bool {
	if len(data) < 4 || data[0] != 0xFF || (data[1]&0xE0) != 0xE0 {
		return false
	}
	versionBits := (data[1] >> 3) & 0x03
	layerBits := (data[1] >> 1) & 0x03
	bitrateIndex := (data[2] >> 4) & 0x0F
	sampleRateIndex := (data[2] >> 2) & 0x03
	return versionBits != 0x01 && layerBits != 0x00 && bitrateIndex != 0x00 && bitrateIndex != 0x0F && sampleRateIndex != 0x03
}

// DecodeInlineAudio 校验并解码 Base64 音频 data URL，返回原始字节、真实 MIME 与短格式名。
func DecodeInlineAudio(raw string, limits InlineAudioLimits) ([]byte, string, string, error) {
	header, encoded, ok := strings.Cut(raw, ",")
	header = strings.ToLower(strings.TrimSpace(header))
	if !ok || !strings.HasPrefix(header, "data:audio/") || !strings.HasSuffix(header, ";base64") {
		return nil, "", "", errors.New("需要 Base64 音频 data URL")
	}
	if limits.MaxEncodedBytes <= 0 {
		limits.MaxEncodedBytes = int64(base64.StdEncoding.EncodedLen(20 << 20))
	}
	encoded = strings.TrimSpace(encoded)
	if encoded == "" || int64(len(encoded)) > limits.MaxEncodedBytes {
		return nil, "", "", errors.New("音频超过体积上限")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, "", "", errors.New("音频 Base64 编码无效")
	}
	if limits.MaxBytes > 0 && int64(len(data)) > limits.MaxBytes {
		return nil, "", "", errors.New("音频超过体积上限")
	}
	mime, format, err := SniffAudioFormat(data)
	if err != nil {
		return nil, "", "", err
	}
	return data, mime, format, nil
}
