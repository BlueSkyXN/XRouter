# Operating XRouter

Platform/Console、SecretStore、持久调用日志与环境变量见 [Platform operations](PLATFORM.md)。

用量页面区分统计读取时间、补拉确认时间和源事件时间；已知 Token 不含估算/未知部分。
归集遇到 producer 变化、游标越出保留范围或重复内容冲突时，先核对成套备份，不能手改游标跳过。
Core 日志只回收不再参与恢复的连续段前缀；长请求或删除失败可使已确认日志仍占空间。
日志达到上限将拒绝新派发，不覆盖未确认记录。按[成套备份与恢复](RESTORE.md)同时核对两端状态。可用 `make smoke-restore` 在临时目录演练回迁。
Console 的 `/console/api/calls` 只读查询实际保留尝试；已回收历史不补猜，游标失效后刷新。
独立模式可用 `make smoke-console` 验证无 Platform 的管理/推理/恢复链路。
Console 持久发布的待定操作指针保存在当前标签页会话，只查询回执或显式结束，不自动重发。
完整产品的当前交付边界见 [implementation status](IMPLEMENTATION_STATUS.md)。

托管发布现已要求 `operation_id`，不能使用旧无操作 ID 的管理请求写入。遇到待核实发布，
先查持久操作回执，再由管理员在 Platform 显式“核实并结束”；不要重复 apply 或直接修改 SQLite。
Core `operations/` 回执/取消墓碑须与 `state.json`、`revisions/` 一起备份，缺少它们不能保证旧操作不被重放。
SQLite v3 增加发布回执字段，保留旧记录；旧无回执记录的受控核对仍明确保留历史结果未知。
SQLite v4 增加可靠管理审计：本地业务写入与审计同一事务；Core 凭据/探测动作先记录意图，
不确定结果不自动重放。管理员可在 Platform 审计页按操作 ID 查询；备份须包含完整 SQLite，
不要丢弃 admin_operations 的未知状态或把旧 legacy 审计批量改成成功。

This runbook covers the local and production operating path for the checked-in Go gateway.

## Runtime Shape

XRouter runs as a single Go HTTP service. It exposes:

```text
POST /v1/chat/completions
POST /v1/responses
GET  /v1/models
GET  /healthz
GET  /metrics
GET  /debug/prefix-cache   # only when server.debug=true
```

The gateway is OpenAI-compatible on the northbound side and provider-configured on the southbound side. It does not persist request state. In-memory stores include metrics, sticky sessions, and prefix-cache bookkeeping.

## Local Development

Create an ignored local config:

```bash
cp config.example.json config.local.json
```

Set provider credentials only in the environment:

```bash
export OPENAI_API_KEY=sk-...
export OPENROUTER_API_KEY=sk-or-...
```

Run the service:

```bash
make run CONFIG=config.local.json
```

Equivalent direct command:

```bash
go run . -config config.local.json
```

## Production Baseline

For shared or public deployments, set an XRouter entry API key allowlist and provider credentials:

```bash
export XROUTER_API_KEYS=team-key-1,team-key-2
export OPENAI_API_KEY=sk-...
export OPENROUTER_API_KEY=sk-or-...
```

Client requests then use:

```text
Authorization: Bearer team-key-1
```

If provider credentials are loaded but no XRouter API key is configured, startup logs a warning. That warning is not a hard startup failure because anonymous local development remains supported.

Recommended production config posture:

| Area | Recommendation |
|---|---|
| `auth.api_keys_env` | Keep `XROUTER_API_KEYS` or another secret-backed environment variable. |
| Provider keys | Prefer `api_key_env`; avoid inline `api_key` outside controlled local demos. |
| `request_overrides.allow_provider_key_override` | Keep `false` for shared deployments. |
| `server.debug` | Keep `false` unless the debug endpoint is intentionally protected and needed. |
| `routing.unknown_model_policy` | Keep `reject` unless passthrough is an explicit product decision. |
| `prefix_cache.hash_salt` | Use a high-entropy deployment-specific value when stable prefix hash keys are required. |
| Rate limiting | Enforce per-IP or per-key limits in the fronting proxy, load balancer, or platform gateway. |

When per-request provider-key overrides are explicitly enabled, both header and body keys also cover matching-provider Judge and listener calls, not just the final answer. Unmatched providers still use their configured credentials. Keep this billing scope in mind when enabling auxiliary calls; keys are not included in model prompts. A per-request `x-xrouter-judge-enabled: false` disables the routing Judge unless an explicit body `xrouter.judge_enabled` value takes precedence.

## Docker

Build locally:

```bash
docker build -t xrouter:go .
```

Run with the example config baked into the image:

```bash
docker run --rm -p 8080:8080 \
  -e XROUTER_API_KEYS=team-key-1 \
  -e OPENAI_API_KEY=$OPENAI_API_KEY \
  -e OPENROUTER_API_KEY=$OPENROUTER_API_KEY \
  xrouter:go
```

The image uses `ENTRYPOINT ["/app/xrouter"]` and a default `CMD ["-config", "/app/config.example.json"]`. Override the config by passing normal CLI args after the image name:

```bash
docker run --rm -p 8080:8080 \
  -v "$PWD/config.local.json:/app/config.local.json:ro" \
  -e XROUTER_API_KEYS=$XROUTER_API_KEYS \
  -e OPENAI_API_KEY=$OPENAI_API_KEY \
  -e OPENROUTER_API_KEY=$OPENROUTER_API_KEY \
  xrouter:go -config /app/config.local.json
```

The release workflow publishes `ghcr.io/blueskyxn/xrouter:<tag>` only for tag-driven releases. PR and branch CI build Docker images for validation but do not publish them.

### Platform image

Build the Platform image (separate artifact; SQLite data directory must be a mounted volume):

```bash
docker build -f platform/Dockerfile -t xrouter-platform:go .
# or: make docker-platform
```

Run with the SQLite volume and required secrets (single instance only — the Platform is not horizontally scalable and its restart briefly affects proxied calls through the thin inference entry):

```bash
docker volume create platform-data
docker run --rm -p 127.0.0.1:8090:8090 -v platform-data:/app/platform-data \
  -e PLATFORM_ADMIN_PASSWORD -e PLATFORM_PUBLIC_URL \
  -e XROUTER_URL -e XROUTER_ADMIN_URL \
  -e XROUTER_PLATFORM_ADMIN_KEY -e XROUTER_PLATFORM_API_KEY \
  -e XROUTER_PLATFORM_SIGNING_KEY \
  xrouter-platform:go
```

Both Dockerfiles use the repository root as the build context. Each builds its own web entry from the locked sources. Set `XROUTER_URL` and `XROUTER_ADMIN_URL` to Core origins reachable from inside the Platform container. The Platform image listens on port 8090 and the example binds the host port to loopback. Set `PLATFORM_PUBLIC_URL` to the browser-facing origin. Keep the Core admin port on a private network.

Both binaries print their injected build identity with `-version`. Each release archive contains `xrouter` and `xrouter-platform`. The release includes one `SHA256SUMS` file covering all archives.

### Check both images locally

Run these commands from a clean checkout on a Linux amd64 host with Python 3 and a local Docker engine at `/var/run/docker.sock`. The build uses the base images and locked dependencies. The smoke test only runs images already in the local engine.

```bash
sha="$(git rev-parse HEAD)"
make docker docker-platform VERSION="ci-$sha" COMMIT="$sha" DATE=ci
python3 scripts/smoke-container.py xrouter "$sha"
python3 scripts/smoke-container.py xrouter-platform "$sha"
```

Each test checks the running process's user, build identity, health and API. Core first starts with its default command. A second container enables Console and writes a new journal and a synthetic credential under `/tmp/core-state`. Platform uses its default SQLite path on a new anonymous volume and creates a team. After stopping and starting the same containers, the tests check the journal producer ID, credential metadata and team ID.

The HTTP checks read the HTML and its linked JavaScript and CSS in full. They verify MIME types, nonempty UTF-8 content and any declared content length, then compare the asset paths and SHA-256 digests across the restart. These checks do not execute JavaScript or render a page, so a consistently broken bundle can pass. Verify rendering and interaction in a browser using the [UI guide](../web/USAGE.md).

The tests use generated credentials and random host ports bound to loopback. They mount no host directories and make no inference requests. If Docker loses the creation receipt, the test still fails and checks the exact random container name, ownership label, image and full ID before removing the container and its anonymous volumes. If ownership cannot be confirmed, the test reports the name for inspection and skips removal.

The Core test directory lasts for that container's lifetime. For replacement or upgrades, mount persistent storage and follow the [restore guide](RESTORE.md).

## Smoke Checks

Health check:

```bash
curl -i http://127.0.0.1:8080/healthz
```

List configured public route and target IDs:

```bash
curl -i http://127.0.0.1:8080/v1/models \
  -H 'Authorization: Bearer team-key-1'
```

Dry-run smart routing without provider calls:

```bash
curl -i http://127.0.0.1:8080/v1/chat/completions \
  -H 'content-type: application/json' \
  -H 'Authorization: Bearer team-key-1' \
  -d @examples/chat.smart-router-dry-run.json
```

Automated non-live smoke:

```bash
make smoke
```

This starts a temporary localhost gateway with a temporary `smoke-key`, checks auth gating, `/healthz`, `/v1/models`, smart-router dry-run, unknown-model rejection, and debug prefix-cache access. It does not require provider credentials and does not call upstream providers.

Run `make smoke-platform` to exercise both API binaries with a local mock provider and temporary SQLite database. The check grants an application access to a published `parallel_synthesize_v2` service. It verifies that the client can read the reducer's first SSE event while the mock holds the remaining events, and that closing a stream early cancels the upstream call. The Platform usage report must link both references and the reducer to the application's request ID and published revision, including attempts with unknown usage.

For real upstream calls, use non-dry-run examples only after provider keys are present and the target provider is expected to be reachable.

## Logs And Debugging

Important startup signals:

| Log signal | Meaning |
|---|---|
| `xrouter listening on ...` | Service loaded config and started HTTP listener. |
| `WARNING: provider credentials are loaded...` | Provider keys are available but XRouter entry auth is not configured. Safe for local demos, unsafe for shared exposure. |

Optional debug endpoint:

```text
GET /debug/prefix-cache
```

It is only registered when `server.debug=true` and still requires XRouter API auth when API keys are configured.

## Troubleshooting

| Symptom | Check |
|---|---|
| `401 unauthorized` | Confirm `Authorization: Bearer <key>` or `x-api-key` matches `XROUTER_API_KEYS`. |
| `missing_model` | Request JSON must contain a non-empty `model`. |
| `route_error` for unknown models | Check `routing.unknown_model_policy`; `reject` is the default. |
| Provider 401/403 | Confirm provider `api_key_env` is set in the service environment, not just in the client shell. |
| Responses request returns shim marker | `x-xrouter-responses-shim: true` means the selected target used Chat Completions shim rather than native `/responses`. |
| Stateful Responses request fails | `previous_response_id` and `conversation` require a native Responses target; the chat shim does not implement hosted state. |
| Long streaming response stops early | Verify upstream or proxy timeouts. XRouter uses a streaming client without a global response-body timeout. |

## Pre-Deploy Validation

Run the normal local gate before publishing a deployment artifact:

```bash
gofmt -l ./*.go
scripts/check-docs.sh
go vet ./...
go test ./...
go test -race -count=1 ./...
make build
./dist/xrouter -version
scripts/smoke-local.sh
```

For release packaging changes, also run:

```bash
make release-snapshot VERSION=v0.0.0-local
```

Do not create tags, GitHub Releases, GHCR pushes, or production deployments from a docs or config cleanup PR unless that release action is explicitly requested.

## Runtime management runbook

Build a fresh binary before running it; root-level `XRouter` binaries and old copied `local/` projects are not the maintained source. The current `Makefile` writes `dist/xrouter` for the host platform (use `.exe` on Windows).

To enable runtime management, set `admin.enabled=true` in the startup file and populate the environment variable named by `admin.api_keys_env`. For a single host with a shared network namespace, keep `admin.listen=127.0.0.1:8081`. When running in separate containers, use a dedicated internal network and bind the Admin listener to a private address reachable from Platform. Keep the Admin port off the public host interface. Mount a writable persistent Core volume at `server.state_dir` for revisions, operation receipts, the credential store and the call journal. Platform needs a separate persistent volume for SQLite. The gateway opens both required listeners before serving either one.

```bash
# A running service must already have the matching admin token.
export XROUTER_ADMIN_URL=http://127.0.0.1:8081
# Populate XROUTER_ADMIN_KEY from your local credential store.
./dist/xrouter runtime status
./dist/xrouter runtime export -output before-apply.local.json
./dist/xrouter runtime apply -config candidate.local.json -expected-revision rev_<active-id>
./dist/xrouter runtime status
./dist/xrouter runtime rollback -expected-revision rev_<new-active-id>
```

Replace revision placeholders with actual status output. Non-2xx responses and unreachable Admin servers produce CLI errors and nonzero exits. A CLI message no longer substitutes for a request to the running service. Changing `server` or `admin` settings requires a restart; runtime apply cannot change the listener or Admin token settings.

### Durable state and migration

Set `server.state_dir` to an absolute writable directory outside the source tree. Use environment credential references, not literal API keys. Existing stored runtime state takes precedence over the original runtime section of the startup file. The startup file still supplies bootstrap listener/Admin settings.

Before moving from an earlier revision-store format, stop the service and back up the entire old state directory and startup configuration. Legacy `rev_initial`/last-known-good layouts are not migrated automatically. Use a **new, empty state directory** with the intended full startup configuration, verify startup/status locally, and keep the old directory untouched for recovery. Do not delete state to resolve an unexplained restore error. A corrupt or mismatched revision file should fail startup rather than silently select a different configuration.

Revision files and the current/previous pointer are private files created with temp-write/sync/rename. The strongest tested behavior is on a local Linux filesystem. Windows runtime and non-local filesystems still need platform-specific restart tests; do not assume rename/crash semantics are identical across filesystems. A directory-sync warning after rename means the update is visible but crash durability cannot be fully asserted.

### Operating boundaries

The event recorder is an in-memory bounded ring (4096 records by default); it is not a durable event database. Metrics expose admission, scheduler and dropped-event counters. Attempt events include request/revision/account/work-class information but do not implement a complete persistent per-plan-node trace. The counters and account limits are local to one process.

After the 2026-09-08 correctness patch, execution counters and health samples are distinct: local capacity/budget rejection, canceled work and non-retryable client 4xx do not demote upstream health. An error counter alone is therefore not proof that a target is unhealthy. Scoring scales now come from `two_stage_v1` routing profiles; the retired route-level `score_normalization` (legacy `candidate_max_v3`/opt-in `fixed_scale_v1`) is rejected at load time and documented in [Configuration](CONFIGURATION.md#auto-algorithm-routing-profiles-and-legacy-scoring-removal). No existing runtime configuration is migrated automatically. Context screening uses a conservative payload-byte estimate rather than exact provider tokenization; investigate its static exclusion reason before treating an upstream as unavailable.

The 2026-09-11 boundary fixes also record MoV draft, critic, verification-primary, verifier and selection-Judge calls in request/latency counters and Target health observations. Scheduler call budgets and account health accounting are unchanged; these calls must not be charged twice. Disabling an optional account no longer invalidates a Direct/Auto route with usable remaining choices. Incomplete public request-body uploads now terminate at the request deadline with HTTP 408 before admission. No configuration/schema migration or scoring-formula change is required.

Runtime replacement isolates target scoring observations as well as account health. Replacing an endpoint, resolved credential or target calling identity must not leave the new upstream demoted by the old one. In-flight old requests keep their old observation view; their completions still contribute to cumulative metrics but cannot contaminate a replacement identity. Same-identity refreshes retain observations. For regression validation, `go test -run '^TestRuntimeBoundary' -count=1 ./...` covers refusal-history round trips, health identity changes, late completions, rollback and failed apply without real provider calls.

Dynamic passthrough has the same health boundary: policy and account-priority/weight changes are evaluated against the account actually selected for the model ID. The focused regression also covers passthrough provider/account switches and late first results from streaming and non-streaming calls; no real upstream credentials are required.

Use a maintained Go toolchain for deployments. CI and release jobs select `stable`; the Docker build defaults to Go 1.27 and Alpine 3.24 as of this update. Changing the `GO_VERSION` build argument is supported. A successful cross-build is not proof that the binary has been run on that operating system; run the smoke/restart checks on the destination platform. Do not deploy old locally cached binaries merely because their filenames match a current release archive.
