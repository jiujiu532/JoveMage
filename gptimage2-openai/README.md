# gptimage2-openai

把 [gptimage2.im](https://gptimage2.im) 的文生图 / 图生图协议封装成 **OpenAI Images API 兼容** 本地代理（Go）。

## 能力

| 接口 | 说明 |
|---|---|
| `POST /v1/images/generations` | 文生图（OpenAI 兼容） |
| `POST /v1/images/edits` | 图生图（multipart 或 JSON 扩展） |
| `GET  /v1/models` | 模型列表 |
| `GET  /healthz` | 健康检查 |

上游：`gptimage2.im` → Evolink（`gpt-image-2` 等）。

## 环境变量

| 变量 | 必填 | 默认 | 说明 |
|---|---|---|---|
| `GPTIMAGE2_EMAIL` | 二选一 | | 站点邮箱账号 |
| `GPTIMAGE2_PASSWORD` | 随邮箱 | | 密码 |
| `GPTIMAGE2_SESSION_TOKEN` | 二选一 | | 已有 `__Secure-better-auth.session_token` 值 |
| `GPTIMAGE2_API_KEY` | 否 | 空=不校验 | 客户端调用本代理时的 Bearer key |
| `GPTIMAGE2_ADDR` | 否 | `:8787` | 监听地址 |
| `GPTIMAGE2_BASE_URL` | 否 | `https://gptimage2.im` | 上游 |
| `GPTIMAGE2_MODEL` | 否 | `gpt-image-2` | 默认模型 |
| `GPTIMAGE2_QUALITY` | 否 | `medium` | low / medium / high |
| `GPTIMAGE2_RESOLUTION` | 否 | `1K` | 1K / 2K / 4K |
| `GPTIMAGE2_SIZE` | 否 | `1:1` | 宽高比 |
| `GPTIMAGE2_POLL_INTERVAL` | 否 | `5s` | 轮询间隔 |
| `GPTIMAGE2_POLL_TIMEOUT` | 否 | `5m` | 轮询超时 |

新注册账号通常赠送 **5 积分**；`gpt-image-2` 1K + medium ×1 张 = **5 积分**。

积分：`5 * n * (high?2:1) * (4K?2:1)`。

## 运行

```bash
cd gptimage2-openai

# Windows PowerShell
$env:GPTIMAGE2_EMAIL="you@example.com"
$env:GPTIMAGE2_PASSWORD="your-password"
$env:GPTIMAGE2_API_KEY="sk-local"
go run .

# bash
export GPTIMAGE2_EMAIL=you@example.com
export GPTIMAGE2_PASSWORD=your-password
export GPTIMAGE2_API_KEY=sk-local
go run .
```

## 调用示例

### 文生图

```bash
curl http://127.0.0.1:8787/v1/images/generations \
  -H "Authorization: Bearer sk-local" \
  -H "Content-Type: application/json" \
  -d '{
    "prompt": "a red apple on white background",
    "model": "gpt-image-2",
    "n": 1,
    "size": "1024x1024",
    "quality": "standard",
    "response_format": "url",
    "resolution": "1K"
  }'
```

`quality` 映射：`standard`→medium，`hd`→high，也直接支持 `low|medium|high`。  
`size` 支持 OpenAI 像素（`1024x1024`）或比例（`1:1` / `16:9`）。  
扩展字段 `resolution`：`1K|2K|4K`。

### 图生图（multipart，OpenAI 风格）

```bash
curl http://127.0.0.1:8787/v1/images/edits \
  -H "Authorization: Bearer sk-local" \
  -F "prompt=make it blue" \
  -F "model=gpt-image-2" \
  -F "image=@ref.png"
```

### 图生图（JSON 扩展）

```bash
curl http://127.0.0.1:8787/v1/images/edits \
  -H "Authorization: Bearer sk-local" \
  -H "Content-Type: application/json" \
  -d '{
    "prompt": "make it blue",
    "image_url": "https://cdn.gptimage2.im/images/xxx.png",
    "model": "gpt-image-2"
  }'
```

### 兼容 OpenAI SDK（Python）

```python
from openai import OpenAI
client = OpenAI(base_url="http://127.0.0.1:8787/v1", api_key="sk-local")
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
    {"url": "https://cdn.gptimage2.im/images/ai/image/....png"}
  ]
}
```

`response_format=b64_json` 时返回 `b64_json` 字段。

## 说明

- 需要有效 gptimage2 账号积分；积分不足返回类似 billing 错误。
- 邮箱注册无需验证（站点配置 `email_verification_enabled=false`）。
- 本目录为独立 Go 模块，不依赖主仓库 Python 运行时。
- 仅供学习 / 自用；请遵守上游服务条款。
