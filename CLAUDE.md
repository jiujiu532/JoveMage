# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## 项目定位

**JoveMage** 是一个自托管的多渠道 AI 网关与运维控制台：把 ChatGPT 网页版、Adobe Firefly、vivify 及其他已接入渠道包装成 OpenAI / Anthropic 兼容 API，并由同一个 FastAPI 进程托管 Vue 管理台。核心复杂度在多渠道账号池、额度/积分治理、自动注册、代理防封、图片/视频异步任务和协议转换，而不是普通 CRUD。

Python >= 3.13，后端依赖用 `uv` 管理（`pyproject.toml` + `uv.lock`）；前端位于 `web-vue/`，使用 npm。环境变量前缀 `CHATGPT2API_*` 仍兼容历史部署。

## 常用命令

```bash
# 后端依赖
uv sync

# 本地运行（默认 127.0.0.1:8000；config.json 不入库）
# Unix / Git Bash:
export CHATGPT2API_AUTH_KEY=local-dev-key
uv run python main.py
# Windows cmd:
set CHATGPT2API_AUTH_KEY=local-dev-key
uv run python main.py

# 全量离线单测；services/config.py 导入期要求 auth-key
CHATGPT2API_AUTH_KEY=test-auth uv run python -m unittest discover -s test -t . -v

# 单个测试文件 / 单个用例（模块名必须带 test.）
CHATGPT2API_AUTH_KEY=test-auth uv run python -m unittest test.test_register_pool_metrics -v
CHATGPT2API_AUTH_KEY=test-auth uv run python -m unittest test.test_config.ConfigLoadingTests.test_xxx

# 前端：在 web-vue/ 下执行
npm ci                    # 已有 package-lock.json 时优先使用
npm run dev               # Vite :5173，代理到 VITE_DEV_API_TARGET（默认 localhost:8000）
npm run build             # clean:dist + tsc + vite build，输出 web-vue/dist
npm run preview
```

项目没有 lint/formatter 配置，也没有 pytest；测试使用标准库 `unittest`。CI 工作流 `.github/workflows/docker-publish.yml` 负责版本一致性检查和 Docker 镜像发布，不代替本地测试。

测试分为两类：

- **离线单测**：大多数 `test/test_*.py`，通过 `unittest.mock` 隔离上游；导入 services 前需要设置 `CHATGPT2API_AUTH_KEY`。
- **活服务/上游集成脚本**：如 `test_image.py`、`test_generations*.py`、`test_v1_*.py`（若存在），依赖 `test/utils.py` 的 `http://127.0.0.1:8000` 和本地 `config.json`，会真实访问上游并消耗账号额度；未启动服务时出现 `WinError 10061` 是预期结果。

禁止在本地执行 Docker/Compose 构建或运行；容器相关改动只做 Dockerfile/Compose/CI 静态检查。生产部署优先参考 README 的 `install.sh` 或 GHCR 镜像方案。

## 代码地图

| 路径 | 职责 |
|---|---|
| `main.py` / `api/app.py` | 创建 FastAPI 应用、挂载路由、CORS、生命周期后台线程和前端静态文件兜底 |
| `api/` | HTTP 路由与输入模型：`ai`（OpenAI/Anthropic `/v1`）、`accounts`、`channels`、`image_tasks`、`register`、`system`、`videos` |
| `services/channels/` | 渠道注册表、模型/账号归属、能力与探活分发；新增渠道先从这里理解接线 |
| `services/backends/` | 渠道私有的认证、HTTP、模型目录、额度/积分计量、探活和 payload 逻辑 |
| `services/` | 账号池、配置、上游客户端、日志、图片/视频任务、代理、注册、存储等业务服务 |
| `services/protocol/` | OpenAI/Anthropic 协议适配与各渠道编排；共享会话流、SSE、错误体转换 |
| `services/register/` | ChatGPT Passwordless、渠道注册机及邮箱 Provider |
| `services/storage/` | accounts/auth_keys/channel usage 的 JSON、数据库、Postgres 和 Git 后端 |
| `utils/` | 日志、脱敏、PoW、Turnstile、SSE 等底层辅助逻辑 |
| `web-vue/` | Vue 3 + TypeScript + Pinia 管理控制台；构建产物是 `dist/`，镜像内拷贝为 `web_dist/` |
| `install.sh` / `docker-compose*.yml` | 生产生命周期脚本和备用部署编排 |
| `docs/` | 部署、代理、上游 SSE 等专题说明 |

## 架构大图

### 应用启动与请求链路

1. `main.py` 创建全局 `app = create_app()`；`api/app.py` 注册各 router，生命周期中启动账号巡检、图片/日志清理、渠道用量保留、备份和可选 Firefly token 刷新线程。
2. 路由鉴权不是中间件或 `Depends`：每个受保护 handler 自己读取 `Authorization: Bearer`（Anthropic 还兼容 `x-api-key`），调用 `api/support.py` 的 `require_identity` / `require_admin`。全局 `config.auth_key` 是管理员兼容入口，其余密钥由 `auth_service` 校验。
3. `api/ai.py` 将请求转为 payload，执行渠道白名单检查和内容过滤，创建 `services/log_service.py` 的 `LoggedCall`，再把同步业务丢给 `run_in_threadpool`。不要在新接口中自行拼接 `StreamingResponse` 或复制异常/日志收尾逻辑。
4. `LoggedCall.run()` 统一执行成功/失败日志、耗时和监控、异常诊断、OpenAI/Anthropic 错误包装及 SSE。底层 `curl_cffi` 请求是同步的；线程池大小由 `CHATGPT2API_THREAD_TOKENS` 控制（默认 80）。
5. `services/channels/registry.py` 是渠道的一等注册表：声明渠道 id、账号 `source_type`、能力、启用开关、计量类型以及惰性导入路径。`services/channels/dispatch.py` 和各 provider 根据注册表选择编排器；旁路模型通常使用 `<channel>-<model>` 前缀，无前缀模型归默认 `chatgpt`。
6. `services/account_service.py` 负责账号轮询、token 刷新/失效、图片远端额度与并发判断；`services/backends/` 负责渠道私有上游交互；`services/protocol/` 把统一请求分发到 ChatGPT、Firefly、vivify、GPT Image 2、new-api 等已声明能力。
7. `services/protocol/conversation.py` 等模块把 ChatGPT 内部事件流转换为 OpenAI chunks 或 Anthropic events；图片/视频编排负责提交、轮询、结果存储和失败核验。

错误格式集中在 `api/errors.py` 与 `services/protocol/error_response.py`：`/v1/messages` 返回 Anthropic 风格 `{"type":"error",...}`，其他 `/v1/*` 返回 OpenAI 风格 `{"error":{...}}`，非 `/v1` 路由使用 FastAPI detail 语义。

### 渠道与账号池的关键约束

- 账号健康度的权威入口是 `account_service.evaluate_account_pool()`。只有 `last_remote_checked_at` 在 `refresh_account_interval_minute` 窗口内的账号计入 `current_quota/current_available`；本地乐观值是 `estimated_*`，未新鲜确认但状态正常的账号是 `unconfirmed_available`。不要另写只统计 `status == 正常` 的口径。
- ChatGPT OAuth 续期必须使用固定 client id `app_2SKx67EdpoN0G6j64rFvigXD`（见 `account_service._OAUTH_CLIENT_ID` / `platform_oauth_client_id`）；access token 按提前量刷新，refresh token 另有约 3 天 keepalive。
- 图片账号要区分额度耗尽（通常 429）和暂时不可用/并发不足（通常 503）；不要把所有账号选择失败都映射成同一错误。
- 注册默认走 Passwordless/OTP，不要把新注册账号的空 `password` 当成脏数据。邮箱 provider 位于 `services/register/mail_provider.py`，渠道注册机还可能依赖 Turnstile solver 和注册代理池。
- 渠道开关优先使用 `config.json` 的 `channels.<id>.enabled` 命名空间；Firefly 等渠道可能有独立刷新 daemon 和积分计量。修改模型目录、能力声明或前端渠道展示时要同时检查 registry、backend provider、协议编排和 API/UI。

### 数据、日志与配置

- `services/storage/factory.py` 按 `STORAGE_BACKEND=json|sqlite|postgres|git` 选择账号、密钥和渠道用量后端；数据库连接用 `DATABASE_URL`，Git 后端用 `GIT_REPO_URL` 等变量。不要把账号/密钥存储逻辑散落到路由。
- 其他业务数据（`register.json`、`image_tasks.json`、`logs.jsonl`、`dashboard_metrics.json` 等）位于 `data/`。JSON 必须经 `services/json_file.py` 的 `write_json_file()` 写入，以获得临时文件、原子替换和 `.bak` 恢复；禁止直接对目标文件 `json.dump`。
- 日志是结构化 JSON/事件记录；上游异常落库或日志前必须调用 `utils.diagnostics.redact_auth_diagnostic()`，屏蔽 access token、refresh token、cookie 和 Bearer。展示层 token 使用 `utils.helper.anonymize_token()`。
- 运行时读取仓库根的 `config.json`（不入库），`config.example.yaml` 是带注释的示例；`auth-key` 缺失或为空时服务拒绝启动，环境变量 `CHATGPT2API_AUTH_KEY` 优先于文件配置。

### 前端

- `web-vue/src/api/` 是 API client 层，`src/stores/` 管理 Pinia 状态，`src/router/` 使用 hash 路由，页面和可复用 UI 组件分别位于 `src/views/` 与 `src/components/`。UI 使用 `nanocat-ui`，图表通过 `public/vendor/` 的静态 ECharts，而不是 npm ECharts 包。
- 管理员密钥原样保存在 localStorage 的 `jovemage.adminKey`，并兼容读取 `chatgpt2api.adminKey`；普通 `user` 只能进入 Studio，其余视图通过路由 meta 的 `adminOnly` 限制。
- 流式对话使用 `src/api/chatStream.ts` 的原生 `fetch` + `ReadableStream` SSE 解析，不要改成 axios 流式封装而不检查现有调用方。
- Vite 开发服务器默认 5173，将 `/api`、`/auth`、`/version`、`/health`、`/images`、`/image-thumbnails`、`/v1` 代理到 `VITE_DEV_API_TARGET`；后端生产环境由 `api/app.py` 的静态资源兜底返回 `web_dist/index.html`。前端改动后必须重新 `npm run build` 才会进入后端镜像/静态目录。

## 修改前需要特别留意

- `services/openai_backend_api.py`、`services/protocol/conversation.py`、`services/register/mail_provider.py`、`services/account_service.py` 体量很大；先定位目标符号和调用链，不要整体重排。
- 图片结果记账/失败核验前先读 `.trellis/spec/backend/image-result-accounting.md`（若该文件存在）；其他 `.trellis/spec/backend/` 文件若仍标为 `To fill`，不能当作已落地项目约定。
- 新增 API 路由必须自行接入身份校验、渠道访问校验（如适用）、线程池和统一日志/错误路径。
- 新增或修改配置字段时同时检查 `services/config.py` 的归一化/脱敏、`config.example.yaml`、管理端设置 API 和前端表单；修改模型或渠道时同步检查注册表、模型列表、账号 source type、计量和测试。
- 只提交本次任务相关文件；`config.json`、`data/`、`.env`、构建产物和本地 Trellis/工具目录不应纳入提交。
