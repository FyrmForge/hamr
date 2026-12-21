package devserver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// shutdownTimeout bounds how long we wait for a child process to exit after
// SIGINT before escalating to SIGKILL. Kept short so a file save doesn't block
// the next build — and so a restart window doesn't stall in-flight requests to
// a half-shutdown child.
const shutdownTimeout = 2 * time.Second

// tailBuffer is a fixed-size ring buffer implementing io.Writer.
// It keeps only the last tailBufSize bytes written, discarding older data.
type tailBuffer struct {
	mu   sync.Mutex
	buf  []byte
	size int
	pos  int // next write position in the ring
	full bool
}

const tailBufSize = 8192

func newTailBuffer() *tailBuffer {
	return &tailBuffer{buf: make([]byte, tailBufSize), size: tailBufSize}
}

func (tb *tailBuffer) Write(p []byte) (int, error) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	n := len(p)
	if n >= tb.size {
		// Data larger than buffer — keep only the last size bytes.
		copy(tb.buf, p[n-tb.size:])
		tb.pos = 0
		tb.full = true
		return n, nil
	}
	// How much fits before wrapping?
	space := tb.size - tb.pos
	if n <= space {
		copy(tb.buf[tb.pos:], p)
		tb.pos += n
		if tb.pos == tb.size {
			tb.pos = 0
			tb.full = true
		}
	} else {
		copy(tb.buf[tb.pos:], p[:space])
		copy(tb.buf, p[space:])
		tb.pos = n - space
		tb.full = true
	}
	return n, nil
}

func (tb *tailBuffer) String() string {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	if !tb.full {
		return string(tb.buf[:tb.pos])
	}
	// Ring has wrapped — [pos:] + [:pos].
	out := make([]byte, tb.size)
	n := copy(out, tb.buf[tb.pos:])
	copy(out[n:], tb.buf[:tb.pos])
	return string(out)
}

func (tb *tailBuffer) Reset() {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	tb.pos = 0
	tb.full = false
}

var _ io.Writer = (*tailBuffer)(nil)

// managedProc is a tracked long-running process plus a done channel that the
// process's single Wait goroutine (in StartProcess) closes when cmd.Wait()
// returns. stopProcess observes done instead of calling Wait itself, so there
// is exactly one reaper for each PID.
type managedProc struct {
	proc *os.Process
	done chan struct{}
}

// ProcessManager handles running one-shot commands and long-running processes.
type ProcessManager struct {
	mu sync.Mutex
	// startMu serializes StartProcess so stop+start of one name is atomic
	// across goroutines (scheduler vs the tunnel toggle).
	// ponytail: global lock held across a blocking stop, so restarting one
	// rule delays starting another; per-name locks if that latency matters.
	startMu       sync.Mutex
	procs         map[string]*managedProc
	logger        *slog.Logger
	OnProcessExit func(rule string, err error, output string)
	onRunLine     func(string) // app and daemon output only, excluding builds and helper commands
	logBuf        *LogBuffer
	logBroker     *SSEBroker
	fileLog       io.Writer // rolling file logger (nil if disabled)
	stdoutSink    io.Writer // overrides os.Stdout when set (TUI mode)
	stderrSink    io.Writer // overrides os.Stderr when set (TUI mode)
	stdinR        *os.File  // read end of pipe, given to child processes
	stdinW        *os.File  // write end, kept open to prevent EOF
	injectedEnv   []string  // hamr-injected vars (e.g. HAMR_STRIPE_MOCK_URL); rule.Env wins on conflicts
}

// SetLogOutput enables streaming process output to a LogBuffer and SSE broker.
func (pm *ProcessManager) SetLogOutput(buf *LogBuffer, broker *SSEBroker) {
	pm.logBuf = buf
	pm.logBroker = broker
}

// SetFileLog enables writing prefixed process output to a rolling file logger.
func (pm *ProcessManager) SetFileLog(w io.Writer) {
	pm.fileLog = w
}

// SetOutputSinks redirects subprocess stdout/stderr away from the terminal
// (os.Stdout / os.Stderr) into the given writers. The file logger fan-out
// configured via SetFileLog is preserved on top. Pass nil writers to clear.
//
// Used by the TUI runtime so child output flows into a bubbletea-managed
// viewport instead of corrupting the rendered frame.
func (pm *ProcessManager) SetOutputSinks(stdout, stderr io.Writer) {
	pm.stdoutSink = stdout
	pm.stderrSink = stderr
}

// SetInjectedEnv configures vars hamr will inject into every spawned rule
// process. Rule-level Env still overrides on key conflict (last-wins via
// buildEnv). Used to feed scaffolded apps the mock URLs hamr is hosting
// (e.g. HAMR_STRIPE_MOCK_URL=http://localhost:3000) so the scaffold's
// main.go doesn't need to hardcode those URLs and they automatically track
// hamr.toml's [proxy].listen.
//
// Safe to call while processes are running (the tunnel toggle swaps env at
// runtime); only processes started afterwards see the new values.
func (pm *ProcessManager) SetInjectedEnv(env []string) {
	pm.mu.Lock()
	pm.injectedEnv = env
	pm.mu.Unlock()
}

// envFor returns the child env for rule: injected vars, then rule.Env on top.
func (pm *ProcessManager) envFor(rule *WatchRule) []string {
	pm.mu.Lock()
	injected := pm.injectedEnv
	pm.mu.Unlock()
	return buildEnv(append(append([]string(nil), injected...), rule.Env...))
}

// isRunning reports whether a long-running process is tracked under name.
func (pm *ProcessManager) isRunning(name string) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	_, ok := pm.procs[name]
	return ok
}

// NewProcessManager creates a new process manager.
func NewProcessManager(logger *slog.Logger) *ProcessManager {
	stdinR, stdinW, _ := os.Pipe()
	return &ProcessManager{
		procs:  make(map[string]*managedProc),
		logger: logger,
		stdinR: stdinR,
		stdinW: stdinW,
	}
}

// RunCommand runs a one-shot command to completion.
// Stdout and stderr are streamed through the logger, and the captured tail
// output is returned regardless of exit status (alongside the error on
// failure) — callers that only care about output on error can ignore it on
// success, while one-shot tools (e.g. the MCP make.run) can surface it.
func (pm *ProcessManager) RunCommand(ctx context.Context, rule *WatchRule) (string, error) {
	pm.logger.Info("running", "rule", rule.Name, "cmd", rule.Cmd)

	cmd := exec.CommandContext(ctx, "sh", "-c", rule.Cmd)
	cmd.Dir = rule.Dir
	cmd.Env = pm.envFor(rule)
	// Match StartProcess / compose invocations: put the child in its own
	// process group, and bound the I/O wait on cancel. Without WaitDelay a
	// compound command whose grandchildren inherit the stdout/stderr pipes
	// keeps cmd.Run() blocked forever after ctx is cancelled, wedging the
	// scheduler and shutdown.
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// exec.CommandContext's default Cancel only Kills the leader PID; with the
	// child in its own process group its grandchildren (e.g. a compiler spawned
	// by `sh -c`) would survive ctx cancel and keep holding ports/files. SIGKILL
	// the whole group instead, mirroring stopProcess on the StartProcess path.
	cmd.Cancel = func() error {
		if pgid, err := syscall.Getpgid(cmd.Process.Pid); err == nil {
			return syscall.Kill(-pgid, syscall.SIGKILL)
		}
		return cmd.Process.Kill()
	}
	color := nextColor()
	capture := newTailBuffer()

	// Show [name:build] when the rule also has a run step, plain [name] otherwise.
	displayName := rule.Name
	if rule.Run != "" {
		displayName = rule.Name + ":build"
	}

	var flush func()
	cmd.Stdout, cmd.Stderr, flush = pm.outputWriters(displayName, color, nil, capture)

	runErr := cmd.Run()
	// Flush any newline-less trailing output (e.g. a crash message) before
	// returning, so the last line of a failing command isn't dropped.
	flush()
	if runErr != nil {
		return capture.String(), fmt.Errorf("rule %q cmd failed: %w", rule.Name, runErr)
	}
	return capture.String(), nil
}

// outputWriters builds a child process's stdout and stderr: the name-prefixed
// terminal output, the shared log buffer when there is one, and extra (tee'd
// to both). flush emits any trailing newline-less line; call it after Wait.
func (pm *ProcessManager) outputWriters(name, color string, onLine func(string), extra ...io.Writer) (stdout, stderr io.Writer, flush func()) {
	stdoutDest, stderrDest := pm.prefixDests()
	psw := newPrefixWriter(stdoutDest, name, color)
	pse := newPrefixWriter(stderrDest, name, color)
	outs := append([]io.Writer{psw}, extra...)
	errs := append([]io.Writer{pse}, extra...)
	var lw *logWriter
	if pm.logBuf != nil {
		lw = newLogWriter(name, color, pm.logBuf, pm.logBroker)
		lw.onLine = onLine
		outs, errs = append(outs, lw), append(errs, lw)
	}
	flush = func() {
		psw.Flush()
		pse.Flush()
		if lw != nil {
			lw.Flush()
		}
	}
	return io.MultiWriter(outs...), io.MultiWriter(errs...), flush
}

// StartProcess starts a long-running process, killing any previous instance.
// The process is tracked and can be stopped via StopAll.
func (pm *ProcessManager) StartProcess(ctx context.Context, rule *WatchRule) error {
	pm.startMu.Lock()
	defer pm.startMu.Unlock()
	pm.stopProcess(rule.Name)

	pm.logger.Info("starting", "rule", rule.Name, "run", rule.Run)

	cmd := exec.CommandContext(ctx, "sh", "-c", rule.Run)
	cmd.Dir = rule.Dir
	cmd.Env = pm.envFor(rule)
	cmd.Stdin = pm.stdinR
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Bound the post-exit I/O wait (same as RunCommand). A long-running Run
	// process can spawn a grandchild that holds the stdout/stderr pipe open and
	// escapes the process group, so after we SIGKILL the group cmd.Wait() would
	// otherwise block forever copying from a pipe that never reaches EOF — which
	// makes stopProcess's `<-mp.done` (and therefore quit) hang indefinitely.
	cmd.WaitDelay = 2 * time.Second
	color := nextColor()
	capture := newTailBuffer()

	// Show [name:run] when the rule also has a build step, plain [name] otherwise.
	displayName := rule.Name
	if rule.Cmd != "" {
		displayName = rule.Name + ":run"
	}

	var flush func()
	cmd.Stdout, cmd.Stderr, flush = pm.outputWriters(displayName, color, pm.onRunLine, capture)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("rule %q start failed: %w", rule.Name, err)
	}

	mp := &managedProc{proc: cmd.Process, done: make(chan struct{})}
	pm.mu.Lock()
	pm.procs[rule.Name] = mp
	pm.mu.Unlock()

	// This is the single Wait owner for the process. It reaps via cmd.Wait()
	// (which also closes the pipes), signals completion on mp.done so
	// stopProcess can observe it without a second Wait, then cleans up the map.
	ruleName := rule.Name
	go func() {
		err := cmd.Wait()
		// Flush trailing newline-less output (e.g. a panic line) before exit.
		flush()
		close(mp.done)
		pm.mu.Lock()
		tracked := pm.procs[ruleName] == mp
		if tracked {
			delete(pm.procs, ruleName)
		}
		cb := pm.OnProcessExit
		pm.mu.Unlock()
		if err != nil {
			pm.logger.Warn("process exited", "rule", ruleName, "err", err)
		}
		// Only invoke callback if the process was still tracked (not intentionally stopped).
		if tracked && cb != nil && err != nil {
			cb(ruleName, err, capture.String())
		}
	}()

	return nil
}

// ClearCallbacks disables all process exit callbacks.
// Used during shutdown to prevent spurious build_error events.
func (pm *ProcessManager) ClearCallbacks() {
	pm.mu.Lock()
	pm.OnProcessExit = nil
	pm.mu.Unlock()
}

// StopAll gracefully stops all tracked processes.
func (pm *ProcessManager) StopAll() {
	pm.mu.Lock()
	names := make([]string, 0, len(pm.procs))
	for name := range pm.procs {
		names = append(names, name)
	}
	pm.mu.Unlock()

	for _, name := range names {
		pm.stopProcess(name)
	}
}

func (pm *ProcessManager) stopProcess(name string) {
	pm.mu.Lock()
	mp, ok := pm.procs[name]
	if !ok {
		pm.mu.Unlock()
		return
	}
	delete(pm.procs, name)
	pm.mu.Unlock()

	pm.logger.Info("stopping", "rule", name)

	// Send SIGINT to the process group.
	proc := mp.proc
	if pgid, err := syscall.Getpgid(proc.Pid); err == nil {
		_ = syscall.Kill(-pgid, syscall.SIGINT)
	} else {
		_ = proc.Signal(syscall.SIGINT)
	}

	// Observe the single Wait owner (StartProcess) reaping the process — do NOT
	// call Wait here, or two goroutines race to reap the same PID.
	select {
	case <-mp.done:
	case <-time.After(shutdownTimeout):
		// The owner may have just finished; only escalate if it hasn't, so we
		// never SIGKILL a PID that's already been reaped (and possibly reused by
		// the OS for an unrelated process).
		select {
		case <-mp.done:
			return
		default:
		}
		pm.logger.Warn("force killing", "rule", name)
		if pgid, err := syscall.Getpgid(proc.Pid); err == nil {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		} else {
			_ = proc.Kill()
		}
		<-mp.done
	}
}

// buildEnv merges rule env vars with the current environment.
// Rule vars override existing values (last-wins).
func buildEnv(ruleEnv []string) []string {
	if len(ruleEnv) == 0 {
		return nil // inherit parent env
	}

	env := os.Environ()
	// Build a map for dedup (last-wins).
	envMap := make(map[string]string, len(env)+len(ruleEnv))
	for _, e := range env {
		if k, _, ok := strings.Cut(e, "="); ok {
			envMap[k] = e
		}
	}
	for _, e := range ruleEnv {
		if k, _, ok := strings.Cut(e, "="); ok {
			envMap[k] = e
		}
	}

	result := make([]string, 0, len(envMap))
	for _, v := range envMap {
		result = append(result, v)
	}
	return result
}

// prefixDests returns the stdout and stderr destinations for prefixWriters.
// Defaults are os.Stdout / os.Stderr; SetOutputSinks overrides them (TUI
// mode). The file logger, if configured, is fanned in regardless so dev logs
// continue to be persisted in either mode.
func (pm *ProcessManager) prefixDests() (stdout, stderr io.Writer) {
	out := io.Writer(os.Stdout)
	if pm.stdoutSink != nil {
		out = pm.stdoutSink
	}
	errW := io.Writer(os.Stderr)
	if pm.stderrSink != nil {
		errW = pm.stderrSink
	}
	if pm.fileLog != nil {
		return io.MultiWriter(out, pm.fileLog), io.MultiWriter(errW, pm.fileLog)
	}
	return out, errW
}

// prefixWriter implements io.Writer, prepending a colored tag to each line
// while passing through the raw bytes (preserving ANSI colors from child
// processes).
type prefixWriter struct {
	dest io.Writer
	tag  []byte // e.g. "\033[36m[site:build]\033[0m "
	buf  []byte
	mu   sync.Mutex
}

var ruleColors = [...]string{
	"\033[36m", // cyan
	"\033[33m", // yellow
	"\033[35m", // magenta
	"\033[32m", // green
	"\033[34m", // blue
}

const colorReset = "\033[0m"

var colorIndex int
var colorMu sync.Mutex

func nextColor() string {
	colorMu.Lock()
	c := ruleColors[colorIndex%len(ruleColors)]
	colorIndex++
	colorMu.Unlock()
	return c
}

func newPrefixWriter(dest io.Writer, name, color string) *prefixWriter {
	tag := []byte(color + "[" + name + "]" + colorReset + " ")
	return &prefixWriter{dest: dest, tag: tag}
}

// termMu serializes writes to the terminal across all output sources
// (child process output, dev server logs, status bar) to prevent
// interleaving and visual corruption.
var termMu sync.Mutex

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.buf = append(w.buf, p...)

	// Fast path: no complete lines yet.
	if bytes.IndexByte(w.buf, '\n') < 0 {
		return len(p), nil
	}

	// Batch all complete lines into one write.
	var out []byte
	for {
		idx := bytes.IndexByte(w.buf, '\n')
		if idx < 0 {
			break
		}
		line := w.buf[:idx]
		w.buf = w.buf[idx+1:]
		out = append(out, w.tag...)
		out = append(out, line...)
		out = append(out, '\r', '\n')
	}

	termMu.Lock()
	_, _ = w.dest.Write(out)
	termMu.Unlock()

	return len(p), nil
}

// Flush emits any buffered partial (newline-less) line — e.g. the final line of
// a process that crashed without a trailing newline, which Write would
// otherwise hold forever. Call once the process has exited.
func (w *prefixWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) == 0 {
		return
	}
	out := append([]byte(nil), w.tag...)
	out = append(out, w.buf...)
	out = append(out, '\r', '\n')
	w.buf = w.buf[:0]
	termMu.Lock()
	_, _ = w.dest.Write(out)
	termMu.Unlock()
}

var _ io.Writer = (*prefixWriter)(nil)
