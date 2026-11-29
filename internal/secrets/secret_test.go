package secrets

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSecret_RedactsInAllSinks(t *testing.T) {
	const sentinel = "SENTINEL_TEST_VALUE_9x8y7z6w"
	s := New(sentinel)

	if s.IsZero() {
		t.Fatal("expected non-zero secret")
	}
	if s.Reveal() != sentinel {
		t.Fatal("Reveal did not return original value")
	}

	// Formatting verbs.
	for _, verb := range []string{"%s", "%v", "%+v", "%#v", "%q"} {
		out := fmt.Sprintf(verb, s)
		if strings.Contains(out, sentinel) {
			t.Errorf("fmt.Sprintf(%q, s) leaked sentinel: %q", verb, out)
		}
	}

	// JSON marshaling (struct and bare).
	b, err := json.Marshal(struct {
		Pass Secret `json:"pass"`
	}{Pass: s})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(b), sentinel) {
		t.Errorf("json.Marshal leaked sentinel: %s", b)
	}

	// Text marshaling.
	tb, err := s.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	if strings.Contains(string(tb), sentinel) {
		t.Errorf("MarshalText leaked sentinel: %s", tb)
	}

	// slog JSON handler.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("auth check", "secret", s, "struct", struct{ S Secret }{S: s})
	if strings.Contains(logBuf.String(), sentinel) {
		t.Errorf("slog leaked sentinel: %s", logBuf.String())
	}
}

func TestSecret_RejectsEmptyAndPlaceholders(t *testing.T) {
	bad := []string{
		"", "   ", "changeme", "CHANGE_ME", "password", "your-password",
		"placeholder", "todo", "xxx", "REPLACE_ME",
	}
	for _, v := range bad {
		if _, err := FromReader(strings.NewReader(v), "test"); err == nil {
			t.Errorf("FromReader(%q) should have failed closed", v)
		}
	}
}

func TestFromFile_PermissionsAndLoad(t *testing.T) {
	dir := t.TempDir()
	goodPath := filepath.Join(dir, "smtp.pass")
	if err := os.WriteFile(goodPath, []byte("super-real-smtp-cred-42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sec, err := FromFile(goodPath)
	if err != nil {
		t.Fatalf("FromFile(0600) failed: %v", err)
	}
	if sec.Reveal() != "super-real-smtp-cred-42" {
		t.Errorf("unexpected secret value: %q", sec.Reveal())
	}

	if runtime.GOOS != "windows" {
		badPath := filepath.Join(dir, "world.pass")
		if err := os.WriteFile(badPath, []byte("super-real-smtp-cred-42\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := FromFile(badPath); err == nil {
			t.Error("FromFile(0644) must reject world/group-readable secret file")
		}
	}
}

func TestResolveOptional_Precedence(t *testing.T) {
	dir := t.TempDir()
	filePass := filepath.Join(dir, "pass.txt")
	if err := os.WriteFile(filePass, []byte("from-flag-file-99\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TEST_SECRET_ENV", "from-env-77")
	t.Setenv("TEST_SECRET_ENV_FILE", "")

	// File takes precedence over env.
	s, ok, err := ResolveOptional(filePass, "TEST_SECRET_ENV", false, nil)
	if err != nil || !ok || s.Reveal() != "from-flag-file-99" {
		t.Fatalf("file precedence failed: ok=%v err=%v", ok, err)
	}

	// Env fallback when no file.
	s, ok, err = ResolveOptional("", "TEST_SECRET_ENV", false, nil)
	if err != nil || !ok || s.Reveal() != "from-env-77" {
		t.Fatalf("env resolution failed: ok=%v err=%v", ok, err)
	}

	// Stdin works when requested.
	s, ok, err = ResolveOptional("", "UNSET_ENV_KEY_XYZ", true, strings.NewReader("from-stdin-88\n"))
	if err != nil || !ok || s.Reveal() != "from-stdin-88" {
		t.Fatalf("stdin resolution failed: ok=%v err=%v", ok, err)
	}

	// Nothing configured returns zero Secret, ok=false, err=nil.
	s, ok, err = ResolveOptional("", "UNSET_ENV_KEY_XYZ", false, nil)
	if err != nil || ok || !s.IsZero() {
		t.Fatalf("empty resolution failed: ok=%v err=%v zero=%v", ok, err, s.IsZero())
	}
}

func TestScrubText_RedactsSensitiveTokens(t *testing.T) {
	fakeJWT := "eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." + "eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0.abc123def456"
	fakeAWS := "AKIA" + strings.Repeat("A", 16)
	fakeAWSSecret := "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	fakeGH := "ghp_" + strings.Repeat("1", 36)
	fakeGL := "glpat-" + strings.Repeat("a", 22)
	fakeGoogle := "AIza" + strings.Repeat("B", 35)
	fakePass := "synthetic_db_val_123"
	fakeCookie := "synthetic_cookie_999"
	fakeURLPass := "synthetic_url_val"
	fakeOpaqueToken := "opaque_tok_987654"
	fakeOpaqueJWT := "opaque_jwt_value_42"

	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{"bearer", "Authorization: Bearer " + fakeJWT, "eyJ"},
		{"aws_key", "error connecting with " + fakeAWS + " to bucket", fakeAWS},
		{"github_pat", "token=" + fakeGH, fakeGH},
		{"gitlab_pat", "gitlab error using " + fakeGL + " on clone", fakeGL},
		{"google_api_key", "maps init failed key " + fakeGoogle + " denied", fakeGoogle},
		{"kv_password", `{"password":"` + fakePass + `"}`, fakePass},
		{"kv_token", `{"token":"` + fakeOpaqueToken + `"}`, fakeOpaqueToken},
		{"kv_jwt", `jwt=` + fakeOpaqueJWT + `&next=/home`, fakeOpaqueJWT},
		{"kv_aws_secret", `{"aws_secret_access_key":"` + fakeAWSSecret + `"}`, fakeAWSSecret},
		{"kv_db_pass", `db_pass=` + fakePass + ` host=db.internal`, fakePass},
		{"kv_smtp_pass", `{"smtp_pass":"` + fakePass + `"}`, fakePass},
		{"cookie_hdr", "Cookie: session=" + fakeCookie + "; theme=dark", fakeCookie},
		{"url_creds", "https://" + "alice:" + fakeURLPass + "@internal.example.com/api", fakeURLPass},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubText(tc.input)
			if strings.Contains(got, tc.secret) {
				t.Errorf("ScrubText(%q) failed to redact %q -> %q", tc.input, tc.secret, got)
			}
			if !strings.Contains(got, "REDACTED") {
				t.Errorf("ScrubText(%q) expected REDACTED marker -> %q", tc.input, got)
			}
		})
	}

	// Ensure benign pass-related fields are not falsely redacted.
	benign := `{"plan_pass_rate":"99.5%","bypass":"true","tests_passed":"1000"}`
	if got := ScrubText(benign); got != benign {
		t.Errorf("ScrubText falsely modified benign input:\n got: %s\nwant: %s", got, benign)
	}
}

func TestFingerprint_HMAC(t *testing.T) {
	k1, err := NewEphemeralKey()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := NewEphemeralKey()
	if err != nil {
		t.Fatal(err)
	}
	fp1 := Fingerprint("session=xyz", k1)
	fp1Again := Fingerprint("session=xyz", k1)
	fp2 := Fingerprint("session=xyz", k2)

	if fp1 == "" || fp1 != fp1Again {
		t.Errorf("expected deterministic fingerprint for same key, got %q vs %q", fp1, fp1Again)
	}
	if fp1 == fp2 {
		t.Error("expected distinct fingerprints across distinct ephemeral keys")
	}
	if strings.Contains(fp1, "xyz") {
		t.Error("fingerprint must not contain raw value")
	}
}

func FuzzScrubText(f *testing.F) {
	f.Add("Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJ1IjoxfQ.sig")
	f.Add("password=hunter2&api_key=sk-1234567890abcdef123456")
	f.Add("plain benign error message with no secrets")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		_ = ScrubText(s)
	})
}

func TestHeader_RedactsInAllSinks(t *testing.T) {
	const sentinel = "SENTINEL_HEADER_VAL_4m5n6p7q"
	h := Header{Key: "Authorization", Value: New("Bearer " + sentinel)}

	if got, want := h.String(), "Authorization: [REDACTED]"; got != want {
		t.Errorf("Header.String() = %q, want %q", got, want)
	}
	if got := h.GoString(); strings.Contains(got, sentinel) || !strings.Contains(got, "Authorization") || !strings.Contains(got, Placeholder) {
		t.Errorf("Header.GoString() = %q, want redacted key/placeholder without sentinel", got)
	}

	for _, verb := range []string{"%s", "%v", "%+v", "%#v", "%q", "%x"} {
		out := fmt.Sprintf(verb, h)
		if strings.Contains(out, sentinel) {
			t.Errorf("fmt.Sprintf(%q, h) leaked sentinel: %q", verb, out)
		}
	}

	b, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("json.Marshal(Header): %v", err)
	}
	if strings.Contains(string(b), sentinel) || strings.Contains(string(b), "Authorization") {
		t.Errorf("json.Marshal(Header) must omit Key and Value via json:\"-\", got %s", b)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	logger.Info("headers loaded", "header", h, "slice", []Header{h})
	if strings.Contains(logBuf.String(), sentinel) {
		t.Errorf("slog leaked header sentinel: %s", logBuf.String())
	}
}

func TestLoadHeadersFile_ValidAndComments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "headers.txt")
	content := strings.Join([]string{
		"# API authentication headers",
		"   # indented comment",
		"",
		"   \t  ",
		"Authorization: Bearer synth-tok-alpha-9911",
		"  X-API-Key :   synth-key-beta-2233  ",
		"X-Endpoint-Hint: https://api.example.com:8443/v1",
		"",
	}, "\r\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	hdrs, err := LoadHeadersFile(path)
	if err != nil {
		t.Fatalf("LoadHeadersFile(%q) error = %v, want nil", path, err)
	}
	want := []struct{ key, val string }{
		{"Authorization", "Bearer synth-tok-alpha-9911"},
		{"X-API-Key", "synth-key-beta-2233"},
		{"X-Endpoint-Hint", "https://api.example.com:8443/v1"},
	}
	if len(hdrs) != len(want) {
		t.Fatalf("len(LoadHeadersFile) = %d, want %d", len(hdrs), len(want))
	}
	for i, w := range want {
		if hdrs[i].Key != w.key || hdrs[i].Value.Reveal() != w.val {
			t.Errorf("hdrs[%d] = (%q, %q), want (%q, %q)", i, hdrs[i].Key, hdrs[i].Value.Reveal(), w.key, w.val)
		}
	}

	// Stricter mode 0400 must also succeed.
	roPath := filepath.Join(dir, "readonly.hdr")
	if err := os.WriteFile(roPath, []byte("X-ReadOnly: synth-ro-400\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	roHdrs, err := LoadHeadersFile(roPath)
	if err != nil || len(roHdrs) != 1 || roHdrs[0].Key != "X-ReadOnly" || roHdrs[0].Value.Reveal() != "synth-ro-400" {
		t.Fatalf("LoadHeadersFile(0400) = (%+v, %v), want single X-ReadOnly header", roHdrs, err)
	}
}

func TestLoadHeadersFile_ErrorsAndSafety(t *testing.T) {
	const sentinel = "SENTINEL_MUST_NOT_LEAK_8822"
	dir := t.TempDir()

	t.Run("empty_path", func(t *testing.T) {
		if _, err := LoadHeadersFile(""); !errors.Is(err, ErrNotSet) {
			t.Errorf("LoadHeadersFile(\"\") err = %v, want ErrNotSet", err)
		}
	})

	t.Run("directory_not_regular", func(t *testing.T) {
		if _, err := LoadHeadersFile(dir); !errors.Is(err, ErrNotRegular) {
			t.Errorf("LoadHeadersFile(dir) err = %v, want ErrNotRegular", err)
		}
	})

	t.Run("permissions_too_open", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX file permissions are not enforced on Windows")
		}
		p := filepath.Join(dir, "open.hdr")
		if err := os.WriteFile(p, []byte("X-API-Key: "+sentinel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadHeadersFile(p)
		if !errors.Is(err, ErrPermissions) {
			t.Errorf("LoadHeadersFile(0644) err = %v, want ErrPermissions", err)
		}
		if err != nil && strings.Contains(err.Error(), sentinel) {
			t.Errorf("error leaked sentinel: %v", err)
		}
	})

	t.Run("too_large", func(t *testing.T) {
		p := filepath.Join(dir, "huge.hdr")
		big := "X-Big: " + strings.Repeat("a", maxSecretBytes+10) + "\n"
		if err := os.WriteFile(p, []byte(big), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadHeadersFile(p); !errors.Is(err, ErrTooLarge) {
			t.Errorf("LoadHeadersFile(huge) err = %v, want ErrTooLarge", err)
		}
	})

	rejectCases := []struct {
		name    string
		content string
		wantErr error
	}{
		{name: "empty_file", content: "", wantErr: ErrEmpty},
		{name: "comments_only", content: "# only comment\n\n   \n", wantErr: ErrEmpty},
		{name: "missing_colon", content: "Authorization Bearer " + sentinel + "\n"},
		{name: "empty_key", content: "   : " + sentinel + "\n"},
		{name: "whitespace_in_key", content: "Bad Key: " + sentinel + "\n"},
		{name: "empty_value", content: "X-API-Key:   \n", wantErr: ErrEmpty},
		{name: "host_header_exact", content: "Host: example.com\n"},
		{name: "host_header_lowercase", content: "host: example.com\n"},
		{name: "host_header_mixed", content: "hOsT: example.com\n"},
		{name: "cr_in_value", content: "X-Test: " + sentinel + "\rInjected: 1\n"},
		{name: "bare_cr_at_eof", content: "X-Test: " + sentinel + "\r"},
		{name: "cr_in_key", content: "X-Te\rst: " + sentinel + "\n"},
		{name: "nul_in_value", content: "X-Test: " + sentinel + "\x00tail\n"},
		{name: "nul_in_key", content: "X-Te\x00st: " + sentinel + "\n"},
		{name: "placeholder_value", content: "X-API-Key: changeme\n", wantErr: ErrPlaceholder},
		{name: "placeholder_value_case", content: "Authorization: YOUR_API_KEY\n", wantErr: ErrPlaceholder},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".hdr")
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadHeadersFile(p)
			if err == nil {
				t.Fatalf("LoadHeadersFile(%s) succeeded, want error", tc.name)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("LoadHeadersFile(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Errorf("LoadHeadersFile(%s) error leaked sentinel: %v", tc.name, err)
			}
		})
	}

	t.Run("lf_in_parsed_line_rejected", func(t *testing.T) {
		if _, err := parseHeaderLine("X-Test: "+sentinel+"\nInjected: 1", "mem:1"); err == nil {
			t.Fatal("parseHeaderLine with embedded LF succeeded, want error")
		} else if strings.Contains(err.Error(), sentinel) {
			t.Errorf("parseHeaderLine error leaked sentinel: %v", err)
		}
		if _, err := parseHeaderLine("X-Te\nst: "+sentinel, "mem:1"); err == nil {
			t.Fatal("parseHeaderLine with LF in key succeeded, want error")
		} else if strings.Contains(err.Error(), sentinel) {
			t.Errorf("parseHeaderLine error leaked sentinel: %v", err)
		}
	})
}

func TestReadPrivateKeyFile(t *testing.T) {
	dir := t.TempDir()

	// Generate an ephemeral ECDSA key at runtime (never hardcode key PEMs).
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey: %v", err)
	}
	der, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("x509.MarshalECPrivateKey: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	// Extract an interior slice of the encoded key as a leak canary.
	keyCanary := string(bytes.TrimSpace(bytes.Split(keyPEM, []byte("\n"))[1]))

	t.Run("valid_0600", func(t *testing.T) {
		p := filepath.Join(dir, "client.key")
		if err := os.WriteFile(p, keyPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadPrivateKeyFile(p)
		if err != nil {
			t.Fatalf("ReadPrivateKeyFile(0600) error = %v, want nil", err)
		}
		if !bytes.Equal(got, keyPEM) {
			t.Errorf("ReadPrivateKeyFile(0600) returned %d bytes, want %d exact bytes", len(got), len(keyPEM))
		}
	})

	t.Run("valid_0400", func(t *testing.T) {
		p := filepath.Join(dir, "readonly.key")
		if err := os.WriteFile(p, keyPEM, 0o400); err != nil {
			t.Fatal(err)
		}
		got, err := ReadPrivateKeyFile(p)
		if err != nil {
			t.Fatalf("ReadPrivateKeyFile(0400) error = %v, want nil", err)
		}
		if !bytes.Equal(got, keyPEM) {
			t.Errorf("ReadPrivateKeyFile(0400) byte mismatch")
		}
	})

	t.Run("valid_exact_max_size", func(t *testing.T) {
		p := filepath.Join(dir, "exact-max.key")
		buf := bytes.Repeat([]byte("A"), maxPrivateKeyBytes)
		if err := os.WriteFile(p, buf, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadPrivateKeyFile(p)
		if err != nil {
			t.Fatalf("ReadPrivateKeyFile(exact max) error = %v, want nil", err)
		}
		if len(got) != maxPrivateKeyBytes {
			t.Errorf("len(got) = %d, want %d", len(got), maxPrivateKeyBytes)
		}
	})

	t.Run("permissions_rejected", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX file permissions are not enforced on Windows")
		}
		for _, mode := range []os.FileMode{0o644, 0o640, 0o604} {
			p := filepath.Join(dir, fmt.Sprintf("open-%04o.key", mode))
			if err := os.WriteFile(p, keyPEM, mode); err != nil {
				t.Fatal(err)
			}
			// Explicitly chmod so process umask cannot mask the test mode.
			if err := os.Chmod(p, mode); err != nil {
				t.Fatal(err)
			}
			_, err := ReadPrivateKeyFile(p)
			if !errors.Is(err, ErrPermissions) {
				t.Errorf("ReadPrivateKeyFile(mode %04o) err = %v, want ErrPermissions", mode, err)
			}
			if err != nil && strings.Contains(err.Error(), keyCanary) {
				t.Errorf("ReadPrivateKeyFile(mode %04o) error leaked key bytes", mode)
			}
		}
	})

	t.Run("empty_rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			content []byte
		}{
			{"zero_bytes", nil},
			{"whitespace_only", []byte("   \t\r\n  ")},
		} {
			p := filepath.Join(dir, tc.name+".key")
			if err := os.WriteFile(p, tc.content, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadPrivateKeyFile(p); !errors.Is(err, ErrEmpty) {
				t.Errorf("ReadPrivateKeyFile(%s) err = %v, want ErrEmpty", tc.name, err)
			}
		}
	})

	t.Run("too_large_rejected", func(t *testing.T) {
		p := filepath.Join(dir, "oversized.key")
		oversized := append(append([]byte(nil), keyPEM...), bytes.Repeat([]byte("X"), maxPrivateKeyBytes+1)...)
		if err := os.WriteFile(p, oversized, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadPrivateKeyFile(p)
		if !errors.Is(err, ErrTooLarge) {
			t.Errorf("ReadPrivateKeyFile(>256KiB) err = %v, want ErrTooLarge", err)
		}
		if err != nil && strings.Contains(err.Error(), keyCanary) {
			t.Errorf("ReadPrivateKeyFile(>256KiB) error leaked key bytes")
		}
	})

	t.Run("directory_not_regular", func(t *testing.T) {
		if _, err := ReadPrivateKeyFile(dir); !errors.Is(err, ErrNotRegular) {
			t.Errorf("ReadPrivateKeyFile(dir) err = %v, want ErrNotRegular", err)
		}
	})

	t.Run("empty_path_and_missing", func(t *testing.T) {
		if _, err := ReadPrivateKeyFile(""); !errors.Is(err, ErrNotSet) {
			t.Errorf("ReadPrivateKeyFile(\"\") err = %v, want ErrNotSet", err)
		}
		if _, err := ReadPrivateKeyFile(filepath.Join(dir, "does-not-exist.key")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("ReadPrivateKeyFile(missing) err = %v, want os.ErrNotExist", err)
		}
	})
}
