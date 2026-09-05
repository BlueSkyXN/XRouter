package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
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

	srv := NewServer(cfg)

	// Public data-plane server.
	handler := srv.routes()
	httpServer := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           handler,
		ReadHeaderTimeout: time.Duration(cfg.Server.ReadHeaderTimeoutMS) * time.Millisecond,
		IdleTimeout:       90 * time.Second,
	}

	log.Printf("xrouter listening on %s", cfg.Server.Listen)

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.ListenAndServe()
	}()

	// FIX FIND-003: Independent admin listener (disabled by default).
	var adminServer *http.Server
	if cfg.Admin.Enabled {
		adminListen := cfg.Admin.Listen
		if adminListen == "" {
			adminListen = "127.0.0.1:8081"
		}
		adminKeys := configuredAdminKeys(cfg.Admin)
		if len(adminKeys) == 0 {
			log.Fatalf("admin.enabled=true but no admin keys configured (admin.api_keys_env)")
		}
		adminServer = &http.Server{
			Addr:              adminListen,
			Handler:           srv.adminRoutes(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       90 * time.Second,
		}
		log.Printf("xrouter admin listening on %s", adminListen)
		go func() {
			if err := adminServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("admin server error: %v", err)
			}
		}()
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	case sig := <-stop:
		log.Printf("xrouter shutting down after %s", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			log.Fatal(err)
		}
		if adminServer != nil {
			if err := adminServer.Shutdown(ctx); err != nil {
				log.Printf("admin shutdown error: %v", err)
			}
		}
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

	data, err := os.ReadFile(path)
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

	// Use the unified deterministic resolver (FIX FIND-009).
	route, routeName, ok := ResolveRouteFromConfig(cfg.Routes, *model)
	if !ok {
		fmt.Printf("ERROR: no route found for model %q\n", *model)
		os.Exit(1)
	}

	// 使用 PurePlanner 生成计划
	planner := NewPurePlanner(&cfg.Runtime, cfg.Routes)
	planReq := PlanRequest{
		RequestID: randomID("req_"),
		ModelID:   *model,
		Body:      map[string]any{"model": *model},
		APIKind:   APIChat,
		Mode:      ModePlan,
	}

	result := planner.Plan(planReq, route, "")

	if result.Err != nil {
		fmt.Printf("ERROR: plan failed: %v\n", result.Err)
		os.Exit(1)
	}

	// 输出计划
	output := map[string]any{
		"route":        routeName,
		"plan_id":      result.Plan.PlanID,
		"plan_type":    result.Plan.PlanType,
		"flow_id":      result.Plan.FlowID,
		"max_calls":    result.Plan.MaxCalls,
		"max_parallel": result.Plan.MaxParallel,
		"est_cost":     result.Plan.EstCost,
		"est_latency":  result.Plan.EstLatency,
		"nodes":        result.Plan.Nodes,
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
		fmt.Printf("   WARNING: credentials loaded for: %s\n", strings.Join(accounts, ", "))
	} else {
		fmt.Println("   OK: no credentials loaded (or all missing)")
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

// runRuntimeStatus 显示运行时状态
func runRuntimeStatus(args []string) {
	fs := flag.NewFlagSet("runtime status", flag.ExitOnError)
	configPath := fs.String("config", getenvDefault("XROUTER_CONFIG", "config.example.json"), "path to XRouter JSON config")
	fs.Parse(args)

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Printf("ERROR: load config: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("Runtime Status")
	fmt.Println("==============")
	fmt.Printf("Config: %s\n", *configPath)
	fmt.Printf("Providers: %d\n", len(cfg.Providers))
	fmt.Printf("Accounts:  %d\n", len(cfg.Accounts))
	fmt.Printf("Models:    %d\n", len(cfg.Models))
	fmt.Printf("Targets:   %d\n", len(cfg.Targets))
	fmt.Printf("Routes:    %d\n", len(cfg.Routes))
}

// runRuntimeApply 应用新配置
func runRuntimeApply(args []string) {
	fs := flag.NewFlagSet("runtime apply", flag.ExitOnError)
	configPath := fs.String("config", "", "path to new config to apply")
	fs.Parse(args)

	path := *configPath
	if path == "" && fs.NArg() > 0 {
		path = fs.Arg(0)
	}

	if path == "" {
		fmt.Println("ERROR: config path is required")
		os.Exit(1)
	}

	// 验证新配置
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Printf("ERROR: cannot read config: %v\n", err)
		os.Exit(1)
	}

	compiler := NewManifestCompiler()
	result := compiler.Compile(data, path)

	if result.Err != nil {
		fmt.Printf("ERROR: invalid config: %v\n", result.Err)
		os.Exit(1)
	}

	fmt.Printf("Config validated: %s\n", result.Snapshot.RevisionID)
	fmt.Println("Note: Runtime apply requires a running server with Admin API enabled")
	fmt.Println("Use: curl -X POST http://localhost:8080/admin/v1/runtime/apply -d '{\"path\":\"" + path + "\"}'")
}

// runRuntimeRollback 回滚配置
func runRuntimeRollback(args []string) {
	fmt.Println("Note: Runtime rollback requires a running server with Admin API enabled")
	fmt.Println("Use: curl -X POST http://localhost:8080/admin/v1/runtime/rollback")
}

// runRuntimeExport 导出配置
func runRuntimeExport(args []string) {
	fs := flag.NewFlagSet("runtime export", flag.ExitOnError)
	configPath := fs.String("config", getenvDefault("XROUTER_CONFIG", "config.example.json"), "path to XRouter JSON config")
	output := fs.String("output", "", "output file path (default: stdout)")
	fs.Parse(args)

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Printf("ERROR: load config: %v\n", err)
		os.Exit(1)
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		fmt.Printf("ERROR: marshal config: %v\n", err)
		os.Exit(1)
	}

	if *output != "" {
		if err := os.WriteFile(*output, data, 0644); err != nil {
			fmt.Printf("ERROR: write output: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Config exported to: %s\n", *output)
	} else {
		fmt.Println(string(data))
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
  XROUTER_API_KEYS  Comma-separated API keys for authentication`)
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
