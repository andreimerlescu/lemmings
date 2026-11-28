package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/andreimerlescu/lemmings/v2/internal/secrets"
)

const (
	maxStdioStderrBytes = 8 << 10 // 8 KiB bounded stderr ring buffer
	stdioGracePeriod    = 2 * time.Second
)

// SplitCommand splits cmd into an argv slice using strict single-quote,
// double-quote, and backslash escaping rules without ever invoking a shell.
//
// Rejects empty/whitespace-only input, NUL bytes, unterminated quotes, and
// trailing unescaped backslashes.
func SplitCommand(cmd string) ([]string, error) {
	if strings.ContainsRune(cmd, 0) {
		return nil, errors.New("command must not contain NUL byte")
	}

	var (
		args     []string
		cur      strings.Builder
		inSingle bool
		inDouble bool
		escaped  bool
		hasToken bool
	)

	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}

		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}

		if inDouble {
			switch ch {
			case '"':
				inDouble = false
			case '\\':
				if i+1 >= len(cmd) {
					return nil, errors.New("unterminated escape sequence in double quotes")
				}
				next := cmd[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					cur.WriteByte(next)
					i++
				} else {
					cur.WriteByte('\\')
				}
			default:
				cur.WriteByte(ch)
			}
			continue
		}

		switch ch {
		case ' ', '\t', '\n', '\r':
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case '\\':
			escaped = true
			hasToken = true
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}

	if escaped {
		return nil, errors.New("unterminated escape sequence at end of command")
	}
	if inSingle {
		return nil, errors.New("unterminated single quote in command")
	}
	if inDouble {
		return nil, errors.New("unterminated double quote in command")
	}
	if hasToken {
		args = append(args, cur.String())
	}
	if len(args) == 0 || args[0] == "" {
		return nil, errors.New("empty command")
	}
	return args, nil
}

// buildStdioEnv constructs a minimal scrubbed child environment containing only
// PATH (if present in host env) plus explicitly allowlisted variable names.
// Host secrets are never inherited unless explicitly named in envAllow.
func buildStdioEnv(envAllow []string) []string {
	env := make([]string, 0, 1+len(envAllow))
	seen := make(map[string]bool, 1+len(envAllow))

	if val, ok := os.LookupEnv("PATH"); ok {
		env = append(env, "PATH="+val)
		seen["PATH"] = true
	}
	for _, rawName := range envAllow {
		name := strings.TrimSpace(rawName)
		if name == "" || seen[name] || strings.ContainsAny(name, "=\r\n\x00") {
			continue
		}
		seen[name] = true
		if val, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+val)
		}
	}
	return env
}

// stderrRing is a fixed-capacity ring buffer for capturing child stderr without
// unbounded memory growth. Safe for concurrent use.
type stderrRing struct {
	mu   sync.Mutex
	buf  []byte
	pos  int
	full bool
}

func newStderrRing(capacity int) *stderrRing {
	return &stderrRing{buf: make([]byte, capacity)}
}

func (r *stderrRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	capN := len(r.buf)
	if capN == 0 || len(p) == 0 {
		return len(p), nil
	}
	if len(p) >= capN {
		copy(r.buf, p[len(p)-capN:])
		r.pos = 0
		r.full = true
		return len(p), nil
	}
	first := min(len(p), capN-r.pos)
	copy(r.buf[r.pos:], p[:first])
	rem := len(p) - first
	if rem > 0 {
		copy(r.buf, p[first:])
		r.pos = rem
		r.full = true
	} else {
		r.pos += first
		if r.pos == capN {
			r.pos = 0
			r.full = true
		}
	}
	return len(p), nil
}

// ScrubbedString returns the buffered stderr bytes in chronological order,
// scrubbed of known credential patterns via secrets.ScrubText.
func (r *stderrRing) ScrubbedString() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.full && r.pos == 0 {
		return ""
	}
	var raw []byte
	if r.full {
		raw = make([]byte, len(r.buf))
		n := copy(raw, r.buf[r.pos:])
		copy(raw[n:], r.buf[:r.pos])
	} else {
		raw = bytes.Clone(r.buf[:r.pos])
	}
	return strings.TrimSpace(secrets.ScrubText(string(raw)))
}

type stdioRPCResult struct {
	resp rpcResponse
	raw  []byte
	err  error
}

// mcpStdioProcess owns a single stdio MCP subprocess and its stdout/stderr
// reader goroutines.
//
// Concurrency model (C1/C2/R2):
//   - Owner: MCPClient.
//   - Goroutines: stdoutLoop and stderrLoop, both tracked by wg and joined in
//     close() BEFORE cmd.Wait() is called (honoring os/exec's StdoutPipe /
//     StderrPipe contract so there is never a pipe-close race).
//   - Stop trigger: closing stdin, bounded grace period, then Process.Kill().
//   - Locks: writeMu serializes writes to stdin; mu guards pending (bounded at
//     maxPendingRPC), closed, and closeErr.
type mcpStdioProcess struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	stderr     io.ReadCloser
	maxLineLen int64
	stderrBuf  *stderrRing

	writeMu  sync.Mutex
	mu       sync.Mutex
	pending  map[string]chan stdioRPCResult
	closed   bool
	closeErr error
	closedCh chan struct{}

	wg        sync.WaitGroup
	closeOnce sync.Once
}

func (c *MCPClient) ensureStdioProcess() (*mcpStdioProcess, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.stdioProc != nil {
		p := c.stdioProc
		c.mu.Unlock()
		return p, nil
	}
	c.mu.Unlock()

	c.connectMu.Lock()
	defer c.connectMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClientClosed
	}
	if c.stdioProc != nil {
		p := c.stdioProc
		c.mu.Unlock()
		return p, nil
	}
	c.mu.Unlock()

	proc, err := startStdioProcess(c.argv, c.envAllow, effectiveMaxBody(c.auth.MaxBodyBytes))
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = proc.close(context.Background())
		return nil, ErrClientClosed
	}
	c.stdioProc = proc
	c.mu.Unlock()
	return proc, nil
}

func startStdioProcess(argv, envAllow []string, maxLineBytes int64) (*mcpStdioProcess, error) {
	if len(argv) == 0 {
		return nil, errors.New("mcp stdio: empty argv")
	}

	// #nosec G204 -- argv is parsed without a shell by SplitCommand from explicit user config.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = buildStdioEnv(envAllow)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp stdio stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("mcp stdio stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("mcp stdio stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp stdio start %q: %w", argv[0], err)
	}

	p := &mcpStdioProcess{
		cmd:        cmd,
		stdin:      stdin,
		stdout:     stdout,
		stderr:     stderr,
		maxLineLen: effectiveMaxBody(maxLineBytes),
		stderrBuf:  newStderrRing(maxStdioStderrBytes),
		pending:    make(map[string]chan stdioRPCResult),
		closedCh:   make(chan struct{}),
	}

	p.wg.Go(p.stderrLoop)
	p.wg.Go(p.stdoutLoop)
	return p, nil
}

func (p *mcpStdioProcess) stderrLoop() {
	buf := make([]byte, 4096)
	for {
		n, err := p.stderr.Read(buf)
		if n > 0 {
			_, _ = p.stderrBuf.Write(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (p *mcpStdioProcess) stdoutLoop() {
	br := bufio.NewReaderSize(p.stdout, 8192)
	lineBuf := make([]byte, 0, 512)

	for {
		line, eof, err := readBoundedStdioLine(br, p.maxLineLen, &lineBuf)
		if err != nil {
			p.failAll(p.withStderr(err))
			return
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var msg rpcResponse
			if json.Unmarshal(trimmed, &msg) == nil {
				if key, ok := rpcIDKey(msg.ID); ok {
					p.mu.Lock()
					ch := p.pending[key]
					delete(p.pending, key)
					p.mu.Unlock()
					if ch != nil {
						ch <- stdioRPCResult{resp: msg, raw: bytes.Clone(trimmed)}
					}
				}
			}
		}
		if eof {
			p.failAll(p.withStderr(io.EOF))
			return
		}
	}
}

func readBoundedStdioLine(br *bufio.Reader, maxBytes int64, buf *[]byte) ([]byte, bool, error) {
	*buf = (*buf)[:0]
	var count int64
	for {
		b, err := br.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return *buf, true, nil
			}
			return nil, false, err
		}
		if b == '\n' {
			if len(*buf) > 0 && (*buf)[len(*buf)-1] == '\r' {
				*buf = (*buf)[:len(*buf)-1]
			}
			return *buf, false, nil
		}
		count++
		if count > maxBytes {
			return nil, false, ErrBodyTooLarge
		}
		*buf = append(*buf, b)
	}
}

func (p *mcpStdioProcess) withStderr(err error) error {
	diag := p.stderrBuf.ScrubbedString()
	if diag == "" {
		return err
	}
	return fmt.Errorf("%w (stderr: %s)", err, diag)
}

func (p *mcpStdioProcess) failAll(err error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.closeErr = err
	for id, ch := range p.pending {
		ch <- stdioRPCResult{err: err}
		delete(p.pending, id)
	}
	close(p.closedCh)
	p.mu.Unlock()
}

func (p *mcpStdioProcess) lastError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closeErr
}

func (p *mcpStdioProcess) registerPending(idKey string) (<-chan stdioRPCResult, error) {
	ch := make(chan stdioRPCResult, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		if p.closeErr != nil {
			return nil, p.closeErr
		}
		return nil, ErrClientClosed
	}
	if len(p.pending) >= maxPendingRPC {
		return nil, ErrPendingLimitExceeded
	}
	p.pending[idKey] = ch
	return ch, nil
}

func (p *mcpStdioProcess) deletePending(idKey string) {
	p.mu.Lock()
	delete(p.pending, idKey)
	p.mu.Unlock()
}

func (p *mcpStdioProcess) writeLine(payload []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()

	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrClientClosed
	}

	line := make([]byte, len(payload)+1)
	copy(line, payload)
	line[len(payload)] = '\n'
	if _, err := p.stdin.Write(line); err != nil {
		return p.withStderr(err)
	}
	return nil
}

// close performs clean shutdown: closes stdin, waits up to a bounded grace
// period for stdout/stderr pipes to reach EOF, force-kills on expiry, joins
// all reader goroutines, and calls cmd.Wait() to reap the child process.
func (p *mcpStdioProcess) close(ctx context.Context) error {
	var closeErr error
	p.closeOnce.Do(func() {
		p.failAll(ErrClientClosed)

		// Closing stdin asks the MCP stdio server to exit cleanly.
		p.writeMu.Lock()
		_ = p.stdin.Close()
		p.writeMu.Unlock()

		// Join stdoutLoop and stderrLoop before calling cmd.Wait (required by
		// os/exec StdoutPipe/StderrPipe). The helper goroutine is always joined
		// via <-pipesDone before close returns (R2).
		pipesDone := make(chan struct{})
		go func() {
			p.wg.Wait()
			close(pipesDone)
		}()

		grace := stdioGracePeriod
		if ctx != nil {
			if dl, ok := ctx.Deadline(); ok {
				if rem := time.Until(dl); rem < grace {
					grace = max(rem, 50*time.Millisecond)
				}
			}
		}

		timer := time.NewTimer(grace)
		defer timer.Stop()

		var ctxDone <-chan struct{}
		if ctx != nil {
			ctxDone = ctx.Done()
		}

		select {
		case <-pipesDone:
		case <-timer.C:
			if p.cmd.Process != nil {
				_ = p.cmd.Process.Kill()
			}
			<-pipesDone
		case <-ctxDone:
			if p.cmd.Process != nil {
				_ = p.cmd.Process.Kill()
			}
			<-pipesDone
		}

		// Reap child process to prevent zombies. Ignore expected exit status
		// caused by stdin EOF or Kill during shutdown.
		_ = p.cmd.Wait()
	})
	return closeErr
}

func (c *MCPClient) callStdio(ctx context.Context, method string, params any, notify bool) CallOutcome {
	start := time.Now()
	out := CallOutcome{
		Protocol:  MCP,
		Operation: method,
		URL:       c.safeURL,
		Backend:   "stdio",
	}

	proc, err := c.ensureStdioProcess()
	if err != nil {
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(err)
		out.Err = err
		return out
	}

	reqMsg := rpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	var (
		idKey  string
		respCh <-chan stdioRPCResult
	)
	if !notify {
		id := c.nextID.Add(1)
		reqMsg.ID = id
		idKey = rpcIntIDKey(id)
		respCh, err = proc.registerPending(idKey)
		if err != nil {
			out.Duration = time.Since(start)
			out.ErrorKind = classifyError(err)
			out.Err = fmt.Errorf("mcp stdio %s: %w", method, err)
			return out
		}
	}

	payload, err := json.Marshal(reqMsg)
	if err != nil {
		if idKey != "" {
			proc.deletePending(idKey)
		}
		out.Duration = time.Since(start)
		out.ErrorKind = "mcp-encode"
		out.Err = fmt.Errorf("mcp stdio marshal %q: %w", method, err)
		return out
	}
	out.BytesOut = int64(len(payload)) + 1

	if err := proc.writeLine(payload); err != nil {
		if idKey != "" {
			proc.deletePending(idKey)
		}
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp stdio write %s: %w", method, err)
		return out
	}
	out.FramesSent = 1

	if notify {
		out.Duration = time.Since(start)
		return out
	}

	reqCtx, cancel := withRequestTimeout(ctx, c.auth.Timeout)
	defer cancel()

	select {
	case res := <-respCh:
		return finishStdioReply(out, start, method, res)
	case <-reqCtx.Done():
		proc.deletePending(idKey)
		out.Duration = time.Since(start)
		out.ErrorKind = classifyError(reqCtx.Err())
		out.Err = fmt.Errorf("mcp stdio %s: %w", method, proc.withStderr(reqCtx.Err()))
		return out
	case <-proc.closedCh:
		// Prioritize an already-delivered reply when the child exits right
		// after writing the JSON-RPC response line to stdout.
		select {
		case res := <-respCh:
			return finishStdioReply(out, start, method, res)
		default:
		}
		proc.deletePending(idKey)
		out.Duration = time.Since(start)
		err := proc.lastError()
		if err == nil {
			err = ErrClientClosed
		}
		out.ErrorKind = classifyError(err)
		out.Err = fmt.Errorf("mcp stdio %s: %w", method, err)
		return out
	}
}

func finishStdioReply(out CallOutcome, start time.Time, method string, res stdioRPCResult) CallOutcome {
	out.Duration = time.Since(start)
	if res.err != nil {
		out.ErrorKind = classifyError(res.err)
		out.Err = fmt.Errorf("mcp stdio %s: %w", method, res.err)
		return out
	}
	out.TTFB = out.Duration
	out.FramesRecv = 1
	out.BytesIn = int64(len(res.raw))
	out.Body = res.raw
	if res.resp.Error != nil {
		out.ErrorKind = "mcp-rpc-error"
		out.Err = fmt.Errorf("mcp %s: %w", method, res.resp.Error)
		return out
	}
	out.ResultJSON = res.resp.Result
	return out
}
