package network

import (
	"encoding/binary"
	"errors"
	"syscall"
	"testing"
)

func TestNetlinkDump(t *testing.T) {
	msg := func(kind, flags uint16, seq, value uint32) []byte {
		b := make([]byte, 20)
		binary.NativeEndian.PutUint32(b, 20)
		binary.NativeEndian.PutUint16(b[4:], kind)
		binary.NativeEndian.PutUint16(b[6:], flags)
		binary.NativeEndian.PutUint32(b[8:], seq)
		binary.NativeEndian.PutUint32(b[16:], value)
		return b
	}
	const kind = syscall.RTM_NEWLINK
	first := msg(kind, 2, 1, 17)
	end := msg(syscall.NLMSG_DONE, 2, 1, 0)
	var rows [][]byte
	if done, err := readReplies(first, kind, true, &rows); done || err != nil {
		t.Fatal(done, err)
	}
	if done, err := readReplies(append(msg(kind, 2, 1, 8), end...), kind, true, &rows); !done || err != nil || len(rows) != 2 || binary.NativeEndian.Uint32(rows[0]) != 17 {
		t.Fatal(done, err, rows)
	}
	for _, bad := range [][]byte{first[:15], first[:19], msg(kind, 2, 2, 0), msg(syscall.NLMSG_DONE, 0x12, 1, 0), append(end, first...)} {
		if _, err := readReplies(bad, kind, true, &rows); err == nil {
			t.Fatalf("accepted %x", bad)
		}
	}
	if _, err := readReplies(msg(syscall.NLMSG_ERROR, 0, 1, ^uint32(0)), kind, true, &rows); !errors.Is(err, syscall.EPERM) {
		t.Fatal(err)
	}
	attr := make([]byte, 8)
	binary.NativeEndian.PutUint16(attr, 5)
	for _, bad := range [][]byte{attr[:4], attr[:6], append(attr, attr...)} {
		if _, err := NetlinkAttrs(bad); err == nil {
			t.Fatalf("accepted %x", bad)
		}
	}
}
