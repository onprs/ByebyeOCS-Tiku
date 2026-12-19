package media

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/onprs/ByebyeOCS-Tiku/contract"
)

// InlineAudioLimits 约束请求中的音频体积上限。
type InlineAudioLimits struct {
	MaxEncodedBytes int64
	MaxBytes        int64
}

// DecodedAudio 是按魔数嗅探后的音频字节与真实容器格式。
type DecodedAudio struct {
	Data   []byte
	MIME   string
	Format string
}

// SniffAudioFormat 按文件头魔数判定受支持的音频容器格式，不信任外部声明的 MIME。
func SniffAudioFormat(data []byte) (mime string, format string, err error) {
	if len(data) < 12 {
		return "", "", contract.NewError(contract.CodeInvalidAudioFormat, "音频内容过短或无效", http.StatusUnprocessableEntity, false)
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
		return "", "", contract.NewError(contract.CodeInvalidAudioFormat, "音频内容无效或格式不受支持", http.StatusUnprocessableEntity, false)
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
	decoded, err := DecodeMediaAudio(contract.MediaInput{Kind: contract.MediaKindDataURL, Data: raw}, limits, false)
	if err != nil {
		return nil, "", "", err
	}
	return decoded.Data, decoded.MIME, decoded.Format, nil
}

// DecodeMediaAudio 支持 data_url、base64 与受控 local file_path 三种音频载体。
func DecodeMediaAudio(input contract.MediaInput, limits InlineAudioLimits, allowLocalFile bool) (DecodedAudio, error) {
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
	var data []byte
	var err error
	switch kind {
	case contract.MediaKindDataURL:
		header, encoded, ok := strings.Cut(input.Data, ",")
		header = strings.ToLower(strings.TrimSpace(header))
		if !ok || !strings.HasPrefix(header, "data:audio/") || !strings.HasSuffix(header, ";base64") {
			return DecodedAudio{}, contract.NewError(contract.CodeInvalidAudioFormat, "需要 Base64 音频 data URL", http.StatusUnprocessableEntity, false)
		}
		encoded = strings.TrimSpace(encoded)
		if encoded == "" {
			return DecodedAudio{}, contract.NewError(contract.CodeInvalidAudioFormat, "音频 Base64 数据不能为空", http.StatusUnprocessableEntity, false)
		}
		if int64(len(encoded)) > maxEncoded {
			return DecodedAudio{}, contract.NewError(contract.CodeMediaLimitExceeded, "音频超过体积上限", http.StatusUnprocessableEntity, false)
		}
		data, err = base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return DecodedAudio{}, contract.NewError(contract.CodeInvalidAudioFormat, "音频 Base64 编码无效", http.StatusUnprocessableEntity, false).WithCause(err)
		}
	case contract.MediaKindBase64:
		encoded := strings.TrimSpace(input.Data)
		if encoded == "" {
			return DecodedAudio{}, contract.NewError(contract.CodeInvalidAudioFormat, "音频 Base64 数据不能为空", http.StatusUnprocessableEntity, false)
		}
		if int64(len(encoded)) > maxEncoded {
			return DecodedAudio{}, contract.NewError(contract.CodeMediaLimitExceeded, "音频超过体积上限", http.StatusUnprocessableEntity, false)
		}
		data, err = base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return DecodedAudio{}, contract.NewError(contract.CodeInvalidAudioFormat, "音频 Base64 编码无效", http.StatusUnprocessableEntity, false).WithCause(err)
		}
	case contract.MediaKindFilePath:
		if !allowLocalFile {
			return DecodedAudio{}, contract.NewError(contract.CodeLocalFileMediaDisabled, "当前运行时未启用本地文件媒体读取", http.StatusUnprocessableEntity, false)
		}
		maxRead := limits.MaxBytes
		if maxRead <= 0 {
			maxRead = contract.DefaultMaxAudioBytes
		}
		data, err = readBoundedFile(input.Path, maxRead, "音频超过体积上限", contract.CodeInvalidAudioFormat)
		if err != nil {
			return DecodedAudio{}, err
		}
	default:
		return DecodedAudio{}, contract.NewError(contract.CodeInvalidAudioFormat, "不支持的音频媒体载体类型", http.StatusUnprocessableEntity, false)
	}
	if limits.MaxBytes > 0 && int64(len(data)) > limits.MaxBytes {
		return DecodedAudio{}, contract.NewError(contract.CodeMediaLimitExceeded, "音频超过体积上限", http.StatusUnprocessableEntity, false)
	}
	mime, format, err := SniffAudioFormat(data)
	if err != nil {
		return DecodedAudio{}, err
	}
	return DecodedAudio{Data: data, MIME: mime, Format: format}, nil
}
