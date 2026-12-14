package server

import (
	"context"
)

// Extra wraps a base ToolRunner with more runners (scheduler, actors). Their
// tools are listed after the base tools; a call goes to the first extra
// runner that lists the name, otherwise to the base.
type Extra struct {
	base   ToolRunner
	extras []ToolRunner
}

// WithExtra returns base plus extras. nil extras are skipped.
func WithExtra(base ToolRunner, extras ...ToolRunner) ToolRunner {
	e := &Extra{base: base}
	for _, x := range extras {
		if x != nil {
			e.extras = append(e.extras, x)
		}
	}
	if len(e.extras) == 0 {
		return base
	}
	return e
}

// Specs implements ToolRunner.
func (e *Extra) Specs() []ToolSpec {
	var out []ToolSpec
	seen := map[string]bool{}
	for _, x := range e.extras {
		for _, s := range x.Specs() {
			if !seen[s.Name] {
				seen[s.Name] = true
				out = append(out, s)
			}
		}
	}
	var base []ToolSpec
	if e.base != nil {
		for _, s := range e.base.Specs() {
			if !seen[s.Name] {
				base = append(base, s)
			}
		}
	}
	return append(base, out...)
}

// Call implements ToolRunner.
func (e *Extra) Call(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	for _, x := range e.extras {
		for _, s := range x.Specs() {
			if s.Name == name {
				return x.Call(ctx, name, args)
			}
		}
	}
	if e.base == nil {
		return nil, errUnknownTool(name)
	}
	return e.base.Call(ctx, name, args)
}

type errUnknownTool string

func (e errUnknownTool) Error() string { return "unknown tool \"" + string(e) + "\"" }
