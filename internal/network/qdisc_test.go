package network

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestQueueRoundTrip(t *testing.T) {
	for _, kind := range []string{"fq", "fq_codel", "cake"} {
		q := QueueImage{Classes: json.RawMessage("[]"), Filters: json.RawMessage("[]"), Ingress: json.RawMessage("[]"), Device: "eth0", Index: 2, Identity: "aa", Kind: kind, Options: map[string]uint64{}}
		want := []string{"qdisc", "replace", "dev", "eth0", "root", kind}
		if kind == "cake" {
			q.Options["bandwidth"] = 90000000
			want = append(want, "bandwidth", "90000000bit")
		}
		b, e := json.Marshal(q)
		if e != nil {
			t.Fatal(e)
		}
		var copy QueueImage
		if e = json.Unmarshal(b, &copy); e != nil {
			t.Fatal(e)
		}
		got, e := Rebuild(copy)
		if e != nil || !reflect.DeepEqual(got, [][]string{want}) {
			t.Fatal(got, e)
		}
		for _, change := range []func(*QueueImage){func(x *QueueImage) { x.Device = "ifb0" }, func(x *QueueImage) { x.External = true }, func(x *QueueImage) { x.Kind = "mq" }, func(x *QueueImage) { x.Filters = json.RawMessage("[{}]") }, func(x *QueueImage) { x.Children = true }} {
			bad := q
			change(&bad)
			if _, e = Rebuild(bad); e == nil {
				t.Fatal(bad)
			}
		}
		if q.SameDevice(QueueImage{Device: q.Device, Index: 3, Identity: q.Identity}) {
			t.Fatal("device replaced")
		}
	}
}

func TestTunnelQueueRoundTrip(t *testing.T) {
	var q QueueImage
	if err := json.Unmarshal([]byte(`{"Device":"vpns0","Index":3,"Identity":"boot/net:[7]/501","Tunnel":true,"Kind":"fq","Handle":"8051:","Options":{"maxrate":240000000},"Classes":[],"Filters":[],"Ingress":[]}`), &q); err != nil {
		t.Fatal(err)
	}
	args, err := Rebuild(q)
	if err != nil || !reflect.DeepEqual(args, [][]string{{"qdisc", "replace", "dev", "vpns0", "root", "handle", "8051:", "fq", "maxrate", "240000000bit"}}) {
		t.Fatal(args, err)
	}
	delete(q.Options, "maxrate")
	args, err = Rebuild(q)
	if err != nil || args[0][len(args[0])-1] != "34359738360bit" {
		t.Fatal(args, err)
	}
}

func TestTunnelUnlimitedChangeOnly(t *testing.T) {
	q := QueueImage{Device: "vpns0", Index: 3, Tunnel: true, Identity: "boot/net:[7]/501", Kind: "cake", Handle: "7f01:", Options: map[string]uint64{"bandwidth": 0}, Classes: []byte("[]"), Filters: []byte("[]"), Ingress: []byte("[]")}
	args, err := Rebuild(q)
	if err != nil || q.Value() != "cake unlimited" || !reflect.DeepEqual(args, [][]string{{"qdisc", "change", "dev", "vpns0", "root", "handle", "7f01:", "cake", "unlimited"}}) {
		t.Fatal(args, err)
	}
	if _, err := queueRequest(q, &QueueImage{Kind: "fq_codel", Handle: "0:"}); err == nil {
		t.Fatal("created unlimited CAKE")
	}
	delete(q.Options, "bandwidth")
	if _, err := Rebuild(q); err == nil {
		t.Fatal("missing bandwidth treated as unlimited")
	}
}

func TestTunnelQueueRejectImplicitFQ(t *testing.T) {
	q := QueueImage{Device: "vpns0", Index: 3, Tunnel: true, Identity: "boot/net:[7]/501", Kind: "fq", Handle: "0:", Options: map[string]uint64{"quantum": 3000}, Classes: []byte("[]"), Filters: []byte("[]"), Ingress: []byte("[]")}
	if _, err := Rebuild(q); err == nil {
		t.Fatal("zero handle fq cannot be restored after MTU drift")
	}
}
