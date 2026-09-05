# ADR-0002｜模型选择与 Deployment 调度分成两阶段

- 状态：Accepted

## 决策

路由分成：

```text
Model Routing
→ Deployment Routing
```

Model 描述能力和任务质量；Target 描述 Model 在具体 Provider 上的部署。

## 理由

当前 Target 同时承载质量、能力、Provider、价格、延迟和健康，混合了两个不同问题：

```text
哪个模型适合任务
哪个账号 / Endpoint 适合执行
```

拆分后可以：

- 复用同一 Model 的多个 Provider；
- 单独处理账号容量和 Failure Domain；
- 防止动态部署状态污染模型质量判断；
- 支持真正的缓存与会话亲和。

## 后果

配置新增 Model、Target 和 Pool；迁移期可从当前 Target 自动生成 Model Profile。
