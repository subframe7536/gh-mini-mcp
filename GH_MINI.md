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

## Install / Upgrade / Uninstall

```bash
# install (default command)
curl -fsSL https://raw.githubusercontent.com/subframe7536/gh-mini-mcp/main/install.sh | sh
# upgrade an existing installation and restart services that use it
curl -fsSL https://raw.githubusercontent.com/subframe7536/gh-mini-mcp/main/install.sh | sh -s -- upgrade
# stop/disable those services and remove the binary (add --purge to delete their unit files)
curl -fsSL https://raw.githubusercontent.com/subframe7536/gh-mini-mcp/main/install.sh | sh -s -- uninstall
```

[`install.sh`](install.sh) downloads the `gh-mini-mcp` release binary for Linux (`amd64`/`arm64`) or macOS (`arm64`), verifies it against the release's `SHA256SUMS` (aborting if that file is missing unless `--skip-checksum` is given), and installs it atomically to `/usr/local/bin/gh-mini-mcp` (using `sudo` if needed). "Services" are the units in `/etc/systemd/system` whose unit file references the binary path.

| Command | Description |
| :--- | :--- |
| `install` | Default. Installs the requested release; replaces another installed version; no-op for the same version. Restarts active services that use the binary |
| `upgrade` | Like `install`, but fails if `gh-mini-mcp` is not installed yet |
| `uninstall` | Stops and disables services that use the binary and removes it. Their config/data paths (`EnvironmentFile`, `StateDirectory`) are listed, never deleted |

| Option | Description |
| :--- | :--- |
| `--version <ver>` | Install a specific release, e.g. `0.4.0` (default: latest; env `GH_MINI_MCP_VERSION`) |
| `--dir <path>` | Install directory (default: `/usr/local/bin`; env `INSTALL_DIR`) |
| `--no-restart` | `install`/`upgrade`: do not restart services |
| `--force` | `install`/`upgrade`: reinstall the same version |
| `--skip-checksum` | `install`/`upgrade`: allow installing a release that has no `SHA256SUMS` |
| `--purge` | `uninstall`: also delete the services' unit files |

Windows: download `gh-mini-mcp-windows-amd64.exe` from the [releases](https://github.com/subframe7536/gh-mini-mcp/releases).

## Tools

Both tools act with the host's authenticated `gh` session (`gh auth login` as the service user; set `GH_CONFIG_DIR` if its config lives elsewhere). There is no repository allowlist: the tools can reach every repository and organization that session can. Token scopes: `repo`, `read:org` (organization repositories and `gh repo list <org>`), plus `workflow` to push changes under `.github/workflows/`. For organizations with SAML SSO, authorize the token for each organization; organizations that restrict OAuth app access must approve the GitHub CLI app (or use a personal access token via `GH_TOKEN`).

Use **gh v2.73.0 or newer**. Older versions query Projects (classic), which GitHub has sunset, so `gh pr edit`/`pr view`/`issue view` fail with `GraphQL: Projects (classic) is being deprecated`. Distribution packages are often older (Debian trixie ships 2.46.0); install from [GitHub's package repository](https://github.com/cli/cli/blob/trunk/docs/install_linux.md) instead.

### `apply_patch`

Keeps one blobless clone per repository in `REPO_CACHE_DIR`. Each call clones on first use (or after expiry) or runs `git fetch --prune`, force-checks out the target branch from `origin` and cleans the worktree, then runs `git apply` → `git commit` → `git push origin HEAD:<branch>`. Git authenticates via `gh auth git-credential`; no credentials are written to the clone. Clones unused for `REPO_CACHE_TTL` (default 4h) are deleted: the cache is checked on startup and every `REPO_CACHE_CHECK_INTERVAL` (default hourly), and an expired clone is re-cloned instead of reused. Calls for the same repository are serialized.

| Argument | Type | Description |
| :--- | :--- | :--- |
| `repo` | `string`, required | `maple-font` or `subframe7536/maple-font` |
| `patch` | `string`, required | Unified diff in `git diff` format |
| `commit_message` | `string`, required | Commit message |
| `branch` | `string`, optional | Target branch (default: repository default branch); must exist unless `create_branch` |
| `create_branch` | `bool`, optional | Create `branch` from the default branch (fails if it exists) |

### `gh_cli`

Runs `gh` via `exec` (no shell) in an empty work directory (`REPO_CACHE_DIR/.gh-workdir`) that is not a git repository, so commands other than `gh api` need the `repo` argument, `-R owner/name`, or a GitHub URL to know which repository to use. Output above 32 KB is truncated (use `--jq` to keep `gh api` output small), and commands are stopped after 2 minutes (relevant for `run watch` / `pr checks --watch`).

Allowed commands:

| Subcommand | Actions |
| :--- | :--- |
| `issue` | `list`, `view`, `create`, `edit`, `comment`, `close`, `reopen`, `status`, `pin`, `unpin`, `lock`, `unlock`, `transfer`, `delete` |
| `pr` | `list`, `view`, `diff`, `checks`, `status`, `create`, `edit`, `comment`, `review`, `merge`, `close`, `reopen`, `ready`, `lock`, `unlock`, `update-branch` |
| `run` | `list`, `view`, `rerun`, `cancel`, `watch`, `delete` |
| `workflow` | `list`, `view`, `run`, `enable`, `disable` |
| `release` | `list`, `view`, `create`, `edit`, `delete`, `delete-asset` |
| `repo` | `view`, `list` |
| `api` | any endpoint (REST or `graphql`) |

Actions that touch local files (`release download`/`upload`, `run download`, `pr checkout`) are not allowed, and flags that read or write local files or switch hosts are rejected: `--body-file`, `--notes-file`, `-F` (issue/pr/release), `--recover`, `--output`/`-O`, `--dir`/`-D`, `--hostname`, and extra file arguments to `release create`. Pass flag values that start with `-` as `--flag=value`.

`gh api` gives full REST/GraphQL access with the host's token, with guards against reading local files or switching hosts: `-F/--field key=@file` is rejected (use `-f`, an inline `-F` value, or the `input` argument), `--input` only accepts `-` (fed from `input`), and `--hostname` is rejected. `gh api` has no `-R`, so the `repo` argument is passed as `GH_REPO` and fills the `{owner}`/`{repo}` placeholders; endpoints using placeholders therefore require `repo`.

| Argument | Type | Description |
| :--- | :--- | :--- |
| `args` | `string[]`, required | e.g. `["pr", "list"]`, `["run", "view", "12345", "--log-failed"]` |
| `repo` | `string`, optional | Needed for repository commands unless `args` has `-R` or a URL. Appended as `-R owner/name` unless `args` already has `-R`/`--repo`; for `gh api`, sets the `{owner}/{repo}` placeholders |
| `input` | `string`, optional | `gh api` only: request body sent via `--input -`, e.g. a JSON object |

Examples:

```jsonc
// Edit a PR title
{ "repo": "maple-font", "args": ["api", "repos/{owner}/{repo}/pulls/882", "-X", "PATCH", "-f", "title=New title"] }
// Create an issue with a JSON body
{ "repo": "maple-font", "args": ["api", "repos/{owner}/{repo}/issues", "-X", "POST"], "input": "{\"title\":\"Bug\",\"labels\":[\"bug\"]}" }
// GraphQL
{ "args": ["api", "graphql", "-f", "query=query { viewer { login } }", "--jq", ".data.viewer.login"] }
```

### Environment

| Variable | Description |
| :--- | :--- |
| `GITHUB_OWNER` | Default owner for `repo` without `owner/` |
| `GIT_AUTHOR_NAME` / `GIT_AUTHOR_EMAIL` | Commit identity (default: `GITHUB_OWNER` / `<name>@users.noreply.github.com`) |
| `REPO_CACHE_DIR` | Clone cache (default: `<user cache dir>/gh-mini-mcp`) |
| `REPO_CACHE_TTL` | Keep unused clones this long (Go duration, default `4h`) |
| `REPO_CACHE_CHECK_INTERVAL` | How often expired clones are looked for and deleted (Go duration, default `1h`) |

`git`/`gh` child processes only receive an allowlist of host environment variables (`PATH`, `HOME`, locale, proxy and CA settings, `GH_*`/`GITHUB_TOKEN`, XDG dirs, …), so proxy secrets (`JWT_PRIVATE_KEY`, `GITHUB_CLIENT_SECRET`, `PASSWORD`, `AUTH_HMAC_SECRET`, …) never reach them.

The server identifies itself as `gh-mini-mcp`, title **GH Mini**, with an inline 32×32 PNG GitHub mark (data URI) as icon, so clients need no external fetch.

## Access control

Login to the MCP endpoint and repository access are separate:

- **Who can connect** is decided by the proxy's login providers. With GitHub OAuth, create an OAuth App with the callback URL `<EXTERNAL_URL>/.auth/github/callback` and set `GITHUB_ALLOWED_USERS` (exact, case-sensitive GitHub logins) and/or `GITHUB_ALLOWED_ORGS` (every member of those orgs/teams). **If neither is set, any GitHub account can log in** and use the host's `gh` session. The same applies to `GOOGLE_ALLOWED_*` and `OIDC_ALLOWED_*`; `PASSWORD`/`PASSWORD_HASH` adds password login.
- **What can be reached** is decided by the host's `gh` session (see [Tools](#tools)).

Single-user server (only you can log in; all your repositories and organizations are reachable):

```sh
# /etc/gh-mini-mcp/env
GITHUB_CLIENT_ID=...
GITHUB_CLIENT_SECRET=...
GITHUB_ALLOWED_USERS=your-login   # do not set GITHUB_ALLOWED_ORGS, PASSWORD*, GOOGLE_*, OIDC_*
GITHUB_OWNER=your-login
```

```sh
sudo -u ghmini env HOME=/var/lib/gh-mini-mcp GH_CONFIG_DIR=/var/lib/gh-mini-mcp/gh \
  gh auth login --hostname github.com --git-protocol https --scopes repo,read:org,workflow
```

Any MCP client can register through dynamic client registration, but it only gets a token after one of the allowed users logs in and approves the consent page. Password login and client registration are rate limited to 20 requests per minute per client IP; behind a reverse proxy set `--trusted-proxies` so the real client IP is used.

## systemd example

```ini
[Unit]
Description=gh-mini-mcp
Wants=network-online.target
After=network-online.target

[Service]
User=ghmini
Group=ghmini
# GITHUB_CLIENT_ID / GITHUB_CLIENT_SECRET / GITHUB_ALLOWED_USERS (see Access control), GITHUB_OWNER, ...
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
  --external-url https://gh-mini-mcp.example.com \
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
