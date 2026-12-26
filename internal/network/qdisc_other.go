//go:build !linux

package network

import (
	"context"
	"errors"
)

func sendQueue(context.Context, []byte) error { return errors.ErrUnsupported }
