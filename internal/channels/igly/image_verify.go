package igly

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"
)

const (
	maxOutputImageBytes = 32 << 20
	maxImageDimension   = 8192
	maxImagePixels      = int64(36_000_000)
)

type verifiedImage struct {
	Bytes    []byte
	MIMEType string
	Ext      string
	Width    int
	Height   int
}

// verifyImageBytes 使用纯 Go 标准库严格核验下载字节为真实完整的 PNG、JPEG、GIF 或 RIFF+WEBP 图像。
// 任何空响应、HTML 页面、JSON/普通文本或截断损坏的图片流一律拒绝。
func verifyImageBytes(raw []byte) (verifiedImage, error) {
	if len(raw) == 0 {
		return verifiedImage{}, fmt.Errorf("empty image body")
	}
	if len(raw) > maxOutputImageBytes {
		return verifiedImage{}, fmt.Errorf("image size %d exceeds maximum allowed limit", len(raw))
	}

	var (
		width    int
		height   int
		mimeType string
		ext      string
	)

	if isWebPHeader(raw) {
		w, h, err := verifyWebPContainer(raw)
		if err != nil {
			return verifiedImage{}, err
		}
		width, height = w, h
		mimeType = "image/webp"
		ext = "webp"
	} else {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			return verifiedImage{}, fmt.Errorf("non-image or unsupported payload header")
		}
		switch strings.ToLower(format) {
		case "png":
			mimeType = "image/png"
			ext = "png"
		case "jpeg":
			mimeType = "image/jpeg"
			ext = "jpg"
		case "gif":
			mimeType = "image/gif"
			ext = "gif"
		default:
			return verifiedImage{}, fmt.Errorf("unsupported image format %q", format)
		}
		width, height = cfg.Width, cfg.Height
		if err := verifyDimensions(width, height); err != nil {
			return verifiedImage{}, err
		}
		if _, _, err := image.Decode(bytes.NewReader(raw)); err != nil {
			return verifiedImage{}, fmt.Errorf("corrupt or truncated image stream")
		}
	}

	if err := verifyDimensions(width, height); err != nil {
		return verifiedImage{}, err
	}

	copied := make([]byte, len(raw))
	copy(copied, raw)
	return verifiedImage{
		Bytes:    copied,
		MIMEType: mimeType,
		Ext:      ext,
		Width:    width,
		Height:   height,
	}, nil
}

func verifyDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("invalid image dimensions %dx%d", width, height)
	}
	if width > maxImageDimension || height > maxImageDimension {
		return fmt.Errorf("image dimensions %dx%d exceed side limit", width, height)
	}
	pixels := int64(width) * int64(height)
	if pixels <= 0 || pixels > maxImagePixels {
		return fmt.Errorf("image pixel count exceeds limit")
	}
	return nil
}

func isWebPHeader(raw []byte) bool {
	return len(raw) >= 12 &&
		raw[0] == 'R' && raw[1] == 'I' && raw[2] == 'F' && raw[3] == 'F' &&
		raw[8] == 'W' && raw[9] == 'E' && raw[10] == 'B' && raw[11] == 'P'
}

func verifyWebPContainer(raw []byte) (width, height int, err error) {
	if len(raw) < 20 {
		return 0, 0, fmt.Errorf("truncated WebP container")
	}
	riffSize := uint64(binary.LittleEndian.Uint32(raw[4:8]))
	if riffSize < 12 || riffSize+8 > uint64(len(raw)) {
		return 0, 0, fmt.Errorf("corrupt WebP RIFF size")
	}
	riffEnd := int(riffSize + 8)

	offset := 12
	gotDimensions := false
	hasBitstream := false

	for offset < riffEnd {
		if offset+8 > riffEnd {
			return 0, 0, fmt.Errorf("truncated WebP chunk header")
		}
		fourCC := string(raw[offset : offset+4])
		chunkLen := uint64(binary.LittleEndian.Uint32(raw[offset+4 : offset+8]))
		if uint64(offset)+8+chunkLen > uint64(riffEnd) {
			return 0, 0, fmt.Errorf("truncated WebP chunk payload")
		}
		chunk := raw[offset+8 : offset+8+int(chunkLen)]

		switch fourCC {
		case "VP8 ":
			if len(chunk) < 10 {
				return 0, 0, fmt.Errorf("truncated VP8 keyframe")
			}
			frameTag := uint32(chunk[0]) | uint32(chunk[1])<<8 | uint32(chunk[2])<<16
			if (frameTag&1) != 0 || chunk[3] != 0x9d || chunk[4] != 0x01 || chunk[5] != 0x2a {
				return 0, 0, fmt.Errorf("invalid VP8 keyframe signature")
			}
			if !gotDimensions {
				width = int(binary.LittleEndian.Uint16(chunk[6:8]) & 0x3fff)
				height = int(binary.LittleEndian.Uint16(chunk[8:10]) & 0x3fff)
				gotDimensions = true
			}
			hasBitstream = true

		case "VP8L":
			if len(chunk) < 5 || chunk[0] != 0x2f {
				return 0, 0, fmt.Errorf("invalid VP8L lossless signature")
			}
			bits := binary.LittleEndian.Uint32(chunk[1:5])
			if !gotDimensions {
				width = int(bits&0x3fff) + 1
				height = int((bits>>14)&0x3fff) + 1
				gotDimensions = true
			}
			hasBitstream = true

		case "VP8X":
			if offset != 12 || len(chunk) != 10 {
				return 0, 0, fmt.Errorf("invalid VP8X header")
			}
			width = (int(chunk[4]) | int(chunk[5])<<8 | int(chunk[6])<<16) + 1
			height = (int(chunk[7]) | int(chunk[8])<<8 | int(chunk[9])<<16) + 1
			gotDimensions = true

		case "ANMF":
			if len(chunk) < 16 {
				return 0, 0, fmt.Errorf("truncated WebP ANMF frame")
			}
			hasBitstream = true
		}

		step := int(chunkLen)
		if step%2 == 1 && offset+8+step < riffEnd {
			step++
		}
		offset += 8 + step
	}

	if !gotDimensions || !hasBitstream {
		return 0, 0, fmt.Errorf("WebP missing valid image frame")
	}
	return width, height, nil
}
