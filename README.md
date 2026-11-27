# web2pc

**Turn Gemini, ChatGPT, or Claude Web into your local coding agent — no CLI harness required.**

`web2pc` connects your web AI chat directly to your PC over **Cloudflare Tunnel** using the Model Context Protocol (MCP). Instead of installing separate agent harnesses like Claude Code, OpenCode, or Antigravity, you paste one link into your existing web AI subscription and let it read, edit, search, and run commands directly on your machine.

---

## What it can do

- **Full local coding agent from any Web AI:** Works with **Google Gemini**, **ChatGPT**, **Claude Web**, and desktop MCP clients (`--stdio`).
- **6 versatile tools** (minimal token overhead, no choice fatigue):
  - `read` — read file(s) (`path` or concurrent `paths[]`), list directories, render ASCII trees, inspect metadata/SHA-256, diff files/`HEAD`, or SSRF-safe `https://` fetch.
  - `write` — atomic full-file write(s) (`path` or concurrent `files[]`), search-and-replace (`old`/`new` or batch `edits`), line-range patches, `append`, and `dry_run` diffs.
  - `search` — parallel content grep (literal/regex), glob filters, context lines, and filename search.
  - `manage` — `mkdir`, `mv`, `cp`, `rm`, `git`, and workspace `pwd`/`cd`.
  - `exec` — direct shell command(s) (`cmd` or concurrent `cmds[]`), persistent PTY sessions, and pooled SSH client (`x/crypto/ssh`) supporting saved `profile` targets.
  - `batch` — dependency-aware DAG execution (`steps[]` with `depends_on`) across `read`/`write`/`search`/`manage`/`exec`.
- **Cloudflare Tunnel only:** Auto-provisions `cloudflared` (or uses `PATH` / `-cf-bin`) with automatic backoff restarts; supports Quick Tunnels (`trycloudflare.com`) and static Named Tunnels (`-cf-token`).
- **Fast `fsnotify` LRU cache:** Caches files, line slices, directory listings, and workspace trees with real-time OS file watching and hit/miss/latency metrics.
- **Live WebUI (`http://127.0.0.1:9494/`):** Local-only SSE dashboard with SSH profile manager, embedded `xterm.js` interactive local/SSH terminal, custom System Instructions editor, Execution History (`[All]` filter + provider usage/cost & timing), verbose server logs, and 1-click mode switching (`yolo` / `permission` / `readonly`).

---

## Configuration (`config.ini` & `~/.web2pc/config.json`)

Run `web2pc conf` to create and open `~/.web2pc/config.ini` (or `./config.ini` if present) in your default `$VISUAL` / `$EDITOR`, or copy [config.ini.example](config.ini.example) manually:

```bash
web2pc conf
# or: cp config.ini.example ~/.web2pc/config.ini
```

`config.ini` configures `[server]`, `[security]`, `[tunnel]`, `[instructions]`, `[safety]`, and named `[ssh.<name>]` profiles. Precedence is `CLI flags > config.ini > ~/.web2pc/config.json > defaults`, while WebUI changes continue to persist cleanly to `~/.web2pc/config.json`.

---

## Quick Start

1. **Download** the binary for your OS/architecture from [Releases](https://github.com/Mr-T-443/web2pc/releases) (or build from source with `make release`).
2. **Run** it in any project folder:
   ```bash
   ./web2pc /path/to/your/project
   ```
   *(Optional static Cloudflare domain: `./web2pc -cf-token <token> /path/to/your/project`)*
3. **Paste** the printed `https://*.trycloudflare.com/mcp/<token>` link into Gemini, ChatGPT, or Claude Web's custom MCP connector.

---

## Build & Cross-Compile (`CGO_ENABLED=0`)

```bash
make release      # build native binary
make install      # install to ~/.local/bin
make cross-build  # build all 12 targets in dist/ (Linux, Windows, macOS, FreeBSD, OpenBSD, OpenWrt, Android)
make test         # run go test -race -v ./...
make audit        # run lizard complexity audit (CC <= 10) and go vet ./...
```

## License

MIT — see [LICENSE](LICENSE).
