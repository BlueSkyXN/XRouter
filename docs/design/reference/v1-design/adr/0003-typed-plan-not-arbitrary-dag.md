# ADR-0003｜保留具名 Flow，内部使用 Typed Plan，不开放任意 DAG

- 状态：Accepted

## 决策

公开保留十类 MoV 和 Race Flow ID；每个 Flow 由内置 Compiler 生成有限节点的 Typed Execution Plan。

用户不能任意拼装执行图。

## 理由

具名 Flow 是 XRouter 的算法表达；任意 DAG 会导致：

- 无法计算最大调用数；
- 无法计算最坏费用和内存；
- 工具所有权不明确；
- Flow 语义失去稳定性；
- Scheduler 无法可靠准入。

## 后果

新增 Flow 必须同时提供：

```text
Config Schema
Compiler
Static Bounds
Explain
Golden Tests
```
