// Package assetmedia validates bounded uploads without fetching external URLs.
package assetmedia

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	_ "golang.org/x/image/webp"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"time"
)

const CleanupTimeout = 5 * time.Second

var decodeSlot = make(chan struct{}, 1)

func AcquireImageDecode(ctx context.Context) (func(), error) {
	select {
	case decodeSlot <- struct{}{}:
		return func() { <-decodeSlot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func Allowed(mime, role string) bool {
	if role == "video" {
		return mime == "video/mp4" || mime == "video/webm"
	}
	return mime == "image/jpeg" || mime == "image/png" || mime == "image/webp"
}
func invalid(message string) error { return domain.NewError(400, "asset_media_invalid", message) }
func Verify(ctx context.Context, r io.Reader, mime string, size int64, digest string) ([]byte, error) {
	if size <= 0 || size > domain.AssetMaxBytes {
		return nil, domain.NewError(413, "asset_upload_size", "文件超过上限")
	}
	b, e := io.ReadAll(io.LimitReader(r, size+1))
	if e != nil {
		return nil, invalid("上传中断，请回读句柄状态")
	}
	if int64(len(b)) != size {
		return nil, invalid("完整文件大小不符")
	}
	hash := sha256.Sum256(b)
	if hex.EncodeToString(hash[:]) != digest {
		return nil, invalid("完整文件 SHA-256 不符")
	}
	if mime == "video/mp4" || mime == "video/webm" {
		if e = verifyVideo(ctx, b, mime); e != nil {
			return nil, e
		}
		return b, nil
	}
	release, err := AcquireImageDecode(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	config, format, e := image.DecodeConfig(bytes.NewReader(b))
	if e != nil {
		return nil, invalid("无法解析图片")
	}
	expected := map[string]string{"image/jpeg": "jpeg", "image/png": "png", "image/webp": "webp"}[mime]
	if expected == "" || format != expected {
		return nil, invalid("图片内容与 MIME 不符")
	}
	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > 32_000_000 {
		return nil, invalid("图片不得超过 3200 万像素")
	}
	// DecodeConfig validates dimensions before a full bounded-concurrency decode.
	if _, _, e = image.Decode(bytes.NewReader(b)); e != nil {
		return nil, invalid("图片完整解码失败")
	}
	return b, nil
}

type cappedBuffer struct {
	bytes.Buffer
	exceeded bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 64<<10 {
		b.exceeded = true
		return 0, errors.New("probe output limit")
	}
	return b.Buffer.Write(p)
}
func verifyVideo(ctx context.Context, b []byte, mime string) error {
	// Verify container signature before invoking a fixed local parser.
	if mime == "video/mp4" && (len(b) < 12 || string(b[4:8]) != "ftyp") {
		return invalid("视频不是 MP4 容器")
	}
	if mime == "video/webm" && (len(b) < 4 || !bytes.Equal(b[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})) {
		return invalid("视频不是 WebM 容器")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/ffprobe", "-v", "error", "-protocol_whitelist", "pipe", "-show_entries", "stream=codec_type,width,height", "-of", "json", "-i", "pipe:0")
	cmd.Stdin = bytes.NewReader(b)
	var out, stderr cappedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if e := cmd.Run(); e != nil {
		if errors.Is(e, exec.ErrNotFound) || errors.Is(e, os.ErrNotExist) {
			return domain.NewError(503, "asset_probe_unavailable", "视频解析器未配置")
		}
		return invalid("视频无法解析或探测超时")
	}
	var probe struct {
		Streams []struct {
			Type   string `json:"codec_type"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"streams"`
	}
	if json.Unmarshal(out.Bytes(), &probe) != nil {
		return invalid("视频探测结果无效")
	}
	for _, s := range probe.Streams {
		if s.Type == "video" && s.Width > 0 && s.Height > 0 {
			return nil
		}
	}
	return invalid("文件没有有效视频流")
}
