

### Track A/Track B 本地任务、图片、搜索与探活合同

#### 1. Scope / Trigger
- Trigger：Go shadow 从对话基础扩展到 TaskManager、图片任务、web-search 与 quota probe 的本地垂直切片。
- Scope：只允许显式注入 fake/local provider、TempDir/httptest、本地 Python fixture；默认 Python owner、Go flag off，不自动连接真实上游。
- Out of scope：真实 search/image/video provider、OAuth refresh、scheduler、WebDAV/R2、生产 owner/consumer 切换。

#### 2. Signatures
```go
type ImageTaskRepository interface {
    SubmitGeneration(context.Context, ImageTaskActor, ImageGenerationRequest, string) (ImageTaskItem, error)
    ListTasks(ImageTaskActor, []string) (ImageTaskListResult, error)
    QuotaSummary() map[string]any
    ResumePoll(context.Context, ImageTaskActor, string, float64) (ImageTaskItem, error)
}
type search.Provider interface { Search(context.Context, string) (search.Result, error) }
type TerminalSink func(tasks.TerminalEvent)
type QuotaProbe interface { Probe(context.Context, map[string]any) (QuotaProbeResult, error) }
```

#### 3. Contracts
- Task submit 必须先 checkpoint 成功再入队；worker 数有界；shutdown 后新 runner 返回 `ErrShuttingDown`；取消先持久化 `cancel_requested` 再调用 cancel func。
- terminal sink 只在首次进入 completed/failed/cancelled 时于 Manager 锁外触发；result/error 先脱敏。cancelled 不写成功 Usage；JSONL 必须追加，不得覆盖既有日志。
- 图片幂等键绑定 owner + client_task_id + canonical request；不同 owner 隔离。结果提交按 blob → catalog，catalog 失败/取消清理 blob；runner 写前复查 `DomainImageTasks` gate。
- 图片任务公开 error 必须统一 `RedactAuth`；payload 中 prompt 可用于 checkpoint/指纹，但不得由列表/日志直接回显。
- `/v1/search` 与 chat web-search 分支仅在 search flag 开启且 provider 非 nil 时运行；默认关闭不发请求。SSE 正常结束才发送 `[DONE]`，取消后停止输出。
- `/api/accounts/probe` 仅 admin，写回必须经 `DomainAccounts` gate；ProbeRefresher 默认 nil，四态为 ok/exhausted/invalid/unreachable，unreachable 只记 attempt、不篡改现有 status/quota。网络探活必须通过 `PlanProbe` 在锁外执行，`Commit` 仅在 owner-gated 短写窗口内应用；Commit 前按当前 stale 状态过滤旧计划，避免并发探活或管理端更新被旧观察覆盖。

#### 4. Validation & Error Matrix
| Condition | Required behavior |
|---|---|
| provider/repository 未装配或 flag/owner 未启用 | 501/503 fail-closed，无文件/任务/外网副作用 |
| 同 client_task_id 同 fingerprint | 返回既有任务，不重复执行 |
| 同 client_task_id 不同 fingerprint | 409 conflict |
| task manager shutting down | 503 `shutting_down` |
| 图片 catalog 提交失败/取消 | 清理已写 blob，任务 failed/cancelled |
| search/probe context cancelled | 停止 provider，映射取消状态，不泄漏 credential |
| probe unreachable | 只写 attempt/error 痕迹，不改变 status/quota |

#### 5. Good/Base/Bad Cases
- Good：本地 fake image 产生 bytes，blob 与 catalog size 一致，任务终态投影追加到本地 Usage/Logs。
- Base：默认 app 的 ImageTasks/ProbeRefresher/Search 为 nil，相关写路由 503/501，data 目录不创建。
- Bad：每任务启动无界 goroutine；terminal log 使用 `os.WriteFile` 覆盖 JSONL；runner 在 owner rollback 后继续写 blob/catalog；把 raw provider error 原样回给普通 user。

#### 6. Tests Required
- Task：checkpoint/payload/幂等/worker cap/queued cancel/shutdown/drain/terminal once/多条 JSONL 追加。
- Image：owner isolation、blob-before-catalog、catalog failure cleanup、cancel cleanup、rollback 后拒写、error 脱敏、quota/resume stub。
- Search：flag-off、nil provider、非流式、SSE、citation、unsupported tool 降级、取消与敏感扫描。
- Probe：四态、stale/batch、durable generation、admin/405/400/503、取消和错误脱敏。

#### 7. Wrong vs Correct
```go
// Wrong: 只在 submit 时检查 owner，后台 runner 无条件写文件。
tasks.Submit(opts, func(ctx context.Context, h tasks.Handle) error { return blobs.Save(rel, data) })

// Correct: submit 受 gate；真正提交 blob/catalog 前再次确认写权仍有效。
if !control.CanWrite(control.DomainImageTasks) { return &ImageTaskWriteNotEnabledError{} }
```



C5c 的 durable usage 写域必须沿用 C5b 的单 permit 与恢复模式，但 channel usage 的存储合同是**裸 JSON 数组**（`channel_usage.json`），不是 JSONL。`UsageDomain.Append`、`UsageDomain.RunRetention` 和 `UsageDomain.Query` 的最小接口如下：

```go
type UsageRepository interface {
    Generation() uint64
    Append(context.Context, usage.Entry, usage.WriteMeta, usage.Actor) (usage.AppendResult, error)
    RunRetention(context.Context, int, usage.WriteMeta, usage.Actor) (usage.RetentionResult, error)
    Query(context.Context, storage.UsageQuery) ([]map[string]any, error)
}
```

### 1. Scope / Trigger
- Trigger：为 channel usage 提供可回滚的本地管理写边界；跨 usage、storage、HTTP、control 和配置 flag。
- Scope：`POST /api/usage/append`、`POST /api/usage/retention`、严格只读 `Query`；默认 flag 关闭，生产渠道结算、attempt runner 和 retention scheduler 继续由 Python owner 执行。
- Out of scope：将 UsageDomain 接入 `/v1` 热路径、后台 scheduler/worker、真实渠道、数据库、Docker、外网及跨进程 writer fencing 的生产启用。

### 2. Signatures
- `Append(ctx, Entry, WriteMeta, Actor)`：规范化并追加单条 entry；按 `id` 去重。
- `RunRetention(ctx, retentionDays, WriteMeta, Actor)`：UTC 日边界；先写聚合，再删除过期明细。
- `Query(ctx, storage.UsageQuery)`：strict reload，复用既有过滤和 cap 1000；不获取写 owner permit。
- 管理路由仅 admin Bearer；成功响应保留 `item`/retention 统计并附 generation、current_generation、previous_generation、idempotent、degraded、snapshot_id。

### 3. Contracts
- owner gate：每个 mutation 顶层只调用一次 `control.Manager.WithWrite(control.DomainUsage, ...)`；closure 使用 raw JSON writer，禁止嵌套 `OwnedWriter`。owner 必须 `active+go` 且 `go_migrate.usage.enabled`/`CHATGPT2API_GO_WRITE_USAGE` 开启。
- 组合根只有在 JSON backend 且 reader 的 `Backend().Details["channel_usage_path"]` 非空时装配 writer；不能从 `DataDir` 猜路径。非 JSON backend 返回 `503 storage_backend_unsupported`，不连接数据库。
- `channel_usage.json` 始终写裸 list；保留 unknown fields 和 `json.Number` 精度。写前 strict reload：主文件有效使用主文件；主文件/根形状损坏时尝试有效 `.bak`；主备均坏 fail-closed；主备都不存在才初始化空数组。
- Append 先执行 `usage.Normalize`；`trace_id/channel/account_id` 非空，action/result 必须是已知枚举；`cost.Raw`、extra、note 和任何嵌套值在落盘前经过 `observability.SanitizeValue`，不得保存 token/cookie/Bearer/password/API key/proxy/base64。`account_id` 必须由调用方提供已匿名化值，不从 credential 派生。
- Append 的新 entry 使用 Python 兼容字段；相同 `id` 已在文件中是 true no-op，不写盘、不推进 generation、不占 idempotency key。普通 idempotency key 绑定 actor、operation 和 canonical entry fingerprint；同 key 同请求 replay 不重复写/apply/audit，不同 actor/payload 返回冲突。
- Retention 默认 30 天，cutoff 为 UTC 当日 00:00 减保留天数；按 `(channel, account_id, action, result)` 聚合 `[day_start, day_end)` 明细，全部聚合提交后才 prune `ts < cutoff` 的明细，聚合行永久保留。聚合幂等必须按稳定 trace id `daily-agg:YYYY-MM-DD:channel:account:action:result` 判重。
- 持久化聚合行不能复用内存 `AggregateRow.AsEntry`：必须 `ts=day_start+12h`，`note=daily_aggregate`，`cost.aggregated=true`、`cost.count`、`cost.credits`、`cost.quota`、`cost.day`，且不得把 count 放入顶层 `extra`。
- 每个非空写都执行 snapshot/checksum → 原子 primary + `.bak` → primary read-back/checksum → 单次 generation commit。`BackupError` 表示 primary 已提交，read-back 成功则 `degraded=true` 继续提交；普通失败恢复写前 snapshot，恢复失败永久 unavailable/fail-closed。恢复使用独立 `context.Background()` + 5 秒上限。
- 所有审计只允许 opaque fingerprint、actor、operation、counts、generation/checksum、request/trace、degraded/result；禁止 raw entry、路径、请求体和 credential。C5c 不接管 Python 的生产 usage 记录和 retention scheduler。

### 4. Validation & Error Matrix
| Condition | Required behavior |
|---|---|
| missing/invalid admin / non-admin | 401 / 403，`detail` envelope |
| non-POST mutation method | 405 |
| body null/non-object、entry 字段类型错误、unknown action/result、空必填 | 400 `invalid_request` / `validation_error` |
| owner inactive/Python、flag off、repo 未装配 | 503 `write_not_enabled` |
| non-JSON backend | 503 `storage_backend_unsupported`，不连接数据库 |
| duplicate entry id / retention 无过期明细或无新聚合 | 200 true no-op；不写盘、不推进 generation、不占 idem key |
| stale generation / idempotency conflict | 409 对应 code，返回 current generation |
| primary/backup 严格读取失败 | 503 `usage_unavailable`；不得空列表覆盖损坏数据 |
| primary committed + backup failure | read-back 成功则 200 `degraded=true`；不可证明则 unavailable/fail-closed |
| ordinary write/read-back/checksum failure | 安全 500；独立 snapshot restore，restore 失败后 fail-closed |
| context cancelled before commit | 503 `cancelled`，无副作用 |

### 5. Good/Base/Bad Cases
- Good：TempDir 的裸 JSON 数组追加合法 entry，unknown 字段、`json.Number` 和脱敏 cost.Raw 保留/保护，generation 只推进一次。
- Good：过期明细先生成 Python 形状的 stable daily aggregate，再删除明细；重复 retention 不生成第二条聚合。
- Base：重复 entry id、无过期明细或已完成 retention 返回 no-op，不创建 `.bak` 或 idempotency 记录。
- Base：默认 Python owner/flag off；HTTP 写入拒绝且不会创建 channel usage 文件。
- Bad：使用 `AggregateRow.AsEntry` 直接落盘；会造成 trace_id、时间戳、`cost.count/day` 偏离 Python 并可能双重聚合。
- Bad：使用 `LoadChannelUsage` 的 object-only 投影重写并丢弃非 object 原始元素，或把 `cost.Raw` 原样写盘；会破坏未知数据和敏感信息边界。

### 6. Tests Required
- Domain：Normalize 严格字段/枚举、cost.Raw/extra/note 脱敏、unknown 字段和大整数保留、duplicate-id no-op、generation/idempotency replay/conflict、并发串行。
- Retention：UTC cutoff、half-open daily buckets、稳定 `daily-agg` trace id、`+12h` timestamp、`cost.count/day`、聚合永久保留、先 aggregate 后 prune、cap 50000、repeat no-op。
- Persistence：主备 strict reload、首次空数组、原子写、BackupError degraded、read-back/checksum failure、独立 5 秒 restore、restore failure unavailable、取消。
- HTTP/App：admin 401/403/405、严格 DTO、owner/flag 矩阵、non-JSON unsupported、409/500/503 envelope、reader/path 同源、现有 read-only usage 响应不回归。
- Offline：`go test ./internal/usage ./internal/httpapi ./internal/app ./internal/storage -count=1`、`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、`git diff --check`；Python fixture 可用假数据，不访问真实渠道。

### 7. Wrong vs Correct
#### Wrong
```go
// AsEntry 仅适用于内存 ledger；直接持久化会丢 Python daily aggregate 合同。
items = append(items, aggregateRow.AsEntry(dayStart))
```

#### Correct
```go
agg := map[string]any{
    "id": newID(),
    "ts": dayStart + 12*3600,
    "trace_id": "daily-agg:" + day + ":" + channel + ":" + account + ":" + action + ":" + result,
    "channel": channel, "account_id": account, "action": action, "model": "",
    "result": result, "note": "daily_aggregate",
    "cost": map[string]any{
        "aggregated": true, "count": count,
        "credits": credits, "quota": quota, "day": day,
    },
}
```

正确实现将 UsageDomain 作为唯一受控 writer，严格区分 Python 生产结算 owner 与 C5c 管理操作；聚合、脱敏、快照、恢复和幂等都在 durable 边界内完成。

#### C6.1.1 共享资源级 ProcessLock（已完成基础切片）

- `ProcessLock.Acquire(ctx, resource)` 的入参是稳定资源键，不再假定资源等于逻辑 domain。
- `Manager.WithWriteResource(domain, resource, ctx, fn)` 用于共享文件写入；兼容旧 `WithWrite`，后者仍使用 domain 资源键。
- 为兼容既有锁目录，`WithWriteResource` 先取得 domain lock，再取得 resource lock；Settings、Proxy、Account Groups 对共同的 `config.json` 传入同一 canonical resource，独立数据域继续使用各自资源键。
- 非 domain 资源的锁目录名使用 SHA-256 opaque hash；marker、错误、status、audit 不得暴露绝对路径或原始资源键。锁仍是合作 writer 的单 permit，不是 stop-proof，也不能阻止不遵守协议的 Python writer。
- resource 临界区必须覆盖 strict reload → mutate → atomic write → read-back/checksum → generation commit；获取任一锁失败时 closure 不执行并 fail-closed。
- 已验证：`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、`git diff --check`。仍未完成跨进程 generation/checksum fencing、跨重启 idempotency、Python parity 与 live path 切换。

### C7 核心 Go 可操作候选版本：任务与图库安全边界

- `WriterOwner.Switch` 只改变内存；必须在同一 domain 上成功 `Save` 后才设置 `persisted` 并允许 Go 写入口。未持久化、owner 非 Go、flag 关闭或 lease 失效均 fail-closed。
- 显式 checkpoint 恢复失败不得降级为可写内存 `TaskManager`；提交、恢复、取消和持久化均拒绝，避免内存状态与磁盘状态分叉。终态 durable 写失败时任务保持非终态，不得虚报 completed/failed/cancelled。
- ImageTask 候选装配必须显式同时提供 fake/local provider、catalog path 与 blob root；组合根不得从 `DataDir` 猜路径。ImageTaskDomain 与 Gallery 必须共享同一 `JSONCatalog`/`LocalBlobStore`，结果按 blob-before-catalog 提交，catalog 失败清理 blob。
- fake provider 与 loopback Python fixture 仅用于离线验收，不代表真实 ChatGPT/Firefly provider；生产 allowlist 不加入 loopback，日志、错误、audit 与 checkpoint 投影必须脱敏 credential。

**Required tests**：owner Switch/Save/restart 矩阵；checkpoint 损坏拒写；terminal persist failure 保持非终态；同源 `/api/images` 与 `/images/*`；catalog failure cleanup；路径穿越 404；默认未装配 503。

### C6.1.1 共享资源级 ProcessLock（已完成基础切片）

- `AccountGroupsRepository.Delete` 在解绑 `accounts.json` 之前，先原子写入同目录 `.account-groups.txn` intent marker；marker 只允许 schema、operation、归一化 group id、时间等元数据，不得保存 accounts/config 原文或凭据。
- marker 的生命周期覆盖两文件窗口：accounts 解绑成功、config group 删除成功后清理；config 删除失败且 accounts 补偿恢复成功后清理；任意进程在清理前崩溃，下一次 `NewAccountsDomain` 必须检测 marker 并将整个 Accounts 域置为 unavailable，要求人工或后续显式 reconciler 对账，禁止自动猜测哪一文件是权威并继续写。
- marker 缺失表示没有已知未完成 C3b delete；marker 损坏、未知 schema/operation 或无法读取同样 fail-closed。marker 文件本身不作为 generation/idempotency 持久化，也不宣称完成自动恢复。
- 该机制覆盖“accounts 已提交、config 未提交”“config 已提交、清理未完成”等重启窗口的安全拒写；仍需后续补充基于持久化 generation/checksum 的自动对账与跨重启幂等合同。

**Good**
```text
写 marker → accounts 原子提交 → config 原子提交 → 清理 marker；重启无 marker，可继续正常写。
```

**Bad**
```text
accounts 已解绑后进程崩溃，但无 durable intent；新进程把 config 旧 group 当作一致状态继续写。
```

**Tests Required**
- TempDir 创建合法 marker 后重建 AccountsDomain：必须 unavailable，Bind/Upsert/Delete 均拒写。
- marker 损坏、未知 schema、缺少 group id、读取权限失败：均 fail-closed，错误不得泄漏路径或凭据。
- 成功 Delete 与补偿恢复路径均确认 marker 清理；自动 reconcile 和 generation/idempotency 跨重启仍列为 deferred。

#### C6.1.3 共享 config.json 持久化 generation/checksum fencing（C6-P1 已完成）

- Settings/Proxy/Account Groups 的 config 写共享一个持久化 fencing sidecar
  `<config.json>.generation.json`，schema 为 `{schema_version, settings_generation,
  proxy_generation, checksum}`；settings/proxy 各自独立计数，account groups 写只刷新
  共享 checksum（其 generation 由 accounts 域仓库持有）。sidecar 只含
  schema/generation/checksum，权限 0600，错误与审计不得含原始路径或配置内容。
- 写前 stale 校验：存在基线时，当前 config.json 内容的规范 SHA-256（解码后 canonical
  compact；主文件缺失/损坏/为目录时回退有效 `.bak`，与 Load 恢复语义一致）必须等于
  sidecar 记录的 checksum，否则拒绝写（fail-closed），避免覆盖 Go 未观察到的外部
  （Python/运维）改动。主文件本身有效但被外部改写时仍走 primary，checksum 不匹配即
  fail-closed，不以 `.bak` 静默恢复掩盖外部改动。
- 写后原子提交：config.json 原子写 + read-back/checksum 验证通过后，sidecar 以同目录
  temp + rename 原子提交新 generation 与 checksum；提交失败使 Store 永久 unavailable
  （无法证明 fencing 状态），后续 Settings/Proxy/Account Groups 写与 Save 全部拒绝。
- 重启恢复：Load 时读 sidecar 恢复 settings/proxy generation 与 checksum 基线；缺失 =
  首写（gen 0，无基线）；损坏/不可读/校验和不匹配 = fail-closed（只读仍可用，写路径
  拒绝直到进程重启重建）。
- 保留 C6.1/错误合同：`BackupError` 表示 primary 已提交，此后 read-back/checksum 失败
  不得用写前 snapshot 覆盖 primary，保留提交态并持久 fail-closed；恢复路径使用独立
  `context.Background()` + 5 秒上限。
- HTTP 写错误映射：Settings、Proxy、Account Groups 的 `StaleConfigError` 统一返回
  HTTP 409、`detail.code=stale_config`，只输出固定安全文案，不回显 checksum、路径或
  配置内容。Account Groups 必须先判断 `accounts.UnavailableError`，避免双文件补偿失败
  后把已 fail-closed 的 Accounts 域误报为可重试的 stale conflict。
- 保持 Python owner / Go flag off：sidecar 仅在真实 Go 写提交后创建；默认 owner
  inactive/python + flag off 下不产生任何新文件，`.gitignore` 已忽略 `*.generation.json`。

**Good**
```text
Go 写提交 → config.json 原子替换 + `.bak` → read-back/checksum → sidecar 原子提交新
generation/checksum；重启 Load 从 sidecar 恢复计数，外部改写被 stale 校验拒绝。
```

**Bad**
```text
主文件被外部改写后 Go 仍按旧 checksum 覆盖写；sidecar 提交失败后继续写且不 fail-closed；
把 auth-key/access_token/路径写进 sidecar 或错误；`BackupError` 后 read-back 失败仍用
旧 snapshot 回滚 primary。
```

**Tests Required**
- TempDir：首写无 sidecar 基线；写后 sidecar 存在且只含元数据；settings/proxy 计数独立
  持久化；account groups 刷新 checksum 不推进计数。
- 写前外部改写：Settings/Proxy/Account Groups 均拒绝 `StaleConfigError` 且不覆盖外部内容。
- 重启：sidecar 损坏/校验和不匹配 fail-closed、只读可用；主文件损坏但有效 `.bak` 与
  sidecar 一致时从 `.bak` 恢复并继续可写。
- 故障注入：sidecar 提交失败 → 持久 unavailable；`BackupError + read-back/checksum`
  失败不恢复旧 snapshot。
- 默认 flag off / Python owner 不产生 sidecar；`git diff --check`、`go vet ./...`、
  `go build ./cmd/jovemage`、`go test ./internal/config ./internal/accounts -count=1` 全通过。




**Wrong**
```go
// Settings 与 Proxy 各自拿不同 domain 锁，仍可能并发覆盖同一 config.json。
manager.WithWrite(control.DomainSettings, ctx, writeSettings)
manager.WithWrite(control.DomainProxy, ctx, writeProxy)
```

**Correct**
```go
resource := canonicalConfigResource(store)
manager.WithWriteResource(control.DomainSettings, resource, ctx, writeSettings)
manager.WithWriteResource(control.DomainProxy, resource, ctx, writeProxy)
```


#### 1. Scope / Trigger
- Trigger：Phase C 从进程内 owner gate 进入生产切换前的跨层安全验收；涉及 control、state、app、HTTP、config 和运维部署 gate。
- Scope：在既有 `active+go` 与 domain flag 之外增加按域 Python 停止证明、owner lease 强制失效、显式续租和只读控制面状态观测；继续默认 Python owner 与 flag off。
- Out of scope：本切片不宣称实现跨进程互斥锁、陈旧 writer fencing token、Python shutdown hook、跨重启 idempotency 持久化、真实生产切流、Docker、数据库或外网。

#### 2. Signatures
```go
type StopProof interface {
    PythonStopped(domain string) bool
}

func (m *control.Manager) CanWrite(domain string) bool
func (m *control.Manager) WithWrite(domain string, ctx context.Context, fn func() error) error
func (c *control.Controller) RenewLease(domain string, actor control.Actor) error

// 管理观测：GET /api/admin/control/status
```

#### 3. Contracts
- `StopProof` 是第三道门：`active+go`、domain flag enabled、`PythonStopped(domain)==true` 三者必须同时成立；任一失败返回既有 `503 write_not_enabled`，closure 不执行且不产生文件、generation、内存或 audit 副作用。
- 生产组合根必须安装 fail-closed 的按域 marker provider。marker 至少校验 schema version、文件名/domain 一致、合法 `stopped_at`、TTL 未过期；缺失、损坏、错误域、未来时间和过期 marker 一律无效。环境变量可以选择 marker 目录或 TTL，但不得直接作为 `python_stopped=true` 证明。
- marker 只证明部署侧已完成 Python 停止，不等价于跨进程互斥或陈旧 writer fencing；在跨进程锁/数据 fencing 完成前，禁止将 Go writer 指向 live production path。
- owner lease 在 `CanWrite` 与 `WithWrite` 的实际门控内强制检查；`now >= lease_expires_at` 即 fail-closed。重启加载过期 lease 不自动续租。
- `RenewLease` 必须是显式受控操作，只刷新 owner lease 时间，不推进任何 data-domain generation，不修改业务数据；续租事件只记录 domain、actor、opaque request/trace、lease 时间等安全标量。
- `GET /api/admin/control/status` 仅 admin Bearer；只读调用 `Manager.Status()`，不取得写 permit、不创建或修改文件、不续租。响应可包含 domain/state/owner/flag/can_write/stop-proof/lease/rollback/generation/degraded 等投影，但禁止原始路径、请求体、token、cookie、password、API key 和其他 credential。
- C1/C2 config 的任何 snapshot restore 必须使用独立 `context.Background()` 与 5 秒上限；restore failure 置 unavailable 并拒绝后续写。`BackupError` 表示 primary 已提交，若其后 read-back/checksum 失败，必须保留已提交 primary 并 fail-closed，不得用旧 snapshot 覆盖。

#### 4. Validation & Error Matrix
| Condition | Required behavior |
|---|---|
| active+go + flag enabled 但 stop proof 缺失/无效 | 503 `write_not_enabled`，closure 不执行 |
| marker domain/schema/time/TTL 非法 | `CanWrite=false`，fail-closed，不自动修复 marker |
| lease 到期或 `now == lease_expires_at` | 503 `write_not_enabled`，不写业务文件 |
| 重启加载已过期 lease | 保持拒写，不自动续租 |
| 显式续租成功 | 仅更新 lease，业务 generation 不变 |
| control status 缺少/无效 admin | 401；普通 user 403；非 GET 405 |
| status 查询 | 200 安全投影，无写副作用 |
| config restore 失败 | 标记 unavailable，后续 Settings/Proxy 写 fail-closed |
| BackupError 后 read-back/checksum 失败 | 保留已提交 primary，标记 unavailable，不恢复旧 snapshot |

#### 5. Good/Base/Bad Cases
- Good：有效按域 marker、active+go、flag enabled 且 lease 未过期时允许 TempDir/httptest 写；status 返回安全 lease/stop-proof 投影。
- Good：fake clock 推进到 lease 边界后写被拒；显式 `RenewLease` 恢复写权但 data generation 不变。
- Base：默认启动没有 marker、owner inactive/python、flag off；所有写继续由 Python owner 负责且 Go 不创建生产数据文件。
- Bad：把 `CHATGPT2API_PYTHON_STOPPED=1` 或 `Drain()` 的进程内布尔值当作跨进程停止证明。
- Bad：把 marker 当作锁，或在 `BackupError + read-back failure` 时恢复旧 snapshot 覆盖已提交 primary。

#### 6. Tests Required
- `internal/control`：marker 缺失/损坏/错误域/过期/边界、第三道 gate、Reason、nil test provider 兼容性。
- `internal/state`/`internal/control`：fake clock 的 lease 未过期/边界/过期、显式续租、重启过期不自动续租、续租不推进 generation。
- `internal/app`：生产组合根默认安装 stop-proof；无 marker active+go+flag 仍拒写；有效 marker 才允许 TempDir 写；status 使用共享 Manager。
- `internal/httpapi`：status admin 认证、405、HEAD 空 body、安全字段与无副作用；写接口 stop-proof/lease 失败均为 `503 write_not_enabled`。
- `internal/config`：独立 5 秒 restore、取消请求不打断 restore、restore failure 后拒写、`BackupError + read-back/checksum failure` 不回滚 primary。
- C6 后续仍需离线补充：跨进程 lock/fencing、崩溃窗口、跨重启 generation/idempotency、Python parity 与 Vue 全域回归；这些未完成前不得通过 live 切换验收。

#### 7. Wrong vs Correct
##### Wrong
```go
// 仅检查进程内状态；Python 仍可能运行，且 lease 到期仍可写。
if owner.CanWrite() && flagEnabled {
    return writeLiveFile()
}
```

##### Correct
```go
// 单一 control choke point：停止证明和 lease 都在业务 closure 之前检查。
if !owner.CanWrite() || !flagEnabled || !stopProof.PythonStopped(domain) {
    return &state.WriteDeniedError{Domain: domain, Reason: "write_not_enabled"}
}
// now >= lease_expires_at 同样拒绝；RenewLease 只更新 lease，不改业务 generation。
return owner.WithWriteContext(ctx, writeRawFile)
```

#### C6.2 Track B Task checkpoint 与本地 fake media runtime（已完成最小切片）

### 1. Scope / Trigger
- Trigger：Track B 首条可验证任务 runtime，新增 `/api/tasks` submit/cancel、任务 checkpoint/recovery 与本地 fake media runner。
- Scope：TempDir/httptest/fake runner 下验证任务幂等、终态、取消、重启明确终止及媒体 blob/catalog 结果。
- Out of scope：真实 provider、`ImageTaskDomain`、Python image-task route parity、scheduler/worker pool、Usage/Logs terminal 投影、数据库、Docker、真实外网。

### 2. Signatures
```go
func (m *tasks.Manager) Submit(opts tasks.SubmitOptions, runner tasks.RunnerFunc) (tasks.Snapshot, error)
func (m *tasks.Manager) RequestCancel(id string) (tasks.Snapshot, error)
func (m *tasks.Manager) Recover() (tasks.RecoverResult, error)
// POST /api/tasks
// POST /api/tasks/{id}/cancel
```

### 3. Contracts
- checkpoint 根形状为 `{schema_version: 1, tasks: [...]}`；主文件使用同目录临时文件原子替换并保留 `.bak`，恢复拒绝未知 schema，主备均坏 fail-closed。
- queued/running 在没有可恢复 worker 时恢复为 `failed`，错误为 `interrupted by process restart`；恢复采用 replace 语义并将该结果回写 checkpoint。`client_task_id` 与 canonical fingerprint 随快照持久化，跨重启同 key 同请求不重复创建。
- Submit/cancel HTTP 写入必须经过 `control.Manager.WithWrite(control.DomainImageTasks, ...)`；Control、Tasks 未装配或 flag/owner/stop-proof/lease gate 不通过时返回 503 `write_not_enabled`，closure 不执行且不得启动 runner。
- 非法 tier 与未注册 task type 返回 400；未知类型禁止使用 no-op runner 伪造成成功。取消先持久化 `cancel_requested`，持久化失败回滚内存标记，不提前通知 worker。
- fake media runner 遵循 blob-before-catalog：先写 BlobStore，再写 Catalog；catalog size 必须等于 blob 实际字节数；catalog 失败或取消时尽力删除 blob，禁止遗留孤儿结果。fake 只用于本地 fixture，不接生产组合根。

### 4. Validation & Error Matrix
| Condition | Required behavior |
|---|---|
| Control/Tasks 缺失、owner inactive、flag off、stop-proof/lease 无效 | 503 `write_not_enabled`，无任务/文件/runner 副作用 |
| unknown task type / invalid tier / invalid total | 400 `invalid_request` |
| same client_task_id + same fingerprint | 200，返回原 task，不重复启动 |
| same client_task_id + different fingerprint | 409 `idempotency_conflict` |
| checkpoint write failure before commit | Submit/Cancel fail-closed；Submit 回滚任务，Cancel 回滚标志 |
| checkpoint primary/backup unreadable or schema unsupported | Recover error，不清空现有内存，不接管损坏路径 |
| restart with queued/running and no worker | terminal failed + interruption marker，并持久化修正结果 |
| fake blob/catalog failure or cancellation | error/cancelled，尽力清理 blob，不留半写 catalog |

### 5. Good/Base/Bad Cases
- Good：有效 owner permit 下 submit → progress → completed，重试 client key 返回同一 task；fake blob 与 catalog size/rel 一致。
- Base：默认 Python owner/flag off；写路由拒绝，不创建 checkpoint、blob、catalog 或 no-op 任务。
- Bad：handler 绕过 `WithWrite` 直接 `Manager.Submit`，或恢复失败后给空 Manager 重新设置 checkpoint path；会造成未授权写入或覆盖可恢复数据。

### 6. Tests Required
- HTTP：admin auth、Control nil/inactive/flag-off 503、invalid tier/type 400、submit/status/cancel、幂等/冲突、方法 405。
- Manager：checkpoint 主备恢复、未知 schema、双重 Recover replace、重启中断回写、Submit/Cancel 持久化失败回滚、大整数 round-trip。
- Media：fake runner success、provider failure、cancel、catalog failure cleanup、blob/catalog size 与相对路径一致。
- Offline：`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、Python parity fixture、`git diff --check`；不运行 Docker/数据库/真实外网。

### 7. Wrong vs Correct
#### Wrong
```go
// 绕过 owner gate，默认 Python owner 仍运行时也启动 Go runner。
snapshot, err := s.Tasks.Submit(opts, s.taskRunner(body.Type))
```

#### Correct
```go
err := s.Control.WithWrite(control.DomainImageTasks, r.Context(), func(ctx context.Context) error {
    snapshot, err = s.Tasks.Submit(opts, runner)
    return err
})
```

> **Deferred boundary**：该切片不是完整图片任务迁移；只有专用 image task domain、用户隔离、blob/catalog 事务、Usage/Logs 投影、bounded consumer、Python parity 与 rollback evidence 完成后，Track B 才可计为完整媒体闭环。

#### C6.1.4 auth_keys.json durable fence（C6-P1 首个独立域切片）

### 1. Scope / Trigger
- Trigger：`auth_keys.json` 的内存 generation/idempotency 在进程重启后会归零，且 data 与 sidecar 不可同一次 rename，必须防止外部改写和崩溃窗口被静默覆盖。
- Scope：仅 `AuthUserRepository` 的 create/update/delete；仍由既有 `control.Manager.WithWrite(DomainAuthUsers, ...)` 取得唯一 owner permit。默认 owner/flag 关闭不创建 data、marker 或 journal。
- Out of scope：不把 stop proof 当作 fencing、不接管 Python live writer、不实现四域通用组件、不访问外网、Docker 或数据库。

### 2. Signatures
```go
type StaleAuthKeysError struct{}
type AuthFenceUnavailableError struct{ Err error }

// auth_keys.json 的同目录 sidecar。
// <auth_keys.json>.generation.json
// <auth_keys.json>.generation.journal.json
```

### 3. Contracts
- marker 形状为 `{schema_version,resource:"auth_keys",generation,checksum,idempotency[]}`；idempotency 只保存 opaque key/actor、SHA-256 fingerprint 与公开 `AuthUserResult`，`RawKey` 必须为空，不能保存 `key_hash`、明文 key、路径或请求体。
- 单次写严格顺序是 `prepared journal -> auth_keys.json atomic primary/.bak -> read-back checksum -> marker -> remove journal`。每一步都位于现有 repository mutex 和外层 owner/resource permit 内；不增加嵌套 permit。
- 重启时 journal 仅在磁盘 checksum 精确等于 baseline（未提交，删除 journal）或 next（补 marker，删除 journal）时收敛；任何其它 checksum、marker/journal 损坏或 data 不可读都返回 `AuthFenceUnavailableError` 并 fail-closed。
- marker 存在时每次写前比较 data checksum；漂移返回 `StaleAuthKeysError`（HTTP `409 stale_auth_keys`），不回显 path/checksum/key。marker 写入或 journal 清理失败后 repository 进入 unavailable，后续访问全部安全拒绝。
- `.bak` 仅按既有 `jsonio.ReadJSON` 恢复规则读取；有效 primary 的外部改写绝不能用 `.bak` 掩盖。`BackupError` 仍代表 primary 已提交，只有 read-back/checksum 成功才可将该次提交标为 degraded。

### 4. Validation & Error Matrix
| Condition | Required behavior |
|---|---|
| default Python owner / flag off | owner closure 不执行，data/marker/journal 均不创建 |
| first Go commit | generation 从 0 到 1，data 与 marker checksum 相同 |
| restart with valid marker | 恢复 generation 与有限、secret-free idempotency |
| secret-bearing create replay | `409 secret_replay_unavailable`，绝不从 marker 重放 raw key |
| data external rewrite | `409 stale_auth_keys`，不覆盖文件、不泄漏 checksum/path/key |
| journal baseline / next checksum | 分别清理或补 marker 后清理 |
| invalid marker/journal/checksum mismatch | `503 auth_users_unavailable`，后续访问 fail-closed |

### 5. Good/Base/Bad Cases
- Good：TempDir create 后重建 repository，generation 与 idempotency binding 恢复；sidecar 不含 `sk-`、`key_hash` 或凭据。
- Base：无 marker 的历史文件仍按 gen=0 首写兼容；没有已启用 owner 时不会建立 marker。
- Bad：data 原子写成功后直接删除 journal 而未提交 marker；或重启时根据内存/文件时间猜测 generation。

### 6. Tests Required
- `internal/auth`：重启 generation/idempotency、secret scan、外部 data rewrite、marker/journal 损坏、prepared→data 的 next checksum recovery、不可证明 checksum fail-closed、非法 opaque metadata。
- `internal/httpapi`：stale 映射 `409 stale_auth_keys` 且响应不含 data path/checksum/key；已有 owner/flag gate 矩阵保持通过。
- Offline：`go test ./internal/auth ./internal/httpapi ./internal/app -count=1`，随后 `go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、`git diff --check`；不运行 Docker/数据库/真实外网。

### 7. Wrong vs Correct
```go
// Wrong: 写完 data 便提升内存 generation；崩溃后 sidecar/idempotency 无法证明。
writer.SaveAuthKeys(ctx, next)
r.gen++

// Correct: durable intent 覆盖两文件窗口，只有 checksum 能证明状态时才收敛。
persistAuthFenceJournal(ctx, path, baseline, nextMarker)
writer.SaveAuthKeys(ctx, next)
persistAuthFenceMarker(ctx, path, nextMarker)
removeAuthFenceJournal(journalPath)
```

#### Lifecycle Hook → Job 组合根（本地默认关闭接线）

### 1. Scope / Trigger
- Trigger：Go 需要在不改变 Python production scheduler owner 的前提下，拥有可注入、可 drain 的后台 runtime 接线。
- Scope：`lifecycle.Hooks`/`Schedule` 的稳定映射、`app.New` 注册、quota refresh 与 usage retention 两个已有安全业务端口；默认零值不注册任何 job。
- Out of scope：不自动实现 account watcher、cleanup、backup、OAuth daemon、真实 provider probe 或 Python scheduler 切换。

### 2. Signatures
```go
type Hook func(context.Context, time.Time) error
type Hooks struct { AccountWatcher, QuotaRefresh, Cleanup, Retention, Backup Hook }
type Schedule struct { /* per-hook interval + RunOnStart */ }
func Jobs(Hooks, Schedule) []Job
```

### 3. Contracts
- `Jobs` 的稳定顺序为 `account-watcher`、`quota-refresh`、`cleanup`、`retention`、`backup`；nil hook 或 interval<=0 且 `RunOnStart=false` 不注册。`app.New` 默认创建空 runtime，不建目录、不起 goroutine、不触网。
- quota 内建 adapter 仅在明确 schedule、`ProbeRefresher` 与 `control.Manager` 都存在且用户没有同名 hook 时安装：`PlanProbe(ctx)` 必须在 owner/process lock 外，随后短暂 `WithWrite(DomainAccounts, ...)` 中 `Commit(ctx, plan)`；不得调用把网络探活锁进临界区的 `Refresh`。
- retention 内建 adapter 仅在明确 schedule、`UsageRepository` 存在且用户没有同名 hook 时安装，调用 `RunRetention(ctx,0,usage.WriteMeta{},usage.Actor{ID:"go-lifecycle"})`；它内部已有 owner permit，外层禁止再次 `WithWrite`。
- `App.Run` 启动 runtime，并在 server 退出或 request context 取消时 bounded shutdown；自定义 hook 的 owner gate、单 writer、脱敏责任不由 runtime 替代。

### 4. Validation & Error Matrix
| Condition | Required behavior |
|---|---|
| default app / zero schedule | empty runtime、无 data 文件和网络副作用 |
| scheduled custom hook | 只注册稳定名称 job；shutdown 后停止增长 |
| quota hook | probe 完成后才获取 process lock；未持久化 owner 时 Commit 拒绝 |
| retention hook | 只调用 repository，不产生 double-gate deadlock |

### 5. Good/Base/Bad Cases
- Good：fake probe 在 lock 外完成，再通过 persisted active+go owner 完成短 Commit。
- Base：inject hook 但无 schedule 仍不运行。
- Bad：把 `ProbeRefresher.Refresh` 放进 `WithWrite`，或把 `RunRetention` 再包同域 `WithWrite`。

### 6. Tests Required
- jobs mapping/order/default-off/RunOnStart；App runtime start/drain；probe lock-boundary；retention actor 与 custom override；全量 Go 离线验证。

### 7. Wrong vs Correct
```go
// Wrong: network probe is held under accounts process lock.
manager.WithWrite(control.DomainAccounts, ctx, func(ctx context.Context) error {
    return refresher.Refresh(ctx, accounts.ProbeOptions{})
})

// Correct: only the observed-state commit is owner-gated.
plan, err := refresher.PlanProbe(ctx, accounts.ProbeOptions{})
if err != nil { return err }
return manager.WithWrite(control.DomainAccounts, ctx, func(ctx context.Context) error {
    _, err := refresher.Commit(ctx, plan)
    return err
})
```

## C6.1.5 image_tags.json durable fence（C6-P1 第二个独立域切片）

### 1. Scope / Trigger

触发：`GalleryDomain` 此前只有内存 `gen` 与内存 idempotency，进程重启即丢失 fencing token，且无法察觉迁移窗内 Python/外部 writer 对 `image_tags.json` 的改写。本切片按 C6.1.4（auth_keys）已固化的协议为 gallery 域接入跨重启 durable fence。

边界：只写 `image_tags.json` 及其 sidecar；不写 `image_index.json`、不写 blob、不生成 thumbnail、不访问 WebDAV/网络。

### 2. Signatures

```go
// internal/media/gallery_fencing.go
type StaleGalleryTagsError struct{}

func galleryFencePath(path string) string         // <image_tags.json>.generation.json
func galleryFenceJournalPath(path string) string  // <image_tags.json>.generation.journal.json
func loadGalleryFence(path string) (*galleryFenceMarker, error)
func recoverGalleryFence(path string, marker *galleryFenceMarker) (*galleryFenceMarker, error)
func persistGalleryFenceJournal(ctx context.Context, path, baseline string, next galleryFenceMarker) error
func persistGalleryFenceMarker(ctx context.Context, path string, marker galleryFenceMarker) error
func galleryFenceChecksum(path string) (checksum string, exists bool, err error)

// internal/media/gallery_domain.go
func (d *GalleryDomain) commitTagsLocked(
    ctx context.Context, next, prev map[string][]string, prevExists bool,
    idemKey, actorID, fp, op string, removedFrom int,
) (snapshotID string, degraded bool, err error)
```

### 3. Contracts

提交顺序（唯一允许的顺序）：

```text
写前 primary checksum == marker.Checksum
  → prepared journal（baseline + next marker，WithBackup + WithSync）
  → image_tags.json atomic primary + .bak
  → strict primary read-back / checksum
  → committed marker sidecar
  → remove journal
```

marker 字段：`schema_version`、`resource`（固定 `image_tags`）、`generation`、`checksum`、有界 `idempotency`。
idempotency record 只含 `key`、`actor`（opaque，≤256 字符，禁 Bearer/`eyJ`/非 `[A-Za-z0-9._-]`）、`fingerprint`（sha256 hex）、`op`（`set_tags`/`delete_tag`）、`removed_from`、`generation`、`previous_generation`、`snapshot_id`（sha256 hex）。

**禁止入 sidecar**：rel、tag、绝对路径、请求体、credential。set 重放的 `tags` 由本次请求规范化后的 tags 重建——fingerprint 命中已证明同一 (actor, op, rel, tags)，无需持久化。

`degraded` 不入 marker：marker 在 data 写盘前即固定，写盘后才知道 `.bak` 是否失败。跨重启重放一律报告 `degraded=false`（primary 已可证明提交）。

### 4. Validation & Error Matrix

| 条件 | 结果 |
|---|---|
| 写前 primary checksum ≠ marker.Checksum（含 primary 缺失/损坏） | `StaleGalleryTagsError` → HTTP 409 `stale_gallery_tags`，不写、不推进 |
| marker 为 nil（迁移前遗留数据）且 primary 损坏 | 沿用既有 `.bak` 恢复语义，baseline 记为空 |
| journal 存在，data checksum == baseline | 删除 journal，沿用旧 marker（回滚） |
| journal 存在，data checksum == next.Checksum | 写 next marker，删除 journal（补齐） |
| journal 存在，data checksum 为其它值 | fail-closed `GalleryUnavailableError` |
| marker/journal 不可读或结构非法（含 primary + `.bak` 双坏） | fail-closed |
| marker.Checksum 与当前 data 不符（重启期） | fail-closed，绝不重置 generation |
| 写失败并成功恢复快照 | 清理 journal，不写 marker，generation 不推进 |
| BackupError + read-back/checksum 失败 | 清理 journal，保留已提交 primary，持久 fail-closed（**不得**回滚旧快照） |
| marker 持久化或 journal 清理失败（data 已证明提交） | 持久 fail-closed，**不得**回滚 primary |

### 5. Good/Base/Bad Cases

- Good：正常 set/delete → journal → data → marker → journal 清理；重启后 generation 与有界 idempotency 完整恢复，同 key 同请求返回 `idempotent=true` 与原 `snapshot_id`，同 key 不同请求返回 409。
- Base：构造 `NewGalleryDomain` 不创建任何文件（默认关闭，无 sidecar/journal/data 副作用）。
- Bad：外部 writer 改写 `image_tags.json`（连同 `.bak`）后，Go 写返回 409 且**不覆盖**外部数据。

### 6. Tests Required

`internal/media/gallery_fencing_test.go`：
- `TestGalleryFenceDefaultOffCreatesNoSidecar` — 构造期零文件。
- `TestGalleryFenceRestartRestoresGenerationAndIdempotency` — generation/replay/冲突恢复；断言 marker 不含 rel/tag/path。
- `TestGalleryFenceRestartRestoresDeleteIdempotency` — delete 的 `removed_from` 跨重启一致。
- `TestGalleryFenceRejectsExternalRewrite` — stale 拒写且外部数据保留。
- `TestGalleryFenceJournalRecoveryCompletesCommittedData` — next 补齐后可继续写。
- `TestGalleryFenceJournalRollbackKeepsBaseline` — baseline 回滚不改 data。
- `TestGalleryFenceJournalChecksumMismatchFailsClosed`、`TestGalleryFenceMarkerCorruptionFailsClosed`、`TestGalleryFenceRejectsUnsafeIdempotencyMetadata` — 三类不可证明 fail-closed。
- `TestGalleryFenceFailedCommitLeavesNoJournal` — 失败提交不留 journal/marker。

`internal/httpapi/media_tags_write_test.go`：
- `TestGalleryTagsStaleFenceReturnsSafeConflict` — 409 + `stale_gallery_tags`，响应体不含路径、`checksum`、`generation.json` 或标签内容。

### 7. Wrong vs Correct

#### Wrong：已有可证明提交后仍用 `.bak` 兜底覆盖外部改动

```go
// 主文件损坏 → 静默回退 .bak → 写回
items, _, _ := readTagsSnapshot(path) // 会隐藏外部改写
d.writeTagsFile(ctx, path, next)      // 覆盖外部 writer 的数据
```

原子 rename 的写不可能留下损坏或"可解码但不同"的 primary，因此已有 marker 后的偏差只能来自外部 writer，兜底等于静默丢数据。

#### Correct：以 marker checksum 为唯一基线，偏差即 stale

```go
prevChecksum, exists, err := galleryFenceChecksum(d.tagsPath) // 只读 primary，不回退 .bak
if d.fence != nil && (err != nil || !exists || prevChecksum != d.fence.Checksum) {
    return "", false, &StaleGalleryTagsError{}
}
```
