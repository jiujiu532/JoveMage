## Scenario: curl_cffi HTTP bridge（迁移期临时传输边界）

### 1. Scope / Trigger
- Trigger：Go ChatGPT shadow 通过独立 Python `curl_cffi` helper 传输；属于跨进程请求/响应与 secret boundary。
- Scope：helper 只负责 HTTP transport；账号池、协议投影、usage、日志和 writer 仍由 Go/Python 主后端负责。

### 2. Signatures
- Go：`transport.NewHTTPBridge(HTTPBridgeOptions) Transport`。
- Go：`Do(ctx, Request) (Response, error)`；`Stream(ctx, Request) (Stream, error)`。
- Helper：`POST /v1/transport`，JSON request envelope；stream 响应为 NDJSON。

### 3. Contracts
- Request：`method`、`url`、`headers`、可选 `body_b64`/`form`/`proxy`/`timeout_ms`/`stream`。
- Non-stream response：`status`、`headers`、`body_b64` 或脱敏 `error`。
- stream 首帧必须携带 upstream `status`；Go `HTTPBridge` 对非 2xx 首帧返回 typed `transport.StatusError`，上层渠道据此保持 401→auth、429→quota、5xx→temporary 分类，不把不同状态压成同一 503。非流式路径继续在 `Response.Status` 保留上游状态。
- 环境变量：`CHATGPT2API_CURL_BRIDGE_ENDPOINT`、`CHATGPT2API_CURL_BRIDGE_TOKEN`；环境变量存在即覆盖配置，空 endpoint 可禁用。
- Helper 启动必须提供非空 `--token`；非 loopback 还必须 `--allow-remote-bind`；Go 侧远程 endpoint 必须 HTTPS。
- Helper 拒绝非 HTTP(S)、metadata hostname、link-local、unspecified、multicast 目标；请求/响应/chunk 有大小限制。

### 4. Validation & Error Matrix
- endpoint 空 -> `ErrBridgeEndpointRequired`。
- bridge request/body/envelope/chunk 超限 -> typed bridge limit error。
- helper token 缺失/长度不符/不匹配 -> HTTP 401，不抛未处理 digest 异常。
- context 取消/timeout -> `context.Canceled` 或 `context.DeadlineExceeded`，关闭 response body。
- stream 首帧缺 status、上游错误帧、非法 JSON -> 脱敏错误，不输出 secret。
- remote HTTP endpoint -> App composition 拒绝，避免明文发送 bridge token。

### 5. Good/Base/Bad Cases
- Good：loopback helper + token；本地 upstream 非流式返回与 SSE NDJSON 均可解码。
- Base：未配置 endpoint 或 shadow flag 关闭；不创建 provider 或不开放 Go route，继续 Python owner。
- Bad：把 ChatGPT Authorization 写入日志/trace；允许无 token helper 成为任意 URL 代理；把错误帧原文透传。

### 6. Tests Required
- Go `internal/transport`：转发字段、非流式 decode、SSE、timeout、cancel、error frame redaction、body/envelope/chunk limit。
- Go `internal/app`：默认关闭、endpoint 显式注入、显式 provider 优先、invalid/remote HTTP endpoint 拒绝。
- Go `internal/config`：nested/env override、空 endpoint disable、Public token 置空并提供 `has_token`。
- Python `scripts/test_curl_cffi_bridge.py`：错误脱敏、metadata/link-local 拦截、SSE comment parsing；本地 socket 验证 helper 非流式/SSE/401/log redaction。
- 禁止真实 ChatGPT/Firefly、外网和 Docker。

### 7. Wrong vs Correct
#### Wrong
```python
if not expected:
    return True
return hmac.compare_digest(expected, supplied)
```

#### Correct
```python
if not expected or len(expected) != len(supplied):
    return False
return hmac.compare_digest(expected, supplied)
```
并在启动阶段强制非空 token；Go 远程 bridge 强制 HTTPS。
