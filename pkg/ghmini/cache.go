package ghmini

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const lastUsedMarker = "gh-mini-mcp-last-used"

type applyPatchInput struct {
	Repo          string
	Branch        string
	CreateBranch  bool
	Patch         string
	CommitMessage string
}

// repoCache keeps one blobless clone per repository under dir and reuses it
// across apply_patch calls. Clones unused for longer than ttl are deleted.
// Git authenticates with the host's gh session via "gh auth git-credential".
type repoCache struct {
	dir               string
	ttl               time.Duration
	gitEnv            []string
	remoteURL         func(fullName string) string
	allowFileProtocol bool

	mu    sync.Mutex
	locks map[string]*repoLock
}

// repoLock serializes work on one clone. refs counts holders and waiters so
// the entry is only dropped from repoCache.locks when nobody can still use it.
type repoLock struct {
	mu   sync.Mutex
	refs int
}

func newRepoCache(dir string, ttl time.Duration, gitEnv []string) *repoCache {
	return &repoCache{
		dir:    dir,
		ttl:    ttl,
		gitEnv: gitEnv,
		remoteURL: func(fullName string) string {
			return "https://github.com/" + fullName + ".git"
		},
		locks: make(map[string]*repoLock),
	}
}

func (c *repoCache) lock(fullName string) func() {
	c.mu.Lock()
	l, ok := c.locks[fullName]
	if !ok {
		l = &repoLock{}
		c.locks[fullName] = l
	}
	l.refs++
	c.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		c.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(c.locks, fullName)
		}
		c.mu.Unlock()
	}
}

func (c *repoCache) repoDir(fullName string) string {
	return filepath.Join(c.dir, filepath.FromSlash(fullName))
}

func (c *repoCache) git(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	baseArgs := []string{
		"-c", "credential.helper=",
		"-c", "credential.helper=!gh auth git-credential",
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
	}
	if !c.allowFileProtocol {
		baseArgs = append(baseArgs, "-c", "protocol.file.allow=never")
	}
	full := append(baseArgs, args...)
	return runCmd(ctx, dir, c.gitEnv, stdin, "git", full...)
}

func (c *repoCache) isFresh(dir string, now time.Time) bool {
	fi, err := os.Stat(filepath.Join(dir, ".git", lastUsedMarker))
	return err == nil && now.Sub(fi.ModTime()) <= c.ttl
}

func touch(dir string) {
	p := filepath.Join(dir, ".git", lastUsedMarker)
	now := time.Now()
	if err := os.Chtimes(p, now, now); err != nil {
		_ = os.WriteFile(p, nil, 0o600)
	}
}

// evictExpired deletes cached clones whose last use is older than ttl.
func (c *repoCache) evictExpired(now time.Time) []string {
	var removed []string
	owners, _ := os.ReadDir(c.dir)
	for _, o := range owners {
		if !o.IsDir() || strings.HasPrefix(o.Name(), ".") {
			continue
		}
		repos, _ := os.ReadDir(filepath.Join(c.dir, o.Name()))
		for _, r := range repos {
			if !r.IsDir() || strings.HasPrefix(r.Name(), ".") {
				continue
			}
			fullName := o.Name() + "/" + r.Name()
			unlock := c.lock(fullName)
			if dir := c.repoDir(fullName); !c.isFresh(dir, now) {
				if err := os.RemoveAll(dir); err == nil {
					removed = append(removed, fullName)
				}
			}
			unlock()
		}
		_ = os.Remove(filepath.Join(c.dir, o.Name())) // only succeeds when empty
	}
	return removed
}

func validateBranch(ctx context.Context, branch string) error {
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	if out, err := runCmd(ctx, "", nil, "", "git", "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid branch name %q: %s", branch, strings.TrimSpace(out))
	}
	return nil
}

func (c *repoCache) applyPatch(ctx context.Context, fullName string, in applyPatchInput) (string, error) {
	branch := strings.TrimSpace(in.Branch)
	if branch != "" {
		if err := validateBranch(ctx, branch); err != nil {
			return "", err
		}
	}
	patch := in.Patch
	if !strings.HasSuffix(patch, "\n") {
		patch += "\n"
	}

	unlock := c.lock(fullName)
	defer unlock()

	dir := c.repoDir(fullName)
	state := "reused cached clone"
	if !c.isFresh(dir, time.Now()) {
		if err := os.RemoveAll(dir); err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return "", err
		}
		if out, err := c.git(ctx, "", "", "clone", "--quiet", "--filter=blob:none", "--no-checkout", c.remoteURL(fullName), dir); err != nil {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("git clone failed: %v\n%s", err, out)
		}
		state = "fresh clone"
	} else {
		if out, err := c.git(ctx, dir, "", "fetch", "--quiet", "--prune", "origin"); err != nil {
			return "", fmt.Errorf("git fetch failed: %v\n%s", err, out)
		}
		_, _ = c.git(ctx, dir, "", "remote", "set-head", "origin", "--auto")
	}
	touch(dir)

	head, err := c.git(ctx, dir, "", "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", fmt.Errorf("cannot determine default branch: %v\n%s", err, head)
	}
	defaultBranch := strings.TrimPrefix(strings.TrimSpace(head), "origin/")
	target := branch
	if target == "" {
		target = defaultBranch
	}
	remoteHas := func(b string) bool {
		_, err := c.git(ctx, dir, "", "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+b)
		return err == nil
	}
	base := "origin/" + target
	if in.CreateBranch {
		if remoteHas(target) {
			return "", fmt.Errorf("branch %q already exists on %s; omit create_branch to commit on top of it", target, fullName)
		}
		base = "origin/" + defaultBranch
	} else if !remoteHas(target) {
		return "", fmt.Errorf("branch %q not found on %s; set create_branch to create it from %s", target, fullName, defaultBranch)
	}

	// Always start from a pristine copy of the up-to-date remote branch.
	if out, err := c.git(ctx, dir, "", "checkout", "--quiet", "--force", "--no-track", "-B", target, base); err != nil {
		return "", fmt.Errorf("git checkout failed: %v\n%s", err, out)
	}
	if out, err := c.git(ctx, dir, "", "clean", "-ffdx", "--quiet"); err != nil {
		return "", fmt.Errorf("git clean failed: %v\n%s", err, out)
	}

	if out, err := c.git(ctx, dir, patch, "apply", "--whitespace=nowarn"); err != nil {
		return "", fmt.Errorf("git apply failed: %v\n%s", err, out)
	}
	if out, err := c.git(ctx, dir, "", "add", "-A"); err != nil {
		return "", fmt.Errorf("git add failed: %v\n%s", err, out)
	}
	if status, _ := c.git(ctx, dir, "", "status", "--porcelain"); strings.TrimSpace(status) == "" {
		return "", fmt.Errorf("patch produced no changes")
	}
	if out, err := c.git(ctx, dir, "", "commit", "--quiet", "-m", in.CommitMessage); err != nil {
		return "", fmt.Errorf("git commit failed: %v\n%s", err, out)
	}
	if out, err := c.git(ctx, dir, "", "push", "--quiet", "origin", "HEAD:refs/heads/"+target); err != nil {
		return "", fmt.Errorf("git push failed: %v\n%s", err, out)
	}
	touch(dir)

	sha, _ := c.git(ctx, dir, "", "rev-parse", "--short", "HEAD")
	stat, _ := c.git(ctx, dir, "", "show", "--stat", "--format=%h %s", "HEAD")
	return fmt.Sprintf("Pushed %s to %s@%s (%s)\n%s", strings.TrimSpace(sha), fullName, target, state, stat), nil
}
