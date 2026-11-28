package protocol_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

func TestResolveLBBackend(t *testing.T) {
	t.Parallel()

	hdr := http.Header{}
	hdr.Set("X-Served-By", "arcade-node-2")
	hdr.Set("X-Custom-Edge", "edge-west-9")

	tests := []struct {
		name      string
		headers   http.Header
		lbHeaders []string
		peerAddr  string
		want      string
	}{
		{
			name:      "explicit LB headers checked in order",
			headers:   hdr,
			lbHeaders: []string{"X-Missing", "X-Custom-Edge", "X-Served-By"},
			peerAddr:  "127.0.0.1:8080",
			want:      "edge-west-9",
		},
		{
			name:      "explicit LB headers fall back to peerAddr when absent",
			headers:   hdr,
			lbHeaders: []string{"X-Missing"},
			peerAddr:  "127.0.0.1:8080",
			want:      "127.0.0.1:8080",
		},
		{
			name:      "default LB headers match X-Served-By when lbHeaders empty",
			headers:   hdr,
			lbHeaders: nil,
			peerAddr:  "127.0.0.1:8080",
			want:      "arcade-node-2",
		},
		{
			name:      "fallback to peerAddr when headers nil",
			headers:   nil,
			lbHeaders: nil,
			peerAddr:  "10.0.0.5:443",
			want:      "10.0.0.5:443",
		},
		{
			name:      "strips control chars",
			headers:   http.Header{"X-Node": []string{"  node-1\r\ninjected  "}},
			lbHeaders: []string{"X-Node"},
			peerAddr:  "127.0.0.1:80",
			want:      "node-1injected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := protocol.ResolveLBBackend(tt.headers, tt.lbHeaders, tt.peerAddr)
			if got != tt.want {
				t.Errorf("ResolveLBBackend() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyAuthHeaders(t *testing.T) {
	t.Parallel()

	t.Run("applies headers, skips Host, sets Bearer when Authorization absent", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/test", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		auth := protocol.AuthConfig{
			Bearer: secrets.New("unit-bearer-value-alpha"),
			Headers: []secrets.Header{
				{Key: "Host", Value: secrets.New("spoofed.example")},
				{Key: "host", Value: secrets.New("spoofed2.example")},
				{Key: "X-API-Key", Value: secrets.New("unit-api-value-beta")},
				{Key: "X-Bad\r\nKey", Value: secrets.New("ignored")},
			},
			UserAgent: "lemmings-test/2.1.0",
		}

		protocol.ApplyAuthHeaders(req, auth)

		if got := req.Header.Get("Host"); got != "" {
			t.Errorf("Host header should be skipped, got %q", got)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer unit-bearer-value-alpha" {
			t.Errorf("Authorization = %q, want Bearer token", got)
		}
		if got := req.Header.Get("X-API-Key"); got != "unit-api-value-beta" {
			t.Errorf("X-API-Key = %q, want %q", got, "unit-api-value-beta")
		}
		if got := req.Header.Get("User-Agent"); got != "lemmings-test/2.1.0" {
			t.Errorf("User-Agent = %q, want %q", got, "lemmings-test/2.1.0")
		}
	})

	t.Run("Authorization in Headers overrides Bearer", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/test", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		auth := protocol.AuthConfig{
			Bearer: secrets.New("should-not-win-value"),
			Headers: []secrets.Header{
				{Key: "authorization", Value: secrets.New("Custom scheme-value")},
			},
		}

		protocol.ApplyAuthHeaders(req, auth)

		if got := req.Header.Get("Authorization"); got != "Custom scheme-value" {
			t.Errorf("Authorization = %q, want %q", got, "Custom scheme-value")
		}
	})

	t.Run("nil request does not panic", func(t *testing.T) {
		protocol.ApplyAuthHeaders(nil, protocol.AuthConfig{Bearer: secrets.New("unit-value")})
	})
}

func TestAuthConfig_NoSecretLeak(t *testing.T) {
	t.Parallel()

	const sentinelBearer = "SENTINEL-do-not-print-bearer-0123"
	const sentinelHeader = "SENTINEL-do-not-print-header-4567"

	auth := protocol.AuthConfig{
		Bearer: secrets.New(sentinelBearer),
		Headers: []secrets.Header{
			{Key: "X-Custom-Auth", Value: secrets.New(sentinelHeader)},
		},
		LBHeaders:    []string{"X-Served-By"},
		MaxBodyBytes: 4096,
		Timeout:      2 * time.Second,
		UserAgent:    "lemmings-test",
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("auth check", "auth", auth, "bearer", auth.Bearer, "headers", auth.Headers)

	jsonBytes, err := json.Marshal(auth)
	if err != nil {
		t.Fatalf("json.Marshal(auth): %v", err)
	}

	outputs := []struct {
		name string
		text string
	}{
		{"fmt %v", fmt.Sprintf("%v", auth)},
		{"fmt %+v", fmt.Sprintf("%+v", auth)},
		{"fmt %#v", fmt.Sprintf("%#v", auth)},
		{"json.Marshal", string(jsonBytes)},
		{"slog", logBuf.String()},
	}

	for _, out := range outputs {
		if strings.Contains(out.text, sentinelBearer) {
			t.Errorf("%s leaked bearer sentinel", out.name)
		}
		if strings.Contains(out.text, sentinelHeader) {
			t.Errorf("%s leaked header sentinel", out.name)
		}
	}
}
