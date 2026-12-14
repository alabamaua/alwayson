package actors

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
)

// Tool names.
const (
	ToolList    = "list_actors"
	ToolGet     = "get_actor"
	ToolSuspend = "suspend_actor"
	ToolResume  = "resume_actor"
)

type listArgs struct {
	State string `json:"state,omitempty" jsonschema:"only actors in this state, e.g. Running or Suspended"`
}

type nameArgs struct {
	Name string `json:"name" jsonschema:"AX task name"`
}

// Tools exposes a Manager as chat tools. ReadOnly hides suspend/resume
// (used for scheduled jobs).
type Tools struct {
	M        *Manager
	ReadOnly bool
}

// Specs implements mcpserver.ToolRunner.
func (t Tools) Specs() []mcpserver.ToolSpec {
	if t.M == nil {
		return nil
	}
	out := []mcpserver.ToolSpec{
		{Name: ToolList, Description: "List AX tasks (Agent Substrate actors) with state (Running, Suspended, ...), actor and age. Read-only.", InputSchema: schemaOf[listArgs]()},
		{Name: ToolGet, Description: "Describe one AX task (actor): state, image, gateway, resources, conditions. Read-only.", InputSchema: schemaOf[nameArgs]()},
	}
	if !t.ReadOnly && t.M.ActionsAllowed() {
		out = append(out,
			mcpserver.ToolSpec{Name: ToolSuspend, Description: "Suspend an AX task (checkpoint and stop its actor). Changes the cluster: only when the engineer asks. This agent's own task cannot be suspended.", InputSchema: schemaOf[nameArgs]()},
			mcpserver.ToolSpec{Name: ToolResume, Description: "Resume a suspended AX task. Changes the cluster: only when the engineer asks.", InputSchema: schemaOf[nameArgs]()},
		)
	}
	return out
}

// Call implements mcpserver.ToolRunner.
func (t Tools) Call(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	if t.M == nil {
		return nil, fmt.Errorf("actor management is not configured (--actor-server)")
	}
	switch name {
	case ToolList:
		var a listArgs
		if err := decode(args, &a); err != nil {
			return nil, err
		}
		all, err := t.M.List(ctx)
		if err != nil {
			return nil, err
		}
		out := []Actor{}
		for _, x := range all {
			if a.State == "" || strings.EqualFold(x.State, a.State) {
				out = append(out, x)
			}
		}
		return map[string]any{"actors": out, "total": len(out), "actions_enabled": t.M.ActionsAllowed() && !t.ReadOnly}, nil
	case ToolGet:
		var a nameArgs
		if err := decode(args, &a); err != nil {
			return nil, err
		}
		d, err := t.M.Describe(ctx, a.Name)
		if err != nil {
			return nil, err
		}
		return map[string]any{"actor": d}, nil
	case ToolSuspend, ToolResume:
		if t.ReadOnly {
			return nil, fmt.Errorf("tool %q is not available here", name)
		}
		var a nameArgs
		if err := decode(args, &a); err != nil {
			return nil, err
		}
		var err error
		if name == ToolSuspend {
			err = t.M.Suspend(ctx, a.Name)
		} else {
			err = t.M.Resume(ctx, a.Name)
		}
		if err != nil {
			return nil, err
		}
		d, derr := t.M.Describe(ctx, a.Name)
		out := map[string]any{"ok": true, "name": a.Name}
		if derr == nil {
			out["state"] = d.State
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown tool %q", name)
}

func schemaOf[T any]() *jsonschema.Schema {
	s, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	}
	return s
}

func decode(args map[string]any, into any) error {
	if len(args) == 0 {
		return nil
	}
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, into); err != nil {
		return fmt.Errorf("invalid args: %w", err)
	}
	return nil
}
