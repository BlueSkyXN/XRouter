package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
)

// CLI 子命令
const (
	cmdServe    = "serve"
	cmdValidate = "validate"
	cmdPlan     = "plan"
	cmdPreview  = "preview"
	cmdDoctor   = "doctor"
	cmdVersion  = "version"
	cmdRuntime  = "runtime"
	cmdHelp     = "help"
)

func main() {
	// 检查是否有子命令
	if len(os.Args) > 1 {
		subcommand := os.Args[1]

		// 处理子命令
		switch subcommand {
		case cmdServe:
			runServe(os.Args[2:])
			return
		case cmdValidate:
			runValidate(os.Args[2:])
			return
		case cmdPlan:
			runPlan(os.Args[2:])
			return
		case cmdPreview:
			runPreview(os.Args[2:])
			return
		case cmdDoctor:
			runDoctor(os.Args[2:])
			return
		case cmdVersion, "-version", "--version":
			printVersion()
			return
		case cmdRuntime:
			runRuntime(os.Args[2:])
			return
		case cmdHelp, "-h", "--help":
			printUsage()
			return
		}
	}

	// 向后兼容：无子命令时使用旧行为
	runLegacy()
}

// runLegacy 向后兼容的旧行为
func runLegacy() {
	configPath := flag.String("config", getenvDefault("XROUTER_CONFIG", "config.example.json"), "path to XRouter JSON config")
	showVersion := flag.Bool("version", false, "print version information and exit")
	flag.Parse()

	if *showVersion {
		printVersion()
		return
	}

	runServeWithConfig(*configPath)
}

// runServe 启动服务器
func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	configPath := fs.String("config", getenvDefault("XROUTER_CONFIG", "config.example.json"), "path to XRouter JSON config")
	fs.Parse(args)

	runServeWithConfig(*configPath)
}

// runServeWithConfig starts the public data-plane server and optionally an
// independent admin listener.
func runServeWithConfig(configPath string) {
	cfg, err := LoadConfig(configPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	warnIfUnauthenticatedProviderCredentials(cfg, configuredAPIKeys(cfg.Auth))

	srv, err := NewServerChecked(cfg)
	if err != nil {
		log.Fatalf("initialize server: %v", err)
	}

	// Bind both listeners before serving either, so a failed admin bind is not
	// reported as a usable partially started instance.
	publicListener, err := net.Listen("tcp", cfg.Server.Listen)
	if err != nil {
		log.Fatalf("bind public listener: %v", err)
	}
	defer publicListener.Close()
	httpServer := &http.Server{Addr: cfg.Server.Listen, Handler: srv.routes(),
		ReadHeaderTimeout: time.Duration(cfg.Server.ReadHeaderTimeoutMS) * time.Millisecond, IdleTimeout: 90 * time.Second}
	var adminServer *http.Server
	var adminListener net.Listener
	if cfg.Admin.Enabled {
		if len(configuredAdminKeys(cfg.Admin)) == 0 {
			log.Fatal("admin.enabled=true but no admin keys configured")
		}
		address := cfg.Admin.Listen
		if address == "" {
			address = "127.0.0.1:8081"
		}
		adminListener, err = net.Listen("tcp", address)
		if err != nil {
			log.Fatalf("bind admin listener: %v", err)
		}
		defer adminListener.Close()
		adminServer = &http.Server{Addr: address, Handler: srv.adminRoutes(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	}
	errCh := make(chan error, 2)
	go func() { errCh <- httpServer.Serve(publicListener) }()
	log.Printf("xrouter listening on %s", publicListener.Addr())
	if adminServer != nil {
		go func() { errCh <- adminServer.Serve(adminListener) }()
		log.Printf("xrouter admin listening on %s", adminListener.Addr())
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	var serveErr error
	select {
	case serveErr = <-errCh:
	case sig := <-stop:
		log.Printf("xrouter shutting down after %s", sig)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Shutdown concurrently; a public streaming client must not prevent admin shutdown.
	done := make(chan error, 2)
	go func() { done <- httpServer.Shutdown(ctx) }()
	count := 1
	if adminServer != nil {
		count++
		go func() { done <- adminServer.Shutdown(ctx) }()
	}
	for i := 0; i < count; i++ {
		if err := <-done; err != nil {
			log.Printf("shutdown: %v", err)
			_ = httpServer.Close()
			if adminServer != nil {
				_ = adminServer.Close()
			}
		}
	}
	if serveErr != nil && serveErr != http.ErrServerClosed {
		log.Fatalf("serve: %v", serveErr)
	}

}

// runValidate 验证配置文件
func runValidate(args []string) {
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	configPath := fs.String("config", "", "path to XRouter JSON config to validate")
	fs.Parse(args)

	path := *configPath
	if path == "" && fs.NArg() > 0 {
		path = fs.Arg(0)
	}
	if path == "" {
		path = getenvDefault("XROUTER_CONFIG", "config.example.json")
	}

	data, err := readConfigFile(path)
	if err != nil {
		fmt.Printf("ERROR: cannot read config file: %v\n", err)
		os.Exit(1)
	}

	compiler := NewManifestCompiler()
	result := compiler.Compile(data, path)

	if result.Err != nil {
		fmt.Printf("INVALID: %v\n", result.Err)
		if len(result.Problems) > 0 {
			fmt.Println("\nProblems:")
			for _, p := range result.Problems {
				fmt.Printf("  - %s\n", p)
			}
		}
		os.Exit(1)
	}

	fmt.Println("VALID")
	fmt.Printf("  Revision: %s\n", result.Snapshot.RevisionID)
	fmt.Printf("  Digest:   %s\n", result.Snapshot.RevisionDigest[:16])
	fmt.Printf("  Providers: %d\n", len(result.Snapshot.Config.Providers))
	fmt.Printf("  Accounts:  %d\n", len(result.Snapshot.Config.Accounts))
	fmt.Printf("  Models:    %d\n", len(result.Snapshot.Config.Models))
	fmt.Printf("  Targets:   %d\n", len(result.Snapshot.Config.Targets))
	fmt.Printf("  Pools:     %d\n", len(result.Snapshot.Config.Pools))
	fmt.Printf("  Routes:    %d\n", len(result.Snapshot.Config.Routes))

	if len(result.Problems) > 0 {
		fmt.Println("\nWarnings:")
		for _, p := range result.Problems {
			fmt.Printf("  - %s\n", p)
		}
	}
}

// runPlan 生成执行计划
func runPlan(args []string) {
	fs := flag.NewFlagSet("plan", flag.ExitOnError)
	configPath := fs.String("config", getenvDefault("XROUTER_CONFIG", "config.example.json"), "path to XRouter JSON config")
	model := fs.String("model", "", "model ID to plan for")
	fs.Parse(args)

	if *model == "" && fs.NArg() > 0 {
		*model = fs.Arg(0)
	}

	if *model == "" {
		fmt.Println("ERROR: model is required")
		fmt.Println("Usage: xrouter plan -model <model-id>")
		os.Exit(1)
	}

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Printf("ERROR: load config: %v\n", err)
		os.Exit(1)
	}

	result, routeName := StaticPlan(cfg, PlanRequest{RequestID: randomID("req_"), ModelID: *model, Body: map[string]any{"model": *model}, APIKind: APIChat, Mode: ModePlan})

	if result.Err != nil {
		fmt.Printf("ERROR: plan failed: %v\n", result.Err)
		os.Exit(1)
	}

	// 输出计划
	output := map[string]any{
		"route":          routeName,
		"plan_id":        result.Plan.PlanID,
		"plan_type":      result.Plan.PlanType,
		"flow_id":        result.Plan.FlowID,
		"max_calls":      result.Plan.MaxCalls,
		"max_parallel":   result.Plan.MaxParallel,
		"bound_scope":    result.Plan.BoundScope,
		"estimate_basis": result.Plan.EstimateBasis,
		"observations":   "empty_static_snapshot",
		"est_cost":       result.Plan.EstCost,
		"est_latency":    result.Plan.EstLatency,
		"nodes":          result.Plan.Nodes,
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.Encode(output)
}

// runPreview 预览执行计划
func runPreview(args []string) {
	// Preview 与 Plan 类似
	runPlan(args)
}

// runDoctor 检查系统健康
func runDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	configPath := fs.String("config", getenvDefault("XROUTER_CONFIG", "config.example.json"), "path to XRouter JSON config")
	fs.Parse(args)

	fmt.Println("XRouter Doctor")
	fmt.Println("==============")

	// 检查配置文件
	fmt.Printf("\n1. Config file: %s\n", *configPath)
	if _, err := os.Stat(*configPath); err != nil {
		fmt.Printf("   ERROR: cannot access config file: %v\n", err)
	} else {
		fmt.Println("   OK: file exists")
	}

	// 加载并验证配置
	cfg, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Printf("   ERROR: invalid config: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("   OK: config is valid")

	// 检查资源
	fmt.Printf("\n2. Resources:\n")
	fmt.Printf("   Providers: %d\n", len(cfg.Providers))
	fmt.Printf("   Accounts:  %d\n", len(cfg.Accounts))
	fmt.Printf("   Models:    %d\n", len(cfg.Models))
	fmt.Printf("   Targets:   %d\n", len(cfg.Targets))
	fmt.Printf("   Pools:     %d\n", len(cfg.Pools))
	fmt.Printf("   Routes:    %d\n", len(cfg.Routes))

	// 检查凭据
	fmt.Printf("\n3. Credentials:\n")
	accounts := unauthenticatedProviderCredentialNames(cfg)
	if len(accounts) > 0 {
		fmt.Printf("   INFO: credentials loaded for: %s\n", strings.Join(accounts, ", "))
	} else {
		fmt.Println("   WARNING: no upstream credentials loaded; configure account credential environment variables before real requests")
	}

	// 检查 API keys
	apiKeys := configuredAPIKeys(cfg.Auth)
	if len(apiKeys) > 0 {
		fmt.Printf("   OK: %d API key(s) configured\n", len(apiKeys))
	} else {
		fmt.Println("   WARNING: no API keys configured (open access)")
	}

	// 检查 state_dir
	fmt.Printf("\n4. State directory:\n")
	if cfg.Server.StateDir != "" {
		if _, err := os.Stat(cfg.Server.StateDir); err != nil {
			fmt.Printf("   WARNING: state_dir %q does not exist (will be created)\n", cfg.Server.StateDir)
		} else {
			fmt.Printf("   OK: %s\n", cfg.Server.StateDir)
		}
	} else {
		fmt.Println("   INFO: state_dir not configured (File-managed Mode)")
	}

	fmt.Println("\n==============")
	fmt.Println("Doctor check complete")
}

// runRuntime 运行时管理
func runRuntime(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: xrouter runtime <status|apply|rollback|export>")
		os.Exit(1)
	}

	subcommand := args[0]

	switch subcommand {
	case "status":
		runRuntimeStatus(args[1:])
	case "apply":
		runRuntimeApply(args[1:])
	case "rollback":
		runRuntimeRollback(args[1:])
	case "export":
		runRuntimeExport(args[1:])
	default:
		fmt.Printf("Unknown runtime subcommand: %s\n", subcommand)
		fmt.Println("Usage: xrouter runtime <status|apply|rollback|export>")
		os.Exit(1)
	}
}

func runRuntimeStatus(args []string)   { runRuntimeCommand("status", args) }
func runRuntimeApply(args []string)    { runRuntimeCommand("apply", args) }
func runRuntimeRollback(args []string) { runRuntimeCommand("rollback", args) }
func runRuntimeExport(args []string)   { runRuntimeCommand("export", args) }
func runRuntimeCommand(command string, args []string) {
	if err := executeRuntimeCommand(command, args, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
}

// printUsage 打印使用说明
func printUsage() {
	fmt.Println(`XRouter - Self-hosted OpenAI-compatible LLM routing control layer

Usage:
  xrouter <command> [options]

Commands:
  serve       Start the XRouter server (default if no command given)
  validate    Validate a configuration file
  plan        Generate an execution plan for a model request
  preview     Preview an execution plan (alias for plan)
  doctor      Check system health and configuration
  version     Print version information
  runtime     Runtime management (status|apply|rollback|export)
  help        Show this help message

Examples:
  xrouter serve -config config.example.json
  xrouter validate -config config.example.json
  xrouter plan -model xrouter/auto
  xrouter doctor
  xrouter runtime status

Legacy usage (backward compatible):
  xrouter -config config.example.json
  xrouter -version

Environment variables:
  XROUTER_CONFIG    Default config file path
  XROUTER_API_KEYS  Comma-separated data-plane API keys
  XROUTER_ADMIN_URL Admin API origin (default http://127.0.0.1:8081)
  XROUTER_ADMIN_KEY Admin API client token (never passed on command line)`)
}

func getenvDefault(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func warnIfUnauthenticatedProviderCredentials(cfg Config, apiKeys map[string]struct{}) {
	if len(apiKeys) > 0 {
		return
	}
	providers := unauthenticatedProviderCredentialNames(cfg)
	if len(providers) == 0 {
		return
	}
	apiKeysEnv := strings.TrimSpace(cfg.Auth.APIKeysEnv)
	if apiKeysEnv == "" {
		apiKeysEnv = "auth.api_keys_env"
	}
	log.Printf("WARNING: provider credentials are loaded for %s but no XRouter API keys are configured; shared or public deployments should set auth.api_keys or %s", strings.Join(providers, ","), apiKeysEnv)
}

func unauthenticatedProviderCredentialNames(cfg Config) []string {
	// Phase 0: 凭据现在在 Accounts 中，而不是 Providers 中
	accounts := make([]string, 0, len(cfg.Accounts))
	for name, account := range cfg.Accounts {
		if accountHasLoadedCredential(account) {
			accounts = append(accounts, name)
		}
	}
	sort.Strings(accounts)
	return accounts
}

func accountHasLoadedCredential(account UpstreamAccountSpec) bool {
	if strings.TrimSpace(account.Credential.Value) != "" {
		return true
	}
	if strings.TrimSpace(account.Credential.Env) == "" {
		return false
	}
	return strings.TrimSpace(os.Getenv(account.Credential.Env)) != ""
}
