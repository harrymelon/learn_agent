package process

import "sync"

var defaultSinkRegistry = struct {
	mu    sync.RWMutex
	sinks []Sink
}{}

func ConfigureDefaultSinks(sinks ...Sink) func() {
	defaultSinkRegistry.mu.Lock()
	previous := append([]Sink(nil), defaultSinkRegistry.sinks...)
	defaultSinkRegistry.sinks = append([]Sink(nil), sinks...)
	defaultSinkRegistry.mu.Unlock()

	return func() {
		defaultSinkRegistry.mu.Lock()
		current := defaultSinkRegistry.sinks
		defaultSinkRegistry.sinks = previous
		defaultSinkRegistry.mu.Unlock()

		for _, sink := range current {
			if closer, ok := sink.(closeSink); ok {
				_ = closer.Close()
			}
		}
	}
}

func DefaultSinks() []Sink {
	defaultSinkRegistry.mu.RLock()
	defer defaultSinkRegistry.mu.RUnlock()

	return append([]Sink(nil), defaultSinkRegistry.sinks...)
}
