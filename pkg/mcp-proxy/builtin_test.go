package mcpproxy

import (
	"crypto/rsa"
	"errors"
	"net/http"
	"testing"

	"github.com/sigbit/mcp-auth-proxy/v2/pkg/proxy"
	"github.com/stretchr/testify/require"
)

func runWithTarget(t *testing.T, target []string) error {
	t.Helper()
	return Run(
		":0", ":0", false, "", "", false, "", "",
		t.TempDir(), "local", "",
		"http://localhost",
		"", "", nil, nil,
		"", "", "", "", nil, nil,
		"", "", "", nil, "", "", nil, nil, nil, nil, "",
		false, "", "", nil, nil, "", false,
		target, false, nil, "/userinfo", "", "",
	)
}

func TestRun_BuiltinBackend(t *testing.T) {
	originalNewProxyRouter := newProxyRouter
	t.Cleanup(func() {
		newProxyRouter = originalNewProxyRouter
		BuiltinBackend = ""
	})
	t.Setenv("REPO_CACHE_DIR", t.TempDir())

	var receivedHandler http.Handler
	newProxyRouter = func(externalURL string, proxyHandler http.Handler, publicKey *rsa.PublicKey, proxyHeaders http.Header, httpStreamingOnly bool, forwardAuthorizationHeader bool, headerMapping map[string]string, headerMappingBase string) (*proxy.ProxyRouter, error) {
		receivedHandler = proxyHandler
		return nil, errors.New("stop early")
	}

	BuiltinBackend = "gh-mini"
	err := runWithTarget(t, []string{"http://example.com"})
	require.ErrorContains(t, err, "cannot be combined with a proxy target")

	err = runWithTarget(t, nil)
	require.ErrorContains(t, err, "stop early")
	require.NotNil(t, receivedHandler)

	BuiltinBackend = "nope"
	err = runWithTarget(t, nil)
	require.ErrorContains(t, err, "unknown builtin backend")

	BuiltinBackend = ""
	err = runWithTarget(t, nil)
	require.ErrorContains(t, err, "proxy target must be specified")
}

func TestRun_BuiltinBackendRequiresOAuthAllowlist(t *testing.T) {
	t.Cleanup(func() { BuiltinBackend = "" })
	t.Setenv("REPO_CACHE_DIR", t.TempDir())
	BuiltinBackend = "gh-mini"

	err := Run(
		":0", ":0", false, "", "", false, "", "",
		t.TempDir(), "local", "",
		"http://localhost",
		"", "", nil, nil,
		"", "", "gh-client-id", "gh-client-secret", nil, nil,
		"", "", "", nil, "", "", nil, nil, nil, nil, "",
		false, "", "", nil, nil, "", false,
		nil, false, nil, "/userinfo", "", "",
	)
	require.ErrorContains(t, err, "GITHUB_ALLOWED_USERS")
}
