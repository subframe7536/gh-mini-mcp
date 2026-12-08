package ghmini

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
)

func TestResolveRepo(t *testing.T) {
	allow := parseAllowlist("maple-font")
	full, name, err := resolveRepo("maple-font", "subframe7536", allow)
	if err != nil || full != "subframe7536/maple-font" || name != "maple-font" {
		t.Fatalf("unexpected resolveRepo: %s %s %v", full, name, err)
	}
	if full, _, err := resolveRepo("subframe7536/maple-font.git", "", nil); err != nil || full != "subframe7536/maple-font" {
		t.Fatalf("unexpected owner/name resolve: %s %v", full, err)
	}
	if _, _, err := resolveRepo("other", "subframe7536", allow); err == nil {
		t.Fatal("expected allowlist error")
	}
	for _, bad := range []string{"../etc", "a/b/c", "owner/..", "x y", "name"} {
		if _, _, err := resolveRepo(bad, "", nil); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestValidateGhArgs(t *testing.T) {
	if err := validateGhArgs([]string{"pr", "list"}); err != nil {
		t.Fatalf("unexpected validateGhArgs error: %v", err)
	}
	for _, bad := range [][]string{nil, {"auth", "token"}, {"api", "user"}, {"repo", "delete", "x"}} {
		if err := validateGhArgs(bad); err == nil {
			t.Fatalf("expected error for %v", bad)
		}
	}
}

func TestChildEnvStripsProxySecrets(t *testing.T) {
	t.Setenv("GITHUB_CLIENT_SECRET", "s3cret")
	t.Setenv("PASSWORD", "pw")
	t.Setenv("GH_CONFIG_DIR", "/tmp/gh")
	env := strings.Join(childEnv([]string{"EXTRA=1"}), "\n")
	if strings.Contains(env, "s3cret") || strings.Contains(env, "PASSWORD=") {
		t.Fatalf("proxy secrets leaked into child env")
	}
	if !strings.Contains(env, "GH_CONFIG_DIR=/tmp/gh") || !strings.Contains(env, "EXTRA=1") {
		t.Fatalf("expected regular and extra variables to be kept")
	}
}

func TestServerMetadataAndTools(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := NewServer(ctx, Config{CacheDir: t.TempDir(), CacheTTL: time.Hour, Owner: "o"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.NewInProcessClient(s)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	init, err := c.Initialize(ctx, mcp.InitializeRequest{Params: mcp.InitializeParams{ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION}})
	if err != nil {
		t.Fatal(err)
	}
	if init.ServerInfo.Name != Name || init.ServerInfo.Title != Title || init.ServerInfo.Version != Version {
		t.Fatalf("unexpected serverInfo: %+v", init.ServerInfo)
	}
	if len(init.ServerInfo.Icons) != 1 || init.ServerInfo.Icons[0].Src != IconURL {
		t.Fatalf("unexpected icons: %+v", init.ServerInfo.Icons)
	}
	list, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "apply_patch,gh_cli" {
		t.Fatalf("unexpected tools: %v", names)
	}

	call := func(name string, args map[string]any) *mcp.CallToolResult {
		req := mcp.CallToolRequest{}
		req.Params.Name = name
		req.Params.Arguments = args
		res, err := c.CallTool(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"gh_cli", map[string]any{"args": []any{"auth", "token"}}, "not allowed"},
		{"gh_cli", map[string]any{"args": []any{"repo", "delete", "x"}}, "only allows"},
		{"apply_patch", map[string]any{"repo": "x", "commit_message": "m"}, "required"},
		{"apply_patch", map[string]any{"repo": "x", "patch": "p", "commit_message": "m", "create_branch": true}, "branch is required"},
		{"apply_patch", map[string]any{"repo": "../x", "patch": "p", "commit_message": "m"}, "invalid repository"},
	} {
		res := call(tc.name, tc.args)
		text := res.Content[0].(mcp.TextContent).Text
		if !res.IsError || !strings.Contains(text, tc.want) {
			t.Fatalf("%s %v: expected error containing %q, got isError=%v %q", tc.name, tc.args, tc.want, res.IsError, text)
		}
	}
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newTestRemote(t *testing.T) (cache *repoCache, bare string) {
	t.Helper()
	root := t.TempDir()
	bare = filepath.Join(root, "remote.git")
	mustGit(t, root, "init", "--quiet", "--bare", bare)
	mustGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	work := filepath.Join(root, "work")
	mustGit(t, root, "init", "--quiet", work)
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, work, "add", ".")
	mustGit(t, work, "commit", "--quiet", "-m", "init")
	mustGit(t, work, "push", "--quiet", "file://"+bare, "HEAD:refs/heads/main")

	cache = newRepoCache(filepath.Join(root, "cache"), time.Hour, []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=bot", "GIT_AUTHOR_EMAIL=bot@example.com",
		"GIT_COMMITTER_NAME=bot", "GIT_COMMITTER_EMAIL=bot@example.com",
	})
	cache.remoteURL = func(string) string { return "file://" + bare }
	return cache, bare
}

const editReadme1 = `diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1 +1 @@
-hello
+hello world
`

const editReadme2 = `diff --git a/README.md b/README.md
--- a/README.md
+++ b/README.md
@@ -1 +1 @@
-hello world
+hello again
`

const addFile = `diff --git a/new.txt b/new.txt
new file mode 100644
--- /dev/null
+++ b/new.txt
@@ -0,0 +1 @@
+new
`

func TestApplyPatchCachedClone(t *testing.T) {
	cache, bare := newTestRemote(t)
	ctx := context.Background()
	const repo = "owner/repo"

	out, err := cache.applyPatch(ctx, repo, applyPatchInput{Patch: editReadme1, CommitMessage: "first"})
	if err != nil {
		t.Fatalf("first apply: %v", err)
	}
	if !strings.Contains(out, "fresh clone") || !strings.Contains(out, "owner/repo@main") {
		t.Fatalf("unexpected first output: %s", out)
	}

	// Second call must reuse the cached clone and build on the pushed commit.
	out, err = cache.applyPatch(ctx, repo, applyPatchInput{Patch: editReadme2, CommitMessage: "second"})
	if err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if !strings.Contains(out, "reused cached clone") {
		t.Fatalf("expected cache reuse: %s", out)
	}
	if got := mustGit(t, bare, "show", "main:README.md"); got != "hello again" {
		t.Fatalf("remote README = %q", got)
	}
	if got := mustGit(t, bare, "log", "--format=%s|%an", "main"); got != "second|bot\nfirst|bot\ninit|t" {
		t.Fatalf("remote log = %q", got)
	}

	// A failing patch must not poison the cache for the next call.
	if _, err := cache.applyPatch(ctx, repo, applyPatchInput{Patch: editReadme1, CommitMessage: "stale"}); err == nil || !strings.Contains(err.Error(), "git apply failed") {
		t.Fatalf("expected git apply failure, got %v", err)
	}

	// create_branch starts from the default branch and pushes a new branch.
	if _, err := cache.applyPatch(ctx, repo, applyPatchInput{Branch: "feature", CreateBranch: true, Patch: addFile, CommitMessage: "feat"}); err != nil {
		t.Fatalf("create branch apply: %v", err)
	}
	if got := mustGit(t, bare, "show", "feature:new.txt"); got != "new" {
		t.Fatalf("feature new.txt = %q", got)
	}
	if got := mustGit(t, bare, "show", "main:README.md"); got != "hello again" {
		t.Fatalf("main changed unexpectedly: %q", got)
	}
	if _, err := cache.applyPatch(ctx, repo, applyPatchInput{Branch: "feature", CreateBranch: true, Patch: addFile, CommitMessage: "again"}); err == nil {
		t.Fatal("expected error when creating an existing branch")
	}
	if _, err := cache.applyPatch(ctx, repo, applyPatchInput{Branch: "missing", Patch: addFile, CommitMessage: "x"}); err == nil {
		t.Fatal("expected error for missing branch without create_branch")
	}
	if _, err := cache.applyPatch(ctx, repo, applyPatchInput{Branch: "--upload-pack=evil", Patch: addFile, CommitMessage: "x"}); err == nil {
		t.Fatal("expected invalid branch name error")
	}
}

func TestEvictExpired(t *testing.T) {
	dir := t.TempDir()
	cache := newRepoCache(dir, 4*time.Hour, nil)
	now := time.Now()
	for name, age := range map[string]time.Duration{"o/fresh": time.Hour, "o/stale": 5 * time.Hour, "p/stale": 5 * time.Hour} {
		gitDir := filepath.Join(cache.repoDir(name), ".git")
		if err := os.MkdirAll(gitDir, 0o700); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(gitDir, lastUsedMarker)
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(marker, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	removed := cache.evictExpired(now)
	if len(removed) != 2 {
		t.Fatalf("removed = %v", removed)
	}
	if _, err := os.Stat(cache.repoDir("o/fresh")); err != nil {
		t.Fatalf("fresh clone was evicted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "p")); !os.IsNotExist(err) {
		t.Fatalf("empty owner dir not removed: %v", err)
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("GITHUB_OWNER", "me")
	t.Setenv("GIT_AUTHOR_NAME", "")
	t.Setenv("GIT_AUTHOR_EMAIL", "")
	t.Setenv("REPO_CACHE_DIR", "/tmp/x")
	t.Setenv("REPO_CACHE_TTL", "90m")
	t.Setenv("REPO_CACHE_CHECK_INTERVAL", "")
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthorName != "me" || cfg.AuthorEmail != "me@users.noreply.github.com" || cfg.CacheDir != "/tmp/x" || cfg.CacheTTL != 90*time.Minute {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.CacheCheckInterval != time.Hour {
		t.Fatalf("default check interval = %v, want 1h", cfg.CacheCheckInterval)
	}
	t.Setenv("REPO_CACHE_CHECK_INTERVAL", "15m")
	if cfg, err = ConfigFromEnv(); err != nil || cfg.CacheCheckInterval != 15*time.Minute {
		t.Fatalf("check interval = %v, err = %v", cfg.CacheCheckInterval, err)
	}
	for env, bad := range map[string]string{"REPO_CACHE_TTL": "-1h", "REPO_CACHE_CHECK_INTERVAL": "soon"} {
		t.Setenv(env, bad)
		if _, err := ConfigFromEnv(); err == nil {
			t.Fatalf("expected error for %s=%s", env, bad)
		}
		t.Setenv(env, "")
	}
}

func TestServerPeriodicEviction(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "o", "stale", ".git")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := NewServer(ctx, Config{CacheDir: dir, CacheTTL: time.Hour, CacheCheckInterval: 20 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	// The startup sweep removes the clone without a last-used marker.
	if _, err := os.Stat(filepath.Dir(stale)); !os.IsNotExist(err) {
		t.Fatalf("stale clone not removed at startup: %v", err)
	}
	// A clone that expires later is removed by the periodic check.
	marker := filepath.Join(dir, "o", "later", ".git", lastUsedMarker)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "o", "later")); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expired clone not removed by periodic check")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
