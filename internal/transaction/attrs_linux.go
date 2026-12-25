package transaction

import (
	"bytes"
	"fmt"
	"syscall"
)

func attributes(path string) (map[string][]byte, error) {
	n, e := syscall.Listxattr(path, nil)
	if e != nil || n == 0 {
		return nil, e
	}
	buf := make([]byte, n)
	if n, e = syscall.Listxattr(path, buf); e != nil {
		return nil, e
	}
	out := map[string][]byte{}
	for _, name := range bytes.Split(buf[:n], []byte{0}) {
		if len(name) == 0 {
			continue
		}
		k := string(name)
		size, e := syscall.Getxattr(path, k, nil)
		if e != nil {
			return nil, e
		}
		v := make([]byte, size)
		read, e := syscall.Getxattr(path, k, v)
		if e != nil {
			return nil, e
		}
		if read != size {
			return nil, fmt.Errorf("xattr changed")
		}
		out[k] = v
	}
	return out, nil
}
func setAttributes(path string, attrs map[string][]byte) error {
	for k, v := range attrs {
		if e := syscall.Setxattr(path, k, v, 0); e != nil {
			return e
		}
	}
	return nil
}
