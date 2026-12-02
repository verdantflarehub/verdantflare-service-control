package assetmedia

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// This test runs only in the controlled candidate image; never starts local containers.
func TestAssetRuntimeVideoProbe(t *testing.T) {
	if os.Getenv("CONTROL_ASSET_RUNTIME_TEST") != "1" {
		t.Skip("candidate runtime only")
	}
	for _, format := range []string{"mp4", "webm"} {
		t.Run(format, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "generated."+format)
			args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x64:rate=5", "-threads", "1"}
			mime := "video/mp4"
			if format == "mp4" {
				args = append(args, "-c:v", "libx264", "-pix_fmt", "yuv420p")
			} else {
				mime = "video/webm"
				args = append(args, "-c:v", "libvpx-vp9")
			}
			args = append(args, path)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if out, e := exec.CommandContext(ctx, "/usr/bin/ffmpeg", args...).CombinedOutput(); e != nil {
				t.Fatalf("generate CPU-only fixture: %v %s", e, out)
			}
			b, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			h := sha256.Sum256(b)
			if _, e = Verify(ctx, bytes.NewReader(b), mime, int64(len(b)), hex.EncodeToString(h[:])); e != nil {
				t.Fatal(e)
			}
			truncated := b[:12]
			h = sha256.Sum256(truncated)
			if _, e = Verify(ctx, bytes.NewReader(truncated), mime, int64(len(truncated)), hex.EncodeToString(h[:])); e == nil {
				t.Fatal("truncated video accepted")
			}
		})
	}
}
