package config

import (
	"flag"
	"strings"
	"testing"
	"time"
)

func TestDefaultFlags(t *testing.T) {
	c := Default()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	c.AddFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.LogLevel != "info" || c.LogFormat != "console" {
		t.Fatalf("defaults: level=%s format=%s", c.LogLevel, c.LogFormat)
	}
	if c.Resync != 0 {
		t.Fatalf("resync default = %s, want 0", c.Resync)
	}
	if !c.SkipInfo {
		t.Fatal("SkipInfo default = false, want true")
	}
	if !c.Dedup {
		t.Fatal("Dedup default = false, want true")
	}
	if c.DedupWindow != 5*time.Minute {
		t.Fatalf("DedupWindow default = %s, want 5m", c.DedupWindow)
	}
	if c.DedupMaxKeys != 10000 {
		t.Fatalf("DedupMaxKeys default = %d, want 10000", c.DedupMaxKeys)
	}
	if c.Gemini {
		t.Fatal("Gemini default = true, want false")
	}
	if c.GeminiAuth != "auto" || c.GeminiLocation != "global" {
		t.Fatalf("gemini auth defaults: auth=%s location=%s", c.GeminiAuth, c.GeminiLocation)
	}
	if c.GeminiDecisionModel != "gemini-decision-1" || c.GeminiFastModel != "gemini-3.5-flash-lite" || c.GeminiLiveModel != "gemini-3.8-live" {
		t.Fatalf("gemini model defaults: decision=%s fast=%s live=%s", c.GeminiDecisionModel, c.GeminiFastModel, c.GeminiLiveModel)
	}
	if c.GeminiTimeout != 30*time.Second {
		t.Fatalf("GeminiTimeout default = %s, want 30s", c.GeminiTimeout)
	}
	if len(c.MCPServers) != 0 || len(c.MCPHeaders) != 0 || c.MCPListen != "" {
		t.Fatalf("mcp defaults: servers=%v headers=%v listen=%q", c.MCPServers, c.MCPHeaders, c.MCPListen)
	}
	if c.EventsBuffer != 1000 {
		t.Fatalf("EventsBuffer default = %d, want 1000", c.EventsBuffer)
	}
	if c.XRayServer != "xray" {
		t.Fatalf("XRayServer default = %q, want xray", c.XRayServer)
	}
	if c.XRayMap != "" {
		t.Fatalf("XRayMap default = %q, want empty", c.XRayMap)
	}
	if c.XRayMemoryMap != "session" {
		t.Fatalf("XRayMemoryMap default = %q, want session", c.XRayMemoryMap)
	}
	if c.ThresholdWarning != 0.2 || c.ThresholdCritical != 0.5 {
		t.Fatalf("thresholds default = %v/%v, want 0.2/0.5", c.ThresholdWarning, c.ThresholdCritical)
	}
	if !c.DecisionsSeverity {
		t.Fatal("DecisionsSeverity default = false, want true")
	}
	if c.DecisionTimeout != 20*time.Second {
		t.Fatalf("DecisionTimeout default = %s, want 20s", c.DecisionTimeout)
	}
	if c.Workspace != "" {
		t.Fatalf("Workspace default = %q, want empty (derived from kube context)", c.Workspace)
	}
}

func TestParseFlags(t *testing.T) {
	c := Default()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	c.AddFlags(fs)
	args := []string{
		"--kubeconfig=/tmp/cfg",
		"--context=trial",
		"--namespace=default",
		"--resync=10m",
		"--log-level=debug",
		"--log-format=json",
		"--qps=25",
		"--burst=50",
		"--master=https://k8s.example",
		"--skip-info=false",
		"--dedup=false",
		"--dedup-window=1m",
		"--dedup-max-keys=50",
		"--gemini",
		"--gemini-auth=adc",
		"--gemini-project=my-proj",
		"--gemini-location=us-central1",
		"--gemini-decision-model=gemini-decision-1",
		"--gemini-fast-model=gemini-3.5-flash-lite",
		"--gemini-live-model=gemini-3.8-live",
		"--gemini-timeout=15s",
		"--mcp-server=github=https://api.example/mcp",
		"--mcp-server=local=http://127.0.0.1:8090",
		"--mcp-server=stdio=cmd:npx -y demo-server",
		"--mcp-header=github:X-Trace=abc",
		"--mcp-header=github:Authorization=Bearer tok",
		"--mcp-listen=:8090",
		"--events-buffer=500",
		"--xray-server=xray",
		"--xray-map=trial-triage-services",
		"--xray-memory-map=session",
		"--workspace=panda",
		"--threshold-warning=0.25",
		"--threshold-critical=0.6",
		"--decisions-severity=false",
		"--decision-timeout=10s",
	}
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Kubeconfig != "/tmp/cfg" || c.Context != "trial" || c.Namespace != "default" {
		t.Fatalf("unexpected identity flags: %+v", c)
	}
	if c.Resync != 10*time.Minute {
		t.Fatalf("resync = %s", c.Resync)
	}
	if c.LogLevel != "debug" || c.LogFormat != "json" {
		t.Fatalf("log flags: %s %s", c.LogLevel, c.LogFormat)
	}
	if c.QPS != 25 || c.Burst != 50 || c.Master != "https://k8s.example" {
		t.Fatalf("client flags: %+v", c)
	}
	if c.SkipInfo {
		t.Fatal("SkipInfo = true, want false")
	}
	if c.Dedup {
		t.Fatal("Dedup = true, want false")
	}
	if c.DedupWindow != time.Minute {
		t.Fatalf("DedupWindow = %s, want 1m", c.DedupWindow)
	}
	if c.DedupMaxKeys != 50 {
		t.Fatalf("DedupMaxKeys = %d, want 50", c.DedupMaxKeys)
	}
	if !c.Gemini || c.GeminiAuth != "adc" || c.GeminiProject != "my-proj" || c.GeminiLocation != "us-central1" {
		t.Fatalf("gemini flags: %+v", c)
	}
	if c.GeminiTimeout != 15*time.Second {
		t.Fatalf("GeminiTimeout = %s, want 15s", c.GeminiTimeout)
	}
	if c.MCPListen != ":8090" {
		t.Fatalf("MCPListen = %q, want :8090", c.MCPListen)
	}
	if c.EventsBuffer != 500 {
		t.Fatalf("EventsBuffer = %d, want 500", c.EventsBuffer)
	}
	if len(c.MCPServers) != 3 {
		t.Fatalf("MCPServers = %+v", c.MCPServers)
	}
	if c.MCPServers[0].Name != "github" || c.MCPServers[0].URL != "https://api.example/mcp" {
		t.Fatalf("server 0: %+v", c.MCPServers[0])
	}
	if c.MCPServers[1].Name != "local" || c.MCPServers[1].URL != "http://127.0.0.1:8090/mcp" {
		t.Fatalf("server 1 (path should default to /mcp): %+v", c.MCPServers[1])
	}
	if c.MCPServers[2].Name != "stdio" || strings.Join(c.MCPServers[2].Command, " ") != "npx -y demo-server" {
		t.Fatalf("server 2: %+v", c.MCPServers[2])
	}
	if len(c.MCPHeaders) != 2 || c.MCPHeaders[0].Server != "github" || c.MCPHeaders[0].Key != "X-Trace" || c.MCPHeaders[0].Value != "abc" {
		t.Fatalf("MCPHeaders = %+v", c.MCPHeaders)
	}
	if c.XRayServer != "xray" || c.Workspace != "panda" {
		t.Fatalf("pipeline identity: xray=%s workspace=%s", c.XRayServer, c.Workspace)
	}
	if c.XRayMap != "trial-triage-services" {
		t.Fatalf("XRayMap = %q, want trial-triage-services", c.XRayMap)
	}
	if c.XRayMemoryMap != "session" {
		t.Fatalf("XRayMemoryMap = %q, want session", c.XRayMemoryMap)
	}
	if c.ThresholdWarning != 0.25 || c.ThresholdCritical != 0.6 {
		t.Fatalf("thresholds = %v/%v", c.ThresholdWarning, c.ThresholdCritical)
	}
	if c.DecisionsSeverity {
		t.Fatal("DecisionsSeverity = true, want false")
	}
	if c.DecisionTimeout != 10*time.Second {
		t.Fatalf("DecisionTimeout = %s, want 10s", c.DecisionTimeout)
	}
}

func TestValidateRejectsBadValues(t *testing.T) {
	c := Default()
	c.LogLevel = "verbose"
	if err := c.Validate(); err == nil {
		t.Fatal("expected invalid log-level to fail")
	}
	c = Default()
	c.LogFormat = "text"
	if err := c.Validate(); err == nil {
		t.Fatal("expected invalid log-format to fail")
	}
	c = Default()
	c.DedupWindow = -time.Second
	if err := c.Validate(); err == nil {
		t.Fatal("expected invalid dedup-window to fail")
	}
	c = Default()
	c.DedupMaxKeys = -1
	if err := c.Validate(); err == nil {
		t.Fatal("expected invalid dedup-max-keys to fail")
	}
	c = Default()
	c.EventsBuffer = -1
	if err := c.Validate(); err == nil {
		t.Fatal("expected invalid events-buffer to fail")
	}
	c = Default()
	c.GeminiAuth = "oauth"
	if err := c.Validate(); err == nil {
		t.Fatal("expected invalid gemini-auth to fail")
	}
	c = Default()
	c.ThresholdWarning = 0.8
	c.ThresholdCritical = 0.5
	if err := c.Validate(); err == nil {
		t.Fatal("expected warning > critical to fail")
	}
	c = Default()
	c.ThresholdCritical = 1.5
	if err := c.Validate(); err == nil {
		t.Fatal("expected threshold-critical out of range to fail")
	}
}

func TestParseMCPServerAndHeader(t *testing.T) {
	if _, err := ParseMCPServer("nope"); err == nil {
		t.Fatal("expected bare value to fail")
	}
	if _, err := ParseMCPServer("=http://x"); err == nil {
		t.Fatal("expected empty name to fail")
	}
	if _, err := ParseMCPHeader("nope"); err == nil {
		t.Fatal("expected bare header to fail")
	}
	h, err := ParseMCPHeader("foo:Authorization=Bearer a=b")
	if err != nil {
		t.Fatal(err)
	}
	if h.Server != "foo" || h.Key != "Authorization" || h.Value != "Bearer a=b" {
		t.Fatalf("header: %+v", h)
	}
}

func TestValidateRejectsDuplicateMCPServer(t *testing.T) {
	c := Default()
	c.MCPServers = []MCPServer{{Name: "a", URL: "http://127.0.0.1:8090/mcp"}, {Name: "a", URL: "http://127.0.0.1:8091/mcp"}}
	if err := c.Validate(); err == nil {
		t.Fatal("expected duplicate --mcp-server name to fail")
	}
}

func TestTokenEnvName(t *testing.T) {
	if got := TokenEnvName("github"); got != "MCP_GITHUB_TOKEN" {
		t.Fatalf("got %s", got)
	}
	if got := TokenEnvName("my-server"); got != "MCP_MY_SERVER_TOKEN" {
		t.Fatalf("got %s", got)
	}
}

func TestMCPClientSpecsBearerFromEnv(t *testing.T) {
	t.Setenv("MCP_GITHUB_TOKEN", "secret-token")
	c := Default()
	c.MCPServers = []MCPServer{{Name: "github", URL: "https://api.example/mcp"}}
	specs := c.MCPClientSpecs()
	if len(specs) != 1 {
		t.Fatalf("specs = %+v", specs)
	}
	if got := specs[0].Headers.Get("Authorization"); got != "Bearer secret-token" {
		t.Fatalf("Authorization = %q", got)
	}
	// explicit header wins
	c.MCPHeaders = []MCPHeader{{Server: "github", Key: "Authorization", Value: "Bearer explicit"}}
	specs = c.MCPClientSpecs()
	if got := specs[0].Headers.Get("Authorization"); got != "Bearer explicit" {
		t.Fatalf("explicit Authorization = %q", got)
	}
}

func TestXRayConfigured(t *testing.T) {
	c := Default()
	if c.XRayConfigured() {
		t.Fatal("expected false with no mcp servers")
	}
	c.MCPServers = []MCPServer{{Name: "xray", URL: "http://127.0.0.1:8084/mcp"}}
	if !c.XRayConfigured() {
		t.Fatal("expected true when xray server is listed")
	}
	c.XRayServer = "memory"
	if c.XRayConfigured() {
		t.Fatal("expected false when --xray-server does not match")
	}
	c.MCPServers = append(c.MCPServers, MCPServer{Name: "memory", URL: "http://127.0.0.1:8084/mcp"})
	if !c.XRayConfigured() {
		t.Fatal("expected true when names match")
	}
}

func TestUsageFlags(t *testing.T) {
	c := Default()
	if c.UsageFlushInterval != time.Minute || c.UsageTTL != "35d" || c.DailyCostLimit != 0 {
		t.Fatalf("usage defaults: flush=%s ttl=%s cost=%v", c.UsageFlushInterval, c.UsageTTL, c.DailyCostLimit)
	}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	c.AddFlags(fs)
	args := []string{
		"--model-limit=default=rpm:10,rpd:100",
		"--model-limit=gemini-3.8-flash=rpm:5,vpd:15",
		"--model-price=gemini-3.8-flash=in:1,out:2",
		"--daily-cost-limit=3.5",
		"--usage-flush-interval=30s",
		"--usage-ttl=14d",
	}
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.DailyCostLimit != 3.5 || c.UsageFlushInterval != 30*time.Second || c.UsageTTL != "14d" {
		t.Fatalf("parsed usage flags: %+v", c)
	}
	if len(c.ModelLimits) != 2 || len(c.ModelPrices) != 1 {
		t.Fatalf("repeatable flags: limits=%v prices=%v", c.ModelLimits, c.ModelPrices)
	}
	c.ModelLimits = []string{"nolequals"}
	if err := c.Validate(); err == nil {
		t.Fatal("want invalid --model-limit")
	}
}

func TestMCPAllowToolsFlag(t *testing.T) {
	c := Default()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	c.AddFlags(fs)
	args := []string{
		"--mcp-server=xray=http://127.0.0.1:8084",
		"--mcp-server=k8s=http://127.0.0.1:8085",
		"--mcp-allow-tools=xray=recall, remember",
		"--mcp-allow-tools=k8s=pods_*,resources_list",
	}
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	got := c.AllowToolsFor()
	if len(got["xray"]) != 2 || got["xray"][1] != "remember" || len(got["k8s"]) != 2 || got["k8s"][0] != "pods_*" {
		t.Fatalf("AllowToolsFor = %v", got)
	}
	if Default().AllowToolsFor() != nil {
		t.Fatal("no flag must mean no restriction (nil map)")
	}
}

func TestMCPAllowToolsRejectsBadValues(t *testing.T) {
	for _, v := range []string{"", "xray", "xray=", "xray=,", "=recall", "x ray=recall", "xray=[bad"} {
		if _, err := ParseMCPToolAllow(v); err == nil {
			t.Errorf("ParseMCPToolAllow(%q) must fail", v)
		}
	}
	c := Default()
	c.MCPServers = []MCPServer{{Name: "xray", URL: "http://127.0.0.1:8084/mcp"}}
	c.MCPAllowTools = []MCPToolAllow{{Server: "nope", Tools: []string{"a"}}}
	if err := c.Validate(); err == nil {
		t.Fatal("unknown server must fail")
	}
	c.MCPAllowTools = []MCPToolAllow{{Server: "xray", Tools: []string{"a"}}, {Server: "XRAY", Tools: []string{"b"}}}
	if err := c.Validate(); err == nil {
		t.Fatal("duplicate server must fail")
	}
}
