package backend

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestSetupProxyRelaysServerInfoMetadata(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	icons := []mcp.Icon{
		{Src: "https://example.com/icon.png", MIMEType: "image/png", Sizes: []string{"180x180"}},
		{Src: "data:image/png;base64,AAAA", MIMEType: "image/png"},
	}
	backend := server.NewMCPServer("backend", "2.3.0",
		server.WithTitle("Backend Title"),
		server.WithWebsiteURL("https://example.com"),
		server.WithIcons(icons...),
	)
	backendHTTP := httptest.NewServer(server.NewStreamableHTTPServer(backend,
		server.WithEndpointPath("/mcp"), server.WithStateLess(true)))
	defer backendHTTP.Close()

	tr, err := transport.NewStreamableHTTP(backendHTTP.URL + "/mcp")
	require.NoError(t, err)
	c, handler, err := setupProxy(ctx, zap.NewNop(), tr)
	require.NoError(t, err)
	defer c.Close()

	proxyHTTP := httptest.NewServer(handler)
	defer proxyHTTP.Close()

	cli, err := client.NewStreamableHttpClient(proxyHTTP.URL + "/mcp")
	require.NoError(t, err)
	defer cli.Close()
	require.NoError(t, cli.Start(ctx))
	init, err := cli.Initialize(ctx, mcp.InitializeRequest{
		Params: mcp.InitializeParams{ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION},
	})
	require.NoError(t, err)

	require.Equal(t, "backend", init.ServerInfo.Name)
	require.Equal(t, "2.3.0", init.ServerInfo.Version)
	require.Equal(t, "Backend Title", init.ServerInfo.Title)
	require.Equal(t, "https://example.com", init.ServerInfo.WebsiteURL)
	require.Equal(t, icons, init.ServerInfo.Icons)
}
