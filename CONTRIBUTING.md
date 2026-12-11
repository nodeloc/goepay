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
| `make web-test` | 运行前端单元测试（vitest） |
| `make licenses` | 重新生成 `THIRD_PARTY_LICENSES.md`（新增 / 升级 Go 或前端运行时依赖后运行并提交） |

### 前端

```sh
cd web
pnpm install
pnpm dev:admin        # 管理后台开发服务器（127.0.0.1:8196），/admin/api 代理到 127.0.0.1:8190
pnpm dev:merchant     # 商户中心开发服务器（127.0.0.1:8197）
pnpm mock:admin       # 不需要后端：由内置 mock 数据应答
pnpm typecheck && pnpm lint && pnpm test && pnpm build
```

`pnpm build` 的产物输出到 `internal/webui/dist/`，由 Go 程序在编译时内嵌。

前端单元测试用 [Vitest](https://vitest.dev/)（`pnpm test`，配置见 `web/vitest.config.ts`）：测试文件与被测代码放在一起，命名为 `*.test.ts`，目前覆盖 `@goepay/ui` 的金额格式化、脱敏和商户中心的金额输入校验等纯函数。改动金额解析 / 格式化这类逻辑时请补对应的用例。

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
- 依赖从严：能用标准库就不引入第三方库；新增依赖请在 PR 里说明理由，并确认许可证与 Apache-2.0 兼容（GPL / AGPL 等强 copyleft 许可证的依赖不接受）。新增或升级依赖后运行 `make licenses` 更新 `THIRD_PARTY_LICENSES.md`，CI 会检查它是否最新。

**开源红线**

- 代码、注释、测试、文档、截图里不得出现真实的域名、IP、商户号、订单号、手机号、邮箱、密钥或证书。示例域名用 `example.com` 及其子域名，示例 IP 用文档专用网段（`192.0.2.0/24`、`198.51.100.0/24`、`203.0.113.0/24`）。
- 测试用的密钥在测试中现场生成；确需固定的测试向量必须注明「仅供测试」。
- 文档、模板、图片须为原创，不要从其它项目复制文字或素材。

## 测试要求

- 每个包都要有单元测试；修 bug 时先补一个能复现它的测试。
- **资金相关的改动（账本、入账、退款、结算、代付、站内转账、分账、保证金等）必须包含并发测试与幂等测试**：例如同一笔支付通知并发到达只入账一次、同一退款单号并发提交只扣一次款、并发操作后余额与流水总和一致。
- 需要数据库的测试使用 `testutil.NewDB(t)`：每个测试一个独立的 PostgreSQL schema，结束后删除；需要 Redis 的测试使用 miniredis。测试必须可以并行运行，不得依赖共享数据库里已有的数据。
- 使用 `testutil` 的测试写成外部测试包（`package xxx_test`），否则会产生导入环。
- 默认连接 `deploy/docker-compose.dev.yml` 的开发库（`internal/testutil` 的 `DefaultDSN`）；**数据库不可达时依赖它的测试会被跳过**——提交前请确认数据库可用、测试真的运行了。
- 每个测试只在自己的随机 schema（`t_xxxxxxxx`）里建表、写数据，结束后删除，不会读写 `public` schema。但如果你的开发库里有想保留的数据（例如用 `import-epay` 导入的数据），仍然**建议给测试单独建一个库**，并用 `GOEPAY_TEST_DATABASE_URL` 指过去，避免测试中断时残留的 schema 混进开发库：

  ```sh
  # 在本地 PostgreSQL 上建一个专用测试库（只需一次），例如：
  docker compose -f deploy/docker-compose.dev.yml exec postgres createdb -U goepay goepay_test
  export GOEPAY_TEST_DATABASE_URL='postgres://goepay:goepay_dev@127.0.0.1:5546/goepay_test?sslmode=disable'
  go test -race -count=1 ./...
  ```

  测试账号需要有在该库里建 / 删 schema 的权限。CI 也是这样做的：测试连接独立的服务容器数据库（见 `.github/workflows/ci.yml`）。
- 通道插件用 `httptest` 搭建「假上游」，独立验证请求签名并对应答签名，不得访问真实服务商。
- 提交前至少运行：

  ```sh
  make lint
  go test -race -count=1 ./...
  ```

  改了前端再运行 `pnpm typecheck && pnpm lint && pnpm test && pnpm build`；改了 SDK 运行对应 SDK 的测试；新增或升级了依赖运行 `make licenses`。CI 会在 PostgreSQL 与 Redis 服务容器上运行同样的检查，另外还会构建 Docker 镜像并做启动冒烟测试。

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

## 发布（维护者）

版本号遵循[语义化版本](https://semver.org/lang/zh-CN/)。仓库里有两类标签：

| 标签 | 对象 | 触发 |
| --- | --- | --- |
| `vX.Y.Z`、`vX.Y.Z-rc.N` | 主程序（`goepay` 二进制与镜像） | `.github/workflows/release.yml` |
| `sdk/go/vX.Y.Z` | Go SDK 子模块 `github.com/nodeloc/goepay/sdk/go` | 不触发发布流程；Go 模块代理按标签直接提供 |

**主程序**

1. 确认 `main` 上的 CI 全部通过；`THIRD_PARTY_LICENSES.md` 是最新的（`make licenses` 无变化）。
2. 在 [CHANGELOG.md](CHANGELOG.md) 中把 Unreleased 部分整理为 `## [X.Y.Z] - YYYY-MM-DD`，并更新文末的链接；提交到 `main`。
3. 打附注标签并推送：

   ```sh
   git tag -a vX.Y.Z -m "GoePay vX.Y.Z"
   git push origin vX.Y.Z
   ```

4. Release 流程会：构建前端并交叉编译 `linux/amd64`、`linux/arm64` 二进制（前端与迁移脚本内嵌），打包为 `goepay_vX.Y.Z_linux_<arch>.tar.gz`（附 LICENSE、NOTICE、THIRD_PARTY_LICENSES.md、README、部署示例）并生成 `checksums.txt`；构建多平台镜像推送到 `ghcr.io/nodeloc/goepay:X.Y.Z`（正式版另打 `X.Y` 与 `latest`）；创建 GitHub Release，发布说明取自 CHANGELOG 中对应版本的段落。带 `-` 的标签（如 `v0.2.0-rc.1`）发布为预发布版本，不更新 `latest`。
5. 发布后检查 Release 页面的附件与校验和，并在一台干净的机器上按 README 拉取镜像跑一遍 `migrate` 与健康检查。

**Go SDK**

Go SDK 是独立的 Go 模块（`sdk/go/go.mod`），版本号与主程序无关，按 SDK 自身的兼容性变化递增。Go 要求子目录模块的标签带目录前缀：

```sh
git tag -a sdk/go/vX.Y.Z -m "Go SDK vX.Y.Z"
git push origin sdk/go/vX.Y.Z
# 商户侧：go get github.com/nodeloc/goepay/sdk/go@vX.Y.Z
```

不要给 SDK 用 `vX.Y.Z` 形式的标签（那是主程序的版本，会触发发布流程）。SDK 的大版本升级到 v2 及以上时，模块路径需要加 `/v2` 后缀。PHP、Python、Node.js SDK 目前随仓库源码分发，尚未发布到各自的包仓库。

所有工作流里的第三方 Actions 都按 commit SHA 固定，Dockerfile 的基础镜像按 digest 固定；由 Dependabot（`.github/dependabot.yml`）每周提出更新。手工升级时同时修改 SHA / digest 与旁边的版本号注释。

## 许可证

提交到本仓库的贡献，按 [Apache License 2.0](LICENSE) 第 5 条以相同许可证授权。
