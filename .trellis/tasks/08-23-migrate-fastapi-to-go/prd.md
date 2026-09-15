# 将 FastAPI 后端迁移到 Go

## 1. Goal

将 JoveMage 的主后端从 Python 3.13 + FastAPI 分阶段迁移为 Go 主服务，最终由 Go 独立承担 HTTP/API、业务编排、持久化、任务调度、渠道插件和运维生命周期；保留现有 Vue 管理台、OpenAI/Anthropic 兼容 API、账号池、渠道治理、媒体任务、注册机和部署能力。

用户价值：在不破坏现有客户端、账号数据、渠道能力、任务状态和管理台的前提下，获得可独立构建、部署、运行、恢复和维护的 Go 后端，并具备按 endpoint、model、channel 回滚的迁移能力。

## 2. Current baseline and progress accounting

### 2.1 当前架构事实

- Python 生产入口为 `main.py` → `api/app.py::create_app()`，仍是完整生产业务 owner、唯一正式 writer 和唯一后台调度 owner。
- Go 入口为 `cmd/jovemage/main.go` → `internal/app/app.go::New/Run` → `internal/httpapi/server.go`；Go 默认 shadow/只读，不默认接管正式流量。
- Go 与 Python 的运行时耦合目前只有迁移期 `internal/transport/curl_bridge.go` → `scripts/curl_cffi_bridge.py`；该 bridge 只承担上游 transport，不承担 Go 业务、账号、日志或持久化 owner。
- Turnstile/Camoufox/Patchright solver 继续作为独立 Python 服务；Go 迁移的是配置、健康检查和 HTTP client 边界，不重写浏览器自动化内部实现。
- `kie-openai/` 是独立 Go module，不自动并入 JoveMage 主后端。

### 2.2 必须区分的完成度口径

- **历史口径（不可复算，不作本轮完成度）**：整体 Python→Go 替换曾记约 50%～55%；Go 公共架构骨架约 85%；Go 正式生产 owner 切换约 30%～35%。这些百分比没有可复算分母，本轮不以它们作为进度依据。
- **本轮推进口径**仍是“垂直业务闭环”：一个域只有在 HTTP surface、业务编排、transport、结果/日志/usage、取消/恢复、parity 和 rollback 均有本地证据后，才计入该域的实质迁移进度；单独增加 repository、锁或文档不等于完成业务迁移。
- **下一已批准里程碑**是「核心 Go 可操作候选版本」，用 AC-M1–AC-M10 与需求—代码—证据映射衡量，而不是用架构覆盖率或测试数量。详细冻结见 `research/candidate-operable-version-2026-09-15.md`。

因此，当前项目不是停滞，而是已完成控制面基础并进入「核心 Go 可操作候选版本」接线阶段。后续不得用历史“架构 85%”代替整体迁移完成度，也不得用测试/文档数量代替可运行的业务闭环。

### 2.3 已完成或基本完成

- Go 单进程入口、生命周期、HTTP middleware、健康/version、静态资源兜底。
- `Authorization: Bearer`、`x-api-key`（Anthropic）、管理员/普通用户和 channel scope。
- ConfigStore 只读兼容：`CHATGPT2API_*`、`auth-key`、legacy flat keys、channel namespace、unknown fields、secret projection。
- JSON storage reader、storage backend degraded/unsupported 投影、账号/auth key/channel usage 兼容读取。
- Go channel registry/model catalog、ChatGPT/Firefly descriptor 和能力基础。
- OpenAI/Anthropic 错误 envelope、SSE encoder、取消和中途错误规则。
- AccountPool、freshness/快照基础、reservation、AttemptRunner、quota preflight、账号轮换、CircuitBreaker、RateBudget、内存 Usage Ledger。
- TaskManager 的 checkpoint/恢复、bounded worker pool、shutdown/drain、client task 幂等与终态脱敏投影已形成离线闭环；尚未成为生产任务 owner。
- Media Catalog、JSON index/tags、本地 BlobStore、safe path、Gallery 只读投影，以及本地 fake `ImageTaskDomain` 的 blob-before-catalog 写闭环已完成；真实 provider、WebDAV、视频和后台清理仍由 Python/deferred。
- Proxy profile/group/selector/lease/runtime status 的内存核心和脱敏只读投影。
- CallRecorder、RuntimeLogger、trace/request id 清洗、日志/usage/monitor 只读投影。
- ChatGPT shadow：`/v1/chat/completions`、`/v1/messages`、OpenAI/Anthropic JSON/SSE、默认关闭、账号策略接线和本地 curl_cffi bridge。
- Firefly fake transport/conformance 基础：credential、credits、probe、image/edit/video payload 和异步状态模型；未接真实 Adobe 网络或生产流量。
- 只读管理 API：settings、model catalog、storage info、accounts、account IDs、account groups、auth users、proxy、tasks、images、tags、storage、logs、runtime logs、monitor、usage、channel usage。
- `/v1/search` 与 ChatGPT web-search tool/model 分支已有本地 provider 注入、非流式/SSE、citation、取消、unsupported-tool 降级和默认关闭；真实 search provider 仍未接入。
- quota/freshness/probe 已有本地四态切片：`/backend-api/me` + conversation init fake transport、stale batch、durable accounts 回写与 admin `/api/accounts/probe`；默认组合根不装配真实 probe。
- 本地验证：Go tests、vet、build、Python bridge compile/unittest 和 diff check；不依赖 Docker、数据库或真实外网。

## 3. Product and migration requirements

### R1 — 兼容性优先

保持现有 Vue 管理台、主要 HTTP 路径、JSON 字段、错误 envelope、SSE、轮询、配置别名、账号/密钥/usage 数据格式和 `data/` 文件语义。迁移不能借机重做 UI 或改变客户端协议。

### R2 — Go 最终成为唯一业务 owner

最终 Go 必须能够独立启动、恢复状态、处理正式 API、运行任务和 scheduler、写入数据、输出日志和 usage，并在关闭 Python 主后端后仍保持产品核心能力。Python solver 可作为独立外部服务保留。

### R3 — 单 writer 和可回滚

迁移期间每个数据域只能有一个 writer。任何域切换顺序必须是：停止旧 writer → 创建快照 → 启用 Go flag/route → Go 单写 → 保留回滚窗口。禁止无界双写、两个 scheduler 同时消费同一任务或未验证就删除 Python fallback。

### R4 — 生产安全边界

- 不在本地运行或安装 Docker、Docker Compose、Podman。
- 不在本地安装或启动 PostgreSQL、MongoDB 或其他数据库。
- 本地验证只使用 httptest、本地 Python HTTP 服务、fake transport、临时目录和离线 fixture。
- 不访问真实 ChatGPT、Firefly、Vivify 或其他真实上游，除非未来单独获得真实上游验收授权。
- 日志、错误、trace、媒体元数据和非 admin 编辑 API 投影不得泄露 access token、refresh token、cookie、Bearer、password、API key、proxy credentials、clearance 或 raw base64。
- C3 激活前，`/api/accounts/ids` 是 raw access token 兼容端点；C3 激活后，为保持现有 Vue 账号页可用，admin-only `GET /api/accounts` 与账号写响应的顶层 `item(s).access_token` 也是受控编辑例外。其它 credential、嵌套字段、普通 user、日志、错误、trace 与 audit 仍严格脱敏。

### R5 — 渠道能力隔离

渠道插件只负责私有凭据、上游请求、payload、事件解析和渠道错误分类；不能直接修改账号状态、轮询指针、reservation、ledger、circuit、task store 或日志文件。公共 AttemptRunner、协议、SSE、错误、usage 和观测逻辑只实现一次。

### R7 — 垂直闭环优先

每个下一阶段必须至少完成一条用户可调用的端到端业务链，而不是只增加底层抽象或孤立 repository。闭环的最小定义是：真实 Go HTTP surface、业务编排、账号/资源选择、transport、最终响应或任务结果、取消/错误、日志/usage、parity 和本地回滚证据。安全 fencing、幂等和 owner 切换作为并行底座推进；未完成它们时可以做本地 shadow/canary，但不得切生产 live owner。

### R8 — 可观测进度

每个里程碑必须提交可复现的验收证据和明确状态：已完成、部分完成、deferred 或 blocked。单元测试数量、代码行数、文档页数和架构覆盖率不能单独计入业务迁移完成度；只有完成对应垂直闭环退出条件，才更新该域实质迁移百分比。

## 4. Scope

### 4.1 最终迁移范围

- Go runtime、HTTP gateway、Auth、Config、Storage、Channel Registry、Protocol/SSE、Account Pool、Policy、Usage、Observability。
- Accounts、Auth Users、Settings、Proxy、Logs、Monitor、Gallery、Tasks 的完整 API 和写入 owner。
- 图片/视频/编辑任务、轮询、取消、恢复、媒体索引、tags、thumbnail、WebDAV/local/both、归档和 retention。
- ChatGPT：OAuth refresh/keepalive、quota/probe、requirements、sentinel/PoW/Turnstile client boundary、conversation/event parser、text/image/search 和协议投影。
- Firefly：cookie→IMS、credits、probe、image/edit/video、submit/poll/download、retry/rotation/circuit/rate budget/ledger/task/media/log。
- Vivify、GPT Image 2、ELSS、ToksHub、igly 等剩余渠道，按 capability interfaces 接入。
- RegistrationManager、MailProvider ports、注册 worker、legacy register SSE 和账号 handoff。
- Go scheduler、account watcher、refresh/reconcile、backup、cleanup、日志/usage retention。
- Go 原生 transport；通过后移除各渠道 curl_cffi adapter。
- Dockerfile、Compose、install、CI、README/docs 的最终 Go runtime/solver 边界静态一致性检查；不在本地运行容器。

### 4.2 当前阶段范围（已批准：核心 Go 可操作候选版本）

本阶段不再扩张渠道覆盖，而是把已有核心能力接到可启动的 Go 组合根与现有 Vue，形成账号管理 → 对话/一条图片生成链 → 结果图库 → 持久日志/用量 → 重启/回滚的证据链。所有生产 flag 仍默认关闭，Python 仍是正式 owner；只在本地 fake/fixture、shadow 或显式 canary harness 中验证，不把本地通过视为生产切换批准。完整冻结见 `research/candidate-operable-version-2026-09-15.md`。

**In scope**

1. 基线收口：审查 persisted owner Save gate、图片任务 durable、ChatGPT fixture 三组未提交实现；任务提交/终态落盘失败不得虚报成功；owner Save gate 统一。
2. 运行接线：显式启动配置、单实例依赖、可用能力与拒绝原因；请求 durable 则恢复失败 fail-closed，不得静默降为易失任务后继续报成功。
3. 业务增量：核心 ChatGPT 对话 + 一条图片生成链；区分 provider 实现、编排、接线；离线走真实 HTTP surface；`FakeImageProvider` 不等于真实 provider。
4. 集成验收：现有 Vue 核心路径、七域兼容矩阵、九态切换/重启/rollback、脱敏证据、明确 Python-owned 边界、统一离线验收入口。

**Out of scope**

- Firefly/视频/更多渠道实现扩张、真实上游、OAuth refresh、WebDAV/R2、数据库、Docker/Compose/Podman。
- 生产 live path 切换、删除 Python fallback、默认开启 `go_migrate.*` 或默认装配 ImageTasks/Search/Probe/Lifecycle jobs。
- Vue 视觉重做；把 quota/resume-poll stub 计为真实额度/轮询；把 stop-proof 写成跨进程互斥或真实 drain。
- SQL/Postgres/Git backend、注册 worker、Go 原生 transport 替换。

当前阶段按以下四条实现轨道执行（长程 Track A–E 仍作为父计划保留，见下文 C-next 各节，但本里程碑不新开渠道扩张轨道）：

1. **轨道 1 — 基线收口（串行最先）**：审查并只合入任务相关未提交源码；统一 owner Save gate；提交/终态落盘失败无成功响应。未审查合入前禁止扩大接线。
2. **轨道 2 — 运行接线（串行依赖轨道 1）**：CLI/`app.Options` 显式可达 checkpoint、ImageTasks、Search、Probe、Lifecycle；组合根单实例；能力/拒绝原因可观察；durable 恢复失败关闭该写域。默认 `cmd/jovemage` 启动仍 safe-off。
3. **轨道 3 — 业务增量（串行依赖轨道 2；3a/3b 可并行）**：3a ChatGPT `/v1/chat/completions` 与 `/v1/messages` 本地 fixture 非流式/SSE/取消/错误；3b 一条图片链 submit → 本地 bytes → **与 Gallery 共源的 catalog/blob** → 终态。图片 fake ≠ 真实 provider。
4. **轨道 4 — 集成验收（串行依赖轨道 2，可与轨道 3 后半并行）**：Vue Studio/账号/图库/日志核心路径、七域矩阵、九态、脱敏、统一离线命令；声明本里程碑不满足 C6-5。

文件所有权：`cmd/jovemage` 只透传显式 Options；`internal/app` 是唯一组合根；`internal/httpapi` 只持注入的 repository；`internal/tasks` 与 `internal/media/image_task*` 负责任务/图片链；Gallery 只复用既有 catalog/tags/blob；`internal/logs`/`internal/usage` 保持 JSONL vs 裸数组边界，不抢占 Python `type=call` 与结算 scheduler。

日志/usage fencing 已在 `866cb38`/`48c20e8` 接入，不得再列为新工作。Gallery tags/static 已由 C4 落地。C6 fencing 不阻塞本地候选版本，但任何 live `data/` 切换仍被 C6-5 阻断。

每条轨道必须交付代码/fixture/测试/运行证据（适用时）和明确退出条件；不得连续多个迭代只增加锁、文档或抽象而没有可运行业务增量。

### 4.3 当前阶段明确不做

- Vue 视觉重做、Studio 服务端历史和 per-channel UI 改造；保持现有页面与主要字段兼容。
- Camoufox、Patchright、Turnstile widget/token solver 内部实现的 Go 重写。
- 本地 Docker/Compose/Podman 构建或运行。
- 本地 PostgreSQL、MongoDB 或其他数据库安装/启动。
- 未经独立决策将 `kie-openai/` 合并到主 module。
- 未经本地 fixture、parity、重启和 rollback 证据，不切换任何真实渠道生产流量，不删除 Python fallback。
- 真实 ChatGPT、Firefly、Vivify、注册或其他上游请求；本阶段所有端到端闭环使用 fake account、httptest、本地 Python HTTP fixture 或 mock transport。
- 在本候选版本尚未形成可运行证据前，继续扩张 Firefly/视频/更多渠道 adapter 或无关基础设施抽象。
- 无 fixture、快照、回滚和 writer-owner 证明的批量写入切换。
- 完整图片/视频真实 producer、OAuth refresh/keepalive、实时 quota/probe、注册 worker、所有后台 scheduler 的生产 owner 切换；本里程碑只接线一条本地图片链（fake ≠ 真 provider），生产切换留到后续阶段。
- 把 checkpoint 恢复失败静默降为内存 Manager 后继续报成功；把 stop-proof 当作跨进程锁；默认装配 ImageTasks/Search/Probe/Lifecycle。

## 5. Owner matrix and target phases

### Phase A — 已完成：公共核心、只读面与 shadow

结果：Go 具备可构建运行的公共骨架、只读控制面、账号策略基础、ChatGPT shadow 和本地 bridge；Python 仍是唯一生产 owner/writer。

### Phase B — 已完成基础实现：持久化、恢复和 writer framework

结果：Go 已具备离线可验证的 JSON 原子写入、`.bak` 恢复、`UseNumber`、checksum、snapshot/restore、generation fencing、WriterOwner 和 OwnedWriter；相关能力尚未接入生产 app writer，Python 仍是生产唯一 writer/scheduler。Phase B 的后续增强（跨进程 fencing、Task/Usage/Log/Media checkpoint、owner lease 超时与重启 fixture）作为 Phase C/D 的前置约束和后续子任务，不得被当前控制面写入切换绕过。

已完成的门槛：

1. `internal/jsonio` 提供 UTF-8、同目录临时文件、原子替换、`.bak` 恢复、`BackupError`、`UseNumber`、checksum、上下文取消和同路径进程内串行。
2. `internal/state` 提供 `Envelope`、`OwnerSnapshot`、`WriterOwner` 状态机、generation、防回退恢复和 fail-closed owner gate。
3. `internal/storage` 提供 Python 兼容的 accounts/auth_keys/channel_usage 文件形状和 `OwnedWriter`；尚未由 `internal/app` 装配为生产 writer。
4. `internal/config`、`internal/media` 已复用原子 JSON 读写边界并覆盖 raw secret preservation、未知字段和媒体大整数 round-trip。
5. SQL/PostgreSQL/Git 仍为明确 Unsupported/degraded；本阶段未安装或启动数据库。

验收余项：Task/Usage/Log/Media 的 durable checkpoint、跨进程 Python/Go fencing、owner lease 超时、重启 fixture 和 race detector 环境专项，必须在对应 writer 或 scheduler 切换前完成。

### Phase C — 已完成基础：低风险控制面写入

Phase C 已完成主要 Settings、Proxy、Auth Users、Account Groups、Accounts、Gallery、Logs、Usage 控制面切片及其本地离线验证。该阶段证明了 Go 的 owner-gated JSON 写入、原子恢复、脱敏和兼容 API 能力，但**不等于生产运行时已迁移**：默认 flag 仍关闭，Python 继续是正式 API、渠道、任务、scheduler 和数据生产 owner。shared config fencing、跨域 fencing、跨重启幂等及最终切换门槛归入当前 C6 并行安全轨道。

Phase C 的历史逐域合同和验收记录保留在下方各节，作为长程 Track A–E 与 C6 的输入，不再作为下一阶段唯一执行顺序。下一已批准执行口径是 §4.2 的四条轨道与 AC-M，而不是再按 C1–C5 顺序重做控制面。

### Phase C-next / Track A — ChatGPT 对话垂直闭环（本里程碑轨道 3a）

**目标**：在不触碰真实上游、不关闭 Python fallback 的前提下，完成第一条可运行的 Go 核心业务闭环，使“Go 已接入对话业务”不再只停留在 shadow、handler 或 transport adapter 层。

**调用链范围**：

```text
/v1/chat/completions 或 /v1/messages
→ Go HTTP 解析/鉴权/模型与 channel 选择
→ AccountPool / reservation / AttemptRunner
→ curl_cffi bridge（迁移期）或 fake transport
→ 本地 Python upstream fixture
→ Go conversation/event parser
→ OpenAI/Anthropic 非流式或 SSE 响应
→ cancellation/error/usage/log/monitor 投影
```

**要求**：

- 先覆盖 ChatGPT text 非流式，再覆盖 SSE；两者共用请求校验、账号选择、错误和观测边界。
- 客户端取消必须中断 Go stream、关闭 bridge/helper 上游资源并停止后续 chunk；中途错误不得伪造 `[DONE]`。
- 覆盖无账号、账号不可用、上游 4xx/5xx、超时、malformed event、body/chunk 超限和 bridge 不可用；错误必须使用现有 OpenAI/Anthropic envelope。
- 默认未配置 bridge 或 Go flag 时，Go 不发送上游请求；Python owner/fallback 行为不变。
- 请求 headers/body 中的 fake token、cookie、password、proxy credential 和 raw base64 不得出现在 Go error、log、audit、trace 或最终错误响应。
- 结果必须进入既有 usage/log/monitor 投影，但不在本地 fixture 中访问真实渠道或执行真实额度扣减。
- 第一阶段只建立 shadow/canary harness，不授予生产 live owner；任何真实流量切换仍需通过 C6-5。

**Track A 验收**：

- 本地 fake account + 本地 Python upstream fixture 能完成非流式 200，并逐字段输出 Python/Go parity diff。
- 同一 fixture 能返回至少两帧 SSE；Go 能收到完整顺序，取消后不再收到后续帧或 `[DONE]`。
- 错误、超时、无账号和 bridge 默认关闭均能通过本地 surface 观察到约定状态码/envelope。
- 运行 evidence 必须包含最终 HTTP 响应、SSE event 序列、取消结果、错误脱敏扫描和“未访问真实外网”边界；另行通过相关 Go/Python 离线验证。
- 该闭环完成后才将 ChatGPT text 计入“核心业务实质迁移”；仅增加 transport 或 shadow 代码不计入。

### Phase C-next / Track B — Task/Media 最小可恢复闭环（本里程碑轨道 3b 收口到一条图片链）

**目标**：以本地 fixture 把任务 runtime 接到可提交、可查询、可取消、可重启恢复的最小闭环，并完成 **一条** 图片生成链；不在本阶段切真实渠道，不扩张视频/Firefly producer。

**顺序**：Task submit/status/progress/cancel/restart recovery → 一条图片 submit/result/**与 Gallery 共源的 catalog/blob**/tags 只读/usage/log。视频长轮询与真实 provider 仍 deferred。每类任务必须有唯一 owner、bounded worker、持久 checkpoint、幂等和 stop/drain 证据。

**本里程碑额外合同**：

- `FakeImageProvider` 只证明接线与 blob/catalog 一致，不等于真实图片 provider。
- quota/resume-poll 继续是明确 stub。
- 显式请求 checkpoint durable 时，恢复失败必须 fail-closed，不得静默降为内存 Manager 后继续报成功（当前 `app.go` 仍是 warning + 内存降级，属轨道 1/2 待修合同）。
- 图片结果必须写入组合根同一 `Catalog` + `LocalBlobStore`；禁止第二套 index。

**Track B 验收**：

- 同一 `client_task_id` 重试不重复创建任务；进程重启后 queued/running/error/success 状态可被安全恢复或明确终止。
- cancel/timeout/provider fixture failure/worker drain 均不会遗留 reservation、proxy lease 或半写媒体索引。
- 图片最小闭环能从本地 fixture 产出结果并更新 Gallery/Usage/Logs；物理删除、WebDAV、远端同步和真实 provider 仍不在本阶段。

**Track B 当前切片（已实现，尚非完整图片迁移）**：

- `POST /api/tasks`、`GET /api/tasks`/`{id}`、`POST /api/tasks/{id}/cancel` 已接入 `TaskManager`；submit/cancel 均经过 `DomainImageTasks` 的 `Control.WithWrite`，控制面未装配、flag 关闭、owner 未激活或任务管理器缺失时返回 503 `write_not_enabled`，不创建任务、不启动 runner。
- Task checkpoint 使用带 `schema_version` 的 envelope、主文件/`.bak` 原子写和恢复；queued/running 在没有可恢复 worker 时明确为 `failed/interrupted by process restart`，`client_task_id`、fingerprint 与 payload 跨重启保留；恢复采用 replace 语义并拒绝未知 schema。
- TaskManager 使用固定容量 bounded worker pool，支持 queued cancel、shutdown/drain 与 `ErrShuttingDown`；终态 sink 在锁外触发，completed/failed 可投影脱敏 Usage/Logs，cancelled 不生成成功 Usage。
- 专用 `ImageTaskDomain` 已接通 `/api/image-tasks`、quota、generations、resume-poll：普通 user owner 隔离、owner-scoped idempotency、本地 fake provider、blob-before-catalog、失败/取消清理和 Python `queued|running|success|error` 投影均有 httptest/TempDir 证据。quota/resume-poll 是明确安全 stub；默认组合根不装配，仍返回 503。CLI/`app.Options` 尚未把 ImageTasks 接到普通启动路径，属轨道 2。
- 未注册的 task type 不再使用 no-op 成功兜底，HTTP 以 400 拒绝；未知 task type 不得借任务 API 执行任意敏感动作。
- `data/image_tasks.json` durable repository 存在于工作区未提交实现（`internal/media/image_task_store.go`），轨道 1 审查前不得计为已交付。真实图片/视频 provider、WebDAV/R2、生产 consumer 切换与 scheduler/cleanup 仍未完成，因此不得标记为完整媒体迁移。

### Phase C-next / Track C — Fencing/恢复安全底座并行轨道

**执行原则**：config/auth_keys/image_tags/logs/usage 的 generation/checksum fencing 已有提交（含 `866cb38`/`48c20e8`），不得再把“logs/usage fencing 待接入”列为新工作。本轨道不阻塞候选版本本地闭环，但任何 production live switch 仍被 C6-5 阻断。checksum 漂移检测不能阻止不合作 writer 在校验后覆盖；stop-proof ≠ 真实 drain。各域恢复、跨重启幂等、多文件事务必须逐域核验。

**最小退出条件**：每个目标域都有 write-before reload/checksum、single writer、atomic primary+backup、read-back、generation commit、restart recovery、external rewrite rejection、idempotency replay/conflict 和 fail-closed 证据；metadata/audit 不得含 credential、路径或 raw body。

### Phase C-next / Track D — Python/Vue parity 轨道

- 补齐 ChatGPT 非流式/SSE/error golden，再扩展 Settings、Proxy、Accounts、Gallery、Logs、Usage。
- diff 至少比较 status、响应字段/类型、null/omitted、错误 envelope、SSE 顺序、文件形状、unknown fields、大整数、脱敏和 no-op；request/trace/time/random id 只能按显式规则忽略。
- 建立 Vue view × route × owner × flag × response shape 矩阵；不进行 UI 重做，不静默删除旧字段。

### Phase C-next / Track E — Owner 切换准备

- 固化 `Python drain → stop-proof → snapshot/checksum → Go activate → bounded write window → rollback`。
- owner snapshot、lease、rollback deadline、generation、审计和 operator status 重启后必须一致；过期 lease 不自动续租。
- 任何 gate、fencing、snapshot、parity、rollback 或 drain 证据缺失时，Go closure 不执行且无业务副作用。

### Phase C-next 总体验收门槛

本里程碑以 AC-M1–AC-M10 为退出条件（见 §8 / `research/candidate-operable-version-2026-09-15.md`）。长程门槛仍保留：

- 至少完成轨道 3a 的 ChatGPT text 非流式/SSE/取消/错误本地闭环，以及轨道 4 对应 Vue/parity 证据；否则不进入真实渠道切换讨论。
- 轨道 3b 不能以“有 TaskManager 类型或图片 handler”替代可恢复任务闭环；图片 fake ≠ 真 provider。
- 所有 flag 默认关闭，Python 仍为生产 owner；本阶段任何“切换”只允许本地 shadow/canary harness，不改变生产部署，不满足 C6-5。
- 不运行 Docker/Compose/Podman，不安装或连接数据库，不访问真实外网；所有证据来自 TempDir、fake、httptest、本地 Python HTTP fixture 和统一离线命令。

#### C0 — Owner 接线与控制面前置（进程内基础已完成）

范围：

- 在 `internal/app` 组合根集中装配 Settings、Proxy、Accounts、Auth Users、Gallery、Logs、Usage 的 domain owner、repository、snapshot 路径和写入 gate，并将同一实例传给 HTTP/API；禁止 handler 自行创建第二个 writer、store 或 task/usage manager。
- 为每个域建立独立 feature flag 和 generation/snapshot 观察信息；默认仍由 Python writer 负责，Go 写入入口关闭时必须保持现有只读行为。
- 固化停止旧 writer → bounded drain → snapshot/checksum → 激活 Go → 健康检查 → rollback window 的切换协议；切换失败不得进入双写状态。
- 提供受控的 operator/test harness 控制 owner，不要求新增面向普通用户的 owner 管理 API；owner 状态、snapshot id、generation、flag、rollback deadline 和失败原因进入脱敏审计/运行日志。

排除：真实渠道流量、scheduler/worker、Python 主 API 下线、跨进程强 fencing 的完整实现（在进入生产写入前必须补齐或由部署 gate 提供）。

验收：Go app 与 HTTP server 使用同一 owner/repository 实例；inactive/draining/rollback/Python-owned 均拒绝 Go 写入；每个域可在临时目录完成激活、写入、回滚和恢复 fixture；默认启动不创建或修改生产 data 文件。

#### C1 — Settings 写入（已完成实现与离线验证）

**目标与基线**：在不改变现有 Vue Settings 页面主要字段和 Python 配置文件形状的前提下，把 `config.json` 的管理写入变成可回滚、可观测、受 owner gate 保护的 Go 控制面写入。Python 的 `/api/settings` 当前行为是唯一兼容基线：`GET /api/settings` 仅 admin 可读并返回 `{"config": config.get()}`；`POST /api/settings` 使用 `extra="allow"` DTO，再按 `SETTINGS_UPDATE_KEYS` 白名单过滤未知入参，空 patch 不落盘，调用 `ConfigStore.update()` 后返回新的 `config.get()`（证据：`research/c1-settings-api-and-configstore.md:17-38`）。C1 新增 generation/apply 元信息必须是可忽略的增量字段，不能移除或改名既有 `config` 字段。

**范围**：

- 在现有 `/api/settings` 读投影上增加 admin-only 写入 DTO、generation/idempotency 元信息和 `ConfigStore.Update/SaveContext` 路径；保留 `POST /api/settings` 的主要 request/response 形状，新增字段必须向旧 Vue 客户端兼容。
- 将 `config.json` 作为 settings domain 的唯一配置文件；更新前读取并锁定最新 raw，校验 patch，再通过 C0 owner gate 写入。不得由 route 直接修改 map、直接 `json.Marshal` 或另建 ConfigStore。
- 以 Python `ConfigStore.update()`（`research/c1-settings-api-and-configstore.md:49-69`）为行为基线：reload → legacy promotion → 白名单 patch → section normalize → namespace sync → 写前 snapshot → atomic primary + `.bak` → read-back/checksum → 更新内存 effective view → audit。
- 保持 Python `SETTINGS_UPDATE_KEYS` 允许的全量设置范围；未知 request key 继续忽略而非写盘，磁盘已有 unknown fields 原样保留。`auth-key`、账号、auth users、proxy profile/group、backup remote object 等由各自 domain/API 管理，不通过 C1 Settings 直接越权修改。

**兼容与 raw/public 合同**：

- Go `Public()` 必须逐步对齐 Python `config.get()` 的计算/默认字段和脱敏分组，包括 refresh/image 参数、各渠道 flat/namespaced effective settings、log/sensitive words/AI review、backup/image storage/proxy runtime/turnstile/basic 等；effective view 可包含环境变量覆盖值，但写回必须只使用 raw 文件值，不能把 env override 持久化。
- legacy `basic.proxy/base_url/image_expire_hours`、旧 proxy runtime flat keys、Firefly/Vivify/GPTImage2 flat keys 与 `channels.<id>.*` 遵循 namespace 优先、flat 兼容兜底；update 时同步本次提交的 flat channel key 到对应 namespace，保留旧键，不执行破坏性删键。冲突时新 namespace 值优先读取，显式 patch 的 flat 值才更新对应 namespace。
- `channels` 只做按 channel id 的一层深合并：更新一个渠道不能抹掉其它渠道；渠道内部字段按 Python 的浅替换语义处理。`turnstile` 仅接受 `solver_urls`；旧 solver cloud/proxy secret 字段不由通用 settings patch 覆盖。
- `proxy_runtime`、`backup`、`image_storage`、`ai_review` 等 section 基于 raw 当前值进行归一化并保存完整 normalized section；list 型 `proxy_profiles`、`proxy_groups`、`account_groups`、`domain_ban_rules` 继续整键替换，局部 list 不隐式 merge。
- secret sentinel 固定为 `********`：空字符串、sentinel 或仅有 `has_* = true` 而未提供新值时保留原 secret；非 sentinel 的新值替换原值；显式清空只允许由该 secret 的专用清除合同执行，不能将普通 Settings 的 masked 回传误判为清空。public response、日志、trace、audit 禁止原始 secret。

**校验、权限与错误合同**：

- DTO 顶层只接受 object；字段白名单、类型、bool/int/float/string/list/map 形状、正数/非负范围、enum、URL/path 和互斥字段按 Python normalize 行为收敛。特别覆盖 `image_storage.mode ∈ {local, webdav, both}`、webdav 启用时 URL/password 成对存在、proxy runtime 的 egress/clearance enum、status code 100–599、solver URL 列表和 domain ban rule 最小匹配长度。
- 缺失或错误 admin credentials 返回 401，普通 user 返回 403；HEAD 与 GET 保持状态码且无 body；不支持的方法返回 405；非 `/v1` 使用 `{"detail": ...}`。兼容 Python 的 settings 写失败映射：业务校验/ValueError 为 400，文件/原子替换 OSError 为 500，但 Go 应额外返回结构化 `code`/`generation`/`degraded` 元信息而不泄露路径中的 secret。
- 未激活、flag 关闭、Python owner 未停止、snapshot/read-back/checksum/跨进程 fencing 失败时拒写；失败不得改变 primary、`.bak`、内存 raw 或 effective projection。空 patch 只返回当前 config，不增加 generation、不改 mtime、不产生外部副作用。

**快照、写入、hot apply 与回滚**：

- 每次非空有效更新分配单调 generation 和 idempotency record；写前保存 raw snapshot、checksum、owner、generation、actor、trace/request id，写后保存结果 checksum/diff 和 rollback deadline。C1 不覆盖其它 domain 的快照或 flag。
- 使用 `jsonio.WriteJSON(ctx, path, raw, jsonio.WithBackup())` 的原子边界；主文件替换成功但 `.bak` 失败必须以 `BackupError` 标为 degraded，不得伪装为完全成功；read-back 解析、schema/checksum 不一致时恢复写前 snapshot 或明确进入 fail-closed degraded，并禁止将不一致内存状态宣称成功。
- Python 基线没有显式热应用（`research/c1-settings-api-and-configstore.md:145-150`），C1 将 hot apply 限定为本地、可回滚的 ConfigStore effective view/依赖的 lazy reload；不得在保存 settings 时启动 Firefly daemon、account watcher、backup scheduler、solver、proxy probe 或任何真实网络调用。需要重启才生效的字段响应 `apply_mode=restart_required`，不伪造已热生效。
- hot apply 失败时保留 primary/backup/snapshot 的可恢复证据，返回明确失败状态并尝试恢复旧内存 view；若无法恢复，settings domain 进入 degraded 且写 gate 关闭。rollback 只作用 settings：关闭 Go writer → bounded drain → 恢复 Python owner → 按 snapshot read-back 对照；不删除 Go 已写数据、不影响 Proxy/Accounts 等域。

**generation、幂等与并发**：

- 新客户端可发送 `expected_generation`；不匹配返回 409 `generation_conflict`，不改文件/内存。旧 Vue 客户端没有版本字段时，在单 settings mutex 内 reload 最新 raw 后执行 patch，避免因全量/部分 patch 静默覆盖并发更新。
- `idempotency_key` 在 settings domain 内绑定 actor + request fingerprint + resulting generation：相同 key 和相同 patch 返回此前结果且不重复写、不重复 hot apply/audit；同 key 不同 patch 返回 409，不得执行第二次写；无 key 的请求仍受 generation/mutex 保护但不承诺跨重启重试语义。
- 并发不同 patch 必须串行读取最新 raw；若提供 expected generation，后到 stale patch 拒绝；无版本旧客户端按最新 raw merge。任何失败/取消都释放锁且不留下半写临时文件、错误 `.bak` 或悬挂 apply。

**排除**：

- 修改 auth key、账号/auth user、proxy profile/group、backup 远端对象和其它 domain 数据；通过 Settings 直接写任何 raw credential 的 public projection；C1 不暴露 owner 控制 API。
- 触发真实网络探活、代理 clearance、solver 自动化、渠道 refresh/OAuth、Firefly/Vivify/GPTImage2 请求、备份上传、scheduler/worker 启停或生产流量切换；daemon 的启动期读取/重启生效字段只做明确状态提示。
- 跨进程 Python/Go fencing 的完整实现若尚未具备，只能使用临时 fixture/部署 gate 验收，不得将 live `config.json` 当作双写实验目标。

**验收**：

- GET/POST 的 admin/user/unauthorized/HEAD/405 矩阵、空 patch 和旧 Vue patch 兼容通过；合法 scalar、channel、turnstile、legacy alias、unknown field、namespace sync 与 Python golden config 逐键 diff 可解释。
- masked secret 的保留/替换/专用清除三态、env effective-only、auth-key 禁止修改以及 response/log/trace/audit 脱敏通过；任意 token/password/cookie/Bearer/API key/raw proxy userinfo 不得出现。
- 非法类型、enum、范围、path、互斥、webdav 缺字段和拒绝 owner 状态均返回约定错误，primary、`.bak`、raw memory、public view、mtime 和 generation 不变。
- 临时目录中验证 atomic primary + `.bak`、主文件损坏恢复、备份损坏 degraded、`BackupError`、read-back/checksum 失败、hot apply 失败和 rollback；写前/写后 snapshot、diff、audit、rollback deadline 可观察但不含 secret。
- 两个并发 admin 请求覆盖 expected-generation 冲突、无版本旧客户端 merge、相同/冲突 idempotency key、取消和重复提交；同一有效更新不产生重复写、重复 apply 或重复审计。
- 仅使用 `TempDir`、fake clock/owner、httptest、本地 Python fixture 和离线 Go/Python 测试；不安装或运行 Docker/数据库，不访问真实外网，不触发 solver、备份存储或渠道请求。

#### C2 — Proxy 写入（已完成实现与离线验证，commit `973eda8`）

范围：

- 从 config 装载 profiles/groups 到唯一 Proxy registry，并使 `/api/proxy/profiles`、`/api/proxy/groups`、`/api/proxy/runtime` 的读投影与写入状态来自同一组合根实例。
- 支持 profile/group 的创建、更新、删除、启停和引用校验；保留默认 profile、group 关联、排序和 legacy 字段，禁止删除仍被账号/渠道引用的对象，或提供明确的级联确认合同。
- proxy URL 仅在 raw writer 内保存；为保持现有 Vue 管理台无需改动，**admin-only 的 profiles/groups 编辑读取接口允许返回编辑所需的原始 URL**；普通 user、列表/公共 projection、日志、trace、审计仍只返回 `has_proxy`、`masked_url`、来源、egress/clearance 布尔状态。写入不触发未授权外网探活，不写入 cookie、`cf_clearance`、user-agent 或 solver URL 投影。
- runtime 写入仅限本地配置/lease 状态的受控变更；lease acquire/release、cooldown、clearance 刷新必须保证成功、失败、取消、换号路径释放，真实健康探活和代理 daemon 留到 Phase D。

排除：真实代理连通性验证、FlareSolverr/Camoufox 调用、跨进程 proxy lease 服务和渠道生产流量。

验收：profile/group CRUD、引用冲突、admin 权限、脱敏投影、原子保存/恢复、并发版本冲突和 rollback fixture 通过；未授权请求不产生网络请求；删除或更新失败不破坏旧 registry/config。

#### C3 — Accounts 与 Auth Users 写入

**目标与切换顺序**：在不接管 refresh、探活、异步 task 或真实渠道网络的前提下，让 Go 分三个可独立回滚的窗口接管认证用户、账号组和账号的低风险本地管理写入。顺序固定为 **C3a Auth Users → C3b Account Groups → C3c Accounts**；C3a 使用 `DomainAuthUsers`，C3b/C3c 使用 `DomainAccounts`。每个窗口默认 flag 关闭，Python 仍是 owner；前一窗口的生产切换不是后一窗口自动获批。完整事实见 `research/c3-accounts-auth-users-contracts.md`。

**Python/Go/Vue 基线**：

- Go 已有 admin-only `GET|HEAD /api/accounts`、`/api/accounts/ids`、`/api/account-groups`、`/api/auth/users`，以及 Python 兼容的 JSON reader/writer；尚无本域写 handler。`accounts.json` 固定为裸数组，`auth_keys.json` 写为 `{"items":[...]}`，reader 兼容历史裸 list。
- Vue 现有写调用依赖 `POST /api/auth/users`、`POST|DELETE /api/auth/users/{key_id}`、`POST|DELETE /api/accounts`、`POST /api/accounts/update|batch-update|group`、`POST|DELETE /api/account-groups[/<id>]`，并依赖 `/api/accounts` 与写响应中的 raw `access_token` 建立逐账号 token 映射；`/api/accounts/export` 继续由 Python 提供。C3 保持主要路径和既有字段，不要求 UI 重做。
- C3 激活后，admin-only account edit projection 在先递归脱敏整个 raw item 后，只显式恢复顶层 `access_token`，供 `GET /api/accounts` 和账号写响应的 `item/items` 使用；`/api/accounts/ids` 继续提供批量 token。两者都不得扩散到 refresh/id token、cookie、nested credential、普通 user、日志、trace 或 audit。

**C3a — Auth Users 范围与合同**：

- 支持创建、重命名、启停、`allowed_channels` 更新、管理员提供新 key 的明确轮换和删除。请求保持 Python 形状：创建 `{name,allowed_channels?}`；更新 `{name?,enabled?,key?,allowed_channels?}`。创建成功保持 `{item,key,items}`，更新 `{item,items}`，删除 `{items}`；additive generation/degraded 字段可被旧 Vue 忽略。create 固定创建 `role=user`，role 不在 DTO 中且不可通过 C3a 修改。
- public item 固定为 `id,name,role,enabled,created_at,last_used_at,allowed_channels`；storage 只保存 SHA-256 `key_hash`，绝不保存 raw key。raw key 仅在首次创建成功响应中一次性返回；轮换 key 由管理员在请求中提供，更新响应不回显。list/detail/log/audit 均不返回 raw key。
- name 在同 role 内唯一；role 只允许 `admin|user`。`allowed_channels` 未传表示不修改，显式 `null` 或 `[]` 表示全部渠道；非空 list 小写、去重并按 channel registry 校验。输入含未知 channel 时整体返回 400，禁止静默丢弃后扩大为“全部渠道”。
- create/update/delete API 仍按 Python 限定只管理 `role=user` 的 key；外部预置 stored admin 不通过本组路由变更。repository 仍在任何可能影响 admin 项的内部/未来入口执行 last-admin 防自锁校验；C3 HTTP 的 stored admin 请求返回 404，不借本阶段扩大权限。
- key 轮换时必须验证管理员请求中提供的新 key 非空、格式合法、SHA-256 不与 legacy admin 或其它存储 key 冲突；成功后旧 key 立即失效，更新响应不回显该 key。幂等记录不得保存 raw key；创建请求若首次 secret-bearing 响应丢失，不通过 replay 再返回同一 raw key，而返回 `409 secret_replay_unavailable` 并要求重新创建；轮换请求的 raw key由管理员已持有，replay 只返回 public commit 结果。
- `last_used_at` 的认证时写回/60 秒节流属于正式认证流量 owner，不在 C3a 管理 CRUD 中新增第二个 writer。

**C3b — Account Groups 范围与跨文件合同**：

- 支持 `POST /api/account-groups` upsert/create-only、`DELETE /api/account-groups/{group_id}` 和 `POST /api/accounts/group` 绑定/解绑；group 字段保持 `id,name,proxy,proxy_group_id,enabled,notes,account_count`，`"__ungrouped__"` 表示解绑。
- `account_groups` 实际位于根 `config.json`，但 ownership 属于 `DomainAccounts`，不是 Settings 或 Proxy。所有 group 写与 C1/C2 共用同一 `config.Store.writeMu` 和原子 config writer，使用独立 accounts generation/idempotency 记录；禁止 handler 直接 `config.Raw()` 修改。
- group 写成功响应按路由冻结：upsert `{group,groups,proxy_groups}`；bind/unbind `{updated,errors,group_id,groups,proxy_groups,items}`；delete `{deleted,groups,proxy_groups,items}`。
- group id 规范化后必须唯一；`create_only` 冲突为 400。`proxy`/`proxy_group_id` 可使用 C2 已支持的 `profile:<id>`、`group:<id>`、`host:port`、`host:port:user:pass` 或 http/https/socks/socks5 URL；命名引用必须存在，直接代理经 `proxy.NormalizeProxyURL` 规范化，未知 scheme/不可解析值返回 400。删除不存在 group 为 404。
- 删除 group 必须按 Python 基线清空引用该 group 的账号 `group_id`。这是 `config.json + accounts.json` 双文件操作：写前同时快照/checksum，在同一 Accounts transaction mutex 内生成两个 candidate，执行有界补偿写、逐文件 read-back/checksum；任一步失败恢复两份写前快照并保持 generation 不变。无法恢复时 Accounts domain fail-closed/degraded，不宣称部分成功。
- group 写成功后原地刷新唯一 `*proxy.GroupRegistry` pointer；涉及账号绑定/删除时还要 reconcile 同一个 AccountPool pointer。不得以新 registry/pool pointer 替换 composition root 已共享的实例。

**C3c — Accounts 范围与兼容合同**：

- 支持同步本地：新增/导入、更新、启停/reset 状态、同步批量状态、同步删除、分组绑定。保持 Python 主要成功响应：create `{added,skipped,items,refreshed,errors}`、delete `{removed,items}`、update `{item,items}`、batch `{updated,errors,items}`、group `{updated,errors,group_id,groups,proxy_groups,items}`。
- `POST /api/accounts` 接受 `tokens/accounts/refresh/return_items`。C3 仅持久化已有 access token，不执行 refresh：已有 token 即使 `refresh:true` 也以 `refreshed=0` 保存，并返回 additive `refresh_deferred=true`/`deferred_reason`；无 access token 的 cookie-only Firefly 创建或编辑均依赖网络换取/稳定定位，C3 返回 400 `network_refresh_required` 且无副作用。已有 access token 的 Firefly 账号可按 masked round-trip 规则安全编辑。
- create/import 按原始 `access_token` 去重，重复项计入 `skipped`；请求内相同 token 只处理一次。禁止在错误体中回显重复 token。稳定 public ID 使用现有 opaque 派生规则；但 admin account edit DTO 为兼容 Vue，在完成统一递归脱敏后恢复顶层 `access_token`，其它 secret 继续遮蔽。
- 更新采用显式 patch，只覆盖请求中存在的字段，保留未触及的 refresh/id token、cookie、unknown/legacy 字段和统计字段。支持 `type/source_type/status/quota/proxy/group_id/cookie`；quota 必须为非负整数，status 只允许项目已有枚举，source type 必须能归属 channel registry，group/proxy 引用必须存在。现有 Vue 会把脱敏后的 `cookie` 与 `proxy` 随编辑表单回传：若请求值精确等于当前 raw item 对应字段的 admin 脱敏投影，则该字段按未传处理并保留 raw 值；只有不同且不含脱敏标记的完整输入才替换。若 proxy 仍含 masked userinfo 但修改了 host/scheme/port，则返回 400 `masked_value_requires_full_replacement` 且无副作用，管理员必须提交完整新 proxy。禁止用全局 sentinel 判断或把 `[REDACTED]`/masked proxy userinfo 写入磁盘。C3 不复制 Python `status=限流` 的隐式自动删号副作用。
- C3 不执行 Firefly cookie→IMS 或 token alias 轮换；检测到同稳定身份但不同 credential 时返回 `credential_rotation_required`/deferred，不静默替换。
- `DELETE /api/accounts` 与 `/api/accounts/batch-update` 仅处理 `as_task=false`；`as_task=true` 返回明确 `task_owner_python`/未接管状态，不启动 Go worker。删除不存在 token 不计数；批内业务错误最多返回 50 条且全部使用 opaque id。
- C3 不接管 `/api/accounts/export`：该路由在 C3 期间继续由 Python owner 提供既有 raw credential JSON/ZIP attachment 与 Vue blob 下载语义。Go 的 account list/write response 继续使用 `storage.ProjectRecords`；若未来增加脱敏导出，必须使用独立 additive route/产品决策，不能改写现有 export 合同。

**Accounts repository、事务与 AccountPool apply**：

- 所有 auth/account 持久化必须经过 domain repository，并在顶层仅获取一次 `control.Manager.WithWrite(domain,...)` owner gate。closure 内调用不再次获取 owner 的 raw `JSONWriter`/config writer；禁止在 `WithWrite` 内调用同 owner 的 `OwnedWriter.Save*`，因为 `WriterOwner` mutex 不可重入会自死锁。`OwnedWriter` 只用于没有外层 Control gate 的独立低层写或未来显式 permit API。Control 与底层 writer 必须共享同一 `WriterOwner` pointer。handler 先 admin auth、再解析/校验 body、再进入 gate。
- repository 每次写在 domain mutex 内 reload 最新 raw，保留 unknown fields，检查 `expected_generation` 与 idempotency，再写前 snapshot/checksum → atomic primary + `.bak` → read-back/checksum → 提交 generation。主文件已替换但 `.bak` 失败返回成功且 `degraded=true`；primary/read-back/checksum 失败恢复写前快照，内存和 generation 不推进。
- AccountPool 当前是启动快照，C3 必须增加 generation-aware 原地 reconcile。新账号可在提交后参与选择；禁用/删除账号立即禁止新选择；已 in-flight 的删除账号进入 tombstone，允许当前 attempt release 后清理，不得丢失 reservation/outcome。
- pool apply 只接受刚提交 generation；stale apply 拒绝。文件提交成功但 pool reconcile 失败时，整个 pool fail-closed/unavailable，不能继续从旧池选账号；API 返回 committed-but-degraded 状态和 current generation，后续通过同一 repository read-back 重试 reconcile，而不是回滚一个已经可读的 durable commit。

**generation、幂等与并发**：

- `auth_users` 与 `accounts` 各有独立 domain commit generation；Account Groups 与 Accounts 共享 accounts generation，因为删除 group 可能原子修改两份数据。它们与 `state.WriterOwner` 的 owner snapshot generation 是独立计数，类型、字段和冲突错误不得混用。GET/write response 可增量返回 domain generation。
- 新客户端可发送 `expected_generation`；stale 返回 409 `generation_conflict` 且携带 `current_generation`。无版本旧 Vue 请求在 domain mutex 内 reload 最新 raw 后按 patch/operation 应用，避免陈旧全表覆盖。
- `idempotency_key` 绑定 domain + actor + operation + canonical request fingerprint；同 key/actor/payload 不重复写、apply 或审计，不同 payload/actor 返回 409 `idempotency_conflict`。结果同时返回原提交 `generation` 与响应时 `current_generation`，防止 replay 暴露陈旧 fencing token。
- 无 key 请求只承诺单进程锁内语义，不承诺跨重启重试；任何失败/取消必须释放锁且不留下 temp 或半提交内存状态。

**权限、安全与审计**：

- 所有 C3 管理写均 admin-only；missing/invalid credential=401，普通 user=403，unsupported method=405，malformed JSON=400。非 `/v1` 错误使用 `{"detail":{"code":...,"error":...}}`，不得包含内部路径或 secret。
- 统一记录 actor、domain、operation、opaque account/key/group id、counts、generation/current_generation、snapshot/checksum、trace/request id、degraded/result；任何 token、cookie、password、raw key、Bearer、proxy userinfo 和原始请求体不得写入 audit/log/trace。
- 仅 JSON backend 在 C3 可写；sqlite/postgres/git/mysql 继续 503 `storage_backend_unsupported`/degraded，不连接或安装数据库。

**Validation & Error Matrix**：

| Condition | Required behavior |
|---|---|
| missing/invalid admin / non-admin | 401 / 403，无副作用 |
| malformed JSON / wrong type / empty mutation | 400 `invalid_request` 或 `validation_error`，owner gate 前返回 |
| inactive/null control、flag off、Python-owned、draining/rollback | 503 `write_not_enabled`，文件/pool/registry 不变 |
| unsupported storage backend | 503 `storage_backend_unsupported`，不得尝试连接数据库 |
| unknown allowed channel / invalid source/status/group/proxy | 400 `validation_error`，不得把 scope 扩大为全部 |
| duplicate auth name/key、duplicate account identity conflict | 400/409 对应公开 code，不回显 credential |
| masked cookie/proxy 原样回传 | 与当前 raw item 对应字段的脱敏投影精确相等时按未传处理，保留 raw 值 |
| masked proxy 修改 host/scheme/port | 400 `masked_value_requires_full_replacement`，要求完整新 proxy，无副作用 |
| missing key/account/group | update/delete 为 404；批量操作按 opaque id 记录 errors |
| disable/delete stored admin through C3 HTTP | 404；C3 HTTP 仅管理 role=user；repository 内部 last-admin invariant 单独测试 |
| cookie-only Firefly 或请求要求真实 refresh | 400 `network_refresh_required` 或明确 deferred；绝不访问网络 |
| `as_task=true` / refresh / inspect / async batch route | 留在 Python/Phase D；Go 不创建 task |
| stale generation / idempotency conflict | 409，返回 current generation，无写入/apply/audit 重复 |
| primary/read-back/checksum failure | 安全 500，恢复 snapshot，generation/pool 保持旧值；恢复失败关闭该域 gate |
| primary committed, `.bak` failed | 200，`degraded=true`，durable commit 与 pool apply 继续按 read-back 结果 |
| durable account commit 后 pool apply 失败 | committed-but-degraded；pool fail-closed，禁止使用旧 credential |
| context cancelled before commit | 503 `cancelled`，无副作用 |

**排除**：

- OAuth refresh/keepalive、quota/probe、inspect、account watcher、注册账号 handoff、Firefly cookie→IMS、token alias 网络轮换、OAuth login bridge、CPA/Sub2API 远程导入、真实渠道请求。
- `/api/accounts/delete-batch`、`/api/accounts/status-batch`、TaskManager、worker/scheduler、任务取消/恢复；`import-cleanup` 的 remove 语义。Python 的 batch-size=20、heavy/light 互斥与批边界取消作为整体 Phase D 合同保留，C3 禁止复制一套不持久、不可恢复的半成品 Go worker。
- 含 raw access/refresh/id token 的 JSON/ZIP 备份导出；普通 user 原始 token；通过 Settings 或 Proxy domain 绕写 account groups。
- auth `last_used_at` 认证流量写回、跨进程完整 lease/fencing（未具备时只能在临时路径或部署 gate 下验收）。

**验收**：

- C3a 覆盖 create/update/rotate/enable/disable/delete、HTTP role=user 限制、name/hash 冲突、unknown channel、显式 null/[] scope、repository last-admin invariant、create 一次性 secret 与 secret replay；`auth_keys.json` 形状、unknown 字段和 `.bak` 正确。
- C3b 覆盖 group upsert/create-only/delete/bind/unbind、每路由精确响应形状、proxy 引用、双文件成功与第二文件失败补偿、registry pointer 稳定、pool reconcile、snapshot/rollback。
- C3c 覆盖旧 Vue payload与本地 token/account item 导入、重复/非法 credential、refresh deferred、已有 access token 的 Firefly masked cookie/proxy 安全编辑、cookie-only Firefly 创建/编辑拒绝、patch 字段保留、同步 batch/delete、demo/IDs 特例和 pool tombstone/in-flight；cookie-only Firefly 是本阶段明确受限项，现有 `/api/accounts/export` 则继续走 Python，不纳入“无需改 UI 的 Go 核心写入”验收。
- HTTP 覆盖 401/403/400/404/405/409/500/503、HEAD、owner/flag 矩阵、错误脱敏；所有路径不访问网络。
- 并发覆盖 expected generation、无版本 reload+merge、幂等 replay/conflict、取消、同一 account/group 冲突、stale pool apply；每个有效 commit 只写一次、apply 一次、audit 一次。
- 故障注入覆盖 primary、`.bak`、read-back、checksum、config/accounts 双文件第二步、pool apply 和 rollback；验证文件、内存、generation、registry/pool 的明确最终状态。
- 只用 `TempDir`、httptest、fake clock/owner/pool 和离线 fixture；运行定向/全量 Go tests、vet、build、Python contract fixture 与 `git diff --check`。不运行 Docker，不安装/启动数据库，不访问真实外网。

#### C4 — Gallery tags 写入与公开静态读取接线（已完成实现与离线验证，commit `a32348b`）

**目标与事实基线**：在 Python 仍是 Gallery 物理删除、下载、压缩、清理、远端同步和媒体生产 owner 的前提下，先把低风险的本地 tag metadata 控制面与已存在文件的公开 static read 路由接入 Go。完整证据固定在 `research/c4-python-gallery-contracts.md`、`research/c4-go-gallery-baseline.md` 与 `research/c4-vue-gallery-contracts.md`。Go 已有 `JSONCatalog`、`JSONTagStore`、safe-path、`MediaReadHandler`、只读 `/api/images*` 投影，以及已落地的 `GalleryDomain`、tags 写 handler、static mux 挂载和 thumbnail root 装配。本里程碑图片链必须与该 Gallery 共源，不得另建 catalog/blob。

**范围**：

- 保持 Go 既有 `GET|HEAD /api/images`、`/api/images/tags`、`/api/images/storage` 的 admin-only 读取语义、列表字段、`limit=0` 全量分页语义和非 `/v1` `{"detail":...}` 错误；列表继续返回 `total`、`groups`、`retention_days`、`page/page_size/page_count/has_more` 与 `GalleryFile` 所需字段，不能删除 channel/model/provenance 投影。
- 新建唯一 owner-gated `GalleryDomain`，在 `control.DomainGallery`、`go_migrate.gallery.enabled`、单一 transaction mutex 下提供：`POST /api/images/tags` 的 set 与 `DELETE /api/images/tags/{tag}` 的全局删除。写入只允许**当前 catalog 中可读的 local 项目**；`image_storage.mode=webdav` 或本地 blob/root 无法证明时 fail-closed，并继续由 Python owner 提供既有能力。
- 维持 Python tags 文件形状 `data/image_tags.json: map[rel][]tag`：`path` 必须为安全相对路径且存在于 catalog；`tags` 必须为严格 string array；trim、去空、按首次出现稳定去重；空数组删除该 rel key。响应保持 `{"ok":true,"tags":[...]}` 和 `{"ok":true,"removed_from":N}`。`expected_generation`、`idempotency_key` 仅作可选加性控制字段，绝不写入 JSON。
- tags 事务每次 reload 最新 tags/catalog，执行 expected-generation/idempotency 检查，保存写前 primary/`.bak` snapshot 与 checksum，经既有 `jsonio` 原子写 + `UseNumber` + primary read-back/checksum 后才推进 domain generation。primary 已替换但 `.bak` 失败必须返回 committed `degraded=true`；其它写入、read-back、checksum 或恢复失败都 fail-closed，不能留下半提交 memory/generation。
- 将现有 `MediaReadHandler` 挂载到 `/images/` 和 `/image-thumbnails/`：原图和已存在的 `<thumbnail-root>/<rel>.png` 继续是公开只读 GET/HEAD/Range/If-Modified-Since/CORS 路径；OPTIONS 为 204；错误也带 CORS。所有 static path 复用共享 normalizer/resolver，拒绝空路径、`..`、双编码 traversal、反斜杠、盘符、UNC、NUL、URL scheme、root escape 和 symlink/junction escape。
- thumbnail root 必须独立于 blob root；C4 不允许 public GET on-demand 生成、写 catalog/tags 或删除任何原图。当前 Go maker 仅 PNG passthrough，不能声称实现 Python Pillow 的 EXIF/320×320/LANCZOS 等价；缺失 cache 以安全 404 呈现，WebDAV/远端情况保持 Python owner。
- 每次 tag commit/audit 仅记录 actor、operation、opaque rel/tag fingerprint、计数、generation/current_generation、snapshot/checksum、trace/request、result/degraded；不得记录 absolute root、raw request、cookie、token 或任意 credential。

**明确排除及所有权**：

- `POST /api/images/delete`、`POST /api/images/download`、`GET /api/images/download/{path}`、`POST /api/images/storage/compress`、`POST /api/images/storage/cleanup-to-target` 在本切片继续 Python-owned。现有 Vue 删除弹框不携带 `confirm` 或幂等键，不能作为 Go 物理删除的授权证明。
- 物理 local blob delete 若将来迁移，必须另行评审并采用加性合同：admin + `confirm=true` + 非空 idempotency key + expected generation + 全 root snapshot/恢复计划 + opaque audit；旧 `{paths}` 请求不得静默得到 Go 删除权限。
- WebDAV/R2 远端同步、remote fallback、index rebuild scan、retention/cleanup scheduler、图片/视频 producer/tasks、Pillow/EXIF/压缩/转换、ZIP/attachment 下载扩展和真实网络均不属于 C4。

**Validation & Error Matrix**：

| 条件 | 要求行为 |
|---|---|
| 未认证/错误 admin key；普通 user | 401 / 403，无文件或 generation 变化 |
| 非法 JSON、非数组 tags、空/非法 rel、未知 tag path | 400 `validation_error`，owner gate 前返回 |
| catalog 项目不存在 | 404 `image not found`；不创建 tags key |
| local blob/root、catalog/tags JSON、thumbnail root 无法安全证明；WebDAV-only | 503 `gallery_local_storage_unavailable` 或回退 Python；绝不访问远端 |
| inactive、draining、rollback、flag off、Python-owned 或 owner 不可证明 | 503 `write_not_enabled`，不写 tags |
| stale generation；同 key 不同 actor/operation/fingerprint | 409 `generation_conflict` / `idempotency_conflict` |
| 同 actor/operation/fingerprint 的已提交 key | 返回原 `generation`、当前 `current_generation`、`idempotent=true`，不重复写/audit |
| primary committed、`.bak` 失败 | 成功且 `degraded=true`；按 primary read-back 提交 generation |
| primary/read-back/checksum/restore 失败 | 500；恢复 snapshot，generation 不推进；恢复不可证明则关闭 Gallery write gate |
| static 非 GET/HEAD/OPTIONS、非法或缺失文件/thumbnail | 405 或 404 `{"detail":"image not found"}`，带 CORS，零写副作用 |

**验收**：

- 无 Vue 页面改动时，Gallery 能继续完成 list、server pagination、tags 展示/编辑、公开原图与已有缩略图访问；管理错误仍按现有 detail 提示。`retention_days`、`total`、`groups`、`has_more` 与 `GalleryFile` 兼容字段完整。
- TempDir/httptest/Python 离线 fixture 覆盖 tags set/delete、stable normalize、空数组删除 key、catalog/local 验证、legacy/unknown index 与 `json.Number > 2^53` round-trip、expected-generation、idempotency replay/conflict、owner/flag、并发、取消、primary/backup/read-back/checksum/restore 和无越界残留。
- static mount 覆盖公开 GET、HEAD、Range、If-Modified-Since、OPTIONS、CORS、thumbnail suffix、无 cache、双编码 traversal、盘符/UNC、反斜杠、NUL、symlink/junction 与错误 CORS；断言 GET 不创建目录、不写 JSON、不生成 thumbnail。
- 检查 401/403/400/404/405/409/500/503、error/audit/response secret 与绝对路径扫描、主备严格读取、rollback 和 Go/Python route owner 未重叠；仅运行 Go/httptest、临时目录和本地 Python fixture，不运行 Docker/Compose/Podman、数据库或真实外网。


#### C5 — Logs 与 Usage 管理写入

范围：

- 建立 Go 对 `logs.jsonl`、channel usage append/query/retention 的 repository 边界；日志保持 JSONL，不改写为 JSON array，不允许 route 直接写 live path。
- 迁移受控的管理操作（append audit、query/detail、导出、按保留策略清理）和 usage append；保留 newest-first/cap、channel/account/trace/time filters、aggregate row 和 `cost.credits`/`cost.quota` 汇总语义。
- 删除/retention 必须区分 detail 与 daily aggregate，聚合行永久保留；写入失败、半行、备份缺失和恢复状态进入脱敏 degraded 观测。
- C5 不抢占 Python 生产 CallRecorder/RuntimeLogger 的正式写 owner；真实渠道 call log、usage 结算和 scheduler cleanup 在 Phase D/E 切换。

排除：生产流量日志全面切换、跨进程日志锁、数据库后端、删除聚合 usage、把 access token/cookie/raw request/response 写入日志。

验收：JSONL append/recovery、usage append/filter/retention/aggregate preservation、审计字段、权限、幂等、并发冲突、失败恢复和 rollback fixture 通过；日志/usage 投影无 credential 泄露，SQL/PostgreSQL/Git 继续显式 Unsupported/degraded。

#### Phase C 总体验收门槛

- C0 完成后才能启动 C1～C5；每个域单独激活、单独回滚，不能一次性打开全量写入。
- 每个域均保留 Python 基线快照、Go 写前快照、Go 写后 checksum/generation、差异报告、审计事件和 rollback deadline。
- Python writer 未停止、owner gate 非 `active + go`、快照/校验失败或跨进程 ownership 不可证明时，Go 写入必须拒绝；禁止无界双写。
- 现有 Vue 页面不改 UI 即可完成已迁移域的核心读写；主要 JSON 字段、错误 envelope、权限、legacy 文件形状和脱敏合同保持兼容。
- 临时目录/fake/httptest/本地 Python HTTP fixture 覆盖成功、非法输入、权限、并发、取消、损坏、重启和回滚；本阶段不访问真实外网、不安装或运行 Docker/数据库。

不在本阶段切换真实 ChatGPT、Firefly 或注册任务。

### Phase D — 任务 runtime 和后台调度切换

迁移并验证：

- account watcher、token refresh/keepalive、quota/probe refresh。
- image/video task submit/poll/resume/cancel/restart。
- Firefly refresh/reconcile。
- log/usage/media retention 和 cleanup。
- backup、scheduler、启动/关闭、drain、crash recovery。

必须证明同一任务不会被 Python 和 Go 同时消费，取消/超时/重启后不会丢失 owner，lease、reservation 和 proxy 在成功/失败/取消/换号路径释放。

### Phase E — ChatGPT 生产流量切换

按 `endpoint → model → channel` 分级：

1. 本地 fake/fixture 对照：requirements、sentinel/PoW/Turnstile client boundary、conversation SSE、错误、取消、quota、image tool。
2. shadow comparison：Go/Python 请求分类、SSE 完整率、错误率、账号状态和 latency 字段一致。
3. 先 text，再 image/search；每个开关独立可回退。
4. 真实上游验收只在明确授权环境执行；本地默认仍不得访问真实外网。
5. curl_cffi bridge 在 Go 原生 transport 验收前继续保留。

### Phase F — Firefly、Vivify、剩余渠道与注册

顺序：Firefly → Vivify → GPT Image 2/ELSS/ToksHub/igly → RegistrationManager/MailProvider/注册 worker。

每个渠道都必须完成 descriptor、model/source type、credential、meter/probe、provider、错误分类、attempt/slot、task/media/log/usage、配置开关和回滚；不得只实现客户端而未接 registry、协议、账号池和 writer owner。

### Phase G — Go 原生 transport 和 Python decommission

1. 使用同一 fixture 和隔离上游样本对照 Go transport 与 curl_cffi：TLS/HTTP2、headers、proxy、cookie/token、SSE、上传下载、timeout、cancel。
2. 按渠道 acceptance 全部通过后删除其 adapter。
3. 停止 Python main writer、scheduler 和主 API；执行最终数据快照和 rollback window。
4. 确认 Go 是唯一业务 writer、唯一 scheduler、唯一生产 HTTP owner。
5. 静态检查 Dockerfile/Compose/install/CI/docs，删除 FastAPI 主后端运行依赖；保留独立 solver 和必要迁移工具。

## 5.5 C6 剩余迁移阻断项 PRD（推荐执行顺序）

### C6-1：统一跨进程 generation/checksum fencing

**目标**：阻止不遵守 Go process lock 的 Python/旧进程基于陈旧快照覆盖已提交数据。

**范围**：
- 为 `config.json`、`auth_keys.json`、Gallery tags/index、`logs.jsonl`、`channel_usage.json` 等 Go 目标写域定义统一的 credential-free fencing metadata 合同。
- metadata 至少包含 schema、domain/resource、单调 generation、写后 canonical checksum；不得包含原始请求、路径、token、cookie、proxy credential、raw body 或 base64。
- 写前重新读取 primary/backup 并核对当前 checksum/generation；基线不匹配时返回明确 stale/fencing conflict，禁止 apply。
- 写后 read-back/checksum 成功后才提交 generation；metadata 写失败或状态不可证明时域 fail-closed。
- Accounts/C3b 已有 `.generation.json` 与 `.account-groups.txn` 试点，后续按相同合同扩展到其他域。

**排除项**：不连接数据库、不改变 Python 默认 owner、不在 fencing 完整前启用 production live path，不把 TTL process lock 或 stop-proof marker 当作数据 fencing。

### C6-2：跨重启幂等与恢复合同

**目标**：使进程重启、请求重试和崩溃恢复行为可证明且不重复 apply。

**范围**：
- 每个 Go durable write domain 明确 generation 是否跨重启承诺；推荐对非 secret-bearing idempotency record 做 credential-free 持久化。
- 相同 domain/actor/operation/fingerprint 的重试必须返回 committed replay，不重复写盘、hot apply、pool apply 或 audit；同 key 不同 payload/actor 返回 409。
- secret-bearing create/rotate 不持久化或重返 raw secret；重放返回安全的 `secret_replay_unavailable` 语义。
- 崩溃恢复要求 primary/backup、fencing metadata、事务 marker 和内存投影重新对账；无法证明一致时拒写而不是猜测修复。

**排除项**：不从审计恢复明文凭据，不自动把任一文件视为双文件事务权威，不引入 SQLite/Postgres/Git。

### C6-3：Owner/data 原子切换与回滚演练

**目标**：证明 Python→Go 切换、租约到期、崩溃和回滚不会产生双 writer 或错误 owner 写入。

**范围**：
- 为每个 domain 固化 `Python drain → stop-proof → snapshot/checksum → Go activate → bounded write window` 状态机。
- Switch/Activate/rollback/lease renewal 的 owner snapshot、generation、rollback deadline 和审计在重启后保持一致；过期 lease 不自动续租。
- 任一 gate 缺失、快照失败、fencing 冲突、锁丢失或 rollback 状态不明时 fail-closed，closure 不执行且无业务副作用。
- 以 TempDir/fake clock/多进程 fixture 演练 crash-before-commit、primary-only commit、rollback-before/after write、lease boundary 和恢复后的拒写。

**排除项**：不执行真实生产切流，不停止真实 Python 服务，不访问真实渠道。

### C6-4：Python golden parity 与 Vue 全域合同

**目标**：把“功能已实现”转化为可审计的兼容证据，而不是只依赖 Go 单测数量。

**范围**：
- 为 C1 Settings、C2 Proxy、C3a/C3b/C3c、C4 Gallery、C5 Logs/Usage 固化 Python 离线 golden fixture。
- 对比响应字段、HTTP status、错误 envelope、文件形状、unknown 字段、大整数、masked secret、no-op、generation/checksum、degraded/result 和 audit projection。
- 建立 Vue 视图 × route × owner × 最小新建/修改/删除/列表操作矩阵；覆盖旧 Vue `limit=0`、HEAD、Range、405、401、detail envelope 兼容。
- 每个差异必须标记为兼容保持、安全强化或明确 deferred，不允许静默删字段。

**排除项**：不以真实上游或浏览器自动化替代离线合同，不接管 export、refresh、inspect、task、blob delete、cleanup 等 Python-owned 路径。

### C6-5：最终切换门槛

只有同时满足以下条件，才允许讨论任何生产 domain 的 Go live owner：

1. 该 domain 的 fencing、重启、幂等、rollback、权限、并发、取消、损坏和 no-op fixture 全部通过；
2. Python baseline 与 Go parity diff 已解释并归档；
3. stop-proof、process lock、owner lease、bounded drain 和 rollback deadline 可在部署侧观察；
4. Go/Python 不存在未声明的双 writer、双 scheduler 或双 apply；
5. 该 domain 的回滚路径已在本地 fixture 验证，且不会影响其他 domain；
6. 默认配置仍保持 Python owner/Go flag off，除非单独完成该 domain 的切换批准。

C6 完成后才进入 Phase D：任务/调度、实时账号 watcher、OAuth/额度刷新、媒体 producer、剩余渠道、注册 worker、Go 原生 transport 和 Python decommission。Phase D 不因 C6 控制面验收通过而自动视为完成。


| 数据域 | 当前 owner | Phase B/C 目标 | 最终 owner |
|---|---|---|---|
| accounts/auth_keys/channel_usage | Python StorageBackend | Go repository 先恢复后切单写 | Go Storage/Domain Core |
| config.json | Python ConfigStore | Go atomic writer，单域切换 | Go ConfigStore |
| tasks/image tasks/register tasks | Python workers | Go task store + worker，按类型切换 | Go Task/Registration runtime |
| logs/runtime metrics | Python LogService/monitor | Go durable call/runtime writer | Go Observability |
| images/index/tags/backups | Python media services | Go media writer/retention，先 snapshot | Go Media/Backup core |
| proxy profiles/groups/leases | Python proxy service | Go registry/lease writer | Go Proxy core |
| solver/browser automation | 独立 Python solver | Go client only | 独立 solver + Go client |

## 7. Compatibility and security contracts

- 鉴权：`Authorization: Bearer <key>`；`/v1/messages` 兼容 `x-api-key`。
- `/auth/status` 未登录返回 HTTP 200 和 `authenticated:false`。
- OpenAI `/v1/*`：`{"error":{"message":...,"type":...,"param":...,"code":...}}`。
- Anthropic `/v1/messages`：`{"type":"error","error":{"type":...,"message":...}}`。
- 非 `/v1`：`{"detail":...}`。
- Chat SSE 保留 `: stream-open`、`data: {...}`、`data: [DONE]`；取消或中途错误不发送 `[DONE]`。
- 图片任务状态为 `queued|running|success|error`；保留 `client_task_id`、resume-poll 和必要结果字段。
- 账号任务保留 `task_id`、`progress_id`、`light|heavy`、`cancel_requested`、`batch_remaining` 等前端字段。
- `/images/*`、`/image-thumbnails/*`、`/files/*` 的无鉴权行为只能在契约核对后保留。
- 新日志、监控、媒体和 usage 记录必须显式携带 `channel_id`、operation、call_id、trace_id、task_id（适用时）、account identity projection 和 upstream id（适用时）。
- 账号健康必须区分 fresh current、estimated、unconfirmed；额度耗尽和暂时不可用不能混成同一错误。
- 所有公网或普通 user 可见投影不得包含原始 credential；admin-only Accounts 编辑投影仅允许顶层 access token 兼容例外。proxy URL userinfo、cookie、clearance、user-agent 和 solver URL 必须掩码或只输出 `has_*`。

## 8. Acceptance criteria

### AC-A：当前基础阶段

- Go 在无 Python/FastAPI 依赖的环境中可构建并启动 `/health`/`/version`。
- `go test ./...`、`go vet ./...`、`go build ./cmd/jovemage`、Python bridge `py_compile`/离线 unittest 和 `git diff --check` 通过。
- 只读 API 具备 admin/user/unauthorized/HEAD/405/空数据测试；不创建或修改 accounts、auth_keys、channel_usage、config 或媒体文件。
- 日志、错误、trace、usage、proxy、媒体投影不泄露 token/cookie/Bearer/password/API key/clearance/raw base64。
- ChatGPT shadow 默认关闭；bridge 仅显式 endpoint+token 配置时装配；本地验证不访问真实外网。

### AC-B：持久化和恢复

- JSON/`data/` 域写入采用临时文件 + 原子替换 + `.bak` 恢复；坏主文件可恢复或给出可观察 degraded 状态。
- 未知字段、旧字段别名和聚合 usage 行 round-trip；重启后 tasks/logs/usage/config 的已提交状态可恢复。
- 同一域并发写只有一个 owner；重复提交幂等；失败写入不破坏旧快照。
- 不需要安装或启动任何数据库即可完成 JSON/fixture 验收；SQL/Postgres/Git 未实现时必须明确 Unsupported。

### AC-C：控制面写入

- C0：`internal/app` 与 `internal/httpapi` 使用同一 domain owner/repository；默认 flag 关闭、Python 仍是 owner；owner 状态不明、旧 writer 未停止、快照失败或 generation 冲突时 Go 拒写，激活/回滚审计可追踪。
- C1 Settings：admin 可在不改变 Vue 主要页面的前提下完成合法设置更新、深合并、热应用和回滚；legacy/unknown 字段与未替换 secret 保留；非法、stale generation、备份或 read-back 失败不改变旧配置。
- C2 Proxy：admin可完成 profiles/groups 的合法 CRUD、引用校验和配置恢复；registry 与 config 使用同一 owner；**admin-only 编辑读取可返回原始 proxy URL 以兼容现有 Vue，其他 public response、日志、审计仍不得包含 proxy URL userinfo、cookie、clearance、user-agent 和 solver URL**；写入不触发外网探活。
- C3 Accounts/Auth Users：admin 可完成 auth key 生命周期和账号最小本地 CRUD；scope、去重、凭据/source 归一化、文件形状、内存池失效/重载、幂等和回滚可验证；raw access token 仅存在于 admin-only account edit DTO（`GET /api/accounts`、账号写响应顶层 `item(s).access_token`）与 `/api/accounts/ids`，其它 secret 和所有日志/错误/audit 必须脱敏。
- C4 Gallery：admin 可在不改 Vue 页面时完成 owner-gated tags set/delete，并由 Go 挂载公开、只读的原图/既有 thumbnail static route；`limit=0`、分页/retention/`GalleryFile` 字段、detail 错误、public CORS/HEAD/Range 与 legacy JSON tags 形状保持兼容。路径逃逸、symlink/junction、重复/no-op、主备损坏、并发写和 cache miss 都有安全结果；**blob delete、ZIP/attachment、compress、cleanup、WebDAV/retention/producer 均继续 Python-owned**，不可逆 blob delete 须在未来独立确认/幂等设计后再迁移。
- C5 Logs/Usage：Go 可执行受控 JSONL append、usage append/query/retention 管理；半行/备份/并发恢复可观察，detail retention 不删除 daily aggregate；日志和 usage 全程脱敏，生产 CallRecorder/RuntimeLogger owner 不在 C5 偷换。
- 所有 C 切片均有 Python baseline、Go 写前/写后 snapshot、generation/checksum、diff、audit 和 rollback deadline；Vue 字段、非 `/v1` detail 错误、权限、legacy 文件形状和 public projection 保持兼容。
- Python writer 停止后 Go 才能写；每域单独切换和回滚，不影响其他域；本地仅用 TempDir/fake/httptest/本地 Python fixture 完成验收，不安装或运行 Docker/数据库，不访问真实外网。

### AC-M：核心 Go 可操作候选版本（已批准，本轮执行口径）

完整表见 `research/candidate-operable-version-2026-09-15.md`。摘要：

- AC-M1 三组未提交实现审查完成；提交/终态落盘失败无成功响应。
- AC-M2 普通启动 safe-off；显式 Options/CLI 才可达 checkpoint、ImageTasks、Search、Probe、Lifecycle。
- AC-M3 请求 durable 时恢复失败 fail-closed；未请求 durable 不创建 checkpoint。
- AC-M4 本地 fixture 完成 ChatGPT 非流式 + SSE + 取消 + 错误 envelope；默认不触网。
- AC-M5 一条图片链进入与 Gallery 共源的 catalog/blob；fake ≠ 真 provider；quota/resume 仍为 stub。
- AC-M6 现有 Vue Studio/账号/图库/日志核心路径可走通或给出明确 503 原因。
- AC-M7 七域兼容矩阵：flag off 拒写、权限、文件形状、脱敏。
- AC-M8 九态：inactive/draining/active/rollback × 重启/lease 到期/显式续租；未 Save 的内存 active 不得写。
- AC-M9 统一离线入口：`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、相关 `py_compile`/fixture、`git diff --check`；不跑 Docker/数据库/外网。
- AC-M10 本里程碑不满足 C6-5，不得把 Go writer 指向生产 live path。

### AC-D：任务和调度

- account watcher、refresh、image/video polling、cleanup、backup、retention 和 scheduler 只有一个消费 owner。
- 任务在取消、超时、进程重启、worker drain、provider 失败、换号和 proxy lease 释放路径均可恢复或安全终止。
- scheduler 不重复消费，失败可观测，停止过程有 bounded drain。

### AC-E：渠道和流量

- Firefly image/edit/video 和 ChatGPT text/image/search 共用公共 attempt/slot/policy/ledger/task/log/monitor 路径，并保留 upstream id。
- 每个渠道真实流量开关独立，Go/Python shadow 指标可对照，失败能按 endpoint/model/channel 回滚。
- 本地 fake/fixture 全部通过后，真实上游验收才可在授权环境执行；未通过渠道继续走 Python 或受控 adapter。

### AC-F：最终下线

- Go 是唯一生产 HTTP owner、唯一业务 writer、唯一 scheduler；数据快照可恢复，旧 Python 回滚窗口已完成。
- 所有目标渠道的 transport、协议、任务、存储和观测验收通过。
- FastAPI 主后端、主后端 Python runtime 依赖和 curl bridge 按渠道移除；独立 solver、迁移工具和兼容文档保留。
- Docker/Compose/install/CI/docs 只做静态一致性检查，本地不运行容器。

## 9. Risks and deferred items

1. Go 账号池目前是启动快照，不是实时账号状态；切真实流量前必须补 freshness、refresh、失效和跨进程更新语义。
2. Python/Go 各自维护渠道 registry、配置归一化和部分协议投影；需要 golden fixtures 或明确单一合同源，防止模型/source type/capability 漂移。
3. Go 当前只读/内存状态无法独立恢复生产；Phase B 是生产切换前置条件。
4. curl_cffi bridge 的完全空闲上游连接在取消后可能滞留到 low-speed timeout；可在迁移期增加有界 stream idle timeout，但最终由 Go 原生 transport 解决。
5. 媒体 Windows delete-then-rename 原子替换、junction escape、thumbnail、WebDAV/R2 和远端部分失败语义在 writer 切换前必须单独验收。
6. admin-only raw access token 编辑面（C3 的 `/api/accounts`、账号写响应顶层 `item(s).access_token`，以及 `/api/accounts/ids`）是高风险兼容例外，需要后续独立复核是否可统一改为短期授权或 opaque handle。
7. SQL/Postgres/Git storage、注册 worker、剩余渠道和真实上游接受度属于后续阶段，不因当前本地离线测试通过而视为完成。

## 10. 已批准里程碑：核心 Go 可操作候选版本（2026-09-15）

- 用户已确认优先「核心 Go 可操作候选版本」，而不是优先拓展 Firefly/视频/更多渠道覆盖。
- 沿用父任务；本轮只更新本地规划文档，不改产品代码、不提交已有工作区、不开启 owner/flag、不生成生产停止证明。
- 保留 R1–R5、R7–R8 的兼容、单 writer、默认关闭、可回滚与离线安全约束。
- 基线：HEAD `48c20e8`。工作区仍有 persisted owner gate、图片任务 durable、ChatGPT fixture 三组未提交改动；已写代码不等于已审查交付，由轨道 1 收口。
- 已校准：历史百分比不作完成度；logs/usage fencing 已接入（`866cb38`/`48c20e8`）；C4 Gallery 已落地（`a32348b`）；checkpoint 当前实现仍是恢复失败降级为内存 Manager，候选版本要求改为请求 durable 则 fail-closed。
- fencing 诚实边界：checksum 漂移检测不能阻止不合作 writer 在校验后覆盖；stop-proof 不等于真实 drain 或跨进程互斥；各域恢复/跨重启幂等/多文件事务必须逐域核验。
- 可执行冻结：`research/candidate-operable-version-2026-09-15.md`（in/out scope、四轨道、文件所有权、并行串行、AC-M、统一离线验证、生产阻断）。

## 11. Blocking questions

无。下一里程碑范围已批准为「核心 Go 可操作候选版本」。后续未知项以 fixture、快照、对照测试和 C6-5 门槛解决，不改变当前生产行为，也不自动批准 live switch。
