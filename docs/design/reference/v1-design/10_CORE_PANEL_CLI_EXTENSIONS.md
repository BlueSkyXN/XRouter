# 10｜Core、Panel、CLI 与 Extensions 边界

- 文档状态：Target Product Architecture
- 目标版本：`xrouter/v1`

## 1. 最终组件

```text
XRouter
├── Core
├── Panel
├── CLI
├── Runtime Contracts
└── Typed Extensions
```

不是：

```text
Core + Panel + Lab + Worker + Operator + Plugin Market
```

首版部署仅需两个制品：

```text
xrouter
xrouter-panel
```

## 2. XRouter Core

### 2.1 定位

Core 是真实模型请求数据面，也是唯一算法解释器。

```text
Core
├── Public OpenAI-compatible API
├── Algorithm Kernel
├── Scheduler
├── Plan Executor
├── Deployment Scheduler
├── Provider Adapters
├── Runtime State
├── Admin API
└── Event Output
```

### 2.2 独立运行

Core 必须支持：

```bash
xrouter serve -c config/xrouter.yaml
```

没有 Panel 时：

```text
├── YAML 提供 Runtime Manifest
├── CLI 校验和预览
├── JSONL / Prometheus 输出事件
└── 全部路由和 MoV 功能可用
```

### 2.3 Core 不负责

```text
├── 用户组织和部门管理
├── 企业席位
├── SSO / LDAP
├── 费用结算
├── Prompt 市场
├── 通用 Agent 工具执行
└── 任意工作流编辑器
```

## 3. XRouter Panel

### 3.1 定位

Panel 是最小算法控制面，不是 Core 的运行依赖。

```text
Panel
├── Control Plane API
├── Embedded Web UI
├── SQLite
├── Runtime Revision Store
├── Sample / Prompt Store
├── Internal Job Runner
└── Event View
```

### 3.2 Panel MVP 页面

```text
1. 概览
├── Active Runtime Revision
├── Core 状态
├── 请求与调用并发
├── Provider / Target 健康
└── 最近发布

2. 模型资源
├── Provider
├── Model
├── Target
└── Pool

3. 路由算法
├── Route
├── Feature Profile
├── Scoring Profile
├── Smart Policy
├── Activation Profile
├── Acceptance / Guard
└── Flow

4. 样本与 Prompt
├── Semantic Samples
├── Feature Rules
├── Router Judge Prompt
├── Verifier Prompt
└── Reducer Prompt

5. 预览与发布
├── Validate
├── Plan
├── Preview
├── Runtime Diff
├── Publish
└── Rollback

6. 运行查看
├── Decision
├── Plan
├── Attempt
├── Evaluation
└── Provider Status
```

### 3.3 Panel 不得复制算法

```text
错误做法
└── 前端或 Panel 后端重新实现候选评分

正确做法
└── Panel 调用 Core Validate / Plan / Preview
```

Core 是唯一算法语义来源。

### 3.4 Panel 不进入数据面

```text
Client → Core → Provider
```

不得变成：

```text
Client → Panel → Core → Provider
```

Panel 停止、重启或升级不得影响 `/v1` 流量。

### 3.5 Panel 存储

首版 SQLite 足够：

```text
├── Drafts
├── Runtime Revisions
├── Resource Catalog
├── Policies / Flows
├── Samples / Prompts
├── Jobs
└── Recent Events
```

不引入 PostgreSQL 作为 Core 前置依赖。

## 4. CLI

### 4.1 定位

CLI 是一等管理入口，与 Panel 使用相同 Runtime Contract 和 Admin API。

首版不单独发布 `xrouterctl`，全部位于 `xrouter` 二进制：

```text
xrouter
├── serve
├── validate
├── plan
├── preview
├── doctor
├── version
├── config
├── runtime
└── samples
```

### 4.2 命令标准

```bash
xrouter serve -c config/xrouter.yaml

xrouter validate -c config/xrouter.yaml

xrouter plan \
  -c config/xrouter.yaml \
  -r examples/request.json

xrouter preview \
  --endpoint http://127.0.0.1:8081 \
  -r examples/request.json

xrouter runtime apply \
  --endpoint http://127.0.0.1:8081 \
  -f runtime.yaml

xrouter runtime status \
  --endpoint http://127.0.0.1:8081

xrouter config migrate \
  --from config.example.json \
  --to xrouter.yaml
```

### 4.3 Local 与 Remote

```text
Local Mode
└── 直接调用同一个 Core Kernel 包

Remote Mode
└── 调用 Core Admin API
```

禁止为 CLI 单独实现简化版 Planner。

## 5. Control Plane

Panel 不是 Control Plane 全部。

```text
Control Plane
├── Runtime Manifest
├── Admin API
├── Runtime Revisions
├── Panel
├── CLI
└── Automation / IaC Client
```

Panel 和 CLI 只是两个入口。

## 6. Typed Extensions

### 6.1 首版扩展点

```text
ProviderAdapter
RoutingProbe
ResponseGuard
EventSink
FlowCompiler
```

### 6.2 静态注册

首版全部静态编译进 Core：

```go
registry.RegisterProvider(...)
registry.RegisterProbe(...)
registry.RegisterGuard(...)
registry.RegisterSink(...)
registry.RegisterFlow(...)
```

优点：

```text
├── 可在编译期和启动期验证
├── 不引入任意代码加载
├── 便于计算 Flow 上界
├── 便于统一测试
└── 单二进制部署保持简单
```

### 6.3 ProviderAdapter

负责：

```text
├── Request Build
├── Protocol Translation
├── Streaming Parse
├── Usage Normalize
├── Error Classification
└── Capability Declaration
```

Provider Adapter 直接影响兼容性，不开放为未经验证的运行时插件。

### 6.4 RoutingProbe

首版：

```text
Semantic Probe
Router Judge
```

未来可以增加：

```text
Rule Service Probe
External Metadata Probe
```

Probe 必须返回结构化 Evidence，并允许 Abstain。

### 6.5 ResponseGuard

最适合未来外部扩展：

```text
JSON Guard
Tool Call Guard
Provider Anomaly Guard
Domain-specific Output Guard
```

首版仍静态注册。

### 6.6 EventSink

首版内置：

```text
slog
JSONL
Memory Ring Buffer
HTTP to Panel
Prometheus Aggregate
```

EventSink 不得阻塞主请求。

### 6.7 FlowCompiler

所有公开 Flow 由 Core 内置。原因：

```text
Flow 决定
├── 调用数
├── 并发
├── 费用
├── 中间结果
├── 工具所有权
└── 失败语义
```

第三方任意 Flow 会破坏 Scheduler 上界，因此首版不外部插件化。

## 7. 暂缓的组件

### 7.1 Lab

暂缓原因：

```text
├── Runtime Contract 尚未稳定
├── Decision / Attempt 数据尚未积累
├── 当前先需要可靠 Core 和 Panel
└── 基础 samples build / plan / preview 可由 CLI 提供
```

### 7.2 Worker

Panel 内部有界 Job Runner 先承担：

```text
样本向量构建
批量导入
Runtime 编译
事件清理
```

只有任务规模明显增长时再拆 `xrouter-worker`。

### 7.3 Operator / Agent

单 Panel 管理多区域 Core、Kubernetes 自动化等需求出现后再建设。

### 7.4 Dynamic Plugin Runtime

不在 v1 实现：

```text
Go .so
任意脚本
Wasm 热加载
Plugin Marketplace
```

## 8. Monorepo 结构

```text
cmd/
├── xrouter/
└── xrouter-panel/

internal/
├── contract/
├── core/
├── controlplane/
└── cli/

extensions/builtin/
web/panel/
schema/
config/
algorithms/
examples/
docs/
tests/
```

代码同仓，制品分开；避免过早拆多仓库。

## 9. 部署形态

### 9.1 Core-only

```text
Client → Core → Providers
          │
          ├── YAML
          ├── CLI
          └── JSONL / Prometheus
```

### 9.2 Core + Panel

```text
Browser → Panel → Runtime Manifest → Core → Providers
                         ▲             │
                         └── Events ───┘
```

### 9.3 未来多 Core

```text
Panel
├── Core US
├── Core EU
└── Core Local
```

多 Core 分发不属于 v1 前置条件。

## 10. 组件验收

```text
Core
├── 无 Panel 可启动
├── 所有算法可用
└── 所有上游调用经过 Scheduler

Panel
├── 停止不影响 Core
├── 不复制算法
└── Publish 只发布完整 Runtime Manifest

CLI
├── 本地和远程共用 Contract
├── plan 零外部调用
└── 可完成 Core 的必要管理

Extensions
├── 类型明确
├── 静态注册
└── 不绕过 Scheduler / Event / Error Contract
```
