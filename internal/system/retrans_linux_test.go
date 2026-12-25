package system

import "testing"

func TestTCPRetrans(t *testing.T) {
	header := "Ip: Other\nIp: 7\nTcp: MaxConn RetransSegs OutRsts\n"
	if n, ok := tcpRetrans(header + "Tcp: -1 42 0"); !ok || n != 42 {
		t.Fatal(n, ok)
	}
	for _, bad := range []string{"", "Tcp: -1 0", "Tcp: -1 unknown 0", "Udp: 1 2 3"} {
		if _, ok := tcpRetrans(header + bad); ok {
			t.Fatal(bad)
		}
	}
}
