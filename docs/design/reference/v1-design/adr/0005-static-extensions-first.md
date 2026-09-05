# ADR-0005｜首版只提供静态 Typed Extensions

- 状态：Accepted

## 决策

首版扩展点：

```text
ProviderAdapter
RoutingProbe
ResponseGuard
EventSink
FlowCompiler
```

全部静态编译和注册，不实现 Go Plugin、脚本、Wasm 热加载或插件市场。

## 理由

- XRouter 尚未发布，扩展 Contract 仍需稳定；
- Provider 和 Flow 直接影响协议、费用和执行上界；
- 动态插件会增加部署和故障复杂度；
- 静态接口已足够支持内置能力演进。

## 后果

未来外部插件化优先考虑 Guard、Rule Probe 和 Event Sink；ProviderAdapter 和 FlowCompiler 继续谨慎管理。
