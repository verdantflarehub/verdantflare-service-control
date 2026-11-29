package control

import (
	"context"
	"sync"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/domain"
)

// SkillByteOperationTimeout bounds work and delivery below the gateway's 60 s.
const SkillByteOperationTimeout = 55 * time.Second

type skillByteScopeKey struct{}

// A response scope acquires lazily, after business authorization. One Service
// is shared by all Control HTTP listeners, including browser and MCP routes.
type skillByteScope struct {
	mu      sync.Mutex
	service *Service
	held    bool
	closed  bool
}

// WithSkillByteResponse keeps an admitted operation's lease through HTTP writes.
// Metadata-only requests create no lease. The caller must defer finish until
// after encoding/writing the response, including all error paths.
func (s *Service) WithSkillByteResponse(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(ctx, SkillByteOperationTimeout)
	scope := &skillByteScope{service: s}
	return context.WithValue(ctx, skillByteScopeKey{}, scope), func() {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		if scope.closed {
			return
		}
		scope.closed = true
		cancel()
		if scope.held {
			<-s.skillByteSlots
		}
	}
}

// beginSkillBytes must only be called AFTER authenticating the caller. It never
// queues: readers and writers use the same single byte-heavy-operation slot.
func (s *Service) beginSkillBytes(ctx context.Context) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	if scope, ok := ctx.Value(skillByteScopeKey{}).(*skillByteScope); ok && scope.service == s {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		if scope.closed {
			return ctx, nil, context.Canceled
		}
		if !scope.held {
			if err := s.takeSkillByteSlot(ctx); err != nil {
				return ctx, nil, err
			}
			scope.held = true
		}
		return ctx, func() {}, nil
	}
	ctx, finish := s.WithSkillByteResponse(ctx)
	if _, _, err := s.beginSkillBytes(ctx); err != nil {
		finish()
		return ctx, nil, err
	}
	return ctx, finish, nil
}

func (s *Service) takeSkillByteSlot(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.skillByteSlots <- struct{}{}:
		return nil
	default:
		return domain.NewError(429, "skill_release_busy", "另一个技能字节操作正在进行，请稍后重试")
	}
}
