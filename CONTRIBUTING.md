# 参与贡献

感谢你愿意改进 GoePay。本文说明怎样搭建开发环境、代码与测试的要求，以及提交 Pull Request 的流程。参与社区请遵守 [行为准则](CODE_OF_CONDUCT.md)；安全问题请按 [SECURITY.md](SECURITY.md) 私下报告，不要开公开 Issue。

## 开始之前

- 修 bug、补文档、补测试：直接提 PR 即可。
- 新功能、较大的重构、数据库结构变更、新增依赖：请先开一个 Issue 说明动机与方案，避免做了无法合并的工作。
- 新的支付通道：先读 [通道插件开发指南](docs/plugin-development.md)，它包含接口约定、安全红线和 PR 检查清单。
- 架构与关键流程见 [docs/architecture.md](docs/architecture.md)。

## 开发环境

| 工具 | 版本 |
| --- | --- |
| Go | 见 `go.mod` 的 `go` 指令 |
| Docker + Compose v2 | 用于本地 PostgreSQL 与 Redis |
| Node.js、pnpm | Node.js 22.12+；pnpm 版本见 `web/package.json` 的 `packageManager`（只改后端时可以不装） |

```sh
make dev-up                     # 启动本地 PostgreSQL（127.0.0.1:5546）与 Redis（127.0.0.1:6391），仅绑定本机
cp .env.example .env            # 本地开发配置（默认 GOEPAY_ENV=dev、http 本机地址）；.env 已被 .gitignore 忽略
sed -i "s|^GOEPAY_MASTER_KEY=.*|$(go run ./cmd/goepay keygen 2>/dev/null)|" .env
make migrate
go run ./cmd/goepay admin create --username admin --super
make run                        # http://127.0.0.1:8190/
```

本地开发可以在 `.env` 里设置 `GOEPAY_ENABLE_MOCK_CHANNEL=true`（注册 `mock` 测试通道，无需真实付款）和 `GOEPAY_ALLOW_PRIVATE_NOTIFY=true`（允许回调本机地址）。这两项在 `GOEPAY_ENV=prod` 下会被拒绝。

### make 目标

| 目标 | 作用 |
| --- | --- |
| `make help` | 列出全部目标 |
| `make build` | 编译单一二进制到 `bin/goepay` |
| `make test` | 运行全部 Go 测试 |
| `make test-race` | 带竞态检测运行全部测试 |
| `make lint` | `gofmt` 检查 + `go vet` |
| `make fmt` | 格式化 Go 代码 |
| `make migrate` | 执行数据库迁移 |
| `make run` | 本地启动 HTTP 服务 + 后台任务 |
| `make worker` | 单独启动后台任务进程 |
| `make dev-up` / `make dev-down` | 启动 / 停止本地依赖（停止时保留数据卷） |
| `make tidy` | 整理 `go.mod` |

### 前端

```sh
cd web
pnpm install
pnpm dev:admin        # 管理后台开发服务器（127.0.0.1:8196），/admin/api 代理到 127.0.0.1:8190
pnpm dev:merchant     # 商户中心开发服务器（127.0.0.1:8197）
pnpm mock:admin       # 不需要后端：由内置 mock 数据应答
pnpm typecheck && pnpm lint && pnpm build
```

`pnpm build` 的产物输出到 `internal/webui/dist/`，由 Go 程序在编译时内嵌。

### SDK

```sh
(cd sdk/go && go vet ./... && go test ./...)
(cd sdk/python && python -m unittest discover -s tests -t .)    # 需要 cryptography
(cd sdk/node && node --test)
(cd sdk/php && php tests/run.php)                              # 需要 openssl、curl 扩展
```

四种 SDK 共用 `sdk/testdata/vectors.json` 中的签名测试向量（由 `node sdk/testdata/generate.mjs` 生成）。修改签名相关逻辑时，四种 SDK 要一起更新。

## 代码规范

**分层与职责**

- 依赖只能自上而下：`api/*`（HTTP 适配）→ `service/*`（业务规则与事务）→ `store`（SQL）/ `channel`（上游）/ `cache`。handler 里不写 SQL 与业务规则；`store` 里不写业务规则；通道插件不访问数据库。
- 事务用 `db.InTx`；`context.Context` 贯穿所有 IO。

**资金**

- 金额用 `money.Amount`（分）、费率用 `money.BP`（万分比），**禁止浮点数**；对外 JSON 用元字符串与百分比字符串。
- 商户余额**只能**经 `ledger.Change` 变更。
- 资金类操作必须幂等（唯一约束 + 条件更新 / 行锁），并在事务内完成。
- 调用上游的退款、代付、分账遵守三态约定：明确结果按结果处理；请求未发出视为失败；**结果未知时保持处理中**，交给查询任务收敛，不能判失败。

**错误、日志与密钥**

- 可展示给用户的错误用 `*model.BizError`；内部错误用 `%w` 包装，不向外泄露细节；不用 `panic` 处理业务错误。
- 日志使用 `log/slog`，**不得**输出密钥、签名串、完整证书、带密钥的 URL 或完整的回调报文中的敏感字段。
- 敏感字段（商户密钥、通道参数、TOTP 密钥等）在 service 层加密后落库，model 中对应字段标记 `json:"-"`。
- 权限、停用、口令变更后吊销会话；敏感操作写审计日志。

**数据库**

- schema 变更只新增 `migrations/000N_<主题>.sql`，**不修改已有迁移**；新增表同时提供 `store` 文件与 `model` 结构。
- 列表查询要命中索引并带分页上限；业务日一律按 Asia/Shanghai 计算（`model.DateOf`）。

**风格**

- `gofmt`、`go vet` 必须干净（`make lint`）；前端通过 `pnpm typecheck` 与 `pnpm lint`。
- 注释与用户可见文案用中文，标识符用英文。
- 依赖从严：能用标准库就不引入第三方库；新增依赖请在 PR 里说明理由。

**开源红线**

- 代码、注释、测试、文档、截图里不得出现真实的域名、IP、商户号、订单号、手机号、邮箱、密钥或证书。示例域名用 `example.com` 及其子域名，示例 IP 用文档专用网段（`192.0.2.0/24`、`198.51.100.0/24`、`203.0.113.0/24`）。
- 测试用的密钥在测试中现场生成；确需固定的测试向量必须注明「仅供测试」。
- 文档、模板、图片须为原创，不要从其它项目复制文字或素材。

## 测试要求

- 每个包都要有单元测试；修 bug 时先补一个能复现它的测试。
- **资金相关的改动（账本、入账、退款、结算、代付、站内转账、分账、保证金等）必须包含并发测试与幂等测试**：例如同一笔支付通知并发到达只入账一次、同一退款单号并发提交只扣一次款、并发操作后余额与流水总和一致。
- 需要数据库的测试使用 `testutil.NewDB(t)`：每个测试一个独立的 PostgreSQL schema，结束后删除；需要 Redis 的测试使用 miniredis。测试必须可以并行运行，不得依赖共享数据库里已有的数据。
- 使用 `testutil` 的测试写成外部测试包（`package xxx_test`），否则会产生导入环。
- 默认连接 `deploy/docker-compose.dev.yml` 的开发库；可以用 `GOEPAY_TEST_DATABASE_URL` 指向其它数据库。**数据库不可达时依赖它的测试会被跳过**——提交前请确认数据库可用、测试真的运行了。
- 通道插件用 `httptest` 搭建「假上游」，独立验证请求签名并对应答签名，不得访问真实服务商。
- 提交前至少运行：

  ```sh
  make lint
  go test -race -count=1 ./...
  ```

  改了前端再运行 `pnpm typecheck && pnpm lint && pnpm build`；改了 SDK 运行对应 SDK 的测试。CI 会在 PostgreSQL 与 Redis 服务容器上运行同样的检查，另外还会构建 Docker 镜像并做启动冒烟测试。

## 提交与 Pull Request

**提交信息**采用 [Conventional Commits](https://www.conventionalcommits.org/) 风格，描述可以用中文或英文：

```
<类型>(<范围>): <简述>

<可选的正文：为什么这样改、有什么影响>
```

- 类型：`feat`、`fix`、`docs`、`test`、`refactor`、`perf`、`build`、`ci`、`chore`。
- 范围用包或领域名，例如 `trade`、`ledger`、`channel/alipay`、`web/admin`、`sdk/php`、`deploy`。
- 示例：`fix(trade): 退款查询超时时保持处理中而不是判失败`。
- 不兼容的变更在正文中以 `BREAKING CHANGE:` 开头说明。

**Pull Request**

1. 从最新的 `main` 拉分支，一个 PR 只做一件事。
2. 按 [PR 模板](.github/pull_request_template.md) 填写：动机、改动内容、测试方式；涉及资金或安全的改动要说明幂等与并发是怎样保证的。
3. 新增或修改的上游接口，在 PR 描述里写明哪些**只经过模拟测试、未在真实环境验证**。
4. 用户可见的变化请同步更新文档（`docs/`、README）和 [CHANGELOG.md](CHANGELOG.md) 的 Unreleased 部分。
5. CI 全部通过后由维护者评审合并。

提交到本仓库的贡献，按 [Apache License 2.0](LICENSE) 第 5 条以相同许可证授权。
