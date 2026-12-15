package gitops

import (
	"context"
	"sync"
)

const discoveryGlobalLimit = 32
const discoveryHostLimit = 4

// Discovery sockets are bounded across clients; idle host entries are removed.
var discoveryConnections = newProbeLimiter(discoveryGlobalLimit, discoveryHostLimit)

type hostProbeSlots struct {
	slots chan struct{}
	users int
}

type probeLimiter struct {
	global    chan struct{}
	hostLimit int
	mu        sync.Mutex
	hosts     map[string]*hostProbeSlots
}

func newProbeLimiter(global, perHost int) *probeLimiter {
	return &probeLimiter{global: make(chan struct{}, global), hostLimit: perHost, hosts: make(map[string]*hostProbeSlots)}
}

func (limiter *probeLimiter) acquire(ctx context.Context, host string) (func(), error) {
	host = normalizeHost(host)
	limiter.mu.Lock()
	entry := limiter.hosts[host]
	if entry == nil {
		entry = &hostProbeSlots{slots: make(chan struct{}, limiter.hostLimit)}
		limiter.hosts[host] = entry
	}
	entry.users++
	limiter.mu.Unlock()
	forget := func() {
		limiter.mu.Lock()
		defer limiter.mu.Unlock()
		entry.users--
		if entry.users == 0 {
			delete(limiter.hosts, host)
		}
	}
	select {
	case entry.slots <- struct{}{}:
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
	select {
	case limiter.global <- struct{}{}:
	case <-ctx.Done():
		<-entry.slots
		forget()
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() { once.Do(func() { <-limiter.global; <-entry.slots; forget() }) }, nil
}
