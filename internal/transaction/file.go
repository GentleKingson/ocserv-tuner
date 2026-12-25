package transaction

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
)

var ErrUncertain = errors.New("replacement outcome uncertain")
var ErrDrift = errors.New("resource changed externally")

type FileImage struct {
	Path          string
	Exists        bool
	Mode          os.FileMode
	UID, GID      int
	Device, Inode uint64
	Data          []byte
	Attrs         map[string][]byte
}

func Capture(path string) (FileImage, error) {
	var x FileImage
	dir, e := filepath.EvalSymlinks(filepath.Dir(path))
	if e != nil {
		return x, e
	}
	x.Path = filepath.Join(dir, filepath.Base(path))
	x.Mode = 0600
	x.UID = os.Geteuid()
	x.GID = os.Getegid()
	if _, e = os.Lstat(path); errors.Is(e, os.ErrNotExist) {
		return x, nil
	}
	x.Path, e = filepath.EvalSymlinks(path)
	if e != nil {
		return x, e
	}
	st, e := os.Stat(x.Path)
	if e != nil {
		return x, e
	}
	stat := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || stat.Nlink != 1 || st.Size() > 64<<20 {
		return x, fmt.Errorf("not a supported single file: %s", path)
	}
	x.Exists = true
	x.Mode = st.Mode()
	x.UID = int(stat.Uid)
	x.GID = int(stat.Gid)
	x.Device = uint64(stat.Dev)
	x.Inode = stat.Ino
	x.Attrs, e = attributes(x.Path)
	if e != nil {
		return x, e
	}
	x.Data, e = os.ReadFile(x.Path)
	return x, e
}
func syncDir(dir string) error {
	f, e := os.Open(dir)
	if e != nil {
		return e
	}
	return errors.Join(f.Sync(), f.Close())
}
func writeAll(f *os.File, b []byte) (int, error) { return f.Write(b) }
func Replace(path string, before FileImage, next []byte) error {
	return replace(path, before, next, writeAll, syncDir)
}
func replace(path string, before FileImage, next []byte, write func(*os.File, []byte) (int, error), syncParent func(string) error) error {
	dir := filepath.Dir(before.Path)
	f, e := os.CreateTemp(dir, ".tuner-*")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	n, e := write(f, next)
	if e == nil && n != len(next) {
		e = io.ErrShortWrite
	}
	if e == nil && before.Exists {
		e = f.Chown(before.UID, before.GID)
	}
	if e == nil {
		e = f.Chmod(before.Mode)
	}
	if e == nil {
		e = setAttributes(name, before.Attrs)
	}
	if e == nil {
		e = f.Sync()
	}
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	tmp, e := Capture(name)
	if e != nil {
		return e
	}
	if !bytes.Equal(tmp.Data, next) || tmp.Mode != before.Mode || tmp.UID != before.UID || tmp.GID != before.GID || before.Exists && !reflect.DeepEqual(tmp.Attrs, before.Attrs) {
		return fmt.Errorf("temporary file verification failed")
	}
	current, e := Capture(path)
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(current, before) {
		return ErrDrift
	}
	if e = os.Rename(name, before.Path); e != nil {
		return e
	}
	tmp.Path = before.Path
	syncErr := syncParent(dir)
	actual, e := Capture(path)
	if syncErr != nil || e != nil || !reflect.DeepEqual(tmp, actual) {
		return errors.Join(ErrUncertain, syncErr, e)
	}
	return nil
}
