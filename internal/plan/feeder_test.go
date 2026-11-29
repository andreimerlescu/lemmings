package plan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestLoadFeederFromReader_CSV_TSV_JSONL(t *testing.T) {
	t.Run("CSV with BOM and custom delimiter", func(t *testing.T) {
		raw := "\xef\xbb\xbfid;email;role\n1;a@example.test;admin\n2;b@example.test;user\n"
		f, err := LoadFeederFromReader(FeederConfig{
			Name:      "users",
			Format:    "csv",
			Delimiter: ";",
		}, strings.NewReader(raw))
		if err != nil {
			t.Fatalf("LoadFeederFromReader CSV: %v", err)
		}
		if f.Name() != "users" || f.Mode() != FeederModeCircular || f.Len() != 2 {
			t.Fatalf("metadata mismatch: name=%q mode=%q len=%d", f.Name(), f.Mode(), f.Len())
		}
		wantCols := []string{"id", "email", "role"}
		if !reflect.DeepEqual(f.Columns(), wantCols) {
			t.Fatalf("Columns() = %v, want %v", f.Columns(), wantCols)
		}
		// Defensive copy check on Columns() and Next().
		cols := f.Columns()
		cols[0] = "MUTATED"
		if f.Columns()[0] != "id" {
			t.Fatal("Columns() aliased internal slice")
		}
		r0, err := f.Next(1, nil)
		if err != nil {
			t.Fatalf("Next(0): %v", err)
		}
		if r0["id"] != "1" || r0["email"] != "a@example.test" || r0["role"] != "admin" {
			t.Fatalf("row 0 mismatch: %+v", r0)
		}
		r0["email"] = "MUTATED"
		// Wrap back around to row 0 and confirm original row wasn't mutated.
		_, _ = f.Next(2, nil)
		r0Again, err := f.Next(3, nil)
		if err != nil {
			t.Fatalf("Next(wrap): %v", err)
		}
		if r0Again["email"] != "a@example.test" {
			t.Fatalf("Next() aliased internal row: got %q", r0Again["email"])
		}
	})

	t.Run("TSV format inferred from extension", func(t *testing.T) {
		raw := "sku\tprice\nA-1\t12.50\nB-2\t99.00\n"
		f, err := LoadFeederFromReader(FeederConfig{
			Name: "catalog",
			File: "catalog.tsv",
		}, strings.NewReader(raw))
		if err != nil {
			t.Fatalf("LoadFeederFromReader TSV: %v", err)
		}
		row, err := f.Next(1, nil)
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if row["sku"] != "A-1" || row["price"] != "12.50" {
			t.Fatalf("unexpected TSV row: %+v", row)
		}
	})

	t.Run("JSONL / NDJSON stringifies all top-level types cleanly", func(t *testing.T) {
		raw := "\xef\xbb\xbf" +
			`{"id":9007199254740993,"active":true,"note":null,"name":"alice","meta":{"tier":"pro"},"tags":["a","b"]}` + "\n\n" +
			`{"id":2,"active":false,"name":"bob","extra":42.5}` + "\n"
		f, err := LoadFeederFromReader(FeederConfig{
			Name: "accounts",
			File: "accounts.ndjson",
		}, strings.NewReader(raw))
		if err != nil {
			t.Fatalf("LoadFeederFromReader JSONL: %v", err)
		}
		if f.Len() != 2 {
			t.Fatalf("Len() = %d, want 2", f.Len())
		}
		wantCols := []string{"active", "id", "meta", "name", "note", "tags", "extra"}
		if !reflect.DeepEqual(f.Columns(), wantCols) {
			t.Fatalf("Columns() = %v, want %v", f.Columns(), wantCols)
		}
		r0, err := f.Next(1, nil)
		if err != nil {
			t.Fatalf("Next 0: %v", err)
		}
		if r0["id"] != "9007199254740993" || r0["active"] != "true" || r0["note"] != "null" ||
			r0["meta"] != `{"tier":"pro"}` || r0["tags"] != `["a","b"]` {
			t.Fatalf("row 0 mismatch: %+v", r0)
		}
		// Mutating returned JSONL map must not mutate internal row.
		r0["name"] = "MUTATED"
		r1, err := f.Next(2, nil)
		if err != nil {
			t.Fatalf("Next 1: %v", err)
		}
		if r1["id"] != "2" || r1["active"] != "false" || r1["extra"] != "42.5" {
			t.Fatalf("row 1 mismatch: %+v", r1)
		}
		r0Again, _ := f.Next(3, nil)
		if r0Again["name"] != "alice" {
			t.Fatalf("JSONL Next() aliased internal row: got %q", r0Again["name"])
		}
	})
}

func TestFeeder_AllModesAndConcurrency(t *testing.T) {
	csvData := "id\n0\n1\n2\n3\n4\n"

	t.Run("circular concurrent", func(t *testing.T) {
		f, err := LoadFeederFromReader(FeederConfig{
			Name: "c", Format: "csv", Mode: FeederModeCircular,
		}, strings.NewReader(csvData))
		if err != nil {
			t.Fatal(err)
		}
		const workers, draws = 10, 50
		counts := make([]int, 5)
		var mu sync.Mutex
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				<-start
				for range draws {
					row, err := f.Next(1, nil)
					if err != nil {
						t.Errorf("unexpected error: %v", err)
						return
					}
					idx := int(row["id"][0] - '0')
					mu.Lock()
					counts[idx]++
					mu.Unlock()
				}
			})
		}
		close(start)
		wg.Wait()
		for i, c := range counts {
			if c != (workers*draws)/5 {
				t.Errorf("row %d drawn %d times, want %d", i, c, (workers*draws)/5)
			}
		}
	})

	t.Run("unique concurrent exhaustion", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("id\n")
		const totalRows = 200
		for i := range totalRows {
			fmt.Fprintf(&sb, "row-%d\n", i)
		}
		f, err := LoadFeederFromReader(FeederConfig{
			Name: "u", Format: "csv", Mode: FeederModeUnique,
		}, strings.NewReader(sb.String()))
		if err != nil {
			t.Fatal(err)
		}
		const workers = 16
		seen := make(map[string]int, totalRows)
		exhausted := 0
		var mu sync.Mutex
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				<-start
				for range 30 {
					row, err := f.Next(1, nil)
					mu.Lock()
					if errors.Is(err, ErrFeederExhausted) {
						exhausted++
					} else if err != nil {
						t.Errorf("unexpected error: %v", err)
					} else {
						seen[row["id"]]++
					}
					mu.Unlock()
				}
			})
		}
		close(start)
		wg.Wait()
		if len(seen) != totalRows {
			t.Fatalf("seen %d unique rows, want %d", len(seen), totalRows)
		}
		for id, cnt := range seen {
			if cnt != 1 {
				t.Errorf("row %q drawn %d times in unique mode, want 1", id, cnt)
			}
		}
		if exhausted != workers*30-totalRows {
			t.Errorf("exhausted count = %d, want %d", exhausted, workers*30-totalRows)
		}
	})

	t.Run("per-lemming deterministic mapping", func(t *testing.T) {
		f, err := LoadFeederFromReader(FeederConfig{
			Name: "pl", Format: "csv", Mode: FeederModePerLemming,
		}, strings.NewReader(csvData))
		if err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			num  int64
			want string
		}{
			{1, "0"}, {2, "1"}, {5, "4"}, {6, "0"}, {12, "1"}, {0, "4"},
		}
		for _, tc := range cases {
			row, err := f.Next(tc.num, nil)
			if err != nil {
				t.Fatalf("Next(%d): %v", tc.num, err)
			}
			if row["id"] != tc.want {
				t.Errorf("per-lemming(%d) = %q, want %q", tc.num, row["id"], tc.want)
			}
		}
	})

	t.Run("random uses caller RNG deterministically", func(t *testing.T) {
		f, err := LoadFeederFromReader(FeederConfig{
			Name: "r", Format: "csv", Mode: FeederModeRandom,
		}, strings.NewReader(csvData))
		if err != nil {
			t.Fatal(err)
		}
		rngA := rand.New(rand.NewSource(42))
		rngB := rand.New(rand.NewSource(42))
		for i := range 20 {
			a, errA := f.Next(1, rngA)
			b, errB := f.Next(1, rngB)
			if errA != nil || errB != nil || a["id"] != b["id"] {
				t.Fatalf("draw %d diverged: (%v,%v) vs (%v,%v)", i, a, errA, b, errB)
			}
		}
		// Nil RNG still works safely without panicking.
		if _, err := f.Next(1, nil); err != nil {
			t.Fatalf("random Next with nil rng failed: %v", err)
		}
	})

	t.Run("nil feeder returns ErrFeederExhausted", func(t *testing.T) {
		var nilFeeder *Feeder
		if _, err := nilFeeder.Next(1, nil); !errors.Is(err, ErrFeederExhausted) {
			t.Errorf("nil feeder Next() err = %v, want ErrFeederExhausted", err)
		}
		if nilFeeder.Len() != 0 || nilFeeder.Name() != "" || nilFeeder.Mode() != "" || nilFeeder.Columns() != nil {
			t.Error("nil feeder accessors returned non-zero values")
		}
	})
}

func TestLoadFeeder_PathConfinementAndSecurity(t *testing.T) {
	outer := t.TempDir()
	planDir := filepath.Join(outer, "plans")
	subDir := filepath.Join(planDir, "data")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(outer, "outside.csv"), "secret\nOUTSIDE-SENTINEL\n")
	writeTestFile(t, filepath.Join(subDir, "users.csv"), "user,tok\nalice,SENTINEL-FEEDER-VAL-99\n")

	// Valid relative path under baseDir succeeds.
	f, err := LoadFeeder(FeederConfig{Name: "users", File: "data/users.csv"}, planDir)
	if err != nil {
		t.Fatalf("LoadFeeder relative valid: %v", err)
	}
	if f.Len() != 1 {
		t.Fatalf("Len() = %d, want 1", f.Len())
	}

	// SEC-10: String/GoString/MarshalJSON redact row values.
	rawJSON, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("json.Marshal(Feeder): %v", err)
	}
	for _, out := range []string{f.String(), f.GoString(), fmt.Sprintf("%+v", f), string(rawJSON)} {
		if strings.Contains(out, "SENTINEL-FEEDER-VAL-99") || strings.Contains(out, "alice") {
			t.Errorf("Feeder formatting leaked data: %q", out)
		}
	}

	// Explicit absolute path succeeds.
	absFile := filepath.Join(outer, "outside.csv")
	if _, err := LoadFeeder(FeederConfig{Name: "abs_ok", File: absFile}, planDir); err != nil {
		t.Fatalf("LoadFeeder explicit absolute path should succeed: %v", err)
	}

	// Relative traversal escaping baseDir is rejected.
	for _, badPath := range []string{
		"",
		"   ",
		"../outside.csv",
		"data/../../outside.csv",
		"data/users.csv\x00.txt",
		"data/users.csv\r\n",
		`..\outside.csv`,
	} {
		if _, err := LoadFeeder(FeederConfig{Name: "bad", File: badPath}, planDir); err == nil {
			t.Errorf("LoadFeeder(%q) expected error, got nil", badPath)
		}
	}

	// Directory rejected (non-regular file).
	if _, err := LoadFeeder(FeederConfig{Name: "dir", File: "data", Format: "csv"}, planDir); err == nil {
		t.Error("LoadFeeder on directory expected error")
	}

	// Symlink inside baseDir pointing outside baseDir rejected by os.OpenInRoot.
	if runtime.GOOS != "windows" {
		linkPath := filepath.Join(planDir, "escape-link.csv")
		if err := os.Symlink(absFile, linkPath); err == nil {
			if _, err := LoadFeeder(FeederConfig{Name: "sym", File: "escape-link.csv"}, planDir); err == nil {
				t.Error("LoadFeeder via escaping symlink should be rejected")
			}
		}
	}
}

func TestLoadFeederFromReader_ErrorsAndNoSecretLeak(t *testing.T) {
	canary := "fake-not-real-feeder-" + t.Name()

	cases := []struct {
		name string
		cfg  FeederConfig
		body string
	}{
		{"invalid feeder name", FeederConfig{Name: "1bad", Format: "csv"}, "a\n1\n"},
		{"unknown format", FeederConfig{Name: "x", Format: "xml"}, "a\n1\n"},
		{"cannot infer format", FeederConfig{Name: "x", File: "data.txt"}, "a\n1\n"},
		{"unknown mode", FeederConfig{Name: "x", Format: "csv", Mode: "bogus"}, "a\n1\n"},
		{"multi-char delimiter", FeederConfig{Name: "x", Format: "csv", Delimiter: "::"}, "a\n1\n"},
		{"newline delimiter", FeederConfig{Name: "x", Format: "csv", Delimiter: "\n"}, "a\n1\n"},
		{"delimiter on jsonl", FeederConfig{Name: "x", Format: "jsonl", Delimiter: ","}, `{"a":1}`},
		{"empty CSV", FeederConfig{Name: "x", Format: "csv"}, ""},
		{"header-only CSV", FeederConfig{Name: "x", Format: "csv"}, "a,b\n"},
		{"duplicate CSV column", FeederConfig{Name: "x", Format: "csv"}, "a,a\n1,2\n"},
		{"empty CSV column", FeederConfig{Name: "x", Format: "csv"}, "a,\n1,2\n"},
		{"wrong column count", FeederConfig{Name: "x", Format: "csv"}, "a,b\n" + canary + "\n"},
		{"malformed CSV quote", FeederConfig{Name: "x", Format: "csv"}, "a\n\"unclosed-" + canary + "\n"},
		{"empty JSONL", FeederConfig{Name: "x", Format: "jsonl"}, "   \n\n"},
		{"JSONL array instead of object", FeederConfig{Name: "x", Format: "jsonl"}, `["` + canary + `"]` + "\n"},
		{"JSONL null instead of object", FeederConfig{Name: "x", Format: "jsonl"}, "null\n"},
		{"JSONL invalid json", FeederConfig{Name: "x", Format: "jsonl"}, `{"k":"` + canary + `"`},
		{"JSONL trailing data", FeederConfig{Name: "x", Format: "jsonl"}, `{"k":"` + canary + `"} extra`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadFeederFromReader(tc.cfg, strings.NewReader(tc.body))
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if strings.Contains(err.Error(), canary) {
				t.Errorf("S5 violation: error echoed feeder value: %q", err.Error())
			}
		})
	}
}

func FuzzParseFeeder(f *testing.F) {
	f.Add("csv", ",", []byte("id,name\n1,alice\n2,bob\n"))
	f.Add("tsv", "\t", []byte("k\tv\na\tb\n"))
	f.Add("jsonl", "", []byte("{\"id\":1,\"name\":\"alice\"}\n{\"id\":2,\"ok\":true}\n"))
	f.Add("csv", ";", []byte("a;b\n\"x;y\";z\n"))
	f.Add("jsonl", "", []byte("not json\n"))

	f.Fuzz(func(t *testing.T, format, delim string, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		cfg := FeederConfig{
			Name:      "fuzz_feed",
			Format:    format,
			Mode:      FeederModeCircular,
			Delimiter: delim,
		}
		feeder, err := LoadFeederFromReader(cfg, bytes.NewReader(data))
		if err != nil {
			return
		}
		if feeder.Len() <= 0 || feeder.Len() > MaxFeederRows {
			t.Fatalf("unexpected row count: %d", feeder.Len())
		}
		rng := rand.New(rand.NewSource(1))
		row, err := feeder.Next(1, rng)
		if err != nil {
			t.Fatalf("Next on valid circular feeder failed: %v", err)
		}
		if row == nil {
			t.Fatal("Next returned nil row")
		}
		// Re-parsing identical input must be deterministic.
		feeder2, err := LoadFeederFromReader(cfg, bytes.NewReader(data))
		if err != nil {
			t.Fatalf("second parse failed unexpectedly: %v", err)
		}
		if feeder2.Len() != feeder.Len() || !reflect.DeepEqual(feeder2.Columns(), feeder.Columns()) {
			t.Fatalf("nondeterministic parse: len %d vs %d", feeder.Len(), feeder2.Len())
		}
	})
}
