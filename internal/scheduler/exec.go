package scheduler

import (
	"context"
	"fmt"
	"strings"

	"github.com/triageagent-dev/alwayson/internal/chat"
)

// ChatExecutor runs a job prompt through a headless chat engine. Give the
// engine a tool set without the scheduling tools, so a job cannot schedule
// more jobs.
type ChatExecutor struct {
	Engine *chat.Engine
}

// Execute implements Executor.
func (c ChatExecutor) Execute(ctx context.Context, prompt string) (string, error) {
	if c.Engine == nil {
		return "", fmt.Errorf("no chat engine")
	}
	var texts []string
	var lastErr string
	err := c.Engine.Run(ctx, []chat.Message{{Role: "user", Text: prompt}}, func(e chat.Event) {
		switch e.Type {
		case "text":
			texts = append(texts, e.Text)
		case "error":
			lastErr = e.Text
		}
	})
	if err != nil {
		if lastErr != "" {
			return "", fmt.Errorf("%s", lastErr)
		}
		return "", err
	}
	out := strings.TrimSpace(strings.Join(texts, "\n\n"))
	if out == "" {
		return "", fmt.Errorf("the model returned no text")
	}
	return out, nil
}
