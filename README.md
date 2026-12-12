<p align="center"><strong>GoePay</strong> —— 兼容易支付协议的开源聚合支付系统</p>

<p align="center">
  <a href="https://github.com/nodeloc/goepay/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/nodeloc/goepay/actions/workflows/ci.yml/badge.svg"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue.svg"></a>
</p>

<p align="center">简体中文 | <a href="README.en.md">English</a></p>

---

GoePay 是一个用 **Go + PostgreSQL + Redis** 实现的聚合支付系统。它对商户提供与易支付（epay）协议兼容的收单接口——接口地址、参数、签名算法、返回字段和回调格式都保持一致，已经对接易支付的商户可以不改代码迁移过来；平台侧则提供了管理后台、商户中心、通道插件、结算代付等完整的运营能力，并自带从易支付数据库迁移的导入器。

- **单一二进制**：前端页面与数据库迁移都内嵌在程序里，`server` / `worker` 两个角色，可同进程也可分开部署。
- **资金正确性优先**：余额只经账本变更；入账、退款、结算、代付、分账全部幂等且在事务内完成；上游结果未知时保持「处理中」由查询任务收敛，不会误判失败。
- **安全的默认值**：无默认账号与口令、敏感字段加密落库、商户回调防 SSRF、生产模式下拒绝危险配置。

## 项目状态

> [!IMPORTANT]
> **GoePay 当前版本为 [v0.1.0](https://github.com/nodeloc/goepay/releases/tag/v0.1.0)，是第一个正式版本，尚未经过大规模生产环境验证。**
>
> - **已用真实商户号验证**：支付宝（公钥模式）与微信支付 APIv2 的小额支付、回调与退款；易支付上游（`epay`）对接真实易支付站点的支付、回调、同步跳转、查单与退款。
> - **已在服务商的沙箱 / 测试模式下验证**：PayPal（沙箱）的下单、扣款、Webhook 验签、查单与退款；Stripe（测试模式）的银行卡支付、Webhook 验签、查单、关单与退款。
> - **已对接真实网关、未做链上转账**：`bepusdt` 在一套真实运行的 BEpusdt（v1.24.4）上完成下单、回调验签、查单与取消，支付成功由 BEpusdt 后台的补单功能触发，没有做真实的链上转账。
> - **只经过模拟服务器的自动化测试**：微信支付 APIv3（`wxpayn`）、支付宝与微信支付插件里的代付 / 分账 / 投诉能力，以及服务商模式与进件插件（微信支付特约商户进件、支付宝第三方应用授权）。请求签名、应答验签、回调解析都按各服务商的公开文档实现，并由测试里的「假上游」独立校验，但与真实环境之间仍可能存在差异。
> - 上线收款前，请务必在你自己的商户号上用小额订单完整走一遍支付、回调、退款（以及你会用到的代付、分账、投诉）流程。
> - 发现与真实上游行为不一致的地方，欢迎提交 Issue 或 PR（见 [CONTRIBUTING.md](CONTRIBUTING.md)）。

## 功能

### 核心

| 领域 | 内容 |
| --- | --- |
| 商户接口 | **V1**（MD5）：`/submit.php`、`/mapi.php`、`/api.php`（查询、结算记录、订单、退款）；**V2**（RSA-SHA256）：`/api/pay/submit\|create\|query\|refund\|refundquery\|close`、`/api/merchant/info\|orders`、`/api/transfer/submit\|query\|balance`。签名、返回、通知与易支付协议兼容，差异见 [api-compat.md](docs/api-compat.md) |
| 支付页面 | 收银台（未指定支付方式时由买家选择）、扫码页（服务端生成二维码 + 状态轮询）、跳转 / H5、微信内 JSAPI（公众号授权取 openid）、支付宝内 JSAPI、同步跳转与结果页、商户收款码、平台开发文档页 `/doc` |
| 通道插件 | `alipay` 支付宝、`wxpay` 微信支付 APIv2、`wxpayn` 微信支付 APIv3、`epay` 易支付上游、`paypal`、`stripe`、`bepusdt`（经 BEpusdt 收 USDT 等加密货币）；`mock` 测试通道（仅在显式开启时注册）。能力矩阵见下表 |
| 服务商模式 | 平台以服务商 / 第三方应用身份替特约商户收款：`wxpayn` 的 `sp_mode` + `sub_mchid` / `sub_appid`（partner 接口），`wxpay` 的 `sub_mch_id` / `sub_appid`，`alipay` 的商户授权令牌 `app_auth_token`；平台通道填服务商凭据，子通道只填子商户标识（见 [插件开发指南](docs/plugin-development.md)） |
| 选路 | 支付方式、通道（金额区间、可用时段、日限额、日笔数、费率、成本）、轮询组（顺序 / 权重）、商户组规则（按支付方式指定通道 / 轮询组 / 关闭，组费率） |
| 资金 | 手续费（商户承担 / 买家承担）、平台代收入余额与商户直清扣服务费、余额流水、余额充值 |
| 复式账本与总账 | 每笔资金业务在同一事务内记一张借贷平衡的记账凭证（凭证不可改删，提交时校验平衡）；每日日结与自动对账（全局借贷、商户余额与业务表一致），异常时发平台通知；管理后台「财务 / 总账」：科目余额表、记账凭证、对账记录、CSV 导出 |
| 退款 | 全额 / 部分退款，按退款单号幂等；上游结果未知时保持处理中，由查询任务收敛 |
| 结算 | 自动日结与手动申请、最低金额与手续费规则、批次、CSV 导出、驳回退回余额、调用代付通道一键打款 |
| 代付 | 商户代付接口与商户中心发起，按业务单号幂等，结果由查询任务收敛 |
| 商户回调 | outbox 模式（与入账同一事务写入），退避重试（立即 / 1 分 / 9 分 / 40 分 / 1 小时），手动重发，防 SSRF |
| 风控 | 黑名单（买家账号 / IP）、商品名违禁词、授权域名、下单与接口限速、通道限额、登录防爆破、风控事件记录 |
| 投诉 | 投诉数据模型、后台与商户中心处理界面；支付宝与微信支付 APIv3 通道的投诉定时同步、回复与完结 |
| 统计 | 仪表盘、趋势、按天 / 商户 / 通道 / 支付方式的报表与成功率；地区统计（按买家 IP 归属省份，使用 ip2region 离线库，`make ipdb` 下载）、支付用户（买家账号）统计、付款账号 / 通道 / 商户代付统计、投诉统计，均可导出 CSV；商户中心的每日交易与地区统计。聚合表增量更新，不扫订单表 |
| 管理后台 | 订单、退款、通知记录、商户、商户组、资金明细、通道、支付方式、轮询组、公众号 / 小程序、结算、代付、投诉、风控、域名审核、邀请码、公告、商户进件、总账、系统设置、管理员与权限（RBAC）、审计日志、定时任务 |
| 商户中心 | 注册（可选邀请码、邮箱 / 短信验证码）、登录（口令 / 密钥 / TOTP 两步验证）、概览、订单、退款、流水、结算、代付、投诉、API 密钥与 RSA 公钥、授权域名、充值、测试支付、收款码、进件、交易与地区统计、资料与安全 |
| 运维 | CLI（迁移、管理员、密钥生成、导入）、健康检查、结构化日志、Docker / docker compose / systemd / Caddy / Nginx 示例；界面目前只有简体中文 |

### 扩展

| 领域 | 内容 |
| --- | --- |
| 分账 | 分账接收方、按通道 / 商户的分账规则、延迟分账、结果收敛、退款前分账回退（支付宝、微信 V2/V3 通道） |
| 子通道 | 商户在平台通道下配置自有参数，按权重 / 金额区间轮用；可开启审核 |
| 商户进件 | 后台配置进件渠道（进件插件 + 服务商支付通道 + 进件费），商户在商户中心按动态表单分步填写、提交、查询进度、签约，完成后自动创建子通道；提交三态、结果未知时由任务查询收敛；证件与银行信息加密存储、接口只输出掩码。内置插件：`wxpay_sp`（微信支付特约商户进件 APIv3）、`alipay_auth`（支付宝第三方应用授权） |
| 站内转账 | 商户之间转账，双方各记流水，按单号幂等 |
| 用户组 | 用户组购买与到期回落 |
| 保证金 | 缴纳、冻结与退还，可作为收款门槛 |
| 邀请返利 | 邀请关系与返利入账 |
| 实名认证 | 商户提交资料，管理员人工审核 |
| 短信 | 阿里云、腾讯云、短信宝（可插拔），用于验证码 |
| 消息通知 | 邮件、企业微信、钉钉、Telegram、通用 Webhook；新订单、结算、余额预警、投诉等事件订阅 |
| 快捷登录 | 商户中心微信（公众号网页授权）与支付宝登录、账号绑定 |
| 导入器 | `goepay import-epay`：从易支付 MySQL 库迁移商户、密钥、余额、订单、退款、流水、通道与系统设置，单事务、可演练、附校验报告 |
| SDK | Go、PHP、Python、Node.js 商户 SDK，共用一套签名测试向量（[`sdk/`](sdk/)） |
| OpenAPI | 商户接口的 OpenAPI 3.1 描述（[docs/openapi.yaml](docs/openapi.yaml)） |

### 通道能力矩阵

| 插件 | 下单 / 回调 | 同步跳转验签 | 查单 | 关单 | 退款 | 退款查询 | 代付 | 投诉 | 分账 |
| --- | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: |
| `alipay` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `wxpay`（APIv2） | ✓ | | ✓ | ✓ | ✓ | ✓ | ✓ | | ✓ |
| `wxpayn`（APIv3） | ✓ | | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `epay` | ✓ | ✓ | ✓ | | ✓ | | | | |
| `paypal` | ✓ | ✓ | ✓ | | ✓ | ✓ | | | |
| `stripe` | ✓ | | ✓ | ✓ | ✓ | ✓ | | | |
| `bepusdt` | ✓ | | ✓ | ✓ | | | | | |
| `mock`（仅测试） | ✓ | | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |

上表中哪些能力已在真实或沙箱环境验证、哪些只经过模拟服务器测试，见[项目状态](#项目状态)。

## 架构

```mermaid
flowchart LR
    M[商户服务器] -- V1/V2 API --> S
    B[买家浏览器] -- 收银台 / 支付页 --> S
    A[管理员 / 商户] -- 管理后台 / 商户中心 --> S
    U[上游支付机构] -- 异步回调 --> S
    subgraph S[goepay server]
      GW[gateway] --- PP[paypage] --- AD[admin] --- MC[merchant]
    end
    subgraph W[goepay worker]
      J[回调投递 / 关单补单 / 退款代付分账收敛 / 结算 / 统计 / 投诉 / 消息]
    end
    S --> PG[(PostgreSQL<br/>唯一事实来源)]
    W --> PG
    S --> R[(Redis<br/>会话 / 限流 / 锁 / 失效广播)]
    W --> R
    W -- 商户回调（防 SSRF） --> M
    S -- 下单 / 退款等 --> U
    W -- 查询 / 代付 / 分账 --> U
```

分层为 `api/*`（HTTP 适配）→ `service/*`（业务规则与事务）→ `store`（SQL）/ `channel`（上游插件）/ `cache`。详细说明见 [docs/architecture.md](docs/architecture.md)。

在开发机上的一次压测（16 核，PostgreSQL 与 Redis 同机，`mock` 通道，只作量级参考）中，V1 `/mapi.php` 下单在 64 并发下约 7,300 单/秒（p99 13 ms）；同一商户的「下单 + 入账 + 登记回调」全流程约 180 笔/秒，瓶颈是该商户余额行的串行更新，不同商户之间并行。测试条件与完整数据见 [architecture.md 6.1](docs/architecture.md#61-本机压测参考)。

## 快速开始

### 方式一：Docker Compose

需要 Docker 与 Docker Compose v2。这份 compose 以生产模式运行，适合放在一台带 HTTPS 反向代理的服务器上：

```sh
cd deploy
cp .env.example .env && chmod 600 .env
# 编辑 .env：填写 GOEPAY_MASTER_KEY（openssl rand -base64 32）、GOEPAY_SITE_URL、POSTGRES_PASSWORD、REDIS_PASSWORD

docker compose build                                                # 或使用发布的镜像，见下方说明
docker compose up -d postgres redis
docker compose run --rm app migrate                                 # 建表
docker compose run --rm app admin create --username admin --super   # 创建第一个管理员（没有默认账号）
docker compose up -d
```

不想在本机构建时，可以直接用发布的镜像：把 `.env` 里的 `GOEPAY_IMAGE` 改为 `ghcr.io/nodeloc/goepay:<版本号>`（版本号见 [Releases](https://github.com/nodeloc/goepay/releases)），再用 `docker compose pull` 代替 `docker compose build`。

`app` 默认只监听宿主机的 `127.0.0.1:8190`，请在前面配置 HTTPS 反向代理（示例见 `deploy/caddy/`、`deploy/nginx/`）。完整步骤、备份、升级与上线检查清单见 [部署指南](docs/deployment.md)。

### 方式二：从源码运行（开发）

需要 Go（版本见 `go.mod`）、Docker（用于本地 PostgreSQL 与 Redis），构建前端还需要 Node.js 22.12+ 与 pnpm。

```sh
make dev-up                                   # 启动本地 PostgreSQL（127.0.0.1:5546）与 Redis（127.0.0.1:6391）
cp .env.example .env                          # 默认 GOEPAY_ENV=dev、站点 http://127.0.0.1:8190/，连 make dev-up 的本地库；仅用于开发
# 生成主密钥并写入 .env（替换掉示例里空的 GOEPAY_MASTER_KEY= 那一行）
sed -i "s|^GOEPAY_MASTER_KEY=.*|$(go run ./cmd/goepay keygen 2>/dev/null)|" .env
# 想不接真实上游体验完整流程：在 .env 里设 GOEPAY_ENABLE_MOCK_CHANNEL=true（仅限开发）

make migrate                                  # 建表
go run ./cmd/goepay admin create --username admin --super
make run                                      # HTTP 服务 + 后台任务，默认 http://127.0.0.1:8190/
```

- 管理后台：`http://127.0.0.1:8190/admin/`；商户中心：`http://127.0.0.1:8190/merchant/`；开发文档：`http://127.0.0.1:8190/doc`。
- 前端没有构建时，后台页面是一个占位页。构建前端：`cd web && pnpm install && pnpm build`，然后重新编译 / 运行 Go 程序（产物会内嵌进二进制）。前端开发时可用 `pnpm dev:admin` / `pnpm dev:merchant` 启动带热更新的开发服务器（API 代理到 8190），或用 `pnpm mock:admin` / `pnpm mock:merchant` 在没有后端的情况下预览界面。
- 已有自己的 PostgreSQL / Redis 时，改 `.env` 里的 `GOEPAY_DATABASE_URL`、`GOEPAY_REDIS_URL` 即可；8190 端口被占用时同时改 `GOEPAY_HTTP_ADDR` 与 `GOEPAY_SITE_URL`。
- 根目录的 `.env.example` 只面向本地开发。生产部署请用 `deploy/.env.example`（Docker Compose），或按[部署指南](docs/deployment.md)把 `GOEPAY_ENV` 改为 `prod`、站点地址改为 https（`prod` 下 http 站点地址会拒绝启动）。
- `make help` 列出全部开发命令；运行测试见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 从易支付迁移

GoePay 自带导入器，可以把正在运行的易支付站点（MySQL / MariaDB）的商户、密钥、余额、订单、退款、流水、通道和系统设置迁移过来，并沿用原有的平台 RSA 密钥对，商户的对接代码、商户号与密钥都不需要修改：

```sh
goepay import-epay --mysql 'user:pass@tcp(127.0.0.1:3306)/epay' --dry-run   # 先演练，查看校验报告
```

迁移步骤、字段对应关系、切换与回滚建议见 [从易支付迁移](docs/migration-from-epay.md)；商户侧需要自查的协议差异见 [协议兼容性说明](docs/api-compat.md)。

## 文档

| 文档 | 内容 |
| --- | --- |
| [docs/deployment.md](docs/deployment.md) | 部署指南：Docker Compose、systemd、反向代理、备份、升级、主密钥、上线检查清单 |
| [docs/migration-from-epay.md](docs/migration-from-epay.md) | 从易支付迁移：导入器、字段对应、切换上线 |
| [docs/api-compat.md](docs/api-compat.md) | 与易支付协议的兼容性与有意差异，商户迁移自查清单 |
| [docs/openapi.yaml](docs/openapi.yaml) | 商户接口 OpenAPI 3.1 描述 |
| [docs/CONSOLE_API_ADMIN.md](docs/CONSOLE_API_ADMIN.md) | 管理后台 JSON API |
| [docs/CONSOLE_API_MERCHANT.md](docs/CONSOLE_API_MERCHANT.md) | 商户中心 JSON API |
| [docs/plugin-development.md](docs/plugin-development.md) | 通道插件开发指南 |
| [docs/architecture.md](docs/architecture.md) | 架构、数据模型、关键流程、安全与性能设计 |
| [docs/roadmap.md](docs/roadmap.md) | 路线图、暂不实现的功能与已知限制 |
| [sdk/](sdk/) | 商户 SDK：[Go](sdk/go/README.md)、[PHP](sdk/php/README.md)、[Python](sdk/python/README.md)、[Node.js](sdk/node/README.md) |
| [CHANGELOG.md](CHANGELOG.md) | 版本变更记录 |

## 参与贡献

欢迎提交 Issue 与 Pull Request。开发环境、代码规范、测试要求与提交约定见 [CONTRIBUTING.md](CONTRIBUTING.md)；参与社区请遵守 [行为准则](CODE_OF_CONDUCT.md)。

## 安全

请不要在公开 Issue 中报告安全漏洞，报告方式见 [SECURITY.md](SECURITY.md)。部署前请阅读 [部署指南的上线前安全检查清单](docs/deployment.md#11-上线前安全检查清单)。

## 许可证

GoePay 以 [Apache License 2.0](LICENSE) 发布，另见 [NOTICE](NOTICE)。二进制与镜像中包含的第三方组件及其许可证（含 MPL-2.0 组件的源码获取说明）见 [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)。

「易支付」等名称仅用于说明协议兼容性。GoePay 是独立实现，与易支付及文中提到的各支付服务商均无关联。
