package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/andreimerlescu/lemmings/v2/internal/importer"
)

const maxImportSteps = 10000

// runImport implements the `lemmings import` subcommand, converting cURL
// commands, HAR 1.2 recordings, or OpenAPI 3.0/3.1 specifications into
// validated, credential-free Lemmings YAML plans.
//
// Supported invocations:
//
//	lemmings import <curl|har|openapi> [flags] [input-file]
//	lemmings import -from <curl|har|openapi> [-in <file>] [-out <file>] [flags]
//
// When no output file (-o / -out) is specified, only the generated YAML is
// written to stdout so output piping (`> plan.yaml`) stays clean.
func runImport(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fromFlag := fs.String("from", "", "source format: curl, har, or openapi (optional when passed as first argument)")
	inFlag := fs.String("in", "", "input file path ('-' or omitted reads stdin)")
	oFlag := fs.String("o", "", "write output YAML to file instead of stdout")
	outFlag := fs.String("out", "", "alias for -o")
	nameFlag := fs.String("name", "", "override top-level YAML plan name")
	baseURLFlag := fs.String("base-url", "", "override inferred target base URL (http:// or https://)")
	includeMutations := fs.Bool("include-mutations", false, "include mutating OpenAPI operations (POST/PUT/PATCH/DELETE/OPTIONS)")
	includeAssets := fs.Bool("include-assets", false, "include static asset requests when importing HAR archives")
	maxSteps := fs.Int("max-steps", importer.DefaultMaxSteps, "maximum number of plan steps to emit (1..10000)")

	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: lemmings import <curl|har|openapi> [flags] [input-file]")
		fmt.Fprintln(stderr, "       lemmings import -from <curl|har|openapi> [-in <file>] [-out <file>] [flags]")
		fs.PrintDefaults()
	}

	if len(args) == 0 {
		fs.Usage()
		return exitError
	}

	var (
		posFormat string
		parseArgs = args
	)
	if !strings.HasPrefix(args[0], "-") {
		posFormat = args[0]
		parseArgs = args[1:]
	}

	if err := fs.Parse(parseArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitError
	}

	var hasFrom, hasIn, hasO, hasOut bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "from":
			hasFrom = true
		case "in":
			hasIn = true
		case "o":
			hasO = true
		case "out":
			hasOut = true
		}
	})

	if posFormat != "" && hasFrom {
		fmt.Fprintln(stderr, "import error: cannot specify both positional format and -from")
		return exitError
	}

	rem := fs.Args()
	format := strings.TrimSpace(posFormat)
	if format == "" && hasFrom {
		format = strings.TrimSpace(*fromFlag)
	}
	if format == "" && len(rem) > 0 {
		format = strings.TrimSpace(rem[0])
		rem = rem[1:]
	}
	if format == "" {
		fs.Usage()
		return exitError
	}

	if len(rem) > 1 {
		fmt.Fprintln(stderr, "import error: at most one input file may be specified")
		fs.Usage()
		return exitError
	}
	if len(rem) == 1 && hasIn {
		fmt.Fprintln(stderr, "import error: cannot combine -in with a positional input file")
		return exitError
	}

	inputPath := strings.TrimSpace(*inFlag)
	if len(rem) == 1 {
		inputPath = strings.TrimSpace(rem[0])
	}

	if hasO && hasOut {
		fmt.Fprintln(stderr, "import error: cannot specify both -o and -out")
		return exitError
	}
	outPath := strings.TrimSpace(*oFlag)
	if hasOut {
		outPath = strings.TrimSpace(*outFlag)
	}

	if *maxSteps < 1 || *maxSteps > maxImportSteps {
		fmt.Fprintf(stderr, "import error: -max-steps must be 1..%d, got %d\n", maxImportSteps, *maxSteps)
		return exitError
	}

	var (
		r      io.Reader
		closer io.Closer
	)
	if inputPath == "" || inputPath == "-" {
		if stdin == nil {
			fmt.Fprintln(stderr, "import error: stdin reader is unavailable")
			return exitError
		}
		r = stdin
	} else {
		f, err := os.Open(inputPath)
		if err != nil {
			fmt.Fprintf(stderr, "import error: open input %q: %v\n", inputPath, err)
			return exitError
		}
		fi, err := f.Stat()
		if err != nil {
			_ = f.Close() // read-only handle; stat error already reported
			fmt.Fprintf(stderr, "import error: stat input %q: %v\n", inputPath, err)
			return exitError
		}
		if fi.IsDir() {
			_ = f.Close() // read-only handle
			fmt.Fprintf(stderr, "import error: input path %q is a directory\n", inputPath)
			return exitError
		}
		r = f
		closer = f
	}
	if closer != nil {
		defer func() { _ = closer.Close() }() // read-only input handle
	}

	res, err := importer.Import(format, r, importer.Options{
		Name:             strings.TrimSpace(*nameFlag),
		BaseURL:          strings.TrimSpace(*baseURLFlag),
		IncludeMutations: *includeMutations,
		IncludeAssets:    *includeAssets,
		MaxSteps:         *maxSteps,
	})
	if err != nil {
		fmt.Fprintln(stderr, "import error:", err)
		return exitError
	}

	if outPath == "" || outPath == "-" {
		if _, err := io.WriteString(stdout, res.YAML); err != nil {
			fmt.Fprintln(stderr, "import write error:", err)
			return exitError
		}
		return exitOK
	}

	if err := writeImportFileAtomic(outPath, []byte(res.YAML)); err != nil {
		fmt.Fprintln(stderr, "import write error:", err)
		return exitError
	}

	stepWord := "steps"
	if res.StepCount == 1 {
		stepWord = "step"
	}
	fmt.Fprintf(stderr, "imported %s plan -> %s (%d %s, base URL: %s)\n",
		strings.ToLower(format), outPath, res.StepCount, stepWord, res.BaseURL)
	if len(res.RedactedHeaders) > 0 {
		fmt.Fprintf(stderr, "stripped credentials: %s (supply at runtime via -auth-bearer-file or -header-file, chmod 600)\n",
			strings.Join(res.RedactedHeaders, ", "))
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	return exitOK
}

// writeImportFileAtomic writes data to path via a mode-0600 temp file and
// atomic rename, refusing directories, symlinks, and control characters (E2/S8/S9).
func writeImportFileAtomic(path string, data []byte) (err error) {
	if strings.ContainsAny(path, "\r\n\x00") {
		return errors.New("output path must not contain CR, LF, or NUL")
	}
	if fi, statErr := os.Lstat(path); statErr == nil {
		if fi.IsDir() {
			return fmt.Errorf("output path %q is a directory", path)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlink %q", path)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("stat output path %q: %w", path, statErr)
	}

	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
			return fmt.Errorf("create output directory %q: %w", dir, mkErr)
		}
	}

	tmp, err := os.CreateTemp(dir, ".lemmings-import-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()        // best effort; primary error already set
			_ = os.Remove(tmpName) // best effort cleanup of temp file
		}
	}()

	if err = tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err = tmp.Write(data); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err = tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err = os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename to %q: %w", path, err)
	}
	return nil
}
