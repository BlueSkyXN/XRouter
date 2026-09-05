# 00｜XRouter 产品北极星

- 文档状态：Target Design
- 目标版本：`xrouter/v1`
- 当前对照基线：`main@61db4db`

## 1. 一句话定义

> XRouter 是一个自托管、OpenAI-compatible、以 `model ID` 为策略入口的算法型模型路由与多模型调度运行时。

它接收普通模型请求，根据请求特征、模型能力、费用、延迟、可靠性、缓存亲和、当前容量和策略预算，生成并执行一个可解释、可约束的模型计算计划。

```text
OpenAI-style request
        │
        ▼
model ID as strategy entry
        │
        ▼
request analysis + routing evidence
        │
        ▼
single-model or multi-model execution plan
        │
        ▼
budget-aware scheduling
        │
        ▼
provider calls + runtime evidence
```

## 2. XRouter 解决的具体问题

```text
客户端问题
├── 不应理解每个 Provider 的协议、账号和故障差异
├── 不应在每个业务中重复写模型选择逻辑
└── 应只修改 baseURL 和 model 即可接入

模型选择问题
├── 简单任务不应固定消耗最强模型
├── 复杂任务不应因静态模型别名明显降质
├── Tools / Vision / JSON / Context 等能力必须先硬过滤
└── 同一个逻辑模型可能有多个 Provider、账号和区域部署

多模型问题
├── 多模型不是默认路径
├── 高价值或不确定请求需要综合、验证、竞速或升级
├── 每种 Flow 都必须有可计算的调用、并发、费用和内存上限
└── 资源不足时应能选择简化 Plan，而不是盲目放大调用

运行问题
├── Provider 可能限流、超时或出现内容退化
├── 长上下文和多轮请求可能受益于 Prompt Cache 亲和
├── Shadow 和评测不能抢占主流量
└── 所有路由决策必须可解释，才能继续调参
```

## 3. 核心产品能力

```text
XRouter Core
├── OpenAI-compatible Chat / Responses
├── Direct Alias
├── Smart Single-target Router
├── Model / Deployment Two-stage Routing
├── Rule / Semantic / Judge Routing Evidence
├── Prefix Cache Affinity / Sticky Routing
├── Correlation-aware Fallback
├── Multi-model Activation
├── Ten Named MoV Flows
├── Race / Degradation Guards
├── Typed Execution Plan
├── Budget-aware Scheduler
├── Provider Adapters
└── Decision / Attempt / Evaluation Events

XRouter Panel
├── Model Resources
├── Route / Policy / Flow
├── Samples / Rules / Prompts
├── Plan / Preview
├── Runtime Revision Publish / Rollback
└── Decision / Attempt View

xrouter CLI
├── serve
├── validate
├── plan
├── preview
├── runtime apply/status/rollback
├── config migrate/diff
└── samples build/import/export
```

## 4. 必须保留的原始观点

| 原始观点 | 目标架构中的固定表达 |
|---|---|
| `model` 不只是模型名，也是策略入口 | Route Resolver |
| Direct 是可信基线 | Direct Fast Path，不改 prompt |
| Smart Router 默认只调用一个模型 | Smart Single-target Policy |
| 多模型是显式或条件升级 | Multi-model Activation |
| Prompt Cache 价值可用于路由 | Prefix Cache Affinity |
| Judge 只做路由或答案判断 | Router Judge / Answer Judge 分开 |
| Reasoning 边界是可观测风险信号 | Versioned Response Guard |
| 多模型算法必须可配置 | Named Flow + Typed Plan |
| 所有算法参数可调 | Versioned Profiles |
| 路由必须可解释 | Decision Trace + Golden Case |

## 5. 产品边界

### 5.1 明确要做

```text
要做
├── 模型计算策略控制
├── 模型与部署选择
├── 请求级能力判断
├── 多模型算法编排
├── 资源预算和容量调度
├── 配置版本与运行时发布
├── 最小算法控制面
└── 运行证据输出
```

### 5.2 首个正式版本不做

```text
不做
├── OpenRouter 模型市场替代
├── 完整 OpenAI API 克隆
├── 通用 Agent Runtime
├── 任意 DAG 工作流平台
├── 用户组织、部门、席位、SSO
├── 多租户计费结算
├── Redis / Kafka / ClickHouse 前置依赖
├── Kubernetes Operator
├── 动态 Wasm 插件市场
├── 自动在线学习和自动改权重
└── 独立 Lab 产品
```

### 5.3 边界解释

- XRouter 可以编排模型，但不负责执行客户端工具。
- `dual_path_tool_acting` 只规定唯一 Tool-call Owner，不在 Core 内执行外部工具。
- XRouter 可以输出评测数据，但首版不成为完整可观测平台。
- Panel 是可选控制面，不得成为 `/v1` 请求依赖。
- Core 必须仅凭 Runtime Manifest、YAML 和环境变量独立运行。

## 6. 成功标准

### 6.1 使用者视角

```text
使用者只需
├── 修改 baseURL
├── 选择真实模型 ID 或 XRouter 虚拟 model ID
└── 按需传少量允许的 xrouter controls
```

### 6.2 算法视角

```text
每次决策能够回答
├── 为什么匹配这个 Route
├── 哪些 Target 被硬过滤
├── 每个候选的分项分数
├── 为什么运行或不运行 Probe
├── 为什么激活或不激活 MoV
├── 最大调用数、并发、费用和内存
├── 为什么选择这个具体 Deployment
└── 为什么发生 Fallback / Race / Escalation
```

### 6.3 运行视角

```text
必须成立
├── plan 模式零外部调用
├── Panel 停止不影响 Core
├── 所有 Provider 调用经过 Scheduler
├── 每个 Plan 都有静态上界
├── Client Cancel 能取消不再需要的前台调用
├── Shadow 容量不足时可丢弃
├── Runtime 更新原子切换
└── 当前配置修订可从事件中追溯
```

## 7. 最终产品表达

```text
XRouter 不是“把请求转发到更多模型”。

XRouter 是：
把一个普通模型请求，转换成一个经过分析、选择、预算和调度的模型计算计划。
```
