# Core、Console 与 Platform 的功能和验证范围

运行 `make check-product` 可以验证两个 Go 模块、两套页面、前端单元测试和本机多进程演练。它使用合成账号、本地上游和临时数据库。浏览器交互、跨平台归档、容器、云端检查、真实模型和部署分别验收。

## 功能与核对入口

| 任务 | 实现行为 | 检查入口与边界 |
|---|---|---|
| 01 配置与契约 | `xrouter/v1` 编译为运行快照，服务能力按实际路由及其可用角色检查 | `manifest_test.go`、`routing_profile_test.go`、`GET /admin/v1/capabilities`。只接受当前支持的配置字段 |
| 02 工程入口 | Core、Platform、Web 可以分别检查。产品与发布预检都运行前端单测 | `make test`、`make test-platform`、`make test-web`、`make check-product` |
| 03 凭据 | 上游可以引用环境变量或不可变的凭据版本，运行中的请求继续用原快照 | `secrets_test.go`、`scripts/smoke-console.py`。请备份匹配的主密钥与状态目录 |
| 04 服务范围 | 托管模式由 Platform 负责用户、应用和服务授权，Core 检查服务范围和实际部署 | `platform/permissions_test.go`、`platform/inference_protocol_test.go`。托管 Console 不提供发布入口 |
| 05 调用日志 | 实际尝试有开始和终态记录，消费游标与确认顺序支持中断后续办 | `journal_recovery_test.go`、`platform/collector_test.go`、`make smoke-recovery` |
| 06 组织和账号 | 本地登录，按平台管理员、团队管理员、成员区分操作范围 | [角色与应用操作](../web/USAGE.md)、`platform/audit_test.go`。单实例 SQLite |
| 07 配置发布 | 草稿校验与发布核对相同版本及基线。并发修改返回冲突，待核实操作可查询回执 | `platform/service_budget_test.go`、`platform/release_recovery_test.go`。直接校验未保存的编辑使用当前服务目录 |
| 08 平台推理 | Chat、原生 Responses、受限协议转换、SSE 和取消。按应用归集已知与未知用量 | `scripts/smoke-platform.py`、`platform/usage_test.go`。月配额按已归集值判断，未结算请求会产生时间差 |
| 09 独立 Console | 在 Core 管理端查看资源、试算、发布、核对前驱、回滚和追踪尝试 | `make smoke-console` 不需要 Platform 或平台数据库 |
| 10 选模 | 按协议、能力、上下文、输出上限和允许的池过滤部署，同一模型的副本只占一个候选位置 | `two_stage_test.go`、`deployment_limits_test.go`。筛选考虑部署默认参数及客户端覆盖 |
| 11 选择部署 | 优先在最高可用层选择，同层重试优先跨故障域。冷却结束后只允许一个半开探针 | `deployment_health_test.go`、`deployment_runtime_test.go`。普通请求晚返回不会替另一个探针结算 |
| 12 排名与探测 | 以合格模型为单位排名。Judge 可按阈值探测，停用、失败或置信度不足时保留基础排序 | `router_judge_scope_test.go`、`judge_preview_test.go`。静态 Plan 零调用，Admin Preview 可能产生一次上游探测 |
| 13 请求预算 | 总调用、并发、探测、后台、截止时间和累计中间响应字节分别约束 | `dispatch_budget_test.go`、`budget_bytes_test.go`。上游在写出前超时与已开始的流分别处理 |
| 14 成本与亲和 | 按请求预留费用，未知用量保留预留额。可选 Judge 需要为主答保留额度。账号和应用范围内使用亲和证据 | `budget_cost_test.go`、`router_judge_cost_test.go`、`affinity_replay_test.go`。真实上游若超过估算，已有费用无法撤销 |
| 15 汇总与拆分 | `parallel_synthesize_v2` 按成功数汇总；`map_reduce_specialists_v2` 先生成不同子任务，再交单一汇总者 | `flow_synthesize_test.go`、`flow_stream_test.go`。旧版 map-reduce 仍使用并行汇总路径 |
| 16 择优 | 匿名候选评判，低置信时回到可用的基础选择。Best-of-N 默认先采 3 个，再按需补 2 个 | [策略说明](STRATEGIES.md)。固定种子和相同温度可能生成相同回答，一致性无法证明正确性 |
| 17 顺序执行 | 提议、批评、修订，串行接力，验证和升级，按预算逐级尝试 | `flow_sequence_test.go`。同一 Target 可以承担不同阶段，验证失败或弃权不能标为通过 |
| 18 竞速与流 | 延迟竞速等待阈值和空闲名额。选定输出者后取消落败尝试，已经发出的流不会拼接另一个模型 | `flow_stream_race_test.go`、`hedge_runtime_test.go`。需完整比较的流程要求非流式 |
| 19 旁路 | Actor 独占工具调用，Observer 和 Shadow 计入用量。主流报错后不启动成功旁路 | `flow_observer_test.go`、`journal_plan_test.go`。旁路失败不改主答 |
| 20 策略操作 | Console 提供资源表单与高级 JSON、策略配置、计划和前驱差异 | `web/tests/console.browser.js`。表单与 JSON 使用同一份配置 |
| 21 团队操作 | 用户、项目、服务目录、授权、Key、额度和尝试回查 | `web/tests/platform.browser.js`、[界面指南](../web/USAGE.md)。浏览器测试与后端权限测试分别执行 |
| 22 批量评测 | 按输入集和版本比较文本回答、实际尝试及用量。历史或归属不明的旧运行单列 | [批量评测](EVALUATIONS.md)、`web/tests/evaluations.py`。显式执行需要应用授权和用量确认 |
| 23 制品与恢复 | 同一源码构建 Core 与 Platform，分别嵌入页面。配套状态可迁至新目录，复核游标及回滚 | [成套回迁](RESTORE.md)、`make smoke-restore`。升级时配套更新两个进程，旧归集器可能拒绝新增字段 |
| 24 发布准备 | 五个系统与架构组合，每包包含两个程序及操作说明。校验和按归档生成 | [测试与 CI](TESTING_AND_CI.md)、[性能基准](PERFORMANCE.md)、[发布说明](RELEASING.md)。本地打包不会发布版本或镜像 |

## 使用限制

- 发布模型服务时，仅使用 Core 实际放行的 `direct_v1`、`auto_v1` 和 `mov_v2` 组合。独立路由与可发布的托管服务分别检查。
- 独立 Auto 的多模型设置请按[配置说明](CONFIGURATION.md)选择。使用已实现模式并核对计划，不能依靠设计稿中的预留选项触发额外调用。
- 如需判断真实模型质量或实际成本，需另行选定样本、模型和费用范围。构建包也不能替代目标机器上的运行验证。

## 历史实施记录

以下按原轮次保存起点、反例及当时的验收结果。各条“当前”“待做”均指该次记录的版本。查询现行行为请使用上表与对应接口文档。

### 早期基础闭环

- 基础闭环轮次 `make check-product` 完整通过，覆盖 Core / Platform / Web / mock 集成；`actionlint`、`git diff --check`、格式检查、版本命令和 Core-only `scripts/smoke-local.sh` 通过。后续发布回执变更的验证单列如下，不用历史整体验证自动覆盖新修改。
- 根模块 `go test ./...`、`go test -race -count=1 ./...`。
- Platform `go test ./...`、`go test -race -count=1 ./...`、`go vet ./...`。
- Web `npm run build`：类型检查和双界面构建；主 JS 超过 500 kB，仍有拆包警告。
- `scripts/smoke-platform.py`：本地真实二进制完成草稿发布、模型发现、显式测试、授权、Chat/SSE/Responses、凭据热换、回滚、Core/Platform 双进程重启；7 次实际上游尝试、49 个已知 Token，无推理重放；拒绝 override、回收 Key、停用团队。
- Platform 故障回归覆盖发布超时不重发、重启后只读复核、草稿服务快照不被后续编辑替换、SQLite v1→v2 保留已有数据、SSE 取消传递与五级并发计数释放。
- 浏览器验证使用临时 mock：登录、草稿保存/发布、非法 JSON、发现模型、显式测试确认/结果、Key 空态/选择/回收确认、375px 窄屏和托管 Console 禁用写入。发现并修复 React 19 下静态确认弹窗不显示的问题，改用组件树内的 Ant Design App API。浏览器人工检查不是完整 UI 自动化。
- 未自动更新 Golden 掩盖差异；未创建 commit/tag/Release，未部署生产或调用真实 provider。

### 当时的接续顺序

### 2026-09-12：能力发布门禁与持久操作回执

- 新增 `xrouter.capabilities.v1`：服务暂仅可绑定固定 Target 的 `direct_v1`，未完成的 Auto/MoV/旁路组合在 Core 启动、校验、发布时被拒绝；未绑定服务的旧独立路由仍作为待替换基线，不代表 M2/M3 完成。
- 新增 `xrouter.operation.v1`：托管 apply/rollback 强制操作 ID 和 CAS；持久意图、原子配置提交标记、终态回执、重复 ID 请求摘要校验、取消墓碑与崩溃恢复接通。
- Platform SQLite v3 保存 Core 操作 ID/回执；发布意图与审计事务提交后才调用 Core。后台按操作 ID 回读，不用相同 revision 猜新操作成功；非确定 5xx 保持待核实。
- 新增管理员“核实并结束”流程。旧无 ID 发布仅在新托管 Core 已拒绝旧写入并经 CAS 核对后，保留 `resolved_unknown` 历史未知状态解除阻塞，不补造成功/失败。
- 本次两套 Go test/race/vet、Web 类型检查/双构建、docs contract、跨模块 smoke 通过。新增故障夹具覆盖提交前/后崩溃、回执落盘失败阻止后续提交、并发重复操作、迟到 apply/rollback、超出前驱范围的已提交回执、发布审计失败不调用 Core。
- 跨模块 smoke 额外验证未发送意图恢复、取消后迟到提交拒绝、旧无回执状态受控核对；仍为 7 次模型尝试/49 个已知 Token，管理恢复没有模型调用。浏览器确认待定发布经显式操作变为已取消、运行版本不变，能力提示与回执详情入口可见。
- 未关项：完整 M0 Profile/Budget、完整 TASK-06 审计/权限矩阵、归集故障、Console 调用检索及 M2–M5。

### 2026-09-12：TASK-06 平台角色隔离与可靠管理审计

- 本地用户/角色、团队/项目/应用、负责人、成员关系、服务授权、Key、登录/退出和草稿的管理写入，统一在事务内重新校验会话并与审计一起提交；审计失败回滚业务数据，不返回成功 Key/会话。
- 外部 Core 凭据创建/删除、发现/测试先持久意图，再调用一次；终态与审计同一事务保存。终态审计失败、网络不确定或重启时保留 `unconfirmed`，不自动重发。删除凭据继续由 Core 检查保留 revision 引用。
- SQLite v4 增加审计结果、关联 ID、受控元数据和 `admin_operations`；v3 旧审计保留为 legacy，不伪造历史成功。审计分页/精确筛选 API 和管理员页面已接通，正文/密码/Key/验证摘要不入审计。
- 角色/团队测试覆盖管理 API 默认拒绝、当前团队范围、成员仅管理所负责应用的 Key、授权交集、负责人/角色/成员资格变更及停用；修复应用自定义 ID 可撞到其他团队并发计数键的问题，为应用计数增加独立命名空间。
- Platform 全量 test/race（32.1s）与 vet 通过；新增审计迁移/故障/分页 focused test 通过；Web 类型检查/双构建、docs contract、跨模块 smoke 通过。故障注入检查 17 类本地修改不留下部分写入，Core 动作意图失败零派发、结果失败保留未知且重启不重放。
- 浏览器检查审计列表、create_secret 的意图/终态筛选、仅元数据详情、无匹配空态及 375px 无整页溢出。mock 仍为 7 次模型尝试/49 个已知 Token，管理审计不增加模型调用。
- TASK-06 的当前平台后端契约已本地验收；这不是 M1 全部完成，也不是 M4 三类角色完整 UI/E2E 或生产安全验收。
- 下一切片：TASK-05/08 归集故障、周期/分页用量查询及请求读取时限；随后 TASK-09 Console 调用检索。

### 2026-09-12：TASK-05/08 可靠归集、周期查询与入口时限

- Platform 将归集与用量查询拆到独立文件；调用记录执行严格版本/身份/连续序号/event_id/阶段/用量验证，同序号内容冲突、孤立终态或身份变更不覆盖历史。SQLite 写入及提交故障回滚整页且不 ACK；ACK 失败/丢响应、断连及 Platform 重启从持久游标恢复，不推理重放。
- Core 新增回归先复现了 ACK 保留早期 pending 段却删除后续终态、重启误报已完成尝试为 interrupted 的缺陷；修复为仅删除连续前缀，并逐段同步目录。损坏/超长记录、未确认序号缺口、已有段但丢 producer 状态均明确失败，不静默换 producer；末段短尾与失败终态恢复为 unknown，不补零。
- SQLite v5 事务迁移保留原始记录和 period，增加不可复用明细分页 ID 和 last_event_at。用量 API 支持单月/最多 12 个月范围、团队/项目/应用/服务/请求筛选、稳定 keyset 分页；权限、汇总和明细在一次读取事务内。known/estimated/unknown 分开，只有 known 进入各层软配额。
- 固定实际尝试开始月份的归属；终态跨月不挪账，同一 request 的跨月尝试仍用 request_id 关联。界面显示统计读取、成功补拉/确认、源事件时间与管理员可见的序号/积压下界，不把轮询时间冒充完整结算时间。
- 推理总时限默认 120s（`-request-timeout`），从正文读取前开始，覆盖上传/数据库检查/Core/流式。慢 body 408、过大 413、等待 Core 时耗尽时限 504；keep-alive deadline 清理和取消释放均有真实 TCP 或 mock 回归。管理 JSON 读取默认 30s。
- 两套全量 Go test/race/vet 通过（Core race 9.4s、Platform race 51.7s），末次日志/JSON 防损坏调整另跑 focused race；Web 类型检查/双构建、docs contract、diff 检查通过。跨模块二进制 smoke 验证稳定分页、筛选、14 条事件游标，并保持 7 次尝试/49 个已知 Token；没有额外推理或重复归集。
- 浏览器通过正常统计、5+2 分页、筛选后分页复位、无匹配空态、月份范围错误、尝试元数据详情、键盘下拉及 375px 窄屏无整页横向溢出。未知/估算和角色范围的正反例已测后端，未将这些测试冒充全部角色浏览器 E2E。
- 本切片本地验收通过；TASK-05/08 的整套真实崩溃/恢复与协议验收仍需随 M1/M5 补齐。组织时区当前固定 Asia/Shanghai；可配置组织时区、长期保留/聚合、成套备份恢复、前端拆包及完整算法仍未完成。
- 下一切片：TASK-09 Console 调用检索/单次详情及独立模式闭环，随后逐项收口 M1 剩余验收，再推进 M2。未执行提交、推送、外部 CI、真实 provider、正式发布或部署。

### 2026-09-12：TASK-09 Console 首版独立管理与调用检索

- 新增受保护的 `GET /admin/v1/calls` / `/console/api/calls`，返回 `xrouter.calls.v1`。从已同步追加的持久日志重建元数据索引；按请求/应用/服务/Target/实际 revision 查询和分页，不调用上游、不 ACK，也不替代 Platform 磁盘归集接口。
- 分页绑定 producer/回收边界/筛选；终态更新不移动首次保留序号，新尝试不挤入旧分页。回收后游标明确失效；只有 terminal 留存时开始时间为空，空结果不能证明从未调用。没有把当前 Plan 重新运行后冒充历史执行计划。
- Console 新增状态/日志空间/账号观测、六类生效资源目录、调用检索与详情；未观测健康显示无样本。后台独立执行托管只读限制，连错误配置为相同 Key 的 Console 会话也不能升级为 Platform writer；GET logout 不再修改会话。
- 持久独立 Console 发布/回滚使用 Core operation_id。标签页只保存 ID/操作/预期版本；网络不确定后不重发，刷新/重新登录仍可核实回执或显式取消尚未开始的操作。确定失败回执立即结束待定；不把前一操作的成功结果留作新错误的结果。修复成功发布后编辑基线未更新、显示假冲突的问题；执行中/待定时编辑器锁定。
- 新增 `make smoke-console` 和独立二进制脚本，接入 `make check-product`（现有 CI product job 调用该目标，未运行远端 CI）。无 Platform/SQLite 完成 UI 制品、登录、六类资源、validate/Plan 零调用、SecretStore 热换、CAS apply/rollback、Chat/SSE/Responses、实际版本检索、重启和回收边界；5 次 mock 尝试/35 Token。原 Platform smoke 仍为 7 次/49 Token。
- Core 全量 test/race（10.5s）/vet、focused Console/query race、双前端类型检查/构建、docs contract、格式与 diff 检查通过。一次本地将 Go 包扫描与 npm ci 并行导致目录替换错误，顺序重跑完整 Go 测试通过；已在开发说明明确禁止该并行组合，未掩盖为代码失败或成功。
- 浏览器验证：无样本状态、资源目录、实际版本/元数据、按请求过滤、空态、5+1 分页、键盘选择器、375px 无整页溢出、显式一次 mock 测试、Plan、配置校验/发布/回滚。停 Core 后提交产生待定；重启/刷新/重新登录保持原操作 ID；缺回执不重放，经显式取消恢复管理，运行版本未被错误改变。浏览器夹具因显式测试共 6 次/42 Token，后续 Plan/发布/核实没有额外模型调用；夹具和页面已关闭。
- TASK-09 的首版契约本地验收通过，不等于 M4 完整 Console 或整个 M1/M0–M5 完成。下一步逐项收口 TASK-03/04/08 的凭据/托管/协议及 M1 总验收，再推进完整 M0 Profile/Budget 与 M2 调度契约。备份回迁、强制崩溃、性能/资源上界和高级算法仍保持未完成。

### 2026-09-12：TASK-03/04/08 凭据故障、托管协议边界与组织时区

- 新增凭据专项回归，实际 HTTP 在旧凭据下开始，跨热发布后仍以旧视图完成；缺引用和 revision 文件写失败不替换活动视图/提交记录，回滚后重启恢复旧引用，错误 master key 启动不覆盖状态。活动与早于回滚前驱的保留引用均不可删除；未引用版本可删除，没有明文进入状态、导出、事件或查询。
- 测试先复现了合法但不完整 JSON/被改写引用的保留 revision 绕过删除保护、慢凭据正文占用 cfgMu 阻塞状态读取。删除现执行有界读取、严格 schema 和 revision 摘要核对；凭据正文在获取配置写锁前读取。加密文件读取限制 64 KiB，损坏 ID/nonce/密文/时间元数据和写入失败均明确拒绝。
- 托管三类身份检查实际 Key 集合不相交，不仅区分环境变量名称；启动及编译拒绝重叠，错误不含 Key。签名矩阵覆盖过期/远期、路径/正文摘要/版本/身份、伪签名和普通 Admin 冒充推理；拒绝请求零派发、零日志。Core 与 Platform 均显式拒绝 header、正文及 extra_body 中调度控制项；普通消息内容不递归解释成控制数据。
- Sticky 以签名 AppID/session 二元组哈希隔离，修复冒号拼接碰撞；Prefix 保留应用命名空间。内部 essential/enhancement/background/stream 的范围反例配有效预算和范围内租约正例，避免因空预算失败而假通过。当前服务仍仅发布 direct_v1，新版算法内部派发需在 M2/M3 接线时继续验证。
- SQLite v6 固定组织时区，新增 PLATFORM_TIMEZONE / -timezone，默认 Asia/Shanghai；已有用量/事件/游标的旧库保留上海口径，重启未显式配置则读取保存值，冲突/损坏/历史存在但设置丢失均失败而非重算。标准库 tzdata 内嵌；测试覆盖 UTC 重启、纽约冬夏月边界及跨月终态不挪账。页面默认月份和时区由后端提供。
- xrouter.call.v1 新增可选 response_status=completed|failed|incomplete，将原生 Responses 生成终态与 HTTP phase/status 分开。旧记录不补造结果；失败生成的可确认用量仍计入归集，未观测 usage 保持未知。Core 与 Platform parser 同时更新，混用旧 Platform 不受支持；没有借此改变流式 fallback/replay 语义。
- 托管真实 mock HTTP 覆盖 Chat 工具/视觉/JSON/refusal、原生 Responses 状态、逐块 SSE、缺 usage、429/503、取消和受限 shim 的拒绝；Platform 验证请求仅替换服务 model、签名交接、响应字节/状态/Retry-After 保真、409/307 不重放。标准接口形状按官方 Responses streaming-events 文档核对；未调用真实 provider。
- 两套全量 test/race/vet 通过（Core race 12.2s，Platform race 62.8s）；新增边界/凭据/时区/协议 focused 测试、双前端类型检查/构建、docs contract、格式/diff 与 Core-only smoke 通过。构建 npm audit 报 0 vulnerabilities，但不替代完整发布安全验收；前端仍有 >500 kB 拆包警告。
- 双进程 smoke 已包含原生 Responses 与 UTC 参数移除后的重启恢复：11 次 mock 实际尝试、70 已知 Token、1 次未知，22 条记录，状态/版本/用量正确且无重放。独立 Console smoke 仍为 5 次/35 Token，无 Platform；制品为当前 dirty 开发树，不是正式包或远端 CI 证据。
- 浏览器实测组织时区 UTC 与后端默认月份、Responses 四条筛选结果/21 已知/1 未知、failed/incomplete 标签及元数据详情、键盘提交、无匹配空态、月份错误和 375px 无整页横向溢出。修复并复验错误查询仍保留已读取时区而不永久显示加载；Console 在日志已被 Platform ACK 回收后明确显示保留范围空态。没有为看状态额外调用模型；本轮浏览器夹具和标签页均已关闭。
- 下一切片：M1 真实进程强制退出/中断归集与剩余逐项验收；随后完整 M0 Profile/Budget 和 M2 两阶段接线。成套备份、长期保留、完整算法/界面/评测、Docker/正式制品、性能及外部验收仍开放，Goal 保持 active。

### 2026-09-12：M1 真实进程故障验收与退出排空修复

- 新增 `scripts/smoke-recovery.py`，使用临时 Core、Platform、SQLite WAL、本地阻塞 provider 和可控 Admin 网络中继。只通过自己持有的 Popen 句柄向自己的进程发送 SIGKILL/SIGTERM；没有搜索/停止现有实例，也没有访问真实上游。
- Core 在响应头前及 SSE 首块之后强杀，started 已入库且 ACK 的尝试在重启后恢复为 interrupted/unknown，保持 producer、request/attempt ID、运行版本和凭据引用，不重放模型。Platform 流中强杀使 Core 感知取消并保留 failed/unknown，重启恢复 WAL 中的账号/Key/用量/游标。
- 在 SQLite 已提交而 Core 尚未 ACK、以及 Core ACK 已持久而响应被扣留的两个真实网络边界强杀 Platform；重启继续从持久游标补拉/确认，不丢账、不重复计算。发布在 Core 已提交但 Platform 未收到响应时强杀，重启依据 operation receipt 恢复已生效，Core apply 只执行一次，无推理调用。
- 用 32 KiB journal 验证终态空间预留：活动尝试占用其预留时，新请求在派发前返回可诊断的容量错误、不产生虚假尝试；已有请求仍可写完终态，ACK 后恢复接受新请求。该测试不声称模拟了物理磁盘满或掉电。
- 测试先复现 Platform SIGTERM 提前退出：ListenAndServe 停止监听即返回，main 原先未等待 Shutdown goroutine，导致在途请求被中断。现在等待归集循环和 HTTP 排空结束后才关闭数据库/客户端；10 秒排空到期显式 Close 连接，取消继续传给 Core。新增 shutdown_test.go 覆盖排空完成和超时取消，真实二进制也分别验证 Core/Platform 正常排空及 Platform 10 秒到期。
- 新增 `make smoke-recovery`，接入 `make check-product`；docs contract、开发规则和测试/运维说明同步。完整 `make check-product` 通过：两套 Go vet/test/race（Core race 12.6s / Platform race 82.3s）、双前端类型检查/构建、Platform 11 次/70 已知/1 未知、独立 Console 5 次/35 已知、恢复专项 10 次/42 已知/4 未知（20 条事件）。此前失败是已复现并修复的退出缺陷，不计作成功。
- M1 的 TASK-03–09 按当前可发布 Direct 范围已有正反例和真实进程证据，可记本地总验收通过；M0 完整 Profile/Budget、新两阶段调度和 Flow、完整 UI/评测、成套备份/长期保留、Docker/发布包/性能仍未完成。现有诊断页不冒充历史 TypedPlan，模拟协议/恢复通过不证明真实模型质量。
- 临时进程和测试目录由脚本清理；没有新增浏览器交互或改动 UI 行为。未提交/推送、未运行远端 CI、未创建 tag/Release/GHCR、未做外部部署。下一切片转入 TASK-01/10/13 的完整版本化 Profile/Budget、Model/Pool 编译关系及实际两阶段链路；保留原完整目标和 Goal active。

### 2026-09-12：TASK-10/11 第一段两阶段真实链路（N01–N08）

- `two_stage_v1` 接入实际链路：Auto 特征一次分析；候选按逻辑 Model 分组（账号副本折叠为一票）后模型评分排序；`compileTwoStagePlan` 编译逻辑 Model 节点与获准 `CandidateTargets`（fallback 节点不重复物理 Target）；计划上界覆盖全部物理部署而非 Model 节点数。
- 非流式与流式共用执行语义：派发前刷新观测，在节点范围内做最高可用 priority 层 + Weighted P2C 选择，`TryAcquireLeaseWithTokens` 原子复核；租约拒绝/满载在同范围重选未试部署，不计为上游失败；真实 retryable 失败进入下一逻辑 Model；非 retryable 4xx、取消、预算耗尽明确停止；每目标每轮至多派发一次。指标、journal、响应头记录实际 Target/账号，不写预测值。
- Responses 对 Smart 决策只执行一份计划：协议由实际部署决定（原生转发或已分析 Chat shim），包装失败返回 502 不伪造成功、不透明重放；流式仍要求原生目标。Direct 既有 shim 边界未改。
- passthrough 等临时部署无编译 Model 条目时从解析目标先验合成，不再按 0 质量参与选模；旧测试接口迁移到 `legacyModelRouting`/`legacyMaxCostLatency`/`legacyPlan`，`TestGoldenPlanGeneration` 更名为 legacy 基线并保留原 fixture；差分脚本在临时目录补拷 test-only 基线，scope 标注"历史 helper 保真"。1557 条差分记录对 9b8857d 零未解释差异。
- 配置同步：`config.example.json`/`examples/design/config.mock.json` 的 Auto 显式 `algorithm: two_stage_v1` 并移除 `score_normalization`；该字段现在被加载拒绝，命名 `routing_profiles` 可用。`algorithm_correctness_test` 按新固定尺度改写（价率对齐设计手册 §5.2 量级），`route_resolution` golden 按审查后的新复杂度/Model 排序显式更新（仅 xrouter/auto、xrouter/code/* 两处）。
- 新增 `two_stage_test.go` 14 个真实 HTTP 用例：投票折叠、硬筛选、Pool 越界拒绝、priority 层命中、满载/本地拒绝重选、retryable/非 retryable、全满零派发、重放排序、流式提交前换部署/提交后固定 writer、Responses 单计划与 shim/native 边界、取消零派发、响应头实际 Target。
- 文档同步：CONFIGURATION.md 评分章节改写为 two_stage_v1/routing_profiles；02_CURRENT_ROUTING 第 2/5 章更新并标注旧公式退役；09/CAPABILITY_MATRIX 更新 CAP-012/016/017/018/019/021/027/059 及测试引用；10_TESTING 增补新版测试行。
- 验证：`scripts/check-docs.sh`、`go vet ./...`、`go test -count=1 ./...`、`go test -race -count=1 ./...`（含 TestTwoStage）、`gofmt`、`scripts/compare-legacy-algorithms.py --baseline 9b8857d` 通过；build/version/smoke 见本轮 gate 记录。此为"两阶段第一段真实链路本地验收"，不关闭 TASK-11/12/13/14 或整个 M2：半开探针、TTFT、Retry-After、跨 failure domain 备用、完整预算、成本预留、新版 Judge、可重放观测快照仍在 B 系列；服务能力门禁维持 Direct-only。未提交/推送、未运行远端 CI、未调用真实 provider。

### 2026-09-12：B 系列完整 M0/M2 契约与 auto_v1 服务门禁

- B01 Profile 边界：routingProblems 数值上界（权重 1000/尺度 1e6/延迟尺度 1 天/token 1e6/图像 1e8/容量 1e6）、权重和有限、定价有限性；route 不能同时设置 profile 与 weights，applyDefaults 不再为 profile 路由物化预设权重；route 级 score_normalization 任何类型都被拒绝；UnknownHistory 显式标记，native 状态请求不声称完整 context 可行性。
- B02 健康：AccountHealth 半开单探针（BeginAttempt/ReleaseProbe，成功关闭/失败重开/取消释放）；Retry-After（秒/HTTP-date/非法忽略/5 分钟上界）首次失败即冷却；真实 TTFT 进入 128 窗口 nearest-rank p95，流式评分优先 TTFT；同层重选优先跨 failure domain 且不越获准范围；删除旧 DeploymentScheduler.SelectTarget。
- B03 亲和：prefix 键纳入 tools/tool_choice/role 结构签名；Touch 只有真实 cached-token 证据才累计强度（普通成功仅刷新 recency）；固定观测快照 + 同 seed 重放逐位一致；Sticky 满载不粘死。
- B04 预算：ServiceSpec 版本化字段 max_parallel/max_probe_calls/max_background_calls/deadline_ms/max_intermediate_bytes/max_request_cost_milli；请求账本累计调用不因释放重置、TryAcquire 并行上限、probe/background 独立上限、中间结果空间超限明确拒绝；服务 deadline 覆盖准入排队与上游尝试（504）。
- B05 成本：唯一派发边界预留/结算（价率单位显式、known:true 零费率才是免费、未知价率配置上限时保守拒绝、缺 usage 保留预留）；trimPlanToBudget full→single_strong 只作用 direct/auto 且永不裁最终写手，Flow 超预算明确失败。
- B06 Judge：条件化触发（margin/complexity 阈值，缺省 0.02/0.62，显式 0 恒满足），触发轨迹记录降级原因；严格整体 JSON 解析、低置信弃权、候选限定逻辑 Model IDs；probe 走 enhancement 租约计入预算；/admin/v1/preview 用临时账本只探测不派发答题模型。
- B07 激活：multi_model 判定基于一次特征分析 + 固定尺度基础排名；auto 策略支持 moa_margin_threshold 分差条件；显式 always 保留协议错误；多模型计划超出请求预算时保持单模型（无未授权多模型派发）。
- B08 服务门禁：/admin/v1/capabilities 服务算法 open direct_v1 + auto_v1（single-model two_stage_v1、multi_model never、无多模型激活/旁路）；routeResourceClosure 要求服务的全部角色资源落在服务 targets 内；托管 auto 服务签名请求范围内执行、越权配置发布期拒绝且零派发。
- 验证：新增 routing_profile_test/breaker_health_test/affinity_replay_test/budget_test/judge_preview_test/activation_test 及扩展的 capability/managed 用例；Core vet/test/race 与 docs contract 通过；make check-product 与 smoke 见下一条记录。M2 的 TASK-10–14 第一段契约与执行已接通，但完整预算变体裁剪（Flow 内）、新版 Judge 与激活的全部 M2 验收子项随 M3 逐项收口；服务门禁开放 direct_v1/auto_v1 两个组合，其余仍拒发。

### 2026-09-12：M3 新版 Flow/Race（F01–F12）

- 新版 v2 flow 逐张实现并通过真实 HTTP mock 验收：parallel_synthesize_v2（显式 quorum、失败参考不进合成内容）、map_reduce_specialists_v2（结构化拆分 2..max_subtasks、不同子任务不同输入、非法拆分零 Map 派发、唯一 Reducer 稳定汇总）、parallel_judge_select_v2（匿名稳定编号、低置信/噪声按固定基础排名降级并标注 judge_degraded:*）、best_of_n_v2（分批采样 3+2、严格多数提前停、无多数显式聚合、结构化 normalizer）、propose_critique_revise_v2（结构化 issues、必要 critic 失败即失败、确定性合并）、serial_chain_relay_v2（stage ID 独立记账不去重 Target、中间失败即停）、verify_then_escalate_v2（pass/fail/abstain 三态、非 pass 全升级、verifier 崩溃不标 pass）、cascade_budget_v2（fresh retry、全部不可接受明确失败）。
- Race 与旁路：四类原 Race 保留独立定义；新增三态 Guard（pass/unknown/fail，unknown 不覆盖已知良好候选）并写入 xrouter.race.guard；hedged_race_v1（阈值前零备用、先完成者胜、落选取消）；judge_after_race_v1（race 后 Judge probe 复评、低置信回退 race 排名）；dual_path_tool_acting_v2（Actor 唯一工具所有者，Observer/shadow posthoc 剥离 tools）；shadow 保留 MaxShadowTargets 上限与 background 类预算。
- 服务放行（F12）：/admin/v1/capabilities 开放 mov_v2 算法组（上列 v2 flow + hedged/judge-after race + dual_path v2）；旧 v1 flow 仍可作未绑定路由运行但不可发布为模型服务；托管签名请求已验证 v2 flow 端到端执行（TestManagedMovV2ServiceGate）。
- 验证：flow_synthesize_test.go（F01–F04，9 用例）、flow_sequence_test.go（F05–F11，15 用例）、TestManagedMovV2ServiceGate；Core 全量 test、vet、docs contract 通过；make check-product 见下一条记录。M3 遗留：F12 的平台侧多模型服务示例与 UI 暴露随 U 系列收口；统一验收要求的性能测量在 D06。
- 未提交/未推送、未运行远端 CI、未调用真实 provider。

M1/M2 第一段/M3 v2 Flow 本地验收通过；继续 U 系列 Console/Platform 完整流程。

### 2026-09-12：全面 bug 复查修复轮

- **探针泄漏（实证修复）**：成本上限拒绝与 journal 初始化失败两条路径只释放租约、不归还半开探针，导致刚恢复的账号 `probeHeld` 永久滞留、直至重启不可用。新增 `releaseAccountProbe` 统一归还；回归测试 TestBreakerProbeReleasedOnCostCapRejection 实证修复前后行为。
- **归档账面（实证修复）**：`/api/usage` 此前只读 attempts 明细，月份归档后账面消失。读路径按同一权限口径并入 usage_summary（request_id 过滤时不并入，因聚合行无法按请求归因），响应新增 archived_periods；usage_summary 补 estimated_attempts 列（v8 未发布，直接修正迁移）并在归档 INSERT/UPSERT 中计入。TestRetentionArchivePreservesAggregates 扩展为验证合并后账面（attempts/known/unknown 与 archived_periods）。
- **deadline 含排队**：服务 deadline ctx 前移至准入之前，排队等待消耗同一 deadline；排队中到期返回 504，准入自身队列超时仍为 429（新增 ErrAdmissionQueueTimeout 哨兵区分）。TestBudgetDeadlineIncludesAdmissionQueue 全栈验证。
- **流式 shadow 绑定实际主尝试**：handleTwoStageStream 的旁路改为在成功判定之后启动一次，exclude 为实际成功目标；失败尝试不再触发旁路。
- **probe/enhancement 分账**：新增 WorkClassProbe，max_probe_calls 只约束路由 Judge 类探测；flow critic/race 升级保持 enhancement，仅受累计 max_calls 约束。budget 测试同步正反例。
- **评测运行终态不可变**：已结束（completed/failed/canceled）的 eval_run 拒绝追加结果（409）。TestEvalRunResultsImmutableAfterFinish。
- 验证：两模块 vet/test/race、双前端 check/build、docs contract、make check-product 全绿（结果见下一条记录）。评测执行器、静态扩展接口、Console 表单化、默认保留自动化、内存维度性能测量仍未实现，需要先做方案或授权。

### 2026-09-12：U 系列界面补齐与 D 系列交付准备（本地候选）

- U01/U02：Console 资源目录新增 Routing Profile 与模型服务标签（服务行内显示能力契约 direct_v1/auto_v1/mov_v2 与可发布状态）；Runtime 页新增路由试算卡（Plan 零调用 / Preview 显式标注可能产生 Judge 用量，托管 Console 拒绝 preview）。Admin 新增 GET /admin/v1/routing_profiles 与 /admin/v1/services。
- U05：Platform 评测（SQLite v7：eval_datasets/samples/runs/results）。数据集 admin/team_admin 管理、member 只读本团队；评测运行必须引用真实 active revision，不接受任意历史配置回跑；结果与真实 attempt_ids 关联；重复提交由唯一约束去重。前端新增批量评测页。
- D01：保留与聚合（SQLite v8：usage_summary）。归档把截止月份前明细聚合 UPSERT 进汇总表后同事务删除；不改归属月份、unknown 计数不补零；重复归档幂等不重复累加；管理员 retention API 拒绝当前月/未来月。
- D02：成套备份回迁验收——Core 整 state_dir 拷贝到全新路径后 active revision/回滚链完整；Platform SQLite 冷备到新目录后团队/用量/游标一致且重复补拉不重复计账。Core 崩溃边界（SIGKILL/ACK）继续由 smoke-recovery 覆盖。
- D03：双制品版本注入——xrouter-platform 新增 -version 与 ldflags 注入，Makefile 双目标同源标识；release-snapshot 五平台归档同时包含双二进制与共享 SHA256SUMS；已验证从新提取目录运行 -version。
- D04：新增 platform/Dockerfile（独立构建上下文、SQLite VOLUME、非 root）与 make docker-platform；docs/OPERATIONS 增补 Platform 镜像部署、单实例约束与密钥说明。本机无 Docker daemon：镜像已定义但未实测构建/运行，部署前须自行验证。
- D05：release.yml 发布门禁补齐 Platform 模块 vet/test/race、Platform 制品版本 smoke；五平台打包加入 xrouter-platform。actionlint 与 YAML 校验通过；未推送分支、未触发远端运行（外部验证待授权）。
- D06：内核性能测量（performance_test.go）：静态两阶段规划 10/100/1000 候选 ≈1.0ms/0.8ms/7.9ms（含测试首次编译路径），live resolve 基准 52.7µs/296µs/2.43ms 每次规划（单机 Apple Silicon，仅本地计算，不含上游等待）。测量记录于 performance_test.go，可在 CI 复跑。
- 本地候选状态：make check-product 全绿（两模块 vet/test/race、双前端构建、三套 mock 闭环）；release-snapshot 产出双制品包。工作树仍未提交/未推送：提交、tag/Release、GHCR、真实 provider 与生产部署等待明确授权。人工复查项：B 系列数值默认（cost_scale 量级）、D04 Docker 实测、评测 UI 的真实浏览器走查。
原完整算法目标继续保留在 `docs/design/`；`schema_version`/类型存在不是算法完成标志。

### 2026-09-13：外部复查修复轮（9 项问题 + 4 项声明收回全部核实并修复）

- **listEvals 单连接死锁（P1）**：`SetMaxOpenConns(1)` 下迭代 rows 期间嵌套 `teamAccess` 查询永久阻塞。权限过滤改为单查询 EXISTS 子查询；新增 member 角色列表端点回归（此前只测过单数据集 GET，死锁路径零覆盖）。
- **归档删未终态尝试（P1）**：归档聚合与 DELETE 均排除 `phase='started'`（终态回填依赖同表 started 行配对，提前删除会让迟到终态永久卡住归集游标）；`retentionStatus` 暴露 started_attempts；回归覆盖 开始→归档→迟到终态→再次归档 全链。
- **成本结算（P1）**：结算只认真实存在的 usage——指针解析区分“字段存在但为 0”与“缺失”，缺 usage 保留预留；同时解析 Chat `prompt/completion_tokens` 与 Responses `input_tokens/output_tokens`（原生 Responses 此前恒结算为 0）。TestCostSettleRequiresUsageAndParsesBothProtocols。
- **探针泄漏补漏（P1）**：`BeginAttempt` 之后 TPM 参数校验/marshal 失败/TPM 限流四个早退绕过释放；统一 fail 出口归还探针。TestBreakerProbeReleasedOnTPMRejection。
- **verify abstain（P1）**：无升级目标时 fail/abstain 一致显式失败，不再把未经验证的原答案当 200 返回。TestFlowVerifyV2AbstainWithoutEscalationFails。
- **auto 范围耗尽（P2）**：保留最后一次真实上游结果（429/503 透传，不再被“无可用部署”掩盖成 502）；每次真实派发逐次计 target 指标（executor 不再重复记录）。相关 502 断言更新为透传语义。TestAutoExhaustionKeepsLastUpstreamError。
- **评测结果关联（P2）**：sample 必须属于 run 数据集、service 必须存在、attempt_ids 必须已归集；`UNIQUE(run_id,sample_id)`（v7 未发布直接修正迁移）+ 重复 409。
- **门禁与 planner 脱节（P1）**：compileMoVPlan 补齐全部 11 个放行 flow 的静态计划分支（含精确 MaxCalls 上界与资源闭包校验）；best_of_n_self_consistency_v1/propose_critique_revise_v1 两个旧分支在重写中一度丢失，golden 失败后已恢复。TestStaticPlanCompilesAllPublishableMovFlows。
- **中间字节硬上限（P2）**：非流式读路径按请求剩余预算 `remaining+1` 硬限读取，超限失败并标记 ErrIntermediateSpace（不可重试）；流式仍受全局 max_upstream_body_bytes 约束；CONFIGURATION.md 同步语义。
- **交付收口**：package-current / release-snapshot / release.yml 改为打包带 Console 的 Core 与带 Web 的 Platform（-tags webui，`$(WEBUI_STAMP)` 去重 web 构建）；release test job 补 WebUI 构建 smoke；`make docker-platform` 上下文由 `platform/` 改为仓库根（与 Dockerfile COPY 路径一致，GHCR job 本用根上下文）。Docker 仍无本机 daemon 未实测。
- 状态口径：F01 的 reducer 实时流式未实现（入口统一 400）；评测执行器未实现；M5 联合备份回迁链路未覆盖。本轮后 Core/Platform 全量 test + race、双前端 check/build、docs contract、make check-product 重跑（结果见下）。
- **第三轮自查加固（2026-09-14）**：修复探针过度释放竞态——`BeginAttempt` 改为双返回值 `(allowed, held)`，`Lease.heldProbe` 记录持有者，journal 失败/取消/成本拒绝四条路径只在真持有时归还（`probeHeld` 是共享单标记，健康路径放行不持锁，无条件释放会误清并发另一请求的探针）；`attemptReadLimit` 修正 off-by-one（恰好等于剩余预算的响应可通过并耗尽预算）；`.dockerignore` 排除 web/node_modules（docker-platform 根上下文不再携带 195MB 依赖目录）。新增 TestBreakerProbeHoldOwnership；全量 test/race、check-product、smoke-local 复跑通过。
