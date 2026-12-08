# gh-mini (fork of mcp-auth-proxy)

This fork of [sigbit/mcp-auth-proxy](https://github.com/sigbit/mcp-auth-proxy) ships **one binary**, `gh-mini-mcp`, that is both the OAuth 2.1 MCP proxy and a built-in MCP server with two GitHub tools. No separate backend process or command is needed:

```text
MCP client (e.g. Gemini) ──HTTPS──> gh-mini-mcp --builtin gh-mini ──> git / gh on the host
                                    (OAuth 2.1 + /mcp, tools in-process)
```

Differences from upstream:

- `--builtin gh-mini` (env `BUILTIN_BACKEND`) serves the built-in backend from [`pkg/ghmini`](pkg/ghmini) instead of proxying to a command or URL.
- `--builtin-stdio` (env `BUILTIN_STDIO`) serves the same tools on stdio **without authentication** (for local MCP clients and smoke tests).
- `--version` prints `gh-mini-mcp <version>`.
- The stdio/HTTP proxy relays the backend's `serverInfo` title, website and icons (upstream only relays name and version).

Everything else (providers, flags, env vars) is upstream `mcp-auth-proxy`; see the [upstream docs](https://sigbit.github.io/mcp-auth-proxy/).

## Install / Upgrade

```bash
curl -fsSL https://raw.githubusercontent.com/subframe7536/mcp-auth-proxy/main/install.sh | sh
```

[`install.sh`](install.sh) downloads the `gh-mini-mcp` release binary for Linux (`amd64`/`arm64`) or macOS (`arm64`), verifies it against `SHA256SUMS`, and installs it atomically to `/usr/local/bin/gh-mini-mcp` (using `sudo` if needed). Rerunning it upgrades in place: it is a no-op when the latest version is installed, and restarts active systemd services in `/etc/systemd/system` whose unit file references the binary.

| Option | Description |
| :--- | :--- |
| `--version <ver>` | Install a specific release, e.g. `0.3.0` (default: latest; env `GH_MINI_MCP_VERSION`) |
| `--dir <path>` | Install directory (default: `/usr/local/bin`; env `INSTALL_DIR`) |
| `--no-restart` | Do not restart systemd services |
| `--force` | Reinstall the same version |

Windows: download `gh-mini-mcp-windows-amd64.exe` from the [releases](https://github.com/subframe7536/mcp-auth-proxy/releases).

## Tools

Both tools act with the host's authenticated `gh` session (`gh auth login` as the service user; set `GH_CONFIG_DIR` if its config lives elsewhere). Token scopes: `repo`, plus `workflow` to push changes under `.github/workflows/`.

### `apply_patch`

Keeps one blobless clone per repository in `REPO_CACHE_DIR`. Each call clones on first use (or after expiry) or runs `git fetch --prune`, force-checks out the target branch from `origin` and cleans the worktree, then runs `git apply` → `git commit` → `git push origin HEAD:<branch>`. Git authenticates via `gh auth git-credential`; no credentials are written to the clone. Clones unused for `REPO_CACHE_TTL` (default 4h) are deleted on startup, every 10 minutes, and before reuse. Calls for the same repository are serialized.

| Argument | Type | Description |
| :--- | :--- | :--- |
| `repo` | `string`, required | `maple-font` or `subframe7536/maple-font` |
| `patch` | `string`, required | Unified diff in `git diff` format |
| `commit_message` | `string`, required | Commit message |
| `branch` | `string`, optional | Target branch (default: repository default branch); must exist unless `create_branch` |
| `create_branch` | `bool`, optional | Create `branch` from the default branch (fails if it exists) |

### `gh_cli`

Runs `gh` via `exec` (no shell). Allowed subcommands: `issue`, `pr`, `run`, `workflow`, `release`, and `repo view` / `repo list` only. Output above 32 KB is truncated.

| Argument | Type | Description |
| :--- | :--- | :--- |
| `args` | `string[]`, required | e.g. `["pr", "list"]`, `["run", "view", "12345", "--log-failed"]` |
| `repo` | `string`, optional | Appended as `-R owner/name` unless `args` already has `-R`/`--repo` |

### Environment

| Variable | Description |
| :--- | :--- |
| `GITHUB_OWNER` | Default owner for `repo` without `owner/` |
| `ALLOWED_REPOS` | Optional comma-separated allowlist (`name` or `owner/name`) for `apply_patch` and `gh_cli`'s `repo` argument |
| `GIT_AUTHOR_NAME` / `GIT_AUTHOR_EMAIL` | Commit identity (default: `GITHUB_OWNER` / `<name>@users.noreply.github.com`) |
| `REPO_CACHE_DIR` | Clone cache (default: `<user cache dir>/gh-minimal-mcp`) |
| `REPO_CACHE_TTL` | Keep unused clones this long (Go duration, default `4h`) |

Proxy secrets (`GITHUB_CLIENT_SECRET`, `PASSWORD`, `AUTH_HMAC_SECRET`, …) are removed from the environment of `git`/`gh` child processes.

The server identifies itself as `gh-minimal-mcp`, title **GH Mini**, with the GitHub favicon as icon.

## systemd example

```ini
[Unit]
Description=gh-mini-mcp
Wants=network-online.target
After=network-online.target

[Service]
User=ghmini
Group=ghmini
# GITHUB_CLIENT_ID / GITHUB_CLIENT_SECRET / GITHUB_ALLOWED_USERS (login), GITHUB_OWNER, ...
EnvironmentFile=/etc/gh-mini-mcp/env
StateDirectory=gh-mini-mcp
StateDirectoryMode=0700
WorkingDirectory=/var/lib/gh-mini-mcp
Environment=HOME=/var/lib/gh-mini-mcp
Environment=GH_CONFIG_DIR=/var/lib/gh-mini-mcp/gh
Environment=GH_PROMPT_DISABLED=1
Environment=GH_NO_UPDATE_NOTIFIER=1
UMask=0077
ExecStart=/usr/local/bin/gh-mini-mcp \
  --builtin gh-mini \
  --external-url https://gh-mini.example.com \
  --listen 127.0.0.1:8081 \
  --no-auto-tls \
  --trusted-proxies 127.0.0.1 \
  --data-path /var/lib/gh-mini-mcp/auth
Restart=always
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=full

[Install]
WantedBy=multi-user.target
```

## Releases

Tag `gh-mini-v<version>` (or run the **gh-mini Release** workflow manually) to build `gh-mini-mcp-{linux-amd64,linux-arm64,darwin-arm64,windows-amd64.exe}` plus `SHA256SUMS`. The version is stamped into `pkg/ghmini.Version`.

## Syncing with upstream

```bash
git remote add upstream https://github.com/sigbit/mcp-auth-proxy.git
git fetch upstream && git merge upstream/main
```

Upstream's release, Docker, docs and multi-binary build workflows are disabled in this fork; Check and Test still run.
