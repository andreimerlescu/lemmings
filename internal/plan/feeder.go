package plan

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

// Feeder modes and resource bounds (R3).
const (
	FeederModeCircular   = "circular"
	FeederModeRandom     = "random"
	FeederModeUnique     = "unique"
	FeederModePerLemming = "per-lemming"

	MaxFeedersPerPlan = 16
	MaxFeederBytes    = 32 << 20
	MaxFeederRows     = 250_000

	maxFeederColumns = 1024
)

// ErrFeederExhausted is returned by Feeder.Next in unique mode once all rows
// have been consumed (or if the feeder has no rows).
var ErrFeederExhausted = errors.New("feeder rows exhausted")

// FeederConfig declares a CSV, TSV, or JSONL data feeder attached to a Plan.
type FeederConfig struct {
	Name      string `yaml:"name" json:"name"`
	File      string `yaml:"file" json:"file"`
	Format    string `yaml:"format,omitempty" json:"format,omitempty"`
	Mode      string `yaml:"mode,omitempty" json:"mode,omitempty"`
	Delimiter string `yaml:"delimiter,omitempty" json:"delimiter,omitempty"`
}

// Feeder is an immutable, lock-free data table loaded from a CSV, TSV, or
// JSONL file and shared across lemming goroutines.
//
// Concurrency and ownership policy (R1, C2): columns, csvRows, and jsonRows
// are populated once during LoadFeeder / LoadFeederFromReader and never
// mutated thereafter. cursor is updated exclusively via atomic operations.
// Columns and Next return freshly allocated copies owned by the caller.
// String, GoString, and MarshalJSON redact all row data (S5, S6).
type Feeder struct {
	name     string
	mode     string
	columns  []string
	csvRows  [][]string
	jsonRows []map[string]string
	cursor   atomic.Uint64
}

// String implements fmt.Stringer with unconditional redaction (S5, S6).
func (f *Feeder) String() string {
	return "[Feeder redacted]"
}

// GoString implements fmt.GoStringer with unconditional redaction (S5, S6).
func (f *Feeder) GoString() string {
	return "[Feeder redacted]"
}

// MarshalJSON implements json.Marshaler with unconditional redaction (S5, S6).
func (f *Feeder) MarshalJSON() ([]byte, error) {
	return []byte(`"[Feeder redacted]"`), nil
}

// Name returns the feeder's configured identifier.
func (f *Feeder) Name() string {
	if f == nil {
		return ""
	}
	return f.name
}

// Mode returns the feeder's normalized row selection mode.
func (f *Feeder) Mode() string {
	if f == nil {
		return ""
	}
	return f.mode
}

// Len returns the number of data rows loaded in the feeder.
func (f *Feeder) Len() int {
	if f == nil {
		return 0
	}
	if f.csvRows != nil {
		return len(f.csvRows)
	}
	return len(f.jsonRows)
}

// Columns returns a freshly allocated copy of the feeder's column names.
func (f *Feeder) Columns() []string {
	if f == nil || len(f.columns) == 0 {
		return nil
	}
	return slices.Clone(f.columns)
}

// Next selects the next row according to the feeder's mode and returns a
// freshly allocated map[string]string owned exclusively by the caller (C2).
//
//   - circular: wraps around rows via an atomic counter.
//   - unique: returns each row at most once via lock-free CAS, then ErrFeederExhausted.
//   - per-lemming: deterministically selects row (lemmingNum-1) mod Len.
//   - random: selects uniformly using rng (falling back to global rand if nil).
func (f *Feeder) Next(lemmingNum int64, rng *rand.Rand) (map[string]string, error) {
	n := f.Len()
	if n == 0 {
		return nil, ErrFeederExhausted
	}
	switch f.mode {
	case FeederModeCircular:
		idx := f.cursor.Add(1) - 1
		return f.rowCopy(int(idx % uint64(n))), nil
	case FeederModeUnique:
		limit := uint64(n)
		for {
			cur := f.cursor.Load()
			if cur >= limit {
				return nil, ErrFeederExhausted
			}
			if f.cursor.CompareAndSwap(cur, cur+1) {
				return f.rowCopy(int(cur)), nil
			}
		}
	case FeederModePerLemming:
		slot := (lemmingNum - 1) % int64(n)
		if slot < 0 {
			slot += int64(n)
		}
		return f.rowCopy(int(slot)), nil
	case FeederModeRandom:
		var idx int
		if rng != nil {
			idx = rng.Intn(n)
		} else {
			idx = rand.Intn(n)
		}
		return f.rowCopy(idx), nil
	default:
		return nil, fmt.Errorf("feeder %q has unsupported mode %q", f.name, f.mode)
	}
}

func (f *Feeder) rowCopy(idx int) map[string]string {
	if f.csvRows != nil {
		row := f.csvRows[idx]
		out := make(map[string]string, len(f.columns))
		for i, col := range f.columns {
			out[col] = row[i]
		}
		return out
	}
	return maps.Clone(f.jsonRows[idx])
}

// LoadFeeder opens and parses the CSV, TSV, or JSONL file configured by cfg.
//
// Relative cfg.File paths are confined strictly inside baseDir via lexical
// traversal checks and os.OpenInRoot so ".." segments and symlinks cannot
// escape baseDir (S9). Explicit absolute paths are permitted. In both cases
// the opened file handle is checked to be a regular file no larger than
// MaxFeederBytes, and parsing enforces both MaxFeederBytes and MaxFeederRows.
// Returned errors never echo feeder cell or row values (S5).
func LoadFeeder(cfg FeederConfig, baseDir string) (*Feeder, error) {
	if _, _, _, err := validateFeederConfig(cfg, true); err != nil {
		return nil, err
	}
	f, _, err := openConfinedRegularFile(cfg.File, baseDir, MaxFeederBytes, "feeder "+cfg.Name)
	if err != nil {
		return nil, err
	}
	defer f.Close() // read-only handle

	return LoadFeederFromReader(cfg, f)
}

// LoadFeederFromReader parses a feeder from r according to cfg, enforcing
// MaxFeederBytes and MaxFeederRows without echoing cell values in errors (R3, S5).
func LoadFeederFromReader(cfg FeederConfig, r io.Reader) (*Feeder, error) {
	if r == nil {
		return nil, fmt.Errorf("feeder %q: reader must not be nil", cfg.Name)
	}
	format, mode, delim, err := validateFeederConfig(cfg, false)
	if err != nil {
		return nil, err
	}

	cr := &boundedReader{r: r, limit: MaxFeederBytes}
	switch format {
	case "csv", "tsv":
		return loadCSVFeeder(cfg.Name, mode, delim, cr)
	case "jsonl":
		return loadJSONLFeeder(cfg.Name, mode, cr)
	default:
		return nil, fmt.Errorf("feeder %q: unsupported format %q", cfg.Name, format)
	}
}

func validateFeederConfig(cfg FeederConfig, requireFile bool) (format, mode string, delim rune, err error) {
	if !isEnvVarName(cfg.Name) {
		return "", "", 0, fmt.Errorf("feeder name %q must match [A-Za-z_][A-Za-z0-9_]*", cfg.Name)
	}
	if requireFile {
		if strings.TrimSpace(cfg.File) == "" {
			return "", "", 0, fmt.Errorf("feeder %q: file path must not be empty", cfg.Name)
		}
		if hasControlChars(cfg.File) {
			return "", "", 0, fmt.Errorf("feeder %q: file path must not contain CR, LF, or NUL", cfg.Name)
		}
		if !filepath.IsAbs(cfg.File) {
			if _, err := validateRelativePathLexical(cfg.File); err != nil {
				return "", "", 0, fmt.Errorf("feeder %q: %w", cfg.Name, err)
			}
		}
	} else if hasControlChars(cfg.File) {
		return "", "", 0, fmt.Errorf("feeder %q: file path must not contain CR, LF, or NUL", cfg.Name)
	}

	rawFmt := strings.ToLower(strings.TrimSpace(cfg.Format))
	if rawFmt == "" {
		switch strings.ToLower(filepath.Ext(strings.TrimSpace(cfg.File))) {
		case ".csv":
			rawFmt = "csv"
		case ".tsv":
			rawFmt = "tsv"
		case ".jsonl", ".ndjson":
			rawFmt = "jsonl"
		default:
			return "", "", 0, fmt.Errorf("feeder %q: cannot infer format from %q (set format to csv, tsv, or jsonl)", cfg.Name, cfg.File)
		}
	}
	switch rawFmt {
	case "csv":
		format = "csv"
		delim = ','
	case "tsv":
		format = "tsv"
		delim = '\t'
	case "jsonl", "ndjson":
		format = "jsonl"
	default:
		return "", "", 0, fmt.Errorf("feeder %q: unsupported format %q (allowed: csv, tsv, jsonl, ndjson)", cfg.Name, cfg.Format)
	}

	rawMode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if rawMode == "" {
		mode = FeederModeCircular
	} else {
		switch rawMode {
		case FeederModeCircular, FeederModeRandom, FeederModeUnique, FeederModePerLemming:
			mode = rawMode
		default:
			return "", "", 0, fmt.Errorf("feeder %q: unsupported mode %q (allowed: circular, random, unique, per-lemming)", cfg.Name, cfg.Mode)
		}
	}

	if cfg.Delimiter != "" {
		if format == "jsonl" {
			return "", "", 0, fmt.Errorf("feeder %q: delimiter is not valid for jsonl format", cfg.Name)
		}
		if !utf8.ValidString(cfg.Delimiter) || utf8.RuneCountInString(cfg.Delimiter) != 1 {
			return "", "", 0, fmt.Errorf("feeder %q: delimiter must be a single valid UTF-8 character", cfg.Name)
		}
		r, _ := utf8.DecodeRuneInString(cfg.Delimiter)
		if r == 0 || r == '\r' || r == '\n' || r == '"' || r == utf8.RuneError {
			return "", "", 0, fmt.Errorf("feeder %q: invalid delimiter character", cfg.Name)
		}
		delim = r
	}

	return format, mode, delim, nil
}

// validateRelativePathLexical rejects empty paths, control characters, and
// relative paths that traverse above the base directory.
func validateRelativePathLexical(rawPath string) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", errors.New("file path must not be empty")
	}
	if hasControlChars(rawPath) {
		return "", errors.New("file path must not contain CR, LF, or NUL")
	}
	if filepath.VolumeName(rawPath) != "" {
		return "", errors.New("relative file path must not contain volume prefix")
	}
	// Reject Windows-style backslash traversal segments uniformly across platforms.
	if strings.ContainsRune(rawPath, '\\') {
		return "", errors.New("relative file path must not contain backslashes")
	}
	cleaned := filepath.Clean(rawPath)
	if cleaned == "." || cleaned == ".." ||
		strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("relative file path %q escapes plan directory", rawPath)
	}
	return cleaned, nil
}

// openConfinedRegularFile opens rawPath safely. Relative paths are confined to
// baseDir via lexical validation and os.OpenInRoot (blocking ".." and symlink
// escapes). Explicit absolute paths are opened directly. The opened handle is
// verified via Stat to be a regular file of at most maxBytes bytes (no TOCTOU).
func openConfinedRegularFile(rawPath, baseDir string, maxBytes int64, label string) (*os.File, string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return nil, "", fmt.Errorf("%s: file path must not be empty", label)
	}
	if hasControlChars(rawPath) {
		return nil, "", fmt.Errorf("%s: file path must not contain CR, LF, or NUL", label)
	}

	var (
		f        *os.File
		resolved string
		err      error
	)
	if filepath.IsAbs(rawPath) {
		resolved = filepath.Clean(rawPath)
		f, err = os.Open(resolved)
		if err != nil {
			return nil, "", fmt.Errorf("%s: open %q: %w", label, resolved, err)
		}
	} else {
		rel, lexErr := validateRelativePathLexical(rawPath)
		if lexErr != nil {
			return nil, "", fmt.Errorf("%s: %w", label, lexErr)
		}
		dir := baseDir
		if strings.TrimSpace(dir) == "" {
			dir = "."
		}
		f, err = os.OpenInRoot(dir, rel)
		if err != nil {
			return nil, "", fmt.Errorf("%s: open %q: %w", label, rawPath, err)
		}
		joined := filepath.Join(dir, rel)
		if abs, absErr := filepath.Abs(joined); absErr == nil {
			resolved = abs
		} else {
			resolved = joined
		}
	}

	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, "", fmt.Errorf("%s: stat %q: %w", label, rawPath, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, "", fmt.Errorf("%s: %q is not a regular file", label, rawPath)
	}
	if fi.Size() > maxBytes {
		_ = f.Close()
		return nil, "", fmt.Errorf("%s: %q exceeds maximum size of %d bytes", label, rawPath, maxBytes)
	}
	return f, resolved, nil
}

type boundedReader struct {
	r        io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.exceeded {
		return 0, io.EOF
	}
	rem := (b.limit + 1) - b.read
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := b.r.Read(p)
	b.read += int64(n)
	if b.read > b.limit {
		b.exceeded = true
		return 0, io.EOF
	}
	return n, err
}

func loadCSVFeeder(name, mode string, delim rune, br *boundedReader) (*Feeder, error) {
	r := csv.NewReader(br)
	r.Comma = delim
	r.FieldsPerRecord = 0 // enforce header column count on all subsequent records
	r.ReuseRecord = false

	header, err := r.Read()
	if br.exceeded {
		return nil, fmt.Errorf("feeder %q exceeds maximum size of %d bytes", name, MaxFeederBytes)
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("feeder %q: CSV input is empty", name)
		}
		return nil, fmt.Errorf("feeder %q: invalid CSV header row", name)
	}
	if len(header) == 0 {
		return nil, fmt.Errorf("feeder %q: CSV header row must contain at least 1 column", name)
	}
	if len(header) > maxFeederColumns {
		return nil, fmt.Errorf("feeder %q: CSV header exceeds maximum of %d columns", name, maxFeederColumns)
	}

	// Strip UTF-8 BOM from first header cell if present.
	header[0] = strings.TrimPrefix(header[0], "\xef\xbb\xbf")

	columns := make([]string, len(header))
	seenCols := make(map[string]bool, len(header))
	for i, rawCol := range header {
		col := strings.TrimSpace(rawCol)
		if col == "" {
			return nil, fmt.Errorf("feeder %q: CSV header column %d is empty", name, i+1)
		}
		if hasControlChars(col) {
			return nil, fmt.Errorf("feeder %q: CSV header column %d must not contain CR, LF, or NUL", name, i+1)
		}
		if seenCols[col] {
			return nil, fmt.Errorf("feeder %q: duplicate CSV header column %q", name, col)
		}
		seenCols[col] = true
		columns[i] = col
	}

	var rows [][]string
	rowNum := 1
	for {
		rec, err := r.Read()
		if br.exceeded {
			return nil, fmt.Errorf("feeder %q exceeds maximum size of %d bytes", name, MaxFeederBytes)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		rowNum++
		if err != nil {
			if errors.Is(err, csv.ErrFieldCount) {
				return nil, fmt.Errorf("feeder %q: CSV row %d has wrong number of columns", name, rowNum)
			}
			return nil, fmt.Errorf("feeder %q: CSV parse error at row %d", name, rowNum)
		}
		if len(rows) >= MaxFeederRows {
			return nil, fmt.Errorf("feeder %q exceeds maximum of %d rows", name, MaxFeederRows)
		}
		rowCopy := make([]string, len(columns))
		copy(rowCopy, rec)
		rows = append(rows, rowCopy)
	}

	if len(rows) == 0 {
		return nil, fmt.Errorf("feeder %q contains no data rows", name)
	}

	return &Feeder{
		name:    name,
		mode:    mode,
		columns: columns,
		csvRows: rows,
	}, nil
}

func loadJSONLFeeder(name, mode string, br *boundedReader) (*Feeder, error) {
	reader := bufio.NewReaderSize(br, 64<<10)
	var (
		rows     []map[string]string
		columns  []string
		seenCols = make(map[string]bool)
		lineNum  = 0
	)

	for {
		line, err := reader.ReadBytes('\n')
		if br.exceeded {
			return nil, fmt.Errorf("feeder %q exceeds maximum size of %d bytes", name, MaxFeederBytes)
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("feeder %q: read error at line %d", name, lineNum+1)
		}
		if len(line) == 0 && errors.Is(err, io.EOF) {
			break
		}
		lineNum++
		if lineNum == 1 {
			line = bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf})
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			if errors.Is(err, io.EOF) {
				break
			}
			continue
		}

		if len(rows) >= MaxFeederRows {
			return nil, fmt.Errorf("feeder %q exceeds maximum of %d rows", name, MaxFeederRows)
		}

		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var obj map[string]any
		if decErr := dec.Decode(&obj); decErr != nil || obj == nil {
			return nil, fmt.Errorf("feeder %q: line %d is not a valid JSON object", name, lineNum)
		}
		var trailing json.RawMessage
		if decErr := dec.Decode(&trailing); !errors.Is(decErr, io.EOF) {
			return nil, fmt.Errorf("feeder %q: line %d contains trailing data after JSON object", name, lineNum)
		}

		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		slices.Sort(keys)

		row := make(map[string]string, len(obj))
		for _, k := range keys {
			if k == "" || hasControlChars(k) {
				return nil, fmt.Errorf("feeder %q: line %d has invalid column name", name, lineNum)
			}
			if !seenCols[k] {
				if len(columns) >= maxFeederColumns {
					return nil, fmt.Errorf("feeder %q exceeds maximum of %d distinct columns", name, maxFeederColumns)
				}
				seenCols[k] = true
				columns = append(columns, k)
			}
			val, ok := stringifyJSONValue(obj[k])
			if !ok {
				return nil, fmt.Errorf("feeder %q: line %d column %q cannot be stringified", name, lineNum, k)
			}
			row[k] = val
		}
		rows = append(rows, row)

		if errors.Is(err, io.EOF) {
			break
		}
	}

	if len(rows) == 0 {
		return nil, fmt.Errorf("feeder %q contains no data rows", name)
	}

	return &Feeder{
		name:     name,
		mode:     mode,
		columns:  columns,
		jsonRows: rows,
	}, nil
}
