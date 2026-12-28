//go:build !linux

package ocserv

import (
	"context"
	"errors"
)

type Sampler struct{}

func (*Sampler) Sessions(context.Context, string, string) ([]AutoSession, error) {
	return nil, errors.New("socket diagnostics require Linux")
}
