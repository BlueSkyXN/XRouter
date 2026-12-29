# XRouter

XRouter 是一个自托管、OpenAI-compatible 的 LLM 路由控制层，当前正式实现是单一 Go gateway。

本仓库正在增量实现独立的 Go/SQLite Platform 与 React Console。已验证本地基础闭环，完整两阶段算法和企业产品功能尚未交付；参见 [实施状态](docs/IMPLEMENTATION_STATUS.md)。以下单 module/单制品说明指 Core，不包含新增的可选 Platform。

它的目标不是做一个 OpenRouter 替代品，而是在你自己的基础设施里提供可审计、可配置、可发布的模型路由控制面。XRouter 把请求里的 `model` 字段视为策略入口，不只是上游模型名：同一个 OpenAI-style client 可以继续调用 `/v1/chat/completions` 或 `/v1/responses`，由 XRouter 在后端执行 direct alias、smart router、MoV / MoA、race / degradation guard、prefix-cache bookkeeping、explicit passthrough 等策略。

本仓库是早期 dual-language / local package 的 Go-only 正式化版本。可部署单元明确收敛为：

- 一个 Go module：`github.com/BlueSkyXN/XRouter`
- 一个 Docker image
- 一个 `xrouter` binary
- 一套 GitHub Actions CI / release packaging workflow

## 算法设计与当前实现

**先读 [中文算法与实现手册](docs/design/README.md)**：明确区分当前实现、完整目标和未完成项，并提供十类 MoV、四类 Race 的逐步说明、模拟示例及旧版对照。当前 Auto 仍主要按 Target 评分，不是完整的 Model→Pool→Target 两阶段选择；`map_reduce_specialists_v1` 仍复用并行汇总。完整旧目标继续保留，不把现有简化实现改写成最终设计。

## XRouter 做什么

XRouter 让客户端继续使用 OpenAI-compatible API，同时把 model ID 映射到可配置策略：

- `direct_alias`：固定 public model ID 到 upstream target 的映射，不改 prompt、messages、tools、tool choice、response format 或 generation parameters。
- `smart_router`：单目标自动路由，支持 hard filters、weighted scoring、prefix-cache bookkeeping、sticky sessions、keyword rules、可选 judge-router signal。
- `moa` / `mov`：显式多模型编排，包括 parallel synthesize、judge select、verify-then-escalate、cascade budget、shadow evaluation、race strategies。
- `race`：面向退化防护的多尝试选择，包括 boundary-aware reasoning-token detection 和 output-volume racing。
- `passthrough`：只在显式 unknown model policy 允许时，把未知 model ID 转发到指定 provider。

## 不是什么

- 不是 OpenRouter clone，也不根据 model ID 的字符串形状自动选择上游。
- 不是 prompt rewriting 黑盒；任何 hidden system、judge prompt、aggregator prompt 都必须来自明确配置或明确 flow。
- 不是完整 OpenAI API clone；它保持常用 northbound path 兼容，同时在文档里明确支持边界。
- 不是 response cache；prefix cache 只做 bookkeeping，不保存原始 prompt prefix 或用户内容。

## API surface

```text
POST /v1/chat/completions
POST /v1/responses
GET  /v1/models
GET  /healthz
GET  /metrics
GET  /debug/prefix-cache   # only when server.debug=true
```

当配置了 `XROUTER_API_KEYS` 或 inline API keys 后，除 `/healthz` 外，API、已启用的 debug、metrics endpoint 都要求：

```text
Authorization: Bearer <xrouter-api-key>
```

Provider credentials 应优先通过环境变量注入，例如 `OPENAI_API_KEY`、`OPENROUTER_API_KEY`，不要提交到 Git。

## Repository layout

```text
.
├── *.go                         # Go-only gateway implementation
├── *_test.go                    # focused unit tests
├── config.example.json           # canonical runnable strategy/provider config
├── Dockerfile
├── Makefile
├── AGENTS.md                     # 中文 Codex repo-local capability/router
├── platform/                     # independent Go/SQLite governance module
├── web/                          # React Platform / Console source
├── scripts/
│   ├── check-docs.sh              # docs/examples/workflow contract checks
│   ├── smoke-local.sh             # non-live local HTTP smoke test
│   ├── smoke-console.py           # standalone Core + Console binary smoke
│   ├── smoke-platform.py          # Core + Platform binary integration smoke
│   └── smoke-recovery.py          # disposable process crash / ACK / drain checks
├── .github/
│   ├── AGENTS.md                 # CI/release/GHCR guardrail
│   └── workflows/
│       ├── ci.yml                # lint/test/race/smoke/package/Docker workflow
│       └── release.yml           # tag/manual release packaging workflow
├── docs/
│   ├── README.md
│   ├── design/                 # 中文手册、83项对照、原设计参考
│   ├── BACKGROUND.md
│   ├── ARCHITECTURE.md
│   ├── CONFIGURATION.md
│   ├── OPERATIONS.md
│   ├── RELEASING.md
│   ├── STRATEGIES.md
│   ├── DEGRADATION_GUARD_AND_RACE.md
│   ├── GO_ONLY_MIGRATION.md
│   ├── OPENAI_COMPATIBILITY.md
│   ├── PRODUCT_DESIGN.md
│   └── TESTING_AND_CI.md
└── examples/
    ├── chat.direct-alias.json
    ├── chat.smart-router-dry-run.json
    ├── chat.race.boundary-guard.json
    └── ...
```

`local/` 是早期云端/本地包和过程材料的归档目录，默认不发布；`dist/` 是构建产物目录，默认由 Makefile 生成。

## 文档入口

- [Platform 与 Console](docs/PLATFORM.md)：当前闭环、配置和构建。
- [开发实施状态](docs/IMPLEMENTATION_STATUS.md)：M0–M5 实际进度与未完成项。

- `docs/README.md`：文档地图、阅读顺序和文档维护规则。
- `docs/PERFORMANCE.md`：代码瘦身、性能前后对比和复测方法；不改变既有算法目标。
- `docs/OPERATIONS.md`：本地启动、生产部署基线、smoke checks、日志和排障。
- `docs/CONFIGURATION.md`：配置 schema、route kind、provider/target、request override。
- `docs/OPENAI_COMPATIBILITY.md`：OpenAI-compatible API 支持边界。
- `docs/RELEASING.md`：tag-driven release、GitHub Release assets、GHCR 发布边界。

## 快速启动

```bash
cp config.example.json config.local.json

export OPENAI_API_KEY=sk-...
export OPENROUTER_API_KEY=sk-or-...

# 使用新的 CLI 命令启动
./dist/xrouter serve -config config.local.json

# 或使用 Makefile
make run CONFIG=config.local.json
```

等价的直接命令：

```bash
go run . serve -config config.local.json
```

默认监听地址来自配置文件。真实 upstream 调用需要相应 provider key；dry-run 示例不需要真实调用 provider。

## CLI 命令

XRouter 提供以下 CLI 子命令（`plan`/`preview` 为静态分析，`doctor` 检查本地配置）：

```bash
xrouter serve -config config.example.json    # 启动服务器
xrouter validate -config config.example.json # 验证配置
xrouter plan -model xrouter/auto             # 生成执行计划
xrouter preview -model xrouter/auto          # 预览执行计划
xrouter doctor                               # 系统健康检查
xrouter runtime status                       # 查询运行中的 Admin API
xrouter version                              # 版本信息
xrouter help                                 # 帮助
```

向后兼容的旧用法：

```bash
xrouter -config config.example.json  # 等同于 xrouter serve
xrouter -version                     # 等同于 xrouter version
```

## 运行中配置管理

Admin 默认关闭；在本地启动配置中设置 `admin.enabled=true`，并给服务器设置 `XROUTER_ADMIN_API_KEYS`。CLI 使用 `XROUTER_ADMIN_KEY` 中的一个 Admin token，不使用数据 API token。

```bash
export XROUTER_ADMIN_URL=http://127.0.0.1:8081
# 设置 XROUTER_ADMIN_KEY 为运行中服务已配置的一个 Admin token，再执行：
./dist/xrouter runtime status
./dist/xrouter runtime apply -config config.local.json -expected-revision rev_<active-id>
./dist/xrouter runtime export -output runtime-export.local.json
./dist/xrouter runtime rollback -expected-revision rev_<active-id>
```

`rev_<active-id>` 要替换为 status 返回的当前版本号，不要直接复制占位符。CLI 将完整启动配置中的 `server`/`admin` 段排除后提交；监听地址和 Admin 设置仍需修改启动文件并重启。`server.state_dir` 非空才启用跨重启恢复，持久化配置应通过环境变量引用凭据。详细格式和迁移步骤见 `docs/CONFIGURATION.md` 与 `docs/OPERATIONS.md`。

## 六层资源模型

XRouter v1 采用六层资源模型：

```text
Provider        厂商/协议族 + Adapter 能力（不含凭据）
UpstreamAccount 具体账号 + BaseURL + CredentialRef + Priority + Capacity
Model           逻辑能力与质量画像（与账号无关）
Target          Model 在 Account 上的可执行绑定
Pool            Model Pool / Deployment Pool
Route           客户端可见 model ID 的策略入口
```

当前可执行路径是 `Route → Target → Account`：Target 明确绑定 Account，实际请求受到账号、Target 和全局并发限制；失败账号具有冷却恢复行为。配置编译为不可变 Snapshot，支持应用、重启恢复和回滚。

`Pool` 与 `failure_domain` 已有配置模型，但尚未形成可执行的 Pool 选择或跨故障域分散调度；不要把它们当作已完成的自动多账号故障转移功能。需要备用账号时，先定义不同账号的 Target，并在 Route 中明确配置 fallback/candidates。

## 测试和构建

```bash
make fmt
make check-docs
make vet
make test
make race
make build
./dist/xrouter -version
make smoke
```

构建后的本机 binary 位于：

```text
dist/xrouter
```

## Docker

```bash
docker build -t xrouter:go .
docker run --rm -p 8080:8080 \
  -e OPENAI_API_KEY=$OPENAI_API_KEY \
  -e OPENROUTER_API_KEY=$OPENROUTER_API_KEY \
  xrouter:go
```

The image defaults to `/app/config.example.json`. To use a mounted config, pass normal CLI args after the image name:

```bash
docker run --rm -p 8080:8080 \
  -v "$PWD/config.local.json:/app/config.local.json:ro" \
  -e XROUTER_API_KEYS=$XROUTER_API_KEYS \
  -e OPENAI_API_KEY=$OPENAI_API_KEY \
  -e OPENROUTER_API_KEY=$OPENROUTER_API_KEY \
  xrouter:go -config /app/config.local.json
```

## 生产部署安全基线

`config.example.json` 用于本地可运行示例，并默认关闭 provider key request override。共享或公开部署时，应设置 XRouter 自己的 API key，并把 provider key 放在环境变量中；如果运行时已经加载 provider key 但没有加载 XRouter API key，启动日志会给出 WARNING：

```bash
export XROUTER_API_KEYS=team-key-1,team-key-2
export OPENAI_API_KEY=sk-...
export OPENROUTER_API_KEY=sk-or-...
```

请求侧使用：

```text
Authorization: Bearer team-key-1
```

不要提交 `.env*`、`config.local.json`、`*.local.json`、真实 token、内部 URL、客户数据或个人信息。

如果对不完全可信的调用方开放 request overrides，请保留 `max_routing_targets`、`max_shadow_targets` 和 `max_listener_targets` 这类上界；共享托管场景应保持 `allow_provider_key_override=false`，只使用服务端 provider credentials。

## GitHub Actions

`.github/workflows/ci.yml` 在 push / PR 上执行：

```text
actionlint for workflow syntax and shell issues
scripts/check-docs.sh for docs/examples/workflow contract checks
gofmt check, go vet ./..., go test ./...
go test -race -count=1 ./...
make build and ./dist/xrouter -version
scripts/smoke-local.sh non-live HTTP smoke
make release-snapshot VERSION=v0.0.0-ci
Docker buildx for linux/amd64 and linux/arm64 without pushing
upload binary and release snapshot artifacts
```

`.github/workflows/release.yml` 在 `v*` tag 或手动 dispatch 时执行 release packaging：

```text
docs/examples contract, vet, unit tests, race tests
build/version smoke and non-live local smoke
linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64 archives
SHA256SUMS
GitHub Release assets
ghcr.io/blueskyxn/xrouter:<tag>
```

注意：普通分支 push / PR 不会创建 tag，不会触发 GitHub Release，也不会发布 GHCR image。

## 基础示例

Direct alias：

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'content-type: application/json' \
  -d @examples/chat.direct-alias.json
```

Smart router dry-run：

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'content-type: application/json' \
  -d @examples/chat.smart-router-dry-run.json
```

Boundary-aware race：

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'content-type: application/json' \
  -d @examples/chat.race.boundary-guard.json
```

Responses shim / passthrough：

```bash
curl http://127.0.0.1:8080/v1/responses \
  -H 'content-type: application/json' \
  -d @examples/responses.smart-router.json
```

## 配置模型

请求里的 `model` 字段按策略 key 处理：

```text
request.model
  -> exact route match
  -> prefix route match
  -> configured target ID
  -> default route
  -> unknown model policy
  -> direct / smart_router / mov / moa / passthrough executor
```

Unknown model passthrough 必须显式配置：

- `reject`：拒绝未知 model ID。
- `passthrough_openai`：转发到配置里的 `openai` provider。
- `passthrough_openrouter`：转发到配置里的 `openrouter` provider。

model name 是否包含 `/` 不会覆盖这个 policy。

Canonical runnable config 是 `config.example.json`。启用 request-level overrides 后，客户端可以在 `xrouter` 字段中传入路由目标、dry-run、explain、prefix hint、judge 等控制信息：

```json
{
  "model": "xrouter/auto",
  "messages": [{"role": "user", "content": "Debug this Go concurrency issue."}],
  "xrouter": {
    "objective": "quality",
    "candidates": ["openai-smart", "or-sonnet"],
    "dry_run": true,
    "explain": true,
    "cache_prefix_hint": "repo:acme/backend:main",
    "judge_enabled": true
  }
}
```

## 本地检查

本项目为 root Go module。以下是可运行的本地检查命令，不代表每次提交都执行过所有环境测试；本轮范围见 `docs/PERFORMANCE.md`，交接包的实际结果见 `local/README_CURRENT.md`：

```text
gofmt -l ./*.go
scripts/check-docs.sh
make vet
go test ./...
go test -race -count=1 ./...
make release-snapshot VERSION=v0.0.0-local
make build
./dist/xrouter -version
scripts/smoke-local.sh
git diff --check
```

详见 `docs/GO_ONLY_MIGRATION.md`、`docs/TESTING_AND_CI.md` 和 `docs/RELEASING.md`。
