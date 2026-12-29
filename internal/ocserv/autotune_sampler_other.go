//go:build !linux

package ocserv

import (
	"context"
	"errors"
	"os"
)

func procGone(err error) bool { return os.IsNotExist(err) }

type Sampler struct{}

func (*Sampler) Sessions(context.Context, string, string) ([]AutoSession, error) {
	return nil, errors.New("socket diagnostics require Linux")
}
