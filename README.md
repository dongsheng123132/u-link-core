# U-Link Core

**作者 / Author：He Fangsheng (贺方升 / 贺去病; also known as Dosen) · [hequbing.com](https://www.hequbing.com)** — 全部开源项目：[hequbing.com 项目页](https://www.hequbing.com/#p-u-link)

[![CI](https://github.com/dongsheng123132/u-link-core/actions/workflows/ci.yml/badge.svg)](https://github.com/dongsheng123132/u-link-core/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/go-1.26%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[中文文档](README.zh-CN.md) · [CLI 文档](docs/ULINK-CLI.md) · [桌面版](docs/DESKTOP-APP.md) · [KVM 适配器](docs/KVM-ADAPTER.md)

> **Self-hosted, CLI/MCP-first remote execution for your own machines** — or for
> employees who explicitly consented. No inbound ports, no account, no cloud
> dependency, and no screen recording by default.

[中文版 README](README.zh-CN.md)

U-Link Core is the open-source core of the U-Link family. An operator — or an AI
agent — can run commands, move files, look at the screen, audit every action,
and even reach a machine that never booted, using a relay **you host yourself**.

The MCP server uses stdio and runs as the local user. Its tools call the same
CLI operations and authenticate to the relay with the locally configured
controller token; any AI client that can start this process can exercise that
user's U-Link permissions. Keep the token in a private config file or secret
store, and only register trusted AI clients.

- **Not** a remote desktop (MeshCentral / RustDesk territory).
- **Not** for controlling customers without consent.
- **Not** a public relay service.

---

## Desktop app (menu bar / tray)

`cmd/link` builds a resident app for macOS (menu bar) and Windows (notification
area): a status dot for online/offline, a local dashboard with the device list
and a streaming terminal, and one-click pairing.

```bash
make link                 # macOS menu bar app (needs cgo)
make link-windows         # Windows tray app
make link-package-mac     # build/U-Link.app + zip
```

The desktop app ships **unconfigured**: set your relay URL, agent token,
controller token and (for self-signed relays) the TLS pin in the dashboard's
设置 card on first run. The dashboard also has a first-run checklist, a
one-click self-check (relay / TLS / tokens / proxy / port, each with a next
step) and an add-device command generator. See
[docs/DESKTOP-APP.md](docs/DESKTOP-APP.md) for the full walkthrough, security
notes and uninstall steps.

## Architecture

![U-Link architecture](docs/images/architecture.svg)

```
[ CLI / MCP ]  --wss-->  [ self-hosted relay ]  <--wss--  [ agent on each machine ]
 ulink                device keys · pairing           Windows · macOS · Linux
 devices/run/audit    session scope · audit            exec · files · screen
```

Targets never open an inbound port: agents dial out to your relay.

## Deploy your own relay

**There is no hosted relay.** Every installation points at a relay you run
yourself. The full method is in the
[relay setup Skill](skills/u-link-relay-setup/SKILL.md) (also readable by AI
agents) and in [deploy/relay/README.md](deploy/relay/README.md). In short:

```bash
git clone https://github.com/dongsheng123132/u-link-core.git
cd u-link-core/deploy/relay && cp .env.example .env
# edit .env: random AGENT_TOKEN / CONTROLLER_TOKEN, keep REQUIRE_DEVICE_KEYS=1
mkdir -p tls && openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
  -keyout tls/key.pem -out tls/cert.pem -subj "/CN=relay.example.com" \
  -addext "subjectAltName=DNS:relay.example.com"   # cover the address clients dial
openssl x509 -in tls/cert.pem -noout -fingerprint -sha256  # give this pin to clients
docker compose up -d --build
curl -k https://127.0.0.1:8900/health                     # ok
```

Clients use `wss://relay.example.com:8900` with `AGENT_TOKEN`, and the operator
uses the same URL with `CONTROLLER_TOKEN`. New devices need an approved
one-time pairing code. Do not expose a relay without TLS and device keys.

## Quick start

### 1. Run a relay (your own Linux box, or an internal server)

```bash
cd deploy/relay
cp .env.example .env      # set AGENT_TOKEN / CONTROLLER_TOKEN
mkdir -p tls && openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
  -keyout tls/key.pem -out tls/cert.pem -subj "/CN=relay.example.com" \
  -addext "subjectAltName=DNS:relay.example.com" # replace with your relay hostname
# Share this fingerprint with clients over a trusted channel.
openssl x509 -in tls/cert.pem -noout -fingerprint -sha256
docker compose up -d --build
curl -k https://127.0.0.1:8900/health    # ok
```

### 2. Start an agent on a machine you own

```bash
./ulink-agent --server wss://relay.example.com:8900 --token "$AGENT_TOKEN" \
  --id my-pc --file-roots "$HOME"
```

For a self-signed relay, set `ULINK_TLS_PIN` to the SHA-256 fingerprint from
`openssl x509` on **both** the agent and controller. Distribute the fingerprint
out of band over a trusted channel. With a publicly trusted TLS certificate, no
pin is needed; clients use normal certificate and hostname verification.

Pin mode still checks that the certificate is valid for the host you dialed, so
the certificate must cover the address your clients use. When you reach the
relay by IP, add an IP SAN, for example
`-addext "subjectAltName=IP:192.168.1.5"`.

The agent prints a **6-digit enrollment code** and waits for approval:

```
Enrollment code: 381385 (waiting for IT approval)
```

### 3. Approve it from the operator side

```bash
ulink --relay wss://relay.example.com:8900 --token "$CONTROLLER_TOKEN" pair approve 381385
ulink devices
```

### 4. Operate

```bash
ulink --json run my-pc -- hostname          # run a command (120s timeout, 64 KiB output cap)
ulink screenshot my-pc --out shot.png       # look at the screen
ulink push my-pc ./local.bin /tmp/local.bin # upload a file (<=32 MiB, file-roots enforced)
ulink pull my-pc /tmp/out.log ./out.log     # download a file (<=1 GiB)
ulink audit --limit 20                      # what happened
ulink mcp                                   # expose 8 tools to Claude Code / DSH / Codex
```

## What the CLI gives you

| Command | What it does |
|---|---|
| `ulink devices` | list online devices (with public-key fingerprint) |
| `ulink run <dev> -- <cmd>` | run a command; `--json` for agents; a remote non-zero exit is reported as local exit code 6; `--timeout-sec` default 120; `--max-output-bytes` default 64 KiB (head+tail + `truncated`/`total_bytes`) |
| `ulink screenshot <dev>` | capture one frame on the device and pull it back |
| `ulink type <dev> --text "..."` | paste text into the focused window (experimental) |
| `ulink push <dev> <local> <remote>` | upload a file (`<=32 MiB`, agent `file_roots` enforced) |
| `ulink pull <dev> <remote> <local>` | download a file (`<=1 GiB`, agent `file_roots` enforced) |
| `ulink audit` | local JSONL audit trail of every remote action (command/error redacted) |
| `ulink pair init/issue/approve/revoke` | device identity, one-time codes, revocation |
| `ulink kvm shot/key/type` | drive external IP-KVM nodes (PiKVM / NanoKVM) — see [docs/KVM-ADAPTER.md](docs/KVM-ADAPTER.md) |
| `ulink mcp` | MCP stdio server: devices / run / audit / screenshot / type / push / pull / doctor (one reused WSS connection) |

## Security defaults

- **Device identity**: every device holds an Ed25519 key; the relay binds
  `device id → public key` and rejects a different key for the same id.
- **Consent**: a new device needs a one-time 6-digit code that an operator
  approves (`ulink pair approve <code>`). Codes expire and are rate-limited.
- **Least privilege**: push/pull is confined to `--file-roots` (default: home + temp).
- **Audit + redaction**: commands are recorded locally and secret-looking values
  are masked in logs.
- **TLS pinning**: `--tls-pin` / `ULINK_TLS_PIN` pins the relay certificate.
- **Path safety**: results are routed to the device that was asked, so a
  compromised agent cannot inject output into another machine's session.

Read [SECURITY.md](SECURITY.md) before exposing a relay to the internet.

## Status

**Latest public release tag: `v0.5.2` (2026-11-15).** This branch prepares `v0.6.0` (AI execution surface + durable relay device keys); it is not released yet. The project remains in alpha hardening and is not a claim of enterprise production readiness. Known gaps: the controller token is still a single global token, payload E2E is not implemented, and there is no Windows admin helper yet.

## Verify locally

```bash
go test ./...
./scripts/e2e-test.sh
```

The end-to-end smoke test starts a local relay, enrolls and approves one agent,
executes one command, and revokes the device. It does not contact a hosted relay.

## Contributing

Issues and PRs are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md). Good first
contributions: a new recipe, a new KVM backend, a Windows/macOS fix, or docs
in your language.

## License

Apache License 2.0 — [LICENSE](LICENSE) · [NOTICE](NOTICE).

The private **U-Link Enterprise** edition adds a central console, RBAC/SSO,
multi-tenant MSP support, a Windows admin helper, policy/approval flows, audit
export to SIEM, signed installers, and support. The core stays Apache-2.0.

<!-- xlink:related -->

## 相关项目

- [泊舟 AI 小程序 · PodApp](https://github.com/dongsheng123132/podapp): 贴在 AI 工作台旁的小程序舱，提供切图、真二维码替换和图片标注等动作。人和 AI 共用同一条执行路径。
- [影核 · ActionParity](https://github.com/dongsheng123132/action-parity): 让 GUI、CLI、MCP 与 API 调用同一个无界面动作核心。开放规范、SDK 与可执行示例一起维护。
- [U-DSH 便携版](https://github.com/dongsheng123132/u-dsh-deepseek-harness-portable): 解压即用、免安装的 DeepSeek Harness：Windows 与 macOS 同一支盘，会话与配置跟着文件夹走，不写系统盘；内置设备钱包额度，首次启动不需要自己配 Key。

全部项目见[官网项目索引](https://www.hequbing.com/#p-u-link)。
