# 07｜当前配置、模拟演练与解释输出

[返回目录](README.md) · [完整配置参考](../CONFIGURATION.md) · [协议兼容](../OPENAI_COMPATIBILITY.md)

## 1. 哪些材料可以直接用

| 材料 | 用法 | 不能误解 |
|---|---|---|
| [config.example.json](../../config.example.json) | 项目正式配置结构示例，替换账号和目标后使用。 | 示例中的模型先验/价率不当作实时官方数据。 |
| [config.mock.json](../../examples/design/config.mock.json) | 本地 127.0.0.1 模拟服务专用，包含 16 条路由。 | 其中的 demo key、质量、价格和时延都是人为样例。 |
| `examples/design/chat.*.json` | direct、auto、十类 MoV、四类 Race 的非流式请求。 | map-reduce 的成功只表示当前别名路径可用，不证明真正拆任务完成。 |
| [admin.plan.json](../../examples/design/admin.plan.json) | 对实际请求内容做静态规划。 | 空观测，不是刚刚一次真实执行的回放。 |
| [responses.auto.json](../../examples/design/responses.auto.json) | 检查嵌套 Responses 文本与转换。 | 不包含服务端持久会话或完整多模态功能。 |
| 第 3、6 章与 reference 中的目标伪代码/YAML | 后续设计依据。 | **不能直接放进当前 JSON**；未知字段将被拒绝。 |

以下命令面向完整源码包，需 Go、Python 3 和 curl，不需要 Node、向量数据库或 Panel。仅有 Release 二进制包时没有源码测试或 Makefile，应先取得完整项目。以下命令在项目根目录执行；端口已占用时修改 mock 的 --port 和配置 account.base_url，以及 server/admin.listen 对应值。

## 2. 先不调用任何模型，看配置与静态计划

```bash
make build
./dist/xrouter validate -config examples/design/config.mock.json
./dist/xrouter plan -config examples/design/config.mock.json -model demo/auto
./dist/xrouter preview -config examples/design/config.mock.json -model demo/parallel_synthesize
```

这三个子命令不发出真实模型请求。当前 CLI plan/preview 只接收 model/config，不接收请求 body；因此不能拿 CLI 的空内容特征解释“这段代码问题为何选择某模型”。需要看具体内容时用下面的 Admin plan。当前 preview 与 plan 相同，不包含可选 probe 执行。

## 3. 启动本地模拟服务

终端 A：

```bash
python3 scripts/mock-provider.py --port 18090
```

终端 B：

```bash
export XROUTER_DEMO_ADMIN_KEYS='demo-admin-key'
./dist/xrouter serve -config examples/design/config.mock.json
```

两者都只监听回环地址。mock 返回固定中文文本/固定 Judge JSON 和人为 token 计数，不访问 OpenAI/OpenRouter；它也不模拟流式。结束演练分别按 Ctrl-C。

终端 C，调用普通单目标策略：

```bash
curl --fail-with-body -sS http://127.0.0.1:18080/v1/chat/completions \
  -H 'Authorization: Bearer demo-client-key' \
  -H 'Content-Type: application/json' \
  --data-binary @examples/design/chat.auto.json
```

调用并行汇总和 Race 时只换样例文件：

```bash
curl --fail-with-body -sS http://127.0.0.1:18080/v1/chat/completions \
  -H 'Authorization: Bearer demo-client-key' -H 'Content-Type: application/json' \
  --data-binary @examples/design/chat.parallel_synthesize.json

curl --fail-with-body -sS http://127.0.0.1:18080/v1/chat/completions \
  -H 'Authorization: Bearer demo-client-key' -H 'Content-Type: application/json' \
  --data-binary @examples/design/chat.boundary_guard_race.json
```

16 个 Chat 样例由 `TestDesignDocumentedRoutes` 逐个严格加载、规划并经真实 HTTP handler 对本地 httptest 上游执行；这能检查样例可用性，不能证明每种目标算法全部实现或回答质量提高。

无需手动启动多个终端时，编译后可以自动演练全部样例：

```bash
python3 scripts/smoke-design.py \
  --output local/design-20260905/evidence/my-demo-run
```

它为 mock、公共接口、Admin 分配临时回环端口，执行 16 条 Chat、1 条 Responses、1 条 Admin plan 请求，并在退出时停止自己启动的进程。`results.json` 保存实际结果；不修改正式配置，不连接真实 provider。固定输出只用于检查执行路径。

## 4. 查看具体内容的静态分数

```bash
curl --fail-with-body -sS http://127.0.0.1:18081/admin/v1/plan \
  -H 'Authorization: Bearer demo-admin-key' \
  -H 'Content-Type: application/json' \
  --data-binary @examples/design/admin.plan.json
```

| 输出字段 | 正确读法 |
|---|---|
| route / flow_id / plan_type | 匹配到的策略及核心流程。 |
| features | 该请求内容的工具/图像/JSON/复杂度等特征。 |
| eligibility | Auto 的候选筛选结果；固定 direct/flow 的列表只是已声明角色摘要，不代表所有目标可行性检查齐全。 |
| model_routing | 当前沿用名称；里面的 SelectedModels 实际是 Target ID。 |
| ScoreBreakdown / Components | 固定公式每项贡献；静态缓存/Judge 证据为空，不用 cache_support 伪造亲和。 |
| nodes | 核心调用/依赖说明，不是每次实际 HTTP 尝试的逐条记录。 |
| observations | `empty_static_snapshot`，不会读取线上已累积的观测。 |
| bound_scope | `core_strategy_only`；不能据此约束整请求最终花费。 |
| est_cost / est_latency | 兼容保留的价率和/最大目标时延先验；不是本次账单/总耗时。 |

教学例中 `fast` 的质量先验低于 `deep`，但费用/延迟更有利，因此 balanced 可能优先 fast；不表示系统“知道 fast 对这题答得更正确”。切换 objective、关键词或真实动态信息可能改变排序，改变原因应落到具体分项。

## 5. 当前最小 Auto 配置怎么读

```json
{
  "kind": "smart_router",
  "candidates": ["fast", "deep"],
  "fallbacks": ["other-domain"],
  "objective": "balanced",
  "multi_model": "never"
}
```

这是路由片段，不是完整配置；other-domain 必须在你的 Targets 中存在才可用。candidates 参与评分，fallbacks 是尾部替代，不参与候选归一化。`multi_model=never` 禁止自动升级为多模型，不会禁用网络失败后的普通备用调用。

启用路由 Judge 要同时有一个真实配置 Target、必要 JSON 能力、可用账号和预算余量。当前默认是显式启用后执行，尚未完成按候选分差/风险/价值的条件式探测；将本章的目标触发公式写进自然语言 prompt 不会替代代码实现。

## 6. 协议与流程组合

| 请求 | Direct/Auto | 当前 MoA/MoV/Race |
|---|---|---|
| Chat 非流式文本 | 支持。 | 支持各 flow 的当前子集。 |
| Chat SSE | 直接 provider 路径支持。 | 入口拒绝，不能把参考流混成最终结果。 |
| Responses native | 目标协议允许时原生转发。 | 当前一般通过 Chat 形态执行/包装，而非原生多模型状态机。 |
| Responses 文本/部分工具往返 shim | 在明确可表达范围内转换。 | 使用支持的非流式子集。 |
| previous_response_id / conversation | 要求原生支持路径，shim 不能恢复上游会话。 | 明确拒绝。 |
| 复杂/未知 Responses 结构 | 不能表达时拒绝，保留错误。 | 不承诺全兼容。 |
| Client 外部工具执行 | Router 传递调用信息，不运行外部工具。 | Actor/参考等角色限制见第 4 章。 |

## 7. 常见现象对应什么原因

**配置中写了 pool，但没有负载均衡效果**：当前没有完整 Model→Pool→Target 在线选择。不是调整权重就能接通；看 A-01/A-02。

**map-reduce 返回了结果，却看不到拆分任务**：当前是 synthesize 别名；要实现 A-04 的 Planner 与子任务展开，而不是增加几个 reference_prompt。

**质量分高的模型没被选**：先看硬条件，再看 objective 的费用/延迟权重、关键词及动态分，不只看 quality。

**plan 与线上选模不一致**：先区分相同请求内容、相同配置、空快照与实际 Judge/cache/health/sticky。只有这些输入都一样而分数不同，才是同公式路径偏差。

**设 max_calls 后担心旁路绕过**：当前内部累计调用控制已覆盖实际调用，但公开 plan.max_calls 不是整个请求预算值，公共配置尚没有完整 Envelope；看 A-07。

**Race 所有结果都不好却返回 200**：当前可返回退化的成功结果，不能只看 HTTP 状态。完整目标需明确 fail/return_degraded 分支。

## 8. 真实接入前的最小实验

不要把教学价率带入真实预算。先用一个真实目标做 direct 固定输入，再验证工具/JSON/Responses/取消；接着对同样任务比较 auto，再单独试一个多模型 flow。记录所有上游尝试的用量，而不是只记最终 completion。真实实验需配置自己的供应商信息，并单独授权实际调用；本次交付没有执行。
