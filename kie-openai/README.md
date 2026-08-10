# kie-openai

把 [kie.ai](https://kie.ai) Market 生图接口封装成 **OpenAI Images API 兼容** 本地代理（Go）。

上游是 vivify.video 等站点实际使用的 provider（`publicProvider: "kie"`），走官方 API Key，不是站点 session。

## 能力

| 接口 | 说明 |
|---|---|
| `POST /v1/images/generations` | 文生图 |
| `POST /v1/images/edits` | 图生图（multipart 或 JSON） |
| `GET  /v1/models` | 模型列表 |
| `GET  /healthz` | 健康检查；`?detail=1` 刷新各 key 积分 |

### 支持模型

| model | kie runtime | 分辨率 | 图生图字段 |
|---|---|---|---|
| `gpt-image-2` | `gpt-image-2-text-to-image` / `...-image-to-image` | 1K / 2K / 4K | `input_urls` |
| `nano-banana-2` | `nano-banana-2` | 1K / 2K / 4K | `image_input` |
| `nano-banana-pro` | `nano-banana-pro` | 1K / 2K / 4K | `image_input` |
| `flux-2` | `flux-2/flex-text-to-image` / `...-image-to-image` | 1K / 2K | `input_urls` |

别名：`nano-banana` → nano-banana-2；`flux-2-flex` → flux-2；`dall-e-3` 等 OpenAI 名 → gpt-image-2。

## 多 Key 积分池

一个账号积分往往只够少量 2K/4K 图。用逗号分隔多个 kie API Key：

```bash
export KIE_API_KEYS="key1,key2,key3"
```

服务会：

1. 周期性拉取 `GET /api/v1/chat/credit`
2. 优先选积分足够的 key（round-robin）
3. 401 / 402 / 429 时冷却该 key 并换号重试

## 环境变量

| 变量 | 必填 | 默认 | 说明 |
|---|---|---|---|
| `KIE_API_KEYS` 或 `KIE_API_KEY` | 是 | | 上游 kie API Key，多个用逗号分隔 |
| `KIE_PROXY_API_KEY` | 否 | 空=不校验 | 客户端调本代理的 Bearer |
| `KIE_ADDR` | 否 | `:8788` | 监听地址 |
| `KIE_BASE_URL` | 否 | `https://api.kie.ai` | 上游 API |
| `KIE_UPLOAD_URL` | 否 | `https://kieai.redpandaai.co` | 文件上传（图生图） |
| `KIE_MODEL` | 否 | `gpt-image-2` | 默认模型 |
| `KIE_RESOLUTION` | 否 | `1K` | 1K / 2K / 4K |
| `KIE_SIZE` | 否 | `1:1` | 宽高比 |
| `KIE_OUTPUT_FORMAT` | 否 | `png` | nano-banana 输出格式 |
| `KIE_POLL_INTERVAL` | 否 | `3s` | 任务轮询间隔 |
| `KIE_POLL_TIMEOUT` | 否 | `10m` | 轮询超时 |
| `KIE_MIN_CREDITS` | 否 | `1` | 选 key 的最低积分门槛 |

## 运行

```bash
cd kie-openai

export KIE_API_KEYS="your-kie-key-1,your-kie-key-2"
export KIE_PROXY_API_KEY="sk-local"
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
    "size": "1024x1024",
    "resolution": "1K",
    "response_format": "url"
  }'
```

`size` 支持 OpenAI 像素（`1024x1024`）或比例（`1:1` / `16:9`）。  
扩展字段 `resolution`：`1K|2K|4K`（flux 最高 2K，超出会钳制）。

### Nano Banana / Flux

```bash
# nano-banana-2 @ 2K
curl http://127.0.0.1:8788/v1/images/generations \
  -H "Authorization: Bearer sk-local" \
  -H "Content-Type: application/json" \
  -d '{"prompt":"comic banana hero","model":"nano-banana-2","resolution":"2K","size":"1:1"}'

# flux-2
curl http://127.0.0.1:8788/v1/images/generations \
  -H "Authorization: Bearer sk-local" \
  -H "Content-Type: application/json" \
  -d '{"prompt":"tv-head figure in yellow raincoat","model":"flux-2","resolution":"1K"}'
```

### 图生图（multipart）

```bash
curl http://127.0.0.1:8788/v1/images/edits \
  -H "Authorization: Bearer sk-local" \
  -F "prompt=make it blue" \
  -F "model=gpt-image-2" \
  -F "image=@ref.png"
```

### 图生图（JSON，已有 URL）

```bash
curl http://127.0.0.1:8788/v1/images/edits \
  -H "Authorization: Bearer sk-local" \
  -H "Content-Type: application/json" \
  -d '{
    "prompt": "make it blue",
    "image_url": "https://example.com/ref.png",
    "model": "gpt-image-2"
  }'
```

### OpenAI SDK

```python
from openai import OpenAI
client = OpenAI(base_url="http://127.0.0.1:8788/v1", api_key="sk-local")
img = client.images.generate(
    model="gpt-image-2",
    prompt="a cat astronaut",
    size="1024x1024",
)
print(img.data[0].url)
```

## 协议映射（kie）

```
POST /api/v1/jobs/createTask
  { "model": "<runtime>", "input": { prompt, aspect_ratio, resolution, ... } }
→ { "code": 200, "data": { "taskId": "..." } }

GET  /api/v1/jobs/recordInfo?taskId=...
→ state: waiting|queuing|generating|success|fail
→ resultJson: {"resultUrls":["https://..."]}

GET  /api/v1/chat/credit
→ data: <int remaining>

POST https://kieai.redpandaai.co/api/file-base64-upload
→ data.downloadUrl  (约 24h 临时文件)
```

## 说明

- 需要有效 kie API Key 与积分；不足返回 `billing_error`（HTTP 402）。
- 与仓库内 `gptimage2-openai`（对接 gptimage2.im/evolink）相互独立。
- 仅供学习 / 自用；请遵守上游服务条款。
