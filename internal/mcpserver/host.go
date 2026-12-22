package mcpserver

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var dnsLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

// Match the actual HTTP authority, including its explicit port. Forwarded
// headers are not trusted. IP literals use standard URL bracket syntax.
func parseAuthority(authority string) (string, bool) {
	if authority == "" || strings.ContainsAny(authority, "/?#@%") || strings.HasSuffix(authority, ":") {
		return "", false
	}
	u, err := url.Parse("//" + authority)
	if err != nil || u.Host != authority || u.Hostname() == "" {
		return "", false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", false
		}
	}
	name := u.Hostname()
	if ip, err := netip.ParseAddr(name); err == nil {
		return name, ip.Is6() == strings.HasPrefix(authority, "[")
	}
	if strings.HasPrefix(authority, "[") || len(name) > 253 {
		return "", false
	}
	for _, label := range strings.Split(name, ".") {
		if !dnsLabel.MatchString(label) {
			return "", false
		}
	}
	return name, true
}

func streamableHandler(server *mcp.Server, trusted []string) (http.Handler, error) {
	getServer := func(*http.Request) *mcp.Server { return server }
	opts := mcp.StreamableHTTPOptions{Stateless: true, PropagateRequestCancellation: true, MaxRequestBodyBytes: -1}
	if len(trusted) == 0 {
		return mcp.NewStreamableHTTPHandler(getServer, &opts), nil
	}
	allowed := make(map[string]bool, len(trusted))
	for i, value := range trusted {
		host := strings.ToLower(value)
		if _, ok := parseAuthority(host); !ok {
			return nil, fmt.Errorf("mcp.trusted_hosts[%d] 必须是有效的主机名或 IP，可带端口", i)
		}
		allowed[host] = true
	}
	// Replace the SDK's loopback-only policy with an explicit Host check
	// on every interface. Bearer and Origin checks still wrap this handler.
	opts.DisableLocalhostProtection = true
	next := mcp.NewStreamableHTTPHandler(getServer, &opts)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		name, ok := parseAuthority(host)
		ip, _ := netip.ParseAddr(name)
		if !ok || (!allowed[host] && name != "localhost" && !ip.IsLoopback()) {
			http.Error(w, "Forbidden: invalid Host header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}), nil
}
