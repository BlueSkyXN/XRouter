# 06｜配置编译与预计算标准

- 文档状态：Normative Runtime Compilation Specification
- 目标版本：`xrouter/v1`

## 1. 结论

XRouter 的算法标准化不能只写公式，还必须明确哪些内容提前计算、哪些内容在请求中计算、哪些内容需要外部 Probe、哪些内容在请求结束后更新。

标准四阶段：

```text
Authoring
→ Compile / Precompute
→ Request-time Planning
→ Post-execution Update
```

```text
越稳定、越昂贵、越能复用的内容
└── 尽量在 Compile 阶段完成

与当前请求和动态状态直接相关的内容
└── 在 Request-time 计算

需要模型或 Embedding 的内容
└── 作为 Probe Node 执行
```

## 2. 输入与输出

### 2.1 输入

```text
Runtime Manifest
├── Providers
├── Models
├── Targets
├── Pools
├── Routes
├── Feature Profiles
├── Scoring Profiles
├── Smart Policies
├── Activation Profiles
├── Acceptance Profiles
├── Flows
├── Scheduler Limits
├── Samples
└── Prompts
```

### 2.2 编译输出

```text
RuntimeSnapshot
├── Revision Metadata
├── Provider Registry
├── Model Registry
├── Target Registry
├── Pool Registry
├── Route Index
├── Compiled Profiles
├── Compiled Rules
├── Semantic Index
├── Compiled Flows
├── Static Plan Bounds
├── Failure-domain Matrix
├── Prompt Digests
└── Diagnostics
```

## 3. 配置编译阶段

```text
Decode
→ Canonicalize
→ Validate
→ Resolve References
→ Detect Cycles / Conflicts
→ Normalize Parameters
→ Precompute Indexes
→ Compute Static Bounds
→ Hash Revision
→ Publish Snapshot
```

### 3.1 Strict Decode

必须拒绝：

```text
unknown field
duplicate key
invalid enum
invalid duration
invalid byte size
NaN / Infinity
negative limit
empty required ID
```

YAML 和 JSON 必须映射到同一内部结构，不维护两套语义。

### 3.2 Canonicalize

标准化：

```text
├── ID 去首尾空白
├── Enum 转小写标准值
├── Duration 转纳秒整数
├── Size 转字节整数
├── Header 名规范化
├── URL 去无意义尾斜杠
├── 权重字段按固定顺序输出
├── 列表去空值
└── 明确是否保持列表顺序
```

不能随意对所有列表排序。具有优先级语义的列表必须保持配置顺序。

## 4. Route Index 预计算

### 4.1 Exact Route

```go
map[string]*CompiledRoute
```

O(1) 查找。

### 4.2 Prefix Route

v1 使用不可变切片：

```go
type CompiledPrefixRoute struct {
    Prefix string
    Route  *CompiledRoute
}
```

编译时按：

```text
Prefix 长度降序
→ Prefix 字典序
```

请求时从前向后匹配，第一项即最长前缀。

在数百条 Route 规模下，不需要提前引入 Radix Tree。只有基准证明前缀匹配成为热点后再升级实现，语义不变。

### 4.3 冲突检测

```text
Exact ID 重复
Prefix 重复
Route 与 Target Public ID 冲突
非法空 Prefix
Default Route 不存在
```

均在编译阶段失败。

## 5. Capability Bitset

将字符串能力编译为 Bitset：

```text
chat
responses
stateful_responses
streaming
tools
vision
json_object
json_schema
reasoning
```

请求也生成 Required Capability Bitset：

```text
eligible =
    target.capabilities & request.required
    == request.required
```

避免每次请求进行多次字符串查找。

## 6. Model / Target / Pool 预解析

编译时将所有引用解析为指针或稳定索引：

```text
Route → Policy
Policy → Model Pool
Model Pool → Models
Model → Deployment Pool
Deployment Pool → Targets
Target → Provider
Flow → Roles / Policies / Pools
```

运行时不再通过字符串在多个 Map 中层层查找。

### 6.1 Pool 编译结果

```text
CompiledPool
├── Members
├── Member Weights
├── Priority Tiers
├── Capability Union
├── Capability Intersection
├── Min / Max Price
├── Min / Max Context
├── Failure Domains
└── Selection Policy
```

## 7. Scoring Profile 预计算

### 7.1 权重归一化

正向分数权重：

```text
quality
capability
reliability
cost
latency
cache
sticky
rule
semantic
judge
```

惩罚权重：

```text
load
uncertainty
failure_correlation
```

编译时：

```text
positive_weight_sum > 0
penalty_weight >= 0
```

正向权重可以归一化为和 1；惩罚保持独立尺度。

### 7.2 数值尺度

预计算：

```text
1 / cost_scale
1 / latency_scale
1 / ambiguity_margin_scale
```

请求时直接使用乘法和 `exp`。

### 7.3 Task Quality Vector

将 Model 的任务质量按固定 Task Enum 编译为数组：

```go
[TaskCount]float64
```

避免运行时 Map 查找。

## 8. Feature Rule 预计算

首版不强制复杂规则引擎。

编译时：

```text
├── 关键词转小写
├── 去重
├── 预编译正则，仅当显式启用
├── 校验信号名
├── 校验权重和上限
└── 按执行优先级分组
```

请求时对已提取的受控文本执行。

若后续规则规模达到数千条，再评估 Aho-Corasick；v1 不提前引入。

## 9. Semantic Index 预计算

### 9.1 样本对象

```text
Sample
├── ID
├── Text
├── Labels
├── Split: train | eval
├── Embedding Profile
├── Vector
└── Metadata
```

只有 `train` 样本进入 Runtime Index。

### 9.2 向量标准化

编译或构建阶段：

```text
norm = sqrt(Σ vector_i²)
normalized_i = vector_i / norm
```

零向量或维度不一致必须失败。

### 9.3 索引结构

首版：

```go
type SemanticIndex struct {
    Dim     int
    Samples []NormalizedSample
    ByLabel map[Label][]int
}
```

几百至几千样本使用精确点积扫描。

### 9.4 索引修订

```text
sample_revision
embedding_model
embedding_dimension
embedding_profile_digest
```

任一变化必须生成新索引 Revision。

## 10. Failure-domain Matrix 预计算

为所有 Target 预计算相关性惩罚：

```text
same_provider
same_account
same_region
same_model_family
same_failure_domain
```

```go
correlation[targetA][targetB] float64
```

如果 Target 数量较少，可使用紧凑二维数组；数量较大时仅保存非零稀疏项。

Fallback 规划不必每次重复解析 Failure Domain 字段。

## 11. Flow 编译与静态上界

每个具名 Flow 编译为 Plan Template，同时计算：

```text
min_calls
max_calls
max_parallel
max_depth
max_intermediate_bytes
requires_final_writer
supports_streaming
required_capabilities
background_calls
```

### 11.1 上界必须可证明

例如：

```text
parallel_synthesize
max_calls = max_references + 1 reducer + optional verifier

propose_critique_revise
max_calls = 1 proposer + max_critics + 1 reviser + optional verifier

map_reduce_specialists
max_calls = 1 planner + max_subtasks + 1 reducer
```

任何无法计算上界的 Flow 配置必须在编译阶段拒绝。

### 11.2 禁止递归失控

```text
Flow A → Flow B → Flow A
```

必须检测循环。

`map_reduce_specialists` 的动态展开：

```text
max_depth = 1
max_subtasks 必填
```

## 12. Prompt 预计算

```text
Prompt Template
├── ID
├── Version
├── Role
├── Variables
├── Max Rendered Size
└── Digest
```

编译时：

```text
├── 校验必需变量
├── 校验未知变量
├── 校验最大模板大小
├── 预解析模板
└── 计算 prompt_revision
```

Prompt 内容变化会生成新 Runtime Revision，即使算法 ID 不变。

## 13. Provider Client 预构建

每个 Provider 编译时建立：

```text
Provider Adapter
Shared http.Transport
Shared http.Client
Static Headers
Protocol Capability Matrix
Concurrency Limiter
Rate Limit State
```

同一 Provider 的多个 Target 共用连接池。

不得为每次请求或每个 Target 新建 `http.Client`。

## 14. Static Plan Variant 预计算

高成本 Flow 可定义：

```text
full
reduced
single_strong
single_fast
```

编译时为每个 Variant 计算上界和必需资源：

```text
calls
parallel
cost upper estimate basis
memory
required nodes
```

请求时 Scheduler 只在已经验证的 Variants 中选择，不临时删除任意节点。

## 15. Runtime Revision Hash

对 Canonical Manifest 和关联资产计算：

```text
runtime_revision = SHA256(
    canonical_manifest
    + sample_revision
    + prompt_revision
    + schema_version
    + compiler_version
)
```

Revision 用于：

```text
├── Event 追溯
├── Panel Publish / Rollback
├── Core Snapshot 比较
├── Preview 对照
└── Golden Replay
```

## 16. 请求时计算标准

每个请求只允许重复一次的工作：

```text
├── Protocol Decode
├── Canonical Request Build
├── Feature Extraction
├── Required Capability Bitset
├── Route Lookup
├── Dynamic State Snapshot
├── Candidate Utility
├── Optional Probe Planning
├── Activation Decision
└── Plan Instantiation
```

禁止：

```text
├── 重复解析同一请求文本
├── 重复标准化同一 Route / Policy
├── 每次请求排序所有 Route
├── 每次请求解析 Flow 引用
├── 每个候选单独加锁读取状态
└── Planner 内发起外部请求
```

## 17. 动态状态快照

路由前一次读取候选状态：

```go
type DynamicSnapshot struct {
    Health   []TargetHealth
    Load     []TargetLoad
    Breakers []BreakerState
    Sticky   StickyEvidence
    Affinity []AffinityEvidence
}
```

不要在候选循环中对每个 Target 分别加锁。

## 18. 执行后更新标准

```text
Attempt 完成
├── 更新 Health
├── 更新 Latency Distribution
├── 更新 Breaker
├── 释放 Load
├── 提取 Usage
├── 生成 AttemptEvent
└── 必要时更新 Sticky / Affinity

主请求完成
├── 生成 DecisionEvent
├── 生成 PlanEvent
├── 生成 EvaluationEvent
└── 提交非阻塞 Event Sink
```

更新顺序不能改变当前响应结果。

## 19. Snapshot 发布

```text
New Manifest
→ Compile New Snapshot
→ All Validation Pass
→ atomic.Pointer.Swap
→ New Requests Use New Snapshot
```

失败时：

```text
旧 Snapshot 保持不变
```

正在运行的请求持有旧 Snapshot 引用直到完成。

## 20. 性能基准

预计算标准的目标不是追求微基准数字，而是限制无意义在线工作。

建议基准：

```text
Route Lookup
Feature Extraction
100 / 1000 Candidate Scoring
Semantic Exact Scan: 200 / 1000 / 5000 Samples
Flow Compilation
Plan Instantiation
Dynamic State Snapshot
```

必须单独测量分配次数和字节数。

## 21. 失效与重建规则

| 变化 | 必须重建 |
|---|---|
| Route / Prefix | Route Index |
| Model Capability | Capability Bitset、Pool Summary |
| Target / Provider | Registry、Pool、Failure Matrix、Client |
| Scoring Profile | Compiled Weights / Scales |
| Feature Rules | Compiled Rule Set |
| Sample Text / Label / Embedding | Semantic Index |
| Prompt | Compiled Template / Prompt Revision |
| Flow Parameters | Plan Template / Bounds |
| Scheduler Limits | Compiled Limits / Variants |

## 22. 核心不变量

```text
预计算不变量
├── Runtime Snapshot 不可变
├── 所有字符串引用在发布前解析
├── 所有 Flow 有静态上界
├── 所有权重和尺度在发布前验证
├── 所有向量在发布前归一化
├── 所有 Route 冲突在发布前发现
├── 所有 Prompt 变量在发布前验证
├── 每个 Request 只提取一次 Features
└── Planner 不执行外部调用
```
