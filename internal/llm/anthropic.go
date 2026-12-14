package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/usage"
)

// Anthropic implements LLM on the Claude Messages API (--llm=anthropic),
// authenticated with ANTHROPIC_API_KEY. Unlike ClaudeCLI it uses native tool
// use: declared tools become Messages API tools, tool_use blocks become
// ToolCalls, and the caller's ToolResults go back as tool_result blocks.
//
// Each Generate is one Messages API request. The previous assistant turn is
// replayed from Response.Raw unchanged, so thinking blocks round-trip as the
// API requires. Request.Model is resolved like ClaudeCLI: a Gemini default
// falls back to Model (default sonnet), and the aliases sonnet, haiku and opus
// map to the current model ids.
type Anthropic struct {
	Client    *anthropic.Client
	Model     string         // alias (sonnet, haiku, opus) or full model id, default sonnet
	MaxTokens int64          // per reply, default 16000
	Timeout   time.Duration  // per model turn, default 2m
	Tracker   *usage.Tracker // optional usage caps and counters
	Log       zerolog.Logger
	Name      string // component for logs, e.g. reflection or chat
}

// anthropicAliases maps the short names --claude-model accepts to model ids.
var anthropicAliases = map[string]string{
	"sonnet": "claude-sonnet-5-5",
	"opus":   "claude-opus-5-5",
	"haiku":  "claude-haiku-5-5",
}

// ResolveModel is the model id a request for req runs on.
func (a Anthropic) ResolveModel(req string) string {
	m := ClaudeCLI{Model: a.Model}.ResolveModel(req)
	if id, ok := anthropicAliases[strings.ToLower(m)]; ok {
		return id
	}
	return m
}

// anthropicFallbackModels take server-side refusal fallbacks: when a safety
// classifier declines a request, the API re-serves it on another model in
// the same call instead of stopping. Other models (Haiku) have none.
func anthropicFallbacks(model string) bool {
	for _, p := range []string{"claude-sonnet-5-5", "claude-opus-5-5", "claude-opus-5", "claude-fable-5"} {
		if strings.HasPrefix(model, p) {
			return true
		}
	}
	return false
}

// Generate implements LLM.
func (a Anthropic) Generate(ctx context.Context, req Request) (Response, error) {
	if a.Client == nil {
		return Response{}, fmt.Errorf("anthropic: client is not set")
	}
	model := a.ResolveModel(req.Model)
	comp := firstNonEmpty(a.Name, "llm")
	if a.Tracker != nil {
		if err := a.Tracker.Allow(model, comp); err != nil {
			return Response{}, err
		}
	}
	deadline, has := ctx.Deadline()
	d := CallTimeout(time.Now(), deadline, has, a.Timeout)
	if d <= 0 {
		return Response{}, context.DeadlineExceeded
	}
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	maxTokens := a.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	params := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(model),
		MaxTokens: maxTokens,
		Messages:  anthropicMessages(req.Turns),
		// Caches tools + system: reflection and chat resend both every turn.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
	}
	if s := anthropicSystem(req); s != "" {
		params.System = []anthropic.BetaTextBlockParam{{Text: s}}
	}
	for _, t := range req.Tools {
		params.Tools = append(params.Tools, anthropic.BetaToolUnionParam{OfTool: &anthropic.BetaToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropicSchema(t.Schema),
		}})
	}
	if anthropicFallbacks(model) {
		params.Betas = append(params.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
		params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	}

	start := time.Now()
	resp, err := a.Client.Beta.Messages.New(cctx, params)
	latency := time.Since(start)

	ev := usage.Event{Model: model, Component: comp, Latency: latency, Err: err != nil}
	if resp != nil {
		u := resp.Usage
		ev.Input = u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
		ev.Output = u.OutputTokens
		ev.Tokens = ev.Input + ev.Output
	}
	if err == nil && resp.StopReason == anthropic.BetaStopReasonRefusal {
		err = fmt.Errorf("anthropic: model declined the request (%s)", firstNonEmpty(string(resp.StopDetails.Category), "refusal"))
		ev.Err = true
	}
	if a.Tracker != nil {
		a.Tracker.Record(ev)
	}
	le := a.Log.Debug().Str("component", comp).Str("model", model).Str("backend", "anthropic").
		Dur("timeout", d).Int64("latency_ms", latency.Milliseconds()).Int64("totalTokens", ev.Tokens)
	if err != nil {
		le.Err(err).Msg("model turn failed")
		return Response{}, err
	}

	out := Response{Model: string(resp.Model), Raw: resp.ToParam()}
	var text strings.Builder
	for _, block := range resp.Content {
		switch b := block.AsAny().(type) {
		case anthropic.BetaTextBlock:
			text.WriteString(b.Text)
		case anthropic.BetaToolUseBlock:
			args := map[string]any{}
			if raw := b.JSON.Input.Raw(); raw != "" {
				if jerr := json.Unmarshal([]byte(raw), &args); jerr != nil {
					le.Err(jerr).Msg("model turn failed")
					return Response{}, fmt.Errorf("anthropic: tool %s input: %w", b.Name, jerr)
				}
			}
			out.Calls = append(out.Calls, ToolCall{ID: b.ID, Name: b.Name, Args: args})
		}
	}
	out.Text = strings.TrimSpace(text.String())
	if resp.StopReason == anthropic.BetaStopReasonMaxTokens {
		a.Log.Warn().Str("component", comp).Str("model", model).Int64("max_tokens", maxTokens).Msg("model reply hit max_tokens")
	}
	le.Int("calls", len(out.Calls)).Int64("cache_read", resp.Usage.CacheReadInputTokens).Msg("model turn")
	return out, nil
}

// anthropicSystem is the caller's system prompt. The current Claude models do
// not take a forced tool_choice, so ForceTool becomes an instruction.
func anthropicSystem(req Request) string {
	s := strings.TrimSpace(req.System)
	if req.ForceTool != "" {
		s = strings.TrimSpace(s + fmt.Sprintf("\n\nIn this reply you MUST call the tool %q.", req.ForceTool))
	}
	return s
}

// anthropicMessages turns the transcript into Messages API messages.
func anthropicMessages(turns []Turn) []anthropic.BetaMessageParam {
	msgs := make([]anthropic.BetaMessageParam, 0, len(turns))
	for _, t := range turns {
		switch t.Role {
		case "model":
			// The API's own reply, replayed unchanged (thinking blocks included).
			if raw, ok := t.Raw.(anthropic.BetaMessageParam); ok {
				msgs = append(msgs, raw)
				continue
			}
			var blocks []anthropic.BetaContentBlockParamUnion
			if strings.TrimSpace(t.Text) != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(t.Text))
			}
			for _, c := range t.Calls {
				args := c.Args
				if args == nil {
					args = map[string]any{}
				}
				blocks = append(blocks, anthropic.NewBetaToolUseBlock(c.ID, args, c.Name))
			}
			if len(blocks) > 0 {
				msgs = append(msgs, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}})
			}
		case "tool":
			// All results of one turn in one user message.
			var blocks []anthropic.BetaContentBlockParamUnion
			for _, r := range t.Results {
				body, err := json.Marshal(r.Response)
				if err != nil {
					body = []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
				}
				_, isErr := r.Response["error"]
				blocks = append(blocks, anthropic.NewBetaToolResultBlock(r.ID, string(body), isErr))
			}
			if len(blocks) > 0 {
				msgs = append(msgs, anthropic.NewBetaUserMessage(blocks...))
			}
		default:
			if strings.TrimSpace(t.Text) == "" {
				continue
			}
			msgs = append(msgs, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(t.Text)))
		}
	}
	return msgs
}

// anthropicSchema converts a tool's JSON schema (any Go value that marshals
// to an object schema) into the SDK's input schema.
func anthropicSchema(schema any) anthropic.BetaToolInputSchemaParam {
	var s struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	out := anthropic.BetaToolInputSchemaParam{}
	if schema == nil {
		return out
	}
	raw, err := json.Marshal(schema)
	if err != nil || json.Unmarshal(raw, &s) != nil {
		return out
	}
	out.Properties = s.Properties
	out.Required = s.Required
	return out
}
