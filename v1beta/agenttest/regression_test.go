package agenttest

import (
	"context"
	"reflect"
	"runtime"
	"testing"

	"github.com/agenticgokit/agenticgokit/v1beta"
)

func TestInlineProviderSurvivesGC(t *testing.T) {
	for _, name := range []string{"Option", "LLMConfig"} {
		t.Run(name, func(t *testing.T) {
			var cfg *v1beta.Config
			if name == "Option" {
				opt := NewProvider().Respond("hello").Option()
				runtime.GC()
				cfg = v1beta.NewConfig("inline", opt)
			} else {
				cfg = v1beta.NewConfig("inline")
				cfg.LLM = NewProvider().Respond("hello").LLMConfig()
			}
			runtime.GC()
			agent, err := v1beta.NewBuilder("inline").WithConfig(cfg).Build()
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			defer agent.Cleanup(ctx)
			res, err := agent.Run(ctx, "greet me")
			if err != nil {
				t.Fatal(err)
			}
			if res.Content != "hello" {
				t.Fatalf("got %q, want scripted response", res.Content)
			}
		})
	}
}

func TestMemorySessionIsolation(t *testing.T) {
	mem := NewMemory().Seed("shared")
	for _, id := range []string{"a", "b"} {
		ctx := mem.SetSession(context.Background(), id)
		if err := mem.Store(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := mem.AddMessage(ctx, "user", id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b"} {
		ctx := mem.SetSession(context.Background(), id)
		entries, err := mem.Query(ctx, "")
		if err != nil || len(entries) != 2 || entries[0].Content != "shared" || entries[1].Content != id {
			t.Fatalf("session %s query returned %v, %v", id, entries, err)
		}
		rag, err := mem.BuildContext(ctx, "")
		if err != nil || !reflect.DeepEqual(rag.PersonalMemory, entries) || !reflect.DeepEqual(rag.ChatHistory, []string{"user: " + id}) {
			t.Fatalf("session %s context returned %v, %v", id, rag, err)
		}
		history, err := mem.GetHistory(ctx, 1)
		if err != nil || len(history) != 1 || history[0].Content != id {
			t.Fatalf("session %s history returned %v, %v", id, history, err)
		}
	}
}

func TestToolSnapshotsCopyTypedContainers(t *testing.T) {
	payload := func() []map[string]interface{} {
		return []map[string]interface{}{{"ids": []int{1}, "labels": map[string]string{"a": "original"}}}
	}
	mutate := func(value interface{}) {
		row := value.([]map[string]interface{})[0]
		row["ids"].([]int)[0] = 2
		row["labels"].(map[string]string)["a"] = "changed"
	}
	canned := payload()
	tool := NewTool("copy", "copy").WithResult(canned)
	mutate(canned)
	input := payload()
	result, err := tool.Execute(context.Background(), map[string]interface{}{"rows": input})
	if err != nil {
		t.Fatal(err)
	}
	mutate(input)
	mutate(result.Content)
	call := tool.Calls()[0]
	mutate(call.Args["rows"])
	mutate(call.Result.Content)
	stored, _ := tool.LastCall()
	if !reflect.DeepEqual(stored.Args["rows"], payload()) || !reflect.DeepEqual(stored.Result.Content, payload()) {
		t.Fatalf("recorded data changed: args %v, result %v", stored.Args, stored.Result)
	}
}

func TestToolArgumentIntegerPrecision(t *testing.T) {
	const id int64 = 1 << 53
	for _, tc := range []struct {
		got, want interface{}
		match     bool
	}{
		{id, id + 1, false},
		{id, uint64(id + 1), false},
		{float64(id), id + 1, false},
		{id + 1, float64(id), false},
		{id, float64(id), true},
		{id + 1, uint64(id + 1), true},
	} {
		if argsMatch(map[string]interface{}{"id": tc.got}, map[string]interface{}{"id": tc.want}) != tc.match {
			t.Errorf("matching %v and %v: want %v", tc.got, tc.want, tc.match)
		}
	}
}
