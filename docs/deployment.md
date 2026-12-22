# 部署指南

本文说明如何把 GoePay 部署到生产环境：用 Docker Compose，或者用二进制 + systemd。两种方式用的是同一个程序、同一套配置，区别只在进程由谁来管。

示例域名一律写作 `pay.example.com`，请换成你自己的域名。

## 目录

1. [组成与要求](#1-组成与要求)
2. [配置项](#2-配置项)
3. [用 Docker Compose 部署](#3-用-docker-compose-部署)
4. [用二进制 + systemd 部署](#4-用二进制--systemd-部署)
5. [首次启动之后](#5-首次启动之后)
6. [反向代理与 HTTPS](#6-反向代理与-https)
7. [备份与恢复](#7-备份与恢复)
8. [升级与回退](#8-升级与回退)
9. [主密钥](#9-主密钥)
10. [日常运维](#10-日常运维)
11. [上线前安全检查清单](#11-上线前安全检查清单)

---

## 1. 组成与要求

GoePay 是一个单一二进制，前端页面和数据库迁移脚本都内嵌在里面。运行时有两个角色：

| 角色 | 命令 | 作用 |
| --- | --- | --- |
| HTTP 服务 | `goepay server` | 商户收单接口、上游支付回调、收银台、管理后台与商户中心 |
| 后台任务 | `goepay worker` | 商户回调（异步通知）投递与重试、订单超时关闭、自动结算、统计汇总、数据清理等 |

两者都必须运行。小规模部署可以用 `goepay server --with-worker` 合在一个进程里；生产环境建议分开，这样重启 HTTP 服务不会打断正在投递的回调。

外部依赖：

- **PostgreSQL**：全部业务数据。开发与 CI 使用 18 版；建议使用仍在官方支持期内的版本。
- **Redis**：登录会话、限流计数、任务互斥锁、配置变更广播。不存放业务数据，但清空它会让所有人掉登录、限流计数归零，所以生产环境应开启持久化并设置口令。Redis 故障时 GoePay 降级运行（下单与回调照常，控制台登录等暂不可用），见[第 10 节](#10-日常运维)「健康检查」。

`server` 可以横向扩展多个实例（无本地状态）；`worker` 可以运行多个实例，任务之间通过 Redis 锁和数据库行锁互斥，一般一个就够。

进程运行期间不向本地磁盘写任何文件，可以放在只读文件系统里运行。日志输出到标准输出。

## 2. 配置项

配置全部来自环境变量（`GOEPAY_*`）。完整的说明和默认值见仓库根目录的 [`.env.example`](../.env.example)，这里只列出生产环境必须关注的：

| 变量 | 生产环境的要求 |
| --- | --- |
| `GOEPAY_ENV` | **必填，没有默认值**（未设置时拒绝启动），生产设为 `prod`。此时强制要求站点地址为 https、Cookie 带 `Secure`、下发 HSTS，并禁止开启测试通道与内网回调 |
| `GOEPAY_MASTER_KEY` | **必填，没有默认值**。见[第 9 节](#9-主密钥)。`prod` 下明显不是随机生成的主密钥（32 字节里不同的字节少于 8 种，例如全 0、重复的短串）会拒绝启动 |
| `GOEPAY_DATABASE_URL` | PostgreSQL 连接串。数据库不在本机时请启用 TLS（`sslmode=verify-full`）；连接到非本机地址却写了 `sslmode=disable` 时启动会打一条警告 |
| `GOEPAY_REDIS_URL` | Redis 连接串，带口令；跨主机时用 `rediss://`。连接到非本机地址却没有口令时启动会打一条警告 |
| `GOEPAY_SITE_URL` | 站点对外根地址，必须是 `https://`，例如 `https://pay.example.com/`。支付回调地址、支付页链接都由它拼出 |
| `GOEPAY_HTTP_ADDR` | 监听地址。放在反向代理后面时只监听本机（默认 `127.0.0.1:8190`）；容器内为 `0.0.0.0:8190` |
| `GOEPAY_TRUSTED_PROXIES` | 反向代理的 IP 或网段。**不设置就不会采信任何代理头**，所有请求的来源 IP 都会是反向代理的地址，按 IP 的限流与黑名单会失效。`prod` 下只监听本机地址却没有设置它时启动会打一条警告 |
| `GOEPAY_ALLOW_PRIVATE_NOTIFY`、`GOEPAY_ENABLE_MOCK_CHANNEL` | 保持 `false`（`prod` 下开启会拒绝启动） |
| `GOEPAY_DEV_SMS_ENDPOINT`、`GOEPAY_DEV_WECHAT_OPEN_BASE`、`GOEPAY_DEV_WECHAT_API_BASE` | 仅开发联调用，生产不要设置（`prod` 下设置会拒绝启动） |
| `GOEPAY_NOTIFY_WORKERS`、`GOEPAY_NOTIFY_MERCHANT_WORKERS` | 可选。商户回调的总并发（默认 16）与单个商户的并发上限（默认为总并发的 1/4）。某个商户的回调地址很慢时，可以调低后者 |
| `GOEPAY_IP2REGION_V4`、`GOEPAY_IP2REGION_V6` | 可选。IP 归属地离线库路径，默认工作目录下的 `./data/ip2region_v4.xdb`、`./data/ip2region_v6.xdb`，见[第 10 节](#10-日常运维)「IP 归属地库」。systemd 部署请写绝对路径 |
| `GOEPAY_METRICS_ADDR` | 可选，默认关闭。`/metrics` 与本机健康检查的独立监听地址，**只能是本机或内网地址**，见[第 10 节](#10-日常运维)「监控与健康检查」。`prod` 下配置为非回环地址会拒绝启动，除非同时设置 `GOEPAY_METRICS_ALLOW_REMOTE=true` |
| `GOEPAY_METRICS_ALLOW_REMOTE` | 默认 `false`。确认指标端口所在的网络只有监控系统能访问（内网网段、容器网络并有防火墙 / 安全组限制）后，才设为 `true` 以允许 `GOEPAY_METRICS_ADDR` 监听非回环地址 |

超时与降级相关的配置（默认值适合大多数部署，原理见 [架构说明 4.8](architecture.md#48-超时与降级)）：

| 变量 | 默认值 | 作用 |
| --- | --- | --- |
| `GOEPAY_DB_STATEMENT_TIMEOUT_SECONDS` | `30` | 数据库会话默认的 `statement_timeout`，0 为不限。后台任务按自己的超时放宽，导出请求放宽到 55 秒，`migrate` 与其它一次性命令不受影响 |
| `GOEPAY_DB_IDLE_TX_TIMEOUT_SECONDS` | `60` | `idle_in_transaction_session_timeout`：事务内空闲超过这个时间由数据库断开并回滚，防止泄漏的事务一直持锁。0 为不限 |
| `GOEPAY_HTTP_REQUEST_TIMEOUT_SECONDS` | `30` | 请求处理截止时间，0 为不限。导出与上传固定 55 秒 |
| `GOEPAY_REDIS_OP_TIMEOUT_MS` | `200` | Redis 单次命令的读写超时（连接串里写了 `read_timeout` / `write_timeout` 时以连接串为准） |
| `GOEPAY_REDIS_BREAKER_THRESHOLD`、`GOEPAY_REDIS_BREAKER_COOLDOWN_SECONDS` | `5`、`10` | Redis 连续失败 5 次后熔断 10 秒，期间直接走降级路径；阈值设 0 关闭熔断 |
| `GOEPAY_REDIS_REQUIRED` | `false` | `true` 时 Redis 不可用则拒绝启动、`/readyz` 返回 503；默认降级运行 |

> 会话超时通过连接启动参数下发。如果数据库前面有 PgBouncer，请在它的 `ignore_startup_parameters` 里放行 `statement_timeout,idle_in_transaction_session_timeout`，或者把这两项设为 0 改在数据库角色上设置。

进程启动时会读取工作目录下的 `.env`；已经存在的环境变量优先。配置有误时进程拒绝启动并说明原因。

> 「系统设置」里的大部分业务参数（站点名称、结算规则、注册开关等）保存在数据库中，在管理后台修改，不属于环境变量。其中后台设置的站点地址优先于 `GOEPAY_SITE_URL`。

## 3. 用 Docker Compose 部署

相关文件：仓库根目录的 `Dockerfile`，以及 `deploy/` 下的 `docker-compose.yml`、`.env.example`。

### 3.1 准备配置

```sh
cd deploy
cp .env.example .env
chmod 600 .env
```

编辑 `.env`，至少填写这四项：

```sh
GOEPAY_MASTER_KEY=          # openssl rand -base64 32
GOEPAY_SITE_URL=https://pay.example.com/
POSTGRES_PASSWORD=          # openssl rand -hex 24
REDIS_PASSWORD=             # openssl rand -hex 24
```

两个口令会被拼进连接串，请只用字母和数字。缺少任何一项，`docker compose` 都会直接报错，不会带着空口令启动。

### 3.2 获取镜像

**使用发布的镜像（推荐）**：每个版本都会发布 `linux/amd64` 与 `linux/arm64` 镜像到 GitHub Container Registry，版本号见 [Releases](https://github.com/nodeloc/goepay/releases)。把 `.env` 里的 `GOEPAY_IMAGE` 改成对应版本后拉取：

```sh
sed -i 's|^GOEPAY_IMAGE=.*|GOEPAY_IMAGE=ghcr.io/nodeloc/goepay:0.1.2|' .env
docker compose pull
```

请固定到具体版本号，不要用 `latest`（预发布版本不会更新 `latest`，正式版之间的升级也应当先读发布说明再改版本号）。

**自己构建**：

```sh
docker compose build
# 或者单独构建并打上版本号：
docker build -t goepay:1.0.0 --build-arg VERSION=1.0.0 ..
```

镜像分三个阶段构建：编译前端 → 静态编译 Go 二进制（内嵌前端）→ 拷贝进一个只带 CA 证书和时区数据的最小运行镜像。运行时使用非 root 用户（UID 10001）。

如果你在别处构建并推送了自己的镜像，同样把 `.env` 里的 `GOEPAY_IMAGE` 指向它，然后 `docker compose pull`。

### 3.3 初始化并启动

```sh
docker compose up -d postgres redis
docker compose run --rm app migrate                                   # 建表
docker compose run --rm app admin create --username admin --super     # 创建第一个管理员，按提示输入口令
docker compose up -d
docker compose ps                                                     # app 应为 healthy
```

没有默认账号，也没有默认口令：第一个管理员必须用命令创建。不方便交互输入时可以用 `--generate`（随机生成并只显示一次）或 `--password-stdin`。

### 3.4 这份 compose 做了什么

- 只有 `app` 对宿主机开放端口，并且默认只绑定 `127.0.0.1:8190`，等着宿主机上的反向代理来转发；PostgreSQL 和 Redis 只在 compose 的内部网络里可达。
- `app` 和 `worker` 以只读根文件系统运行，去掉了全部 capability，禁止提权。
- PostgreSQL 数据在 `pgdata` 卷，Redis 开启 AOF 持久化并要求口令，数据在 `redisdata` 卷。
- 容器日志做了滚动（单文件 20MB，保留 5 个）。

反向代理跑在宿主机上时，容器里看到的请求来源是 Docker 网桥的网关地址，所以示例把 `GOEPAY_TRUSTED_PROXIES` 设成了 `172.16.0.0/12`。因为端口只绑定在宿主机的 `127.0.0.1`，外部无法绕过反向代理直连，信任这个网段是安全的；如果你把端口绑到了公网地址，必须收紧它。

## 4. 用二进制 + systemd 部署

### 4.1 取得二进制

在构建机上（需要 Go 与 Node.js，版本见 `go.mod` 和 `web/package.json`）：

```sh
cd web && pnpm install --frozen-lockfile && pnpm build && cd ..
make build VERSION=1.0.0          # 产物在 bin/goepay，静态链接，可直接拷贝到服务器
```

必须先构建前端再编译：前端产物是在编译时嵌入二进制的。跳过前端构建得到的二进制，后台页面只会显示一个占位页。

### 4.2 安装

```sh
install -m 0755 bin/goepay /usr/local/bin/goepay
useradd --system --home-dir /nonexistent --shell /usr/sbin/nologin goepay

install -d -m 0750 -o root -g goepay /etc/goepay
install -m 0640 -o root -g goepay .env.example /etc/goepay/goepay.env
```

编辑 `/etc/goepay/goepay.env`：设置 `GOEPAY_ENV=prod`，填写数据库与 Redis 连接串、`GOEPAY_SITE_URL`，并写入主密钥：

```sh
goepay keygen        # 输出一行 GOEPAY_MASTER_KEY=...，把它填进 goepay.env
```

这个文件里有主密钥和数据库口令，只允许 root 写、`goepay` 组读。

### 4.3 初始化并启动

管理命令需要读到同一份配置。`goepay` 会自动读取工作目录下的 `.env`，所以给配置文件建一个名为 `.env` 的链接，然后在这个目录里执行命令即可（不要用 shell 去 `source` 这个文件：连接串里的 `&`、`?` 等字符会被 shell 解释）：

```sh
ln -s goepay.env /etc/goepay/.env
cd /etc/goepay

goepay migrate
goepay admin create --username admin --super

cp /path/to/deploy/systemd/goepay-server.service /path/to/deploy/systemd/goepay-worker.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now goepay-server goepay-worker
systemctl status goepay-server goepay-worker
curl -fsS http://127.0.0.1:8190/readyz
```

两个 unit 都做了沙箱加固：专用的无特权用户、只读的系统目录、私有 `/tmp`、不保留任何 capability、限制可用的系统调用和地址族。进程不需要写本地磁盘，所以没有配置任何可写目录。如果你的发行版 systemd 较旧、不认识其中某些指令，它会给出警告并忽略，不影响启动。

PostgreSQL 和 Redis 的安装与加固不在本文范围内，至少请做到：不对公网监听、设置强口令、数据目录所在磁盘有监控。

## 5. 首次启动之后

用刚创建的管理员登录 `https://pay.example.com/admin/`，按顺序完成：

1. **给管理员开启两步验证**。后台能改通道参数、能给商户加减余额，值得多一道保护。
2. **系统设置**：站点名称、订单有效期、结算规则、注册开关等。
3. **支付方式与通道**：添加通道、填写上游参数（密钥和证书内容直接粘贴进表单，加密后入库，不落在磁盘上）。通道默认是关闭的，确认参数无误后再开启。
4. **回调地址**：异步通知地址由 GoePay 在下单时随请求交给上游，形如 `https://pay.example.com/pay/notify/<订单号>/`。需要在支付机构的商户平台预先登记回调域名或授权目录的产品，请登记这个域名。Stripe、PayPal 只能登记固定的 Webhook 地址，使用按通道的入口 `https://pay.example.com/pay/notify/ch/<通道ID>`（后台通道编辑页可以复制），每条通道各登记自己的地址。
5. **用一个测试商户走一遍真实的小额支付和退款**，确认上游回调能到达、商户回调能发出。

**上游商户号不要与其它系统共用**

每个上游商户号 / 应用（支付宝应用、微信商户号、易支付上游的商户 ID、PayPal / Stripe 账户）只应该接在一套 GoePay 上。
GoePay 的订单号是 `yyyyMMddHHmmss` + 5 位数字，与易支付系的其它系统格式相同；同一个上游账户如果还被另一套系统使用，
两边发给上游的「商户订单号」就落在同一个命名空间里，可能出现同号：对方系统里一笔已付款的订单，会在本系统主动查单时
被当成自己的订单入账（金额相同时无法分辨）。

- 不要让两套系统共用同一个上游账户。迁移时旧系统应当先停止收单，再启用新系统的通道（见 [从易支付迁移](migration-from-epay.md)）。
- 确实需要并行运行时（例如迁移期间新旧系统同时收单），**先**在「系统设置 → 订单与回调」里设置「上游订单号前缀」
  （`upstream_trade_no_prefix`，字母开头、最多 8 位字母或数字，例如 `GP`；只有超级管理员可以修改），再开启通道。
  之后发给上游的商户订单号是「前缀 + 平台订单号」，与另一套系统的订单号不会重合。
- 两套 GoePay 共用同一个上游账户时，必须各自设置**不同**的前缀。
- 前缀在下单时写进订单，只对之后新建的订单生效；已有订单沿用下单时发给上游的单号，修改或清空前缀都不影响它们的查单、回调与退款。
  商户接口、商户回调与商户中心里的订单号始终是平台订单号；后台订单详情的 `upstream_no` 是这笔订单发给上游的单号（未设置前缀时为空）。
- 前缀只隔离订单号。退款单号、代付单号、分账单号仍然是不带前缀的平台单号，所以前缀不能代替「不共用账户」，并行期间尽量只在一套系统里做退款与代付。

**用 BEpusdt 收加密货币**

`bepusdt` 插件对接的是你自己搭建的 [BEpusdt](https://github.com/v03413/bepusdt)：钱包地址、链上监控、汇率与确认数都由它负责，GoePay 只负责下单、跳转到它的收银台，并在它回调后入账。

1. 部署好 BEpusdt（插件在 v1.24.4 上验证过，建议使用不低于它的版本）并在它的后台添加收款钱包。它要能被买家访问（收银台页面），所以需要一个 https 域名；GoePay 生产环境也只接受 https 的接口地址。
2. 在 GoePay 后台开启支付方式 `usdt`（内置，默认关闭），再添加通道：插件选 BEpusdt，填写接口地址（BEpusdt 的站点根地址）和对接令牌（BEpusdt 后台「系统管理 → 基本设置 → API 设置」）。
3. 交易类型默认 `usdt.trc20`，其它网络或币种在通道参数里填写（如 `usdt.bep20`、`usdc.polygon`）；每条通道一种交易类型。要让买家在收银台选不同网络，就建多个支付方式并各配一条通道。
4. BEpusdt 要能访问 GoePay 的回调地址 `https://pay.example.com/pay/notify/<订单号>/`。不需要在 BEpusdt 里登记，下单时随请求带过去。
5. 加密货币转账不可撤销，这类订单不能在 GoePay 里原路退款，需要退款时请线下处理。BEpusdt 订单的有效期是 180 ~ 3600 秒，买家在超时之后才转入的款项不会自动入账，需要在 BEpusdt 后台补单。

平台 RSA 密钥对（使用 RSA 签名接口的商户用平台公钥验证回调与响应）在首次启动时自动生成；`goepay keygen --platform` 可以查看平台公钥。

如果你是从易支付迁移过来的，请先看 [从易支付迁移](migration-from-epay.md)：导入要在一个刚完成迁移的空库上进行，上面这些设置大多会被一并带过来。

## 6. 反向代理与 HTTPS

GoePay 自己只讲 HTTP，HTTPS 由前面的反向代理负责。仓库里有两份可以直接改用的示例：

- `deploy/caddy/Caddyfile`：自动申请和续期证书，配置最少；
- `deploy/nginx/goepay.conf`：证书自己管理（或配合 ACME 客户端）。

不管用哪个，都要保证三件事：

**一、来源 IP 传递正确。** 反向代理要把客户端地址放进 `X-Forwarded-For` / `X-Real-IP`，并且**覆盖**而不是追加客户端自带的同名请求头；GoePay 这边把反向代理的地址写进 `GOEPAY_TRUSTED_PROXIES`。只有来自可信代理的请求，这些请求头才会被采信。这直接关系到登录限流、IP 黑名单和日志里的来源地址是否可靠。

**二、不要改写路径和请求体。** 支付机构的回调是带签名的，请原样转发，不要在代理层做重写、压缩请求体或者加 WAF 规则去改参数。

**三、超时要留足。** 下单接口会同步请求上游支付机构，代理的读超时建议不低于 60 秒。

其它建议：

- 请求体上限设为 2MB 左右即可（GoePay 自身的上限是 1MB，证书等内容以文本形式提交）。例外是进件材料上传 `/admin/api/applyments/upload` 与 `/merchant/api/applyments/upload`：单个文件最大 5MB，这两个地址要放宽到 7MB，否则较大的证件照片会被代理以 413 拒绝。两份示例都已按此配置；沿用旧版示例的站点请补上。
- 管理后台（`/admin`）可以在代理层加一道来源 IP 白名单，两份示例里都有注释掉的写法。
- HSTS 等安全响应头由 GoePay 在生产模式下自行下发，代理层不要重复添加。
- 如果前面还有 CDN，要把 CDN 的回源地址段也纳入「可信代理」的考虑，并确认 CDN 不会缓存接口响应。支付回调建议不走 CDN。

## 7. 备份与恢复

需要备份的只有两样东西：

| 内容 | 位置 | 说明 |
| --- | --- | --- |
| 数据库 | PostgreSQL | 全部业务数据 |
| 主密钥 | `GOEPAY_MASTER_KEY` | 数据库里的敏感字段是用它加密的。**只有数据库备份而没有主密钥，这些字段无法解密** |

主密钥和数据库备份请分开保存：放在一起，等于把保险柜和钥匙放在一起。

数据库备份示例（Compose 部署）：

```sh
docker compose exec -T postgres pg_dump -U goepay -d goepay -Fc > goepay-$(date +%F).dump
```

恢复：

```sh
docker compose stop app worker
docker compose exec -T postgres dropdb -U goepay goepay
docker compose exec -T postgres createdb -U goepay goepay
docker compose exec -T postgres pg_restore -U goepay -d goepay --no-owner < goepay-2026-01-01.dump
docker compose up -d
```

建议：每天至少一次全量备份并异地保存；对账要求高的话开启 WAL 归档做时间点恢复；定期在另一台机器上真的恢复一次，确认备份可用。

Redis 不需要备份。丢失它的数据的后果是：所有人需要重新登录，限流计数与通道轮询位置重置，正在等待的定时任务会在下一个周期重新调度。

## 8. 升级与回退

升级前先读发布说明，然后：

1. 备份数据库。
2. 换上新版本的镜像或二进制。
3. 执行 `goepay migrate`。迁移是幂等的，已执行过的不会重复执行；`goepay migrate --status` 可以查看状态。
4. 重启 `server` 和 `worker`。

Compose 部署：

```sh
docker compose build            # 或 pull
docker compose stop worker
docker compose run --rm app migrate
docker compose up -d
```

`server` 和 `worker` 启动时都会检查表结构版本，数据库还没迁移到位时会拒绝启动并提示先执行迁移。

**迁移与锁**：

- 普通迁移文件在一个事务里执行，并设置 `lock_timeout`（默认 5 秒）。如果某张表正被长事务或大量业务读写占用，DDL 等不到表锁时会在 5 秒后报错退出（提示「等待表锁超过 …」），整个文件回滚、不登记，**不会**长时间排队把业务读写一起堵住。遇到这种情况在业务低峰期重跑 `goepay migrate` 即可；确实需要多等一会儿时可以 `goepay migrate --lock-timeout 30s`（`0` 表示不限）。
- 首行为 `-- goepay:no-transaction` 的迁移（如 `0013_job_indexes.sql`）不包事务、逐条执行，用 `CREATE INDEX CONCURRENTLY` 在线建索引：建索引期间订单照常读写，但它要等所有更早开始的事务结束，大表上可能需要几分钟，属于正常现象；这类迁移不设 `lock_timeout`。表很小（不足 1 万行，例如全新安装）时会自动改为事务内直接建索引。
- 在线建索引中途失败（被中断、连接断开等）会留下状态为 INVALID 的索引；重跑 `goepay migrate` 时会先检测并删除同名的 INVALID 索引再重新创建，无需手工处理。也可以手工确认：`SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid;`。
- 多个进程同时执行 `goepay migrate` 是安全的：只有一个在执行，其余等它结束后发现已是最新。

收到停止信号后，进程会停止接收新请求，等在途请求与任务结束（最长 `GOEPAY_SHUTDOWN_TIMEOUT_SECONDS` 秒）后退出。上游回调在这段时间里失败的话，支付机构会重试，不会丢单。

**升级到含迁移 `0012_admin_session_version` 的版本时注意**：

- 新增高危权限点 `merchant.security`（重置商户密码 / 密钥 / 二次验证、设置 RSA 公钥、开关代付与密钥登录、修改结算账户），
  **已有的普通管理员不会自动获得**，原来靠 `merchant.edit` 做这些操作的管理员需要超级管理员在「系统 → 管理员」里重新授予；超级管理员不受影响。
  这些操作现在每次都要输入操作者本人的登录密码。
- 管理员会话增加版本号校验，升级前登录的会话照常可用，权限变更后立即失效。
- 网关限流语义变化（「风控设置」）：`api_limit_ip_per_minute`（验签前按来源总量）默认改为 0（不限）；新增 `api_fail_limit_ip_per_minute`
  （验签失败按来源，默认 120）；`api_key_limit_ip_per_minute` 与 `notify_limit_ip_per_minute` 改为只统计验签 / 密钥失败的请求（默认 120）。
  已经在后台显式保存过的旧值会保留，请按新含义复核。
- V2 接口用 MD5 签名的请求现在也必须带 `timestamp`，V2 退款 / 代付必须带 `out_refund_no` / `out_biz_no`（见 api-compat.md 2.12），升级前请通知相关商户。
- 从易支付导入、仍是 `epaymd5$` 格式的商户口令，可执行一次 `goepay admin rehash-legacy` 包装为 argon2id（见 migration-from-epay.md）。

**升级到含迁移 `0014_order_upstream_no` 的版本时注意**：

- 迁移给 `orders` 表加一列 `upstream_no`（带常量默认值，不重写表，只需要瞬时的表锁；等不到锁时按上面的 `lock_timeout` 规则处理）。
  已有订单该列为空，表示发给上游的单号就是平台订单号，行为不变。
- 新增系统设置「上游订单号前缀」，默认空。上游账户没有与别的系统共用时不需要设置，见[第 5 节](#5-首次启动之后)。
- **平台代收通道下的子通道不能再覆盖收款凭证**（商户号、密钥、证书等），只能填写子商户号、授权令牌这类标识；覆盖凭证的子通道只允许挂在商户直清通道下。
  升级后，平台代收通道下已经覆盖了凭证的子通道不再参与选路（新订单改用平台通道的参数），已经落在这些子通道上的平台代收订单
  无法再查单、退款与验签回调，日志里会有「子通道在平台代收通道下覆盖了收款凭证，已忽略」的告警，后台子通道详情带 `config_error` 提示。
  升级前请在后台检查平台代收通道下的子通道：确实是商户自己的收款账户的，把所属通道改为「商户直清」（或另建直清通道）；
  是平台的另一个收款账户的，改为单独建一条通道。升级前可以用这条查询找出涉及的通道（参数是密文，需要到后台逐个查看填了哪些项）：
  `SELECT s.id, s.channel_id, s.merchant_id, s.name FROM sub_channels s JOIN channels c ON c.id = s.channel_id WHERE c.mode = 0;`
- 支付宝、微信（V2 / V3）、易支付上游的支付结果现在必须带有大于 0 的人民币金额，否则不入账并记录风控事件；标价币种不是人民币的交易同样不入账。正常交易不受影响。

**升级到含迁移 `0019_money_fixes` 的版本时注意**：

- 迁移给 `ps_order_items`、`refunds`、`transfers`、`merchant_group_terms` 加列（不重写表），回填发生过分账回退的少量明细，并替换账本对账函数。
- **代付与结算打款只能使用平台代收通道**：系统设置里各代付方式的默认通道如果是商户直清通道，升级后不能再打款，请先改成平台代收通道。
- 已归入批次的结算单只能线下打款，不能再在后台在线打款。
- 升级前因退款失败而挂账的分账款，无法判断是否已补付给接收方，一律按「已处理」对待，对账会留下差额提示，请人工核对：
  `SELECT share_no, id, resettled FROM ps_order_items WHERE resettled > 0;`（升级后执行）
- `refund_query` / `transfer_query` 任务在整个通道都查询失败时会显示为失败，这是对原有故障的如实提示，请检查对应通道的参数。

**升级到含迁移 `0020_refund_reason` 的版本时注意**：

- 迁移给 `refunds` 表加一列 `reason`（带常量默认值，不重写表）。
- **平台代收通道下的子通道不能再改变收款方**：子商户号（`sub_mchid` / `sub_mch_id`）、商户授权令牌（`app_auth_token`）、卖家支付宝用户 ID（`appmchid`）
  只能用在商户直清通道下，否则钱直接进了商户账户、平台又给商户记一遍余额。子商户 AppID 不受影响。
  升级后这类子通道不再参与选路（新订单改用平台通道的参数），已选定它但还没付款的订单不能再发起支付；已经付款的照常验签、查单、退款。
- **子通道的收款凭证必须成套**：只覆盖了一部分必填凭证的子通道（例如只换了支付宝公钥、只换了 AppID）停止使用，它名下的订单在补齐之前
  也不能验签、查单和退款。没有填写的选填凭证（微信 V2 的商户证书、V3 的微信支付公钥）不再沿用平台通道的，需要的请在子通道里填写。
- 排查方法：后台子通道列表与详情会显示停用原因（`config_error`），日志里每个受影响的子通道有一条「已停止」告警。
  升级前可以先列出需要逐个查看的子通道（参数是密文，要到后台看填了哪些项）；`mode` 为 0 是平台代收，1 是商户直清：
  `SELECT s.id, s.channel_id, c.plugin, c.mode, s.merchant_id, s.name FROM sub_channels s JOIN channels c ON c.id = s.channel_id WHERE s.status = 1 ORDER BY c.mode, c.id;`
- **BEpusdt 通道的「计价法币」只支持人民币**：设成其它法币的通道不能下单，也不再接受支付结果。升级前先停用这类通道、等未付款的订单结束，
  再把计价法币改为人民币：`SELECT id, name, status FROM channels WHERE plugin = 'bepusdt';`
- Stripe、PayPal 设置了汇率的通道，没有外币报价的旧订单不再自动入账，会记风控事件；到上游后台核对后，用管理接口
  `POST /orders/{trade_no}/settle-foreign` 处理（见 CONSOLE_API_ADMIN.md）。
- 同一个上游单号记在两笔已支付的订单上时，两笔都不能自动退款，需要到上游核实：
  `SELECT api_trade_no, array_agg(trade_no) FROM orders WHERE api_trade_no <> '' AND status <> 0 GROUP BY api_trade_no HAVING count(*) > 1;`

**回退**：迁移只有向前的脚本，没有自动的向后迁移。需要回退到旧版本时，用升级前的数据库备份恢复。因此升级务必先备份，并尽量安排在低峰期。

## 9. 主密钥

`GOEPAY_MASTER_KEY` 是 base64 编码的 32 字节随机数，用来加密数据库里的这些字段：

- 商户的接口密钥；
- 通道参数（上游的密钥、证书、私钥）；
- 管理员与商户的两步验证密钥；
- 公众号 / 小程序的 AppSecret；
- 系统设置里标记为敏感的项（平台 RSA 私钥、SMTP 口令等）。

此外，一些防篡改的短令牌（例如支付页链接里的校验串）也由它派生。

主密钥必须是随机生成的（`goepay keygen` 或 `openssl rand -base64 32`）。生产环境启动时会做一次粗略检查：32 字节里不同的字节少于 8 种（全 0、重复字符、把一个短词循环填满）直接拒绝启动；少于 20 种（典型情况是把 32 个十六进制字符当成了密钥）打一条警告。随机生成的密钥不会触发这两条。警告不影响运行——**不要**因为看到警告就直接更换主密钥，原因见下面「关于轮换」。

**丢失**：上述字段全部无法解密，等于所有商户密钥和通道参数作废，需要逐个重新配置。没有任何后门可以恢复。

**泄露**：如果攻击者同时拿到了数据库，上述字段等同于明文。

**关于轮换**：当前版本没有内置的主密钥轮换命令。直接改掉环境变量里的主密钥会导致已有密文全部解不开，**不要这样做**。在轮换工具提供之前，请把主密钥当作长期密钥保管好；如果怀疑主密钥泄露，真正需要做的是更换它所保护的那些密钥——重置商户接口密钥、到各支付机构更换通道密钥与证书、重新生成平台 RSA 密钥对、重置两步验证——因为只换主密钥并不能让已经泄露的内容重新变得安全。

保管建议：

- 生成后立刻离线备份一份（密码管理器、保险柜里的纸质件）；
- 不要写进镜像、不要提交到版本库、不要出现在工单和聊天记录里；
- 承载它的文件权限设为 600 / 640；有条件时用密钥管理服务或编排系统的 secret 机制注入环境变量。

## 10. 日常运维

**健康检查**：`server` 的业务端口上有三个端点，响应里只有 `ok` / `down` / `degraded` 这样的状态，具体原因写在日志里。对数据库与 Redis 的探测结果在进程内缓存 2 秒，同一时刻只有一个探测在进行，所以反复请求这些端点不会给数据库带来额外压力（代价是状态变化最多晚 2 秒反映出来）：

| 端点 | 含义 | 适合 |
| --- | --- | --- |
| `GET /livez` | 进程存活，能响应就返回 200（加 `?pg=1` 时同时要求 PostgreSQL 可达） | 容器 / 进程的重启判定（镜像自带的 `HEALTHCHECK` 用它） |
| `GET /readyz` | 可接收流量：PostgreSQL 必须可用；Redis 的状态在 `redis` 字段里报告，默认**不**导致 503（`GOEPAY_REDIS_REQUIRED=true` 时才会） | 负载均衡的主动健康检查（`deploy/caddy/Caddyfile` 用它） |
| `GET /healthz` | 旧端点，保留兼容：结论与 `/readyz` 相同，响应体只有 `status` | 已有的监控配置、外部的可用性探测 |

`/livez` 与 `/readyz` 是给本机的负载均衡和监控用的，**不要对公网开放**：仓库里的反向代理示例已经拦掉了它们（`deploy/caddy/Caddyfile` 对外返回 404，Caddy 自己的主动健康检查直连后端、不受影响；`deploy/nginx/goepay.conf` 只允许本机访问）。自己写反向代理配置时请照做。`/healthz` 只返回 `ok` / `unavailable`，可以留给外部探测。

Redis 是可降级的：它挂掉时下单、上游回调、商户回调投递照常进行（限流放行、锁改走数据库认领），受影响的是控制台登录、验证码等只存在 Redis 里的状态。因此不应让 Redis 故障触发负载均衡摘除整站——这正是 `/readyz` 默认不看 Redis 的原因。各功能在 Redis 故障时的行为见 [架构说明 4.8](architecture.md#48-超时与降级)。

**监控与健康检查（指标端口）**：设置 `GOEPAY_METRICS_ADDR`（例如 `127.0.0.1:9190`）后，进程在这个地址上额外提供：

- `GET /metrics`：Prometheus 文本格式的指标，包括按路由模板的 HTTP 请求数与耗时、按通道插件的上游耗时与错误数、商户回调积压（`goepay_notify_tasks_pending`、`goepay_notify_tasks_oldest_pending_seconds`）、数据库连接池、后台任务执行次数 / 耗时 / 失败次数、Redis 失败与熔断次数、按商户排队数等，完整列表见 [架构说明 4.9](architecture.md#49-可观测性)；
- `GET /livez`、`GET /readyz`：同上。`worker` 没有业务端口，它的 `/livez` 反映调度循环的心跳（30 秒不运转返回 503）。`server --with-worker` 时同样看调度器心跳。

这个端口不经过反向代理、没有任何鉴权，**只能监听本机或内网地址**，不要映射或转发到公网。生产环境（`GOEPAY_ENV=prod`）下配置为非回环地址时进程会拒绝启动；确实需要让另一台机器上的 Prometheus 抓取时，先用防火墙 / 安全组把这个端口限制到监控系统，再设置 `GOEPAY_METRICS_ALLOW_REMOTE=true`（此时启动仍会打一条警告作为提醒）。非生产环境只打警告。`server` 与 `worker` 在同一台机器上时要用不同端口（systemd 示例里分别是 9190、9191，写在各自的 unit 里而不是共用的 `goepay.env`）；Compose 部署时 `worker` 容器固定在容器内的 `127.0.0.1:9191` 上提供，供它的健康检查使用。

建议的告警：`goepay_notify_tasks_oldest_pending_seconds` 持续增长（回调投递停滞）、`goepay_redis_breaker_state` 不为 0（Redis 熔断中）、`goepay_pgxpool_acquired_conns` 长时间等于 `goepay_pgxpool_max_conns`（连接池耗尽）、`goepay_worker_job_runs_total{result="error"}` 增长、`goepay_upstream_errors_total` 突增。

**日志**：结构化日志（默认 JSON）写到标准输出，由 Docker 或 journald 收集。日志里不会出现密钥、签名串和完整的证书。常用查看方式：

```sh
docker compose logs -f app worker
journalctl -u goepay-server -u goepay-worker -f
```

**后台任务**：每个定时任务最近一次的运行时间、耗时和结果都有记录（数据库的 `jobs` 表）。回调长时间不投递、订单不自动关闭，通常是 `worker` 没有在运行。

**数据清理**：`worker` 会按「系统设置 → 数据清理」里的保留天数，定期删除过期的未支付订单、通知记录、风控事件和操作日志。已支付的订单、退款、余额流水不会被清理。删除分批进行（每批 1000 行，批间短暂停顿），单次运行删不完的留给下一轮，不会长时间占用数据库。

**常用命令**：

```sh
goepay version
goepay migrate --status
goepay admin list
goepay admin passwd --username <用户名> --generate        # 重置口令
goepay admin passwd --username <用户名> --reset-totp      # 验证器丢失时关闭两步验证
goepay admin rehash-legacy                                 # 把导入的易支付 MD5 商户口令包装为 argon2id（可重复执行）
```

Compose 部署时把 `goepay` 换成 `docker compose run --rm app`；systemd 部署时在 `/etc/goepay` 目录下执行。

**IP 归属地库**：订单的买家省份与「地区数据统计」依赖 [ip2region](https://github.com/lionsoul2014/ip2region) 的离线 xdb 数据
（IPv4 约 11 MB、IPv6 约 37 MB；数据与代码以 Apache-2.0 OR MIT 双许可证发布，版权归原作者）。数据文件不随仓库与镜像分发，按需下载：

```sh
make ipdb                                   # 下载到 ./data/；IPDB_DIR=… 改目录，IPDB_BASE=… 指向镜像或固定版本
```

- Compose：在 `deploy/` 目录下执行 `make -C .. ipdb IPDB_DIR=$PWD/data`，`deploy/data` 会以只读方式挂进容器的 `/app/data`。
- systemd：把两个文件放到例如 `/usr/local/share/goepay/`，在 `goepay.env` 里用 `GOEPAY_IP2REGION_V4` / `GOEPAY_IP2REGION_V6` 写绝对路径。

文件在进程启动时整体读入内存（约 50 MB），更新文件后重启 `server` 生效。文件缺失或损坏时只记一条日志，订单省份记为「未知」，
不影响下单与支付。只有 `server` 需要它（下单时解析）；`worker` 读不到时同样只记日志。

## 11. 上线前安全检查清单

- [ ] `GOEPAY_ENV=prod`；`GOEPAY_SITE_URL` 是 https 地址
- [ ] 主密钥是新生成的随机值，已离线备份，且与数据库备份分开保存
- [ ] `.env` / `goepay.env` 权限为 600 / 640，没有进入版本库和镜像
- [ ] PostgreSQL、Redis 没有对公网开放，都设置了强口令
- [ ] GoePay 的端口只监听本机或内网，公网流量只能经反向代理进入
- [ ] `GOEPAY_TRUSTED_PROXIES` 只包含你自己的反向代理；反向代理会覆盖客户端自带的 `X-Forwarded-For`
- [ ] 全站 HTTPS，HTTP 跳转到 HTTPS，证书会自动续期
- [ ] 所有管理员都使用强口令并开启了两步验证；没有共用账号
- [ ] 管理后台有来源 IP 限制，或者至少有登录告警（「消息通知」里订阅平台事件「安全告警」）
- [ ] 只有确实需要的管理员拥有 `merchant.security`（商户安全设置）权限
- [ ] `GOEPAY_ENABLE_MOCK_CHANNEL`、`GOEPAY_ALLOW_PRIVATE_NOTIFY` 都是 `false`
- [ ] 每个上游商户号 / 应用只接在这一套系统上；确实与别的系统并行使用时已设置「上游订单号前缀」（两套 GoePay 用不同的前缀）
- [ ] `server` 和 `worker` 都在运行，健康检查已接入监控
- [ ] 数据库有每日备份，并且实际演练过一次恢复
- [ ] 各支付机构后台的回调地址已指向新地址，并做过一笔真实的小额支付与退款
- [ ] 服务器时间已同步（NTP）。时间偏差会导致上游签名校验和两步验证失败
