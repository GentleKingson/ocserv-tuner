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

func TestResourcesCounters(t *testing.T) {
	for _, test := range []struct{ section, key string }{{"Udp:", "RcvbufErrors"}, {"TcpExt:", "TCPTimeouts"}} {
		raw := test.section + " Other " + test.key + "\n" + test.section + " 1 7"
		if n, ok := procCounter(raw, test.section, test.key); !ok || n != 7 {
			t.Fatal(n, ok)
		}
		if _, ok := procCounter(raw+" 9", test.section, test.key); ok {
			t.Fatal("mismatched columns")
		}
	}
}
