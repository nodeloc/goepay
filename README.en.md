<p align="center"><strong>GoePay</strong> — an open-source payment aggregation system compatible with the epay merchant protocol</p>

<p align="center">
  <a href="https://github.com/nodeloc/goepay/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/nodeloc/goepay/actions/workflows/ci.yml/badge.svg"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue.svg"></a>
</p>

<p align="center"><a href="README.md">简体中文</a> | English</p>

---

GoePay is a payment aggregation system built with **Go, PostgreSQL and Redis**. Its merchant API is compatible with the epay (易支付) protocol widely used in China — the same endpoints, parameters, signature algorithms, response fields and callback format — so merchants already integrated with an epay site can move over without code changes. On the platform side it ships an admin console, a merchant portal, pluggable upstream channels, settlement and payouts, and an importer that migrates an existing epay database.

- **Single binary**: the web UIs and database migrations are embedded. Two roles, `server` and `worker`, can run in one process or separately.
- **Money correctness first**: balances only change through the ledger; payment confirmation, refunds, settlements, payouts and profit sharing are idempotent and transactional; when an upstream result is unknown the operation stays *processing* and is reconciled by a query job instead of being marked failed.
- **Secure defaults**: no default account or password, sensitive fields encrypted at rest, SSRF-safe merchant callbacks, and dangerous settings rejected in production mode.

Most of the documentation is written in Chinese, because the primary audience is operators and merchants of epay-compatible sites. **The user interface (admin console, merchant portal, payment pages) is currently Chinese-only as well** — there is no English UI yet. Contributions to English documentation and UI translations are welcome.

## Project status

> [!IMPORTANT]
> **The current version is [v0.1.0](https://github.com/nodeloc/goepay/releases/tag/v0.1.0), the first stable release. It has not been proven in production at scale.**
>
> - **Tested with live merchant accounts:** small payments, callbacks and refunds through Alipay (public-key mode) and WeChat Pay APIv2; payment, callback, return redirect, query and refund through the epay upstream plugin (`epay`) against a live epay site.
> - **Tested in the providers' sandbox / test mode:** PayPal (sandbox) order creation, capture, webhook verification, query and refund; Stripe (test mode) card payment, webhook verification, query, close and refund.
> - **Tested against a real gateway, without an on-chain transfer:** `bepusdt` has run order creation, callback verification, query and cancel against a live BEpusdt instance (v1.24.4); the payment itself was triggered with BEpusdt's manual "mark as paid" function, not a real on-chain transfer.
> - **Tested only against simulated servers:** WeChat Pay APIv3 (`wxpayn`), payouts / profit sharing / complaints in the Alipay and WeChat Pay plugins, and service-provider mode plus the onboarding plugins (WeChat Pay sub-merchant applyments, Alipay third-party app authorisation). Request signing, response verification and callback parsing follow each provider's public documentation and are checked independently by fake upstreams in the tests, but real-world behaviour may still differ.
> - Before taking real payments, run the full flow — payment, callback, refund, and any payout / profit-sharing / complaint features you rely on — with small amounts on your own merchant account.
> - If you find a mismatch with a real provider, please open an issue or a pull request (see [CONTRIBUTING.md](CONTRIBUTING.md)).

## Features

### Core

| Area | What is included |
| --- | --- |
| Merchant API | **V1** (MD5): `/submit.php`, `/mapi.php`, `/api.php` (query, settlements, orders, refund); **V2** (RSA-SHA256): `/api/pay/submit\|create\|query\|refund\|refundquery\|close`, `/api/merchant/info\|orders`, `/api/transfer/submit\|query\|balance`. Compatible with the epay protocol; differences are listed in [api-compat.md](docs/api-compat.md) (Chinese) |
| Payment pages | Cashier (buyer picks a method), QR page (server-side QR code + status polling), redirect / H5, WeChat in-app JSAPI (OAuth for openid), Alipay in-app JSAPI, return and result pages, merchant pay codes, developer docs at `/doc` |
| Channel plugins | `alipay`, `wxpay` (WeChat Pay APIv2), `wxpayn` (WeChat Pay APIv3), `epay` (an upstream epay site), `paypal`, `stripe`, `bepusdt` (USDT and other crypto through a BEpusdt gateway); `mock` test channel (only registered when explicitly enabled). See the capability matrix below |
| Service-provider mode | The platform collects payments on behalf of sub-merchants as a service provider / third-party app: `wxpayn` `sp_mode` + `sub_mchid` / `sub_appid` (partner APIs), `wxpay` `sub_mch_id` / `sub_appid`, `alipay` app authorisation token `app_auth_token`. The platform channel holds the provider credentials; sub-channels only carry the sub-merchant identifiers (see [plugin-development.md](docs/plugin-development.md), Chinese) |
| Routing | Payment types, channels (amount range, time window, daily amount / count limits, rate, cost), channel rotations (sequential / weighted), merchant group rules (per payment type: fixed channel / rotation / disabled, group rate) |
| Funds | Fee borne by merchant or buyer, platform-collected funds credited to balance or direct-to-merchant channels charged a service fee, balance records, balance top-up |
| Double-entry ledger | Every money movement posts a balanced journal voucher in the same transaction (vouchers are immutable and balance-checked at commit); daily roll-up and automatic reconciliation (global debits/credits, merchant balances against business tables) with a platform alert on mismatch; admin "Finance / General ledger": trial balance, vouchers, reconciliation runs, CSV export |
| Refunds | Full / partial, idempotent by refund number; unknown upstream outcomes stay processing until a query job resolves them |
| Settlement | Daily auto settlement and on-demand requests, minimum amount and fee rules, batches, CSV export, rejection with balance return, one-click payout through a payout-capable channel |
| Payouts | Merchant payout API and portal, idempotent by business number, reconciled by a query job |
| Merchant callbacks | Outbox pattern (written in the same transaction as the credit), back-off retries (now / 1 m / 9 m / 40 m / 1 h), manual resend, SSRF protection |
| Risk control | Blacklist (buyer account / IP), product-name keyword filter, authorised domains, order and API rate limits, channel limits, login brute-force protection, risk event log |
| Complaints | Data model and handling UI for admins and merchants; scheduled sync, reply and completion for Alipay and WeChat Pay APIv3 channels |
| Statistics | Dashboard, trends, reports and success rates by day / merchant / channel / payment type; regional statistics (buyer province from the IP address, using the ip2region offline database downloaded with `make ipdb`), payer (buyer account) statistics, payout statistics by payee account / channel / merchant, complaint statistics, all exportable to CSV; daily and regional statistics in the merchant portal. Backed by incrementally updated aggregate tables |
| Admin console | Orders, refunds, callback log, merchants, merchant groups, balance records, channels, payment types, rotations, WeChat accounts, settlements, payouts, complaints, risk, domain review, invite codes, announcements, merchant onboarding, general ledger, system settings, administrators and RBAC, audit log, scheduled jobs |
| Merchant portal | Sign-up (optional invite code, email / SMS verification), sign-in (password / API key / TOTP), overview, orders, refunds, ledger, settlements, payouts, complaints, API keys and RSA public key, authorised domains, top-up, test payment, pay code, onboarding applications, daily and regional statistics, profile and security |
| Operations | CLI (migrations, administrators, key generation, import), health check, structured logs, Docker / docker compose / systemd / Caddy / Nginx examples |
| Language | **The admin console, merchant portal and payment pages are currently available in Simplified Chinese only**; most documentation is in Chinese as well |

### Extensions

| Area | What is included |
| --- | --- |
| Profit sharing | Receivers, per-channel / per-merchant rules, delayed sharing, result reconciliation, return of shared funds before refunds (Alipay, WeChat Pay v2/v3) |
| Sub-channels | Merchants' own credentials attached to a platform channel, rotated by weight / amount range, with optional review |
| Merchant onboarding (applyments) | Admins configure onboarding channels (onboarding plugin + service-provider payment channel + fee); merchants fill in a plugin-defined multi-step form in the portal, submit, track progress and sign, and a sub-channel is created automatically on completion. Submission is three-state (unknown outcomes are resolved by a query job); ID and bank details are encrypted at rest and only masked values are returned. Built-in plugins: `wxpay_sp` (WeChat Pay APIv3 sub-merchant applyments) and `alipay_auth` (Alipay third-party app authorisation) |
| Internal transfers | Merchant-to-merchant transfers, idempotent, recorded on both ledgers |
| User groups | Purchasable groups with expiry |
| Deposits | Security deposits that can be required before accepting payments |
| Referral rebates | Invitation relationships and rebate crediting |
| Identity verification | Merchants submit documents; administrators review manually |
| SMS | Aliyun, Tencent Cloud, SMSBao (pluggable), used for verification codes |
| Notifications | Email, WeCom, DingTalk, Telegram, generic webhook; subscriptions to events such as new orders, settlements, low balance and complaints |
| Social sign-in | WeChat (official account OAuth) and Alipay sign-in and account binding for the merchant portal |
| Importer | `goepay import-epay` migrates merchants, keys, balances, orders, refunds, ledger, channels and settings from an epay MySQL database in a single transaction, with a dry-run mode and a verification report |
| SDKs | Go, PHP, Python and Node.js merchant SDKs sharing one set of signature test vectors ([`sdk/`](sdk/)) |
| OpenAPI | OpenAPI 3.1 description of the merchant API ([docs/openapi.yaml](docs/openapi.yaml)) |

### Channel capability matrix

| Plugin | Pay / callback | Return verification | Query | Close | Refund | Refund query | Payout | Complaints | Profit sharing |
| --- | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: | :-: |
| `alipay` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `wxpay` (APIv2) | ✓ | | ✓ | ✓ | ✓ | ✓ | ✓ | | ✓ |
| `wxpayn` (APIv3) | ✓ | | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `epay` | ✓ | ✓ | ✓ | | ✓ | | | | |
| `paypal` | ✓ | ✓ | ✓ | | ✓ | ✓ | | | |
| `stripe` | ✓ | | ✓ | ✓ | ✓ | ✓ | | | |
| `bepusdt` | ✓ | | ✓ | ✓ | | | | | |
| `mock` (testing only) | ✓ | | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |

Which of these capabilities have been verified against live or sandbox environments, and which only against simulated servers, is listed under [Project status](#project-status).

## Architecture

```mermaid
flowchart LR
    M[Merchant server] -- V1/V2 API --> S
    B[Buyer browser] -- cashier / pay pages --> S
    A[Admins / merchants] -- consoles --> S
    U[Payment providers] -- async callbacks --> S
    subgraph S[goepay server]
      GW[gateway] --- PP[paypage] --- AD[admin] --- MC[merchant]
    end
    subgraph W[goepay worker]
      J[callbacks / expiry & re-query / refund, payout, sharing reconciliation / settlement / stats / complaints / notifications]
    end
    S --> PG[(PostgreSQL<br/>source of truth)]
    W --> PG
    S --> R[(Redis<br/>sessions / rate limits / locks / invalidation)]
    W --> R
    W -- merchant callbacks (SSRF-safe) --> M
    S -- pay / refund --> U
    W -- query / payout / sharing --> U
```

Layering is `api/*` (HTTP adapters) → `service/*` (business rules and transactions) → `store` (SQL) / `channel` (upstream plugins) / `cache`. See [docs/architecture.md](docs/architecture.md) (Chinese) for details.

In one benchmark on a development machine (16 cores, PostgreSQL and Redis on the same host, `mock` channel — indicative only), V1 `/mapi.php` order creation reached about 7,300 orders/s at concurrency 64 (p99 13 ms). The full "create + credit + enqueue callback" flow for a **single merchant** ran at about 180/s; the bottleneck is serialised updates of that merchant's balance row, while different merchants proceed in parallel. Test conditions and full numbers are in [architecture.md §6.1](docs/architecture.md#61-本机压测参考).

## Quick start

### Option 1: Docker Compose

Requires Docker with Compose v2. The compose file runs in production mode and is meant for a server behind an HTTPS reverse proxy:

```sh
cd deploy
cp .env.example .env && chmod 600 .env
# edit .env: GOEPAY_MASTER_KEY (openssl rand -base64 32), GOEPAY_SITE_URL, POSTGRES_PASSWORD, REDIS_PASSWORD

docker compose build                                                # or use the published image, see below
docker compose up -d postgres redis
docker compose run --rm app migrate                                 # create tables
docker compose run --rm app admin create --username admin --super   # first administrator (there is no default account)
docker compose up -d
```

To skip building locally, use the published image: set `GOEPAY_IMAGE` in `.env` to `ghcr.io/nodeloc/goepay:<version>` (versions are listed under [Releases](https://github.com/nodeloc/goepay/releases)) and run `docker compose pull` instead of `docker compose build`.

`app` only listens on the host's `127.0.0.1:8190` by default; put an HTTPS reverse proxy in front of it (examples in `deploy/caddy/` and `deploy/nginx/`). See the [deployment guide](docs/deployment.md) (Chinese) for backups, upgrades and the go-live checklist.

### Option 2: From source (development)

Requires Go (see `go.mod`) and Docker for local PostgreSQL and Redis; building the web UI also needs Node.js 22.12+ and pnpm.

```sh
make dev-up                                   # local PostgreSQL (127.0.0.1:5546) and Redis (127.0.0.1:6391)
cp .env.example .env                          # defaults to GOEPAY_ENV=dev, site http://127.0.0.1:8190/, the make dev-up databases; development only
# generate a master key and put it into .env (replacing the empty GOEPAY_MASTER_KEY= line)
sed -i "s|^GOEPAY_MASTER_KEY=.*|$(go run ./cmd/goepay keygen 2>/dev/null)|" .env
# to try the whole flow without a real provider, set GOEPAY_ENABLE_MOCK_CHANNEL=true in .env (development only)

make migrate
go run ./cmd/goepay admin create --username admin --super
make run                                      # HTTP server + background jobs at http://127.0.0.1:8190/
```

- Admin console: `http://127.0.0.1:8190/admin/`; merchant portal: `http://127.0.0.1:8190/merchant/`; developer docs: `http://127.0.0.1:8190/doc`.
- Until the web UI is built, the consoles show a placeholder page. Build it with `cd web && pnpm install && pnpm build`, then rebuild / rerun the Go program (the output is embedded in the binary). For front-end work, `pnpm dev:admin` / `pnpm dev:merchant` start hot-reload dev servers proxying the API to port 8190, and `pnpm mock:admin` / `pnpm mock:merchant` preview the UI without a backend.
- If you already run PostgreSQL / Redis elsewhere, change `GOEPAY_DATABASE_URL` and `GOEPAY_REDIS_URL` in `.env`; if port 8190 is taken, change both `GOEPAY_HTTP_ADDR` and `GOEPAY_SITE_URL`.
- The root `.env.example` is for local development only. For production use `deploy/.env.example` (Docker Compose), or follow the [deployment guide](docs/deployment.md) and set `GOEPAY_ENV=prod` with an https site URL (`prod` refuses to start with an http site URL).
- `make help` lists all development targets; see [CONTRIBUTING.md](CONTRIBUTING.md) for running tests.

## Migrating from epay

The built-in importer migrates a running epay site (MySQL / MariaDB) — merchants, keys, balances, orders, refunds, ledger, channels and settings — and keeps the existing platform RSA key pair, so merchants change neither their code, their merchant ID nor their keys:

```sh
goepay import-epay --mysql 'user:pass@tcp(127.0.0.1:3306)/epay' --dry-run   # rehearse first and read the report
```

See [migration-from-epay.md](docs/migration-from-epay.md) and [api-compat.md](docs/api-compat.md) (both in Chinese).

## Documentation

| Document | Contents |
| --- | --- |
| [docs/deployment.md](docs/deployment.md) | Deployment: Docker Compose, systemd, reverse proxy, backups, upgrades, master key, go-live checklist |
| [docs/migration-from-epay.md](docs/migration-from-epay.md) | Migrating from epay: importer, field mapping, cut-over |
| [docs/api-compat.md](docs/api-compat.md) | Protocol compatibility and intentional differences, merchant checklist |
| [docs/openapi.yaml](docs/openapi.yaml) | OpenAPI 3.1 description of the merchant API |
| [docs/CONSOLE_API_ADMIN.md](docs/CONSOLE_API_ADMIN.md) | Admin console JSON API |
| [docs/CONSOLE_API_MERCHANT.md](docs/CONSOLE_API_MERCHANT.md) | Merchant portal JSON API |
| [docs/plugin-development.md](docs/plugin-development.md) | Channel plugin development guide |
| [docs/architecture.md](docs/architecture.md) | Architecture, data model, key flows, security and performance design |
| [docs/roadmap.md](docs/roadmap.md) | Roadmap, out-of-scope features and known limitations |
| [sdk/](sdk/) | Merchant SDKs: [Go](sdk/go/README.md), [PHP](sdk/php/README.md), [Python](sdk/python/README.md), [Node.js](sdk/node/README.md) |
| [CHANGELOG.md](CHANGELOG.md) | Release notes |

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for the development setup, coding rules, test requirements and commit conventions, and follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Please do not report vulnerabilities in public issues; see [SECURITY.md](SECURITY.md).

## License

GoePay is released under the [Apache License 2.0](LICENSE); see also [NOTICE](NOTICE). Third-party components shipped in the binary and image, their licenses, and source availability for the MPL-2.0 component are listed in [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).

Names such as "epay / 易支付" are used only to describe protocol compatibility. GoePay is an independent implementation and is not affiliated with epay or any payment provider mentioned in this repository.
