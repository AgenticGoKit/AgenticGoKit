# Testing Your Agents

The `github.com/agenticgokit/agenticgokit/v1beta/agenttest` package provides a public, zero-network testing kit for unit-testing `v1beta` agents, tool-calling loops, memory/RAG pipelines, streaming responses, and multi-agent workflows.

With `v1beta/agenttest` you can:

- Script deterministic single- and multi-turn LLM responses without API keys or network calls
- Assert prompts, system instructions, tool definitions, temperature, and token limits
- Test multi-step tool reasoning loops with fake tools that record calls and arguments
- Seed and inspect in-memory personal memory, knowledge documents, chat history, and workflow shared memory (without initializing chromem or embedders)
- Drain and assert streaming chunk sequences, ordering, text content, and mid-stream errors
- Inject fakes directly into your production `v1beta.NewBuilder` constructors

---

## Quick Start

```go
package myapp_test

import (
	"context"
	"testing"

	"github.com/agenticgokit/agenticgokit/v1beta/agenttest"
)

func TestWeatherAgent(t *testing.T) {
	weatherTool := agenttest.NewTool("get_weather", "Get current weather for a city").
		WithResult("28C, sunny")

	args := map[string]interface{}{"city": "Pune"}
	fake := agenttest.NewProvider().
		ExpectUserContains("weather").
		ExpectToolDefined("get_weather").
		RespondWithToolCall("get_weather", args).
		ThenRespond("It's sunny in Pune.")

	agent := agenttest.MustNewAgent(t, "weather-agent",
		agenttest.WithProvider(fake),
		agenttest.WithTools(weatherTool),
		agenttest.WithReasoning(true),
	)

	res, err := agent.Run(context.Background(), "What's the weather in Pune?")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Content != "It's sunny in Pune." {
		t.Fatalf("unexpected content: %q", res.Content)
	}

	weatherTool.AssertCalled(t, 1)
	weatherTool.AssertCalledWith(t, args)
	fake.AssertExpectations(t)
}
```

`agenttest.MustNewAgent` (and `agenttest.NewAgent`) automatically:

- Wires the scripted `Provider` onto `v1beta.NewBuilder`
- Binds provider cleanup to `t.Cleanup`
- Defaults to an isolated in-memory `agenttest.NewMemory()` so tests never touch disk or embedding services

---

## Scriptable Provider Turns & Expectations

`agenttest.NewProvider()` creates a thread-safe fake LLM provider that plays back scripted turns in order.

### Per-Turn Expectations

Attach expectations before finalizing a turn with `Respond*` / `ThenRespond*`:

- `ExpectUserContains(substr)` — user prompt contains `substr`
- `ExpectSystemContains(substr)` — system prompt contains `substr`
- `ExpectToolDefined(toolName)` — tool is exposed to the model on that turn
- `ExpectTemperature(temp)` — model temperature matches `temp`
- `ExpectMaxTokens(n)` — max tokens matches `n`
- `ExpectPrompt(func(call agenttest.RecordedCall) error)` — custom prompt/parameter check

### Turn Responses

- `Respond(text)` / `ThenRespond(text)` — return plain text
- `RespondWithToolCall(name, args)` / `ThenRespondWithToolCall(name, args)` — request a single tool call
- `RespondWithToolCalls(specs...)` — request multiple tool calls
- `RespondStream(chunks...)` / `ThenRespondStream(chunks...)` — emit explicit token chunks
- `RespondStreamError(err, chunksBefore...)` — emit optional chunks followed by a mid-stream error
- `RespondWithError(err)` / `ThenRespondWithError(err)` — fail the LLM call immediately
- `WithUsage(promptTokens, completionTokens)` — attach synthetic token usage stats
- `WithDefaultResponse(text)` — return a fallback response once scripted turns are exhausted

### Inspecting Calls & Verifying Expectations

```go
fake := agenttest.NewProvider().
	ExpectSystemContains("concise").
	ExpectTemperature(0.2).
	ExpectMaxTokens(256).
	Respond("Short answer.").
	WithUsage(15, 5)

agent := agenttest.MustNewAgent(t, "concise-agent",
	agenttest.WithProvider(fake),
	agenttest.WithSystemPrompt("Be concise."),
	agenttest.WithConfig(func(c *v1beta.Config) {
		c.LLM.Temperature = 0.2
		c.LLM.MaxTokens = 256
	}),
)

res, err := agent.Run(context.Background(), "Summarize Go.")
// ...
fake.AssertExpectations(t) // verifies all expectations passed AND all turns were consumed

calls := fake.Calls()       // all RecordedCall entries
last, ok := fake.LastCall() // most recent RecordedCall
```

If an expectation fails or a scripted turn was never consumed, `fake.AssertExpectations(t)` fails the test with every mismatch (you can also inspect `fake.ExpectationErrors()` directly).

---

## Tool-Call Reasoning Loops & Fake Tools

`agenttest.NewTool(name, description)` implements both `v1beta.Tool` and `v1beta.ToolWithSchema`.

```go
searchTool := agenttest.NewTool("search_docs", "Search internal documentation").
	WithSchema(map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"query": map[string]interface{}{"type": "string"},
		},
		"required": []string{"query"},
	}).
	WithResults("Result 1: Auth guide", "Result 2: Rate limits")
```

Supported tool response modes:

- `WithResult(content)` — always return a successful `ToolResult` with `content`
- `WithResults(values...)` — return values sequentially across calls (repeating the last value once exhausted)
- `WithError(err)` — return a Go execution error from `Execute`
- `WithToolError(message)` — return `&v1beta.ToolResult{Success: false, Error: message}, nil`
- `WithHandler(func(ctx, args) (*v1beta.ToolResult, error))` — compute results dynamically

Assertions & inspection:

- `tool.AssertCalled(t, count)`
- `tool.AssertCalledWith(t, expectedArgs)`
- `tool.Calls()`, `tool.CallCount()`, `tool.LastCall()`, `tool.Reset()`

> **Tip:** Enable multi-step tool synthesis with `agenttest.WithReasoning(true)` (or `v1beta.WithReasoning(true)` on `v1beta.NewBuilder`). Custom tools passed via `WithTools` / `v1beta.WithCustomTools` also override any globally registered internal tool with the same name.

---

## Fake Memory Inspection & Workflow Shared Memory

`agenttest.NewMemory()` implements `v1beta.Memory` with deterministic case-insensitive matching — no vector database or embedder needed.

```go
mem := agenttest.NewMemory().
	Seed("User lives in Pune").
	SeedDocument(v1beta.Document{
		Title:   "Travel Policy",
		Content: "Pune office trips require manager approval.",
		Source:  "travel.md",
	})

fake := agenttest.NewProvider().
	ExpectUserContains("User lives in Pune").
	ExpectUserContains("manager approval").
	Respond("Make sure to get manager approval for your Pune trip.")

agent := agenttest.MustNewAgent(t, "rag-agent",
	agenttest.WithProvider(fake),
	agenttest.WithMemory(mem),
)

_, err := agent.Run(context.Background(), "Planning a Pune trip")
if err != nil {
	t.Fatal(err)
}

mem.AssertQueried(t, "Planning a Pune trip")
mem.AssertStored(t, "Planning a Pune trip")
// Inspect detailed logs: mem.Stores(), mem.Queries(), mem.Messages(), mem.Documents()
// agent.Memory() == mem
```

### Workflow Shared Memory

Pass a fake `Memory` to workflows via `wf.SetMemory(sharedMem)` or directly on a context via `v1beta.WithWorkflowMemory(ctx, sharedMem)`:

```go
sharedMem := agenttest.NewMemory().Seed("Release freeze starts Friday")

wf, err := v1beta.NewParallelWorkflow(&v1beta.WorkflowConfig{Name: "checks"})
if err != nil {
	t.Fatal(err)
}
wf.SetMemory(sharedMem)
```

---

## Stream Assertions

Use `agenttest.CollectStream(t, stream)` (or `agenttest.DrainStream(stream)`) to consume a `v1beta.Stream` and assert its chunks and final result:

```go
fake := agenttest.NewProvider().
	RespondStream("Hello", ", ", "world", "!")

agent := agenttest.MustNewAgent(t, "streamer", agenttest.WithProvider(fake))

stream, err := agent.RunStream(context.Background(), "Say hello")
if err != nil {
	t.Fatal(err)
}

collected := agenttest.CollectStream(t, stream)
collected.AssertNoError(t)
collected.AssertTextContains(t, "Hello, world!")
collected.AssertTypes(t,
	v1beta.ChunkTypeDelta,
	v1beta.ChunkTypeDelta,
	v1beta.ChunkTypeDelta,
	v1beta.ChunkTypeDelta,
	v1beta.ChunkTypeDone,
)
collected.AssertEndsWithDone(t)
```

### Streaming Tool Calls

When `Provider` is scripted with `RespondWithToolCall`, `RunStream` emits the full tool lifecycle, which you can assert with subsequence ordering:

```go
collected := agenttest.CollectStream(t, stream)
collected.AssertNoError(t)
collected.AssertOrder(t,
	v1beta.ChunkTypeDelta,
	v1beta.ChunkTypeToolCall,
	v1beta.ChunkTypeToolRes,
	v1beta.ChunkTypeDone,
)
collected.AssertEndsWithDone(t)
```

---

## Testing Error Paths

Test error handling cleanly across all three layers:

```go
// 1. LLM call failure
fakeErr := agenttest.NewProvider().
	RespondWithError(errors.New("rate limit exceeded"))

// 2. Mid-stream failure after partial output
fakeStreamErr := agenttest.NewProvider().
	RespondStreamError(errors.New("connection reset"), "partial ", "text")

// 3. Memory store/query failures
failingMem := agenttest.NewMemory().
	FailStore(errors.New("storage unavailable")).
	FailQuery(errors.New("query timeout"))

// 4. Tool execution or structured tool errors
failingTool := agenttest.NewTool("fetch", "Fetch resource").
	WithError(errors.New("upstream timeout"))

validationTool := agenttest.NewTool("validate", "Validate input").
	WithToolError("missing required field: id")
```

---

## Injecting Fakes Into Production `v1beta.Builder` Constructors

If your application constructs agents through a factory function that accepts `v1beta` options or a `v1beta.Builder`, you can inject `agenttest` fakes directly without changing your production interfaces:

```go
func NewSupportAgent(
	llmProvider, llmModel string,
	memOpt v1beta.MemoryOption,
	toolOpts ...v1beta.ToolOption,
) (v1beta.Agent, error) {
	return v1beta.NewBuilder("support").
		WithLLM(llmProvider, llmModel).
		WithMemory(memOpt).
		WithTools(toolOpts...).
		Build()
}

func TestNewSupportAgent(t *testing.T) {
	fake := agenttest.NewProvider().Bind(t).
		ExpectUserContains("refund").
		Respond("Your refund is on the way.")
	mem := agenttest.NewMemory()
	tool := agenttest.NewTool("lookup_order", "Look up order").WithResult("paid")

	agent, err := NewSupportAgent(
		fake.ProviderName(),
		fake.ModelName(),
		mem.Option(),
		tool.Option(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Cleanup(context.Background()) })

	res, err := agent.Run(context.Background(), "Where is my refund?")
	if err != nil {
		t.Fatal(err)
	}
	if res.Content != "Your refund is on the way." {
		t.Fatalf("unexpected content: %q", res.Content)
	}
	fake.AssertExpectations(t)
}
```

You can also use `fake.Option()` with preset factories like `v1beta.NewChatAgent("bot", fake.Option())` or `fake.LLMConfig()` inside a `v1beta.Config` struct, and pass multiple tools with `agenttest.ToolsOption(tool1, tool2)` or `v1beta.WithCustomTools(...)`.
