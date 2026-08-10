# gptimage2plus-openai

把 [gptimage2.plus](https://gptimage2.plus) 的文生图 / 图生图协议封装成 **OpenAI Images API 兼容** 本地代理（Go）。

> 注意：本目录针对 **gptimage2.plus**（NextAuth + `/api/generate`）。  
> 仓库里另有 `gptimage2-openai/` 针对 **gptimage2.im**（better-auth + Evolink envelope），协议不同，**不可混用**。

## 能力

| 接口 | 说明 |
|---|---|
| `POST /v1/images/generations` | 文生图（OpenAI 兼容） |
| `POST /v1/images/edits` | 图生图 / 编辑（multipart 或 JSON） |
| `GET  /v1/models` | 模型列表 |
| `GET  /healthz` | 健康检查 |

上游：`gptimage2.plus` → `POST /api/generate` + 轮询 `GET /api/generations/{id}`；图生图先 `POST /api/upload` 预签名再 PUT。

## 环境变量

| 变量 | 必填 | 默认 | 说明 |
|---|---|---|---|
| `GPTIMAGE2PLUS_EMAIL` | 二选一 | | 站点邮箱（NextAuth credentials） |
| `GPTIMAGE2PLUS_PASSWORD` | 随邮箱 | | 密码 |
| `GPTIMAGE2PLUS_SESSION_TOKEN` | 二选一 | | 已有 `__Secure-next-auth.session-token` 值 |
| `GPTIMAGE2PLUS_SESSION_COOKIE` | 否 | `__Secure-next-auth.session-token` | session cookie 名 |
| `GPTIMAGE2PLUS_API_KEY` | 否 | 空=不校验 | 客户端调用本代理时的 Bearer key |
| `GPTIMAGE2PLUS_ADDR` | 否 | `:8788` | 监听地址 |
| `GPTIMAGE2PLUS_BASE_URL` | 否 | `https://gptimage2.plus` | 上游 |
| `GPTIMAGE2PLUS_MODEL` | 否 | `gpt-image-2` | 默认模型名（展示用） |
| `GPTIMAGE2PLUS_QUALITY` | 否 | `medium` | low / medium / high |
| `GPTIMAGE2PLUS_SIZE` | 否 | `1024x1024` | 1024x1024 / 1024x1536 / 1536x1024 |
| `GPTIMAGE2PLUS_TOOL_SLUG` | 否 | `text-to-image` | 默认工具 |
| `GPTIMAGE2PLUS_POLL_INTERVAL` | 否 | `2s` | 轮询间隔（站前端也是 2s） |
| `GPTIMAGE2PLUS_POLL_TIMEOUT` | 否 | `5m` | 轮询超时 |

未登录时站点对匿名 IP 有日限试用（约 1 次）；`n=4`、`quality=high`、edit/upload 通常需要登录。

## 运行

```bash
cd gptimage2plus-openai

# Windows PowerShell
$env:GPTIMAGE2PLUS_EMAIL="you@example.com"
$env:GPTIMAGE2PLUS_PASSWORD="your-password"
$env:GPTIMAGE2PLUS_API_KEY="sk-local"
go run .

# bash
export GPTIMAGE2PLUS_EMAIL=you@example.com
export GPTIMAGE2PLUS_PASSWORD=your-password
export GPTIMAGE2PLUS_API_KEY=sk-local
go run .
```

也可用浏览器登录后复制 session cookie：

```bash
export GPTIMAGE2PLUS_SESSION_TOKEN='...'
go run .
```

## 调用示例

### 文生图

```bash
curl http://127.0.0.1:8788/v1/images/generations \
  -H "Authorization: Bearer sk-local" \
  -H "Content-Type: application/json" \
  -d '{
    "prompt": "a red apple on white background",
    "model": "gpt-image-2",
    "n": 1,
    "size": "1024x1024",
    "quality": "standard",
    "response_format": "url"
  }'
```

### 参数映射（逆向）

| OpenAI / 本代理 | 上游 plus |
|---|---|
| `prompt` | `prompt`（1..4000） |
| `type` 固定文生图 | `type: "text2img"` |
| `size` | `auto` / `1024x1024` / `1024x1536` / `1536x1024` |
| `quality` standard→medium, hd→high；也支持 low/medium/high | `quality` |
| `n` 1..4 | `n` |
| `tool_slug`（扩展） | `toolSlug`，默认 `text-to-image` |

UI 画质积分约：fast/low=1，standard/medium=4，hd/high=10。

size 别名：

- `1:1` / `square` → `1024x1024`
- `portrait` / `9:16` / `1024x1792` → `1024x1536`
- `landscape` / `16:9` / `1792x1024` → `1536x1024`
- 任意 `WxH` → 吸附到最近的三种固定像素

### 图生图（multipart，OpenAI 风格）

```bash
curl http://127.0.0.1:8788/v1/images/edits \
  -H "Authorization: Bearer sk-local" \
  -F "prompt=make it blue" \
  -F "image=@ref.png" \
  -F "size=auto" \
  -F "quality=medium"
```

流程：`POST /api/upload` → `PUT` 预签名 URL → `POST /api/generate`（`type:"edit"`, `inputImageKeys`）。

### 图生图（JSON：base64 或已有 key）

```bash
curl http://127.0.0.1:8788/v1/images/edits \
  -H "Authorization: Bearer sk-local" \
  -H "Content-Type: application/json" \
  -d '{
    "prompt": "make it blue",
    "image_b64": "<base64 or data:image/png;base64,...>",
    "size": "auto"
  }'
```

或已上传过的 storage key：

```json
{"prompt":"...", "input_image_keys":["uploads/xxx.png"]}
```

### 兼容 OpenAI SDK（Python）

```python
from openai import OpenAI
client = OpenAI(base_url="http://127.0.0.1:8788/v1", api_key="sk-local")
img = client.images.generate(
    model="gpt-image-2",
    prompt="a cat astronaut",
    size="1024x1024",
    quality="standard",
)
print(img.data[0].url)
```

## 响应格式

```json
{
  "created": 1786330601,
  "data": [
    {"url": "https://cdn.gptimage2.plus/...png"}
  ]
}
```

`response_format=b64_json` 时返回 `b64_json` 字段。

## 上游协议摘要

```
POST /api/generate
Headers: Origin: https://gptimage2.plus, Idempotency-Key: <uuid>, Cookie: session
Body: {
  "prompt": "...",
  "type": "text2img" | "edit",
  "size": "auto|1024x1024|1024x1536|1536x1024",
  "quality": "low|medium|high",
  "n": 1..4,
  "toolSlug": "text-to-image",
  "inputImageKeys": ["..."]   // edit only
}

GET /api/generations/{id}  // 每 2s 轮询
// status: queued|running|uploading|succeeded|failed
// outputs[i].png → CDN URL

鉴权: NextAuth credentials
GET  /api/auth/csrf
POST /api/auth/callback/credentials  (form: csrfToken, email, password, json=true)
GET  /api/auth/session
```

## 说明

- 需要有效账号积分或匿名试用额度。
- 本目录为独立 Go 模块，不依赖主仓库 Python 运行时。
- 仅供学习 / 自用；请遵守上游服务条款。
