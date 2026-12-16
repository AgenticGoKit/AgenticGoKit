package agenttest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/agenticgokit/agenticgokit/v1beta"
)

// CollectedStream holds all emitted chunks, the final result, and any error
// collected while draining a v1beta.Stream.
type CollectedStream struct {
	Chunks []*v1beta.StreamChunk
	Result *v1beta.Result
	Err    error
}

// DrainStream consumes all chunks from stream until completion and returns the
// collected chunks, final result, and any stream or chunk error.
func DrainStream(stream v1beta.Stream) *CollectedStream {
	collected := &CollectedStream{}
	if stream == nil {
		return collected
	}

	for chunk := range stream.Chunks() {
		if chunk == nil {
			continue
		}
		collected.Chunks = append(collected.Chunks, chunk)
		if chunk.Type == v1beta.ChunkTypeError && chunk.Error != nil && collected.Err == nil {
			collected.Err = chunk.Error
		}
	}

	res, err := stream.Wait()
	collected.Result = res
	if err != nil {
		collected.Err = err
	}
	return collected
}

// CollectStream drains stream and returns a CollectedStream for assertions.
// It fails the test immediately if stream is nil.
func CollectStream(t testing.TB, stream v1beta.Stream) *CollectedStream {
	t.Helper()
	if stream == nil {
		t.Fatal("agenttest.CollectStream: stream is nil")
	}
	return DrainStream(stream)
}

// Types returns the sequence of ChunkTypes emitted by the stream.
func (c *CollectedStream) Types() []v1beta.ChunkType {
	if c == nil || len(c.Chunks) == 0 {
		return nil
	}
	types := make([]v1beta.ChunkType, len(c.Chunks))
	for i, chunk := range c.Chunks {
		types[i] = chunk.Type
	}
	return types
}

// Text concatenates all text and delta chunk payloads emitted by the stream.
func (c *CollectedStream) Text() string {
	if c == nil {
		return ""
	}
	var b strings.Builder
	for _, chunk := range c.Chunks {
		if chunk.Type != v1beta.ChunkTypeText && chunk.Type != v1beta.ChunkTypeDelta {
			continue
		}
		if chunk.Content != "" {
			b.WriteString(chunk.Content)
		} else if chunk.Delta != "" {
			b.WriteString(chunk.Delta)
		}
	}
	return b.String()
}

// OfType returns all chunks matching the given ChunkType in emission order.
func (c *CollectedStream) OfType(ct v1beta.ChunkType) []*v1beta.StreamChunk {
	if c == nil {
		return nil
	}
	var out []*v1beta.StreamChunk
	for _, chunk := range c.Chunks {
		if chunk.Type == ct {
			out = append(out, chunk)
		}
	}
	return out
}

// ToolCalls returns all ChunkTypeToolCall chunks in emission order.
func (c *CollectedStream) ToolCalls() []*v1beta.StreamChunk {
	return c.OfType(v1beta.ChunkTypeToolCall)
}

// ToolResults returns all ChunkTypeToolRes chunks in emission order.
func (c *CollectedStream) ToolResults() []*v1beta.StreamChunk {
	return c.OfType(v1beta.ChunkTypeToolRes)
}

// AssertNoError fails the test if the stream returned an error or emitted any ChunkTypeError chunk.
func (c *CollectedStream) AssertNoError(t testing.TB) {
	t.Helper()
	if c == nil {
		t.Error("agenttest.CollectedStream: collected stream is nil")
		return
	}
	if c.Err != nil {
		t.Errorf("agenttest.CollectedStream: unexpected stream error: %v", c.Err)
	}
	for _, chunk := range c.Chunks {
		if chunk.Type == v1beta.ChunkTypeError {
			t.Errorf("agenttest.CollectedStream: unexpected error chunk: %v", chunk.Error)
		}
	}
}

// AssertHasType fails the test if no emitted chunk has type ct.
func (c *CollectedStream) AssertHasType(t testing.TB, ct v1beta.ChunkType) {
	t.Helper()
	if c != nil {
		for _, chunk := range c.Chunks {
			if chunk.Type == ct {
				return
			}
		}
	}
	t.Errorf("agenttest.CollectedStream: expected chunk type %q, got types %v", ct, c.Types())
}

// AssertTypes fails the test if the stream's emitted chunk types do not exactly match expected.
func (c *CollectedStream) AssertTypes(t testing.TB, expected ...v1beta.ChunkType) {
	t.Helper()
	got := c.Types()
	if len(got) == 0 && len(expected) == 0 {
		return
	}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("agenttest.CollectedStream: chunk types mismatch\n  want: %v\n  got:  %v", expected, got)
	}
}

// AssertOrder fails the test if expected does not appear as an ordered subsequence
// within the stream's emitted chunk types.
func (c *CollectedStream) AssertOrder(t testing.TB, expected ...v1beta.ChunkType) {
	t.Helper()
	if len(expected) == 0 {
		return
	}
	got := c.Types()
	idx := 0
	for _, ct := range got {
		if ct == expected[idx] {
			idx++
			if idx == len(expected) {
				return
			}
		}
	}
	t.Errorf("agenttest.CollectedStream: chunk types did not appear in expected order\n  want subsequence: %v\n  got:              %v", expected, got)
}

// AssertEndsWithDone fails the test if the stream did not emit ChunkTypeDone as its final chunk.
func (c *CollectedStream) AssertEndsWithDone(t testing.TB) {
	t.Helper()
	if c == nil || len(c.Chunks) == 0 {
		t.Error("agenttest.CollectedStream: expected stream to end with done chunk, got empty stream")
		return
	}
	last := c.Chunks[len(c.Chunks)-1].Type
	if last != v1beta.ChunkTypeDone {
		t.Errorf("agenttest.CollectedStream: expected final chunk type %q, got %q (all: %v)", v1beta.ChunkTypeDone, last, c.Types())
	}
}

// AssertTextContains fails the test if the concatenated stream text does not contain substr.
func (c *CollectedStream) AssertTextContains(t testing.TB, substr string) {
	t.Helper()
	text := c.Text()
	if !strings.Contains(text, substr) {
		t.Errorf("agenttest.CollectedStream: expected text to contain %q, got %q", substr, text)
	}
}
