//go:build !linux

package autotune

import (
	"context"
	"errors"
	"net"
)

func hookPeer(*net.UnixConn) (string, error) { return "", errors.New("requires Linux") }

type udpSampler struct{}

func (*udpSampler) stop()                                                        {}
func (*udpSampler) sample(context.Context, map[flow]*reading, map[string]*track) {}
