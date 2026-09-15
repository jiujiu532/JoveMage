# Go 后端迁移技术设计

## 1. 目标架构和当前状态

目标是 Go 模块化单体成为唯一生产 HTTP、业务、写入、任务和调度 owner；Python/FastAPI 退出主后端，只保留独立 solver 和必要迁移工具。

当前实际状态是双栈绞杀者架构：

```text
Vue 管理台
  ├── 当前生产：Python FastAPI（唯一生产 owner/writer/scheduler）
  │     └── services / channels / backends / protocol / storage / curl_cffi
  └── 迁移旁路：Go binary（默认只读 + ChatGPT shadow）
        └── internal/httpapi → public core → channel plugins
              └── 可选 curl_cffi bridge
```

历史百分比（整体约 50%～55% / 骨架约 85% / 生产 owner 约 30%～35%）没有可复算分母，不作本轮完成度。C0–C5 控制面与 C6 部分 fencing 已落地，生产 flag 默认关闭，Python 仍是唯一生产 owner。下一已批准设计目标是「核心 Go 可操作候选版本」：把已有核心能力接到可启动组合根与现有 Vue，而不是扩张渠道或宣称 live switch。冻结见 `research/candidate-operable-version-2026-09-15.md` 与 PRD §4.2 / AC-M。

## 2. 目标包边界

```text
cmd/jovemage/              process entrypoint
internal/app/              composition root and lifecycle
internal/httpapi/          routes, middleware, DTO projection
internal/auth/             identity, admin, channel scope
internal/config/           ConfigStore and atomic writer
internal/storage/          JSON/SQL/Git ports and implementations
internal/channels/         registry, descriptors, catalog, capability wiring
internal/accounts/         repository, pool, freshness, transitions
internal/tasks/            task state, recovery, worker lifecycle
internal/protocol/         OpenAI/Anthropic, SSE, error mapping
internal/observability/    CallRecorder, RuntimeLogger, metrics/monitor
internal/media/            catalog, blob, thumbnail, tags, retention, archive
internal/proxy/            reference, groups, selector, lease, clearance
internal/registration/     registration runtime and mail ports
internal/transport/        Go transport and temporary curl adapter
internal/external/         solver, WebDAV, R2 and other external clients
plugins/<channel>/         channel-private providers
```

依赖方向固定为：HTTP → protocol/use case → domain/ports → implementation；插件只依赖公共 ports，不依赖 HTTP route。只有 application composition root 装配插件、writer 和 scheduler。

## 3. Capability interfaces and ownership

渠道接口按能力拆分：

```go
type ChannelDescriptor interface { ID() string; SourceTypes() []string; Capabilities() CapabilitySet }
type ModelProvider interface { Models(context.Context) ([]Model, error); Resolve(string) (ModelRef, error) }
type CredentialRefresher interface { Normalize(CredentialInput) (Credential, error); Refresh(context.Context, Account) (RefreshOutcome, error) }
type ChannelProbe interface { Probe(context.Context, Account) (ProbeOutcome, error) }
type ChannelMeter interface { CostOf(any) *int; BalanceOf(map[string]any) *int; CanAfford(map[string]any, *int) bool; IsExhausted(error) bool }
type ChatProvider interface { Complete(context.Context, ChatRequest) (ChatResult, error); Stream(context.Context, ChatRequest, EventSink) error }
```

插件不得直接修改账号状态、RR 指针、reservation、ledger、circuit、task store 或日志。公共 AttemptRunner 统一处理选号、额度预筛、并发槽、retry/rotation、错误分类、结算、usage 和回滚事件。

每个数据域设置唯一 `WriterOwner`，至少能回答：当前 owner、候选 owner、generation/snapshot、停止信号、写入幂等键、恢复点、回滚动作。

## 4. 请求与数据流

### 4.1 正式请求

```text
HTTP middleware
  → identity + channel scope
  → protocol decoder/validator
  → model/channel resolver
  → CallRecorder start
  → use case
  → account pool + quota + proxy lease
  → channel plugin
  → common outcome/error/ledger/task handling
  → OpenAI/Anthropic projection or SSE
  → CallRecorder complete + lease/reservation release
```

Handler 只负责边界校验、鉴权和投影；同步上游/存储在 worker 或受控执行器中运行；客户端取消必须传递到 provider、transport、poller 和 lease cleanup。

### 4.2 writer 切换流程

```text
1. 读取旧 owner 状态并停止接受该域新写入
2. 等待 bounded drain，确认无活动 writer/scheduler
3. 创建带 generation/checksum 的数据快照
4. 启用 Go writer flag 和 owner lease
5. Go 执行幂等写入、日志和审计
6. 离线/对照验证读写结果
7. 保留 rollback window
8. 确认后注销旧 writer
```

禁止 Python 与 Go 同时写同一域；不使用无界双写。若 owner 状态不明确，切换必须失败关闭，而不是两边都继续写。

## 5. 持久化、恢复和快照设计

### 5.1 数据分类

- storage backend：accounts、auth_keys、channel_usage；先完成 JSON implementation，SQL/Postgres/Git 继续显式 Unsupported/degraded，不能通过安装数据库来掩盖缺口。
- data JSON：config、tasks、logs、image index/tags、register、dashboard/backup metadata；统一经 repository 和原子写入 port。
- 内存状态：CallRecorder、RuntimeLogger、leases、reservations、circuit/budget；正式 owner 切换前必须提供 checkpoint/recovery port 或明确 volatile 语义。

### 5.2 原子 JSON 写入

```text
serialize UTF-8 payload
  → write temp file in same directory
  → fsync/close as platform allows
  → preserve previous .bak
  → atomic replace target
  → validate/read-back checksum
```

读取主文件失败时尝试 `.bak`，同时记录脱敏 degraded diagnosis；未知字段必须保留。Windows rename/delete、junction/symlink escape 要在媒体 writer 切换前通过专项测试。

### 5.3 恢复合同

每个可恢复域至少保存：`schema_version`、`generation`、`updated_at`、`checksum`、业务 payload。恢复必须防止旧快照覆盖更新版本；重复恢复幂等；坏快照不得清空现有可用数据。

Task/Usage/Log/Media 的恢复不要求本阶段引入数据库；可以先采用本地 JSON/JSONL checkpoint 和临时目录 fixture。

## 6. 核心可操作候选版本接线（2026-09-15 已批准）

本里程碑的设计问题不是再增加 repository，而是让已有能力从「Options 可注入」变成「显式启动可到达、恢复失败可关闭、Vue 能走通或得到明确拒绝」。

### 6.1 组合根与 CLI

```text
cmd/jovemage flags (default off)
  → app.Options{DataDir, OwnerDir, StopProofDir, LeaseTTL,
                TaskCheckpointPath?, ImageTasks?, Search?, ProbeRefresher?,
                LifecycleSchedule?}
  → internal/app.New
       唯一 Control / Tasks / Gallery / Logs / Usage / Accounts
       durable 请求失败 → 该写域 fail-closed
  → httpapi.Server（只持注入指针）
```

- `cmd/jovemage/main.go` 当前只透传 config/data/owner/stop-proof/lease/listen/web/version。候选版本允许 **显式** 增加 checkpoint / image-tasks / search / lifecycle 开关，但默认值必须保持不装配、不创建生产文件。
- `ImageTasks`、`Search`、`ProbeRefresher`、`LifecycleJobs` 继续默认 nil；未注入时 HTTP 返回既有 503/501，并给出稳定 `detail.code`（如 `write_not_enabled`），不得伪造额度或成功任务。
- 组合根禁止从 `DataDir` 猜测 writer path。JSON 写路径必须来自 reader `Backend().Details` 或显式 Options。
- handler 不得自建第二 Control、Tasks、Catalog、BlobStore、LogsDomain 或 UsageDomain。

### 6.2 Checkpoint fail-closed

当前实现（`internal/app/app.go`）：`TaskCheckpointPath` 非空且 `NewManagerWithCheckpoint` 失败时 warning，并保留普通内存 Manager。这违反候选版本合同。

正确合同：

```text
未请求 durable → 内存 Manager，不创建文件
显式请求 durable 且恢复成功 → 使用 recovered Manager
显式请求 durable 且恢复失败 → 任务写域 unavailable
                                 Submit/Cancel → 503
                                 不入队 runner，不把中断任务报成功
```

工作区未提交 diff 若已改此语义，必须经轨道 1 审查后才算交付。

### 6.3 一条图片链与 Gallery 共源

```text
POST /api/image-tasks/generations
  → RequireIdentity
  → ImageTaskRepository（注入的同一实例）
  → Control.WithWrite(DomainImageTasks) 单 permit
  → checkpoint 成功后再入队
  → FakeImageProvider 产出确定性 bytes（≠ 真实上游）
  → 写前复查 CanWrite
  → BlobStore.Save → Catalog.Upsert（与 GET /api/images 同一 catalog/blob）
  → 失败/取消尽力删 blob
  → Python 状态投影 queued|running|success|error
```

- `FakeImageProvider` 只用于接线、size 一致性和 Vue 列表/图库；不得计入真实 ChatGPT/Firefly 图片迁移。
- quota/resume-poll 保持 stub，响应不得假装远端额度。
- Gallery tags/static 继续 C4 合同；blob delete/ZIP/compress/WebDAV 仍 Python-owned。
- `logs.jsonl` 仅追加；`channel_usage.json` 仅裸数组；生产 `type=call` 与结算 scheduler 不由本链接管。

### 6.4 ChatGPT 对话闭环

沿用既有 Track A 调用链。候选版本要求：

- 默认 flag/bridge 关闭不触网；本地 Python HTTP fixture + fake account 走真实 Go HTTP surface。
- 非流式与 SSE 共用鉴权、选号、错误、观测；取消不发 `[DONE]`。
- 不放宽 `chatgpt.AllowedUpstreamHosts()` 来迁就 fixture；fixture 必须走隔离入口。

### 6.5 七域 / 九态 / 日志 usage 边界

- 七域：settings、proxy、accounts、auth_users、gallery、logs、usage。默认 inactive+python+flag off；写必须 owner+flag+stop-proof+lease。
- 九态观察：inactive / draining / active / rollback，各叠加重启恢复、lease 到期、显式续租。未 `Save` 的内存 active+go 不得写。
- logs/usage durable fencing 已提交（`866cb38`、`48c20e8`）。管理删除/append/retention 保持 JSONL vs 裸数组；不得抢占 Python 生产 CallRecorder 或 retention scheduler。
- checksum fencing 不能阻止不合作 writer 在校验后覆盖；stop-proof ≠ drain。逐域核验恢复与跨重启幂等。

### 6.6 文件所有权与并行

见 PRD §4.2 与 `research/candidate-operable-version-2026-09-15.md`。轨道 1 收口未提交代码 → 轨道 2 接线 → 轨道 3a/3b 并行业务增量 → 轨道 4 集成验收。C6-5 在本里程碑结束时仍阻断 live path。

## 7. Track A/Track B 本地运行时切片（2026-08）

- `TaskManager` 以固定 worker pool 替代每任务裸 goroutine；submit 先持久化再入队，shutdown 停止接收新 runner 并有界 drain。checkpoint 同时保存 payload、client id/fingerprint，恢复时未完成任务明确终止，不猜测重放 provider。
- `TerminalSink` 只在首次进入终态时于 Manager 锁外触发；事件先递归脱敏。默认 nil，不接生产；本地 sink 使用裸数组 `channel_usage.json` 与追加式 `logs.jsonl` 验证 completed/failed/cancelled 投影。
- `ImageTaskDomain` 是 HTTP 与 tasks/media 之间的专用端口：提交在 `DomainImageTasks` gate 内，幂等键按 owner 作用域；runner 写结果前复查 owner gate，使用 blob-before-catalog，catalog 失败或取消时清理 blob。fake provider 只生成确定性本地 bytes。
- `/v1/search` 和 ChatGPT web-search 分支仅在 `GoSearchEnabled` 时接管；provider 由组合根显式注入，nil 返回 unavailable，默认不触网。非流式/SSE 共用 citation 规范化与敏感信息清洗。
- `/api/accounts/probe` 是 admin-only、owner-gated 的本地四态探活切片；`ProbeRefresher` 只由调用方显式注入 fake/local probe，默认组合根为 nil。HTTP 采用两阶段边界：`PlanProbe` 在 owner/跨进程锁外读取快照并完成网络探活，`Commit` 在 `WithWrite(DomainAccounts)` 内仅执行短时 durable apply；Commit 按当前 stale 状态过滤已被并发更新的计划项。真实 scheduler/probe 不自动装配，避免默认访问上游。
- `internal/app` 与 `internal/httpapi` 透传同一 `Tasks`、runner map、search provider、terminal sink、image task repository 和 probe refresher；handler 禁止自行创建第二个 manager/provider/writer。

仍 deferred：真实 search/image/video provider、OAuth refresh/keepalive、定时 watcher/scheduler、WebDAV/R2、生产 owner/consumer 切换和 rollback evidence。`data/image_tasks.json` durable store 存在于未提交工作区，轨道 1 审查前不计入已交付；即使合入，fake provider 也不等于真实媒体迁移。



### Phase B：持久化与 writer framework

先实现 repository、snapshot、atomic writer、owner state、drain、rollback 和幂等 port；不切生产流量。验收重点是进程重启、并发写、坏文件、未知字段和权限。

### Phase C：低风险控制面写入

Phase C 以 C0 为前置，把 Phase B 的 `WriterOwner`、`OwnedWriter` 和原子 JSON writer 接入 Go 组合根，但默认不改变生产 owner。随后按 C1～C5 逐域切换；每个域使用独立 owner、flag、generation、snapshot path、审计事件和 rollback deadline。任何域在 owner 不明确、旧 writer 未停止、snapshot/checksum 失败或跨进程 fencing 不可证明时都保持 Python/只读路径，禁止双写。

#### C0：owner 接线与控制面控制器

`internal/app` 是唯一装配点，创建并持有各 domain 的 repository、owner、snapshot provider 和 controller，再将同一实例注入 `internal/httpapi`。HTTP handler 不得自行创建 writer 或 manager。C0 提供内部/运维控制器而非普通用户 owner API，控制器执行：停止旧 writer、bounded drain、写前 snapshot、generation/checksum 校验、激活 Go、健康检查、rollback 和恢复。所有控制动作产生脱敏审计事件；flag 默认关闭，未激活时生产 Go handler 不可写。

C0 的跨进程约束：`WriterOwner` 的进程内 gate 不能单独证明 Python 已停止。真正进入生产写入前，必须增加 Python/Go 共享 owner 状态或部署健康 gate，至少能检测旧进程/旧 writer 是否仍在接受写入；否则只能在临时 fixture 路径验证，不得指向 live `data/`。

#### C1：Settings

C1 以 Python `/api/settings` 与 `ConfigStore.update()` 为兼容基线，但不复制其“内存已改、落盘失败”的缺陷。Python 当前入口证据和差异记录在 `research/c1-settings-api-and-configstore.md:17-69`：GET/POST 均 admin-only，POST 以 `SETTINGS_UPDATE_KEYS` 白名单过滤、空 patch 不写；`channels` 按渠道一层合并，`turnstile` 只接收 `solver_urls`，其余 section/list 按整键替换，masked secret 使用 `********` 保留原值；Python 没有 generation，也没有显式 hot-apply callback。

**组件与边界**：

```text
POST /api/settings
  → admin identity + DTO/allowlist
  → settings domain mutex
  → ConfigStore.ReloadRaw / legacy promotion
  → expected_generation + idempotency check
  → candidate raw merge/normalize/secret preservation
  → Python baseline snapshot + checksum
  → control.Manager.WithWrite(settings)
  → jsonio.WriteJSON(ctx, configPath, candidate, WithBackup)
  → read-back parse/schema/checksum
  → hot-apply effective view (local only)
  → audit + SettingsUpdateResult
```

`ConfigStore` 保留 raw map、generation/idempotency metadata 和 effective/public projection 的分层；HTTP 不能直接持有可变 raw map。新增端口建议固定为：

```go
type SettingsUpdateRequest struct {
    Patch            map[string]any `json:"patch"`
    ExpectedGeneration *uint64       `json:"expected_generation,omitempty"`
    IdempotencyKey   string         `json:"idempotency_key,omitempty"`
}

type SettingsUpdateResult struct {
    Config           map[string]any `json:"config"`
    Generation       uint64         `json:"generation"`
    PreviousGeneration uint64        `json:"previous_generation"`
    ApplyMode        string         `json:"apply_mode"` // hot|restart_required|rolled_back|degraded
    Idempotent       bool           `json:"idempotent"`
    Degraded         bool           `json:"degraded"`
}

func (s *Store) Update(ctx context.Context, patch map[string]any, expectedGeneration *uint64, idempotencyKey string) (SettingsUpdateResult, error)
func (s *Store) SaveContext(ctx context.Context) error
```

具体 DTO 可兼容旧 Vue 的 flat POST（没有 `patch` 包装时将白名单字段视为 patch）；新 DTO 的 `expected_generation`/`idempotency_key` 只作为控制元信息，不写入 `config.json`。设置写入必须经过 `OwnedWriter`/C0 gate；config repository 是 settings domain 的唯一 writer，禁止 route、proxy runtime handler 或独立 ConfigStore 绕过它。

**raw/public 与 legacy 归一化**：

- `Public()` 对齐 Python `config.get()` 的计算/default 字段和脱敏 section；env 优先级只在 effective/public 读取时生效，raw patch/read-back 始终来自文件。不能以 `Public()` 作为下一次保存输入。
- legacy promotion 是纯函数并保持旧键：`basic.proxy/base_url/image_expire_hours`、旧 proxy runtime flat、Firefly/Vivify/GPTImage2 flat → namespace。读取为 namespace 优先、flat 兜底；显式 flat patch 才同步到对应 `channels.<id>`，不因启动/reload 删除旧键。
- merge policy 不是任意递归：`channels` 按 channel id 一层 merge，渠道内部浅替换；`turnstile` 仅允许 `solver_urls`；section normalize 后保存完整 section；profile/group/account/domain rule 等 list 整键替换。
- secret preservation 在 candidate raw 上执行：`********`、空字符串或 `has_*` 无新值保留原值；非 sentinel 新值替换；普通 Settings patch 不承担 secret 清空，清空必须专用且显式的 admin 合同。public/audit/error 使用统一 redactor。

**事务、失败与 hot apply**：

1. 锁定 settings domain，记录 raw before、generation、checksum 和 request fingerprint；读取过程中发现外部 mtime 变化则先 reload，跨进程 ownership 不能证明时拒绝 live 写。
2. 生成 candidate 并完整校验；任何 validation/expected-generation/idempotency 冲突在写前返回，primary、`.bak`、内存和 generation 不变。
3. 由 owner-gated writer 调用 `jsonio.WriteJSON(ctx, configPath, candidate, jsonio.WithBackup())`，其同路径锁包住 primary 与 `.bak`。主文件替换成功但备份失败返回/记录 `BackupError` degraded；不能把主文件已变更伪装为完全成功。
4. 重新读取 primary，必要时 `.bak` recovery，校验 object/schema/checksum；读回失败尝试写前 snapshot，恢复失败则内存保持旧 effective view、settings owner 进入 degraded/fail-closed。
5. 只有写入和 read-back 成功才提交 Store raw/generation；hot apply 只刷新本地 effective/lazy-read依赖，不调用网络。字段按 `hot` 与 `restart_required` 分类，无法实际重启 daemon 的字段不得报告 hot 成功；apply 失败保留可恢复文件/snapshot 并返回 `apply_mode=degraded` 或 `rolled_back`。

回滚仅作用 settings：关闭 Go flag → 禁止新写 → bounded drain → 恢复 Python owner → snapshot read-back 对照。回滚不删除 Go 已写数据，不触碰 Proxy/Accounts 等域；所有动作携带 actor、trace/request id、generation、snapshot/checksum、result 和 deadline，禁止携带 secret。

**并发与兼容**：

- 同一 Store/settings domain 使用 mutex 串行；`expected_generation` 不匹配返回 409 `generation_conflict`。旧 Vue flat/full patch 没有 generation 时先 reload 最新 raw 后 merge，以保留无关字段。
- `idempotency_key` 与 actor、canonical patch fingerprint 绑定；同 key 同 patch 返回原结果且不重复写/apply/audit，同 key 不同 patch 返回 409。无 key 请求不承诺跨重启幂等。
- context cancellation 发生在写前则无副作用；发生在原子替换期间由 writer 完成/报告明确结果，不能更新内存为未知成功；所有路径释放 domain lock 和临时文件。


#### C2：Proxy

组合根从 config 装载唯一 profiles/groups registry；读写 handler、selector 和 runtime projection 共用该实例。profile/group CRUD 先做 schema、引用、默认项和 legacy alias 校验，再通过 config repository 写入。raw proxy URL 只在 raw 存储中出现；为兼容现有 Vue 管理台，admin-only 编辑读取接口可返回原始 proxy URL，其他 public DTO、列表、日志和审计使用 `has_proxy`、`masked_url`、source、egress label、clearance boolean，且不得包含 proxy userinfo。runtime 仅允许本地状态/配置变更，lease 生命周期由公共 proxy core 管理，写入不得自动访问外网。

仍被账号、渠道或 lease 引用的 profile/group 不得直接删除；若未来提供级联删除，必须是单独的 admin 明确确认和幂等操作，不作为 C2 默认行为。真实 proxy health、clearance refresh 和 solver 调用属于 Phase D。

#### C3：Accounts/Auth Users

C3 以 `research/c3-accounts-auth-users-contracts.md` 为事实基线，拆为三个独立部署/回滚窗口：C3a Auth Users、C3b Account Groups、C3c Accounts。C3a 使用 `DomainAuthUsers`；C3b/C3c 使用 `DomainAccounts`，并共享 accounts generation。三个窗口都只接管同步本地控制面写入，不创建 Go task、不调用 refresh/probe/OAuth/Firefly 网络。

**组合根与端口**：

```go
type DomainWriteMeta struct {
    ExpectedGeneration *uint64
    IdempotencyKey     string
}

type CommitMeta struct {
    Generation        uint64
    CurrentGeneration uint64
    PreviousGeneration uint64
    Idempotent        bool
    Degraded          bool
    SnapshotID        string
}

type AuthUsersRepository interface {
    List(context.Context) ([]map[string]any, uint64, error)
    Create(context.Context, AuthUserCreate, DomainWriteMeta, Actor) (AuthUserResult, error)
    Update(context.Context, string, AuthUserPatch, DomainWriteMeta, Actor) (AuthUserResult, error)
    Delete(context.Context, string, DomainWriteMeta, Actor) (AuthUserResult, error)
}

type AccountsRepository interface {
    List(context.Context) ([]map[string]any, uint64, error)
    Create(context.Context, AccountCreate, DomainWriteMeta, Actor) (AccountWriteResult, error)
    Update(context.Context, AccountPatch, DomainWriteMeta, Actor) (AccountWriteResult, error)
    Delete(context.Context, AccountDelete, DomainWriteMeta, Actor) (AccountWriteResult, error)
    BatchUpdate(context.Context, AccountBatchPatch, DomainWriteMeta, Actor) (AccountWriteResult, error)
}

type AccountPoolReconciler interface {
    Reconcile(context.Context, []map[string]any, uint64) error
    MarkUnavailable(error)
}
```

实际 Go 类型可按包拆分，但 ownership 固定：composition root 创建一个 auth repository、一个 accounts repository、一个 `*accounts.Pool`、一个 `*proxy.GroupRegistry` 与每域唯一 owner；HTTP 只持有接口引用。顶层 domain service 只通过 `control.Manager.WithWrite` 获取一次 owner gate，closure 内调用不再获取 owner 的 raw JSON/config writer；禁止在该 closure 内调用同 owner 的 `OwnedWriter.Save*`，否则 `WriterOwner` 非可重入 mutex 会自死锁。`OwnedWriter` 只用于没有外层 Control gate 的独立低层调用，或未来设计显式 write permit。

**Auth Users data flow**：

```text
POST/DELETE /api/auth/users[/id]
  → RequireAdmin
  → UseNumber DTO + fields-present bitmap
  → name/role/scope/key + last-admin validation
  → DomainAuthUsers WithWrite
  → auth_users mutex: reload auth_keys raw
  → expected generation/idempotency
  → hash raw key in memory; discard raw after response assembly
  → snapshot/checksum → raw JSONWriter.SaveAuthKeys (single outer owner permit)
  → read-back/checksum → generation commit
  → public projection + audit
```

`allowed_channels` 必须保留未传、显式 null/[]、非空 list 三态；非空 list 中任何未知 channel 都拒绝。create 固定产生 `role=user`，HTTP update/delete 也按 Python 限定 `role=user`，外部预置 stored admin 返回 404。repository 的内部通用 mutation 仍保留 last-admin 防自锁不变量，供未来受控 admin-key 入口复用；legacy `config.auth-key` 只参与 key hash 冲突校验，不由该 repository 管理。

明文 key 不进入 idempotency record、snapshot metadata、audit 或 logger。创建时服务生成 raw key并仅在正常首次响应返回；若连接中断后用同一 idempotency key replay，repository 只能返回 public commit 事实，HTTP 映射为 `secret_replay_unavailable`，不能缓存明文 secret。轮换的 `key` 由管理员在请求中提供，服务只保存 hash，响应不回显。

**Accounts local CRUD data flow**：

```text
POST/DELETE /api/accounts[/update|batch-update|group]
  → RequireAdmin
  → DTO parse/operation boundary (`as_task=false` only)
  → channel/source/status/quota/group/proxy validation
  → DomainAccounts WithWrite
  → accounts transaction mutex: reload latest raw
  → expected generation/idempotency + candidate mutation
  → snapshot/checksum → raw JSONWriter.SaveAccounts (single outer owner permit)
  → read-back/checksum → durable generation commit
  → Pool.Reconcile(readback, generation)
  → admin edit ProjectRecords (restore top-level access_token only) + audit
```

Account admin edit projection 是明确例外：现有 Vue `mapBackendAccount/resolveToken` 依赖 `/api/accounts` 和账号写响应 `item(s).access_token` 建立逐账号 token 映射。因此 C3 在统一 `storage.ProjectRecord(s)` 递归脱敏后，只恢复顶层 raw `access_token`；`refresh_token/id_token/cookie/password`、nested credential、普通 user、日志、错误、trace、audit 继续脱敏。`/api/accounts/ids` 保持批量 token 兼容端点。

现有 Vue 还会把编辑投影中的 `cookie` 与 `proxy` 回填表单并随其它字段一起提交。账号 patch 在定位 raw item 后，必须逐字段计算该 item 的当前 admin edit projection：若请求的 `cookie` 或 `proxy` **精确等于该字段当前的脱敏投影值**，则把该字段视为未传并保留 raw 值；只有不同且不含脱敏标记的完整输入才执行替换。若 proxy 仍含 masked userinfo 但 host/scheme/port 已变化，则返回 `masked_value_requires_full_replacement`，要求管理员提交完整新 proxy；不得从旧 raw userinfo 与新 masked URL 拼接新值。禁止按全局字符串匹配把任意 `[REDACTED]` 当 no-op，也禁止把 mask 写入磁盘；no-op 规则只用于当前 raw item 与其投影的一一比较。

账号 patch 必须携带字段存在位，不能用零值覆盖未传字段；candidate 从 raw item clone，保留 credential、unknown/legacy 和运行统计字段。create 的 token 去重只在内存中比较，公开错误使用 opaque id/count。`refresh:true` 是旧 Vue 兼容输入而不是执行许可：已有 access token 时提交本地账号并标记 deferred；无 access token 的 cookie-only Firefly 无法在 C3 的 token-keyed 本地路由中稳定定位，创建或编辑均在 candidate 阶段以 `network_refresh_required` 拒绝。已有 access token 的 Firefly 账号按当前 raw item 的 masked round-trip 规则编辑。

**AccountPool 原地 reconcile**：

Pool 新增内部 `appliedGeneration`、`unavailableErr` 和 tombstone set；`Select` 在 unavailable 时直接返回安全不可用错误，并过滤 disabled/tombstone；最后一次 `Release/ApplyOutcome` 对 tombstone 且 in-flight=0 的账号执行清理。原地 reconcile 顺序：

1. 在 pool 锁内把 durable read-back 转为 normalized snapshot map。
2. 新账号插入；启用账号恢复可选资格；禁用账号标为不可选。
3. 删除账号若 `in_flight=0` 立即移除；否则保留 runtime slot 并标 `tombstone`，不允许新 selection，最后 release/outcome 后清理。
4. 对仍存在账号保留当前 in-flight/reservation/runtime outcome；只更新 durable 配置字段。
5. `generation <= appliedGeneration` 仅允许同 generation 的完全一致幂等 replay，否则拒绝 stale apply。
6. durable commit 后 reconcile 失败，Pool 进入 fail-closed unavailable；不能回到旧 snapshot 继续选择。通过 repository read-back + 同 generation 重试恢复。

锁序固定为 `accounts transaction mutex → storage write/read-back → pool reconcile lock`；AttemptRunner 不反向持 repository mutex。HTTP read 可直接加载 repository，不能在持 pool lock 时访问磁盘。

**Account Groups 双文件 transaction**：

`account_groups` 位于 `config.json`，但属于 Accounts domain。upsert 只写 config；bind 只写 accounts；delete group 同时改 config 与 accounts。为避免与 C1/C2 竞争 config 文件，C3b 必须复用 `config.Store.writeMu`，推荐统一入口：

```go
func (s *Store) ApplyAccountGroupChange(
    ctx context.Context,
    change AccountGroupChange,
    accounts []map[string]any,
    meta AccountWriteMeta,
    actor string,
) (AccountGroupCandidate, error)
```

对于双文件 delete，单个文件系统没有跨文件原子 replace，采用可补偿 transaction：

1. 锁 `accounts transaction mutex`，再进入 `config.Store` 的账户组写入口（内部 `writeMu`）；锁序全项目固定，C1/C2 不获取 accounts mutex。
2. reload 两份 raw，生成 config/accounts candidate，保存两份 before snapshot/checksum。
3. 先写 `accounts.json` 的解绑 candidate 并 read-back，再写 `config.json` 的 group candidate并 read-back；这样在中间状态下已不存在“账号引用已删除 group”。
4. 第二步失败时，用 snapshot 恢复 accounts；恢复也失败则 DomainAccounts degraded/fail-closed，并记录两个 checksum，不宣称成功。
5. 两份都成功后一次性推进 accounts generation，原地 `Proxy.ReloadFromConfig`，然后 `Pool.Reconcile`。

该事务在单进程 owner 下成立；跨进程 fencing 未证明时禁止对 live 路径启用。group upsert/delete 的 idempotency fingerprint 包含规范化 group 和受影响账号 opaque ID 集合，不能包含 token。

**持久化与错误提交点**：

repository 持有 domain commit generation/idempotency 表和 domain mutex；`auth_users` 与 `accounts` 分开计数，account groups 复用 accounts 计数。该 generation 与 `state.WriterOwner` 的 owner snapshot generation 是两套独立状态，不共用字段或冲突类型。每次 operation reload 最新 raw，使用顶层单次 owner permit 内的 raw writer 保留 Python 文件形状。`BackupError` 表示 primary 已提交，后续必须基于 primary read-back 继续 generation/pool apply，并标 degraded；其它写错或 checksum mismatch 尝试恢复 before snapshot，generation 不推进。

idempotency record 保存 actor、operation、canonical hash、public result、commit generation，不保存 raw request/credential。replay 返回 `generation`（原 commit）和 `current_generation`（当前域），以免客户端拿旧 generation 作为下一请求 fencing token。

**API routing 与 Phase D 隔离**：

必须优先注册精确子路径，避免未来 `/api/accounts/{account_id}` 吞掉 `ids`、`inspect-preview` 或 `refresh/progress`。同步 routes 只接管 C3 操作；`refresh`、`inspect`、`delete-batch`、`status-batch`、OAuth、tasks 保持 Python 路由/明确未接管响应。`as_task=true` 不得退化为同步危险写。

C3 不接管 `/api/accounts/export`：该路由在 C3 期间继续由 Python owner 提供现有 raw credential JSON/ZIP attachment 和 Vue `blob` 下载语义。Go 的 list/write response 继续 public projection；未来若增加脱敏导出，必须使用独立 additive route，不能改变现有 export 路由的 MIME、Content-Disposition 或凭据完整性合同。

**回滚与恢复**：

C3a、C3b、C3c 分别执行：关闭对应 flag → bounded drain → repository read-back/checksum → 停止新 pool apply（C3b/c）→ 恢复 Python owner/route → 必要时恢复写前 snapshot → 原地 reload registry/pool。rollback 不删除已提交数据；若选择保留 Go commit，Python 必须从该 commit read-back 后恢复 owner。任何 secret-bearing create/rotate rollback 都不尝试从 audit 恢复明文 key。

C3 完成后仍不接管认证 `last_used_at` telemetry、自动删限流账号、token alias、refresh/probe/task worker；这些由 Phase D/E 在唯一 runtime writer 证明后处理。

#### C4：Gallery tags 写入与公开静态读取

**切片边界**：C4 不是完整媒体 writer 迁移。它只接管 `image_tags.json` 的 admin metadata set/delete，并把既有、无副作用的 `MediaReadHandler` 挂载到公开原图和已存在 thumbnail 路径。`image_index.json` 是 tags mutation 的只读授权依据，不能在本切片以“更新 metadata”为名重建、扫描或写入 index；blob delete、ZIP、attachment、compress、cleanup、retention、WebDAV/R2、producer/task 和 image conversion 均维持 Python/后续 phase owner。

**组合根与端口**：

```go
type GalleryWriteMeta struct {
    ExpectedGeneration *uint64
    IdempotencyKey     string
}

type GalleryTagRepository interface {
    Generation() uint64
    SetTags(context.Context, string, []string, GalleryWriteMeta, Actor) (GalleryTagResult, error)
    DeleteTag(context.Context, string, GalleryWriteMeta, Actor) (GalleryTagResult, error)
}

type GalleryTagResult struct {
    Tags              []string `json:"tags,omitempty"`
    RemovedFrom       int      `json:"removed_from,omitempty"`
    Generation        uint64   `json:"generation"`
    CurrentGeneration uint64   `json:"current_generation"`
    PreviousGeneration uint64  `json:"previous_generation"`
    Idempotent        bool     `json:"idempotent"`
    Degraded          bool     `json:"degraded"`
    SnapshotID        string   `json:"snapshot_id,omitempty"`
}
```

`internal/app` 必须一次性构造并注入同一个 `GalleryDomain`、`GalleryTagRepository`、`*media.Gallery`、catalog、tag store、local blob store 和 thumbnail cache root；`internal/httpapi` 只保留接口/只读依赖，不能自行构造 catalog/store/handler。`GalleryDomain` 持有 transaction mutex、commit generation、有限 idempotency 表、unavailable 状态、snapshot/checksum provider 和 `control.Manager` 的 `DomainGallery`；顶层操作仅一次进入 `Control.WithWrite(DomainGallery, ...)`，closure 内使用 raw `JSONTagStore`/catalog reader，禁止再次经同 owner `OwnedWriter` 获取 permit。

未配置 local blob、catalog、tags store 或 thumbnail root 时，写 repository 不做猜测/创建目录而是 fail-closed；只读 list 保持现有安全降级。`image_storage.mode=webdav`、webdav-only item 或任何 root 来源无法证明都不由 C4 写入/读取远端。

**tags 写数据流**：

```text
POST /api/images/tags 或 DELETE /api/images/tags/{tag}
  → RequireAdmin + strict DTO/path decode
  → GalleryDomain mutex + reload catalog/tags primary/.bak
  → catalog/local-root authorization + NormalizeRelativePath/ResolveUnderRoot
  → expected_generation / idempotency check
  → write-before primary/.bak snapshot + checksum
  → Control.WithWrite(DomainGallery) 单次 permit
  → JSONTagStore.Set/DeleteTag (atomic primary + .bak)
  → strict primary read-back + checksum
  → generation/idempotency commit + redacted audit + Python-compatible projection
```

`POST` 是 set，而非 add：tags 必须为 `[]string`，`NormalizeTags` 执行 trim、去空、稳定去重；空结果移除 rel key。目标 rel 必须同时通过 shared safe path 并存在于 catalog 的 local 项目。`DELETE` 先规范化 tag，之后从全部合法现有记录移除，返回 `removed_from`。未经控制字段的旧 Vue body 在 mutex 下仍可执行；加性 `expected_generation` 和 `idempotency_key` 只参与 domain control，绝不持久化到 `image_tags.json`。

tag set/delete 均先 reload，防止外部 Python commit 被内存覆盖；candidate 不得删除或改写 index unknown/provenance。所有 rel、thumbnail name 和 archive/static request 复用 `media.NormalizeRelativePath` / `ResolveUnderRoot`，拒绝绝对、盘符、UNC、NUL、空段、`.`/`..`、backslash、双编码和 symlink/junction escape；handler 不得复制第二套 path logic。

**提交、恢复与并发**：

1. `GalleryDomain.mu` 串行 catalog/tags mutation；静态读取不获得写锁、不写 JSON，也不触发 thumbnail maker。
2. 每次 non-no-op tag mutation 取得写前 tags primary/`.bak` snapshot、checksum、generation、actor、trace/request；严格读取失败（主/备均坏）不当成空文件。
3. `JSONTagStore` 的现有 `jsonio` 边界负责同目录 UTF-8 temp、atomic replace、`.bak`、`UseNumber` 和路径内序列化。primary 成功而 `.bak` 失败是 durable committed-degraded：以 primary read-back 为准推进 generation，并记录 `degraded=true`；不得错误恢复旧 snapshot 覆盖已提交 primary。
4. primary/read-back/checksum 失败则独立、有限 context 恢复写前 snapshot；恢复失败使 GalleryDomain unavailable/flag fail-closed，不能返回部分成功。取消发生在 commit 前无副作用；commit 边界后必须从 read-back 证明最终状态。
5. expected generation 不符、同 idempotency key 不同 actor/operation/fingerprint 均 409；同 key 的 committed replay 不重复 write/audit，返回原 commit `generation` 和请求时 `current_generation`。真正 no-op（同 tags set、删除未出现 tag）不写盘、不推进 generation、不占用 idempotency key。

**static read 装配**：

```text
/images/<rel>             → NewMediaReadHandler(localBlob, "/images/")
/image-thumbnails/<rel>   → NewMediaReadHandler(thumbnailBlob, "/image-thumbnails/")
                               .WithSuffix(".png")
```

两个 handler 必须在 `httpapi.Server` mux 显式注册，不能依赖 SPA fallback；设置公开 `Access-Control-Allow-Origin: *`，允许 GET/HEAD/OPTIONS，继续由 `http.ServeContent` 完成 Range、If-Modified-Since 和 HEAD。它们没有 `RequireAdmin`，以匹配 Python 公开 bytes 契约；admin download attachment 仍由 Python route 提供。thumbnail cache root 必须与 blob root 不重叠，且只提供已存在 `<rel>.png`：公开请求未命中、maker 失败或远端项均不生成、删除或修改状态。当前 `StdlibThumbnailMaker` 仅 PNG passthrough，不得被 C4 当作 Pillow/EXIF/320×320 等价实现。

**HTTP 合同与错误映射**：

| 路由 | owner | 成功形状 | 关键拒绝 |
|---|---|---|---|
| `POST /api/images/tags` | C4 Go（active+flag） | `{ok:true,tags,...commitMeta}` | 400 DTO/path，404 catalog item，409 generation/idempotency，503 gate/local-root |
| `DELETE /api/images/tags/{tag}` | C4 Go（active+flag） | `{ok:true,removed_from,...commitMeta}` | 同上；空/非法 tag 400 |
| `GET|HEAD /api/images*` | Go read projection | 既有 Python/Vue shape | admin 401/403，method 405 |
| `GET|HEAD|OPTIONS /images/*` | Go public static | bytes/Range/HEAD，CORS | 404 safe-path/missing，405 other method，零写副作用 |
| `GET|HEAD|OPTIONS /image-thumbnails/*` | Go public static | existing `<rel>.png` bytes，CORS | 同上；不按需生成 |
| delete/download/compress/cleanup | Python | 保持现有形状 | C4 Go 不注册/接管 |

所有管理错误继续 FastAPI `{"detail":...}`；静态 not-found 是 `{"detail":"image not found"}` 且带 CORS。审计只写 domain/action、actor、opaque rel/tag fingerprint、count、generation/current generation、snapshot/checksum、trace/request、degraded/result；不写 raw rel、绝对 root、请求体或 credential。

**回滚**：关闭 `go_migrate.gallery.enabled` → 拒绝新 Go tags 写 → bounded drain domain mutex → strict read-back/checksum → 恢复 Python route/writer owner → 需要时按写前 tags snapshot 恢复并再次 read-back。static handlers 在 rollback 后可继续读同一 root，但绝不写；回滚不触发 blob/thumbnail 删除或 index rebuild。跨进程 Python/Go fencing 未证明时，只允许临时 root fixture 或部署 gate，不得将 live data 路径作为并发写实验。

**离线验收**：追加 TempDir/httptest/fake-control 的 tags domain、snapshot/backup、strict `UseNumber`/unknown round-trip、owner/flag、generation/idempotency、cancel/concurrency、error/audit redaction 与 rollback 测试；补 static mux integration 覆盖 public CORS/HEAD/Range/If-Modified-Since、cache suffix、missing cache、双编码 traversal、Windows drive/UNC、symlink/junction 和无写副作用。运行定向及全量 Go tests/vet/build、Python Gallery contract fixture/`py_compile`、`git diff --check`；不运行 Docker、数据库或真实网络。


#### C5：Logs/Usage

Logs 使用 append-only JSONL repository，不能把 `logs.jsonl` 改写成 JSON array；Usage 通过 append/query/retention port 管理。管理操作可切换到 Go，但生产 CallRecorder、RuntimeLogger、渠道结算仍由 Python 保持 owner，直到 Phase D/E 完成。

Usage retention 只删除 detail rows，daily aggregate rows 永久保留；查询维持 account/trace/channel/time filters、newest-first 和 cap。所有记录先 redaction，再写入，保留 `channel_id`、operation、call_id、trace_id、task_id、opaque account identity 和 upstream id（适用时）。日志/usage 的删除、导出和失败恢复都写 audit/degraded event，禁止保存 token/cookie/raw request/response。

#### C 总体数据流与回滚

```text
admin request
  → auth + domain scope + DTO validation
  → expected generation / idempotency check
  → domain repository read + write-before snapshot
  → owner gate (active + go)
  → atomic primary + .bak write
  → read-back/checksum + in-memory apply
  → audit/degraded observation
```

回滚时关闭该域 Go flag → 禁止新写 → bounded drain → 恢复 Python writer/route → 必要时加载写前 snapshot → read-back 对照 → 记录 rollback generation。回滚不删除 Go 产生的数据，不影响其他域已经完成的切换。任何 rollback window 内的异常都只回滚当前域，不进行跨域全量恢复。

### Phase D：任务 runtime/scheduler

实现 account watcher、refresh、image/video poll、cleanup、backup、retention、scheduler、drain 和 crash recovery。任务 owner 必须持久化，不能因为进程退出丢失或被两套 worker 重复消费。

### Phase E：ChatGPT 流量

先 fake/fixture 对照 requirements/sentinel/PoW/Turnstile boundary、conversation SSE、quota、image tool、错误和取消；再 shadow；最后在明确授权环境按 text → image/search 切流。bridge 在 Go native transport 验收前保留。

### Phase F：Firefly、其他渠道和注册

Firefly → Vivify → GPT Image 2/ELSS/ToksHub/igly → RegistrationManager/MailProvider。每个渠道必须完成 registry、source type、credential、meter/probe、provider、任务/媒体/usage/log、配置 flag、恢复和回滚。

### Phase G：transport replacement/decommission

同一请求样本对照 curl_cffi 和 Go native HTTP/TLS/HTTP2，包括 headers、代理、cookie/token、SSE、上传下载、timeout、cancel。按渠道 acceptance 通过后删除 adapter。最后停止 Python main writer/scheduler/API，确认 Go 唯一 owner 后移除 FastAPI 主运行依赖。

## 7. 失败、回滚和观测

- 每次切换写入或流量必须产生 generation、owner、flag、snapshot id、rollback deadline 和审计事件。
- 任何 provider、storage、scheduler、transport 错误必须保留 channel/operation/trace/call/task/upstream ids，且脱敏后写入日志。
- 429 quota exhausted 与 503 temporary unavailable 必须保持不同错误分类。
- 取消和超时必须释放 account reservation、proxy lease、task worker 和 transport response。
- 回滚顺序：关闭 Go route/writer → 停止 Go worker → 等待 drain → 恢复 Python route/writer → 恢复快照（如需要）→ 对照健康检查。
- rollback 不是删除 Go 数据；必须保留可读快照和审计记录。

## 8. 兼容性与安全

保持 `Authorization: Bearer`、Anthropic `x-api-key`、OpenAI/Anthropic/非 `/v1` envelope、SSE framing、Vue 字段和 legacy config/storage。只读 API 不能产生写入副作用。

所有公共 projection 使用统一 redactor：token、refresh token、cookie、Bearer、password、API key、proxy userinfo、clearance、raw base64 不得出现在公网/普通 user response、log/trace/audit。C3 admin account edit DTO 是受控兼容例外：先递归脱敏，再仅恢复顶层 access token；`/api/accounts/ids` 仍为批量 admin 特例。后续可独立评审改为 opaque handle。

solver 只保留独立服务边界：Go 负责 client、配置、health、timeout/cancel/error mapping；不在 Go 重写 Camoufox、Patchright 或 Turnstile 内部自动化。

## 9. 回滚与运维

当前 Python 继续作为 fallback。每个切片必须能单独关闭 flag；Go 未配置 provider、storage 或 solver 时应安全降级，而不是悄悄访问真实网络。生产切换前必须完成本地 fake/fixture、临时目录、故障注入和对照测试；真实上游验收不得在本地默认执行。

核心可操作候选版本通过后仍保持 Python owner 与 flag off。C6-5 未闭合前，禁止把 Go writer 指向生产 live `data/`。统一离线验证：`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、相关 `py_compile`/fixture、`git diff --check`；不跑 Docker/数据库/外网。
