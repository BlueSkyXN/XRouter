# ADR-0001｜采用 Core + Panel + CLI，Lab 延后

- 状态：Accepted

## 决策

XRouter v1 产品由以下部分组成：

```text
XRouter Core
XRouter Panel
xrouter CLI
Runtime Contracts
Typed Extensions
```

Lab、独立 Worker 和 Operator 延后。

## 理由

- 当前最核心问题是稳定算法内核、调度和运行合约；
- Panel 提供必要的样本、预览、发布和运行查看；
- CLI 保证 Core-only 使用和自动化；
- 当前尚无足够稳定事件数据支撑独立 Lab；
- 两个可部署制品已经足够。

## 后果

- Core 必须脱离 Panel 独立运行；
- Panel 停止不得影响 `/v1` 请求；
- CLI 和 Panel 使用同一 Admin API；
- 基础 samples build / plan / preview 放入 CLI。
