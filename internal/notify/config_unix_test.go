//go:build unix

package notify

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSaveIsPrivate(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })

	path := Path(t.TempDir())
	if err := Save(path, pushConfig()); err != nil {
		t.Fatal(err)
	}
	if m := modeOf(t, path); m != 0o600 {
		t.Errorf("new file: mode %04o, want 0600", m)
	}

	path = writeRaw(t, "desktop = true\n", 0o644)
	if err := Save(path, pushConfig()); err != nil {
		t.Fatal(err)
	}
	if m := modeOf(t, path); m != 0o600 {
		t.Errorf("replacing a 0644 file: mode %04o, want 0600", m)
	}
}

func TestSaveTempIsPrivateBeforeTheFirstByte(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })

	path := filepath.Join(t.TempDir(), File)
	real := writeTemp
	called := false
	stubWriteTemp(t, func(f *os.File, b []byte) error {
		called = true
		if f.Name() == path {
			t.Error("the config is written in place, not through a temp file")
		}
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 || info.Size() != 0 {
			t.Errorf("before the write: mode %04o, %d bytes; want 0600 and empty", info.Mode().Perm(), info.Size())
		}
		return real(f, b)
	})
	if err := Save(path, pushConfig()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("Save did not go through writeTemp, so nothing was checked")
	}
}
