package backend

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/mark3labs/mcp-go/server"
	"github.com/sigbit/mcp-auth-proxy/v2/pkg/ghmini"
	"go.uber.org/zap"
)

// BuiltinGhMini is the name of the built-in gh-mini backend (see pkg/ghmini).
const BuiltinGhMini = "gh-mini"

// BuiltinBackend serves an MCP server compiled into this binary, so no child
// process or upstream URL is needed.
type BuiltinBackend struct {
	logger    *zap.Logger
	name      string
	ctx       context.Context
	done      chan struct{}
	closeOnce sync.Once
}

// NewBuiltinBackend returns the built-in backend with the given name.
func NewBuiltinBackend(logger *zap.Logger, name string) (Backend, error) {
	switch name {
	case BuiltinGhMini:
	default:
		return nil, fmt.Errorf("unknown builtin backend %q (available: %s)", name, BuiltinGhMini)
	}
	return &BuiltinBackend{logger: logger, name: name, done: make(chan struct{})}, nil
}

func (b *BuiltinBackend) Run(ctx context.Context) (http.Handler, error) {
	if b.ctx != nil {
		return nil, fmt.Errorf("builtin backend is already running")
	}
	cfg, err := ghmini.ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	s, err := ghmini.NewServer(ctx, cfg)
	if err != nil {
		return nil, err
	}
	b.ctx = ctx
	b.logger.Info("builtin backend ready",
		zap.String("backend", b.name),
		zap.String("version", ghmini.Version),
		zap.String("cacheDir", cfg.CacheDir),
		zap.Duration("cacheTTL", cfg.CacheTTL),
		zap.Duration("cacheCheckInterval", cfg.CacheCheckInterval),
	)
	return server.NewStreamableHTTPServer(
		s,
		server.WithEndpointPath("/mcp"),
		server.WithStateLess(true),
		server.WithLogger(&zapLogger{b.logger}),
	), nil
}

// Wait blocks until the backend is closed or its context is cancelled.
func (b *BuiltinBackend) Wait() error {
	if b.ctx == nil {
		return nil
	}
	select {
	case <-b.ctx.Done():
	case <-b.done:
	}
	return nil
}

func (b *BuiltinBackend) Close() error {
	b.closeOnce.Do(func() { close(b.done) })
	return nil
}
