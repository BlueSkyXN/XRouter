# Configuration

The canonical runnable configuration is:

```text
config.example.json
```

Use this file as the deployment baseline, then create an environment-specific copy such as `config.local.json`.

## Top-level shape

External JSON must declare `schema_version: "xrouter/v1"`; unversioned inputs are rejected.
This schema boundary does not imply that the complete new routing algorithm has landed.
See [implementation status](IMPLEMENTATION_STATUS.md).

```json
{
  "schema_version": "xrouter/v1",
  "mode": "standalone",
  "managed": {},
  "services": {},
  "console": {},
  "journal": {},
  "server": {},
  "admin": {},
  "auth": {},
  "request_overrides": {},
  "routing": {},
  "prefix_cache": {},
  "providers": {},
  "accounts": {},
  "models": {},
  "targets": {},
  "pools": {},
  "routes": {}
}
```

XRouter v1 uses a six-layer resource model:

```text
Provider        厂商/协议族 + Adapter 能力（不含凭据）
UpstreamAccount 具体账号 + BaseURL + CredentialRef + Priority + Capacity
Model           逻辑能力与质量画像（与账号无关）
Target          Model 在 Account 上的可执行绑定
Pool            Model Pool / Deployment Pool
Route           客户端可见 model ID 的策略入口
```

## Server

New Platform fields:

- `mode`: `standalone` (default) or `managed`; not hot-switchable.
- `managed.signing_key_env`: HMAC key environment variable, minimum 32 bytes.
- `admin.platform_keys_env`: separate platform writer identity. Ordinary Admin keys cannot mutate managed configuration, credentials or journal acknowledgements.
- `server.secret_key_env`: defaults to `XROUTER_SECRET_MASTER_KEY`; base64-encoded 32-byte AES-GCM key.
- `credential_ref.secret`: immutable SecretStore reference; mutually exclusive with other credential sources. File credentials remain unsupported.
- `services`: mapping to `{route, targets, max_calls}` with explicit target scope and max_calls in 1..1024.
  Service-bound routes require an implemented contract: `direct_v1` (one fixed target, no fallback/Judge/Flow/side work), `auto_v1` (single-model two_stage_v1 routing with `algorithm: two_stage_v1`, `multi_model: never`, no multi-model activation or side work), or `mov_v2` (one of the accepted v2 flow contracts: `parallel_synthesize_v2`, `map_reduce_specialists_v2`, `parallel_judge_select_v2`, `best_of_n_v2`, `propose_critique_revise_v2`, `serial_chain_relay_v2`, `verify_then_escalate_v2`, `cascade_budget_v2`, plus the `hedged_race_v1` and `judge_after_race_v1` race compositions and `dual_path_tool_acting_v2`). Every role a route can dispatch — primary, candidates, fallbacks, Judge target — must fall inside the service `targets` closure. Legacy v1 flows remain runnable as unbound routes but are not publishable as model services. Unbound legacy routes are not evidence of new algorithm readiness. `/admin/v1/capabilities` exposes the same Core gate used during validation and publication.

  Service definitions carry the versioned per-request budget: `max_calls` (required), `max_parallel`, `max_probe_calls`, `max_background_calls`, `deadline_ms` (0..600000; the deadline starts before admission, so queue waiting consumes it, and expiry maps to 504), `max_intermediate_bytes` (0..1GiB; cumulative response bytes across all attempts of the request, enforced as a hard per-read cap — an upstream response that would push the request over the remaining budget fails the attempt with an intermediate-space error instead of being buffered and returned, while a committed stream is forwarded incrementally and only bounded telemetry is retained), and `max_request_cost_milli` (optional per-request cost cap in price-currency milli-units; when set, dispatch is refused while pricing is unknown or in a mismatched currency, and missing usage keeps the conservative reservation instead of refunding it — settlement recognizes Chat `prompt_tokens/completion_tokens` and Responses `input_tokens/output_tokens` usage). `max_probe_calls` bounds only the `probe` work class — router-Judge style probes; flow critics and race escalations are `enhancement` work bounded by the cumulative `max_calls`, never by the probe cap. A signed request cannot enlarge any of these; the service definition is the ceiling.

  New-generation v2 flow semantics: `parallel_synthesize_v2` requires all references to succeed unless an explicit `quorum` is configured (the reducer receives only successful reference text); `map_reduce_specialists_v2` performs a real structured split (2..`max_subtasks` subtasks, default 4, bound 8; duplicates/empty/over-bound splits fail with zero map dispatch; every map receives a distinct subtask input and the single reducer sees stable ID-ordered outputs); `parallel_judge_select_v2` shows the judge anonymized stable candidate letters and falls back to the configured base ranking on low confidence, noise, or unknown picks (recorded as `judge_degraded:*` metadata); `best_of_n_v2` samples `sample_min` (default 3), appends batches of two up to `sample_max` (default 5, bound 16) until a strict majority of normalized answers exists, otherwise aggregates explicitly; `propose_critique_revise_v2` requires every critic to return structured `issues` (a failed critic fails the flow, it is never "no concerns"); `serial_chain_relay_v2` keeps per-stage accounting with distinct stage IDs (the same target may appear in several stages and is billed per stage); `verify_then_escalate_v2` uses a strict pass/fail/abstain verdict where anything other than `pass` escalates and a crashed verifier never counts as a pass; `cascade_budget_v2` retries each stage fresh (a rejected earlier answer is not injected into the next stage) and fails when no stage produces an acceptable result; `hedged_race_v1` dispatches one primary attempt and starts backups only after `hedge_threshold_ms` when a dispatch slot is available, including when the primary fails early, with the first acceptable response winning; `judge_after_race_v1` lets the judge re-pick among successful race candidates as one enhancement probe and falls back to the race ranking on low confidence; `dual_path_tool_acting_v2` keeps the actor as the only tool owner — observers and shadows run posthoc with `tools` stripped. Non-streaming Race winners carry a three-state `guard` verdict (`pass`/`unknown`/`fail`) in `xrouter.race`; `unknown` (missing usage evidence) never silently passes over a known-good candidate.
- `console`: `{enabled, password_env}`; served on the Admin listener at `/console/`.
- `journal`: `{enabled, max_bytes}`; managed mode always enables it and requires state_dir. Default cap: 64 MiB.

SecretStore resolves references into the immutable request runtime, so an in-flight
call keeps its old credential after publication. A failed credential resolution or
revision write does not replace the active view. Deletion checks every retained
revision, including revisions older than the rollback predecessor. Invalid JSON,
schema or revision-digest mismatches block deletion rather than assuming no references.
Encrypted credential reads are bounded at 64 KiB; invalid IDs, metadata/nonces and
failed AES-GCM authentication are errors, never an empty-key fallback.

Managed inference, Console/Admin and Platform writer identities must have disjoint
actual key values, not merely different environment variable names. Startup and
manifest validation reject intersecting key sets without including key values in errors.

Mode, Console, journal and secret bootstrap settings cannot change during runtime apply.
See [Platform operations](PLATFORM.md) for deployment and API contracts.

```json
"server": {
  "listen": ":8080",
  "request_timeout_ms": 120000,
  "read_header_timeout_ms": 10000,
  "max_request_body_bytes": 33554432,
  "max_upstream_body_bytes": 67108864,
  "debug": false
}
```

| Field | Meaning |
|---|---|
| `listen` | Go `net/http` listen address. |
| `state_dir` | Optional local directory for current/previous runtime revisions. Empty means file-managed startup with no durable apply/rollback history. |
| `request_timeout_ms` | Whole public request deadline, including request-body reading, routing, upstream calls and streaming bodies. Also bounds upstream response-header waiting. An incomplete request-body upload times out with HTTP 408 before admission or upstream work. A client cancellation ends the request earlier. |
| `read_header_timeout_ms` | HTTP server read-header timeout. |
| `max_request_body_bytes` | Maximum JSON request body size for API handlers. |
| `max_upstream_body_bytes` | Maximum non-streaming upstream response body size. Exceeding this fails the attempt instead of buffering unbounded data. |
| `debug` | Enables debug endpoints such as `/debug/prefix-cache`. Keep this `false` for shared deployments unless the endpoint is protected by API keys and intentionally exposed. |

## Admin

```json
"admin": {
  "enabled": false,
  "listen": "127.0.0.1:8081",
  "api_keys_env": "XROUTER_ADMIN_API_KEYS",
  "max_request_body_bytes": 33554432
}
```

The Admin API provides runtime management endpoints (`/admin/v1/*`) for manifest apply, rollback, export, validation, planning, and inventory queries. Admin is **disabled by default** and must use an **independent listener** separate from the public data plane.

| Field | Meaning |
|---|---|
| `enabled` | Whether the admin listener is active. When `false`, no admin server is started. |
| `listen` | Admin listen address. Defaults to `127.0.0.1:8081` when empty. Should be loopback-only unless explicitly exposed. |
| `api_keys_env` | Environment variable name for admin API keys (comma-separated). Admin keys must be separate from data-plane `auth.api_keys_env`. |
| `max_request_body_bytes` | Maximum admin request body size. |

**Important**: When `admin.enabled=true`, admin API keys must be configured. The server fails to start if admin is enabled without keys. Data-plane API keys do not grant admin access; the permission matrix is: anonymous → 401, data key → 403, admin key → authorized.

The admin API is not exposed on the public listener. Accessing `/admin/v1/*` on the public port returns 404.

## Auth

```json
"auth": {
  "api_keys_env": "XROUTER_API_KEYS",
  "api_keys": []
}
```

If no API keys are configured, XRouter accepts unauthenticated requests. This is convenient for local development but unsafe for shared or public deployments because upstream provider credentials may be consumed by anyone who can reach the gateway. When provider credentials are loaded but no XRouter API keys are configured, startup logs a warning. For shared environments, set `XROUTER_API_KEYS` to a comma-separated allowlist.

When API keys are configured, `/v1/chat/completions`, `/v1/responses`, `/v1/models`, enabled debug endpoints such as `/debug/prefix-cache`, and `/metrics` require the same bearer token. `/healthz` remains unauthenticated for liveness checks.

```bash
export XROUTER_API_KEYS=dev-key-1,dev-key-2
```

Requests then use:

```text
Authorization: Bearer dev-key-1
```

## Providers

A provider defines a vendor/protocol family and adapter capability. **Providers do not contain credentials.**

```json
"providers": {
  "openai": {
    "kind": "openai",
    "adapter": "openai_http_v1",
    "protocols": ["chat", "responses"]
  },
  "openrouter": {
    "kind": "openrouter",
    "adapter": "openai_compatible_http_v1",
    "protocols": ["chat"]
  }
}
```

| Field | Meaning |
|---|---|
| `kind` | Provider type: `openai`, `openrouter`, `anthropic`, `gemini`, etc. |
| `adapter` | Protocol adapter ID for southbound calls. |
| `protocols` | Supported protocols: `chat`, `responses`. |
| `error_class` | Default error classification (optional). |

## Accounts

An account binds a provider to a specific endpoint with credentials and capacity limits.

```json
"accounts": {
  "openai-main": {
    "provider": "openai",
    "base_url": "https://api.openai.com/v1",
    "credential_ref": { "env": "OPENAI_API_KEY" },
    "priority": 100,
    "weight": 100,
    "max_inflight": 10
  },
  "openrouter-main": {
    "provider": "openrouter",
    "base_url": "https://openrouter.ai/api/v1",
    "credential_ref": { "env": "OPENROUTER_API_KEY" },
    "headers": {
      "HTTP-Referer": "https://xrouter.local",
      "X-OpenRouter-Title": "XRouter"
    },
    "priority": 100,
    "weight": 100,
    "max_inflight": 10
  }
}
```

| Field | Meaning |
|---|---|
| `provider` | Reference to a provider ID. |
| `base_url` | Account-specific endpoint URL. |
| `credential_ref` | Set one source. Use `env` for an environment variable or `secret` for a version in Core's SecretStore. An inline `value` is limited to local startup configurations. Platform drafts reject it. `file` is unsupported. |
| `headers` | Static headers forwarded to the upstream. |
| `priority` | Higher priority accounts are preferred (default 100). |
| `weight` | Weight for same-priority selection (default 100). |
| `max_inflight` | Concurrent request limit for this account. |
| `rpm` / `tpm` | Optional account limits in a fixed 60-second window. |
| `enabled` | Account enabled status (default true). |
| `failure_domain` | Default failure domain for this account's deployments. Auto retries prefer a different domain within the highest available priority tier. |

Disabling an account removes its targets from executable choices. Configured Direct/Auto targets, candidates and fallbacks backed by that account are skipped without invalidating other usable choices; a disabled Direct primary can use its remaining configured fallback. An all-disabled route still fails, and explicitly requesting a disabled target (including a request override) remains an error. Missing target references are not silently ignored. Required-role validation for MoA/MoV is unchanged.

## Models

A model defines logical capabilities and quality profiles, independent of any account.

```json
"models": {
  "gpt-4.1-mini": {
    "family": "gpt-4.1",
    "context_window": 1047576,
    "max_output_tokens": 65536,
    "capabilities": {
      "chat": true,
      "responses": true,
      "tools": true,
      "vision": true,
      "json": true
    },
    "quality": 0.72,
    "reliability": 0.98,
    "latency_ms": 900,
    "cache_support_score": 0.8
  }
}
```

| Field | Meaning |
|---|---|
| `family` | Model family for grouping. |
| `context_window` | Nonnegative context limit. Auto/static eligibility compares the conservative input estimate plus an explicit output cap against a positive value; zero means unspecified. |
| `max_output_tokens` | Nonnegative output limit. Auto/static eligibility excludes targets below the request's explicit generation cap; zero means unspecified. |
| `capabilities` | Supported features: `chat`, `responses`, `tools`, `vision`, `json`, `reasoning`. |
| `quality` | Quality prior (0.0-1.0). |
| `reliability` | Reliability prior (0.0-1.0). |
| `latency_ms` | Expected latency. |
| `cache_support_score` | Prefix cache affinity (0.0-1.0). |
| `uncertainty_prior` | Uncertainty prior (0.0-1.0). |
| `quality_priors` | Task-specific quality overrides. |

## Targets

A target binds a model to an account, creating an executable deployment unit.

```json
"targets": {
  "openai-fast": {
    "model": "gpt-4.1-mini",
    "account": "openai-main",
    "upstream_model": "gpt-4.1-mini",
    "protocol": "chat",
    "pricing": {
      "cost_in": 0.4,
      "cost_out": 1.6
    },
    "tags": ["fast", "cheap", "general"]
  }
}
```

| Field | Meaning |
|---|---|
| `model` | Reference to a model ID. |
| `account` | Reference to an account ID. |
| `upstream_model` | Actual model name sent to the upstream (defaults to model ID). |
| `protocol` | Protocol for this target: `chat`, `responses`. |
| `pricing` | Cost per 1K tokens: `cost_in`, `cost_out`, `currency`. |
| `capability_overrides` | Override model capabilities for this target. |
| `tags` | Tags for keyword rule matching. |
| `extra_body` | Provider-specific request extensions. |
| `max_inflight` | Target-level concurrency override. |
| `failure_domain` | Overrides the account domain for this deployment. If neither is set, the account ID identifies the domain. |

Target scores (quality, reliability, latency, cache_support_score) are inherited from the model. Pricing is specified at the target level.

`extra_body` is for provider-specific request extensions. It can add fields that are absent from the client request, but it does not override client-provided prompt, tool, response format, or generation fields. XRouter still removes provider-specific OpenRouter fields before forwarding to non-OpenRouter providers.

## Pools

Auto routes may reference a `model_pool` through `model_pool`. Each member model can use `deployment_pool` to restrict selection to its own `target_pool`. Eligibility and retries stay within these bounds. Account replicas contribute a single logical model to the ranking.

```json
"pools": {
  "pool-general": {
    "kind": "model_pool",
    "models": ["gpt-4.1-mini", "gpt-5.5", "openrouter-auto"]
  },
  "pool-code": {
    "kind": "target_pool",
    "targets": ["openai-fast", "openai-smart", "or-sonnet"]
  }
}
```

| Field | Meaning |
|---|---|
| `kind` | Pool type: `model_pool` or `target_pool`. |
| `models` | Model IDs for `model_pool`. |
| `targets` | Target IDs for `target_pool`. |
| `fallback_order` | An optional list of pool members. The compiler checks membership. Runtime priority and retry selection use the route and eligible deployments. |

## Routing defaults

```json
"routing": {
  "unknown_model_policy": "reject",
  "default_route": ""
}
```

Supported unknown-model policies:

| Policy | Behavior |
|---|---|
| `reject` | Return an error for unknown model IDs. |
| `passthrough_openai` | Forward unknown model IDs unchanged to the configured `openai` provider. |
| `passthrough_openrouter` | Forward unknown model IDs unchanged to the configured `openrouter` provider. |

Passthrough is explicit. With `reject`, slash-style model IDs such as `anthropic/claude-...` are not auto-forwarded. With `passthrough_openai`, even slash-style IDs use the `openai` provider; with `passthrough_openrouter`, plain IDs also use the `openrouter` provider.

Route target references still validate configured target names. Under a passthrough policy, only explicit provider/model-style references such as `anthropic/claude-...` are treated as passthrough; plain typos like `opnai-smart` fail startup validation.

## Prefix cache bookkeeping

```json
"prefix_cache": {
  "enabled": true,
  "max_entries": 4096,
  "ttl_seconds": 86400,
  "prefix_chars": 4096,
  "min_prefix_chars": 128,
  "hash_salt": "replace-me-per-deployment",
  "recency_half_life_seconds": 1800,
  "update_from_usage": true
}
```

Prefix cache is routing bookkeeping, not response caching. XRouter hashes the configured prompt prefix window and stores target/provider metadata plus cached-token evidence; it does not store raw prompt prefixes. If `hash_salt` is empty or left as `replace-me-per-deployment`, XRouter replaces it with a process-local random salt at startup; set an explicit high-entropy deployment salt only when stable hash keys are intentionally required. `update_from_usage` defaults to `true`; set it to `false` to keep prefix-cache scoring enabled for existing in-memory entries while preventing new updates from upstream usage telemetry.

## Route kinds

### `direct_alias`

Fixed public model ID to target mapping. No prompt rewrite.

```json
"gpt-4o-mini": {
  "kind": "direct_alias",
  "target": "openai-fast",
  "fallbacks": ["or-auto"]
}
```

### `smart_router`

Selects exactly one target using filters and scoring.

```json
"xrouter/auto": {
  "kind": "smart_router",
  "objective": "balanced",
  "candidates": ["openai-fast", "openai-smart", "or-auto", "or-sonnet"],
  "weights": {
    "quality": 0.35,
    "cost": 0.15,
    "latency": 0.15,
    "reliability": 0.15,
    "capability": 0.1,
    "cache": 0.1,
    "sticky": 0.05,
    "judge": 0.1
  },
  "prefix_cache": {
    "enabled": true,
    "weight": 1.5
  },
  "keyword_rules": [
    {
      "name": "code-required",
      "any": ["debug", "golang", "typescript"],
      "tags": ["code"],
      "require": true,
      "boost": 0.12
    }
  ],
  "judge": {
    "enabled": false,
    "target": "judge-small",
    "candidates": ["openai-smart", "or-sonnet"],
    "timeout_ms": 1200,
    "weight": 0.25
  }
}
```

Capability filters for tools, JSON output, and vision are hard filters. If every configured candidate is incompatible with the request, XRouter returns a route error instead of falling back to an incompatible target.

Auto uses the serialized UTF-8 byte count of request input fields (`messages`, `instructions`, `input`, `tools`, `tool_choice`, `response_format`, `text`) as a conservative input-token estimate. It is not an exact tokenizer and can exclude requests that would fit a provider's actual token count. Image/file/audio tokenization and stored Responses history remain provider-specific and are not fully bounded by this estimate. The estimate and its basis are exposed in static features. Chat reads `max_completion_tokens` before `max_tokens`; Responses reads `max_output_tokens`. Unknown limits do not become zero capacity, and eligibility never rewrites the client's generation parameters. These checks also apply to Auto fallback candidates; Direct remains a fixed mapping.

### Auto algorithm, routing profiles, and legacy scoring removal

Every Auto route must declare `"algorithm": "two_stage_v1"`; strict decoding rejects Auto routes without it. The retired route-level `score_normalization` field (`candidate_max_v3` / `fixed_scale_v1`) is rejected at load time. The legacy target-relative formula survives only as a test-only diff baseline (`legacy_routing_test.go`); there is no legacy production scoring path to fall back to.

Two-stage scoring separates logical Model ranking from deployment selection. The request is analyzed once; candidates are grouped by logical Model (account replicas collapse into one vote), hard eligibility and required keyword rules apply per target, and Model utility combines task quality priors, context headroom and prior-strength uncertainty. Deployment utility combines reliability, cost fit `exp(-expected_cost/cost_scale)`, latency fit `exp(-latency/latency_scale_ms)`, cache affinity, sticky affinity, load and uncertainty. At dispatch the executor re-reads live evidence, restricts selection to the highest available priority tier inside the node's authorized Model/Pool scope, and picks a deployment with seeded Weighted P2C; a lease rejection re-selects another untried deployment in the same scope.

Scales and weights come from `routing_profiles`. A named profile is referenced by `routes.<id>.profile`:

```json
"routing_profiles": {
  "balanced-v1": {
    "version": "two_stage_v1",
    "weights": { "quality": 0.3, "cost": 0.18, "latency": 0.14, "reliability": 0.16, "capability": 0.1, "cache": 0.08, "sticky": 0.02, "judge": 0.02 },
    "cost_scale": 0.02,
    "latency_scale_ms": 2000
  }
}
```

`version` must be `two_stage_v1`. Profile weights are normalized to sum to one; `cost_scale` shares the per-1K-token price-rate units of `pricing.cost_in/cost_out` (the default `0.02` matches the design manual's price magnitude, e.g. $0.002 per 1K input tokens) and `latency_scale_ms` shares latency milliseconds. Neither scale is a request spending limit or deadline. Scales, weights, token estimates and capacities must be finite and non-negative; `soft_affinity_load_limit` and `rule_max_adjustment` are bounded by 1. Routes without an explicit profile use objective presets (`balanced`/`quality`/`cost`/`latency`); a route with explicit `weights` keeps them, and a request-level `objective` override selects that objective's preset profile. `request_overrides.enabled=false` still disables the override. Profile defaults are not calibrated model-quality settings; treat them as the current baseline subject to the M2 boundary review.

Numeric bounds keep the arithmetic well-defined: profile weights are capped at 1000 each, `prior_strength`/`cost_scale` at 1e6, `latency_scale_ms` at 86400000 (one day), profile output-token estimates at 1e6, image-token allowances at 1e8, and load capacity at 1e6; non-finite or negative values are rejected, as are non-finite `pricing.cost_in/cost_out`. A route may set `profile` or explicit `weights`, never both. `task_match` is the average Model quality prior over the task signals active in this request; it never adds a second quality copy of the base prior, and account replicas never boost a Model's score.

Two context facts keep feasibility honest. The input estimate is the serialized UTF-8 byte count of visible request fields plus a configured image allowance — a hard screening bound, not provider tokenization. Requests that require native Responses state (`previous_response_id`/`conversation`) carry `unknown_history=true`: stored history cannot be bounded locally, so context feasibility is not claimed for them and the upstream enforces its own limit.

Keyword rules are score adjustments by default. When a matching rule sets `require: true`, it becomes a hard target/tag gate: only candidates listed in `targets` or carrying one of the rule `tags` remain eligible. Startup validation rejects `require: true` rules that do not declare `targets` or `tags`.

The smart router also folds recent in-memory target health into scoring. Repeated retryable failures temporarily demote a target behind other compatible candidates, while keeping it available as a later fallback.

Local scheduling/validation rejections, client or Race cancellations, and ordinary non-retryable client 4xx errors are not upstream reliability samples. Execution counters can still record those outcomes. Real attempted upstream timeouts, network errors, 429/5xx and successes continue to update health.

When `judge.candidates` is non-empty, the judge-router prompt and score map are limited to the intersection of the route candidates and that list. Other candidates remain eligible through normal weighted scoring, but they do not receive judge-score boosts.

An explicit zero, null, negative or out-of-range Judge confidence means abstention and discards its score map. Missing confidence retains the legacy `0.75` target-score default. Malformed JSON is not searched for candidate-name substrings; a bare exact target name remains supported for compatibility. This is not a calibrated confidence or a new low-confidence threshold policy.

### Prefix route

Prefix model IDs are matched after exact route IDs.

```json
"xrouter/code/*": {
  "kind": "smart_router",
  "match_prefixes": ["xrouter/code/"],
  "objective": "quality",
  "candidates": ["openai-smart", "or-sonnet"]
}
```

### `mov` / `moa`

Multi-model orchestration route.

```json
"xrouter/mov/parallel-synth": {
  "kind": "mov",
  "flow": "parallel_synthesize_v1",
  "references": ["openai-fast", "or-sonnet"],
  "aggregator": "openai-smart",
  "allow_partial": true
}
```

Use the named `flow` implementations documented in `docs/STRATEGIES.md`. The generic `stages` array is reserved for a future stage DSL and is rejected by config validation in this release rather than being silently ignored.

## Race / degradation guard

Race strategies are configured as MoV routes with a `race` block.

```json
"xrouter/race/boundary-guard": {
  "kind": "mov",
  "flow": "boundary_guard_race_v1",
  "candidates": ["openai-smart", "or-sonnet"],
  "parallelism": 2,
  "race": {
    "selection": "boundary_aware",
    "boundary_start": 516,
    "boundary_step": 518,
    "boundary_tolerance": 0,
    "boundary_penalty": 2500,
    "visible_weight": 1.0,
    "output_weight": 0.2,
    "reasoning_weight": 0.05,
    "include_debug": true
  }
}
```

When `parallelism` is omitted or set to `0`, XRouter runs all reference or race attempts for that route concurrently, up to the number of work items. Set `parallelism` explicitly to cap concurrency.

For `race.selection: "fastest_acceptable"`, the first successful, non-degraded attempt returns immediately and cancels remaining in-flight attempts. Boundary-aware and max-output selections still wait for all attempts because their scoring needs comparison data.

`cascade_budget_v1` evaluates each step with observable quality gates before escalating: successful HTTP status, non-incomplete finish reason, optional `race.min_visible_tokens`, and JSON parseability when the request asks for JSON output.

## Request-level overrides

When `request_overrides.enabled` is true, callers can pass XRouter-private controls in the JSON body:

```json
{
  "model": "xrouter/auto",
  "messages": [{"role": "user", "content": "Debug this Go concurrency issue."}],
  "xrouter": {
    "objective": "quality",
    "candidates": ["openai-smart", "or-sonnet"],
    "multi_model": "never",
    "dry_run": true,
    "explain": true,
    "cache_prefix_hint": "repo:acme/backend:main",
    "disable_prefix_cache": false,
    "judge_enabled": true,
    "session_id": "tenant-a/thread-123"
  }
}
```

Common headers are also supported:

```text
x-xrouter-route: xrouter/auto
x-xrouter-mode: direct | auto | moa | mov | bypass | passthrough
x-xrouter-target: openai-fast
x-xrouter-candidates: openai-fast,or-sonnet
x-xrouter-references: openai-fast,or-sonnet
x-xrouter-aggregator: openai-smart
x-xrouter-objective: balanced | quality | cost | latency
x-xrouter-multi-model: never | auto | always
x-xrouter-dry-run: true
x-xrouter-explain: true
x-xrouter-cache-prefix-hint: repo:acme/backend:main
x-xrouter-disable-prefix-cache: true
x-xrouter-judge-enabled: true
x-xrouter-session-id: tenant-a/thread-123
```

`xrouter.judge_enabled` and `x-xrouter-judge-enabled` both support explicit `true`/`false`. An explicitly supplied body value takes precedence over the header, including `false`; when neither is supplied, the route's setting remains unchanged. Both are ignored when `request_overrides.enabled=false`.

`mode: auto` selects the entry routing mode; it does not undo an allowed upgrade to MoA/MoV. Combining it with `multi_model: always` uses the configured multi-model path, including a linked `moa_route`. `multi_model: never`, the request-override gate, and the streaming/native-state compatibility rules retain their existing behavior.

`request_overrides.max_routing_targets` bounds request-provided `targets`, `candidates`, and `references` lists before routing or multi-model orchestration starts. The default is `32`. Oversized lists are rejected instead of being truncated silently. `max_shadow_targets` and `max_listener_targets` similarly bound request-provided side-channel work.

Request-provided target references are resolved before dry-run output or upstream calls. Unknown or disallowed `target`, `targets`, `candidates`, `references`, `aggregator`, listener, judge, race, and fallback targets fail route resolution instead of producing a dry-run decision that would later fail at execution time. `mode: "passthrough"` is still governed by `routing.unknown_model_policy`; with the default `reject` policy it cannot forward an unknown model ID.

Provider API keys can be supplied per request only if explicitly allowed:

```json
"xrouter": {
  "provider_api_keys": {
    "openai": "sk-...",
    "openrouter": "sk-or-..."
  }
}
```

Equivalent headers:

```text
x-xrouter-provider-key-openai: sk-...
x-xrouter-provider-key-openrouter: sk-or-...
```

Header and body overrides apply consistently to the answer, routing Judge, MoV selection Judge and serial listeners. Derived requests inherit only the parsed internal provider-key map, not the original routing controls. Provider-scoped keys apply only to matching providers; header precedence and both `request_overrides.enabled` and `allow_provider_key_override` checks remain in force. Internal credentials are removed from upstream JSON and never inserted into Judge/listener prompts.

`config.example.json` keeps `request_overrides.allow_provider_key_override=false`. Only enable provider key override when the caller trust boundary is clear. In hosted shared deployments, prefer server-side provider credentials plus XRouter API keys.

## Dry-run

`dry_run` returns route decisions without calling an upstream model. Use this before changing production policies.

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'content-type: application/json' \
  -d @examples/chat.smart-router-dry-run.json
```

## Startup validation

`LoadConfig` validates configuration before the server starts. It checks provider URLs and declared endpoint support, target provider/model references, route target/fallback/listener/judge/race references, default route references, MoA requirements, supported MoV flows, and passthrough route provider policy.

This is intentionally stricter than request-time routing: common deployment mistakes should fail fast during startup rather than on the first live request.

`serial_listeners[].mode` currently supports only `serial`; unknown modes fail validation instead of being silently skipped.

## Runtime apply, persistence and static plans

Configuration files are JSON objects, limited to 32 MiB. Unknown or incorrectly cased schema fields, duplicate object keys, multiple JSON documents, invalid route kinds/policies, and negative timeout/capacity values are rejected. Object-map identifiers and arbitrary `extra_body` keys remain case-sensitive data. JSON integers in `extra_body` retain their original precision.

The running Admin API accepts these operations:

```text
GET  /admin/v1/runtime/status
GET  /admin/v1/capabilities
GET  /admin/v1/runtime/operations/{id}
POST /admin/v1/runtime/operations/{id}/cancel
POST /admin/v1/runtime/apply
POST /admin/v1/runtime/rollback
GET  /admin/v1/runtime/export
POST /admin/v1/validate
POST /admin/v1/plan
POST /admin/v1/preview
```

`apply` accepts a runtime-only configuration object, or a wrapper:

```json
{
  "manifest": {
    "schema_version": "xrouter/v1",
    "auth": {}, "providers": {}, "accounts": {}, "models": {},
    "targets": {}, "pools": {}, "routes": {}, "routing": {},
    "request_overrides": {}, "prefix_cache": {}
  },
  "expected_active_revision": "rev_<current-revision>"
}
```

This illustrates the transport shape, **not a runnable configuration**. Supply the complete intended runtime configuration: apply is replacement, not a partial merge. Raw Admin manifests must omit both `server` and `admin`. The CLI accepts a full startup configuration and strips those bootstrap sections. File paths are not accepted as remote apply instructions. Bootstrap configuration is retained from the running process.

In managed mode, apply and rollback additionally require `operation_id` in the wrapper/body, alongside `expected_active_revision`. Platform generates this immutable operation identity automatically. Receipt-backed writes are also available to standalone Admin clients with a state directory. The receipt protocol, duplicate-ID behavior, crash recovery and explicit cancellation are documented in [Platform operations](PLATFORM.md). Existing standalone CLI/Console writes without an operation ID retain their CAS behavior; they do not create operation receipts.

A nonempty `expected_active_revision` is checked while serializing writers; a stale value returns HTTP 409 without changing the active revision. `rollback` accepts the same field in its JSON body. With no previous version, rollback returns 409. Reapplying an unchanged configuration refreshes captured environment credentials without changing its revision ID or inventing a previous version. Revision identity describes normalized configuration, not the current contents of environment variables. Changing the environment of an external shell does not change an already running server's environment; restart it after a normal external secret rotation.

When `server.state_dir` is set, a successful apply first writes its revision and atomic current/previous pointer, then swaps the in-memory runtime. A persistence error leaves the running revision unchanged. Startup restores the active stored revision and its rollback predecessor, rather than replacing them with the original startup file. Each request keeps the runtime version it acquired at entry; it need not finish before apply can complete. Shared concurrency and rate counters survive runtime replacement; new limits also affect attempts from older in-flight requests.

Persistent snapshots require environment references for account credentials and data API keys. Inline credentials and sensitive static headers are refused instead of written to the revision store. Export masks the defined credential fields, authentication headers and URL credentials; it is not a detector for arbitrary sensitive strings in user-defined `extra_body` values. Do not put secrets or customer content in those values. A redacted export is for inspection, not automatically a runnable replacement for the original configuration.

`plan` and `preview` perform no provider calls and do not create state files. Admin input is `{ "model": "<route-or-target>", "kind": "chat|responses", "body": { ... } }`. The CLI currently plans from its model/config arguments, not an input-message file. Static plans share route resolution but exclude live Judge, sticky, latency and prefix-cache observations. `max_calls` describes the core strategy graph, including conditional fallbacks; Judge-router, shadow and serial-listener work may add calls. `est_cost` is currently a sum of configured per-target price scores, **not a currency estimate**. `est_latency` is a coarse target hint, not end-to-end latency.

## Execution limits and recovery

The current process-wide defaults are 100 admitted public requests, 50 queued requests, a 5-second admission wait, 200 active upstream attempts, and 32 total upstream attempts per public request. These global defaults are code constants, not new JSON fields. An attempt budget includes Judge, reference, aggregation, race, fallback, shadow and listener calls. A completed call releases concurrency but does not refund the total-call budget. Streaming holds its lease until completion or cancellation. Detached shadow work retains its parent request budget and has its own bounded timeout.

`accounts.<id>.max_inflight` and `targets.<id>.max_inflight` are enforced across strategies. `rpm` and `tpm` use a per-account fixed 60-second window beginning with the first admitted attempt; they are not rolling windows and are not shared across gateway replicas. Zero leaves that particular limit unset. TPM reserves the prepared JSON payload's byte count plus an output-token bound and reconciles returned non-streaming `usage.total_tokens` when available. This is conservative local accounting, not provider billing or exact multimodal tokenization. Supply a reasonable explicit output bound for TPM-enabled accounts. For streaming attempts, a captured SSE usage event can reconcile the reservation. Missing usage keeps the reservation. The [streaming contract](OPENAI_COMPATIBILITY.md#explicit-streaming-flows) specifies eligible Flow writers, first-event checks and protocol limits.

Five consecutive retryable failures open an account breaker for the cooldown period (60 seconds by default). After the cooldown only one half-open probe is admitted at a time; a successful probe closes the breaker, a failed one reopens it, and cancellations or local rejections release the probe without penalty. An upstream `Retry-After` (seconds or HTTP-date, capped at five minutes) sets the cooldown even on the first retryable failure; illegal values are ignored. Health persists across reloads for unchanged endpoint/credential identity. A replaced endpoint starts fresh. `failure_domain` identifies the compiled fallback domain per target (defaulting to the account, never folding all accounts into one label); same-tier re-selection after a retryable failure prefers a different domain without leaving the authorized Model/Pool scope.

Auto's target-level EWMA/cooldown is also bound to the request's runtime view. Endpoint, resolved credential, header/protocol support, account, logical/upstream model, target protocol or `extra_body` changes start fresh target observations; unchanged targets retain observations within the bounded store, including late completions from older requests. Changes only to routing weights, price or quality priors do not reset observed health. Superseded requests cannot write into the replacement target's observations. Cumulative request/latency metrics and scheduler counters remain shared. Failed apply does not switch observations; rollback to a different calling identity starts fresh instead of resurrecting an earlier view's cooldown. This changes observation lifetime, not the two_stage_v1 profile formulas or configuration schema.

This identity check uses the same target resolver as execution, including dynamic passthrough targets that are absent from `targets`. Changing the passthrough provider policy or account priority/weight so that a different account is selected starts fresh observations for that target. Changes to an unrelated endpoint or priority values that keep the same selected account do not discard its observations. Streaming and non-streaming attempts establish a bounded observation slot before calling upstream, so their first late results can be retained across same-identity reloads.


## Algorithm explanation fields and teaching config

[Current routing formulas](design/02_CURRENT_ROUTING.md) and the [runnable teaching guide](design/07_CONFIG_AND_EXAMPLES.md) give a content-aware Admin plan example. New plan output explicitly reports `observations=empty_static_snapshot`, `bound_scope=core_strategy_only`, and `estimate_basis`. Existing `est_cost` is the sum of target price rates, not request money; current pricing uses rates per **1K tokens**, whereas historical target-design formulas use an explicitly different per-1M unit. Never change only the denominator when migrating prices. Native-to-shim retries can add actual HTTP attempts beyond the core graph.

The documented mock config uses fictional target priors and loopback endpoints only. Goals such as semantic profiles, full BudgetEnvelope, adaptive sampling and subtask stages are not accepted current JSON fields merely because they appear in the target-design chapters.
