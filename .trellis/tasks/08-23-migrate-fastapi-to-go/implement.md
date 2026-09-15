# Go 后端迁移后续执行计划

## 使用规则

这是父迁移任务从“公共核心/只读/shadow”进入“生产替换”阶段的执行清单。所有实现必须保持 Python fallback、单 writer、可回滚和本地离线验证；禁止本地 Docker/Compose/Podman、数据库和真实外网。

## 当前阶段判定

- 历史百分比（整体约 50%～55% / 骨架约 85% / 生产 owner 约 30%～35%）不可复算，不作本轮完成度。
- 已完成（保留合同，不重做）：公共核心、只读管理面、ChatGPT shadow、Firefly fake conformance、curl_cffi bridge、Phase B writer framework、C0 进程内 owner/control、C1 Settings、C2 Proxy（`973eda8`）、C3a Auth Users（`fe07865`）、C3b Account Groups（`94d6d3e`）、C3c Accounts（`11acc59`）、C4 Gallery（`a32348b`）、C5 Logs/Usage 管理写、C6 部分 fencing（config/auth_keys/image_tags/logs/usage，含 `866cb38`/`48c20e8`）。
- **本轮已批准执行口径**：核心 Go 可操作候选版本（PRD §4.2 / AC-M / `research/candidate-operable-version-2026-09-15.md`）。四条轨道：基线收口 → 运行接线 → 业务增量（ChatGPT + 一条图片链）→ 集成验收。
- 明确未做且本轮不做：生产 live path、真实渠道/视频扩张、删除 Python fallback、默认开启 flag、Docker/数据库/外网。
- HEAD `48c20e8`。工作区仍有 persisted owner gate、图片任务 durable、ChatGPT fixture 三组未提交改动；轨道 1 审查前不计入已交付。

## Phase 0 — 合同与基线（已完成/持续维护）

- [x] PRD、design、implement、implement.jsonl、check.jsonl 已建立。
- [x] 冻结 OpenAI/Anthropic/非 `/v1` 错误 envelope、SSE、鉴权、配置和主要 Vue 字段。
- [x] 建立 writer ownership、feature flag、shadow、rollback 原则。
- [x] 完成本地 bridge、Go、media、projection 和只读 API 离线测试。
- [ ] 每新增跨层合同继续补充 golden fixture；不得用架构覆盖率替代生产替换进度。

## 候选版本四轨道（本轮执行清单）

规则：默认 safe-off；Python 仍是生产 owner；图片 fake ≠ 真 provider；Gallery 共源；logs 保持 JSONL、usage 保持裸数组；checkpoint 请求 durable 则恢复失败 fail-closed；不跑 Docker/数据库/外网。本规划轮次不改产品代码、不提交；后续实现轮次只提交任务相关源码且不 push。C6-5 继续阻断 live path。

### 轨道 1 — 基线收口（串行最先）

- [ ] 审查工作区三组未提交实现：persisted owner Save gate（`internal/control`/`internal/state`）、图片任务 durable（`internal/media/image_task_store*.go` 等）、ChatGPT fixture（`scripts/test_chatgpt_parity_fixture.py` / `internal/httpapi/chat_fixture_loop_test.go`）。
- [ ] 只保留任务相关源码；工具目录、`jovemage.exe`、`.claude/` 等不入库。
- [ ] 任务 Submit/终态若 checkpoint 落盘失败：回滚内存、不入队、不返回成功。
- [ ] owner 必须先耐久 `Save` 才允许数据写；未 Save 的内存 active+go 拒写。
- [ ] 未审查合入前禁止扩大 CLI/组合根接线。

### 轨道 2 — 运行接线（依赖轨道 1）

- [ ] `cmd/jovemage` 显式透传 checkpoint / image-tasks / search / lifecycle 等 Options；默认值全部关闭、不创建生产文件。
- [ ] `internal/app` 保持单实例 Control/Tasks/Gallery/Logs/Usage；路径来自 reader details 或显式 Options，禁止 `DataDir` 猜测。
- [ ] 未装配时 list/quota/generations/probe 返回稳定 503/501 与 `detail.code`，不伪造额度。
- [ ] 显式请求 `TaskCheckpointPath` 且恢复失败：任务写域 fail-closed，不再 warning 后降级为内存 Manager 继续写。
- [ ] 启动可观察：哪些域可用、哪些因 flag/owner/未装配/恢复失败被拒绝。

### 轨道 3 — 业务增量（依赖轨道 2；3a/3b 可并行）

#### 3a ChatGPT 对话

- [ ] 本地 Python upstream fixture + fake account 走 Go `/v1/chat/completions` 与 `/v1/messages` HTTP surface。
- [ ] 非流式 200 + 至少两帧 SSE；取消不发 `[DONE]`；4xx/5xx/无账号/bridge 关闭用既有 envelope。
- [ ] 不放宽生产 host allowlist；默认 flag/bridge off 不触网。
- [ ] 错误/log/audit/trace 无 token/cookie/Bearer/password/raw base64。

#### 3b 一条图片生成链

- [ ] submit → `FakeImageProvider` bytes → **同一 Gallery Catalog + BlobStore** → 任务终态；catalog size 等于 blob。
- [ ] 失败/取消清理 blob；写前复查 `DomainImageTasks` gate。
- [ ] quota/resume-poll 保持 stub 文案/行为，不假装真实额度。
- [ ] 明确记录：fake ≠ 真实 ChatGPT/Firefly 图片 provider；视频/WebDAV/R2/scheduler 仍 Python-owned。

### 轨道 4 — 集成验收（依赖轨道 2；可与轨道 3 后半并行）

- [ ] 现有 Vue：Studio list/quota/generations、账号核心读写、图库 list/tags/static、日志列表/删除；走通或明确 503 原因。
- [ ] 七域矩阵：settings/proxy/accounts/auth_users/gallery/logs/usage 的 flag-off 拒写、权限、文件形状、脱敏。
- [ ] 九态：inactive/draining/active/rollback × 重启 / lease 到期 / 显式续租；未 Save 不得写。
- [ ] 统一离线入口一次跑完：
  ```bash
  go test ./... -count=1
  go vet ./...
  go build ./cmd/jovemage
  python -m py_compile scripts/curl_cffi_bridge.py
  python -m unittest discover -s scripts -p '*test*.py' -v
  git diff --check
  ```
- [ ] 产出声明：AC-M1–AC-M10 证据索引；本里程碑 **不满足 C6-5**，禁止 live path。

## Phase A — 公共核心、只读和 shadow（已完成）

- [x] Go module、单进程入口、middleware、health/version、静态兜底。
- [x] Auth/Identity、admin、user、channel scope、ConfigStore 只读兼容。
- [x] JSON storage reader、channel registry、model catalog。
- [x] AccountPool、AttemptRunner、reservation、quota preflight、Circuit、Budget、Usage Ledger。
- [x] TaskManager、Media、Proxy、Observability 核心基础。
- [x] ChatGPT text shadow、OpenAI/Anthropic projection、curl_cffi bridge；本地 Python golden fixture 与 Go parity 已覆盖非流式、SSE、取消、malformed、blocked、401/429/5xx，patch 空格保真，流式上游 status 类型化传递。
- [x] Firefly fake credential/meter/probe/image/edit/video conformance 基础。
- [x] Accounts、Auth Users、Proxy、Gallery、Logs、Monitor、Usage 等主要只读路由。
- [x] 验证：Go tests、vet、build、Python bridge tests、diff check。

## Phase B — 持久化、恢复和 writer framework（基础已完成）

### B1. 已完成基础

- [x] `internal/jsonio`：UTF-8、同目录 temp、原子替换、`.bak`、`UseNumber`、checksum、上下文取消、BackupError、同路径串行。
- [x] `internal/state`：Envelope、OwnerSnapshot、inactive/draining/active/rollback、generation fencing、fail-closed restore、写入 gate。
- [x] `internal/storage`：Python 兼容 accounts/auth_keys/channel_usage 文件形状、JSONWriter、OwnedWriter。
- [x] `internal/config`/`internal/media`：复用原子 JSON 边界、secret/unknown field 与媒体大整数 round-trip。
- [x] 验证：定向和全量 Go tests、vet、build、Python bridge compile、diff check。

### B2. 切换前延续约束

- [ ] Task/Usage/Log/Media/Proxy 内存状态增加 durable checkpoint/recovery port。
- [ ] 每个生产域在切 writer 前补重启 fixture、owner lease/timeout、bounded drain 和跨进程 Python/Go fencing 或部署 gate。
- [ ] `pathLocks` 生命周期、目录 fsync/Windows degraded 观测和 race detector 环境专项作为可靠性增强持续跟踪。
- [ ] SQLite/Postgres/Git 未实现时保持明确 Unsupported/degraded；不连接或安装数据库。

## Phase C — 低风险控制面写入切换

顺序固定为 C0 → C1 Settings → C2 Proxy → C3 Auth Users/Accounts → C4 Gallery → C5 Logs/Usage。每个切片必须独立实施、检查、提交和回滚，不允许一次性打开全量写入。

### C0. Owner 接线与控制面前置（进程内基础已完成）

- [x] `internal/app` 与 `internal/httpapi` 注入同一 `control.Manager`、domain owner/flag provider；handler 不自建 writer/owner。
- [x] owner/flag 默认 inactive/Python；Go 默认启动继续只读，不创建或修改生产 data 文件；app 生产组合根默认安装 stop-proof gate，未提供有效 marker 时保持拒写。
- [x] 进程内 owner state、generation、snapshot/restore、fail-closed、bounded `WithWrite` gate 与内部 controller 基础。
- [x] Settings/Proxy 已验证 inactive/draining/rollback/Python-owned 拒写，active+go 允许临时路径写。
- [x] 生产切换前补共享 owner/部署 gate：Python writer 未明确停止或跨进程状态不可证明时禁止 Go 指向 live path（当前实现为按域 stop-proof marker gate；跨进程锁仍待后续）。
- [x] owner lease/timeout 已接入并在 fake-clock/重启测试覆盖；rollback deadline 与跨重启审计持久化仍是 live domain 切换前置项。

### C1. Settings（已完成实现与离线验证）

- [x] 兼容旧 Vue flat POST 与 `{patch,expected_generation,idempotency_key}`；控制字段不落盘。
- [x] `ConfigStore.Update` 在 `writeMu` 内 reload、校验、merge/normalize、原子写、read-back/checksum 后提交 raw/generation。
- [x] 覆盖 channels/turnstile/legacy namespace、unknown raw、masked secret/env-only、BackupError degraded、恢复和 HTTP 错误矩阵。
- [x] Settings 写 proxy/runtime 后原地刷新唯一 Proxy registry；不启动 daemon、scheduler、solver、probe 或网络。
- [x] 定向与全量 Go tests、vet、build、diff check 离线通过并已按阶段提交。
- [x] live config writer 已接入按域 stop-proof gate；跨进程锁与 rollback window 运维证明仍待 live 切换前完成。

### C2. Proxy（已完成实现与离线验证，commit `973eda8`）

- [x] config profiles/groups/account groups/default/fallback/runtime 装载到唯一 registry；App/HTTP/resolver 共用 pointer。
- [x] admin profile/group upsert/delete、generation/idempotency、引用保护、raw edit read 与 public masking。
- [x] 原子 config 写、`.bak` degraded、read-back/checksum、unknown item 字段、legacy numeric/concurrency 和 registry 原地 reload。
- [x] HTTP admin/owner/method/error 合同与 Settings→Proxy 跨域刷新回归测试。
- [x] 全量 Go tests、vet、build、diff check 离线通过；未访问代理/solver/真实外网。
- [x] live proxy writer 已接入按域 stop-proof gate；跨进程锁与 lease/daemon owner 运维证明仍待 live 切换前完成。

### C3. Auth Users、Account Groups 与 Accounts

**前置证据与实施边界**

- [x] 冻结 Python/Go/Vue/storage/pool 合同并写入 `research/c3-accounts-auth-users-contracts.md`。
- [x] 从 Python fixture 固化 auth CRUD、account create/update/delete/batch/group 与文件形状 golden；27 个 fixture 使用假 credential 且不调用真实 service 网络能力。
- [x] 明确路由 ownership：同步 C3 路由由 Go flag 控制；refresh/inspect/delete-batch/status-batch/OAuth/tasks 继续 Python/Phase D。`as_task=true` 返回 `task_owner_python`，不退化成 Go 同步写。
- [x] 顶层 domain service 只获取一次 `Control.WithWrite` owner permit；closure 内用 raw writer，禁止再次调用同 owner 的 `OwnedWriter.Save*`；C3a 通过 HTTP owner 矩阵与并发 generation 测试验证单 permit 路径，跨进程 fencing 仍按 C0 live 切换前置项跟踪。

#### C3a. Auth Users

- [x] 增加 auth users domain repository/mutex/generation/idempotency；每次写 reload 最新 `auth_keys.json`，保留 unknown 字段，写回 `{"items":[...]}`。
- [x] 实现 create/update/delete DTO 的字段存在语义；支持 rename、enable/disable、显式 key rotate、scope 更新，保持旧 Vue 成功响应字段。
- [x] raw key 仅在首次 create 成功响应返回；rotate 使用管理员请求提供的新 key且响应不回显；只保存 SHA-256，public item 仅 `id,name,role,enabled,created_at,last_used_at,allowed_channels`。create 固定 `role=user`，role 不可通过 DTO 修改。
- [x] scope 未传=不改、`null|[]`=全部、非空 list=小写去重；任何未知 channel 整体 400，禁止静默扩大权限。
- [x] 校验 role/name/hash 唯一、legacy admin hash 冲突、key 格式；HTTP create/update/delete 仅管理 `role=user`，stored admin 请求按 Python 返回 404；repository 内部 mutation 保留 last-admin 防自锁单测。
- [x] secret-bearing idempotency replay 不缓存/重返 raw key；返回 `secret_replay_unavailable` 并允许显式新 rotate。
- [x] 管理 CRUD 不接管认证 `last_used_at` 的 60 秒节流写回。
- [x] 覆盖 owner/flag、401/403/400/404/405/409/500/503、BackupError、严格主备读取、snapshot restore、取消、并发 generation 与响应 secret 扫描；恢复使用独立 5 秒 context，reader/writer 路径无法证明同源时 fail-closed。

#### C3b. Account Groups（已完成，commit `94d6d3e`）

- [x] 在 `config.Store` 增加 account group 专用写入口，复用 `writeMu`/atomic config 边界但使用 `DomainAccounts` generation/idempotency；禁止经 Settings/Proxy 越权写。
- [x] 实现 group upsert/create-only/delete 与 bind/unbind；校验 id、C2 兼容的 profile/group/direct proxy 引用，冻结响应：upsert `{group,groups,proxy_groups}`、bind `{updated,errors,group_id,groups,proxy_groups,items}`、delete `{deleted,groups,proxy_groups,items}`。
- [x] 固定锁序 `accounts transaction mutex → config writeMu → storage read-back → pool apply`，C1/C2 路径不反向获取 accounts mutex。
- [x] group delete 同时清空账号 `group_id`：两文件写前 snapshot/checksum，先写 accounts 解绑、再写 config 删除；第二步失败补偿恢复 accounts；任一恢复失败关闭 Accounts domain 与共享 Pool。
- [x] 双文件成功后一次推进 accounts generation，原地刷新 Proxy registry pointer，并按同 generation reconcile AccountPool；reconcile 失败返回 committed-degraded 并让 Pool fail-closed。
- [x] 覆盖第二文件故障、补偿故障、stale generation、credential-free idempotency、严格 DTO 类型、外部 reload、unknown group 字段、registry/pool pointer 稳定、tombstone/in-flight、独立 5 秒恢复与 App read/write 路径同源。

#### C3c. Accounts（已完成，commit `11acc59`）

- [x] 建立共享 `AccountsDomain` 与 accounts repository：C3b/C3c 共用 mutex/generation/idempotency/fail-closed/writer/path/registry/pool；写前 reload 最新裸数组，candidate clone raw items并保留未触及 credential/unknown/legacy/runtime 字段。
- [x] 实现同步 create/import、显式 patch update、enable/disable/reset、batch-update、delete；group bind 复用 C3b，保持旧 Vue 请求和主要成功响应。
- [x] create/import 规范化 access token/source/status/quota/group/proxy；严格校验类型、非负整数 quota、known status/channel 与引用；请求内/存储重复 token 去重，duplicate-only 为真正 no-op；Firefly 同稳定身份不同 credential 返回 `credential_rotation_required`，禁止静默轮换或形成 Pool identity 冲突。
- [x] admin-only account edit projection：先 `ProjectRecord(s)` 全量递归脱敏，再只恢复顶层 `access_token`；GET 与写响应不恢复 refresh/id token、cookie 或 nested credential。
- [x] `refresh:true` 仅对真实新增非旁路 token 返回 `refresh_deferred`；无 access token 的 cookie-only Firefly 返回 400 `network_refresh_required`，不访问网络；已有 token 的 Firefly 支持安全本地编辑。
- [x] patch 仅覆盖显式字段；Vue masked `cookie`/proxy 只有逐账号精确等于当前 admin projection 才保留 raw，其它 `[REDACTED]`、`***`/`****`、省略号 mask/截断输入返回 `masked_value_requires_full_replacement`；direct proxy 规范化，完整新 credential 可替换。
- [x] 真正 no-op 不写盘、不推进 generation、不 reconcile、不创建 idempotency record；committed create replay 保持 `return_items` shape，update replay 以 opaque account ID 从严格 read-back 重建 item；账号后续已删除时仍命中原提交并返回当前 `item=nil`，不退化为 404 或泄漏历史 credential。
- [x] batch/group missing errors 最多 50 条且只用 opaque ID，不回显 token/prefix；batch 只统计实际 status 改变并拒绝未知 status。
- [x] `as_task=true`、refresh/inspect/import-cleanup remove/async routes 保持未接管；Go 不创建 task/worker。
- [x] 不接管 `/api/accounts/export`：继续路由到 Python raw credential JSON/ZIP owner。
- [x] `*accounts.Pool` 使用 generation-aware 原地 `Reconcile`，支持新增/禁用/删除、tombstone/in-flight、stale apply 和 unavailable fail-closed，不替换 pointer。
- [x] durable commit 后 pool reconcile 失败返回 committed-degraded 并关闭 pool；snapshot/read-back/checksum/独立恢复覆盖已接入共享域。
- [x] 覆盖 demo/IDs、Firefly 稳定身份 credential 冲突、cookie-only edit、`***` masked proxy round-trip/拒绝、quota/status/source/group/proxy repository+HTTP 双层校验、no-op/replay、batch cap、pool in-flight/delete/release、shared domain/partial injection fail-closed、snapshot/restore 与 credential scan。

**版本、审计与回滚**

- [x] auth_users/accounts 独立 generation；group 与 accounts 共用 accounts generation。response 同时区分原提交 `generation` 与当前 `current_generation`。
- [x] idempotency 绑定 domain+actor+operation+canonical fingerprint；记录 credential-free 标量 public metadata，不保存 raw credential；committed replay 不重复 write/apply。
- [ ] audit 仅含 opaque id、counts、actor、domain/action、trace/request、generation/checksum、snapshot/degraded/result；统一 redaction（正式 audit sink 随 C5 接管，C3 当前只保证响应/日志错误脱敏）。
- [x] C3a/C3b/C3c 分别验证 flag close、owner 状态、snapshot/read-back、registry/pool reload 与 fail-closed；stop-proof gate 与 owner lease 已接入，跨进程 fencing、live Python owner restore 与跨重启审计持久化仍保留在 C6 生产切换前置项。
- [x] 非 JSON backend 返回 503 Unsupported/degraded，不连接 sqlite/postgres/git/mysql。

**C3 定向/全量验收**

- [x] `go test ./internal/auth ./internal/storage ./internal/accounts ./internal/config ./internal/httpapi ./internal/app -count=1`
- [x] `go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`
- [x] Python C3/bridge 离线 discovery 40 tests 通过；`curl_cffi_bridge.py` 与 C3c fixture `py_compile` 通过。
- [x] `git diff --check`；确认未运行 Docker/Compose/Podman、未安装/启动数据库、未访问真实外网。
- [x] C3c 最终独立本地 commit `11acc59`，未 push；C3a/C3b 已分别提交。

### C4. Gallery（已完成实现与离线验证；commit `a32348b`）

**实现顺序和明确所有权**：

- [x] **只读装配预检**：以 `internal/media`、`internal/httpapi/media_read.go`、`media_static.go` 与 `internal/app/openMediaGallery` 为唯一基础，确认 catalog、tag store、local blob root、thumbnail cache root 和 `control.DomainGallery` 可从同一 composition root 注入。默认启动不创建 `data/images`、thumbnail 目录或 JSON 文件；`image_storage.mode=webdav`、缺 local root、主/备损坏或 root 来源不明均保持只读/fail-closed。
- [x] **GalleryDomain**：在 `internal/media` 或独立 gallery domain 包建立唯一 transaction mutex、generation、有限 idempotency、unavailable 状态、snapshot/checksum/restore 与 redacted audit port。顶层 mutation 仅一次 `Control.WithWrite(DomainGallery, ...)`；closure 使用 raw JSONTagStore/catalog reader，严禁 route-local JSON 写或在 owner closure 内嵌套 `OwnedWriter`。
- [x] **Tags repository**：实现 `SetTags(path,tags,meta,actor)` 与 `DeleteTag(tag,meta,actor)`；每次 reload 最新 catalog/tags，严格验证 `[]string`、安全 relative path、catalog/local 授权、stable trim/dedupe、空结果删除 rel key。禁止 tag mutation 更新 index、生成/删除 thumbnail、写 blob 或调用 WebDAV/网络。
- [x] **事务与恢复**：在 candidate 前完成 expected-generation/idempotency；写前保存 tags primary/`.bak` snapshot/checksum，复用 `jsonio`/`JSONTagStore` 的 atomic primary+backup+UseNumber，严格 primary read-back/checksum 后才提交 generation。`BackupError` 为 committed-degraded；其他写/read-back/checksum 失败尝试独立 context 恢复，恢复不可证明则关闭 Gallery write gate。真正 no-op 不写盘、不推进 generation、不创建 idempotency。
- [x] **HTTP 写路由**：在 admin handler 中注册 `POST /api/images/tags` 与 `DELETE /api/images/tags/{tag}`；保持 Python `{ok,tags}`、`{ok,removed_from}`，仅增量附加 commit meta。覆盖 401/403/400/404/405/409/500/503 和 `{"detail":...}`；old Vue body 无 control 字段仍在 mutex 下兼容执行。
- [x] **公开 static 接线**：在 server mux 挂载已有 `MediaReadHandler` 到 `/images/` 和 `/image-thumbnails/`，后者以 `.png` suffix 映射独立 cache root。保持 public GET/HEAD/OPTIONS、Range、If-Modified-Since、错误 CORS；所有 path 复用 `NormalizeRelativePath/ResolveUnderRoot`，不复制解析逻辑、不访问 WebDAV、不在 GET 写 catalog/tags/thumbnail。
- [x] **缩略图边界**：只服务已有 `<thumbnail-root>/<rel>.png`；thumbnail root 与 blob root 重叠时装配拒绝。当前 `StdlibThumbnailMaker` 仅 PNG passthrough，因此本切片不生成、转换、EXIF 处理、压缩或宣称 Python 320×320 Pillow 等价；cache miss 安全 404，原图零修改。
- [x] **继续 Python-owned**：不得接管 `POST /api/images/delete`、batch ZIP、single attachment、`storage/compress`、`cleanup-to-target`、WebDAV/R2、retention/cleanup scheduler、index rebuild、producer/image/video task 写入。Vue 浏览器确认不含 `confirm`/idempotency，不能授予 Go blob delete 权限；未来物理删除需单独 PRD/设计/批准。
- [x] **安全 corpus 与离线验收**：TempDir/httptest/fake-control 覆盖 tags set/delete/no-op、unknown/`json.Number` index round-trip、主备损坏、`BackupError`、read-back/checksum/restore、generation/idempotency、并发/取消、owner/flag、audit redaction；static mux 覆盖 public GET/HEAD/Range/If-Modified-Since/OPTIONS/CORS、thumbnail suffix/miss、双编码 traversal、backslash、盘符/UNC/NUL、symlink/junction 和零写副作用。执行离线 Python Gallery fixture、定向/全量 Go tests、vet/build、`py_compile`、`git diff --check`；禁止 Docker/数据库/真实外网。
- [x] **阶段收尾**：C4 产品代码与 tests 通过后，执行 spec 更新、全量 check，确认 Python-owned 破坏性路由未被 Go 静默接管；C4 相关文件已完成独立本地 commit `a32348b`（不 push）。


### C5. Logs 与 Usage

#### C5a. Logs 只读 JSONL 投影（已完成）

- [x] `internal/storage.ReadJSONLLogs(path)` 只读读取明确注入的 `logs.jsonl`：保留文件存在性，跳过坏行、空白行和尾部半行，为缺失 id 的完整行生成稳定 legacy id，不修复或创建文件。
- [x] `/api/logs` 文件优先、文件缺失时回退内存 CallRecorder；空文件不回退。文件投影保持 newest-first、`type/start_date/end_date/status/endpoint/model/account/conversation_id/search` 过滤、limit/offset、has_more、facets/stats/scope 字段和 Vue 兼容响应形状。
- [x] 文件日志 detail 从 `account_email`/`conversation_id` 等持久化字段匹配；状态按 success/limited/failed/unknown 投影，图片统计按 image endpoint/model 规则计算。
- [x] 响应整体经过 `observability.SanitizeValue`；cookie/password/secret 等 opaque credential 不回显原值，Bearer/token/proxy/base64 继续脱敏。GET 不修改 JSONL、不创建目录或文件。
- [x] TempDir/httptest 回归覆盖文件优先、空文件优先、缺失文件内存兜底、坏行/半行、顺序、detail 过滤、搜索、分页、统计、敏感字段和零写副作用。
- [x] 离线验证：`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、`git diff --check`；未运行 Docker/数据库，未访问真实外网。
- [ ] runtime-logs 文件来源（`runtime.log`/`app.log`/`uvicorn.log`）仍待后续独立切片；当前继续只返回内存 logger，避免把绝对路径引入响应。

- [x] 为 `logs.jsonl` 建立 JSONL raw-line 删除 repository/domain；保持 JSONL，不改写为 JSON array，删除命中行时保留 malformed、空白、CRLF、尾部半行和 unknown 字段原始字节。
- [x] 实现 admin `POST /api/logs/delete`：严格 `{ids: string[]}` 与 generation/idempotency 控制字段、admin 鉴权、`{removed}` 兼容响应和脱敏错误；不抢占 Python 生产 CallRecorder `type=call` owner。
- [x] Logs 删除通过 `DomainLogs` 单一 owner gate、事务 mutex、原子 primary + `.bak`、read-back/checksum、snapshot restore、独立 5 秒恢复与 unavailable fail-closed；`BackupError` 作为 committed-degraded。
- [x] 覆盖空 ids/缺失文件/无匹配 true no-op、legacy ID、generation/idempotency replay/conflict、malformed/half-line 保留、owner/flag/权限/405/413/409/500/503、静态 fallback 路由遮蔽和 audit/错误脱敏。
- [x] 实现 admin query/detail/export/retention 管理操作和脱敏 audit append；不抢占 Python 生产 CallRecorder owner。
- [x] 实现 channel usage append/query/retention；保持 account/trace/channel/time filter、newest-first、cap 和 cost 汇总。
- [x] retention 只删除 detail，永久保留 daily aggregate；禁止路由直接写 live path 或清空聚合行。
- [x] 所有日志/usage 在写入前 redaction，禁止 token/cookie/Bearer/password/API key/proxy credentials/raw base64/raw request body。
- [x] 验证 JSONL 半行恢复、并发 append、usage 聚合保留、过滤/导出、幂等、权限、degraded、rollback 和 Unsupported backend。

### C6. Phase C 总体验收

C6 不是新的 live writer 切换；它是 C0-C5 的离线总验收闸门。未完成下列前置项时，不得把任一 `go_migrate.<domain>.enabled` 指向生产 live path。

#### C6.1 Owner、fencing 与租约（生产切换阻断项）

- [x] 增加可外部证明的 Python writer 停止契约（按域 stop-proof marker/deployment gate）；`CanWrite`/`WithWrite` 同时满足 `active+go`、flag enabled、停止证明有效，缺任一项均拒写且无文件/generation/内存副作用。当前 marker 是部署证明，不等价于跨进程锁。
- [x] 增加跨进程排他 fencing 基础切片：`ProcessLock.Acquire(ctx, resource)` 支持资源键；Settings/Proxy/Account Groups 对共享 `config.json` 使用同一 canonical resource，并保留旧 domain lock 兼容；非 domain 资源使用 opaque hash。Acquire 使用 staging marker + 原子 rename，stale takeover/release 使用 rename-to-discard、nonce 二次校验与 bounded retry；共享 resource race stress 在 Windows 重复运行通过。不宣称阻止不合作 Python writer 或完成 stale generation fencing。
- [~] 完成跨进程持久化 generation/checksum fencing，覆盖 config/accounts/auth_keys/image_tags/logs/channel_usage。已接入：config sidecar（C6.1.3）、accounts 试点、auth_keys journal+marker、image_tags（`3296b1b`）、logs/usage（`866cb38`）及 usage validate 修复（`48c20e8`）。诚实边界：checksum 不能阻止不合作 writer 在校验后覆盖；stop-proof ≠ 真实 drain；跨重启幂等与多文件自动 reconcile 仍须逐域核验，不得推断全域完成。不得再把“logs/usage fencing 待接入”列为新工作。
- [x] 增加 owner lease/timeout 与可注入 fake clock；lease 过期后 `CanWrite=false`、写入 fail-closed，续期不推进 data generation；回滚/重启不会自动续租，过期必须显式续期。
- [x] owner Switch/Activate、rollback 与 lease 状态具备重启一致性；新增 persisted durability gate：未 Save 的内存 active+go 拒绝任何数据写，Save 后才放行；崩溃前未 Save 重启保持 Python/inactive，耐久 Save 后重启恢复 Go owner。跨重启审计持久化仍 deferred。
- [x] 提供不含 secret 的 admin-only control status/运维观测面（`GET /api/admin/control/status`），显示 owner、flag、lease/rollback deadline、stop-proof、degraded/unavailable 状态；响应不暴露原始路径、请求体或 credential。审计持久化仍待后续。

#### C6.2 七域持久化、恢复与重启

- [ ] 每域保留 Python baseline、Go 写前 snapshot/checksum、写后 generation/checksum、审计样例、rollback deadline 和脱敏差异报告；差异必须能解释为 Go 的安全强化或加性字段。
- [x] 逐域验证 primary/`.bak` strict reload、首次初始化、临时文件/半写崩溃、BackupError、read-back/checksum failure、独立 5 秒 restore、restore failure 永久 unavailable；BackupError 已提交 primary 时不得回滚旧 snapshot。C1/C2 config 的恢复离群路径已补回归。
- [x] 修复并回归 C1/C2 config 离群路径：恢复必须使用 `context.Background()` + 5 秒 timeout；恢复失败必须关闭后续写闸门；`BackupError + read-back failure` 必须保留已提交 primary 并 fail-closed（不得覆盖旧快照）。
- [x] 明确 domain generation/idempotency 的跨重启合同：TaskManager 与 ImageTaskDomain 已持久化 credential-free client_task_id/fingerprint/payload/状态，支持跨重启 replay/conflict；其它域仍不承诺跨重启幂等，继续 fail-closed 或由各域单独实现。
- [x] 增加 C3b 双文件 group delete 的 durable intent marker：accounts.json 解绑前原子写入 `.account-groups.txn`，成功完成 config 删除或补偿恢复后清理；新进程发现 marker 一律标记 Accounts 域 unavailable，要求人工/后续 reconciler 对账，避免把崩溃中途状态误当作一致。已覆盖 TempDir 重启检测与 fail-closed；自动 reconcile、跨重启 generation/idempotency 仍未完成。

#### C6.3 Python baseline 与 Vue 兼容回归

- [ ] 补齐离线 Python golden fixture：C1 Settings、C2 Proxy、C3a/C3b、C5 Logs/Usage；使用 TempDir/fake credential，不访问真实渠道。
- [ ] 建立 Go↔Python parity diff（逐键响应、文件形状、unknown field/大整数、masked secret 和 no-op 语义），生成脱敏报告；现有 C3c/C4 fixture 纳入统一入口。
- [ ] 增加 Vue 字段面合同测试，覆盖 Settings `{config}`、Proxy `{profiles,groups,runtime}`、Accounts/AuthUsers、Gallery tags/static、Logs `{items,total,facets,stats,scope}`、Usage append/retention commit meta，以及旧 Vue 的 `limit=0`、HEAD、Range、405、401 和 `detail` envelope。
- [ ] 对 Settings/Proxy/Accounts/UserKeys/Gallery/Logs/Usage 逐视图冻结路由、owner、最小新建→修改→删除→列表路径；明确 export/refresh/inspect/task/blob delete/cleanup 等仍由 Python owner 的路径不纳入 Go 验收。

#### C6.4 统一验收命令与产物

- [ ] 每个切片通过成功、非法输入、权限、并发、取消、损坏、重启、回滚和 no-op 测试；每个非空写都能观察 snapshot/checksum、generation、audit、degraded/result。
- [ ] 离线命令：`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/jovemage`、Python fixture discovery/`py_compile`、`git diff --check`；Windows race runtime DLL 限制需单独记录，不能替代普通并发覆盖。
- [ ] 产出“域 × Python baseline/Go snapshot/checksum/diff/audit/rollback”及“Vue 视图 × 路由/owner/最小操作路径”矩阵，并声明不运行 Docker/数据库、不访问真实外网、不切 ChatGPT/Firefly/注册任务。
- [ ] C6 仅在全部阻断项关闭后通过；在此之前保留默认 Python owner、Go flag off 和 live path 拒写。

## Phase D — 任务 runtime 和后台调度

### Track B 当前已完成切片（2026-08）

- [x] TaskManager checkpoint envelope、主备原子写、UseNumber、坏文件 fail-closed 恢复。
- [x] `client_task_id` + fingerprint 的 submit 幂等、冲突 409 及跨重启映射恢复。
- [x] `/api/tasks` submit/status/cancel 本地 HTTP surface；submit/cancel 使用 `DomainImageTasks` owner gate，未启用时 503 `write_not_enabled`。
- [x] queued/running 无可恢复 worker 时在重启后明确终止；未知 task type 不使用 no-op 成功兜底。
- [x] TempDir/fake runner 的任务进度、终态和内存 Catalog 最小闭环。
- [x] bounded worker pool：懒启动、固定 worker 数、queued cancel、shutdown/drain、`ErrShuttingDown` 的 503 映射。
- [x] 任务终态 Usage/Logs 脱敏投影：completed/failed 写 usage，cancelled 仅写取消日志；回调在锁外执行。
- [x] 专用 `ImageTaskDomain` 与 `/api/image-tasks*` 本地闭环：owner-scoped 幂等、fake provider、blob-before-catalog、失败/取消清理和 Python 状态投影；quota/resume-poll 明确为安全 stub。
- [x] `data/image_tasks.json` 本地 durable repository 代码存在于工作区（`internal/media/image_task_store.go` 等，未提交）：主备原子写、strict reload、unknown 字段保留、queued/running 跨重启转 error。**轨道 1 审查前不计入已交付**；合入后仍须 Gallery 共源与 fail-closed 恢复，且 fake ≠ 真 provider。
- [x] Track A quota/freshness/probe 本地切片：四态 probe、stale batch、durable accounts 回写、admin `/api/accounts/probe`、默认 nil/flag-off fail-closed；已拆分为锁外 `PlanProbe` + owner-gated 短临界区 `Commit`，并在提交前过滤已不再 stale 的旧计划，避免长时间占用 accounts 锁及并发覆盖。

### Track B 当前仍未完成（本里程碑只收口标注项）

- [ ] **候选版本**：显式启动路径装配 ImageTasks；checkpoint 恢复失败 fail-closed；结果写入与 Gallery 共源 catalog/blob；Vue Studio 路径或明确 503。
- [ ] `data/image_tasks.json` 完整 Python durable parity（审查合入后仍要对齐字段/retention）。
- [ ] 真实 provider、视频 runtime、WebDAV/R2、scheduler/cleanup（**本里程碑 out of scope**）。
- [ ] account watcher、OAuth refresh/keepalive、真实 quota/probe refresh、Firefly reconcile（out of scope）。
- [ ] 每类 task 的生产 consumer 切换、proxy lease 释放全链路及 live Python drain 证明（C6-5 阻断）。

## Phase E — ChatGPT 生产流量切换

### E1. 离线合同

- [ ] requirements/sentinel/PoW/Turnstile client boundary fixture。
- [ ] conversation request builder、内部 SSE/event parser、history replay/image tool/blocked/annotation。
- [ ] quota/freshness/token aliasing、invalid token、429/503、rotation/circuit/budget/ledger。
- [ ] OpenAI chunks、Anthropic events、`[DONE]`、cancel 和中途错误。

### E2. Shadow 对照

- [ ] 同一脱敏 fixture 进入 Python baseline 和 Go shadow。
- [ ] 对照 request classification、account choice class、error class、SSE event sequence、usage、trace 和 latency。
- [ ] 只记录脱敏差异；不保存 token/cookie/raw base64。

### E3. 分阶段切流

- [ ] endpoint/model/channel 独立 feature flag、限流和回滚。
- [ ] 顺序：text → image → search。
- [ ] 每阶段确认成功率、429/503、SSE complete rate、首 token、总耗时和账号状态。
- [ ] 本地不访问真实外网；真实上游只在明确授权的隔离环境进行。
- [ ] Go 原生 transport 未验收前，curl_cffi bridge 继续保留。

## Phase F — Firefly、Vivify、剩余渠道和注册

- [ ] Firefly 真实 provider：cookie→IMS、credits、probe、image/edit/video、submit/poll/download。
- [ ] Vivify、GPT Image 2、ELSS、ToksHub、igly 按 capability 接入。
- [ ] RegistrationManager、MailProvider、fake worker、schedule/stop/reset/drain、domain blacklist、proxy cleanup。
- [ ] ChatGPT 注册 worker 和选定 mail provider；成功账号 handoff 到 Go repository。
- [ ] 每个渠道完成 registry/source type/model/capability/credential/meter/probe/provider/task/media/log/usage/flag/rollback。
- [ ] 不把 solver 内部 Camoufox/Patchright/Turnstile 自动化重写为 Go；只接 Go solver client。

## Phase G — Go 原生 transport 和 Python decommission

- [ ] 定义 Go native HTTP/TLS/HTTP2 transport，与 bridge 使用同一 fixture/样本对照。
- [ ] 验证 headers、proxy、cookie/token、SSE、upload/download、timeout、cancel。
- [ ] 每渠道 acceptance 通过后删除该渠道 curl_cffi adapter。
- [ ] Go 唯一 HTTP owner、业务 writer、scheduler、任务 consumer。
- [ ] 停止 Python main writer/scheduler/API，执行最终 snapshot 和 rollback window。
- [ ] 静态检查 Dockerfile/Compose/install/CI/docs；本地不运行容器。
- [ ] 删除 FastAPI 主运行依赖；保留独立 solver、迁移工具和兼容文档。

## 最终验收门槛

- [ ] Go 单独构建、启动、健康检查和恢复。
- [ ] Go 是唯一生产 HTTP owner、唯一 writer、唯一 scheduler。
- [ ] 所有关键域有 snapshot/restore/rollback。
- [ ] 账号、任务、媒体、usage、logs、proxy 在成功/失败/取消/重启路径可观察且不泄密。
- [ ] 目标渠道真实验收或明确受控 adapter 回退。
- [ ] Python/FastAPI 主后端可移除，solver 仍可独立工作。
- [ ] 本地验证始终不使用 Docker、数据库和真实外网。

## 风险文件和回滚点

- Python 基线：`services/account_service.py`、`services/openai_backend_api.py`、`services/protocol/conversation.py`、`services/register/mail_provider.py`。
- Go 组合根：`internal/app/app.go`；路由/owner 切换：`internal/httpapi/`；持久化：`internal/storage/`、`internal/config/`；任务：`internal/tasks/`；媒体：`internal/media/`。
- 每次 writer/流量切换前必须快照、停止旧 owner、确认 drain、打开 flag、保留 rollback window。
- 连续三次相同验证失败时停止扩大范围，记录诊断并回退上一阶段。

## 验证命令

```bash
go test ./... -count=1
go vet ./...
go build ./cmd/jovemage
python -m py_compile scripts/curl_cffi_bridge.py
python -m unittest discover -s scripts -p '*test*.py' -v
git diff --check
```

Docker/Compose/Podman 和数据库只做静态/配置检查，不在本地执行或安装。

候选版本额外约束：上述命令是轨道 4 的统一入口，一次跑完；禁止用分散包测试代替全量离线门。本里程碑文档更新本身不提交、不改产品代码。
