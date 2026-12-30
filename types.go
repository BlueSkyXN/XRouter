package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

type Config struct {
	Console          ConsoleConfig                  `json:"console"`
	Journal          JournalConfig                  `json:"journal"`
	SchemaVersion    string                         `json:"schema_version"`
	Mode             string                         `json:"mode"`
	Managed          ManagedConfig                  `json:"managed"`
	Services         map[string]ServiceSpec         `json:"services"`
	Server           ServerConfig                   `json:"server"`
	Admin            AdminConfig                    `json:"admin"`
	Auth             AuthConfig                     `json:"auth"`
	RequestOverrides RequestOverrideConfig          `json:"request_overrides"`
	Routing          RoutingConfig                  `json:"routing"`
	PrefixCache      PrefixCacheConfig              `json:"prefix_cache"`
	Providers        map[string]ProviderSpec        `json:"providers"`
	Accounts         map[string]UpstreamAccountSpec `json:"accounts"`
	Models           map[string]ModelSpec           `json:"models"`
	Targets          map[string]TargetSpec          `json:"targets"`
	Pools            map[string]PoolSpec            `json:"pools"`
	Routes           map[string]RouteConfig         `json:"routes"`
	RoutingProfiles  map[string]RoutingProfile      `json:"routing_profiles,omitempty"`
	Runtime          RuntimeCatalog                 `json:"-"`
	secretValues     map[string]string
}

// AdminConfig controls the Admin API listener and credentials.
type AdminConfig struct {
	PlatformKeysEnv     string `json:"platform_keys_env"`
	Enabled             bool   `json:"enabled"`
	Listen              string `json:"listen"`
	APIKeysEnv          string `json:"api_keys_env"`
	MaxRequestBodyBytes int64  `json:"max_request_body_bytes"`
}

type ServerConfig struct {
	SecretKeyEnv         string `json:"secret_key_env"`
	Listen               string `json:"listen"`
	RequestTimeoutMS     int    `json:"request_timeout_ms"`
	ReadHeaderTimeoutMS  int    `json:"read_header_timeout_ms"`
	MaxRequestBodyBytes  int64  `json:"max_request_body_bytes"`
	MaxUpstreamBodyBytes int64  `json:"max_upstream_body_bytes"`
	Debug                bool   `json:"debug"`
	StateDir             string `json:"state_dir"` // Phase 3: Core-managed Revision Mode 的存储目录
}

type AuthConfig struct {
	APIKeysEnv string   `json:"api_keys_env"`
	APIKeys    []string `json:"api_keys"`
}

type RequestOverrideConfig struct {
	Enabled                  bool `json:"enabled"`
	AllowProviderKeyOverride bool `json:"allow_provider_key_override"`
	MaxRoutingTargets        int  `json:"max_routing_targets"`
	MaxShadowTargets         int  `json:"max_shadow_targets"`
	MaxListenerTargets       int  `json:"max_listener_targets"`
}

// ProviderSpec 定义厂商/协议族和 Adapter 能力（不含凭据）
type ProviderSpec struct {
	Kind       string   `json:"kind"`        // openai, openrouter, anthropic, gemini
	Adapter    string   `json:"adapter"`     // openai_http_v1, openai_compatible_http_v1
	Protocols  []string `json:"protocols"`   // chat, responses
	ErrorClass string   `json:"error_class"` // 默认错误分类
}

// CredentialRef 定义凭据引用（三选一）
type CredentialRef struct {
	Secret string `json:"secret,omitempty"`
	Env    string `json:"env"`   // 环境变量名
	Value  string `json:"value"` // 内联值（敏感，生产禁用）
	File   string `json:"file"`  // 文件路径
}

// UpstreamAccountSpec 定义具体账号、Endpoint、凭据、容量
type UpstreamAccountSpec struct {
	Provider      string            `json:"provider"` // 引用 ProviderSpec ID
	BaseURL       string            `json:"base_url"`
	Credential    CredentialRef     `json:"credential_ref"`
	Headers       map[string]string `json:"headers"`
	Priority      int               `json:"priority"`       // 越高越优先
	Weight        int               `json:"weight"`         // 同优先级内的权重
	MaxInflight   int               `json:"max_inflight"`   // 并发上限
	RPM           int               `json:"rpm"`            // 每分钟请求数上限
	TPM           int               `json:"tpm"`            // 每分钟 token 数上限
	Enabled       *bool             `json:"enabled"`        // nil 视为 true
	FailureDomain string            `json:"failure_domain"` // provider/account/region/endpoint
}

// ModelCapabilitySpec 定义模型能力（保留 CapabilityConfig 字段名兼容）
type ModelCapabilitySpec struct {
	JSONSchema *bool `json:"json_schema,omitempty"`
	Chat       bool  `json:"chat"`
	Responses  bool  `json:"responses"`
	Tools      bool  `json:"tools"`
	Vision     bool  `json:"vision"`
	JSON       bool  `json:"json"`
	Reasoning  bool  `json:"reasoning"`
}

// ModelSpec 定义逻辑模型能力和质量画像（与账号无关）
type ModelSpec struct {
	DeploymentPool    string              `json:"deployment_pool,omitempty"`
	QualitySamples    int64               `json:"quality_samples,omitempty"`
	Family            string              `json:"family"`
	ContextWindow     int                 `json:"context_window"`
	MaxOutputTokens   int                 `json:"max_output_tokens"`
	Capabilities      ModelCapabilitySpec `json:"capabilities"`
	Quality           float64             `json:"quality"`     // 0.0-1.0
	Reliability       float64             `json:"reliability"` // 0.0-1.0
	LatencyMS         float64             `json:"latency_ms"`
	CacheSupportScore float64             `json:"cache_support_score"` // 0.0-1.0
	UncertaintyPrior  float64             `json:"uncertainty_prior"`   // 0.0-1.0
	QualityPriors     map[string]float64  `json:"quality_priors"`      // task-specific
}

// PricingSpec 定义定价
type PricingSpec struct {
	Known      *bool   `json:"known,omitempty"`
	UnitTokens int     `json:"unit_tokens,omitempty"`
	CostIn     float64 `json:"cost_in"`  // 每 1K input tokens
	CostOut    float64 `json:"cost_out"` // 每 1K output tokens
	Currency   string  `json:"currency"` // USD
}

// CapabilityOverrides provides field-level capability overlay.
// nil = inherit from Model; explicit true/false = override.
type CapabilityOverrides struct {
	JSONSchema *bool `json:"json_schema,omitempty"`
	Chat       *bool `json:"chat,omitempty"`
	Responses  *bool `json:"responses,omitempty"`
	Tools      *bool `json:"tools,omitempty"`
	Vision     *bool `json:"vision,omitempty"`
	JSON       *bool `json:"json,omitempty"`
	Reasoning  *bool `json:"reasoning,omitempty"`
}

// TargetSpec 定义 Model 在 Account 上的可执行绑定
type TargetSpec struct {
	Model               string               `json:"model"`          // 引用 ModelSpec ID
	Account             string               `json:"account"`        // 引用 UpstreamAccountSpec ID
	UpstreamModel       string               `json:"upstream_model"` // 上游实际模型名
	Protocol            string               `json:"protocol"`       // chat, responses
	Pricing             PricingSpec          `json:"pricing"`
	CapabilityOverrides *CapabilityOverrides `json:"capability_overrides"` // 字段级覆盖 Model 能力
	Tags                []string             `json:"tags"`
	ExtraBody           map[string]any       `json:"extra_body"`
	MaxInflight         int                  `json:"max_inflight"`   // Target 级并发覆盖
	FailureDomain       string               `json:"failure_domain"` // Target 级故障域覆盖
}

// PoolSpec 定义 Model Pool 或 Deployment Pool
type PoolSpec struct {
	Kind          string   `json:"kind"`           // model_pool, target_pool
	Models        []string `json:"models"`         // model_pool 成员
	Targets       []string `json:"targets"`        // target_pool 成员
	FallbackOrder []string `json:"fallback_order"` // 故障转移顺序
}

// ResolvedEndpoint 是编译后的账号视图（供 provider.go 消费）
type ResolvedEndpoint struct {
	ProviderID    string            `json:"provider_id"`
	AccountID     string            `json:"account_id"`
	BaseURL       string            `json:"base_url"`
	APIKey        string            `json:"api_key"`     // 从 CredentialRef 解析
	APIKeyEnv     string            `json:"api_key_env"` // 从 CredentialRef 解析
	Headers       map[string]string `json:"headers"`
	Supports      []string          `json:"supports"` // 从 ProviderSpec.Protocols
	Priority      int               `json:"priority"`
	Weight        int               `json:"weight"`
	MaxInflight   int               `json:"max_inflight"`
	FailureDomain string            `json:"failure_domain"`
}

// ResolvedTarget 是编译后的目标视图（供 auto.go/prefix_cache.go/router.go 消费）
// 字段来源注释：
// - Name, Provider, Model, AccountID, ModelID, Protocol: from TargetSpec + AccountSpec
// - Quality, Reliability, LatencyMS, CacheSupportScore: from ModelSpec (with defaults)
// - CostIn, CostOut: from TargetSpec.Pricing
// - Capabilities: from ModelSpec.Capabilities ⊕ TargetSpec.CapabilityOverrides
// - Tags, ExtraBody: from TargetSpec
type ResolvedTarget struct {
	JSONSchema        bool             `json:"json_schema"`
	FailureDomain     string           `json:"failure_domain"`
	Pricing           PricingSpec      `json:"pricing"`
	Name              string           `json:"name"`
	Provider          string           `json:"provider"` // provider ID（不是 account ID）
	Model             string           `json:"model"`    // upstream_model（为空则回落 model_id）
	AccountID         string           `json:"account_id"`
	ModelID           string           `json:"model_id"`
	Protocol          string           `json:"protocol"`
	Quality           float64          `json:"quality"`
	CostIn            float64          `json:"cost_in"`
	CostOut           float64          `json:"cost_out"`
	LatencyMS         float64          `json:"latency_ms"`
	ContextWindow     int              `json:"context_window"`
	MaxOutputTokens   int              `json:"max_output_tokens"`
	Reliability       float64          `json:"reliability"`
	CacheSupportScore float64          `json:"cache_support_score"`
	Capabilities      CapabilityConfig `json:"capabilities"` // 保留旧类型，字段等价
	Tags              []string         `json:"tags"`
	ExtraBody         map[string]any   `json:"extra_body"`
}

// RuntimeCatalog 是加载期预编译的不可变索引
type RuntimeCatalog struct {
	Routing    *CompiledRouting
	Endpoints  map[string]ResolvedEndpoint // key = account ID
	Targets    map[string]ResolvedTarget   // key = target ID（与旧 s.cfg.Targets 同键）
	ByProvider map[string][]string         // provider ID → account IDs，按 priority 降序
}

// CapabilityConfig 保留供 ResolvedTarget 使用
type CapabilityConfig struct {
	Chat      bool `json:"chat"`
	Responses bool `json:"responses"`
	Tools     bool `json:"tools"`
	Vision    bool `json:"vision"`
	JSON      bool `json:"json"`
	Reasoning bool `json:"reasoning"`
}

type RouteConfig struct {
	Algorithm              string                    `json:"algorithm,omitempty"`
	Profile                string                    `json:"profile,omitempty"`
	ModelPool              string                    `json:"model_pool,omitempty"`
	Type                   string                    `json:"type"`
	Kind                   string                    `json:"kind"`
	MatchPrefixes          []string                  `json:"match_prefixes"`
	Target                 string                    `json:"target"`
	Candidates             []string                  `json:"candidates"`
	Fallbacks              []string                  `json:"fallbacks"`
	Objective              string                    `json:"objective"`
	StickyTTLSeconds       int                       `json:"sticky_ttl_seconds"`
	MultiModel             string                    `json:"multi_model"`
	Quorum                 int                       `json:"quorum,omitempty"`             // 并行合成/Best-of-N 的最少成功参考数；0=全部必需
	MaxSubtasks            int                       `json:"max_subtasks,omitempty"`       // map-reduce 拆分上界；缺省 4
	SampleMin              int                       `json:"sample_min,omitempty"`         // best_of_n_v2 首批样本；缺省 3
	SampleMax              int                       `json:"sample_max,omitempty"`         // best_of_n_v2 总样本上界；缺省 5
	HedgeThresholdMS       int                       `json:"hedge_threshold_ms,omitempty"` // hedged_race_v1 启动备用的时延阈值
	MoARoute               string                    `json:"moa_route"`
	MoAComplexityThreshold float64                   `json:"moa_complexity_threshold"`
	MoAMarginThreshold     *float64                  `json:"moa_margin_threshold,omitempty"` // nil=不启用分差条件；显式 0 恒满足
	References             []string                  `json:"references"`
	Aggregator             string                    `json:"aggregator"`
	Parallelism            int                       `json:"parallelism"`
	AllowPartial           bool                      `json:"allow_partial"`
	Flow                   string                    `json:"flow"`
	Stages                 []MoVStage                `json:"stages"`
	ReferencePrompt        string                    `json:"reference_prompt"`
	SynthesisPrompt        string                    `json:"synthesis_prompt"`
	ShadowTargets          []string                  `json:"shadow_targets"`
	SerialListeners        []ListenerConfig          `json:"serial_listeners"`
	Weights                SmartWeights              `json:"weights"`
	ScoreNormalization     *ScoreNormalizationConfig `json:"score_normalization,omitempty"`
	KeywordRules           []KeywordRule             `json:"keyword_rules"`
	PrefixCache            PrefixCacheRouteConfig    `json:"prefix_cache"`
	Judge                  JudgeConfig               `json:"judge"`
	Race                   RaceConfig                `json:"race"`
}

type RoutingConfig struct {
	UnknownModelPolicy string `json:"unknown_model_policy"` // reject | passthrough_openai | passthrough_openrouter
	DefaultRoute       string `json:"default_route"`
}

type SmartWeights struct {
	Quality     float64 `json:"quality"`
	Cost        float64 `json:"cost"`
	Latency     float64 `json:"latency"`
	Reliability float64 `json:"reliability"`
	Capability  float64 `json:"capability"`
	Cache       float64 `json:"cache"`
	Sticky      float64 `json:"sticky"`
	Judge       float64 `json:"judge"`
}

// nil 保留 v3；固定尺度使用现有价率单位和毫秒，不表示本次请求费用。
type ScoreNormalizationConfig struct {
	Version        string  `json:"version"`
	CostScale      float64 `json:"cost_scale,omitempty"`
	LatencyScaleMS float64 `json:"latency_scale_ms,omitempty"`
}

type KeywordRule struct {
	Name    string   `json:"name"`
	Any     []string `json:"any"`
	All     []string `json:"all"`
	Targets []string `json:"targets"`
	Tags    []string `json:"tags"`
	Boost   float64  `json:"boost"`
	Penalty float64  `json:"penalty"`
	Require bool     `json:"require"`
}

type PrefixCacheConfig struct {
	Enabled            bool   `json:"enabled"`
	MaxEntries         int    `json:"max_entries"`
	TTLSeconds         int    `json:"ttl_seconds"`
	PrefixChars        int    `json:"prefix_chars"`
	MinPrefixChars     int    `json:"min_prefix_chars"`
	HashSalt           string `json:"hash_salt"`
	RecencyHalfLifeSec int    `json:"recency_half_life_seconds"`
	UpdateFromUsage    *bool  `json:"update_from_usage"`
}

type PrefixCacheRouteConfig struct {
	Enabled        *bool   `json:"enabled"`
	Weight         float64 `json:"weight"`
	PrefixChars    int     `json:"prefix_chars"`
	MinPrefixChars int     `json:"min_prefix_chars"`
}

type JudgeConfig struct {
	Enabled    bool     `json:"enabled"`
	Target     string   `json:"target"`
	Candidates []string `json:"candidates"`
	TimeoutMS  int      `json:"timeout_ms"`
	Weight     float64  `json:"weight"`
	Prompt     string   `json:"prompt"`

	// 条件化触发（two_stage_v1）：top1/top2 分差 ≤ margin_threshold 且
	// complexity ≥ complexity_threshold 才发起探测；缺省阈值 0.02 / 0.62，
	// 显式 0 表示该条件恒满足。
	MarginThreshold     *float64 `json:"margin_threshold,omitempty"`
	ComplexityThreshold *float64 `json:"complexity_threshold,omitempty"`
}

type MoVStage struct {
	Name    string   `json:"name"`
	Role    string   `json:"role"`
	Targets []string `json:"targets"`
	Prompt  string   `json:"prompt"`
}

type ListenerConfig struct {
	Name            string  `json:"name"`
	Target          string  `json:"target"`
	Mode            string  `json:"mode"`
	Prompt          string  `json:"prompt"`
	IncludeResponse bool    `json:"include_response"`
	TimeoutMS       int     `json:"timeout_ms"`
	SampleRate      float64 `json:"sample_rate"`
}

// RaceConfig controls MoV flows that issue multiple equivalent or near-equivalent
// attempts and choose a winner. It is intentionally transport-agnostic: the
// scorer reads generic OpenAI-style usage fields when present and falls back to
// visible-output length when reasoning-token telemetry is unavailable.
type RaceConfig struct {
	Selection         string   `json:"selection"` // max_output | usage_total | boundary_aware | fastest_acceptable
	Replicas          int      `json:"replicas"`
	Targets           []string `json:"targets"`
	Efforts           []string `json:"efforts"`
	BoundaryStart     int      `json:"boundary_start"`
	BoundaryStep      int      `json:"boundary_step"`
	BoundaryTolerance int      `json:"boundary_tolerance"`
	BoundaryPenalty   float64  `json:"boundary_penalty"`
	IncompletePenalty float64  `json:"incomplete_penalty"`
	MinVisibleTokens  int      `json:"min_visible_tokens"`
	VisibleWeight     float64  `json:"visible_weight"`
	OutputWeight      float64  `json:"output_weight"`
	ReasoningWeight   float64  `json:"reasoning_weight"`
	LatencyWeight     float64  `json:"latency_weight"`
	IncludeDebug      bool     `json:"include_debug"`
}

type XRouterControls struct {
	Namespace             string            `json:"-"`
	Route                 string            `json:"route"`
	Mode                  string            `json:"mode"`
	Target                string            `json:"target"`
	Targets               []string          `json:"targets"`
	Candidates            []string          `json:"candidates"`
	References            []string          `json:"references"`
	Aggregator            string            `json:"aggregator"`
	Objective             string            `json:"objective"`
	MultiModel            string            `json:"multi_model"`
	SessionID             string            `json:"session_id"`
	DryRun                bool              `json:"dry_run"`
	Preview               bool              `json:"-"` // 仅 Admin preview 入口在服务端设置；不从客户端输入解析
	Explain               bool              `json:"explain"`
	CachePrefixHint       string            `json:"cache_prefix_hint"`
	DisablePrefixCache    bool              `json:"disable_prefix_cache"`
	JudgeEnabled          *bool             `json:"judge_enabled"`
	ShadowTargets         []string          `json:"shadow_targets"`
	ListenerTargets       []string          `json:"listener_targets"`
	IncludeListenerOutput bool              `json:"include_listener_output"`
	DisableListeners      bool              `json:"disable_listeners"`
	DisableShadow         bool              `json:"disable_shadow"`
	ProviderAPIKeys       map[string]string `json:"provider_api_keys"`
}

type APIKind string

const (
	APIChat      APIKind = "chat"
	APIResponses APIKind = "responses"
)

type UpstreamResult struct {
	attemptID         string        // 租约 ID，仅用于关联后台评价。
	observer          *actorExcerpt // 仅显式双路径请求短暂持有，禁止写入事件或调用日志。
	streamError       bool
	judgeDegradation  string // 仅转交本次裁决的固定原因码，不从上游或用户内容回读。
	TargetName        string
	Target            ResolvedTarget
	Status            int
	ResponseStatus    string // 已观测的原生 Responses 终态；空值不代表成功
	Headers           map[string]string
	Body              []byte
	Duration          time.Duration
	TTFT              time.Duration // 流式首条协议内容事件的耗时；非流式为 0 表示无样本
	Wrote             bool
	Err               error
	UpstreamAttempted bool // 本地校验/准入/容量拒绝为 false
	ResponsesShim     bool // 实际以受限 Chat shim 完成；仅 Responses 请求且成功后由外层包装一次
}

type RouteDecision struct {
	Smart       *TwoStageResult
	PublicModel string
	RouteName   string
	Route       RouteConfig
	TargetNames []string
	IsVirtual   bool
	Controls    XRouterControls
	Complexity  float64
	RequestID   string // Phase 2: 请求级关联 ID
}

type ResponseError struct {
	Error ErrorBody `json:"error"`
}

type ErrorBody struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}

func (c *Config) applyDefaults() {
	if c.SchemaVersion == "" {
		c.SchemaVersion = "xrouter/v1"
	}
	if c.Mode == "" {
		c.Mode = "standalone"
	}
	if c.Server.SecretKeyEnv == "" {
		c.Server.SecretKeyEnv = "XROUTER_SECRET_MASTER_KEY"
	}
	if c.Server.Listen == "" {
		c.Server.Listen = ":8080"
	}
	if c.Server.RequestTimeoutMS <= 0 {
		c.Server.RequestTimeoutMS = 120000
	}
	if c.Server.ReadHeaderTimeoutMS <= 0 {
		c.Server.ReadHeaderTimeoutMS = 10000
	}
	if c.Server.MaxRequestBodyBytes <= 0 {
		c.Server.MaxRequestBodyBytes = 32 << 20
	}
	if c.Server.MaxUpstreamBodyBytes <= 0 {
		c.Server.MaxUpstreamBodyBytes = 64 << 20
	}
	if c.RequestOverrides.MaxRoutingTargets <= 0 {
		c.RequestOverrides.MaxRoutingTargets = 32
	}
	if c.RequestOverrides.MaxShadowTargets <= 0 {
		c.RequestOverrides.MaxShadowTargets = 4
	}
	if c.RequestOverrides.MaxListenerTargets <= 0 {
		c.RequestOverrides.MaxListenerTargets = 4
	}
	if c.Routing.UnknownModelPolicy == "" {
		c.Routing.UnknownModelPolicy = "reject"
	}
	if c.PrefixCache.MaxEntries <= 0 {
		c.PrefixCache.MaxEntries = 4096
	}
	if c.PrefixCache.TTLSeconds <= 0 {
		c.PrefixCache.TTLSeconds = 86400
	}
	if c.PrefixCache.PrefixChars <= 0 {
		c.PrefixCache.PrefixChars = 4096
	}
	if c.PrefixCache.MinPrefixChars <= 0 {
		c.PrefixCache.MinPrefixChars = 128
	}
	if c.PrefixCache.RecencyHalfLifeSec <= 0 {
		c.PrefixCache.RecencyHalfLifeSec = 1800
	}
	if c.PrefixCache.UpdateFromUsage == nil {
		enabled := true
		c.PrefixCache.UpdateFromUsage = &enabled
	}
	if c.Providers == nil {
		c.Providers = map[string]ProviderSpec{}
	}
	if c.Accounts == nil {
		c.Accounts = map[string]UpstreamAccountSpec{}
	}
	if c.Models == nil {
		c.Models = map[string]ModelSpec{}
	}
	if c.Targets == nil {
		c.Targets = map[string]TargetSpec{}
	}
	if c.Pools == nil {
		c.Pools = map[string]PoolSpec{}
	}
	if c.Routes == nil {
		c.Routes = map[string]RouteConfig{}
	}
	for k, r := range c.Routes {
		r.Type = normalizeRouteKind(firstNonEmpty(r.Kind, r.Type))
		r.Kind = r.Type
		if r.Type == "auto" && r.Algorithm == "" {
			r.Algorithm = twoStageVersion
		}
		if r.Flow == "" && r.Type == "moa" {
			r.Flow = "parallel_synthesize_v1"
		}
		if r.Objective == "" {
			r.Objective = "balanced"
		}
		if r.StickyTTLSeconds <= 0 {
			r.StickyTTLSeconds = 300
		}
		r.MultiModel = strings.ToLower(strings.TrimSpace(r.MultiModel))
		if r.MultiModel == "" {
			if r.Type == "moa" || r.Type == "mov" {
				r.MultiModel = "always"
			} else {
				r.MultiModel = "never"
			}
		}
		if r.MoAComplexityThreshold <= 0 {
			r.MoAComplexityThreshold = 0.62
		}
		if r.Parallelism < 0 {
			r.Parallelism = 0
		}
		if r.ReferencePrompt == "" {
			r.ReferencePrompt = "Give an independent concise answer."
		}
		if r.SynthesisPrompt == "" {
			r.SynthesisPrompt = "Synthesize the reference outputs into one final answer."
		}
		configuredJudgeWeight := r.Judge.Weight
		if r.Type == "auto" && r.Profile != "" {
			// 命名 Profile 提供完整权重；不物化预设权重，避免和 Profile 语义冲突。
			// 显式 weights 与 profile 并存在校验中拒绝。
			if configuredJudgeWeight <= 0 {
				r.Judge.Weight = 0.02
			}
		} else {
			r.Weights = defaultSmartWeights(r.Objective, r.Weights)
		}
		if r.ScoreNormalization != nil && r.ScoreNormalization.Version == "" {
			r.ScoreNormalization.Version = "candidate_max_v3"
		}
		if r.PrefixCache.Weight <= 0 {
			r.PrefixCache.Weight = 0.18
		}
		if r.Judge.TimeoutMS <= 0 {
			r.Judge.TimeoutMS = 1200
		}
		if r.Profile == "" || r.Type != "auto" {
			if configuredJudgeWeight > 0 {
				r.Weights.Judge = configuredJudgeWeight
			} else {
				r.Judge.Weight = r.Weights.Judge
			}
		}
		r.Race = defaultRaceConfig(r.Race)
		for i := range r.SerialListeners {
			l := &r.SerialListeners[i]
			l.Mode = strings.ToLower(strings.TrimSpace(l.Mode))
			if l.Mode == "" {
				l.Mode = "serial"
			}
			if l.TimeoutMS <= 0 {
				l.TimeoutMS = 15000
			}
			if l.SampleRate <= 0 {
				l.SampleRate = 1
			}
			if l.Prompt == "" {
				l.Prompt = defaultListenerPrompt()
			}
		}
		c.Routes[k] = r
	}
	// Target 默认值已迁入 Resolve() 方法（从 ModelSpec 读取）
}

func effectiveParallelism(configured, workItems int) int {
	if workItems <= 0 {
		return 1
	}
	if configured <= 0 || configured > workItems {
		return workItems
	}
	return configured
}

func defaultRaceConfig(r RaceConfig) RaceConfig {
	r.Selection = normalizeRaceSelection(r.Selection)
	if r.Replicas <= 0 {
		r.Replicas = 2
	}
	if r.BoundaryStart <= 0 {
		r.BoundaryStart = 516
	}
	if r.BoundaryStep <= 0 {
		r.BoundaryStep = 518
	}
	if r.BoundaryTolerance < 0 {
		r.BoundaryTolerance = 0
	}
	if r.BoundaryPenalty <= 0 {
		r.BoundaryPenalty = 2500
	}
	if r.IncompletePenalty <= 0 {
		r.IncompletePenalty = 5000
	}
	if r.VisibleWeight <= 0 {
		r.VisibleWeight = 1.0
	}
	if r.OutputWeight < 0 {
		r.OutputWeight = 0
	}
	if r.OutputWeight == 0 {
		r.OutputWeight = 0.2
	}
	if r.ReasoningWeight < 0 {
		r.ReasoningWeight = 0
	}
	if r.LatencyWeight < 0 {
		r.LatencyWeight = 0
	}
	return r
}

func normalizeRaceSelection(selection string) string {
	return strings.ToLower(strings.TrimSpace(strings.ReplaceAll(selection, "-", "_")))
}

func normalizeRouteKind(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "_")
	switch s {
	case "", "direct", "direct_alias", "alias":
		return "direct"
	case "auto", "smart", "smart_router":
		return "auto"
	case "moa":
		return "moa"
	case "mov", "multi", "multi_model":
		return "mov"
	case "pass_through", "passthrough":
		return "passthrough"
	default:
		return s
	}
}

func defaultSmartWeights(objective string, w SmartWeights) SmartWeights {
	if w.Quality+w.Cost+w.Latency+w.Reliability+w.Capability+w.Cache+w.Sticky+w.Judge > 0 {
		return w
	}
	switch strings.ToLower(strings.TrimSpace(objective)) {
	case "quality":
		return SmartWeights{Quality: 0.48, Cost: 0.06, Latency: 0.06, Reliability: 0.18, Capability: 0.12, Cache: 0.04, Sticky: 0.02, Judge: 0.04}
	case "cost":
		return SmartWeights{Quality: 0.16, Cost: 0.42, Latency: 0.12, Reliability: 0.12, Capability: 0.08, Cache: 0.06, Sticky: 0.02, Judge: 0.02}
	case "latency":
		return SmartWeights{Quality: 0.18, Cost: 0.10, Latency: 0.40, Reliability: 0.14, Capability: 0.08, Cache: 0.06, Sticky: 0.02, Judge: 0.02}
	default:
		return SmartWeights{Quality: 0.30, Cost: 0.18, Latency: 0.14, Reliability: 0.16, Capability: 0.10, Cache: 0.08, Sticky: 0.02, Judge: 0.02}
	}
}

func cloneJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	b, _ := json.Marshal(in)
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	_ = dec.Decode(&out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func cloneTopLevelJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func compactJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// Resolve 把六层 spec 编译为扁平运行时视图
func (c Config) Resolve() RuntimeCatalog {
	catalog := RuntimeCatalog{
		Endpoints:  make(map[string]ResolvedEndpoint),
		Targets:    make(map[string]ResolvedTarget),
		ByProvider: make(map[string][]string),
	}

	// 1. 解析 Endpoints (only enabled accounts)
	for accountID, account := range c.Accounts {
		if account.Enabled != nil && !*account.Enabled {
			continue
		}
		provider, ok := c.Providers[account.Provider]
		if !ok {
			continue // 引用缺失，跳过（严格性交给 Validate）
		}

		endpoint := ResolvedEndpoint{
			ProviderID:    account.Provider,
			AccountID:     accountID,
			BaseURL:       account.BaseURL,
			Headers:       account.Headers,
			Supports:      provider.Protocols,
			Priority:      account.Priority,
			Weight:        account.Weight,
			MaxInflight:   account.MaxInflight,
			FailureDomain: account.FailureDomain,
		}

		// 解析凭据
		if account.Credential.Env != "" {
			endpoint.APIKeyEnv = account.Credential.Env
			endpoint.APIKey = os.Getenv(account.Credential.Env)
		} else if account.Credential.Value != "" {
			endpoint.APIKey = account.Credential.Value
		} else if account.Credential.Secret != "" {
			endpoint.APIKey = c.secretValues[account.Credential.Secret]
		}

		catalog.Endpoints[accountID] = endpoint
		catalog.ByProvider[account.Provider] = append(catalog.ByProvider[account.Provider], accountID)
	}

	// 2. 按 priority 降序排序 ByProvider
	for providerID := range catalog.ByProvider {
		accounts := catalog.ByProvider[providerID]
		sort.Slice(accounts, func(i, j int) bool {
			ei := catalog.Endpoints[accounts[i]]
			ej := catalog.Endpoints[accounts[j]]
			if ei.Priority != ej.Priority {
				return ei.Priority > ej.Priority
			}
			if ei.Weight != ej.Weight {
				return ei.Weight > ej.Weight
			}
			return accounts[i] < accounts[j]
		})
	}

	// 3. 解析 Targets (skip targets whose account is disabled)
	for targetID, target := range c.Targets {
		model, ok := c.Models[target.Model]
		if !ok {
			continue
		}
		account, ok := c.Accounts[target.Account]
		if !ok || (account.Enabled != nil && !*account.Enabled) {
			continue
		}

		quality := model.Quality
		if quality == 0 {
			quality = 0.5
		}
		reliability := model.Reliability
		if reliability == 0 {
			reliability = 0.95
		}
		latencyMS := model.LatencyMS
		if latencyMS == 0 {
			latencyMS = 1500
		}
		cacheSupportScore := model.CacheSupportScore
		if cacheSupportScore == 0 {
			cacheSupportScore = 0.5
		}

		// nil = inherit from Model; explicit true/false = override.
		caps := CapabilityConfig{
			Chat:      model.Capabilities.Chat,
			Responses: model.Capabilities.Responses,
			Tools:     model.Capabilities.Tools,
			Vision:    model.Capabilities.Vision,
			JSON:      model.Capabilities.JSON,
			Reasoning: model.Capabilities.Reasoning,
		}
		if ov := target.CapabilityOverrides; ov != nil {
			if ov.Chat != nil {
				caps.Chat = *ov.Chat
			}
			if ov.Responses != nil {
				caps.Responses = *ov.Responses
			}
			if ov.Tools != nil {
				caps.Tools = *ov.Tools
			}
			if ov.Vision != nil {
				caps.Vision = *ov.Vision
			}
			if ov.JSON != nil {
				caps.JSON = *ov.JSON
			}
			if ov.Reasoning != nil {
				caps.Reasoning = *ov.Reasoning
			}
		}

		// upstream_model 为空则回落 model_id
		upstreamModel := target.UpstreamModel
		if upstreamModel == "" {
			upstreamModel = target.Model
		}

		resolved := ResolvedTarget{
			JSONSchema:        boolPtrValue(model.Capabilities.JSONSchema, false),
			FailureDomain:     firstNonEmpty(target.FailureDomain, account.FailureDomain, "account:"+target.Account),
			Pricing:           target.Pricing,
			Name:              targetID,
			Provider:          account.Provider,
			Model:             upstreamModel,
			AccountID:         target.Account,
			ModelID:           target.Model,
			Protocol:          target.Protocol,
			Quality:           quality,
			CostIn:            target.Pricing.CostIn,
			CostOut:           target.Pricing.CostOut,
			LatencyMS:         latencyMS,
			ContextWindow:     model.ContextWindow,
			MaxOutputTokens:   model.MaxOutputTokens,
			Reliability:       reliability,
			CacheSupportScore: cacheSupportScore,
			Capabilities:      caps,
			Tags:              target.Tags,
			ExtraBody:         target.ExtraBody,
		}
		if target.CapabilityOverrides != nil && target.CapabilityOverrides.JSONSchema != nil {
			resolved.JSONSchema = *target.CapabilityOverrides.JSONSchema
		}

		catalog.Targets[targetID] = resolved
	}

	catalog.Routing = compileRouting(c, catalog)
	return catalog
}
