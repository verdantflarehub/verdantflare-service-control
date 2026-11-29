package main

import (
	"context"
	"testing"

	"github.com/verdantflarehub/verdantflare-service-control/internal/skillrelease"
)

func TestBoundaryFixturesPreserveApprovedLimits(t *testing.T) {
	for _, mode := range []string{"small", "outer", "expanded"} {
		t.Run(mode, func(t *testing.T) {
			f, err := buildFixture("0.0.1-test", mode)
			if err != nil {
				t.Fatal(err)
			}
			input, err := skillrelease.ParseHandoffInputContext(context.Background(), f.archive)
			count := 4
			if mode == "outer" {
				count = 5
			}
			if err != nil || len(input.Files) != count || input.ArchiveSHA256 != f.digest {
				t.Fatalf("fixture invalid: %v", err)
			}
			if mode == "outer" && (len(f.archive) != 32<<20 || f.packageSize != 16<<20) {
				t.Fatal("maximal boundary drift")
			}
			if mode == "outer" {
				var size int64
				for _, file := range input.Files {
					if file.Kind == "package" {
						size += file.Size
					}
				}
				if size < 31<<20 {
					t.Fatal("boundary bytes must be parsed and persisted")
				}
			}
		})
	}
}
