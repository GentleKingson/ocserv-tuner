// Command autoreplay compares one uninterrupted TLS+BBR session with Control.
// After the first different action the recorded network is no longer comparable.
package main

import (
	"bufio"
	"encoding/json/v2"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/autotune"
)

func replay(input io.Reader) (int, error) {
	lines := bufio.NewScanner(input)
	lines.Buffer(nil, 4<<20)
	var control autotune.Control
	var s autotune.Sample
	var device string
	var path uint64
	count := 0
	for lines.Scan() {
		var frame autotune.Status
		if err := json.Unmarshal(lines.Bytes(), &frame, json.RejectUnknownMembers(true)); err != nil {
			return count, err
		}
		if frame.ReadOnly || len(frame.Sessions) != 1 {
			return count, fmt.Errorf("need consecutive single-session write-mode snapshots")
		}
		v := frame.Sessions[0]
		if v.TCPAt.IsZero() {
			v.TCPAt = frame.At
		}
		if !v.TCPAt.After(s.At) || count > 0 && v.TCPAt.Sub(s.At) > 2*time.Second {
			return count, fmt.Errorf("nonconsecutive TCP samples")
		}
		if count > 0 && device != v.Device || v.PreviousPathBPS != path || !v.NativeKnown || v.Candidate != "tls" || v.Protocol != "tls" && v.Protocol != "unknown" {
			return count, fmt.Errorf("incomplete or mixed TLS trace")
		}
		const maxUS = math.MaxInt64 / int64(time.Microsecond)
		if v.RTTUS < 0 || v.RTTUS > maxUS || v.DelayUS < 0 || v.DelayUS > maxUS || v.PeakUS < 0 || v.PeakUS > maxUS || v.MTU > 65535 ||
			v.SentDelta > math.MaxUint64-s.Sent || v.AckDelta > math.MaxUint64-s.Acked || v.TXDelta > math.MaxUint64-s.TX {
			return count, fmt.Errorf("invalid duration, MTU or counter overflow")
		}
		device = v.Device
		pathKey := v.PathKey
		if pathKey == "" {
			pathKey = "legacy"
		}
		s = autotune.Sample{
			At: v.TCPAt, TUNAt: v.TUNAt, QueueAt: v.QueueAt, TCP: v.TCP, QueueStats: v.QueueStats, Eligible: v.Protocol == "tls" && !frame.Resources.Stop, Native: v.NativeBPS, Fair: v.FairBPS,
			PathKey:    pathKey,
			PauseTrial: frame.Resources.Reason != "",
			Sent:       s.Sent + v.SentDelta, Acked: s.Acked + v.AckDelta, TX: s.TX + v.TXDelta,
			RTT: time.Duration(v.RTTUS) * time.Microsecond, Unsent: v.UnsentBytes, Retrans: v.Retrans, Segments: v.DataSegments,
			Queue: v.Queue, Dequeued: v.DequeuedBytes, DeviceDrops: v.DeviceDrops, Packets: v.Packets, Drops: v.Drops, Backlog: v.BacklogBytes,
			Delay: time.Duration(v.DelayUS) * time.Microsecond, Peak: time.Duration(v.PeakUS) * time.Microsecond,
			QueueValid: v.QueueValid, DelayValid: v.DelayValid, AppLimited: v.AppLimited, RwndLimited: v.RwndLimited, Limited: v.NativeLimited,
		}
		d := control.Step(s)
		if d.Path != v.PathBPS {
			return count, fmt.Errorf("recorded %d bit/s, replay %d bit/s (%s)", v.PathBPS, d.Path, d.Reason)
		}
		path = d.Path
		count++
	}
	if err := lines.Err(); err != nil {
		return count, err
	}
	if count == 0 {
		return 0, fmt.Errorf("empty trace")
	}
	return count, nil
}

func main() {
	n, err := replay(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "snapshot %d: %v\n", n+1, err)
		os.Exit(1)
	}
	fmt.Printf("%d path decisions matched\n", n)
}
