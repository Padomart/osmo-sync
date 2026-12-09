package proclock

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A second Lock, in this process or another, is refused with the holder's PID; the
// lock is free again after Release, and after its process dies.
func TestAcquire(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "camera.lock")
	l, err := Acquire(path)
	if err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := Acquire(path); !errors.As(err, &held) || held.PID != os.Getpid() {
		t.Fatalf("second lock: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	l2, err := Acquire(path)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	l2.Release()
	if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("lock file %v %v", st.Mode(), err)
	}
}

func TestHeldByAnotherProcess(t *testing.T) {
	if os.Getenv("PROCLOCK_HOLD") != "" {
		if _, err := Acquire(os.Getenv("PROCLOCK_HOLD")); err != nil {
			os.Exit(3)
		}
		os.Stdout.WriteString("held\n")
		time.Sleep(time.Minute)
		return
	}
	path := filepath.Join(t.TempDir(), "camera.lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHeldByAnotherProcess$")
	cmd.Env = append(os.Environ(), "PROCLOCK_HOLD="+path)
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 5)
	if _, err := out.Read(buf); err != nil || string(buf[:4]) != "held" {
		t.Fatalf("child: %q %v", buf, err)
	}
	var held *HeldError
	if _, err := Acquire(path); !errors.As(err, &held) || held.PID != cmd.Process.Pid {
		t.Fatalf("held by the child: %v", err)
	}
	cmd.Process.Kill() // no Release: the OS frees the lock
	cmd.Wait()
	l, err := Acquire(path)
	if err != nil {
		t.Fatalf("after the child died: %v", err)
	}
	l.Release()
}
