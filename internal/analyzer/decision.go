package analyzer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/triageagent-dev/alwayson/internal/gemini"
	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/llm"
	"google.golang.org/genai"
)

// DecisionInput is the context given to the decision model. It must never
// include starting severity or blast radius — those encode the graph's
// starting score.
type DecisionInput struct {
	Workspace          string         `json:"workspace,omitempty"`
	ServiceName        string         `json:"service_name"`
	ServiceDescription string         `json:"service_description,omitempty"`
	Upstream           []string       `json:"upstream,omitempty"`
	Downstream         []string       `json:"downstream,omitempty"`
	Tier               int            `json:"tier,omitempty"`
	Dependents         int            `json:"dependents,omitempty"`
	Team               string         `json:"team,omitempty"`
	Domain             string         `json:"domain,omitempty"`
	CurrentState       string         `json:"current_state,omitempty"`
	Events             []EventSnippet `json:"events"`
	RecentErrors       []string       `json:"recent_errors,omitempty"`
	IssueHistory       []HistoryNote  `json:"issue_history,omitempty"`
	KnownPatterns      []string       `json:"known_patterns,omitempty"`
	Announcements      []string       `json:"announcements_last_day,omitempty"`
}

// EventSnippet is one change the model sees.
type EventSnippet struct {
	Reason string `json:"reason,omitempty"`
	Note   string `json:"note,omitempty"`
	Count  int32  `json:"count,omitempty"`
	Object string `json:"object,omitempty"`
}

// HistoryNote is prior issue activity without any severity field.
type HistoryNote struct {
	IssueID string `json:"issue_id,omitempty"`
	Reason  string `json:"reason,omitempty"`
	When    string `json:"when,omitempty"`
	Notes   string `json:"notes,omitempty"`
}

// Decision is the model's severity verdict.
type Decision struct {
	Severity    issue.Severity
	Reason      string
	Probability float64
	Model       string
}

// Decider scores a new issue. Tests inject a fake; production uses GeminiDecider.
type Decider interface {
	Decide(ctx context.Context, in DecisionInput) (Decision, error)
}

// GeminiDecider calls gemini-decision-1 via internal/gemini.Decide.
type GeminiDecider struct {
	Client *gemini.Client
}

const decisionSystem = `You score operational issues as info, warning, or critical based on the impact on users and the business.
You are not given a prior severity. Use the change, the service's place in the graph, its current state, recent errors and issue history, known patterns, and what people were told in the last day.
Reply only with a JSON object: {"severity":"info|warning|critical","reason":"<short justification>","probability":0-1}.`

// Decide implements Decider.
func (d *GeminiDecider) Decide(ctx context.Context, in DecisionInput) (Decision, error) {
	if d == nil || d.Client == nil {
		return Decision{}, gemini.ErrDisabled
	}
	schema := &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{
			"severity":    {Type: genai.TypeString, Enum: []string{"info", "warning", "critical"}},
			"reason":      {Type: genai.TypeString},
			"probability": {Type: genai.TypeNumber},
		},
		Required: []string{"severity", "reason"},
	}
	res, err := d.Client.Decide(ctx, decisionSystem, FormatDecisionPrompt(in), schema)
	if err != nil {
		return Decision{}, err
	}
	out := Decision{Model: res.Model}
	if res.JSON != nil {
		var parsed struct {
			Severity    string  `json:"severity"`
			Reason      string  `json:"reason"`
			Probability float64 `json:"probability"`
		}
		if err := json.Unmarshal(res.JSON, &parsed); err != nil {
			return Decision{}, fmt.Errorf("decode decision: %w", err)
		}
		sev, ok := issue.ParseSeverity(parsed.Severity)
		if !ok {
			return Decision{}, fmt.Errorf("decision: unknown severity %q", parsed.Severity)
		}
		out.Severity = sev
		out.Reason = parsed.Reason
		out.Probability = parsed.Probability
		if out.Model == "" {
			out.Model = res.Model
		}
		return out, nil
	}
	return Decision{}, fmt.Errorf("decision: empty JSON response")
}

// FormatDecisionPrompt serializes input as JSON. The payload has no
// starting-severity or blast-radius fields.
func FormatDecisionPrompt(in DecisionInput) string {
	b, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return fmt.Sprintf("service %s\n%s", in.ServiceName, in.ServiceDescription)
	}
	return "Score the following new issue.\n\n" + string(b)
}

// PromptContainsForbidden reports whether a prompt leaked starting severity
// or blast radius as model-visible fields. Used by tests.
func PromptContainsForbidden(prompt string) bool {
	low := strings.ToLower(prompt)
	for _, tok := range []string{
		`"starting_severity"`, `"startingseverity"`, `"start_severity"`,
		`"blast_radius"`, `"blastradius"`, `"blast":`,
		`"graph_severity"`, `"graphseverity"`,
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// LLMDecider scores issues with any llm.LLM (used with --llm=claude-cli). The
// model is asked for the same JSON object as the Decisions API returns.
type LLMDecider struct {
	LLM   llm.LLM
	Model string
}

// Decide implements Decider.
func (d *LLMDecider) Decide(ctx context.Context, in DecisionInput) (Decision, error) {
	if d == nil || d.LLM == nil {
		return Decision{}, gemini.ErrDisabled
	}
	resp, err := d.LLM.Generate(ctx, llm.Request{
		Model:  d.Model,
		System: decisionSystem,
		Turns:  []llm.Turn{{Role: "user", Text: FormatDecisionPrompt(in)}},
	})
	if err != nil {
		return Decision{}, err
	}
	var parsed struct {
		Severity    string  `json:"severity"`
		Reason      string  `json:"reason"`
		Probability float64 `json:"probability"`
	}
	if err := llm.DecodeJSONText(resp.Text, &parsed); err != nil {
		return Decision{}, fmt.Errorf("decode decision: %w", err)
	}
	sev, ok := issue.ParseSeverity(parsed.Severity)
	if !ok {
		return Decision{}, fmt.Errorf("decision: unknown severity %q", parsed.Severity)
	}
	return Decision{Severity: sev, Reason: parsed.Reason, Probability: parsed.Probability, Model: resp.Model}, nil
}
