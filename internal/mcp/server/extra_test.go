package server

import (
	"context"
	"testing"
)

type stubRunner struct {
	name string
	hit  *string
}

func (s stubRunner) Specs() []ToolSpec { return []ToolSpec{{Name: s.name}} }
func (s stubRunner) Call(_ context.Context, name string, _ map[string]any) (map[string]any, error) {
	*s.hit = s.name
	return map[string]any{"by": s.name}, nil
}

func TestWithExtraRoutes(t *testing.T) {
	var hit string
	base := stubRunner{name: "get_issues", hit: &hit}
	r := WithExtra(base, nil, stubRunner{name: "schedule_task", hit: &hit})
	if n := len(r.Specs()); n != 2 {
		t.Fatalf("specs = %d", n)
	}
	if _, _ = r.Call(context.Background(), "schedule_task", nil); hit != "schedule_task" {
		t.Fatalf("hit %q", hit)
	}
	// names not listed by an extra (e.g. upstream k8s_* tools) go to the base
	if _, _ = r.Call(context.Background(), "k8s_pods_list", nil); hit != "get_issues" {
		t.Fatalf("hit %q", hit)
	}
	if WithExtra(base) != ToolRunner(base) {
		t.Fatal("no extras should return base")
	}
}
