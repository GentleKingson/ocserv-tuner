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
