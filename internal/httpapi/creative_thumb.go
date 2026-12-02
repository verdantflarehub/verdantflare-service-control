package httpapi

import (
	"bytes"
	"context"
	"github.com/verdantflarehub/verdantflare-service-control/internal/assetmedia"
	_ "golang.org/x/image/webp"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

type thumbCacheEntry struct {
	mime string
	data []byte
	etag string
}

var (
	thumbMu         sync.RWMutex
	thumbCache      = make(map[string]thumbCacheEntry, 128)
	thumbOrder      = make([]string, 0, 128)
	thumbDiskDir    = filepath.Join(os.TempDir(), "vf-thumb-cache")
	thumbDiskDirOnce sync.Once
	thumbDiskWrites atomic.Int64
)

const maxThumbEntries = 128
const maxThumbBytes = 6 << 20
const maxThumbDiskFiles = 1500

func sanitizeThumbHex(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) < 8 || len(raw) > 128 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return ""
		}
	}
	return strings.ToLower(raw)
}

func creativeMediaDir() string {
	return strings.TrimSpace(os.Getenv("CONTROL_MEDIA_DIR"))
}

func mediaBlobRelPath(sha256Hex string) string {
	clean := sanitizeThumbHex(sha256Hex)
	if clean == "" {
		return ""
	}
	return "blobs/" + clean[:2] + "/" + clean
}

func mediaThumbRelPath(sha256Hex string, maxWidth int) string {
	clean := sanitizeThumbHex(sha256Hex)
	if clean == "" {
		return ""
	}
	return "thumbs/" + clean[:2] + "/" + clean + "_w" + strconv.Itoa(maxWidth) + ".jpg"
}

func mediaBlobExists(sha256Hex string) (absPath, relPath string, ok bool) {
	base := creativeMediaDir()
	if base == "" {
		return "", "", false
	}
	rel := mediaBlobRelPath(sha256Hex)
	if rel == "" {
		return "", "", false
	}
	abs := filepath.Join(base, filepath.FromSlash(rel))
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return "", "", false
	}
	return abs, rel, true
}

func mediaThumbExists(sha256Hex string, maxWidth int) (absPath, relPath string, ok bool) {
	base := creativeMediaDir()
	if base == "" {
		return "", "", false
	}
	rel := mediaThumbRelPath(sha256Hex, maxWidth)
	if rel == "" {
		return "", "", false
	}
	abs := filepath.Join(base, filepath.FromSlash(rel))
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return "", "", false
	}
	return abs, rel, true
}

func writeMediaBlobToDisk(sha256Hex string, data []byte) {
	base := creativeMediaDir()
	if base == "" || len(data) == 0 {
		return
	}
	rel := mediaBlobRelPath(sha256Hex)
	if rel == "" {
		return
	}
	abs := filepath.Join(base, filepath.FromSlash(rel))
	if info, err := os.Stat(abs); err == nil && !info.IsDir() && info.Size() > 0 {
		return
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return
	}
	tmp := abs + ".tmp." + strconv.FormatInt(thumbDiskWrites.Add(1), 10)
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
	}
}

func thumbDiskPath(sha256Hex string, maxWidth int) string {
	clean := sanitizeThumbHex(sha256Hex)
	if clean == "" {
		return ""
	}
	if base := creativeMediaDir(); base != "" {
		return filepath.Join(base, "thumbs", clean[:2], clean+"_w"+strconv.Itoa(maxWidth)+".jpg")
	}
	return filepath.Join(thumbDiskDir, clean+"_w"+strconv.Itoa(maxWidth)+".jpg")
}

func readThumbFromDisk(sha256Hex string, maxWidth int) ([]byte, bool) {
	p := thumbDiskPath(sha256Hex, maxWidth)
	if p == "" {
		return nil, false
	}
	data, err := os.ReadFile(p)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}

func writeThumbToDisk(sha256Hex string, maxWidth int, data []byte) {
	p := thumbDiskPath(sha256Hex, maxWidth)
	if p == "" || len(data) == 0 {
		return
	}
	if creativeMediaDir() != "" {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
	} else {
		thumbDiskDirOnce.Do(func() {
			_ = os.MkdirAll(thumbDiskDir, 0o755)
		})
	}
	tmp := p + ".tmp." + strconv.FormatInt(thumbDiskWrites.Add(1), 10)
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return
	}
	// Periodically prune oldest files only for /tmp fallback cache
	if creativeMediaDir() == "" && thumbDiskWrites.Load()%200 == 0 {
		go pruneThumbDiskCache()
	}
}

func pruneThumbDiskCache() {
	entries, err := os.ReadDir(thumbDiskDir)
	if err != nil || len(entries) <= maxThumbDiskFiles {
		return
	}
	type fileInfo struct {
		name  string
		mtime int64
	}
	files := make([]fileInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jpg") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{name: e.Name(), mtime: info.ModTime().UnixNano()})
	}
	if len(files) <= maxThumbDiskFiles {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mtime < files[j].mtime })
	toRemove := len(files) - (maxThumbDiskFiles * 4 / 5)
	for i := 0; i < toRemove && i < len(files); i++ {
		_ = os.Remove(filepath.Join(thumbDiskDir, files[i].name))
	}
}

func storeThumbInMemory(key string, entry thumbCacheEntry) {
	thumbMu.Lock()
	defer thumbMu.Unlock()
	if _, exists := thumbCache[key]; !exists {
		cachedBytes := 0
		for _, v := range thumbCache {
			cachedBytes += len(v.data)
		}
		for len(thumbOrder) > 0 && (len(thumbOrder) >= maxThumbEntries || cachedBytes+len(entry.data) > maxThumbBytes) {
			evict := thumbOrder[0]
			thumbOrder = thumbOrder[1:]
			cachedBytes -= len(thumbCache[evict].data)
			delete(thumbCache, evict)
		}
		thumbOrder = append(thumbOrder, key)
	}
	if len(entry.data) <= maxThumbBytes {
		thumbCache[key] = entry
	}
}

func parseRequestedWidth(raw string) int {
	if raw == "" {
		return 0
	}
	w, err := strconv.Atoi(raw)
	if err != nil || w <= 0 {
		return 0
	}
	if w < 120 {
		return 120
	}
	if w > 1200 {
		return 1200
	}
	return w
}

// buildThumbnailJPEG scales src image down to maxWidth using bilinear interpolation
// and encodes as JPEG (q=82). Cached in memory keyed by sha256 + width.
func buildThumbnailJPEG(sha256Hex, origMime string, origData []byte, maxWidth int) (mime string, data []byte, etag string) {
	return buildThumbnailJPEGContext(context.Background(), sha256Hex, origMime, origData, maxWidth)
}
func buildThumbnailJPEGContext(ctx context.Context, sha256Hex, origMime string, origData []byte, maxWidth int) (mime string, data []byte, etag string) {
	key := sha256Hex + ":w" + strconv.Itoa(maxWidth)
	etagVal := `"` + sha256Hex + `-w` + strconv.Itoa(maxWidth) + `"`

	thumbMu.RLock()
	if hit, ok := thumbCache[key]; ok {
		thumbMu.RUnlock()
		return hit.mime, hit.data, hit.etag
	}
	thumbMu.RUnlock()

	if diskBytes, ok := readThumbFromDisk(sha256Hex, maxWidth); ok {
		entry := thumbCacheEntry{
			mime: "image/jpeg",
			data: diskBytes,
			etag: etagVal,
		}
		storeThumbInMemory(key, entry)
		return entry.mime, entry.data, entry.etag
	}

	release, err := assetmedia.AcquireImageDecode(ctx)
	if err != nil {
		return origMime, origData, `"` + sha256Hex + `"`
	}
	defer release()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(origData))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 32_000_000 {
		return origMime, origData, `"` + sha256Hex + `"`
	}
	img, _, err := image.Decode(bytes.NewReader(origData))
	if err != nil {
		return origMime, origData, `"` + sha256Hex + `"`
	}
	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return origMime, origData, `"` + sha256Hex + `"`
	}

	var target image.Image = img
	if srcW > maxWidth {
		dstW := maxWidth
		dstH := int(float64(srcH) * float64(dstW) / float64(srcW))
		if dstH < 1 {
			dstH = 1
		}
		target = resizeBilinear(img, dstW, dstH)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, target, &jpeg.Options{Quality: 82}); err != nil || buf.Len() == 0 {
		return origMime, origData, `"` + sha256Hex + `"`
	}
	outBytes := buf.Bytes()
	// If original was already smaller JPEG, keep original
	if origMime == "image/jpeg" && len(origData) <= len(outBytes) {
		outBytes = origData
	}
	entry := thumbCacheEntry{
		mime: "image/jpeg",
		data: outBytes,
		etag: etagVal,
	}

	writeThumbToDisk(sha256Hex, maxWidth, outBytes)
	storeThumbInMemory(key, entry)

	return entry.mime, entry.data, entry.etag
}

func resizeBilinear(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)

	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		y0 := int(sy)
		if y0 < 0 {
			y0 = 0
		}
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		wy := sy - float64(y0)
		if wy < 0 {
			wy = 0
		}
		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			x0 := int(sx)
			if x0 < 0 {
				x0 = 0
			}
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			wx := sx - float64(x0)
			if wx < 0 {
				wx = 0
			}

			r00, g00, b00, a00 := src.At(sb.Min.X+x0, sb.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(sb.Min.X+x1, sb.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(sb.Min.X+x0, sb.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(sb.Min.X+x1, sb.Min.Y+y1).RGBA()

			w00 := (1 - wx) * (1 - wy)
			w10 := wx * (1 - wy)
			w01 := (1 - wx) * wy
			w11 := wx * wy

			r := uint8((float64(r00)*w00 + float64(r10)*w10 + float64(r01)*w01 + float64(r11)*w11) / 257.0)
			g := uint8((float64(g00)*w00 + float64(g10)*w10 + float64(g01)*w01 + float64(g11)*w11) / 257.0)
			bl := uint8((float64(b00)*w00 + float64(b10)*w10 + float64(b01)*w01 + float64(b11)*w11) / 257.0)
			a := uint8((float64(a00)*w00 + float64(a10)*w10 + float64(a01)*w01 + float64(a11)*w11) / 257.0)
			dst.SetRGBA(x, y, color.RGBA{R: r, G: g, B: bl, A: a})
		}
	}
	return dst
}
