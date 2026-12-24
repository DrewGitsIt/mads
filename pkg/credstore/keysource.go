package credstore

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"sync"
	"time"

	gokeyring "github.com/zalando/go-keyring"
)

// ErrKeyringUnavailable marks every failure to reach the OS keyring: locked
// (its unlock prompt waiting on a screen nobody is at), no D-Bus session, or
// no answer within keyringWait. Callers that must not carry on without
// credentials (the Router waking a session) test for it with errors.Is.
var ErrKeyringUnavailable = errors.New("credstore: OS keyring unavailable")

const (
	// keyringWait bounds how long a caller waits on the OS keyring. It
	// answers in well under 100 ms when unlocked; a locked one prompts for
	// its password and waits for as long as nobody answers.
	keyringWait = 5 * time.Second
	// keyringStuckAfter is how long a lookup may hang before the next caller
	// may start a fresh one beside it, as when the keyring daemon died with
	// its prompt up and the old call will never return. At most one call is
	// left behind per period.
	keyringStuckAfter = 2 * time.Minute
)

// keyringBackend is the OS keyring as this package uses it: go-keyring
// (whose own mock tests swap in with gokeyring.MockInit), or a test's.
type keyringBackend struct {
	get        func(service, user string) (string, error)
	set        func(service, user, password string) error
	wait       time.Duration
	stuckAfter time.Duration
}

var keyring = keyringBackend{get: gokeyring.Get, set: gokeyring.Set, wait: keyringWait, stuckAfter: keyringStuckAfter}

// SetKeyringForTesting replaces the OS keyring (and how long callers wait on
// it) for a test in another package, such as a keyring that never answers.
// Every Store opened afterwards uses it. The returned func restores the real
// one.
func SetKeyringForTesting(get func(service, user string) (string, error), set func(service, user, password string) error, wait time.Duration) (restore func()) {
	prev := keyring
	keyring = keyringBackend{get: get, set: set, wait: wait, stuckAfter: keyringStuckAfter}
	return func() { keyring = prev }
}

// keySource is a Store's way to its data key. The keyring call may hang
// (a locked keyring's prompt waits for a person), so callers never wait on
// it for longer than keyringWait, and concurrent callers share one call
// rather than each starting their own (each would put up its own prompt).
// The call carries on in the background after a caller gives up: if the
// prompt is answered later, the key lands in the cache and the next attempt
// is instant.
//
// The cache serves reads only (decrypting for ResolveEnv and Get). Writes
// read the keyring afresh, so a key deleted or replaced there while this
// process runs is never used to encrypt anything new.
type keySource struct {
	// kb is the keyring as it was when the Store opened: a lookup left
	// running in the background never reads the package variable again.
	kb      keyringBackend
	mu      sync.Mutex
	cached  []byte
	pending *keyLookup
	// down is whether the last answer was a failure, so the log says once
	// when the keyring stops answering and once when it answers again.
	down bool
}

type keyLookup struct {
	started time.Time
	done    chan struct{}
	b64     string
	err     error
}

// errNoAnswer is the cause when the keyring doesn't answer within the wait.
func errNoAnswer(wait time.Duration) error {
	return fmt.Errorf("no answer within %s (it may be locked, waiting for its password on this device's screen)", wait)
}

// unavailableError keeps keyringUnavailableErr's wording while matching
// both ErrKeyringUnavailable and the underlying keyring error.
type unavailableError struct {
	msg   string
	cause error
}

func (e *unavailableError) Error() string   { return e.msg }
func (e *unavailableError) Unwrap() []error { return []error{ErrKeyringUnavailable, e.cause} }

// fetch returns the keyring's answer for the data key: from a lookup already
// under way, or a new one. It gives up after keyring.wait with an error
// matching ErrKeyringUnavailable; the lookup itself keeps going.
func (k *keySource) fetch() (string, error) {
	k.mu.Lock()
	l := k.pending
	if l == nil || time.Since(l.started) >= k.kb.stuckAfter {
		l = &keyLookup{started: time.Now(), done: make(chan struct{})}
		k.pending = l
		go k.run(l)
	}
	wait := k.kb.wait
	k.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-l.done:
		return l.b64, l.err
	case <-timer.C:
		k.noteDown(errNoAnswer(wait))
		return "", keyringUnavailableErr(runtime.GOOS, errNoAnswer(wait))
	}
}

// run makes one keyring call and publishes its answer: to the cache when it
// holds a valid key (even if every caller gave up long ago), to the log, and
// then to whoever waits on it. Everything is in place before done closes,
// so a caller that has its answer also sees the cache and the log line.
func (k *keySource) run(l *keyLookup) {
	b64, err := k.kb.get(keyringService, keyringUser)
	if err == nil {
		if key, decErr := decodeKey(b64); decErr == nil {
			k.store(key)
		}
	} else if !errors.Is(err, gokeyring.ErrNotFound) {
		k.noteDown(err)
	}
	k.mu.Lock()
	if k.pending == l {
		k.pending = nil
	}
	k.mu.Unlock()
	l.b64, l.err = b64, err
	close(l.done)
}

// read returns the cached key, if a keyring answer has filled it.
func (k *keySource) read() []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.cached
}

// store caches key and notes the keyring answering again after a failure.
func (k *keySource) store(key []byte) {
	k.mu.Lock()
	k.cached = key
	wasDown := k.down
	k.down = false
	k.mu.Unlock()
	if wasDown {
		log.Printf("credstore: the OS keyring answered again; stored credentials can be decrypted")
	}
}

func (k *keySource) noteDown(cause error) {
	k.mu.Lock()
	wasDown := k.down
	k.down = true
	k.mu.Unlock()
	if !wasDown {
		log.Printf("credstore: the OS keyring isn't answering (%v); stored credentials can't be decrypted until it is unlocked", cause)
	}
}

// setBounded stores a new data key in the keyring, giving up after the
// wait. A set that answers late may still land; nothing was encrypted under
// the key in the meantime, so a later attempt simply mints and stores
// another.
func (k *keySource) setBounded(b64 string) error {
	kb := k.kb
	done := make(chan error, 1)
	go func() { done <- kb.set(keyringService, keyringUser, b64) }()
	timer := time.NewTimer(kb.wait)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return errNoAnswer(kb.wait)
	}
}
