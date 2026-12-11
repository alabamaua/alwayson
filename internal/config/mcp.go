package config

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"
	"unicode"

	mcpclient "github.com/triageagent-dev/alwayson/internal/mcp/client"
)

// MCPServer is one --mcp-server value: name=url or name=cmd:...
type MCPServer struct {
	Name    string
	URL     string
	Command []string
}

// MCPHeader is one --mcp-header value: name:Key=Value.
type MCPHeader struct {
	Server string
	Key    string
	Value  string
}

// MCPToolAllow is one --mcp-allow-tools value: server=tool,tool,prefix_*
// Only the listed upstream tools of that server are offered to models.
type MCPToolAllow struct {
	Server string
	Tools  []string // exact names or path.Match patterns such as pods_*
}

type mcpServerList []MCPServer

func (l *mcpServerList) String() string {
	names := make([]string, 0, len(*l))
	for _, s := range *l {
		names = append(names, s.Name)
	}
	return strings.Join(names, ",")
}

func (l *mcpServerList) Set(v string) error {
	s, err := ParseMCPServer(v)
	if err != nil {
		return err
	}
	*l = append(*l, s)
	return nil
}

type mcpHeaderList []MCPHeader

func (l *mcpHeaderList) String() string {
	parts := make([]string, 0, len(*l))
	for _, h := range *l {
		parts = append(parts, h.Server+":"+h.Key)
	}
	return strings.Join(parts, ",")
}

func (l *mcpHeaderList) Set(v string) error {
	h, err := ParseMCPHeader(v)
	if err != nil {
		return err
	}
	*l = append(*l, h)
	return nil
}

type mcpToolAllowList []MCPToolAllow

func (l *mcpToolAllowList) String() string {
	parts := make([]string, 0, len(*l))
	for _, a := range *l {
		parts = append(parts, a.Server+"="+strings.Join(a.Tools, ","))
	}
	return strings.Join(parts, ";")
}

func (l *mcpToolAllowList) Set(v string) error {
	a, err := ParseMCPToolAllow(v)
	if err != nil {
		return err
	}
	*l = append(*l, a)
	return nil
}

// ParseMCPToolAllow parses server=tool,tool,prefix_*. A bare * allows every
// tool of the server.
func ParseMCPToolAllow(s string) (MCPToolAllow, error) {
	s = strings.TrimSpace(s)
	server, rest, ok := strings.Cut(s, "=")
	server = strings.TrimSpace(server)
	if !ok || server == "" || strings.ContainsAny(server, " \t") {
		return MCPToolAllow{}, fmt.Errorf("invalid --mcp-allow-tools %q (want server=tool,tool,prefix_*)", s)
	}
	var tools []string
	for _, t := range strings.Split(rest, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if _, err := path.Match(t, ""); err != nil {
			return MCPToolAllow{}, fmt.Errorf("invalid --mcp-allow-tools pattern %q: %w", t, err)
		}
		tools = append(tools, t)
	}
	if len(tools) == 0 {
		return MCPToolAllow{}, fmt.Errorf("invalid --mcp-allow-tools %q (no tool names)", s)
	}
	return MCPToolAllow{Server: server, Tools: tools}, nil
}

// ParseMCPServer parses name=url or name=cmd:command args...
func ParseMCPServer(s string) (MCPServer, error) {
	s = strings.TrimSpace(s)
	name, rest, ok := strings.Cut(s, "=")
	name = strings.TrimSpace(name)
	rest = strings.TrimSpace(rest)
	if !ok || name == "" || rest == "" {
		return MCPServer{}, fmt.Errorf("invalid --mcp-server %q (want name=url or name=cmd:...)", s)
	}
	if strings.ContainsAny(name, " \t") {
		return MCPServer{}, fmt.Errorf("invalid --mcp-server name %q", name)
	}
	if strings.HasPrefix(rest, "cmd:") {
		cmd := strings.TrimSpace(strings.TrimPrefix(rest, "cmd:"))
		parts := strings.Fields(cmd)
		if len(parts) == 0 {
			return MCPServer{}, fmt.Errorf("invalid --mcp-server %q (empty command)", s)
		}
		return MCPServer{Name: name, Command: parts}, nil
	}
	u, err := url.Parse(rest)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return MCPServer{}, fmt.Errorf("invalid --mcp-server URL %q (want name=https://host/mcp or name=cmd:...)", s)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return MCPServer{}, fmt.Errorf("invalid --mcp-server URL scheme %q (want http or https)", u.Scheme)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/mcp"
	}
	return MCPServer{Name: name, URL: u.String()}, nil
}

// ParseMCPHeader parses name:Key=Value.
func ParseMCPHeader(s string) (MCPHeader, error) {
	s = strings.TrimSpace(s)
	server, rest, ok := strings.Cut(s, ":")
	server = strings.TrimSpace(server)
	key, value, ok2 := strings.Cut(rest, "=")
	key = strings.TrimSpace(key)
	if !ok || !ok2 || server == "" || key == "" {
		return MCPHeader{}, fmt.Errorf("invalid --mcp-header %q (want name:Key=Value)", s)
	}
	return MCPHeader{Server: server, Key: key, Value: value}, nil
}

// TokenEnvName is the optional bearer-token env var for a server, e.g. MCP_GITHUB_TOKEN.
func TokenEnvName(server string) string {
	var b strings.Builder
	b.WriteString("MCP_")
	for _, r := range strings.ToUpper(server) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	b.WriteString("_TOKEN")
	return b.String()
}

// MCPClientSpecs builds client connection specs, applying --mcp-header and
// MCP_<NAME>_TOKEN (Authorization: Bearer ...) when no Authorization header is set.
func (c Config) MCPClientSpecs() []mcpclient.ServerSpec {
	headersBy := make(map[string]http.Header)
	for _, h := range c.MCPHeaders {
		if headersBy[h.Server] == nil {
			headersBy[h.Server] = make(http.Header)
		}
		headersBy[h.Server].Add(h.Key, h.Value)
	}
	specs := make([]mcpclient.ServerSpec, 0, len(c.MCPServers))
	for _, s := range c.MCPServers {
		h := http.Header{}
		if src, ok := headersBy[s.Name]; ok {
			h = src.Clone()
		}
		if h.Get("Authorization") == "" {
			if tok := os.Getenv(TokenEnvName(s.Name)); tok != "" {
				h.Set("Authorization", "Bearer "+tok)
			}
		}
		spec := mcpclient.ServerSpec{
			Name:    s.Name,
			URL:     s.URL,
			Command: append([]string(nil), s.Command...),
			Headers: h,
		}
		if len(s.Command) > 0 && isGitHubMCP(s.Name) {
			if os.Getenv("GITHUB_PERSONAL_ACCESS_TOKEN") == "" {
				if tok, err := ghAuthToken(); err == nil && tok != "" {
					spec.Env = map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": tok}
				}
			}
		}
		specs = append(specs, spec)
	}
	return specs
}

func isGitHubMCP(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "github", "gh":
		return true
	default:
		return false
	}
}

// ghAuthToken reads a token from the local gh login. The token is never logged.
func ghAuthToken() (string, error) {
	out, err := exec.Command("gh", "auth", "token").Output()
	if err != nil {
		return "", fmt.Errorf("gh auth token failed")
	}
	return strings.TrimSpace(string(out)), nil
}
