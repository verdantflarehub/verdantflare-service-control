package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCreativeMediaQueuesGalleryReads(t *testing.T) {
	var active, peak atomic.Int32
	handler := (&Server{}).boundedCreativeMedia(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		time.Sleep(15 * time.Millisecond)
		w.WriteHeader(200)
	})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest("GET", "https://hub.example/image", nil))
			if w.Code != 200 {
				t.Errorf("gallery request HTTP%d", w.Code)
			}
		}()
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("unbounded media reads: %d", peak.Load())
	}
}
func TestCreativeMediaQueueHonorsCancellation(t *testing.T) {
	creativeMediaSlots <- struct{}{}
	creativeMediaSlots <- struct{}{}
	defer func() { <-creativeMediaSlots; <-creativeMediaSlots }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	(&Server{}).boundedCreativeMedia(func(http.ResponseWriter, *http.Request) { t.Error("canceled waiter entered database") })(w, httptest.NewRequest("GET", "https://hub.example/image", nil).WithContext(ctx))
	if w.Code != 429 {
		t.Fatalf("canceled queue HTTP%d", w.Code)
	}
}
