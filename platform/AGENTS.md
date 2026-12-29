# Platform 开发卡片

本目录是独立 Go module，负责用户、授权、模型服务、薄推理入口和 SQLite 用量归集。
修改前读 `server.go`、`store.go`、`core.go` 及对应测试；不导入根目录 Core 的算法实现。

## 不变量

- 平台入口只绑定获准服务，不评分、不选账号、不自动重试已派发的推理。
- 团队、项目、应用、Key 的启停与授权必须在后端执行；用户 API 不返回密码摘要或完整已存 Key。
- 上游凭据明文只交给 Core SecretStore，SQLite 仅保存引用；管理 cookie 使用 HttpOnly/SameSite。
- 归集去重和游标推进必须在同一事务，提交后才能确认 Core；未知 usage 不是零。
- schema 改动需要明确 migration 和旧库回归，不能仅修改 CREATE TABLE IF NOT EXISTS。

## 验证

本目录执行 `go test ./...`、`go test -race -count=1 ./...`、`go vet ./...`；依赖首次下载需要网络，测试只使用临时 SQLite 与本地 mock。
根目录 `make smoke-platform` 验证真实二进制的跨模块闭环。打包 UI 使用根 `make build-platform-web`。
