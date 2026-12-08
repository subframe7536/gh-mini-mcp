// Package ghmini implements the built-in "gh-mini" MCP backend: two tools for
// driving GitHub from an LLM client with the host's authenticated gh session.
//
//   - apply_patch: apply a unified diff to a cached clone and push a commit.
//   - gh_cli: run allowlisted gh subcommands without a shell.
package ghmini

import (
	"bytes"
	"context"
	"fmt"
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
	maxGhOutput               = 32768
)

// Version is the gh-mini version. Release builds override it with
// -ldflags "-X github.com/sigbit/mcp-auth-proxy/v2/pkg/ghmini.Version=<version>".
var Version = "0.4.0"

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
	cache := newRepoCache(cfg.CacheDir, cfg.CacheTTL, []string{
		"GIT_TERMINAL_PROMPT=0",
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
		mcp.WithDescription("Run allowlisted gh CLI subcommands (issue, pr, run, workflow, release, repo view/list) on the host."),
		mcp.WithString("repo", mcp.Description("Optional repository, e.g. maple-font or subframe7536/maple-font")),
		mcp.WithArray("args", mcp.Required(), mcp.WithStringItems(), mcp.Description("gh CLI arguments, e.g. ['pr', 'list'] or ['run', 'view', '12345']")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetStringSlice("args", nil)
		if err := validateGhArgs(args); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		args = append([]string(nil), args...)
		if repo := strings.TrimSpace(req.GetString("repo", "")); repo != "" {
			fullName, _, err := resolveRepo(repo, cfg.Owner, cfg.AllowedRepos)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if !hasRepoFlag(args) {
				args = append(args, "-R", fullName)
			}
		}
		out, err := runCmd(ctx, "", nil, "", "gh", args...)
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
}

func validateGhArgs(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("args is required")
	}
	sub := args[0]
	if !allowedGhSubcommands[sub] {
		return fmt.Errorf("subcommand %q is not allowed (allowed: issue, pr, run, workflow, release, repo)", sub)
	}
	if sub == "repo" && (len(args) < 2 || (args[1] != "view" && args[1] != "list")) {
		return fmt.Errorf("gh repo only allows 'view' or 'list'")
	}
	return nil
}

func hasRepoFlag(args []string) bool {
	for _, a := range args {
		if a == "-R" || a == "--repo" || strings.HasPrefix(a, "--repo=") {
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

// proxySecretEnv lists environment variables that configure the auth proxy and
// must not leak into git or gh child processes.
var proxySecretEnv = map[string]bool{
	"AUTH_HMAC_SECRET":     true,
	"GITHUB_CLIENT_ID":     true,
	"GITHUB_CLIENT_SECRET": true,
	"GITHUB_ALLOWED_USERS": true,
	"GITHUB_ALLOWED_ORGS":  true,
	"GOOGLE_CLIENT_ID":     true,
	"GOOGLE_CLIENT_SECRET": true,
	"OIDC_CLIENT_ID":       true,
	"OIDC_CLIENT_SECRET":   true,
	"PASSWORD":             true,
	"PASSWORD_HASH":        true,
	"PROXY_BEARER_TOKEN":   true,
	"PROXY_HEADERS":        true,
	"REPOSITORY_DSN":       true,
}

// childEnv returns the current environment without proxy secrets, plus extra.
func childEnv(extra []string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra))
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if !proxySecretEnv[key] {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}

func runCmd(ctx context.Context, dir string, extraEnv []string, stdin string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = childEnv(extraEnv)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}
