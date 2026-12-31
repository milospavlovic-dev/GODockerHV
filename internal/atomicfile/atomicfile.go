// Package atomicfile changes the app's own small files (settings, users)
// so that neither a crash, a full disk nor a second writer can cost what
// is in them.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// Write replaces path with data: a reader, and a crash or power loss, sees
// the old file or the new one, never a cut-off one. Run as root, it leaves
// the file to the user it belongs to.
func Write(path string, data []byte, perm os.FileMode) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	tmp := path + ".tmp"
	os.Remove(tmp) // one left behind would keep its old mode
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = giveToOwner(f, path)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// giveToOwner keeps `sudo dockerhv user ...` from leaving root-owned files
// that the service's own user can't read.
func giveToOwner(f *os.File, path string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if info, err = os.Stat(filepath.Dir(path)); err != nil {
			return err
		}
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return f.Chown(int(st.Uid), int(st.Gid))
}

var mu sync.Mutex

// Locked runs fn while no other caller of Locked for path runs, in this
// process or another one.
func Locked(path string, fn func() error) error {
	mu.Lock()
	defer mu.Unlock()
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("opening lock for %s: %w", path, err)
	}
	defer lock.Close()
	if err := giveToOwner(lock, path); err != nil {
		return fmt.Errorf("opening lock for %s: %w", path, err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("locking %s: %w", path, err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return fn()
}
