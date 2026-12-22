package mcpserver

import "testing"

func TestTrustedHostSyntax(t *testing.T) {
	for _, host := range []string{"", "https://mcp.example", "a/b", "*.example", "user@host", "a:0", "a:65536", "a:", "a?x", "[abc]", " a", "a..b", "host:20:80"} {
		if _, ok := parseAuthority(host); ok {
			t.Errorf("accepted invalid authority %q", host)
		}
	}
	for _, host := range []string{"[2001:db8::1]:443", "192.0.2.1", "mcp.example", "mcp.example:12345"} {
		if _, ok := parseAuthority(host); !ok {
			t.Errorf("rejected valid authority %q", host)
		}
	}
}
