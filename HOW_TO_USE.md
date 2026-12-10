# How to Use `web2pc`

`web2pc` exposes your local filesystem, shell, and SSH hosts over a secure **Model Context Protocol (MCP)** server with a built-in **WebUI Dashboard**, **Cloudflare Tunnel** support, and **dual-stack IPv4/IPv6 + LAN QR** access.

---

## 1. Installation

### From Source (Native)
```bash
make native
install -m 0755 web2pc ~/.local/bin/web2pc
```

### Prebuilt Binaries
Download the archive/binary for your OS and architecture (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `windows/amd64`, etc.) from the [GitHub Releases](https://github.com/Mr-T-443/web2pc/releases) page and place it in your `PATH`.

---

## 2. Quick Start

Run `web2pc` inside any project directory:

```bash
# Default: random free port on dual-stack IPv4+IPv6 loopback + Cloudflare Tunnel
web2pc .

# Expose WebUI on your entire LAN (IPv4 + IPv6 + hostname + scannable QR code)
web2pc -lan .

# Pin a specific port on LAN without Cloudflare Tunnel
web2pc -lan -port 9494 -no-tunnel .

# Open config.ini in your $VISUAL / $EDITOR
web2pc conf
```

When `web2pc` starts, it prints a compact startup box with:
- **Local URLs** (IPv4 & IPv6 loopback)
- **LAN URLs** (when `-lan` is enabled: IPv4, IPv6, and detected hostname)
- **MCP URL** (local and/or Cloudflare Tunnel URL with bearer token)
- **Admin Secret** (for logging into the WebUI Dashboard)
- **Scannable QR Code** (when `-lan` is enabled and `-no-qr` is not set)

---

## 3. CLI Flags & Subcommands

### Subcommands
| Command | Description |
| --- | --- |
| `web2pc [flags] [project_dir]` | Start the MCP server and WebUI (defaults to `.`) |
| `web2pc conf` | Open `~/.web2pc/config.ini` in `$VISUAL` / `$EDITOR` |
| `web2pc version` | Print version and build info |
| `web2pc help` | Show CLI usage and flags |

### Common Flags
| Flag | Description |
| --- | --- |
| `-lan` | Expose WebUI on private LAN interfaces (IPv4, IPv6, hostname) |
| `-port <n>` | Pin a specific HTTP port (default: random free port) |
| `-random-port` | Force a random free port |
| `-bind <addr>` | Override bind address |
| `-hostname <name>` | Override detected LAN hostname |
| `-ipv4-only` | Listen on IPv4 only |
| `-ipv6-only` | Listen on IPv6 only |
| `-no-tunnel` | Disable Cloudflare Tunnel (local/LAN only) |
| `-no-qr` | Disable terminal QR code |
| `-stdio` | Run stdio MCP transport alongside HTTP |
| `-no-open` | Do not auto-open browser on startup |
| `-quiet` | Reduce terminal output |
| `-log-json` | Emit structured JSON logs |
| `-log-file <path>` | Write logs to a file |

---

## 4. Configuration (`~/.web2pc/config.ini`)

Run `web2pc conf` to edit your persistent configuration. Settings in `config.ini` act as defaults and can always be overridden by CLI flags.

Example sections:
```ini
[server]
lan = true
port = 9494
no_tunnel = false

[safety]
mode = permission   # "yolo" (auto-approve) or "permission" (require WebUI approval)
jail = false        # restrict file operations to project_dir

[ssh.miboxarm]
host = miboxarm
port = 22
user = shuhaib
key_path = ~/.ssh/id_ed25519
```

---

## 5. Connecting an MCP Client

Copy the **MCP URL** printed at startup (or from the WebUI **Overview** tab) and add it to your MCP client (e.g., Claude Desktop, Cursor, Antigravity, or any Streamable HTTP MCP client):

- **Remote / Tunnel:** `https://<subdomain>.trycloudflare.com/mcp/<token>`
- **Tailscale Funnel (permanent HTTPS, no cloudflared):** `https://<host>.<tailnet>.ts.net/mcp/<token>` — run `tailscale funnel --bg 9494` and start `web2pc -no-tunnel -port 9494 -public-url https://<host>.<tailnet>.ts.net .`
- **Local:** `http://127.0.0.1:<port>/mcp/<token>`

### Stdio Mode
For local clients that prefer stdio transport:
```bash
web2pc -stdio -no-tunnel .
```

---

## 6. Using the WebUI Dashboard

Open the Dashboard URL in your browser (or scan the terminal QR code on your phone when `-lan` is enabled) and enter the **Admin Secret** shown in the terminal.

### Dashboard Views
- **Overview:** Live CPU/RAM/goroutine charts, connection URLs (Local, LAN, Tunnel), active MCP sessions, and quick mode toggles.
- **Approvals:** Real-time queue for mutating tool calls when running in `permission` mode, plus safety policy toggles and interception feed.
- **Activity:** History of MCP tool calls, arguments, durations, and diffs.
- **Terminal:** Interactive WebSocket PTY terminal (`xterm.js`) for local or SSH sessions.
- **System:** Host hardware/OS info, runtime metrics, and system instructions editor.
- **Logs:** Live streaming server logs with level filtering.
- **Settings:** Manage `config.ini`, SSH profiles (add/test/delete), and safety rules.

---

## 7. Security Best Practices

1. **Keep `-lan` off on untrusted Wi-Fi:** Only use `-lan` on trusted home/office networks.
2. **Use `permission` mode for untrusted prompts:** In `permission` mode, destructive or mutating actions pause until you approve them in the WebUI.
3. **Enable `jail = true`:** Restricts file reads/writes strictly to the target project directory.
4. **Protect your MCP URL & Admin Secret:** Anyone with the MCP URL token can invoke tools; anyone with the Admin Secret can access the WebUI.
