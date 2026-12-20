package productplatform

import (
	"sync"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// Direct-mapped cache. A collision is a miss, never a permission decision.
type contactCache struct {
	mu    sync.RWMutex
	slots [512]contactEntry
}
type contactEntry struct {
	scope   wire.ActivationScope
	episode uuid.UUID
	until   time.Time
}

func (c *contactCache) lookup(scope wire.ActivationScope) uuid.UUID {
	c.mu.RLock()
	e := c.slots[uint64(scope.Account)%uint64(len(c.slots))]
	c.mu.RUnlock()
	if e.scope == scope && time.Now().Before(e.until) {
		return e.episode
	}
	return uuid.Nil
}

func (c *contactCache) remember(scope wire.ActivationScope, id uuid.UUID) {
	c.mu.Lock()
	c.slots[uint64(scope.Account)%uint64(len(c.slots))] = contactEntry{scope, id, time.Now().Add(time.Minute)}
	c.mu.Unlock()
}
