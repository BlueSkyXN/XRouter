# Releasing XRouter

XRouter releases are tag-driven. A release publishes multi-platform binary archives, checksums, and a GHCR container image.

## Local preflight

```bash
test -z "$(gofmt -l ./*.go ./platform/*.go)"
make check-docs
make vet
make test
make race
make build
./dist/xrouter -version
make smoke
# Platform module gates (release preflight runs these too):
cd platform && go vet ./... && go test ./... && go test -race -count=1 ./... && cd ..
make build-platform
./dist/xrouter-platform -version
make check-product
```

Build local release archives for all supported platforms:

```bash
make release-snapshot VERSION=v0.0.0-local
ls dist/packages
```

## Tag release

```bash
git tag -a v0.1.0 -m "XRouter v0.1.0"
git push origin v0.1.0
```

Pushing a `v*` tag runs `.github/workflows/release.yml`.

The release workflow repeats the high-signal preflight before publishing: docs/examples contract checks, format, vet, unit tests, race tests, build/version smoke, and the non-live local HTTP smoke. Publication only starts after those checks pass.

## Manual release

The Release workflow can also be run from GitHub Actions with `workflow_dispatch`. Provide an existing tag name. Manual releases default to draft mode so the generated notes and assets can be reviewed before publication.

## Published assets

The release workflow builds:

```text
xrouter_<tag>_linux_amd64.tar.gz
xrouter_<tag>_linux_arm64.tar.gz
xrouter_<tag>_darwin_amd64.tar.gz
xrouter_<tag>_darwin_arm64.tar.gz
xrouter_<tag>_windows_amd64.zip
SHA256SUMS
```

The workflow and local snapshots both use `make package-current` to create a pair of binaries from the same checkout. The gateway embeds the Console and the platform embeds its own web application. Linux race tests require CGO. Cross-compilation of the shipped binaries uses CGO disabled.

Each archive includes both executables, the configuration example and the operator guides.

```text
xrouter / xrouter.exe
xrouter-platform / xrouter-platform.exe
README.md
LICENSE
config.example.json
docs/
examples/
web/USAGE.md
```

The workflow also publishes:

```text
ghcr.io/blueskyxn/xrouter:<tag>
```

The gateway image is built for `linux/amd64` and `linux/arm64`, includes CA certificates for HTTPS upstream providers, and runs as a non-root user. PR CI builds both `Dockerfile` and `platform/Dockerfile` without pushing. Build the separate Platform image with `make docker-platform`. The release workflow publishes only the gateway image.

## Version metadata

Release binaries embed:

```text
version = git tag
commit  = GitHub SHA
date    = UTC build timestamp
```

Check a binary with:

```bash
xrouter -version
```

## Local snapshot failure behavior

`make release-snapshot` stops at the first failed platform build; it must not print a successful checksum stage after an earlier failure. `make checksum` supports tar-only or zip-only package subsets and fails when no archives exist. Checksums replace their final file only after the entire calculation succeeds.

CI and release jobs use `actions/setup-go` with `go-version: stable` and `check-latest: true`; `go.mod` is the minimum language contract, not a deployment compiler pin. Record the actual `go version` used for every local build. Docker defaults are Go 1.27 / Alpine 3.24 and include Golden fixtures in the build context. No change to these files itself executes remote CI, creates a tag, or publishes a release.
