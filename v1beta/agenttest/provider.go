package agenttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenticgokit/agenticgokit/internal/llm"
	"github.com/agenticgokit/agenticgokit/v1beta"
)

var providerSeq atomic.Uint64

// ToolCallSpec describes a tool call that Provider should emit on a scripted turn.
type ToolCallSpec struct {
	ID   string
	Name string
	Args map[string]interface{}
}

// RecordedCall captures the prompt, parameters, and tool definitions received by
// Provider on a single LLM invocation.
type RecordedCall struct {
	Index       int
	Streaming   bool
	System      string
	User        string
	Temperature *float32
	MaxTokens   *int32
	ToolNames   []string
	ToolSchemas map[string]map[string]interface{}
	Timestamp   time.Time
}

type turnExpectation struct {
	check func(call RecordedCall) error
}

type scriptedTurn struct {
	expectations []turnExpectation
	content      string
	toolCalls    []ToolCallSpec
	streamChunks []string
	streamErr    error
	err          error
	usage        *llm.UsageStats
	finishReason string
}

// Provider is a thread-safe, scriptable fake LLM provider for testing v1beta agents.
//
// NewProvider automatically registers the provider in the internal mock registry
// under a unique model identifier so it can be wired into any v1beta.Builder or
// v1beta.Config via ProviderName()/ModelName(), LLMConfig(), or Option().
// Call Bind(t) or Close() for deterministic unregistration when the test finishes.
type Provider struct {
	mu              sync.Mutex
	model           string
	adapter         *providerAdapter
	closed          bool
	turns           []scriptedTurn
	pendingExps     []turnExpectation
	pendingUsage    *llm.UsageStats
	turnIndex       int
	defaultResponse string
	hasDefaultResp  bool
	calls           []RecordedCall
	expectationErrs []string
}

type providerAdapter struct {
	provider *Provider
}

var _ llm.ModelProvider = (*providerAdapter)(nil)

func (a *providerAdapter) Call(ctx context.Context, prompt llm.Prompt) (llm.Response, error) {
	return a.provider.call(ctx, prompt)
}

func (a *providerAdapter) Stream(ctx context.Context, prompt llm.Prompt) (<-chan llm.Token, error) {
	return a.provider.stream(ctx, prompt)
}

func (a *providerAdapter) Embeddings(ctx context.Context, texts []string) ([][]float64, error) {
	return a.provider.embeddings(ctx, texts)
}

// NewProvider creates and registers a new scriptable fake LLM provider.
func NewProvider() *Provider {
	id := providerSeq.Add(1)
	p := &Provider{
		model: fmt.Sprintf("agenttest-%d", id),
	}
	p.adapter = &providerAdapter{provider: p}
	llm.RegisterMockProvider(p.model, p.adapter)
	return p
}

// ProviderName returns the v1beta LLM provider name ("mock").
func (p *Provider) ProviderName() string {
	return string(llm.ProviderTypeMock)
}

// ModelName returns the unique registered mock model identifier for this provider.
func (p *Provider) ModelName() string {
	return p.model
}

// LLMConfig returns a ready-to-use v1beta.LLMConfig targeting this provider.
func (p *Provider) LLMConfig() v1beta.LLMConfig {
	var cfg v1beta.Config
	p.Option()(&cfg)
	cfg.LLM.Temperature = 0.7
	cfg.LLM.MaxTokens = 2048
	return cfg.LLM
}

// Option returns a v1beta.Option that wires this provider into factory helpers
// such as v1beta.NewChatAgent or v1beta.NewConfig.
func (p *Provider) Option() v1beta.Option {
	opt := v1beta.WithLLM(p.ProviderName(), p.model)
	runtime.KeepAlive(p) // WithLLM captures the adapter from the weak registry.
	return opt
}

// Bind registers Close on t.Cleanup so the provider is deterministically
// unregistered when the test finishes. It returns p for fluent chaining.
func (p *Provider) Bind(t testing.TB) *Provider {
	if t != nil {
		t.Cleanup(p.Close)
	}
	return p
}

// Close unregisters this provider from the mock provider registry.
// Calling Close multiple times is safe.
func (p *Provider) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	model := p.model
	p.mu.Unlock()

	llm.UnregisterMockProvider(model)
}

// Reset clears all scripted turns, pending expectations, default response,
// recorded calls, and expectation errors while keeping the provider registered.
func (p *Provider) Reset() *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.turns = nil
	p.pendingExps = nil
	p.pendingUsage = nil
	p.turnIndex = 0
	p.defaultResponse = ""
	p.hasDefaultResp = false
	p.calls = nil
	p.expectationErrs = nil
	return p
}

// ExpectUserContains asserts that the next scripted turn's user prompt contains substr.
func (p *Provider) ExpectUserContains(substr string) *Provider {
	return p.addExpectation(func(call RecordedCall) error {
		if !strings.Contains(call.User, substr) {
			return fmt.Errorf("expected user prompt to contain %q, got %q", substr, call.User)
		}
		return nil
	})
}

// ExpectSystemContains asserts that the next scripted turn's system prompt contains substr.
func (p *Provider) ExpectSystemContains(substr string) *Provider {
	return p.addExpectation(func(call RecordedCall) error {
		if !strings.Contains(call.System, substr) {
			return fmt.Errorf("expected system prompt to contain %q, got %q", substr, call.System)
		}
		return nil
	})
}

// ExpectToolDefined asserts that toolName is exposed to the model on the next scripted turn.
func (p *Provider) ExpectToolDefined(toolName string) *Provider {
	return p.addExpectation(func(call RecordedCall) error {
		for _, name := range call.ToolNames {
			if name == toolName {
				return nil
			}
		}
		// RunStream includes tool descriptions in the system prompt rather than prompt.Tools.
		if call.Streaming && len(call.ToolNames) == 0 && strings.Contains(call.System, "- "+toolName+":") {
			return nil
		}
		return fmt.Errorf("expected tool %q to be defined, got tools %v", toolName, call.ToolNames)
	})
}

// ExpectTemperature asserts that the next scripted turn specifies the expected temperature.
func (p *Provider) ExpectTemperature(expected float32) *Provider {
	return p.addExpectation(func(call RecordedCall) error {
		if call.Temperature == nil {
			return fmt.Errorf("expected temperature %v, got nil", expected)
		}
		if math.Abs(float64(*call.Temperature-expected)) > 1e-5 {
			return fmt.Errorf("expected temperature %v, got %v", expected, *call.Temperature)
		}
		return nil
	})
}

// ExpectMaxTokens asserts that the next scripted turn specifies the expected max tokens.
func (p *Provider) ExpectMaxTokens(expected int) *Provider {
	return p.addExpectation(func(call RecordedCall) error {
		if call.MaxTokens == nil {
			return fmt.Errorf("expected max_tokens %d, got nil", expected)
		}
		if int(*call.MaxTokens) != expected {
			return fmt.Errorf("expected max_tokens %d, got %d", expected, *call.MaxTokens)
		}
		return nil
	})
}

// ExpectPrompt attaches a custom validation callback to the next scripted turn.
func (p *Provider) ExpectPrompt(fn func(call RecordedCall) error) *Provider {
	if fn == nil {
		return p
	}
	return p.addExpectation(fn)
}

func (p *Provider) addExpectation(check func(call RecordedCall) error) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pendingExps = append(p.pendingExps, turnExpectation{check: check})
	return p
}

func (p *Provider) appendTurnLocked(turn scriptedTurn) {
	if len(p.pendingExps) > 0 {
		turn.expectations = append([]turnExpectation(nil), p.pendingExps...)
		p.pendingExps = nil
	}
	if p.pendingUsage != nil && turn.usage == nil {
		u := *p.pendingUsage
		turn.usage = &u
		p.pendingUsage = nil
	}
	p.turns = append(p.turns, turn)
}

// Respond finalizes a scripted turn that returns plain text content.
func (p *Provider) Respond(content string) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.appendTurnLocked(scriptedTurn{
		content:      content,
		finishReason: "stop",
	})
	return p
}

// ThenRespond is a fluent alias for Respond.
func (p *Provider) ThenRespond(content string) *Provider {
	return p.Respond(content)
}

// RespondWithToolCall finalizes a scripted turn that requests a single tool invocation.
func (p *Provider) RespondWithToolCall(name string, args map[string]interface{}) *Provider {
	return p.RespondWithToolCalls(ToolCallSpec{
		Name: name,
		Args: cloneMap(args),
	})
}

// ThenRespondWithToolCall is a fluent alias for RespondWithToolCall.
func (p *Provider) ThenRespondWithToolCall(name string, args map[string]interface{}) *Provider {
	return p.RespondWithToolCall(name, args)
}

// RespondWithToolCalls finalizes a scripted turn that requests one or more tool invocations.
func (p *Provider) RespondWithToolCalls(calls ...ToolCallSpec) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	copied := make([]ToolCallSpec, len(calls))
	for i, c := range calls {
		copied[i] = ToolCallSpec{
			ID:   c.ID,
			Name: c.Name,
			Args: cloneMap(c.Args),
		}
	}
	p.appendTurnLocked(scriptedTurn{
		toolCalls:    copied,
		finishReason: "tool_calls",
	})
	return p
}

// ThenRespondWithToolCalls is a fluent alias for RespondWithToolCalls.
func (p *Provider) ThenRespondWithToolCalls(calls ...ToolCallSpec) *Provider {
	return p.RespondWithToolCalls(calls...)
}

// RespondStream finalizes a scripted turn that streams explicit text chunks.
// If invoked via Call instead of Stream, the chunks are concatenated into Content.
func (p *Provider) RespondStream(chunks ...string) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	copied := make([]string, len(chunks))
	copy(copied, chunks)
	p.appendTurnLocked(scriptedTurn{
		streamChunks: copied,
		finishReason: "stop",
	})
	return p
}

// ThenRespondStream is a fluent alias for RespondStream.
func (p *Provider) ThenRespondStream(chunks ...string) *Provider {
	return p.RespondStream(chunks...)
}

// RespondStreamError finalizes a scripted turn that optionally streams chunksBefore
// and then emits a mid-stream error token.
func (p *Provider) RespondStreamError(err error, chunksBefore ...string) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	copied := make([]string, len(chunksBefore))
	copy(copied, chunksBefore)
	p.appendTurnLocked(scriptedTurn{
		streamChunks: copied,
		streamErr:    err,
		finishReason: "error",
	})
	return p
}

// RespondWithError finalizes a scripted turn that fails immediately with err.
func (p *Provider) RespondWithError(err error) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.appendTurnLocked(scriptedTurn{
		err:          err,
		finishReason: "error",
	})
	return p
}

// ThenRespondWithError is a fluent alias for RespondWithError.
func (p *Provider) ThenRespondWithError(err error) *Provider {
	return p.RespondWithError(err)
}

// WithUsage attaches token usage statistics to the most recently finalized turn
// (or to the next finalized turn if called before a Respond* method).
func (p *Provider) WithUsage(promptTokens, completionTokens int) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	stats := &llm.UsageStats{
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
		TotalTokens:      promptTokens + completionTokens,
	}
	if len(p.turns) > 0 && len(p.pendingExps) == 0 {
		p.turns[len(p.turns)-1].usage = stats
	} else {
		p.pendingUsage = stats
	}
	return p
}

// WithDefaultResponse configures a fallback response returned whenever all
// scripted turns have been consumed (or when no turns are scripted).
func (p *Provider) WithDefaultResponse(content string) *Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.defaultResponse = content
	p.hasDefaultResp = true
	return p
}

// call handles non-streaming LLM requests for the internal llm.ModelProvider adapter.
func (p *Provider) call(ctx context.Context, prompt llm.Prompt) (llm.Response, error) {
	if ctx != nil && ctx.Err() != nil {
		return llm.Response{}, ctx.Err()
	}

	turn, recorded, err := p.nextTurn(prompt, false)
	if err != nil {
		return llm.Response{}, err
	}

	p.checkTurnExpectations(turn.expectations, recorded)

	if turn.err != nil {
		return llm.Response{}, turn.err
	}
	if turn.streamErr != nil {
		return llm.Response{}, turn.streamErr
	}

	resp := llm.Response{
		FinishReason: turn.finishReason,
	}
	if resp.FinishReason == "" {
		resp.FinishReason = "stop"
	}
	if turn.usage != nil {
		resp.Usage = *turn.usage
	}

	if len(turn.toolCalls) > 0 {
		resp.FinishReason = "tool_calls"
		resp.Content = turn.content
		resp.ToolCalls = make([]llm.ToolCallResponse, len(turn.toolCalls))
		for i, tc := range turn.toolCalls {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("call_%d_%d", recorded.Index+1, i+1)
			}
			resp.ToolCalls[i] = llm.ToolCallResponse{
				ID:   id,
				Type: "function",
				Function: llm.FunctionCallResponse{
					Name:      tc.Name,
					Arguments: cloneMap(tc.Args),
				},
			}
		}
		return resp, nil
	}

	if len(turn.streamChunks) > 0 {
		resp.Content = strings.Join(turn.streamChunks, "")
	} else {
		resp.Content = turn.content
	}
	return resp, nil
}

// stream handles streaming LLM requests for the internal llm.ModelProvider adapter.
func (p *Provider) stream(ctx context.Context, prompt llm.Prompt) (<-chan llm.Token, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	turn, recorded, err := p.nextTurn(prompt, true)
	if err != nil {
		return nil, err
	}

	p.checkTurnExpectations(turn.expectations, recorded)

	if turn.err != nil {
		return nil, turn.err
	}

	var tokens []llm.Token
	switch {
	case len(turn.toolCalls) > 0:
		tokens = append(tokens, llm.Token{Content: formatToolCallsForStream(turn.toolCalls)})
	case len(turn.streamChunks) > 0:
		for _, chunk := range turn.streamChunks {
			tokens = append(tokens, llm.Token{Content: chunk})
		}
	case turn.content != "":
		tokens = append(tokens, llm.Token{Content: turn.content})
	}
	if turn.streamErr != nil {
		tokens = append(tokens, llm.Token{Error: turn.streamErr})
	}

	ch := make(chan llm.Token, len(tokens)+1)
	go func() {
		defer close(ch)
		for _, tok := range tokens {
			if ctx != nil {
				select {
				case <-ctx.Done():
					return
				case ch <- tok:
				}
			} else {
				ch <- tok
			}
		}
	}()
	return ch, nil
}

// embeddings generates deterministic synthetic vectors for the internal llm.ModelProvider adapter.
func (p *Provider) embeddings(ctx context.Context, texts []string) ([][]float64, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	out := make([][]float64, len(texts))
	for i, text := range texts {
		vec := make([]float64, 8)
		vec[0] = float64(len(text))
		for j := 0; j < len(text); j++ {
			vec[1+(j%7)] += float64(text[j]) / 255.0
		}
		out[i] = vec
	}
	return out, nil
}

func (p *Provider) nextTurn(prompt llm.Prompt, streaming bool) (scriptedTurn, RecordedCall, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	recorded := buildRecordedCall(len(p.calls), streaming, prompt)
	p.calls = append(p.calls, cloneRecordedCall(recorded))

	if p.turnIndex < len(p.turns) {
		turn := p.turns[p.turnIndex]
		p.turnIndex++
		return turn, recorded, nil
	}

	if p.hasDefaultResp {
		return scriptedTurn{
			content:      p.defaultResponse,
			finishReason: "stop",
		}, recorded, nil
	}

	if len(p.turns) == 0 && len(p.pendingExps) > 0 {
		exps := append([]turnExpectation(nil), p.pendingExps...)
		msg := fmt.Sprintf("call %d: expectations configured without a matching Respond* turn", recorded.Index+1)
		p.expectationErrs = append(p.expectationErrs, msg)
		return scriptedTurn{expectations: exps}, recorded, errors.New(msg)
	}

	msg := fmt.Sprintf("call %d: unexpected LLM call (only %d scripted turn(s) configured)", recorded.Index+1, len(p.turns))
	p.expectationErrs = append(p.expectationErrs, msg)
	return scriptedTurn{}, recorded, errors.New(msg)
}

func (p *Provider) checkTurnExpectations(exps []turnExpectation, recorded RecordedCall) {
	if len(exps) == 0 {
		return
	}
	var errs []string
	for _, exp := range exps {
		if exp.check == nil {
			continue
		}
		if err := exp.check(cloneRecordedCall(recorded)); err != nil {
			errs = append(errs, fmt.Sprintf("call %d: %v", recorded.Index+1, err))
		}
	}
	if len(errs) > 0 {
		p.mu.Lock()
		p.expectationErrs = append(p.expectationErrs, errs...)
		p.mu.Unlock()
	}
}

// Calls returns a deep copy of all recorded LLM calls in invocation order.
func (p *Provider) Calls() []RecordedCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]RecordedCall, len(p.calls))
	for i, c := range p.calls {
		out[i] = cloneRecordedCall(c)
	}
	return out
}

// CallCount returns the total number of LLM calls recorded by this provider.
func (p *Provider) CallCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

// LastCall returns the most recent recorded LLM call, or (RecordedCall{}, false) if none occurred.
func (p *Provider) LastCall() (RecordedCall, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.calls) == 0 {
		return RecordedCall{}, false
	}
	return cloneRecordedCall(p.calls[len(p.calls)-1]), true
}

// ExpectationErrors returns all recorded expectation failures, including any
// unconsumed scripted turns or dangling expectations without a response.
func (p *Provider) ExpectationErrors() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	var errs []string
	errs = append(errs, p.expectationErrs...)
	if len(p.pendingExps) > 0 {
		errs = append(errs, fmt.Sprintf("dangling expectations: %d expectation(s) configured without a matching Respond* turn", len(p.pendingExps)))
	}
	if p.turnIndex < len(p.turns) {
		errs = append(errs, fmt.Sprintf("unconsumed scripted turns: expected %d call(s), got %d", len(p.turns), p.turnIndex))
	}
	return errs
}

// AssertExpectations fails the test if any expectation failed or any scripted
// turn was not consumed.
func (p *Provider) AssertExpectations(t testing.TB) {
	t.Helper()
	if errs := p.ExpectationErrors(); len(errs) > 0 {
		t.Errorf("agenttest.Provider expectations failed:\n  - %s", strings.Join(errs, "\n  - "))
	}
}

func buildRecordedCall(index int, streaming bool, prompt llm.Prompt) RecordedCall {
	call := RecordedCall{
		Index:     index,
		Streaming: streaming,
		System:    prompt.System,
		User:      prompt.User,
		Timestamp: time.Now(),
	}
	if prompt.Parameters.Temperature != nil {
		v := *prompt.Parameters.Temperature
		call.Temperature = &v
	}
	if prompt.Parameters.MaxTokens != nil {
		v := *prompt.Parameters.MaxTokens
		call.MaxTokens = &v
	}
	if len(prompt.Tools) > 0 {
		call.ToolNames = make([]string, len(prompt.Tools))
		call.ToolSchemas = make(map[string]map[string]interface{}, len(prompt.Tools))
		for i, td := range prompt.Tools {
			call.ToolNames[i] = td.Function.Name
			if td.Function.Parameters != nil {
				call.ToolSchemas[td.Function.Name] = cloneMap(td.Function.Parameters)
			}
		}
	}
	return call
}

func cloneRecordedCall(c RecordedCall) RecordedCall {
	out := c
	if c.Temperature != nil {
		v := *c.Temperature
		out.Temperature = &v
	}
	if c.MaxTokens != nil {
		v := *c.MaxTokens
		out.MaxTokens = &v
	}
	if c.ToolNames != nil {
		out.ToolNames = append([]string(nil), c.ToolNames...)
	}
	if c.ToolSchemas != nil {
		out.ToolSchemas = make(map[string]map[string]interface{}, len(c.ToolSchemas))
		for k, v := range c.ToolSchemas {
			out.ToolSchemas[k] = cloneMap(v)
		}
	}
	return out
}

func formatToolCallsForStream(calls []ToolCallSpec) string {
	var b strings.Builder
	for i, tc := range calls {
		if i > 0 {
			b.WriteByte('\n')
		}
		args := tc.Args
		if args == nil {
			args = map[string]interface{}{}
		}
		payload := map[string]interface{}{
			"name": tc.Name,
			"args": args,
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			encoded = []byte(fmt.Sprintf(`{"name":%q,"args":{}}`, tc.Name))
		}
		b.WriteString("TOOL_CALL")
		b.Write(encoded)
	}
	return b.String()
}

func cloneMap(m map[string]interface{}) map[string]interface{} {
	if m == nil {
		return nil
	}
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[k] = cloneAny(v)
	}
	return out
}

func cloneAny(v interface{}) interface{} {
	if v == nil {
		return nil
	}
	return cloneValue(reflect.ValueOf(v)).Interface()
}

func cloneValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			return cloneValue(v.Elem())
		}
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), cloneValue(iter.Value()))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(cloneValue(v.Index(i)))
		}
		return out
	}
	return v
}
