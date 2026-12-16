package llm

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
)

func TestMockRegistry_RegisterLookupUnregister(t *testing.T) {
	const modelName = "registry-test-basic"
	mock := NewMockModelProvider()
	mock.SetCallExpectation(Response{Content: "hello from registry"}, nil)

	RegisterMockProvider(modelName, mock)
	t.Cleanup(func() { UnregisterMockProvider(modelName) })

	got, ok := LookupMockProvider(modelName)
	if !ok {
		t.Fatalf("expected LookupMockProvider(%q) to succeed", modelName)
	}
	if got != mock {
		t.Fatalf("expected LookupMockProvider(%q) to return registered provider", modelName)
	}

	resp, err := got.Call(context.Background(), Prompt{User: "hi"})
	if err != nil {
		t.Fatalf("Call() returned unexpected error: %v", err)
	}
	if resp.Content != "hello from registry" {
		t.Fatalf("expected content %q, got %q", "hello from registry", resp.Content)
	}

	UnregisterMockProvider(modelName)
	if _, ok := LookupMockProvider(modelName); ok {
		t.Fatalf("expected LookupMockProvider(%q) to return false after unregister", modelName)
	}

	runtime.KeepAlive(mock)
}

func TestMockRegistry_IgnoresEmptyNameAndNilProvider(t *testing.T) {
	var nilProvider *MockModelProvider
	RegisterMockProvider("", NewMockModelProvider())
	RegisterMockProvider("nil-provider-test", nilProvider)

	if _, ok := LookupMockProvider(""); ok {
		t.Fatal("expected empty model lookup to return false")
	}
	if _, ok := LookupMockProvider("nil-provider-test"); ok {
		t.Fatal("expected nil provider registration to be ignored")
	}
	// Unregistering unknown or empty names should be a safe no-op.
	UnregisterMockProvider("")
	UnregisterMockProvider("does-not-exist")
}

func TestMockRegistry_ReplaceExistingRegistration(t *testing.T) {
	const modelName = "registry-test-replace"
	first := NewMockModelProvider()
	first.SetCallExpectation(Response{Content: "first"}, nil)
	second := NewMockModelProvider()
	second.SetCallExpectation(Response{Content: "second"}, nil)

	RegisterMockProvider(modelName, first)
	RegisterMockProvider(modelName, second)
	t.Cleanup(func() { UnregisterMockProvider(modelName) })

	got, ok := LookupMockProvider(modelName)
	if !ok {
		t.Fatalf("expected LookupMockProvider(%q) to succeed", modelName)
	}
	if got != second {
		t.Fatalf("expected LookupMockProvider(%q) to return replacement provider", modelName)
	}

	runtime.KeepAlive(first)
	runtime.KeepAlive(second)
}

func TestMockRegistry_FactoryIntegrationAndFallback(t *testing.T) {
	factory := NewProviderFactory()

	const modelName = "registry-test-factory"
	registered := NewMockModelProvider()
	registered.SetCallExpectation(Response{Content: "custom scripted response"}, nil)

	RegisterMockProvider(modelName, registered)
	t.Cleanup(func() { UnregisterMockProvider(modelName) })

	provider, err := factory.CreateProvider(ProviderConfig{
		Type:  ProviderTypeMock,
		Model: modelName,
	})
	if err != nil {
		t.Fatalf("CreateProvider() returned unexpected error: %v", err)
	}
	if provider != registered {
		t.Fatal("expected factory to return registered mock provider")
	}

	resp, err := provider.Call(context.Background(), Prompt{User: "ping"})
	if err != nil {
		t.Fatalf("Call() returned unexpected error: %v", err)
	}
	if resp.Content != "custom scripted response" {
		t.Fatalf("expected %q, got %q", "custom scripted response", resp.Content)
	}

	// Unregistered model names must fall back to MockAdapter.
	fallback, err := factory.CreateProvider(ProviderConfig{
		Type:  ProviderTypeMock,
		Model: "unregistered-mock-model",
	})
	if err != nil {
		t.Fatalf("CreateProvider() fallback returned unexpected error: %v", err)
	}
	if _, ok := fallback.(*MockAdapter); !ok {
		t.Fatalf("expected *MockAdapter fallback, got %T", fallback)
	}

	fallbackResp, err := fallback.Call(context.Background(), Prompt{User: "ping"})
	if err != nil {
		t.Fatalf("fallback Call() returned unexpected error: %v", err)
	}
	if fallbackResp.Content != "Mock response to: ping" {
		t.Fatalf("unexpected fallback content: %q", fallbackResp.Content)
	}

	runtime.KeepAlive(registered)
}

func TestMockRegistry_ConcurrentAccess(t *testing.T) {
	const workers = 16
	const iterations = 50

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				name := fmt.Sprintf("registry-concurrent-%d-%d", workerID, i%5)
				mock := NewMockModelProvider()
				mock.SetCallExpectation(Response{Content: name}, nil)

				RegisterMockProvider(name, mock)
				if got, ok := LookupMockProvider(name); ok {
					_, _ = got.Call(context.Background(), Prompt{User: "hello"})
				}
				UnregisterMockProvider(name)
				runtime.KeepAlive(mock)
			}
		}(w)
	}
	wg.Wait()
}
