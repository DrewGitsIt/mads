package credstore

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gokeyring "github.com/zalando/go-keyring"
)

// fakeKeyring is an OS keyring whose answers a test controls: it holds
// every Get until release is closed (nil: answers at once), and counts the
// calls.
type fakeKeyring struct {
	key     string
	release chan struct{}
	gets    atomic.Int32
	getErr  error
}

func (f *fakeKeyring) get(service, user string) (string, error) {
	f.gets.Add(1)
	if f.release != nil {
		<-f.release
	}
	if f.getErr != nil {
		return "", f.getErr
	}
	return f.key, nil
}

func (f *fakeKeyring) set(service, user, password string) error {
	return errors.New("fakeKeyring: set not expected")
}

// useKeyring swaps in f with the given wait (and stuck-lookup ceiling) for
// the test.
func useKeyring(t *testing.T, f *fakeKeyring, wait, stuckAfter time.Duration) {
	t.Helper()
	prev := keyring
	keyring = keyringBackend{get: f.get, set: f.set, wait: wait, stuckAfter: stuckAfter}
	t.Cleanup(func() {
		if f.release != nil {
			select {
			case <-f.release:
			default:
				close(f.release) // let a left-behind lookup finish
			}
		}
		keyring = prev
	})
}

// storeWithSecret writes FOO_TOKEN with go-keyring's mock and returns the
// file's path and the data key it was encrypted under, so a test can then
// swap in a fakeKeyring that knows (or withholds) that key.
func storeWithSecret(t *testing.T) (path, key string) {
	t.Helper()
	mockKeyring(t)
	path = filepath.Join(t.TempDir(), "credentials.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("FOO_TOKEN", "foo-secret"); err != nil {
		t.Fatal(err)
	}
	key, err = gokeyring.Get(keyringService, keyringUser)
	if err != nil {
		t.Fatal(err)
	}
	return path, key
}

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHungKeyringBoundsTheWait(t *testing.T) {
	path, key := storeWithSecret(t)
	useKeyring(t, &fakeKeyring{key: key, release: make(chan struct{})}, 100*time.Millisecond, time.Hour)
	s := openStore(t, path)

	start := time.Now()
	env, missing, err := s.Resolve([]string{"FOO_TOKEN"})
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Resolve waited %s on a keyring that never answers, want about 100ms", took)
	}
	if !errors.Is(err, ErrKeyringUnavailable) {
		t.Fatalf("err = %v, want ErrKeyringUnavailable", err)
	}
	if len(env) != 0 || len(missing) != 0 {
		t.Errorf("env=%v missing=%v, want neither: FOO_TOKEN is present, just undecryptable", env, missing)
	}
	if _, _, err := s.Get("FOO_TOKEN"); !errors.Is(err, ErrKeyringUnavailable) {
		t.Errorf("Get err = %v, want ErrKeyringUnavailable", err)
	}
}

func TestHungKeyringLeavesTheFileUsable(t *testing.T) {
	path, key := storeWithSecret(t)
	useKeyring(t, &fakeKeyring{key: key, release: make(chan struct{})}, 2*time.Second, time.Hour)
	s := openStore(t, path)

	resolved := make(chan struct{})
	go func() {
		_, _, _ = s.Resolve([]string{"FOO_TOKEN"}) // waits on the keyring
		close(resolved)
	}()
	time.Sleep(50 * time.Millisecond) // let it reach the keyring

	// Neither needs the keyring, so neither may wait behind it.
	done := make(chan error, 1)
	go func() {
		if _, err := s.Names(); err != nil {
			done <- err
			return
		}
		done <- s.Delete("NOT_THERE")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Names/Delete blocked while a keyring lookup hung: the file lock is held across it")
	}
	select {
	case <-resolved:
		t.Fatal("Resolve returned before its wait was up")
	default:
	}
}

func TestConcurrentCallersShareOneLookup(t *testing.T) {
	path, key := storeWithSecret(t)
	f := &fakeKeyring{key: key, release: make(chan struct{})}
	useKeyring(t, f, 2*time.Second, time.Hour)
	s := openStore(t, path)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if env, _, err := s.Resolve([]string{"FOO_TOKEN"}); err != nil || len(env) != 1 {
				t.Errorf("Resolve = %v, %v; want FOO_TOKEN", env, err)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(f.release)
	wg.Wait()
	if n := f.gets.Load(); n != 1 {
		t.Errorf("keyring asked %d times by 8 concurrent callers, want 1 (each call can put up its own prompt)", n)
	}
}

func TestLateAnswerFillsTheCache(t *testing.T) {
	path, key := storeWithSecret(t)
	f := &fakeKeyring{key: key, release: make(chan struct{})}
	useKeyring(t, f, 50*time.Millisecond, time.Hour)
	s := openStore(t, path)

	if _, _, err := s.Resolve([]string{"FOO_TOKEN"}); !errors.Is(err, ErrKeyringUnavailable) {
		t.Fatalf("first Resolve err = %v, want ErrKeyringUnavailable", err)
	}
	// The prompt is answered after the caller gave up.
	close(f.release)
	deadline := time.Now().Add(2 * time.Second)
	for s.keys.read() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	env, _, err := s.Resolve([]string{"FOO_TOKEN"})
	if err != nil || len(env) != 1 || env[0] != "FOO_TOKEN=foo-secret" {
		t.Fatalf("Resolve after the late answer = %v, %v; want FOO_TOKEN=foo-secret", env, err)
	}
	if n := f.gets.Load(); n != 1 {
		t.Errorf("keyring asked %d times, want 1: the retry should come from the cache", n)
	}
}

func TestStuckLookupIsReplacedAfterTheCeiling(t *testing.T) {
	path, key := storeWithSecret(t)
	f := &fakeKeyring{key: key, release: make(chan struct{})}
	useKeyring(t, f, 20*time.Millisecond, 60*time.Millisecond)
	s := openStore(t, path)

	_, _, _ = s.Resolve([]string{"FOO_TOKEN"}) // starts a lookup that never returns
	_, _, _ = s.Resolve([]string{"FOO_TOKEN"}) // inside the ceiling: joins it
	if n := f.gets.Load(); n != 1 {
		t.Fatalf("keyring asked %d times inside the ceiling, want 1", n)
	}
	time.Sleep(80 * time.Millisecond)
	_, _, _ = s.Resolve([]string{"FOO_TOKEN"}) // past it: a fresh lookup
	if n := f.gets.Load(); n != 2 {
		t.Errorf("keyring asked %d times after the ceiling, want 2", n)
	}
}

func TestReadsUseTheCacheAfterTheKeyringGoesDown(t *testing.T) {
	path, _ := storeWithSecret(t)
	s := openStore(t, path)
	if env, _, err := s.Resolve([]string{"FOO_TOKEN"}); err != nil || len(env) != 1 {
		t.Fatalf("Resolve = %v, %v", env, err)
	}
	gokeyring.MockInitWithError(errors.New("locked"))
	env, _, err := s.Resolve([]string{"FOO_TOKEN"})
	if err != nil || len(env) != 1 {
		t.Errorf("Resolve with the keyring now down = %v, %v; want FOO_TOKEN from the cache", env, err)
	}
}

func TestWritesNeverUseTheCache(t *testing.T) {
	path, _ := storeWithSecret(t)
	s := openStore(t, path)
	if _, _, err := s.Resolve([]string{"FOO_TOKEN"}); err != nil {
		t.Fatal(err) // fills the cache
	}
	// The keyring item is gone (deleted in Seahorse, say): encrypting under
	// the cached key would write ciphertext nothing can decrypt after a
	// restart.
	gokeyring.MockInit()
	if err := s.Set("BAR_TOKEN", "bar"); err == nil {
		t.Fatal("Set succeeded with the data key gone from the keyring and ciphertext on disk")
	}
	gokeyring.MockInitWithError(errors.New("locked"))
	if err := s.Set("BAR_TOKEN", "bar"); !errors.Is(err, ErrKeyringUnavailable) {
		t.Errorf("Set with the keyring down = %v, want ErrKeyringUnavailable (not the cached key)", err)
	}
}

func TestKeyringFailuresMatchTheSentinel(t *testing.T) {
	cause := errors.New("boom")
	for _, goos := range []string{"linux", "darwin"} {
		err := keyringUnavailableErr(goos, cause)
		if !errors.Is(err, ErrKeyringUnavailable) || !errors.Is(err, cause) {
			t.Errorf("%s: %v matches ErrKeyringUnavailable=%v, cause=%v; want both", goos, err, errors.Is(err, ErrKeyringUnavailable), errors.Is(err, cause))
		}
	}
}
