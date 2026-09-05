# Configuration

The canonical runnable configuration is:

```text
config.example.json
```

Use this file as the deployment baseline, then create an environment-specific copy such as `config.local.json`.

## Top-level shape

```json
{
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
| `request_timeout_ms` | Non-streaming upstream client timeout and streaming response-header timeout. Streaming response bodies are not cut off by this global timeout. |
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
| `credential_ref` | Credential source: `env`, `value`, or `file` (exactly one). |
| `headers` | Static headers forwarded to the upstream. |
| `priority` | Higher priority accounts are preferred (default 100). |
| `weight` | Weight for same-priority selection (default 100). |
| `max_inflight` | Concurrent request limit for this account. |
| `rpm` / `tpm` | Rate limits (optional, Phase 5 Scheduler). |
| `enabled` | Account enabled status (default true). |
| `failure_domain` | Failure isolation: `provider`, `account`, `region`, `endpoint`. |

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
| `context_window` | Maximum context tokens. |
| `max_output_tokens` | Maximum output tokens. |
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
| `failure_domain` | Target-level failure domain override. |

Target scores (quality, reliability, latency, cache_support_score) are inherited from the model. Pricing is specified at the target level.

`extra_body` is for provider-specific request extensions. It can add fields that are absent from the client request, but it does not override client-provided prompt, tool, response format, or generation fields. XRouter still removes provider-specific OpenRouter fields before forwarding to non-OpenRouter providers.

## Pools

A pool groups models or targets for collective routing. **Phase 0: pools are validated but not yet consumed by routes (Phase 4).**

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
| `fallback_order` | Ordered fallback list (optional). |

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

Keyword rules are score adjustments by default. When a matching rule sets `require: true`, it becomes a hard target/tag gate: only candidates listed in `targets` or carrying one of the rule `tags` remain eligible. Startup validation rejects `require: true` rules that do not declare `targets` or `tags`.

The smart router also folds recent in-memory target health into scoring. Repeated retryable failures temporarily demote a target behind other compatible candidates, while keeping it available as a later fallback.

When `judge.candidates` is non-empty, the judge-router prompt and score map are limited to the intersection of the route candidates and that list. Other candidates remain eligible through normal weighted scoring, but they do not receive judge-score boosts.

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
