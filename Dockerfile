# syntax=docker/dockerfile:1

# ── 前端构建阶段 ──────────────────────────────────────────
FROM node:22-alpine AS frontend

WORKDIR /web
COPY web/package.json web/package-lock.json* ./
RUN npm install
COPY web/ .
RUN npm run build

# ── Go 构建阶段 ──────────────────────────────────────────
FROM golang:1.26-alpine AS builder

# 唯一外部依赖 golang.org/x/crypto/scrypt，CGO 禁用保证静态二进制
ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64

WORKDIR /src

# 先拷依赖，利用 Docker 层缓存
COPY go.mod go.sum ./
RUN go mod download

# 拷源码编译面板二进制
COPY . .

# 把前端构建产物覆盖到 web/dist（替换 .gitkeep 占位）
COPY --from=frontend /web/dist ./web/dist

RUN go build -trimpath -ldflags="-s -w" -o /out/panel ./cmd/panel

# ── 运行阶段 ──────────────────────────────────────────────
FROM alpine:3.20

# ca-certificates：HTTPS 调用 Vultr API 必须
RUN apk add --no-cache ca-certificates tzdata

# 面板二进制放进镜像，默认跑 panel
COPY --from=builder /out/panel /usr/local/bin/panel

# 默认监听 127.0.0.1，对外暴露必须挂反向代理 + TLS
ENV PANEL_BIND=127.0.0.1 \
    PANEL_PORT=8787 \
    PANEL_STATE=/data/state.json \
    TZ=Asia/Shanghai

# 数据持久化卷
VOLUME ["/data"]

EXPOSE 8787

# 默认启动面板
ENTRYPOINT ["/usr/local/bin/panel"]
