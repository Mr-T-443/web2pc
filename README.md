# web2pc

**Turn Gemini, ChatGPT, or Claude Web into your local & SSH coding agent — no CLI agent harness required.**

`web2pc` runs a lightweight, single-binary MCP server on your machine and exposes it securely over **Cloudflare Tunnel**. You paste one URL into your existing web AI subscription (Gemini, Claude, or ChatGPT) so the AI can read, edit, search, and run commands on your PC — **and on any SSH-accessible machine** (like an OpenWrt router or Raspberry Pi) — while you monitor and control everything live from a local dashboard (`http://127.0.0.1:9494/`).

---

## Table of Contents

1. [5-Minute Beginner Quick Start](#5-minute-beginner-quick-start)
2. [Connecting Your AI (Gemini, Claude, ChatGPT, Desktop)](#connecting-your-ai)
3. [WebUI Control Plane Guide](#webui-control-plane-guide)
4. [Configuration (`web2pc conf` & `config.ini`)](#configuration-web2pc-conf--configini)
5. [SSH Profiles & Remote Devices (e.g. OpenWrt / Raspberry Pi)](#ssh-profiles--remote-devices)
6. [Custom System Instructions](#custom-system-instructions)
7. [MCP Tools Available to the AI](#mcp-tools-available-to-the-ai)
8. [CLI Flags Reference](#cli-flags-reference)
9. [Build, Cache & Cross-Compile (`CGO_ENABLED=0`)](#build-cache--cross-compile)

---

## 5-Minute Beginner Quick Start

### Step 1: Install `web2pc`
- **Option A — Download binary:** Grab your OS/arch binary from [GitHub Releases](https://github.com/Mr-T-443/web2pc/releases), mark executable (`chmod +x web2pc-*`), and move it to your `PATH` (e.g. `~/.local/bin/web2pc`).
- **Option B — Build from source (requires Go 1.24+ and Node.js 20+ at build time only; end users need zero runtime dependencies):**
  ```bash
  git clone https://github.com/Mr-T-443/web2pc.git
  cd web2pc
  make install
  ```

### Step 2: Start `web2pc` in any project folder
```bash
cd /path/to/your/project
web2pc .
```
- Your browser automatically opens **`http://127.0.0.1:9494/`** (the local-only Control Plane).
- `web2pc` automatically downloads/starts `cloudflared` (if not already installed) and prints a unique HTTPS URL:
  ```text
  MCP URL: https://random-words.trycloudflare.com/mcp/<your-secret-token>
  ```
- **Tip:** Add shell aliases if you like:
  ```bash
  alias w2p='web2pc'
  alias w2p-perm='web2pc . -mode permission'
  ```

### Step 3: Paste the MCP URL into your Web AI
Click **Copy MCP Link** in the WebUI (or click one of the **Gemini Apps / Claude Connectors / ChatGPT Connectors** quick buttons to copy the link and open that AI's MCP page directly), paste the URL, and start chatting!

---

## Connecting Your AI

| AI Client | Where to Paste the MCP Link | Notes |
| --- | --- | --- |
| **Google Gemini** | [gemini.google.com/apps](https://gemini.google.com/apps) → **Add custom MCP server** | Paste the full `https://.../mcp/<token>` URL. |
| **Claude Web** | [claude.ai/settings/connectors](https://claude.ai/settings/connectors) → **Add custom connector** | Paste the full `https://.../mcp/<token>` URL. |
| **ChatGPT Web** | [chatgpt.com/#settings/Connectors](https://chatgpt.com/#settings/Connectors) → **Create** (Developer Mode) | Paste the full `https://.../mcp/<token>` URL. |
| **Desktop / CLI MCP** | Run `web2pc --stdio /path/to/project` | Standard stdio MCP transport (also runs the local WebUI). |

> **Static Tunnel URL (optional):** Quick Tunnels generate a new `*.trycloudflare.com` URL on every restart. To keep a permanent URL, create a Cloudflare Named Tunnel token and pass `-cf-token <token>` or set `cf_token_env = WEB2PC_CF_TOKEN` in `config.ini`.

---

## WebUI Control Plane Guide

Open **`http://127.0.0.1:9494/`** (never exposed over the tunnel; strictly loopback-only):

- **Execution & Permission Modes:**
  1. **YOLO (Direct):** Full unrestricted execution for files, PTY shells, and SSH without prompts (pre-execution safety hooks remain active).
  2. **Permission Mode:** Reads & searches run immediately; writes, deletes, git mutations, and shell/SSH commands pause in the **Approval Queue** with diffs until you click **Approve** or **Deny**.
  3. **Read-Only:** Inspection only; all writes and mutating commands are blocked.
- **Workspace & Folder Jail:** Switch project folders live (or pick via native dialog) and optionally lock file tools inside the project root (`Folder Jail`).
- **Native Interactive Terminal (`xterm.js`):** Launch a local shell or any configured SSH profile directly in the browser, or **Attach** to any running PTY/SSH session started by the AI (supports `vi`, `top`, `htop`, and window resizing).
- **Execution History & Verbose Logs:**
  - Filter tool calls with **`[All]`**, **`OK`**, **`Errors`**, **`Approval / Safety`**, and **`SSH`**, or search text.
  - Displays provider-reported tokens & USD cost whenever exposed by the client (`—` + exact request/response bytes otherwise), gate wait vs. execution timing, permission decision, arguments, and results.
  - Real-time SSE updates without page refresh.

---

## Configuration (`web2pc conf` & `config.ini`)

Run **`web2pc conf`** from anywhere to create `~/.web2pc/config.ini` (from [config.ini.example](config.ini.example) if missing) and open it in your default `$VISUAL` / `$EDITOR` (`nano`/`vim`/`vi` on Linux/macOS, `notepad.exe` on Windows):

```bash
web2pc conf
```

### Config File Locations & Precedence
1. **CLI flags** (highest priority, e.g. `web2pc -mode permission -port 9500 .`)
2. **`config.ini`** (`-config /path/to/config.ini`, or `./config.ini`, or `~/.web2pc/config.ini`)
3. **`~/.web2pc/config.json`** (automatically saved when you change settings in the WebUI)
4. **Built-in defaults**

---

## SSH Profiles & Remote Devices

Perfect for managing low-resource devices (like an **OpenWrt router with 16 MB flash / 128 MB RAM** or a **Raspberry Pi**) from a host running `web2pc`:

1. Add a profile in the WebUI **SSH Profiles** card **or** in `~/.web2pc/config.ini`:
   ```ini
   [ssh.openwrt]
   host = 192.168.1.1
   port = 22
   user = root
   key_path = ~/.ssh/id_ed25519
   # passphrase_env = OPENWRT_KEY_PASS
   # password_env = OPENWRT_SSH_PASS
   description = OpenWrt router
   ```
2. Click **Trust Host** (pins the host key into `~/.web2pc/known_hosts`) and **Test** to verify connectivity.
3. Ask the AI to manage the device (e.g. *"Check firewall rules on `openwrt`"*). The AI sees only the profile name, `user@host:port`, and description — **never** passwords or passphrases — and executes remotely via `exec(profile="openwrt", cmd="...")` over a pooled SSH connection.

---

## Custom System Instructions

Provide persistent instructions in the WebUI **System Instructions** card, CLI flags, or `config.ini`:

```ini
[instructions]
file = GEMINI.md
text = "Always run make test before reporting completion."
```

- **File Path** and **Custom Text** work independently and combine automatically when both are configured.
- File contents reload dynamically from disk and are injected into the AI's context once per session (and automatically re-injected on the next tool call if edited mid-session, with zero repeated token overhead when unchanged).

---

## MCP Tools Available to the AI

`web2pc` intentionally exposes **6 tools** to avoid tool fatigue:

| Tool | Purpose |
| --- | --- |
| `read` | Read file(s) (`path` or concurrent `paths[]`), list dirs, ASCII trees, metadata/SHA-256, diffs, or `https://` fetch. |
| `write` | Atomic file writes/edits (`path` or concurrent `files[]`), search/replace, line patches, append, and `dry_run` diffs. |
| `search` | Parallel grep/regex content search and filename search. |
| `manage` | `mkdir`, `mv`, `cp`, `rm`, `git`, and workspace `pwd`/`cd`. |
| `exec` | Run shell command(s) (`cmd` or concurrent `cmds[]`), interactive local PTYs, or pooled SSH `profile` targets. |
| `batch` | Run multi-tool DAG steps concurrently with `depends_on` ordering. |

---

## CLI Flags Reference

```text
web2pc [flags] [project_dir]
web2pc conf                    # Open active config.ini in $VISUAL / $EDITOR
web2pc help                    # Show usage and flags

  -config string                 Optional path to config.ini (or WEB2PC_CONFIG)
  -port int                      WebUI/origin port (default 9494)
  -lan                           Expose WebUI on LAN (IPv4+IPv6 + hostname; tunnel still blocks WebUI)
  -mode string                   yolo (default) | permission | readonly
  -jail                          Restrict file tools inside project_dir
  -cf-token string               Cloudflare Named Tunnel token (or WEB2PC_CF_TOKEN)
  -cf-bin string                 Custom cloudflared binary path (or WEB2PC_CF_BIN)
  -cache-mb int                  Workspace LRU cache cap in MB (default 64)
  -max-concurrency int           Parallel worker cap 1-32 (default 8)
  -system-instructions-file      Optional instructions file path
  -system-instructions           Optional custom instructions text
  -log-level string              trace | debug | info | warn | error
  -log-json                      Emit JSON logs
  -log-file string               Optional log file path
  -token string                  Override MCP bearer token (or WEB2PC_TOKEN)
  -rotate-token                  Generate and save a new MCP bearer token
  -stdio                         Also serve MCP over stdin/stdout
  -no-open                       Do not auto-open browser dashboard on startup
  -quiet                         Suppress stderr logs
```

---

## Build, Cache & Cross-Compile

The `Makefile` uses Go's incremental `GOCACHE` (plus optional `sccache`/`ccache` for CGO debug builds when installed, skipped cleanly if absent) and builds all 12 cross-platform targets in parallel:

```bash
make release      # Build optimized CGO_ENABLED=0 binary
make debug        # Build race-enabled debug binary (uses sccache/ccache if available)
make install      # Install to ~/.local/bin/web2pc
make cross-build  # Parallel build of all 12 targets into dist/
make test         # Run go test -race -v ./...
make audit        # Run lizard (CC <= 10) and go vet ./...
```

## License

MIT — see [LICENSE](LICENSE).
