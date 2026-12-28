FROM node:22-alpine AS web-build

WORKDIR /app/web-vue

COPY web-vue/package.json web-vue/package-lock.json ./
RUN npm ci

COPY VERSION /app/VERSION
COPY web-vue ./
RUN npm run build


FROM golang:1.24-alpine AS go-build

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY VERSION ./VERSION
COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/jovemage ./cmd/jovemage


FROM alpine:3.21 AS app

RUN apk add --no-cache ca-certificates tzdata

ENV TZ=Asia/Shanghai \
    CHATGPT2API_CONFIG=/app/config/config.json

WORKDIR /app
RUN mkdir -p /app/config /app/data

COPY --from=go-build /out/jovemage /app/jovemage
COPY --from=web-build /app/web-vue/dist /app/web_dist
COPY VERSION /app/VERSION

EXPOSE 80

# 默认通过 CHATGPT2API_CONFIG=/app/config/config.json 读取持久化配置目录内的 config.json，
# 使临时文件与目标配置文件位于同一挂载文件系统内，完整保留原子 rename 替换能力；
# 如需自定义配置文件路径，可通过环境变量 CHATGPT2API_CONFIG 或命令行 -config 覆盖。
CMD ["/app/jovemage", "-listen", "0.0.0.0:80", "-data-dir", "/app/data", "-web-root", "/app/web_dist", "-version-file", "/app/VERSION"]
