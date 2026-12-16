package agenttest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/agenticgokit/agenticgokit/v1beta"
)

// AgentOption configures an agent created by NewAgent or MustNewAgent.
type AgentOption func(*agentOptions)

type agentOptions struct {
	provider        *Provider
	memory          v1beta.Memory
	tools           []v1beta.Tool
	systemPrompt    string
	systemPromptSet bool
	reasoning       bool
	reasoningSet    bool
	configMutators  []func(*v1beta.Config)
}

// WithProvider configures the scriptable fake LLM provider used by the agent.
func WithProvider(p *Provider) AgentOption {
	return func(o *agentOptions) {
		o.provider = p
	}
}

// WithMemory configures the v1beta.Memory instance used by the agent.
// If not specified, NewAgent defaults to an isolated in-memory agenttest.Memory
// so tests never initialize chromem on disk or network.
func WithMemory(mem v1beta.Memory) AgentOption {
	return func(o *agentOptions) {
		o.memory = mem
	}
}

// WithTools registers one or more tools directly on the agent.
func WithTools(tools ...v1beta.Tool) AgentOption {
	return func(o *agentOptions) {
		for _, tool := range tools {
			if tool != nil {
				o.tools = append(o.tools, tool)
			}
		}
	}
}

// WithSystemPrompt overrides the agent's system prompt.
func WithSystemPrompt(prompt string) AgentOption {
	return func(o *agentOptions) {
		o.systemPrompt = prompt
		o.systemPromptSet = true
	}
}

// WithReasoning enables or disables multi-step tool reasoning loops on the agent.
func WithReasoning(enabled bool) AgentOption {
	return func(o *agentOptions) {
		o.reasoning = enabled
		o.reasoningSet = true
	}
}

// WithConfig applies a customization callback to the agent's v1beta.Config
// before building. Any v1beta.Option (such as v1beta.WithAgentTimeout) can also
// be passed directly to WithConfig.
func WithConfig(fn func(*v1beta.Config)) AgentOption {
	return func(o *agentOptions) {
		if fn != nil {
			o.configMutators = append(o.configMutators, fn)
		}
	}
}

// NewAgent builds a real v1beta.Agent wired with test fakes via v1beta.NewBuilder.
//
// It binds provider cleanup to t.Cleanup (when t is non-nil) and defaults to a
// fresh agenttest.Memory so tests never touch disk, embedders, or network services.
func NewAgent(t testing.TB, name string, opts ...AgentOption) (v1beta.Agent, error) {
	if t != nil {
		t.Helper()
	}

	o := &agentOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}

	provider := o.provider
	if provider == nil {
		provider = NewProvider().WithDefaultResponse("ok")
	}
	if t != nil {
		provider.Bind(t)
	}

	mem := o.memory
	if mem == nil {
		mem = NewMemory()
	}

	cfg := v1beta.NewConfig(name)
	cfg.SystemPrompt = "You are a helpful assistant"
	cfg.LLM = provider.LLMConfig()
	if o.systemPromptSet {
		cfg.SystemPrompt = o.systemPrompt
	}

	cfg.Memory = &v1beta.MemoryConfig{
		Enabled:  true,
		Provider: "memory",
		Instance: mem,
		RAG: &v1beta.RAGConfig{
			MaxTokens:       2000,
			PersonalWeight:  0.3,
			KnowledgeWeight: 0.7,
			HistoryLimit:    10,
		},
	}

	if len(o.tools) > 0 || o.reasoningSet {
		cfg.Tools = &v1beta.ToolsConfig{
			Enabled:       true,
			MaxRetries:    3,
			Timeout:       30 * time.Second,
			MaxConcurrent: 5,
			CustomTools:   append([]v1beta.Tool(nil), o.tools...),
		}
		if o.reasoningSet {
			cfg.Tools.Reasoning = &v1beta.ReasoningConfig{
				Enabled:       o.reasoning,
				MaxIterations: 5,
			}
		}
	}

	for _, fn := range o.configMutators {
		fn(cfg)
	}

	agent, err := v1beta.NewBuilder(name).
		WithConfig(cfg).
		Build()
	if err != nil {
		return nil, err
	}

	if t != nil {
		t.Cleanup(func() {
			_ = agent.Cleanup(context.Background())
		})
	}
	return agent, nil
}

// MustNewAgent calls NewAgent and fails the test immediately if agent construction fails.
func MustNewAgent(t testing.TB, name string, opts ...AgentOption) v1beta.Agent {
	if t != nil {
		t.Helper()
	}
	agent, err := NewAgent(t, name, opts...)
	if err != nil {
		if t != nil {
			t.Fatalf("agenttest.MustNewAgent(%q): %v", name, err)
		}
		panic(fmt.Sprintf("agenttest.MustNewAgent(%q): %v", name, err))
	}
	return agent
}
