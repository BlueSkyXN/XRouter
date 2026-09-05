# Testing and CI

## Local checks

From the repository root:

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

Equivalent explicit commands:

```bash
gofmt -w *.go
scripts/check-docs.sh
go vet ./...
go test ./...
go test -race -count=1 ./...
make build
./dist/xrouter -version
scripts/smoke-local.sh
```

## Test coverage

The Go test suite covers:

- Responses API to Chat Completions shim conversion
- Chat Completions to Responses-shaped wrapping
- request controls and request-level overrides
- request override routing-target list bounds
- direct alias behavior with no prompt rewrite
- exact vs prefix model ID dispatch
- unknown model reject and explicit OpenAI/OpenRouter passthrough policy
- smart-router hard-filter failure when no candidate supports required capabilities
- streaming non-retryable upstream errors without appended XRouter error bodies
- request body size limit
- metrics endpoint authentication when API keys are configured
- startup config validation for target references and passthrough routes
- Responses shim preservation of Chat Completions tool calls
- prefix-cache bookkeeping influence on smart-router ordering
- `prefix_cache.update_from_usage=false` disabling telemetry-driven updates
- MoV route materialization
- auto route conditional MoA escalation
- request bypass target override
- race boundary formula
- boundary-aware race selection
- race plan expansion with reasoning effort ladders

## Scripted checks

`scripts/check-docs.sh` is the repository contract check for documentation and examples. It verifies:

- required docs, workflow, example, and script entrypoints exist
- tracked scripts are executable
- `config.example.json` and all `examples/*.json` parse as JSON
- top-level README and `docs/*.md` relative links resolve inside the repository
- README keeps the maintained docs entrypoints visible
- CI and release workflows keep docs, smoke, race, and package gates wired
- release/build paths do not package ignored `local/` material

`scripts/smoke-local.sh` is a non-live HTTP smoke test. It builds `dist/xrouter` if needed, writes a temporary config on a free localhost port, enables a temporary `smoke-key`, starts the gateway, and checks:

- `GET /healthz`
- unauthenticated `GET /v1/models` returns `401`
- authenticated `GET /v1/models` lists expected IDs
- `POST /v1/chat/completions` with `examples/chat.smart-router-dry-run.json`
- unknown model rejection under `routing.unknown_model_policy=reject`
- authenticated `GET /debug/prefix-cache` when temporary debug mode is enabled

The smoke script does not require provider keys and does not call upstream providers.

## GitHub Actions

The workflow is:

```text
.github/workflows/ci.yml
```

It runs a Go job:

```text
checkout
setup-go from go.mod
gofmt check
go vet ./...
go test ./...
make build
./dist/xrouter -version
upload dist/xrouter as xrouter-linux-amd64
```

It also runs these independent gates:

```text
GitHub Actions / actionlint
Docs / examples contract
Go / race tests
Local / non-live smoke
Release snapshot / packages
Docker / build
```

The Docker build job runs after the Go build job:

```text
checkout
setup-qemu
setup-buildx
docker buildx build for linux/amd64 and linux/arm64 without pushing
```

There is no Rust job and no Cargo toolchain dependency.

## Release workflow

The release workflow is:

```text
.github/workflows/release.yml
```

It runs for `v*` tags and manual dispatch against an existing tag. It:

- verifies docs/examples contracts
- verifies format, vet, and tests
- runs race tests
- builds the binary, checks version metadata, and runs the non-live smoke test
- builds archives for linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, and windows/amd64
- publishes SHA256SUMS
- creates or updates the GitHub Release
- publishes a multi-platform GHCR image tagged with the release tag

See `docs/RELEASING.md` for the operator flow.

## Recommended release checks

Before tagging a release:

```bash
make clean
make fmt
make check-docs
make vet
make test
make race
make build
./dist/xrouter -version
make smoke
make release-snapshot VERSION=v0.0.0-local
```

Then run a dry-run route check:

```bash
curl http://127.0.0.1:8080/v1/chat/completions \
  -H 'content-type: application/json' \
  -d @examples/chat.smart-router-dry-run.json
```

After a real request, inspect prefix-cache state only when `server.debug=true`:

```bash
curl http://127.0.0.1:8080/debug/prefix-cache
```

## Docker check

```bash
docker build -t xrouter:go .
docker run --rm -p 8080:8080 xrouter:go
```

## Regression suite and fixture behavior

The `review_*_test.go` files cover previously untested runtime restart/rollback, persistence failure, stale revision conflict, immutable request/auth state under concurrent apply, non-retryable fallback, preview side effects, scheduler counters, real HTTP account/target concurrency, stream cancellation, selected Judge targets, response framing, runtime CLI HTTP calls, Responses tools/schema/history, self-consistency voting, MoA partial failure and target-specific TPM bounds. They use local fake upstreams and do not call real providers.

Golden tests are compare-only by default. Missing or changed expected files fail the test; a normal test run must not rewrite them. Deliberate updates require `UPDATE_GOLDEN=1` and review of the specific fixture diff. The auto-plan fixture now counts all four possible attempts in its sample candidate set instead of just the initial attempt. This is a core-call upper bound, not a promise to execute all four.

For repeated concurrency checks:

```bash
go test -race -count=3 -shuffle=on ./...
go test -coverprofile=/tmp/xrouter-coverage.out ./...
```

CI uses the maintained `stable` Go toolchain, while `go.mod` states the minimum language version. Docker copies `tests/` so compare-only fixtures are available during image builds. A source-tree run or a Docker-context simulation is not the same as a successful Docker image build; record separately which commands were actually run.


## Algorithm non-regression and documented routes

`algorithm_parity_test.go` covers static/live feature and score agreement, Responses Judge input and duplicate cascade primary attempts. `design_examples_test.go` loads `examples/design/config.mock.json` and plans/executes all sixteen teaching routes against a local HTTP provider. This checks the existing flow implementations, not completion of every full target contract.

`scripts/check-docs.sh` includes nested design/example checks and `scripts/check-design-docs.py` checks preserved reference bytes and the capability map. The separate `scripts/compare-legacy-algorithms.py` runs matching probes against local Git revisions or the retained v5 source tree; it requires that history/tree to be present and is not silently assumed to run on a shallow CI checkout. See [comparison scope and results](design/10_TESTING_AND_MEASUREMENTS.md).

编译后可额外运行 `python3 scripts/smoke-design.py`，使用独立 Python 模拟服务执行全部教学 HTTP 样例；该命令不调用真实模型。离线 HTML 的生成依赖单独列在 `scripts/requirements-docs.txt`，不作为 Go 构建依赖。
