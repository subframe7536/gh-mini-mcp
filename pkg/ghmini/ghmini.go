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
	ghWorkDir := filepath.Join(cfg.CacheDir, ".gh-workdir")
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
		if err := validateGhAllowedRepos(args, cfg.Owner, cfg.AllowedRepos); err != nil {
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
		var extraEnv []string
		if repo := strings.TrimSpace(req.GetString("repo", "")); repo != "" {
			fullName, _, err := resolveRepo(repo, cfg.Owner, cfg.AllowedRepos)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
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

// releaseCreateBoolFlags are boolean flags accepted by `gh release create`,
// used to distinguish flag values from extra positional file upload arguments.
var releaseCreateBoolFlags = map[string]bool{
	"-d": true, "--draft": true,
	"-p": true, "--prerelease": true,
	"--generate-notes": true, "--latest": true,
	"--verify-tag": true, "--fail-on-no-commits": true,
	"--notes-from-tag": true, "-h": true, "--help": true,
}

// validateGhSubcommandArgs rejects flags and arguments that read or write local
// host files or target another host across non-api gh subcommands.
func validateGhSubcommandArgs(sub, action string, args []string) error {
	disallowF := sub == "issue" || sub == "pr" || sub == "release"
	checkFieldFile := func(v string) error {
		if _, value, ok := strings.Cut(v, "="); ok && strings.HasPrefix(value, "@") {
			return fmt.Errorf("gh %s %s: reading values from files (%q) is not allowed", sub, action, v)
		}
		return nil
	}

	positional := 0
	afterDoubleDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if afterDoubleDash {
			positional++
			continue
		}
		if a == "--" {
			afterDoubleDash = true
			continue
		}
		switch {
		case a == "--hostname" || strings.HasPrefix(a, "--hostname="):
			return fmt.Errorf("gh %s %s: --hostname is not allowed", sub, action)
		case a == "--body-file" || strings.HasPrefix(a, "--body-file="):
			return fmt.Errorf("gh %s %s: --body-file is not allowed; pass content inline with --body", sub, action)
		case a == "--notes-file" || strings.HasPrefix(a, "--notes-file="):
			return fmt.Errorf("gh %s %s: --notes-file is not allowed; pass content inline with --notes", sub, action)
		case a == "--output" || strings.HasPrefix(a, "--output="):
			return fmt.Errorf("gh %s %s: --output is not allowed", sub, action)
		case a == "--dir" || strings.HasPrefix(a, "--dir="):
			return fmt.Errorf("gh %s %s: --dir is not allowed", sub, action)
		case sub == "workflow" && (a == "--field" || strings.HasPrefix(a, "--field=")):
			val := strings.TrimPrefix(a, "--field=")
			if a == "--field" {
				if i+1 >= len(args) {
					return fmt.Errorf("gh workflow %s: --field needs a value", action)
				}
				i++
				val = args[i]
			}
			if err := checkFieldFile(val); err != nil {
				return err
			}
		case strings.HasPrefix(a, "--"):
			if sub == "release" && action == "create" && !strings.Contains(a, "=") && !releaseCreateBoolFlags[a] {
				i++
			}
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				c := a[j]
				if c == 'O' || c == 'D' {
					return fmt.Errorf("gh %s %s: -%c is not allowed", sub, action, c)
				}
				if c == 'F' {
					if disallowF {
						return fmt.Errorf("gh %s %s: -F (reading from local files) is not allowed", sub, action)
					}
					if sub == "workflow" {
						val := a[j+1:]
						if val == "" {
							if i+1 >= len(args) {
								return fmt.Errorf("gh workflow %s: -F needs a value", action)
							}
							i++
							val = args[i]
						}
						if err := checkFieldFile(val); err != nil {
							return err
						}
						break
					}
				}
			}
			if sub == "release" && action == "create" && len(a) == 2 && !releaseCreateBoolFlags[a] {
				i++
			}
		default:
			positional++
		}
	}
	if sub == "release" && action == "create" && positional > 1 {
		return fmt.Errorf("gh release create: uploading local files as release assets is not allowed")
	}
	return nil
}

// validateGhAllowedRepos enforces cfg.AllowedRepos against repository
// references passed directly inside args (-R/--repo, URLs, gh repo view
// positional args, and explicit repos/<owner>/<repo> gh api endpoints).
func validateGhAllowedRepos(args []string, defaultOwner string, allowlist map[string]struct{}) error {
	if len(allowlist) == 0 || len(args) == 0 {
		return nil
	}
	validateRef := func(raw string) error {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			return nil
		}
		if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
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

	sub := args[0]
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			for _, rem := range args[i+1:] {
				if strings.HasPrefix(rem, "http://") || strings.HasPrefix(rem, "https://") {
					if err := validateRef(rem); err != nil {
						return err
					}
				}
			}
			break
		}
		switch {
		case a == "-R" || a == "--repo":
			if i+1 >= len(args) {
				return fmt.Errorf("%s needs a value", a)
			}
			i++
			if err := validateRef(args[i]); err != nil {
				return err
			}
		case strings.HasPrefix(a, "--repo="):
			if err := validateRef(strings.TrimPrefix(a, "--repo=")); err != nil {
				return err
			}
		case strings.HasPrefix(a, "-R") && len(a) > 2:
			if err := validateRef(strings.TrimPrefix(a, "-R")); err != nil {
				return err
			}
		case strings.HasPrefix(a, "http://") || strings.HasPrefix(a, "https://"):
			if err := validateRef(a); err != nil {
				return err
			}
		}
	}

	if sub == "repo" && len(args) >= 3 && args[1] == "view" {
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

	if sub == "api" {
		for i := 1; i < len(args); i++ {
			a := args[i]
			if a == "--" {
				if i+1 < len(args) {
					if err := validateAPIEndpointRepo(args[i+1], defaultOwner, allowlist); err != nil {
						return err
					}
				}
				break
			}
			if strings.HasPrefix(a, "-") {
				if !strings.Contains(a, "=") && len(a) == 2 && ghAPIValueShorthands[a[1]] {
					i++
				} else if a == "--field" || a == "--raw-field" || a == "--header" || a == "--method" || a == "--jq" || a == "--template" || a == "--preview" || a == "--input" || a == "--cache" {
					i++
				}
				continue
			}
			if err := validateAPIEndpointRepo(a, defaultOwner, allowlist); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

func validateAPIEndpointRepo(endpoint, defaultOwner string, allowlist map[string]struct{}) error {
	clean := strings.TrimPrefix(endpoint, "/")
	if !strings.HasPrefix(clean, "repos/") {
		return nil
	}
	parts := strings.Split(clean, "/")
	if len(parts) < 3 {
		return nil
	}
	owner, repo := parts[1], parts[2]
	if owner == "{owner}" || repo == "{repo}" {
		return nil
	}
	_, _, err := resolveRepo(owner+"/"+repo, defaultOwner, allowlist)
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
		if a == "-R" || strings.HasPrefix(a, "-R") || a == "--repo" || strings.HasPrefix(a, "--repo=") {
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
		if _, ok := allowlist[repoName]; !ok {
			if _, okFull := allowlist[fullName]; !okFull {
				return "", "", fmt.Errorf("repository %q is not in ALLOWED_REPOS", fullName)
			}
		}
	}
	return fullName, repoName, nil
}

// allowedChildEnv is the allowlist of host environment variables passed to git
// and gh child processes so proxy secrets (JWT_PRIVATE_KEY, AUTH_HMAC_SECRET,
// OAuth client secrets, passwords, DB DSNs, etc.) never leak.
var allowedChildEnv = map[string]bool{
	"PATH":                  true,
	"HOME":                  true,
	"USER":                  true,
	"LOGNAME":               true,
	"TMPDIR":                true,
	"TEMP":                  true,
	"TMP":                   true,
	"LANG":                  true,
	"LC_ALL":                true,
	"LC_CTYPE":              true,
	"TERM":                  true,
	"TZ":                    true,
	"NO_COLOR":              true,
	"CLICOLOR":              true,
	"HTTP_PROXY":            true,
	"HTTPS_PROXY":           true,
	"NO_PROXY":              true,
	"ALL_PROXY":             true,
	"http_proxy":            true,
	"https_proxy":           true,
	"no_proxy":              true,
	"all_proxy":             true,
	"SSL_CERT_FILE":         true,
	"SSL_CERT_DIR":          true,
	"CURL_CA_BUNDLE":        true,
	"SSH_AUTH_SOCK":         true,
	"GITHUB_TOKEN":          true,
	"GH_TOKEN":              true,
	"GH_HOST":               true,
	"GH_CONFIG_DIR":         true,
	"GH_PROMPT_DISABLED":    true,
	"GH_NO_UPDATE_NOTIFIER": true,
	"GH_PAGER":              true,
	"GH_FORCE_TTY":          true,
	"GH_DEBUG":              true,
	"PAGER":                 true,
	"EDITOR":                true,
	"VISUAL":                true,
	"XDG_CONFIG_HOME":       true,
	"XDG_CACHE_HOME":        true,
	"XDG_DATA_HOME":         true,
	"XDG_STATE_HOME":        true,
	"XDG_RUNTIME_DIR":       true,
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
