# syntax=docker/dockerfile:1
#
# GoePay 镜像：前端构建 → Go 静态编译 → 最小运行镜像（非 root、可只读根文件系统）。
#
#   docker build -t goepay:latest --build-arg VERSION=$(git describe --tags --always) .
#
# 同一个镜像既跑 HTTP 服务（默认 `goepay server`），也跑后台任务（`goepay worker`）与各管理子命令。
#
# 基础镜像按「补丁版本 + digest」固定，构建可重复；Go 版本与 go.mod 的 toolchain 一致。
# 升级时同时改标签与 digest（docker buildx imagetools inspect <镜像:标签> 查 digest），或交给 Dependabot。

# 多平台构建（docker buildx --platform linux/amd64,linux/arm64）时，前端与 Go 编译都在构建机的原生平台上进行
# （--platform=$BUILDPLATFORM，Go 按 TARGETOS / TARGETARCH 交叉编译），只有最后的运行镜像按目标平台组装。

# ---------------------------------------------------------------- 1. 前端（管理后台 + 商户中心）
FROM --platform=$BUILDPLATFORM node:26.14.0-alpine@sha256:454d0b047f8c94058fee4e5c4c05c6ff84eb61989321c334cbb6f343f295a9eb AS web
WORKDIR /src/web
# 先只拷贝依赖清单，充分利用层缓存
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
# pnpm 由 Node 自带的 corepack 安装：版本只在 web/package.json 的 packageManager 字段里维护（与 CI 的
# pnpm/action-setup 取自同一处），corepack 下载时校验 npm 注册表对该版本的签名；
# packageManager 带 +sha512.<摘要> 后缀时还会按摘要校验。
RUN corepack enable pnpm && corepack install
COPY web/apps/admin/package.json apps/admin/
COPY web/apps/merchant/package.json apps/merchant/
COPY web/packages/ui/package.json packages/ui/
RUN pnpm install --frozen-lockfile
COPY web/ ./
# 产物输出到 /src/internal/webui/dist/{admin,merchant}
RUN pnpm build

# ---------------------------------------------------------------- 2. 后端（单一静态二进制，内嵌前端与迁移脚本）
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine@sha256:e48d0fb2a2d1aa6959b08cc4424ac6ec0f166af3812b6beec13b56dfc401c674 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY migrations/ migrations/
COPY --from=web /src/internal/webui/dist/ internal/webui/dist/
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/goepay ./cmd/goepay

# ---------------------------------------------------------------- 3. 运行镜像
FROM alpine:3.23.8@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
# CA 证书：请求上游支付机构与商户回调地址需要；tzdata：日志与运维工具使用（业务时区在程序内固定为 UTC+8）
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 goepay \
    && adduser -S -D -H -u 10001 -G goepay -s /sbin/nologin goepay
COPY --from=build /out/goepay /usr/local/bin/goepay
# 许可证、NOTICE 与第三方组件许可证清单（含 MPL-2.0 组件的源码获取说明）
COPY LICENSE NOTICE THIRD_PARTY_LICENSES.md /usr/share/doc/goepay/
# 运行期不向本地磁盘写任何东西（状态都在 PostgreSQL / Redis），可以配合 --read-only 使用
USER 10001:10001
WORKDIR /app
ENV GOEPAY_ENV=prod \
    GOEPAY_HTTP_ADDR=0.0.0.0:8190 \
    TZ=Asia/Shanghai
EXPOSE 8190
# 存活检查（/livez 只看进程能否响应，不因 PostgreSQL / Redis 故障判为不健康，避免依赖故障时反复重启）。
# 仅对 HTTP 服务有意义；以 worker 方式运行时请设置 GOEPAY_METRICS_ADDR 并在编排里改为检查该地址的 /livez
# （见 deploy/docker-compose.yml）。
HEALTHCHECK --interval=15s --timeout=3s --start-period=20s --retries=3 \
    CMD wget -q -T 2 -O /dev/null http://127.0.0.1:8190/livez || exit 1
ENTRYPOINT ["/usr/local/bin/goepay"]
CMD ["server"]
