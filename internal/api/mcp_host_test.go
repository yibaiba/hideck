package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/mcpserver"
)

func TestMCPTrustedHosts(t *testing.T) {
	tokens := mcpserver.NewTokens(&memoryMCPTokens{})
	_, secret, err := tokens.Create(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{fullCfg: &config.Config{MCP: config.MCPConfig{Enabled: true}}, mcpTokens: tokens, disclaimerAcceptances: &disclaimerStoreStub{accepted: true}}
	server.mcpConnections = mcpserver.NewConnections(func(mcpserver.AudioCredentials) error { return nil })
	const external = "mcp.example.org:8443"
	for _, configured := range []bool{false, true} {
		if configured {
			server.fullCfg.MCP.TrustedHosts = []string{external}
		}
		handler, err := server.newMCPHandler()
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			host, origin, token string
			status              int
		}{
			{"localhost:7575", "", secret, 200},
			{"[::1]:7575", "", secret, 200},
			{"MCP.EXAMPLE.ORG:8443", "", secret, 200},
			{"mcp.example.org", "", secret, 403},
			{"mcp.example.org:8444", "", secret, 403},
			{"other.example.org:8443", "", secret, 403},
			{external, "https://other.example.org", secret, 403},
			{external, "", "", 401},
		} {
			const body = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
			req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", strings.NewReader(body))
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7575}))
			req.Host = tc.host
			req.Header.Set("X-Forwarded-Host", external)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			want := tc.status
			if !configured && strings.EqualFold(tc.host, external) && want == 200 {
				want = 403
			}
			if res.Code != want {
				t.Errorf("configured=%v host=%q origin=%q got %d want %d", configured, tc.host, tc.origin, res.Code, want)
			}
		}
	}
}
