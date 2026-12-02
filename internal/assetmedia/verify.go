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
	"strings"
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
	staged, e := os.CreateTemp("", "asset-upload-*")
	if e != nil {
		return nil, domain.NewError(503, "asset_staging_unavailable", "媒体临时目录不可用")
	}
	defer os.Remove(staged.Name())
	defer staged.Close()
	digestWriter := sha256.New()
	n, e := io.Copy(io.MultiWriter(staged, digestWriter), io.LimitReader(r, size+1))
	if e != nil {
		return nil, invalid("上传中断，请回读句柄状态")
	}
	if n != size {
		return nil, invalid("完整文件大小不符")
	}
	if hex.EncodeToString(digestWriter.Sum(nil)) != digest {
		return nil, invalid("完整文件 SHA-256 不符")
	}
	if _, e = staged.Seek(0, io.SeekStart); e != nil {
		return nil, e
	}
	if mime == "video/mp4" || mime == "video/webm" {
		if e = verifyVideo(ctx, staged, mime); e != nil {
			return nil, e
		}
		return os.ReadFile(staged.Name())
	}
	release, err := AcquireImageDecode(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	config, format, e := image.DecodeConfig(staged)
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
	if _, e = staged.Seek(0, io.SeekStart); e != nil {
		return nil, e
	}
	if _, _, e = image.Decode(staged); e != nil {
		return nil, invalid("图片完整解码失败")
	}
	return os.ReadFile(staged.Name())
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
func verifyVideo(ctx context.Context, staged *os.File, mime string) error {
	var header [16]byte
	n, _ := staged.ReadAt(header[:], 0)
	b := header[:n]
	// Verify container signature before invoking a fixed local parser.
	if mime == "video/mp4" && (len(b) < 12 || string(b[4:8]) != "ftyp") {
		return invalid("视频不是 MP4 容器")
	}
	if mime == "video/webm" && (len(b) < 4 || !bytes.Equal(b[:4], []byte{0x1a, 0x45, 0xdf, 0xa3})) {
		return invalid("视频不是 WebM 容器")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	format := "mov"
	if mime == "video/webm" {
		format = "matroska"
	}
	args := []string{"-v", "error", "-protocol_whitelist", "pipe", "-f", format}
	if mime == "video/mp4" {
		args = append(args, "-enable_drefs", "0")
	}
	args = append(args, "-show_entries", "format=format_name:stream=codec_type,width,height", "-of", "json", "-i", "pipe:0")
	cmd := exec.CommandContext(ctx, "/usr/bin/ffprobe", args...)
	if _, e := staged.Seek(0, io.SeekStart); e != nil {
		return e
	}
	cmd.Stdin = staged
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
		Format struct {
			Name string `json:"format_name"`
		} `json:"format"`
		Streams []struct {
			Type   string `json:"codec_type"`
			Width  int    `json:"width"`
			Height int    `json:"height"`
		} `json:"streams"`
	}
	if json.Unmarshal(out.Bytes(), &probe) != nil {
		return invalid("视频探测结果无效")
	}
	if mime == "video/mp4" && !strings.Contains(probe.Format.Name, "mp4") {
		return invalid("视频容器与 MIME 不符")
	}
	if mime == "video/webm" && !strings.Contains(probe.Format.Name, "webm") {
		return invalid("视频容器与 MIME 不符")
	}
	for _, s := range probe.Streams {
		if s.Type == "video" && s.Width > 0 && s.Height > 0 {
			return nil
		}
	}
	return invalid("文件没有有效视频流")
}
