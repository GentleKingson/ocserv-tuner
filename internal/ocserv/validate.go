package ocserv

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func Validate(ctx context.Context, run system.Command, path string, next []byte) error {
	if _, e := run(ctx, "ocserv", "--test-config", "--config", path); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".tuner-config-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(next)
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	_, e = run(ctx, "ocserv", "--test-config", "--config", f.Name())
	return e
}
