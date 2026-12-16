package llm

import (
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"
	"weak"
)

type mockCleanupKey struct {
	name string
	id   uint64
}

type mockRegistryEntry struct {
	id      uint64
	get     func() ModelProvider
	cleanup runtime.Cleanup
}

var (
	mockRegistryMu  sync.RWMutex
	mockRegistry    = make(map[string]mockRegistryEntry)
	mockRegistrySeq atomic.Uint64
)

// RegisterMockProvider registers a named mock ModelProvider in the process-wide
// test registry using a weak pointer and runtime cleanup so unclosed test
// providers do not leak across tests.
//
// Callers should still call UnregisterMockProvider (or Provider.Close / Bind(t))
// for deterministic cleanup. Registering an empty name or a nil provider is a no-op.
func RegisterMockProvider[T any, P interface {
	*T
	ModelProvider
}](name string, provider P) {
	if name == "" {
		return
	}
	ptr := (*T)(provider)
	if ptr == nil {
		return
	}

	wp := weak.Make(ptr)
	id := mockRegistrySeq.Add(1)

	var cleanup runtime.Cleanup
	var zero T
	if unsafe.Sizeof(zero) > 0 {
		cleanup = runtime.AddCleanup(ptr, unregisterMockProviderByID, mockCleanupKey{
			name: name,
			id:   id,
		})
	}

	entry := mockRegistryEntry{
		id: id,
		get: func() ModelProvider {
			v := wp.Value()
			if v == nil {
				return nil
			}
			return P(v)
		},
		cleanup: cleanup,
	}

	mockRegistryMu.Lock()
	if prev, ok := mockRegistry[name]; ok {
		prev.cleanup.Stop()
	}
	mockRegistry[name] = entry
	mockRegistryMu.Unlock()
	runtime.KeepAlive(ptr)
}

// LookupMockProvider retrieves a registered mock ModelProvider by name.
// It returns (nil, false) if no live provider is registered under name.
func LookupMockProvider(name string) (ModelProvider, bool) {
	if name == "" {
		return nil, false
	}

	mockRegistryMu.RLock()
	entry, ok := mockRegistry[name]
	mockRegistryMu.RUnlock()
	if !ok || entry.get == nil {
		return nil, false
	}

	provider := entry.get()
	if provider == nil {
		return nil, false
	}
	return provider, true
}

// UnregisterMockProvider removes a named mock ModelProvider from the registry
// and stops its associated runtime cleanup.
func UnregisterMockProvider(name string) {
	if name == "" {
		return
	}

	mockRegistryMu.Lock()
	if prev, ok := mockRegistry[name]; ok {
		prev.cleanup.Stop()
		delete(mockRegistry, name)
	}
	mockRegistryMu.Unlock()
}

func unregisterMockProviderByID(key mockCleanupKey) {
	mockRegistryMu.Lock()
	if entry, ok := mockRegistry[key.name]; ok && entry.id == key.id {
		delete(mockRegistry, key.name)
	}
	mockRegistryMu.Unlock()
}
