package agenttest

import (
	"context"
	"math"
	"math/big"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/agenticgokit/agenticgokit/v1beta"
)

// ToolCallRecord captures a single invocation of a fake Tool.
type ToolCallRecord struct {
	Index     int
	Args      map[string]interface{}
	Result    *v1beta.ToolResult
	Err       error
	Timestamp time.Time
}

// ToolHandler is a dynamic execution handler for a fake Tool.
type ToolHandler func(ctx context.Context, args map[string]interface{}) (*v1beta.ToolResult, error)

// Tool is a thread-safe fake tool implementing v1beta.Tool and v1beta.ToolWithSchema.
type Tool struct {
	mu          sync.Mutex
	name        string
	description string
	schema      map[string]interface{}
	result      interface{}
	hasResult   bool
	results     []interface{}
	resultIdx   int
	err         error
	toolErrMsg  string
	hasToolErr  bool
	handler     ToolHandler
	calls       []ToolCallRecord
}

var (
	_ v1beta.Tool           = (*Tool)(nil)
	_ v1beta.ToolWithSchema = (*Tool)(nil)
)

// NewTool creates a new fake Tool with the given name and description.
func NewTool(name, description string) *Tool {
	return &Tool{
		name:        name,
		description: description,
	}
}

// Name implements v1beta.Tool.
func (t *Tool) Name() string {
	return t.name
}

// Description implements v1beta.Tool.
func (t *Tool) Description() string {
	return t.description
}

// JSONSchema implements v1beta.ToolWithSchema.
func (t *Tool) JSONSchema() map[string]interface{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.schema != nil {
		return cloneMap(t.schema)
	}
	return map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{},
	}
}

// WithResult configures the tool to always return a successful ToolResult with content.
func (t *Tool) WithResult(content interface{}) *Tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.result = cloneAny(content)
	t.hasResult = true
	t.results = nil
	t.resultIdx = 0
	t.err = nil
	t.toolErrMsg = ""
	t.hasToolErr = false
	t.handler = nil
	return t
}

// WithResults configures the tool to return sequential successful results across calls.
// If called more times than len(contents), the last element is repeated.
func (t *Tool) WithResults(contents ...interface{}) *Tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	copied := make([]interface{}, len(contents))
	for i, c := range contents {
		copied[i] = cloneAny(c)
	}
	t.results = copied
	t.resultIdx = 0
	t.hasResult = false
	t.result = nil
	t.err = nil
	t.toolErrMsg = ""
	t.hasToolErr = false
	t.handler = nil
	return t
}

// WithError configures Execute to return err (a Go execution error).
func (t *Tool) WithError(err error) *Tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.err = err
	t.toolErrMsg = ""
	t.hasToolErr = false
	t.handler = nil
	return t
}

// WithToolError configures Execute to return a structured failed ToolResult
// (&v1beta.ToolResult{Success: false, Error: message}, nil).
func (t *Tool) WithToolError(message string) *Tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.toolErrMsg = message
	t.hasToolErr = true
	t.err = nil
	t.handler = nil
	return t
}

// WithHandler configures a dynamic handler invoked on every Execute call.
func (t *Tool) WithHandler(fn ToolHandler) *Tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.handler = fn
	return t
}

// WithSchema sets the JSON Schema returned by JSONSchema().
func (t *Tool) WithSchema(schema map[string]interface{}) *Tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.schema = cloneMap(schema)
	return t
}

// Execute implements v1beta.Tool.
func (t *Tool) Execute(ctx context.Context, args map[string]interface{}) (*v1beta.ToolResult, error) {
	clonedArgs := cloneMap(args)

	t.mu.Lock()
	handler := t.handler
	var res *v1beta.ToolResult
	var err error
	if handler == nil {
		switch {
		case t.err != nil:
			err = t.err
			res = &v1beta.ToolResult{
				Success: false,
				Error:   err.Error(),
			}
		case t.hasToolErr:
			res = &v1beta.ToolResult{
				Success: false,
				Error:   t.toolErrMsg,
			}
		case len(t.results) > 0:
			idx := t.resultIdx
			if idx >= len(t.results) {
				idx = len(t.results) - 1
			} else {
				t.resultIdx++
			}
			res = &v1beta.ToolResult{
				Success: true,
				Content: cloneAny(t.results[idx]),
			}
		case t.hasResult:
			res = &v1beta.ToolResult{
				Success: true,
				Content: cloneAny(t.result),
			}
		default:
			res = &v1beta.ToolResult{
				Success: true,
				Content: "",
			}
		}
	}
	t.mu.Unlock()

	if handler != nil {
		res, err = handler(ctx, cloneMap(clonedArgs))
	}

	t.mu.Lock()
	t.calls = append(t.calls, ToolCallRecord{
		Index:     len(t.calls),
		Args:      clonedArgs,
		Result:    cloneToolResult(res),
		Err:       err,
		Timestamp: time.Now(),
	})
	t.mu.Unlock()

	return res, err
}

// Option returns a v1beta.ToolOption that registers this tool on a v1beta.Builder.
func (t *Tool) Option() v1beta.ToolOption {
	return v1beta.WithCustomTools(t)
}

// ToolsOption returns a v1beta.ToolOption that registers one or more tools on a v1beta.Builder.
func ToolsOption(tools ...v1beta.Tool) v1beta.ToolOption {
	return v1beta.WithCustomTools(tools...)
}

// Calls returns a deep copy of all recorded tool invocations.
func (t *Tool) Calls() []ToolCallRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]ToolCallRecord, len(t.calls))
	for i, c := range t.calls {
		out[i] = ToolCallRecord{
			Index:     c.Index,
			Args:      cloneMap(c.Args),
			Result:    cloneToolResult(c.Result),
			Err:       c.Err,
			Timestamp: c.Timestamp,
		}
	}
	return out
}

// CallCount returns the number of times Execute was invoked.
func (t *Tool) CallCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.calls)
}

// LastCall returns the most recent tool invocation, or (ToolCallRecord{}, false) if never called.
func (t *Tool) LastCall() (ToolCallRecord, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.calls) == 0 {
		return ToolCallRecord{}, false
	}
	c := t.calls[len(t.calls)-1]
	return ToolCallRecord{
		Index:     c.Index,
		Args:      cloneMap(c.Args),
		Result:    cloneToolResult(c.Result),
		Err:       c.Err,
		Timestamp: c.Timestamp,
	}, true
}

// AssertCalled fails the test if the tool was not invoked exactly expectedCount times.
func (t *Tool) AssertCalled(tb testing.TB, expectedCount int) {
	tb.Helper()
	got := t.CallCount()
	if got != expectedCount {
		tb.Errorf("agenttest.Tool(%q): expected %d call(s), got %d", t.name, expectedCount, got)
	}
}

// AssertCalledWith fails the test if no recorded invocation contained all key/value
// pairs in expectedArgs.
func (t *Tool) AssertCalledWith(tb testing.TB, expectedArgs map[string]interface{}) {
	tb.Helper()
	calls := t.Calls()
	for _, c := range calls {
		if argsMatch(c.Args, expectedArgs) {
			return
		}
	}
	gotArgs := make([]map[string]interface{}, len(calls))
	for i, c := range calls {
		gotArgs[i] = c.Args
	}
	tb.Errorf("agenttest.Tool(%q): expected a call matching args %v, got calls %v", t.name, expectedArgs, gotArgs)
}

// Reset clears recorded calls and rewinds the sequential result cursor to zero.
func (t *Tool) Reset() *Tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls = nil
	t.resultIdx = 0
	return t
}

func cloneToolResult(r *v1beta.ToolResult) *v1beta.ToolResult {
	if r == nil {
		return nil
	}
	return &v1beta.ToolResult{
		Success: r.Success,
		Content: cloneAny(r.Content),
		Error:   r.Error,
	}
}

func argsMatch(actual, expected map[string]interface{}) bool {
	for k, want := range expected {
		got, ok := actual[k]
		if !ok {
			return false
		}
		if !valuesEqual(got, want) {
			return false
		}
	}
	return true
}

func valuesEqual(a, b interface{}) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	// Compare integers against the exact value of any JSON float, without
	// rounding large IDs to the nearest representable float64.
	x, y := reflect.ValueOf(a), reflect.ValueOf(b)
	if isFloat(x) && isFloat(y) {
		return math.Abs(x.Float()-y.Float()) <= 1e-9
	}
	left, right := exactNumber(x), exactNumber(y)
	return left != nil && right != nil && left.Cmp(right) == 0
}

func isFloat(v reflect.Value) bool {
	return v.Kind() == reflect.Float32 || v.Kind() == reflect.Float64
}

func exactNumber(v reflect.Value) *big.Rat {
	switch {
	case v.CanInt():
		return new(big.Rat).SetInt64(v.Int())
	case v.CanUint():
		return new(big.Rat).SetUint64(v.Uint())
	case isFloat(v):
		return new(big.Rat).SetFloat64(v.Float())
	default:
		return nil
	}
}
