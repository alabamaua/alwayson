package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/usage"
)

// ClaudeCLI implements LLM by running the local Claude Code CLI in print mode
// (`claude -p`), for testing without Gemini. It uses whatever auth the local
// CLI already has (subscription login or ANTHROPIC_API_KEY).
//
// Each Generate is one stateless CLI run: the whole transcript goes in on
// stdin, the CLI's own tools, MCP servers, settings and hooks are switched
// off, and the reply is forced through --json-schema into
// {"text": ..., "calls": [{"name": ..., "args": {...}}]}. Function calling is
// emulated: the declared tools are listed in the system prompt and the model
// asks for them in "calls"; the caller runs them and sends the results back
// as the next turn, exactly as with Gemini.
//
// Request.Model is ignored when it names a Gemini model (the --*-model flag
// defaults); Model (e.g. sonnet, haiku, opus or a full model id) is used then.
type ClaudeCLI struct {
	Bin     string         // CLI path, default "claude"
	Model   string         // model alias or id, default "sonnet"
	Timeout time.Duration  // per model turn, default 2m
	Tracker *usage.Tracker // optional usage caps and counters
	Log     zerolog.Logger
	Name    string // component for logs, e.g. reflection or chat
}

// claudeReply is the forced reply shape.
type claudeReply struct {
	Text  string `json:"text"`
	Calls []struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"calls"`
}

const claudeReplySchema = `{"type":"object","properties":{"text":{"type":"string"},"calls":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"args":{"type":"object"}},"required":["name","args"]}}},"required":["text","calls"]}`

// claudeResult is the part of `claude -p --output-format json` we read.
type claudeResult struct {
	IsError          bool            `json:"is_error"`
	Subtype          string          `json:"subtype"`
	Result           string          `json:"result"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	Usage            struct {
		InputTokens         int64 `json:"input_tokens"`
		CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadTokens     int64 `json:"cache_read_input_tokens"`
		OutputTokens        int64 `json:"output_tokens"`
	} `json:"usage"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

// Generate implements LLM.
func (c ClaudeCLI) Generate(ctx context.Context, req Request) (Response, error) {
	model := c.model(req.Model)
	comp := firstNonEmpty(c.Name, "llm")
	if c.Tracker != nil {
		if err := c.Tracker.Allow(model, comp); err != nil {
			return Response{}, err
		}
	}
	deadline, has := ctx.Deadline()
	d := CallTimeout(time.Now(), deadline, has, c.Timeout)
	if d <= 0 {
		return Response{}, context.DeadlineExceeded
	}
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()

	args := []string{
		"-p",
		"--output-format", "json",
		"--model", model,
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--no-session-persistence",
		"--system-prompt", claudeSystem(req),
		"--json-schema", claudeReplySchema,
	}
	cmd := exec.CommandContext(cctx, firstNonEmpty(c.Bin, "claude"), args...)
	cmd.Stdin = strings.NewReader(claudeTranscript(req.Turns))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	start := time.Now()
	runErr := cmd.Run()
	latency := time.Since(start)

	out, ev, err := parseClaudeOutput(stdout.Bytes(), runErr, stderr.String(), cctx.Err())
	ev.Model, ev.Component, ev.Latency, ev.Err = model, comp, latency, err != nil
	if c.Tracker != nil {
		c.Tracker.Record(ev)
	}
	le := c.Log.Debug().Str("component", comp).Str("model", model).Str("backend", "claude-cli").
		Dur("timeout", d).Int64("latency_ms", latency.Milliseconds()).Int64("totalTokens", ev.Tokens)
	if err != nil {
		le.Err(err).Msg("model turn failed")
		return Response{}, err
	}
	le.Int("calls", len(out.Calls)).Msg("model turn")
	out.Model = model
	return out, nil
}

func (c ClaudeCLI) model(req string) string {
	return c.ResolveModel(req)
}

// ResolveModel is the model a request for req actually runs on: c.Model
// (default sonnet) when req is empty or names a Gemini model, else req.
func (c ClaudeCLI) ResolveModel(req string) string {
	req = strings.TrimSpace(req)
	if req == "" || strings.HasPrefix(strings.ToLower(req), "gemini") || strings.HasPrefix(req, "models/") {
		return firstNonEmpty(strings.TrimSpace(c.Model), "sonnet")
	}
	return req
}

// parseClaudeOutput turns the CLI's JSON result into a Response and a usage
// event (model, component, latency and error are filled in by the caller).
func parseClaudeOutput(stdout []byte, runErr error, stderr string, ctxErr error) (Response, usage.Event, error) {
	var ev usage.Event
	if ctxErr != nil {
		return Response{}, ev, ctxErr
	}
	var res claudeResult
	if jerr := json.Unmarshal(bytes.TrimSpace(stdout), &res); jerr != nil {
		if runErr != nil {
			return Response{}, ev, fmt.Errorf("claude cli: %w: %s", runErr, tail(stderr, 400))
		}
		return Response{}, ev, fmt.Errorf("claude cli: decode output: %w", jerr)
	}
	u := res.Usage
	ev.Input = u.InputTokens + u.CacheCreationTokens + u.CacheReadTokens
	ev.Output = u.OutputTokens
	ev.Tokens = ev.Input + ev.Output
	if res.IsError || runErr != nil {
		msg := firstNonEmpty(res.Result, res.Subtype, tail(stderr, 400))
		return Response{}, ev, fmt.Errorf("claude cli: %s", msg)
	}
	raw := res.StructuredOutput
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(stripFences(res.Result))
	}
	var rep claudeReply
	if err := json.Unmarshal(raw, &rep); err != nil {
		// Not the envelope: treat the whole result as plain text.
		return Response{Text: strings.TrimSpace(res.Result)}, ev, nil
	}
	out := Response{Text: strings.TrimSpace(rep.Text)}
	for i, call := range rep.Calls {
		if call.Name == "" {
			continue
		}
		args := call.Args
		if args == nil {
			args = map[string]any{}
		}
		out.Calls = append(out.Calls, ToolCall{ID: fmt.Sprintf("call_%d", i+1), Name: call.Name, Args: args})
	}
	return out, ev, nil
}

// claudeSystem is the caller's system prompt plus the tool protocol.
func claudeSystem(req Request) string {
	var b strings.Builder
	if s := strings.TrimSpace(req.System); s != "" {
		b.WriteString(s)
		b.WriteString("\n\n")
	}
	b.WriteString("## Reply format\n")
	b.WriteString(`Reply with a JSON object {"text": string, "calls": [{"name": string, "args": object}]}. `)
	if len(req.Tools) == 0 {
		b.WriteString(`Put your whole answer in "text" and leave "calls" empty.`)
		return b.String()
	}
	b.WriteString("The functions listed below are NOT tools in this session and you must never try to invoke them directly: " +
		"your only tool is the structured reply itself. To run a function, write it into the \"calls\" array of your reply " +
		"(name plus args matching its JSON schema) and end your turn; the caller runs it and the results arrive in the next " +
		"message under FUNCTION RESULTS, after which you continue. Put several independent calls in one reply. " +
		"When you need no more calls, give the final answer in \"text\" with \"calls\" empty. Only request functions listed here.\n")
	if req.ForceTool != "" {
		fmt.Fprintf(&b, "In this reply you MUST call the function %q.\n", req.ForceTool)
	}
	b.WriteString("\n## Functions\n")
	for _, t := range req.Tools {
		schema, _ := json.Marshal(t.Schema)
		if t.Schema == nil {
			schema = []byte(`{"type":"object"}`)
		}
		fmt.Fprintf(&b, "\n### %s\n%s\nArguments schema: %s\n", t.Name, strings.TrimSpace(t.Description), schema)
	}
	return b.String()
}

// claudeTranscript renders the turns as one prompt for a stateless run.
func claudeTranscript(turns []Turn) string {
	if len(turns) == 1 && turns[0].Role != "model" && turns[0].Role != "tool" {
		return turns[0].Text
	}
	var b strings.Builder
	b.WriteString("Conversation so far (oldest first). Write the next assistant reply.\n")
	for _, t := range turns {
		switch t.Role {
		case "model":
			b.WriteString("\n=== ASSISTANT ===\n")
			if t.Text != "" {
				b.WriteString(t.Text)
				b.WriteString("\n")
			}
			for _, c := range t.Calls {
				args, _ := json.Marshal(c.Args)
				fmt.Fprintf(&b, "[called %s %s]\n", c.Name, args)
			}
		case "tool":
			b.WriteString("\n=== FUNCTION RESULTS ===\n")
			for _, r := range t.Results {
				resp, _ := json.Marshal(r.Response)
				fmt.Fprintf(&b, "%s -> %s\n", r.Name, resp)
			}
		default:
			if strings.TrimSpace(t.Text) == "" {
				continue
			}
			b.WriteString("\n=== USER ===\n")
			b.WriteString(t.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

// stripFences removes a ```json ... ``` wrapper if present.
func stripFences(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	s = strings.TrimPrefix(s, "```")
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "```"))
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}

// ErrNoJSON is returned by DecodeJSONText when text holds no JSON object.
var ErrNoJSON = errors.New("no JSON object in model reply")

// DecodeJSONText decodes the first JSON object in text (fences allowed) into v.
func DecodeJSONText(text string, v any) error {
	s := stripFences(text)
	i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if i < 0 || j < i {
		return ErrNoJSON
	}
	return json.Unmarshal([]byte(s[i:j+1]), v)
}
