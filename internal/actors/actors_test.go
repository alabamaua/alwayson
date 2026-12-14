package actors

import (
	"context"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls [][]string
	out   map[string]string
}

func (f *fakeRunner) Run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, args)
	return f.out[strings.Join(args, " ")], nil
}

const listOut = `NAME             ATESPACE   STATE       ACTOR            AGE
sample-6b77f8    default    Suspended   sample-6b77f8    13m
alwayson         default    Running     alwayson         18m
`

const describeOut = `Name:         alwayson
Atespace:     default
State:        Running
Actor:        alwayson
Image:        localhost:5001/alwayson@sha256:abc
Gateway:      alwayson
Resources:    cpu=500m memory=768Mi
Commands:     [/entrypoint.sh --secret-ish]

Conditions:
  TYPE            STATUS  REASON         MESSAGE
  Ready           True    TaskRunning    Task is running and ready
`

func TestListAndDescribe(t *testing.T) {
	f := &fakeRunner{out: map[string]string{"get tasks": listOut, "describe task alwayson": describeOut}}
	m := New(f, Options{})
	got, err := m.List(context.Background())
	if err != nil || len(got) != 2 || got[0].Name != "sample-6b77f8" || got[0].State != "Suspended" || got[1].Age != "18m" {
		t.Fatalf("List = %+v, %v", got, err)
	}
	d, err := m.Describe(context.Background(), "alwayson")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != "Running" || d.Image == "" || len(d.Conditions) != 1 || d.Conditions[0].Message != "Task is running and ready" {
		t.Fatalf("Describe = %+v", d)
	}
}

func TestActionsGuarded(t *testing.T) {
	f := &fakeRunner{out: map[string]string{}}
	ctx := context.Background()
	if err := New(f, Options{}).Suspend(ctx, "sample"); err == nil {
		t.Fatal("suspend allowed without Actions")
	}
	m := New(f, Options{Actions: true, Self: "alwayson"})
	if err := m.Suspend(ctx, "alwayson"); err == nil {
		t.Fatal("suspended own task")
	}
	if err := m.Resume(ctx, "--help"); err == nil {
		t.Fatal("accepted a flag as a name")
	}
	if err := m.Suspend(ctx, "sample"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || strings.Join(f.calls[0], " ") != "suspend task sample" {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestToolsHideActions(t *testing.T) {
	m := New(&fakeRunner{}, Options{Actions: true})
	if n := len(Tools{M: m}.Specs()); n != 4 {
		t.Fatalf("specs = %d, want 4", n)
	}
	if n := len(Tools{M: m, ReadOnly: true}.Specs()); n != 2 {
		t.Fatalf("read-only specs = %d, want 2", n)
	}
	if _, err := (Tools{M: m, ReadOnly: true}).Call(context.Background(), ToolSuspend, map[string]any{"name": "x"}); err == nil {
		t.Fatal("read-only tools suspended")
	}
}
