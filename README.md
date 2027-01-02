<p align="center">
  <img src="frontend/public/logo.svg?v=1.0.0" width="96" alt="JoveMage logo">
</p>

<h1 align="center">JoveMage</h1>

<p align="center">
  纯 Go 单进程多渠道图片生成网关与 React 19 单管理员运维控制台
</p>

<p align="center">
  <a href="https://github.com/jiujiu532/JoveMage/stargazers"><img src="https://img.shields.io/github/stars/jiujiu532/JoveMage?style=flat-square&logo=github" alt="GitHub stars"></a>
  <a href="VERSION"><img src="https://img.shields.io/badge/version-v1.0.0-2563eb?style=flat-square" alt="Version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-f97316?style=flat-square" alt="License"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.24-00add8?style=flat-square&logo=go&logoColor=white" alt="Go"></a>
  <a href="https://react.dev/"><img src="https://img.shields.io/badge/React-19-149eca?style=flat-square&logo=react&logoColor=white" alt="React"></a>
  <a href="https://github.com/jiujiu532/JoveMage/pkgs/container/jovemage"><img src="https://img.shields.io/badge/GHCR-jiujiu532%2Fjovemage-black?style=flat-square&logo=docker&logoColor=white" alt="GHCR"></a>
</p>

<p align="center">
  <a href="README.md">中文</a> ·
  <a href="README.en.md">English</a> ·
  <a href="https://github.com/jiujiu532/JoveMage/releases">Releases</a>
</p>

---

**JoveMage** 是面向自托管场景的 **纯 Go 单进程多渠道图片生成网关 + React 19（DawmUI v4.4）管理控制台**：

- **零 Python 运行时依赖**：单 Go 可执行文件统一提供 OpenAI 兼容图片 API、已有账号池治理、强制出口代理、风控保护与 React 19 静态控制台托管（旧版 `web-vue/` 在退役前继续作为同二进制应急回退包保留）。
- **三渠道四执行线路（默认共 17 个图片模型）**：
  - **ChatGPT（Web 线路 + Codex 线路）**：对外提供 1 个后台可热配置的统一生图模型名（默认 `gpt-image-2.6`），自动读取账号自身 JWT `client_id` 识别 Web / Codex 账号并按密钥可选 `allowed_routes`（自动分流 / 仅 Web / 仅 Codex）路由执行；支持文生图、多参考图编辑与本地 PNG Alpha 蒙版合成、单号每日软上限、一键解除冷却、OAuth 单飞续期与远端额度探测。
  - **Vivify**：支持 8 款 `vivify-*` 模型文生图、会话刷新与积分余额探测。
  - **igly**：支持 8 款 `igly-*` 模型同步/排队文生图与积分余额探测。
- **单管理员会话 + 多独立 API Key**：
  - 管理端采用 `HttpOnly` 会话 Cookie + 同源与 `X-CSRF-Token` 双重写保护，密码以 PBKDF2-HMAC-SHA256 哈希落盘。
  - 业务调用采用无角色独立 API Key（`Authorization: Bearer <key>`），支持按渠道（`allowed_channels`）与 ChatGPT 线路（`allowed_routes`）授权、启停、单次明文展示、一键轮换、独立用量计量与图库资源归属隔离。
- **生产级可靠性与风控**：
  - 强制出口代理：指定代理不可达时直接返回 `503`，严禁静默回退直连暴露源站 IP。
  - 五类上游异常分级冷却：区分上传限流、生图限流、明确拒绝与人工验证挑战，杜绝无效盲目重试。
  - 幂等、断连有界自动恢复与运维定位：按调用方隔离幂等键，上游提交后断连自动转入 `pending_verification`；重启与后台有界恢复工作器优先核实已保存图库结果，对具备可靠受理凭据的 Vivify 任务与 igly 排队任务支持只读原任务回查（绝不重提生图、不补张、不换号、不降级直连），并将人工裁决作为带条件令牌（`resolution_token`）防并发覆盖的兜底手段。

> **容器镜像**：`ghcr.io/jiujiu532/jovemage`（`linux/amd64`、`linux/arm64`）<br>
> **当前版本**：`v1.0.0`

## 渠道与能力矩阵

| 渠道 / 执行线路 | 文生图 (`/v1/images/generations`) | 参考图编辑 (`/v1/images/edits`) | 已有账号额度探测 | 授权续期 |
|---|:---:|:---:|:---:|:---:|
| **ChatGPT Web**（默认 `gpt-image-2.6`，可热配置） | ✅ | ✅ | ✅ | ✅ |
| **ChatGPT Codex**（默认 `gpt-image-2.6`，可热配置；自动/按 `allowed_routes` 路由） | ✅ | ✅ | ✅ | ✅ |
| **Vivify** (`vivify-*`，共 8 款模型) | ✅ | — | ✅ | ✅ |
| **igly** (`igly-*`，共 8 款模型) | ✅ | — | ✅ | — |

## 对外 HTTP 接口

### 业务接口（需独立应用 API Key：`Authorization: Bearer <api_key>`）

| 方法与路径 | 说明 |
|---|---|
| `GET /v1/models` | 返回当前 API Key 已获授权且可用渠道下的图片模型列表 |
| `POST /v1/images/generations` | OpenAI 兼容文生图（支持 `url` 与 `b64_json` 返回格式） |
| `POST /v1/images/edits` | OpenAI 兼容参考图生成与蒙版编辑（支持 `multipart/form-data` 与 JSON Base64） |

### 匿名健康检查

| 方法与路径 | 说明 |
|---|---|
| `GET /health`、`HEAD /health` | 最小化就绪检查：正常返回 `200 {"status":"ok"}`，存储不可用返回 `503 {"status":"unavailable"}`（不暴露任何内部运行明细） |

## 快速开始

> **全新安装说明**：本版本仅面向全新的数据目录与全新的空数据库（默认内置 SQLite，正式支持 MySQL 与 PostgreSQL），不自动迁移旧版 Python 或旧版纯 Go JSON 业务数据及快照。若检测到旧版数据目录、不明非空目录、非空陌生数据库或废弃配置项，进程将安全拒绝启动且绝不改动原数据。

> **首次安装安全与持久化提示**：
> - 未预置管理员密码启动时，浏览器访问首页即可进入单页安装向导（默认 SQLite 只需设置两次密码；选择 MySQL / PostgreSQL 时需提前创建空库或独立空 Schema）。安装完成后立即关闭安装入口，无需手动重启。
> - **公网暴露提醒**：未初始化实例如直接暴露在公网，首个完成提交者将取得管理员权限。公网部署建议先在内网完成安装，或通过环境变量 `JOVEMAGE_ADMIN_PASSWORD` 无人值守自动初始化。
> - **持久化目录要求**：容器或主机部署请同时持久化 `./config` 与 `./data` 目录（外部数据库部署亦需保留 `./data` 内的实例标识以防配置与实例脱节）。

### 方式一：管理脚本（Linux Docker 环境）

```bash
bash <(curl -sL https://raw.githubusercontent.com/jiujiu532/JoveMage/main/install.sh)
```

### 方式二：Docker Compose（网页首装 / 环境变量免交互）

> **配置目录挂载说明**：默认将宿主机 `./config` 目录挂载到容器 `/app/config` 并通过 `CHATGPT2API_CONFIG=/app/config/config.json` 读取配置，避免 Linux 单文件 bind-mount 触发 `EBUSY`/`EXDEV` 破坏原子 `rename` 落盘保障。

```bash
mkdir -p /opt/jovemage/config /opt/jovemage/data && cd /opt/jovemage
curl -fsSLO https://raw.githubusercontent.com/jiujiu532/JoveMage/main/docker-compose.yml

# 直接启动并在浏览器打开首装页面设置管理员密码（默认 SQLite，可选 MySQL / PostgreSQL）
docker compose up -d

# 或通过环境变量无人值守自动初始化（推荐用于公网与自动化部署）：
# JOVEMAGE_ADMIN_PASSWORD="请替换为高强度管理员密码" docker compose up -d
```

启动并完成初始化后即可登录管理台，在侧栏独立页面「API 密钥」（`/keys`）中创建供客户端调用的独立 API Key，并可在「系统设置 -> 访问控制」（`/settings/security`）与密钥编辑页配置业务 IPv4/IPv6/CIDR 黑白名单及可信反向代理。

### 方式三：本地源码编译与开发

环境要求：**Go 1.24+**、**Node.js 22.12+（推荐 24.x）** 与 **pnpm 12.28+**。无需安装 Python，纯 Go 无 CGO 构建。

```bash
# 1. 构建默认 React 19 前端静态资源（vite.config.ts 启用 emptyOutDir: false，重复构建前先清空输出目录防混包）
cd frontend
pnpm install --frozen-lockfile
rm -rf ./dist
pnpm run build --base / --outDir ./dist
pnpm run build:check-isolation ./dist --expect-mode=real
cd ..

# 2. 编译并启动纯 Go 单进程服务（默认监听 127.0.0.1:8000，无 -web-root 时优先 web_dist 其次 frontend/dist）
go build -o jovemage ./cmd/jovemage
# 网页首装（首次访问 http://127.0.0.1:8000 设置管理员密码与数据库）：
./jovemage -config ./config.json -data-dir ./data -web-root ./frontend/dist
# 或使用环境变量免交互初始化（数据库可选 STORAGE_BACKEND=sqlite|mysql|postgres 与 STORAGE_DSN）：
# export JOVEMAGE_ADMIN_PASSWORD="local-dev-admin-password"
# ./jovemage -config ./config.json -data-dir ./data -web-root ./frontend/dist

# 如需同二进制应急回退旧 Vue 3 界面，可指向已构建的 web-vue/dist：
# ./jovemage -config ./config.json -data-dir ./data -web-root ./web-vue/dist

# 前端热更新开发（Vite 默认运行在 :5173 并代理到 localhost:8000）
cd frontend && pnpm run dev
```

### 常用测试与校验命令

推送 `dev`、`feat/**`、`fix/**` 或 `refactor/**` 时，[Test 工作流](.github/workflows/test.yml) 自动运行，也保留手动入口。`checks` 跑 Go 全量、严格契约、竞态、旧版 Vue 回退包验证与跨平台编译；`frontend` 跑 React 19 OpenAPI 契约漂移校验、类型检查、Lint、单测与双基址隔离构建；`integration` 在临时 Linux 主机上串行验证 SQLite、MySQL、PostgreSQL、三种存储模式和九个恢复方向。测试流程不发布镜像，不需要业务账号或外部数据库密钥。

> 实库夹具会清表。仅在隔离空库运行，不要传入开发库或生产库。回环容量结果仅代表当前 Runner、模拟图片及预算配置；默认限流与测试专用预算分开报告，工作流通过不代表生产达到万级 RPM。

```bash
# P7 Windows/Linux 本地快速验证（临时 SQLite、模拟上游；无需安装外库）
node --test .github/scripts/p7.test.mjs
node .github/scripts/p7.mjs smoke

# 后端全量测试与静态检查
go test -count=1 ./cmd/... ./internal/...
go vet ./cmd/... ./internal/...

# 前端契约、类型、单测与生产隔离构建（重复构建前先清空 ./dist）
cd frontend
pnpm run api:check
pnpm run typecheck
pnpm run lint
pnpm run test
rm -rf ./dist
pnpm run build --base / --outDir ./dist
pnpm run build:check-isolation ./dist --expect-mode=real
```

## 常用配置与备份恢复

完整配置字段说明见 [config.example.yaml](config.example.yaml)，环境变量说明见 [.env.example](.env.example)。

- **三数据库持久化与高并发架构（Schema v6）**：全部业务域（账号池、账号分组、应用密钥、双层 IP/CIDR 访问控制与可信代理、图片任务恢复检查点与独立防重账本、渠道用量、图库索引与标签、WebDAV 持久化补传队列、异步批量调用日志）及 4 张实例本地控制台旁表（管理员作业/操作审计头表、冻结目标项表、有界作业事件表、外部 `/v1` 请求级调用日志表与恢复代次隔离字段）已接入统一 GORM 三数据库层（SQLite / MySQL / PostgreSQL），提交前后均使用短事务，绝不在上游生图、原任务回查或文件 I/O 期间占用数据库连接；普通调用日志与 `/v1` 请求调用记录采用脱敏有界内存队列异步批量落库。
- **运维定位联动、统一调用日志、任务日志与自动恢复**：概览通过 `/api/accounts/summary` 统一计算全池有效账号状态（突破千号上限，与 `/api/accounts?status_mode=effective` 口径一致），点击异常/限流/禁用数直达筛选视图；「调用日志」（`/logs`，旧 `/logs/tasks` 自动单跳映射并提示）统一呈现外部 `/v1` 请求级阶段链路、生图状态、计量结算、单图存储副本状态与按需私图预览/下载，并通过「任务日志」（`/task-logs`）追踪全站管理员批量作业与单操作审计；进程内有界 `ImageRecoveryWorker` 在断连/重启后优先核实已保存图库结果并对已受理 Vivify / igly 排队任务执行只读原任务回查（零重提、不补张、不换号、强制代理绝不降级直连），待核验人工裁决强制携带 `resolution_token` 条件防并发覆盖。
- **私有图片存储、多节点 WebDAV 与独立保留策略**：支持 `local`（默认）、`webdav` 与 `both` 三种模式；通过独立一级入口「存储管理」（`/storage`、`/storage/sync`、`/storage/maintenance`，兼容旧 `/settings/storage`）管理多个独立 WebDAV 存储节点并指定单个默认写入节点（切换存储模式仅作用于新图，历史图片按需从原节点回读，历史本地图可手动触发分批同步，被引用节点禁止删除或改写存储位置）；`webdav` 上传故障时原子落盘私有暂存立即交付，后台持久化队列按需核验补传且仅清理暂存；支持本地原图（默认 15 天）、WebDAV 远端（默认永久，起算自首次上传核验成功且只写一次的时间戳，自动清理默认关闭）与受保护本地缩略图缓存（默认 15 天，`/image-thumbnails/*` 同源/归属严格鉴权）三条独立保留通道，全程绝不向客户端暴露 WebDAV 地址与凭据。
- **React 19 History 路由、可恢复深链接与部署兼容**：控制台默认采用站点根路径（`/`）TanStack Router History 路由，规划为 5 个视觉分组、13 个一级页面（监控：概览 `/`、实时监控 `/monitor`；资源：账号管理 `/accounts`、API 密钥 `/keys`、代理管理 `/proxy`；图片：图片管理 `/gallery`、存储管理 `/storage`；运维：调用日志 `/logs`、任务日志 `/task-logs`、单图检测 `/debug`；系统：系统设置 `/settings` 含 7 个 `/settings/*` 子栏目、备份恢复 `/backups`、接口文档 `/docs`），支持旧 `/#/...` 书签及历史路径（`/logs/tasks`、`/settings/storage`、`/settings/backup`）单次无循环兼容跳转与核心列表 URL 筛选/分页同步（敏感信息、`task_id` 与 `resolution_token` 绝不进入地址栏）。默认直连及根路径反向代理开箱即用；若需挂载到同域子路径前缀（如 `/jovemage/`），须使用匹配前缀构建前端（`pnpm run build --base /jovemage/ --outDir <empty-dir>`）并由反向代理剥离一次前缀、保留 `Host`/`Origin`/HTTPS 信息、将 `/index.html` 301 重定向映回前缀并保持会话 Cookie 路径一致，严禁将 `/v1/*`、`/api/*`、`/auth/*`、`/images/*`、`/image-thumbnails/*` 或缺失静态资源回落为 SPA HTML。
- **跨库逻辑备份与安全恢复（`jovemage-v3`）**：独立一级入口「备份恢复」（`/backups`，兼容旧 `/settings/backup`）内置同版本应用层 12 表逻辑备份（4 张实例本地控制台旁表不随归档迁移），无需安装 `mysqldump`/`pg_dump` 即可支持 SQLite / MySQL / PostgreSQL 任意方向恢复；创建时可独立切换「包含本地图片原文件」（含唯一待补传暂存原图，不下载仅在远端的 WebDAV 原图）与「独立密码流式加密（`age`）」；支持空白实例导入与原地覆盖恢复（预检核对、二次确认、维护模式排空、暂停后台补传/保留期/任务恢复工作器与活跃管理作业、恢复前安全快照、普通外部导入自动禁用上游回查、保留节点绑定与 `first_verified_at_s`、独立防重与防双计费保留、维护世代与控制台代次递增失效旧裁决令牌与隔离旧日志及失败自动回滚）。

## 免责声明

本项目仅供个人技术学习、网关架构研究与非商业性交流使用。使用者须遵守各上游服务条款与所在地法律法规，严禁用于商业滥用、违规内容生成或任何违法用途，相关账号与法律风险由使用者自行承担。

---

<p align="center">MIT License · Pure Go + React 19</p>
