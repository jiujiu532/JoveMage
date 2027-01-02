# CLAUDE.md

This file provides guidance to AI coding assistants when working in this repository.

## 项目定位

**JoveMage** 是自托管的**纯 Go 单进程多渠道图片生成网关与 React 19（DawmUI v4.4）单管理员运维控制台**（HTTP 入站路由采用 Gin，零 Python 运行时、无外置服务强依赖、无旧版双后端迁移或自动注册机；旧 `web-vue/` 在 B4 退役前暂保留为同二进制回退包）。

- **对外 `/v1` 业务接口（仅 3 个）**：`GET /v1/models`、`POST /v1/images/generations`、`POST /v1/images/edits`（均由独立应用 API Key `Authorization: Bearer <key>` 鉴权）。
- **渠道与执行线路（3 渠道 4 线路，默认共 17 个图片模型）**：
  - `chatgpt`：对外提供 1 个后台可配置生图模型名（默认 `gpt-image-2.6`），自动读取账号自身 JWT `client_id` 识别 `web` / `codex` 账号并按密钥可选 `allowed_routes`（自动分流 / 仅 Web / 仅 Codex）路由至 `web` 或 `codex` 线路；后台可热配置 `image_model_name`、`default_upstream_model_name`（默认 `auto`）、`image_codex_model`（默认 `gpt-6-luna`）、`image_codex_image_model`（默认 `gpt-image-2.6`）、`image_codex_timeout_secs`（默认 `1200`）与单号每日软上限 `image_account_daily_limit`；均支持文生图、多参考图编辑（Codex 编辑内嵌参考图豁免上传冷却）、本地 PNG Alpha 蒙版合成、单飞 OAuth 续期、一键解除冷却（`POST /api/accounts/{id}/clear-cooldown`）与 `/backend-api/me` 额度探测。
  - `vivify`：8 款 `vivify-*` 模型，支持文生图、会话续期与积分探测（`edit` 直接 400 拒绝且 0 出站）。
  - `igly`：8 款 `igly-*` 模型，支持同步/排队文生图与 `/api/trpc/credits.getBalance` 积分探测（`edit` 直接 400 拒绝且 0 出站）。
- **管理端与运维边界**：单管理员密码哈希登录（`HttpOnly` Cookie + RFC 6454 Origin + `X-CSRF-Token`），多把无角色独立应用 API Key（`/api/keys*`，前端独立一级页面 `/keys`）与双层 IP/CIDR 访问控制（`/api/security/ip-policy`，前端 `/settings/security` 与单密钥编辑页），管理端日志与图库查询支持服务端可选 `channel` 筛选（`GET/HEAD /api/logs`、`GET/HEAD /api/images` 先过滤再统计分页），管理员单图诊断（`POST /api/diagnostics/images`，强制 `confirm_quota_consumption=true`），跨库逻辑备份恢复（`jovemage-v3`，12 表逻辑归档，支持空白导入与原地覆盖恢复），匿名探针仅保留最小化 `GET/HEAD /health`。

## 常用命令

```powershell
# Go 全量单测与静态检查（仓库根目录）
go test -count=1 ./cmd/... ./internal/...
go vet ./cmd/... ./internal/...

# 严格契约门禁套件
$env:JOVEMAGE_CONTRACT_STRICT = "1"
go test -v -count=1 -run TestP1Contract ./internal/channels ./internal/httpapi

# 编译单进程二进制（建议输出到临时目录，避免污染工作区）
go build -o jovemage.exe ./cmd/jovemage

# 前端契约校验、类型检查、测试与隔离构建（在 frontend/ 下执行；emptyOutDir=false，构建前先清空 .\dist）
Push-Location .\frontend
pnpm run api:check
pnpm run typecheck
pnpm run lint
pnpm run test
Remove-Item -Recurse -Force .\dist -ErrorAction SilentlyContinue
pnpm run build --base / --outDir .\dist
pnpm run build:check-isolation .\dist --expect-mode=real
Pop-Location
```

> **红线约束**：禁止在本地运行 `docker` 或 `podman` 命令（`Dockerfile`、`docker-compose*.yml` 与 `.github/workflows/docker-publish.yml` 仅做静态核查）；未经明确授权禁止访问真实外部上游消耗账号额度，测试一律使用 `internal/testkit` 本地模拟上游与模拟代理。

## 代码地图

| 路径 | 职责 |
|---|---|
| `cmd/jovemage/` | CLI 参数解析与单进程启动入口 |
| `internal/app/` | 组合根：全新安装门禁、共享 `GoTransport` 与 `proxy.Resolver`、三渠道图片/续期/探活接线与优雅退出 |
| `internal/httpapi/` | HTTP 路由装配、单管理员会话与 CSRF 中间件、`/api/keys`、`/v1/images/*`、`/api/diagnostics/images`、归属隔离 `/images/*` 与 `/image-thumbnails/*`、P4 存储同步管理端点及严格 JSON-404 静态兜底 |
| `internal/auth/` | 单管理员内存 Cookie 会话管理器（含登录限流）与无角色独立 API Key 仓库 |
| `internal/accounts/` | 已有账号池选号（含线路级 `LineID` 过滤）、单飞 `TokenRefresher`（乐观 CAS）与 `ProbeRefresher` |
| `internal/channels/` | 目标契约单一事实源（`target_contract.go`）、三渠道四线路注册表与模型目录解析 |
| `internal/channels/chatgpt/` | ChatGPT Web / Codex 双线路纯 Go 图片生成与编辑、SHA3-512 PoW、Mask 合成、OAuth 续期与额度探测 |
| `internal/channels/vivify/` | Vivify 纯 Go 文生图、轮询、会话刷新与积分探测 |
| `internal/channels/igly/` | igly 纯 Go 同步/排队文生图与 tRPC 积分探测 |
| `internal/media/` | 统一 `ImageService`、图像二进制/尺寸安全校验、SQL 幂等与待核验防重账本、启动恢复，以及 P4 多副本存储（`ReplicaManager`/`MediaSyncWorker`/`RetentionRunner`/`ThumbnailCache`） |
| `internal/webdav/` | 纯标准库 WebDAV 客户端（连接探测、目录缓存自愈、流式 SHA-256 核验、同源根路径重定向守卫与全链路错误脱敏） |
| `internal/transport/` | 纯标准库 `GoTransport`（直连、HTTP/HTTPS CONNECT、SOCKS5/SOCKS5H、隧道前后故障区分 `PreUpstream`、跨源重定向敏感头剥离、SSE 流） |
| `internal/proxy/` | `proxy_profiles` / `proxy_groups` / `proxy_runtime` 解析器（强制代理禁静默直连）与纯 Go 连通性探测 |
| `internal/policy/` | 五类上游异常反馈分级、`CooldownTracker`（区分 `upload` 与 `image` 冷却）、熔断器与速率预算 |
| `internal/config/` | `config.json` 原子读写、PBKDF2 管理员口令哈希、保留三渠道白名单（显式拒绝 `firefly`/`gptimage2`/`elss`/`tokshub` 及 `go_migrate`/`turnstile`）与脱敏投影 |
| `internal/storage/`、`internal/jsonio/` | 纯 Go GORM 三库（SQLite / MySQL / PostgreSQL）Schema `v6` 显式增量迁移（含 4 张实例本地控制台旁表与 `console_generation` 恢复代次隔离）、维护态与恢复状态机、全新安装目录检查（拦截 `register.json`/`go_migrate`）及原子 JSON 写入（临时文件 + `.bak` 校验） |
| `internal/ops/` | 管理员并行批量作业引擎（三范围六动作、万级分块冻结）、全站单操作审计记录与恢复中断排空 |
| `internal/backup/` | `jovemage-v3` 12 表跨库逻辑备份归档（不含 4 张实例本地旁表；支持 `age` 加密与唯一暂存原图打包）、空白导入及带安全快照的原地覆盖恢复 |
| `internal/usage/`、`internal/logs/`、`internal/observability/` | 去重渠道用量账本、结构化调用日志、非阻塞 `/v1` 请求调用记录及全链路凭据脱敏 |
| `internal/testkit/` | 隔离沙箱目录、纯净环境变量、本地 `MockProxy`（HTTP/CONNECT）、`MockUpstream` 与 `MockWebDAV` |
| `frontend/` | 默认 React 19 + TypeScript + TanStack Router/Query + DawmUI v4.4 单管理员 History 控制台（5 组 13 个一级页：概览、实时监控；账号管理、API 密钥、代理管理；图片管理、存储管理；调用日志、任务日志、单图检测；系统设置含 7 个 `/settings/*` 子栏目、备份恢复、接口文档，并保留旧路由单跳兼容；OpenAPI 3.1 128/128 严格契约门禁） |
| `web-vue/` | 旧版 Vue 3 控制台（B3 切换后暂保留作为同二进制应急回退包，待 B4 单独获批后退役） |

## 关键架构不变量

1. **身份严格三分离与凭据可见边界**：管理员 Cookie 会话仅能访问 `/api/*` 与 `/auth/*`（绝不可调 `/v1/*`），已登录单管理员后台可按需查看/复制/管理四类上游账号凭据原文（`access_token`、`refresh_token`、`cookie`、`session_token`，前端默认打码）并继续使用稳定不透明 `id` 定位；应用 API Key 仅能访问 `/v1/*` 及自身产出的 `/images/*` 与 `/image-thumbnails/*`（绝不可登录管理台或调 `/api/*`）；匿名访问者、外部 API Key、通用存储投影（`storage.ProjectRecord`/`ProjectRecords`）、日志、错误信息、监控与健康检查仍严格脱敏，严禁泄露任何上游凭据或代理密码。
2. **强制代理零直连泄露**：账号、账号组或默认配置绑定了代理/代理组时，出口不可解析或连接失败必须直接失败（`503 proxy_unavailable`），严禁回退直连；隧道建立后提交阶段的断连（`PreUpstream == false`）必须转入 `pending_verification`，禁止自动重提导致重复扣费。
3. **严格模型解析无默认回落**：未知模型或已彻底删除的四个历史渠道（`firefly`、`gptimage2`、`elss`、`tokshub`）必须在选号前直接 `400 unknown_model` 拒绝，绝不回落到 `chatgpt`。
4. **原子持久化与版本一致**：所有 JSON 落盘必须经 `internal/jsonio` 原子替换；发版前确保根目录 `VERSION`、`frontend/package.json` 与 `web-vue/package.json`（B4 退役前）的 `version` 完全一致。
