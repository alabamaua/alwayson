package llm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeClaude writes a script that records its args and stdin and prints out.
func fakeClaude(t *testing.T, out string) (bin, argsFile, stdinFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	stdinFile = filepath.Join(dir, "stdin")
	outFile := filepath.Join(dir, "out")
	if err := os.WriteFile(outFile, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(dir, "claude")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\ncat > " + stdinFile + "\ncat " + outFile + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, argsFile, stdinFile
}

func TestClaudeCLIGenerateCalls(t *testing.T) {
	bin, argsFile, stdinFile := fakeClaude(t, `{"type":"result","is_error":false,"result":"","structured_output":{"text":"checking","calls":[{"name":"get_health","args":{"workspace":"w"}}]},"usage":{"input_tokens":5,"cache_read_input_tokens":10,"output_tokens":7}}`)
	c := ClaudeCLI{Bin: bin, Model: "haiku", Timeout: 10 * time.Second}
	resp, err := c.Generate(context.Background(), Request{
		Model:  "gemini-3.8-flash",
		System: "be brief",
		Turns: []Turn{
			{Role: "user", Text: "how is it"},
			{Role: "model", Calls: []ToolCall{{ID: "x", Name: "get_issues", Args: map[string]any{}}}},
			{Role: "tool", Results: []ToolResult{{ID: "x", Name: "get_issues", Response: map[string]any{"count": 0}}}},
		},
		Tools:     []ToolDecl{{Name: "get_health", Description: "health", Schema: map[string]any{"type": "object"}}},
		ForceTool: "get_health",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "checking" || len(resp.Calls) != 1 || resp.Calls[0].Name != "get_health" || resp.Calls[0].Args["workspace"] != "w" || resp.Calls[0].ID == "" {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Model != "haiku" {
		t.Fatalf("model = %q, want haiku (gemini name replaced)", resp.Model)
	}
	args, _ := os.ReadFile(argsFile)
	for _, want := range []string{"-p", "--json-schema", "--strict-mcp-config", "haiku", "get_health", `MUST call the function "get_health"`, "be brief"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args missing %q:\n%s", want, args)
		}
	}
	in, _ := os.ReadFile(stdinFile)
	for _, want := range []string{"=== USER ===", "how is it", "[called get_issues {}]", "=== FUNCTION RESULTS ===", `get_issues -> {"count":0}`} {
		if !strings.Contains(string(in), want) {
			t.Errorf("stdin missing %q:\n%s", want, in)
		}
	}
}

func TestClaudeCLIModel(t *testing.T) {
	c := ClaudeCLI{}
	for in, want := range map[string]string{"": "sonnet", "gemini-3-flash-preview": "sonnet", "models/x": "sonnet", "opus": "opus"} {
		if got := c.model(in); got != want {
			t.Errorf("model(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseClaudeOutputErrors(t *testing.T) {
	if _, _, err := parseClaudeOutput([]byte(`{"is_error":true,"result":"Not logged in"}`), nil, "", nil); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := parseClaudeOutput([]byte("garbage"), os.ErrNotExist, "boom", nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	// No structured_output: fenced JSON in result is still decoded.
	resp, _, err := parseClaudeOutput([]byte("{\"result\":\"```json\\n{\\\"text\\\":\\\"hi\\\",\\\"calls\\\":[]}\\n```\"}"), nil, "", nil)
	if err != nil || resp.Text != "hi" {
		t.Fatalf("resp = %+v err = %v", resp, err)
	}
}

func TestDecodeJSONText(t *testing.T) {
	var v struct{ Severity string }
	if err := DecodeJSONText("Here:\n```json\n{\"severity\":\"warning\"}\n```", &v); err != nil || v.Severity != "warning" {
		t.Fatalf("v = %+v err = %v", v, err)
	}
	if err := DecodeJSONText("no json", &v); err != ErrNoJSON {
		t.Fatalf("err = %v", err)
	}
}
