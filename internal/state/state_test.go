package state

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWriteAtomicAndReadJSON(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	type payload struct {
		A string `json:"a"`
		B int    `json:"b"`
	}
	in := payload{A: "x", B: 2}
	if err := s.WriteJSON("nested/value.json", in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadJSON[payload](s.Path("nested/value.json"))
	if err != nil || !ok {
		t.Fatalf("read ok=%v err=%v", ok, err)
	}
	if got != in {
		t.Fatalf("got %+v want %+v", got, in)
	}
	if _, ok, err := ReadJSON[payload](s.Path("missing.json")); err != nil || ok {
		t.Fatalf("missing file ok=%v err=%v", ok, err)
	}
}

func TestFileLockContention(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.lock")
	l1, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l1.Release()
	if _, err := AcquireLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock err = %v, want ErrLocked", err)
	}
	l1.Release()
	l2, err := AcquireLock(path)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	l2.Release()
}

func TestFileLockConcurrentGoroutines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent.lock")
	var wg sync.WaitGroup
	var mu sync.Mutex
	active := 0
	acquired := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := AcquireLock(path)
			if err != nil {
				return
			}
			mu.Lock()
			active++
			acquired++
			overlap := active > 1
			mu.Unlock()
			if overlap {
				t.Errorf("two holders at once")
			}
			mu.Lock()
			active--
			mu.Unlock()
			l.Release()
		}()
	}
	wg.Wait()
	if acquired == 0 {
		t.Fatalf("no goroutine acquired lock")
	}
}

func TestWriteFileAtomicPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.json")
	if err := WriteFileAtomic(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", st.Mode().Perm())
	}
}
