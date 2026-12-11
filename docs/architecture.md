# GoePay 架构说明

本文介绍 GoePay 的整体结构、数据模型要点、关键业务流程，以及安全与性能方面的设计。它面向想要理解、部署评估或参与开发 GoePay 的读者；接口逐字段的说明见 [openapi.yaml](openapi.yaml) 与 [CONSOLE_API_ADMIN.md](CONSOLE_API_ADMIN.md)、[CONSOLE_API_MERCHANT.md](CONSOLE_API_MERCHANT.md)。

> 第 4 节各小节的编号（4.1–4.6）在源码注释里被引用，修改本文时请保持编号稳定。

## 目录

1. [总体结构](#1-总体结构)
2. [分层与目录](#2-分层与目录)
3. [数据模型要点](#3-数据模型要点)
4. [关键流程](#4-关键流程)
5. [安全设计](#5-安全设计)
6. [性能设计](#6-性能设计)
7. [接口约定](#7-接口约定)
8. [扩展点](#8-扩展点)

---

## 1. 总体结构

```
                     ┌──────────────── goepay server ────────────────┐
  商户服务器 ──API──▶ │ gateway   V1/V2 商户接口、上游异步回调          │
  买家浏览器 ───────▶ │ paypage   收银台、扫码页、JSAPI 页、结果页、/doc │──▶ PostgreSQL（唯一事实来源）
  管理员 ──────────▶ │ admin     /admin/api + 内嵌管理后台 SPA         │
  商户 ────────────▶ │ merchant  /merchant/api + 内嵌商户中心 SPA      │──▶ Redis（会话 / 限流 / 锁 / 计数 / 失效广播）
                     └────────────────────────────────────────────────┘
                     ┌──────────────── goepay worker ────────────────┐──▶ 商户 notify_url（防 SSRF 客户端）
                     │ 回调投递、订单关闭与补单、退款/代付/分账收敛、   │──▶ 上游支付机构
                     │ 自动结算、统计、投诉同步、消息投递、数据清理    │
                     └────────────────────────────────────────────────┘
```

- **单一二进制**。前端构建产物与数据库迁移脚本都内嵌在程序里。子命令：`server`（`--with-worker` 可在同一进程内运行后台任务）、`worker`、`migrate`、`admin`、`keygen`、`import-epay`、`version`。
- **PostgreSQL 是唯一事实来源**。Redis 只承载会话、限流计数、任务互斥锁、日限额计数与缓存失效广播；Redis 数据丢失不影响资金正确性（后果是会话失效、限流计数归零，后台任务靠 PostgreSQL 轮询兜底）。
- **`server` 无本地状态**，可以横向扩展多个实例；`worker` 也可以运行多个实例，任务之间通过 Redis 锁与数据库行锁互斥。
- 进程不向本地磁盘写文件，可在只读根文件系统中运行；日志为 `log/slog` 结构化日志，输出到标准输出。

## 2. 分层与目录

依赖只能自上而下：

```
api/*  （HTTP 适配：解析参数、鉴权、序列化）
  └─▶ service/*  （业务规则与事务）
        └─▶ store（SQL） / channel（上游） / cache（Redis）
```

- handler 里不写 SQL、不写业务规则；`store` 里不写业务规则；通道插件不访问数据库。
- 所有余额变更只能经过 `service/ledger`（见 [3](#3-数据模型要点)）。

| 目录 | 职责 |
| --- | --- |
| `cmd/goepay` | 入口、子命令、路由装配 |
| `internal/config` | 环境变量配置（`GOEPAY_*`）与 `.env` 读取、启动时校验 |
| `internal/app` | 依赖装配：连接池、缓存、全部 service；server 与 worker 共用 |
| `internal/db` | pgxpool、事务助手、内嵌迁移的执行器 |
| `internal/cache` | Redis 封装：分布式锁、限流、计数器、Pub/Sub 失效广播；短超时与熔断（见 4.8） |
| `internal/localcache` | 进程内整表快照：过期后后台刷新、版本号防旧数据回写（见 4.7） |
| `internal/metrics`、`internal/logctx` | 轻量 Prometheus 指标（文本格式）；把 request_id / trade_no / merchant_id 注入日志的 slog 包装（见 4.9） |
| `internal/secret` | AES-256-GCM 字段加密（`enc:v1:` 前缀）与用途隔离的 HMAC |
| `internal/money` | 金额（分）与费率（万分比）的定点运算 |
| `internal/geoip` | 离线 IP 归属地查询（自带 ip2region xdb 读取器，IPv4 / IPv6），把下单 IP 映射为 GB/T 2260 省份代码 |
| `internal/sign` | MD5 / RSA-SHA256 签名、验签、待签名串 |
| `internal/idgen` | 平台订单号、退款单号、业务单号生成。发给上游的商户订单号可以另带前缀（系统设置 `upstream_trade_no_prefix`），见 4.1 的「上游订单号」 |
| `internal/model` | 领域结构体、状态枚举、业务错误、权限点 |
| `internal/store` | 全部 SQL，按表分文件；接受连接池或事务 |
| `internal/httpx` | 中间件（请求 ID、恢复、访问日志、限流、真实 IP、安全头、请求体上限）、响应助手、防 SSRF 的 HTTP 客户端 |
| `internal/channel` | 通道插件接口与注册表；`alipay`、`wxpay`（APIv2）、`wxpayn`（APIv3）、`epay`、`paypal`、`stripe`、`mock`；公共工具 `chutil` |
| `internal/applyment` | 进件插件接口、注册表与动态表单（schema、校验、脱敏、GB/T 2260 省市）；`wxpaysp`（微信支付特约商户进件）、`alipayauth`（支付宝第三方应用授权）、`mock`；签名、验签与加密复用 `channel/wxpayn`、`channel/alipay` 导出的 `API`（`extapi.go`） |
| `internal/service/*` | `trade`（下单、选路、入账、退款、关单、补单、商户回调）、`payout`（结算、代付）、`risk`、`stats`、`complaint`、`account`（商户注册、资料、密钥、域名）、`auth`（口令、会话、TOTP、CSRF、审计）、`sysconf`、`ledger`、`subchannel`、`profitshare`、`growth`（站内转账、用户组、保证金、邀请返利、实名审核）、`notice`（消息通知）、`smssend`、`oauthlogin`、`applyment`（商户进件） |
| `internal/api/*` | `gateway`（商户接口与上游回调）、`paypage`（买家页面，`html/template`）、`admin`、`merchant` |
| `internal/worker` | 任务调度器与各后台任务 |
| `internal/importer` | 从易支付 MySQL 库导入 |
| `internal/sms`、`internal/wechat` | 短信服务商适配、微信公众号接口 |
| `internal/webui` | 内嵌前端产物（`dist/admin`、`dist/merchant`），带 SPA 回退与缓存策略 |
| `internal/testutil` | 测试助手：每个测试独立 PG schema、miniredis、模拟商户服务器 |
| `migrations/` | SQL 迁移，只追加不修改。默认每个文件在一个事务里执行（`SET LOCAL lock_timeout`，默认 5 秒）；首行为 `-- goepay:no-transaction` 的文件逐条语句、不包事务执行，用于 `CREATE INDEX CONCURRENTLY` 等在线 DDL（语句须可重复执行，见 `internal/db/migrate.go`） |
| `web/` | pnpm workspace：`packages/ui`（共享组件与设计系统）、`apps/admin`、`apps/merchant`（React + TypeScript + Vite） |
| `sdk/` | 商户 SDK：Go、PHP、Python、Node.js，以及共用的签名测试向量 |
| `deploy/` | docker compose、systemd、Caddy / Nginx 示例 |

技术选型：Go（`net/http` + chi）、pgx（手写 SQL，不用 ORM）、go-redis、argon2id、TOTP、服务端生成二维码（支付页不依赖外部 CDN）；前端 React + TanStack Query，样式来自自有设计系统，不引入重型 UI 库。依赖从严，能用标准库的不引入第三方。

## 3. 数据模型要点

权威定义见 `migrations/` 下的 SQL 文件（`0001_init.sql` 为核心表，后续文件为分账、商户增值、消息等扩展）。

- **金额与费率**：金额一律 `BIGINT`，单位为分；费率一律 `INT`，单位为万分比（`9850` = 98.50%）。程序内用 `money.Amount` / `money.BP` 定点运算，禁止浮点；对外 JSON 和表单使用元字符串（`"12.30"`）与百分比字符串。
- **余额与账本**：`merchants.balance` 只能经 `ledger.Change` 修改——事务内用一条带条件的 `UPDATE merchants SET balance = balance + Δ … RETURNING` 锁住商户行、校验余额并更新（行锁持有到事务结束），同时写入一条带变更前后余额的 `balance_records`，并在同一事务内记一张复式记账凭证（见 [3.1](#31-复式账本)）。代码里任何其它 `UPDATE merchants SET balance` 都视为缺陷。
- **订单状态**：`0` 未支付、`1` 已支付、`2` 已退款（含部分退款，看 `refunded` 列）、`3` 已冻结。订单关闭用 `closed_at` 表达，对外仍显示为未支付，与易支付协议一致。
- **幂等键**（数据库唯一约束兜底）：订单 `(merchant_id, out_trade_no)`；退款 `(merchant_id, out_refund_no)`；代付 `(merchant_id, out_biz_no)`。同一商户重复提交同一 `out_trade_no`：未支付且参数一致时复用原订单，已支付则拒绝，参数不同也拒绝。
- **上游订单号**（`0014_order_upstream_no.sql`）：`orders.upstream_no` 是这笔订单发给上游通道的商户订单号，下单时按系统设置
  `upstream_trade_no_prefix`（只有超级管理员可改）写成「前缀 + 平台订单号」，之后不再变化；为空表示就是平台订单号（未设置前缀时创建的订单、从易支付导入的订单）。
  `model.Order.UpstreamTradeNo()` 给出实际使用的单号。平台订单号与易支付系的其它系统格式相同，前缀让本系统的订单在上游自成一个命名空间，
  避免同一个上游账户被另一套系统共用时因订单号重合而把对方的已付款订单记到自己的订单上。把订单交给插件的唯一入口
  （`service/trade` 与 `service/profitshare` 各自的 `channelOrder`）填的是上游订单号，所以插件的下单、查单、关单、退款、付款码撤销、分账用的都是它；
  上游报文里的商户订单号一律与它比对（`HandleUpstreamNotify`、同步跳转确认），按通道的 Webhook 与投诉同步用 `store.OrderGetByUpstreamNo`
  反查（按可能的前缀长度枚举候选平台订单号走主键，再精确比对上游订单号，不需要额外索引）。商户接口、商户回调、收银台地址与商户中心始终使用平台订单号。
- **敏感字段密文存储**：商户 API 密钥、通道参数、TOTP 密钥、公众号 AppSecret、子通道参数、消息渠道凭据，以及系统配置中标记为机密的项（平台 RSA 私钥、SMTP 口令等），均由主密钥 `GOEPAY_MASTER_KEY` 以 AES-256-GCM 加密后落库。`store` 只存取密文原值，加解密统一在 service 层完成。
- **商户进件**（`0008_applyments.sql`）：`apply_channels`（进件渠道：进件插件 + 关联的服务商支付通道 + 进件费，参数密文）、`apply_merchants`（进件申请：表单数据整体密文存于 `info`，非敏感的上游信息在 `ext`；`submitting` 标记提交结果未知）、`apply_files`（材料，二进制 AES-GCM 密文，≤ 5MB）、`mch_risks`（上游推送的商户管控记录，原文密文）。状态机：草稿 0 → 审核中 1 → 待账户验证 2 → 待签约 3 → 已完成 4，驳回 5 可修改重提，后台可取消 6 / 冻结 7。提交遵循与退款相同的三态约定：上游明确拒绝时回到原状态并退回本次扣的进件费，结果未知时保持「提交中」、禁止重提，由 `applyment_refresh` 以平台申请单号（即上游的业务申请编号）查询收敛。进件完成后经 `service/subchannel` 以插件返回的子商户参数（`sub_mchid`、`app_auth_token`）自动创建子通道。
- **业务日**：订单的 `trade_date`、统计表的日期、通道日限额的计数键，一律按 Asia/Shanghai 计算，由应用显式写入，不依赖数据库默认时区。
- **统计聚合表**：`stats_daily`（日 × 商户 × 通道 × 支付方式）与 `stats_region_daily`（日 × 商户 × 省份）在入账、退款时于同一事务内增量更新，仪表盘和报表只读聚合表，不扫描订单表。两张表由同一条语句（两个数据修改 CTE，外层 `SELECT 1`）按固定顺序 `stats_daily → stats_region_daily` 加行锁，与校准合并差额的顺序一致，避免死锁；下单数（`order_count`）由 `stats_rollup` 只增不减地补齐。
  **校准**（`stats_rollup` 每天校准昨日、`POST /stats/recalc` 手动重算）不加表锁：先在 REPEATABLE READ 只读快照里同时读订单 / 退款事实与聚合表现值，算出差额（入账在同一事务内既改订单又累加统计，快照里两边一致，差额即真实偏差）；再用一个很短的事务只把有差额的行以「现值 + 差额」合并。快照之后提交的入账照常累加，不会被覆盖或重复计入；同一时刻只有一个校准在跑（advisory lock）。
- **买家省份**：下单时用 `internal/geoip` 解析买家 IP，写入 `orders.province`（GB/T 2260 两位代码，71 台湾、81 香港、82 澳门，0 = 未知，与易支付导入数据的口径一致）。IP 库是 ip2region 的 xdb 文件（`make ipdb` 下载，不进仓库），整文件读入内存、只读并发查询；文件缺失时只记一条日志，省份一律为 0，不影响下单。支付用户、代付、投诉统计直接聚合明细表，但都限定时间跨度并命中 `0009_stats_region.sql` 建的索引。

### 3.1 复式账本

`merchants.balance` 与 `balance_records` 回答「商户有多少钱」，复式账本回答「平台的每一分钱在哪里」：每笔资金业务在同一事务内记一张借贷平衡的记账凭证，平台自身的收入、在途款、通道待清算款都有科目，任何一天都能出科目余额表并与业务表核对。表结构见 `migrations/0007_ledger_journal.sql`。

**表**

| 表 | 作用 |
| --- | --- |
| `ledger_accounts` | 科目。平台科目由迁移预置；商户、通道明细科目首次用到时自动建立。只能新增，不能删除、改代码 |
| `journal_entries` | 记账凭证：凭证号 `J` + 业务日 + 序号、业务日、业务类型、业务单号、主要商户、金额（借方合计）、摘要、冲销的原凭证 |
| `journal_lines` | 分录：科目 + 借方或贷方金额（二者恰有一个大于 0） |
| `balance_records.entry_id` | 余额流水所属的凭证（账本启用前的历史流水为空） |
| `ledger_daily` / `ledger_rollups` | 日结：每个业务日 × 科目的借贷发生额，以及已日结的业务日 |
| `ledger_checks` | 对账记录：结果、全局借贷合计、发现的问题、本次逐条核对到的凭证 / 流水水位 |
| `balance_adjust_requests` | 后台调账的幂等键（`request_id` 主键），与调账在同一事务内写入，重复请求返回首次的流水 |

**数据库兜底**：凭证与分录不可修改、删除、清空（`BEFORE UPDATE / DELETE / TRUNCATE` 触发器）；科目不可删除、不可改代码。凭证上挂 `DEFERRABLE INITIALLY DEFERRED` 约束触发器，提交时校验该凭证至少两行、借方合计 = 贷方合计 = 凭证金额——没有分录或借贷不平的凭证无法提交；分录上挂语句级触发器（`REFERENCING NEW TABLE`），每条写入分录的语句结束时校验所涉及的凭证存在且平衡——往旧凭证上追加分录、分录指向不存在的凭证都会失败（因此一张凭证的全部分录须由同一条语句写入）。Go 侧（`ledger.Post` / `ChangeMany`）在写入前做同样的校验，并拒绝在 `Post` 里直接动商户可用余额科目。改错了账只能记一张反向的冲销凭证（`reversal_of` 指向原凭证）。

**科目表**（负债、收入、权益类贷方为正常余额；资产、费用类借方为正常余额）

| 代码 | 名称 | 类型 | 余额含义（对账口径） |
| --- | --- | --- | --- |
| `M:{id}:AVAIL` | 商户可用余额 | 负债 | = `merchants.balance` |
| `M:{id}:DEPOSIT` | 商户保证金 | 负债 | = `merchant_deposits.balance` |
| `M:{id}:FROZEN` | 商户冻结订单款 | 负债 | = Σ 冻结订单 max(商户应得 − 已退, 0) |
| `CH:{id}:CLEARING` | 通道待清算 | 资产 | 平台代收通道收到、尚未清算出来的钱（与上游对账单核对） |
| `PAYOUT:SETTLE` | 结算在途 | 负债 | = Σ 待结算 / 处理中结算单金额 |
| `PAYOUT:TRANSFER` | 代付在途 | 负债 | = Σ 处理中的商户代付单扣款额 |
| `PS:PAYABLE` | 分账待付 | 负债 | ≈ Σ 分账单预扣（人工待重新分账的款项会造成差额，对账只提示） |
| `BANK:OUT` | 平台出款账户 | 资产 | 线下打款（标记结算完成）的出款 |
| `INC:ORDER_FEE` | 订单手续费收入 | 收入 | |
| `INC:SETTLE_FEE` | 结算手续费收入 | 收入 | |
| `INC:TRANSFER_FEE` | 代付与转账手续费收入 | 收入 | |
| `INC:SERVICE` | 服务收入 | 收入 | 用户组购买、进件费 |
| `INC:PENALTY` | 保证金罚没收入 | 收入 | |
| `EXP:INVITE` | 邀请返利支出 | 费用 | |
| `EXP:ADJUST` | 后台调账 | 费用 | 加款记借方，扣款记贷方 |
| `EXP:PROFIT_SHARE` | 平台承担的分账 | 费用 | |
| `EXP:PAYOUT` | 后台发起的代付支出 | 费用 | 平台出资、不经商户余额的代付 |
| `EQ:OPENING` | 期初余额 | 权益 | 账本启用前（或易支付导入时）已有的余额 |
| `SUS:UNMAPPED` | 待查明款项 | 资产 | 应始终为 0；不为 0 说明有业务类型没有映射科目 |

**分录表**（「商户」指商户可用余额 `M:{id}:AVAIL`；括号内为凭证的业务类型）

| 业务 | 分录 |
| --- | --- |
| 平台代收订单入账（`order_income`） | 借 通道待清算 实付 / 贷 商户 商户应得 / 贷 订单手续费收入 实付 − 商户应得 |
| 余额充值订单（`recharge`） | 同上 |
| 商户直清订单（`order_fee`） | 借 商户 服务费 / 贷 订单手续费收入 服务费（货款不经平台） |
| 退款（`refund`，退款单生成时） | 借 商户 扣款额 / 借 订单手续费收入 退款额 − 扣款额 / 贷 通道待清算 退款额 |
| 冻结订单退款（`refund`） | 借 冻结款 x / 借 订单手续费收入 退款额 − x / 贷 通道待清算 退款额；x 为冻结款余额 max(商户应得 − 已退, 0) 的减少额 |
| 直清订单退款 | 不记账（钱从商户自己的账户退出）；全额退款退回服务费时：借 订单手续费收入 / 贷 商户（`refund_fee_return`） |
| 退款失败补偿（`refund`） | 与生成时方向相反，`reversal_of` 指向原凭证 |
| 冻结 / 解冻（`order_freeze` / `order_unfreeze`） | 借 商户 / 贷 冻结款；解冻反向 |
| 申请结算 / 自动结算（`settle`） | 借 商户 / 贷 结算在途 |
| 驳回结算（`settle_return`） | 借 结算在途 / 贷 商户 |
| 结算线下打款完成（`settle_done`） | 借 结算在途 金额 / 贷 平台出款账户 实际到账 / 贷 结算手续费收入 手续费 |
| 结算经代付通道打款成功（`settle_done`） | 借 结算在途 金额 / 贷 通道待清算（代付通道）实际到账 / 贷 结算手续费收入 手续费 |
| 商户代付（`transfer`） / 失败退回（`transfer_return`） | 借 商户 / 贷 代付在途；退回反向 |
| 商户代付成功（`transfer_done`） | 借 代付在途 扣款额 / 贷 通道待清算 金额 / 贷 代付与转账手续费收入 扣款额 − 金额 |
| 后台代付成功（`transfer_done`） | 借 后台代付支出 / 贷 通道待清算 |
| 站内转账（`inner_transfer_out`，一张凭证） | 借 转出商户 金额 + 手续费 / 贷 转入商户 金额 / 贷 代付与转账手续费收入 手续费 |
| 后台调账（`adjust`） | 加款：借 后台调账 / 贷 商户；扣款反向 |
| 购买用户组（`group_buy`）、进件费（`apply_fee`） | 借 商户 / 贷 服务收入；退回（`apply_fee_return`）反向 |
| 缴纳保证金（`deposit_in`） / 退还或抵扣（`deposit_out`） | 借 商户 / 贷 保证金；退还反向 |
| 保证金扣罚（`deposit_fine`） | 借 保证金 / 贷 保证金罚没收入 |
| 邀请返利（`invite_rebate`） / 冲回（`invite_reverse`） | 借 邀请返利支出 / 贷 商户；冲回反向 |
| 分账预扣（`profit_share`） / 退回（`profit_share_return`） | 借 商户 / 贷 分账待付；退回反向 |
| 分账成功（`ps_shared`） | 借 分账待付 商户承担部分 / 借 平台承担的分账 平台承担部分 / 贷 通道待清算 分出总额（直清通道不记） |
| 分账回退成功 | 商户承担：借 通道待清算 / 贷 商户（`profit_share_return`）；平台承担：借 通道待清算 / 贷 平台承担的分账（`ps_returned`）；直清不记 |
| 退款未完成、冲回分账回退（`profit_share`） | 借 商户 商户承担部分 / 借 平台承担的分账 平台承担部分 / 贷 分账待付 合计（待人工重新分给接收方） |
| 期初（`opening`，迁移与导入时） | 每个商户一张：贷 商户 / 贷 保证金 / 贷 冻结款……，借（或贷）期初余额 轧平；平台在途科目另记一张 |

`ledger.Change` 不给 `Lines` 时按业务类型取默认对方科目（`ledger.CounterAccount`）；订单入账、充值、退款、站内转账等多行分录的业务在调用点给出完整分录；没有映射的业务类型记入「待查明款项」，由对账报出。

**期初**：迁移 `0007` 末尾调用 `ledger_sync_opening`，为账本启用前已有的余额补记期初凭证——之后全局借贷平衡，且每个商户 `AVAIL` = `merchants.balance`、`DEPOSIT` = 保证金余额、`FROZEN` = 冻结订单款，在途科目与业务单据一致。`import-epay` 导入结束前同样调用一次（只补差额，可重复执行）。

**热点与性能**：凭证、分录与余额流水由一条语句（数据修改 CTE）写入，不增加数据库往返；平台科目（通道待清算、手续费收入）**不保存余额、不加行锁**，余额一律由分录汇总，因此并发入账不会在平台科目上排队；分录表不对科目表、凭证表建外键（科目行是热点，外键检查会加 `FOR KEY SHARE` 锁；凭证存在性由上面的触发器保证），分录的平衡校验每笔只有一次语句级调用和一次提交时调用。锁商户行与改余额合并为一条 `UPDATE … RETURNING`，抵掉了记凭证的开销：入账事务的数据库往返反而比启用账本前少一次。科目 id 在进程内缓存。

**日结与余额**：`ledger_rollup` 任务（每 10 分钟检查，业务日结束 10 分钟后执行）把已结束的业务日按科目汇总进 `ledger_daily`，从上次日结到的那天起重算（兜住跨零点提交的事务）。科目余额 = 日结到 W 日的 `ledger_daily` + W 之后的分录，所以日结必须连续；后台可以「重新日结」一段已结束的日期。科目余额表（期初、本期借贷、期末）与凭证查询都只读这些表。

**对账**（`ledger_verify` 任务每天一次，后台可手动触发）：在可重复读的只读快照里检查①全部分录借贷相等；②上次对账之后的每张凭证平衡、分录引用的科目存在；③每个商户的可用余额、保证金、冻结款与业务表一致，在途科目与结算单、代付单一致（分账待付只提示）；④上次对账之后的余额流水首尾衔接、末条等于当前余额；⑤最近 3 个已日结业务日的日结发生额与分录重算一致；⑥待查明款项为 0。结果写入 `ledger_checks`；不通过时发平台通知「账本对账异常」（`admin_ledger`），任务记为失败。

②④是增量核对，水位（`ledger_checks.last_entry_id` / `last_record_id`）**不按快照里的最大 id 推进**：id 在事务里取号、提交时才可见，取号早的事务可能比取号晚的后提交，按最大 id 推进会让晚提交的低 id 永远漏检。水位只推进到「创建时间早于 当前 − 10 分钟 的最大 id」（`ledger.ReconcileSettle`，`store.LedgerSafeMark`）：写账事务的时长远小于 5 分钟，所以比这个 id 小的行都已提交或回滚；最近 10 分钟的数据留给下一次对账。

## 4. 关键流程

### 4.1 下单与选路

1. **验签**。按 `sign_type` 选择 MD5 或 RSA（SHA256withRSA）。待签名串：去掉 `sign`、`sign_type` 和空值，按参数名 ASCII 升序，`k=v` 以 `&` 连接，值不做 URL 编码。RSA 请求必须带 `timestamp`，与服务器时间相差不超过 300 秒。签名比较为常数时间。设置为「仅 RSA」的商户拒绝 MD5 请求。
2. **校验**。商户状态与收款开关、金额范围（商户级、通道级）、`notify_url` / `return_url` 必须是 http(s)、商品名违禁词、授权域名（开启时）、买家 IP 黑名单、下单限速。
3. **选路**。先看商户所在商户组对该支付方式的规则（关闭 / 自动 / 指定通道 / 轮询组），再过滤掉不可用的通道（停用、金额区间、可用时段、日限额、日笔数）。自动模式在可用通道中随机选择；轮询组按顺序或权重。日限额与日笔数用 Redis 计数（键带日期），支付成功后累加。商户在该通道下配置了已启用的子通道时，按权重与金额区间选择子通道，并用子通道参数覆盖平台通道的同名参数。能覆盖哪些参数取决于通道的资金模式：商户直清通道的子通道可以覆盖插件标了 `Sub` 的全部参数（商户自己的商户号、密钥、证书）；平台代收通道的钱记在平台余额上，回调与查单必须用平台自己的凭证验证，所以它的子通道只能覆盖标了 `SubIdent` 的标识类参数（子商户号、授权令牌），保存时拒绝其它键，载入路由快照时再检查一次——覆盖了凭证的子通道整条忽略并告警，已经落在它上面的平台代收订单取不到通道参数。服务商模式（平台以服务商 / 第三方应用身份替特约商户收款）就建立在这上面：平台通道填服务商凭据，子通道只填子商户标识（`sub_mchid`、`sub_mch_id`、`app_auth_token` 等，见插件开发指南 3.4），插件据此改走 partner 接口或带上授权令牌。
4. **计费**。费率取商户组规则费率，没有则取通道费率。商户承担手续费时：实付 = 订单金额，商户应得 = 金额 × 费率；买家承担时：实付 = 金额 ÷ 费率，商户应得 = 金额。平台利润 = 实付 − 商户应得 − 实付 × 通道成本费率。全部为定点运算。
5. **发起支付**。订单落库后调用通道插件的 `Submit`，把结果映射为协议要求的形状：V1 `mapi.php` 的 `payurl` / `qrcode` / `urlscheme`，V2 `create` 的 `pay_type` / `pay_info`；页面跳转类接口渲染平台支付页（扫码页带状态轮询）。未指定支付方式时进入收银台，由买家选择后再选路；选路结果以乐观并发写入（条件是订单当前的支付方式与通道仍为读到的值），并发选择时只有一个请求能写入，其余请求同一支付方式时沿用已选定的通道、不同支付方式时报错让收银台刷新——避免先发出的上游下单与订单记录的通道不一致。微信内 JSAPI 支付先经公众号网页授权取得 openid。外币通道在下单时报告外币报价（币种、外币金额、汇率），存进订单 `ext.fx`。

### 4.2 支付成功入账（资金核心，必须幂等）

在**单个事务**内完成：

1. `UPDATE orders SET status=1, … WHERE trade_no=$1 AND status=0 RETURNING …`——这是幂等闸门，0 行表示已处理过，直接按成功返回。
2. 核对上游实付金额：上游提供了人民币金额时必须等于订单实付；订单记录了外币报价时，上游回报的币种与外币金额必须与之完全一致；插件声明了「总能给出金额」（`Info.ReportsAmount`）却没有可核对的金额也视为不一致。不一致时记录风控事件并拒绝入账。
3. `ledger.Change` 记账：平台代收通道记「订单收入 +商户应得」；商户直清通道记「订单服务费 −(实付 − 商户应得)」；充值订单记「余额充值」。同时记一张复式凭证（平台代收：借 通道待清算 实付 / 贷 商户 商户应得 / 贷 订单手续费收入；直清：借 商户 / 贷 订单手续费收入，见 3.1）。分账、邀请返利等扩展在同一事务内通过钩子挂接。
4. 更新 `stats_daily`，插入商户回调任务 `notify_tasks`（没有 `notify_url` 的充值、测试订单不插）。

事务提交后：Redis 累加通道日计数，发布唤醒消息让 worker 立即投递回调。上游异步通知、同步跳转、主动查单补单、后台手动补单最终都走这一个入口，重复调用只会有一次生效。

上游异步通知有两个入口：`/pay/notify/{trade_no}`（下单时随请求交给上游，路径里是平台订单号，插件验签后报文里的商户订单号必须等于这笔订单的上游订单号）；`/pay/notify/ch/{channel_id}`（Stripe、PayPal 这类只能登记固定 Webhook 地址的上游，按该通道参数验签，报文里的商户订单号按上游订单号反查订单，并核对订单确实属于该通道；找不到订单或与订单无关的事件应答 2xx、不入账）。支付宝的同步跳转只验签、不直接入账，随后主动查单一次。上游关单失败（常见原因是买家恰好已付款）时立即查单一次，已支付则补单入账。

为避免高并发下大量事务同时等待同一商户的行锁而占满连接池，入账与退款确认前会先在进程内按商户排队（`internal/service/trade/keylock.go`），排到之后才开启事务。这只是削峰手段，正确性仍由数据库行锁保证。排队可被请求 ctx 取消（请求截止时间到、客户端断开）；同一商户的排队数超过上限（256）时直接返回 503「系统繁忙，请稍后重试」，上游会按自己的策略重发通知。

入账事务内会读取系统配置、黑名单、通知订阅等进程内快照。这些快照过期后**在后台刷新**、刷新完成前继续返回旧值，读取永远不会在事务内另取数据库连接（否则连接池被一批事务占满时，加载者等连接、事务等加载者，互相锁死）；server / worker 启动时预热，见 4.7。

### 4.3 商户回调（outbox）

商户回调采用 outbox 模式：回调任务与入账在同一事务里写入 `notify_tasks`，提交后才可能被投递，因此「入账成功但回调丢失」「回调发出但入账回滚」都不会发生。

- **取任务**：一条语句内「按商户轮转选取到期任务 + `FOR UPDATE SKIP LOCKED` + 把 `next_at` 推迟到租约到期」，多个 worker 并发安全。轮转：先给每个商户各取 1 个，再各取第 2 个……单个商户同时在途的投递数不超过 `GOEPAY_NOTIFY_MERCHANT_WORKERS`（默认为总并发的 1/4），一个商户积压或地址不可达不会占满全部并发。投递并发数由 `GOEPAY_NOTIFY_WORKERS` 控制（默认 16）。
- **租约**：领取时写入的 `next_at`（租约到期时间）同时是租约令牌，结果写回带 `WHERE next_at = 令牌`：租约过期被别的 worker 重新领取、或后台手动重发改写过的任务，旧的写回不会覆盖。
- **投递**：GET 请求商户的 `notify_url`，参数拼在地址后，字段集合与签名方式跟随下单时的接口版本。响应体包含 `success` / `SUCCESS` / `Success` 视为成功（与易支付一致；系统设置 `notify_success_match` 可改为「去空白后以 success 开头」的严格判定）。首次投递超时默认 3 秒（`notify_first_timeout_seconds`），重试用 `notify_timeout_seconds`（默认 10 秒）。
- **熔断**：同一目标主机（host:port）连续无响应、超时或 5xx 达到 5 次后熔断 30 秒（再失败逐次加倍，最长 10 分钟）：熔断期间该主机的任务不发请求、不计尝试次数，直接把 `next_at` 推到熔断结束；结束后先放一个探测请求，成功即恢复。熔断状态与商户在途计数都在进程内。
- **重试**：立即、1 分钟、9 分钟、40 分钟、1 小时，共 5 次；仍失败标记为放弃，管理后台与商户中心可以手动重发。
- **防 SSRF**：只允许 http/https；拨号前校验解析出的 IP，拒绝回环、内网、链路本地、组播与保留地址（`GOEPAY_ALLOW_PRIVATE_NOTIFY=true` 时放行，仅供本地联调，生产环境禁止开启）；不跟随跳转到内网；固定超时；响应体只读取前若干 KB。

### 4.4 退款（三态）

- 幂等键 `(merchant_id, out_refund_no)`；可退金额 = 实付 − 已退。同一退款单号换了金额会被拒绝。管理后台发起退款时前端在打开弹窗时生成 `out_refund_no`，重试复用。
- 退款状态：`0` 处理中、`1` 成功、`2` 失败、`3` 异常待人工（只在管理后台可见，商户后台与对外接口显示为处理中）。
- 扣款规则：冻结订单与商户直清通道不扣余额；全额退款时扣「商户应得」还是「实付」由系统设置决定；部分退款扣退款额。余额不足时拒绝。
  「扣商户应得」模式下，冻结期间的退款从冻结款里扣（不动余额），解冻后再退款时，已从冻结款扣掉的部分计入「已扣」，避免对同一笔商户应得重复扣款。
- 按订单串行：有退款前置钩子（分账回退会调用上游）时，同一订单的退款先取 PostgreSQL 租约锁（`trade_locks` 表，`INSERT … ON CONFLICT … WHERE expires_at < now()`，到期自动失效），
  最多等 30 秒，仍未取到返回 409「该订单有退款正在处理，请稍后再试」。租约锁不跨上游调用占用数据库连接，也不依赖 Redis。
- 步骤：
  1. **事务 A**：锁订单 → 校验 → 扣余额 → 插入退款单（处理中）→ 更新订单 `refunded` / `status` → 运行 `RefundPrepareTx` 钩子（分账按退款后金额调低 / 取消，逐笔记入 `ps_refund_adjusts`）。
  2. 调用通道插件的 `Refund`。
  3. **事务 B** 按结果收敛，插件的返回值是**三态**的：
     - 上游明确答复成功 → 置成功并写统计；
     - 上游明确答复失败，或请求根本没有发出（`*channel.Error`）→ 补偿：运行 `RefundFailTx` 钩子（恢复本次退款对分账的调低、取消、回退），退回余额、回滚 `refunded`、置失败；
     - 上游答复「退款异常」（`channel.StatusAbnormal`，如微信 `ABNORMAL` / `CHANGE`）→ 置为异常待人工：不补偿、不重发，记风控事件 `refund_manual`，由管理员核对上游后标记成功或确认失败（确认失败走与明确失败相同的补偿）；
     - 其它错误（超时、5xx、验签失败、未知状态值等）视为**结果未知** → 保持处理中，由 `refund_query` 任务用 `RefundQuery` 向上游查询收敛，绝不在未知时判失败，避免重复退款。
- 查询收敛（`refund_query` 任务与后台「向上游查询」共用 `RefundSync`）：
  - 上游查不到这笔退款（`RefundResult.NotFound`）时，发起不满 5 分钟按处理中处理（上游可能尚未落单），之后才按失败补偿；
  - 插件没有 `RefundQuery` 时，只有实现了 `channel.RefundIdempotent`（上游按退款单号幂等）的插件才会用同一退款单号重发，重发得到的失败不当作最终结果而是转人工；
    其它插件不重发，直接转为异常待人工。
- 代付与分账遵循同样的三态约定。

### 4.5 结算与代付

- **结算配置**：结算模式（关闭 / 自动日结 / 手动申请 / 二者皆可）、最低结算金额、手续费率及上下限、允许的收款方式。
- **自动结算**：`settle_auto` 任务每天为余额达到门槛且填写了结算账户的商户生成结算单，在同一事务内扣减余额。**手动申请**：商户在商户中心发起。
- **后台处理**：结算列表、生成批次、导出 CSV、标记完成、驳回（退回余额）、调用支持代付的通道一键打款。
- **代付**：幂等键 `(merchant_id, out_biz_no)`；发起时先扣余额（金额 + 手续费），明确失败时退回；结果未知的保持处理中，由 `transfer_query` 任务收敛。
- **站内转账**：商户之间转账在一个事务内按商户 ID 顺序加锁，双方各记一条流水，转出、手续费、转入记在同一张记账凭证上。

### 4.6 后台任务

所有周期任务由 worker 的调度器执行：每次运行先在 `jobs` 表里原子认领（到期判断与下次运行时间都用数据库的 `now()`，不受各机器时钟偏差影响），再经 Redis 锁保证同一时刻只有一个实例在跑，运行状态写入 `jobs` 表，可在管理后台查看与手动触发。

| 任务 | 作用 |
| --- | --- |
| `notify` | 常驻循环：投递商户回调（被入账唤醒，另有轮询兜底） |
| `order_expire` | 关闭超时未支付的订单（有效期可配置） |
| `order_query` | 对近期未支付订单、以及最近关闭（默认 30 分钟内）的未支付订单向支持查单的通道主动查询并补单。SQL 里只取支持查单的通道；分「新订单 / 较早订单 / 最近关闭」三档按游标轮转取数，有限并发查询；同一订单的查询间隔用 Redis 标记，Redis 不可用时用进程内标记 |
| `refund_query` / `transfer_query` | 收敛处理中的退款 / 代付 |
| `settle_auto` | 每日自动结算 |
| `stats_rollup` | 回填下单数（含地区聚合）、校准统计（快照算差额 + 短事务合并，不加表锁，见 2 节「统计聚合表」） |
| `complaint_sync` | 从支持投诉接口的通道同步交易投诉 |
| `ps_submit` / `ps_query` / `ps_alarm` | 发起分账、收敛分账结果、超时告警 |
| `group_expire` / `invite_rebate` / `growth_gate` | 用户组到期回落、邀请返利入账、实名与保证金门禁对账 |
| `notice_collect` / `notice_deliver` | 采集业务事件、分发与投递消息通知 |
| `cleanup` / `messaging_clean` | 清理过期订单、过期黑名单、旧日志与消息记录（保留期可配置）；`cleanup` 每批最多删 1000 行、批间停顿，走 `0013` 的部分索引 |
| `applyment_refresh` | 查询审核中 / 待验证 / 待签约及提交结果未知的进件申请，完成时自动创建子通道 |
| `ledger_rollup` / `ledger_verify` | 账本日结（每 10 分钟检查，业务日结束 10 分钟后汇总前一日）、每日对账（不一致时发平台通知），见 3.1 |

### 4.7 缓存与失效

下单热路径上的只读数据走进程内缓存：

- 商户（含解密后的密钥与解析好的 RSA 公钥）按 ID 缓存；
- 路由快照（通道、商户组规则、支付方式、轮询组、公众号、子通道）整体载入；
- 系统配置整体快照。

缓存 TTL 为 30 秒。后台修改数据后，service 立即重新加载本进程缓存，并通过 Redis Pub/Sub 广播失效消息，其它进程收到后在后台刷新各自的缓存。Pub/Sub 断线期间的消息会丢失，此时由 TTL 兜底：最坏情况下改动在 30 秒后生效。缓存里的商户余额可能是旧值，所有资金判断一律以事务内加锁读到的值为准。不存在的商户只做短暂的负缓存，防止用无效 `pid` 反复打库。

整表快照（系统配置、路由快照、黑名单、通知订阅、分账接收方）统一用 `internal/localcache`：

- **过期不阻塞**：过期后由一个后台 goroutine 用独立的 context（默认 5 秒超时）重新加载，加载完成前读取方继续拿到旧值；读取方从不在自己的路径上同步取数据库连接。入账事务内会读的快照（系统配置、黑名单、通知订阅）在 server / worker 启动时预热；从未加载过的快照（只会出现在 CLI 一次性命令与测试里）在首次读取时同步加载一次。
- **版本号防回写**：失效时版本号加一，加载开始时记下版本，写入时版本变了就丢弃结果，避免「加载读到旧数据 → 后台修改并失效 → 加载把旧数据写回」。按商户 ID 缓存的商户凭据用同样的办法（失效代数）。
- **淘汰**：商户凭据缓存超过 10 万条、授权域名缓存超过 1 万个商户时，先淘汰过期条目、再随机淘汰约 1/8，不整表清空。

### 4.8 超时与降级

**请求截止时间**：每个 HTTP 请求的 ctx 带截止时间（`GOEPAY_HTTP_REQUEST_TIMEOUT_SECONDS`，默认 30 秒；以 `/export` 结尾的导出与材料上传为 55 秒）。数据库查询、上游调用、按商户排队都随 ctx 取消。

**数据库会话超时**：连接默认带 `statement_timeout`（`GOEPAY_DB_STATEMENT_TIMEOUT_SECONDS`，默认 30 秒）与 `idle_in_transaction_session_timeout`（`GOEPAY_DB_IDLE_TX_TIMEOUT_SECONDS`，默认 60 秒），兜底失控的查询和泄漏的事务。后台周期任务在自己的 ctx 上把两者放宽到任务超时（`db.WithSessionTimeouts`，取连接时自动设置、下次被普通请求取用时恢复）；导出请求放宽到 55 秒；`goepay migrate` 与其它 CLI 一次性命令（含 `import-epay`）不设会话超时。

**Redis**：Redis 不是事实来源，任何 Redis 故障都不能影响资金正确性。客户端（`internal/cache`）的单次命令读写超时默认 200 毫秒（`GOEPAY_REDIS_OP_TIMEOUT_MS`）、建连超时 1 秒、失败只重试 1 次（go-redis 默认 3 次，且建连失败再重试 5 次，Redis 卡死时一次调用可能阻塞几十秒）；连续 5 次基础设施错误（超时、连接失败）后熔断 10 秒（`GOEPAY_REDIS_BREAKER_THRESHOLD` / `GOEPAY_REDIS_BREAKER_COOLDOWN_SECONDS`），期间命令直接返回 `cache.ErrUnavailable`、不发网络请求，冷却结束放一个探测请求，成功即恢复。Redis 不可用时进程照常启动（`GOEPAY_REDIS_REQUIRED=true` 时拒绝启动），`/readyz` 以 `redis` 字段报告状态但默认不判为未就绪。

各调用点在 Redis 失败（含熔断）时的行为：

| 调用点 | 失败时 | 说明 |
| --- | --- | --- |
| 下单限速（风控 `CheckRate`）、接口限流（`gateway` 的 `api.php` 等）、支付页限流 | **放行**（fail-open） | 限流是削峰手段，不能因 Redis 故障拒绝交易 |
| HTTP 中间件限流（`httpx.RateLimit`，含控制台导出限流） | 放行（显式设置 `FailClosed` 的路由返回 503，目前没有） | 同上 |
| 通道日限额 / 日笔数（选路时一次 `MGET` 读取全部候选通道） | 按未达上限处理 | 支付成功后的累加失败只记日志 |
| 顺序轮询游标 | 改用进程内计数 | 多实例之间的顺序不再严格一致 |
| 单号生成的同秒序列（`idgen`） | 改用随机数 | 唯一约束兜底，冲突时重试 |
| 风控事件去重、上游通知失败告警去重 | 不去重（照常记录） | 只会多记几条 |
| 主动查单节流（`order_query`、支付页查单） | 定时任务不节流；支付页这次不查 | 落库幂等 |
| 统计缓存、商户概览缓存、后台通道用量缓存 | 不走缓存，直接查库 | |
| 进程内缓存失效广播 | 广播丢失，由 30 秒 TTL 兜底 | |
| 后台任务互斥锁（`job:*`、`complaint:sync`） | 仅依赖数据库认领 / 不加锁继续 | 周期任务仍然每周期只运行一次；投诉同步落库幂等 |
| 单例常驻循环锁（`loop:*`） | 本实例不运行该循环，稍后重试 | 避免多实例同时投递 |
| V2 接口签名防重放（`gw:v2sign:*`） | 跳过防重放检查（保持现有语义），时间戳窗口仍然校验 | 记 Warn 日志 |
| 管理员 / 商户 TOTP 防重放 | 跳过防重放（保持现有语义），验证码本身仍然校验 | 记 Warn 日志 |
| **登录会话**（创建、读取、续期、吊销） | **拒绝**（fail-closed） | 会话只存在 Redis，读不到即未登录；Redis 故障期间控制台无法登录 |
| **登录失败计数与锁定**、验证码发送频控、短信日配额 | 拒绝 | 防爆破 / 防短信轰炸，宁可暂停服务 |
| 邮箱 / 短信验证码、登录票据、快捷登录 state、TOTP 绑定暂存、收款码防重复提交 | 拒绝 | 这些一次性凭据只存在 Redis |
| 商户中心退款防重入锁（`mrefund:*`） | 拒绝 | 防止重复发起退款 |

### 4.9 可观测性

- **日志**：结构化日志由 `internal/logctx` 包装：用 `XxxContext(ctx, …)` 记录时自动带上 ctx 中的 `request_id`（`httpx.RequestID` 写入）以及可选的 `trade_no`、`merchant_id`。
- **指标**：配置 `GOEPAY_METRICS_ADDR`（默认关闭）后，在该地址（应为本机或内网地址，不要暴露到公网）提供 Prometheus 文本格式的 `/metrics`，以及 `/livez`、`/readyz`。指标由 `internal/metrics` 手写实现（零新依赖），主要有：`goepay_http_requests_total` / `goepay_http_request_duration_seconds`（按路由模板）、`goepay_upstream_request_duration_seconds` / `goepay_upstream_errors_total`（按通道插件）、`goepay_notify_tasks_pending` / `goepay_notify_tasks_oldest_pending_seconds`（回调积压）、`goepay_pgxpool_*`（连接池）、`goepay_worker_job_runs_total` / `goepay_worker_job_duration_seconds`（后台任务）、`goepay_redis_failures_total` / `goepay_redis_short_circuited_total` / `goepay_redis_breaker_state`（Redis 降级与熔断）、`goepay_trade_keylock_waiters`（按商户排队数）、`goepay_localcache_refresh_total`（进程内快照刷新）。
- **健康检查**：`/livez` 只表示进程存活（worker 看调度循环心跳，30 秒不运转判为卡死）；`/readyz` 要求 PostgreSQL 可用，Redis 状态以字段报告；`/healthz` 为兼容旧配置保留，结论与 `/readyz` 相同。

## 5. 安全设计

1. **输入与输出**：所有 SQL 参数化；HTML 用 `html/template` 输出；控制台 JSON 接口严格校验长度、格式、枚举与金额；请求体上限 1 MB；服务端设置读写超时。
2. **商户接口签名**：常数时间比较；RSA 请求与 V2 接口的全部请求（含 MD5）校验时间戳；V2 写接口同一签名在时间窗内只执行一次（重复到达返回首次响应），V2 退款 / 代付必须带商户单号；「仅 RSA」商户拒绝 MD5；`/api.php` 的 pid + 密钥鉴权保留兼容，且对「仅 RSA」商户禁用。V1 MD5 请求为兼容易支付不要求时间戳（见 api-compat.md 2.12.1）。
   **入口限流**：商户接口、`/api.php`、上游通知入口只对「没有通过验签」的请求按来源计数（来源 = IPv4 地址或 IPv6 的 /64），超限后该来源当分钟内直接拒绝；验签通过后按商户限速；验签前按来源的总量限速默认关闭。插件验签通过后调用 `channel.MarkVerified(ctx)` 告诉网关本次请求是真实回调（见 plugin-development.md）。
3. **资金**：余额只经账本变更；支付成功、退款、结算、代付、分账全部幂等且在事务内完成；并发场景由唯一约束与行锁兜底；对上游结果未知的操作保持处理中，由查询任务收敛。
4. **登录**：口令用 argon2id（同时进行的 argon2id 计算数不超过 CPU 核数，多余的排队）；导入的易支付 MD5 旧哈希在导入时再包一层 argon2id（`epaywrap$`），bcrypt 旧哈希照常校验，登录成功后都升级为标准 argon2id。失败限制分「账号 + 来源」「来源」（IPv4 地址 / IPv6 的 /64，IPv6 另按 /48）阶梯锁定与「账号」渐进延迟、累计 20 次锁定 15 分钟（锁定期间口令正确也拒绝，发安全告警）；TOTP 动态码错误单独计数，连续 5 次锁定 15 分钟；都写审计日志。会话令牌为 256 位随机数，Redis 只保存其 SHA-256；Cookie 为 `HttpOnly; SameSite=Lax`，生产环境加 `Secure`；修改口令、权限或停用账号后吊销全部会话。管理员会话另记录 `admin_users.session_version`，每个请求都与数据库比对（并以数据库里的权限为准），权限 / 状态变更即时生效，不依赖吊销是否成功。
5. **CSRF**：管理后台与商户中心的所有非 GET 请求必须带 `X-CSRF-Token` 头，并与会话内的令牌一致；校验失败返回 403 / `code=1005`（与无权限的 403 区分），前端据此刷新令牌后重试一次。
6. **权限**：管理员按权限点（RBAC）授权，路由级中间件校验；只有超级管理员能管理管理员与查看密钥类配置；能接管商户的操作（重置商户密码 / 密钥 / 二次验证、设置 RSA 公钥、开关代付与密钥登录、改结算账户）单独归入高危权限 `merchant.security`，每次都要再次输入本人密码，设置公钥与开启代付另发安全告警；调余额、改通道参数、退款、打款、改商户密钥等敏感操作写审计日志。
7. **密钥**：敏感字段密文落库；接口从不回显通道密钥、平台私钥的完整值，商户密钥只在本人二次验证后查看；日志中不出现密钥、签名串、完整证书或带密钥的 URL。
8. **HTTP 安全头**：CSP（默认 `script-src 'self'`，需要内联脚本的页面使用 nonce）、`X-Frame-Options`、`X-Content-Type-Options`、`Referrer-Policy`，生产环境下发 HSTS。来源 IP 只在请求来自 `GOEPAY_TRUSTED_PROXIES` 内的代理时才采信 `X-Forwarded-For` / `X-Real-IP`。
9. **出站请求**：商户回调与可配置地址的 Webhook 使用防 SSRF 客户端；请求上游使用固定超时；XML 用安全的扁平解析器。
10. **安全的默认值**：没有默认账号与默认口令，第一个管理员必须用 CLI 创建；`mock` 测试通道只在显式开启时注册；`GOEPAY_ENV=prod` 时若开启测试通道或内网回调、站点地址不是 https，进程拒绝启动；主密钥没有默认值，缺失时拒绝启动。

漏洞报告方式见 [SECURITY.md](../SECURITY.md)。

## 6. 性能设计

- **下单热路径**：商户、路由快照、系统配置都走进程内缓存（见 4.7），一次下单只有少量 PostgreSQL 往返；候选通道的日计数用一次 `MGET` 读取。
- **入账**：单个事务完成；统计走增量聚合表，仪表盘与报表不扫订单表。复式凭证、分录与余额流水由同一条语句写入，平台科目不保存余额、不加行锁（见 3.1），锁商户行与改余额合并为一条语句，入账的数据库往返次数比启用账本前少一次。
- **同一商户的串行点**：每笔入账都要锁该商户的余额行，同一商户的入账天然串行，不同商户之间并行。进程内按商户排队（4.2）避免等待行锁的事务占满连接池。
- **列表接口**：带时间范围、命中索引，`page_size` 最大 100；导出使用流式 CSV。
- **资源复用**：数据库连接池与 HTTP 客户端复用；回调投递并发可配置。

### 6.1 本机压测参考

以下数字来自开发机上的一次压测，**只作量级参考，不代表生产环境性能**：

- 环境：单机 16 核（AMD Ryzen 9 5950X，WSL2），PostgreSQL 18 与 Redis 8 运行在本机 Docker 中；单个 goepay 进程，数据库连接池 20；压测客户端在同一台机器上，机器上同时有其它负载。
- 通道：`mock` 测试通道（不访问任何真实上游）。

| 场景 | 并发 | 吞吐 | 延迟 |
| --- | --- | --- | --- |
| V1 `/mapi.php` 下单（MD5 验签 + 选路 + 落库） | 8 | 约 2,270 单/秒 | p50 3.2 ms，p99 6.0 ms |
| 同上 | 64 | 约 7,300 单/秒 | p50 8.5 ms，p99 13 ms |
| **同一商户**「下单 + 支付入账 + 登记回调」全流程 | 48 | 约 180 笔/秒 | p50 269 ms，p99 293 ms |
| 同上 | 128 | 吞吐不下降 | 排队变长，无超时、无错误 |

同一商户全流程的瓶颈是该商户余额行的串行更新，多个商户的负载可以并行。压测期间共入账 10,893 笔，余额、流水与回调任务数量完全一致，没有重复入账，商户模拟端收到了全部回调。

仓库里有签名、网关下单与交易核心的基准测试，可用 `go test -run '^$' -bench . ./internal/sign ./internal/api/gateway ./internal/service/trade` 在本机复现（后两者需要可用的 PostgreSQL）。

## 7. 接口约定

### 7.1 商户接口（gateway）

与易支付协议兼容：路径、参数名、返回字段、错误时的 `code` / `msg` 形状一致。V1 成功 `code=1`；V2 成功 `code=0`，且响应带平台 RSA 签名（`timestamp`、`sign`、`sign_type`）。平台 RSA 密钥对保存在系统配置中（私钥加密），首次启动时自动生成；从易支付迁移时导入器会带入原有密钥对，商户无需更换平台公钥。

兼容性的细节与有意不同之处见 [api-compat.md](api-compat.md)；逐字段定义见 [openapi.yaml](openapi.yaml)。

### 7.2 控制台接口（admin / merchant）

- 前缀：`/admin/api/*`、`/merchant/api/*`；前端 SPA 分别挂在 `/admin/`、`/merchant/`（`/user/` 301 到 `/merchant/`，兼容旧书签）。
- 响应信封：`{"code":0,"msg":"ok","data":…}`；失败时使用相应的 HTTP 状态码（400 参数错误、401 未登录、403 无权限或 CSRF 校验失败（后者 `code=1005`）、404、409 冲突、422 业务拒绝、429 限速、500）以及 `{"code":非0,"msg":"可展示的中文提示"}`。
- 列表：查询参数 `page`（从 1 开始）、`page_size`（默认 20，最大 100）；返回 `{"items":[],"total":n,"page":1,"page_size":20}`。
- 字段：snake_case，与数据库列名一致；金额为元字符串，费率为百分比字符串，时间为 RFC 3339，状态为整数。
- 会话：`POST …/auth/login` 设置 Cookie；`GET …/auth/session` 返回当前用户、权限与 `csrf_token`。

完整路由见 [CONSOLE_API_ADMIN.md](CONSOLE_API_ADMIN.md) 与 [CONSOLE_API_MERCHANT.md](CONSOLE_API_MERCHANT.md)。

## 8. 扩展点

- **通道插件**：实现 `channel.Plugin`（`Info` / `Submit` / `Notify`），按需实现可选能力 `Returner`、`Querier`、`Closer`、`Refunder`、`RefundQuerier`、`Transferer`、`Complainer`、`ProfitSharer`，在 `internal/channel/plugins` 注册即可。插件不访问数据库，出站请求统一走注入的 HTTP 客户端。详见 [plugin-development.md](plugin-development.md)。
- **进件插件**：实现 `applyment.Plugin`（`Info` / `Form` / `Submit` / `Query` / `Operations`），按需实现 `Directory`（银行、支行、地区）、`Operator`、`Notifier`（`/applyment/notify/{apply_channel_id}` 回调）、`ChannelActioner`，在 `internal/applyment/plugins` 注册。表单由插件以 schema 给出，前端通用组件渲染；插件只拿到解密后的表单与按需读取的材料，不访问数据库。
- **短信服务商**：`internal/sms` 定义发送接口，内置阿里云、腾讯云、短信宝。
- **消息通知渠道**：`service/notice` 内置邮件（SMTP）、企业微信机器人、钉钉机器人、Telegram Bot、通用 Webhook（HMAC 签名）。
- **数据导入**：`internal/importer` 把易支付 MySQL 库导入 GoePay，见 [migration-from-epay.md](migration-from-epay.md)。
