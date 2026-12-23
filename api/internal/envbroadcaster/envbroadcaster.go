// Package envbroadcaster fans out per-environment change wakeups to active
// Subscribe streams in memory.
package envbroadcaster

import "sync"

// EnvBroadcaster tracks channels waiting for changes to an environment and
// wakes them without blocking when changes arrive.
type EnvBroadcaster struct {
	subscribers map[string]map[chan struct{}]struct{}
	mux         sync.Mutex
}

// New returns an empty EnvBroadcaster ready for concurrent use.
func New() *EnvBroadcaster {
	return &EnvBroadcaster{
		subscribers: make(map[string]map[chan struct{}]struct{}),
		mux:         sync.Mutex{},
	}
}

// notifyLocked wakes every subscriber registered for envID without blocking.
// Callers must hold e.mux.
func (e *EnvBroadcaster) notifyLocked(envID string) {
	for sub := range e.subscribers[envID] {
		select {
		case sub <- struct{}{}:
		default:
		}
	}
}

// NotifyAll wakes every subscriber across all environments.
func (e *EnvBroadcaster) NotifyAll() {
	e.mux.Lock()
	defer e.mux.Unlock()
	for envID := range e.subscribers {
		e.notifyLocked(envID)
	}
}

// Notify wakes every subscriber registered for envID without blocking if a
// subscriber already has a pending wakeup.
func (e *EnvBroadcaster) Notify(envID string) {
	e.mux.Lock()
	defer e.mux.Unlock()
	e.notifyLocked(envID)
}

// Subscribe registers channel to receive wakeups for envID.
func (e *EnvBroadcaster) Subscribe(envID string, channel chan struct{}) {
	e.mux.Lock()
	defer e.mux.Unlock()
	if e.subscribers[envID] == nil {
		e.subscribers[envID] = map[chan struct{}]struct{}{}
	}
	e.subscribers[envID][channel] = struct{}{}
}

// Unsubscribe removes channel from envID's subscribers and cleans up the
// environment's entry once no subscribers remain.
func (e *EnvBroadcaster) Unsubscribe(envID string, channel chan struct{}) {
	e.mux.Lock()
	defer e.mux.Unlock()
	delete(e.subscribers[envID], channel)
	if len(e.subscribers[envID]) == 0 {
		delete(e.subscribers, envID)
	}
}
