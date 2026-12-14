package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/rs/zerolog"
	"github.com/triageagent-dev/alwayson/internal/actors"
	"github.com/triageagent-dev/alwayson/internal/analyzer"
	"github.com/triageagent-dev/alwayson/internal/chat"
	"github.com/triageagent-dev/alwayson/internal/config"
	"github.com/triageagent-dev/alwayson/internal/controller"
	"github.com/triageagent-dev/alwayson/internal/gemini"
	"github.com/triageagent-dev/alwayson/internal/issue"
	"github.com/triageagent-dev/alwayson/internal/kube"
	"github.com/triageagent-dev/alwayson/internal/llm"
	"github.com/triageagent-dev/alwayson/internal/logger"
	mcpclient "github.com/triageagent-dev/alwayson/internal/mcp/client"
	mcpserver "github.com/triageagent-dev/alwayson/internal/mcp/server"
	"github.com/triageagent-dev/alwayson/internal/observe"
	"github.com/triageagent-dev/alwayson/internal/prompt"
	"github.com/triageagent-dev/alwayson/internal/reflection"
	"github.com/triageagent-dev/alwayson/internal/rules"
	"github.com/triageagent-dev/alwayson/internal/scheduler"
	"github.com/triageagent-dev/alwayson/internal/ui"
	"github.com/triageagent-dev/alwayson/internal/usage"
	"github.com/triageagent-dev/alwayson/internal/version"
	"github.com/triageagent-dev/alwayson/internal/xray"
	"google.golang.org/genai"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "alwayson: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Default()
	fs := flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	cfg.AddFlags(fs)
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	// Flag parsing stops at the first non-flag argument, silently dropping
	// every flag after it (e.g. a "\ " line continuation with a trailing space).
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q: alwayson takes flags only; everything after it was ignored (trailing space after a \\ line continuation?)", fs.Arg(0))
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	log, err := logger.New(cfg.LogLevel, cfg.LogFormat)
	if err != nil {
		return err
	}

	restCfg, cluster, err := kube.LoadRESTConfig(kube.Options{
		Kubeconfig: cfg.Kubeconfig,
		Context:    cfg.Context,
		Master:     cfg.Master,
		QPS:        float32(cfg.QPS),
		Burst:      cfg.Burst,
	})
	if err != nil {
		return err
	}

	ns := cfg.Namespace
	if ns == "" {
		ns = "all"
	}
	source := cluster.Kubeconfig
	if cluster.InCluster {
		source = "in-cluster"
	}
	log.Info().
		Str("context", cluster.Context).
		Str("server", cluster.Server).
		Str("kubeconfig", source).
		Str("namespace", ns).
		Dur("resync", cfg.Resync).
		Bool("skipInfo", cfg.SkipInfo).
		Bool("dedup", cfg.Dedup).
		Dur("dedupWindow", cfg.DedupWindow).
		Int("dedupMaxKeys", cfg.DedupMaxKeys).
		Bool("gemini", cfg.Gemini).
		Str("geminiAuth", cfg.GeminiAuth).
		Int("mcpServers", len(cfg.MCPServers)).
		Str("mcpListen", cfg.MCPListen).
		Str("version", version.Version).
		Float32("qps", restCfg.QPS).
		Int("burst", restCfg.Burst).
		Msg("connected to cluster")

	client, err := kube.NewClientset(restCfg)
	if err != nil {
		return err
	}

	var gem *gemini.Client
	if cfg.Gemini {
		gem, err = gemini.New(context.Background(), gemini.Config{
			Auth:          cfg.GeminiAuth,
			Project:       cfg.GeminiProject,
			Location:      cfg.GeminiLocation,
			DecisionModel: cfg.GeminiDecisionModel,
			FastModel:     cfg.GeminiFastModel,
			LiveModel:     cfg.GeminiLiveModel,
			Timeout:       cfg.GeminiTimeout,
		}, log)
		if err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var mcpMgr *mcpclient.Manager
	if len(cfg.MCPServers) > 0 {
		mcpMgr = mcpclient.Connect(ctx, cfg.MCPClientSpecs(), log)
		defer func() {
			if err := mcpMgr.Close(); err != nil {
				log.Warn().Err(err).Msg("mcp client close")
			}
		}()
	}

	workspace := cfg.Workspace
	if workspace == "" {
		workspace = cluster.Context
	}

	store := issue.NewStore()
	evbuf := observe.NewEventBuffer(cfg.EventsBuffer)
	svccache := observe.NewServiceCache()

	var warningHandler controller.WarningHandler
	var xr *xray.Client
	xrayName := cfg.XRayServer
	if xrayName == "" {
		xrayName = "xray"
	}
	xrayConfigured := cfg.XRayConfigured()
	xrayConnected := mcpMgr != nil && mcpMgr.HasServer(xrayName)
	// llmOn: a model backend for decisions, reflection and chat exists —
	// Gemini (--gemini), the Claude Messages API (--llm=anthropic) or the
	// local Claude Code CLI (--llm=claude-cli).
	llmOn := cfg.Claude() || (cfg.Gemini && gem != nil)
	var anthropicClient *anthropic.Client
	if cfg.AnthropicAPI() {
		c := anthropic.NewClient() // ANTHROPIC_API_KEY
		anthropicClient = &c
		log.Info().Str("llm", "anthropic").Str("model", llm.Anthropic{Model: cfg.ClaudeModel}.ResolveModel("")).Msg("decisions, reflection and chat use the Claude Messages API")
	} else if cfg.ClaudeCLI() {
		log.Info().Str("llm", "claude-cli").Str("bin", cfg.ClaudeBin).Str("model", cfg.ClaudeModel).Msg("decisions, reflection and chat use the local Claude Code CLI")
	}
	var decisionCLI *llm.ClaudeCLI
	var decisionAPI *llm.Anthropic
	decisionsOn := cfg.DecisionsSeverity && llmOn
	if decisionsOn && cfg.ClaudeCLI() {
		decisionCLI = &llm.ClaudeCLI{Bin: cfg.ClaudeBin, Model: cfg.ClaudeModel, Timeout: cfg.DecisionTimeout, Log: log, Name: "decision"}
	} else if decisionsOn && cfg.AnthropicAPI() {
		decisionAPI = &llm.Anthropic{Client: anthropicClient, Model: cfg.ClaudeModel, Timeout: cfg.DecisionTimeout, Log: log, Name: "decision"}
	} else if decisionsOn {
		if err := gem.DecisionsAvailable(); err != nil {
			log.Warn().Err(err).Str("backend", gem.BackendName()).Str("model", gem.Models().Decision).
				Msg("decisions unavailable on " + gem.BackendName() + ", starting severity kept")
			decisionsOn = false
		}
	}
	pipelineOn := xrayConfigured && xrayConnected

	log.Info().
		Bool("pipeline", pipelineOn).
		Bool("xrayConfigured", xrayConfigured).
		Bool("xrayConnected", xrayConnected).
		Str("xrayServer", xrayName).
		Str("xrayMap", cfg.XRayMap).
		Str("xrayMemoryMap", cfg.XRayMemoryMap).
		Str("workspace", workspace).
		Bool("decisions.severity", decisionsOn).
		Bool("decisions.flag", cfg.DecisionsSeverity).
		Bool("gemini", cfg.Gemini).
		Str("llm", cfg.LLM).
		Float64("thresholdWarning", cfg.ThresholdWarning).
		Float64("thresholdCritical", cfg.ThresholdCritical).
		Dur("decisionTimeout", cfg.DecisionTimeout).
		Msg("event pipeline")

	reflectionOn := cfg.Reflection && pipelineOn && llmOn
	if cfg.Reflection && !reflectionOn {
		log.Info().Bool("pipeline", pipelineOn).Bool("gemini", cfg.Gemini).Str("llm", cfg.LLM).Msg("reflection needs a model (--gemini, --llm=anthropic or --llm=claude-cli) and the x-ray pipeline; reflection off")
	}
	var ruleStore *rules.Store
	if reflectionOn && cfg.ReflectionRules {
		ruleStore = rules.NewStore(20, cfg.ReflectionRuleMaxTTL, nil)
	}
	health := reflection.NewHealthStore()

	var an *analyzer.Analyzer
	if pipelineOn {
		xr = xray.New(mcpMgr, xrayName, log).WithMap(cfg.XRayMap).WithMemoryMap(cfg.XRayMemoryMap)
		if err := xr.DiscoverTools(ctx); err != nil {
			log.Warn().Err(err).Str("server", xrayName).Msg("x-ray tool schema discovery failed; using documented argument names")
		}
		var decider analyzer.Decider
		if decisionsOn && decisionCLI != nil {
			decider = &analyzer.LLMDecider{LLM: decisionCLI}
		} else if decisionsOn && decisionAPI != nil {
			decider = &analyzer.LLMDecider{LLM: decisionAPI}
		} else if decisionsOn {
			decider = &analyzer.GeminiDecider{Client: gem}
		} else if cfg.DecisionsSeverity && !llmOn {
			log.Info().Msg("decisions.severity is on but no model is enabled (--gemini, --llm=anthropic or --llm=claude-cli); starting severity will be kept")
		}
		an = analyzer.New(analyzer.Options{
			Memory:            analyzer.Adapter{Client: xr},
			Store:             store,
			Decider:           decider,
			Workspace:         workspace,
			ThresholdWarning:  cfg.ThresholdWarning,
			ThresholdCritical: cfg.ThresholdCritical,
			DecisionsEnabled:  decisionsOn,
			DecisionTimeout:   cfg.DecisionTimeout,
			Events:            evbuf,
			Services:          svccache,
			Gate:              gateOrNil(ruleStore),
		}, log)
		an.Start(ctx)
		defer an.Stop()
		warningHandler = an
	} else if xrayConfigured && !xrayConnected {
		log.Warn().Str("server", xrayName).Msg("x-ray is configured but not connected; ingest disabled, logging only")
	}

	var finder observe.ServiceFinder
	if xr != nil {
		finder = xr
	}
	defaults, perModel, err := usage.ParseLimits(cfg.ModelLimits)
	if err != nil {
		return err
	}
	prices, err := usage.ParsePrices(cfg.ModelPrices)
	if err != nil {
		return err
	}
	var mem usage.Memory
	if xr != nil {
		mem = xr
	}
	tracker := usage.New(usage.Config{
		Defaults:       defaults,
		PerModel:       perModel,
		Prices:         prices,
		DailyCostLimit: cfg.DailyCostLimit,
		Workspace:      workspace,
		TTL:            cfg.UsageTTL,
		FlushEvery:     cfg.UsageFlushInterval,
		Memory:         mem,
		Location:       time.Local,
		Log:            log,
	})
	if err := tracker.Load(ctx); err != nil {
		log.Warn().Err(err).Str("component", "usage").Msg("could not load usage from x-ray memory; counting in process memory until the next successful flush")
	}
	tracker.Start(ctx)
	if gem != nil {
		gem.Tracker = tracker
	}
	if decisionCLI != nil {
		decisionCLI.Tracker = tracker
	}
	if decisionAPI != nil {
		decisionAPI.Tracker = tracker
	}

	sources := mcpserver.Sources{
		Issues:   store,
		Events:   evbuf,
		Services: &observe.Catalog{Cache: svccache, Finder: finder, Issues: store},
		Cache:    svccache,
		Location: time.Local,
		Usage:    tracker,
	}
	if reflectionOn {
		sources.Health = health
	}
	tools := mcpserver.NewGateway(mcpserver.NewInternal(sources, log), mcpMgr, mcpserver.GatewayOptions{
		AllowTools:  cfg.AllowToolsFor(),
		AllowOwners: cfg.GitHubOwnerList(),
		KubeContext: cluster.Context,
		Log:         log,
	})
	if reflectionOn {
		if err := startReflection(ctx, cfg, log, newLLM(cfg, log, gem, anthropicClient, tracker, "reflection", cfg.ReflectionCallTimeout), llmBackend(cfg, gem), xr, sources, store, evbuf, ruleStore, health, workspace, tools); err != nil {
			return err
		}
	}

	// Chat gets the reflection tools plus actor management and the
	// scheduler; reflection keeps the base set.
	chatTools := startAgentTools(ctx, cfg, log, gem, anthropicClient, xr, tracker, workspace, tools)

	if cfg.MCPListen != "" {
		info := version.Current(cluster.Context, cluster.Server)
		srv := mcpserver.New(cfg.MCPListen, info, log, sources)
		if cfg.UI {
			srv.Handle("/", newUI(ctx, cfg, log, gem, anthropicClient, xr, srv, sources, store, workspace, tracker, chatTools))
		}
		if err := srv.Start(ctx); err != nil {
			return fmt.Errorf("mcp listen %s: %w", cfg.MCPListen, err)
		}
	}

	ctrl := controller.New(client, controller.Options{
		Namespace:      cfg.Namespace,
		Resync:         cfg.Resync,
		SkipInfo:       cfg.SkipInfo,
		Dedup:          cfg.Dedup,
		DedupWindow:    cfg.DedupWindow,
		DedupMaxKeys:   cfg.DedupMaxKeys,
		Gemini:         gem,
		MCP:            mcpMgr,
		WarningHandler: warningHandler,
		Events:         evbuf,
	}, log)

	return ctrl.Run(ctx)
}

// newUI builds the web UI handler: JSON views over the in-process MCP tools,
// chat on --chat-model and voice on the Live model (both need --gemini), with
// the chat/voice system prompt from x-ray memory.
func newUI(ctx context.Context, cfg config.Config, log zerolog.Logger, gem *gemini.Client, anthropicClient *anthropic.Client, xr *xray.Client,
	srv *mcpserver.Server, sources mcpserver.Sources, store *issue.Store, workspace string, tracker *usage.Tracker, tools mcpserver.ToolRunner) http.Handler {
	if tools == nil {
		tools = srv.Internal()
	}
	chatModel := effectiveModel(cfg, cfg.ChatModel)
	opts := ui.Options{
		Tools:       tools,
		Services:    sources.Services,
		Catalog:     sources.Services,
		Events:      sources.Events,
		Issues:      store,
		ChatModel:   chatModel,
		ChatTimeout: 2 * cfg.ChatTimeout,
		VoiceModel:  firstNonEmpty(cfg.VoiceModel, cfg.GeminiLiveModel),
		Usage:       tracker,
		Workspace:   workspace,
		Version:     version.Version,
		Log:         log,
	}
	engine := &chat.Engine{Model: chatModel, Tools: tools, Log: log}
	if xr != nil {
		engine.Memory = xr
		loader := &prompt.Loader{Mem: xr, Key: cfg.ChatPromptKey, TTL: cfg.ReflectionPromptTTL, Log: log}
		engine.Prompt = loader
		if cfg.ChatPromptSeed != "" {
			seedChatPrompt(ctx, cfg, log, xr, loader)
		}
	}
	if cfg.Claude() || (cfg.Gemini && gem != nil) {
		engine.LLM = newLLM(cfg, log, gem, anthropicClient, tracker, "chat", cfg.ChatTimeout)
	}
	opts.Chat = engine // without a model: tools for the views; chat reports disabled
	if cfg.Gemini && gem != nil {
		model := opts.VoiceModel
		opts.Live = func(ctx context.Context, lc *genai.LiveConnectConfig) (ui.LiveSession, error) {
			return gem.ConnectLiveModel(ctx, model, lc)
		}
	}
	log.Info().Str("component", "ui").Str("listen", cfg.MCPListen).Bool("chat", engine.LLM != nil).Str("chat_model", chatModel).
		Bool("voice", opts.Live != nil).Str("voice_model", opts.VoiceModel).Str("prompt_key", cfg.ChatPromptKey).Msg("web UI enabled")
	return ui.Handler(opts)
}

func seedChatPrompt(ctx context.Context, cfg config.Config, log zerolog.Logger, xr *xray.Client, loader *prompt.Loader) {
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	b, err := os.ReadFile(cfg.ChatPromptSeed)
	if err != nil {
		log.Warn().Err(err).Str("component", "ui").Msg("--chat-prompt-seed: read failed")
		return
	}
	if err := prompt.Seed(lctx, xr, cfg.ChatPromptKey, string(b)); err != nil {
		log.Warn().Err(err).Str("component", "ui").Msg("seeding chat system prompt failed")
		return
	}
	log.Info().Str("component", "ui").Str("prompt_key", cfg.ChatPromptKey).Str("file", cfg.ChatPromptSeed).Str("memory_map", xr.MemoryMap()).Msg("synced chat system prompt into x-ray memory")
}

// newLLM builds the model backend for one component (reflection or chat):
// the Claude Messages API with --llm=anthropic, the local Claude Code CLI with
// --llm=claude-cli, otherwise Gemini.
func newLLM(cfg config.Config, log zerolog.Logger, gem *gemini.Client, ac *anthropic.Client, tracker *usage.Tracker, name string, timeout time.Duration) llm.LLM {
	if cfg.AnthropicAPI() {
		return llm.Anthropic{Client: ac, Model: cfg.ClaudeModel, Timeout: timeout, Tracker: tracker, Log: log, Name: name}
	}
	if cfg.ClaudeCLI() {
		return llm.ClaudeCLI{Bin: cfg.ClaudeBin, Model: cfg.ClaudeModel, Timeout: timeout, Tracker: tracker, Log: log, Name: name}
	}
	return llm.Gemini{Client: gem, Timeout: timeout, Log: log, Name: name}
}

// effectiveModel is the model a component really uses: with a Claude backend
// a Gemini default (e.g. --chat-model) resolves to --claude-model, so the UI,
// logs and usage show the model that runs.
func effectiveModel(cfg config.Config, m string) string {
	if cfg.AnthropicAPI() {
		return llm.Anthropic{Model: cfg.ClaudeModel}.ResolveModel(m)
	}
	if cfg.ClaudeCLI() {
		return llm.ClaudeCLI{Model: cfg.ClaudeModel}.ResolveModel(m)
	}
	return m
}

// llmBackend names the model backend for logs.
func llmBackend(cfg config.Config, gem *gemini.Client) string {
	if cfg.AnthropicAPI() {
		return "anthropic"
	}
	if cfg.ClaudeCLI() {
		return "claude-cli"
	}
	return gem.BackendName()
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// gateOrNil keeps the analyzer's Gate a true nil interface when rules are off.
func gateOrNil(s *rules.Store) analyzer.EventGate {
	if s == nil {
		return nil
	}
	return s
}

// startReflection wires the reflection loop: the system prompt from x-ray
// memory (optionally seeded once from a file), the in-process tools, the
// Gemini reflection model, predictions, and the announcer.
func startReflection(ctx context.Context, cfg config.Config, log zerolog.Logger, model llm.LLM, backend string, xr *xray.Client,
	sources mcpserver.Sources, store *issue.Store, evbuf *observe.EventBuffer, ruleStore *rules.Store, health *reflection.HealthStore, workspace string, tools mcpserver.ToolRunner) error {
	prompt := &reflection.PromptLoader{Mem: xr, Key: cfg.ReflectionPromptKey, QN: cfg.ReflectionPromptQN, TTL: cfg.ReflectionPromptTTL, Log: log}
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	_, perr := prompt.Load(lctx)
	if errors.Is(perr, reflection.ErrPromptMissing) && cfg.ReflectionPromptSeed != "" && cfg.ReflectionPromptQN == "" {
		b, err := os.ReadFile(cfg.ReflectionPromptSeed)
		if err != nil {
			cancel()
			return fmt.Errorf("--reflection-prompt-seed: %w", err)
		}
		if err := reflection.SeedPrompt(lctx, xr, cfg.ReflectionPromptKey, string(b)); err != nil {
			log.Warn().Err(err).Str("component", "reflection").Msg("seeding reflection system prompt failed")
		} else {
			log.Info().Str("component", "reflection").Str("prompt_key", cfg.ReflectionPromptKey).Str("file", cfg.ReflectionPromptSeed).Str("memory_map", xr.MemoryMap()).Msg("seeded reflection system prompt into x-ray memory")
			_, perr = prompt.Load(lctx)
		}
	}
	cancel()
	if perr != nil {
		log.Warn().Err(perr).Str("component", "reflection").Str("prompt", prompt.Source()).Str("memory_map", xr.MemoryMap()).
			Msg("reflection system prompt not loaded; passes fail until it exists in x-ray memory")
	}

	var preds reflection.PredictionSource = reflection.NoPredictions{}
	if strings.EqualFold(cfg.ReflectionPredictions, "xray") {
		preds = reflection.MemoryPredictions{Mem: xr}
	}
	mem := analyzer.Adapter{Client: xr}
	runner := reflection.New(reflection.Config{
		Model:            effectiveModel(cfg, cfg.ReflectionModel),
		Interval:         cfg.ReflectionInterval,
		CheckInterval:    cfg.ReflectionCheckInterval,
		MinEarlyGap:      cfg.ReflectionMinEarlyGap,
		IssueDebounce:    cfg.ReflectionIssueDebounce,
		CriticalBypass:   cfg.ReflectionCriticalBypass,
		StaleAfter:       cfg.ReflectionStaleAfter,
		PassTimeout:      cfg.ReflectionTimeout,
		MaxMemoryWrites:  cfg.ReflectionMaxMemoryWrites,
		MaxMessages:      cfg.ReflectionMaxMessages,
		IssueActions:     cfg.ReflectionIssueActions,
		RulesEnabled:     cfg.ReflectionRules,
		DryRun:           cfg.ReflectionDryRun,
		DefaultWorkspace: workspace,
	}, reflection.Deps{
		LLM:         model,
		Memory:      xr,
		Tools:       tools,
		Prompt:      prompt,
		Issues:      store,
		Events:      evbuf,
		Predictions: preds,
		Announcer:   analyzer.LogAnnouncer{Log: log, Memory: mem, Workspace: workspace},
		Rules:       ruleStore,
		Health:      health,
	}, log)
	rc := runner.Config()
	log.Info().
		Str("component", "reflection").
		Str("model", rc.Model).
		Str("backend", backend).
		Dur("interval", rc.Interval).
		Dur("checkInterval", rc.CheckInterval).
		Dur("minEarlyGap", rc.MinEarlyGap).
		Dur("issueDebounce", rc.IssueDebounce).
		Bool("criticalBypass", rc.CriticalBypass).
		Dur("staleAfter", rc.StaleAfter).
		Dur("passTimeout", rc.PassTimeout).
		Dur("callTimeout", cfg.ReflectionCallTimeout).
		Int("maxMemoryWrites", rc.MaxMemoryWrites).
		Bool("issueActions", rc.IssueActions).
		Bool("rules", rc.RulesEnabled).
		Bool("dryRun", rc.DryRun).
		Str("prompt", prompt.Source()).
		Str("predictions", cfg.ReflectionPredictions).
		Msg("reflection loop")
	store.OnChange(runner.NotifyIssueChange)
	runner.Start(ctx)
	return nil
}

// startAgentTools builds actor management (--actor-server) and starts the job
// scheduler (--scheduler, needs a model), and returns base plus their chat
// tools. Scheduled jobs run on base plus read-only actor tools, so a job
// cannot schedule jobs or change actors.
func startAgentTools(ctx context.Context, cfg config.Config, log zerolog.Logger, gem *gemini.Client, anthropicClient *anthropic.Client,
	xr *xray.Client, tracker *usage.Tracker, workspace string, base mcpserver.ToolRunner) mcpserver.ToolRunner {
	var extras []mcpserver.ToolRunner
	var jobExtras []mcpserver.ToolRunner
	if cfg.ActorServer != "" {
		m := actors.New(actors.ExecRunner{Bin: cfg.ActorBin, Server: cfg.ActorServer}, actors.Options{Actions: cfg.ActorActions, Self: cfg.ActorSelf})
		extras = append(extras, actors.Tools{M: m})
		jobExtras = append(jobExtras, actors.Tools{M: m, ReadOnly: true})
		log.Info().Str("component", "actors").Str("server", cfg.ActorServer).Bool("actions", cfg.ActorActions).Str("self", cfg.ActorSelf).Msg("actor management enabled")
	}
	modelOn := cfg.Claude() || (cfg.Gemini && gem != nil)
	if !cfg.Scheduler || !modelOn {
		if cfg.Scheduler {
			log.Info().Str("component", "scheduler").Msg("scheduler off: no model backend (--gemini or --llm)")
		}
		return mcpserver.WithExtra(base, extras...)
	}
	engine := &chat.Engine{
		LLM:          newLLM(cfg, log, gem, anthropicClient, tracker, "scheduler", cfg.ChatTimeout),
		Model:        effectiveModel(cfg, cfg.ChatModel),
		Tools:        mcpserver.WithExtra(base, jobExtras...),
		MaxToolCalls: 16,
		MaxTurns:     10,
		Log:          log,
	}
	var mem scheduler.Memory
	if xr != nil {
		mem = xr
		engine.Memory = xr
		engine.Prompt = &prompt.Loader{Mem: xr, Key: cfg.ChatPromptKey, TTL: cfg.ReflectionPromptTTL, Log: log}
	}
	sched := scheduler.New(scheduler.ChatExecutor{Engine: engine}, mem, scheduler.Options{Workspace: workspace, MaxJobs: cfg.SchedulerMaxJobs, Log: log})
	lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	if err := sched.Load(lctx); err != nil {
		log.Warn().Err(err).Str("component", "scheduler").Msg("loading scheduled jobs from x-ray failed")
	}
	cancel()
	sched.Start(ctx)
	log.Info().Str("component", "scheduler").Bool("persist", mem != nil).Int("max_jobs", cfg.SchedulerMaxJobs).Msg("scheduler started")
	extras = append(extras, scheduler.Tools{S: sched})
	return mcpserver.WithExtra(base, extras...)
}
