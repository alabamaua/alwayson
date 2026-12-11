package reflection

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/analyzer"
	"github.com/triageagent-dev/alwayson/internal/issue"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
	"github.com/triageagent-dev/alwayson/internal/observe"
	"github.com/triageagent-dev/alwayson/internal/rules"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

// ---- fakes ----

type rememberCall struct {
	Text, Title, Typ, About, TTL string
	Extra                        map[string]string
}

type fakeMemory struct {
	mu        sync.Mutex
	notes     []xray.Note
	remembers []rememberCall
	searches  []string
	forgets   int // the loop must never forget directly; Memory has no forget
}

func (f *fakeMemory) Remember(_ context.Context, text, title, typ, about, ttl string, extra map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := map[string]string{}
	for k, v := range extra {
		cp[k] = v
	}
	f.remembers = append(f.remembers, rememberCall{text, title, typ, about, ttl, cp})
	return nil
}

func (f *fakeMemory) Recall(context.Context, string, int) ([]xray.Note, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]xray.Note(nil), f.notes...), nil
}

func (f *fakeMemory) SearchMemory(_ context.Context, query, attr string, _ int) ([]xray.Note, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches = append(f.searches, attr)
	k, v, _ := strings.Cut(attr, "=")
	var out []xray.Note
	for _, n := range f.notes {
		if attr != "" && n.Attrs[k] != v {
			continue
		}
		// Search previews are short; GetMemoryNote has the full text.
		n.Text = trim(n.Text, 20)
		out = append(out, n)
	}
	return out, nil
}

func (f *fakeMemory) GetMemoryNote(_ context.Context, qn string) (*xray.Note, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.notes {
		if n.QN == qn {
			n := n
			return &n, nil
		}
	}
	return nil, nil
}

func (f *fakeMemory) byType(typ string) []rememberCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rememberCall
	for _, r := range f.remembers {
		if r.Typ == typ {
			out = append(out, r)
		}
	}
	return out
}

const promptText = "You are the reflection loop. Decide what the platform should remember. This text is long enough to be truncated in previews."

func withPrompt(m *fakeMemory) *fakeMemory {
	m.notes = append(m.notes, xray.Note{
		QN:    "session//notes::prompt-1",
		Text:  promptText,
		Attrs: map[string]string{"type": PromptType, "workspace": PromptWorkspace, "memory_key": PromptMemoryKey("reflection-system-prompt")},
	})
	return m
}

type fakeLLM struct {
	mu    sync.Mutex
	steps []LLMResponse
	reqs  []LLMRequest
}

func (f *fakeLLM) Generate(_ context.Context, req LLMRequest) (LLMResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	if len(f.steps) == 0 {
		return LLMResponse{}, errors.New("fake llm: no more steps")
	}
	r := f.steps[0]
	f.steps = f.steps[1:]
	return r, nil
}

func (f *fakeLLM) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func submit(args map[string]any) LLMResponse {
	return LLMResponse{Calls: []ToolCall{{ID: "s", Name: toolSubmit, Args: args}}, Model: "gemini-3.8-flash"}
}

type fakeAnnouncer struct {
	mu   sync.Mutex
	msgs []analyzer.TeamMessage
}

func (f *fakeAnnouncer) AnnounceMessage(_ context.Context, m analyzer.TeamMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, m)
	return nil
}

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type env struct {
	r     *Runner
	llm   *fakeLLM
	mem   *fakeMemory
	ann   *fakeAnnouncer
	store *issue.Store
	rules *rules.Store
	iss   issue.Issue
	other issue.Issue
}

func newEnv(t *testing.T, cfg Config, mem *fakeMemory, steps ...LLMResponse) *env {
	t.Helper()
	store := issue.NewStore()
	key := issue.Key{Service: "api", Reason: "BackOff", InvolvedKind: "Pod", InvolvedNamespace: "prod", InvolvedName: "api-1"}
	iss, _ := store.OpenOrAppend(key, "ws1", issue.ServiceInfo{Name: "api"}, issue.EventRef{EventName: "e1", Reason: "BackOff", Note: "Back-off restarting failed container api in pod api-1", Count: 3, At: t0}, issue.Warning, t0)
	okey := key
	okey.InvolvedName = "api-2"
	other, _ := store.OpenOrAppend(okey, "ws2", issue.ServiceInfo{Name: "api"}, issue.EventRef{EventName: "e2", Reason: "BackOff", Count: 1, At: t0}, issue.Warning, t0)
	evbuf := observe.NewEventBuffer(100)
	llm := &fakeLLM{steps: steps}
	ann := &fakeAnnouncer{}
	rs := rules.NewStore(10, 6*time.Hour, func() time.Time { return t0 })
	now := func() time.Time { return t0 }
	cfg.DefaultWorkspace = "ws1"
	cfg.StartDelay = -1
	r := New(cfg, Deps{
		LLM:       llm,
		Memory:    mem,
		Tools:     mcpserver.NewInternal(mcpserver.Sources{Issues: store, Events: evbuf, Now: now}, zerolog.Nop()),
		Prompt:    &PromptLoader{Mem: mem, Key: "reflection-system-prompt", TTL: time.Minute, Now: now},
		Issues:    store,
		Events:    evbuf,
		Announcer: ann,
		Rules:     rs,
		Now:       now,
	}, zerolog.Nop())
	return &env{r: r, llm: llm, mem: mem, ann: ann, store: store, rules: rs, iss: iss, other: other}
}

// ---- tests ----

func TestSummaryRequiredRejectsPass(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem,
		submit(map[string]any{"health_summary": ""}),
		submit(map[string]any{"health_summary": "   "}),
		submit(map[string]any{"memory": []any{}}),
	)
	_, err := e.r.RunPass(context.Background(), "ws1", "")
	if err == nil || !strings.Contains(err.Error(), "health_summary is required") {
		t.Fatalf("want summary-required error, got %v", err)
	}
	if n := len(mem.byType(ReflectionType)) + len(mem.byType("health")); n != 0 {
		t.Fatalf("rejected pass must not write memory, got %d writes", n)
	}
	rec, _ := e.r.Health().Get("ws1")
	if rec.Summary != "" || rec.LastError == "" {
		t.Fatalf("health record after failure = %+v", rec)
	}
}

func TestSummaryRepairedAndTrimmedToTwoSentences(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem,
		submit(map[string]any{"health_summary": ""}),
		submit(map[string]any{"health_summary": "One issue is open on api. Nothing else stands out. A third sentence."}),
	)
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Summary != "One issue is open on api. Nothing else stands out." {
		t.Fatalf("summary = %q", rec.Summary)
	}
	// The repair turn forces submit_reflection.
	if got := e.llm.reqs[1].ForceTool; got != toolSubmit {
		t.Fatalf("repair turn ForceTool = %q", got)
	}
	if h := mem.byType("health"); len(h) != 1 || h[0].Extra["memory_key"] != "health" || h[0].Extra["workspace"] != "ws1" {
		t.Fatalf("health note = %+v", h)
	}
	list := e.r.Health().ListHealth()
	if len(list) != 1 || list[0]["summary"] != rec.Summary {
		t.Fatalf("ListHealth = %+v", list)
	}
}

func TestMemoryCapThreePerPass(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	var ops []any
	for _, k := range []string{"a-fact", "b-fact", "c-fact", "d-fact", "e-fact"} {
		ops = append(ops, map[string]any{"op": "add", "key": k, "kind": "pattern", "statement": "api restarts after every deploy of " + k})
	}
	// Even if the flag asks for more, the hard cap is 3.
	e := newEnv(t, Config{MaxMemoryWrites: 10}, mem, submit(map[string]any{"health_summary": "Stable.", "memory": ops}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	got := mem.byType(ReflectionType)
	if len(got) != 3 || rec.MemoryWritten != 3 || rec.MemorySkipped != 2 {
		t.Fatalf("writes=%d written=%d skipped=%d", len(got), rec.MemoryWritten, rec.MemorySkipped)
	}
	for _, w := range got {
		if w.Extra["verified"] != "false" || w.Extra["check_status"] != "none" || w.Extra["status"] != StatusActive || !strings.HasPrefix(w.Extra["memory_key"], "reflection:") {
			t.Fatalf("unverified item attrs = %+v", w.Extra)
		}
	}
}

func TestNoiseAndInvalidKindNotSaved(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem, submit(map[string]any{"health_summary": "Stable.", "memory": []any{
		map[string]any{"op": "add", "key": "raw", "kind": "fact", "statement": "short"},
		map[string]any{"op": "add", "key": "bad-kind", "kind": "alert", "statement": "api is flapping a lot today"},
	}}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(mem.byType(ReflectionType)) != 0 || rec.MemorySkipped != 2 {
		t.Fatalf("noise must not be saved: %+v", mem.byType(ReflectionType))
	}
}

func TestClaimChecksSetVerified(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem, submit(map[string]any{"health_summary": "One open issue.", "memory": []any{
		map[string]any{"op": "add", "key": "api-has-open-issue", "kind": "fact", "statement": "api has an open BackOff issue in ws1",
			"check": map[string]any{"source": "issues", "args_json": `{"service":"api"}`, "expect": "exists"}},
		map[string]any{"op": "add", "key": "db-has-open-issue", "kind": "fact", "statement": "db has an open issue in ws1",
			"check": map[string]any{"source": "issues", "args_json": `{"service":"db"}`, "expect": "exists"}},
		map[string]any{"op": "add", "key": "deploys-cause-backoff", "kind": "theory", "statement": "api BackOff follows deploys"},
	}}))
	if _, err := e.r.RunPass(context.Background(), "ws1", ""); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]string{}
	for _, w := range mem.byType(ReflectionType) {
		got[w.Extra["memory_key"]] = w.Extra
	}
	if a := got["reflection:api-has-open-issue"]; a["verified"] != "true" || a["check_status"] != "passed" || a["memory_kind"] != "fact" {
		t.Fatalf("passing check attrs = %+v", a)
	}
	if b := got["reflection:db-has-open-issue"]; b["verified"] != "false" || b["check_status"] != "failed" || b["memory_kind"] != "theory" {
		t.Fatalf("failing check attrs = %+v", b)
	}
	if c := got["reflection:deploys-cause-backoff"]; c["verified"] != "false" || c["check_status"] != "none" {
		t.Fatalf("no-check attrs = %+v", c)
	}
}

func TestExpireAndReplaceGoThroughRemember(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	for _, k := range []string{"old-pattern", "wrong-theory", "to-replace"} {
		mem.notes = append(mem.notes, xray.Note{QN: "session//notes::" + k, Text: "statement for " + k,
			Attrs: map[string]string{"type": ReflectionType, "workspace": "ws1", "memory_key": "reflection:" + k, "memory_kind": "pattern", "status": "active"}})
	}
	e := newEnv(t, Config{}, mem, submit(map[string]any{"health_summary": "Stable.", "memory": []any{
		map[string]any{"op": "expire", "target": "old-pattern", "reason": "not seen for a week"},
		map[string]any{"op": "reject", "target": "wrong-theory", "reason": "disproved"},
		map[string]any{"op": "reject", "target": "unknown-item", "reason": "x"},
		map[string]any{"op": "replace", "target": "to-replace", "key": "new-key", "kind": "pattern", "statement": "api restarts within 5m of each deploy"},
	}}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, w := range mem.byType(ReflectionType) {
		status[w.Extra["memory_key"]] = w.Extra["status"]
	}
	want := map[string]string{
		"reflection:old-pattern":  StatusExpired,
		"reflection:wrong-theory": StatusRejected,
		"reflection:new-key":      StatusActive,
		"reflection:to-replace":   StatusSuperseded,
	}
	for k, v := range want {
		if status[k] != v {
			t.Fatalf("%s status = %q, want %q (all %+v)", k, status[k], v, status)
		}
	}
	if _, ok := status["reflection:unknown-item"]; ok {
		t.Fatal("unknown target must not be written")
	}
	if rec.MemoryWritten != 1 || rec.MemoryRetired != 2 || rec.MemorySkipped != 1 {
		t.Fatalf("counts = %+v", rec)
	}
	if mem.forgets != 0 {
		t.Fatal("reflection must not forget directly")
	}
}

func TestMessagesQuietByDefault(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem, submit(map[string]any{"health_summary": "Stable."}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.ann.msgs) != 0 || rec.MessagesSent != 0 {
		t.Fatalf("no messages expected, got %+v", e.ann.msgs)
	}
}

func TestMessagesGroupedByCauseAndDeduped(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	out := map[string]any{"health_summary": "api is degraded after a deploy.", "messages": []any{
		map[string]any{"title": "api restarts", "body": "pods restart", "cause": "Deploy 42", "severity": "warning", "issue_ids": []any{"iss-1"}},
		map[string]any{"title": "api 5xx", "body": "errors up", "cause": "deploy 42", "severity": "critical", "issue_ids": []any{"iss-2"}},
	}}
	e := newEnv(t, Config{}, mem, submit(out), submit(out))
	if _, err := e.r.RunPass(context.Background(), "ws1", ""); err != nil {
		t.Fatal(err)
	}
	if len(e.ann.msgs) != 1 {
		t.Fatalf("same cause must be one message, got %+v", e.ann.msgs)
	}
	m := e.ann.msgs[0]
	if m.Severity != "critical" || !strings.Contains(m.Body, "pods restart") || !strings.Contains(m.Body, "errors up") {
		t.Fatalf("grouped message = %+v", m)
	}
	// iss-2 belongs to ws2 and must not leak into a ws1 message.
	if len(m.IssueIDs) != 1 || m.IssueIDs[0] != e.iss.ID {
		t.Fatalf("issue ids = %v", m.IssueIDs)
	}
	if _, err := e.r.RunPass(context.Background(), "ws1", ""); err != nil {
		t.Fatal(err)
	}
	if len(e.ann.msgs) != 1 {
		t.Fatalf("already announced message repeated: %+v", e.ann.msgs)
	}
}

func TestOptionalActionsDisabledByDefault(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	cfg := Config{}
	if cfg.IssueActions || cfg.RulesEnabled {
		t.Fatal("optional actions must default to off")
	}
	e := newEnv(t, cfg, mem, submit(map[string]any{
		"health_summary": "Stable.",
		"issue_actions":  []any{map[string]any{"op": "close", "issue_id": "iss-1", "reason": "looks resolved"}},
		"rules":          []any{map[string]any{"action": "suppress", "reason": "noise", "match_reason": "BackOff", "ttl": "1h"}},
	}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := e.store.Get(e.iss.ID); issue.StatusOf(got) != issue.StatusOpen {
		t.Fatal("issue closed although --reflection-issue-actions is off")
	}
	if len(e.rules.Active()) != 0 || len(rec.Actions) != 0 || len(rec.Rules) != 0 {
		t.Fatalf("rules/actions applied while off: %+v %+v", rec.Actions, e.rules.Active())
	}
}

func TestIssueActionsEnabledAreValidated(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{IssueActions: true, RulesEnabled: true, MaxActions: 2}, mem, submit(map[string]any{
		"health_summary": "Stable.",
		"issue_actions": []any{
			map[string]any{"op": "close", "issue_id": "iss-2", "reason": "other workspace"},
			map[string]any{"op": "close", "issue_id": "iss-404", "reason": "unknown"},
			map[string]any{"op": "close", "issue_id": "iss-1"},
			map[string]any{"op": "close", "issue_id": "iss-1", "reason": "recovered for 2h"},
		},
		"rules": []any{
			map[string]any{"action": "suppress", "reason": "too broad"},
			map[string]any{"action": "downgrade", "reason": "known flapping", "match_reason": "BackOff", "ttl": "48h"},
		},
	}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := e.store.Get(e.other.ID); issue.StatusOf(got) != issue.StatusOpen {
		t.Fatal("issue from another workspace was closed")
	}
	got, _ := e.store.Get(e.iss.ID)
	if issue.StatusOf(got) != issue.StatusClosed || !strings.Contains(got.CloseReason, "recovered") {
		t.Fatalf("own issue not closed: %+v", got)
	}
	if len(rec.Actions) != 1 {
		t.Fatalf("actions = %v", rec.Actions)
	}
	active := e.rules.Active()
	if len(active) != 1 || active[0].Action != rules.ActionDowngrade || active[0].Expires.Sub(active[0].Created) != 6*time.Hour {
		t.Fatalf("rules = %+v", active)
	}
}

func TestDryRunAppliesNothing(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{IssueActions: true, RulesEnabled: true, DryRun: true}, mem, submit(map[string]any{
		"health_summary": "Stable.",
		"issue_actions":  []any{map[string]any{"op": "close", "issue_id": "iss-1", "reason": "recovered"}},
		"rules":          []any{map[string]any{"action": "suppress", "reason": "noise", "match_reason": "BackOff"}},
	}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := e.store.Get(e.iss.ID); issue.StatusOf(got) != issue.StatusOpen {
		t.Fatal("dry-run closed an issue")
	}
	if len(e.rules.Active()) != 0 || len(rec.Actions) != 1 || !strings.HasPrefix(rec.Actions[0], "dry-run") {
		t.Fatalf("dry-run result: actions=%v rules=%v", rec.Actions, e.rules.Active())
	}
}

func TestRisksPredictionAloneNotConfirmed(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem, submit(map[string]any{
		"health_summary": "Stable.",
		"risks": []any{
			map[string]any{"prediction": "disk full on db in 6h", "impact": "high", "business_impact": "checkout down"},
			map[string]any{"prediction": "api crashloop", "impact": "medium", "confirmed_by_issue": "iss-1"},
			map[string]any{"prediction": "other ws", "impact": "bogus", "confirmed_by_issue": "iss-2"},
		},
	}))
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Risks) != 3 || rec.Risks[0].Confirmed || !rec.Risks[1].Confirmed || rec.Risks[2].Confirmed || rec.Risks[2].Impact != "low" {
		t.Fatalf("risks = %+v", rec.Risks)
	}
}

func TestLastTurnForcesSubmit(t *testing.T) {
	explore := func() LLMResponse {
		return LLMResponse{Calls: []ToolCall{{ID: "x", Name: "get_issues", Args: map[string]any{"status": "open"}}}}
	}
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{MaxTurns: 3}, mem,
		explore(), explore(),
		submit(map[string]any{"health_summary": "One open issue on api."}),
	)
	if _, err := e.r.RunPass(context.Background(), "ws1", ""); err != nil {
		t.Fatal(err)
	}
	if len(e.llm.reqs) != 3 {
		t.Fatalf("llm calls = %d, want 3", len(e.llm.reqs))
	}
	for i, req := range e.llm.reqs {
		want := ""
		if i == 2 {
			want = toolSubmit
		}
		if req.ForceTool != want {
			t.Fatalf("turn %d ForceTool = %q, want %q", i, req.ForceTool, want)
		}
	}
}

func TestOutOfTurnsErrorReportsCounts(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{MaxTurns: 2}, mem,
		LLMResponse{Calls: []ToolCall{{ID: "x", Name: "get_issues"}}},
		LLMResponse{Calls: []ToolCall{{ID: "y", Name: "get_issues"}}},
	)
	_, err := e.r.RunPass(context.Background(), "ws1", "")
	if err == nil || !strings.Contains(err.Error(), "no submit_reflection call (model turns 2/2, tool calls 2)") {
		t.Fatalf("got %v", err)
	}
}

func TestToolLoopCallsInternalTools(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem,
		LLMResponse{Calls: []ToolCall{{ID: "1", Name: "get_issues", Args: map[string]any{"status": "open"}}, {ID: "2", Name: toolPredictions}}},
		submit(map[string]any{"health_summary": "One open issue on api."}),
	)
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec.ToolCalls != 2 || e.llm.calls() != 2 {
		t.Fatalf("tool calls=%d llm calls=%d", rec.ToolCalls, e.llm.calls())
	}
	last := e.llm.reqs[1].Turns[len(e.llm.reqs[1].Turns)-1]
	if last.Role != "tool" || len(last.Results) != 2 {
		t.Fatalf("last turn = %+v", last)
	}
	issues, _ := last.Results[0].Response["issues"].([]any)
	if len(issues) != 1 {
		t.Fatalf("get_issues must be scoped to ws1: %+v", last.Results[0].Response)
	}
	names := map[string]bool{}
	for _, d := range e.llm.reqs[0].Tools {
		names[d.Name] = true
	}
	for _, n := range []string{"get_issues", "get_events", "get_services", "get_health", "get_dependencies", toolRecall, toolSearchMemory, toolSubmit} {
		if !names[n] {
			t.Fatalf("tool %s not declared (have %v)", n, names)
		}
	}
	if names["update_code_graph"] || names["forget"] {
		t.Fatal("mutating x-ray tools must not be exposed")
	}
}

func TestPromptMissingFailsWithoutLLMCall(t *testing.T) {
	mem := &fakeMemory{}
	e := newEnv(t, Config{}, mem, submit(map[string]any{"health_summary": "Stable."}))
	_, err := e.r.RunPass(context.Background(), "ws1", "")
	if !errors.Is(err, ErrPromptMissing) {
		t.Fatalf("want ErrPromptMissing, got %v", err)
	}
	if e.llm.calls() != 0 {
		t.Fatal("model must not be called without a system prompt")
	}
}

func TestPromptLoadedFromMemoryAndCached(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem, submit(map[string]any{"health_summary": "Stable."}), submit(map[string]any{"health_summary": "Stable."}))
	if _, err := e.r.RunPass(context.Background(), "ws1", ""); err != nil {
		t.Fatal(err)
	}
	sys := e.llm.reqs[0].System
	if !strings.HasPrefix(sys, promptText) {
		t.Fatalf("system prompt must be the full x-ray note text, got %q", sys)
	}
	if !strings.Contains(mem.searches[0], "memory_key=prompt:reflection-system-prompt") {
		t.Fatalf("prompt lookup attr = %v", mem.searches)
	}
	before := 0
	for _, s := range mem.searches {
		if strings.HasPrefix(s, "memory_key=prompt:") {
			before++
		}
	}
	if _, err := e.r.RunPass(context.Background(), "ws1", ""); err != nil {
		t.Fatal(err)
	}
	after := 0
	for _, s := range mem.searches {
		if strings.HasPrefix(s, "memory_key=prompt:") {
			after++
		}
	}
	if after != before {
		t.Fatal("prompt should be served from cache within TTL")
	}
}

func TestPromptByQN(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	p := &PromptLoader{Mem: mem, QN: "session//notes::prompt-1"}
	text, err := p.Load(context.Background())
	if err != nil || text != promptText {
		t.Fatalf("Load by qn = %q, %v", text, err)
	}
	p = &PromptLoader{Mem: mem, QN: "session//notes::nope"}
	if _, err := p.Load(context.Background()); !errors.Is(err, ErrPromptMissing) {
		t.Fatalf("missing qn: %v", err)
	}
}

func TestSeedPrompt(t *testing.T) {
	mem := &fakeMemory{}
	if err := SeedPrompt(context.Background(), mem, "reflection-system-prompt", "  hello prompt  "); err != nil {
		t.Fatal(err)
	}
	w := mem.byType(PromptType)
	if len(w) != 1 || w[0].Text != "hello prompt" || w[0].TTL != "never" ||
		w[0].Extra["memory_key"] != "prompt:reflection-system-prompt" || w[0].Extra["workspace"] != PromptWorkspace {
		t.Fatalf("seed = %+v", w)
	}
	if err := SeedPrompt(context.Background(), mem, "k", "   "); err == nil {
		t.Fatal("empty seed must fail")
	}
}

func TestEarlyPassThrottle(t *testing.T) {
	s := Schedule{Interval: 3 * time.Hour, MinEarlyGap: 30 * time.Minute, StaleAfter: 6 * time.Hour}
	open := Snapshot{OpenIssues: []issue.Issue{{ID: "iss-1"}}, Fingerprint: "b"}
	quiet := Snapshot{Fingerprint: "a"}

	// First check: a workspace with open issues is reviewed.
	if run, why := s.Decide(t0, wsState{}, open); !run || why != TriggerScheduled {
		t.Fatalf("initial: %v %s", run, why)
	}
	// Quiet workspace with a fresh summary is left alone at the interval.
	st := wsState{lastPass: t0, lastFP: "a", summaryAt: t0}
	if run, _ := s.Decide(t0.Add(3*time.Hour), st, quiet); run {
		t.Fatal("quiet workspace with a fresh summary must not run")
	}
	// ...but an out-of-date summary needs review.
	if run, why := s.Decide(t0.Add(6*time.Hour), st, quiet); !run || why != TriggerScheduled {
		t.Fatalf("stale summary: %v %s", run, why)
	}
	// Change 10m after a pass: too soon (30m gap since last pass).
	changed := Snapshot{Fingerprint: "c"}
	if run, _ := s.Decide(t0.Add(10*time.Minute), st, changed); run {
		t.Fatal("early pass within 30m of the last pass")
	}
	// Change after 40m: early pass.
	if run, why := s.Decide(t0.Add(40*time.Minute), st, changed); !run || why != TriggerChange {
		t.Fatalf("early pass: %v %s", run, why)
	}
	// Another change 20m after that early pass: throttled.
	st2 := wsState{lastPass: t0.Add(40 * time.Minute), lastEarly: t0.Add(40 * time.Minute), lastFP: "c", summaryAt: t0}
	if run, _ := s.Decide(t0.Add(60*time.Minute), st2, Snapshot{Fingerprint: "d"}); run {
		t.Fatal("second early pass within 30m")
	}
	if run, why := s.Decide(t0.Add(71*time.Minute), st2, Snapshot{Fingerprint: "d"}); !run || why != TriggerChange {
		t.Fatalf("early pass after 31m: %v %s", run, why)
	}
	// No change, no early pass.
	if run, _ := s.Decide(t0.Add(90*time.Minute), st2, Snapshot{Fingerprint: "c"}); run {
		t.Fatal("unchanged state must not trigger an early pass")
	}
}

func TestTickThrottlesEarlyPasses(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	steps := []LLMResponse{}
	for i := 0; i < 5; i++ {
		steps = append(steps, submit(map[string]any{"health_summary": "Stable."}))
	}
	e := newEnv(t, Config{}, mem, steps...)
	now := t0
	e.r.d.Now = func() time.Time { return now }
	e.store.Close(e.other.ID, "test", t0) // only ws1 has open issues
	e.r.Tick(context.Background())        // initial scheduled pass (open issue)
	if e.llm.calls() != 1 {
		t.Fatalf("initial pass calls = %d", e.llm.calls())
	}
	add := func(name string) {
		key := issue.Key{Service: "api", Reason: "OOM", InvolvedKind: "Pod", InvolvedNamespace: "prod", InvolvedName: name}
		e.store.OpenOrAppend(key, "ws1", issue.ServiceInfo{Name: "api"}, issue.EventRef{Count: 1, At: now}, issue.Warning, now)
	}
	now = t0.Add(10 * time.Minute)
	add("api-3")
	e.r.Tick(context.Background())
	if e.llm.calls() != 1 {
		t.Fatal("change 10m after a pass must wait for the 30m gap")
	}
	now = t0.Add(30 * time.Minute)
	e.r.Tick(context.Background())
	if e.llm.calls() != 2 {
		t.Fatalf("change after 30m should run an early pass, calls=%d", e.llm.calls())
	}
	now = t0.Add(40 * time.Minute)
	add("api-4")
	e.r.Tick(context.Background())
	if e.llm.calls() != 2 {
		t.Fatal("second early pass within 30m")
	}
}

func TestBuildSnapshotEmptyWorkspaceMatchesDefault(t *testing.T) {
	iss := issue.Issue{ID: "iss-1", Workspace: "", Severity: issue.Critical, Status: issue.StatusOpen, Key: issue.Key{Service: "ate-api-server"}}
	snap := BuildSnapshot("cluster", "cluster", []issue.Issue{iss}, nil, nil, t0, time.Hour)
	if len(snap.OpenIssues) != 1 {
		t.Fatalf("empty issue workspace should match default, got %d", len(snap.OpenIssues))
	}
	other := issue.Issue{ID: "iss-2", Workspace: "other", Status: issue.StatusOpen}
	snap2 := BuildSnapshot("cluster", "cluster", []issue.Issue{other}, nil, nil, t0, time.Hour)
	if len(snap2.OpenIssues) != 0 {
		t.Fatal("other workspace must not be included")
	}
}

func TestDecideCriticalBypassAndQueue(t *testing.T) {
	s := Schedule{Interval: 3 * time.Hour, MinEarlyGap: 30 * time.Minute, StaleAfter: 6 * time.Hour, CriticalBypass: true}
	st := wsState{lastPass: t0, lastEarly: t0, lastFP: "old", summaryAt: t0, lastHigh: map[string]issue.Severity{}}
	high := Snapshot{
		Fingerprint: "new",
		OpenIssues: []issue.Issue{{
			ID: "iss-9", Severity: issue.Critical, Status: issue.StatusOpen,
		}},
	}
	d := s.DecideEx(t0.Add(10*time.Minute), st, high, DecisionOpts{FromIssueChange: true, PendingHigh: true})
	if !d.Run || d.Trigger != TriggerIssueChange || !d.Bypass {
		t.Fatalf("critical should bypass: %+v", d)
	}
	info := Snapshot{Fingerprint: "new2"}
	d = s.DecideEx(t0.Add(10*time.Minute), st, info, DecisionOpts{FromIssueChange: true, PendingHigh: false})
	if d.Run || d.Wait <= 0 || d.Trigger != TriggerIssueChange {
		t.Fatalf("non-high should be queued: %+v", d)
	}
	d = s.DecideEx(t0.Add(31*time.Minute), st, info, DecisionOpts{FromIssueChange: true, PendingHigh: false})
	if !d.Run || d.Trigger != TriggerIssueChange || d.Bypass {
		t.Fatalf("after gap should run without bypass: %+v", d)
	}
}

func TestTickCriticalBypassRunsEarly(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	steps := []LLMResponse{}
	for i := 0; i < 5; i++ {
		steps = append(steps, submit(map[string]any{"health_summary": "Degraded: open issues on api."}))
	}
	e := newEnv(t, Config{CriticalBypass: true}, mem, steps...)
	now := t0
	e.r.d.Now = func() time.Time { return now }
	e.store.Close(e.other.ID, "test", t0)
	e.r.Tick(context.Background())
	if e.llm.calls() != 1 {
		t.Fatalf("initial pass calls = %d", e.llm.calls())
	}
	now = t0.Add(10 * time.Minute)
	key := issue.Key{Service: "api", Reason: "OOM", InvolvedKind: "Pod", InvolvedNamespace: "prod", InvolvedName: "api-crit"}
	e.store.OpenOrAppend(key, "ws1", issue.ServiceInfo{Name: "api"}, issue.EventRef{Count: 1, At: now}, issue.Critical, now)
	e.r.Tick(context.Background())
	if e.llm.calls() != 2 {
		t.Fatalf("new critical should bypass the 30m gap, calls=%d", e.llm.calls())
	}
}

func TestIssueChangeHookDebounced(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	steps := []LLMResponse{}
	for i := 0; i < 5; i++ {
		steps = append(steps, submit(map[string]any{"health_summary": "Degraded: open critical issues on api."}))
	}
	e := newEnv(t, Config{IssueDebounce: 40 * time.Millisecond, MinEarlyGap: time.Hour, CriticalBypass: true}, mem, steps...)
	t.Cleanup(e.r.Stop)
	e.store.OnChange(e.r.NotifyIssueChange)
	now := t0
	e.r.d.Now = func() time.Time { return now }
	key := issue.Key{Service: "api", Reason: "OOM", InvolvedKind: "Pod", InvolvedNamespace: "prod", InvolvedName: "burst-1"}
	e.store.OpenOrAppend(key, "ws1", issue.ServiceInfo{Name: "api"}, issue.EventRef{Count: 1, At: now}, issue.Critical, now)
	key.InvolvedName = "burst-2"
	e.store.OpenOrAppend(key, "ws1", issue.ServiceInfo{Name: "api"}, issue.EventRef{Count: 1, At: now}, issue.Critical, now)
	if e.llm.calls() != 0 {
		t.Fatal("must debounce before the pass")
	}
	deadline := time.Now().Add(2 * time.Second)
	for e.llm.calls() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if e.llm.calls() != 1 {
		t.Fatalf("debounced burst should start one pass, calls=%d", e.llm.calls())
	}
	rec, _ := e.r.Health().Get("ws1")
	if rec.Trigger != TriggerIssueChange {
		t.Fatalf("trigger = %q", rec.Trigger)
	}
	text := e.llm.reqs[0].Turns[0].Text
	if !strings.Contains(text, "issue_change") {
		t.Fatalf("first turn missing issue_change: %s", text)
	}
}

func TestIssueChangeNonHighQueuedUntilGap(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	steps := []LLMResponse{}
	for i := 0; i < 5; i++ {
		steps = append(steps, submit(map[string]any{"health_summary": "One info issue is open on api."}))
	}
	e := newEnv(t, Config{
		IssueDebounce:  30 * time.Millisecond,
		MinEarlyGap:    150 * time.Millisecond,
		CriticalBypass: true,
		Interval:       3 * time.Hour,
	}, mem, steps...)
	t.Cleanup(e.r.Stop)
	now := t0
	e.r.d.Now = func() time.Time { return now }
	e.store.Close(e.other.ID, "test", t0)
	e.r.Tick(context.Background())
	if e.llm.calls() != 1 {
		t.Fatalf("scheduled = %d", e.llm.calls())
	}
	e.store.OnChange(e.r.NotifyIssueChange)
	now = t0.Add(10 * time.Millisecond)
	key := issue.Key{Service: "api", Reason: "Info", InvolvedKind: "Pod", InvolvedNamespace: "prod", InvolvedName: "info-1"}
	e.store.OpenOrAppend(key, "ws1", issue.ServiceInfo{Name: "api"}, issue.EventRef{Count: 1, At: now}, issue.Info, now)
	time.Sleep(80 * time.Millisecond)
	if e.llm.calls() != 1 {
		t.Fatalf("info change must wait for the gap, calls=%d", e.llm.calls())
	}
	now = t0.Add(200 * time.Millisecond)
	deadline := time.Now().Add(2 * time.Second)
	for e.llm.calls() == 1 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if e.llm.calls() != 2 {
		t.Fatalf("queued info change should run after the gap, calls=%d", e.llm.calls())
	}
	rec, _ := e.r.Health().Get("ws1")
	if rec.Trigger != TriggerIssueChange {
		t.Fatalf("trigger = %q", rec.Trigger)
	}
}

func TestFactsBlockInFirstTurn(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem, submit(map[string]any{"health_summary": "Degraded: one open warning issue on api."}))
	if _, err := e.r.RunPass(context.Background(), "ws1", ""); err != nil {
		t.Fatal(err)
	}
	text := e.llm.reqs[0].Turns[0].Text
	for _, want := range []string{"facts", "open_by_severity", "warning", e.iss.ID} {
		if !strings.Contains(text, want) {
			t.Fatalf("first turn missing %q: %s", want, text)
		}
	}
}

func TestHealthySummaryReaskedThenReplaced(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem,
		submit(map[string]any{"health_summary": "The workspace is currently healthy with no open issues or warning events reported."}),
		submit(map[string]any{"health_summary": "The workspace is currently healthy with no open issues."}),
	)
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.Summary, "Degraded:") || !strings.Contains(rec.Summary, e.iss.ID) {
		t.Fatalf("summary = %q", rec.Summary)
	}
	if e.llm.calls() != 2 {
		t.Fatalf("should re-ask once, calls=%d", e.llm.calls())
	}
}

func TestHealthySummaryAcceptedOnRepair(t *testing.T) {
	mem := withPrompt(&fakeMemory{})
	e := newEnv(t, Config{}, mem,
		submit(map[string]any{"health_summary": "The workspace is currently healthy with no open issues."}),
		submit(map[string]any{"health_summary": "Degraded: one open warning issue on api (iss-1)."}),
	)
	rec, err := e.r.RunPass(context.Background(), "ws1", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Summary != "Degraded: one open warning issue on api (iss-1)." {
		t.Fatalf("summary = %q", rec.Summary)
	}
}

func TestDeterministicSummary(t *testing.T) {
	snap := Snapshot{OpenIssues: []issue.Issue{
		{ID: "iss-1", Severity: issue.Critical, Status: issue.StatusOpen, Key: issue.Key{Service: "ate-api-server"}},
		{ID: "iss-2", Severity: issue.Critical, Status: issue.StatusOpen, Service: issue.ServiceInfo{Name: "ate-api-server"}},
	}}
	got := DeterministicSummary(snap)
	want := "Degraded: 2 open critical issues on ate-api-server (iss-1, iss-2)."
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
