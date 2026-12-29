package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
)

// StrictDecodeConfig decodes config bytes using a strict JSON decoder that
// rejects unknown fields, empty input, multiple JSON documents, and trailing
// non-whitespace bytes. All config entry points (LoadConfig, CLI, Admin,
// ManifestCompiler) must call this single function.
func StrictDecodeConfig(data []byte) (Config, error) {
	var cfg Config
	if len(data) > maxConfigBytes {
		return cfg, fmt.Errorf("config exceeds %d bytes", maxConfigBytes)
	}
	if err := checkJSONObject(data); err != nil {
		return cfg, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return cfg, fmt.Errorf("config is empty")
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	var schemaValue any
	schemaDecoder := json.NewDecoder(bytes.NewReader(data))
	schemaDecoder.UseNumber()
	if err := schemaDecoder.Decode(&schemaValue); err != nil {
		return cfg, err
	}
	if err := checkExactSchema(schemaValue, reflect.TypeOf(cfg), "config"); err != nil {
		return cfg, err
	}

	if err := decoder.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("strict decode: %w", err)
	}
	if cfg.SchemaVersion != "xrouter/v1" {
		return cfg, fmt.Errorf("schema_version must be xrouter/v1; unversioned configurations are not supported")
	}
	for id, route := range cfg.Routes {
		if normalizeRouteKind(firstNonEmpty(route.Kind, route.Type)) == "auto" && route.Algorithm != twoStageVersion {
			return cfg, fmt.Errorf("route %q requires algorithm=%s; legacy Auto configurations must be explicitly updated", id, twoStageVersion)
		}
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
	data, err := readConfigFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	result := NewManifestCompiler().Compile(data, path)
	if result.Err != nil {
		return Config{}, result.Err
	}
	return result.Snapshot.Config, nil
}

func (c Config) Validate() error {
	var problems []string
	problems = append(problems, c.validateManaged()...)
	problems = append(problems, c.routingProblems()...)
	if err := c.validateRawValues(); err != nil {
		problems = append(problems, err.Error())
	}
	switch strings.ToLower(strings.TrimSpace(c.Routing.UnknownModelPolicy)) {
	case "", "reject", "passthrough_openai", "passthrough_openrouter", "openai", "openrouter", "passthrough":
	default:
		problems = append(problems, "routing.unknown_model_policy has an unsupported value")
	}
	if c.Admin.Enabled && c.Admin.APIKeysEnv != "" && c.Admin.APIKeysEnv == c.Auth.APIKeysEnv {
		problems = append(problems, "admin.api_keys_env must differ from auth.api_keys_env")
	}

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
				if p != "chat" && p != "responses" {
					problems = append(problems, fmt.Sprintf("provider %q unsupported protocol %q", name, p))
				}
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
		} else if u, err := url.Parse(base); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			problems = append(problems, fmt.Sprintf("account %q base_url is invalid", name))
		}
		// Multiple credential sources would make credential selection ambiguous.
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
		if account.Credential.Secret != "" {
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
		if len(account.FailureDomain) > 256 || strings.TrimSpace(account.FailureDomain) != account.FailureDomain {
			problems = append(problems, fmt.Sprintf("account %q failure_domain must be a trimmed label of at most 256 bytes", name))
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
		sort.Strings(problems)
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

// A shared bounded reader is used by CLI and runtime configuration entry points.
const maxConfigBytes = 32 << 20

func readConfigFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxConfigBytes {
		return nil, fmt.Errorf("config exceeds %d bytes", maxConfigBytes)
	}
	return b, nil
}

// encoding/json accepts duplicate keys by default; manifests deliberately do not.
func checkJSONObject(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	t, err := d.Token()
	if err != nil {
		return fmt.Errorf("config JSON: %w", err)
	}
	if t != json.Delim('{') {
		return fmt.Errorf("config must be a JSON object")
	}
	if err := checkJSONMembers(d, '{', 0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("config must contain exactly one JSON object")
	}
	return nil
}
func checkJSONMembers(d *json.Decoder, open json.Delim, depth int) error {
	if depth > 128 {
		return fmt.Errorf("config nesting exceeds 128 levels")
	}
	seen := map[string]bool{}
	for d.More() {
		if open == '{' {
			key, err := d.Token()
			if err != nil {
				return err
			}
			k, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid object key")
			}
			if seen[k] {
				return fmt.Errorf("duplicate JSON field %q", k)
			}
			seen[k] = true
		}
		t, err := d.Token()
		if err != nil {
			return err
		}
		if delim, ok := t.(json.Delim); ok {
			if delim != '{' && delim != '[' {
				return fmt.Errorf("invalid JSON delimiter")
			}
			if err := checkJSONMembers(d, delim, depth+1); err != nil {
				return err
			}
		}
	}
	_, err := d.Token()
	return err
}

// Reject negative limits before defaulting: a typo must not silently remove a limit.
func (c Config) validateRawValues() error {
	var problems []string
	nonnegative := func(name string, n int64) {
		if n < 0 {
			problems = append(problems, name+" must be non-negative")
		}
	}
	nonnegative("server.request_timeout_ms", int64(c.Server.RequestTimeoutMS))
	nonnegative("server.read_header_timeout_ms", int64(c.Server.ReadHeaderTimeoutMS))
	nonnegative("server.max_request_body_bytes", c.Server.MaxRequestBodyBytes)
	nonnegative("server.max_upstream_body_bytes", c.Server.MaxUpstreamBodyBytes)
	nonnegative("admin.max_request_body_bytes", c.Admin.MaxRequestBodyBytes)
	nonnegative("request_overrides.max_routing_targets", int64(c.RequestOverrides.MaxRoutingTargets))
	nonnegative("request_overrides.max_shadow_targets", int64(c.RequestOverrides.MaxShadowTargets))
	nonnegative("request_overrides.max_listener_targets", int64(c.RequestOverrides.MaxListenerTargets))
	for name, a := range c.Accounts {
		nonnegative("account "+name+" rpm", int64(a.RPM))
		nonnegative("account "+name+" tpm", int64(a.TPM))
	}
	for name, t := range c.Targets {
		nonnegative("target "+name+" max_inflight", int64(t.MaxInflight))
		if t.Pricing.CostIn < 0 || t.Pricing.CostOut < 0 || math.IsNaN(t.Pricing.CostIn) || math.IsNaN(t.Pricing.CostOut) || math.IsInf(t.Pricing.CostIn, 0) || math.IsInf(t.Pricing.CostOut, 0) {
			problems = append(problems, "target "+name+" pricing must be finite and non-negative")
		}
	}
	for name, m := range c.Models {
		nonnegative("model "+name+" context_window", int64(m.ContextWindow))
		nonnegative("model "+name+" max_output_tokens", int64(m.MaxOutputTokens))
		if m.LatencyMS < 0 {
			problems = append(problems, "model "+name+" cost/latency must be non-negative")
		}
	}
	for name, r := range c.Routes {
		nonnegative("route "+name+" parallelism", int64(r.Parallelism))
		nonnegative("route "+name+" judge.timeout_ms", int64(r.Judge.TimeoutMS))
		// 旧路由级归一化已被 two_stage_v1 routing_profiles 取代，任何路由类型都不再接受。
		if r.ScoreNormalization != nil {
			problems = append(problems, "route "+name+" score_normalization is replaced by routing_profiles cost/latency scales; no legacy scoring path remains")
		}
		if r.Type != "" && r.Kind != "" && normalizeRouteKind(r.Type) != normalizeRouteKind(r.Kind) {
			problems = append(problems, "route "+name+" kind and type conflict")
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

// encoding/json matches struct fields case-insensitively. Configuration uses
// exact JSON names; maps (target IDs, header names, extra_body) remain case-sensitive data.
func checkExactSchema(value any, t reflect.Type, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if value == nil {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		fields := map[string]reflect.Type{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			fields[name] = f.Type
		}
		names := make([]string, 0, len(object))
		for name := range object {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			ft, ok := fields[name]
			if !ok {
				return fmt.Errorf("unknown field %s.%s (JSON field names are exact)", path, name)
			}
			if err := checkExactSchema(object[name], ft, path+"."+name); err != nil {
				return err
			}
		}
	case reflect.Map:
		if object, ok := value.(map[string]any); ok {
			for name, v := range object {
				if err := checkExactSchema(v, t.Elem(), path+"."+name); err != nil {
					return err
				}
			}
		}
	case reflect.Slice, reflect.Array:
		if array, ok := value.([]any); ok {
			for i, v := range array {
				if err := checkExactSchema(v, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
