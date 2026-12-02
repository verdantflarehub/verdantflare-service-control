package httpapi

import (
	"context"
	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
	"net/http"
	"time"
)

// Slots cover the database BYTEA read through response completion.
var creativeMediaSlots = make(chan struct{}, 2)

func (s *Server) boundedCreativeMedia(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		setAssetMediaDeadline(w)
		ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		select {
		case creativeMediaSlots <- struct{}{}:
			defer func() { <-creativeMediaSlots }()
		case <-ctx.Done():
			s.writeError(w, r, domain.NewError(429, "asset_media_busy", "媒体读取繁忙，请稍后重试"))
			return
		}
		next(w, r)
	}
}
