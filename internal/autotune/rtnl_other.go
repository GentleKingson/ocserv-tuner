//go:build !linux

package autotune

import (
	"context"
	"errors"
	"os"
	"time"
)

func procGone(err error) bool { return os.IsNotExist(err) }

func readNetwork(context.Context) (map[string]queue, map[string]linkStats, time.Time, time.Time, error) {
	return nil, nil, time.Time{}, time.Time{}, errors.ErrUnsupported
}

func lookupRoute(context.Context, flow, map[int]string) (string, string) { return "", "" }
