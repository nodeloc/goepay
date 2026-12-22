# 商户中心 API

商户中心（`/merchant/`）前端使用的 JSON 接口。全部路由都在 `/merchant/api` 之下，下文的路径省略这个前缀：
`POST /auth/login` 的完整地址是 `POST /merchant/api/auth/login`。

本文按实现逐项列出路由、参数与响应字段；示例里的单号、邮箱、域名均为虚构值。

- [1. 通用约定](#1-通用约定)
- [2. 登录与注册](#2-登录与注册)
- [3. 概览与字典](#3-概览与字典)
- [4. 订单](#4-订单)
- [5. 退款、资金明细、通知记录](#5-退款资金明细通知记录)
- [6. 结算](#6-结算)
- [7. 代付转账](#7-代付转账)
- [8. 投诉](#8-投诉)
- [9. API 接入](#9-api-接入)
- [10. 收款工具](#10-收款工具)
- [11. 账户设置](#11-账户设置)
- [12. 路由一览](#12-路由一览)
- [13. 商户增值（扩展）](#13-商户增值扩展)
- [14. 账户与触达（扩展）](#14-账户与触达扩展)
- [15. 分账与子通道（扩展）](#15-分账与子通道扩展)

## 1. 通用约定

### 1.1 请求

- 写请求（POST / PUT）的请求体必须是 JSON，`Content-Type: application/json`。请求体里出现未定义的字段会返回 400。
  没有参数的 POST 也要带一个空对象 `{}`。
- 登录态用 HttpOnly Cookie `gp_merchant` 维持（`SameSite=Lax`，生产环境带 `Secure`）。会话 12 小时无操作过期，最长 7 天。
- **CSRF**：登录后所有非 GET 请求必须带请求头 `X-CSRF-Token`，值取自登录响应或 `GET /auth/session` 的 `csrf_token`。
  缺失或不匹配返回 HTTP 403、`code=1005`（与「功能未开放」的 `code=403` 区分；前端收到 1005 时重新 `GET /auth/session`
  取新的 `csrf_token` 后把原请求重试一次）。以下接口不需要：`/auth/login`、`/auth/register`、`/auth/reset-password`、
  `/auth/send-code`（`scene=bind` 除外）；`/auth/logout` 在会话仍有效时需要。
- 数据范围只由会话决定。请求里不存在、也不接受「商户 ID」参数。

### 1.2 响应信封

成功：

```json
{"code": 0, "msg": "ok", "data": {}}
```

失败（HTTP 状态码同时反映错误类别）：

```json
{"code": 400, "msg": "邮箱地址格式不正确"}
```

`msg` 可以直接展示给用户。`code` 的取值：

| HTTP | code | 含义 |
| --- | --- | --- |
| 400 | 400 | 参数错误 |
| 401 | 401 | 未登录、会话已失效、账号已被停用；登录接口的「账号或密码错误」 |
| 401 | 1002 | 登录需要二次验证码（或动态码错误），`data.totp_required = true` |
| 403 | 403 | 功能未对该账号开放；账号待审核时访问白名单之外的接口（见 2.2 末尾） |
| 403 | 1005 | CSRF 校验失败（页面已过期）：刷新会话取新的 `csrf_token` 后重试 |
| 404 | 404 | 资源不存在，**或不属于当前商户**（两者不区分） |
| 409 | 409 | 冲突：邮箱 / 手机号 / 域名已存在，同一订单有退款正在处理 |
| 422 | 422 | 业务规则不允许（未开放、状态不对、金额超限等） |
| 422 | 1001 | 余额不足 |
| 422 | 1101 | 二次验证的登录密码不正确 |
| 422 | 1102 | 账号尚未设置登录密码，不能做敏感操作 |
| 422 | 1103 | 邮箱验证码错误或已过期 |
| 422 | 1104 | 登录邮箱尚未验证归属：不能绑定手机号 / 第三方账号、不能开启密钥登录（先按 11.4 验证邮箱） |
| 429 | 429 | 接口限速，响应头带 `Retry-After`（秒） |
| 429 | 1003 | 登录、动态验证码或二次验证连续失败，被临时锁定 |
| 502 | 502 | 邮件发送失败、上游通道异常 |
| 503 | 503 | 邮件服务尚未配置（生产环境） |

前端只应把 **HTTP 401** 当作「需要重新登录」（`code = 1002` 例外：停留在登录页并要求输入动态码）。
二次验证密码错误是 422 / 1101，不会让用户掉线。

### 1.3 字段格式

- 字段名一律 `snake_case`。
- 金额：元为单位的字符串，两位小数，如 `"12.34"`。请求里的金额同样建议传字符串；最多两位小数。
- 费率、比例：百分比字符串，如 `"0.60"` 表示 0.6%，`"100.00"` 表示 100%。
- 时间：RFC 3339，如 `"2026-01-02T15:04:05+08:00"`；日期：`"2026-01-02"`（Asia/Shanghai）。
- 可为空的字段输出 `null`，列表为空输出 `[]`。

### 1.4 分页与时间范围

列表接口的查询参数：`page`（从 1 开始，默认 1）、`page_size`（默认 20，最大 100）。响应：

```json
{"code": 0, "msg": "ok", "data": {"items": [], "total": 0, "page": 1, "page_size": 20}}
```

部分列表在 `data` 里附带额外字段（如 `summary`、`pending`），见各接口说明。

时间范围参数统一为 `created_from`、`created_to`，接受 RFC 3339、`2026-01-02 15:04:05`、`2026-01-02`
（后两种按 Asia/Shanghai；`created_to` 只给日期时包含当天）。格式不对返回 400。

订单、退款、资金明细、通知记录、代付记录这几个大表：两个参数都不传时默认查最近 90 天；起止跨度不能超过 366 天；
按单号精确查询时不受这两条限制。

### 1.5 二次验证

以下操作要求在请求体里带当前登录密码 `password`：发起退款、查看 / 重置密钥、修改签名方式、设置公钥、开关密钥登录、
修改结算账号、申请结算、发起代付、修改手机号、更换邮箱、绑定 / 解绑二次验证、新增 / 修改 / 删除消息通知的接收地址、修改已启用的通知订阅、
提交进件、执行进件操作（签约 / 授权等）、开关进件支付。

- 密码为空：400；密码错误：422 / `code = 1101`；
- 连续输错 5 次：429 / `code = 1003`，锁定 1 分钟，之后继续输错锁定时间逐级加长；锁定期间提交正确的密码同样被拒绝。二次验证按账号单独计数，与登录失败互不影响——别人在登录页输错密码不会让已登录的商户无法做二次验证；
- 账号没有登录密码（从旧系统导入、只用密钥登录过）：422 / `code = 1102`，需先到「修改密码」设置密码，见 11.3；
- 每次失败都会写入审计日志。

### 1.6 接口限速

超限返回 429。登录后的接口按商户计，未登录的接口按来源 IP 计。

| 接口 | 上限 |
| --- | --- |
| `POST /auth/login` | 每 IP 30 次 / 分钟（另有失败锁定，见 2.2） |
| `POST /auth/send-code` | 每 IP 10 次 / 10 分钟；同一邮箱同一场景 60 秒 1 次；同一邮箱 5 次 / 小时；同一 IP 20 次 / 小时 |
| `POST /auth/register`、`POST /auth/reset-password` | 每 IP 各 10 次 / 小时 |
| `GET /orders/export`、`GET /stats/daily/export` | 合计 6 次 / 分钟 |
| `POST /orders/{trade_no}/refund` | 20 次 / 分钟 |
| `POST /orders/{trade_no}/renotify` | 30 次 / 分钟 |
| `POST /settle/apply` | 6 次 / 分钟 |
| `POST /transfers` | 10 次 / 分钟 |
| `POST /transfers/{biz_no}/query` | 30 次 / 分钟 |
| `POST /complaints/{id}/reply`、`/finish` | 合计 20 次 / 分钟 |
| `POST /developer/domains` | 20 次 / 分钟 |
| `POST /tools/test-pay`、`POST /tools/recharge` | 合计 10 次 / 分钟 |
| 密钥、签名方式、公钥、密钥登录、结算账号、邮箱、密码、二次验证这些敏感写接口 | 合计 30 次 / 分钟 |

## 2. 登录与注册

> 扩展：手机号注册、短信验证码登录 / 找回密码、微信 / 支付宝快捷登录在本节接口上新增了可选字段与新接口，见第 14 节。

### 2.1 `GET /auth/config`

登录 / 注册页用到的公开开关，不需要登录。

```json
{
  "site_name": "示例支付",
  "reg_open": true,
  "reg_invite_required": false,
  "reg_email_verify": false,
  "reg_need_review": false,
  "key_login_open": true,
  "mail_ready": true
}
```

| 字段 | 说明 |
| --- | --- |
| `reg_open` | 是否开放注册；为 false 时隐藏注册入口 |
| `reg_invite_required` | 注册是否必须填邀请码 |
| `reg_email_verify` | 注册是否需要邮箱验证码 |
| `reg_need_review` | 新商户是否需要审核 |
| `key_login_open` | 是否允许「商户 ID + 密钥」登录；为 false 时隐藏该登录方式 |
| `mail_ready` | 邮件服务是否可用；为 false 时找回密码不可用 |

另外还有 `reg_mode`、`sms_ready`、`sms_login_open`、`oauth_wechat`、`oauth_alipay`、`oauth_unbound_mode` 六个扩展字段（注册方式、短信与快捷登录），见 14.1。

### 2.2 `POST /auth/login`

两种方式，二选一：

```json
{"account": "merchant@example.com", "password": "******", "totp_code": "123456"}
```

```json
{"pid": 1000, "key": "商户密钥", "totp_code": "123456"}
```

- `account`：邮箱或手机号。`pid` 可以是数字或数字字符串。`totp_code` 只在开启了二次验证时需要。
- 请求体里带了 `pid` 或 `key` 就按密钥登录处理。密钥登录要求系统开关 `key_login_open` 打开、商户自己开启了密钥登录，
  且签名方式不是「仅 RSA」。

成功：写入会话 Cookie，`data` 与 `GET /auth/session` 相同。

失败：

| 情况 | HTTP / code | 说明 |
| --- | --- | --- |
| 账号或密码为空 | 400 | |
| 账号不存在、密码错误 | 401 / 401 | 提示相同，不区分 |
| 商户 ID 不存在、密钥错误 | 401 / 401 | 提示相同，不区分 |
| 需要二次验证码 | 401 / 1002 | `data: {"totp_required": true}`；带上 `totp_code` 重新提交 |
| 二次验证码错误 | 401 / 1002 | `data: {"totp_required": true}`，`msg` 为「动态验证码错误」 |
| 账号已被停用 | 403 | 只在密码正确时才会出现 |
| 系统未开放密钥登录 / 商户未开启 | 403 | 后者只在密钥正确时才会出现 |
| 连续失败被锁定 | 429 / 1003 | 同一账号**在同一来源**连续失败 5 次锁定 1 分钟，逐级加长；同一来源累计失败过多也会被锁（「来源」为 IPv4 地址或 IPv6 的 /64 网段，IPv6 另按 /48 聚合一档）。同一账号在各处累计失败超过 10 次后，陌生来源的登录渐进延迟（最长 5 秒）；**累计 20 次后账号进入 15 分钟的「受攻击」状态**（平台会收到「安全告警」，管理员可在后台解除）：在这个账号上失败过的来源即使密码正确也拒绝（提示与其它锁定相同），累计 100 次起所有陌生来源合起来每 1～15 分钟只放行一次尝试。**此前 30 天内在同一来源登录成功过的「熟悉来源」不受账号维度的延迟与限制**，只受上面「同一账号在同一来源」的阶梯约束——别人输错密码不会把账号主人锁在门外。`account` 里带 `:`、空白或控制字符的（不可能是邮箱 / 手机号）只按来源计数 |
| 动态码错误过多 | 429 / 1003 | 动态验证码与密码分开计数：15 分钟内连续错 5 次后锁定动态码输入 15 分钟，`msg` 为「动态验证码错误次数过多，请 N 分钟后再试」，锁定期间正确的动态码也拒绝 |

待审核的商户可以登录（`merchant.status = 2`），但只能访问下面这些接口，其余一律返回 403（`msg` 为「账号正在审核中，审核通过后才能使用该功能」）：

- `/auth/*`（会话、退出、发验证码）；
- `GET /overview`、`GET /announcements`、`GET /dict`、`GET /settle/config`；
- `/account/*`（资料、密码、邮箱、手机号、二次验证、第三方账号、会话、登录日志）；
- `/realname`、`/realname/withdraw`（实名认证）。

审核通过后同一会话立即可用，不需要重新登录。前端据此只显示概览、资料、安全设置与实名认证的入口。

### 2.3 `GET /auth/session`

未登录返回 401。

```json
{
  "merchant": {
    "id": 1000,
    "name": "merchant@example.com",
    "email": "merchant@example.com",
    "email_unverified": false,
    "phone": "13800000001",
    "status": 1,
    "balance": "500.00",
    "group_id": 0,
    "totp_enabled": false,
    "has_password": true,
    "key_login": true,
    "refund_enabled": true,
    "transfer_enabled": true
  },
  "permissions": [],
  "csrf_token": "PYpaTdBi7dDXD3j95OSmQZdOXfKBw-p1"
}
```

| 字段 | 说明 |
| --- | --- |
| `merchant.name` | 展示名：邮箱 > 手机号 > 商户号 |
| `merchant.email` / `phone` | 未绑定时为 `null` |
| `merchant.email_unverified` | 邮箱从未验证过归属（注册时平台没有要求邮箱验证码）。为 true 且平台能发邮件时，绑定手机号 / 第三方账号、开启密钥登录返回 422 / 1104；用 11.4 给**当前邮箱**发 `bind` 验证码并提交即可完成验证 |
| `merchant.status` | 0 已封禁 1 正常 2 待审核 |
| `merchant.balance` | 实时余额 |
| `merchant.has_password` | 是否已设置登录密码；为 false 时敏感操作不可用 |
| `merchant.refund_enabled` / `transfer_enabled` | 是否开通了退款 / 代付，用于控制菜单 |
| `permissions` | 商户端恒为空数组 |

### 2.4 `POST /auth/logout`

请求体 `{}`。会话已失效时同样返回成功。`data` 为 `null`。

### 2.5 `POST /auth/send-code`

```json
{"email": "merchant@example.com", "scene": "register"}
```

`scene`：`register` 注册、`reset` 找回密码、`bind` 绑定 / 更换邮箱（需要登录并带 CSRF 头，邮箱不能与当前邮箱相同——当前邮箱尚未验证时例外，用来补做验证）。

响应 `{"expires_in": 300}`。验证码为数字：**`reset` 场景 8 位，其余场景 6 位**（加强防护时 10 位，见下）；5 分钟有效，只能用一次，单个验证码连续输错 5 次作废。

- **只能在申请它的浏览器里使用**：发码时写入 HttpOnly Cookie `gp_code`（路径 `/merchant/api`，24 小时），提交验证码的请求必须带同一个 Cookie，
  否则按验证码错误处理（422 / 1103）。直接调用接口的脚本要保存并带回 Cookie。同一邮箱在不同浏览器申请的验证码互不覆盖。
- 校验失败跨验证码累计 24 小时。同一来源（IPv4 地址或 IPv6 的 /64 网段）对同一邮箱、同一场景错 10 次，**只暂停这个来源** 24 小时——校验与发码都返回 429
  （`msg` 为「验证码错误次数过多，为保护账号安全已暂停验证，请 N 小时后再试」），其它来源（包括账号主人）不受影响。
- 不分来源累计错 5 次后进入加强防护：邮箱验证码改发 **10 位**，已经发出的短验证码每个只能试 1 次。前端输入框应接受 6～10 位。
  累计错 10 次时，系统会给已注册账号的登录邮箱发一封提醒（找回密码场景）。
- 没有申请过验证码就提交，只返回 422 / 1103，不计入上述累计。邮箱是否注册过，以上表现都一致。

- `reset` 场景下邮箱未注册也返回成功，但不会发信（不暴露邮箱是否已注册）。
- `register` 场景要求系统已开放注册，否则 422。
- 限速见 1.6；发信失败返回 502，可以立即重试；生产环境未配置邮件服务返回 503。

### 2.6 `POST /auth/register`

```json
{"email": "merchant@example.com", "email_code": "123456", "password": "******", "invite_code": "ABCD1234"}
```

- `email_code` 仅当 `reg_email_verify` 为 true 时需要；`invite_code` 仅当 `reg_invite_required` 为 true 时必填。
- 密码 8–128 个字符。

响应 `{"id": 1001, "status": 1}`（`status = 2` 表示待审核）。**注册后不会自动登录**，前端跳转到登录页。

| 情况 | HTTP / code |
| --- | --- |
| 系统未开放注册 | 422 |
| 缺邀请码 | 400 |
| 邀请码无效或已被使用 | 422 |
| 验证码错误或过期 | 422 / 1103 |
| 邮箱已注册 | 409 |

### 2.7 `POST /auth/reset-password`

```json
{"email": "merchant@example.com", "email_code": "12345678", "password": "新密码"}
```

成功后该商户的全部会话下线，登录锁定同时解除。验证码（8 位，加强防护时 10 位）错误与邮箱未注册都返回 422 / 1103；验证码错误会计入该来源的登录失败次数，
累计错误过多返回 429（见 2.5）。二次验证设置不受影响。

响应：

```json
{"bindings": ["微信（某昵称）"], "key_login": true, "reclaimed": false}
```

| 字段 | 说明 |
| --- | --- |
| `bindings` | 重设密码后**仍然有效**的第三方登录绑定（展示名），没有时为空数组 |
| `key_login` | 「商户 ID + 密钥」登录是否仍然开启 |
| `reclaimed` | 是否同时「收回」了账号，见下 |

前端在成功页把 `bindings` / `key_login` 列出来，提醒用户不认识的登录方式要在登录后解绑 / 关闭。

**收回账号**：账号的邮箱从未验证过（`email_unverified`）、而这次是用发往该邮箱的验证码找回密码时，说明邮箱的主人第一次证明了归属。
为防止别人曾用这个邮箱抢注并留下登录方式，系统在同一事务里解除全部第三方登录绑定与手机号、关闭二次验证与密钥登录、
**重置接口密钥并清除商户 RSA 公钥**、把签名方式恢复为默认，并把邮箱标记为已验证；`reclaimed = true`，通知邮件里会说明。
结算账户、通知接收地址、授权域名不改动。用手机号找回密码、或邮箱已验证的账号不会触发。
第三方登录绑定（微信 / 支付宝）与接口密钥同样不受影响：系统发往登录邮箱的「登录密码已重置」通知会列出当前的第三方绑定，
并提示核对接口密钥（开启了密钥登录时特别注明），不认识的绑定请在「账号安全」中解绑。

## 3. 概览与字典

### 3.1 `GET /overview`

查询参数 `days`：`7`（默认）或 `30`，决定 `trend` 与 `pay_types` 的统计区间。

统计部分每个商户缓存 30 秒（`generated_at` 是生成时间）；`balance`、`status` 与 `todo` 里的账户提醒是实时的。

```json
{
  "balance": "497.00",
  "status": 1,
  "today":       {"order_count": 2, "paid_count": 1, "paid_amount": "10.00", "merchant_amount": "10.00", "refund_count": 1, "refund_amount": "3.00", "success_rate": "50.00"},
  "yesterday":   {"order_count": 0, "paid_count": 0, "paid_amount": "0.00", "merchant_amount": "0.00", "refund_count": 0, "refund_amount": "0.00", "success_rate": "0.00"},
  "last_7_days": {"order_count": 2, "paid_count": 1, "paid_amount": "10.00", "merchant_amount": "10.00", "refund_count": 1, "refund_amount": "3.00", "success_rate": "50.00"},
  "trend": [
    {"day": "2026-01-01", "order_count": 0, "paid_count": 0, "paid_amount": "0.00", "merchant_amount": "0.00", "refund_count": 0, "refund_amount": "0.00", "success_rate": "0.00"}
  ],
  "pay_types": [
    {"pay_type_id": 1, "name": "alipay", "show_name": "支付宝", "paid_count": 1, "paid_amount": "10.00", "percent": "100.00"}
  ],
  "recent_orders": [],
  "announcements": [
    {"id": 1, "content": "本周六凌晨例行维护", "color": "#d4380d", "created_at": "2026-01-02T10:00:00+08:00"}
  ],
  "todo": {
    "complaints_pending": 0,
    "settle_pending_count": 0,
    "settle_pending_amount": "0.00",
    "domains_pending": 0,
    "notify_abandoned": 0,
    "need_password": false,
    "need_settle_account": false,
    "need_email": false,
    "totp_disabled": true,
    "pending_review": false
  },
  "generated_at": "2026-01-02T15:04:05+08:00"
}
```

| 字段 | 说明 |
| --- | --- |
| `order_count` | 创建的订单数 |
| `paid_count` / `paid_amount` | 成交笔数 / 成交金额（买家实付） |
| `merchant_amount` | 商户实收 |
| `success_rate` | 成交笔数 ÷ 订单数，百分比字符串 |
| `trend` | 最近 `days` 天，按日期升序，含今天；没有数据的日期补 0 |
| `pay_types` | 区间内各支付方式的成交占比（按金额），金额降序 |
| `recent_orders` | 最近 8 笔订单，字段同 4.1 的订单对象 |
| `todo.notify_abandoned` | 近 7 天回调失败且已放弃重试的订单数 |
| `todo.need_*`、`totp_disabled`、`pending_review` | 账户完善度提醒 |

### 3.2 `GET /announcements`

`{"items": [{"id": 1, "content": "…", "color": "#d4380d", "created_at": "…"}]}`。`content` 是纯文本，`color` 可能为空串。

### 3.3 `GET /dict`

枚举字典，供下拉框与状态标签使用。每项是 `{"value": …, "label": "…"}` 的数组：

`order_status`、`biz_type`、`refund_status`、`refund_source`、`notify_status`、`merchant_status`、`settle_type`、
`settle_status`、`transfer_status`、`transfer_source`、`transfer_pay_type`、`complaint_status`、`domain_status`、
`fee_mode`、`direction`、`key_type`、`balance_biz_type`、`pay_device`。

`value` 多数是数字；`balance_biz_type` 与 `transfer_pay_type` 的 `value` 是字符串（如 `"order_income"`、`"alipay"`）。

另有 `pay_types`：全部支付方式，`[{"id": 1, "name": "alipay", "show_name": "支付宝", "device": 0, "status": 1}]`。

## 4. 订单

### 4.1 `GET /orders`

| 参数 | 说明 |
| --- | --- |
| `created_from`、`created_to` | 创建时间范围，见 1.4 |
| `trade_no` / `out_trade_no` / `api_trade_no` | 平台订单号 / 商户订单号 / 上游交易号，精确匹配 |
| `pay_type_id` | 支付方式 ID |
| `status` | 0 未支付 1 已支付 2 已退款 3 已冻结 |
| `biz_type` | 0 API 订单 2 余额充值 3 收款码 9 测试支付 |
| `closed` | `1` 只看已关闭，`0` 只看未关闭 |
| `name` | 商品名关键字 |
| `buyer` | 买家账号 |
| `amount_min`、`amount_max` | 订单金额区间（元） |
| `sort` | `created_at`、`paid_at`、`amount`，加前缀 `-` 为降序；默认 `-created_at` |

响应是分页信封，另带 `summary`（对全部符合条件的订单求和，不只当前页）：

```json
{
  "items": [
    {
      "trade_no": "2026010215040512345",
      "out_trade_no": "ORDER-10001",
      "api_trade_no": "4200001234202601021234567890",
      "biz_type": 0,
      "pay_type_id": 1,
      "pay_type": "alipay",
      "pay_type_name": "支付宝",
      "name": "测试商品",
      "amount": "10.00",
      "pay_amount": "10.00",
      "merchant_amount": "9.94",
      "refunded": "3.00",
      "rate_bp": "99.40",
      "status": 2,
      "closed": false,
      "notify_url": "https://merchant.example.com/notify",
      "return_url": "https://merchant.example.com/return",
      "param": "attach",
      "client_ip": "203.0.113.10",
      "device": "pc",
      "buyer": "buyer@example.com",
      "created_at": "2026-01-02T15:04:05+08:00",
      "paid_at": "2026-01-02T15:04:30+08:00",
      "closed_at": null,
      "expire_at": null
    }
  ],
  "total": 1,
  "page": 1,
  "page_size": 20,
  "summary": {"count": 1, "amount": "10.00", "pay_amount": "10.00", "merchant_amount": "9.94", "refunded": "3.00"}
}
```

| 字段 | 说明 |
| --- | --- |
| `amount` / `pay_amount` / `merchant_amount` | 订单金额 / 买家实付 / 商户应得 |
| `refunded` | 已退款金额；`status = 2` 且 `refunded < pay_amount` 为部分退款 |
| `rate_bp` | 商户分成比例（百分比） |
| `pay_type` / `pay_type_name` | 买家还没选支付方式时为空串 |
| `closed` | 未支付且已关闭 |

### 4.2 `GET /orders/{trade_no}`

订单不存在或不属于当前商户都返回 404。

```json
{
  "order": {},
  "fee_amount": "0.06",
  "notify": {
    "id": 1,
    "trade_no": "2026010215040512345",
    "status": 0,
    "attempts": 0,
    "next_at": "2026-01-02T15:05:00+08:00",
    "last_at": null,
    "last_code": 0,
    "last_error": "",
    "created_at": "2026-01-02T15:04:30+08:00"
  },
  "refunds": [],
  "refundable": "7.00",
  "can_refund": true,
  "refund_disabled_reason": "",
  "can_renotify": true
}
```

| 字段 | 说明 |
| --- | --- |
| `order` | 同 4.1 的订单对象 |
| `fee_amount` | 手续费 = 买家实付 − 商户应得 |
| `notify` | 异步通知的投递状态，没有通知任务时为 `null`。`status`：0 待投递 1 成功 2 已放弃；`last_code` 是商户服务器最近一次返回的 HTTP 状态码 |
| `refunds` | 该订单的退款单，字段同 5.1 |
| `refundable` | 剩余可退金额 |
| `can_refund` / `refund_disabled_reason` | 当前能否在商户中心发起退款；不能时给出原因 |
| `can_renotify` | 能否重发通知（已支付且有通知地址） |

### 4.3 `POST /orders/{trade_no}/refund`

```json
{"amount": "3.00", "reason": "买家申请", "out_refund_no": "RF-10001", "password": "******"}
```

| 字段 | 说明 |
| --- | --- |
| `amount` | 可选。不传或 `"0"` 表示退剩余全部 |
| `reason` | 可选，最多 200 个字符 |
| `out_refund_no` | 可选的幂等键（字母、数字与 `_-|.:@`，最长 64）。同一个值重复提交返回同一张退款单，不会重复退款 |
| `password` | 登录密码，见 1.5 |

成功返回退款单（字段同 5.1）。`status = 0` 表示上游还在处理，稍后查看结果；`status = 2` 的情况会以错误形式返回。

| 情况 | HTTP / code |
| --- | --- |
| 平台未开放自助退款、商户未开通退款、账号非正常状态 | 422 |
| 订单未支付、已冻结或已全额退款，金额超过可退金额 | 422 |
| 余额不足 | 422 / 1001 |
| 同一订单有退款正在处理 | 409 |
| 密码错误 / 被锁定 | 422 / 1101、429 / 1003 |

### 4.4 `POST /orders/{trade_no}/renotify`

请求体 `{}`。重新向订单的 `notify_url` 投递支付结果通知；投递是异步的，结果看 4.2 的 `notify` 或 5.4。
订单未支付或没有通知地址返回 422。

### 4.5 `GET /orders/export`

参数与 4.1 相同（不分页）。返回 CSV 文件下载（UTF-8 带 BOM，`Content-Disposition: attachment`），最多 50000 行。
参数错误时返回 JSON 错误信封。前端用普通链接或 `window.open` 触发下载即可（GET 请求不需要 CSRF 头）。

列：平台订单号、商户订单号、上游交易号、支付方式、商品名称、订单金额、实付金额、商户应得、已退款、状态、买家账号、
创建时间、支付时间、业务参数。

## 5. 退款、资金明细、通知记录

### 5.1 `GET /refunds`

参数：`created_from`、`created_to`、`refund_no`、`out_refund_no`、`trade_no`、`status`（0 处理中 1 成功 2 失败）、`sort`。

退款单在平台内部还有一个「异常待人工」状态（上游返回退款异常、需平台人工核对），商户侧一律显示为 `status = 0` 处理中、`err_msg` 为空，`status=0` 筛选也包含它；平台核对后会转为成功或失败（失败时退回扣的余额）。管理后台发起的退款，`out_refund_no` 会是 `ADMRF-` 开头的单号。

```json
{
  "refund_no": "2026010215100012345",
  "out_refund_no": "RF-10001",
  "trade_no": "2026010215040512345",
  "amount": "3.00",
  "deduct_amount": "3.00",
  "status": 1,
  "source": 1,
  "err_msg": "",
  "created_at": "2026-01-02T15:10:00+08:00",
  "finished_at": "2026-01-02T15:10:01+08:00"
}
```

`deduct_amount` 是从商户余额扣除的金额；`source`：0 API 1 商户后台 2 管理后台 3 系统；`err_msg` 是失败原因。

### 5.2 `GET /refunds/{refund_no}`

`{"refund": {…}, "order": {…}}`。`order` 是所属订单（字段同 4.1）。不存在或不属于当前商户返回 404。

### 5.3 `GET /balance-records`

参数：`created_from`、`created_to`、`biz_type`（见字典 `balance_biz_type`）、`direction`（1 收入 2 支出）、`trade_no`。

分页信封另带 `summary`：时间范围内的收入与支出合计（不受 `biz_type`、`direction`、`trade_no` 过滤影响）。

```json
{
  "items": [
    {
      "id": 2,
      "direction": 2,
      "amount": "3.00",
      "balance_before": "500.00",
      "balance_after": "497.00",
      "biz_type": "refund",
      "biz_type_name": "订单退款",
      "trade_no": "2026010215040512345",
      "remark": "订单退款 2026010215100012345",
      "created_at": "2026-01-02T15:10:00+08:00"
    }
  ],
  "total": 2,
  "page": 1,
  "page_size": 20,
  "summary": {"income": "500.00", "expense": "3.00"}
}
```

### 5.4 `GET /notify-tasks`

参数：`created_from`、`created_to`、`trade_no`、`status`（0 待投递 1 成功 2 已放弃）。条目字段同 4.2 的 `notify`。

## 6. 结算

### 6.1 `GET /settle/config`

查询参数 `amount`（可选）：按这个金额试算手续费；不传按全部余额试算。

```json
{
  "settle_open": 2,
  "manual_open": true,
  "auto_open": false,
  "min_amount": "10.00",
  "rate_bp": "0.00",
  "fee_min": "0.00",
  "fee_max": "0.00",
  "allowed_types": [1, 2, 4],
  "balance": "497.00",
  "amount": "497.00",
  "fee": "0.00",
  "real_amount": "497.00",
  "settle_type": 1,
  "account": "payee@example.com",
  "name": "张三",
  "can_apply": true,
  "reason": "",
  "settle_status": 1,
  "account_types": [1, 2, 4],
  "pending_count": 0,
  "pending_amount": "0.00",
  "has_password": true,
  "account_filled": true,
  "merchant_status": 1
}
```

| 字段 | 说明 |
| --- | --- |
| `settle_open` | 系统结算方式：0 关闭 1 每日自动 2 手动申请 3 两者皆可 |
| `manual_open` / `auto_open` | 是否允许手动申请 / 是否开启每日自动结算 |
| `min_amount` | 最低结算金额 |
| `rate_bp`、`fee_min`、`fee_max` | 手续费率与单笔上下限；`fee_max` 为 `"0.00"` 表示不封顶 |
| `amount`、`fee`、`real_amount` | 本次试算：结算金额、手续费、实际到账 |
| `settle_type`、`account`、`name` | 当前结算账号。`settle_type`：1 支付宝 2 微信 3 QQ 钱包 4 银行卡 |
| `can_apply` / `reason` | 现在能否申请；不能时的原因（可直接展示） |
| `settle_status` | 商户自己的结算开关：0 关闭 1 正常 |
| `account_types` | 设置结算账号时可选的收款方式 |
| `pending_count` / `pending_amount` | 待打款的结算单数量与金额（到账口径） |

### 6.2 `PUT /settle/account`

```json
{"settle_type": 1, "settle_account": "payee@example.com", "settle_name": "张三", "password": "******"}
```

`settle_type` 必须在 `account_types` 之内。账号格式：支付宝为手机号或邮箱；微信为微信号或 OpenID（5–64 位字母、数字、
`_-`）；QQ 为 5–12 位数字；银行卡为 8–30 位数字。姓名必填，最多 32 个字符。需要登录密码（见 1.5）。

响应 `{"settle_type": 1, "settle_account": "payee@example.com", "settle_name": "张三"}`。

### 6.3 `POST /settle/apply`

```json
{"amount": "100.00", "password": "******"}
```

`amount` 不传或为 `"0"` 表示结算全部余额。`password` 为登录密码（二次验证，规则见 1.5）：把余额结算出去的操作不能只凭已登录的会话完成。成功后金额立即从余额扣除，生成一张待结算的结算单（字段见 6.4）。

系统未开放手动结算、商户结算开关关闭、未填写结算账号、低于最低金额、超过余额等情况返回 422，`msg` 说明原因。
密码为空返回 400，密码错误 422 / 1101，未设置密码 422 / 1102，连续输错被锁定 429 / 1003；金额格式不对（400）先于密码校验。

### 6.4 `GET /settlements`、`GET /settlements/{id}`

列表参数：`status`、`created_from`、`created_to`。详情不存在或不属于当前商户返回 404。

```json
{
  "id": 1,
  "auto": false,
  "settle_type": 1,
  "account": "payee@example.com",
  "name": "张三",
  "amount": "100.00",
  "fee": "0.00",
  "real_amount": "100.00",
  "status": 0,
  "result": "",
  "created_at": "2026-01-02T16:00:00+08:00",
  "finished_at": null
}
```

`auto`：true 为系统自动结算生成；`status`：0 待结算 1 已完成 2 处理中 3 已驳回（金额已退回余额）；`result` 是处理结果或驳回原因。

## 7. 代付转账

只对开通了代付的商户开放（`merchant.transfer_enabled`），且需要平台总开关打开。

### 7.1 `GET /transfers/config`

查询参数 `amount`（可选）：带上时返回这个金额的手续费试算（`amount`、`fee`、`cost_amount` 三个字段）。

```json
{
  "transfer_open": true,
  "transfer_enabled": true,
  "available": true,
  "min_amount": "1.00",
  "max_amount": "0.00",
  "pay_types": [{"value": "alipay", "label": "支付宝"}, {"value": "bank", "label": "银行卡"}],
  "balance": "397.00",
  "has_password": true,
  "rate_bp": "0.00",
  "fee_min": "0.00",
  "amount": "100.00",
  "fee": "0.00",
  "cost_amount": "100.00"
}
```

| 字段 | 说明 |
| --- | --- |
| `transfer_open` / `transfer_enabled` | 平台总开关 / 商户是否已开通 |
| `available` | 综合判断当前能否发起代付；为 false 时隐藏表单 |
| `min_amount` / `max_amount` | 单笔限额；`max_amount` 为 `"0.00"` 表示不限 |
| `pay_types` | 当前可用的代付方式（由已启用的通道决定） |
| `rate_bp` / `fee_min` | 手续费率与单笔最低手续费 |
| `cost_amount` | 从余额扣除的金额 = 转账金额 + 手续费 |

### 7.2 `POST /transfers`

```json
{
  "pay_type": "alipay",
  "account": "payee@example.com",
  "name": "张三",
  "amount": "50.00",
  "remark": "货款",
  "out_biz_no": "TF-10001",
  "password": "******"
}
```

| 字段 | 说明 |
| --- | --- |
| `pay_type` | `alipay`、`wxpay`、`qqpay`、`bank` |
| `account` | 收款账号，最长 128 |
| `name` | 收款人姓名，最长 64 |
| `amount` | 转账金额 |
| `remark` | 可选，最长 200 |
| `out_biz_no` | 可选的幂等键（规则同退款单号）。不传由平台生成。**建议前端在打开表单时生成一个并在重试时复用**，避免网络超时后重复转账 |
| `password` | 登录密码，见 1.5 |

成功返回代付单（字段见 7.3）。`status = 0` 表示上游处理中，稍后用 7.4 查询；上游明确失败时金额已退回余额。

平台未开放或商户未开通返回 422；余额不足、超出限额、没有可用通道返回 422（余额不足的 `code` 为 1001）。

### 7.3 `GET /transfers`、`GET /transfers/{biz_no}`

列表参数：`biz_no`、`out_biz_no`、`pay_type`、`status`（0 处理中 1 成功 2 失败）、`created_from`、`created_to`。

```json
{
  "biz_no": "2026010216300012345",
  "out_biz_no": "TF-10001",
  "pay_type": "alipay",
  "account": "payee@example.com",
  "name": "张三",
  "amount": "50.00",
  "cost_amount": "50.00",
  "status": 1,
  "source": 1,
  "remark": "货款",
  "result": "",
  "created_at": "2026-01-02T16:30:00+08:00",
  "paid_at": "2026-01-02T16:30:01+08:00",
  "confirm_package": ""
}
```

`source`：0 API 1 商户后台 2 管理后台 3 结算打款；`result` 是上游返回的结果或失败原因。

`confirm_package`：需要收款人确认才能到账的转账（微信商家转账）的确认凭据（微信为 `package_info`），只在处理中时有值。
把它交给收款人所在的公众号 / 小程序页面拉起收款确认；超期未确认上游会关单，代付单随后变为失败并退回扣款。

### 7.4 `POST /transfers/{biz_no}/query`

请求体 `{}`。向上游查询处理中的代付并返回最新的代付单。不存在或不属于当前商户返回 404。

## 8. 投诉

### 8.1 `GET /complaints`

参数：`status`（0 待处理 1 处理中 2 已完成）、`trade_no`、`created_from`、`created_to`。

分页信封另带 `pending`：当前待处理的投诉总数（可用于菜单角标）。

```json
{
  "id": 1,
  "trade_no": "2026010215040512345",
  "third_id": "200000001234567890",
  "kind": "交易纠纷",
  "title": "付款后未收到商品",
  "content": "申请退款",
  "phone": "13800000002",
  "amount": "10.00",
  "status": 0,
  "created_at": "2026-01-02T17:00:00+08:00",
  "updated_at": "2026-01-02T17:00:00+08:00"
}
```

`third_id` 是上游的投诉单号；`trade_no` 关联不到订单时为空串；`phone` 是投诉人联系方式（上游提供时）。

### 8.2 `GET /complaints/{id}`

```json
{
  "complaint": {},
  "replies": [
    {"id": 1, "author_type": 2, "author": "1000", "content": "已为您安排退款", "images": [], "created_at": "2026-01-02T17:10:00+08:00"}
  ],
  "can_reply": true
}
```

`author_type`：0 系统 1 平台 2 商户 3 投诉人。平台人员的 `author` 统一显示为「平台客服」。
`can_reply`：投诉未完成，且所在通道支持在线处理；为 false 时隐藏回复与完结按钮。

### 8.3 `POST /complaints/{id}/reply`

```json
{"content": "已为您安排退款", "images": ["https://img.example.com/proof.png"]}
```

`content` 必填，最多 1000 个字。`images` 可选，最多 9 个 http(s) 地址——目前没有图片上传接口，前端暂不要提供图片入口。

回复会先提交到上游通道，成功后才记入时间线。返回最新的投诉详情（同 8.2）。投诉已完成、上游拒绝或上游暂时不可用都返回 422，`msg` 说明原因。

### 8.4 `POST /complaints/{id}/finish`

请求体 `{}`。把投诉标记为处理完成（同步到上游），返回最新的投诉详情。重复调用无副作用。

## 9. API 接入

### 9.1 `GET /developer/info`

```json
{
  "merchant_id": 1000,
  "api_url": "https://pay.example.com/",
  "endpoints": {
    "submit": "https://pay.example.com/submit.php",
    "mapi": "https://pay.example.com/mapi.php",
    "api": "https://pay.example.com/api.php",
    "v2_submit": "https://pay.example.com/api/pay/submit",
    "v2_create": "https://pay.example.com/api/pay/create",
    "v2_query": "https://pay.example.com/api/pay/query",
    "v2_refund": "https://pay.example.com/api/pay/refund"
  },
  "key_type": 0,
  "api_key_masked": "0123****cdef",
  "public_key": "",
  "has_public_key": false,
  "platform_public_key": "MIIBIjANBgkq…",
  "platform_public_key_pem": "-----BEGIN PUBLIC KEY-----\n…\n-----END PUBLIC KEY-----\n",
  "key_login": true,
  "key_login_open": true,
  "refund_enabled": true,
  "transfer_enabled": true,
  "fee_mode": 0,
  "pay_min": null,
  "pay_max": null,
  "has_password": true,
  "domain_check": false
}
```

| 字段 | 说明 |
| --- | --- |
| `key_type` | 签名方式：0 MD5 与 RSA 均可；1 仅 RSA |
| `api_key_masked` | MD5 密钥的掩码，完整密钥用 9.3 查看 |
| `public_key` | 商户自己的 RSA 公钥（base64 DER），未配置为空串 |
| `platform_public_key` / `_pem` | 平台 RSA 公钥，商户用它验证平台的回调与响应签名 |
| `key_login` / `key_login_open` | 商户是否开启密钥登录 / 系统是否允许；后者为 false 时隐藏该设置 |
| `fee_mode` | 0 商户承担手续费 1 买家承担 |
| `pay_min` / `pay_max` | 该商户的单笔限额，`null` 表示跟随系统设置 |
| `domain_check` | 系统是否校验授权支付域名；为 false 时域名列表只是登记，不影响下单 |

### 9.2 `GET /developer/pay-types`

```json
{
  "fee_mode": 0,
  "items": [
    {
      "pay_type_id": 1,
      "name": "alipay",
      "show_name": "支付宝",
      "device": 0,
      "available": true,
      "rate_min": "99.40",
      "rate_max": "99.40",
      "fee_rate_min": "0.60",
      "fee_rate_max": "0.60"
    }
  ]
}
```

`rate_*` 是商户分成比例，`fee_rate_*` 是手续费率（= 100% − 分成比例）。不同通道费率不一致时给出区间，两端相等时只显示一个值。
`available` 为 false 表示当前没有可用通道。数值仅供展示，实际以下单时选中的通道为准。

### 9.3 `POST /developer/key/reveal`

`{"password": "******"}` → `{"api_key": "完整的 MD5 密钥"}`。每次查看都会记入审计日志。前端不要把返回值写入本地存储。

### 9.4 `POST /developer/key/reset`

`{"password": "******"}` → `{"api_key": "新密钥"}`。旧密钥立即失效；该商户的其它登录会话同时下线，当前会话保留。

### 9.5 `PUT /developer/key-type`

`{"key_type": 1, "password": "******"}` → `{"key_type": 1}`。切换到「仅 RSA」前必须先配置公钥，否则 422。

### 9.6 `PUT /developer/public-key`

`{"public_key": "PEM 或 base64 文本", "password": "******"}` → `{"public_key": "规整后的 base64", "has_public_key": true}`。

必须是 2048～4096 位、公开指数为 65537（OpenSSL 等工具的默认值）的 RSA 公钥，否则 400。传空串表示清除；签名方式为「仅 RSA」时不能清除（422）。

### 9.7 `PUT /developer/key-login`

`{"enabled": true, "password": "******"}` → `{"key_login": true}`。登录邮箱尚未验证归属时不能开启（422 / 1104，先按 11.4 验证邮箱）；关闭不受限。

### 9.8 授权域名

- `GET /developer/domains` → `{"items": [{"id": 1, "domain": "shop.example.com", "status": 0, "created_at": "…"}], "max": 20, "domain_check": false}`。
  `status`：0 待审核 1 已通过 2 已拒绝。不分页。
- `POST /developer/domains`，`{"domain": "https://shop.example.com/"}` → 新建的域名对象。可以粘贴带协议、端口、路径的地址，
  服务端规整为小写主机名。不接受 IP、单段主机名、通配符。重复添加返回 409，超过 `max` 个返回 422。新域名为待审核状态。
- `DELETE /developer/domains/{id}` → `null`。不存在或不属于当前商户返回 404。

## 10. 收款工具

### 10.1 `GET /tools/config`

```json
{
  "test_pay_open": true,
  "test_pay_max_amount": "100.00",
  "recharge_open": true,
  "recharge_min_amount": "1.00",
  "recharge_max_amount": "0.00",
  "pay_types": [{"name": "alipay", "show_name": "支付宝"}],
  "balance": "347.00",
  "active": true
}
```

`recharge_max_amount` 为 `"0.00"` 表示不限；`pay_types` 是当前有可用通道的支付方式；`active` 为 false（账号非正常状态）时两个功能都不可用。

### 10.2 `POST /tools/test-pay`、`POST /tools/recharge`

```json
{"amount": "1.00", "pay_type": "alipay"}
```

`pay_type` 可选；不传则进入收银台由付款人选择。测试支付金额不超过 `test_pay_max_amount`；充值金额在
`recharge_min_amount` 与 `recharge_max_amount` 之间。

```json
{"trade_no": "2026010218000012345", "amount": "1.00", "pay_url": "https://pay.example.com/pay/submit/2026010218000012345/35a2df7e066223414f87"}
```

前端在新窗口打开 `pay_url` 完成支付。充值订单支付成功后余额才会增加。功能未开放返回 422，待审核 / 停用的账号返回 403。

注意：平台可以指定一个专门的「测试收款商户」。这种情况下测试订单记在该商户名下，发起人在自己的订单列表里看不到它。

### 10.3 `GET /tools/paycode`

```json
{
  "url": "https://pay.example.com/paypage/1000/3dc37a9e438dea25fef9",
  "qrcode": "data:image/png;base64,…",
  "qrcode_url": "/merchant/api/tools/paycode.png",
  "pay_status": 1,
  "site_name": "示例支付"
}
```

`url` 是固定收款码地址，`qrcode` 是它的二维码（可直接作为 `<img src>`）。`pay_status = 0` 表示商户收款已关闭，扫码后无法付款。

### 10.4 `GET /tools/paycode.png`

返回二维码 PNG。查询参数：`size`（边长像素，120–1024，默认 360）、`download=1`（作为附件下载）。

## 11. 账户设置

### 11.1 `GET /account/profile`

```json
{
  "id": 1000,
  "group_id": 0,
  "group_name": "默认用户组",
  "email": "merchant@example.com",
  "phone": "13800000001",
  "qq": "",
  "site_url": "",
  "balance": "347.00",
  "status": 1,
  "pay_status": 1,
  "settle_status": 1,
  "settle_type": 1,
  "settle_account": "payee@example.com",
  "settle_name": "张三",
  "key_type": 0,
  "key_login": true,
  "refund_enabled": true,
  "transfer_enabled": true,
  "fee_mode": 0,
  "pay_min": null,
  "pay_max": null,
  "totp_enabled": false,
  "has_password": true,
  "last_login_at": "2026-01-02T15:00:00+08:00",
  "created_at": "2025-12-01T10:00:00+08:00"
}
```

`pay_status` / `settle_status`：平台对该商户的收款 / 结算开关（0 关闭 1 正常），只读。

### 11.2 `PUT /account/profile`

```json
{"phone": "13900000001", "qq": "10001", "site_url": "https://shop.example.com", "password": "******"}
```

只修改请求里出现的字段，返回更新后的资料（同 11.1）。

- `qq`：5–12 位数字，空串为清除；`site_url`：`http(s)://` 开头的完整地址，空串为清除。这两项不需要密码。
- `phone`：**本接口不能把手机号改成别的号码**——绑定 / 更换手机号必须走 `POST /account/phone`（短信验证码，见 14.5），
  否则返回 422「修改手机号需要短信验证…」。传入与当前相同的号码会被忽略（便于前端整表提交）；传空串表示清空手机号，
  需要 `password`（见 1.5），没有绑定邮箱的账号不能清空。
- 邮箱、结算账号、余额、状态等不能通过这个接口修改。

### 11.3 `POST /account/password`

```json
{"old_password": "******", "new_password": "新密码"}
```

成功后其它会话下线，当前会话保留。原密码错误返回 422 / 1101；新密码 8–128 个字符，不能与原密码相同。

**尚未设置密码的账号**（`has_password = false`，如只用密钥登录的导入商户）首次设置时不传 `old_password`，
改传发往账号**绑定邮箱**或**已验证手机号**的验证码（二选一），验证码用 `POST /auth/send-code`（`scene = "reset"`，
`email` / `phone` 填账号自己的邮箱 / 手机号）获取：

```json
{"new_password": "新密码", "email_code": "12345678"}
{"new_password": "新密码", "sms_code": "123456"}
```

验证码错误返回 422 / 1103；没有带验证码返回 400。账号既没有绑定邮箱、也没有已验证的手机号时返回 422，
不能自助设置，由平台在管理后台重置登录密码。

> 商户密钥（`key`）**不能**作为首次设置密码的凭据：会话本身可能就是用密钥登录得到的，再用同一个密钥设置密码
> 等于没有验证，泄露的 API 密钥会被升级成对账号的完全控制。早期版本接受 `key`，现在带 `key` 的请求按「没有带验证码」处理。

### 11.4 `POST /account/email`

```json
{"email": "new@example.com", "email_code": "123456", "password": "******"}
```

先用 `POST /auth/send-code`（`scene = "bind"`）向新邮箱发验证码。成功后其它会话下线。
当前邮箱尚未验证（会话里 `email_unverified = true`）时，`email` 可以填当前邮箱：流程相同，效果是补做归属验证。
验证码错误返回 422 / 1103；邮箱已被其它账号使用返回 409（只在验证码正确后才提示）。

### 11.5 二次验证（TOTP）

1. `POST /account/totp/setup`，`{"password": "******"}` →

   ```json
   {"secret": "PVZNSBCMANCZLTC4CAYNSAAFJZSBL7NK", "otpauth_url": "otpauth://totp/…", "qrcode": "data:image/png;base64,…", "expires_in": 600}
   ```

   展示二维码与密钥供验证器 App 扫描。此时还没有生效，10 分钟内需要完成第 2 步。
2. `POST /account/totp/enable`，`{"code": "123456"}` → `{"totp_enabled": true}`。动态码错误返回 422；连续错 5 次需要重新从第 1 步开始。
   成功后其它会话下线。
3. `POST /account/totp/disable`，`{"password": "******", "code": "123456"}` → `{"totp_enabled": false}`。
   需要登录密码和当前的动态码。成功后其它会话下线。

同一个动态码在有效期内只能用一次：绑定后立即用同一个码登录会被拒绝，等验证器刷新出下一个码即可。

### 11.6 `GET /account/login-logs`

参数：`page`、`page_size`、`action`（`login` 或 `login_fail`，不传为全部）。

```json
{"id": 2, "action": "login", "success": true, "method": "password", "reason": "", "ip": "203.0.113.10", "created_at": "2026-01-02T15:00:00+08:00"}
```

`method`：`password` 或 `key`（成功登录时）。`reason`（失败时）：`bad_password`、`bad_totp`、`bad_key`、`banned`、`key_login_disabled`。

### 11.7 会话管理

- `GET /account/sessions` →

  ```json
  {"items": [{"id": "8fff1c9f610e6bb0", "ip": "203.0.113.10", "ua": "Mozilla/5.0 …", "created_at": "…", "expires_at": "…", "current": true}]}
  ```

  `current` 标记发起本次请求的会话。
- `DELETE /account/sessions/{id}` → `null`。下线指定会话。不能下线当前会话（422，请用退出登录）；`id` 不存在返回 404。
- `POST /account/sessions/revoke-others`，`{}` → `{"revoked": 2}`。下线除当前会话外的全部会话。

## 12. 路由一览

核心接口共 59 个，扩展功能的接口列在表末（商户增值 21 个，见第 13 节；账户与触达 20 个，见第 14 节；分账与子通道 15 个，见第 15 节；交易统计 3 个，见第 16 节；商户进件 17 个，见第 17 节）。「登录」列为「是」的接口未登录返回 401；「密码」列为「是」的接口需要二次验证登录密码。

| 方法 | 路径 | 登录 | 密码 | 说明 |
| --- | --- | --- | --- | --- |
| GET | `/auth/config` | 否 | | 公开开关 |
| POST | `/auth/login` | 否 | | 登录 |
| POST | `/auth/logout` | 否 | | 退出 |
| POST | `/auth/send-code` | 否（`bind` 需要） | | 发送邮箱验证码（填 `phone` 时发短信验证码，见 14.2） |
| POST | `/auth/register` | 否 | | 注册 |
| POST | `/auth/reset-password` | 否 | | 找回密码 |
| GET | `/auth/session` | 是 | | 当前会话 |
| GET | `/overview` | 是 | | 概览 |
| GET | `/announcements` | 是 | | 公告 |
| GET | `/dict` | 是 | | 枚举字典 |
| GET | `/orders` | 是 | | 订单列表 |
| GET | `/orders/export` | 是 | | 导出 CSV |
| GET | `/orders/{trade_no}` | 是 | | 订单详情 |
| POST | `/orders/{trade_no}/refund` | 是 | 是 | 发起退款 |
| POST | `/orders/{trade_no}/renotify` | 是 | | 重发通知 |
| GET | `/refunds` | 是 | | 退款记录 |
| GET | `/refunds/{refund_no}` | 是 | | 退款详情 |
| GET | `/balance-records` | 是 | | 资金明细 |
| GET | `/notify-tasks` | 是 | | 通知记录 |
| GET | `/settle/config` | 是 | | 结算规则与试算 |
| PUT | `/settle/account` | 是 | 是 | 设置结算账号 |
| POST | `/settle/apply` | 是 | 是 | 申请结算 |
| GET | `/settlements` | 是 | | 结算记录 |
| GET | `/settlements/{id}` | 是 | | 结算单详情 |
| GET | `/transfers/config` | 是 | | 代付配置与试算 |
| GET | `/transfers` | 是 | | 代付记录 |
| POST | `/transfers` | 是 | 是 | 发起代付 |
| GET | `/transfers/{biz_no}` | 是 | | 代付详情 |
| POST | `/transfers/{biz_no}/query` | 是 | | 查询代付结果 |
| GET | `/complaints` | 是 | | 投诉列表 |
| GET | `/complaints/{id}` | 是 | | 投诉详情 |
| POST | `/complaints/{id}/reply` | 是 | | 回复投诉 |
| POST | `/complaints/{id}/finish` | 是 | | 完结投诉 |
| GET | `/developer/info` | 是 | | 接入信息 |
| GET | `/developer/pay-types` | 是 | | 支付方式与费率 |
| POST | `/developer/key/reveal` | 是 | 是 | 查看密钥 |
| POST | `/developer/key/reset` | 是 | 是 | 重置密钥 |
| PUT | `/developer/key-type` | 是 | 是 | 切换签名方式 |
| PUT | `/developer/public-key` | 是 | 是 | 设置 RSA 公钥 |
| PUT | `/developer/key-login` | 是 | 是 | 开关密钥登录 |
| GET | `/developer/domains` | 是 | | 授权域名列表 |
| POST | `/developer/domains` | 是 | | 添加授权域名 |
| DELETE | `/developer/domains/{id}` | 是 | | 删除授权域名 |
| GET | `/tools/config` | 是 | | 工具开关与限额 |
| POST | `/tools/test-pay` | 是 | | 测试支付下单 |
| POST | `/tools/recharge` | 是 | | 余额充值下单 |
| GET | `/tools/paycode` | 是 | | 固定收款码 |
| GET | `/tools/paycode.png` | 是 | | 收款码图片 |
| GET | `/account/profile` | 是 | | 商户资料 |
| PUT | `/account/profile` | 是 | 清空手机号时 | 修改资料（不能改手机号） |
| POST | `/account/email` | 是 | 是 | 更换邮箱 |
| POST | `/account/password` | 是 | 原密码（首次设置为邮箱 / 短信验证码） | 修改密码 |
| POST | `/account/totp/setup` | 是 | 是 | 开始绑定二次验证 |
| POST | `/account/totp/enable` | 是 | | 确认绑定 |
| POST | `/account/totp/disable` | 是 | 是 | 解绑二次验证 |
| GET | `/account/login-logs` | 是 | | 登录日志 |
| GET | `/account/sessions` | 是 | | 会话列表 |
| DELETE | `/account/sessions/{id}` | 是 | | 下线会话 |
| POST | `/account/sessions/revoke-others` | 是 | | 下线其它会话 |
| GET | `/inner-transfer/config` | 是 | | 站内转账规则（扩展：商户增值，见第 13 节） |
| POST | `/inner-transfer/payee` | 是 | | 查找收款方 |
| GET | `/inner-transfers` | 是 | | 站内转账记录 |
| POST | `/inner-transfers` | 是 | 是 | 站内转账 |
| GET | `/inner-transfers/{transfer_no}` | 是 | | 站内转账详情 |
| GET | `/group` | 是 | | 用户组与可购买的组 |
| GET | `/group/quote` | 是 | | 购买报价 |
| POST | `/group/buy` | 是 | 是 | 购买 / 续费 / 更换用户组 |
| GET | `/group/orders` | 是 | | 用户组购买记录 |
| GET | `/deposit` | 是 | | 保证金状态 |
| GET | `/deposit/records` | 是 | | 保证金流水 |
| POST | `/deposit/pay` | 是 | 是 | 从余额缴纳保证金 |
| GET | `/invite` | 是 | | 邀请链接与返利概览 |
| GET | `/invite/invitees` | 是 | | 我邀请的商户 |
| GET | `/invite/rebates` | 是 | | 返利明细 |
| GET | `/invite/codes` | 是 | | 我的邀请码 |
| POST | `/invite/codes` | 是 | | 生成邀请码 |
| DELETE | `/invite/codes/{id}` | 是 | | 删除未使用的邀请码 |
| GET | `/realname` | 是 | | 实名状态 |
| POST | `/realname` | 是 | 是 | 提交实名资料 |
| POST | `/realname/withdraw` | 是 | | 撤回待审核的申请 |
| POST | `/auth/oauth/{provider}/start` | 否 | | 发起微信 / 支付宝快捷登录（扩展：账户与触达，见第 14 节） |
| GET | `/auth/oauth/{provider}/callback` | 否 | | 第三方授权回调（前端不直接调用） |
| POST | `/auth/oauth/{provider}/confirm` | 否 | | 扫码确认页的表单提交（前端不直接调用） |
| POST | `/auth/oauth/finish` | 否 | | 兑换授权结果（轮询） |
| POST | `/auth/oauth/register` | 否 | | 用未绑定的第三方账号注册 |
| GET | `/account/oauth` | 是 | | 第三方账号绑定状态 |
| POST | `/account/oauth/{provider}/bind` | 是 | 是 | 发起绑定 |
| DELETE | `/account/oauth/{provider}` | 是 | 是 | 解绑 |
| GET | `/account/phone` | 是 | | 手机号与验证状态 |
| POST | `/account/phone` | 是 | 是 | 绑定 / 更换 / 验证手机号（短信验证码） |
| GET | `/notice/config` | 是 | | 通知渠道与可订阅事件 |
| GET | `/notice/receivers` | 是 | | 接收地址列表 |
| POST | `/notice/receivers` | 是 | 是 | 添加接收地址 |
| PUT | `/notice/receivers/{id}` | 是 | 是 | 修改接收地址 |
| DELETE | `/notice/receivers/{id}` | 是 | 是 | 删除接收地址 |
| POST | `/notice/receivers/{id}/test` | 是 | | 测试发送 |
| GET | `/notice/subscriptions` | 是 | | 订阅列表 |
| PUT | `/notice/subscriptions/{event}` | 是 | 订阅已启用时 | 保存订阅 |
| GET | `/notice/deliveries` | 是 | | 通知投递记录 |
| POST | `/notice/deliveries/{id}/resend` | 是 | | 重发 |
| GET | `/sub-channels` | 是 | | 我的子通道（扩展：分账与子通道，见第 15 节） |
| GET | `/sub-channels/config` | 是 | | 自助添加子通道的开放状态与可选通道 |
| GET | `/sub-channels/{id}` | 是 | | 子通道详情 |
| POST | `/sub-channels` | 是 | 是 | 自助新增子通道 |
| PUT | `/sub-channels/{id}` | 是 | 是 | 修改子通道 |
| POST | `/sub-channels/{id}/status` | 是 | | 启用 / 停用子通道 |
| DELETE | `/sub-channels/{id}` | 是 | | 删除自助添加的子通道 |
| GET | `/profit-share/config` | 是 | | 分账配置（是否允许自行配置接收方、可选通道） |
| GET | `/profit-share/orders` | 是 | | 分账记录 |
| GET | `/profit-share/orders/{share_no}` | 是 | | 分账记录详情 |
| GET | `/profit-share/receivers` | 是 | | 我配置的分账接收方 |
| GET | `/profit-share/receivers/{id}` | 是 | | 分账接收方详情 |
| POST | `/profit-share/receivers` | 是 | 是 | 添加分账接收方 |
| PUT | `/profit-share/receivers/{id}` | 是 | 是 | 修改分账接收方 |
| DELETE | `/profit-share/receivers/{id}` | 是 | | 删除分账接收方 |
| GET | `/stats/daily` | 是 | | 每日交易统计（见第 16 节） |
| GET | `/stats/daily/export` | 是 | | 每日交易统计导出 CSV |
| GET | `/stats/region` | 是 | | 地区数据统计 |
| GET | `/applyments/channels` | 是 | | 可申请的进件渠道（扩展：商户进件，见第 17 节） |
| GET | `/applyments/form` | 是 | | 进件表单 |
| GET | `/applyments/banks` | 是 | | 开户银行 |
| GET | `/applyments/branches` | 是 | | 开户支行 |
| GET | `/applyments/regions` | 是 | | 省市 |
| POST | `/applyments/upload` | 是 | | 上传进件材料（multipart） |
| GET | `/applyments/files/{id}` | 是 | | 读取进件材料 |
| GET | `/applyments` | 是 | | 我的进件 |
| GET | `/applyments/{id}` | 是 | | 进件详情 |
| POST | `/applyments` | 是 | `submit = true` 时 | 新建进件（可同时提交） |
| PUT | `/applyments/{id}` | 是 | `submit = true` 时 | 修改草稿 / 被驳回的进件 |
| POST | `/applyments/{id}/submit` | 是 | 是 | 提交上游（首次提交扣进件费） |
| POST | `/applyments/{id}/query` | 是 | | 查询进度 |
| POST | `/applyments/{id}/op` | 是 | 是 | 执行插件操作 |
| POST | `/applyments/{id}/pay-status` | 是 | 是 | 开关支付 |
| DELETE | `/applyments/{id}` | 是 | | 删除草稿 / 已取消的进件 |
| GET | `/mch-risks` | 是 | | 商户管控记录 |

## 13. 商户增值（扩展）

站内转账、用户组购买、保证金、邀请返利、实名认证。各功能由平台在后台的系统设置里开关；**未开放时相关写接口返回 422 / 1401**，
读接口照常返回（带 `open` 字段，前端据此隐藏或置灰入口）。

新增的错误码：

| HTTP | code | 含义 |
| --- | --- | --- |
| 422 | 1401 | 功能未开放 |
| 422 | 1402 | 超出限额（单笔最小 / 最大、日累计、邀请码数量） |
| 409 | 1403 | 请求编号 `request_id` 已被一笔内容不同的请求用过：请刷新页面生成新的编号 |
| 422 | 1404 | 需要先完成实名认证（如：平台要求实名后才能结算时，站内转账转出也被禁止） |

**请求编号（幂等）**：转账、购买用户组、缴纳保证金都要求前端生成 `request_id`（8 ~ 64 位字母、数字、`_`、`-`，
建议打开确认弹窗时生成一个 UUID，重试时沿用同一个）。同一商户用同一编号重复提交、内容相同时只执行一次，
响应里 `replayed = true` 并返回第一次的结果；内容不同返回 409 / 1403。

**二次验证**：转账、购买用户组、缴纳保证金、提交实名都要求请求体带登录密码 `password`，规则同 1.5（错误 422 / 1101，锁定 429 / 1003，
没有密码 422 / 1102）。接口会先做不消耗验证次数的检查（参数、功能开关、报价、余额）再校验密码。

**限速**（按商户）：`POST /inner-transfer/payee` 20 次 / 分钟；`POST /inner-transfers`、`POST /group/buy`、`POST /deposit/pay`、
`POST /realname` 各 10 次 / 分钟；`POST /invite/codes` 20 次 / 分钟。

**资金明细**：新增的流水类型已加入 `GET /dict` 的 `balance_biz_type`：`inner_transfer_out` 站内转账转出、`inner_transfer_fee` 站内转账手续费、
`inner_transfer_in` 站内转账转入、`group_buy` 购买用户组、`deposit_in` 划入保证金、`deposit_out` 保证金转回、`invite_rebate` 邀请返利、
`invite_reverse` 邀请返利冲回。

**被系统限制的功能**：`GET /deposit`、`GET /realname` 里的 `restricted` 列出被平台规则自动关闭的功能，前端可据此提示原因：

```json
[{"feature": "settle", "reasons": ["realname", "deposit"], "since": "2026-01-02T15:04:05+08:00"}]
```

`feature`：`pay` 收款、`settle` 结算、`transfer` 代付；`reasons`：`realname` 未实名、`deposit` 保证金未缴足。条件满足后约 1 分钟内自动恢复
（实名通过、主动缴足时立即恢复）。

### 13.1 站内转账

用余额给其它商户转账，收款方立即到账；手续费由付款方在转账金额之外另付。

`GET /inner-transfer/config`：

```json
{"open": true, "min": "1.00", "max": "0.00", "day_limit": "5000.00", "rate_bp": "0.50",
 "day_used": "100.00", "day_left": "4900.00", "balance": "880.00", "has_password": true}
```

`max`、`day_limit` 为 `"0.00"` 表示不限，此时 `day_left` 为 `null`。手续费 = 金额 × `rate_bp`%，四舍五入到分。

`POST /inner-transfer/payee`：`{"account": "商户 ID、邮箱或手机号"}`。返回遮挡后的收款方信息，供用户确认：

```json
{"id": 1001, "name": "**丰", "account": "s***@example.com"}
```

`name` 优先取对方的实名姓名 / 企业名称，其次结算户名，都没有时为空串。找不到、对方状态异常一律 404；填自己返回 422。

`POST /inner-transfers`：

```json
{"to_id": 1001, "amount": "100.00", "remark": "货款", "request_id": "7c9e6679-7425-40de-944b-e07fc1f90ae7", "password": "******"}
```

- `to_id` 取 `payee` 返回的 `id`；`remark` 最长 100 字，双方都能看到。
- 失败：未开放 422 / 1401；低于最小、超过最大或日累计上限 422 / 1402（`msg` 里有今日剩余额度）；余额不足（含手续费）422 / 1001；
  收款方不存在或已停用 404；被平台限制结算时 422 / 1404（未实名）或 422（保证金未缴足）；平台关闭了本商户的结算权限时 422「该商户的结算功能已关闭，暂不能转出资金」；请求编号冲突 409 / 1403。
- 成功返回转账项（见下），`replayed` 表示是否为重复提交。

转账项（本商户视角）：

```json
{"transfer_no": "2026010215040512345", "direction": "out", "counterparty_id": 1001, "counterparty_name": "**丰",
 "amount": "100.00", "fee": "0.50", "total": "100.50", "remark": "货款", "created_at": "…", "replayed": false}
```

`direction`：`out` 转出 / `in` 转入；`amount` 是收款方到账金额；`fee` 只对转出方有值；`total` 是本方余额的变动额
（转出 = `amount + fee`，转入 = `amount`）。`replayed` 只在创建接口里有意义，列表里恒为 `false`。

`GET /inner-transfers`：参数 `direction`（`out` / `in`，不传为全部）、`transfer_no`、`created_from`、`created_to`（默认与跨度限制同 1.4）。
`GET /inner-transfers/{transfer_no}`：本商户是付款方或收款方才可见，否则 404。

### 13.2 用户组购买

`GET /group`：

```json
{"open": true, "max_periods": 12,
 "current": {"group_id": 2, "name": "VIP", "purchased": true, "expire_at": "2026-03-01T10:00:00+08:00"},
 "plans": [{"group_id": 2, "name": "VIP", "price": "30.00", "duration_days": 30, "sort": 0, "description": "…",
            "rates": [{"pay_type": "alipay", "show_name": "支付宝", "rate_bp": "99.40"}], "current": true,
            "quote": {报价}, "unavailable": ""}]}
```

- `current.purchased = false` 表示当前组是默认组或平台指定的组（不会到期）；`expire_at` 为 `null` 表示永久或不适用。
- `plans` 只列出平台设为可购买的组（未开放时为空数组）。`duration_days` 为每个周期的天数，0 表示永久有效。
  `rates` 是该组单独设置了分成比例的支付方式（`rate_bp` 为商户分成比例，如 99.40% 即手续费 0.6%）。
- `quote` 是购买 1 个周期的报价；不能购买时为 `null`，原因在 `unavailable`（如「您已在该用户组，无需购买」「当前用户组已是永久有效，无需续费」）。

`GET /group/quote?group_id=2&periods=3`：报价（不落库）：

```json
{"kind": 3, "kind_name": "更换", "group_id": 3, "periods": 1, "unit_price": "90.00", "duration_days": 30,
 "total": "90.00", "credit": "80.00", "amount": "10.00", "expire_before": "…", "expire_after": "…"}
```

`kind`：1 购买、2 续费、3 更换。`credit` 为原组剩余时长折抵的金额，`amount = total − credit` 是实际从余额扣除的金额；
`expire_after` 为购买后的到期时间（`null` = 永久）。规则：

- 购买：到期 = 现在 + 周期数 × 周期天数；到期后回到购买前所在的组。
- 续费（买当前所在的组）：在原到期时间上顺延。
- 更换（已有未到期的买来的组时买另一个组）：新组从现在起算；平台开启折抵时，原组剩余时长按已付金额折算抵扣（不找零，多余部分作废）；续费时原有时长的价值不随之后的调价变化。

`POST /group/buy`：`{"group_id": 3, "periods": 1, "request_id": "…", "password": "******"}`。
失败：不存在或不可购买 404；未开放 422 / 1401；数量超出 400；余额不足 422 / 1001。成功返回购买记录（下同）并带 `replayed`。
购买成功后费率立即按新组生效。

`GET /group/orders`：参数 `kind`（1 购买 2 续费 3 更换 4 到期回落）。项：

```json
{"order_no": "…", "kind": 1, "kind_name": "购买", "group_id": 2, "group_name": "VIP", "from_group_id": 0, "periods": 2,
 "unit_price": "30.00", "duration_days": 30, "credit": "0.00", "amount": "60.00",
 "expire_before": null, "expire_after": "…", "created_at": "…", "replayed": false}
```

### 13.3 保证金

保证金单独记账，不计入可用余额，不能结算、代付或转账。未缴足时，平台可能按比例从订单收入中自动划入（`rate_bp`），
也可以主动从余额缴纳；平台开启「未缴足关闭结算」时，结算与代付在缴足前不可用。退还与扣罚由平台操作。

`GET /deposit`：

```json
{"open": true, "required": "500.00", "balance": "120.00", "shortfall": "380.00", "rate_bp": "10.00",
 "available_balance": "880.00", "restricted": [], "has_password": true}
```

`required` 应缴额度（0 表示不需要保证金），`balance` 已缴，`shortfall` 还需缴纳，`available_balance` 为可用余额。

`GET /deposit/records`：参数 `biz_type`（`order_hold` 订单收入划入、`pay_in` 主动缴纳、`refund` 退还到余额、`offset` 抵扣欠款、`penalty` 扣罚）、
`trade_no`、`created_from`、`created_to`。项：

```json
{"id": 3, "direction": 1, "amount": "10.00", "balance_before": "110.00", "balance_after": "120.00", "biz_type": "order_hold",
 "biz_type_name": "订单收入划入", "trade_no": "2026010215040512345", "remark": "订单收入按 10.00% 划入", "created_at": "…"}
```

`direction`：1 增加 2 减少。

`POST /deposit/pay`：`{"amount": "100.00", "request_id": "…", "password": "******"}`。金额不能超过 `shortfall`（已缴足 422）；
余额不足 422 / 1001；未开放 422 / 1401。返回 `{"record": {流水项}, "replayed": false}`。

### 13.4 邀请返利

`GET /invite`：

```json
{"rules": {"open": true, "rate_bp": "20.00", "base": "profit", "cap_profit": true, "valid_days": 365, "cap_amount": "0.00",
           "settle_days": 7, "group_rate_bp": "10.00"},
 "code": "K7Q2M9XA", "link": "https://pay.example.com/merchant/register?ref=K7Q2M9XA",
 "invitee_count": 3, "rebate_pending": "1.20", "rebate_settled": "30.00",
 "code_required": false, "code_quota": 0, "code_unused": 0}
```

- `link` 是邀请链接（推广码 `ref`）。注册页应读取地址栏的 `ref` 参数，在 `POST /auth/register` 的请求体里原样带上 `"ref": "K7Q2M9XA"`
  （可选字段，无效的推广码会被忽略，不影响注册）。
- `rules.base`：`profit` 按平台利润、`fee` 按平台手续费、`amount` 按订单金额计算；`rate_bp` 为比例；`valid_days` 为 0 表示长期；
  `cap_amount` 为 `"0.00"` 表示每个被邀请商户的累计返利不封顶；`settle_days` 为返利入账的延迟天数；`group_rate_bp` 为被邀请商户购买用户组的返利比例。
- `code_required`：平台开启了「注册需要邀请码」；`code_quota > 0` 时商户可以自行生成一次性邀请码（最多同时持有 `code_quota` 个未使用的），
  新商户用你的邀请码注册即成为你邀请的商户。

`GET /invite/invitees`：我邀请的商户（账号遮挡）：

```json
{"id": 1001, "account": "n***@example.com", "status": 1, "registered_at": "…", "bound_at": "…", "rebate_total": "3.40"}
```

`GET /invite/rebates`：参数 `kind`（1 订单返利 2 用户组购买返利）、`status`（0 待入账 1 已入账 2 已取消）、`created_from`、`created_to`。
分页结构另带 `summary`：`{"pending": "1.20", "settled": "30.00"}`。项（不含被邀请商户的订单号与订单金额）：

```json
{"id": 8, "invitee_id": 1001, "kind": 1, "kind_name": "订单返利", "rate_bp": "20.00", "amount": "1.00", "reversed": "0.40",
 "net": "0.60", "status": 1, "status_name": "已入账", "settle_at": "…", "settled_at": "…", "created_at": "…"}
```

被邀请商户的订单退款时返利按比例冲回（`reversed`）：待入账的直接少记，已入账的会从你的余额中扣回（资金明细类型 `invite_reverse`）。
余额不足时先扣到 0，余下的记为欠款，之后余额有入账时继续扣回。返利入账至少延迟 1 天（`settle_days`，默认 7 天）。
被邀请商户走「商户直清」通道的订单，只有平台实际收到了手续费（订单入账时被邀请商户余额不为负）才产生返利；
到期入账时被邀请商户的余额为负（欠平台手续费），这笔返利暂缓入账，约 1 小时后再检查，直到其余额恢复。

`GET /invite/codes`：项 `{"id": 3, "code": "M8PU3JH6F77Q", "status": 0, "used": false, "created_at": "…", "used_at": null}`。
`POST /invite/codes`（请求体 `{}`）：生成一个，返回同样的项；`code_quota = 0` 时 422 / 1401，达到上限 422 / 1402。
`DELETE /invite/codes/{id}`：只能删除自己未使用的邀请码，否则 404。

### 13.5 实名认证

平台人工审核，只收文本资料（不上传证件照片）。证件号加密保存，接口只返回遮挡值。

`GET /realname`：

```json
{"open": true, "corp_open": true, "require_pay": false, "require_settle": true, "verified": false,
 "current": null, "latest": {实名项}, "restricted": [{"feature": "settle", "reasons": ["realname"], "since": "…"}], "has_password": true}
```

`require_pay` / `require_settle`：平台要求实名后才能收款 / 结算与代付。`current` 为当前生效的实名，`latest` 为最近一次申请（可能就是 `current`）。实名项：

```json
{"id": 3, "kind": 1, "kind_name": "个人", "name": "张三", "id_type": 1, "id_no_mask": "110***********1234",
 "corp_name": "", "corp_no_mask": "", "status": 2, "status_name": "已驳回", "reason": "姓名与证件不符",
 "created_at": "…", "reviewed_at": "…"}
```

`kind`：1 个人、2 企业、9 平台豁免；`status`：0 待审核、1 已通过、2 已驳回（`reason` 为驳回原因）、3 已撤回、4 已失效（被新的认证替代或被平台撤销）。

`POST /realname`：

```json
{"kind": 1, "name": "张三", "id_type": 1, "id_no": "11010119900307123X", "corp_name": "", "corp_no": "", "password": "******"}
```

- `id_type`：1 居民身份证（校验 18 位格式、校验位与出生日期）、2 护照、3 其它证件（5 ~ 30 位字母数字）。
- 企业认证（`kind = 2`）另需 `corp_name` 与 `corp_no`（18 位统一社会信用代码或 15 位注册号）；`name` 填法定代表人或经办人。`corp_open = false` 时 422。
- 已有待审核的申请 409；已通过实名的可以再次提交（如个人升级为企业），新的申请通过后旧的自动失效。
- 返回新建的实名项（`status = 0`）。

`POST /realname/withdraw`（请求体 `{}`）：撤回待审核的申请；没有待审核的 404。

## 14. 账户与触达（扩展）

短信验证码（手机号注册 / 登录 / 找回密码 / 绑定手机号）、第三方快捷登录（微信 / 支付宝）、消息通知。
**对第 2 节已有接口的改动全部是新增的可选字段，旧的请求与响应不变。**

新增的错误码：

| HTTP | code | 含义 |
| --- | --- | --- |
| 422 | 1103 | 验证码错误或已过期（短信验证码沿用邮箱验证码的业务码，`msg` 为「短信验证码错误或已过期」） |
| 400 | 1201 | 快捷登录请求（state）已失效：重新发起 |
| 400 | 1202 | 第三方绑定票据（bind_ticket）无效或已过期：重新授权 |
| 422 | 1203 | 该快捷登录方式未开放或平台配置不完整 |
| 502 | 502 | 短信发送失败（服务商拒绝或网络错误），可以稍后重试 |
| 503 | 503 | 短信服务尚未配置（生产环境）；非生产环境未配置时验证码只写入服务端日志，接口照常成功 |

### 14.1 `GET /auth/config` 新增字段

```json
{
  "reg_mode": "both",
  "sms_ready": true,
  "sms_login_open": true,
  "oauth_wechat": true,
  "oauth_alipay": false,
  "oauth_unbound_mode": "bind"
}
```

| 字段 | 说明 |
| --- | --- |
| `reg_mode` | 注册方式：`email` 只能邮箱注册（默认）、`phone` 只能手机号注册、`both` 两者任选 |
| `sms_ready` | 短信验证码是否可用。为 false 时隐藏手机号注册、短信登录、短信找回密码、绑定手机号 |
| `sms_login_open` | 是否显示「短信验证码登录」（已含 `sms_ready`） |
| `oauth_wechat` / `oauth_alipay` | 是否显示微信 / 支付宝快捷登录按钮 |
| `oauth_unbound_mode` | 第三方账号未绑定时：`bind` 只能登录已有账号后绑定；`register` 还允许直接注册新账号（已含「开放注册」判断） |

### 14.2 `POST /auth/send-code` 发送短信验证码

```json
{"phone": "13800000001", "scene": "login"}
```

`phone` 与 `email` 二选一（都填返回 400）。只支持中国大陆 11 位手机号。`scene`：

| scene | 用途 | 说明 |
| --- | --- | --- |
| `register` | 手机号注册 | 要求开放注册且 `reg_mode` 不是 `email`，否则 422 |
| `login` | 短信登录 | 要求 `sms_login_open`；号码没有对应的**已验证**账号时同样返回成功但不发短信 |
| `reset` | 找回密码 | 号码没有对应的已验证账号时同样返回成功但不发短信 |
| `bind` | 绑定 / 更换 / 验证手机号 | 需要登录 + CSRF；号码已是本账号的已验证手机号时 400 |

响应 `{"expires_in": 300}`。`login` / `reset` 场景的短信在后台发送，即使发送失败接口也返回成功（防枚举；平台可在短信发送记录里看到）。验证码 6 位数字、5 分钟有效、一次性、连续输错 5 次作废。同样只能在申请它的浏览器里使用，失败累计规则见 2.5；加强防护时短信验证码仍为 6 位，但每个只能试 1 次、同一号码每天最多再发 10 条。频控（任何一项触发都返回 429）：

- 同一号码同一场景 60 秒一次；同一号码每小时 5 次；同一 IP 每小时 20 次（与邮箱验证码合计）；本接口每 IP 10 分钟 10 次；
- 防短信轰炸的日上限（平台可调）：同一号码每天 10 条、同一 IP 每天 20 条、全站每天 1000 条。

「已验证的手机号」：通过短信验证码注册、或经 14.5 绑定的手机号。从旧系统导入的手机号（以及早期版本里在「账户资料」
凭密码直接改的手机号）都是**未验证**的，不能用于短信登录与短信找回密码（`GET /account/phone` 可查看状态）。

### 14.3 `POST /auth/login` 新增字段

| 字段 | 说明 |
| --- | --- |
| `phone` + `sms_code` | 短信登录（`scene=login` 的验证码）。请求里有 `phone` 或 `sms_code` 时按短信登录处理 |
| `login_ticket` + `totp_code` | 短信 / 第三方登录遇到二次验证时，用上一步返回的票据 + 动态码完成登录（不必再提交短信验证码） |
| `bind_ticket` | 可选：第三方账号未绑定时拿到的票据（14.7）。**只有账号密码登录**成功后才会自动绑定；用密钥、短信或第三方登录时登录照常成功，但不绑定（`bind_error` 说明原因），票据不消耗 |

短信登录的失败与密码登录共用锁定规则：验证码错误返回 422 / 1103 并计入失败次数，连续失败被锁定返回 429 / 1003。

**二次验证**：短信登录的账号开启了 TOTP 时返回

```json
{"code": 1002, "msg": "请输入二次验证码", "data": {"totp_required": true, "login_ticket": "64 位十六进制"}}
```

前端弹出动态码输入框，提交 `{"login_ticket": "…", "totp_code": "123456"}`。票据 5 分钟有效、最多试 5 次，动态码错误时同样返回
401 / 1002（带同一个 `login_ticket`，可继续输入）；票据失效返回 401「登录已超时，请重新登录」，回到第一步。
密码登录仍按第 2.2 节的方式（重新提交账号密码 + `totp_code`），响应里没有 `login_ticket`。

**登录成功**的响应与 2.2 相同；带了 `bind_ticket` 时额外有：

| 字段 | 说明 |
| --- | --- |
| `bound` | 绑定成功的第三方：`wechat` / `alipay` |
| `bind_error` | 绑定失败的原因（如「该微信已绑定其它账号」）；**登录本身已成功**，提示即可 |

### 14.4 `POST /auth/register`、`POST /auth/reset-password` 新增字段

- 注册：`{"phone": "13800000001", "sms_code": "123456", "password": "******", "invite_code": "…"}`。`phone` 与 `email` 二选一；
  手机号注册始终需要短信验证码（`scene=register`），不需要邮箱验证码。`reg_mode=email` 时 422「当前仅支持邮箱注册」，
  `reg_mode=phone` 时用邮箱注册 422「当前仅支持手机号注册」。手机号已被注册返回 409（只在验证码通过之后才会提示）。
  手机号注册成功后该号码即为已验证。
- 找回密码：`{"phone": "13800000001", "sms_code": "123456", "password": "新密码"}`（`scene=reset`）。验证码错误、号码未注册或未验证
  都返回 422 / 1103。其它行为同 2.7。

### 14.5 手机号绑定

#### `GET /account/phone`

```json
{"phone": "13800000001", "phone_verified": true, "sms_ready": true, "sms_login_open": true}
```

`phone` 未填写时为 `null`；`phone_verified` 为 false 时提示用户「验证手机号」以启用短信登录 / 短信找回密码。

#### `POST /account/phone`

绑定、更换或验证手机号：先 `POST /auth/send-code {"phone","scene":"bind"}`，再提交

```json
{"phone": "13800000001", "sms_code": "123456", "password": "登录密码"}
```

- 二次验证登录密码（错误 422 / 1101、未设置密码 422 / 1102、锁定 429 / 1003）+ 发往该号码的短信验证码（错误 422 / 1103）；
- 登录邮箱尚未验证归属时不能绑定 / 更换手机号（422 / 1104，先按 11.4 验证邮箱）；
- 号码已被其它账号使用返回 409；已是本账号的已验证手机号返回 400；
- 成功响应 `{"phone": "13800000001", "phone_verified": true}`，**该商户的其它会话全部下线**（当前会话保留），写审计 `merchant.phone.change`。

这是绑定 / 更换手机号的唯一入口：`PUT /account/profile` 不再接受新的手机号（返回 422）。

### 14.6 第三方快捷登录（微信 / 支付宝）

微信使用平台在「公众号 / 小程序」里登记的**服务号**做网页授权（静默授权，只取 openid）；支付宝使用平台在系统设置里
单独配置的开放平台应用（与支付通道无关）。两者都只认「已绑定到商户」的第三方账号；未绑定时由前端引导
「登录已有账号并绑定」或（平台允许时）「直接注册新账号」。是否显示按钮看 14.1 的 `oauth_wechat`、`oauth_alipay`。

总体流程：

```
前端（发起浏览器）                         服务端                                第三方
POST /auth/oauth/{provider}/start  ──►  生成 state，Set-Cookie gp_oauth（nonce）
  ◄── {state, authorize_url, qrcode}
qrcode=false：location.href = authorize_url ───────────────────────────────►  用户授权
qrcode=true ：把 authorize_url 渲染成二维码，手机微信扫码 ─────────────────►  用户授权
                                         GET /auth/oauth/{provider}/callback  ◄──  带 code/auth_code + state 跳回
                                         同一浏览器：302 → /merchant/oauth/callback?state=…
                                         另一台设备（扫码）：输出「确认登录」页，用户点确认
POST /auth/oauth/finish {state}    ──►  校验 gp_oauth Cookie，兑换结果（一次性）
  ◄── status = pending | login | totp | unbound | bound | canceled
```

要点：

- `gp_oauth` 是 HttpOnly Cookie（`Path=/merchant/api/auth/oauth`，`SameSite=Lax`，10 分钟），前端**不需要也读不到**它；
  `finish` 必须由发起 `start` 的同一个浏览器调用（`fetch` 默认会带同源 Cookie）。换浏览器 / 无痕窗口兑换会得到 400 / 1201。
- `state` 5 分钟有效，只能兑换一次；`finish` 返回 `pending` 以外的任何结果后都作废。
- 回调地址由服务端按「站点地址 + `merchant/api/auth/oauth/{provider}/callback`」生成，前端不传。

#### `POST /auth/oauth/{provider}/start`

`provider`：`wechat` | `alipay`。不需要登录、不需要 CSRF。限速每 IP 30 次 / 分钟。

请求：`{"next": "/merchant/orders"}`。`next` 可选：登录成功后要跳转的站内地址，只接受以 `/merchant/` 开头的路径（其余被忽略），
在 `finish` 结果里原样带回。没有参数时也要发 `{}`。

响应 `data`：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `state` | string | 64 位十六进制；之后调用 `finish` 时带上 |
| `authorize_url` | string | 第三方授权页地址 |
| `qrcode` | bool | `true`：PC 浏览器发起的微信登录，把 `authorize_url` 渲染成二维码让用户用手机微信扫码，并开始轮询 `finish`；`false`：直接 `location.href = authorize_url`（支付宝；或在微信内置浏览器里发起的微信登录） |
| `expires_in` | int | 秒，`state` 有效期（300） |

错误：404 不支持的 provider；422 / 1203 该登录方式未开放或平台配置不完整；422 尚未配置站点地址。

#### `GET /auth/oauth/{provider}/callback`（第三方跳回，前端不直接调用）

- 支付宝带 `auth_code`、`state`；微信带 `code`、`state`。用户拒绝授权时没有 code。
- 浏览器就是发起方（带着 `gp_oauth`）：**302 到 `/merchant/oauth/callback?state=<state>`**；失败时
  302 到 `/merchant/oauth/callback?error=<代号>&state=<state>`。`error` 是固定代号，前端按代号显示文案，**不要把地址栏里的内容原样显示**
  （任何人都能构造这个地址）：`state` 登录请求已失效、`closed` 该登录方式未开放、`upstream` 第三方授权失败、`provider` 不支持的登录方式、
  `failed` 其它原因；不认识的代号按 `failed` 处理。
- 浏览器不是发起方（手机微信扫码、或换了浏览器）：服务端直接输出一个无脚本的 HTML 确认页，列出发起时间与发起设备 IP，
  用户点「确认登录 / 确认绑定」或「取消」，表单提交到 `POST /auth/oauth/{provider}/confirm`，随后显示「请回到电脑上继续」。
  这一步用来防止「把自己发起的二维码发给别人扫」的扫码劫持；前端不用实现这个页面。

#### `POST /auth/oauth/finish`

兑换授权结果。不需要登录；**发起绑定（见下）后调用时**必须带当前会话的 `X-CSRF-Token`（否则服务端不认会话，返回 403）。
限速每 IP 120 次 / 分钟。请求：`{"state": "…"}`

响应 `data` 的公共字段：`status`、`provider`（wechat / alipay）、`purpose`（login / bind）、`next`（发起时给了才有）。

| status | 含义 | 附加字段 | 前端处理 |
| --- | --- | --- | --- |
| `pending` | 用户还没完成授权 / 还没在手机上确认 | — | 扫码场景：继续轮询；其它场景：提示「授权未完成」并允许重试 |
| `login` | 登录成功，已 Set-Cookie `gp_merchant` | 与 `POST /auth/login` 成功时相同：`merchant`、`permissions`、`csrf_token` | 保存 `csrf_token`，跳到 `next` 或首页 |
| `totp` | 账号开启了二次验证 | `login_ticket` | 弹出动态码输入框，调 `POST /auth/login {"login_ticket","totp_code"}`（14.3） |
| `unbound` | 第三方账号还没有绑定商户 | `bind_ticket`（10 分钟、一次性）、`nickname`（支付宝开启取昵称时有值）、`can_register`、`expires_in`（600） | 显示「该微信 / 支付宝尚未绑定账号」：①用账号密码登录已有账号，把 `bind_ticket` 放进 `POST /auth/login` 请求体，登录成功后自动绑定；②`can_register=true` 时可选「注册新账号」，调 `POST /auth/oauth/register` |
| `bound` | 绑定成功（purpose=bind） | `nickname` | 刷新绑定列表 |
| `canceled` | 用户拒绝授权、在手机上取消、或第三方返回失败 | `message`（可读原因） | 显示原因，允许重新发起 |

错误：400 / 1201 state 不存在、已使用、已过期，或不是这个浏览器发起的（提示「登录请求已失效，请重新发起」）；
403 purpose=bind 但当前会话不是发起绑定的商户（或没带 CSRF），state 不作废，切回正确账号后可再次 finish；
409 绑定时该第三方账号已绑定其它商户 / 当前账号已绑定同类第三方账号；403 账号已停用、429 登录锁定同 `POST /auth/login`。

**轮询建议**（`qrcode=true`）：二维码展示后每 2 秒调用一次 `finish`，收到非 `pending` 即停止；页面隐藏时暂停；
5 分钟后停止并显示「二维码已过期，点击刷新」（重新调 start）。收到 400 / 1201 也停止并提示刷新。

**SPA 新路由 `/merchant/oauth/callback`**（第三方跳回同一浏览器时落到这里，不在登录守卫之内）：

1. 读取查询参数 `state`、`error`。有 `error`：显示该原因 + 「返回登录」按钮。
2. 没有 `error`：调 `POST /auth/oauth/finish {state}`，按上表处理。若当前已登录（绑定流程），记得带 `X-CSRF-Token`。

#### `POST /auth/oauth/register`

用未绑定的第三方账号直接注册新商户并登录。仅当 `finish` 返回 `can_register=true` 时显示入口。限速每 IP 10 次 / 小时。

请求：`{"bind_ticket": "…", "password": "******", "invite_code": "…"}`。`invite_code` 在 `reg_invite_required=true` 时必填。

成功：同 `POST /auth/login` 成功响应（已 Set-Cookie）。新商户没有邮箱 / 手机号，展示名为商户号，可在「账户设置」里补充。
平台开启注册审核时新商户为待审核状态。错误：422 平台不允许直接注册 / 注册已关闭 / 邀请码无效；400 / 1202 票据无效或已过期；
400 密码不符合规则（票据保留，可改正后重试）；409 该第三方账号已绑定其它商户。

#### `GET /account/oauth`（需登录）

```json
{"items": [
  {"provider": "wechat", "title": "微信", "enabled": true, "bound": true, "nickname": "", "bound_at": "2026-01-01T10:00:00+08:00"},
  {"provider": "alipay", "title": "支付宝", "enabled": false, "bound": false, "nickname": "", "bound_at": null}
]}
```

`enabled`：平台是否开放该方式（未开放时隐藏「绑定」按钮，但已绑定的仍可解绑）。固定两项，顺序 wechat、alipay。不输出 openid / user_id。

#### `POST /account/oauth/{provider}/bind`（需登录 + CSRF）

二次验证登录密码后发起绑定（与其它敏感写接口合计限速 30 次 / 分钟）。请求：`{"password": "…", "next": "/merchant/account/security"}`
（`next` 可选）。响应同 start（会 Set-Cookie `gp_oauth`）。之后的授权、回调、`finish` 与登录流程相同，`finish` 成功时 `status=bound`。
错误：422 / 1101 密码错误；422 / 1102 未设置密码；429 密码错误次数过多；409 已绑定同类账号（先解绑）；422 / 1203 未开放；
422 / 1104 登录邮箱尚未验证归属（先按 11.4 验证邮箱）。

#### `DELETE /account/oauth/{provider}`（需登录 + CSRF）

请求体：`{"password": "…"}`（DELETE 也要带 JSON 请求体）。成功 `data=null`。错误：422 / 1101 密码错误；404 尚未绑定。

登录日志（`GET /account/login-logs`）里第三方登录的 `method` 为 `wechat` / `alipay`，短信登录为 `sms`；短信验证码错误的失败记录 `reason` 为 `bad_sms_code`。

### 14.7 消息通知

商户在「通知设置」里添加**接收地址**（渠道实例），再为每种**事件**选择接收地址。事件由系统在后台采集、排队投递，失败自动重试
（最多 6 次，间隔 1 分钟、5 分钟、15 分钟、1 小时、3 小时），投递结果可在「通知记录」里查看。平台可以整体关闭通知（`open=false`）。

#### `GET /notice/config`

```json
{
  "open": true,
  "kinds": [{"kind": "webhook", "title": "通用 Webhook", "note": "HTTPS 地址；请求体为 JSON，带 HMAC-SHA256 签名头"}],
  "events": [{
    "key": "order_paid", "title": "订单支付成功", "scope": "merchant",
    "vars": [{"name": "trade_no", "title": "平台订单号"}],
    "params": [{"key": "min_amount", "title": "金额不低于（元）", "type": "amount", "default": "0", "required": false, "note": "…"}],
    "default_title": "收到一笔 {amount} 元的付款", "default_content": "…"
  }],
  "receiver_limit": 5,
  "max_attempts": 6
}
```

`kinds` 是平台允许商户使用的渠道（可能少于 5 种）。`events` 是商户可订阅的事件：

| key | 事件 | 参数 | 说明 |
| --- | --- | --- | --- |
| `order_paid` | 订单支付成功 | `min_amount`（金额，默认 0 = 全部） | 只通知金额不低于门槛的订单 |
| `settle_result` | 结算打款结果 | — | 结算单完成或被驳回 |
| `transfer_result` | 代付结果 | — | 代付成功或失败（不含结算打款） |
| `refund_result` | 退款结果 | — | 退款成功或失败 |
| `complaint_new` | 新投诉 | — | |
| `balance_low` | 余额预警 | `threshold`（金额，必填） | 余额跌破阈值时提醒一次，回到阈值以上后重新生效；约 1 分钟内发现 |
| `login` | 登录提醒 | `new_ip_only`（`"1"` / `"0"`，默认 `"1"`） | 开启时只在近 90 天没用过的 IP 登录时提醒 |
| `domain_review` | 授权域名审核结果 | — | |
| `realname_review` | 实名认证审核结果 | — | |

参数的 `type`：`amount` 金额字符串、`bool` 用 `"1"` / `"0"`、`int` 整数字符串。

#### 接收地址

`GET /notice/receivers` → `{"items": [ReceiverView]}`：

```json
{"id": 3, "kind": "dingtalk", "name": "财务群", "hint": "access_token abcd****wxyz（已加签）", "status": 1,
 "last_at": "2026-01-02T10:00:00+08:00", "last_error": "", "created_at": "2026-01-01T10:00:00+08:00"}
```

`hint` 是遮挡后的摘要，**接口永远不返回 Token、密钥与完整地址**；`last_error` 为最近一次投递失败的原因（成功为空）；
Telegram 额外返回不敏感的 `chat_id`。

`POST /notice/receivers` 新增，`PUT /notice/receivers/{id}` 修改（渠道不可改；`email`、`url`、`key`、`secret`、`token` **留空表示沿用原值**——这些字段只以 `hint` 遮挡展示，前端编辑时留空即可；`chat_id` 每次都要提交），
`DELETE /notice/receivers/{id}` 删除（同时从所有订阅里移除）。新增、修改、删除都要二次验证登录密码（规则见 1.5；改名、启停也要；删除时发 JSON 请求体 `{"password": "…"}`）。新增与修改的请求体：

| 字段 | 适用渠道 | 说明 |
| --- | --- | --- |
| `password` | 新增 / 修改必填 | 登录密码。接收地址决定订单、结算等通知发往哪里，被盗用的会话不能悄悄加一个外发地址 |
| `kind` | 新增时必填 | `email` / `wecom` / `dingtalk` / `telegram` / `webhook` |
| `name` | 全部 | 名称，1–32 字 |
| `status` | 全部 | 0 停用 1 启用；新增默认 1 |
| `email` | email | 收件邮箱（使用平台的发信配置）。**只能是当前账号的登录邮箱**（不区分大小写；新增时留空即取登录邮箱）；要发往其它邮箱，先在「账号安全」用验证码更换登录邮箱 |
| `url` 或 `key` | wecom | 机器人 Webhook 地址（只保存其中的 `key`），也可以直接填 key |
| `url` 或 `key` | dingtalk | 机器人 Webhook 地址（只保存其中的 `access_token`），也可以直接填 token |
| `secret` | dingtalk | 安全设置选「加签」时的密钥（`SEC` 开头），可空；修改时填 `-` 表示清除 |
| `token`、`chat_id` | telegram | Bot Token；会话 ID（数字，群组为负数，或 `@频道名`） |
| `url`、`secret` | webhook | 接收地址（http / https，不能带账号口令，不能指向内网）；签名密钥 16–128 个字符 |

错误：400 参数不合法或没有带密码；422 / 1101 密码错误；422 / 1102 未设置密码；429 / 1003 密码连续输错被锁定；422 超过数量上限（`receiver_limit`），或邮件接收地址不是登录邮箱 / 账号未绑定登录邮箱（只改名称、启停而不改地址的修改不受此限）；404 不存在或不属于当前商户。

`POST /notice/receivers/{id}/test`：立即发送一条测试消息（同步、不重试，每商户 10 次 / 分钟），响应 `{"ok": true, "error": ""}`；
失败时 `ok=false`、`error` 为原因（如「钉钉拒绝：[310000]sign not match」「目标地址不允许访问（内网或保留地址）」）。
邮件渠道发送失败时只返回「邮件发送失败，请稍后再试或联系平台」，不回显 SMTP 服务器的原始错误（详细原因只写服务端日志）。
测试结果同样记入通知记录（`event = "test"`）。

**通用 Webhook 格式**：`POST`，`Content-Type: application/json`，请求头 `X-GoePay-Event`（事件 key）、`X-GoePay-Timestamp`（Unix 秒）、
`X-GoePay-Signature` = hex(HMAC-SHA256(签名密钥, `timestamp + "." + 原始请求体`))。请求体：

```json
{"event": "order_paid", "event_title": "订单支付成功", "title": "收到一笔 10.00 元的付款", "content": "订单已支付成功。…",
 "merchant_id": 1000, "delivery_id": 123, "data": {"trade_no": "…", "amount": "10.00"}, "timestamp": 1767225600}
```

接收方返回任意 2xx 视为成功；`delivery_id` 在重试与手动重发时不变，可用于去重。建议校验签名并拒绝 5 分钟以外的时间戳。

#### 订阅

`GET /notice/subscriptions` → `{"items": [...]}`，列出全部可订阅事件（未订阅的 `enabled=false`）：

```json
{"event": "balance_low", "title": "余额预警", "enabled": true, "receiver_ids": [3], "params": {"threshold": "100.00"},
 "param_defs": [{"key": "threshold", "title": "余额低于（元）时提醒", "type": "amount", "default": "", "required": true}],
 "updated_at": "2026-01-02T10:00:00+08:00"}
```

`PUT /notice/subscriptions/{event}`：`{"enabled": true, "receiver_ids": [3, 5], "params": {"threshold": "100"}}`。
启用时至少选一个接收地址；接收地址必须属于当前商户；参数按 `param_defs` 校验（金额会规范成两位小数）。成功返回保存后的订阅。
**该订阅当前已启用时**，任何修改（停用、换接收地址、改参数）都要带登录密码 `password`（规则见 1.5）；启用一个未启用的订阅不需要。

#### 通知记录

`GET /notice/deliveries`：分页（1.4），过滤参数 `event`、`kind`、`status`、`created_from` / `created_to`（默认最近 90 天）。

```json
{"id": 123, "event": "order_paid", "event_title": "订单支付成功", "receiver_id": 3, "kind": "webhook",
 "title": "收到一笔 10.00 元的付款", "content": "…", "status": 1, "attempts": 1, "next_at": null,
 "last_at": "2026-01-02T10:00:01+08:00", "last_error": "", "created_at": "2026-01-02T10:00:00+08:00"}
```

`status`：0 投递中（`next_at` 为下次尝试时间）、1 成功、2 已放弃（重试用完或接收地址已删除 / 停用）。

`POST /notice/deliveries/{id}/resend`：把已结束（成功或放弃）的记录重新排队，约 10 秒内投递。投递中的记录与测试记录不可重发（404）。

限速：接收地址与订阅的写接口、重发合计每商户 60 次 / 分钟。修改接收地址、订阅写审计 `merchant.notice.receiver`、`merchant.notice.subscription`。

## 15. 分账与子通道（扩展）

两项功能由平台在后台按支付通道开启；没有开启时商户中心不需要展示相关入口（以下读接口照常返回空列表或 `false`）。

新增的错误码（退款相关，`POST /orders/{trade_no}/refund` 与商户 API 退款都可能返回）：

| HTTP | code | 含义 |
| --- | --- | --- |
| 409 | 1301 | 该订单的分账或分账回退正在处理中，请稍后再退款（系统会自动查询收敛，一般几分钟内） |
| 422 | 1302 | 分账回退失败，暂时无法退款（`msg` 带原因，请联系平台） |
| 409 | 409 | 该订单有另一笔退款正在处理（订单有分账时，同一订单的退款串行处理），请稍后再试 |

退款会先完成全部校验（订单状态、可退金额、余额是否足够）再处理分账回退，校验不通过时分账单与余额都不会变化。

**资金明细**：新增的流水类型已加入 `GET /dict` 的 `balance_biz_type`：`profit_share` 分账预扣、`profit_share_return` 分账退回。
只在「平台代收」通道、且分账由商户承担时出现：订单入账时按分账金额预扣，分账失败 / 取消 / 因退款调低 / 回退成功时退回。

### 15.1 子通道

子通道是商户自己的收款参数（例如自己的子商户号、收款密钥），挂在平台的某条支付通道下。平台为商户配置了子通道后，
该商户在这条通道上的订单会用子通道的参数收款；同一通道下有多个子通道时按金额区间与权重选择。
收款密钥、证书这类凭证只出现在商户直清通道的子通道里；子商户号、授权令牌会改变收款方，同样只用在商户直清通道下。

商户可以查看平台为自己配置的子通道。平台开放「自助添加子通道」后（系统开关 + 通道开关，且只限商户直清通道），
商户可以在这些通道下自己新增、修改、启停、删除子通道。新增与修改需要二次验证登录密码（见 1.5，错误码相同）。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/sub-channels` | 我的子通道 |
| GET | `/sub-channels/config` | 是否开放自助、可自助添加的通道及其参数项 |
| GET | `/sub-channels/{id}` | 子通道详情 |
| POST | `/sub-channels` | 自助新增（需 `password`） |
| PUT | `/sub-channels/{id}` | 修改（需 `password`） |
| POST | `/sub-channels/{id}/status` | 启用 / 停用 |
| DELETE | `/sub-channels/{id}` | 删除自助添加的子通道 |

写接口（POST / PUT / DELETE）每个商户限 30 次 / 分钟。别人的子通道与不存在一样返回 404。

枚举：`status` 0 已停用、1 已启用、2 待审核、3 已驳回（`status_text` 给出中文）；`source` 0 平台添加、1 自助添加。

子通道项：

```json
{"id": 12, "channel_id": 3, "channel_name": "微信直清", "pay_type": "wxpay", "pay_type_name": "微信支付",
 "name": "我的商户号", "status": 2, "status_text": "待审核", "weight": 1, "pay_min": "1.00", "pay_max": null,
 "config": {"appmchid": "1900000109", "appkey": ""}, "config_masked": {"appkey": "ab****yz"},
 "config_set": {"appmchid": true, "appkey": true},
 "source": 1, "editable": true, "remark": "", "review_note": "",
 "created_at": "…", "updated_at": "…"}
```

- `config`：非密钥参数的值，**密钥参数恒为空串**；`config_masked`：已设置的密钥参数的掩码；`config_set`：各项是否已填写。
- 可填写的参数项（`inputs`）由通道插件决定，显示条件依赖平台通道参数的项已在服务端求值：例如服务商模式的微信通道只提供
  子商户号 `sub_mchid` / 子商户 AppID `sub_appid`，支付宝第三方应用通道提供商户授权令牌 `app_auth_token`。
  参数无法读取时带 `config_error` 文案，重新填写保存即可。
- `editable`：当前能否自助修改（系统开放自助、且所属通道允许自助）。为 `false` 时前端只读展示，可停用。
- `review_note`：被驳回时的原因。
- `weight`：0 ~ 10000；0 表示不参与自动选择（相当于暂不使用）。
- `pay_min` / `pay_max`：适用的单笔金额区间（元），`null` 不限。

**GET /sub-channels**：参数（可选）`channel_id`、`status`。不分页（每个通道最多 50 个），新的在前：`{"items": [子通道项…]}`。

**GET /sub-channels/config**：

```json
{"self_service": true, "review": true,
 "channels": [{"id": 3, "name": "微信直清", "pay_type": "wxpay", "pay_type_name": "微信支付",
   "inputs": [{"key": "appmchid", "label": "商户号", "type": "input", "required": true, "secret": false},
              {"key": "appkey", "label": "商户API密钥", "type": "input", "required": true, "secret": true, "note": "…"}]}]}
```

- `self_service`：能否自助添加（系统已开放且至少有一条可自助的通道）；为 `false` 时 `channels` 为空，前端隐藏「新增」。
- `review`：自助新增 / 修改参数后是否需要平台审核（审核通过前不参与收款）。
- `inputs`：可填写的参数项。`type` 为 `input` / `textarea` / `select` / `radio`；`secret = true` 的是密钥；
  `options`（若有）是可选值；`show_if`（若有，形如 `"sign_type=1"`）是显示条件；`required` 仅作提示——留空的项沿用平台通道的值。

**GET /sub-channels/{id}**：`{"sub_channel": {子通道项}, "inputs": [参数项…]}`，`inputs` 同上，用于渲染编辑表单。

**POST /sub-channels、PUT /sub-channels/{id}**：

| 字段 | 说明 |
| --- | --- |
| `channel_id` | 新增必填，须是 `GET /sub-channels/config` 列出的通道；修改时忽略 |
| `name` | 新增必填，最长 30 字；同一通道下不能重名（409） |
| `weight` | 0 ~ 10000，默认 1 |
| `pay_min`、`pay_max` | 元字符串；`null` 或 `""` 表示清空 |
| `config` | 参数 `{key: value}`，只能出现 `inputs` 里的键（否则 400）；密钥留空或原样提交掩码表示不修改；至少填一项 |
| `remark` | 最长 200 字 |
| `password` | 当前登录密码（必填） |

- 修改时只改出现的字段。
- 开启审核时：新增后为待审核；修改了参数、或修改被驳回的子通道后，回到待审核。只改名称、权重、备注不需要重新审核。
- 未开放自助、通道不允许自助（含平台代收通道）时返回 422。
- 平台添加的子通道（`source = 0`）不能修改，返回 422「平台添加的子通道请联系平台处理」；被管理员停用（`admin_locked = true`）的子通道可以改参数，但状态保持停用。
- 返回同 `GET /sub-channels/{id}`。

**POST /sub-channels/{id}/status**：`{"enabled": false}`，无需密码。任何自己的子通道都可以停用（平台添加的也可以）；
启用要求该通道允许自助，被驳回的需先修改再提交（422），待审核的不能启用（422），开启审核时停用后重新启用会进入待审核。返回同详情。
平台添加的子通道（`source = 0`）不能自行启用（422「平台添加的子通道请联系平台处理」）；被管理员停用的子通道（`admin_locked = true`）
不能自行启用（422「该子通道已被平台停用，请联系平台」），需由平台重新启用。

**DELETE /sub-channels/{id}**：返回 `null`。只能删除自助添加的子通道（平台添加的返回 422，请联系平台）；
已有订单使用过的不能删除（422），请改为停用。

### 15.2 分账

分账是订单支付成功后，把实付金额的一部分转给接收方（由上游的分账接口完成）。分账规则由平台配置；
平台开放后（`receiver_open = true`），商户也可以在已开启分账的通道下自己添加接收方，**这部分分账金额由商户承担**。
商户承担的分账只在商户状态正常、结算权限开启、余额不为负（预扣后也不能为负）且满足平台的转出条件（实名、保证金）时进行：
订单入账时或发起分账时不满足的，商户自己添加的接收方不参与这一单的分账（订单照常入账，平台配置的接收方不受影响）。

- 每个接收方分得 `实付金额 × 比例`，向下取整到分；实付低于接收方的 `min_amount` 时该接收方不参与。
- 规则在下单时快照，之后修改或删除接收方只影响新订单。
- 订单入账后约 1 分钟（平台可调）自动发起分账。分账发起前退款，分账金额按退款比例调低（全额退款则取消）；
  分账成功后退款，系统先把超出部分从接收方回退，回退成功后才退款（见本节开头的错误码）。

| 方法 | 路径 | 密码 | 说明 |
| --- | --- | --- | --- |
| GET | `/profit-share/config` | | 是否允许自行配置接收方、可选的通道 |
| GET | `/profit-share/orders` | | 我的分账记录 |
| GET | `/profit-share/orders/{share_no}` | | 分账记录详情 |
| GET | `/profit-share/receivers` | | 我配置的接收方 |
| GET | `/profit-share/receivers/{id}` | | 接收方详情 |
| POST | `/profit-share/receivers` | 是 | 添加接收方 |
| PUT | `/profit-share/receivers/{id}` | 是 | 修改接收方 |
| DELETE | `/profit-share/receivers/{id}` | | 删除接收方 |

写接口（POST / PUT / DELETE）每个商户限 30 次 / 分钟。别人的、平台配置的接收方与不存在一样返回 404。

枚举（各对象都带 `*_text` 中文）：

| 字段 | 取值 |
| --- | --- |
| 分账记录 `status` | 0 待分账、1 处理中、2 分账成功、3 分账失败、4 已取消、5 已回退 |
| 分账记录 `finish_status` | 0 无需解冻、1 待解冻、2 已解冻、3 解冻失败 |
| 明细 `status` | 0 待分账、1 成功、2 失败、3 已取消 |
| 明细 `owner` | 0 平台配置、1 自己配置 |
| 明细 `bearer` | 0 平台承担、1 商户承担 |
| 回退 `status` | 0 处理中、1 成功、2 失败 |
| 接收方 `status` | 0 已停用、1 已启用 |
| `account_type` | `merchant` 微信商户号、`personal_openid` 微信个人(openid)、`alipay_userid` 支付宝用户号、`alipay_loginname` 支付宝登录账号 |

**GET /profit-share/config**：

```json
{"receiver_open": true,
 "channels": [{"id": 3, "name": "微信直清", "pay_type_name": "微信支付", "max_rate": "30.00",
   "account_types": [{"value": "merchant", "label": "微信商户号"}, {"value": "personal_openid", "label": "微信个人(openid)"}]}]}
```

`receiver_open = false` 时 `channels` 为空，前端隐藏「添加接收方」；`max_rate` 是该通道一笔订单各接收方比例合计的上限（%）。

**GET /profit-share/orders**：参数 `share_no`、`trade_no`、`status`、`created_from`、`created_to`、`page`、`page_size`；
时间范围规则同订单列表（不带单号时默认最近一段时间，跨度有上限）。分页，并附带
`summary`：`{"count", "amount", "success_count", "success_amount", "returned_amount", "failed_count", "pending_count"}`（金额为元字符串）。

分账记录项：

```json
{"share_no": "PS2026010212345678", "trade_no": "2026010212345678", "sub_channel_id": 0,
 "order_amount": "100.00", "amount": "10.00", "reserved": "0.00", "returned": "0.00",
 "status": 2, "status_text": "分账成功", "finish_status": 0, "finish_status_text": "无需解冻", "err_msg": "",
 "due_at": "…", "finished_at": "…", "created_at": "…",
 "items": [{"receiver_id": 7, "owner": 1, "owner_text": "自己配置", "bearer": 1, "bearer_text": "商户承担",
   "account_type": "merchant", "account_type_text": "微信商户号", "account_mask": "190***0109", "name_mask": "示****司",
   "rate": "10.00", "amount": "10.00", "reserved": "0.00", "returned": "0.00", "status": 1, "status_text": "成功", "err_msg": ""}],
 "returns": [{"return_no": "PR2026010212345678N1", "amount": "10.00", "status": 1, "status_text": "成功",
   "source_text": "退款联动", "err_msg": "", "created_at": "…", "finished_at": "…"}]}
```

- `amount`：应分（发起前）/ 实际分出（成功后）金额；`returned`：已回退金额；`reserved`：从余额预扣、尚未分出也未退回的金额。
- `returns` 只在详情里出现。

**GET /profit-share/receivers**：`{"items": [接收方项…], "receiver_open": true}`，最多 100 个，只含自己配置的。

接收方项：

```json
{"id": 7, "channel_id": 3, "channel_name": "微信直清", "sub_channel_id": 0, "account_type": "merchant",
 "account_type_text": "微信商户号", "account_mask": "190***0109", "name_mask": "示****司", "relation": "PARTNER",
 "rate": "10.00", "min_amount": "0.00", "status": 1, "status_text": "已启用", "remark": "", "created_at": "…", "updated_at": "…"}
```

账号与姓名只给掩码，商户中心不提供查看完整账号。

**POST /profit-share/receivers**：

| 字段 | 说明 |
| --- | --- |
| `channel_id` | 必填，须是 `GET /profit-share/config` 列出的通道 |
| `sub_channel_id` | 可选，0 表示用平台通道参数收款的订单；非 0 须是自己在该通道下的子通道，只对用该子通道收款的订单生效 |
| `account_type` | 必填，取值见该通道的 `account_types` |
| `account` | 必填，接收方账号 |
| `name` | 接收方姓名 / 商户全称，最长 64 字；`merchant` 与 `alipay_loginname` 必填（上游会校验） |
| `relation` | 与分账方的关系（上游枚举值，如 `PARTNER`、`SUPPLIER`），可空 |
| `rate` | 必填，比例（%），0.01 ~ 100，且与平台配置的接收方合计不能超过 `max_rate`（422） |
| `min_amount` | 订单实付不低于该金额才参与（元），默认 0 |
| `status` | 1 启用（默认）、0 停用 |
| `remark` | 最长 200 字 |
| `password` | 当前登录密码（必填） |

- 保存前会向上游登记接收方，上游拒绝或无响应时返回 422（`msg` 带原因）并不保存。
- 平台未开放（`receiver_open = false`）或通道未开启分账时返回 422。
- 返回接收方项。

**PUT /profit-share/receivers/{id}**：可修改 `relation`、`rate`、`min_amount`、`status`、`remark`（只改出现的字段），需 `password`；
通道、账号类型、账号、姓名不能修改，要改请删除后重新添加。只影响之后的新订单。返回接收方项。

**DELETE /profit-share/receivers/{id}**：返回 `{"id": 7}`，不需要密码；已生成的分账记录照常处理。

审计动作：`merchant.subchannel.create`、`merchant.subchannel.update`、`merchant.subchannel.status`、`merchant.subchannel.delete`、
`merchant.profitshare.receiver.create`、`merchant.profitshare.receiver.update`、`merchant.profitshare.receiver.delete`
（只记录变化的密钥字段名或账号掩码，不记录密钥与完整账号）。

## 16. 交易统计

商户中心「交易管理 → 每日交易统计 / 地区数据统计」。数据只来自聚合表（`stats_daily`、`stats_region_daily`），
范围固定为当前登录商户（不接受 `merchant_id` 参数）；不输出平台利润。

公共参数：`from`、`to`（`YYYY-MM-DD`，北京时间业务日）。`to` 默认今天，`from` 默认 `to` 往前 29 天（共 30 天）；
`to` 早于 `from` 或跨度超过 366 天返回 400。

统计指标（下文称 **Metrics**）：

```json
{"order_count": 12, "paid_count": 9, "success_rate": "75.00", "paid_amount": "880.00", "merchant_amount": "871.20",
 "refund_count": 1, "refund_amount": "10.00", "net_amount": "870.00"}
```

`order_count` 是创建的订单数（由定时汇总补齐，当天的数值可能偏小）；`paid_*` 按支付时间、`refund_*` 按退款时间计入当天；
`success_rate` = 成功笔数 / 下单数；`net_amount` = 成交金额 − 退款金额。

### 16.1 `GET /stats/daily`

```json
{"from": "2026-01-01", "to": "2026-01-30", "total": {"…Metrics": ""},
 "items": [{"day": "2026-01-01", "…Metrics": ""}]}
```

`items` 按日期升序，区间内没有交易的日期补零。

### 16.2 `GET /stats/daily/export`

参数同上，导出 CSV（UTF-8 BOM），列为日期、下单数、成功笔数、成功率、成交金额、商户实收、退款笔数、退款金额、净成交额，
末行为合计。与订单导出合计每分钟 6 次；写审计 `merchant.stats.export`。

### 16.3 `GET /stats/region`

按买家下单 IP 的归属省份汇总：

```json
{"from": "2026-01-01", "to": "2026-01-30", "total": {"…Metrics": ""},
 "items": [{"province": 44, "name": "广东", "share": "35.20", "…Metrics": ""},
           {"province": 0, "name": "未知", "share": "2.10", "…Metrics": ""}]}
```

- `province` 是 GB/T 2260 两位代码（11 北京 … 71 台湾、81 香港、82 澳门），`0` 表示未知（内网 / 境外 IP、平台未配置 IP 库、
  升级前的历史订单）；`name` 是省份简称。
- `items` 按成交额降序，只列出有数据的省份；`share` 是成交额占合计的百分比。

## 17. 商户进件

商户在平台开放的「进件渠道」下填写资料、上传材料并提交给上游（微信支付特约商户进件、支付宝第三方应用授权等），
审核通过并签约 / 授权后，平台自动为商户创建子通道（见 15.1），之后即可用自己的子商户号收款。
所有接口只能访问当前商户自己的数据，越权与不存在一样返回 404；写接口需要 CSRF 令牌。

### 17.1 状态

| status | status_text | 说明 |
| --- | --- | --- |
| 0 | 草稿 | 尚未提交；可修改、删除 |
| 1 | 审核中 | 已提交上游 |
| 2 | 待账户验证 | 需要按 `ext.account_validation` 汇款验证，或打开 `ext.legal_validation_url` 完成法人验证 |
| 3 | 待签约 | 打开 `sign_url` 签约 / 授权 |
| 4 | 已完成 | 已创建子通道（`sub_channel_id`），`pay_enabled` 为其启用状态 |
| 5 | 已驳回 | `reason` 与 `ext.audit_detail` 为驳回明细；修改后可重新提交 |
| 6 | 已取消 | 可删除 |
| 7 | 已冻结 | 平台冻结或授权失效，子通道已停用 |

`submitting = true` 表示已发给上游但结果还未确认（网络超时等）：此时**不能**修改或再次提交，系统会按申请单号自动查询收敛
（定时任务 `applyment_refresh`，约 10 分钟一次），商户也可以点「查询进度」。

进件费（渠道的 `price`）在**首次**提交时从余额扣除（余额不足返回 422 / 1001，申请保持草稿）；上游明确不受理时退回；
驳回后重新提交不再收费。资金明细里的业务类型为 `apply_fee`（进件费）/ `apply_fee_return`（进件费退回）。

### 17.2 表单与材料

- `GET /applyments/channels`：`{items: [{id, name, description, price, plugin, plugin_title, mch_types: [{value, label}]}]}`。
- `GET /applyments/form?apply_channel_id=&mch_type=&id=`：`{apply_channel, mch_types, mch_type, form, info, price, paid}`。
  `form.steps[].fields[]` 是插件给出的动态表单（字段类型：text / textarea / number / date / select / radio / checkbox /
  image / images / file / bank / branch / region / idcard_valid_period / title / tips；`show_if` 控制显隐，隐藏字段不校验、不保存）。
  带 `id` 时为编辑，`info` 为已填写的值，**敏感字段（证件号、银行卡号、手机号等）只返回掩码**，原样提交掩码表示不修改。
- `GET /applyments/banks?apply_channel_id=&account_type=&keyword=&page=`、
  `GET /applyments/branches?apply_channel_id=&bank=&city=&keyword=&page=`：`{items: [{value, label, extra?}], more}`；
  `GET /applyments/regions?apply_channel_id=&parent=`：`{items: [{value, label}]}`（GB/T 2260 省市代码）。
- `POST /applyments/upload`（multipart/form-data：`file`、`apply_channel_id`、`kind` = image / file）：≤ 5MB，
  只接受 jpg / png / bmp（`kind=file` 另可 pdf），类型按文件内容判断；同一文件重复上传返回同一个 ID。返回 `{id, name, mime, size}`。
  每分钟 60 次。材料加密存储。每个商户另有存储配额：24 小时内最多新增 100 个 / 200 MB（超出返回 429），
  累计最多 1000 个 / 1 GB（超出返回 422，需联系平台处理）；重复上传相同内容复用已有文件，不占配额。
- `GET /applyments/files/{id}`：读取自己上传的材料（图片 inline，pdf 为附件），`Cache-Control: private, no-store`。

### 17.3 申请

- `GET /applyments?status=&apply_channel_id=&keyword=&page=&page_size=`：分页，另带 `status_counts`（长度 8，按状态计数，不受 `status` 过滤影响）。
- `GET /applyments/{id}`：`{applyment, form, info, operations: [{key, label, type: link|action, url?, confirm?}], form_error?}`。
- `POST /applyments` `{apply_channel_id, mch_type, info, submit, password?}`；`PUT /applyments/{id}` `{mch_type?, info, submit, password?}`：
  `submit = true` 时必须带登录密码 `password`（规则见 1.5，先于保存校验），只存草稿不需要。
  保存时只校验已填写项的格式；`submit = true` 时保存后立即提交（提交时校验必填项）。**保存成功但提交失败**时返回失败信封，
  `data` 为 `{id, field?}`：`id` 是已保存的申请，`field` 是出错的表单字段。引用的材料必须是自己在同一渠道下上传的。
- `POST /applyments/{id}/submit` `{password}`：草稿或已驳回时可提交，失败同上。
- `POST /applyments/{id}/query`：向上游查询进度。
- `POST /applyments/{id}/op` `{op, password}`：执行 `operations` 中 `type = action` 的操作，返回 `{msg, url, applyment, form, info, operations}`。
  `url` 是本次新生成的签约 / 授权链接（没有时为空）；已完成的申请「重新授权」时链接只在这里返回一次，要当场展示。
  支付宝授权链接 30 分钟有效、只能用一次，过期后执行 `auth_link`「重新获取授权链接」；换一个支付宝账号授权会被拒绝，需要新建申请。
  `applyment.sign_url` 只在等待签约时返回。
- `POST /applyments/{id}/pay-status` `{enabled, password}`：已完成且已关联子通道时开关支付（平台锁定的不能自行打开）。
- `DELETE /applyments/{id}`：仅草稿或已取消。

`applyment` 的字段：`id, apply_no, apply_channel_id, apply_channel_name, plugin, merchant_id, mch_type, mch_type_text, mch_name,
third_id, sub_mchid, status, status_text, submitting, paid, fee, price, reason, sign_url, sub_channel_id, pay_enabled, ext,
refresh_at, created_at, updated_at`。写接口合计每分钟 60 次，写审计 `merchant.applyment.*`（只记录动作与 ID）。

### 17.4 `GET /mch-risks?status=&keyword=&page=&page_size=`

上游推送的商户管控 / 违规处置记录（按子商户号匹配到本商户的）：`{id, sub_mchid, mch_name, third_id, risk_type, risk_desc,
punish_type, punish_desc, punish_at, recover_way, recover_url, status, status_text, created_at, updated_at}`，`status` 0 处理中 / 1 已解除。
