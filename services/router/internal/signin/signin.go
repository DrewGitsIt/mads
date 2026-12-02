// Package signin runs a provider's login headless on this host and carries
// it to the user's browser on any device (docs/SIGNIN-ANYWHERE-DESIGN.md).
//
// A sign-in is the provider's CLI (provider.SignInFlow) run with pipes, no
// pty, plus its state:
//
//	starting → waiting (prompts known) → finishing (CLI exited 0) → signed_in
//	                                   ↘ failed (exit ≠ 0) | timed_out | cancelled
//
// One runs per login at a time, bound to the device that started it, and
// for at most Deadline. Its prompts (URLs carrying the OAuth state, device
// codes) live only here and in the starter's responses: never in the event
// log, never in the Router's own log.
package signin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/providers/provider"
)

// State is where a sign-in is.
type State string

const (
	Starting  State = "starting"
	Waiting   State = "waiting"
	Finishing State = "finishing"
	SignedIn  State = "signed_in"
	Failed    State = "failed"
	TimedOut  State = "timed_out"
	Cancelled State = "cancelled"
)

// Ended reports whether s is final.
func (s State) Ended() bool {
	switch s {
	case SignedIn, Failed, TimedOut, Cancelled:
		return true
	}
	return false
}

// DefaultDeadline is how long a sign-in may run before its CLI is killed
// (Drew, 2026-12-01: short for safety; a retry is one click).
const DefaultDeadline = 2 * time.Minute

// DefaultLongPoll is the longest GET /sessions/{id}/auth/sign-in/{sid}
// waits for a change.
const DefaultLongPoll = 25 * time.Second

// keepEnded is how long an ended sign-in can still be read, so the
// starter's next poll sees how it ended.
const keepEnded = 5 * time.Minute

// MaxCallbackQuery caps a forwarded callback's query (the code and state).
const MaxCallbackQuery = 8 << 10

// maxCallbackBody caps the CLI's answer to a forwarded callback.
const maxCallbackBody = 64 << 10

// maxPrompts bounds what one sign-in remembers of its CLI's prompts.
const maxPrompts = 16

// Starter is who started a sign-in: a paired device, by the fingerprint the
// Mesh Service stamps on what it relays, or this device's user (the install
// token), Device "".
type Starter struct {
	Device string
	// Name is the device's name as the Mesh Service gave it; "" for this
	// device.
	Name string
}

var (
	// ErrNotFound is a sign-in that doesn't exist, belongs to another
	// session, or was started by someone else: all one answer, 404.
	ErrNotFound = errors.New("no such sign-in")
	// ErrNoPaste is a code pasted into a flow that takes none.
	ErrNoPaste = errors.New("this sign-in takes no pasted code")
	// ErrBadCode is a pasted code the provider can't use.
	ErrBadCode = errors.New("that doesn't look like the code the page shows")
	// ErrEnded is a code or callback for a sign-in that is over.
	ErrEnded = errors.New("this sign-in has ended")
	// ErrNoAnswer is a callback the CLI's listener didn't answer.
	ErrNoAnswer = errors.New("the sign-in command didn't answer")
	// ErrClosed is a start after the Router began stopping.
	ErrClosed = errors.New("sign-in is shutting down")
)

// BusyError is a start for a login whose sign-in someone else holds.
type BusyError struct{ Holder Starter }

func (e *BusyError) Error() string {
	if e.Holder.Device == "" {
		return "A sign-in is in progress from this login's own device"
	}
	return "A sign-in is in progress from " + e.Holder.Name
}

// RefusedError is a callback the runner won't forward, and why.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "callback refused: " + e.Reason }

// Options configures a Runner.
type Options struct {
	// Dir holds each sign-in's browser helper ($MADS_HOME/run/signin).
	Dir string
	// Deadline is DefaultDeadline when zero.
	Deadline time.Duration
	// LongPoll is DefaultLongPoll when zero.
	LongPoll time.Duration
	// Env is the CLI's base environment; nil is os.Environ().
	Env []string
	// MarkSignedIn tells the Data Service the login is signed in, after
	// the CLI exits 0 (the same call POST /accounts/signed-in makes).
	MarkSignedIn func(ctx context.Context, account string) error
	// Record notes a device's sign-in starting and ending (the device
	// activity log). ctx is the start request's, values only; never given
	// a prompt. Nil records nothing.
	Record func(ctx context.Context, v View)
}

// Request is one start.
type Request struct {
	SessionID string
	Account   string
	Provider  string
	Flow      provider.SignIn
	Starter   Starter
	// Context's values go to Options.Record (the starter's identity).
	Context context.Context
}

// View is a sign-in as its starter reads it.
type View struct {
	ID        string            `json:"id"`
	SessionID string            `json:"session_id"`
	Provider  string            `json:"provider"`
	Account   string            `json:"account"`
	State     State             `json:"state"`
	Version   int64             `json:"version"`
	Prompts   []provider.Prompt `json:"prompts"`
	Reason    string            `json:"reason,omitempty"`
	ExpiresAt time.Time         `json:"expires_at"`
	// Paste says the flow takes a pasted code (POST .../code).
	Paste bool `json:"paste"`
}

// CallbackAnswer is the CLI's answer to a forwarded callback.
type CallbackAnswer struct {
	Status      int    `json:"status"`
	Location    string `json:"location,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Body        string `json:"body"`
}

// Runner holds this Router's sign-ins.
type Runner struct {
	opts Options

	mu     sync.Mutex
	byID   map[string]*signIn
	live   map[string]*signIn // by account, while not ended
	closed bool
	wg     sync.WaitGroup // one per sign-in's process, until it is reaped
}

// New returns a Runner.
func New(opts Options) *Runner {
	if opts.Deadline <= 0 {
		opts.Deadline = DefaultDeadline
	}
	if opts.LongPoll <= 0 {
		opts.LongPoll = DefaultLongPoll
	}
	// A Router that stopped hard (or crashed) left its sign-ins' helpers:
	// their CLIs died with it, so nothing uses them.
	if opts.Dir != "" {
		if entries, err := os.ReadDir(opts.Dir); err == nil {
			for _, e := range entries {
				_ = os.RemoveAll(filepath.Join(opts.Dir, e.Name()))
			}
		}
	}
	return &Runner{opts: opts, byID: map[string]*signIn{}, live: map[string]*signIn{}}
}

type signIn struct {
	id, sessionID, account, provider string
	starter                          Starter
	flow                             provider.SignIn
	expires                          time.Time
	recordCtx                        context.Context
	records                          chan View // nil: nothing recorded
	dir                              string
	cmd                              *exec.Cmd
	stdin                            io.WriteCloser
	browser                          *os.File
	deadline                         *time.Timer
	watchMu                          sync.Mutex // Watch is called in order, never concurrently
	stdinMu                          sync.Mutex

	// Under Runner.mu.
	state        State
	version      int64
	prompts      []provider.Prompt
	reason       string
	changed      chan struct{} // closed and replaced on every change
	lastStderr   string
	callbackUsed bool
	exited       bool
	endedAt      time.Time
}

func (s *signIn) view() View {
	return View{
		ID: s.id, SessionID: s.sessionID, Provider: s.provider, Account: s.account,
		State: s.state, Version: s.version, Prompts: append([]provider.Prompt{}, s.prompts...),
		Reason: s.reason, ExpiresAt: s.expires, Paste: s.flow.Paste != nil,
	}
}

// bump records a change and wakes the long-polls. Under Runner.mu.
func (s *signIn) bump() {
	s.version++
	close(s.changed)
	s.changed = make(chan struct{})
}

// Start runs req's CLI. A login already signing in answers *BusyError,
// unless the same starter holds it: then the old one is cancelled and this
// one replaces it.
func (r *Runner) Start(req Request) (View, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return View{}, ErrClosed
	}
	r.sweepLocked()
	if cur := r.live[req.Account]; cur != nil {
		if cur.starter.Device != req.Starter.Device {
			return View{}, &BusyError{Holder: cur.starter}
		}
		r.endLocked(cur, Cancelled, "Replaced by a new sign-in")
	}
	id, err := newID()
	if err != nil {
		return View{}, err
	}
	ctx := req.Context
	if ctx == nil {
		ctx = context.Background()
	}
	s := &signIn{
		id: id, sessionID: req.SessionID, account: req.Account, provider: req.Provider,
		starter: req.Starter, flow: req.Flow, recordCtx: context.WithoutCancel(ctx),
		expires: time.Now().Add(r.opts.Deadline), state: Starting, version: 1, changed: make(chan struct{}),
	}
	if r.opts.Record != nil && req.Starter.Device != "" {
		s.records = make(chan View, 4)
		go r.recorder(s)
	}
	if err := r.spawnLocked(s); err != nil {
		if s.records != nil {
			close(s.records)
		}
		s.cleanup()
		return View{}, err
	}
	r.byID[id] = s
	r.live[req.Account] = s
	s.deadline = time.AfterFunc(r.opts.Deadline, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.endLocked(s, TimedOut, fmt.Sprintf("The sign-in didn't finish within %s", humanDuration(r.opts.Deadline)))
	})
	log.Printf("signin: %s started a %s sign-in (%s)", starterLabel(req.Starter), req.Provider, id[:8])
	r.record(s)
	return s.view(), nil
}

func humanDuration(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		if d == time.Minute {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return d.String()
}

func starterLabel(s Starter) string {
	if s.Device == "" {
		return "this device"
	}
	return "device " + s.Name
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// spawnLocked starts s's CLI: its stdout and stderr on pipes, its stdin a
// pipe for a pasted code, $BROWSER (and open/xdg-open first on PATH) the
// helper that hands a URL to s.browser.
func (r *Runner) spawnLocked(s *signIn) error {
	if len(s.flow.Argv) == 0 || !filepath.IsAbs(s.flow.Argv[0]) {
		return errors.New("signin: the login command must be an absolute path")
	}
	s.dir = filepath.Join(r.opts.Dir, s.id)
	helper, binDir, fifo, err := writeHelper(s.dir)
	if err != nil {
		return err
	}
	// Read and write, so the helper's open never blocks and the read end
	// never sees EOF between helpers. Non-blocking, so the poller holds the
	// read and closing the file ends it (os.OpenFile leaves a fifo
	// blocking on macOS, where a read would outlive the sign-in).
	fd, err := syscall.Open(fifo, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("signin: open browser pipe: %w", err)
	}
	s.browser = os.NewFile(uintptr(fd), fifo)

	base := r.opts.Env
	if base == nil {
		base = os.Environ()
	}
	env := make([]string, 0, len(base)+len(s.flow.Env)+2)
	path := ""
	for _, kv := range base {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "BROWSER":
			continue
		case "PATH":
			path = v
			continue
		}
		env = append(env, kv)
	}
	env = append(env, s.flow.Env...)
	env = append(env, "BROWSER="+helper, "PATH="+binDir+string(os.PathListSeparator)+path)

	cmd := exec.Command(s.flow.Argv[0], s.flow.Argv[1:]...)
	// Never the install or a scoped token, as every agent spawn.
	cmd.Env = localauth.ScrubEnv(env)
	cmd.Dir = s.dir
	// Its own process group: a cancel kills whatever it started too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return err
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{outR, outW, errR, errW} {
			_ = f.Close()
		}
		return fmt.Errorf("signin: start %s: %w", filepath.Base(s.flow.Argv[0]), err)
	}
	_ = outW.Close()
	_ = errW.Close()
	s.cmd, s.stdin = cmd, stdin

	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); r.read(s, outR, provider.SourceStdout) }()
	go func() { defer readers.Done(); r.read(s, errR, provider.SourceStderr) }()
	go r.read(s, s.browser, provider.SourceBrowser)
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		err := cmd.Wait()
		// Whatever the CLI left running in its group (a browser helper, a
		// child of its own) goes with it, however it exited.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		// The last lines (a failure's reason) are read before the exit is;
		// a child it left holding the pipes doesn't hold the sign-in up.
		done := make(chan struct{})
		go func() { readers.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
		_ = outR.Close()
		_ = errR.Close()
		r.exited(s, err)
	}()
	return nil
}

// writeHelper writes dir's browser helper: a script that hands its last
// argument, the URL, to the fifo beside it. It is $BROWSER, and open and
// xdg-open in bin/ for a CLI that ignores $BROWSER.
func writeHelper(dir string) (helper, binDir, fifo string, err error) {
	binDir = filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("signin: %w", err)
	}
	fifo = filepath.Join(dir, "browser.pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		return "", "", "", fmt.Errorf("signin: browser pipe: %w", err)
	}
	script := "#!/bin/sh\n" +
		"# mads sign-in: hands the URL to mads instead of opening a browser here.\n" +
		"for a in \"$@\"; do url=$a; done\n" +
		"printf '%s\\n' \"$url\" > " + shellQuote(fifo) + "\n"
	helper = filepath.Join(dir, "browser")
	for _, p := range []string{helper, filepath.Join(binDir, "open"), filepath.Join(binDir, "xdg-open")} {
		if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
			return "", "", "", fmt.Errorf("signin: %w", err)
		}
	}
	return helper, binDir, fifo, nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// scanLines splits on \n or \r (a CLI redrawing its line), dropping empty
// tokens' terminators the same way.
func scanLines(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// read feeds src's lines to the flow's Watch until the pipe closes.
func (r *Runner) read(s *signIn, f io.Reader, src provider.Source) {
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	sc.Split(scanLines)
	for sc.Scan() {
		r.watch(s, src, sc.Text())
	}
	// A line past the buffer: keep draining so the CLI never blocks on a
	// full pipe.
	_, _ = io.Copy(io.Discard, f)
}

func (r *Runner) watch(s *signIn, src provider.Source, line string) {
	if src == provider.SourceStderr {
		if text, _ := provider.PlainText(line); strings.TrimSpace(text) != "" {
			r.mu.Lock()
			s.lastStderr = strings.TrimSpace(text)
			r.mu.Unlock()
		}
	}
	if s.flow.Watch == nil {
		return
	}
	s.watchMu.Lock()
	prompts := s.flow.Watch(src, line)
	s.watchMu.Unlock()
	if len(prompts) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.state != Starting && s.state != Waiting {
		return
	}
	for _, p := range prompts {
		if len(s.prompts) < maxPrompts {
			s.prompts = append(s.prompts, p)
		}
	}
	s.state = Waiting
	s.bump()
}

// exited settles s once its CLI is reaped: exit 0 marks the login signed
// in; anything else fails with the last thing it said on stderr. A sign-in
// already ended (cancelled, timed out) stays as it ended.
func (r *Runner) exited(s *signIn, err error) {
	r.mu.Lock()
	s.exited = true
	_ = s.stdin.Close()
	if s.state.Ended() {
		r.mu.Unlock()
		s.cleanup()
		return
	}
	if err != nil {
		reason := s.lastStderr
		if reason == "" {
			reason = "The sign-in command " + exitText(err)
		}
		if len(reason) > 300 {
			reason = reason[:300] + "…"
		}
		r.endLocked(s, Failed, reason)
		r.mu.Unlock()
		s.cleanup()
		return
	}
	s.state = Finishing
	s.bump()
	r.mu.Unlock()
	s.cleanup()

	// The login itself worked: a failed mark is logged, not shown (the next
	// answered turn clears the signed-out state anyway).
	if r.opts.MarkSignedIn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := r.opts.MarkSignedIn(ctx, s.account); err != nil {
			log.Printf("signin: mark %s signed in: %v", s.provider, err)
		}
		cancel()
	}
	r.mu.Lock()
	r.endLocked(s, SignedIn, "")
	r.mu.Unlock()
}

func exitText(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if st, ok := ee.Sys().(syscall.WaitStatus); ok && st.Signaled() {
			return "was stopped by " + st.Signal().String()
		}
		return fmt.Sprintf("exited with status %d", ee.ExitCode())
	}
	return "failed: " + err.Error()
}

// endLocked moves s to a final state and kills its CLI if it still runs.
// A sign-in already over, or finishing (its CLI exited 0), is left alone
// unless state is SignedIn, which only exited sets.
func (r *Runner) endLocked(s *signIn, state State, reason string) {
	if s.state.Ended() || (s.state == Finishing && state != SignedIn) {
		return
	}
	s.state, s.reason, s.endedAt = state, reason, time.Now()
	s.bump()
	if s.deadline != nil {
		s.deadline.Stop()
	}
	if r.live[s.account] == s {
		delete(r.live, s.account)
	}
	if !s.exited && s.cmd != nil && s.cmd.Process != nil {
		// Its whole process group. exited is set only after the leader is
		// reaped, so the leader may be gone by now; its pid is still the
		// group's id while anything it started lives (a pid isn't reused
		// while its group has members), and otherwise there's no one left
		// to kill.
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
	}
	log.Printf("signin: %s sign-in %s: %s", s.provider, s.id[:8], state)
	r.record(s)
}

// record queues s as it is now for Options.Record. A device's sign-in has
// one goroutine handing them over in order, so the activity log never
// shows its end before its start.
func (r *Runner) record(s *signIn) {
	if s.records == nil {
		return
	}
	v := s.view()
	v.Prompts = nil
	select {
	case s.records <- v:
	default: // a start and an end at most; never blocks the runner
	}
}

// recorder hands s's records to Options.Record, in order, until its end.
func (r *Runner) recorder(s *signIn) {
	for v := range s.records {
		r.opts.Record(s.recordCtx, v)
		if v.State.Ended() {
			return
		}
	}
}

// cleanup removes the helper once the CLI is gone.
func (s *signIn) cleanup() {
	if s.browser != nil {
		_ = s.browser.Close()
	}
	if s.dir != "" {
		_ = os.RemoveAll(s.dir)
	}
}

// sweepLocked forgets sign-ins that ended long enough ago.
func (r *Runner) sweepLocked() {
	for id, s := range r.byID {
		if s.state.Ended() && time.Since(s.endedAt) > keepEnded {
			delete(r.byID, id)
		}
	}
}

// lookupLocked is the sign-in id of session sessionID that st started.
func (r *Runner) lookupLocked(id, sessionID string, st Starter) (*signIn, error) {
	r.sweepLocked()
	s := r.byID[id]
	if s == nil || s.sessionID != sessionID || s.starter.Device != st.Device {
		return nil, ErrNotFound
	}
	return s, nil
}

// Get is the sign-in now.
func (r *Runner) Get(id, sessionID string, st Starter) (View, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.lookupLocked(id, sessionID, st)
	if err != nil {
		return View{}, err
	}
	return s.view(), nil
}

// Wait is the sign-in once its version is past after, or as it is when
// LongPoll passes or ctx ends first.
func (r *Runner) Wait(ctx context.Context, id, sessionID string, st Starter, after int64) (View, error) {
	r.mu.Lock()
	s, err := r.lookupLocked(id, sessionID, st)
	if err != nil {
		r.mu.Unlock()
		return View{}, err
	}
	if s.version > after {
		v := s.view()
		r.mu.Unlock()
		return v, nil
	}
	changed := s.changed
	r.mu.Unlock()
	t := time.NewTimer(r.opts.LongPoll)
	defer t.Stop()
	select {
	case <-changed:
	case <-t.C:
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return s.view(), nil
}

// Paste writes the provider's line for code to the CLI's stdin.
func (r *Runner) Paste(id, sessionID string, st Starter, code string) error {
	r.mu.Lock()
	s, err := r.lookupLocked(id, sessionID, st)
	if err == nil && s.flow.Paste == nil {
		err = ErrNoPaste
	}
	if err == nil && (s.state.Ended() || s.state == Finishing || s.exited) {
		err = ErrEnded
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}
	line, ok := s.flow.Paste(code)
	if !ok || strings.ContainsAny(line, "\r\n") {
		return ErrBadCode
	}
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if _, err := io.WriteString(s.stdin, line+"\n"); err != nil {
		return ErrEnded
	}
	return nil
}

// Cancel ends the sign-in and kills its CLI.
func (r *Runner) Cancel(id, sessionID string, st Starter) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.lookupLocked(id, sessionID, st)
	if err != nil {
		return err
	}
	r.endLocked(s, Cancelled, "Cancelled")
	return nil
}

// DropDevice cancels the sign-ins a device started: its grant here no
// longer reaches chat.
func (r *Runner) DropDevice(fingerprint string) {
	if fingerprint == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.live {
		if s.starter.Device == fingerprint {
			r.endLocked(s, Cancelled, "This device's access here changed")
		}
	}
}

// Close cancels every sign-in and waits (up to ctx) for their CLIs to be
// reaped: the Router is stopping.
func (r *Runner) Close(ctx context.Context) {
	r.mu.Lock()
	r.closed = true
	for _, s := range r.live {
		r.endLocked(s, Cancelled, "mads stopped")
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// Callback forwards a browser's redirect to the CLI's own listener, as the
// bare GET the browser would have made: only while the sign-in waits with
// its CLI running, only to the port and path its CLI's URL named (the
// caller names the port it listened on, and it must be that one), only
// once. It never follows a redirect, and returns at most 64 KiB.
func (r *Runner) Callback(ctx context.Context, id, sessionID string, st Starter, port int, path, query string) (CallbackAnswer, error) {
	r.mu.Lock()
	s, err := r.lookupLocked(id, sessionID, st)
	if err != nil {
		r.mu.Unlock()
		return CallbackAnswer{}, err
	}
	var lb *provider.Loopback
	for _, p := range s.prompts {
		if p.Kind == provider.PromptOpenURL && p.Loopback != nil {
			lb = p.Loopback
			break
		}
	}
	switch {
	case s.state != Waiting || s.exited:
		err = &RefusedError{"the sign-in isn't waiting for a browser"}
	case s.callbackUsed:
		err = &RefusedError{"the sign-in already had its callback"}
	case lb == nil:
		err = &RefusedError{"the sign-in has no loopback"}
	case port != lb.Port || path != lb.Path:
		err = &RefusedError{"not the sign-in's callback port and path"}
	case len(query) > MaxCallbackQuery || !validQuery(query):
		err = &RefusedError{"not a callback query"}
	default:
		s.callbackUsed = true
	}
	r.mu.Unlock()
	if err != nil {
		return CallbackAnswer{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s?%s", lb.Port, lb.Path, query), nil)
	if err != nil {
		return CallbackAnswer{}, &RefusedError{"not a callback query"}
	}
	req.Host = fmt.Sprintf("localhost:%d", lb.Port)
	req.Header.Set("User-Agent", "")
	client := &http.Client{
		Timeout:       30 * time.Second,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		// The URL carries the code and state: neither the answer nor the
		// log gets it, only what went wrong.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		log.Printf("signin: %s sign-in %s: callback: %v", s.provider, s.id[:8], err)
		return CallbackAnswer{}, ErrNoAnswer
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxCallbackBody))
	return CallbackAnswer{
		Status: resp.StatusCode, Location: resp.Header.Get("Location"),
		ContentType: resp.Header.Get("Content-Type"), Body: string(body),
	}, nil
}

// validQuery is a query string a request line can carry as is.
func validQuery(q string) bool {
	for i := 0; i < len(q); i++ {
		if c := q[i]; c <= ' ' || c >= 0x7f || c == '#' {
			return false
		}
	}
	return true
}
