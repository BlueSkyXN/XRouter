# Platform 与 Console：当前实现

Core 可独立提供路由和 Console。需要通过团队、项目和应用管理模型服务时，再启动 Platform。有关版本差异和待验范围，见[实施状态](IMPLEMENTATION_STATUS.md)。

## 构建与验证

```bash
make build                     # Core API/CLI，不需要 Node
make build-platform            # Platform API
make build-console             # Core + Console
make build-platform-web        # Platform + Web
make test-platform
make smoke-console             # 含 UI 的 Core 独立闭环，无 Platform/SQLite
make smoke-recovery            # 两个临时进程的强杀、ACK 与排空演练，macOS/Linux
make smoke-restore             # 在新目录接续运行版本、凭据、游标和未确认事件
make check-product             # Core / Platform / web / mock 集成
```

Platform 是独立 Go module，要求 Go 1.27。根 `go test ./...` 不覆盖它。
首次 Go/npm 安装需要网络。`make smoke-platform` 重建 API 制品并运行临时 Core、
Platform、SQLite、mock provider；测试结束清理，不调用真实供应商。
`make smoke-console` 构建含 UI 的 Core，再验证独立 Console 登录、资源、Plan、凭据热换、
CAS 发布/回滚、推理、调用检索与重启；只启动 Core 和 mock。已有最新 UI 二进制时可直接运行
`python3 scripts/smoke-console.py`；`--serve` 在验收后保留临时浏览器夹具，结束进程会清理。
不要把 `go test ./...` 与删除重建 node_modules 的 npm ci 并行；根 Go 包扫描可能遇到临时缺失目录。

## Core 侧配置

在 canonical config 上设置 `mode=managed`、`server.state_dir`、`admin.enabled=true`，并分别配置：

| 字段 | 环境变量示例 |
|---|---|
| `auth.api_keys_env` | `XROUTER_PLATFORM_API_KEY` |
| `admin.api_keys_env` | `XROUTER_ADMIN_KEY` |
| `admin.platform_keys_env` | `XROUTER_PLATFORM_ADMIN_KEY` |
| `managed.signing_key_env` | `XROUTER_PLATFORM_SIGNING_KEY` |
| `server.secret_key_env` | `XROUTER_SECRET_MASTER_KEY` |
| `console.password_env` | `XROUTER_CONSOLE_PASSWORD` |

签名 Key 至少 32 字节；master key 是 base64 编码的 32 字节随机值。
各角色 Key 分开注入；托管模式还检查推理、Admin、Platform writer 三类 **实际 Key 值**不能重叠，
不仅检查环境变量名称。验证错误不含 Key 值。不提供硬编码默认值、不自动轮换。
设置 `console.enabled=true` 后在 Admin origin 的 `/console/` 登录。
Console 使用独立密码和 HttpOnly cookie，不向浏览器提供 Admin bearer。

## Platform 启动环境

| 环境变量 | 作用 / 默认 |
|---|---|
| `PLATFORM_LISTEN` | `127.0.0.1:8090` |
| `PLATFORM_PUBLIC_URL` | `http://127.0.0.1:8090`，也用于 Origin 检查 |
| `PLATFORM_DB` | `platform-data/platform.db` |
| `PLATFORM_TIMEZONE` | 新库默认 `Asia/Shanghai`；已有库未指定时读取已保存组织时区 |
| `PLATFORM_ADMIN_USER` | 空库初始管理员，默认 admin |
| `PLATFORM_ADMIN_PASSWORD` | 仅首次初始化需要，至少 12 字符 |
| `XROUTER_URL` | 默认 `http://127.0.0.1:8080` |
| `XROUTER_ADMIN_URL` | 默认 `http://127.0.0.1:8081` |
| `XROUTER_PLATFORM_ADMIN_KEY` | Core 的 Platform writer Key |
| `XROUTER_PLATFORM_API_KEY` | Core 的推理服务 Key |
| `XROUTER_PLATFORM_SIGNING_KEY` | 与 Core 一致的签名 Key |

```bash
./dist/xrouter -config config.local.json
./dist/xrouter-platform
```

`-max-inflight` 设置单进程入口并发上限，默认 200。团队、项目、应用、Key 的
`max_inflight` 同时生效，默认分别为 100、50、10、10；任一层满载返回 429。
`-request-timeout` 设置推理总时限（Go duration，例如 `120s`），默认 120 秒。
时限从推理入口开始，包含正文读取、数据库检查、Core 等待及流式转发，不在上传完成后重置。
慢正文超时返回 408，正文超过 4 MiB 返回 413；Core 响应头前耗尽时限返回 504。
已经输出的流不会追加伪造 JSON 错误或重试；取消会传给 Core。读写 deadline 在请求结束时清除，
不污染 keep-alive 后续请求。管理 JSON 正文读取另有 30 秒默认时限。

`-timezone` 覆盖 `PLATFORM_TIMEZONE`，接受明确 IANA 时区名称或 `UTC`，不接受依赖机器的 `Local`。
首次配置持久保存到 SQLite；后续启动未指定时读取保存值，显式指定不同值则拒绝启动，
不重新计算历史月份或混用新口径。v6 迁移为已有用量/事件/游标的旧库保留 `Asia/Shanghai`；
无归集历史的新库可选择其他时区。有用量却丢失时区设置时需要恢复匹配备份，不自动补默认值。
当前不提供变更既有组织时区的数据迁移；确需变更需单独规划历史分月迁移。
制品内嵌标准库 tzdata，不依赖宿主机恰好装有 zoneinfo。页面从后端读取组织时区和默认月份，
不以浏览器时区或固定上海月份替代后端口径。

生产入口使用 HTTPS，Core Admin 保持在受保护网络。数据库、状态目录和真实环境配置不进 Git。

## 当前使用流程

1. 创建团队、项目、应用；按需要创建用户并添加团队成员。
2. 创建上游凭据版本，把返回 ID 写入 Account 的 `credential_ref.secret`。
3. 在服务目录绑定 Route，选择允许的 Target，设置调用上限及可选的单请求预算。资源表单和高级 JSON 编辑同一份配置。
4. 团队授权服务，再授权应用；创建应用 Key，Key 的服务范围只能进一步缩小。
5. 读取完整配置和当前 revision，保存草稿，再校验并发布同一版本。保存时固定启用的模型服务和预算。发布时用预期运行版本做并发检查，之后回读实际生效的版本。
6. 应用用平台 Key 和公开服务 ID 调用 Chat/Responses；查看每次实际尝试与已知/未知用量。
7. 已发布账号可显式发现 `/models`；结果不自动保存。Target 的连接测试必须确认可能产生用量，只发送一次固定短请求，不自动重试。
8. 轮换时先创建新凭据版本，再保存/发布引用；回滚恢复旧运行版本及凭据，Key 和历史消耗不变。Key 禁用可恢复，回收永久删除验证摘要并保留历史消耗。

服务可以绑定符合 Core 发布条件的 `direct_v1`、`auto_v1` 和 `mov_v2`。先查 `GET /api/capabilities` 中对应路由的检查结果，再校验准备发布的完整配置。旧版独立路由能执行时，也要另行确认它是否可以发布为服务。Core 在启动、校验和应用配置时检查所有角色实际可用的目标范围。

服务预算由服务目录维护。创建和修改服务时可设置以下整数。修改时只提交变化的字段；降低调用上限时要同时降低超过新上限的并行、探测和后台上限。校验未保存的编辑、保存草稿或直接发布完整配置时读取当前目录。校验或发布指定的草稿版本时使用保存时的服务和预算。调整目录后，要重新保存、核对并发布新草稿才能让调整生效。

| 字段 | 取值 |
|---|---|
| `max_calls` | 1 到 1,024，创建时省略默认为 32 |
| `max_parallel`、`max_probe_calls`、`max_background_calls` | 0 到 `max_calls`，0 沿用 Core 缺省规则 |
| `deadline_ms` | 0 到 600,000 毫秒，0 沿用 Core 缺省规则 |
| `max_intermediate_bytes` | 0 到 1 GiB，0 沿用 Core 缺省规则 |
| `max_request_cost_milli` | 非负整数，单位为千分之一计价货币，0 不设单请求成本上限 |

`quota=null` 表示该层不附加限制，0 表示禁止消耗；按已保存组织时区（默认 Asia/Shanghai）的自然月、**每次实际尝试开始月份**归集。
终态跨月/迟到不改变该尝试的归属；同一业务请求的不同尝试若在不同月份开始，会分别计入对应月份，
但始终通过 request_id 关联。旧库的 period 保留原值，不重算历史。
仅 `usage_state=known` 的有效非负总量计入软配额；estimated 单列、unknown 不当作零或已知。
团队/项目/应用/Key 停用后拒绝新请求，不取消正在运行的调用。并发及迟到事件可造成软配额超额。

Platform 显式拒绝客户端 `X-XRouter-*` 调度头和正文/extra_body 的 `xrouter` / `_xrouter*` 控制字段，
不只是不转发。正常 `X-Session-ID` 经 Core 绑定签名应用命名空间，不以客户端自报 user/request ID 归属用量。

凭据删除保护包括活动版本和 **所有保留 revision**，不限于最近回滚版本。保留配置损坏、schema 不匹配或
摘要与文件名不一致时拒绝删除，需先恢复匹配状态；不假设该版本没有引用。凭据明文无回读接口，
读取加密文件上限 64 KiB，nonce/ID/时间元数据或 AES-GCM 校验失败均报错。上传正文期间不占配置写锁。

## 新接口契约

| Core Admin 接口 | 行为 |
|---|---|
| `GET /admin/v1/capabilities` | `xrouter.capabilities.v1`；可发布服务算法及当前 Route 的门禁结果 |
| `GET /admin/v1/runtime/previous` | 当前可回滚前驱的 `revision_id` 与脱敏的 `manifest`，无前驱返回 404 |
| `GET /admin/v1/runtime/operations/{id}` | 持久 `xrouter.operation.v1` 回执；404 只代表尚未观测，不代表未执行 |
| `POST /admin/v1/runtime/operations/{id}/cancel` | `{expected_active_revision}`；已结束则返回回执，未观测则 CAS 写取消墓碑，阻止迟到提交；不回滚配置 |
| `GET /admin/v1/secrets` | 仅凭据元数据 |
| `POST /admin/v1/secrets` | `{value}` 创建 AES-GCM 不可变版本 |
| `DELETE /admin/v1/secrets/{id}` | 删除未被活动/保留版本引用的凭据 |
| `GET /admin/v1/events?after=0&limit=200` | 持久调用记录；limit 1..1000 |
| `GET /admin/v1/calls` | `xrouter.calls.v1`；只读查询仍保留的尝试元数据，limit 1..200，不 ACK；详见 Console 章节 |
| `POST /admin/v1/events` | `{producer_id, sequence}` 确认已入库的连续位置 |
| `POST /admin/v1/accounts/{id}/discover-models` | 已发布账号的模型发现；不修改配置 |
| `POST /admin/v1/targets/{id}/test` | `{confirm:true, kind:"chat"}`；kind 也可为 responses，一次上游尝试并归集用量 |
| `/console/api/*` | Console 会话访问同一 Admin 实现 |

| Platform 会话接口 | 行为 |
|---|---|
| `GET /api/capabilities` | 管理员读取 Core 能力，不在 Platform 重新计算 |
| `GET /api/audit` | 平台管理员审计查询；`before` 整数游标，`limit` 默认 50、范围 1..200；按 action/object_id/user_id/operation_id 精确过滤 |
| `GET /api/usage` | 会话权限内的自然月/月份范围汇总、稳定游标分页、应用/团队/项目/服务/请求精确过滤；详见下节 |
| `PATCH /api/users/{id}` | 平台管理员设置 enabled/role；不能停用或降级当前管理员 |
| `PATCH /api/apps/{id}` | 应用管理员设置 enabled/quota/max_inflight/name/owner_id；负责人须符合团队范围 |
| `POST /api/validate` | 管理员校验完整 manifest，按当前目录填入服务，不保存、不发布、不调用回答模型 |
| `POST /api/drafts/{id}/validate` | 管理员提交 `{draft_version,expected_revision}` 校验已保存的草稿。版本或草稿基线不匹配时返回 409。只校验配置，运行版本的并发检查在发布时执行 |
| `GET /api/drafts`、`GET /api/drafts/{id}` | 管理员读取草稿列表/当前草稿版本 |
| `POST /api/drafts` | `{id?,expected_version,base_revision,manifest}`；新草稿版本为 0，更新需 CAS；每次保存留不可变版本 |
| `POST /api/publish` | `{draft_id,draft_version,expected_revision}` 或 `{manifest,expected_revision}`，不能混用 |
| `POST /api/rollback` | `{expected_revision}`；回滚到 Core 前驱版本 |
| `GET /api/releases` | 发布意图、结果、运行版本及草稿版本 |
| `POST /api/releases/{id}/resolve` | `{confirm:true,expected_revision}`；管理员显式核实/结束待定操作，不重新 apply |
| `GET /api/memberships?team_id=…` | 管理员和该团队管理员读取成员标识、用户名与启停状态 |
| `GET /api/grants?team_id=…`、`GET /api/grants?app_id=…` | 指定一个团队或应用，返回各项 `service_id` 和 `effective`。管理者可核对上级授权撤回后仍在目录中的分配；普通成员只看到有效项 |
| `GET /api/upstreams/{resource}` | 管理员只读已发布的账号、目标或健康状态，分别使用 accounts、targets、health |
| `POST /api/accounts/{id}/discover-models`、`POST /api/targets/{id}/test` | 管理员调用 Core 对应发现/测试接口 |
| `DELETE /api/keys/{id}` | 仅有该应用管理权限的会话可回收 Key |
| `DELETE /api/secrets/{id}` | 平台管理员请求 Core 删除未引用凭据版本，先持久审计意图；Core 仍保护保留版本的引用 |

## Console 独立管理与调用检索

Console 的运行概览展示 active/previous revision、持久化状态、六类生效资源数量、租约计数、
日志空间/待终结数及账号观测。没有样本明确标记“尚无样本”，不把初始健康值当作调用验证。
资源目录按选中页读取 Provider、Account、Model、Target、Pool、Route。可以用表单和高级 JSON 核对同一份 manifest，比较当前配置、草稿和仍可回滚的前一版。调用详情按 `request_id` 追踪实际尝试，已记录的 `plan_id` 和 `node_id` 可用于区分同一目标的多次执行。旧记录没有节点标识时保留为空。

独立部署在启动配置中设置 `mode=standalone`、`admin.enabled`、`console.enabled`、独立 Admin Key
和 Console password 环境变量。可恢复调用检索还需要 `journal.enabled=true` 与 `server.state_dir`；
SecretStore 需要显式 master key。浏览器只有 HttpOnly 会话，不持有 Admin bearer 或已保存的上游明文 Key。
托管 Console 后端仅允许读取以及零外部调用的 Plan/validate；发布、回滚、凭据修改、ACK、网络探测和 preview
均被拒绝，不能因部署时将两个身份误设成相同 Key 而升级 Console 会话为 Platform writer。

启用持久状态时，Console 的 apply/rollback 自动生成 Core operation_id，先在当前标签页 sessionStorage
保存 ID/种类/预期版本，再发送一次；不保存 manifest、prompt 或凭据。网络错误保留待定操作，阻止新的
页面发布/回滚，可查询回执或显式核实并取消尚未执行的操作。刷新页面继续核实，不自动重发。
标签页会话关闭后这份本地指针可能丢失，Core 回执仍持久保留，可用已记录的操作 ID 经 Admin API 查询；
这不是跨浏览器操作历史目录。无 state_dir 的临时模式仍允许原 CAS 修改，但明确没有重启恢复和持久回执。

`GET /admin/v1/calls`（Console 为 `/console/api/calls`）支持 request_id、app_id、service_id、
runtime_revision、target_id 精确过滤（每个字段最多 16 KiB，与日志记录上限一致）；limit 默认 50、范围 1..200，使用 next_cursor 继续分页。
响应包含 schema、scope=retained_attempts、as_of、snapshot_sequence、retention、summary、data、next_cursor。
data 每行包含最新 record、首次保留序号、started_at 和 start_retained；明细展开显示实际 request/attempt、
资源、work_class、runtime revision、阶段、耗时和用量，不保存完整 prompt、回答或工具内容。

查询使用已同步追加记录的可重建内存索引，不依赖普通诊断事件 buffer，不新增数据库；消费接口仍读取磁盘日志。
按首次保留序号倒序分页，终态更新不移动位置，新开始尝试不插入旧分页范围。终态与汇总在后续页可能更新，
不是跨请求冻结所有字段的快照。游标绑定筛选和 producer/回收边界；来源变化、回退或回收导致窗口变化时返回
409 / call_cursor_expired，刷新查询，不静默跳过。查询本身不 ACK、不触发上游、不恢复已回收的记录。

retention 显示 producer、pruned_through、last_sequence、acknowledged、history_pruned 和空间。
有 history_pruned 时，无匹配不能证明从未调用；某次尝试的 started 已回收而 terminal 尚在时，
started_at=null、start_retained=false，不猜开始时间。summary 只统计当前筛选和保留范围，未知/估算不当零或已知。
即使所有已观测尝试均结束，也不能据此保证整个业务请求已结束或供应商费用完整。
当前日志没有持久化完整 TypedPlan；Console 不生成事后 Plan 来冒充历史执行计划，该关联仍属 M2/M3。

## 用量查询与可靠归集

`GET /api/usage` 默认查询当前自然月；可指定 `month=YYYY-MM`，或成对指定
`from_month`、`to_month`（包含首尾，最多 12 个月），两种形式不能混用。
可按 `app_id`、`team_id`、`project_id`、`service_id`、`request_id` 精确过滤。
每个筛选都叠加当前后端权限；指定无权应用返回 403，其他范围筛选不扩大授权。
`limit` 默认 50、范围 1..200；下一页传 `before=next_cursor`。

响应包含 `summary`（单元素数组）、`data`、`next_cursor`（无后续页为 null）、
`as_of`、`from_month`、`to_month`、`period_basis=attempt_started`、`timezone`。
summary 覆盖整个筛选范围，不受分页影响；已知总量、估算总量/次数、未知次数和进行中次数分别返回。
未知包含进行中尝试；不能把 known_tokens 当作所有实际调用的完整总量。
明细以首次归集时的不可复用整数 ID 倒序，终态更新不改变位置。页间并发归集可能更新汇总和终态，
但不会把新插入记录挤入旧游标后面；刷新首页查看新尝试。不是冻结所有后续页的跨请求数据库快照。

`last_sync` / `ingestion.last_successful_poll` 仅是本次启动后最近成功补拉/确认时间，
不是“所有调用已完整结算”。管理员还可看持久 committed_sequence、committed_at、last_event_at，
以及最近 Core 状态观测的 producer、sequence、observed_at 和 backlog_lower_bound。
积压是最近快照下界，不是 Core 的实时队列长度；最后事件时间是源记录时间，不保证系统时钟单调。
旧库缺少 last_event_at 时留空，不猜测补全；普通成员不获得全组织日志序号。

调用记录的 `phase` 与数字 `status` 表示 HTTP 尝试，不表示回答质量或生成成功。原生 Responses 新增可选
`response_status=completed|failed|incomplete`，独立呈现观测到的生成终态；HTTP 200 内的 failed/incomplete
不会被抹成成功，也不触发流式重放。终态或 usage 没观测到就保持缺失/未知，不回填旧记录。
失败/不完整生成中可确认的 Token 仍计入已知用量。该可选字段在新 Core/Platform 中同时支持；
旧版 Platform 的严格解析器会拒绝新增的事件字段。升级时先暂停新输入并按[成套回迁](RESTORE.md)保留可回退的配套状态，再升级 Platform 与 Core。若需要分开替换，先准备新版 Platform，确认归集兼容后再启用新版 Core。核对生产者标识、游标、运行版本和未确认事件后恢复请求。

回迁时，历史草稿仍保留保存当时的路径。托管 Core 校验 Platform 的发布内容时使用本次启动的状态目录查找凭据；直接用普通 Admin 身份校验完整启动文件时仍检查文件指定的目录。校验不会把新路径写回草稿。

归集校验 xrouter.call.v1 的版本、producer、连续序号、确定 event_id、身份、work_class、
阶段及用量类型；不接受任意内容字段。同序号重读必须与原记录规范 JSON 一致，否则报冲突。
尝试只允许 started→completed/failed/interrupted，终态不能更换应用/服务/资源/revision，
不能用孤立终态或重复结束覆盖原尝试。去重事件、尝试状态、游标在同一 SQLite 事务提交后才 ACK。
数据库写入/提交失败不 ACK；ACK 响应失败不回退持久游标，下一轮只补拉/确认，不重放推理。

源 producer 改变、Core 回退到游标之前、本地游标落到 Core 已确认范围之外、记录缺口或冲突时，
归集报错且不自动切换或跳过。需核对匹配的 Core 状态与 Platform 数据库备份；不要手改游标补零。
按[恢复指引](RESTORE.md)核对同一批次的 Core 状态和 Platform 数据。运行 `make smoke-restore` 可用合成数据演练迁至新目录、重启、补拉和回滚。缺失的未归集记录不能从汇总数还原。

## 权限与操作审计

| 操作 | 平台管理员 | 团队管理员 | 普通成员 |
|---|---|---|---|
| 用户/角色、团队设置、团队服务授权、成员关系 | 可管理 | 不允许 | 不允许 |
| 项目/应用设置及应用服务授权 | 可管理 | 仅已加入团队；应用授权不能超过团队授权 | 不允许 |
| 应用 Key 创建/启停/回收 | 可管理 | 仅已加入团队 | 仅本人负责且仍属于该团队的应用 |
| 用量查询 | 全组织 | 已加入团队 | 本人负责且仍属于该团队的应用 |
| Core 资源/凭据/发布/发现/显式测试/审计查询 | 可管理 | 不允许 | 不允许 |

角色、成员关系、应用负责人变化在后续请求中生效；管理写入在读取完整请求后，在同一
SQLite 事务重新校验会话/权限、写业务数据并追加审计。审计失败时本地修改全部回滚，
不返回新 Key 或成功会话。审计不保存密码、Key/验证摘要、模型请求或 Core 原始响应。
已发放的 API Key 属于应用：停用用户或调整负责人不会自动回收应用 Key；需要停止其调用
时显式停用 Key 或其应用/项目/团队，不擅自改变已发放凭据的生命周期。

审计记录包含操作者、操作、对象、时间、结果、关联操作 ID 与受控元数据。
本地写入使用 `committed`；旧记录标为 `legacy`，不补猜历史结果。
创建/删除凭据、发现模型、显式测试采用“意图先落盘 → 调用一次 Core → 保存结果”：
`intent`、`completed`（Core 已响应，不代表模型测试通过）、`rejected`、`unconfirmed`。
网络不确定、进程退出或结果审计写入失败时，`admin_operations` 保留 `unconfirmed`，
页面同时显示该操作最新状态；不会自动重新调用 Core。响应中的 `audit_operation_id`
仅用于查询审计，不是重试令牌或 Core 发布操作 ID。204 响应使用 `X-Audit-Operation-ID`。

分页响应为 `{data,next_cursor}`，下一页将 `next_cursor` 作为 `before`；没有下一页为 null。
审计页面位于 Platform 的“操作审计”，仅管理员可见；直接请求接口同样执行角色限制。

## 发布操作回执

托管 apply/rollback 除预期 revision 外还必须带 `operation_id`（`op_` 加 20..100 个
字母、数字、下划线或连字符）。Platform 自动生成 ID，在同一事务中保存发布意图与审计后
才交给 Core。Core 绑定操作种类、预期版本和规范请求摘要；同 ID/同请求只返回旧回执，
不同请求复用 ID 返回 409。回执不保存 manifest 或凭据明文。

发布状态包含 `publishing`、`active`、`superseded`、`conflict`、`failed`、`unconfirmed`、
`canceled`、`resolved_unknown`。超时或非确定 5xx 返回 202 / `unconfirmed` 并阻止新的
发布与回滚；后台查询操作回执，**不自动重新 apply**。已提交的回执即使不再是当前/前驱
版本也可证明曾生效；仅观察到相同 revision 不再用来证明新操作成功。

页面“核实并结束”会读取已完成回执，或在 Core 持久写取消墓碑；取消成功后迟到请求也被拒绝。
SQLite v2 及更早的无操作 ID 待定记录不会伪造回执：只有新版托管 Core 已强制拒绝无 ID
写入、管理员明确确认当前 revision 且 Core CAS 核对通过时，才可转为 `resolved_unknown`，
保留“历史结果未知”，不推断旧发布成功或失败。独立模式/旧 Core 不提供该历史解锁路径。
回滚恢复运行配置与凭据引用，不恢复平台身份、Key、用量或审计。

Platform 推理头为 `X-XRouter-Context: base64url(json).base64url(hmac)`，HMAC 材料为编码后的 JSON。
`xrouter.context.v1` 包含 request_id、app_id、service_id、revision、expires_at、path、body_sha256。
正文摘要使用保留 JSON 数字的规范序列化。Core 校验上下文并限制所有实际 Target 调用。

## 恢复与限制

- Core 保存运行版本、加密凭据及分段调用日志；Platform 保存 SQLite WAL 数据库。
- Core `operations/pending.json` 在提交前持久；`state.json.operation_id` 与 active/previous
  同一提交点写入。重启时据提交标记归档为 committed 或 interrupted（未提交），不会重放。
  无法归档回执时暂停后续配置修改，避免丢失提交归属；`operations/` 必须随 Core 状态一起备份。
- 操作回执及取消墓碑不自动清理；恢复状态目录时必须保留，否则不能保证历史 ID 的去重/迟到阻断。
- SecretStore 与 master key 分开备份；丢失 master key 无法解密历史版本。
- 派发前同步记录 started；崩溃中的尝试恢复为 interrupted/unknown，不重新执行。
- Platform 在事务内去重和更新游标，提交后确认 Core。游标缺口不静默跳过。
- `scripts/smoke-recovery.py` 已提供真实子进程演练：Core 响应头前/流中强杀、Platform 流中强杀、
  SQLite 提交与 Core ACK 前后断连、发布已提交但响应丢失、日志终态空间预留满载。只处理脚本创建的
  临时进程和数据库，不访问真实供应商；不是物理掉电、成套备份回迁或生产容灾证明。
- SIGTERM/SIGINT 停止接收新连接。Core 最多排空 30 秒，Platform 最多排空 10 秒；到期关闭活跃连接，
  经 Platform 的取消传递到 Core。Platform 会等待 HTTP 排空/强制取消和归集循环退出后再关闭数据库、退出进程，
  不因 `ListenAndServe` 已返回就提前结束。Platform 停止后未补拉的终态在下次启动归集，不重发模型请求。
- 未确认日志不覆盖；空间不足暂停新派发。普通诊断事件仍为有界内存记录。
- Core ACK 只回收可删除的连续段前缀：最早待完成尝试所在段及其后缀一起保留，避免丢掉同段其他尝试的后续终态。删除失败同样停止回收后续段，磁盘压力可能因此持续。
- Core 重启拒绝未确认序号缺口、超长/损坏记录、已有段但缺少 producer 状态；只截去末段未完成的短尾记录，并以 interrupted/unknown 结束未完成尝试。I/O 失败后停止新派发，修复存储后重启恢复，不重试模型。
- Platform 启动时在事务内顺序迁移 SQLite，拒绝新于 v10 的库。v3 至 v6 依次增加发布回执、管理审计、稳定分页和组织时区，原始月份保持不变。v7 增加评测登记，v8 增加历史用量汇总，v9 增加[评测执行及尝试证据](EVALUATIONS.md)，v10 补齐模型服务的请求预算。旧服务保留原调用上限，其余预算默认值为 0。升级前保留匹配的成套备份。
- 未验证生产部署、真实供应商质量或费用、Docker、跨平台原生运行。
