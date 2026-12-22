# 管理后台 API

管理后台（`/admin/`）前端使用的 JSON 接口。全部路由都在 `/admin/api` 之下，下文的路径省略这个前缀：
`POST /auth/login` 的完整地址是 `POST /admin/api/auth/login`。

本文按实现逐项列出路由、权限点、参数与响应字段；示例里的单号、邮箱、域名、IP 均为虚构值。

- [1. 通用约定](#1-通用约定)
- [2. 认证与个人](#2-认证与个人)
- [3. 字典、权限点、角标](#3-字典权限点角标)
- [4. 仪表盘与交易统计](#4-仪表盘与交易统计)
- [5. 订单](#5-订单)
- [6. 退款记录](#6-退款记录)
- [7. 通知记录](#7-通知记录)
- [8. 商户](#8-商户)
- [9. 商户组与支付规则](#9-商户组与支付规则)
- [10. 授权域名与邀请码](#10-授权域名与邀请码)
- [11. 资金明细](#11-资金明细)
- [12. 支付通道](#12-支付通道)
- [13. 支付方式、轮询组、公众号 / 小程序](#13-支付方式轮询组公众号--小程序)
- [14. 结算](#14-结算)
- [15. 转账付款（代付）](#15-转账付款代付)
- [16. 投诉](#16-投诉)
- [17. 风控](#17-风控)
- [18. 系统](#18-系统)
- [19. 审计动作一览](#19-审计动作一览)
- [20. 路由一览](#20-路由一览)
- [21. 商户增值（扩展）](#21-商户增值扩展)
- [22. 分账与子通道（扩展）](#22-分账与子通道扩展)
- [23. 账户与触达（扩展）](#23-账户与触达扩展)
- [24. 财务总账（扩展）](#24-财务总账扩展)
- [25. 商户进件（扩展）](#25-商户进件扩展)

## 1. 通用约定

### 1.1 请求

- 写请求（POST / PUT）的请求体是 JSON，`Content-Type: application/json`。请求体里出现未定义的字段返回 400。
- 标了「请求体可省略」的接口允许不带请求体（`Content-Length: 0`）；没有参数的操作类接口（如补单、解锁、踢下线）不读取请求体。
- 登录态用 HttpOnly Cookie `gp_admin` 维持（`SameSite=Lax`，生产环境带 `Secure`）。会话 2 小时无操作过期，最长 7 天。
- **CSRF**：登录后所有非 GET 请求必须带请求头 `X-CSRF-Token`，值取自登录响应或 `GET /auth/session` 的 `csrf_token`。
  缺失或不匹配返回 HTTP 403、`code=1005`（与「没有权限」的 `code=403` 区分）。前端收到 1005 时应重新 `GET /auth/session`
  取新的 `csrf_token` 后把原请求重试一次（`@goepay/ui` 的 API 客户端已内置）。`/auth/login`、`/auth/logout` 不需要。
- 所有响应带 `Cache-Control: no-store`。

### 1.2 响应信封

成功：

```json
{"code": 0, "msg": "ok", "data": {}}
```

失败（HTTP 状态码同时反映错误类别）：

```json
{"code": 400, "msg": "请选择通道"}
```

`msg` 可以直接展示给用户。`code` 的取值：

| HTTP | code | 含义 |
| --- | --- | --- |
| 400 | 400 | 参数错误 |
| 401 | 401 | 未登录、会话已失效（含权限 / 超管身份 / 状态被修改、账号被删除或停用后的下一次请求）；登录接口的「账号或密码错误」「动态验证码错误」 |
| 401 | 1002 | 登录需要二次验证码，`data.totp_required = true` |
| 403 | 403 | 没有该接口的权限点；非超级管理员修改密钥类或「仅超管」配置 |
| 403 | 1005 | CSRF 校验失败（页面已过期）：刷新会话取新的 `csrf_token` 后重试 |
| 403 | 1006 | 敏感操作需要二次验证：请求体带上 `admin_password`（`data.totp_required` 时再带 `admin_totp`）后重发，见 [1.9 节](#19-敏感操作二次验证) |
| 404 | 404 | 资源或接口不存在 |
| 405 | 405 | 路径存在但请求方法不对 |
| 409 | 409 | 冲突：唯一键重复、重复处理同一张单据、投诉正在同步等 |
| 422 | 422 | 业务规则不允许（状态不对、仍被引用等） |
| 422 | 1007 | 二次验证未通过：本人登录密码或动态验证码不正确（含没有填写） |
| 422 | 1001 | 余额不足 |
| 422 | 1004 | 订单已支付 |
| 422 | 1101–1105 | 交易核心的业务错误（如 1104 上游拒绝退款），按 `msg` 展示即可 |
| 429 | 429 | 接口限速，响应头带 `Retry-After`（秒） |
| 429 | 1003 | 登录连续失败被临时锁定；动态验证码连续错误被锁定；高危操作的密码确认连续错误被锁定 |
| 501 | 1999 | 当前版本尚未提供的功能（目前只有「更换订单通道」） |
| 500 / 502 | 同 HTTP | 内部错误 / 上游通道异常（不泄漏内部细节） |

前端只应把 **HTTP 401** 当作「需要重新登录」；登录页上 `data.totp_required = true` 时停留并要求输入动态码。
二次确认密码错误是 422（业务码 1007），不会让管理员掉线。

少数失败响应也带 `data`（见各接口）：登录需要动态码、需要二次验证（1006）、上游拒绝退款（带退款单）、代付查询失败（带代付单详情）。

### 1.3 字段格式

- 字段名一律 `snake_case`。
- 金额：元为单位的字符串，两位小数，如 `"12.34"`。请求里的金额同样建议传字符串；最多两位小数。
- 费率、比例：百分比字符串，如 `"0.60"` 表示 0.6%，`"100.00"` 表示 100%（字段名以 `_bp` 结尾的都是这种格式）。
- 时间：RFC 3339，如 `"2026-01-02T15:04:05+08:00"`；日期：`"2026-01-02"`（Asia/Shanghai）。
- 可为空的字段输出 `null`，列表为空输出 `[]`。
- 响应对象可能随版本追加字段（示例只列出本文写作时的字段），前端应忽略不认识的字段。
- 枚举值（状态、类型等）输出数值或短字符串，中文名称见 `GET /dict/enums`；多数列表项同时带 `*_text` / `*_name` 展示字段。

### 1.4 分页、时间范围、排序

列表接口的查询参数：`page`（从 1 开始，默认 1）、`page_size`（默认 20，最大 100）。响应：

```json
{"code": 0, "msg": "ok", "data": {"items": [], "total": 0, "page": 1, "page_size": 20}}
```

部分列表在 `data` 里附带额外字段（`summary`、`status_counts`、`range`），见各接口说明。
数据量小的列表（商户组、支付方式、轮询组、公众号、公告、任务、管理员等）不分页，只返回 `{"items": [...]}`。

时间范围参数统一为 `from`、`to`，接受 RFC 3339、`2026-01-02 15:04:05`、`2026-01-02`
（后两种按 Asia/Shanghai；`to` 只给日期时包含当天）。无法解析的值按「未填写」处理。
流水类列表在 `from`、`to` 都没给时有默认范围（最近 N 天，含今天），各接口单独注明。
统计类接口的 `from`、`to` 只接受 `YYYY-MM-DD`，格式不对返回 400。

`sort` 参数的值是字段名，前面加 `-` 表示倒序，如 `sort=-amount`；不认识的值按默认排序。

`status_counts` 是以状态值为下标的定长数组，给出**全表**各状态的记录数（不受筛选条件影响），用来渲染状态页签上的数量。

### 1.5 权限

每条路由要求的权限点列在各节表格的「权限」列：

- `登录`：任何已登录的管理员；
- `超管`：仅超级管理员（`is_super = true`）；
- 其它为权限点（如 `order.view`）。超级管理员拥有全部权限点。

会话里记录登录时管理员的「会话版本号」（`admin_users.session_version`）。每个请求都会重新读取管理员的状态、超管身份、
权限与版本号：权限、超管身份、状态被修改（数据库触发器自动把版本号加一）、密码被重置、二次验证被清除，或管理员被删除后，
其已有会话在**下一个请求**即失效（401），不依赖吊销会话是否成功；吊销会话失败时相关操作返回错误而不是静默忽略。
升级前登录的会话版本号视为 0，升级后照常可用，直到该管理员第一次发生上述变化。

权限点清单（`GET /perms` 返回同样的内容）：

| 权限点 | 分组 | 说明 |
| --- | --- | --- |
| `dashboard.view` | 概览 | 查看仪表盘与交易统计 |
| `order.view` | 订单 | 查看订单、退款记录、通知记录 |
| `order.operate` | 订单 | 补单、重发通知、冻结 / 解冻、关闭订单 |
| `order.refund` | 订单 | 订单退款 |
| `merchant.view` | 商户 | 查看商户、商户组、授权域名、邀请码 |
| `merchant.edit` | 商户 | 新增 / 编辑商户与商户组、审核域名、管理邀请码、解除登录锁定、强制下线 |
| `merchant.balance` | 商户 | 调整商户余额、查看资金明细 |
| `merchant.security` | 商户 | 商户安全设置（高危）：重置商户登录密码 / API 密钥 / 二次验证、设置 RSA 公钥、修改登录邮箱 / 手机号与签名方式、开关代付与密钥登录、修改结算账户；每次操作都要再次输入本人登录密码（见 8 节「商户安全设置」） |
| `merchant.export` | 商户 | 导出商户列表（不含密钥、结算账号等敏感字段；还需要 `merchant.view`） |
| `channel.view` | 通道 | 查看支付方式、支付通道、轮询组、公众号 / 小程序 |
| `channel.edit` | 通道 | 编辑支付方式、支付通道（含密钥参数）、轮询组、公众号 / 小程序 |
| `settle.view` | 结算 | 查看结算记录 |
| `settle.operate` | 结算 | 生成批次、标记完成、驳回、打款 |
| `transfer.view` | 代付 | 查看代付记录 |
| `transfer.operate` | 代付 | 发起代付、查询通道余额 |
| `complaint.view` | 投诉 | 查看投诉 |
| `complaint.operate` | 投诉 | 回复、处理、同步投诉 |
| `risk.manage` | 风控 | 黑名单、风控记录 |
| `system.config` | 系统 | 系统设置（密钥类与「仅超管」配置除外）、公告、查看与手动运行定时任务（启停、改间隔、运行清理类任务仅超管）、系统信息 |
| `system.admin` | 系统 | 管理员与权限（仅超管可授予；管理员管理接口本身要求超管） |
| `system.log` | 系统 | 操作日志 |
| `ledger.view` | 财务 | 查看科目余额表、记账凭证、对账记录（扩展，见第 24 节） |

### 1.6 限速

登录接口按来源（IPv4 地址或 IPv6 /64）限 30 次 / 分钟。敏感或昂贵的操作按「管理员 + 接口域」限速，超出返回 429：

| 接口 | 上限 |
| --- | --- |
| `/profile/password`、`/profile/totp/*`（POST） | 20 次 / 分钟 |
| 各 `*/export` 导出、`/stats/recalc` | 10 次 / 分钟 |
| 退款、退款查询 | 60 次 / 分钟 |
| 订单操作（补单、重发、冻结、解冻、关闭、换通道、单条重发通知） | 120 次 / 分钟 |
| `/notify-tasks/resend-failed`、`/settlements/auto-run`、`/complaints/sync` | 6 次 / 分钟 |
| 商户安全设置（重置密码 / 密钥 / 公钥 / 二次验证） | 30 次 / 分钟 |
| `/merchants/{id}/impersonate` | 10 次 / 分钟 |
| `/merchants/{id}/balance` | 30 次 / 分钟 |
| `/channels/{id}/test`、`/channels/{id}/balance`、`/jobs/{name}/run` | 30 次 / 分钟 |
| 结算操作 | 120 次 / 分钟 |
| 代付操作 | 60 次 / 分钟 |
| `/platform-key/regenerate` | 5 次 / 小时 |
| 管理员账号管理（新增、修改、删除、重置密码 / 二次验证；含被二次验证拦下的请求） | 30 次 / 分钟 |
| `POST /ledger/checks`、`POST /ledger/rollup` | 6 次 / 分钟 |

### 1.7 CSV 导出

导出接口是 GET，直接返回文件（`Content-Type: text/csv; charset=utf-8`，`Content-Disposition: attachment`），不走 JSON 信封；
出错时（如没有权限）仍返回 JSON 失败信封。约定：

- UTF-8 带 BOM，表头为中文，时间为 `2026-01-02 15:04:05`（Asia/Shanghai），金额为元。
- 筛选参数与对应列表接口相同（不需要分页参数），单次最多导出 100000 行（商户导出 50000 行）；超出的部分被截断，请缩小筛选范围分批导出。
- 以 `=`、`+`、`-`、`@` 开头的文本单元格前面会加单引号（防止表格软件把它当公式执行）；纯数字（含负数）不加。
- 每次导出都写审计日志。

### 1.8 密钥与敏感字段

- 密钥类字段**不回显**：通道参数里的密钥、公众号 AppSecret、系统设置里的密文项只返回「是否已设置」与掩码。
- 保存时密钥字段留空（或原样提交掩码）表示不修改。
- 一次性明文：新建商户 / 重置商户密钥返回的 `api_key`、未指定密码的「重置密码」返回的随机 `password`，只在该次响应里出现一次。
- 敏感操作都写审计日志（动作名见[第 19 节](#19-审计动作一览)），可在 `GET /audit-logs` 查询；审计详情只记字段名，不记密钥值。
- **审计写不进去时，高危操作不会「悄悄成功」**（数据库故障等）：
  - 管理员账号管理（新增 / 修改 / 删除 / 重置密码 / 重置二次验证）、编辑商户：审计与改动在同一个数据库事务里，
    审计失败则改动回滚，返回 500「操作日志写入失败，本次操作未生效，请稍后再试」。
  - 挂了二次验证的其它接口（[1.9 节](#19-敏感操作二次验证)的清单）：业务动作由各自的 service 在自己的事务里完成，
    审计随后写入；审计失败时动作已经生效，但接口返回 500「操作已执行，但操作日志写入失败，请立即联系超级管理员核对本次操作」
    （不返回成功响应的内容），同时把动作、对象、操作人、IP 与详情写进服务器错误日志。
  - 其余接口（查看类、公告、商户组等）审计失败时只记服务器日志，不影响响应。

### 1.9 敏感操作二次验证

动钱、改收款去向、改通道密钥、改系统配置、管理管理员账号这些接口只凭登录会话不够（会话被盗时攻击者手里没有密码），
还要验证**当前管理员本人的登录密码**。分两档：

| 档位 | 行为 | 适用 |
| --- | --- | --- |
| 宽限期 | 本会话最近 **5 分钟**内通过过一次密码校验（登录本身算一次）就直接放行；否则要求带密码 | 下表「宽限期」一栏的接口 |
| 每次都要 | 每个请求都要带密码；操作者自己开启了二次验证时还要带本人的动态验证码 | 管理员账号管理（见 [18 节「管理员」](#管理员)） |

协议：

1. 没带密码（且不在宽限期内）时返回 **HTTP 403、`code = 1006`**，处理函数不会执行：

   ```json
   {"code": 1006, "msg": "该操作需要验证你的登录密码",
    "data": {"reauth": true, "totp_required": false, "every_time": false, "grace_seconds": 300}}
   ```

   `totp_required`：还需要动态验证码；`every_time`：该接口每次都要验证；`grace_seconds`：这次验证通过后多少秒内免再次输入（0 表示没有宽限期）。
2. 前端弹出密码框，把 `admin_password`（以及 `totp_required` 时的 `admin_totp`，6 位数字）**并入原请求体的 JSON 对象**后原样重发
   （原请求没有请求体、或是 DELETE 时，发 `{"admin_password": "…"}` 并带 `Content-Type: application/json`）。
   这两个字段由中间件校验后从请求体里摘掉，各接口自己的请求体定义不受影响。带了密码的请求总是会校验密码（即使仍在宽限期内）。
3. 密码或动态码不正确返回 **HTTP 422、`code = 1007`**（「登录密码不正确」「动态验证码不正确」），写审计 `admin.reauth.fail`
   （`detail.path` 为接口路径），不会让管理员掉线；失败次数与登录共用阶梯锁定，被锁定时返回 429 / 1003。
   「每次都要」的接口只带了密码、还缺动态码时返回 403 / 1006 且 `data.totp_required = true`。
4. 校验通过后本会话进入宽限期。宽限标记存在服务端（Redis），绑定会话令牌、管理员与会话版本号：换一个会话（另一台设备）、
   退出登录、改密 / 被重置密码之后都不再有效；Redis 不可用时视为不在宽限期内。

管理后台前端（`web/apps/admin/src/api.ts`）对 1006 做了统一处理：任何接口返回 1006 时弹出密码框并自动重发，页面代码不需要关心。
直接调用接口的脚本可以在每个敏感请求里都带上 `admin_password`。

宽限期档的接口：

| 模块 | 接口 |
| --- | --- |
| 退款、解冻 | `POST /orders/{trade_no}/refund`、`POST /refunds/{refund_no}/resolve`、`POST /orders/{trade_no}/unfreeze`（把冻结的货款加回商户余额） |
| 调账 | `POST /merchants/{id}/balance` |
| 通道 | `POST /channels`、`PUT /channels/{id}`、`POST /channels/{id}/status`、`POST /channels/{id}/copy`、`DELETE /channels/{id}`、`POST /channels/{id}/test`、`PUT /channels/{id}/features` |
| 子通道 | `POST /sub-channels`、`PUT /sub-channels/{id}`、`POST /sub-channels/{id}/status`、`POST /sub-channels/{id}/review`、`DELETE /sub-channels/{id}` |
| 公众号 / 小程序 | `POST /wx-accounts`、`PUT /wx-accounts/{id}`、`DELETE /wx-accounts/{id}` |
| 进件申请 | `POST /applyments/{id}/submit`、`POST /applyments/{id}/op`、`POST /applyments/{id}/pay-status`、`PUT /applyments/{id}/merchant`、`PUT /applyments/{id}/status`，以及 `submit = true` 的 `POST /applyments`、`PUT /applyments/{id}`（只存草稿不需要） |
| 进件渠道 | `POST /apply-channels`、`PUT /apply-channels/{id}`、`POST /apply-channels/{id}/status`、`DELETE /apply-channels/{id}` |
| 结算 | `POST /settlements`、`POST /settlements/auto-run`、`POST /settlements/{id}/complete`、`POST /settlements/{id}/pay`、`POST /settle-batches/{batch_no}/complete` |
| 代付 | `POST /transfers`、`POST /transfers/{biz_no}/fail` |
| 分账 | `POST /profit-share/orders/{share_no}/resolve-owed`、`POST /profit-share/receivers`、`PUT /profit-share/receivers/{id}`、`POST /profit-share/receivers/{id}/reveal`、`POST /profit-share/orders/{share_no}/submit`、`POST /profit-share/orders/{share_no}/return` |
| 保证金、邀请 | `PUT /deposits/{id}/required`、`POST /deposits/{id}/refund`、`POST /deposits/{id}/offset`、`POST /deposits/{id}/penalty`、`PUT /merchants/{id}/inviter` |
| 系统 | `PUT /settings`、`DELETE /settings/{key}`、`PUT /jobs/{name}`、`POST /jobs/{name}/run`（仅清理类任务 `cleanup`、`messaging_clean`） |

以下接口沿用各自原有的「每次都在请求体里带本人密码」的做法（字段名见各节），不走宽限期，也不返回 1006：
商户安全设置（`admin_password`，含编辑商户时改动安全字段）、`POST /merchants/{id}/impersonate`、`POST /platform-key/regenerate`、
`POST /realname/{id}/reveal`、个人设置里绑定 / 关闭二次验证（均为 `password`）。它们的密码错误同样返回 422 / 1007，校验通过同样会开启本会话的宽限期。
`POST /profile/password` 改密校验的是原密码（字段 `old_password`，开启了二次验证时另带 `totp_code`），错误同样返回 422 / 1007、写审计 `admin.reauth.fail`
并计入同一套阶梯锁定（429 / 1003）；改密后全部会话下线，需要重新登录。

## 2. 认证与个人

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| POST | `/auth/login` | 无 | 登录 |
| POST | `/auth/logout` | 无 | 退出（不要求 CSRF） |
| GET | `/auth/session` | 登录 | 当前会话 |
| POST | `/profile/password` | 登录 | 修改自己的密码 |
| POST | `/profile/totp/setup` | 登录 | 生成二次验证密钥与二维码 |
| POST | `/profile/totp/enable` | 登录 | 校验动态码并开启二次验证 |
| POST | `/profile/totp/disable` | 登录 | 关闭二次验证 |
| GET | `/profile/login-logs` | 登录 | 自己的登录日志（分页） |
| GET | `/profile/sessions` | 登录 | 自己的在线会话 |
| DELETE | `/profile/sessions/{id}` | 登录 | 下线自己的某个会话 |

### POST /auth/login

```json
{"username": "admin", "password": "******", "totp_code": "123456"}
```

`totp_code` 仅在账号开启了二次验证时需要。成功后写入 Cookie，`data` 与 `GET /auth/session` 相同：

```json
{
  "user": {"id": 1, "username": "admin", "is_super": true, "totp_enabled": false,
           "last_login_at": "2026-01-02T15:04:05+08:00", "last_login_ip": "192.0.2.10"},
  "is_super": true,
  "permissions": ["dashboard.view", "order.view", "..."],
  "csrf_token": "yFJL_8sThDaa42Ow4J89cK7WfEjiAoq_",
  "expires_at": "2026-01-09T15:04:05+08:00",
  "site_name": "GoePay"
}
```

超级管理员的 `permissions` 是全部权限点。失败情形：

| HTTP | 响应 | 说明 |
| --- | --- | --- |
| 401 | `{"code":401,"msg":"…"}` | 账号或密码错误、账号已停用 |
| 401 | `{"code":1002,"msg":"请输入二次验证码","data":{"totp_required":true}}` | 密码正确但没带动态码 |
| 401 | `{"code":401,"msg":"动态验证码错误","data":{"totp_required":true}}` | 动态码不正确 |
| 429 | `{"code":1003,"msg":"登录失败次数过多，请 1 分钟后再试"}` | 同一账号在同一来源连续失败 5 次起按阶梯临时锁定；同一来源失败过多同样锁定（「来源」为 IPv4 地址或 IPv6 的 /64 网段，IPv6 另按 /48 聚合一档）；同一账号各处累计失败超过 10 次后渐进延迟（最长 5 秒），累计 20 次后**账号锁定 15 分钟**（锁定期间口令正确也拒绝，提示相同；同时发出「安全告警」通知，可在商户 / 管理员列表手动解锁）。窗口均为 24 小时 |
| 429 | `{"code":1003,"msg":"动态验证码错误次数过多，请 15 分钟后再试"}` | 同一账号动态码连续错误 5 次（15 分钟内，与口令失败分开计数）后锁定动态码输入 15 分钟，锁定期间正确的动态码也拒绝；同时发出「安全告警」 |
| 429 | `{"code":429,"msg":"请求过于频繁，请稍后再试"}` | 超过每 IP 每分钟 30 次 |

登录成功、失败、退出都写审计日志（`login`、`login_fail`、`logout`）。

### 个人设置

- `POST /profile/password`：`{"old_password": "…", "new_password": "…", "totp_code": "123456"}`。`totp_code` 仅在本人开启了二次验证时需要，
  缺少或不正确返回 422 / 1007 且 `data.totp_required = true`。成功返回 `{"relogin": true}`，
  并吊销该管理员的全部会话（含当前会话）、清除 Cookie，前端应回到登录页。
- `POST /profile/totp/setup`：`{"password": "当前登录密码"}`。返回
  `{"secret": "BASE32…", "otpauth_url": "otpauth://totp/…", "qr_data_url": "data:image/png;base64,…", "expires_in": 600}`。
  密钥只暂存 10 分钟，尚未生效。已开启时返回 409。
- `POST /profile/totp/enable`：`{"code": "123456"}`。校验通过后生效，返回 `{"totp_enabled": true}`，其它设备上的会话被下线（当前会话保留）。
  暂存过期返回 422「绑定已过期，请重新生成二维码」。
- `POST /profile/totp/disable`：`{"password": "…", "code": "123456"}`，返回 `{"totp_enabled": false}`。
- 密码不正确统一返回 422 / 1007「登录密码不正确」（含 `POST /profile/password` 的原密码），连续输错被锁定返回 429 / 1003；动态码不正确返回 422「动态验证码不正确」。
- `GET /profile/login-logs`：分页，项为审计日志（`action` 为 `login` / `login_fail` / `logout`）：
  `{"id": 2, "actor_type": 1, "actor_id": 1, "action": "login", "target": "admin", "detail": {}, "ip": "192.0.2.10", "created_at": "…"}`。
- `GET /profile/sessions`：`{"items": [{"id": "2d99270a561df4d0", "ip": "192.0.2.10", "ua": "Mozilla/5.0 …", "created_at": "…", "expires_at": "…", "current": true}]}`。
- `DELETE /profile/sessions/{id}`：`id` 取自上面的列表；不存在返回 404。

## 3. 字典、权限点、角标

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/dict` | 登录 | 一次取回 `enums`、`pay_types`、`channels`、`groups` |
| GET | `/dict/enums` | 登录 | 全部枚举 |
| GET | `/dict/pay-types` | 登录 | 支付方式下拉 |
| GET | `/dict/channels` | 登录 | 通道下拉 |
| GET | `/dict/groups` | 登录 | 商户组下拉 |
| GET | `/dict/merchants` | 登录 + 需要选商户的权限之一 | 商户搜索下拉 |
| GET | `/perms` | 登录 | 权限点字典 |
| GET | `/badges` | 登录 | 侧边栏待办角标 |

- `GET /dict`：`{"enums": {...}, "pay_types": [...], "channels": [...], "groups": [...]}`，各部分的项与下面的单独接口相同。
- `GET /dict/enums`：`{"order_status": [{"value": 0, "label": "未支付"}, ...], ...}`。键与取值：

| 键 | 取值 |
| --- | --- |
| `order_status` | 0 未支付、1 已支付、2 已退款、3 已冻结 |
| `biz_type` | 0 API订单、2 余额充值、3 收款码、9 测试支付 |
| `refund_status` | 0 处理中、1 退款成功、2 退款失败、3 异常待人工（见第 6 节） |
| `refund_source` | 0 API、1 商户后台、2 管理后台、3 系统 |
| `notify_status` | 0 待投递、1 成功、2 已放弃 |
| `merchant_status` | 1 正常、2 待审核、0 已封禁 |
| `settle_type` | 1 支付宝、2 微信、3 QQ钱包、4 银行卡 |
| `settle_status` | 0 待结算、2 处理中、1 已完成、3 已驳回 |
| `batch_status` | 0 待处理、1 已完成 |
| `transfer_status` | 0 处理中、1 成功、2 失败 |
| `transfer_source` | 0 API、1 商户后台、2 管理后台、3 结算打款 |
| `transfer_type` | `alipay` 支付宝、`wxpay` 微信、`bank` 银行卡 |
| `complaint_status` | 0 待处理、1 处理中、2 已完成 |
| `author_type` | 0 系统、1 平台、2 商户、3 用户（投诉回复的作者） |
| `domain_status` | 0 待审核、1 已通过、2 已拒绝 |
| `invite_status` | 0 未使用、1 已使用 |
| `channel_mode` | 0 平台代收、1 商户直清 |
| `rule_mode` | 0 关闭、1 自动、2 指定通道、3 轮询组 |
| `roll_kind` | 0 顺序轮询、1 权重随机 |
| `fee_mode` | 0 商户承担、1 买家承担 |
| `key_type` | 0 MD5 与 RSA、1 仅 RSA |
| `sign_version` | 0 MD5、1 RSA |
| `pay_device` | 0 全部设备、1 仅电脑、2 仅手机 |
| `wx_kind` | 0 公众号、1 小程序 |
| `direction` | 1 收入、2 支出 |
| `balance_biz` | `order_income` 订单收入、`order_fee` 订单服务费、`refund` 订单退款、`refund_fee_return` 退款退回、`settle` 余额结算、`settle_return` 结算退回、`transfer` 代付转账、`transfer_return` 代付退回、`recharge` 余额充值、`adjust` 后台调账、`order_freeze` 订单冻结、`order_unfreeze` 订单解冻 |
| `black_kind` | 0 支付账号、1 IP地址 |
| `risk_kind` | `keyword` 违禁词、`blacklist` 黑名单、`domain` 域名未授权、`rate_limit` 频率限制、`notify_fail` 通知失败、`amount_mismatch` 金额不符、`closed_paid` 关闭后到账、`refund_manual` 退款待人工 |
| `job_status` | 0 未运行、1 成功、2 失败 |
| `actor_type` | 0 系统、1 管理员、2 商户 |
| `status` | 1 启用、0 停用（通用开关） |

- `GET /dict/pay-types`：`{"items": [{"id": 1, "name": "alipay", "show_name": "支付宝", "status": 1}]}`。
- `GET /dict/channels`：`{"items": [{"id": 1, "name": "通道 A", "plugin": "mock", "pay_type_id": 1, "mode": 0, "status": 1}]}`。
- `GET /dict/groups`：`{"items": [{"id": 0, "name": "默认用户组"}]}`（ID 0 是默认组）。
- `GET /dict/merchants?q=`：按关键字搜索（规则同商户列表的 `keyword`），最多 20 条：
  `{"items": [{"id": 1000, "name": "shop@example.com", "status": 1}]}`。
  需要拥有以下任一权限：`merchant.view`、`order.view`、`merchant.balance`、`settle.view`、`transfer.view`（这些模块的页面上有商户选择器）；
  只有投诉、风控、仪表盘、系统等权限的管理员返回 403。
- `GET /perms`：`{"items": [{"key": "order.view", "group": "订单", "title": "查看订单与通知记录"}]}`。
- `GET /badges`：`{"complaints": 0, "merchants": 0, "settlements": 0, "transfers": 0, "refunds": 0, "domains": 0}`，
  依次是待处理投诉、待审核商户、待结算的结算单、处理中的代付、处理中的退款、待审核域名。没有对应查看权限的项恒为 0。

## 4. 仪表盘与交易统计

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/dashboard` | `dashboard.view` | 仪表盘 |
| GET | `/dashboard/trend` | `dashboard.view` | 最近 N 天趋势 |
| GET | `/stats/report` | `dashboard.view` | 分维度报表 |
| GET | `/stats/overview` | `dashboard.view` | 区间合计与环比 |
| GET | `/stats/trend` | `dashboard.view` | 任意区间趋势 |
| GET | `/stats/report/export` | `dashboard.view` | 报表导出 CSV |
| POST | `/stats/recalc` | `system.config` | 重算某天的统计 |
| GET | `/stats/region` | `dashboard.view` | 地区数据统计（见下文「统计补充」） |
| GET | `/stats/region/export` | `dashboard.view` | 地区数据统计导出 CSV |
| GET | `/stats/buyers` | `dashboard.view` + `order.view` | 支付用户统计（分页） |
| GET | `/stats/buyers/export` | `dashboard.view` + `order.view` | 支付用户统计导出 CSV |
| GET | `/stats/transfers` | `dashboard.view` + `transfer.view` | 代付统计：付款账号 / 通道 / 商户（分页） |
| GET | `/stats/transfers/export` | `dashboard.view` + `transfer.view` | 代付统计导出 CSV |
| GET | `/stats/complaints` | `dashboard.view` | 投诉统计 |

统计指标对象（下文称 **Metrics**）：

```json
{"order_count": 12, "paid_count": 9, "paid_amount": "880.00", "merchant_amount": "871.20", "profit": "8.80",
 "refund_count": 1, "refund_amount": "10.00", "success_rate": "75.00", "avg_amount": "97.78"}
```

`success_rate` = 成功笔数 / 下单数（百分比字符串），`avg_amount` = 成交金额 / 成功笔数。

### GET /dashboard

```json
{
  "today": {"…Metrics": ""}, "yesterday": {"…Metrics": ""},
  "amount_change": "12.50", "rate_change": "-3.20",
  "merchant_count": 128, "balance_total": "52310.88",
  "pending_settle": {"count": 3, "amount": "900.00", "fee": "9.00", "real_amount": "891.00"},
  "settled_today": {"count": 1, "amount": "300.00", "fee": "3.00", "real_amount": "297.00"},
  "todo": {"complaints": 0, "merchants": 0, "settlements": 3, "transfers": 0, "refunds": 0, "domains": 0},
  "trend": {"days": ["2026-01-01"], "total": [{"day": "2026-01-01", "…Metrics": ""}],
            "series": [{"pay_type_id": 1, "name": "alipay", "show_name": "支付宝",
                        "paid_amount": ["0.00"], "paid_count": [0], "profit": ["0.00"]}]},
  "pay_types": [{"id": 1, "name": "alipay", "label": "支付宝", "share": "100.00", "…Metrics": ""}],
  "channels": [{"id": 1, "name": "mock", "label": "通道 A", "share": "100.00", "…Metrics": ""}],
  "merchants": [{"id": 1000, "name": "", "label": "shop@example.com", "share": "100.00", "…Metrics": ""}],
  "recent_orders": [{"trade_no": "2026010215040500001", "out_trade_no": "ORDER-1", "merchant_id": 1000,
                     "merchant_name": "shop@example.com", "name": "测试商品", "amount": "10.00", "pay_amount": "10.00",
                     "pay_type_id": 1, "pay_type_name": "alipay", "pay_type_show_name": "支付宝", "channel_id": 1,
                     "status": 1, "closed": false, "created_at": "…", "paid_at": "…"}],
  "order_status": {"paid": 9, "unpaid": 3},
  "generated_at": "2026-01-02T15:04:05+08:00"
}
```

- `amount_change`、`rate_change`：今天相对昨天的变化百分比（带符号的字符串）；昨天为 0 无法比较时是空串 `""`。
- `trend` 默认是最近 7 天（含今天）；`series` 按支付方式分系列，各数组与 `days` 等长。
- `pay_types` / `channels` / `merchants` 是今日成交的分布（`share` 为成交金额占比）；通道项的 `name` 是插件名。
- 结果缓存 30 秒（`generated_at` 是生成时间）；`GET /badges` 同样缓存 30 秒。

### 趋势与报表

- `GET /dashboard/trend?days=30`：`days` 默认 7，超出上限（366）按上限处理。返回 `trend` 同上的结构 `{days, total, series}`。
- 报表类接口的公共查询参数：

| 参数 | 说明 |
| --- | --- |
| `from`、`to` | `YYYY-MM-DD`，默认最近 7 天（`to` 默认今天，`from` 默认 `to` 往前 6 天）；`to` 早于 `from` 返回 400，按天统计与趋势最长 366 天 |
| `merchant_id`、`channel_id`、`pay_type_id` | 可选筛选 |
| `dim` | 仅 `/stats/report`：`day`（默认）、`merchant`、`channel`、`pay_type` |
| `limit` | 仅 `/stats/report` 的非按天维度：按成交额降序返回的最大行数，默认与上限都是 1000 |

- `GET /stats/report`：

```json
{"dim": "day", "from": "2026-01-01", "to": "2026-01-07", "total": {"…Metrics": ""},
 "rows": [{"key": "2026-01-01", "id": 0, "name": "", "label": "2026-01-01", "share": "14.20",
           "…Metrics": "", "net_amount": "870.00"}]}
```

  `dim=day` 时 `key` / `label` 是日期、`id` 为 0，区间内没有交易的日期也会补零输出；其它维度时 `id` 是商户号 / 通道 ID / 支付方式 ID，
  `label` 是展示名。`net_amount` = 成交金额 − 退款金额，`share` 为成交金额占合计的百分比。

- `GET /stats/overview`：区间合计与上一个等长区间的对比：

```json
{"from": "2026-01-08", "to": "2026-01-14", "prev_from": "2026-01-01", "prev_to": "2026-01-07",
 "current": {"…Metrics": ""}, "previous": {"…Metrics": ""},
 "amount_change": "8.00", "count_change": "5.10", "profit_change": "", "rate_change": "1.20"}
```

- `GET /stats/trend`：任意区间的 `{days, total, series}`（参数同上，不含 `dim`）。
- `GET /stats/report/export`：按 `/stats/report` 的参数导出 CSV，末行为合计。
- `POST /stats/recalc`：`{"day": "2026-01-02"}`，用订单 / 退款事实重算该日的统计聚合（聚合出现偏差时的修复手段），
  返回 `{"day": "2026-01-02", "rows": 3}`，`rows` 是被修正的聚合行数（交易统计与地区统计合计；已一致时为 0）。
  重算不加表锁：在只读快照里算出差额后只对有偏差的行做增量合并，期间入账照常进行。
  同一事务里也会重算地区聚合 `stats_region_daily`，`rows` 是两张表被修正的行数之和。

### 统计补充：地区、支付用户、代付、投诉

四类统计都只读聚合表或带索引的明细，**必须带时间范围**；`from` / `to` 都不给时取默认区间，只给一端时另一端按默认天数补齐，
超过跨度上限返回 400。导出接口与对应列表参数相同（不分页），写审计 `stats.export`，与其它导出共用每管理员每分钟 10 次的限速。

| 接口 | 时间口径 | 默认区间 | 跨度上限 | 数据来源 |
| --- | --- | --- | --- | --- |
| `/stats/region` | 业务日（同 `/stats/report`） | 最近 7 天 | 366 天 | 聚合表 `stats_region_daily` |
| `/stats/buyers` | 支付时间 | 最近 7 天 | 31 天 | 订单明细（部分索引 `orders_buyer_paid_idx`） |
| `/stats/transfers` | 申请时间 | 最近 30 天 | 366 天 | 代付单明细（索引 `transfers_created_idx`） |
| `/stats/complaints` | 投诉创建时间 | 最近 30 天 | 366 天 | 投诉单明细（索引 `complaints_created_idx`） |

**`GET /stats/region?from=&to=&merchant_id=`**：按买家下单 IP 的归属省份汇总（省份在下单时用离线 ip2region 库解析，
存为订单的 `province`，GB/T 2260 两位代码：11 北京 … 71 台湾、81 香港、82 澳门；0 = 未知）。

```json
{"from": "2026-01-01", "to": "2026-01-07", "total": {"…Metrics": ""},
 "rows": [{"province": 44, "name": "广东", "share": "35.20", "…Metrics": "", "net_amount": "310.00"},
          {"province": 0, "name": "未知", "share": "2.10", "…Metrics": "", "net_amount": "18.00"}]}
```

- `rows` 按成交额降序，只列出区间内有数据的省份；`share` 是成交额占合计的百分比。
- 未配置 IP 库、内网 / 保留地址、境外 IP、升级到 0009 之前的历史订单都计入 `0`（未知）。
- `order_count`（下单数）与 `/stats/report` 一样由定时汇总补齐，当天的数值可能偏小；成交、退款随支付 / 退款事务实时累加。
- 导出列：省份、代码、下单数、成功笔数、成功率、成交金额、商户实收、平台利润、退款笔数、退款金额、净成交额、占比，末行合计。

**`GET /stats/buyers?from=&to=&merchant_id=&buyer=&sort=&page=&page_size=`**：按买家支付账号（订单 `buyer`）汇总已支付订单，
没有记录支付账号的订单不参与。`buyer` 精确匹配（最长 128 字符）；`sort` 为 `amount`（默认，支付金额降序）、`count`、`last`（最近支付）。

```json
{"items": [{"buyer": "buyer@example.com", "paid_count": 3, "paid_amount": "300.00", "merchant_count": 2,
            "ip_count": 1, "last_paid_at": "2026-01-02T15:04:05+08:00", "blacklisted": false}],
 "total": 1, "page": 1, "page_size": 20, "range": {"from": "2026-01-01", "to": "2026-01-07"}}
```

`blacklisted` 表示该账号当前在支付账号黑名单中（未过期）。导出最多 20000 行。

**`GET /stats/transfers?dim=&from=&to=&merchant_id=&channel_id=&pay_type=&account=&page=&page_size=`**：代付统计，`dim`：

| `dim` | 分组 | 每行的标识 |
| --- | --- | --- |
| `account`（默认） | 收款方式 + 收款账号（付款账号统计） | `pay_type`、`account`、`name`（最近一次使用的户名） |
| `channel` | 代付通道 | `key` = 通道 ID，`label` = 通道名 |
| `merchant` | 发起商户 | `key` = 商户号（0 = 平台发起），`label` = 商户展示名 |

```json
{"items": [{"key": 0, "pay_type": "alipay", "account": "payee@example.com", "name": "张三", "label": "张三",
            "count": 3, "amount": "300.00", "success_count": 2, "success_amount": "200.00", "success_cost": "202.00",
            "processing_count": 1, "processing_amount": "100.00", "failed_count": 0, "failed_amount": "0.00",
            "merchant_count": 1, "last_created_at": "…", "last_paid_at": "…", "success_rate": "66.67"}],
 "total": 1, "page": 1, "page_size": 20, "dim": "account",
 "summary": {"count": 3, "amount": "300.00", "success_count": 2, "…": ""}, "success_rate": "66.67",
 "range": {"from": "2025-12-09", "to": "2026-01-07"}}
```

- 按代付单状态分成功（1）、处理中（0）、失败（2）三组；`success_cost` 是成功代付从商户余额扣减的合计（含手续费）。
- 列表按成功金额、申请金额降序；`summary` 是筛选条件下的总计（不受分页影响）。导出最多 20000 行。

**`GET /stats/complaints?from=&to=&merchant_id=&channel_id=`**：

```json
{"from": "2025-12-09", "to": "2026-01-07",
 "total": {"count": 4, "amount": "400.00", "pending_count": 1, "processing_count": 1, "done_count": 2},
 "days": [{"id": 0, "key": "2025-12-09", "label": "2025-12-09", "share": "0.00", "count": 0, "…": ""}],
 "channels": [{"id": 1, "key": "1", "label": "通道 A", "share": "75.00", "count": 3, "…": ""}],
 "merchants": [{"id": 1000, "key": "1000", "label": "shop@example.com", "share": "50.00", "count": 2, "…": ""}],
 "kinds": [{"id": 0, "key": "服务问题", "label": "服务问题", "share": "50.00", "count": 2, "…": ""}]}
```

`days` 对区间内每一天补零；`merchants` 只给投诉最多的前 20 名（未关联商户的投诉显示为「未关联商户」）；
`kinds` 是渠道返回的投诉类型原文，空值归入「未分类」。`amount` 是投诉单记录的涉及金额合计；状态 0 待处理、1 处理中、2 已完结。

## 5. 订单

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/orders` | `order.view` | 订单列表 |
| GET | `/orders/export` | `order.view` | 导出 CSV |
| GET | `/orders/{trade_no}` | `order.view` | 订单详情 |
| POST | `/orders/{trade_no}/refund` | `order.refund` | 退款 |
| POST | `/orders/{trade_no}/sync` | `order.operate` | 补单（向上游查询并同步状态） |
| POST | `/orders/{trade_no}/settle-foreign` | `order.operate`（需要二次验证） | 核对外币实收后入账（没有外币报价的旧订单） |
| POST | `/orders/{trade_no}/renotify` | `order.operate` | 重发商户通知 |
| POST | `/orders/{trade_no}/freeze` | `order.operate` | 冻结 |
| POST | `/orders/{trade_no}/unfreeze` | `order.operate` | 解冻 |
| POST | `/orders/{trade_no}/close` | `order.operate` | 关闭未支付订单 |
| POST | `/orders/{trade_no}/channel` | `order.operate` | 更换未支付订单的通道（当前返回 501） |

### POST /orders/{trade_no}/settle-foreign

外币收款（Stripe、PayPal）的订单没有下单时的外币报价时，网关不会自动入账。管理员在上游后台核对实收之后提交：

```json
{"currency": "usd", "foreign_amount": 171}
```

`foreign_amount` 是最小货币单位的整数（1.71 美元为 171）。接口会先向上游查单，上游确认已支付、且币种与金额和提交的完全一致才入账；
订单已有报价、上游未支付或不一致时返回 422。成功时返回最新的订单详情。

### GET /orders

| 参数 | 说明 |
| --- | --- |
| `q` | 统一搜索框：依次按平台订单号、上游交易号、商户订单号精确匹配（最长 64） |
| `trade_no`、`out_trade_no`、`api_trade_no` | 精确匹配；给了任一个时忽略 `q` |
| `merchant_id`、`channel_id`、`pay_type_id` | 筛选 |
| `status` | 订单状态（见 `order_status`） |
| `closed` | `1` 只看已关闭，`0` 只看未关闭；不传不筛选 |
| `biz_type` | 业务类型 |
| `buyer`、`name` | 买家账号、商品名称（模糊） |
| `amount_min`、`amount_max` | 订单金额范围（元） |
| `from`、`to` | 创建时间；未给且没有指定平台订单号 / 上游交易号 / 支付时间时默认最近 7 天 |
| `paid_from`、`paid_to` | 支付时间。**只给了支付时间、没给创建时间时**，自动补上创建时间条件：`from = paid_from − 1 天`、`to = paid_to`（订单有效期最长 1 天，支付必然在创建后 1 天内）；只给了 `paid_to` 时 `paid_from` 取 `paid_to` 前 7 天。补上的范围在响应的 `range` / `paid_range` 里 |
| `summary` | `1`：命中行数超过计数上限时也计算合计（见下文）；不传时超过上限不算合计 |
| `sort` | `created_at`（默认倒序）、`paid_at`、`amount`，可加 `-` 前缀 |

响应是分页结构，另带：

```json
{"items": [], "total": 1, "page": 1, "page_size": 20, "total_capped": false,
 "summary": {"count": 1, "amount": "10.00", "pay_amount": "10.00", "merchant_amount": "9.90", "refunded": "0.00"},
 "range": {"from": "2025-12-27T00:00:00+08:00", "to": "2026-01-03T00:00:00+08:00"},
 "paid_range": {"from": null, "to": null}}
```

- `total` 最多数到 10000：命中超过 10000 行时 `total = 10000`、`total_capped = true`（前端显示为「10,000+」，只能翻到前 10000 条，请缩小筛选范围），
  此时默认不计算合计，`summary` 为 `null`；带 `summary=1` 时照常计算（会扫描全部命中行）。未超过上限时 `total` 精确、`summary` 照常返回。
- `summary` 是当前筛选条件下的合计（不限于当前页）；`range` / `paid_range` 是实际生效的创建 / 支付时间范围（`to` 是不包含的上界，未限制的一端为 `null`）。

列表项：

```json
{"trade_no": "2026010215040500001", "out_trade_no": "ORDER-1", "api_trade_no": "", "upstream_no": "", "merchant_id": 1000,
 "biz_type": 0, "pay_type_id": 1, "channel_id": 1, "name": "测试商品",
 "amount": "10.00", "pay_amount": "10.00", "merchant_amount": "9.90", "profit": "0.10", "refunded": "0.00",
 "rate_bp": "99.00", "channel_mode": 0, "status": 1,
 "notify_url": "https://merchant.example.com/notify", "return_url": "https://merchant.example.com/return",
 "param": "", "sign_version": 0, "client_ip": "192.0.2.20", "device": "pc", "domain": "", "buyer": "", "ext": {},
 "created_at": "…", "expire_at": null, "paid_at": "…", "closed_at": null, "trade_date": "2026-01-02",
 "closed": false, "status_text": "已支付", "refundable": "10.00",
 "merchant_name": "shop@example.com", "pay_type_name": "alipay", "pay_type_show_name": "支付宝",
 "channel_name": "通道 A", "plugin": "mock"}
```

`closed` 为真时 `status_text` 是「已关闭」（关闭是未支付订单的附加状态，`status` 仍为 0）。`refundable` 是剩余可退金额。
`province` 是下单 IP 的归属省份（GB/T 2260 两位代码，0 = 未知，见第 4 节「统计补充」）。
`upstream_no` 是这笔订单发给上游通道的商户订单号（系统设置「上游订单号前缀」+ 平台订单号，下单时确定）；为空表示就是 `trade_no`。
到支付机构的商户平台查这笔交易时用它；它只在后台出现，商户接口与商户中心不返回。

### GET /orders/{trade_no}

```json
{
  "order": {"…": "同列表项"},
  "merchant": {"id": 1000, "name": "shop@example.com", "email": "shop@example.com", "phone": null,
               "group_id": 0, "status": 1, "balance": "9.90"},
  "channel": {"id": 1, "name": "通道 A", "plugin": "mock", "mode": 0, "status": 1, "rate_bp": "99.00", "cost_bp": "0.38"},
  "notify": {"id": 1, "trade_no": "…", "merchant_id": 1000, "status": 1, "attempts": 1, "next_at": "…",
             "last_at": "…", "last_code": 200, "last_error": "", "created_at": "…"},
  "refunds": [],
  "balance_records": [{"id": 1, "merchant_id": 1000, "direction": 1, "amount": "9.90", "balance_before": "0.00",
                       "balance_after": "9.90", "biz_type": "order_income", "trade_no": "…", "remark": "订单收入", "created_at": "…"}],
  "timeline": [{"at": "…", "kind": "created", "title": "创建订单", "detail": "金额 10.00 元"}],
  "actions": {"refund": true, "sync": false, "renotify": true, "freeze": true, "unfreeze": false,
              "close": false, "change_channel": false},
  "pay_url": ""
}
```

- `merchant`、`channel`、`notify` 在对应记录不存在时为 `null`。
- `timeline.kind`：`created`、`paid`、`closed`、`refund`、`notify`、`operate`（管理员 / 商户对该订单的操作，来自审计日志）；按时间正序。
- `actions` 指示当前状态下可用的操作按钮；`pay_url` 仅未支付且未关闭时非空（收银台地址）。

### 订单操作

`sync`、`renotify`、`freeze`、`unfreeze`、`close` 没有请求体，成功后返回**最新的订单详情**（结构同上）。
状态不允许时返回 422（如重复冻结、关闭已支付订单），订单不存在返回 404。
退款与解冻（`unfreeze`，把冻结的货款加回商户余额）需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）；补单、重发通知、冻结、关闭不需要。

`POST /orders/{trade_no}/refund`（请求体可省略，省略即全额退款）：

```json
{"amount": "5.00", "reason": "协商退款", "out_refund_no": "ADMRF-20260102150405-0a1b2c3"}
```

| 字段 | 说明 |
| --- | --- |
| `amount` | 退款金额；不传或 `"0"` 表示退剩余可退金额的全部 |
| `reason` | 退款原因，最长 200 |
| `out_refund_no` | 退款单号（幂等键），最长 64；同一商户下重复提交返回已有退款单，不会重复退款。**建议传**：管理后台前端在打开退款弹窗时生成（`ADMRF-时间-随机`），弹窗内重试复用同一个。不传时由系统生成，但不做去重（网络超时后重试可能产生第二笔退款） |
| `no_deduct` | 「不扣商户余额」；当前版本不支持，传 `true` 返回 422 |

成功（含「上游处理中」）返回：

```json
{"refund": {"refund_no": "2026010215040500002", "out_refund_no": "2026010215040500002", "trade_no": "…",
            "merchant_id": 1000, "amount": "5.00", "deduct_amount": "4.95", "status": 1, "api_refund_no": "…",
            "source": 2, "operator": "admin", "err_msg": "", "created_at": "…", "finished_at": "…"}}
```

`status = 0` 表示上游处理中，可稍后调 `POST /refunds/{refund_no}/sync`；`status = 3` 表示异常待人工（见第 6 节）。上游明确拒绝时返回失败信封并带上已置为失败的退款单：

```json
{"code": 1104, "msg": "退款失败：…", "data": {"refund": {"…": "", "status": 2, "err_msg": "…"}}}
```

`POST /orders/{trade_no}/channel`：`{"channel_id": 2}`。交易核心尚未提供该能力，当前固定返回
HTTP 501 `{"code": 1999, "msg": "当前版本暂不支持更换未支付订单的通道"}`；`actions.change_channel` 同时为 `false`，前端据此隐藏入口。

## 6. 退款记录

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/refunds` | `order.view` | 退款列表 |
| GET | `/refunds/export` | `order.view` | 导出 CSV |
| GET | `/refunds/{refund_no}` | `order.view` | 退款详情 |
| POST | `/refunds/{refund_no}/sync` | `order.refund` | 向上游查询处理中的退款 |
| POST | `/refunds/{refund_no}/resolve` | `order.refund` | 人工处理异常待人工的退款 |

- `GET /refunds` 参数：`merchant_id`、`refund_no`、`out_refund_no`、`trade_no`、`status`、`source`、`from`、`to`（默认最近 30 天）、
  `sort`（`created_at` 默认倒序、`amount`）。分页结构另带 `summary: {"count": 2, "amount": "12.00", "deduct_amount": "11.88"}`。
  列表项是退款单字段（见上一节）加 `status_text`、`source_text`、`merchant_name`。
- `GET /refunds/export`：参数同列表（同样默认最近 30 天），最多 100000 行。列：退款单号、商户退款单号、平台订单号、商户号、退款金额、扣商户余额、
  状态、来源、上游退款单号、操作人、失败原因、创建时间、完成时间。审计 `refund.export`。
- `GET /refunds/{refund_no}`：`{"refund": {...}, "order": {…订单列表项…}, "can_sync": false, "can_resolve": false}`；`can_sync` 在退款处理中时为真，
  `can_resolve` 在异常待人工时为真。原订单已不存在时 `order` 为 `null`。
- `POST /refunds/{refund_no}/sync`：无请求体，返回最新的退款详情（结构同上）。查询规则：
  - 上游查不到这笔退款（`RefundResult.NotFound`）时，发起不满 5 分钟按处理中处理（上游可能还没落单），超过 5 分钟才按失败处理并退回商户余额；
  - 通道不支持查询退款时，只有声明了「按退款单号幂等」的插件才会用同一退款单号重发一次；重发被拒绝不直接判失败，而是转为异常待人工；
    未声明幂等的插件不会重发，直接转为异常待人工（避免重复退款）。
- `POST /refunds/{refund_no}/resolve`：`{"result": "success", "note": "已在上游商户平台核对"}`。`result` 为 `success`（标记退款成功，不再变动余额）
  或 `fail`（确认失败：退回发起时扣的商户余额、恢复订单可退金额，并恢复退款时调低 / 取消 / 回退的分账，与上游明确失败的处理相同）；
  `note` 必填，最长 200：确认失败时写入退款单的失败原因（`人工确认失败：…`），两种结果都记入审计。只能处理 `status = 3` 的退款，其它状态返回 422；并发处理时后到的返回 409。
  返回最新的退款详情；审计 `refund.resolve`（含 `from`、`status`、`reason`）。

**异常待人工（`status = 3`）**：上游返回「退款异常」（微信支付 V3 `ABNORMAL`、V2 `CHANGE`，通常是买家账户异常、需走线下或上游后台处理），
或通道无法查询退款结果且重发不安全时进入该状态。系统**不自动补偿也不自动重发**，商户余额保持发起时扣回的状态，并记风控事件 `refund_manual`；
商户后台与对外接口把它显示为「处理中」。待办计数（`GET /badges`、仪表盘）中的「处理中的退款」包含该状态。

## 7. 通知记录

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/notify-tasks` | `order.view` | 商户通知任务列表 |
| POST | `/notify-tasks/{id}/resend` | `order.operate` | 重发单条 |
| POST | `/notify-tasks/resend-failed` | `order.operate` | 批量重发已放弃的通知 |

- `GET /notify-tasks` 参数：`merchant_id`、`trade_no`、`status`（见 `notify_status`）、`from`、`to`（默认最近 7 天）。列表项：

```json
{"id": 1, "trade_no": "2026010215040500001", "merchant_id": 1000, "status": 2, "attempts": 8,
 "next_at": "…", "last_at": "…", "last_code": 500, "last_error": "…", "created_at": "…",
 "status_text": "已放弃", "merchant_name": "shop@example.com"}
```

  每个订单只有一条通知任务，记录的是最近一次投递的结果（`attempts` 为累计次数）。
- `POST /notify-tasks/{id}/resend`：无请求体，把任务重新排入投递队列，返回 `null`。
- `POST /notify-tasks/resend-failed`（请求体可省略）：`{"merchant_id": 1000, "from": "2026-01-01", "to": "2026-01-02", "limit": 200}`。
  `from` / `to` 为 `YYYY-MM-DD`，默认最近 3 天；`limit` 默认 200、最大 500。返回 `{"resent": 12, "failed": 0}`。

## 8. 商户

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/merchants` | `merchant.view` | 商户列表 |
| GET | `/merchants/export` | `merchant.view` + `merchant.export` | 导出 CSV |
| GET | `/merchants/{id}` | `merchant.view` | 商户详情 |
| GET | `/merchants/{id}/logs` | `merchant.view` | 商户的登录 / 操作日志 |
| POST | `/merchants` | `merchant.edit` | 新增商户 |
| PUT | `/merchants/{id}` | `merchant.edit` | 编辑商户 |
| POST | `/merchants/{id}/reset-password` | `merchant.security` | 重置登录密码（需 `admin_password`） |
| POST | `/merchants/{id}/reset-key` | `merchant.security` | 重置 API 密钥（需 `admin_password`） |
| PUT | `/merchants/{id}/public-key` | `merchant.security` | 设置 / 清除商户 RSA 公钥（需 `admin_password`） |
| POST | `/merchants/{id}/unlock` | `merchant.edit` | 解除登录锁定 |
| POST | `/merchants/{id}/kick` | `merchant.edit` | 强制下线 |
| POST | `/merchants/{id}/reset-totp` | `merchant.security` | 清除二次验证（需 `admin_password`） |
| POST | `/merchants/{id}/impersonate` | 超管 | 以该商户身份登录商户中心 |
| POST | `/merchants/{id}/balance` | `merchant.balance` | 调整余额 |

### GET /merchants

参数：`id`、`group_id`、`parent_id`、`status`、`keyword`（商户号精确匹配，或邮箱、手机号、QQ、网站、结算账号、备注模糊匹配）、`from`、`to`（注册时间，无默认范围）、
`sort`（`id` 默认倒序、`balance`、`created_at`、`last_login_at`）。分页结构另带 `summary: {"count": 128, "balance_total": "52310.88"}`
（全部商户的数量与余额合计，不随筛选变化）与 `status_counts: [3, 120, 5]`（全部商户按状态计数，下标即状态值：0 已封禁、1 正常、2 待审核，供状态页签角标）。列表项：

```json
{"id": 1000, "group_id": 1, "parent_id": 0, "key_type": 0, "public_key": "", "email": "shop@example.com", "phone": null,
 "qq": "", "site_url": "", "balance": "0.00", "settle_type": 1, "settle_account": "shop@example.com", "settle_name": "测试店铺",
 "status": 1, "pay_status": 1, "settle_status": 1, "refund_enabled": true, "transfer_enabled": false, "key_login": false,
 "fee_mode": 0, "pay_min": "1.00", "pay_max": null, "totp_enabled": false, "settings": {}, "remark": "",
 "last_login_at": null, "created_at": "…", "updated_at": "…",
 "name": "shop@example.com", "group_name": "VIP", "status_text": "正常", "has_password": true, "has_key": true}
```

`name` 是展示名（邮箱 / 手机号 / 商户号）。密码哈希、API 密钥、二次验证密钥不出现在任何响应里。

### GET /merchants/{id}

```json
{
  "merchant": {"…": "同列表项"},
  "api_key_masked": "0123****cdef",
  "stats": {"today": {"…Metrics": ""}, "yesterday": {}, "month": {}, "last_month": {}, "total": {},
            "trend": [{"day": "2026-01-01", "…Metrics": ""}]},
  "recent_orders": [],
  "domains": [{"id": 1, "merchant_id": 1000, "domain": "shop.example.com", "status": 1, "created_at": "…"}],
  "pending_settle": {"count": 0, "amount": "0.00", "fee": "0.00", "real_amount": "0.00"},
  "pay_code_url": "https://pay.example.com/…",
  "balance_records": [],
  "login_logs": [],
  "session_count": 1
}
```

- `recent_orders` 最近 10 笔（结构同仪表盘的 `recent_orders`）；`login_logs` 最近 10 条登录日志。
- `balance_records`（最近 10 条）只在当前管理员拥有 `merchant.balance` 时出现。

`GET /merchants/{id}/logs?kind=login|all`：分页的审计日志，默认只看登录相关（`kind=all` 看该商户的全部操作）。

### GET /merchants/export

参数同 `GET /merchants`（不需要分页参数），按同样的排序最多导出 50000 行；需要 `merchant.view` 与 `merchant.export` 两个权限点。
列：商户号、用户组、状态、邮箱（遮挡）、手机号（遮挡）、网站、可用余额、结算方式、收款、结算、API 退款、代付、手续费承担、上级商户、备注、注册时间、最近登录。
**不导出** API 密钥、登录密码、二次验证、RSA 公钥、结算账号与收款人、QQ。审计 `merchant.export`（记录筛选条件，不记录导出内容）。

### 新增与编辑

`POST /merchants` 与 `PUT /merchants/{id}` 使用同一组字段，全部可选；编辑时只修改出现在请求体里的字段：

| 字段 | 说明 |
| --- | --- |
| `email`、`phone` | 登录账号，唯一；空串表示清除。重复返回 409。编辑时属于安全字段（见下） |
| `password` | 仅新增时可用（不传则商户没有登录密码）；编辑时传它返回 400，请用「重置登录密码」 |
| `group_id` | 商户组，0 为默认组；不存在返回 404 |
| `qq`、`site_url`、`remark` | 最长 20 / 255 / 500 |
| `key_type` | 0 MD5 与 RSA、1 仅 RSA（要求已配置公钥）。编辑时属于安全字段（见下） |
| `settle_type`、`settle_account`、`settle_name` | 结算方式与收款信息 |
| `status` | 1 正常、2 待审核、0 封禁（审核通过即把 2 改为 1） |
| `pay_status`、`settle_status` | 支付 / 结算权限，1 开 0 关 |
| `refund_enabled`、`transfer_enabled`、`key_login` | 布尔开关：API 退款、代付、密钥登录 |
| `fee_mode` | 0 商户承担、1 买家承担 |
| `pay_min`、`pay_max` | 单笔限额（元）；`null` 表示沿用系统 / 通道设置，`pay_max` 为 `"0"` 表示不限 |

- `POST /merchants` 返回 `{"merchant": {...}, "api_key": "明文密钥，仅此一次"}`。
- `PUT /merchants/{id}` 返回更新后的商户项。把状态改为封禁会立即吊销该商户的全部会话。
  修改结算信息时，审计日志 `merchant.update` 记录 `settle_type`、`settle_account`、`settle_name` 的新旧值（`{"old": …, "new": …}`，账号与收款人遮挡为 `abc****xyz` 形式）。
  没有任何可修改字段返回 400「没有要修改的内容」。封禁时吊销会话失败返回 500（封禁本身已生效，审计带 `revoke_failed: true`）。
  商户资料的改动与审计日志在同一个事务里写入（见 1.8 节）。
- **安全字段**：`email`、`phone`、`key_type`、`transfer_enabled`、`key_login`、`settle_type`、`settle_account`、`settle_name` 属于「商户安全设置」。
  登录邮箱 / 手机号是找回密码与验证码登录的凭据（改成自己的就能接管商户），签名方式从「仅 RSA」改回「MD5 与 RSA」等于重新允许密钥签名。
  编辑时只要其中任一字段的值**实际改变**（邮箱只是大小写不同不算），就要求 `merchant.security` 权限
  （否则 403「修改登录邮箱 / 手机号、签名方式、代付开关、密钥登录或结算账户需要「商户安全设置」权限」），
  并在请求体里带 `admin_password`（当前管理员本人的登录密码，校验规则见下节）；新增商户时只有把 `transfer_enabled` 或 `key_login` 设为 `true` 才需要
  （新商户的邮箱、手机号、结算信息由管理员代填属于正常业务）。
  审计 `merchant.create` / `merchant.update` 的 `detail.security_fields` 列出改动的安全字段；开启代付会发出「安全告警」通知。
- **修改登录邮箱 / 手机号**：成功后立即吊销该商户的全部会话，审计 `merchant.update` 记录 `email` / `phone` 的新旧值
  （`{"old": "abc****com", "new": "…"}`，遮挡后的形式），并发出「安全告警」通知（修改商户登录邮箱 / 手机号）。
  吊销会话失败返回 500（修改本身已生效，审计带 `revoke_failed: true`，请再执行一次「强制下线」）。
  修改签名方式时审计记录 `key_type` 的新旧值。

### 商户安全设置

以下操作要求 `merchant.security` 权限，且请求体必须带 `admin_password`（当前管理员本人的登录密码）：

| 接口 | 请求体 | 响应 `data` | 说明 |
| --- | --- | --- | --- |
| `reset-password` | `{"admin_password": "…", "password": "…"}`，`password` 可省略 | `{"generated": true, "password": "a2ThrU8ZEHUzyh"}` | 不传密码时生成 14 位随机密码并一次性返回；指定密码时 `generated=false` 且不回显。同时吊销商户全部会话并解除登录锁定 |
| `reset-key` | `{"admin_password": "…"}` | `{"api_key": "…", "revoke_failed": false}` | 旧密钥立即失效，明文只返回这一次；同时吊销商户全部会话，吊销失败时 `revoke_failed=true`（请再执行一次「强制下线」） |
| `public-key` | `{"public_key": "PEM 或 Base64", "admin_password": "…"}` | `{"public_key": "规范化后的 Base64"}` | 至少 2048 位；空串表示清除（签名方式为「仅 RSA」时不能清除，422）。设置（或更换）公钥会发出「安全告警」通知 |
| `reset-totp` | `{"admin_password": "…"}` | `{"totp_enabled": false}` | 清除二次验证并吊销全部会话（审计 `merchant.totp.admin_reset` 带 `sessions_revoked` 吊销数）；吊销失败返回 500，审计带 `revoke_failed: true` |

`admin_password` 的校验：为空返回 422「请输入你的登录密码」；不正确返回 422「登录密码不正确」（业务码都是 1007，不会让管理员掉线），
不正确时写审计 `admin.reauth.fail`；同一管理员的密码确认与登录共用失败计数规则（按账号 + 来源阶梯锁定），被锁定时返回 429 / 1003。
这些接口每次都要带密码（不走 1.9 节的宽限期）。
升级到带 `merchant.security` 的版本后，**已有的普通管理员不会自动获得该权限**（超级管理员天然拥有），需要超级管理员按需在「管理员」里授予。

### 其它操作

| 接口 | 请求体 | 响应 `data` | 说明 |
| --- | --- | --- | --- |
| `unlock` | 无 | `null` | 清除登录失败计数与锁定（含账号维度的 15 分钟锁定） |
| `kick` | 无 | `{"revoked": 1}` | 吊销的会话数 |

`POST /merchants/{id}/impersonate`（仅超管）：`{"password": "管理员自己的登录密码"}`。校验通过后为浏览器写入商户会话 Cookie，
返回 `{"redirect": "/merchant/"}`，前端跳转即可。商户状态不是「正常」返回 422。该操作在管理员与商户两侧各写一条审计日志。

这种商户会话 30 分钟无操作或满 1 小时即失效，并且每次请求都重新核对签发它的管理员：被停用、不再是超级管理员、改了密码
或会话版本号变化后立即失效。会话期间在商户中心产生的审计日志，`detail` 带 `impersonated_by`（管理员 ID）与 `impersonated_by_name`。

### POST /merchants/{id}/balance

```json
{"request_id": "ADJ-20260102150405-0a1b2c3", "direction": 2, "amount": "30.00", "remark": "扣回多付款项", "allow_negative": false}
```

| 字段 | 说明 |
| --- | --- |
| `request_id` | 幂等键，最长 64，全局唯一。管理后台前端在打开弹窗时生成，弹窗内重试复用同一个。同一 `request_id` 重复提交不再调账，返回首次的流水并带 `duplicate: true`；若商户、方向或金额与首次不同返回 409。不传时不做幂等（兼容旧调用方） |
| `direction` | 1 增加、2 扣减 |
| `amount` | 大于 0，单次不超过 10000000.00 元 |
| `remark` | 调整原因，必填，最长 200；流水备注会自动附上操作人 |
| `allow_negative` | 仅扣减时有效：允许把余额扣成负数。默认不允许，余额不足返回 422 / 1001 |

返回本次生成的资金流水与调整后的余额：

```json
{"record": {"id": 2, "merchant_id": 1000, "direction": 2, "amount": "30.00", "balance_before": "100.00",
            "balance_after": "70.00", "biz_type": "adjust", "trade_no": "", "remark": "扣回多付款项（操作人：admin）",
            "created_at": "…"},
 "balance": "70.00", "duplicate": false}
```

`duplicate = true` 时 `record` 是首次请求生成的流水、`balance` 是当时的调整后余额，且不再写审计日志（首次已写，审计详情含 `request_id`）。

调账需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）。

## 9. 商户组与支付规则

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/groups` | `merchant.view` | 商户组列表（不分页） |
| GET | `/groups/{id}` | `merchant.view` | 组详情与各支付方式的规则 |
| POST | `/groups` | `merchant.edit` | 新增 |
| PUT | `/groups/{id}` | `merchant.edit` | 编辑 |
| DELETE | `/groups/{id}` | `merchant.edit` | 删除 |
| PUT | `/groups/{id}/rules` | `merchant.edit` | 整体保存支付规则 |

组对象：

```json
{"id": 1, "name": "VIP", "remark": "低费率", "sort": 5, "settings": {"settle_rate_bp": "0.50"},
 "created_at": "…", "merchant_count": 12, "is_default": false}
```

- 新增 / 编辑字段：`name`（必填，最长 64）、`remark`（最长 200）、`sort`、`settings`。
- `settings` 是 JSON 对象，用来覆盖该组的结算 / 代付规则，可用的键：
  `settle_rate_bp`、`transfer_rate_bp`（百分比字符串，0 ~ 100）、`settle_fee_min`、`settle_fee_max`、`settle_min_amount`、`transfer_fee_min`（金额字符串）。
  值为空串或 `null` 的键会被去掉，表示沿用系统设置。
- ID 为 0 的默认组可以编辑、不能删除；组下还有商户时不能删除（422）。
- `GET /groups/{id}` 返回 `{"group": {...}, "rules": [...]}`，`rules` 对每个支付方式各有一项：

```json
{"pay_type_id": 1, "pay_type_name": "alipay", "pay_type_show_name": "支付宝", "mode": 2, "mode_text": "指定通道",
 "channel_id": 1, "channel_name": "通道 A", "roll_id": null, "roll_name": "", "rate_bp": "98.50", "explicit": true}
```

  `explicit = false` 表示该支付方式没有单独配置规则，展示的是默认行为（自动）。`rate_bp` 为 `null` 表示使用通道自身的分成比例。

`PUT /groups/{id}/rules`：

```json
{"rules": [{"pay_type_id": 1, "mode": 2, "channel_id": 1, "rate_bp": "98.50"},
           {"pay_type_id": 2, "mode": 0}]}
```

- `mode`：0 关闭、1 自动、2 指定通道（需 `channel_id`）、3 轮询组（需 `roll_id`）；通道 / 轮询组必须属于该支付方式。
- `rate_bp` 可省略或为 `null`（使用通道费率），否则 0 ~ 100。
- **整体替换**：请求里没有出现的支付方式会删除已有规则（恢复默认行为）。返回 `{"rules": [...]}`（保存后的完整规则列表）。

## 10. 授权域名与邀请码

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/domains` | `merchant.view` | 域名列表 |
| POST | `/domains` | `merchant.edit` | 为商户添加域名（直接通过） |
| POST | `/domains/{id}/approve` | `merchant.edit` | 审核通过 |
| POST | `/domains/{id}/reject` | `merchant.edit` | 审核拒绝 |
| DELETE | `/domains/{id}` | `merchant.edit` | 删除 |
| GET | `/invite-codes` | `merchant.view` | 邀请码列表 |
| POST | `/invite-codes` | `merchant.edit` | 批量生成 |
| DELETE | `/invite-codes/{id}` | `merchant.edit` | 删除 |

- `GET /domains` 参数：`merchant_id`、`status`、`keyword`。分页结构另带 `status_counts`（长度 3：待审核、已通过、已拒绝）。项：
  `{"id": 1, "merchant_id": 1000, "domain": "shop.example.com", "status": 0, "created_at": "…", "status_text": "待审核", "merchant_name": "shop@example.com"}`。
- `POST /domains`：`{"merchant_id": 1000, "domain": "Pay.Example.com"}`，域名会规范化为小写，状态直接为已通过；重复返回 409。返回域名项。
- `approve` / `reject`：无请求体，返回更新后的域名项。
- `GET /invite-codes?status=`：分页结构另带 `status_counts`（长度 2：未使用、已使用）。项：
  `{"id": 3, "code": "M8PU3JH6F77Q", "status": 0, "used_by": null, "created_at": "…", "used_at": null}`。
- `POST /invite-codes`（请求体可省略）：`{"count": 3}`，默认 1，一次最多 100。返回 `{"items": [...]}`。

## 11. 资金明细

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/balance-records` | `merchant.balance` | 资金流水列表 |
| GET | `/balance-records/export` | `merchant.balance` | 导出 CSV |

参数：`merchant_id`、`trade_no`（关联单号）、`biz_type`（见 `balance_biz`）、`direction`（1 收入 2 支出）、`from`、`to`（默认最近 7 天）。列表项：

```json
{"id": 3, "merchant_id": 1000, "direction": 2, "amount": "100.00", "balance_before": "70.00", "balance_after": "-30.00",
 "biz_type": "adjust", "trade_no": "", "remark": "风险处置（操作人：admin）", "created_at": "…", "entry_id": 1024,
 "biz_type_text": "后台调账", "merchant_name": "shop@example.com"}
```

`entry_id` 是这条流水所属的记账凭证（见第 24 节 `GET /ledger/entries/{key}`）；账本启用前的历史流水为 `null`。

指定了 `merchant_id` 时分页结构另带 `summary: {"income": "120.00", "expense": "30.00"}`（该商户在时间范围内的收入、支出合计）。

## 12. 支付通道

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/plugins` | `channel.view` | 已注册的通道插件及其参数定义 |
| GET | `/channels` | `channel.view` | 通道列表 |
| GET | `/channels/{id}` | `channel.view` | 通道详情（参数已脱敏） |
| POST | `/channels` | `channel.edit` | 新增 |
| PUT | `/channels/{id}` | `channel.edit` | 编辑 |
| POST | `/channels/{id}/status` | `channel.edit` | 开启 / 关闭 |
| POST | `/channels/{id}/copy` | `channel.edit` | 复制 |
| DELETE | `/channels/{id}` | `channel.edit` | 删除 |
| POST | `/channels/{id}/test` | `channel.edit` | 发起一笔测试支付 |
| GET | `/channels/{id}/balance` | `transfer.operate` | 查询通道的上游账户余额 |

### GET /plugins

```json
{"items": [{"name": "mock", "title": "测试通道（模拟支付）", "pay_types": ["alipay", "wxpay"], "trans_types": ["alipay", "bank"],
  "inputs": [{"key": "secret", "label": "通知签名密钥", "type": "input", "required": true, "secret": true, "note": "…"},
             {"key": "refund_result", "label": "退款结果", "type": "select", "required": false, "secret": false, "default": "success",
              "options": [{"value": "success", "label": "成功"}, {"value": "fail", "label": "失败"}]}],
  "capabilities": {"query": true, "refund": true, "close": true, "transfer": true, "complaint": true, "profit_share": true}}]}
```

`inputs` 用来渲染通道参数表单：`type` 为 `input` / `textarea` / `select` / `radio`，`secret = true` 的是密钥字段，
`show_if`（若有，形如 `"sign_type=1"`）给出该字段的显示条件。插件项另有 `app_types: [{value, label}]`（可勾选的子产品，
对应通道的 `app_types`）、`note`（若有）、`need_wx_mp` / `need_wx_mini`（是否可绑定公众号 / 小程序）。

### GET /channels

参数：`pay_type_id`、`plugin`、`status`、`mode`、`keyword`、`sort`（`id` 默认升序、`pay_type_id`、`last_paid_at`、`created_at`）。分页。列表项：

```json
{"id": 1, "pay_type_id": 1, "plugin": "mock", "name": "通道 A", "mode": 0, "rate_bp": "99.00", "cost_bp": "0.38", "status": 1,
 "app_types": [], "pay_min": null, "pay_max": null, "day_limit": "0.00", "day_max_orders": 0,
 "time_start": null, "time_stop": null, "wx_mp_id": null, "wx_mini_id": null, "last_paid_at": null,
 "created_at": "…", "updated_at": "…",
 "pay_type_name": "alipay", "pay_type_show_name": "支付宝", "plugin_title": "测试通道（模拟支付）", "plugin_missing": false,
 "mode_text": "平台代收", "capabilities": {"query": true, "refund": true, "close": true, "transfer": true, "complaint": true, "profit_share": true},
 "today": {"…Metrics": ""}, "total": {"…Metrics": ""}, "day_used_amount": "120.00", "day_used_orders": 3}
```

- `rate_bp` 是商户分成比例（商户实收 = 金额 × 比例），`cost_bp` 是通道成本费率。
- `today` / `total` 是今日与累计成交；`day_used_*` 是日限额计数。详情接口里 `today`、`total` 为 `null`。
- `plugin_missing = true` 表示插件未注册（例如生产环境未启用测试通道），此时 `capabilities` 为 `null`。

### GET /channels/{id}

```json
{
  "channel": {"…": "同列表项"},
  "plugin": {"…": "同 /plugins 的项"},
  "config": {"secret": "", "refund_result": "success"},
  "config_masked": {"secret": "no****AA"},
  "config_set": {"secret": true, "refund_result": true},
  "trust_inputs": [],
  "refs": {"…": "引用情况计数"},
  "in_use": false
}
```

- `config`：各参数的当前值，**密钥字段恒为空串**；`config_masked`：已设置的密钥字段的掩码；`config_set`：各字段是否已设置。
- `trust_inputs`：该插件参数里的「信任类输入」的键（接口 / 网关地址、运行环境，验签用的公钥 / 证书 / Webhook ID；
  如支付宝的 `gateway_url`、`appkey`，微信支付的 `api_base`、`wechatpay_public_key`）。改动它们时必须重新填写密钥，见下节。
- 参数无法解密时仍返回通道本身，`config*` 为空对象并带 `config_error` 文案，便于重新填写。
- 插件声明了 `plugin.webhook_by_channel`（Stripe、PayPal 这类只能登记固定 Webhook 地址的上游）时，另返回 `webhook_url`：本通道的按通道回调入口 `{站点}/pay/notify/ch/{id}`，需登记到上游后台。插件描述里还可能带 `reports_amount`（插件总会给出实付金额，金额为 0 视为不一致）。
- `in_use` 为真时不能删除（已有订单 / 代付记录、被商户组规则指定、在轮询组中）。
- 插件未注册时没有 `plugin` 与 `config*` 字段。

### 新增与编辑

`POST /channels`、`PUT /channels/{id}` 字段（编辑时只修改出现的字段）：

| 字段 | 说明 |
| --- | --- |
| `pay_type_id`、`plugin`、`name` | 新增必填；`plugin` 创建后不能更换；插件必须支持该支付方式；`name` 最长 64 |
| `mode` | 0 平台代收（默认）、1 商户直清 |
| `rate_bp`、`cost_bp` | 0 ~ 100，默认 `"100.00"` / `"0.00"` |
| `status` | 1 开启、0 关闭（新增默认关闭） |
| `app_types` | 启用的插件子产品（取值来自插件定义） |
| `config` | 插件参数 `{key: value}`，值一律是字符串；见下 |
| `pay_min`、`pay_max` | 单笔限额，`null` 表示不限制 |
| `day_limit`、`day_max_orders` | 单日限额 / 笔数上限，0 表示不限 |
| `time_start`、`time_stop` | 可用时段（0 ~ 23 点），需同时填写或同时为 `null` |
| `wx_mp_id`、`wx_mini_id` | 绑定的公众号 / 小程序，`null` 表示不绑定 |
| `profit_sharing`、`sub_required`、`sub_self_service` | 仅新增时生效：分账 / 子通道开关（默认 `false`），校验规则同 [22.2](#222-通道开关)，不满足时 422 且不创建通道；编辑时忽略，请用 `PUT /channels/{id}/features` |

`config` 的合并规则：

- 请求里没出现的键保持原值（新增时取插件默认值）；
- 密钥字段留空，或原样提交 `config_masked` 里的掩码，表示不修改；
- 必填项、下拉取值按插件定义校验，不满足返回 400（如「请填写「通知签名密钥」」）；
- **信任类输入变化时必须重新填写密钥**（仅编辑）：`trust_inputs` 里的任一项的值发生变化（把地址清空、回到插件内置的官方地址不算；
  清空验签公钥 / 证书算），本次请求必须同时提交**全部已设置的密钥字段**的明文（可以填回原值），留空或提交掩码返回 400，
  提示里列出改动了哪些项、要重填哪些项。原因：密钥与签名后的请求会发往接口地址，验签公钥决定「上游说付款成功」是否可信——
  只改地址而沿用已保存的密钥，等于把密钥交给新地址。因当前选项而不显示的密钥字段（`show_if` 不满足，没法在表单里重填）会被直接清空，
  并计入审计的 `secrets_changed`；
- 接口 / 网关地址类参数按 URL 校验：必须以 `http://` 或 `https://` 开头并带主机名，不能带用户名密码（`user:pass@host`）；
  **生产环境（`GOEPAY_ENV=prod`）必须是 `https://`**。运行时通道插件同样拒绝不合规的地址（`chutil.BaseURL`），且不跟随上游的重定向。

两者都返回通道详情（结构同 `GET /channels/{id}`）。审计日志只记录被修改的密钥字段名（`secrets_changed`），不记录值。
已有进件渠道或进件子通道使用的通道不能从「商户直清」改为「平台代收」（422）：进件的货款由上游直接结算给商户，再计入余额会重复付款。
通道的新增、编辑、开关、复制、删除、测试都需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）。

### 其它操作

- `POST /channels/{id}/status`：`{"status": 1}`，返回 `{"id": 1, "status": 1}`。插件未注册的通道不能开启（422）。
- `POST /channels/{id}/copy`：无请求体。复制通道及其参数与分账 / 子通道开关（`profit_sharing`、`sub_required`、`sub_self_service` 照抄原通道），
  副本名称加「（副本）」且默认关闭，返回副本的详情。
- `DELETE /channels/{id}`：仍被引用时返回 422 并说明原因，可改为关闭。
- `POST /channels/{id}/test`（请求体可省略）：`{"amount": "0.10", "merchant_id": 1000, "device": "pc"}`。
  `amount` 默认 0.01、最大 1000。测试订单付成功后会像普通订单一样给收款商户入账，所以收款商户不能随意指定：
  系统设置里配置了「测试支付收款商户」（`test_pay_merchant_id`，仅超管可改）时只能记到它名下，`merchant_id` 可省略，传别的商户返回 422；
  没有配置时只有超级管理员可以发起，且必须传 `merchant_id`（普通管理员返回 422「尚未配置「测试支付收款商户」…」）；
  `device`：`pc`（默认）、`mobile`、`wechat`、`alipay`、`qq`。创建一笔业务类型为「测试支付」的订单并返回
  `{"trade_no": "…", "amount": "0.10", "pay_amount": "0.10", "pay_url": "https://pay.example.com/pay/submit/…"}`，前端打开 `pay_url` 完成支付。
- `GET /channels/{id}/balance`：`{"channel_id": 1, "balance": "123.45"}`；插件不支持查询余额时返回 422。

## 13. 支付方式、轮询组、公众号 / 小程序

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/pay-types` | `channel.view` | 支付方式列表（不分页） |
| POST | `/pay-types` | `channel.edit` | 新增 |
| PUT | `/pay-types/{id}` | `channel.edit` | 编辑 |
| DELETE | `/pay-types/{id}` | `channel.edit` | 删除 |
| GET | `/rolls` | `channel.view` | 轮询组列表（不分页） |
| POST | `/rolls` | `channel.edit` | 新增 |
| PUT | `/rolls/{id}` | `channel.edit` | 编辑 |
| DELETE | `/rolls/{id}` | `channel.edit` | 删除 |
| GET | `/wx-accounts` | `channel.view` | 公众号 / 小程序列表（不分页） |
| POST | `/wx-accounts` | `channel.edit` | 新增 |
| PUT | `/wx-accounts/{id}` | `channel.edit` | 编辑 |
| DELETE | `/wx-accounts/{id}` | `channel.edit` | 删除 |

**支付方式**：`{"id": 1, "name": "alipay", "show_name": "支付宝", "device": 0, "sort": 1, "status": 1, "channel_count": 2}`
（`channel_count` 只在列表里有）。字段：`name`（调用值：小写字母开头，小写字母 / 数字 / 下划线 / 点号，2 ~ 32 位，唯一）、
`show_name`（必填，最长 32）、`device`（见 `pay_device`）、`sort`、`status`。其下还有通道或仍被引用时不能删除（422）。

**轮询组**：`GET /rolls?pay_type_id=`。

```json
{"id": 1, "pay_type_id": 1, "pay_type_show_name": "支付宝", "name": "支付宝轮询", "kind": 1, "kind_text": "权重随机",
 "items": [{"channel_id": 1, "weight": 3, "channel_name": "通道 A", "channel_status": 1}], "status": 1}
```

新增 / 编辑字段：`pay_type_id`、`name`（最长 64）、`kind`（0 顺序轮询、1 权重随机）、`status`、
`items: [{"channel_id": 1, "weight": 3}]`（1 ~ 100 个，通道必须属于该支付方式且不重复，权重不超过 10000）。
被商户组支付规则指定的轮询组不能删除（422）。

**公众号 / 小程序**：`GET /wx-accounts?kind=`。

```json
{"id": 1, "kind": 0, "name": "测试公众号", "appid": "wx0000000000000001", "status": 1, "created_at": "…",
 "appsecret_set": true, "appsecret_masked": "wx****ef"}
```

新增 / 编辑字段：`kind`（0 公众号、1 小程序）、`name`（最长 64）、`appid`（最长 64）、`appsecret`、`status`。
`appsecret` 不回显，编辑时留空表示不修改；但修改 `appid`（换了一个公众号 / 小程序）时必须在同一次请求里重新填写 `appsecret`，否则 400。
仍有通道绑定时不能删除（422）。公众号 / 小程序的新增、编辑、删除需要二次验证（宽限期档，见 1.9 节）。

## 14. 结算

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/settlements` | `settle.view` | 结算单列表 |
| GET | `/settlements/export` | `settle.view` | 导出 CSV |
| GET | `/settlements/{id}` | `settle.view` | 结算单详情 |
| POST | `/settlements` | `settle.operate` | 为商户生成结算单 |
| POST | `/settlements/auto-run` | `settle.operate` | 立即执行一轮自动结算 |
| POST | `/settlements/{id}/complete` | `settle.operate` | 标记已完成（线下已打款） |
| POST | `/settlements/{id}/reject` | `settle.operate` | 驳回并退回余额 |
| POST | `/settlements/{id}/pay` | `settle.operate` | 经代付通道一键打款 |
| GET | `/settle-batches` | `settle.view` | 批次列表 |
| POST | `/settle-batches` | `settle.operate` | 生成批次 |
| GET | `/settle-batches/{batch_no}` | `settle.view` | 批次详情 |
| GET | `/settle-batches/{batch_no}/export` | `settle.view` | 导出批次明细 CSV |
| POST | `/settle-batches/{batch_no}/complete` | `settle.operate` | 批次内全部标记已完成 |

### GET /settlements

参数：`merchant_id`、`status`、`settle_type`、`account`（收款账号）、`batch_no`、`unbatched=1`（只看未归批的）、
`auto=1|0`（是否自动结算生成）、`from`、`to`（无默认范围）。分页结构另带：

```json
{"summary": {"count": 4, "amount": "650.00", "fee": "6.50", "real_amount": "643.50"},
 "status_counts": [2, 1, 0, 1]}
```

`status_counts` 长度 4，下标即状态值（0 待结算、1 已完成、2 处理中、3 已驳回）。列表项：

```json
{"id": 3, "merchant_id": 1000, "batch_no": "", "auto": false, "settle_type": 1, "account": "settle@example.com", "name": "测试商户",
 "amount": "300.00", "fee": "3.00", "real_amount": "297.00", "status": 1, "transfer_no": "2026010215040500003",
 "result": "打款成功", "created_at": "…", "finished_at": "…",
 "status_text": "已完成", "settle_type_text": "支付宝", "merchant_name": "shop@example.com"}
```

`amount` 是从商户余额扣除的金额，`fee` 是结算手续费，`real_amount` 是实际到账金额。

### GET /settlements/{id}

```json
{"settlement": {"…": "同列表项"},
 "transfer": {"…": "关联的代付单，见第 15 节；没有时不出现该字段"},
 "balance_records": [{"id": 5, "merchant_id": 1000, "direction": 2, "amount": "300.00", "balance_before": "800.00",
                      "balance_after": "500.00", "biz_type": "settle", "trade_no": "3", "remark": "后台生成结算单", "created_at": "…"}],
 "actions": {"complete": false, "reject": false, "pay": false}}
```

### 结算操作

以下接口成功后都返回最新的结算单详情（结构同上）。对已处理的结算单重复操作返回 409，不会重复扣款或退回。
生成结算单、标记完成、一键打款、立即执行自动结算、批次标记完成需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)，批量处理时 5 分钟内只需输入一次）；
驳回（把钱退回商户余额）与生成批次不需要。

- `POST /settlements`：`{"merchant_id": 1000, "amount": "200.00"}`。`amount` 不传或为 `"0"` 表示结算全部余额。
  后台生成不受「结算开关、最低结算金额、商户状态」限制，但要求商户已填写结算账号且余额足够（不足返回 422 / 1001）。
  生成时即从商户余额扣除 `amount`。
- `POST /settlements/{id}/complete`（请求体可省略）：`{"result": "已线下转账"}`，处理说明最长 200。
- `POST /settlements/{id}/reject`：`{"reason": "收款账号有误"}`，必填，最长 200。结算金额原路退回商户余额。
- `POST /settlements/{id}/pay`（请求体可省略）：`{"channel_id": 1}`。经代付通道把 `real_amount` 打给收款账号；
  `channel_id` 不传时按系统设置里各代付方式的默认通道 / 自动选择；商户直清通道不能用于打款（422）。已归入批次的结算单走线下打款，返回 422。结果：
  - 上游成功：结算单变为已完成；
  - 上游明确失败：结算单退回待结算，失败原因写入 `result`（可更换通道重试或驳回）——此时接口仍是成功信封，需看 `settlement.status` 与 `transfer.status`；
  - 结果未知：结算单为处理中，由定时任务 `transfer_query` 继续查询收敛。
- `POST /settlements/auto-run`：无请求体。跳过「自动结算时间」检查立即执行一轮自动结算（每个商户每个业务日最多生成一张自动结算单）。返回
  `{"ran": false, "reason": "未开启自动结算", "created": 0, "amount": "0.00", "failed": 0}`；`ran` 为假时 `reason` 说明原因。

### 批次

批次用于把一批待结算的结算单导出后线下统一打款。

- `GET /settle-batches`：分页，项 `{"batch_no": "2026010215040500004", "total_amount": "160.00", "count": 2, "status": 0, "created_at": "…"}`。
- `POST /settle-batches`（请求体可省略）：`{"limit": 500}`。把「待结算且尚未归批」的结算单按 ID 升序归入一个新批次，
  `limit` 不传或 ≤ 0 表示不限。没有可归批的结算单返回 422。返回批次对象。
- `GET /settle-batches/{batch_no}`：`{"batch": {...}, "items": [结算单列表项]}`。
- `GET /settle-batches/{batch_no}/export`：CSV，只包含批次内**仍待结算**的结算单（已完成、已驳回、处理中的不导出，避免重复打款）。
- `POST /settle-batches/{batch_no}/complete`：无请求体。把批次内仍待结算的结算单全部标记已完成，返回 `{"completed": 2}`。

## 15. 转账付款（代付）

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/transfers` | `transfer.view` | 代付记录列表 |
| GET | `/transfers/channels` | `transfer.view` | 支持代付的通道 |
| GET | `/transfers/{biz_no}` | `transfer.view` | 代付单详情 |
| POST | `/transfers` | `transfer.operate` | 发起代付 |
| POST | `/transfers/{biz_no}/sync` | `transfer.operate` | 向上游查询处理中的代付 |
| POST | `/transfers/{biz_no}/fail` | `transfer.operate` | 人工作废处理中的代付 |

### 查询

`GET /transfers` 参数：`merchant_id`（`0` 表示平台出资的代付）、`biz_no`、`out_biz_no`、`channel_id`、`pay_type`、`account`、`status`、`source`、
`from`、`to`（没有指定 `biz_no` 或 `merchant_id` 时默认最近 30 天）。分页结构另带 `status_counts`（长度 3：处理中、成功、失败）。列表项：

```json
{"biz_no": "2026010215040500005", "out_biz_no": "", "merchant_id": 1000, "pay_type": "alipay", "channel_id": 1,
 "account": "payee@example.com", "name": "测试收款人", "amount": "40.00", "cost_amount": "41.00", "status": 1,
 "api_order_no": "…", "source": 2, "remark": "", "result": "", "created_at": "…", "paid_at": "…", "confirm_package": "",
 "status_text": "成功", "source_text": "管理后台", "merchant_name": "shop@example.com", "channel_name": "通道 A"}
```

`cost_amount` 是从商户余额扣除的总额（金额 + 手续费）；平台出资的代付为 `"0.00"`。
`confirm_package` 是需要收款人确认的转账（微信商家转账）的确认凭据，只在处理中时有值，需交给收款人拉起收款确认。
`checked_at` 是定时任务最近一次向上游查询的时间（未查过为 null）；退款项同样带有该字段。

`GET /transfers/channels`：`{"items": [{"id": 1, "name": "通道 A", "plugin": "mock", "status": 1, "trans_types": ["alipay", "wxpay", "bank"]}]}`，
只列平台代收通道（商户直清通道不能用于代付），含未开启的，前端按 `status` 展示；`trans_types` 是该通道支持的代付方式。

`GET /transfers/{biz_no}`：

```json
{"transfer": {"…": "同列表项"},
 "settlement": {"…": "由结算打款产生时带上结算单；否则不出现该字段"},
 "balance_records": [{"id": 6, "merchant_id": 1000, "direction": 2, "amount": "41.00", "balance_before": "868.00",
                      "balance_after": "827.00", "biz_type": "transfer", "trade_no": "…", "remark": "代付 40.00 元，手续费 1.00 元", "created_at": "…"}],
 "actions": {"sync": false, "fail": false}}
```

### POST /transfers

```json
{"pay_type": "alipay", "account": "payee@example.com", "name": "测试收款人", "amount": "40.00",
 "channel_id": 1, "merchant_id": 1000, "remark": "", "out_biz_no": ""}
```

| 字段 | 说明 |
| --- | --- |
| `pay_type` | 代付方式：`alipay`、`wxpay`、`bank`（以通道的 `trans_types` 为准） |
| `account`、`name` | 收款账号、收款人姓名 |
| `amount` | 代付金额 |
| `channel_id` | 代付通道，必须是平台代收通道；不传按系统设置 / 自动选择 |
| `merchant_id` | 不传或 0：平台出资，不扣任何商户余额。指定商户：从该商户余额扣除「金额 + 手续费」，并**遵守与商户自助代付相同的规则**（平台已开放代付、商户已开通代付、单笔限额、余额足够） |
| `out_biz_no` | 幂等键（与 `merchant_id` 组合）：重复提交返回已有代付单；同号但金额 / 账号 / 方式不同返回 409 |
| `remark` | 备注 |

成功受理后返回代付单详情（结构同上），其 `transfer.status` 可能是成功、处理中或**失败**（上游明确拒绝，扣款已退回，原因在 `result`）——
三种情况都是成功信封。参数或业务校验不通过（未开放代付、余额不足 1001、没有可用通道等）返回失败信封，此时没有生成代付单。

发起代付（尤其是不受任何限额约束的平台出资代付）与「人工标记失败」需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）；同步状态不需要。

### 处理中的代付

- `POST /transfers/{biz_no}/sync`：无请求体。向上游查询并同步状态，返回最新详情。上游查询不成功时返回失败信封，
  同时在 `data` 里带上当前详情（代付单保持处理中）：`{"code": 422, "msg": "查询代付结果失败：…", "data": {"transfer": {...}, "actions": {...}, ...}}`。
- `POST /transfers/{biz_no}/fail`：`{"reason": "上游确认未出款", "force": false}`，`reason` 必填，最长 200。
  把代付单置为失败并退回商户扣款；由结算打款产生的同时把结算单退回待结算。只对处理中的代付单生效，重复调用返回 409。作废前先向上游查询：
  - 上游已付款：代付单更新为成功，返回 409；上游已失败 / 已关单：按上游结果置为失败，返回详情；
  - 上游仍在处理（含等待收款人确认）：409，`force` 也不能绕过；
  - 上游查不到该单、查询不成功或通道不支持查询：409；管理员到上游后台核实没有出款后传 `force: true` 才作废（代付单须已创建 5 分钟以上）。
- 处理中的代付单由定时任务 `transfer_query` 自动查询收敛，通常无需人工干预。

## 16. 投诉

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/complaints` | `complaint.view` | 投诉列表 |
| GET | `/complaints/{id}` | `complaint.view` | 投诉详情 |
| POST | `/complaints/{id}/reply` | `complaint.operate` | 回复 |
| POST | `/complaints/{id}/complete` | `complaint.operate` | 标记处理完成 |
| POST | `/complaints/sync` | `complaint.operate` | 从上游同步投诉 |

- `GET /complaints` 参数：`merchant_id`、`channel_id`、`status`、`trade_no`、`third_id`（上游投诉单号）、`from`、`to`（无默认范围）、
  `sort`（`created_at` 投诉时间、`id` 入库顺序，前缀 `-` 为倒序；默认 `-created_at`，即按投诉时间从新到旧，同一时间再按 ID 倒序）。
  `created_at` 是上游给出的投诉时间（同步时取自上游，没有时为入库时间）。分页结构另带 `status_counts`（长度 3：待处理、处理中、已完成）。列表项：

```json
{"id": 1, "channel_id": 1, "merchant_id": 1000, "trade_no": "2026010215040500001", "third_id": "CP0001", "kind": "",
 "title": "未收到商品", "content": "付款后一直没有发货", "phone": "", "amount": "10.00", "status": 0, "detail": {},
 "created_at": "…", "updated_at": "…", "status_text": "待处理", "merchant_name": "shop@example.com", "channel_name": "通道 A"}
```

- `GET /complaints/{id}`：

```json
{"complaint": {"…": "投诉字段同上（不含 *_text / *_name）",
               "replies": [{"id": 1, "complaint_id": 1, "author_type": 1, "author": "admin", "content": "已联系买家补发",
                            "images": [], "created_at": "…"}],
               "channel_name": "通道 A", "plugin": "mock", "can_handle": true,
               "order": {"trade_no": "…", "out_trade_no": "ORDER-1", "name": "测试商品", "amount": "10.00",
                         "pay_amount": "10.00", "refunded": "0.00", "status": 1, "created_at": "…", "paid_at": "…"}},
 "status_text": "待处理", "merchant_name": "shop@example.com",
 "actions": {"reply": true, "complete": true}}
```

  `can_handle` 表示所属通道仍存在、处于启用状态且插件支持向上游回复 / 完结（通道停用或删除后为 `false`）；关联订单不存在时 `order` 为 `null`。
- `POST /complaints/{id}/reply`：`{"content": "已联系买家补发", "images": ["https://img.example.com/a.png"]}`。
  `content` 必填，最长 1000；`images` 最多 9 张。回复会提交到上游并记入 `replies`，返回最新详情。
- `POST /complaints/{id}/complete`：无请求体，返回最新详情。已完成的投诉不能再回复（422）；重复完结直接返回当前详情。
- `POST /complaints/sync`（请求体可省略）：`{"channel_id": 1}`。不传则同步全部支持投诉的通道（回看最近 30 天）。返回
  `{"channels": 1, "created": 1, "updated": 0, "failed": 0, "errors": []}`；`errors` 是各失败通道的说明。
  指定的通道不存在、已停用或插件不支持投诉时返回 422；已有同步在进行时返回 409「投诉正在同步中，请稍后再试」。定时任务 `complaint_sync` 也会周期性执行同样的同步。

## 17. 风控

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/blacklist` | `risk.manage` | 黑名单列表 |
| POST | `/blacklist` | `risk.manage` | 添加 |
| DELETE | `/blacklist/{id}` | `risk.manage` | 移除 |
| GET | `/risk-events` | `risk.manage` | 风控记录 |

- `GET /blacklist?kind=&keyword=`：分页，项
  `{"id": 1, "kind": 1, "content": "192.0.2.77", "remark": "恶意刷单", "expire_at": "…", "created_at": "…", "kind_text": "IP地址", "expired": false}`。
  `expire_at` 为 `null` 表示永久。
- `POST /blacklist`：`{"kind": 1, "content": "192.0.2.77", "remark": "恶意刷单", "expire_days": 7}`。
  `kind`：0 支付账号、1 IP 地址；`content` 必填，最长 128；`remark` 最长 200；
  IP 类型要求是合法的 IP 地址。
  过期时间二选一：`expire_at`（RFC 3339，须晚于当前时间）或 `expire_days`（0 ~ 3650，0 表示永久），都不传为永久。
  同类型同内容已存在时覆盖其备注与过期时间。返回黑名单项。
- `GET /risk-events` 参数：`merchant_id`、`kind`（见 `risk_kind`）、`from`、`to`（默认最近 30 天）。分页，项
  `{"id": 1, "merchant_id": 1000, "kind": "keyword", "content": "违禁商品名", "url": "https://shop.example.com/item/1", "created_at": "…", "kind_text": "违禁词", "merchant_name": "shop@example.com"}`。
  风控记录只读。

授权域名的审核在[第 10 节](#10-授权域名与邀请码)（权限点为 `merchant.*`）。

## 18. 系统

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/settings` | `system.config` | 系统设置（分组） |
| PUT | `/settings` | `system.config` | 批量保存（密钥类与 `super_only` 项仅超管）；需二次验证 |
| DELETE | `/settings/{key}` | `system.config` | 清除某项（恢复默认值）；同上 |
| GET | `/platform-key` | `system.config` | 平台 RSA 公钥 |
| POST | `/platform-key/regenerate` | 超管 | 重新生成平台密钥对 |
| GET | `/announcements` | `system.config` | 公告列表（不分页） |
| POST | `/announcements` | `system.config` | 新增公告 |
| PUT | `/announcements/{id}` | `system.config` | 编辑公告 |
| DELETE | `/announcements/{id}` | `system.config` | 删除公告 |
| GET | `/jobs` | `system.config` | 定时任务列表 |
| PUT | `/jobs/{name}` | 超管 | 启停 / 调整间隔；需二次验证 |
| POST | `/jobs/{name}/run` | `system.config` | 立即运行一次（清理类任务仅超管，且需二次验证） |
| GET | `/system/info` | `system.config` | 版本、健康状态、迁移、插件 |
| GET | `/audit-logs` | `system.log` | 操作日志 |
| GET | `/admins` | 超管 | 管理员列表 |
| POST | `/admins` | 超管 | 新增管理员；每次都要二次验证 |
| PUT | `/admins/{id}` | 超管 | 编辑管理员；每次都要二次验证 |
| DELETE | `/admins/{id}` | 超管 | 删除管理员；每次都要二次验证 |
| POST | `/admins/{id}/reset-password` | 超管 | 重置他人密码；每次都要二次验证 |
| POST | `/admins/{id}/kick` | 超管 | 强制下线 |
| POST | `/admins/{id}/reset-totp` | 超管 | 清除他人的二次验证；每次都要二次验证 |

### 系统设置

`GET /settings`：

```json
{"groups": [{"name": "站点", "items": [
  {"key": "site_name", "group": "站点", "title": "站点名称", "type": "string", "default": "GoePay",
   "note": "显示在收银台、商户中心与邮件中", "secret": false, "hidden": false, "value": "GoePay", "is_set": false}]}]}
```

- 分组：站点、订单与回调、结算、代付、注册与登录、商户中心、风控、邮件、数据清理、测试支付（顺序以响应为准）。
- `type`：`string`、`text`、`int`（可带 `min` / `max`）、`bool`、`amount`、`bp`、`select`（带 `options: [{value, label}]`）。`value` 一律是字符串：
  `bool` 为 `"1"` / `"0"`，`amount` 为元，`bp` 为百分比。`is_set = false` 表示未单独设置，`value` 展示的是默认值。
- `secret = true` 的项（如 SMTP 密码）`value` 恒为空串，只能通过 `is_set` 知道是否已配置。
- `super_only = true`（字段只在为 true 时出现）的项值正常回显，但只有超级管理员可以修改或清除，前端对非超管显示为只读。两类配置带这个标记：
  - 与密钥配套使用的地址 / 账号 / 公钥：`smtp_host`、`smtp_port`、`smtp_ssl`、`smtp_user`、`smtp_from`、`sms_provider`、`sms_key_id`、
    `oauth_wechat_account_id`、`oauth_alipay_app_id`、`oauth_alipay_public_key`、`oauth_alipay_gateway`、`notice_telegram_api_base`——
    否则普通管理员把发信服务器、网关地址改到自己的机器上，就能截获平台保存的密钥；
  - 决定流量、资金去向或追查能力的高危项：`site_url`（支付页、异步通知、邮件里的链接都用它拼）、`cleanup_log_days`（操作日志保留期）、
    `transfer_open`、`key_login_open`、`test_pay_open`、`test_pay_merchant_id`、`transfer_channel_alipay` / `_wxpay` / `_bank`（默认代付通道）、
    `inner_transfer_open`、`invite_open`、`invite_rate_bp`、`invite_base`、`invite_cap_profit`、`invite_cap_amount`、`invite_group_rate_bp`、
    `ps_max_rate`、`ps_merchant_receiver`、`ps_refund_on_return_fail`。
- `site_url` 按 URL 校验：必须是带主机名的完整 `http://` / `https://` 地址，不能带用户名密码、查询参数或 `#` 片段，路径里不能有 `//`；
  保存时去掉结尾的 `/`。**生产环境必须是 `https://`**。修改后向全体管理员发出「安全告警」通知（修改站点地址，含新旧值）。
- `cleanup_log_days`（操作日志保留天数）下限为 90；此前保存的更小的值在读取、展示与清理任务里都按 90 执行。其它清理项的范围不变。
- 内部项（`hidden`）不在列表里，也不能通过接口修改。

`PUT /settings`：

```json
{"values": {"site_name": "测试站点", "order_expire_minutes": 45, "transfer_open": true, "smtp_pass": ""}}
```

- 值可以是字符串、数字或布尔，按配置项的类型校验；格式不对返回 400 并指出是哪一项。未知的键返回 400。
- 密钥类配置项只有超级管理员可以修改（否则 403）；提交空串表示不修改。
- `super_only` 项同样只有超级管理员可以修改：普通管理员提交的值与当前值相同时忽略（便于整组保存），值不同返回 403「该配置只有超级管理员可以修改：…」；`DELETE /settings/{key}` 同理。
- 全部校验通过后一次性保存，返回最新的 `GET /settings` 结构。审计日志记录被修改的键与非密钥项的新值。

`DELETE /settings/{key}`：清除该项（恢复默认值；密钥项即清空），返回 `null`。

保存与清除都需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）——费率、手续费、限额、注册开关这些普通项也在其中。

### 平台密钥

`GET /platform-key`：`{"is_set": true, "public_key": "MIIBIjANBgkq…", "public_key_pem": "-----BEGIN PUBLIC KEY-----\n…", "fingerprint": "574a2071465e00cd"}`。
商户用这把公钥验证平台回调的 RSA 签名；私钥不会出现在任何接口里。

`POST /platform-key/regenerate`（仅超管）：`{"password": "自己的登录密码", "confirm": "REGENERATE"}`。
重新生成 2048 位密钥对并返回新的公钥信息（结构同上）。**所有使用 RSA 验签的商户都需要更换平台公钥**，前端应做醒目的二次确认。

### 公告

公告对象：`{"id": 1, "content": "系统将于今晚维护", "color": "#ff5500", "sort": 1, "status": 1, "created_at": "…"}`。
字段：`content`（必填，最长 5000）、`color`（`#RGB` / `#RRGGBB` 等十六进制色值或颜色名，可为空）、`sort`、`status`（1 显示、0 隐藏，新增默认显示）。
编辑时只修改出现的字段。公告展示在商户中心。

### 定时任务

任务对象：

```json
{"name": "settle_auto", "title": "自动结算", "enabled": true, "interval_seconds": 60, "last_run_at": "…",
 "last_duration_ms": 12, "last_status": 1, "last_error": "", "next_run_at": "…", "last_status_name": "成功"}
```

- `PUT /jobs/{name}`（仅超管，需二次验证）：`{"enabled": false, "interval_seconds": 300}`，两个字段都可选；间隔范围 5 秒 ~ 30 天。返回任务对象。
  停用任务等于关掉对账、补单、清理、自动结算这些保障，所以不对 `system.config` 开放。
- `POST /jobs/{name}/run`：无请求体。把下次运行时间置为现在并唤醒调度器，由 worker 进程执行，**接口不等待执行结果**；
  返回任务对象，之后轮询 `GET /jobs` 查看 `last_run_at` / `last_status`。
  清理类任务（`cleanup`、`messaging_clean`，会按保留期删除历史数据）只有超级管理员可以手动运行（否则 403），并需要二次验证；其它任务不变。

### GET /system/info

```json
{"version": "dev", "go_version": "go1.26", "os_arch": "linux/amd64",
 "started_at": "…", "uptime_seconds": 3600, "server_time": "…", "timezone": "Asia/Shanghai",
 "site_url": "https://pay.example.com", "healthy": true,
 "postgres": {"ok": true, "latency_ms": 1}, "redis": {"ok": true, "latency_ms": 0},
 "migrations": {"items": [{"version": "0001_init", "applied": true, "applied_at": "…"}], "pending": 0, "error": ""},
 "plugins": [{"…": "同 /plugins 的项"}],
 "jobs_total": 12, "jobs_failed": 0, "goroutines": 18}
```

`postgres` / `redis` 不通时 `ok = false` 并带 `error` 文案；`healthy` 为两者都正常。`migrations.pending` 是尚未执行的迁移数；
`jobs_failed` 是已启用且最近一次运行失败的任务数。`version` 取自构建信息，开发构建显示 `dev`。

### GET /audit-logs

参数：`actor_type`（0 系统、1 管理员、2 商户）、`actor_id`、`action`（精确匹配；以 `%` 结尾按前缀匹配，如 `merchant.%`）、
`target`（操作对象，如订单号、商户号）、`from`、`to`（未同时指定 `actor_type` 与 `actor_id` 时默认最近 7 天）。分页，项：

```json
{"id": 4, "actor_type": 1, "actor_id": 1, "action": "merchant.balance.adjust", "target": "1000",
 "detail": {"direction": 2, "amount": "30.00", "remark": "扣回多付款项", "record_id": 2},
 "ip": "192.0.2.10", "created_at": "…", "actor_type_name": "管理员", "actor_name": "admin"}
```

登录日志也是审计日志（`action=login%`）。

### 管理员

管理员对象：

```json
{"id": 3, "username": "ops_user", "totp_enabled": false, "is_super": false, "permissions": ["order.view"], "status": 1,
 "last_login_at": null, "last_login_ip": null, "created_at": "…", "updated_at": "…",
 "session_version": 0, "status_name": "正常", "session_count": 0, "is_me": false}
```

- `GET /admins`：`{"items": [...]}`。
- `POST /admins`：`{"username": "ops_user", "password": "…", "is_super": false, "permissions": ["order.view"], "status": 1}`。
  `username` 为 3 ~ 32 位字母、数字或 `_ . -`，唯一（重复 409）；`password` 必填，长度 8 ~ 128；
  `permissions` 里出现未知的权限点返回 400，重复项会去重。
- `PUT /admins/{id}`：可改 `username`、`is_super`、`permissions`、`status`（1 正常、0 停用），只修改出现的字段；
  传 `password` 返回 400（请用重置密码接口）。权限、超管身份、状态变化后吊销对方全部会话。
- 保护规则（均返回 422）：不能停用自己、不能取消自己的超管身份；不能删除 / 重置 / 踢下线自己（自己的密码与二次验证在「个人设置」里改）；
  系统至少保留一个启用的超级管理员。
- `DELETE /admins/{id}`：返回 `null`，并吊销对方全部会话（吊销失败返回 500；管理员已删除，其会话在下一个请求时同样失效）。
- `POST /admins/{id}/reset-password`（请求体可省略）：`{"password": "…"}`。不传时生成随机密码并一次性返回
  `{"generated": true, "password": "jB6tSFSP9WqVdz"}`；指定密码时返回 `{"generated": false}`。同时吊销对方全部会话。
- `POST /admins/{id}/kick`：返回 `{"revoked": 1}`。
- `POST /admins/{id}/reset-totp`：返回 `null`，并吊销对方全部会话。
- 管理员对象里的 `session_version` 是会话版本号（见 1.5 节），只读。
- **二次验证（每次都要）**：新增、编辑、删除、重置密码、重置二次验证这五个接口的每个请求都必须带 `admin_password`（操作者本人的登录密码），
  操作者自己开启了二次验证时还要带 `admin_totp`（本人验证器上的 6 位动态码，用过的码不能重放）；没有宽限期，协议见 [1.9 节](#19-敏感操作二次验证)。
  例：`POST /admins` 的请求体为 `{"username": "ops_user", "password": "新管理员的密码", "admin_password": "我的密码", "admin_totp": "123456"}`。
  `kick`（只是让对方重新登录）不需要。
- 这五个接口的改动与审计日志在同一个事务里写入：审计写不进去，改动不生效（见 1.8 节）。
- 新增超级管理员、把已有管理员提升为超级管理员时，向全体管理员发出「安全告警」通知。

## 19. 审计动作一览

管理后台写入的审计动作（`GET /audit-logs` 的 `action`）：

| 模块 | 动作 |
| --- | --- |
| 认证与个人 | `login`、`login_fail`、`logout`、`password.change`、`admin.totp.enable`、`admin.totp.disable`、`admin.session.revoke`、`admin.reauth.fail`（敏感操作二次验证失败：密码错误带 `detail.path`、`detail.fails`，动态码错误带 `detail.path`、`detail.reason = "bad_totp"`） |
| 订单 | `order.refund`、`order.sync`、`order.renotify`、`order.freeze`、`order.unfreeze`、`order.close`、`order.channel`、`order.export`、`refund.sync`、`refund.resolve`、`refund.export`、`notify.resend_failed` |
| 商户 | `merchant.create`、`merchant.update`、`merchant.password.admin_reset`、`merchant.key.admin_reset`、`merchant.public_key.admin_update`、`merchant.balance.adjust`、`merchant.unlock`、`merchant.kick`、`merchant.totp.admin_reset`、`merchant.impersonate`、`merchant.export`、`merchant.password.rehash_legacy`（命令行 `goepay admin rehash-legacy`，操作人为系统） |
| 商户组、域名、邀请码 | `group.create`、`group.update`、`group.delete`、`group.rules.update`、`domain.review`、`domain.admin_add`、`domain.admin_delete`、`invite.create`、`invite.delete` |
| 资金明细 | `balance.export` |
| 通道 | `channel.create`、`channel.update`、`channel.status`、`channel.copy`、`channel.delete`、`channel.test`、`pay_type.save`、`pay_type.delete`、`roll.save`、`roll.delete`、`wx_account.save`、`wx_account.delete` |
| 结算 | `settle.create`、`settle.auto_run`、`settle.complete`、`settle.reject`、`settle.pay`、`settle.export`、`settle.batch.create`、`settle.batch.complete`、`settle.batch.export` |
| 代付 | `transfer.create`、`transfer.sync`、`transfer.fail` |
| 投诉 | `complaint.reply`、`complaint.complete`、`complaint.sync` |
| 风控 | `blacklist.add`、`blacklist.remove` |
| 系统 | `system.config.update`、`system.config.clear`、`system.platform_key.regenerate`、`announcement.save`、`announcement.delete`、`job.update`、`job.run`、`stats.recalc`、`stats.export`（统计补充的导出，目标为 `region` / `buyers` / `transfers`）、`admin.create`、`admin.update`、`admin.delete`、`admin.password.reset`、`admin.kick`、`admin.totp.reset` |
| 财务总账 | `ledger.export`、`ledger.reconcile`、`ledger.rollup` |

## 20. 路由一览

核心路由共 144 条，扩展功能的路由列在表末（商户增值 24 条，见第 21 节；分账与子通道 26 条，见第 22 节；账户与触达 19 条，见第 23 节；统计补充 7 条，见第 4 节；财务总账 8 条，见第 24 节）；全部在 `/admin/api` 之下。

| 模块 | 路由 |
| --- | --- |
| 认证与个人（10） | `POST /auth/login`、`POST /auth/logout`、`GET /auth/session`、`POST /profile/password`、`POST /profile/totp/setup`、`POST /profile/totp/enable`、`POST /profile/totp/disable`、`GET /profile/login-logs`、`GET /profile/sessions`、`DELETE /profile/sessions/{id}` |
| 字典（8） | `GET /dict`、`GET /dict/enums`、`GET /dict/pay-types`、`GET /dict/channels`、`GET /dict/groups`、`GET /dict/merchants`、`GET /perms`、`GET /badges` |
| 仪表盘与统计（7） | `GET /dashboard`、`GET /dashboard/trend`、`GET /stats/report`、`GET /stats/overview`、`GET /stats/trend`、`GET /stats/report/export`、`POST /stats/recalc` |
| 订单（10） | `GET /orders`、`GET /orders/export`、`GET /orders/{trade_no}`、`POST /orders/{trade_no}/refund`、`POST /orders/{trade_no}/sync`、`POST /orders/{trade_no}/renotify`、`POST /orders/{trade_no}/freeze`、`POST /orders/{trade_no}/unfreeze`、`POST /orders/{trade_no}/close`、`POST /orders/{trade_no}/channel` |
| 退款（5） | `GET /refunds`、`GET /refunds/export`、`GET /refunds/{refund_no}`、`POST /refunds/{refund_no}/sync`、`POST /refunds/{refund_no}/resolve` |
| 通知（3） | `GET /notify-tasks`、`POST /notify-tasks/{id}/resend`、`POST /notify-tasks/resend-failed` |
| 商户（14） | `GET /merchants`、`GET /merchants/export`、`POST /merchants`、`GET /merchants/{id}`、`PUT /merchants/{id}`、`GET /merchants/{id}/logs`、`POST /merchants/{id}/reset-password`、`POST /merchants/{id}/reset-key`、`PUT /merchants/{id}/public-key`、`POST /merchants/{id}/unlock`、`POST /merchants/{id}/kick`、`POST /merchants/{id}/reset-totp`、`POST /merchants/{id}/impersonate`、`POST /merchants/{id}/balance` |
| 商户组（6） | `GET /groups`、`POST /groups`、`GET /groups/{id}`、`PUT /groups/{id}`、`DELETE /groups/{id}`、`PUT /groups/{id}/rules` |
| 域名与邀请码（8） | `GET /domains`、`POST /domains`、`POST /domains/{id}/approve`、`POST /domains/{id}/reject`、`DELETE /domains/{id}`、`GET /invite-codes`、`POST /invite-codes`、`DELETE /invite-codes/{id}` |
| 资金明细（2） | `GET /balance-records`、`GET /balance-records/export` |
| 支付通道（10） | `GET /plugins`、`GET /channels`、`POST /channels`、`GET /channels/{id}`、`PUT /channels/{id}`、`POST /channels/{id}/status`、`POST /channels/{id}/copy`、`DELETE /channels/{id}`、`POST /channels/{id}/test`、`GET /channels/{id}/balance` |
| 支付方式、轮询组、公众号（12） | `GET /pay-types`、`POST /pay-types`、`PUT /pay-types/{id}`、`DELETE /pay-types/{id}`、`GET /rolls`、`POST /rolls`、`PUT /rolls/{id}`、`DELETE /rolls/{id}`、`GET /wx-accounts`、`POST /wx-accounts`、`PUT /wx-accounts/{id}`、`DELETE /wx-accounts/{id}` |
| 结算（13） | `GET /settlements`、`POST /settlements`、`GET /settlements/export`、`POST /settlements/auto-run`、`GET /settlements/{id}`、`POST /settlements/{id}/complete`、`POST /settlements/{id}/reject`、`POST /settlements/{id}/pay`、`GET /settle-batches`、`POST /settle-batches`、`GET /settle-batches/{batch_no}`、`GET /settle-batches/{batch_no}/export`、`POST /settle-batches/{batch_no}/complete` |
| 代付（6） | `GET /transfers`、`POST /transfers`、`GET /transfers/channels`、`GET /transfers/{biz_no}`、`POST /transfers/{biz_no}/sync`、`POST /transfers/{biz_no}/fail` |
| 投诉（5） | `GET /complaints`、`GET /complaints/{id}`、`POST /complaints/{id}/reply`、`POST /complaints/{id}/complete`、`POST /complaints/sync` |
| 风控（4） | `GET /blacklist`、`POST /blacklist`、`DELETE /blacklist/{id}`、`GET /risk-events` |
| 系统（21） | `GET /settings`、`PUT /settings`、`DELETE /settings/{key}`、`GET /platform-key`、`POST /platform-key/regenerate`、`GET /announcements`、`POST /announcements`、`PUT /announcements/{id}`、`DELETE /announcements/{id}`、`GET /jobs`、`PUT /jobs/{name}`、`POST /jobs/{name}/run`、`GET /system/info`、`GET /audit-logs`、`GET /admins`、`POST /admins`、`PUT /admins/{id}`、`DELETE /admins/{id}`、`POST /admins/{id}/reset-password`、`POST /admins/{id}/kick`、`POST /admins/{id}/reset-totp` |
| 商户增值（24，扩展，见第 21 节） | `GET /growth/badges`、`GET /growth/dict`、`GET /merchants/{id}/growth`、`GET /inner-transfers`、`GET /inner-transfers/{transfer_no}`、`GET /group-plans`、`PUT /group-plans/{id}`、`GET /group-orders`、`PUT /merchants/{id}/group-term`、`GET /deposits`、`GET /deposit-records`、`PUT /deposits/{id}/required`、`POST /deposits/{id}/refund`、`POST /deposits/{id}/offset`、`POST /deposits/{id}/penalty`（后三个是同一条路由 `POST /deposits/{id}/{op}`）、`GET /invites`、`PUT /merchants/{id}/inviter`、`GET /invite-rebates`、`POST /invite-rebates/{id}/cancel`、`GET /realname`、`GET /realname/{id}`、`POST /realname/{id}/reveal`、`POST /realname/{id}/approve`、`POST /realname/{id}/reject`、`POST /merchants/{id}/realname/revoke`、`POST /merchants/{id}/realname/exempt` |
| 分账与子通道（27，扩展，见第 22 节） | `GET /sub-channels`、`GET /sub-channels/pending-count`、`GET /sub-channels/{id}`、`GET /channels/{id}/sub-inputs`、`POST /sub-channels`、`PUT /sub-channels/{id}`、`POST /sub-channels/{id}/status`、`POST /sub-channels/{id}/review`、`DELETE /sub-channels/{id}`、`PUT /channels/{id}/features`、`GET /profit-share/dict`、`GET /profit-share/channels`、`GET /profit-share/receivers`、`POST /profit-share/receivers`、`GET /profit-share/receivers/{id}`、`PUT /profit-share/receivers/{id}`、`DELETE /profit-share/receivers/{id}`、`POST /profit-share/receivers/{id}/reveal`、`GET /profit-share/orders`、`GET /profit-share/orders/{share_no}`、`POST /profit-share/orders/{share_no}/submit`、`POST /profit-share/orders/{share_no}/query`、`POST /profit-share/orders/{share_no}/cancel`、`POST /profit-share/orders/{share_no}/return`、`POST /profit-share/orders/{share_no}/finish`、`POST /profit-share/orders/{share_no}/resolve-owed`、`POST /profit-share/returns/{return_no}/sync` |
| 账户与触达（19，扩展，见第 23 节） | `GET /messaging/sms/status`、`POST /messaging/sms/test`、`GET /messaging/sms/logs`、`GET /messaging/notice/config`、`GET /messaging/notice/receivers`、`POST /messaging/notice/receivers`、`PUT /messaging/notice/receivers/{id}`、`DELETE /messaging/notice/receivers/{id}`、`POST /messaging/notice/receivers/{id}/test`、`GET /messaging/notice/subscriptions`、`PUT /messaging/notice/subscriptions/{event}`、`GET /messaging/notice/templates`、`PUT /messaging/notice/templates/{event}`、`DELETE /messaging/notice/templates/{event}`、`POST /messaging/notice/templates/{event}/preview`、`GET /messaging/notice/deliveries`、`POST /messaging/notice/deliveries/{id}/resend`、`GET /merchants/{id}/identities`、`DELETE /merchants/{id}/identities/{provider}` |
| 统计补充（7，见第 4 节） | `GET /stats/region`、`GET /stats/region/export`、`GET /stats/buyers`、`GET /stats/buyers/export`、`GET /stats/transfers`、`GET /stats/transfers/export`、`GET /stats/complaints` |
| 财务总账（8，扩展，见第 24 节） | `GET /ledger/accounts`、`GET /ledger/accounts/export`、`GET /ledger/entries`、`GET /ledger/entries/export`、`GET /ledger/entries/{key}`、`GET /ledger/checks`、`POST /ledger/checks`、`POST /ledger/rollup` |

## 21. 商户增值（扩展）

站内转账、用户组购买与到期、保证金、邀请返利、实名认证（人工审核）。迁移 `0004_merchant_growth.sql`，服务在 `internal/service/growth`。
本节约定同第 1 节；新增的错误码：

| HTTP | code | 含义 |
| --- | --- | --- |
| 422 | 1401 | 功能未开放（对应的系统设置开关是关的） |
| 422 | 1402 | 超出限额（单笔最小 / 最大、日累计、邀请码配额） |
| 409 | 1403 | 请求编号（`request_id`）已被另一笔内容不同的请求使用 |
| 422 | 1404 | 需要先完成实名认证 |

### 21.1 权限点、系统设置、定时任务

新增权限点（`GET /perms` 已包含，分组「商户增值」）：

| 权限点 | 说明 |
| --- | --- |
| `inner_transfer.view` | 查看站内转账记录 |
| `deposit.view` | 查看保证金账户与流水 |
| `deposit.operate` | 设置应缴额度、退还、抵扣欠款、扣罚 |
| `invite.view` | 查看邀请关系与返利明细 |
| `invite.edit` | 调整邀请关系、取消待入账返利 |
| `realname.view` | 查看实名申请（证件号遮挡） |
| `realname.review` | 审核实名、查看完整证件号、撤销或豁免实名 |

用户组的售卖配置沿用商户组的权限点（查看 `merchant.view`，修改 `merchant.edit`）。

系统设置（`GET /settings` 里的分组「站内转账」「用户组购买」「保证金」「邀请返利」「实名认证」，保存走 `PUT /settings`）：

| 键 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `inner_transfer_open` | 开关 | 关 | 开放站内转账 |
| `inner_transfer_min` | 金额 | 1.00 | 单笔最小金额 |
| `inner_transfer_max` | 金额 | 0.00 | 单笔最大金额，0 不限 |
| `inner_transfer_day_limit` | 金额 | 0.00 | 付款方单日（北京时间）转出合计上限，0 不限 |
| `inner_transfer_rate_bp` | 百分比 | 0.00 | 手续费率，付款方在转账金额之外另付，0 免费 |
| `group_buy_open` | 开关 | 关 | 开放用户组购买 |
| `group_buy_max_periods` | 整数 | 12 | 单次最多购买的周期数（1~120） |
| `group_switch_credit` | 开关 | 开 | 更换用户组时，原组剩余时长折算成金额抵扣新组价格 |
| `deposit_open` | 开关 | 关 | 启用保证金（关闭后不再自动划转、商户不能主动缴纳；已缴金额与后台操作不受影响） |
| `deposit_default_required` | 金额 | 0.00 | 默认应缴额度（未单独设置的商户） |
| `deposit_order_rate_bp` | 百分比 | 10.00 | 未缴足时订单收入划入保证金的比例，0 不自动划转 |
| `deposit_require_settle` | 开关 | 关 | 未缴足时自动关闭结算与代付 |
| `invite_open` | 开关 | 关 | 启用邀请返利（关闭时仍记录邀请关系） |
| `invite_rate_bp` | 百分比 | 0.00 | 订单返利比例 |
| `invite_base` | 选项 | `profit` | 返利基数：`profit` 平台利润 / `fee` 平台手续费（买家实付 − 商户实收）/ `amount` 订单金额 |
| `invite_cap_profit` | 开关 | 开 | 单笔返利不超过该订单的平台利润 |
| `invite_valid_days` | 整数 | 0 | 返利有效期（天，从建立关系起算），0 长期 |
| `invite_cap_amount` | 金额 | 0.00 | 每个被邀请商户累计返利上限，0 不封顶 |
| `invite_settle_days` | 整数 | 7 | 返利入账延迟（天），最少 1 天。返利先记为「待入账」，延迟期内订单退款直接少记 / 取消；建议不短于通道的退款 / 投诉高发期。早期版本保存的 0 按 1 天执行 |
| `invite_group_rate_bp` | 百分比 | 0.00 | 被邀请商户购买用户组的返利比例 |
| `invite_code_quota` | 整数 | 0 | 商户可同时持有的未使用邀请码数，0 只能由后台发放 |
| `realname_open` | 开关 | 关 | 开放实名认证 |
| `realname_corp_open` | 开关 | 开 | 允许企业认证 |
| `realname_require_pay` | 开关 | 关 | 未实名自动关闭收款 |
| `realname_require_settle` | 开关 | 关 | 未实名自动关闭结算与代付（同时禁止站内转账转出） |

定时任务（`GET /jobs`）：`group_expire`（用户组到期回落，5 分钟）、`invite_rebate`（返利入账与退款冲回扣回，1 分钟）、
`growth_gate`（实名 / 保证金门禁对账，1 分钟）。都可以用 `POST /jobs/{name}/run` 立即执行。

**功能门禁**：「未实名禁止收款 / 结算」「保证金未缴足禁止结算」不改交易与结算主流程，而是由系统自动维护商户已有的
收款（`pay_status`）、结算（`settle_status`）、代付（`transfer_enabled`）开关：命中规则的商户开关被关闭并记一条门禁记录，
条件解除（实名通过、缴足、规则关闭）后只恢复记过门禁的开关；**管理员手动关闭的开关不会被自动打开**。
规则生效期间在商户编辑里手动打开被门禁关掉的开关，会在下一轮对账（约 1 分钟）时被再次关闭。
实名审核 / 撤销 / 豁免、保证金变动、商户注册后会立即对该商户对账；修改系统设置后约 1 分钟内全量生效。

### 21.2 概览、字典

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/growth/badges` | 登录 | `{"realname_pending": 3}`：待审核的实名申请数（没有 `realname.view` 时恒为 0） |
| GET | `/growth/dict` | 登录 | 本节用到的枚举（格式同 `GET /dict/enums`） |
| GET | `/merchants/{id}/growth` | `merchant.view` | 商户详情页的增值信息 |

`GET /growth/dict` 的键：`balance_biz`（新增的资金流水类型）、`group_order_kind`、`deposit_biz`、`rebate_kind`、`rebate_status`、
`invite_source`、`realname_kind`、`realname_status`、`id_type`、`gate_kind`，每项 `{"value": 1, "label": "购买"}`。

新增的资金流水类型（`balance_records.biz_type`，`GET /balance-records` 可按它筛选）：

| 值 | 名称 | 方向 | `trade_no` |
| --- | --- | --- | --- |
| `inner_transfer_out` | 站内转账转出 | 支出 | 转账单号 |
| `inner_transfer_fee` | 站内转账手续费 | 支出 | 转账单号 |
| `inner_transfer_in` | 站内转账转入 | 收入 | 转账单号 |
| `group_buy` | 购买用户组 | 支出 | 购买单号 |
| `deposit_in` | 划入保证金 | 支出 | 订单号（订单收入划转）或缴纳单号 |
| `deposit_out` | 保证金转回 | 收入 | 操作单号 |
| `invite_rebate` | 邀请返利 | 收入 | 被邀请商户的订单号 / 用户组购买单号 |
| `invite_reverse` | 邀请返利冲回 | 支出（可扣成负数） | 同上 |

`GET /merchants/{id}/growth`：

```json
{"group_term": {"merchant_id": 1000, "group_id": 2, "fallback_group_id": 0, "unit_price": "30.00", "unit_days": 30,
                "started_at": "…", "expire_at": "2026-02-01T10:00:00+08:00", "updated_at": "…"},
 "deposit": {"open": true, "required": "500.00", "custom": false, "balance": "120.00", "shortfall": "380.00", "rate_bp": "10.00"},
 "realname": {"verified": true, "current": {实名项}, "latest": {实名项}},
 "inviter": {"id": 999, "name": "shop@example.com"}, "invitee_count": 3,
 "gates": [{"kind": 2, "reason": "deposit", "created_at": "…"}]}
```

- `group_term` 为 `null` 表示当前组不是买来的（不会到期）；`expire_at` 为 `null` 表示永久。
- `deposit.custom = false` 表示应缴额度沿用系统默认。
- `gates`：被系统门禁关掉的开关，`kind` 1 收款 2 结算 3 代付，`reason` 为 `realname`、`deposit` 或两者以逗号连接。

### 21.3 站内转账

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/inner-transfers` | `inner_transfer.view` | 转账记录 |
| GET | `/inner-transfers/{transfer_no}` | `inner_transfer.view` | 详情 |

参数：`merchant_id`（付款或收款方为该商户）、`from_id`、`to_id`、`transfer_no`、`from`、`to`（未给 `transfer_no` 时默认最近 30 天）。
分页结构另带 `summary`：`{"count": 2, "amount": "150.00", "fee": "0.75"}`。项：

```json
{"transfer_no": "2026010215040512345", "from_id": 1000, "from_name": "a@example.com", "to_id": 1001, "to_name": "b@example.com",
 "amount": "100.00", "fee": "0.50", "remark": "货款", "client_ip": "192.0.2.10", "trade_date": "2026-01-02", "created_at": "…"}
```

`amount` 是收款方到账金额，付款方实际支出 `amount + fee`。转账只能由商户发起，后台只读。

### 21.4 用户组购买

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/group-plans` | `merchant.view` | 各商户组的售卖配置 |
| PUT | `/group-plans/{id}` | `merchant.edit` | 保存某组的售卖配置 |
| GET | `/group-orders` | `merchant.view` | 购买记录 |
| PUT | `/merchants/{id}/group-term` | `merchant.edit` | 调整商户当前用户组的到期时间 |

`GET /group-plans` 返回 `{"open": true, "items": [...]}`，每个商户组一项（未配置过的组 `configured = false`，其余为默认值）：

```json
{"group_id": 2, "group_name": "VIP", "configured": true, "buyable": true, "price": "30.00", "duration_days": 30,
 "sort": 0, "description": "低费率", "updated_at": "…"}
```

`PUT /group-plans/{id}`：`{"buyable": true, "price": "30.00", "duration_days": 30, "sort": 0, "description": "…"}`。
`duration_days` 为每个周期的天数（0 ~ 36500，0 = 永久）；`price` 为每个周期的价格；`description` 最长 2000 字（可多行）。
默认组（ID 0）不能设为可购买（422）。返回保存后的配置。审计 `group.plan.update`。

`GET /group-orders`：参数 `merchant_id`、`group_id`、`kind`（1 购买 2 续费 3 更换 4 到期回落）、`from`、`to`。项：

```json
{"order_no": "…", "merchant_id": 1000, "merchant_name": "…", "kind": 3, "kind_name": "更换", "group_id": 3, "group_name": "SVIP",
 "from_group_id": 2, "periods": 1, "unit_price": "90.00", "duration_days": 30, "credit": "80.00", "amount": "10.00",
 "expire_before": "…", "expire_after": "…", "created_at": "…"}
```

`PUT /merchants/{id}/group-term`：`{"expire_at": "2026-06-30T23:59:59+08:00"}` 设置到期时间（必须晚于现在）；
`{"expire_at": null}` 改为永久；`{"clear": true}` 清除到期记录（当前组变为「不是买来的」，不会到期）。
商户在默认组时不能设置（422）。没有到期记录时新建一条，回落组为默认组。返回 `{"group_term": {...} | null}`。审计 `merchant.group_term.update`。

购买与到期规则（与原版的差异见报告）：

- **购买**：当前组不是买来的 → 买入新组，到期 = 现在 + 周期数 × 周期天数；购买前所在的组记为回落组。
- **续费**：购买当前所在且是买来的组 → 在原到期时间上顺延（已过期但还没回落的从现在起算）；永久组不能续费。
- **更换**（升级或降级）：已有未到期的买来的组时买另一个组 → 新组从现在起算；开启 `group_switch_credit` 时，
  原组剩余时长按已付金额折算为 `credit` 抵扣新组价格（向下取整到分、不超过新组总价、不找零）；回落组保持最初的那个。
- **剩余价值**（到期记录的 `paid_value`，`value_at` 时的金额）：购买时等于总价，随时间线性减少；续费时等于「续费前的剩余价值 + 本次总价」，
  已付的时长不会按之后的新单价重新定价。后台延长到期时间或改为永久时价值不变（赠送的时长不值钱），缩短时按比例减少。
  升级前的记录（`paid_value` 为 null）仍按最近一次的周期单价折算。
- **到期**：任务 `group_expire` 把商户移回回落组（回落组已删除则回默认组），写一条「到期回落」记录并让交易路由缓存失效。
  后台在到期前手动改过商户的组时，到期只清除记录、不改组。

### 21.5 保证金

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/deposits` | `deposit.view` | 保证金账户 |
| GET | `/deposit-records` | `deposit.view` | 保证金流水 |
| PUT | `/deposits/{id}/required` | `deposit.operate` | 设置商户的应缴额度（`{id}` 为商户 ID） |
| POST | `/deposits/{id}/refund` | `deposit.operate` | 退还到商户余额 |
| POST | `/deposits/{id}/offset` | `deposit.operate` | 抵扣余额欠款 |
| POST | `/deposits/{id}/penalty` | `deposit.operate` | 扣罚（归平台） |

`deposit.operate` 的写操作按管理员限速 30 次 / 分钟。

`GET /deposits`：参数 `merchant_id`、`only_held=1`（只看已缴 > 0）、`only_owing=1`（只看未缴足）。只列出**有保证金账户**的商户
（缴过、或单独设置过额度）；从没缴过、按默认额度计算的商户请看 `GET /merchants/{id}/growth`。分页结构另带
`summary`（`{"accounts": 12, "balance": "6000.00"}`：已缴 > 0 的账户数与合计）与 `default_required`。项：

```json
{"merchant_id": 1000, "merchant_name": "…", "required": "500.00", "custom": true, "balance": "120.00", "shortfall": "380.00", "updated_at": "…"}
```

`GET /deposit-records`：参数 `merchant_id`、`biz_type`（`order_hold` 订单收入划入、`pay_in` 主动缴纳、`refund` 退还、`offset` 抵扣欠款、`penalty` 扣罚）、
`trade_no`、`from`、`to`（未给 `merchant_id` / `trade_no` 时默认最近 30 天）。项：

```json
{"id": 5, "merchant_id": 1000, "merchant_name": "…", "direction": 2, "amount": "5.00", "balance_before": "30.00", "balance_after": "25.00",
 "biz_type": "penalty", "biz_type_text": "扣罚", "trade_no": "…", "remark": "违规扣罚", "operator": "admin", "created_at": "…"}
```

`direction` 1 增加 2 减少；`operator` 为管理员用户名、`merchant`（商户主动缴纳）或 `system`（订单收入划转）。

`PUT /deposits/{id}/required`：`{"required": "500.00"}`；`{"required": null}` 恢复为系统默认额度。返回保证金状态
（同 `GET /merchants/{id}/growth` 的 `deposit`）。审计 `deposit.required.update`。
保证金的四个写接口（额度、退还、抵扣、扣罚）需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）。

`POST /deposits/{id}/{refund|offset|penalty}`：

```json
{"amount": "100.00", "reason": "清退", "keep_required": false, "request_id": "可选的幂等键"}
```

- `reason` 必填（最长 200 字），记入保证金流水备注与审计详情。
- `refund`：从保证金退还到商户余额。默认同时把应缴额度下调到退还后的剩余金额（否则后续订单收入又会被划回保证金）；
  `keep_required = true` 时不下调。
- `offset`：仅当商户余额为负数时可用，把保证金转入余额，最多补到 0；`amount` 为 0 或省略表示「能抵多少抵多少」。不下调应缴额度。
- `penalty`：从保证金扣除，钱归平台，不进任何余额。
- 金额超过保证金余额返回 422。`request_id`（8~64 位字母数字 `_-`）可选，同一商户重复提交同一编号返回第一次的结果。
- 返回 `{"record": {保证金流水}, "deposit": {保证金状态}}`。审计 `deposit.refund` / `deposit.offset` / `deposit.penalty`。

**资金规则**：保证金是独立科目（`merchant_deposits.balance` + `deposit_records`，带前后余额），不在 `merchants.balance` 里，
因此天然不能结算、代付、站内转账。余额 ↔ 保证金的划转在同一事务内两边各记一笔（余额流水 `deposit_in` / `deposit_out`），
可以按商户交叉核对。订单收入划转：保证金未缴足时，平台代收的 API / 收款码订单（命中分账的除外）入账后，在入账事务内划转
`min(缺口, 商户实收 × 比例, 当前余额)`，不会让入账失败。退款不自动动用保证金：商户退款余额不足照旧拒绝；后台强制退款把余额扣成负数后，
用 `offset` 补到 0。

### 21.6 邀请返利

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/invites` | `invite.view` | 邀请关系 |
| PUT | `/merchants/{id}/inviter` | `invite.edit` | 调整商户的邀请人 |
| GET | `/invite-rebates` | `invite.view` | 返利明细 |
| POST | `/invite-rebates/{id}/cancel` | `invite.edit` | 取消待入账的返利 |

`GET /invites`：参数 `inviter_id`、`invitee_id`（不给时列出全部有邀请人的商户）。项：

```json
{"invitee_id": 1001, "invitee_name": "…", "inviter_id": 1000, "inviter_name": "…", "status": 1, "registered_at": "…",
 "source": 1, "source_name": "邀请链接", "bound_at": "…", "rebate_total": "12.30"}
```

`source`：0 历史数据 1 邀请链接 2 邀请码 3 后台指定；`bound_at` 为返利有效期的起点（历史数据在第一次产生返利时以注册时间补上，之前为 `null`）；
`rebate_total` 为该被邀请商户累计产生的返利净额（封顶用）。

`PUT /merchants/{id}/inviter`：`{"inviter_id": 1000}`，`0` 表示解除。不能自己邀请自己、不能形成循环邀请（沿邀请链向上检查，422）；
邀请人不存在 404。邀请人变化时有效期从现在重新起算、累计返利清零，已产生的返利不受影响。审计 `invite.relation.update`。
调整邀请人决定之后的返利打给谁，需要二次验证（宽限期档，见 1.9 节）。

`GET /invite-rebates`：参数 `inviter_id`、`invitee_id`、`kind`（1 订单返利 2 用户组购买返利）、`status`（0 待入账 1 已入账 2 已取消）、
`trade_no`、`from`、`to`。分页结构另带 `summary`：`{"pending": "1.20", "settled": "30.00"}`（净额）。项：

```json
{"id": 8, "inviter_id": 1000, "inviter_name": "…", "invitee_id": 1001, "invitee_name": "…", "kind": 1, "kind_name": "订单返利",
 "trade_no": "…", "order_amount": "100.00", "base_amount": "2.00", "rate_bp": "50.00", "amount": "1.00",
 "refunded_base": "40.00", "reversed": "0.40", "reversed_applied": "0.40", "net": "0.60",
 "status": 1, "status_name": "已入账", "settle_at": "…", "settled_at": "…", "remark": "", "created_at": "…"}
```

- `amount` 为登记时的返利金额；`reversed` 为因退款应冲回的累计金额，`reversed_applied` 为已从邀请人余额扣回的部分；`net = amount − reversed`。
  已入账（`status = 1`）且 `reversed > reversed_applied` 的差额是**邀请人欠平台的冲回款**（余额不足没能扣回），同时会有一条风控记录 `rebate_debt`。
- `POST /invite-rebates/{id}/cancel`：`{"reason": "刷单"}`，原因必填；只能取消待入账的（否则 409）。已入账的请用调账处理。审计 `invite.rebate.cancel`。

**返利规则**：被邀请商户的 API / 收款码订单入账时，在入账事务内登记一条待入账返利（订单号唯一，不重不漏）：
`返利 = 基数 × invite_rate_bp`，开启 `invite_cap_profit` 时不超过订单的平台利润；超过有效期、超过累计上限的不返或少返。
到达 `settle_at`（入账延迟，`invite_settle_days`，最少 1 天）后由任务 `invite_rebate` 记入邀请人余额。订单退款时按
「累计退款 ÷ 实付」的比例冲回：尚未入账的直接少记（全部冲回则取消）；已入账的由任务从邀请人余额扣回，**只扣余额够付的部分、
不会把余额扣成负数**。扣不到的部分留在返利行上作为欠款（`reversed − reversed_applied`），首次出现时写一条风控记录
（`GET /risk-events`，类型 `rebate_debt`，内容含返利 ID、订单号、应冲回 / 已扣回 / 欠款金额）并记告警日志；
之后邀请人余额一旦为正（新的返利、订单收入、充值），任务自动继续扣，直到扣清。长期扣不回的欠款由平台人工处置（如调账、停用账号）。
被邀请商户用余额购买用户组时按 `invite_group_rate_bp` 返利，同样走待入账流程。

### 21.7 实名认证

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/realname` | `realname.view` | 实名申请列表 |
| GET | `/realname/{id}` | `realname.view` | 申请详情 |
| POST | `/realname/{id}/reveal` | `realname.review` | 查看完整证件号（需要当前管理员的登录密码） |
| POST | `/realname/{id}/approve` | `realname.review` | 审核通过 |
| POST | `/realname/{id}/reject` | `realname.review` | 驳回 |
| POST | `/merchants/{id}/realname/revoke` | `realname.review` | 撤销商户当前生效的实名 |
| POST | `/merchants/{id}/realname/exempt` | `realname.review` | 豁免实名要求 |

`realname.review` 的写操作按管理员限速 120 次 / 分钟，其中 `reveal` 另限 20 次 / 分钟。

`GET /realname`：参数 `merchant_id`、`status`（0 待审核 1 已通过 2 已驳回 3 已撤回 4 已失效）、`kind`（1 个人 2 企业 9 后台豁免）、
`keyword`（姓名 / 企业名称模糊匹配）、`from`、`to`。分页结构另带 `status_counts`（长度 5）。实名项：

```json
{"id": 3, "merchant_id": 1000, "merchant_name": "…", "kind": 1, "kind_name": "个人", "name": "张三", "id_type": 1,
 "id_no_mask": "110***********1234", "corp_name": "", "corp_no_mask": "", "status": 0, "status_name": "待审核",
 "reason": "", "reviewer": "", "reviewed_at": null, "created_at": "…"}
```

- `id_type`：1 居民身份证（校验位与出生日期）2 护照 3 其它证件。证件号、统一社会信用代码加密存储，列表与详情只给遮挡值。
- `GET /realname/{id}` 另带 `same_id_others`：使用同一证件号且已通过实名的**其它**商户数（大于 0 时请留意一人多户）。
- `POST /realname/{id}/reveal`：`{"password": "当前管理员的登录密码"}`，密码错误 422。返回 `{"id_no": "…", "corp_no": "…"}`。
  每次都写审计 `realname.reveal`（不记录证件号）。
- `approve`：无请求体；只能审核待审核的申请（否则 409）。通过后该商户原先生效的实名自动失效（状态 4），并立即对门禁对账。审计 `realname.approve`。
- `reject`：`{"reason": "姓名与证件不符"}`，原因必填，商户端可见。审计 `realname.reject`。
- `revoke`：`{"reason": "…"}`，原因必填；商户没有生效的实名时 404。审计 `realname.revoke`。
- `exempt`：`{"reason": "迁移的老商户"}`，写入一条「后台豁免」的已通过记录（没有证件信息），用于免除实名要求；
  已有生效实名时 409。豁免原因商户端不可见。审计 `realname.exempt`。

### 21.8 审计动作

| 模块 | 动作 |
| --- | --- |
| 后台 | `group.plan.update`、`merchant.group_term.update`、`deposit.required.update`、`deposit.refund`、`deposit.offset`、`deposit.penalty`、`invite.relation.update`、`invite.rebate.cancel`、`realname.approve`、`realname.reject`、`realname.reveal`、`realname.revoke`、`realname.exempt` |
| 商户（`actor_type = 2`） | `merchant.inner_transfer`、`merchant.group.buy`、`merchant.deposit.pay`、`merchant.realname.submit`、`merchant.realname.withdraw`、`merchant.invite.bind`、`merchant.invite_code.create`、`merchant.invite_code.delete` |
| 系统（`actor_type = 0`） | `group.expire`（用户组到期回落）、`merchant.gate.change`（门禁开关变化，`detail.kind` 为开关类型） |

## 22. 分账与子通道（扩展）

两项功能都挂在支付通道上，由通道的三个开关控制（见 22.2）：`profit_sharing` 让该通道的订单参与分账；
`sub_required`、`sub_self_service` 控制子通道。三个开关都关闭、也没有配置子通道和接收方时，下单、退款、查单的行为与之前完全一致。

新增权限点（`GET /perms` 已包含）：

| 权限点 | 分组 | 说明 |
| --- | --- | --- |
| `subchannel.view` | 通道 | 查看子通道 |
| `subchannel.edit` | 通道 | 新增 / 编辑 / 审核 / 启停 / 删除子通道（含密钥参数） |
| `profitshare.view` | 分账 | 查看分账接收方与分账单 |
| `profitshare.manage` | 分账 | 新增 / 修改 / 删除接收方，查看完整账号 |
| `profitshare.operate` | 分账 | 分账单的发起、查询、取消、回退、解冻，回退单同步 |

新增错误码：

| HTTP | code | 含义 |
| --- | --- | --- |
| 409 | 1301 | 分账或分账回退正在处理中，暂不能执行该操作（退款时出现：稍后重试即可，系统会自动查询收敛） |
| 422 | 1302 | 分账回退失败，退款被拦下（`msg` 带上游原因；见 22.8「退款联动」） |

新增系统设置（`GET /settings`）：

| 分组 | 键 | 默认 | 说明 |
| --- | --- | --- | --- |
| 分账 | `ps_delay_minutes` | 1 | 订单入账后延迟多少分钟发起分账（0 ~ 43200）。延迟期内退款不需要回退 |
| 分账 | `ps_max_rate` | 30.00 | 一笔订单命中的各接收方比例合计上限（%）。微信通道另受上游 30% 限制，取两者较小值 |
| 分账 | `ps_merchant_receiver` | 0 | 允许商户在商户中心自行配置接收方（由商户承担） |
| 分账 | `ps_refund_on_return_fail` | 0 | 分账回退失败时仍放行退款（放行后记风控事件，需人工追回） |
| 分账 | `ps_alarm_hours` | 24 | 分账 / 回退 / 解冻超过多少小时没有结果时记风控事件（1 ~ 720） |
| 分账 | `ps_desc` | 空 | 传给上游的分账描述（可空） |
| 子通道 | `sub_channel_self_service` | 0 | 允许商户自助添加子通道 |
| 子通道 | `sub_channel_review` | 1 | 商户自助新增、修改参数、重新启用的子通道先进入待审核 |

新增后台任务（`GET /jobs`）：

| 任务 | 间隔 | 说明 |
| --- | --- | --- |
| `ps_submit` | 1 分钟 | 发起到期的待分账单（每轮最多 200 张）；订单被冻结时推迟 1 小时 |
| `ps_query` | 1 分钟 | 查询处理中的分账单、同步处理中的回退单、重试待解冻的分账单（发起 1 分钟之后才查） |
| `ps_alarm` | 10 分钟 | 超过 `ps_alarm_hours` 仍没有结果的分账单 / 回退单 / 解冻记风控事件 `ps_stuck`（每张只记一次） |

新增风控事件类型（`GET /risk-events` 的 `kind`）：`ps_return_fail` 分账回退失败、`ps_over_share` 退款后多分（需人工回退）、
`ps_stuck` 分账超时。新增资金流水类型（`GET /balance-records` 的 `biz_type`）：`profit_share` 分账预扣、`profit_share_return` 分账退回。

### 22.1 子通道

子通道是**商户自有的通道参数**，挂在某条平台通道下：例如同一服务商通道下，不同商户各自的子商户号、收款密钥。
商户在某平台通道下有可用子通道时，下单会在这些子通道里选一个（先按金额区间过滤，再按权重随机），把子通道的参数
叠加到平台通道参数上再调用插件；订单记录所用子通道（订单的 `sub_channel_id`），之后的查单、关单、退款、通知验签、
分账都用同一份叠加后的参数。没有子通道时一切照旧。

只有插件声明为「可由子通道覆盖」的参数项（`GET /plugins` 返回的 `inputs[].sub = true`）可以出现在子通道里；
留空的项沿用平台通道的值。参数加密存储，接口只回显非密钥项与密钥项的掩码。

参数项的显示条件（`show_if`）引用的是平台通道参数（不能由子通道覆盖的项）时，`inputs` 已按平台通道的取值求过值：
条件成立的项去掉 `show_if` 照常返回，不成立的项不返回，提交它会得到 400。例如 `wxpayn` 的 `sub_mchid` / `sub_appid`
只在平台通道开启了服务商模式（`sp_mode = 1`）时出现。

**服务商模式**：平台通道填写服务商（或支付宝第三方应用）自己的凭据，每个商户的子通道只填子商户标识——
`wxpayn` 为 `sub_mchid`（另可选 `sub_appid`，平台通道需 `sp_mode = 1`），`wxpay` 为 `sub_mch_id` / `sub_appid`，
`alipay` 为 `app_auth_token`（密钥类，只回显掩码）。各键的含义见 [插件开发指南 3.4](plugin-development.md#34-子通道与服务商模式)。
服务商模式的资金直接进子商户账户，这类通道必须设为「商户直清」：平台代收通道下不能填写会改变收款方的参数（`sub_payee = true`）。

收款凭证必须成套填写：换了商户号、密钥、证书中的任何一项，其余必填的凭证也要一起填写，否则 400 并说明缺少哪些。
库里已有的不符合规则的子通道不参与收款，列表与详情的 `config_error` 说明原因；启用、审核通过时同样检查。

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/sub-channels` | `subchannel.view` | 子通道列表 |
| GET | `/sub-channels/pending-count` | `subchannel.view` | 待审核数量（角标） |
| GET | `/sub-channels/{id}` | `subchannel.view` | 子通道详情（参数已脱敏）+ 可填参数项 |
| GET | `/channels/{id}/sub-inputs` | `subchannel.view` | 某通道可由子通道覆盖的参数项 |
| POST | `/sub-channels` | `subchannel.edit` | 为商户新增子通道 |
| PUT | `/sub-channels/{id}` | `subchannel.edit` | 编辑 |
| POST | `/sub-channels/{id}/status` | `subchannel.edit` | 启用 / 停用 |
| POST | `/sub-channels/{id}/review` | `subchannel.edit` | 审核商户自助提交的子通道 |
| DELETE | `/sub-channels/{id}` | `subchannel.edit` | 删除（有订单用过的不能删） |
| PUT | `/channels/{id}/features` | `channel.edit` | 通道的分账 / 子通道开关（见 22.2） |

`subchannel.*` 写操作按管理员限流 120 次 / 分钟，并需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）；`PUT /channels/{id}/features` 同样需要。
编辑子通道时与支付通道适用同一条规则：验签公钥 / 证书这类「信任类输入」发生变化时，子通道里已保存的密钥必须在同一次请求里重新填写，否则 400（见第 12 节「新增与编辑」）。

枚举：

| 字段 | 取值 |
| --- | --- |
| `status` | 0 已停用、1 已启用、2 待审核、3 已驳回（`status_text` 给出中文） |
| `source` | 0 后台添加、1 商户自助添加（`source_text` 给出中文） |
| `channel_mode` | 所属通道的资金模式：0 平台代收、1 商户直清 |

子通道项（列表项与详情里的 `sub_channel` 结构相同）：

```json
{"id": 12, "channel_id": 3, "merchant_id": 1000, "name": "自有商户号", "status": 1, "weight": 1,
 "pay_min": null, "pay_max": "500.00", "source": 0, "remark": "", "review_note": "",
 "created_at": "…", "updated_at": "…",
 "status_text": "已启用",
 "config": {"appmchid": "1900000109", "appkey": ""},
 "config_masked": {"appkey": "ab****yz"},
 "config_set": {"appmchid": true, "appkey": true},
 "merchant_name": "shop@example.com", "channel_name": "微信服务商", "channel_plugin": "wxpay", "channel_mode": 0,
 "pay_type_name": "wxpay", "pay_type_show_name": "微信支付", "source_text": "后台添加"}
```

- `config`：各可覆盖参数的当前值，**密钥项恒为空串**；`config_masked`：已设置的密钥项的掩码；`config_set`：各项是否已填写。
- 参数无法解密（主密钥更换过）时 `config*` 为空并带 `config_error` 文案，重新填写保存即可。
- 平台代收通道（`channel_mode = 0`）下的子通道只能填写标识类参数（`inputs` 里 `sub_ident = true` 且 `sub_payee` 不为 `true` 的项，如子商户 AppID）。
  历史上在这类通道下覆盖了商户号、密钥等收款凭证的子通道不再参与收款，详情带 `config_error` 说明；
  重新保存会去掉这些凭证项，或者把所属通道改为商户直清。
- `weight`：0 ~ 10000，同一商户同一通道下按权重随机；0 表示不参与自动选择（目前没有按 ID 指定子通道下单的入口，
  所以权重 0 的子通道实际上不会被新订单使用）。
- `pay_min` / `pay_max`：适用的单笔金额区间（元），`null` 不限。

**GET /sub-channels**：参数 `merchant_id`、`channel_id`、`status`、`source`、`keyword`（模糊匹配名称；纯数字时同时精确匹配 ID）。分页，按 id 倒序。

**GET /sub-channels/pending-count**：`{"count": 3}`，待审核（`status = 2`）的数量。

**GET /sub-channels/{id}**：

```json
{"sub_channel": {"…": "同列表项"}, "inputs": [{"key": "appmchid", "label": "商户号", "type": "input", "required": true, "secret": false, "sub": true}]}
```

`inputs` 是所属通道可由子通道覆盖的参数定义（结构同 `GET /plugins` 的 `inputs`），用于渲染编辑表单。不存在返回 404。
平台代收通道只列出标识类参数（`sub_ident = true`），商户直清通道列出全部可覆盖的参数。

**GET /channels/{id}/sub-inputs**：

```json
{"channel_id": 3, "channel_name": "微信服务商", "plugin": "wxpay", "mode": 0,
 "sub_required": false, "sub_self_service": false, "inputs": [{"…": "同上"}]}
```

通道不存在返回 404；插件未启用或插件没有可覆盖的参数（不支持子通道）返回 422。

**POST /sub-channels、PUT /sub-channels/{id}**（编辑时只修改出现的字段）：

| 字段 | 说明 |
| --- | --- |
| `channel_id`、`merchant_id` | 新增必填，创建后不能修改（编辑时忽略） |
| `name` | 必填，最长 30 字；同一商户同一通道下不能重名（409） |
| `status` | 1 启用（新增默认）、0 停用 |
| `weight` | 0 ~ 10000，默认 1 |
| `pay_min`、`pay_max` | 元字符串；`null` 或 `""` 表示清空（不限）；下限不能大于上限 |
| `config` | 覆盖项 `{key: value}`，值一律是字符串；见下 |
| `remark` | 最长 200 字 |

`config` 规则：只能出现可覆盖的键，出现其它键返回 400（「参数「xxx」不能由子通道设置」）；平台代收通道下填写了商户号、密钥、证书这类收款凭证
同样返回 400（「平台代收通道下的子通道不能设置「xxx」…」）；未出现的键保持原值；
密钥项留空或原样提交 `config_masked` 里的掩码表示不修改；下拉 / 单选项按插件定义校验取值；合并后至少要有一项非空，
否则 400（「请至少填写一项子通道参数」）。

其它错误：通道或插件不支持子通道 422；商户不存在 400；该商户在此通道下已有 50 个子通道 422。返回值同详情。
审计（`subchannel.create` / `subchannel.update`）只记录填写了哪些键（`config_keys`）或变化的密钥字段名（`secrets_changed`），不记录值。

**POST /sub-channels/{id}/status**：`{"enabled": true}`。管理员可以直接启用 / 停用任何状态的子通道（包括待审核、已驳回）。返回同详情。
管理员停用（经此接口或 `PUT` 的 `status = 0`）会给子通道加上 `admin_locked = true`（子通道项新增的布尔字段）：商户不能自行重新启用，
商户修改参数也不会改变其状态；管理员重新启用时解除。后台添加（`source = 0`）的子通道，商户不能修改、不能启用，只能停用。

**POST /sub-channels/{id}/review**：`{"approve": true, "note": ""}`。只对待审核（`status = 2`）的子通道有效，否则 422。
通过后状态为已启用；驳回时 `note` 必填（最长 200 字），状态为已驳回，`review_note` 记录原因并展示给商户。返回同详情。

**DELETE /sub-channels/{id}**：返回 `null`。已有订单用过该子通道时返回 422（之后的退款、查单还需要它的参数），请改为停用。
停用的子通道不再参与新订单，但已下的订单仍按它的参数退款 / 查单；子通道记录丢失时对应订单的退款、查单会报错，
**绝不会**退回平台通道自己的参数（那会把请求发到另一个收款主体上）。

选路规则摘要（给前端写说明文字用）：

- 余额充值订单不使用子通道；
- 通道开启「必须使用子通道」而商户在该通道下没有可用子通道（已启用、权重大于 0、金额在区间内）时，自动选路会跳过这条通道；
- 商户自助添加的子通道只在商户直清通道下生效（通道后来改成平台代收时，这些子通道不再参与新订单）；
- 选中的子通道 ID 记在订单上（`GET /orders/{trade_no}` 的 `order.sub_channel_id`，0 表示未使用）；
- 新增、修改、审核、启停、删除子通道后，选路缓存立即失效（多实例经 Redis 广播）。

### 22.2 通道开关

**PUT /channels/{id}/features**（权限 `channel.edit`）：`{"profit_sharing": true, "sub_required": false, "sub_self_service": false}`，
三个字段都可省略（省略 = 不修改）。返回 `{"id": 3, "profit_sharing": true, "sub_required": false, "sub_self_service": false}`。
三个开关同时出现在 `GET /channels` 的通道项里。

| 开关 | 说明 | 校验 |
| --- | --- | --- |
| `profit_sharing` | 该通道的订单参与分账 | 开启要求插件支持分账（`capabilities.profit_share`），否则 422 |
| `sub_required` | 必须使用子通道：商户在该通道下没有可用子通道时，自动选路会跳过这条通道；后台 / 商户组「指定通道」时下单返回「当前支付通道需要先配置子通道」 | 开启要求插件声明了可覆盖参数，否则 422 |
| `sub_self_service` | 允许商户在商户中心自助添加子通道（还需系统设置 `sub_channel_self_service` 开启） | 只能在**商户直清**通道上开启（平台代收通道的款项必须进平台账户），否则 422；插件需支持子通道 |

`POST /channels`（新增）可以在请求里直接带上这三个开关（同样的校验，不满足时整笔拒绝、不创建通道）；`POST /channels/{id}/copy`（复制）照抄原通道的开关。
编辑已有通道的开关只能用本接口（`PUT /channels/{id}` 忽略这三个字段）。
审计动作 `channel.features`，记录提交的开关。

### 22.3 分账的资金流

分账是「订单支付成功后，把实付金额的一部分从收款方转给接收方」，由上游（目前是微信 / 支付宝的分账接口）完成。
本系统按通道的资金模式处理商户余额：

| 通道模式 | 接收方承担方 | 商户余额的变化 |
| --- | --- | --- |
| 商户直清 | — | 不动商户余额（钱不经过平台账本），只记录分账单 |
| 平台代收 | 平台承担（`bearer = 0`） | 不动商户余额：分给接收方的钱出自平台收款账户里的平台收入部分 |
| 平台代收 | 商户承担（`bearer = 1`） | 订单入账时同一事务里按计划金额**预扣**（流水 `profit_share`）；分账失败 / 取消 / 退款调低 / 回退成功时按实际金额**退回**（流水 `profit_share_return`） |

要点：

- **规则快照**：下单选定通道时，按当时生效的接收方生成快照写入订单（`orders.ext` 的 `profit_sharing = true` 与 `ps_rule`）；
  订单只按快照分账，之后修改或删除接收方不影响已下的订单。下单与入账时的通道 / 子通道不一致时（例如后台改了通道），该订单不分账。
- **金额**：每个接收方 `实付金额 × 比例` **向下取整到分**；实付低于接收方的 `min_amount` 时该接收方不参与；全部为 0 时不生成分账单。
  余额充值订单不分账。
- **分账单**：订单入账时生成，一笔订单至多一张（单号 `PS` + 平台订单号），`ps_delay_minutes` 后由任务发起。
  发起时向上游请求「分账并完结」，剩余资金随之解冻；**宁可少分不重复分**：结果未知时只查询、不重发。
- **请求号**：首次发起用分账单号；上游明确失败后人工重新发起时追加 `R<次数>`（详情里的 `request_no` 是当前这一次的请求号）；
  单独解冻用分账单号 + `F`；回退单号 `PR<平台订单号>N<序号>`。同一请求号重复提交由上游保证幂等。
- **三态**：上游明确受理并返回结果 → 按接收方逐个落定（部分成功时成功的计入 `amount`，失败接收方的预扣退回）；
  上游明确拒绝 → 分账失败（预扣保留，等人工重试或取消）；网络超时等结果未知 → 保持「处理中」，由任务用同一请求号查询收敛。
- **退款联动**（退款在调用上游退款之前先处理分账）：
  - 待分账 / 分账失败：按退款后的剩余金额等比调低各接收方金额（多预扣的退回）；全额退款时分账单取消；
  - 处理中：退款返回 409 / 1301，等分账有结果后再退；
  - 分账成功：先向上游回退超出「退款后应分金额」的部分（全额退款即全部回退），回退成功后再退款；
    回退处理中返回 409 / 1301；回退失败时，默认拦下退款返回 422 / 1302 并记风控事件 `ps_return_fail`，
    系统设置 `ps_refund_on_return_fail = 1` 时放行退款（同样记风控事件，分出的钱需人工追回）。
  - 退款成功后若发现已分金额仍超出应分金额（并发场景），记风控事件 `ps_over_share`，在本页「回退」处理（已登记补付的部分无法经上游回退，需线下追回）。
  - 顺序保证：退款先完成全部校验（状态、可退金额、余额）再动分账；待分账 / 分账失败的调低与退款扣款在同一事务里；
    分账成功时的回退在上游退款之前进行（同一订单的退款按订单串行，并发的第二笔返回 409「该订单有退款正在处理，请稍后再试」），
    若之后退款没有完成（含回退在退款放弃之后才成功），已回退给商户的部分按超出部分扣回、记为欠接收方（`items[].owed`），
    并记风控事件 `ps_return_fail`，提示人工补付；同一订单再次退款时，不再欠接收方的部分自动退回商户。
  - 退款失败（上游明确失败，或异常待人工后「确认失败」）时，在退回商户余额的同一事务里恢复本次退款对分账的改动：
    调低的接收方金额与预扣、全额退款取消的分账单在分账单仍为待分账 / 分账失败（或被本次退款取消）时原样恢复；
    分账单已在其间被发起或完结时，不再改分账单，只把应补的金额记为欠接收方（商户承担部分从商户余额扣回）并记风控事件 `ps_return_fail`，提示人工补付。
    管理员已取消的分账单不欠任何接收方，退款失败后不扣回。
    逐笔调整记录在 `ps_refund_adjusts`，回退单按 `ps_returns.refund_no` 归属到退款单，保证恢复只做一次。
- 账本自洽：所有余额变化都经资金明细记录；一张分账单的 `profit_share` 合计减去 `profit_share_return` 合计，等于「商户承担且已分出、未回退」的金额加上仍预扣的 `reserved` 与挂账的 `owed_merchant`（再加上已登记补付的部分）。

### 22.4 枚举（GET /profit-share/dict）

`GET /profit-share/dict`（`profitshare.view`）一次返回下列枚举，每项为 `[{"value": …, "label": "…"}]`：

| 键 | 取值 |
| --- | --- |
| `ps_status` 分账单状态 | 0 待分账、1 处理中、2 分账成功、3 分账失败、4 已取消、5 已回退 |
| `ps_item` 明细状态 | 0 待分账、1 成功、2 失败、3 已取消 |
| `ps_finish` 解冻状态 | 0 无需解冻、1 待解冻、2 已解冻、3 解冻失败（需人工「解冻」） |
| `ps_return` 回退单状态 | 0 处理中、1 成功、2 失败 |
| `ps_owner` 配置方 | 0 平台配置、1 商户配置 |
| `ps_bearer` 承担方 | 0 平台承担、1 商户承担 |
| `account_type` 账号类型 | `merchant` 微信商户号、`personal_openid` 微信个人(openid)、`alipay_userid` 支付宝用户号、`alipay_loginname` 支付宝登录账号 |
| `balance_biz` | `profit_share` 分账预扣、`profit_share_return` 分账退回 |
| `risk_kind` | `ps_return_fail`、`ps_over_share`、`ps_stuck` |
| `sub_status`、`sub_source` | 子通道状态与来源（见 22.1） |

### 22.5 可分账的通道

**GET /profit-share/channels**（`profitshare.view`）：插件支持分账的全部通道（不论开关是否打开），用于接收方表单的通道下拉。

```json
{"items": [{"id": 3, "name": "微信服务商", "plugin": "wxpay", "mode": 0, "mode_text": "平台代收", "status": 1,
  "pay_type_name": "wxpay", "pay_type_show_name": "微信支付", "profit_sharing": true, "max_rate": "30.00",
  "account_types": [{"value": "merchant", "label": "微信商户号"}, {"value": "personal_openid", "label": "微信个人(openid)"}]}]}
```

`max_rate` 是该通道一笔订单各接收方比例合计的上限（%，系统设置与上游限制的较小值）。

### 22.6 分账接收方

接收方挂在「通道 + 子通道」（即上游的收款主体）下：`sub_channel_id = 0` 表示用平台通道自身参数收款的订单，非 0 表示只对用该子通道收款的订单生效。
`merchant_id = 0` 表示该通道下全部商户（只能平台承担），非 0 表示只对该商户的订单生效。商户自己配置的接收方（`owner = 1`）也在这里列出，
恒为商户承担，且只在 `ps_merchant_receiver = 1` 时生效。

接收方项：

```json
{"id": 5, "channel_id": 3, "sub_channel_id": 0, "merchant_id": 0, "owner": 0, "bearer": 0,
 "account_type": "merchant", "account_mask": "190***0109", "name_mask": "示****司", "relation": "PARTNER",
 "rate_bp": "10.00", "min_amount": "1.00", "status": 1, "remark": "", "created_at": "…", "updated_at": "…", "deleted_at": null,
 "account_type_text": "微信商户号", "owner_text": "平台配置", "bearer_text": "平台承担", "status_text": "已启用",
 "channel_name": "微信服务商", "merchant_name": "全部商户"}
```

- `rate_bp`：比例（%，两位小数的字符串，`"10.00"` 即 10%）；`min_amount`：订单实付不低于该金额才参与（元，`"0.00"` 不限）。
- 账号与姓名加密存储，只给掩码；查看完整值走 `POST /profit-share/receivers/{id}/reveal`。

**GET /profit-share/receivers**：参数 `channel_id`、`sub_channel_id`、`merchant_id`、`owner`、`status`、`keyword`，分页，不含已删除的。

**GET /profit-share/receivers/{id}**：返回接收方项；不存在或已删除 404。

**POST /profit-share/receivers**（`profitshare.manage`）：

| 字段 | 说明 |
| --- | --- |
| `channel_id` | 必填；插件必须支持分账（否则 422） |
| `sub_channel_id` | 可选，0 表示平台通道自身；非 0 时必须属于该通道，且 `merchant_id` 必须是子通道的商户 |
| `merchant_id` | 0 全部商户；非 0 指定商户 |
| `account_type` | 必填，取值见 `GET /profit-share/channels` 的 `account_types` |
| `account` | 必填，接收方账号 |
| `name` | 接收方姓名 / 商户全称，最长 64 字：`merchant`（微信商户号）与 `alipay_loginname`（支付宝登录账号）必填，其它类型选填 |
| `bearer` | 0 平台承担（默认）、1 商户承担；`merchant_id = 0` 时只能是 0 |
| `relation` | 与分账方的关系（上游枚举值，如 `PARTNER`、`SUPPLIER`），可空 |
| `rate_bp` | 必填，0.01 ~ 100（%），并受下条限制 |
| `min_amount` | 元，默认 0 |
| `status` | 1 启用（默认）、0 停用 |
| `remark` | 最长 200 字 |

- 比例上限：启用状态的接收方保存前按**最坏情况**校验——同一通道、同一子通道下「全部商户」的比例合计加上任一商户的「指定商户」比例合计，
  不能超过 `max_rate`，否则 422（「同一笔订单命中的分账比例合计将达到 …」）。
- 保存前先向上游登记接收方（使用该通道 / 子通道的参数），上游拒绝或无响应时返回 422（`msg` 带原因）并不保存。
- 账号类型、账号、姓名、通道、子通道、适用商户创建后不可修改（`PUT` 时忽略），要改请删除后重建。

**PUT /profit-share/receivers/{id}**：可修改 `bearer`、`relation`、`rate_bp`、`min_amount`、`status`、`remark`（只改出现的字段），
`relation` 变化时重新向上游登记。只影响之后的新订单。

**DELETE /profit-share/receivers/{id}**：软删除，返回 `{"id": 5}`。没有未完结的分账明细、也没有其它接收方使用同一账号时，
顺带向上游解除登记（失败不影响删除）。

**POST /profit-share/receivers/{id}/reveal**：返回 `{"account": "1900000109", "name": "示例科技有限公司"}`，写审计。

新增、编辑接收方（决定分出去的钱打给谁）与查看完整账号需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）；删除不需要。

接收方的写接口按管理员限流 60 次 / 分钟。

### 22.7 分账单

分账单项：

```json
{"share_no": "PS2026010212345678", "trade_no": "2026010212345678", "merchant_id": 1000, "channel_id": 3, "sub_channel_id": 0,
 "channel_mode": 0, "order_amount": "100.00", "amount": "10.00", "reserved": "0.00", "returned": "0.00",
 "status": 2, "status_text": "分账成功", "attempt": 0, "request_no": "PS2026010212345678", "api_share_no": "30000000000000000001",
 "finish_status": 0, "finish_status_text": "无需解冻", "finish_attempts": 0, "err_msg": "", "operator": "",
 "due_at": "…", "submitted_at": "…", "checked_at": "…", "alarmed_at": null, "finished_at": "…", "created_at": "…", "updated_at": "…",
 "merchant_name": "shop@example.com", "channel_name": "微信服务商",
 "items": [{"id": 9, "share_no": "PS2026010212345678", "receiver_id": 5, "owner": 0, "bearer": 0, "account_type": "merchant",
   "account_mask": "190***0109", "name_mask": "示****司", "relation": "PARTNER", "rate_bp": "10.00",
   "amount": "10.00", "reserved": "0.00", "returned": "0.00", "in_return": "0.00", "status": 1, "err_msg": "",
   "account_type_text": "微信商户号", "owner_text": "平台配置", "bearer_text": "平台承担", "status_text": "成功"}],
 "returns": [{"return_no": "PR2026010212345678N1", "share_no": "PS2026010212345678", "item_id": 9, "trade_no": "2026010212345678",
   "merchant_id": 1000, "amount": "10.00", "status": 1, "status_text": "成功", "source": 0, "source_text": "退款联动",
   "api_return_no": "…", "err_msg": "", "operator": "", "alarmed_at": null, "created_at": "…", "finished_at": "…"}]}
```

- `order_amount`：订单实付；`amount`：应分（发起前）/ 实际分出（成功后）金额；`returned`：已回退金额。
- `reserved`：从商户余额预扣、尚未分出也未退回的金额（只有平台代收 + 商户承担时非 0）。
- `items[].in_return`：处理中的回退金额。
- `items[].owed`：退款没有完成时，已经回退或少分、仍欠接收方的金额（挂在分账待付，其中 `owed_merchant` 从商户余额扣出）。
  同一订单再次退款时按新的剩余金额自动退回商户；需要补给接收方时，线下付款后用 `resolve-owed` 登记，计入 `items[].resettled`。
  `items[].short`：因退款调低、退款失败后没法恢复的金额。升级前已挂账的欠付无法判断是否处理过，一律计入 `resettled`，请人工核对。
- `returns` 只在详情里出现（列表不带），`source`：0 退款联动、1 后台手动。

**GET /profit-share/orders**：参数 `merchant_id`、`channel_id`、`receiver_id`、`share_no`、`trade_no`、`status`、`finish_status`、
`from`、`to`；不带单号、商户、接收方时默认最近 30 天。分页（列表项带 `items`），并附带：

```json
{"summary": {"count": 12, "amount": "120.00", "success_count": 10, "success_amount": "100.00", "returned_amount": "5.00",
  "failed_count": 1, "pending_count": 1},
 "range": {"from": "…", "to": "…"}}
```

`pending_count` 是待分账 + 处理中的数量。

**GET /profit-share/orders/{share_no}**：分账单项（带 `returns`）；不存在 404。

人工操作（`profitshare.operate`，限流 60 次 / 分钟，请求体 `{}`，成功时返回最新的分账单项，无论成败都写审计）。
其中「立即发起」（`submit`）与「回退」（`return`）会让资金发生划转、「登记已补付」（`resolve-owed`）之后这笔钱不再退给商户，需要二次验证（宽限期档，见 1.9 节）；查询、取消、完结、同步回退结果不需要：

| 路由 | 说明 |
| --- | --- |
| `POST /profit-share/orders/{share_no}/submit` | 立即发起：待分账的不等延迟；分账失败的换一个请求号重新发起。处理中 409 / 1301（请用「查询」）；订单已冻结 422；其它状态 422。上游明确拒绝时返回 422 / 1104（`msg` 带上游原因）并把分账单记为失败 |
| `POST /profit-share/orders/{share_no}/query` | 查询处理中的分账单并收敛；其它状态直接返回当前详情 |
| `POST /profit-share/orders/{share_no}/cancel` | 取消待分账 / 分账失败的分账单：不再分账，退回预扣，随即尝试解冻上游冻结资金；其它状态 422 |
| `POST /profit-share/orders/{share_no}/return` | 把分账成功的分账单已分出的金额全部回退（每个接收方一张回退单）；回退全部成功后状态为已回退。其它状态 422；回退处理中 409 / 1301；回退失败 422 / 1302 |
| `POST /profit-share/orders/{share_no}/finish` | 解冻上游的剩余冻结资金：处理待解冻或解冻失败的；没有需要解冻的 422；结果未知 409 / 1301（任务会继续重试） |
| `POST /profit-share/orders/{share_no}/resolve-owed` | 登记「欠接收方的钱（各明细 `owed` 之和）已在系统外补付」：`owed` 转为 `resettled`，之后再退款不会退给商户。只登记、不付款；没有欠付时 422 |
| `POST /profit-share/returns/{return_no}/sync` | 用同一回退单号向上游再请求一次，收敛处理中的回退单；返回所属分账单项 |

### 22.8 订单与退款

- `GET /orders/{trade_no}` 的 `order.sub_channel_id` 为所用子通道；`order.ext` 里 `profit_sharing = true` 表示下单时命中了分账规则，
  `ps_rule` 是规则快照（`channel_id`、`sub_channel_id`、`items[{id, rate_bp, owner, bearer}]`）。
- `POST /orders/{trade_no}/refund` 可能返回 409 / 1301（分账或回退处理中）或 422 / 1302（回退失败），见 22.3「退款联动」。
  商户中心与商户 API 的退款同样受此约束。

### 22.9 审计动作

| 模块 | 动作 |
| --- | --- |
| 子通道 | `subchannel.create`、`subchannel.update`、`subchannel.status`、`subchannel.review`、`subchannel.delete`、`channel.features` |
| 分账 | `profitshare.receiver.create`、`profitshare.receiver.update`、`profitshare.receiver.delete`、`profitshare.receiver.reveal`、`profitshare.submit`、`profitshare.query`、`profitshare.cancel`、`profitshare.return`、`profitshare.finish`、`profitshare.return.sync`、`profitshare.resolve_owed` |
| 商户（`actor_type = 2`） | `merchant.subchannel.create`、`merchant.subchannel.update`、`merchant.subchannel.status`、`merchant.subchannel.delete`、`merchant.profitshare.receiver.create`、`merchant.profitshare.receiver.update`、`merchant.profitshare.receiver.delete` |

## 23. 账户与触达（扩展）

短信验证码、第三方快捷登录（微信 / 支付宝）、消息通知。迁移 `0005_messaging.sql`；服务在 `internal/sms`（服务商实现）、
`internal/service/smssend`、`internal/service/oauthlogin`、`internal/service/notice`。商户端的接口与流程见商户控制台文档第 14 节。
本节约定同第 1 节。

### 23.1 权限点、系统设置、定时任务

新增权限点（`GET /perms` 已包含，分组「消息」）：

| 权限点 | 说明 |
| --- | --- |
| `messaging.view` | 查看短信状态与发送记录、平台通知接收地址 / 订阅 / 模板、全部通知投递记录 |
| `messaging.edit` | 短信测试发送、管理平台通知接收地址与订阅、编辑消息模板、重发通知 |

第三方账号绑定的查看 / 解绑沿用商户的权限点（`merchant.view` / `merchant.edit`），见 23.4。

系统设置（`GET /settings` 里的分组「短信」「快捷登录」「消息通知」，以及「注册与登录」分组里的 `reg_mode`；保存走 `PUT /settings`。
标注「密文」的项加密存储，`GET /settings` 只回显遮挡值，保存时留空表示不修改——与其它密钥类设置相同）：

| 键 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `reg_mode` | 选择 | `email` | 注册方式：`email` 邮箱、`phone` 手机号、`both` 两者任选。手机号注册需要短信服务可用 |
| `sms_provider` | 选择 | `off` | 短信服务商：`off` 关闭、`aliyun` 阿里云、`tencent` 腾讯云、`smsbao` 短信宝 |
| `sms_key_id` | 字符串 | | 阿里云 AccessKey ID / 腾讯云 SecretId / 短信宝用户名 |
| `sms_key_secret` | 字符串（密文） | | 阿里云 AccessKey Secret / 腾讯云 SecretKey / 短信宝密码或 ApiKey |
| `sms_app_id` | 字符串 | | 仅腾讯云：短信应用 SdkAppId |
| `sms_region` | 字符串 | | 留空用默认（阿里云 `cn-hangzhou`、腾讯云 `ap-guangzhou`） |
| `sms_sign_name` | 字符串 | | 已审核通过的短信签名（不含【】） |
| `sms_tpl_code` | 字符串 | | 通用验证码模板：阿里云填模板 CODE（变量名 `code`），腾讯云填模板 ID（只含一个变量），短信宝填正文（`{code}` 表示验证码） |
| `sms_tpl_register` / `sms_tpl_login` / `sms_tpl_reset` / `sms_tpl_bind` | 字符串 | | 各场景的模板，留空用通用模板 |
| `sms_login_open` | 开关 | 关 | 允许短信验证码登录（只对已验证的手机号；开启二次验证的账号仍需动态码） |
| `sms_phone_daily_limit` | 整数 | 10 | 单个手机号每日（北京时间）短信上限 |
| `sms_ip_daily_limit` | 整数 | 20 | 单个 IP 每日短信上限 |
| `sms_daily_limit` | 整数 | 1000 | 全站每日短信上限，0 不限（防刷量造成损失） |
| `oauth_wechat_open` | 开关 | 关 | 开启微信快捷登录 |
| `oauth_wechat_account_id` | 整数 | 0 | 用于登录的服务号：`/wx-accounts` 里登记的公众号 ID（需启用，并在公众号后台把站点域名设为「网页授权域名」） |
| `oauth_alipay_open` | 开关 | 关 | 开启支付宝快捷登录 |
| `oauth_alipay_app_id` | 字符串 | | 支付宝开放平台应用 APPID（独立于支付通道） |
| `oauth_alipay_private_key` | 文本（密文） | | 应用私钥（RSA2） |
| `oauth_alipay_public_key` | 文本 | | 支付宝公钥（公钥模式），用于校验接口响应 |
| `oauth_alipay_gateway` | 字符串 | `https://openapi.alipay.com/gateway.do` | 网关地址 |
| `oauth_alipay_userinfo` | 开关 | 关 | 开启后授权范围为 `auth_user`（用户需手动确认）并取昵称；关闭为静默授权 `auth_base` |
| `oauth_unbound_mode` | 选择 | `bind` | 第三方账号未绑定时：`bind` 引导登录已有账号并绑定；`register` 还允许直接注册（仍要求「开放注册」，需要邀请码时要填邀请码） |
| `notice_open` | 开关 | 开 | 消息通知总开关；关闭后不采集事件、不投递 |
| `notice_merchant_kinds` | 字符串 | `email,wecom,dingtalk,telegram,webhook` | 商户可用的通知渠道（逗号分隔） |
| `notice_receiver_limit` | 整数 | 5 | 每个商户的接收地址上限（1～50） |
| `notice_keep_days` | 整数 | 30 | 通知投递记录、已处理事件与短信发送记录的保留天数（最少 7） |
| `notice_telegram_api_base` | 字符串 | | Telegram Bot API 地址，留空用官方地址；可填自建反向代理（生产环境仍受「禁止访问内网地址」限制） |

快捷登录的回调地址（填到公众号「网页授权域名」/ 支付宝应用「授权回调地址」）：
`{站点地址}merchant/api/auth/oauth/wechat/callback`、`{站点地址}merchant/api/auth/oauth/alipay/callback`。
站点地址取系统设置 `site_url`，未设置时取启动配置 `GOEPAY_SITE_URL`。
更换 `oauth_wechat_account_id`（换了公众号）或 `oauth_alipay_app_id` 后 openid / user_id 会变化，已有绑定无法再用于登录，商户需重新绑定。

定时任务（`GET /jobs`）：`notice_collect`（采集结算 / 退款 / 代付 / 实名 / 投诉 / 登录 / 域名审核 / 余额 / 待审核 / 通道失败等事件，1 分钟）、
`notice_deliver`（把事件按订阅生成投递并发送、重试，10 秒）、`messaging_clean`（清理过期的投递记录、已处理事件与短信记录，6 小时）。
订单支付成功事件在支付事务里直接写入（失败不影响支付），其余事件由 `notice_collect` 扫描业务表得到，一般 1～2 分钟内送达。

### 23.2 短信

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/messaging/sms/status` | `messaging.view` | 当前服务商与今日用量 |
| POST | `/messaging/sms/test` | `messaging.edit` | 测试发送（每管理员 5 次 / 分钟） |
| GET | `/messaging/sms/logs` | `messaging.view` | 发送记录 |

`GET /messaging/sms/status`：

```json
{"provider": "aliyun", "ready": true, "today_sent": 12, "daily_limit": 1000,
 "providers": [{"name": "aliyun", "title": "阿里云短信", "key_id_label": "AccessKey ID", "secret_label": "AccessKey Secret",
                "need_app_id": false, "region_note": "…", "template_note": "…"}]}
```

`ready`：服务商、账号、密钥、签名、模板都已填写，可以真正发出短信（商户端 `sms_ready` 同此值）。
`providers` 用来在设置页按所选服务商切换各栏的叫法与说明。未配置服务商时：生产环境商户端发送验证码返回 503；
其它环境验证码只写入服务端日志（便于本地开发），不调用任何服务商。

`POST /messaging/sms/test`：`{"phone": "13800000001", "scene": "register"}`（`scene` 可选：register / login / reset / bind，
决定使用哪个模板，默认 register），用验证码 `123456` 发一条短信。未配置服务商 422；**服务商拒绝时同样返回 200**，
`data` 为这次的发送记录（`status = 2`，`error` 为服务商给出的原因）。写审计 `sms.test`（目标为遮挡后的手机号）。

`GET /messaging/sms/logs`：分页；参数 `phone`（完整手机号精确匹配，库里只存散列与遮挡值）、`scene`（register / login / reset / bind / test）、
`status`（1 已发送 2 失败）、`merchant_id`、`created_from` / `created_to`（默认最近 30 天）。

```json
{"id": 9, "provider": "aliyun", "scene": "login", "phone_mask": "138****0001", "template_id": "SMS_000000001",
 "merchant_id": 1000, "status": 1, "error": "", "request_id": "…", "ip": "203.0.113.10", "created_at": "…"}
```

记录不含验证码。登录 / 找回密码场景下号码没有对应的已验证账号时不发短信、也不记录（防枚举），但同样受频控限制；
这两个场景的短信在后台发送，发送失败只体现在这里的记录（`status = 2`），商户端不报错。

### 23.3 消息通知

商户在商户端管理自己的接收地址与订阅；后台管理的是**平台级**的接收地址与订阅（`merchant_id = 0`，用于平台事件）、
全部事件的消息模板，以及全平台的投递记录。

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/messaging/notice/config` | `messaging.view` | 渠道与事件定义 |
| GET | `/messaging/notice/receivers` | `messaging.view` | 平台接收地址 |
| POST | `/messaging/notice/receivers` | `messaging.edit` | 添加平台接收地址 |
| PUT | `/messaging/notice/receivers/{id}` | `messaging.edit` | 修改 |
| DELETE | `/messaging/notice/receivers/{id}` | `messaging.edit` | 删除 |
| POST | `/messaging/notice/receivers/{id}/test` | `messaging.edit` | 测试发送（每管理员 20 次 / 分钟） |
| GET | `/messaging/notice/subscriptions` | `messaging.view` | 平台订阅 |
| PUT | `/messaging/notice/subscriptions/{event}` | `messaging.edit` | 保存平台订阅 |
| GET | `/messaging/notice/templates` | `messaging.view` | 全部消息模板 |
| PUT | `/messaging/notice/templates/{event}` | `messaging.edit` | 保存自定义模板 |
| DELETE | `/messaging/notice/templates/{event}` | `messaging.edit` | 恢复内置模板 |
| POST | `/messaging/notice/templates/{event}/preview` | `messaging.edit` | 用示例数据预览 |
| GET | `/messaging/notice/deliveries` | `messaging.view` | 全部投递记录 |
| POST | `/messaging/notice/deliveries/{id}/resend` | `messaging.edit` | 重发（每管理员 60 次 / 分钟） |

`GET /messaging/notice/config`：`{open, kinds, merchant_kinds, events, max_attempts}`。`kinds` 是全部 5 种渠道（平台接收地址不受
`notice_merchant_kinds` 限制），`merchant_kinds` 是商户可用的渠道，`events` 是全部事件定义（商户事件 + 平台事件，结构同商户端
`GET /notice/config`：`key`、`title`、`scope`（merchant / platform）、`note`、`vars`、`params`、`default_title`、`default_content`）。

**接收地址、订阅、测试、投递记录**的请求与响应结构与商户端完全相同（商户控制台文档 14.7），只是作用于平台。
接收地址的密钥类字段只回显遮挡后的 `hint`，修改时 `email`、`url`、`key`、`secret`、`token` 留空表示沿用原值。
企业微信 / 钉钉只保存机器人的 key / access_token，请求固定发往官方地址；通用 Webhook 地址在生产环境不能指向内网或保留地址
（`GOEPAY_ALLOW_PRIVATE_NOTIFY` 与商户异步通知共用）。平台订阅只能选择平台事件：

| key | 事件 | 参数 | 说明 |
| --- | --- | --- | --- |
| `admin_big_order` | 大额订单 | `min_amount`（金额，必填） | 支付成功、金额不低于门槛的订单，随支付事务写入 |
| `admin_channel_fail` | 通道连续失败 | `count`（5～500，默认 20） | 启用中的通道最近连续 N 笔订单（不含 10 分钟内的新订单）都没有支付成功；同一通道 6 小时内只提醒一次 |
| `admin_pending` | 待审核事项 | — | 新增的待审核商户、授权域名、结算申请、实名申请（按每轮采集合并成一条） |
| `admin_complaint` | 新投诉（全平台） | — | |
| `admin_security` | 安全告警 | — | 管理员设置 / 更换商户 RSA 公钥、开启商户代付（含新建时开启）；管理员或商户账号登录累计失败 20 次被锁定 15 分钟；动态验证码连续错 5 次被锁定。变量 `action`、`target`、`operator`、`ip`、`detail` |

**消息模板**：`GET /messaging/notice/templates` → `{"items": [TemplateView]}`：

```json
{"event": "order_paid", "event_title": "订单支付成功", "scope": "merchant", "title": "收到一笔 {amount} 元的付款", "content": "…",
 "custom": false, "default_title": "…", "default_content": "…", "vars": [{"name": "amount", "title": "订单金额"}], "updated_at": null}
```

- `PUT /messaging/notice/templates/{event}`：`{"title": "…", "content": "…"}`。模板里只能用 `{变量名}` 引用该事件 `vars` 里的变量
  与公共变量 `site_name`、`event_title`、`merchant_id`、`time`，出现其它 `{…}` 返回 400（提示不可用的变量名）；标题 1～100 字、正文 1～2000 字。
  只做白名单变量替换，没有表达式与条件。审计 `notice.template`（`detail.op = save`）。
- `DELETE /messaging/notice/templates/{event}`：恢复内置模板。审计 `notice.template`（`detail.op = reset`）。
- `POST /messaging/notice/templates/{event}/preview`：`{"title": "…", "content": "…"}`（都可省略，省略时预览当前生效的模板），
  返回 `{"title": "…", "content": "…"}`，变量用示例值（形如 `〔订单金额〕`）替换。
- 模板修改后从下一轮分发（约 10 秒）起生效，只影响之后生成的投递；已生成的投递（含重发）保持原文。
- 企业微信、钉钉按 Markdown 渲染：模板本身的 Markdown 语法照常生效，但**变量值**（商品名、商户填写的内容等）里的
  `\`、`` ` ``、`*`、`_`、`[`、`]`、`(`、`)`、`#`、`>`、`!`、`~`、`|`、`<` 会被转义、换行与制表符替换为空格，防止注入链接、标题或伪造多行内容；邮件、Telegram、通用 Webhook 不受影响。

`GET /messaging/notice/deliveries`：分页；参数 `merchant_id`（不传为全部，`0` 为平台级）、`event`、`kind`、`status`（0 投递中 1 成功 2 已放弃）、
`receiver_id`、`created_from` / `created_to`（默认最近 30 天）。条目在商户端结构之外另有 `event_id`（0 表示测试发送）、`merchant_id`、
`payload`（事件数据）；`next_at` 始终输出。`POST /messaging/notice/deliveries/{id}/resend`：把已结束的投递重新排队；投递中或测试记录 404。
审计 `notice.resend`。

投递规则：每个接收地址每个事件一条投递；失败后按 1 分钟、5 分钟、15 分钟、1 小时、3 小时重试，共 `max_attempts`（6）次后放弃；
接收地址被删除或停用时直接放弃。错误原因只记录可读的摘要，不含地址、Token 与签名。

### 23.4 第三方账号绑定

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/merchants/{id}/identities` | `merchant.view` | 商户已绑定的外部身份 |
| DELETE | `/merchants/{id}/identities/{provider}` | `merchant.edit` | 解绑（每管理员 30 次 / 分钟） |

`GET /merchants/{id}/identities`（含已通过短信验证的手机号）：

```json
{"items": [
  {"provider": "wechat", "app_id": "wx0000000000000001", "nickname": "", "account": "", "created_at": "2026-01-01T10:00:00+08:00"},
  {"provider": "phone", "app_id": "", "nickname": "", "account": "138****0001", "created_at": "2026-01-01T10:00:00+08:00"}
]}
```

| 字段 | 说明 |
| --- | --- |
| `provider` | `wechat` / `alipay` / `phone`（已验证的手机号） |
| `app_id` | 取得该身份的应用（公众号 appid / 支付宝 APPID）；phone 为空 |
| `nickname` | 昵称（支付宝开启取昵称时才有） |
| `account` | phone 时为遮挡后的手机号；其它为空。openid / user_id 不输出 |

商户不存在 404。`DELETE /merchants/{id}/identities/{provider}`：`provider` 只能是 `wechat` / `alipay`（手机号的验证状态随商户手机号变化，
不经此接口处理）。成功 `data = null`，写审计 `merchant.oauth.admin_unbind`（目标为商户 ID）。未绑定或不支持的 provider 404。

后台在商户编辑里修改商户手机号后，该号码为未验证状态（不能用于短信登录 / 找回密码），直到商户在商户端重新验证。

### 23.5 审计动作

| 模块 | 动作 |
| --- | --- |
| 后台 | `sms.test`、`notice.receiver`（`detail.op` = create / update / delete）、`notice.subscription`、`notice.template`（`detail.op` = save / reset）、`notice.resend`、`merchant.oauth.admin_unbind` |
| 商户（`actor_type = 2`） | `merchant.phone.change`、`merchant.oauth.bind`、`merchant.oauth.unbind`、`merchant.notice.receiver`、`merchant.notice.subscription`；`login` 的 `detail.method` 新增 `sms`、`wechat`、`alipay` |

### 23.6 路由

共 19 条：`GET /messaging/sms/status`、`POST /messaging/sms/test`、`GET /messaging/sms/logs`、`GET /messaging/notice/config`、
`GET /messaging/notice/receivers`、`POST /messaging/notice/receivers`、`PUT /messaging/notice/receivers/{id}`、`DELETE /messaging/notice/receivers/{id}`、
`POST /messaging/notice/receivers/{id}/test`、`GET /messaging/notice/subscriptions`、`PUT /messaging/notice/subscriptions/{event}`、
`GET /messaging/notice/templates`、`PUT /messaging/notice/templates/{event}`、`DELETE /messaging/notice/templates/{event}`、
`POST /messaging/notice/templates/{event}/preview`、`GET /messaging/notice/deliveries`、`POST /messaging/notice/deliveries/{id}/resend`、
`GET /merchants/{id}/identities`、`DELETE /merchants/{id}/identities/{provider}`。

## 24. 财务总账（扩展）

复式账本的查询与对账（设计与科目表、分录表见 [architecture.md 3.1](architecture.md#31-复式账本)）。迁移 `0007_ledger_journal.sql`，服务在 `internal/service/ledger`。
本节只读账本，不改任何余额；账本由各业务在资金事务内自动记账，没有手工记账接口。

### 24.1 权限点、定时任务、通知

- 权限点 `ledger.view`（分组「财务」）：查看科目余额表、记账凭证、对账记录，导出 CSV。
- 「立即对账」「重新日结」另需 `system.config`。
- 定时任务：`ledger_rollup`（日结，每 10 分钟检查一次，业务日结束 10 分钟后汇总前一日）、`ledger_verify`（对账，每天一次；不通过时任务记为失败）。
- 平台通知事件 `admin_ledger`「账本对账异常」（变量 `check_id`、`count`、`summary`），在「消息通知」里订阅。

### 24.2 GET /ledger/accounts —— 科目余额表

参数：`from`、`to`（业务日 `YYYY-MM-DD`，闭区间，默认本月 1 日到今天）、`merchant_id`（只看该商户的明细科目）。

不指定商户时，各商户的明细科目按种类汇总成一行（`M:*:AVAIL` 可用余额、`M:*:DEPOSIT` 保证金、`M:*:FROZEN` 冻结订单款），`accounts` 为汇总的科目数；
余额按科目逐个计算后再汇总，欠款商户（可用余额在借方）不会与其它商户相互抵消。

```json
{
  "from": "2026-03-01", "to": "2026-03-31", "merchant_id": 0,
  "rolled_through": "2026-03-30",
  "rows": [
    {"code": "CH:3:CLEARING", "name": "通道「示例通道」待清算", "type": 1, "type_name": "资产", "accounts": 1,
     "open_debit": "1000.00", "open_credit": "0.00", "period_debit": "5000.00", "period_credit": "1200.00",
     "close_debit": "4800.00", "close_credit": "0.00"}
  ],
  "total": {"code": "", "name": "合计", "open_debit": "…", "open_credit": "…", "…": "…"},
  "balanced": true
}
```

`type`：1 资产、2 负债、3 权益、4 收入、5 费用。`balanced` 为期初、本期、期末三组借贷合计都相等。`rolled_through` 是已日结到的业务日。

`GET /ledger/accounts/export`：同样的参数，导出 CSV（末行为合计）。

### 24.3 GET /ledger/entries —— 记账凭证

参数：`from`、`to`（默认最近 7 天，跨度不超过 366 天）、`biz_type`、`biz_no`（业务单号：订单号、退款单号、结算单 ID、代付单号、转账单号……给出时不限日期）、
`merchant_id`、`account`（科目代码，只看涉及该科目的凭证），以及分页参数。

```json
{
  "items": [
    {"id": 1024, "entry_no": "J20260315000000001024", "day": "2026-03-15", "biz_type": "order_income", "biz_name": "订单收入",
     "biz_no": "2026031512000012345", "merchant_id": 1000, "amount": "100.00", "memo": "订单收入",
     "reversal_of": null, "created_at": "2026-03-15T12:00:01+08:00"}
  ],
  "total": 1, "page": 1, "page_size": 20, "from": "2026-03-09", "to": "2026-03-15"
}
```

`GET /ledger/entries/{key}`：凭证详情，`key` 为凭证 ID 或凭证号；比列表多 `lines`（`account_code`、`account_name`、`account_type`、`debit`、`credit`）。
冲销凭证的 `reversal_of` 指向被冲销的凭证 ID。

`GET /ledger/entries/export`：同列表参数，导出 CSV，每行一条分录，最多 50000 张凭证。

### 24.4 对账与日结

`GET /ledger/checks`：对账记录（分页，最新在前），附带 `rollups`（最近 7 个已日结的业务日：`day`、`entries`、`debit`、`credit`、`rolled_at`）。每条记录：

| 字段 | 说明 |
| --- | --- |
| `trigger` / `operator` | `job`（定时任务）/ `admin`（后台手动，`operator` 为管理员用户名） |
| `ok` | 是否通过（只有提示类问题时也算通过） |
| `total_debit` / `total_credit` | 全部分录借方 / 贷方合计 |
| `entries` / `merchants` | 本次检查的新凭证数 / 商户数 |
| `last_entry_id` / `last_record_id` | 本次检查到的最后一张凭证 / 最后一条余额流水（下次从这里增量检查） |
| `problems` | 问题列表：`kind`（`global` 全局不平、`entry` 凭证不平衡、`account` 科目与业务表不一致、`record` 余额流水不衔接、`rollup` 日结与分录不一致、`suspense` 待查明款项有余额、`warn` 提示）、`merchant_id`、`account`、`entry_id`、`msg` |
| `duration_ms` | 耗时 |

`POST /ledger/checks`：立即对账，同步执行，返回本次记录（限 6 次 / 分钟）。

`POST /ledger/rollup` `{"from": "2026-03-01", "to": "2026-03-10"}`：重新日结一段**已经结束**的业务日（最晚昨天）；必须与已日结的日期连续
（`from` 不晚于已日结到的那天的次日；从未日结过时须从第一张凭证的业务日开始），返回 `{from, to, days, entries}`（限 6 次 / 分钟）。

### 24.5 审计动作与路由

审计动作：`ledger.export`（`target` = `accounts` / `entries`，`detail` 为筛选条件）、`ledger.reconcile`（`detail.ok`、`detail.problems`）、`ledger.rollup`（`detail.from`、`detail.to`、`detail.days`）。

共 8 条：`GET /ledger/accounts`、`GET /ledger/accounts/export`、`GET /ledger/entries`、`GET /ledger/entries/export`、`GET /ledger/entries/{key}`、
`GET /ledger/checks`、`POST /ledger/checks`、`POST /ledger/rollup`。

## 25. 商户进件（扩展）

进件渠道配置、代商户填写与提交进件、进度查询、手工改状态、商户管控记录。迁移 `0008_applyments.sql`，服务在 `internal/service/applyment`，
进件插件在 `internal/applyment/*`（设计见 [architecture.md](architecture.md) 「商户进件」）。状态、表单 schema、材料上传与
`applyment` 字段与商户端相同，见 [CONSOLE_API_MERCHANT.md 第 17 节](CONSOLE_API_MERCHANT.md#17-商户进件)；后台额外输出 `merchant_name`、`remark`。

### 25.1 权限点、定时任务

| 权限点 | 分组 | 说明 |
| --- | --- | --- |
| `applyment.view` | 进件 | 查看进件渠道、进件申请与材料、商户管控记录 |
| `applyment.operate` | 进件 | 进件渠道配置、代填 / 提交 / 查询 / 改状态 / 删除进件、开关支付、处理管控记录 |

定时任务 `applyment_refresh`「进件进度刷新」（默认每 10 分钟）：查询审核中 / 待验证 / 待签约以及提交结果未知的申请；
2 分钟内刚更新的跳过，同一张申请两次自动查询至少间隔 9 分钟，每轮最多 200 张。

公开回调 `GET|POST /applyment/notify/{apply_channel_id}`（不在 `/admin/api` 下）：上游的商户违规通知、支付宝授权回跳等，
真实性由插件验签 / 校验 state，按 IP 与支付回调共用限速。

支付宝授权链接里的 `state` 由登录后的操作（提交、「重新获取授权链接」「重新授权」）签发：30 分钟有效、只能用一次，重新获取后旧链接作废。
申请已完成时，只有用「重新授权」得到的链接才会被接受；授权的支付宝账号（`user_id`）与原来不同时一律拒绝，换账号需要新建申请。
成功与拒绝都写审计 `applyment.authorized` / `applyment.authorize_rejected`。

### 25.2 进件插件与进件渠道

内置插件：

| 插件 | 说明 | 关联通道插件 |
| --- | --- | --- |
| `wxpay_sp` | 微信支付特约商户进件（APIv3 applyment4sub），个体工商户 / 企业 | `wxpayn`（服务商模式） |
| `alipay_auth` | 支付宝第三方应用授权 | `alipay` |
| `mock` | 测试进件（仅开启测试通道时注册） | `mock` |

- `GET /applyment-plugins`：`{items: [{name, title, channel_plugins, inputs, mch_types, note}]}`。
- `GET /apply-channels`：`{items: [ApplyChannel]}`（不分页）；ApplyChannel 为
  `{id, plugin, plugin_title, channel_id, channel_name, name, description, price, sort, group_ids, status, created_at, updated_at}`。
- `GET /apply-channels/{id}`：`{apply_channel, inputs, config, config_masked, config_set, config_error?, actions, notify_url, plugin_ok, mch_types}`，
  密钥项只给掩码。`notify_url` 需登记到上游（如支付宝应用的授权回调地址）。
- `POST /apply-channels` `{plugin, channel_id, name, description, price, sort, group_ids, status, config}`：关联通道的插件必须是该进件插件支持的，且为「商户直清」模式（否则 422；提交进件、创建与启用子通道时会再查一次）；
  `group_ids` 为空表示所有商户组可见。`PUT /apply-channels/{id}`：同上（`plugin` 不可改），未出现的字段不修改，密钥项留空或原样提交掩码 = 不修改。
- `POST /apply-channels/{id}/status` `{enabled}`；`DELETE /apply-channels/{id}`：已有进件申请的不能删除（422）。
- 进件渠道的新增、编辑、启停、删除需要二次验证（宽限期档，见 [1.9 节](#19-敏感操作二次验证)）。编辑时与支付通道适用同一条规则：
  地址、验签公钥这类「信任类输入」（如 `alipay_auth` 的 `auth_url`）发生变化时，已保存的密钥项必须在同一次请求里重新填写，否则 400。
- `POST /apply-channels/{id}/action` `{action}`：渠道级插件操作（`wxpay_sp` 的 `violation_notify` 登记违规通知地址，要求站点地址为 https），返回 `{msg}`。

### 25.3 进件申请

- 表单辅助接口与商户端相同：`GET /applyments/form`、`/applyments/banks`、`/applyments/branches`、`/applyments/regions`、
  `GET /applyments/files/{id}`（可读取任意商户的材料，每次读取写审计）；`POST /applyments/upload` 另需 `merchant_id` 字段。
- `GET /applyments?merchant_id=&apply_channel_id=&status=&keyword=&page=&page_size=`：分页 + `status_counts`。
- `GET /applyments/{id}`：`{applyment, form, info, operations, form_error?}`，敏感字段为掩码。签约 / 授权链接（`sign_url`、`ext` 里的验证链接）只在等待签约时返回；
  没有 `applyment.operate` 权限的管理员看不到链接与操作按钮（列表同理）。
- `POST /applyments` `{apply_channel_id, merchant_id, mch_type, info, submit}`：代商户填写（不受渠道启用状态与商户组限制）；
  `PUT /applyments/{id}`、`POST /applyments/{id}/submit`、`/query`、`/op`、`/pay-status` 与商户端相同（进件费同样从商户余额扣除），
  只是二次验证用 `admin_password` / `admin_totp`（见 1.9 节），不用 `password`。更换商户、手工改状态同样需要二次验证。
- `DELETE /applyments/{id}`：任意状态可删除（已关联的子通道保留，需要时在子通道页面处理）。
- `PUT /applyments/{id}/remark` `{remark}`；`PUT /applyments/{id}/merchant` `{merchant_id}`：更换所属商户（已关联子通道的不能更换，材料随之转移）。
- `PUT /applyments/{id}/status` `{status, reason?}`：手工改状态。改为 4（已完成）时按上游返回的子商户参数自动创建子通道（没有参数时在
  `ext.sub_channel_error` 说明原因），从冻结 / 取消恢复时重新启用子通道；改为 6 / 7 时停用子通道。提交结果未知（`submitting`）时不能修改。

### 25.4 商户管控记录

- `GET /mch-risks?merchant_id=&channel_id=&status=&keyword=&page=&page_size=`：`channel_id` 为进件渠道 ID；
  每条另带 `channel_name`、`merchant_name`（按子商户号匹配，未匹配为空）、`status_text`。原始通知加密保存，不输出。
- `POST /mch-risks/{id}/status` `{status}`：0 处理中 / 1 已解除。

### 25.5 审计动作与路由

审计动作（只记录动作、ID 与状态，不记录表单内容、文件名与密钥）：`applyment.channel_create`、`applyment.channel_update`（`secrets_changed` 只列字段名）、
`applyment.channel_status`、`applyment.channel_action`、`applyment.channel_delete`、`applyment.create`、`applyment.update`、`applyment.submit`、
`applyment.query`、`applyment.op`、`applyment.pay_status`、`applyment.delete`、`applyment.remark`、`applyment.merchant`、`applyment.status`、
`applyment.upload`、`applyment.file_view`、`applyment.risk_status`；授权回调（操作人为系统，`detail.issued_by` 是签发链接的人）：`applyment.authorized`、`applyment.authorize_rejected`。

共 28 条。`applyment.view`：`GET /applyment-plugins`、`GET /apply-channels`、`GET /apply-channels/{id}`、`GET /applyments`、
`GET /applyments/form`、`GET /applyments/banks`、`GET /applyments/branches`、`GET /applyments/regions`、`GET /applyments/{id}`、
`GET /applyments/files/{id}`、`GET /mch-risks`。`applyment.operate`（每分钟 120 次，上传另限 60 次）：`POST /apply-channels`、
`PUT /apply-channels/{id}`、`POST /apply-channels/{id}/status`、`POST /apply-channels/{id}/action`、`DELETE /apply-channels/{id}`、
`POST /applyments`、`POST /applyments/upload`、`PUT /applyments/{id}`、`POST /applyments/{id}/submit`、`POST /applyments/{id}/query`、
`POST /applyments/{id}/op`、`POST /applyments/{id}/pay-status`、`DELETE /applyments/{id}`、`PUT /applyments/{id}/remark`、
`PUT /applyments/{id}/merchant`、`PUT /applyments/{id}/status`、`POST /mch-risks/{id}/status`。
