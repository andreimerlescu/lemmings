package discovery

import (
	"slices"
	"strings"
	"testing"
)

func TestParseOrigin_RemainsHTTPOnly(t *testing.T) {
	for _, raw := range []string{
		"ws://example.com/ws",
		"wss://example.com/ws",
		"grpc://example.com:50051",
		"grpcs://example.com:50051",
		"stdio://local",
		"ftp://example.com/",
		"http://" + "alice:" + "demo@" + "example.com/",
		"https:///missing-host",
	} {
		if got, err := ParseOrigin(raw); err == nil {
			t.Errorf("ParseOrigin(%q) = %q, want error", raw, got)
		}
	}

	got, err := ParseOrigin("https://example.com:8443/path?a=1")
	if err != nil || got != "https://example.com:8443" {
		t.Fatalf("ParseOrigin valid = (%q, %v), want (\"https://example.com:8443\", nil)", got, err)
	}
}

func TestParseEndpointOrigin(t *testing.T) {
	valid := []struct {
		raw  string
		want string
	}{
		{raw: "http://example.com/api", want: "http://example.com"},
		{raw: "https://example.com:8443/mcp", want: "https://example.com:8443"},
		{raw: "ws://127.0.0.1:8080/ws", want: "ws://127.0.0.1:8080"},
		{raw: "wss://stream.example.com/v1?x=1", want: "wss://stream.example.com"},
		{raw: "wss://[::1]:9443/ws", want: "wss://[::1]:9443"},
		{raw: "grpc://127.0.0.1:50051", want: "grpc://127.0.0.1:50051"},
		{raw: "grpcs://api.example.com:50051/pkg.Service/Call", want: "grpcs://api.example.com:50051"},
		{raw: "GRPCS://[::1]:50051", want: "grpcs://[::1]:50051"},
		{raw: "stdio://", want: "stdio://local"},
		{raw: "stdio:///usr/local/bin/mcp", want: "stdio://local"},
		{raw: "stdio://local", want: "stdio://local"},
		{raw: "stdio://arcade-mcp/bin", want: "stdio://arcade-mcp"},
		{raw: "STDIO://arcade-mcp", want: "stdio://arcade-mcp"},
	}
	for _, tc := range valid {
		got, err := ParseEndpointOrigin(tc.raw)
		if err != nil {
			t.Errorf("ParseEndpointOrigin(%q) error = %v, want nil", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseEndpointOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	const credSentinel = "SENTINEL_CRED_9944"
	invalid := []string{
		"",
		"   ",
		"ftp://example.com/file",
		"file:///etc/passwd",
		"http://",
		"https:///no-host",
		"ws://",
		"wss://:443/ws",
		"grpc://",
		"grpcs://:50051",
		"grpc:localhost:50051",
		"http://alice:" + credSentinel + "@example.com/",
		"ws://alice:" + credSentinel + "@example.com/ws",
		"grpc://alice:" + credSentinel + "@example.com:50051",
		"grpcs://alice:" + credSentinel + "@example.com:50051/pkg.Svc/M",
		"stdio://alice:" + credSentinel + "@local",
		"stdio://alice@",
		"stdio:opaque-without-slashes",
		"http://alice:" + credSentinel + "@example.com:badport/",
	}
	for _, raw := range invalid {
		got, err := ParseEndpointOrigin(raw)
		if err == nil {
			t.Errorf("ParseEndpointOrigin(%q) = %q, want error", raw, got)
			continue
		}
		if strings.Contains(err.Error(), credSentinel) {
			t.Errorf("ParseEndpointOrigin(%q) error leaked credential: %v", raw, err)
		}
	}
}

func TestParseTargets(t *testing.T) {
	valid := []struct {
		name string
		raw  string
		want []string
	}{
		{
			name: "single_http",
			raw:  "https://node1.example.com/mcp",
			want: []string{"https://node1.example.com/mcp"},
		},
		{
			name: "mixed_http_https_dedup_order",
			raw:  " http://node1:8080/mcp , https://node2:8443/mcp , http://node1:8080/mcp , http://node3:8080/mcp ",
			want: []string{"http://node1:8080/mcp", "https://node2:8443/mcp", "http://node3:8080/mcp"},
		},
		{
			name: "mixed_ws_wss_dedup_order",
			raw:  "ws://node1:8080/ws, wss://node2:8443/ws, ws://node1:8080/ws",
			want: []string{"ws://node1:8080/ws", "wss://node2:8443/ws"},
		},
		{
			name: "mixed_grpc_grpcs_dedup_order",
			raw:  "grpc://node1:50051, grpcs://node2:50052, grpc://node1:50051",
			want: []string{"grpc://node1:50051", "grpcs://node2:50052"},
		},
		{
			name: "single_stdio_empty_host",
			raw:  "  stdio:///usr/bin/mcp  ",
			want: []string{"stdio:///usr/bin/mcp"},
		},
		{
			name: "single_stdio_named",
			raw:  "stdio://arcade-mcp",
			want: []string{"stdio://arcade-mcp"},
		},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTargets(tc.raw)
			if err != nil {
				t.Fatalf("ParseTargets(%q) error = %v, want nil", tc.raw, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("ParseTargets(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	invalid := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "spaces_only", raw: "   "},
		{name: "leading_comma", raw: ",http://a.example"},
		{name: "trailing_comma", raw: "http://a.example,"},
		{name: "empty_middle_entry", raw: "http://a.example, ,http://b.example"},
		{name: "mixed_http_and_ws", raw: "http://a.example/mcp,ws://b.example/ws"},
		{name: "mixed_https_and_wss", raw: "https://a.example/mcp,wss://b.example/ws"},
		{name: "mixed_http_and_grpc", raw: "http://a.example/mcp,grpc://b.example:50051"},
		{name: "mixed_ws_and_grpcs", raw: "wss://a.example/ws,grpcs://b.example:50051"},
		{name: "mixed_grpc_and_stdio", raw: "grpc://a.example:50051,stdio://local"},
		{name: "mixed_http_and_stdio", raw: "http://a.example/mcp,stdio://local"},
		{name: "multiple_stdio", raw: "stdio://a,stdio://b"},
		{name: "duplicate_stdio", raw: "stdio://local,stdio://local"},
		{name: "userinfo_in_pool", raw: "https://a.example,https://" + "u:" + "p@" + "b.example"},
		{name: "unsupported_scheme", raw: "ftp://a.example"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTargets(tc.raw)
			if err == nil {
				t.Errorf("ParseTargets(%q) = %v, want error", tc.raw, got)
			}
		})
	}
}

func TestSameOrigin_WebSocketsAndDefaultPorts(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"ws://example.com:80/a", "ws://example.com/b", true},
		{"wss://example.com:443/a", "wss://EXAMPLE.COM/b", true},
		{"ws://example.com:8080/a", "ws://example.com:8080/b", true},
		{"ws://example.com:8080/a", "ws://example.com:8081/b", false},
		{"ws://example.com/a", "wss://example.com/a", false},
		{"ws://example.com/a", "http://example.com/a", false},
		{"wss://example.com/a", "https://example.com/a", false},
		{"ws://example.com/a", "ws://example.com.evil.test/a", false},
		{"ws://user@example.com/a", "ws://example.com/a", false},
		{"stdio://local", "stdio://local", false},
		{"http://example.com:80/a", "http://example.com/b", true},
		{"https://example.com:443/a", "https://example.com/b", true},
	}
	for _, tc := range cases {
		if got := SameOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestResolveURL_WebSocketsAndDefaultPorts(t *testing.T) {
	cases := []struct {
		origin string
		href   string
		want   string
	}{
		{"ws://example.com/chat/room", "/v2/ws", "ws://example.com/v2/ws"},
		{"ws://example.com/chat/room", "sub", "ws://example.com/chat/sub"},
		{"ws://example.com:80/chat", "ws://example.com/room#frag", "ws://example.com/room"},
		{"wss://example.com/chat", "wss://example.com:443/room", "wss://example.com:443/room"},
		{"wss://example.com:443/chat", "wss://EXAMPLE.COM/room", "wss://EXAMPLE.COM/room"},
		{"wss://example.com/chat", "https://example.com/room", ""},
		{"https://example.com/page", "wss://example.com/ws", ""},
		{"wss://example.com/chat", "wss://evil.test/room", ""},
		{"ws://example.com/chat", "ws://user@example.com/room", ""},
		{"stdio://local", "/bin/mcp", ""},
		{"https://example.com:443/dir/page.html", "https://example.com/about", "https://example.com/about"},
		{"http://example.com:80/dir/page.html", "http://example.com/about", "http://example.com/about"},
	}
	for _, tc := range cases {
		if got := ResolveURL(tc.origin, tc.href); got != tc.want {
			t.Errorf("ResolveURL(%q, %q) = %q, want %q", tc.origin, tc.href, got, tc.want)
		}
	}
}

func TestDomainFromURL_ProtocolsAndPools(t *testing.T) {
	cases := []struct {
		hit  string
		want string
	}{
		{"https://example.com/path", "example.com"},
		{"http://127.0.0.1:8080/api", "127.0.0.1-8080"},
		{"ws://127.0.0.1:9000/ws", "127.0.0.1-9000"},
		{"wss://stream.example.com:8443/ws", "stream.example.com-8443"},
		{"grpc://127.0.0.1:50051", "127.0.0.1-50051"},
		{"grpcs://rpc.example.com:50051/pkg.Svc/M", "rpc.example.com-50051"},
		{"grpc://node1.example.com:50051,grpcs://node2.example.com:50052", "node1.example.com-50051-pool"},
		{"stdio://arcade-mcp", "arcade-mcp"},
		{"stdio://", "local"},
		{"stdio:///usr/local/bin/mcp", "local"},
		{"http://node1.example.com:8081/mcp,http://node2.example.com:8082/mcp", "node1.example.com-8081-pool"},
		{"ws://node1.example.com:9001/ws, wss://node2.example.com:9443/ws", "node1.example.com-9001-pool"},
		{"https://example.com/search?tags=go,rust", "example.com"},
		{"https://example.com/a,https://example.com/a", "example.com"},
		{"http://[::1]:8080/mcp,http://[::1]:8081/mcp", "--1-8080-pool"},
		{"http://../traversal", "unknown"},
		{"", "unknown"},
	}
	for _, tc := range cases {
		if got := DomainFromURL(tc.hit); got != tc.want {
			t.Errorf("DomainFromURL(%q) = %q, want %q", tc.hit, got, tc.want)
		}
	}
}
