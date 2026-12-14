package scheduler

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/xray"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time                 { return c.t }
func (c *clock) add(d time.Duration)            { c.t = c.t.Add(d) }
func newClock() *clock                          { return &clock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)} }
func opts(c *clock) Options                     { return Options{Workspace: "abox", Now: c.now, Log: zerolog.Nop()} }
func (e *fakeExec) count() int                  { e.mu.Lock(); defer e.mu.Unlock(); return len(e.prompts) }
func (m *fakeMem) notes(typ string) []xray.Note { return m.byType[typ] }

type fakeExec struct {
	mu      sync.Mutex
	prompts []string
	err     error
}

func (e *fakeExec) Execute(_ context.Context, p string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.prompts = append(e.prompts, p)
	if e.err != nil {
		return "", e.err
	}
	return "all good", nil
}

// fakeMem keeps the latest note per memory_key, like x-ray's Remember.
type fakeMem struct {
	byKey  map[string]xray.Note
	byType map[string][]xray.Note
}

func newMem() *fakeMem {
	return &fakeMem{byKey: map[string]xray.Note{}, byType: map[string][]xray.Note{}}
}

func (m *fakeMem) Remember(_ context.Context, text, title, typ, _, _ string, extra map[string]string) error {
	attrs := map[string]string{"type": typ}
	for k, v := range extra {
		attrs[k] = v
	}
	m.byKey[extra["memory_key"]] = xray.Note{Text: text, Title: title, Attrs: attrs}
	m.byType = map[string][]xray.Note{}
	for _, n := range m.byKey {
		m.byType[n.Attrs["type"]] = append(m.byType[n.Attrs["type"]], n)
	}
	return nil
}

func (m *fakeMem) SearchMemory(_ context.Context, _, attr string, _ int) ([]xray.Note, error) {
	return m.byType[strings.TrimPrefix(attr, "type=")], nil
}

func TestScheduleAndRun(t *testing.T) {
	c, ex, mem := newClock(), &fakeExec{}, newMem()
	s := New(ex, mem, opts(c))
	ctx := context.Background()
	j, err := s.Schedule(ctx, Request{In: "5 min"})
	if err != nil {
		t.Fatal(err)
	}
	if j.Kind != KindClusterReport || !j.DueAt.Equal(c.t.Add(5*time.Minute)) {
		t.Fatalf("job = %+v", j)
	}
	s.RunDue(ctx)
	if ex.count() != 0 {
		t.Fatal("ran before due")
	}
	c.add(5 * time.Minute)
	s.RunDue(ctx)
	if ex.count() != 1 || !strings.Contains(ex.prompts[0], "cluster report") {
		t.Fatalf("prompts = %v", ex.prompts)
	}
	if got := s.Jobs()[0]; got.Status != StatusDone || got.LastResult != "all good" || got.Runs != 1 {
		t.Fatalf("after run = %+v", got)
	}
	if len(mem.notes(NoteTypeReport)) != 1 {
		t.Fatal("report not saved in memory")
	}
	if n := mem.notes(NoteTypeJob); len(n) != 1 || n[0].Attrs["status"] != StatusDone {
		t.Fatalf("job note = %+v", n)
	}
	if len(s.Runs()) != 1 {
		t.Fatal("run not kept")
	}
}

func TestRepeatAndCancel(t *testing.T) {
	c, ex := newClock(), &fakeExec{}
	s := New(ex, nil, opts(c))
	ctx := context.Background()
	j, err := s.Schedule(ctx, Request{In: "1m", Every: "30m", Kind: KindPrompt, Prompt: "check flux"})
	if err != nil {
		t.Fatal(err)
	}
	c.add(time.Minute)
	s.RunDue(ctx)
	got := s.Jobs()[0]
	if got.Status != StatusPending || !got.DueAt.Equal(c.t.Add(30*time.Minute)) {
		t.Fatalf("repeat = %+v", got)
	}
	if _, err := s.Cancel(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	c.add(time.Hour)
	s.RunDue(ctx)
	if ex.count() != 1 {
		t.Fatalf("ran %d times after cancel", ex.count())
	}
}

func TestFailureRecorded(t *testing.T) {
	c, ex := newClock(), &fakeExec{err: errors.New("model down")}
	s := New(ex, nil, opts(c))
	if _, err := s.Schedule(context.Background(), Request{In: "1m"}); err != nil {
		t.Fatal(err)
	}
	c.add(time.Minute)
	s.RunDue(context.Background())
	if got := s.Jobs()[0]; got.Status != StatusFailed || got.LastError != "model down" {
		t.Fatalf("job = %+v", got)
	}
}

func TestValidation(t *testing.T) {
	c := newClock()
	o := opts(c)
	o.MaxJobs = 1
	s := New(&fakeExec{}, nil, o)
	ctx := context.Background()
	for _, r := range []Request{
		{},
		{In: "10s"},
		{In: "30d"},
		{In: "5m", At: "2026-12-15T13:00:00Z"},
		{In: "5m", Every: "1m"},
		{In: "5m", Kind: KindPrompt},
		{In: "5m", Kind: "rm -rf"},
		{At: "tomorrow"},
	} {
		if _, err := s.Schedule(ctx, r); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	if _, err := s.Schedule(ctx, Request{At: "2026-12-15T13:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Schedule(ctx, Request{In: "5m"}); err == nil {
		t.Error("MaxJobs not enforced")
	}
}

func TestLoadFromMemory(t *testing.T) {
	c, mem := newClock(), newMem()
	ctx := context.Background()
	s1 := New(&fakeExec{}, mem, opts(c))
	soon, _ := s1.Schedule(ctx, Request{In: "5m", Title: "soon"})
	old, _ := s1.Schedule(ctx, Request{In: "1m", Title: "old"})
	rep, _ := s1.Schedule(ctx, Request{In: "1m", Every: "1h", Title: "repeat"})
	cancelled, _ := s1.Schedule(ctx, Request{In: "5m"})
	_, _ = s1.Cancel(ctx, cancelled.ID)

	// restart 2h later: "soon" is overdue beyond grace too, so use a 10m restart first
	c.add(10 * time.Minute)
	ex := &fakeExec{}
	s2 := New(ex, mem, opts(c))
	if err := s2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	ids := map[string]Job{}
	for _, j := range s2.Jobs() {
		ids[j.ID] = j
	}
	if ids[soon.ID].Status != StatusPending || ids[old.ID].Status != StatusPending || ids[rep.ID].Status != StatusPending {
		t.Fatalf("loaded = %+v", ids)
	}
	if _, ok := ids[cancelled.ID]; ok {
		t.Fatal("cancelled job reloaded")
	}
	s2.RunDue(ctx)
	if ex.count() != 3 {
		t.Fatalf("overdue jobs ran %d times, want 3", ex.count())
	}

	// a one-shot job overdue past the grace period is missed
	c3 := newClock()
	mem3 := newMem()
	s3 := New(&fakeExec{}, mem3, opts(c3))
	j3, _ := s3.Schedule(ctx, Request{In: "1m"})
	c3.add(3 * time.Hour)
	ex4 := &fakeExec{}
	s4 := New(ex4, mem3, opts(c3))
	if err := s4.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s4.Jobs()[0]; got.ID != j3.ID || got.Status != StatusMissed {
		t.Fatalf("missed = %+v", got)
	}
	s4.RunDue(ctx)
	if ex4.count() != 0 {
		t.Fatal("missed job ran")
	}
}

func TestParseDelay(t *testing.T) {
	for in, want := range map[string]time.Duration{"5m": 5 * time.Minute, "5 min": 5 * time.Minute, "2 hours": 2 * time.Hour, "1 day": 24 * time.Hour, "90s": 90 * time.Second} {
		if got, err := ParseDelay(in); err != nil || got != want {
			t.Errorf("ParseDelay(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "soon", "-5m", "0 min"} {
		if _, err := ParseDelay(in); err == nil {
			t.Errorf("ParseDelay(%q) accepted", in)
		}
	}
}

func TestLoopRunsJob(t *testing.T) {
	ex := &fakeExec{}
	s := New(ex, nil, Options{Log: zerolog.Nop(), MinDelay: time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	if _, err := s.Schedule(ctx, Request{In: "50ms"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for ex.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if ex.count() != 1 {
		t.Fatal("loop did not run the job")
	}
}
