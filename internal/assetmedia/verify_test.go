package assetmedia

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"image"
	"image/png"
	"testing"
)

func TestVerifyUploadRejectsMismatches(t *testing.T) {
	var out bytes.Buffer
	_ = png.Encode(&out, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	data := out.Bytes()
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	for _, tc := range []struct {
		name, mime, digest string
		size               int64
		valid              bool
	}{
		{"complete", "image/png", digest, int64(len(data)), true},
		{"mime", "image/jpeg", digest, int64(len(data)), false},
		{"digest", "image/png", string(make([]byte, 64)), int64(len(data)), false},
		{"short", "image/png", digest, int64(len(data) + 1), false},
		{"oversize", "image/png", digest, domain.AssetMaxBytes + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, e := Verify(context.Background(), bytes.NewReader(data), tc.mime, tc.size, tc.digest)
			if (e == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, e)
			}
			if tc.valid && !bytes.Equal(got, data) {
				t.Fatal("verified bytes changed")
			}
		})
	}
}
func TestAllowedRoles(t *testing.T) {
	if Allowed("video/mp4", "cover") || Allowed("image/png", "video") || Allowed("image/svg+xml", "cover") {
		t.Fatal("unsafe type accepted")
	}
	if !Allowed("image/webp", "cover") || !Allowed("video/webm", "video") {
		t.Fatal("supported type rejected")
	}
}
