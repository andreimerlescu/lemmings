package protocol_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/protocol"
	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

func TestParseSSEStream(t *testing.T) {
	t.Parallel()

	t.Run("W3C framing with BOM, comments, CRLF, multi-line data, id persistence, retry", func(t *testing.T) {
		raw := "\xef\xbb\xbf" +
			": keep-alive comment\r\n" +
			"id: 101\r\n" +
			"event: score\r\n" +
			"retry: 1500\r\n" +
			"data: line one\r\n" +
			"data: line two\r\n" +
			"\r\n" +
			"data: default event uses persisted id\n" +
			"\n" +
			"id: bad\x00id\n" +
			"data: ignores nul id\n\n" +
			"data: trailing unterminated ignored"

		var got []protocol.SSEEvent
		n, err := protocol.ParseSSEStream(t.Context(), strings.NewReader(raw), 4096, 0, func(ev protocol.SSEEvent) bool {
			got = append(got, ev)
			return true
		})
		if err != nil {
			t.Fatalf("ParseSSEStream error: %v", err)
		}
		if n != int64(len(raw)) {
			t.Errorf("bytesRead = %d, want %d", n, len(raw))
		}
		if len(got) != 3 {
			t.Fatalf("got %d events, want 3: %+v", len(got), got)
		}
		if got[0].ID != "101" || got[0].Event != "score" || got[0].Data != "line one\nline two" || got[0].Retry != 1500 {
			t.Errorf("event[0] = %+v, unexpected", got[0])
		}
		if got[1].ID != "101" || got[1].Event != "message" || got[1].Data != "default event uses persisted id" || got[1].Retry != 0 {
			t.Errorf("event[1] = %+v, unexpected", got[1])
		}
		if got[2].ID != "101" || got[2].Data != "ignores nul id" {
			t.Errorf("event[2] = %+v, want persisted ID 101", got[2])
		}
	})

	t.Run("stops at maxEvents and enforces maxBytes", func(t *testing.T) {
		raw := "data: first\n\ndata: second\n\ndata: third\n\n"
		var count int
		_, err := protocol.ParseSSEStream(t.Context(), strings.NewReader(raw), 4096, 2, func(ev protocol.SSEEvent) bool {
			count++
			return true
		})
		if err != nil {
			t.Fatalf("maxEvents error: %v", err)
		}
		if count != 2 {
			t.Errorf("count = %d, want 2", count)
		}

		oversized := "data: " + strings.Repeat("x", 200) + "\n\n"
		_, err = protocol.ParseSSEStream(t.Context(), strings.NewReader(oversized), 64, 0, nil)
		if !errors.Is(err, protocol.ErrBodyTooLarge) {
			t.Errorf("oversized error = %v, want ErrBodyTooLarge", err)
		}
	})
}

func TestSSEClient_Stream(t *testing.T) {
	t.Parallel()

	var gotLastID, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLastID = r.Header.Get("Last-Event-ID")
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Served-By", "sse-node-7")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}

		switch r.URL.Path {
		case "/events":
			for i := 1; i <= 5; i++ {
				fmt.Fprintf(w, "id: %d\nevent: score\ndata: lineA-%d\ndata: lineB-%d\n\n", i, i, i)
				flusher.Flush()
			}
		case "/slow":
			// Emit one immediate event, then hold until client disconnects.
			fmt.Fprint(w, "id: 1\nevent: tick\ndata: ok\n\n")
			flusher.Flush()
			<-r.Context().Done()
		case "/redirect-offsite":
			http.Redirect(w, r, "http://evil.example/events", http.StatusFound)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	auth := protocol.AuthConfig{
		Bearer:    secrets.New("unit-sse-bearer-token"),
		LBHeaders: []string{"X-Served-By"},
		Timeout:   3 * time.Second,
	}
	client := protocol.NewSSEClient(srv.Client(), auth)

	t.Run("maxEvents, Last-Event-ID, TTFE, multi-line data, LB backend, wantEvent", func(t *testing.T) {
		out, evs := client.Stream(t.Context(), srv.URL+"/events", 3, 2*time.Second, "score", "42")
		if out.Err != nil {
			t.Fatalf("Stream error: %v", out.Err)
		}
		if len(evs) != 3 || out.SSEEvents != 3 {
			t.Fatalf("got %d events (SSEEvents=%d), want 3", len(evs), out.SSEEvents)
		}
		if evs[0].Data != "lineA-1\nlineB-1" {
			t.Errorf("evs[0].Data = %q, want multi-line joined data", evs[0].Data)
		}
		if gotLastID != "42" {
			t.Errorf("Last-Event-ID = %q, want 42", gotLastID)
		}
		if gotAuth != "Bearer unit-sse-bearer-token" {
			t.Errorf("Authorization header missing or wrong")
		}
		if out.Backend != "sse-node-7" {
			t.Errorf("Backend = %q, want sse-node-7", out.Backend)
		}
		if out.PeerAddr == "" {
			t.Error("expected non-empty PeerAddr")
		}
		if out.TTFE <= 0 {
			t.Errorf("TTFE = %v, want > 0", out.TTFE)
		}
		if out.LastEvent != "score" {
			t.Errorf("LastEvent = %q, want score", out.LastEvent)
		}
	})

	t.Run("wantEvent mismatch fails with sse-want-event", func(t *testing.T) {
		out, evs := client.Stream(t.Context(), srv.URL+"/events", 2, 2*time.Second, "nonexistent", "")
		if out.Err == nil || out.ErrorKind != "sse-want-event" {
			t.Fatalf("got err=%v kind=%q, want sse-want-event", out.Err, out.ErrorKind)
		}
		if len(evs) != 2 {
			t.Errorf("got %d events, want 2", len(evs))
		}
	})

	t.Run("maxDuration cleanly bounds ongoing stream", func(t *testing.T) {
		out, evs := client.Stream(t.Context(), srv.URL+"/slow", 0, 80*time.Millisecond, "tick", "")
		if out.Err != nil {
			t.Fatalf("maxDuration Stream error: %v", out.Err)
		}
		if len(evs) != 1 || evs[0].Event != "tick" {
			t.Fatalf("got events %+v, want 1 tick event", evs)
		}
	})

	t.Run("offsite redirect rejected", func(t *testing.T) {
		out, _ := client.Stream(t.Context(), srv.URL+"/redirect-offsite", 1, 2*time.Second, "", "")
		if !errors.Is(out.Err, protocol.ErrOffsiteRedirect) {
			t.Fatalf("offsite redirect error = %v, want ErrOffsiteRedirect", out.Err)
		}
	})
}

func FuzzParseSSEFrame(f *testing.F) {
	seeds := []string{
		"data: hello\n\n",
		"event: score\nid: 1\nretry: 100\ndata: a\ndata: b\n\n",
		": comment\r\ndata: crlf\r\n\r\n",
		"\xef\xbb\xbfdata: bom\rdata: cr\r\r",
		"id: bad\x00nul\nretry: -5\ndata:\n\n",
		"",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	const limit int64 = 4096
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 8192 {
			raw = raw[:8192]
		}
		var events int
		n, err := protocol.ParseSSEStream(context.Background(), strings.NewReader(raw), limit, 64, func(ev protocol.SSEEvent) bool {
			events++
			if ev.Event == "" {
				t.Errorf("dispatched event has empty Event name")
			}
			if ev.Retry < 0 {
				t.Errorf("dispatched event has negative Retry %d", ev.Retry)
			}
			return true
		})
		if err != nil && !errors.Is(err, protocol.ErrBodyTooLarge) {
			t.Fatalf("unexpected error: %v", err)
		}
		if err == nil && n > limit {
			t.Fatalf("bytesRead %d exceeded limit %d without ErrBodyTooLarge", n, limit)
		}
		if events > 64 {
			t.Fatalf("dispatched %d events exceeding maxEvents 64", events)
		}
	})
}
