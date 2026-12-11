package chat

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/triageagent-dev/alwayson/internal/llm"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

type fakeLLM struct {
	reqs  []llm.Request
	resps []llm.Response
}

func (f *fakeLLM) Generate(_ context.Context, r llm.Request) (llm.Response, error) {
	f.reqs = append(f.reqs, r)
	if len(f.resps) == 0 {
		return llm.Response{}, errors.New("no more responses")
	}
	out := f.resps[0]
	f.resps = f.resps[1:]
	return out, nil
}

type fakeTools struct{ calls []string }

func (f *fakeTools) Specs() []mcpserver.ToolSpec {
	return []mcpserver.ToolSpec{{Name: "get_issues", Description: "issues"}, {Name: "get_events", Description: "events"}, {Name: "get_dependencies", Description: "deps"}}
}

func (f *fakeTools) Call(_ context.Context, name string, _ map[string]any) (map[string]any, error) {
	f.calls = append(f.calls, name)
	return map[string]any{"issues": []map[string]any{{"issue_id": "iss-1"}}, "total": 1}, nil
}

type fakePrompt struct {
	text string
	err  error
}

func (p fakePrompt) Load(context.Context) (string, error) { return p.text, p.err }

type fakeMem struct{}

func (fakeMem) Recall(context.Context, string, int) ([]xray.Note, error) {
	return []xray.Note{{QN: "q1", Text: "fact"}}, nil
}
func (fakeMem) SearchMemory(context.Context, string, string, int) ([]xray.Note, error) {
	return nil, nil
}

func TestRunCallsToolsThenAnswers(t *testing.T) {
	model := &fakeLLM{resps: []llm.Response{
		{Calls: []llm.ToolCall{{ID: "1", Name: "get_issues", Args: map[string]any{"status": "open"}}}},
		{Text: "One open issue: iss-1.", Model: "gemini-3-flash-preview"},
	}}
	tools := &fakeTools{}
	e := &Engine{LLM: model, Model: "gemini-3-flash-preview", Tools: tools, Memory: fakeMem{}, Prompt: fakePrompt{text: "PROMPT FROM XRAY"}}
	var evs []Event
	if err := e.Run(context.Background(), []Message{{Role: "user", Text: "what is open?"}}, func(ev Event) { evs = append(evs, ev) }); err != nil {
		t.Fatal(err)
	}
	if len(tools.calls) != 1 || tools.calls[0] != "get_issues" {
		t.Fatalf("tool calls = %v", tools.calls)
	}
	if model.reqs[0].System != "PROMPT FROM XRAY" {
		t.Fatalf("system prompt not from x-ray: %q", model.reqs[0].System)
	}
	var names []string
	for _, d := range model.reqs[0].Tools {
		names = append(names, d.Name)
	}
	got := strings.Join(names, ",")
	if got != "get_issues,get_events,get_dependencies,recall_memory,search_memory" {
		t.Fatalf("tools offered = %s", got)
	}
	types := ""
	for _, ev := range evs {
		types += ev.Type + " "
	}
	if types != "tool text done " {
		t.Fatalf("events = %q", types)
	}
	if evs[1].Text != "One open issue: iss-1." {
		t.Fatalf("text = %q", evs[1].Text)
	}
}

func TestFallbackPrompt(t *testing.T) {
	e := &Engine{Tools: &fakeTools{}, Prompt: fakePrompt{err: errors.New("missing")}}
	if e.SystemPrompt(context.Background()) != FallbackPrompt {
		t.Fatal("want fallback prompt when x-ray prompt is missing")
	}
}

// Which upstream tools are allowed is decided by the tool runner
// (--mcp-allow-tools in the gateway); chat hands every other name to it.
type gatedTools struct{ fakeTools }

func (g *gatedTools) Call(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	if name != "xray_remember" {
		return nil, errors.New("tool not allowed")
	}
	return g.fakeTools.Call(ctx, name, args)
}

func TestUnknownToolGoesToToolRunner(t *testing.T) {
	g := &gatedTools{}
	e := &Engine{Tools: g}
	if out := e.CallTool(context.Background(), "xray_forget", nil); out["error"] == nil {
		t.Fatalf("runner rejection must surface, got %v", out)
	}
	if out := e.CallTool(context.Background(), "xray_remember", nil); out["error"] != nil || len(g.calls) != 1 {
		t.Fatalf("allowed tool must reach the runner, got %v calls=%v", out, g.calls)
	}
	if out := (&Engine{}).CallTool(context.Background(), "xray_remember", nil); out["error"] == nil {
		t.Fatal("no tool runner must be an error")
	}
}

func TestRunWithoutModel(t *testing.T) {
	e := &Engine{}
	var last Event
	if err := e.Run(context.Background(), []Message{{Role: "user", Text: "hi"}}, func(ev Event) { last = ev }); err == nil || last.Type != "error" {
		t.Fatalf("want error event, got %v %v", err, last)
	}
}

func TestToolBudget(t *testing.T) {
	call := llm.Response{Calls: []llm.ToolCall{{Name: "get_events"}, {Name: "get_events"}, {Name: "get_events"}}}
	model := &fakeLLM{resps: []llm.Response{call, {Text: "done"}}}
	tools := &fakeTools{}
	e := &Engine{LLM: model, Tools: tools, MaxToolCalls: 2}
	if err := e.Run(context.Background(), []Message{{Role: "user", Text: "x"}}, func(Event) {}); err != nil {
		t.Fatal(err)
	}
	if len(tools.calls) != 2 {
		t.Fatalf("budget not enforced: %d calls", len(tools.calls))
	}
	if model.reqs[1].Tools != nil {
		t.Fatal("tools must be withdrawn after the budget is exhausted")
	}
}

func TestCallGetDependenciesAllowed(t *testing.T) {
	tools := &fakeTools{}
	e := &Engine{Tools: tools}
	out := e.CallTool(context.Background(), "get_dependencies", map[string]any{"name": "api"})
	if _, ok := out["error"]; ok {
		t.Fatalf("get_dependencies must be allowed, got %v", out)
	}
	if len(tools.calls) != 1 || tools.calls[0] != "get_dependencies" {
		t.Fatalf("calls = %v", tools.calls)
	}
}
