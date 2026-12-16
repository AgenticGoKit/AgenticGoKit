package agenttest_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenticgokit/agenticgokit/v1beta"
	"github.com/agenticgokit/agenticgokit/v1beta/agenttest"
)

func TestWeatherToolLoop_IssueExample(t *testing.T) {
	weatherTool := agenttest.NewTool("get_weather", "Look up weather for a city").
		WithSchema(map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"city": map[string]interface{}{"type": "string"},
			},
			"required": []string{"city"},
		}).
		WithResult("28C, sunny")

	args := map[string]interface{}{"city": "Pune"}
	fake := agenttest.NewProvider().
		ExpectUserContains("weather").
		ExpectToolDefined("get_weather").
		RespondWithToolCall("get_weather", args).
		WithUsage(20, 10).
		ThenRespond("It's sunny in Pune.")

	agent := agenttest.MustNewAgent(t, "weather-agent",
		agenttest.WithProvider(fake),
		agenttest.WithTools(weatherTool),
		agenttest.WithReasoning(true),
	)

	res, err := agent.Run(context.Background(), "What's the weather in Pune?")
	if err != nil {
		t.Fatalf("agent.Run failed: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected successful result, got error=%q", res.Error)
	}
	if res.Content != "It's sunny in Pune." {
		t.Fatalf("expected content %q, got %q", "It's sunny in Pune.", res.Content)
	}
	if len(res.ToolsCalled) != 1 || res.ToolsCalled[0] != "get_weather" {
		t.Fatalf("expected ToolsCalled=[get_weather], got %v", res.ToolsCalled)
	}
	if res.TokensUsed != 30 {
		t.Fatalf("expected TokensUsed=30, got %d", res.TokensUsed)
	}

	weatherTool.AssertCalled(t, 1)
	weatherTool.AssertCalledWith(t, map[string]interface{}{"city": "Pune"})
	fake.AssertExpectations(t)

	if fake.CallCount() != 2 {
		t.Fatalf("expected 2 LLM calls, got %d", fake.CallCount())
	}
	last, ok := fake.LastCall()
	if !ok {
		t.Fatal("expected LastCall to return ok=true")
	}
	if !strings.Contains(last.User, "28C, sunny") {
		t.Fatalf("expected second LLM call to include tool result, got %q", last.User)
	}
}

func TestBuilderAndConfigIntegration(t *testing.T) {
	fake := agenttest.NewProvider().Bind(t).
		ExpectUserContains("hello").
		Respond("world")
	mem := agenttest.NewMemory()
	tool := agenttest.NewTool("ping", "Ping tool").WithResult("pong")

	cfg := v1beta.NewConfig("builder-agent",
		fake.Option(),
		v1beta.WithSystemPrompt("You are concise."),
		v1beta.WithAgentTimeout(15*time.Second),
	)
	cfg.Memory = &v1beta.MemoryConfig{
		Enabled:  true,
		Instance: mem,
	}
	cfg.Tools = &v1beta.ToolsConfig{
		Enabled:     true,
		CustomTools: []v1beta.Tool{tool},
	}

	if err := v1beta.ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig failed for config with injected fakes: %v", err)
	}

	clonedCfg := v1beta.CloneConfig(cfg)
	if clonedCfg.Memory == nil || clonedCfg.Memory.Instance != mem {
		t.Fatal("CloneConfig did not preserve Memory.Instance")
	}
	if clonedCfg.Tools == nil || len(clonedCfg.Tools.CustomTools) != 1 || clonedCfg.Tools.CustomTools[0].Name() != "ping" {
		t.Fatal("CloneConfig did not copy Tools.CustomTools")
	}

	baseBuilder := v1beta.NewBuilder("direct-builder").
		WithLLM(fake.ProviderName(), fake.ModelName()).
		WithMemory(mem.Option()).
		WithTools(tool.Option())

	clonedBuilder := baseBuilder.Clone()
	agent, err := clonedBuilder.Build()
	if err != nil {
		t.Fatalf("clonedBuilder.Build() failed: %v", err)
	}
	t.Cleanup(func() { _ = agent.Cleanup(context.Background()) })

	res, err := agent.Run(context.Background(), "hello there")
	if err != nil {
		t.Fatalf("agent.Run failed: %v", err)
	}
	if res.Content != "world" {
		t.Fatalf("expected %q, got %q", "world", res.Content)
	}
	if agent.Memory() != mem {
		t.Fatal("expected agent.Memory() to return injected memory instance directly")
	}
	fake.AssertExpectations(t)
}

func TestProviderExpectations_PositiveAndNegative(t *testing.T) {
	t.Run("positive prompt and parameter expectations", func(t *testing.T) {
		calc := agenttest.NewTool("calc", "Calculator").
			WithSchema(map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"expr": map[string]interface{}{"type": "string"},
				},
			}).
			WithResult("42")

		fake := agenttest.NewProvider().
			ExpectSystemContains("precise assistant").
			ExpectUserContains("meaning").
			ExpectToolDefined("calc").
			ExpectTemperature(0.25).
			ExpectMaxTokens(512).
			ExpectPrompt(func(call agenttest.RecordedCall) error {
				if call.Streaming {
					return errors.New("expected non-streaming call")
				}
				if call.ToolSchemas["calc"] == nil {
					return errors.New("expected calc schema to be present")
				}
				return nil
			}).
			Respond("42")

		agent := agenttest.MustNewAgent(t, "expect-agent",
			agenttest.WithProvider(fake),
			agenttest.WithTools(calc),
			agenttest.WithSystemPrompt("You are a precise assistant."),
			agenttest.WithConfig(func(c *v1beta.Config) {
				c.LLM.Temperature = 0.25
				c.LLM.MaxTokens = 512
			}),
		)

		res, err := agent.Run(context.Background(), "What is the meaning?")
		if err != nil {
			t.Fatalf("agent.Run failed: %v", err)
		}
		if res.Content != "42" {
			t.Fatalf("expected %q, got %q", "42", res.Content)
		}
		fake.AssertExpectations(t)
	})

	t.Run("negative failed expectations and unconsumed turns", func(t *testing.T) {
		fake := agenttest.NewProvider().
			ExpectUserContains("expected-keyword").
			ExpectSystemContains("expected-system").
			ExpectTemperature(0.9).
			ExpectMaxTokens(999).
			ExpectToolDefined("missing_tool").
			ExpectPrompt(func(call agenttest.RecordedCall) error {
				return errors.New("custom check failed")
			}).
			Respond("first").
			ThenRespond("second-never-called")

		agent := agenttest.MustNewAgent(t, "neg-agent",
			agenttest.WithProvider(fake),
			agenttest.WithSystemPrompt("actual system"),
			agenttest.WithConfig(func(c *v1beta.Config) {
				c.LLM.Temperature = 0.2
				c.LLM.MaxTokens = 100
			}),
		)

		if _, err := agent.Run(context.Background(), "unrelated input"); err != nil {
			t.Fatalf("unexpected Run error: %v", err)
		}

		errs := fake.ExpectationErrors()
		if len(errs) < 7 {
			t.Fatalf("expected at least 7 expectation errors (6 checks + 1 unconsumed turn), got %d: %v", len(errs), errs)
		}
		joined := strings.Join(errs, "\n")
		for _, want := range []string{
			"expected-keyword",
			"expected-system",
			"temperature",
			"max_tokens",
			"missing_tool",
			"custom check failed",
			"unconsumed scripted turns",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("expected ExpectationErrors to mention %q, got:\n%s", want, joined)
			}
		}
	})

	t.Run("unexpected extra call and default response and reset", func(t *testing.T) {
		fake := agenttest.NewProvider().Respond("only-once")
		agent := agenttest.MustNewAgent(t, "extra-call-agent", agenttest.WithProvider(fake))

		if _, err := agent.Run(context.Background(), "first"); err != nil {
			t.Fatalf("first Run failed: %v", err)
		}
		if _, err := agent.Run(context.Background(), "second"); err == nil {
			t.Fatal("expected error on unscripted second call")
		}
		errs := fake.ExpectationErrors()
		if len(errs) == 0 || !strings.Contains(errs[0], "unexpected LLM call") {
			t.Fatalf("expected unexpected LLM call error, got %v", errs)
		}

		// Reset clears prior turns and errors, allowing re-scripting with WithDefaultResponse.
		fake.Reset().WithDefaultResponse("fallback")
		res, err := agent.Run(context.Background(), "after reset")
		if err != nil {
			t.Fatalf("Run after Reset failed: %v", err)
		}
		if res.Content != "fallback" {
			t.Fatalf("expected %q, got %q", "fallback", res.Content)
		}
		fake.AssertExpectations(t)
	})

	t.Run("scripted error turn", func(t *testing.T) {
		boom := errors.New("upstream 503")
		fake := agenttest.NewProvider().
			RespondWithError(boom).
			ThenRespondWithError(errors.New("second failure"))
		agent := agenttest.MustNewAgent(t, "err-agent", agenttest.WithProvider(fake))

		if _, err := agent.Run(context.Background(), "try 1"); err == nil || !strings.Contains(err.Error(), "upstream 503") {
			t.Fatalf("expected error containing %q, got %v", "upstream 503", err)
		}
		if _, err := agent.Run(context.Background(), "try 2"); err == nil || !strings.Contains(err.Error(), "second failure") {
			t.Fatalf("expected error containing %q, got %v", "second failure", err)
		}
		fake.AssertExpectations(t)
	})
}

func TestStreaming_ChunksErrorsAndTools(t *testing.T) {
	t.Run("explicit chunk sequence", func(t *testing.T) {
		fake := agenttest.NewProvider().
			ExpectUserContains("greet").
			RespondStream("Hello", ", ", "streaming", "!")

		agent := agenttest.MustNewAgent(t, "stream-agent", agenttest.WithProvider(fake))

		stream, err := agent.RunStream(context.Background(), "please greet me")
		if err != nil {
			t.Fatalf("RunStream failed: %v", err)
		}

		collected := agenttest.CollectStream(t, stream)
		collected.AssertNoError(t)
		collected.AssertTextContains(t, "Hello, streaming!")
		collected.AssertTypes(t,
			v1beta.ChunkTypeDelta,
			v1beta.ChunkTypeDelta,
			v1beta.ChunkTypeDelta,
			v1beta.ChunkTypeDelta,
			v1beta.ChunkTypeDone,
		)
		collected.AssertEndsWithDone(t)

		if collected.Result == nil || collected.Result.Content != "Hello, streaming!" {
			t.Fatalf("unexpected stream Result: %+v", collected.Result)
		}
		fake.AssertExpectations(t)
	})

	t.Run("mid-stream error", func(t *testing.T) {
		fake := agenttest.NewProvider().
			RespondStreamError(errors.New("stream disconnected"), "partial ", "output")

		agent := agenttest.MustNewAgent(t, "stream-err-agent", agenttest.WithProvider(fake))

		stream, err := agent.RunStream(context.Background(), "start")
		if err != nil {
			t.Fatalf("RunStream failed: %v", err)
		}

		collected := agenttest.CollectStream(t, stream)
		if collected.Err == nil || !strings.Contains(collected.Err.Error(), "stream disconnected") {
			t.Fatalf("expected mid-stream error, got %v", collected.Err)
		}
		collected.AssertHasType(t, v1beta.ChunkTypeDelta)
		collected.AssertHasType(t, v1beta.ChunkTypeError)
		collected.AssertTextContains(t, "partial output")
		fake.AssertExpectations(t)
	})

	t.Run("tool call streaming order", func(t *testing.T) {
		weatherTool := agenttest.NewTool("get_weather", "Look up weather").
			WithResult("28C, sunny")

		fake := agenttest.NewProvider().
			ExpectToolDefined("get_weather").
			RespondWithToolCall("get_weather", map[string]interface{}{"city": "Pune"})

		agent := agenttest.MustNewAgent(t, "stream-tool-agent",
			agenttest.WithProvider(fake),
			agenttest.WithTools(weatherTool),
		)

		stream, err := agent.RunStream(context.Background(), "weather in Pune", v1beta.WithToolCalls())
		if err != nil {
			t.Fatalf("RunStream failed: %v", err)
		}

		collected := agenttest.CollectStream(t, stream)
		collected.AssertNoError(t)
		collected.AssertOrder(t,
			v1beta.ChunkTypeDelta,
			v1beta.ChunkTypeToolCall,
			v1beta.ChunkTypeToolRes,
			v1beta.ChunkTypeDone,
		)
		collected.AssertEndsWithDone(t)

		toolCalls := collected.ToolCalls()
		if len(toolCalls) != 1 || toolCalls[0].ToolName != "get_weather" {
			t.Fatalf("expected 1 get_weather tool call chunk, got %+v", toolCalls)
		}
		toolResults := collected.ToolResults()
		if len(toolResults) != 1 || toolResults[0].Content != "28C, sunny" {
			t.Fatalf("expected 1 tool result chunk with %q, got %+v", "28C, sunny", toolResults)
		}

		weatherTool.AssertCalled(t, 1)
		weatherTool.AssertCalledWith(t, map[string]interface{}{"city": "Pune"})
		fake.AssertExpectations(t)
	})
}

func TestFakeMemory_EnrichmentLogsAndWorkflowMemory(t *testing.T) {
	t.Run("personal memory, knowledge base, Run and RunStream logging", func(t *testing.T) {
		mem := agenttest.NewMemory().
			Seed("User lives in Pune and prefers metric units").
			SeedDocument(v1beta.Document{
				Title:   "Travel Policy",
				Content: "Pune office trips require advance manager approval.",
				Source:  "handbook/travel.md",
			})

		fake := agenttest.NewProvider().
			ExpectUserContains("User lives in Pune").
			ExpectUserContains("manager approval").
			Respond("Noted your Pune travel details.").
			ExpectUserContains("Noted your Pune travel details.").
			ThenRespondStream("Follow-up ", "streamed.")

		agent := agenttest.MustNewAgent(t, "memory-agent",
			agenttest.WithProvider(fake),
			agenttest.WithMemory(mem),
		)

		if agent.Memory() != mem {
			t.Fatal("expected agent.Memory() to return injected fake memory directly")
		}

		ctx := context.Background()
		res, err := agent.Run(ctx, "Tell me about Pune travel")
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if res.Content != "Noted your Pune travel details." {
			t.Fatalf("unexpected content: %q", res.Content)
		}
		if !res.MemoryUsed || res.MemoryQueries == 0 {
			t.Fatalf("expected memory to be used and queried, got used=%v queries=%d", res.MemoryUsed, res.MemoryQueries)
		}

		mem.AssertStored(t, "Tell me about Pune travel")
		mem.AssertQueried(t, "Tell me about Pune travel")
		if len(mem.Documents()) != 1 {
			t.Fatalf("expected 1 document, got %d", len(mem.Documents()))
		}
		if len(mem.Messages()) != 2 {
			t.Fatalf("expected 2 chat messages after Run, got %d", len(mem.Messages()))
		}

		// Second turn via RunStream should also enrich from history and record writes.
		stream, err := agent.RunStream(ctx, "Any updates on Pune?")
		if err != nil {
			t.Fatalf("RunStream failed: %v", err)
		}
		collected := agenttest.CollectStream(t, stream)
		collected.AssertNoError(t)
		collected.AssertTextContains(t, "Follow-up streamed.")
		collected.AssertEndsWithDone(t)

		mem.AssertStored(t, "Any updates on Pune?")
		mem.AssertQueried(t, "Any updates on Pune?")
		if len(mem.Messages()) != 4 {
			t.Fatalf("expected 4 chat messages after RunStream, got %d", len(mem.Messages()))
		}
		fake.AssertExpectations(t)
	})

	t.Run("error injection and workflow shared memory", func(t *testing.T) {
		ctx := context.Background()
		mem := agenttest.NewMemory().
			FailStore(errors.New("disk full")).
			FailQuery(errors.New("index offline"))

		if err := mem.Store(ctx, "item"); err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("expected Store error, got %v", err)
		}
		if _, err := mem.Query(ctx, "item"); err == nil || !strings.Contains(err.Error(), "index offline") {
			t.Fatalf("expected Query error, got %v", err)
		}

		mem.Reset()
		if len(mem.Stores()) != 0 || len(mem.Queries()) != 0 {
			t.Fatal("expected Reset to clear logs")
		}

		// Workflow shared memory enrichment via v1beta.WithWorkflowMemory.
		sharedMem := agenttest.NewMemory().Seed("Release freeze begins on Friday at 18:00 UTC")
		fake := agenttest.NewProvider().
			ExpectUserContains("Release freeze begins on Friday").
			Respond("Shipping before Friday.")

		agent := agenttest.MustNewAgent(t, "workflow-mem-agent", agenttest.WithProvider(fake))
		wfCtx := v1beta.WithWorkflowMemory(ctx, sharedMem)

		res, err := agent.Run(wfCtx, "When is the release freeze?")
		if err != nil {
			t.Fatalf("Run with workflow memory failed: %v", err)
		}
		if res.Content != "Shipping before Friday." {
			t.Fatalf("unexpected content: %q", res.Content)
		}
		sharedMem.AssertQueried(t, "release freeze")
		fake.AssertExpectations(t)
	})
}

func TestFakeTools_ModesSchemaAndShadowing(t *testing.T) {
	ctx := context.Background()

	t.Run("canned, sequential, error, tool error, and dynamic handler", func(t *testing.T) {
		single := agenttest.NewTool("single", "Single result").WithResult("ok")
		res, err := single.Execute(ctx, map[string]interface{}{"k": "v"})
		if err != nil || !res.Success || res.Content != "ok" {
			t.Fatalf("unexpected single tool result: res=%+v err=%v", res, err)
		}
		single.AssertCalled(t, 1)
		single.AssertCalledWith(t, map[string]interface{}{"k": "v"})

		seq := agenttest.NewTool("seq", "Sequential results").WithResults("first", "second")
		r1, _ := seq.Execute(ctx, nil)
		r2, _ := seq.Execute(ctx, nil)
		r3, _ := seq.Execute(ctx, nil)
		if r1.Content != "first" || r2.Content != "second" || r3.Content != "second" {
			t.Fatalf("unexpected sequential results: %v, %v, %v", r1.Content, r2.Content, r3.Content)
		}
		seq.Reset()
		if seq.CallCount() != 0 {
			t.Fatalf("expected CallCount=0 after Reset, got %d", seq.CallCount())
		}

		goErrTool := agenttest.NewTool("go_err", "Go error").WithError(errors.New("timeout"))
		rErr, err := goErrTool.Execute(ctx, nil)
		if err == nil || !strings.Contains(err.Error(), "timeout") || rErr.Success {
			t.Fatalf("expected Go error, got res=%+v err=%v", rErr, err)
		}

		toolErrTool := agenttest.NewTool("tool_err", "Tool error").WithToolError("invalid city")
		rToolErr, err := toolErrTool.Execute(ctx, nil)
		if err != nil || rToolErr == nil || rToolErr.Success || rToolErr.Error != "invalid city" {
			t.Fatalf("expected structured ToolResult error, got res=%+v err=%v", rToolErr, err)
		}

		dyn := agenttest.NewTool("double", "Doubles n").WithHandler(func(_ context.Context, args map[string]interface{}) (*v1beta.ToolResult, error) {
			n, _ := args["n"].(int)
			return &v1beta.ToolResult{Success: true, Content: n * 2}, nil
		})
		rDyn, err := dyn.Execute(ctx, map[string]interface{}{"n": 21})
		if err != nil || !rDyn.Success || rDyn.Content != 42 {
			t.Fatalf("unexpected dynamic handler result: res=%+v err=%v", rDyn, err)
		}
	})

	t.Run("schema propagation and custom tool shadowing global internal tool", func(t *testing.T) {
		var globalActive atomic.Bool
		globalActive.Store(true)
		t.Cleanup(func() { globalActive.Store(false) })

		globalTool := agenttest.NewTool("shadow_test_tool", "Global version").WithResult("from-global")
		v1beta.RegisterInternalTool("shadow_test_tool", func() v1beta.Tool {
			if !globalActive.Load() {
				return nil
			}
			return globalTool
		})

		customTool := agenttest.NewTool("shadow_test_tool", "Custom version").
			WithSchema(map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query": map[string]interface{}{"type": "string"},
				},
			}).
			WithResult("from-custom")

		fake := agenttest.NewProvider().
			ExpectToolDefined("shadow_test_tool").
			RespondWithToolCall("shadow_test_tool", map[string]interface{}{"query": "abc"}).
			ExpectUserContains("from-custom").
			ThenRespond("used custom tool")

		agent := agenttest.MustNewAgent(t, "shadow-agent",
			agenttest.WithProvider(fake),
			agenttest.WithTools(customTool),
			agenttest.WithReasoning(true),
		)

		res, err := agent.Run(ctx, "run shadow tool")
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if res.Content != "used custom tool" {
			t.Fatalf("expected %q, got %q", "used custom tool", res.Content)
		}

		calls := fake.Calls()
		if len(calls) == 0 || len(calls[0].ToolNames) == 0 {
			t.Fatalf("expected ToolNames recorded on first call, got %+v", calls)
		}
		foundTool := false
		for _, name := range calls[0].ToolNames {
			if name == "shadow_test_tool" {
				foundTool = true
			}
		}
		if !foundTool {
			t.Fatalf("expected shadow_test_tool in RecordedCall.ToolNames, got %v", calls[0].ToolNames)
		}

		customTool.AssertCalled(t, 1)
		globalTool.AssertCalled(t, 0)
		fake.AssertExpectations(t)
	})
}

func TestParallelWorkflow_ConcurrentUnderRace(t *testing.T) {
	const numWorkers = 6

	sharedMem := agenttest.NewMemory().Seed("Shared architecture context: microservices on Go")
	sharedTool := agenttest.NewTool("lookup_metric", "Look up metric").WithHandler(
		func(_ context.Context, args map[string]interface{}) (*v1beta.ToolResult, error) {
			return &v1beta.ToolResult{
				Success: true,
				Content: fmt.Sprintf("metric:%v=ok", args["worker"]),
			}, nil
		},
	)

	wf, err := v1beta.NewParallelWorkflow(&v1beta.WorkflowConfig{
		Name:    "parallel-agenttest",
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewParallelWorkflow failed: %v", err)
	}
	wf.SetMemory(sharedMem)

	providers := make([]*agenttest.Provider, numWorkers)
	for i := 0; i < numWorkers; i++ {
		workerName := fmt.Sprintf("worker-%d", i)
		fake := agenttest.NewProvider().
			ExpectUserContains("Check microservices health").
			RespondWithToolCall("lookup_metric", map[string]interface{}{"worker": workerName}).
			ThenRespond(fmt.Sprintf("%s completed", workerName))
		providers[i] = fake

		agent := agenttest.MustNewAgent(t, workerName,
			agenttest.WithProvider(fake),
			agenttest.WithTools(sharedTool),
			agenttest.WithReasoning(true),
		)

		if err := wf.AddStep(v1beta.WorkflowStep{
			Name:  workerName,
			Agent: agent,
		}); err != nil {
			t.Fatalf("AddStep(%s) failed: %v", workerName, err)
		}
	}

	result, err := wf.Run(context.Background(), "Check microservices health")
	if err != nil {
		t.Fatalf("ParallelWorkflow.Run failed: %v", err)
	}
	if !result.Success {
		t.Fatalf("expected workflow success, got error=%q", result.Error)
	}
	if len(result.StepResults) != numWorkers {
		t.Fatalf("expected %d step results, got %d", numWorkers, len(result.StepResults))
	}

	sharedTool.AssertCalled(t, numWorkers)
	sharedMem.AssertQueried(t, "Check microservices health")
	for i := 0; i < numWorkers; i++ {
		sharedMem.AssertStored(t, fmt.Sprintf("worker-%d completed", i))
	}
	for _, p := range providers {
		p.AssertExpectations(t)
	}
}
