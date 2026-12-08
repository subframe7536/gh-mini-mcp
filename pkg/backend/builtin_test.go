package backend

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/sigbit/mcp-auth-proxy/v2/pkg/ghmini"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestBuiltinBackendServesGhMini(t *testing.T) {
	t.Setenv("REPO_CACHE_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	be, err := NewBuiltinBackend(zap.NewNop(), BuiltinGhMini)
	require.NoError(t, err)
	handler, err := be.Run(ctx)
	require.NoError(t, err)
	_, err = be.Run(ctx)
	require.Error(t, err)

	srv := httptest.NewServer(handler)
	defer srv.Close()
	cli, err := client.NewStreamableHttpClient(srv.URL + "/mcp")
	require.NoError(t, err)
	defer cli.Close()
	require.NoError(t, cli.Start(ctx))
	init, err := cli.Initialize(ctx, mcp.InitializeRequest{
		Params: mcp.InitializeParams{ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION},
	})
	require.NoError(t, err)
	require.Equal(t, ghmini.Name, init.ServerInfo.Name)
	require.Equal(t, ghmini.Title, init.ServerInfo.Title)
	require.Len(t, init.ServerInfo.Icons, 1)

	tools, err := cli.ListTools(ctx, mcp.ListToolsRequest{})
	require.NoError(t, err)
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	require.Equal(t, []string{"apply_patch", "gh_cli"}, names)

	waited := make(chan error, 1)
	go func() { waited <- be.Wait() }()
	select {
	case <-waited:
		t.Fatal("Wait returned before Close")
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, be.Close())
	require.NoError(t, be.Close())
	select {
	case err := <-waited:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return after Close")
	}
}

func TestNewBuiltinBackendRejectsUnknownName(t *testing.T) {
	_, err := NewBuiltinBackend(zap.NewNop(), "nope")
	require.ErrorContains(t, err, "unknown builtin backend")
}
