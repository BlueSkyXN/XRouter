# XRouter agent instructions

## Purpose

XRouter 是一个自托管的 OpenAI-compatible LLM 路由控制层。它不是 OpenRouter 替代品；核心职责是把 `model` / model ID 解析为可配置策略入口，并在 Go gateway 内执行 direct alias、smart router、prefix-cache bookkeeping、judge router、MoV / MoA、race / degradation guard 等路径。

## Codex startup behavior

- Codex 通常从仓库根目录 `/Users/sky/Github/XRouter` 启动；本文件是启动期主规则。
- 子目录 `AGENTS.md` 是按需导航卡片；修改带本地卡片的目录前，必须先读取该文件。
- 如果从子目录启动，Codex 可能自动加载路径链上的本地 `AGENTS.md`；仍以本文件的目录地图作为根启动 workflow 的 router。
- 修改 Platform 或前端前分别读取 `platform/AGENTS.md`、`web/AGENTS.md`；发布路径继续读取 `.github/AGENTS.md`。

## Directory map

| Path | Responsibility | Local AGENTS.md | Read when |
|---|---|---:|---|
| `*.go` / `*_test.go` | Go-only gateway implementation and unit tests | No | 修改 routing、provider、auth、metrics、Responses shim、MoV、race、config schema 或测试时直接遵循根规则 |
| `go.mod` | Go module definition (`github.com/BlueSkyXN/XRouter`) | No | 修改 Go version 或新增长期依赖前；优先不用新依赖 |
| `config.example.json` | Canonical runnable routing/provider config | No | 修改 config schema、默认 route、provider target、request override、race/MoV 示例时 |
| `Makefile` | Local build, test, packaging, checksum commands | No | 修改构建、打包、版本注入或 dist 产物布局时 |
| `Dockerfile` / `.dockerignore` | Container build and runtime image | No | 修改 container entrypoint、base image、copied files、ports 或 build args 时 |
| `scripts/` | Repository validation helpers for docs/examples contracts and non-live smoke tests | No | 修改 CI、本地验证、docs/examples gate、smoke 行为或 release preflight 时 |
| `platform/` | 独立 Go/SQLite 身份、授权、服务入口和用量归集模块 | Yes | 修改平台 API、数据库、权限、代理与归集前 |
| `web/` | React/TypeScript Platform 与 Console 界面 | Yes | 修改页面、API 客户端、前端依赖或静态打包前 |
| `.github/` | CI, release, binary packaging, GitHub Release and GHCR publishing | Yes | 修改任何 workflow、release permission、artifact、tag/manual dispatch、GHCR 相关文件前 |
| `docs/` | Human-facing architecture, configuration, strategy, release, testing docs | No | 修改行为、配置、API、发布流程或背景定位后，同步相关文档 |
| `docs/README.md` | Documentation map and maintained reading order | No | 新增、删除或重命名公开文档时同步 |
| `docs/OPERATIONS.md` | Local runbook, production baseline, smoke checks, troubleshooting | No | 修改启动、部署、安全基线、debug endpoint、Docker/runtime 行为时同步 |
| `docs/strategy/` | Long-form Chinese strategy design material | No | 修改 strategy terminology 或 model-ID-as-strategy design 时，可参考但不要把长文复制进 README |
| `examples/` | Request and integration examples for chat, responses, OpenCode, strategy sketches | No | 修改 route IDs、config schema、request override 字段、Responses compatibility 时 |
| `local/` | Ignored source/archive material from earlier local/cloud packages | No | 默认不要读取或发布；只有用户明确要求追溯来源包时再进入 |
| `dist/` | Ignored build/package output | No | 不手工编辑；由 `make build`、`make package-current`、`make release-snapshot` 生成 |

## On-demand cat protocol

Before editing files under a directory that has a local `AGENTS.md`, read that file first using:

```bash
cat <path>/AGENTS.md
```

If multiple nested `AGENTS.md` files exist on the path to the target file, read them from shallow to deep before editing. Do not assume a subdirectory card was loaded just because the root card was loaded.

## Commands

Use commands that exist in this repository. Do not invent npm, pnpm, cargo, rust, python, or monorepo commands.

| Command | Purpose | Scope | Sandbox notes |
|---|---|---|---|
| `gofmt -l ./*.go` | Check root Go formatting without modifying files | repo root Go files | OK |
| `make fmt` | Format root Go files with `gofmt -w *.go` | repo root Go files | Modifies files |
| `go vet ./...` | Go vet checks | repo | OK |
| `make vet` | Makefile wrapper for `go vet ./...` | repo | OK |
| `go test ./...` | Unit tests | repo | OK; current tests do not require live providers |
| `make test` | Makefile wrapper for `go test ./...` | repo | OK |
| `go test -race -count=1 ./...` | Race-enabled Go tests | repo | Slower; no live providers |
| `make race` | Makefile wrapper for race-enabled Go tests | repo | Slower; no live providers |
| `scripts/check-docs.sh` | Validate docs/examples/workflow repository contracts | repo | Requires `python3`; no network |
| `make check-docs` | Makefile wrapper for docs/examples contract validation | repo | Requires `python3`; no network |
| `make build` | Build `dist/xrouter` with version ldflags | repo | Writes `dist/` |
| `./dist/xrouter -version` | Smoke-check built binary version metadata | repo | Requires `make build` first |
| `scripts/smoke-local.sh` | Start a temporary local gateway and run non-live HTTP smoke checks | repo | Requires `curl` and `python3`; writes temp files only |
| `make smoke` | Build then run the non-live local smoke script | repo | Writes `dist/`; no upstream provider calls |
| `make ci` | Local aggregate gate: docs, vet, tests, race, build, smoke, release snapshot | repo | Slow; writes `dist/`; no GitHub publication |
| `go run . -config config.example.json` | Run local server from example config | repo | Starts a server; upstream calls need provider credentials/network |
| `make run CONFIG=config.local.json` | Run with local config | repo | Requires local ignored config and provider env vars for real upstream calls |
| `make release-snapshot VERSION=v0.0.0-local` | Build local cross-platform archives and checksums | repo | Writes `dist/`; no GitHub publication |
| `docker build -t xrouter:go .` | Build container image | repo | Requires Docker daemon; may need network for base image |

## Global rules

- 产品跨模块验证使用 `make check-product`；需要已缓存的 Go/npm 依赖，安装阶段需要网络。根 `go test ./...` 不包含 `platform/`。
- `make smoke-platform` 启动临时本地 Core、Platform 和 mock provider，不调用真实上游。`make build-console` / `make build-platform-web` 构建含 UI 的本地制品，前端安装需要网络。
- `make smoke-console` 构建含 Console 的 Core 并运行独立模式闭环，不启动 Platform/SQLite；已有 UI 二进制可直接运行 `python3 scripts/smoke-console.py`。不要将根 `go test ./...` 与会删除重建 `node_modules` 的 `npm ci` 并行，Go 包扫描可能撞上目录替换。
- `make smoke-recovery` 重建两个 API 制品，针对脚本自己创建的临时进程执行 SIGKILL/SIGTERM、ACK 网络故障与日志容量演练（macOS/Linux）；不处理现有实例。已有最新二进制可直接运行 `python3 scripts/smoke-recovery.py`，同样由 `make check-product` 覆盖。
- Platform 不复制 Core 的评分、账号调度和 fallback；不能把未完成的 M2/M3 算法标为已实现，状态入口是 `docs/IMPLEMENTATION_STATUS.md`。

- 保持项目定位：XRouter 是自托管 LLM routing control layer，不是“OpenRouter clone / replacement”。
- `model` 字段是策略入口。实现或文档中要区分 public model ID / route ID、internal target ID、upstream provider model。
- `direct_alias` 是信任基线：只做固定 public model ID 到 target/provider/model 的映射，不改写 prompt、messages、tools、tool choice、response format 或 generation parameters。
- `smart_router` 默认是单模型选择器。除非 route config、complexity threshold 或 request override 明确允许，否则不要把 `smart_router` 改成默认多模型回答。
- MoV / MoA 是显式多模型编排路径。新增 flow 时要保证 `isSupportedMoVFlow`、config validation、route materialization、examples 和 docs 同步。
- Race / degradation guard 只能基于可观测信号做工程防护，例如 `finish_reason`、visible output length、usage token telemetry、latency、JSON/tool validity。不要在代码或文档里断言 provider 人为降质或 hidden chain-of-thought 被截断。
- Unknown model passthrough 必须由 `routing.unknown_model_policy` 显式控制。不要根据 model ID 是否包含 `/` 自动推断 OpenAI 或 OpenRouter provider。
- Prefix cache 是 bookkeeping，不是 response cache。只记录 hash、target、provider、last_seen、hit count、cached-token evidence 等；不要保存原始 prompt prefix 或用户内容。
- Request override 只能在 `request_overrides.enabled` 允许时生效；provider API key override 属于敏感路径，改动时必须覆盖 header 和 body 两种输入，避免越权扩散。
- API/debug/metrics auth 规则要保持清晰：配置 `XROUTER_API_KEYS` 或 inline API keys 后，除 `/healthz` 外的 API、debug、metrics endpoint 都要求 bearer token。
- OpenAI compatibility 是 northbound contract，但本仓库不是完整 OpenAI API clone。新增 endpoint 或字段时要在 `docs/OPENAI_COMPATIBILITY.md` 中说明支持边界。
- 新增或修改 config 字段时，同步 `types.go` defaults、`config.go` validation、`config.example.json`、相关 docs、至少一个 focused test 或 example。
- 新增 provider/target behavior 时，优先保持 provider-specific logic 在 `provider.go` 或 config 层，不要把 provider 特例散落到 routing algorithm。
- 新增 route/scoring behavior 时，优先加 focused unit tests；测试不应依赖真实 OpenAI、OpenRouter 或其他外部 provider。
- 面向用户的中文材料可以用中文说明产品定位、策略、背景和 tradeoff；代码标识、JSON key、route kind、flow name、header、env var、CLI command 保持 English。
- README 当前以中文为主，`docs/` 当前以 English 为主；公开入口文档若改成双语，要保持同一事实口径，避免中英文版本出现不同 config 或命令。

## Documentation maintenance

- `docs/README.md` 是文档目录入口；新增、删除、重命名公开文档时必须同步它和 README 的 repository layout / 文档入口段落。
- `docs/OPERATIONS.md` 是运行与部署入口；修改 auth、provider credentials、Docker、debug endpoint、smoke check、release boundary 或生产默认建议时必须同步。
- `docs/CONFIGURATION.md` 是 config schema 入口；新增或修改 config key 时同步 `types.go` defaults、`config.go` validation、`config.example.json`、相关测试和该文档。
- `docs/OPENAI_COMPATIBILITY.md` 是 northbound API contract 入口；新增 endpoint、字段映射、Responses shim 行为或 error/status 语义时必须同步。
- `docs/RELEASING.md` 是 tag-driven release 入口；修改 release artifacts、checksums、GHCR image、workflow trigger 或 packaging layout 前先读 `.github/AGENTS.md`。
- 文档 PR 不应声称真实 provider、Docker、release 或部署验证，除非对应命令确实运行并在 PR 描述里列出。

## Do not

- 不要提交 `.env*`、`config.local.json`、`*.local.json`、provider API keys、真实 bearer token、内部 URL、客户数据或个人信息。
- 不要把 `local/`、`dist/`、构建产物、临时日志、coverage、archive 包加入 Git。
- 不要恢复 Rust / Cargo / dual-language build path；当前正式形态是 Go-only root module。
- 不要把 XRouter 写成会偷偷改 prompt 的黑盒。任何 hidden system、judge prompt、reference prompt 或 aggregator prompt 行为都必须属于明确配置或明确 flow。
- 不要绕过 config validation 来容忍缺失 provider、target、route、MoA aggregator/reference、unsupported MoV flow 或非法 passthrough。
- 不要在没有用户明确确认时创建 tag、触发 GitHub Release、推送 GHCR image、发布生产包或修改 repository 权限。
- 不要手工编辑 `dist/` 下的文件；需要产物时重新运行 Makefile target。
- 不要为了修文档大段复制 `docs/strategy/XROUTER_STRATEGY_DESIGN_FULL.md`；抽取结论即可。

## Validation

完成代码、config、Makefile、Dockerfile、workflow、docs/examples 行为变更后，按风险选择验证。默认闭环：

1. `gofmt -l ./*.go` 应无输出；需要修复时运行 `make fmt`。
2. `scripts/check-docs.sh` 应通过，尤其是 docs/examples/workflow contract 改动。
3. `go test ./...` 或 `make test` 必须通过。
4. `make build` 必须通过。
5. `./dist/xrouter -version` 必须能运行。
6. CI、release、smoke 或 concurrency-sensitive 改动应运行 `go test -race -count=1 ./...` 和 `scripts/smoke-local.sh`。

Scope-specific validation:

- Routing/config/schema changes: run `go test ./...` and add/update focused tests in `router_test.go`, `config_test.go`, `strategy_v3_test.go`, `responses_test.go`, or `race_test.go` as appropriate.
- Docs-only edits: if no behavior changed, at least inspect affected examples/commands for consistency; do not claim runtime validation unless commands were run.
- Release/package changes: read `.github/AGENTS.md`, then run local `scripts/check-docs.sh`, `go test ./...`, `go test -race -count=1 ./...`, `make build`, `./dist/xrouter -version`, and `scripts/smoke-local.sh`. Use `make release-snapshot VERSION=v0.0.0-local` only when archive layout or checksums changed.
- Docker changes: run `docker build -t xrouter:go .` when Docker is available; if Docker is unavailable, state that clearly.
- Live provider behavior: only validate with real upstream calls when user has provided or approved credentials/config for that test; otherwise stop at unit/build validation.

## Notes for future agents

- The background source material says clearly: model ID is now a strategy entrypoint. Preserve that framing in code review, docs, and release notes.
- `config.example.json` is the canonical runnable config. Examples should demonstrate specific route IDs and request override fields, not introduce a second schema.
- Keep northbound OpenAI-compatible paths stable: `/v1/chat/completions`, `/v1/responses`, `/v1/models`, `/healthz`, `/metrics`, `/debug/prefix-cache`.
- If a future task asks to publish, distinguish branch push / PR from tag-driven release. Pushing code to GitHub is not the same as creating a versioned GitHub Release.


## 算法设计接手入口（2026-09-05）

先读 `docs/design/README.md`、`docs/design/09_COMPATIBILITY_MATRIX.md` 与 `docs/design/08_IMPLEMENTATION_PLAN.md`。普通 Git checkout 的复测入口是 `docs/design/10_TESTING_AND_MEASUREMENTS.md` 第 5 节，不依赖被 Git 忽略的 `local/`。只有追溯完整交付包时，才在该包解压后的项目根读取 `local/README_CURRENT.md`；包内脚本可能切换到包内源码，不能用其结果代替当前 checkout 的验证。当前公式与完整目标分开维护，不得删掉旧版目标以迁就未完成代码。Model/Pool 类型存在不等于两阶段选择已接通；map-reduce 名字存在不等于已拆任务。更改公式/激活/失败语义需写明版本和迁移，运行旧版差分与对应回归，不通过自动改 Golden 掩盖差异。

新手册可运行样例在 `examples/design/`；`reference/` 是逐字保留的历史目标，不把其中旧状态当成本次完成情况。算法差分是局部行为对照，不是实际模型质量保证。
