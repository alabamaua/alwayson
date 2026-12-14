package scheduler

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
)

// Tool names.
const (
	ToolSchedule = "schedule_task"
	ToolList     = "list_scheduled_tasks"
	ToolCancel   = "cancel_scheduled_task"
)

type scheduleArgs struct {
	In     string `json:"in,omitempty" jsonschema:"delay before the first run: a Go duration like 5m or 2h, or text like 5 min. Give in or at."`
	At     string `json:"at,omitempty" jsonschema:"start time in RFC3339, e.g. 2026-12-15T14:00:00Z. Give in or at."`
	Kind   string `json:"kind,omitempty" jsonschema:"cluster_report (default; built-in report of health, issues, events, actors) or prompt (run the prompt)"`
	Prompt string `json:"prompt,omitempty" jsonschema:"for kind=prompt: the request to run later; for cluster_report: optional extra focus"`
	Every  string `json:"every,omitempty" jsonschema:"repeat interval, at least 15m (e.g. 1h); empty runs once"`
	Title  string `json:"title,omitempty" jsonschema:"short title"`
}

type listArgs struct {
	Status string `json:"status,omitempty" jsonschema:"only jobs with this status: pending, done, failed, cancelled, missed"`
}

type cancelArgs struct {
	ID string `json:"id" jsonschema:"job id, e.g. t-1a2b3c4d"`
}

// Tools exposes the scheduler as chat tools (mcpserver.ToolRunner).
type Tools struct{ S *Scheduler }

// Specs implements mcpserver.ToolRunner.
func (t Tools) Specs() []mcpserver.ToolSpec {
	return []mcpserver.ToolSpec{
		{Name: ToolSchedule, Description: "Schedule a deferred or repeating agent job, e.g. 'cluster report in 5 min' -> {in: \"5m\", kind: \"cluster_report\"}. When it runs, the result is logged, saved in x-ray memory (type=report) and shown on the UI Tasks page. Jobs survive restarts.", InputSchema: schemaOf[scheduleArgs]()},
		{Name: ToolList, Description: "List scheduled jobs with status, due time and last result. Read-only.", InputSchema: schemaOf[listArgs]()},
		{Name: ToolCancel, Description: "Cancel a pending scheduled job by id.", InputSchema: schemaOf[cancelArgs]()},
	}
}

// Call implements mcpserver.ToolRunner.
func (t Tools) Call(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	if t.S == nil {
		return nil, fmt.Errorf("the scheduler is not running")
	}
	switch name {
	case ToolSchedule:
		var a scheduleArgs
		if err := decode(args, &a); err != nil {
			return nil, err
		}
		j, err := t.S.Schedule(ctx, Request(a))
		if err != nil {
			return nil, err
		}
		return map[string]any{"scheduled": j}, nil
	case ToolList:
		var a listArgs
		if err := decode(args, &a); err != nil {
			return nil, err
		}
		jobs := []Job{}
		for _, j := range t.S.Jobs() {
			if a.Status == "" || j.Status == a.Status {
				jobs = append(jobs, j)
			}
		}
		return map[string]any{"jobs": jobs, "total": len(jobs), "runs": t.S.Runs()}, nil
	case ToolCancel:
		var a cancelArgs
		if err := decode(args, &a); err != nil {
			return nil, err
		}
		j, err := t.S.Cancel(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"cancelled": j}, nil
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
