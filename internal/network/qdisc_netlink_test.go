package network

import (
	"encoding/binary"
	"errors"
	"syscall"
	"testing"
)

func TestQueueNetlinkAck(t *testing.T) {
	ack := make([]byte, 36)
	order := binary.NativeEndian
	order.PutUint32(ack, 36)
	order.PutUint16(ack[4:], 2)
	order.PutUint32(ack[8:], 1)
	order.PutUint16(ack[20+4:], 36)
	if err := queueAck(ack, 36); err != nil {
		t.Fatal(err)
	}
	if queueAck(ack[:16], 36) == nil || queueAck(ack, 37) == nil {
		t.Fatal("unrelated reply")
	}
	order.PutUint32(ack[16:], 0xffffffff)
	if !errors.Is(queueAck(ack, 36), syscall.EPERM) {
		t.Fatal("kernel failure ignored")
	}
}
