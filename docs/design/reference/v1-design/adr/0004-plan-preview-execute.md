# ADR-0004｜区分 plan、preview、execute

- 状态：Accepted

## 决策

```text
plan
└── 零外部调用

preview
└── 可运行路由 Probe，不调用回答模型

execute
└── 执行完整计划并更新状态
```

Planner 必须保持纯计算。

## 理由

当前路由评分可能直接调用 Router Judge，使 dry-run 语义不纯。拆分后：

- 本地算法测试确定；
- Panel 可做真实路由预览；
- 所有外部调用进入 Scheduler；
- 调用预算可提前计算。

## 后果

Semantic Probe 和 Router Judge 变成显式 Probe Node，不再隐藏在评分函数内。
