package skillrelease

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestArchiveEntryLimit(t *testing.T) {
	files := make(map[string][]byte)
	for i := 0; i < 1024; i++ {
		files[fmt.Sprintf("input/%d.md", i)] = []byte("x")
	}
	if _, err := archiveEntries(makeZIP(t, files)); err != nil {
		t.Fatal(err)
	}
	files["extra.md"] = []byte("x")
	if _, err := archiveEntries(makeZIP(t, files)); err == nil {
		t.Fatal("accepted 1025 archive entries")
	}
}

func TestVersionSourceCountLimit(t *testing.T) {
	for _, count := range []int{512, 1024, 1025} {
		raw := versionFixture(t, func(c *versionManifest, files map[string][]byte) {
			const path = "candidate/source-lock.json"
			var lock map[string]any
			if err := json.Unmarshal(files[path], &lock); err != nil {
				t.Fatal(err)
			}
			sources := lock["files"].(map[string]any)
			for i := len(sources); i < count; i++ {
				sources[fmt.Sprintf("skills/vf-test/%d.md", i)] = map[string]any{"sha256": hash([]byte("x")), "size": 1}
			}
			files[path] = mustJSON(t, lock)
			c.SourceLockSHA256 = hash(files[path])
		})
		_, err := ParseHandoffInput(raw)
		if count <= 1024 && err != nil {
			t.Errorf("%d sources: %v", count, err)
		}
		if count > 1024 && (err == nil || err.Error() != "skill v4: invalid source file count") {
			t.Errorf("%d sources: expected count rejection, got %v", count, err)
		}
	}
}

func TestInputParsingHonorsCanceledContext(t *testing.T) {
	data := selectedArchive(t, "vf.skills.handoff/v3", []string{"verdantflare-artifact"}, nil, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ParseHandoffInputContext(ctx, data); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled parse: %v", err)
	}
	entries, err := archiveEntries(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readEntryContext(ctx, entries, "candidate/release-manifest.json"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled entry: %v", err)
	}
	reader := entryContextReader{ctx: ctx, Reader: bytes.NewReader(data)}
	if _, err := reader.Read(make([]byte, 8)); !errors.Is(err, context.Canceled) {
		t.Fatalf("decompression read ignored cancellation: %v", err)
	}
}

type cancelDuringParse struct {
	context.Context
	cancel context.CancelFunc
	checks int
	at     int
}

func (c *cancelDuringParse) Err() error {
	c.checks++
	if c.checks == c.at {
		c.cancel()
	}
	return c.Context.Err()
}

func TestInputParsingPreservesMidOperationCancellation(t *testing.T) {
	data := selectedArchive(t, "vf.skills.handoff/v3", []string{"verdantflare-artifact"}, nil, true)
	for _, at := range []int{3, 8, 15, 25} {
		base, cancel := context.WithCancel(context.Background())
		ctx := &cancelDuringParse{Context: base, cancel: cancel, at: at}
		input, err := ParseHandoffInputContext(ctx, data)
		cancel()
		if ctx.checks < at || !errors.Is(err, context.Canceled) || len(input.Files) != 0 {
			t.Fatalf("mid-parse cancellation at %d: checks=%d files=%d err=%v", at, ctx.checks, len(input.Files), err)
		}
	}
}

func TestExactSizeEntryReaderKeepsLimitsAndCRC(t *testing.T) {
	if maxArchiveBytes != 32<<20 || maxEntries != 1024 || maxEntryBytes != 16<<20 || maxTotalBytes != 64<<20 {
		t.Fatal("approved resource limits changed")
	}
	content := bytes.Repeat([]byte("x"), maxEntryBytes)
	entries, err := archiveEntries(makeZIP(t, map[string][]byte{"max.txt": content, "empty.txt": {}}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := readEntry(entries, "max.txt")
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("maximal bounded entry failed: %v", err)
	}
	got, err = readEntry(entries, "empty.txt")
	if err != nil || len(got) != 0 {
		t.Fatalf("empty entry failed: %v", err)
	}
	if _, err := readEntry(map[string]*zip.File{"huge": {FileHeader: zip.FileHeader{UncompressedSize64: maxEntryBytes + 1}}}, "huge"); err == nil {
		t.Fatal("reader accepted oversized declared entry")
	}
	// EOF must still be consumed: zip's checksum error can arrive only after
	// the declared number of bytes has already been delivered.
	entries["max.txt"].CRC32++
	if _, err := readEntry(entries, "max.txt"); err == nil {
		t.Fatal("exact-size reader skipped final CRC check")
	}
}
