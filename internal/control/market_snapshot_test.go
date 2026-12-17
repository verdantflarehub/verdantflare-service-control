package control

import (
	"bytes"
	"context"
	"errors"
	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
	"testing"
)

type feedSource struct {
	store.Repository
	reader store.MarketReader
	calls  int
	err    error
}

func (f *feedSource) MarketSnapshot(context.Context) (store.MarketReader, error) {
	f.calls++
	return f.reader, f.err
}
func TestMarketSnapshot(t *testing.T) {
	ctx := context.Background()
	db := store.NewMemoryBootstrap()
	direct := &Service{repository: db}
	for _, station := range []bool{false, true} {
		src := &feedSource{reader: db}
		svc := &Service{repository: src}
		_, want, tag, e := direct.MarketAppsYAML(ctx, "org", station)
		if e != nil {
			t.Fatal(e)
		}
		_, got, gotTag, e := svc.MarketAppsYAML(ctx, "org", station)
		if e != nil || src.calls != 1 || !bytes.Equal(want, got) || tag != gotTag {
			t.Fatalf("feed mismatch, station=%v err=%v", station, e)
		}
		src.err = errors.New("read failed")
		if _, _, _, err := svc.MarketAppsYAML(ctx, "org", station); !errors.Is(err, src.err) {
			t.Fatal("lost read error")
		}
	}
}
