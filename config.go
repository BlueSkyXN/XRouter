package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
)

// StrictDecodeConfig decodes config bytes using a strict JSON decoder that
// rejects unknown fields, empty input, multiple JSON documents, and trailing
// non-whitespace bytes. All config entry points (LoadConfig, CLI, Admin,
// ManifestCompiler) must call this single function.
// FIX FIND-006: LoadConfig previously used lenient json.Unmarshal.
func StrictDecodeConfig(data []byte) (Config, error) {
	var cfg Config
	if len(bytes.TrimSpace(data)) == 0 {
		return cfg, fmt.Errorf("config is empty")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("strict decode: %w", err)
	}

	// Reject multiple JSON documents or trailing non-whitespace.
	// A second Decode must return io.EOF.
	var trailer json.RawMessage
	if err := decoder.Decode(&trailer); err != io.EOF {
		if err != nil {
			return cfg, fmt.Errorf("trailing data after config JSON: %w", err)
		}
		return cfg, fmt.Errorf("config contains multiple JSON documents; only one is allowed")
	}

	return cfg, nil
}

func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	cfg, err := StrictDecodeConfig(data)
	if err != nil {
		return Config{}, err
	}
	cfg.applyDefaults()
	cfg.Runtime = cfg.Resolve()
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	var problems []string

	// 1. Provider 校验
	if len(c.Providers) == 0 {
		problems = append(problems, "config.providers is empty")
	}
	for name, provider := range c.Providers {
		if strings.TrimSpace(name) == "" {
			problems = append(problems, "provider name must not be empty")
		}
		if strings.TrimSpace(provider.Kind) == "" {
			problems = append(problems, fmt.Sprintf("provider %q kind is empty", name))
		}
		if len(provider.Protocols) == 0 {
			problems = append(problems, fmt.Sprintf("provider %q protocols is empty", name))
		} else {
			hasChat := false
			hasResponses := false
			for _, p := range provider.Protocols {
				if p == "chat" {
					hasChat = true
				}
				if p == "responses" {
					hasResponses = true
				}
			}
			if !hasChat && !hasResponses {
				problems = append(problems, fmt.Sprintf("provider %q protocols must include chat or responses", name))
			}
		}
	}

	// 2. Account 校验
	for name, account := range c.Accounts {
		if strings.TrimSpace(name) == "" {
			problems = append(problems, "account name must not be empty")
		}
		if strings.TrimSpace(account.Provider) == "" {
			problems = append(problems, fmt.Sprintf("account %q provider is empty", name))
		} else if _, ok := c.Providers[account.Provider]; !ok {
			problems = append(problems, fmt.Sprintf("account %q references missing provider %q", name, account.Provider))
		}
		base := strings.TrimSpace(account.BaseURL)
		if base == "" {
			problems = append(problems, fmt.Sprintf("account %q base_url is empty", name))
		} else if u, err := url.Parse(base); err != nil || u.Scheme == "" || u.Host == "" {
			problems = append(problems, fmt.Sprintf("account %q base_url is invalid", name))
		}
		// FIX FIND-006: credential_ref must have exactly one source.
		// file is unsupported in this slice.
		srcCount := 0
		if account.Credential.Env != "" {
			srcCount++
		}
		if account.Credential.Value != "" {
			srcCount++
		}
		if account.Credential.File != "" {
			srcCount++
		}
		if srcCount == 0 {
			problems = append(problems, fmt.Sprintf("account %q credential_ref must specify exactly one of env or value", name))
		}
		if srcCount > 1 {
			problems = append(problems, fmt.Sprintf("account %q credential_ref must specify exactly one source; got %d (env+value+file are mutually exclusive)", name, srcCount))
		}
		if account.Credential.File != "" {
			problems = append(problems, fmt.Sprintf("account %q credential_ref.file is unsupported in this version; use env or value", name))
		}
		if account.Priority < 0 {
			problems = append(problems, fmt.Sprintf("account %q priority must be non-negative", name))
		}
		if account.Weight < 0 {
			problems = append(problems, fmt.Sprintf("account %q weight must be non-negative", name))
		}
		if account.MaxInflight < 0 {
			problems = append(problems, fmt.Sprintf("account %q max_inflight must be non-negative", name))
		}
		// failure_domain 校验
		if account.FailureDomain != "" {
			switch account.FailureDomain {
			case "provider", "account", "region", "endpoint":
				// 合法
			default:
				problems = append(problems, fmt.Sprintf("account %q failure_domain must be provider/account/region/endpoint", name))
			}
		}
	}

	// 3. Model 校验
	for name, model := range c.Models {
		if strings.TrimSpace(name) == "" {
			problems = append(problems, "model name must not be empty")
		}
		if !model.Capabilities.Chat && !model.Capabilities.Responses {
			problems = append(problems, fmt.Sprintf("model %q capabilities must include chat or responses", name))
		}
		if model.Quality < 0 || model.Quality > 1 {
			problems = append(problems, fmt.Sprintf("model %q quality must be in [0,1]", name))
		}
		if model.Reliability < 0 || model.Reliability > 1 {
			problems = append(problems, fmt.Sprintf("model %q reliability must be in [0,1]", name))
		}
		if model.UncertaintyPrior < 0 || model.UncertaintyPrior > 1 {
			problems = append(problems, fmt.Sprintf("model %q uncertainty_prior must be in [0,1]", name))
		}
	}

	// 4. Target 校验
	for name, target := range c.Targets {
		if strings.TrimSpace(name) == "" {
			problems = append(problems, "target name must not be empty")
		}
		if strings.TrimSpace(target.Model) == "" {
			problems = append(problems, fmt.Sprintf("target %q model is empty", name))
		} else if _, ok := c.Models[target.Model]; !ok {
			problems = append(problems, fmt.Sprintf("target %q references missing model %q", name, target.Model))
		}
		if strings.TrimSpace(target.Account) == "" {
			problems = append(problems, fmt.Sprintf("target %q account is empty", name))
		} else if _, ok := c.Accounts[target.Account]; !ok {
			problems = append(problems, fmt.Sprintf("target %q references missing account %q", name, target.Account))
		}
		// protocol 必须被 provider 支持
		if target.Protocol != "" {
			account, ok := c.Accounts[target.Account]
			if ok {
				provider, ok := c.Providers[account.Provider]
				if ok {
					supported := false
					for _, p := range provider.Protocols {
						if p == target.Protocol {
							supported = true
							break
						}
					}
					if !supported {
						problems = append(problems, fmt.Sprintf("target %q protocol %q not supported by provider %q", name, target.Protocol, account.Provider))
					}
				}
			}
		}
	}

	// 5. Pool 校验
	for name, pool := range c.Pools {
		if strings.TrimSpace(name) == "" {
			problems = append(problems, "pool name must not be empty")
		}
		switch pool.Kind {
		case "model_pool":
			if len(pool.Models) == 0 {
				problems = append(problems, fmt.Sprintf("pool %q model_pool must have at least one model", name))
			}
			for _, modelID := range pool.Models {
				if _, ok := c.Models[modelID]; !ok {
					problems = append(problems, fmt.Sprintf("pool %q references missing model %q", name, modelID))
				}
			}
		case "target_pool":
			if len(pool.Targets) == 0 {
				problems = append(problems, fmt.Sprintf("pool %q target_pool must have at least one target", name))
			}
			for _, targetID := range pool.Targets {
				if _, ok := c.Targets[targetID]; !ok {
					problems = append(problems, fmt.Sprintf("pool %q references missing target %q", name, targetID))
				}
			}
		default:
			problems = append(problems, fmt.Sprintf("pool %q kind must be model_pool or target_pool", name))
		}
	}

	// 6. Route 校验
	if c.Routing.DefaultRoute != "" {
		if _, ok := c.Routes[c.Routing.DefaultRoute]; !ok {
			problems = append(problems, fmt.Sprintf("routing.default_route references missing route %q", c.Routing.DefaultRoute))
		}
	}
	for name, route := range c.Routes {
		ctx := fmt.Sprintf("route %q", name)
		switch route.Type {
		case "direct":
			if route.Target == "" && len(route.Candidates) == 0 {
				problems = append(problems, fmt.Sprintf("%s direct route requires target or candidates", ctx))
			}
			c.validateTargetRef(route.Target, ctx+".target", &problems)
			c.validateTargetRefs(route.Candidates, ctx+".candidates", &problems)
			c.validateTargetRefs(route.Fallbacks, ctx+".fallbacks", &problems)
		case "auto":
			if len(route.Candidates) == 0 && len(c.Targets) == 0 {
				problems = append(problems, fmt.Sprintf("%s auto route requires candidates or configured targets", ctx))
			}
			if route.MoARoute != "" {
				if _, ok := c.Routes[route.MoARoute]; !ok {
					problems = append(problems, fmt.Sprintf("%s references missing moa_route %q", ctx, route.MoARoute))
				}
			}
			c.validateTargetRefs(route.Candidates, ctx+".candidates", &problems)
			c.validateTargetRefs(route.Fallbacks, ctx+".fallbacks", &problems)
		case "moa":
			if route.Aggregator == "" {
				problems = append(problems, fmt.Sprintf("%s moa route requires aggregator", ctx))
			}
			if len(route.References) == 0 {
				problems = append(problems, fmt.Sprintf("%s moa route requires references", ctx))
			}
			c.validateTargetRef(route.Aggregator, ctx+".aggregator", &problems)
			c.validateTargetRefs(route.References, ctx+".references", &problems)
			c.validateTargetRefs(route.Fallbacks, ctx+".fallbacks", &problems)
		case "mov":
			if route.Flow != "" && !isSupportedMoVFlow(route.Flow) {
				problems = append(problems, fmt.Sprintf("%s uses unsupported mov flow %q", ctx, route.Flow))
			}
			if len(route.Stages) > 0 {
				problems = append(problems, fmt.Sprintf("%s mov stages are reserved and not executable in this release", ctx))
			}
			if len(movPrimaryTargets(route)) == 0 {
				problems = append(problems, fmt.Sprintf("%s mov route requires at least one target, candidate, reference, aggregator, or fallback", ctx))
			}
			c.validateTargetRef(route.Target, ctx+".target", &problems)
			c.validateTargetRefs(route.Candidates, ctx+".candidates", &problems)
			c.validateTargetRefs(route.References, ctx+".references", &problems)
			c.validateTargetRef(route.Aggregator, ctx+".aggregator", &problems)
			c.validateTargetRefs(route.Fallbacks, ctx+".fallbacks", &problems)
			for i, stage := range route.Stages {
				c.validateTargetRefs(stage.Targets, fmt.Sprintf("%s.stages[%d].targets", ctx, i), &problems)
			}
		case "passthrough":
			c.validatePassthroughRoute(name, ctx, &problems)
		default:
			problems = append(problems, fmt.Sprintf("%s has unsupported type %q", ctx, route.Type))
		}
		c.validateTargetRefs(route.ShadowTargets, ctx+".shadow_targets", &problems)
		for i, listener := range route.SerialListeners {
			c.validateTargetRef(listener.Target, fmt.Sprintf("%s.serial_listeners[%d].target", ctx, i), &problems)
			if listener.Mode != "" && listener.Mode != "serial" {
				problems = append(problems, fmt.Sprintf("%s.serial_listeners[%d].mode has unsupported value %q", ctx, i, listener.Mode))
			}
		}
		if route.Judge.Enabled {
			c.validateTargetRef(route.Judge.Target, ctx+".judge.target", &problems)
			c.validateTargetRefs(route.Judge.Candidates, ctx+".judge.candidates", &problems)
		}
		c.validateKeywordRules(route.KeywordRules, ctx, &problems)
		c.validateTargetRefs(route.Race.Targets, ctx+".race.targets", &problems)
	}

	if len(problems) > 0 {
		return fmt.Errorf("invalid config: %s", strings.Join(problems, "; "))
	}
	return nil
}

func (c Config) validateKeywordRules(rules []KeywordRule, context string, problems *[]string) {
	for i, rule := range rules {
		ruleCtx := fmt.Sprintf("%s.keyword_rules[%d]", context, i)
		if rule.Require && !keywordRuleHasTargetSelector(rule) {
			*problems = append(*problems, fmt.Sprintf("%s require=true needs targets or tags", ruleCtx))
		}
		c.validateTargetRefs(rule.Targets, ruleCtx+".targets", problems)
	}
}

func (c Config) validateTargetRefs(names []string, context string, problems *[]string) {
	for _, name := range names {
		c.validateTargetRef(name, context, problems)
	}
}

func (c Config) validateTargetRef(name, context string, problems *[]string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	// 先查 Targets
	if _, ok := c.Targets[name]; ok {
		return
	}
	// 再查 Pools（Phase 0 只校验不消费，route 引用 pool 报错提示 Phase 4 支持）
	if _, ok := c.Pools[name]; ok {
		*problems = append(*problems, fmt.Sprintf("%s references pool %q which is not yet supported (Phase 4)", context, name))
		return
	}
	// 最后走 passthrough 分支
	if !strings.Contains(name, "/") {
		*problems = append(*problems, fmt.Sprintf("%s references missing target %q", context, name))
		return
	}
	switch normalizeUnknownModelPolicy(c.Routing.UnknownModelPolicy) {
	case "passthrough_openai":
		if _, ok := c.Providers["openai"]; ok {
			return
		}
	case "passthrough_openrouter":
		if _, ok := c.Providers["openrouter"]; ok {
			return
		}
	}
	*problems = append(*problems, fmt.Sprintf("%s references missing target %q", context, name))
}

func (c Config) validatePassthroughRoute(modelID, context string, problems *[]string) {
	if _, ok := c.Targets[modelID]; ok {
		return
	}
	switch normalizeUnknownModelPolicy(c.Routing.UnknownModelPolicy) {
	case "passthrough_openai":
		if _, ok := c.Providers["openai"]; ok {
			// 检查至少一个 enabled account
			hasEnabled := false
			for _, account := range c.Accounts {
				if account.Provider == "openai" && (account.Enabled == nil || *account.Enabled) {
					hasEnabled = true
					break
				}
			}
			if hasEnabled {
				return
			}
		}
	case "passthrough_openrouter":
		if _, ok := c.Providers["openrouter"]; ok {
			hasEnabled := false
			for _, account := range c.Accounts {
				if account.Provider == "openrouter" && (account.Enabled == nil || *account.Enabled) {
					hasEnabled = true
					break
				}
			}
			if hasEnabled {
				return
			}
		}
	}
	*problems = append(*problems, fmt.Sprintf("%s passthrough route requires a configured target named %q or an explicit passthrough provider policy with enabled account", context, modelID))
}

func configuredAPIKeys(auth AuthConfig) map[string]struct{} {
	keys := map[string]struct{}{}
	for _, k := range auth.APIKeys {
		k = strings.TrimSpace(k)
		if k != "" {
			keys[k] = struct{}{}
		}
	}
	if auth.APIKeysEnv != "" {
		for _, k := range strings.Split(os.Getenv(auth.APIKeysEnv), ",") {
			k = strings.TrimSpace(k)
			if k != "" {
				keys[k] = struct{}{}
			}
		}
	}
	return keys
}

// configuredAdminKeys returns admin API keys from the admin config.
// Admin keys must come from a separate env var, not from data-plane auth.
func configuredAdminKeys(admin AdminConfig) map[string]struct{} {
	keys := map[string]struct{}{}
	if admin.APIKeysEnv != "" {
		for _, k := range strings.Split(os.Getenv(admin.APIKeysEnv), ",") {
			k = strings.TrimSpace(k)
			if k != "" {
				keys[k] = struct{}{}
			}
		}
	}
	return keys
}
