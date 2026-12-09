// Package ghmini implements the built-in "gh-mini" MCP backend: two tools for
// driving GitHub from an LLM client with the host's authenticated gh session.
//
//   - apply_patch: apply a unified diff to a cached clone and push a commit.
//   - gh_cli: run allowlisted gh subcommands (including guarded gh api) without a shell.
package ghmini

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const (
	// Name is the MCP serverInfo name of the built-in backend.
	Name = "gh-mini-mcp"
	// Title is the human-readable serverInfo title.
	Title = "GH Mini"
	// IconURL is an inline 32x32 PNG data URI (white circle + dark GitHub mark)
	// for both light/dark UI compatibility without external fetches.
	IconURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAYAAABzenr0AAAEQElEQVR42mNkIBH8////Pz55RkZGRlLMY6SGpZQ4holWlhOrl5EWFpMSGkz0sByfmYykWP7x48f3u/fuv7p33wHWu/cfiL148VKMgYGBQUJC/JWyosIrZyeH367Ojtr8/PyCxIYEIzGW//jx8/u8hYtPzp473/jLl6+8+HzKy8vzKTU54VxiXKw5Bwc7JyFHEHTAq1evX2bmFLy9dOWqFilBrqmhfnPG1Im8UpISUkQ5AJvlL168fB4SGcv48uUrCXLiXVxc7MXaFUsYxMXFJHA5ggmX5T9+/PyekVPwEWa5r4/nMRNjo0uELDU2MrgcHOh/hIGBgeHly1cSmbkF73/+/PkDV1pjxOWAaTPnHOifOMWBgYGBgZWV9df5U0f+sbOzc5w5e+7Shk1bPqooK/8TFRVhY2RkZHj9+vWv23fuMnl5uvNYWZgb/v3776+xhe33r1+/8jAwMDAUF+QeyEhLdsAWClgd8PHjx/cOrl4ssATHycn59eKZY1ykFLMWNk5v3r57JwJLmPt3b/vHz8cngO4AJmy+3713/1Xk1P7v3z/mL1++fibW8t+/f//68fMnB4z/+fMXvr17D1zBFg1YC6K9+w6wIvPTUxJP8PLy8BHrAFZWVra87IyzKGbuRzUTb0l49959cWR+UICfCqk5INDfVxeZf/vuPTGiHfDq9RsRZL6wsLAwqQ4QFBQQYmZm/oNUnogS7YB/f/+iiH/69OkTqQ748uXr579//7IgpSPiKyMhIcH3yPzLV68+JNUBl65cuYMaikLviHaAtpbmE2T+0uWrmEl1wNLlq36imfmUaAdYWVqgaD585Jhx74TJB/7+/feXkMX//v37N23G7AO7du+1QBa3sbL4jbM6Ri8LPn/+8snG0Y35x48fnHXVFUd27trDe/zkKUM1VZU7/r7eTw309QTMTI31kfWcOXf+0oULl95v2rJN4vqNm+rIctzc3F+O7N/1n4eHmxejIMJRpfIlJ8ad/vfvH9OKVWsk+ns7ZHW0ta7fun1Hpbtvov3mrdswEuX27bs+dPb026NbzsDAwJCaFH8G3XK8IcDAwMDw69evn8HhMQ9v3LyllpGWfCA5IVZv2co1l758+cIYGRaiJCsrI4usft/+g6fSs/PN0M3RUFe7tXblEnk2NjZ2bHUBC4yB7gg2Njb2mdMm8YRFxb2Yt2CxpZSkxMnQoABNBkYGRl4eXgzf8PHzcaCLSYiLP581fRIPLsuxttvQwbPnz5/6BITeVNHU/w/DR44eP4uu7tTpMxeQ1fgEhN589vz5U2xmktQsl5SQkFq7col8fk7mAW5u7i+4ogwmwsXF9TUvO+PA2pVL5CUlMFtDRLVecYHPn798Wr12/eHPn798Qpf78uXL51Vr1h369OnzR3xmENUvoEWzHFe8M1Gjf0dJx4SRmCihhcVEJ0JKQoMYvYzkJFJqOhgAXFZ0hnING+EAAAAASUVORK5CYII="

	defaultCacheTTL           = 4 * time.Hour
	defaultCacheCheckInterval = time.Hour
	defaultCmdTimeout         = 2 * time.Minute
	maxGhOutput               = 32768
	maxCmdOutput              = maxGhOutput + 4096
)

// Version is the gh-mini version. Release builds override it with
// -ldflags "-X github.com/sigbit/mcp-auth-proxy/v2/pkg/ghmini.Version=<version>".
var Version = "0.5.0"

// Config configures the gh-mini tools.
type Config struct {
	// Owner is the default owner for repo arguments without "owner/".
	Owner string
	// AllowedRepos optionally restricts repositories ("name" or "owner/name").
	AllowedRepos map[string]struct{}
	// AuthorName and AuthorEmail are used for apply_patch commits.
	AuthorName  string
	AuthorEmail string
	// CacheDir holds cached clones; CacheTTL is how long an unused clone is kept.
	CacheDir string
	CacheTTL time.Duration
	// CacheCheckInterval is how often expired clones are looked for and deleted.
	CacheCheckInterval time.Duration
}

// ConfigFromEnv reads GITHUB_OWNER, ALLOWED_REPOS, GIT_AUTHOR_NAME,
// GIT_AUTHOR_EMAIL, REPO_CACHE_DIR, REPO_CACHE_TTL and REPO_CACHE_CHECK_INTERVAL.
func ConfigFromEnv() (Config, error) {
	cfg := Config{
		Owner:              os.Getenv("GITHUB_OWNER"),
		AllowedRepos:       parseAllowlist(os.Getenv("ALLOWED_REPOS")),
		AuthorName:         os.Getenv("GIT_AUTHOR_NAME"),
		AuthorEmail:        os.Getenv("GIT_AUTHOR_EMAIL"),
		CacheDir:           os.Getenv("REPO_CACHE_DIR"),
		CacheTTL:           defaultCacheTTL,
		CacheCheckInterval: defaultCacheCheckInterval,
	}
	if cfg.AuthorName == "" {
		cfg.AuthorName = cfg.Owner
		if cfg.AuthorName == "" {
			cfg.AuthorName = Name
		}
	}
	if cfg.AuthorEmail == "" {
		cfg.AuthorEmail = cfg.AuthorName + "@users.noreply.github.com"
	}
	if cfg.CacheDir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			base = os.TempDir()
		}
		cfg.CacheDir = filepath.Join(base, Name)
	}
	for _, d := range []struct {
		env     string
		target  *time.Duration
		example string
	}{
		{"REPO_CACHE_TTL", &cfg.CacheTTL, "4h"},
		{"REPO_CACHE_CHECK_INTERVAL", &cfg.CacheCheckInterval, "1h"},
	} {
		v := os.Getenv(d.env)
		if v == "" {
			continue
		}
		parsed, err := time.ParseDuration(v)
		if err != nil || parsed <= 0 {
			return Config{}, fmt.Errorf("invalid %s %q (use a Go duration such as %s)", d.env, v, d.example)
		}
		*d.target = parsed
	}
	return cfg, nil
}

// NewServer builds the gh-mini MCP server. Expired clones are deleted at start
// and then every cfg.CacheCheckInterval (default hourly) until ctx is cancelled.
func NewServer(ctx context.Context, cfg Config) (*server.MCPServer, error) {
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = defaultCacheTTL
	}
	if cfg.CacheCheckInterval <= 0 {
		cfg.CacheCheckInterval = defaultCacheCheckInterval
	}
	if err := os.MkdirAll(cfg.CacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("create repo cache dir: %w", err)
	}
	absCacheDir, err := filepath.Abs(cfg.CacheDir)
	if err != nil {
		return nil, fmt.Errorf("resolve repo cache dir: %w", err)
	}
	ghWorkDir := filepath.Join(absCacheDir, ".gh-workdir")
	if err := os.MkdirAll(ghWorkDir, 0o700); err != nil {
		return nil, fmt.Errorf("create gh work dir: %w", err)
	}
	cache := newRepoCache(cfg.CacheDir, cfg.CacheTTL, []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=" + cfg.AuthorName,
		"GIT_AUTHOR_EMAIL=" + cfg.AuthorEmail,
		"GIT_COMMITTER_NAME=" + cfg.AuthorName,
		"GIT_COMMITTER_EMAIL=" + cfg.AuthorEmail,
	})
	cache.evictExpired(time.Now())
	go func() {
		ticker := time.NewTicker(cfg.CacheCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				cache.evictExpired(now)
			}
		}
	}()

	s := server.NewMCPServer(Name, Version,
		server.WithTitle(Title),
		server.WithIcons(mcp.Icon{Src: IconURL, MIMEType: "image/png"}),
		server.WithToolCapabilities(false),
		server.WithRecovery(),
	)
	s.AddTool(mcp.NewTool("apply_patch",
		mcp.WithDescription("Apply a unified diff patch to a GitHub repository and push a commit."),
		mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name, e.g. maple-font or subframe7536/maple-font")),
		mcp.WithString("branch", mcp.Description("Target branch (defaults to repository default branch)")),
		mcp.WithBoolean("create_branch", mcp.Description("Create the target branch from default branch before applying patch")),
		mcp.WithString("patch", mcp.Required(), mcp.Description("Unified diff (git diff format) to apply")),
		mcp.WithString("commit_message", mcp.Required(), mcp.Description("Git commit message")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		in := applyPatchInput{
			Repo:          req.GetString("repo", ""),
			Branch:        req.GetString("branch", ""),
			CreateBranch:  req.GetBool("create_branch", false),
			Patch:         req.GetString("patch", ""),
			CommitMessage: req.GetString("commit_message", ""),
		}
		if strings.TrimSpace(in.Patch) == "" || strings.TrimSpace(in.CommitMessage) == "" {
			return mcp.NewToolResultError("patch and commit_message are required"), nil
		}
		if in.CreateBranch && strings.TrimSpace(in.Branch) == "" {
			return mcp.NewToolResultError("branch is required when create_branch is true"), nil
		}
		fullName, _, err := resolveRepo(in.Repo, cfg.Owner, cfg.AllowedRepos)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		text, err := cache.applyPatch(ctx, fullName, in)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(text), nil
	})
	s.AddTool(mcp.NewTool("gh_cli",
		mcp.WithDescription("Run allowlisted gh CLI subcommands (issue, pr, run, workflow, release, repo view/list, api) on the host. "+
			"For gh api, use {owner}/{repo} placeholders with the repo argument, -f/-F fields or the input argument for a JSON body, and --jq to keep output small; reading or writing local files is not allowed."),
		mcp.WithString("repo", mcp.Description("Optional repository, e.g. maple-font or subframe7536/maple-font. Passed as -R, or for gh api as the {owner}/{repo} placeholder value")),
		mcp.WithArray("args", mcp.Required(), mcp.WithStringItems(), mcp.Description("gh CLI arguments, e.g. ['pr', 'list'], ['run', 'view', '12345'] or ['api', 'repos/{owner}/{repo}/pulls/1', '-X', 'PATCH', '-f', 'title=New title']")),
		mcp.WithString("input", mcp.Description("Optional request body for gh api (sent as --input -), e.g. a JSON object")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetStringSlice("args", nil)
		if err := validateGhArgs(args); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		var fullName string
		if repo := strings.TrimSpace(req.GetString("repo", "")); repo != "" {
			var err error
			if fullName, _, err = resolveRepo(repo, cfg.Owner, cfg.AllowedRepos); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
		}
		if err := validateGhAllowedRepos(args, cfg.Owner, cfg.AllowedRepos, fullName); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		args = append([]string(nil), args...)
		isAPI := args[0] == "api"
		input := req.GetString("input", "")
		if input != "" {
			if !isAPI {
				return mcp.NewToolResultError("input is only supported with gh api"), nil
			}
			if !hasInputFlag(args) {
				args = append(args, "--input", "-")
			}
		}
		// Keep gh from discovering a git repository above the isolated work dir.
		extraEnv := []string{"GIT_CEILING_DIRECTORIES=" + absCacheDir}
		if fullName != "" {
			switch {
			case isAPI:
				// gh api has no -R; GH_REPO fills the {owner}/{repo} placeholders.
				extraEnv = append(extraEnv, "GH_REPO="+fullName)
			case !hasRepoFlag(args):
				args = append(args, "-R", fullName)
			}
		}
		out, err := runCmd(ctx, ghWorkDir, extraEnv, input, "gh", args...)
		if len(out) > maxGhOutput {
			out = out[:maxGhOutput] + "\n... (truncated)"
		}
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("gh %s failed: %v\n%s", strings.Join(args, " "), err, out)), nil
		}
		return mcp.NewToolResultText(out), nil
	})
	return s, nil
}

// ServeStdio serves the gh-mini tools over stdio without authentication.
func ServeStdio(ctx context.Context) error {
	cfg, err := ConfigFromEnv()
	if err != nil {
		return err
	}
	s, err := NewServer(ctx, cfg)
	if err != nil {
		return err
	}
	return server.ServeStdio(s)
}

var allowedGhSubcommands = map[string]bool{
	"issue":    true,
	"pr":       true,
	"run":      true,
	"workflow": true,
	"release":  true,
	"repo":     true,
	"api":      true,
}

// allowedGhSubcommandActions restricts each non-api subcommand to actions that
// do not read or write local host files or mutate a local git checkout
// (excluding e.g. release download/upload, run download, pr checkout).
var allowedGhSubcommandActions = map[string]map[string]bool{
	"issue": {
		"list": true, "view": true, "create": true, "edit": true,
		"comment": true, "close": true, "reopen": true, "status": true,
		"pin": true, "unpin": true, "lock": true, "unlock": true,
		"transfer": true, "delete": true,
	},
	"pr": {
		"list": true, "view": true, "diff": true, "checks": true,
		"status": true, "create": true, "edit": true, "comment": true,
		"review": true, "merge": true, "close": true, "reopen": true,
		"ready": true, "lock": true, "unlock": true, "update-branch": true,
	},
	"run": {
		"list": true, "view": true, "rerun": true, "cancel": true,
		"watch": true, "delete": true,
	},
	"workflow": {
		"list": true, "view": true, "run": true, "enable": true, "disable": true,
	},
	"release": {
		"list": true, "view": true, "create": true, "edit": true,
		"delete": true, "delete-asset": true,
	},
	"repo": {
		"view": true, "list": true,
	},
}

func validateGhArgs(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("args is required")
	}
	sub := args[0]
	if !allowedGhSubcommands[sub] {
		return fmt.Errorf("subcommand %q is not allowed (allowed: issue, pr, run, workflow, release, repo, api)", sub)
	}
	if sub == "api" {
		return validateGhAPIArgs(args[1:])
	}
	if sub == "repo" && (len(args) < 2 || (args[1] != "view" && args[1] != "list")) {
		return fmt.Errorf("gh repo only allows 'view' or 'list'")
	}
	if len(args) < 2 {
		return fmt.Errorf("gh %s requires an action", sub)
	}
	action := args[1]
	if !allowedGhSubcommandActions[sub][action] {
		return fmt.Errorf("gh %s %q is not allowed", sub, action)
	}
	return validateGhSubcommandArgs(sub, action, args[2:])
}

// deniedGhLongFlags are long flags of non-api gh subcommands that read or
// write local host files or target another host.
var deniedGhLongFlags = map[string]string{
	"--hostname":   "--hostname is not allowed",
	"--body-file":  "--body-file is not allowed; pass content inline with --body",
	"--notes-file": "--notes-file is not allowed; pass content inline with --notes",
	"--recover":    "--recover is not allowed (it reads a local file)",
	"--output":     "--output is not allowed",
	"--dir":        "--dir is not allowed",
}

// releaseCreateValueFlags and releaseCreateValueShorthands are the flags of
// `gh release create` that take a value. Every other flag is treated as
// boolean, so an unknown flag can only over-count positional arguments
// (fail closed) and never hide a local file upload argument.
var releaseCreateValueFlags = map[string]bool{
	"--discussion-category": true,
	"--notes":               true,
	"--notes-start-tag":     true,
	"--target":              true,
	"--title":               true,
	"--repo":                true,
}

var releaseCreateValueShorthands = map[byte]bool{'n': true, 't': true, 'R': true}

// shortFlagValue returns the value of shorthand flag a[j] that takes a value,
// either the rest of the group (pflag also accepts "-X=value") or the next
// argument, and how many extra arguments were consumed.
func shortFlagValue(args []string, i, j int) (value string, consumed int, ok bool) {
	if rest := args[i][j+1:]; rest != "" {
		return strings.TrimPrefix(rest, "="), 0, true
	}
	if i+1 >= len(args) {
		return "", 0, false
	}
	return args[i+1], 1, true
}

// validateGhSubcommandArgs rejects flags and arguments that read or write local
// host files or target another host across non-api gh subcommands.
func validateGhSubcommandArgs(sub, action string, args []string) error {
	disallowF := sub == "issue" || sub == "pr" || sub == "release"
	releaseCreate := sub == "release" && action == "create"
	fail := func(format string, a ...any) error {
		return fmt.Errorf("gh %s %s: "+format, append([]any{sub, action}, a...)...)
	}
	checkFieldFile := func(v string) error {
		if _, value, ok := strings.Cut(v, "="); ok && strings.HasPrefix(value, "@") {
			return fail("reading values from files (%q) is not allowed", v)
		}
		return nil
	}

	positional := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			positional += len(args) - i - 1
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, value, hasValue := strings.Cut(a, "=")
			if msg, denied := deniedGhLongFlags[name]; denied {
				return fail("%s", msg)
			}
			isField := sub == "workflow" && name == "--field"
			if !isField && !(releaseCreate && releaseCreateValueFlags[name]) {
				continue
			}
			if !hasValue {
				if i+1 >= len(args) {
					return fail("%s needs a value", name)
				}
				i++
				value = args[i]
			}
			if isField {
				if err := checkFieldFile(value); err != nil {
					return err
				}
			}
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				c := a[j]
				if c == 'O' || c == 'D' {
					return fail("-%c is not allowed (pass values starting with '-' as --flag=value)", c)
				}
				if c == 'F' && disallowF {
					return fail("-F (reading from local files) is not allowed")
				}
				isField := sub == "workflow" && (c == 'F' || c == 'f')
				if !isField && c != 'R' && !(releaseCreate && releaseCreateValueShorthands[c]) {
					continue
				}
				value, consumed, ok := shortFlagValue(args, i, j)
				if !ok {
					return fail("-%c needs a value", c)
				}
				i += consumed
				if isField && c == 'F' {
					if err := checkFieldFile(value); err != nil {
						return err
					}
				}
				break
			}
		default:
			positional++
		}
	}
	if releaseCreate && positional > 1 {
		return fmt.Errorf("gh release create: uploading local files as release assets is not allowed")
	}
	return nil
}

// validateGhAllowedRepos enforces allowlist against repository references in
// args: -R/--repo (including grouped shorthands such as -cR), GitHub URLs,
// gh repo view positional args, and gh api endpoints. ghRepo is the resolved
// repo argument ("owner/name", may be empty) that fills gh api placeholders.
func validateGhAllowedRepos(args []string, defaultOwner string, allowlist map[string]struct{}, ghRepo string) error {
	if len(allowlist) == 0 || len(args) == 0 {
		return nil
	}
	if args[0] == "api" {
		return validateGhAPIAllowedRepos(args[1:], defaultOwner, allowlist, ghRepo)
	}
	validateRef := func(raw string) error {
		ref := strings.TrimSpace(raw)
		if isURL(ref) {
			u, err := url.Parse(ref)
			if err != nil {
				return fmt.Errorf("invalid repository URL %q", raw)
			}
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) < 2 {
				return fmt.Errorf("URL %q is not allowed when ALLOWED_REPOS is set", raw)
			}
			ref = parts[0] + "/" + parts[1]
		}
		_, _, err := resolveRepo(ref, defaultOwner, allowlist)
		return err
	}

	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			for _, rem := range args[i+1:] {
				if isURL(rem) {
					if err := validateRef(rem); err != nil {
						return err
					}
				}
			}
			i = len(args)
		case a == "--repo":
			if i+1 >= len(args) {
				return fmt.Errorf("--repo needs a value")
			}
			i++
			if err := validateRef(args[i]); err != nil {
				return err
			}
		case strings.HasPrefix(a, "--repo="):
			if err := validateRef(strings.TrimPrefix(a, "--repo=")); err != nil {
				return err
			}
		case strings.HasPrefix(a, "--"):
		case len(a) > 1 && a[0] == '-':
			j := strings.IndexByte(a, 'R')
			if j < 0 {
				continue
			}
			value, consumed, ok := shortFlagValue(args, i, j)
			if !ok {
				return fmt.Errorf("-R needs a value")
			}
			i += consumed
			if err := validateRef(value); err != nil {
				return err
			}
		case isURL(a):
			if err := validateRef(a); err != nil {
				return err
			}
		}
	}

	if args[0] == "repo" && len(args) >= 3 && args[1] == "view" {
		for i := 2; i < len(args); i++ {
			a := args[i]
			if a == "--" {
				if i+1 < len(args) {
					if err := validateRef(args[i+1]); err != nil {
						return err
					}
				}
				break
			}
			if strings.HasPrefix(a, "-") {
				if !strings.Contains(a, "=") && (a == "-b" || a == "--branch" || a == "-q" || a == "--jq" || a == "-t" || a == "--template" || a == "--json") {
					i++
				}
				continue
			}
			if err := validateRef(a); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func isURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// ghAPIBoolFlags and ghAPIValueFlags are the gh api long flags; ghAPIBoolShorthands
// and ghAPIValueShorthands the shorthand ones. They are used to locate the
// endpoint argument; unknown flags are rejected when ALLOWED_REPOS is set.
var ghAPIBoolFlags = map[string]bool{
	"--include": true, "--paginate": true, "--silent": true,
	"--slurp": true, "--verbose": true, "--help": true,
}

var ghAPIValueFlags = map[string]bool{
	"--cache": true, "--field": true, "--header": true, "--hostname": true,
	"--input": true, "--jq": true, "--method": true, "--preview": true,
	"--raw-field": true, "--template": true,
}

var ghAPIBoolShorthands = map[byte]bool{'i': true, 'h': true}

// ghAPIEndpoint returns the endpoint argument of gh api args (without "api").
func ghAPIEndpoint(args []string) (string, error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1], nil
			}
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, _, hasValue := strings.Cut(a, "=")
			switch {
			case ghAPIBoolFlags[name]:
			case ghAPIValueFlags[name]:
				if !hasValue {
					i++
				}
			default:
				return "", fmt.Errorf("gh api: unknown flag %q is not allowed when ALLOWED_REPOS is set", name)
			}
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				c := a[j]
				if ghAPIValueShorthands[c] {
					if j+1 == len(a) {
						i++
					}
					break
				}
				if !ghAPIBoolShorthands[c] {
					return "", fmt.Errorf("gh api: unknown flag -%c is not allowed when ALLOWED_REPOS is set", c)
				}
			}
		default:
			return a, nil
		}
	}
	return "", fmt.Errorf("gh api: endpoint is required")
}

// validateGhAPIAllowedRepos only allows repos/<owner>/<repo>/... endpoints of
// allowlisted repositories, so graphql, search, user/org endpoints, full URLs
// and path tricks cannot reach other repositories.
func validateGhAPIAllowedRepos(args []string, defaultOwner string, allowlist map[string]struct{}, ghRepo string) error {
	endpoint, err := ghAPIEndpoint(args)
	if err != nil {
		return err
	}
	path, _, _ := strings.Cut(endpoint, "?")
	path = strings.TrimPrefix(path, "/")
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[0] != "repos" {
		return fmt.Errorf("gh api: only repos/<owner>/<repo>/... endpoints are allowed when ALLOWED_REPOS is set (got %q)", endpoint)
	}
	if strings.ContainsAny(path, "%\\") {
		return fmt.Errorf("gh api: encoded or escaped endpoint paths are not allowed when ALLOWED_REPOS is set")
	}
	for _, p := range parts {
		if p == "." || p == ".." {
			return fmt.Errorf("gh api: relative endpoint paths are not allowed when ALLOWED_REPOS is set")
		}
	}
	owner, repo := parts[1], parts[2]
	if owner == "{owner}" || repo == "{repo}" {
		ghOwner, ghName, ok := strings.Cut(ghRepo, "/")
		if !ok {
			return fmt.Errorf("gh api: {owner}/{repo} placeholders require the repo argument when ALLOWED_REPOS is set")
		}
		if owner == "{owner}" {
			owner = ghOwner
		}
		if repo == "{repo}" {
			repo = ghName
		}
	}
	_, _, err = resolveRepo(owner+"/"+repo, defaultOwner, allowlist)
	return err
}

// ghAPIValueShorthands are gh api shorthand flags that take a value.
var ghAPIValueShorthands = map[byte]bool{'F': true, 'f': true, 'H': true, 'X': true, 'q': true, 't': true, 'p': true}

// validateGhAPIArgs rejects gh api arguments that read local files or target
// another host: -F/--field key=@file, --input other than "-", and --hostname.
func validateGhAPIArgs(args []string) error {
	checkField := func(v string) error {
		if _, value, ok := strings.Cut(v, "="); ok && strings.HasPrefix(value, "@") {
			return fmt.Errorf("gh api: reading values from files (%q) is not allowed; pass the value inline or use -f", v)
		}
		return nil
	}
	checkInput := func(v string) error {
		if v != "-" {
			return fmt.Errorf("gh api: --input only accepts '-' (use the input argument for the request body)")
		}
		return nil
	}
	next := func(i int, flag string) (string, error) {
		if i+1 >= len(args) {
			return "", fmt.Errorf("gh api: %s needs a value", flag)
		}
		return args[i+1], nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return nil
		case a == "--hostname" || strings.HasPrefix(a, "--hostname="):
			return fmt.Errorf("gh api: --hostname is not allowed")
		case a == "--input":
			v, err := next(i, a)
			if err != nil {
				return err
			}
			if err := checkInput(v); err != nil {
				return err
			}
			i++
		case strings.HasPrefix(a, "--input="):
			if err := checkInput(strings.TrimPrefix(a, "--input=")); err != nil {
				return err
			}
		case a == "--field":
			v, err := next(i, a)
			if err != nil {
				return err
			}
			if err := checkField(v); err != nil {
				return err
			}
			i++
		case strings.HasPrefix(a, "--field="):
			if err := checkField(strings.TrimPrefix(a, "--field=")); err != nil {
				return err
			}
		case strings.HasPrefix(a, "--"):
			// Other long flags; their values are not file references.
		case len(a) > 1 && a[0] == '-':
			// Shorthand flags, possibly combined (e.g. -iF key=@file).
			for j := 1; j < len(a); j++ {
				c := a[j]
				if !ghAPIValueShorthands[c] {
					continue
				}
				value := a[j+1:]
				if value == "" {
					v, err := next(i, "-"+string(c))
					if err != nil {
						return err
					}
					value = v
					i++
				}
				if c == 'F' {
					if err := checkField(value); err != nil {
						return err
					}
				}
				break
			}
		}
	}
	return nil
}

func hasInputFlag(args []string) bool {
	for _, a := range args {
		if a == "--input" || strings.HasPrefix(a, "--input=") {
			return true
		}
	}
	return false
}

func hasRepoFlag(args []string) bool {
	for _, a := range args {
		if a == "--repo" || strings.HasPrefix(a, "--repo=") ||
			(len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.IndexByte(a, 'R') > 0) {
			return true
		}
	}
	return false
}

var namePartRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func parseAllowlist(raw string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			set[item] = struct{}{}
		}
	}
	return set
}

func validNamePart(s string) bool {
	return namePartRe.MatchString(s) && s != "." && s != ".."
}

// resolveRepo turns "name" or "owner/name" into a validated "owner/name".
func resolveRepo(input, defaultOwner string, allowlist map[string]struct{}) (fullName, repoName string, err error) {
	input = strings.TrimSuffix(strings.TrimSpace(input), ".git")
	if input == "" {
		return "", "", fmt.Errorf("repo is required")
	}
	owner, name := defaultOwner, input
	if i := strings.Index(input, "/"); i >= 0 {
		owner, name = input[:i], input[i+1:]
	} else if owner == "" {
		return "", "", fmt.Errorf("repo must be owner/name when GITHUB_OWNER is not set")
	}
	if !validNamePart(owner) || !validNamePart(name) {
		return "", "", fmt.Errorf("invalid repository %q", input)
	}
	fullName, repoName = owner+"/"+name, name
	if len(allowlist) > 0 {
		_, okFull := allowlist[fullName]
		// A bare "name" entry only matches repositories of GITHUB_OWNER.
		_, okName := allowlist[repoName]
		okName = okName && defaultOwner != "" && strings.EqualFold(owner, defaultOwner)
		if !okFull && !okName {
			return "", "", fmt.Errorf("repository %q is not in ALLOWED_REPOS", fullName)
		}
	}
	return fullName, repoName, nil
}

// allowedChildEnv is the allowlist of host environment variables passed to git
// and gh child processes so proxy secrets (JWT_PRIVATE_KEY, AUTH_HMAC_SECRET,
// OAuth client secrets, passwords, DB DSNs, etc.) never leak.
var allowedChildEnv = map[string]bool{
	"PATH":                    true,
	"HOME":                    true,
	"USER":                    true,
	"LOGNAME":                 true,
	"TMPDIR":                  true,
	"TEMP":                    true,
	"TMP":                     true,
	"LANG":                    true,
	"LC_ALL":                  true,
	"LC_CTYPE":                true,
	"TERM":                    true,
	"TZ":                      true,
	"NO_COLOR":                true,
	"CLICOLOR":                true,
	"HTTP_PROXY":              true,
	"HTTPS_PROXY":             true,
	"NO_PROXY":                true,
	"ALL_PROXY":               true,
	"http_proxy":              true,
	"https_proxy":             true,
	"no_proxy":                true,
	"all_proxy":               true,
	"SSL_CERT_FILE":           true,
	"SSL_CERT_DIR":            true,
	"CURL_CA_BUNDLE":          true,
	"SSH_AUTH_SOCK":           true,
	"GITHUB_TOKEN":            true,
	"GH_TOKEN":                true,
	"GH_ENTERPRISE_TOKEN":     true,
	"GITHUB_ENTERPRISE_TOKEN": true,
	"GH_HOST":                 true,
	"GH_CONFIG_DIR":           true,
	"GH_PROMPT_DISABLED":      true,
	"GH_NO_UPDATE_NOTIFIER":   true,
	"GH_PAGER":                true,
	"GH_FORCE_TTY":            true,
	"PAGER":                   true,
	"EDITOR":                  true,
	"VISUAL":                  true,
	"XDG_CONFIG_HOME":         true,
	"XDG_CACHE_HOME":          true,
	"XDG_DATA_HOME":           true,
	"XDG_STATE_HOME":          true,
	"XDG_RUNTIME_DIR":         true,
}

// childEnv returns only allowlisted host environment variables, plus extra.
func childEnv(extra []string) []string {
	env := make([]string, 0, len(allowedChildEnv)+len(extra))
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if allowedChildEnv[key] {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

// limitedBuffer caps captured command output in memory while discarding excess
// bytes so a verbose child process cannot exhaust server memory.
type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
			b.truncated = true
		} else {
			b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

func runCmd(ctx context.Context, dir string, extraEnv []string, stdin string, name string, args ...string) (string, error) {
	cmdCtx := ctx
	var cancel context.CancelFunc
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > defaultCmdTimeout {
		cmdCtx, cancel = context.WithTimeout(ctx, defaultCmdTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(cmdCtx, name, args...)
	cmd.Dir = dir
	cmd.Env = childEnv(extraEnv)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out := &limitedBuffer{limit: maxCmdOutput}
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	return out.String(), err
}
