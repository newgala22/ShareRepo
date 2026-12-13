# syntax=docker/dockerfile:1

# ---- build stage ----
FROM golang:1.26-alpine AS build

# 默认走国内模块代理，避免 proxy.golang.org 不可达时构建卡住；可用 --build-arg 覆盖。
ARG GOPROXY=https://goproxy.cn,direct
ENV GOPROXY=${GOPROXY}

WORKDIR /src

# 依赖单独缓存，源码变更时不必重新下载模块。
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# modernc.org/sqlite 是纯 Go 实现，运行期需要 git CLI，编译期不需要 CGO。
# -p 1 限制并行编译包数，避免小内存机器（2GB）构建时内存打满导致系统卡死。
RUN CGO_ENABLED=0 GOOS=linux go build -p 1 -trimpath -ldflags="-s -w" -o /out/sharerepo ./cmd/sharerepo

# ---- runtime stage ----
FROM alpine:3.22

# 运行期依赖 git（init / show）与 CA 证书（GitHub OAuth）。
# Alpine 把 git-http-backend 拆到了 git-daemon 子包里，必须单独安装，否则推送会退化成 dumb HTTP。
RUN apk add --no-cache git git-daemon ca-certificates tzdata \
	&& adduser -D -H -u 10001 -s /sbin/nologin sharerepo \
	&& mkdir -p /data \
	&& chown sharerepo:sharerepo /data

COPY --from=build /out/sharerepo /usr/local/bin/sharerepo

ENV HOME=/data \
	SHAREREPO_ADDR=:8080 \
	SHAREREPO_DB_PATH=/data/sharerepo.db \
	SHAREREPO_REPO_DIR=/data/repos

WORKDIR /data
USER sharerepo
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
	CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/sharerepo"]
