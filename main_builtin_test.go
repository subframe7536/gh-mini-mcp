package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sigbit/mcp-auth-proxy/v2/pkg/ghmini"
	mcpproxy "github.com/sigbit/mcp-auth-proxy/v2/pkg/mcp-proxy"
)

func noopRunner(gotTargets *[]string) proxyRunnerFunc {
	return func(listen string, tlsListen string, autoTLS bool, tlsHost string, tlsDirectoryURL string,
		tlsAcceptTOS bool, tlsCertFile string, tlsKeyFile string, dataPath string, repositoryBackend string,
		repositoryDSN string, externalURL string, googleClientID string, googleClientSecret string,
		googleAllowedUsers []string, googleAllowedWorkspaces []string, githubURL string, githubAPIURL string,
		githubClientID string, githubClientSecret string, githubAllowedUsers []string, githubAllowedOrgs []string,
		oidcConfigurationURL string, oidcClientID string, oidcClientSecret string, oidcScopes []string,
		oidcUserIDField string, oidcProviderName string, oidcAllowedUsers []string, oidcAllowedUsersGlob []string,
		oidcAllowedAttributes map[string][]string, oidcAllowedAttributesGlob map[string][]string, oidcPrompt string,
		noProviderAutoSelect bool, password string, passwordHash string, trustedProxy []string, proxyHeaders []string,
		proxyBearerToken string, forwardAuthorizationHeader bool, proxyTarget []string, httpStreamingOnly bool,
		headerMapping map[string]string, headerMappingBase string, consentTitle string, consentDescription string,
	) error {
		*gotTargets = proxyTarget
		return nil
	}
}

func TestNewRootCommand_BuiltinFlag(t *testing.T) {
	t.Setenv("BUILTIN_BACKEND", "")
	t.Cleanup(func() { mcpproxy.BuiltinBackend = "" })

	var targets []string
	cmd := newRootCommand(noopRunner(&targets))
	cmd.SetArgs([]string{"--builtin", "gh-mini"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if mcpproxy.BuiltinBackend != "gh-mini" || len(targets) != 0 {
		t.Fatalf("builtin=%q targets=%v", mcpproxy.BuiltinBackend, targets)
	}
}

func TestNewRootCommand_BuiltinFromEnv(t *testing.T) {
	t.Setenv("BUILTIN_BACKEND", "gh-mini")
	t.Cleanup(func() { mcpproxy.BuiltinBackend = "" })

	var targets []string
	cmd := newRootCommand(noopRunner(&targets))
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if mcpproxy.BuiltinBackend != "gh-mini" {
		t.Fatalf("builtin=%q", mcpproxy.BuiltinBackend)
	}
}

func TestNewRootCommand_Version(t *testing.T) {
	var targets []string
	cmd := newRootCommand(noopRunner(&targets))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--version"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "gh-mini-mcp "+ghmini.Version {
		t.Fatalf("version output = %q", got)
	}
}
