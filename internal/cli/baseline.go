package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

func readBaseline(root, id string) (benchmark.Summary, error) {
	var empty benchmark.Summary
	if !filepath.IsAbs(root) || !reportID(id) {
		return empty, errArgs
	}
	root = filepath.Clean(root)
	dir := filepath.Join(root, id)
	file := filepath.Join(dir, "comparison.json")
	// Check parents before descending. A privileged reader must not follow
	// symlinks or allow another user to replace an ancestor during validation.
	path := string(filepath.Separator)
	for part := range strings.SplitSeq(strings.TrimPrefix(file, path), path) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return empty, err
		}
		owner := int(info.Sys().(*syscall.Stat_t).Uid)
		private := path == file || path == root || path == dir
		if private && (owner != os.Geteuid() || info.Mode().Perm()&077 != 0) ||
			owner != 0 && owner != os.Geteuid() || info.Mode().Perm()&022 != 0 && info.Mode()&os.ModeSticky == 0 ||
			path == file && (!info.Mode().IsRegular() || info.Size() > 1<<20) || path != file && !info.IsDir() {
			return empty, fmt.Errorf("unsafe baseline path %s", path)
		}
	}
	c, err := readBenchmark(root, id)
	if err != nil {
		return empty, err
	}
	return c.Before, nil
}

func tunnelPath(ctx context.Context, device, source, peer string) (benchmark.TunnelPath, error) {
	var path benchmark.TunnelPath
	if !network.RouteMatches(ctx, system.Exec, device, source, peer) {
		return path, fmt.Errorf("unexpected server route to peer")
	}
	index, identity, err := network.TunnelLink(device)
	if err != nil {
		return path, err
	}
	return benchmark.TunnelPath{Device: device, Index: index, Identity: identity, Peer: peer, Source: source}, nil
}

func downloadEvidence(ctx context.Context, run system.Command, s benchmark.Summary, q network.QueueImage, flows uint64) tuning.FQBaseline {
	t := s.Tunnel
	if t == nil || !s.Complete || s.Engine != "native" || s.Path != "B" || s.Outer != "DTLS" || t.Device != q.Device || t.Index != q.Index || t.Identity != q.Identity || !network.RouteMatches(ctx, run, t.Device, t.Source, t.Peer) {
		return tuning.FQBaseline{Reason: "missing or mismatched paired DTLS tunnel baseline"}
	}
	// Use the most recent matching download. A later clean round supersedes
	// earlier pressure, even when the report contains several flow counts.
	var latest tuning.FQBaseline
	seen := make(map[int]bool)
	last, congested, retrans := 0, 0, 0
	var latestRetrans bool
	for _, v := range s.Samples {
		r := v.Round
		if r.Direction != "download" || r.Flows <= 0 || uint64(r.Flows) != flows {
			continue
		}
		idle := v.RTT
		if r.Number < 1 || r.Number > 7 || seen[r.Number] || r.Path != "B" || r.Outer != "DTLS" || r.Target != t.Source || v.Status != "complete" || idle.Count < 1 || idle.P50 <= 0 || idle.P50 > float64(r.Duration)/float64(time.Millisecond) {
			return tuning.FQBaseline{Reason: "invalid matching DTLS download or idle RTT"}
		}
		seen[r.Number] = true
		b := tuning.FQBaseline{
			Identity: t.Identity, Peer: t.Peer, Source: t.Source, Collected: t.Collected,
			Flows: flows, RTT: time.Duration(idle.P50 * float64(time.Millisecond)), Pressure: v.DownloadPressure(),
			BPS: v.BPS, Fairness: v.Fairness, MTU: q.MTU,
		}
		b.Retrans, b.Overflow = v.DownloadRates()
		if idle.Count >= 5 && v.Loaded.Count >= 5 {
			b.LoadedMS = max(0, v.Loaded.P50-idle.P50)
		}
		for _, cpu := range []*float64{v.Client.CPU, v.Server.CPU} {
			if cpu != nil {
				b.CPU = max(b.CPU, *cpu)
			}
		}
		if v.Short || v.Duration < time.Second || r.Rate != 0 {
			b.Reason = "requires an uncapped download lasting at least one second"
		} else if b.Congested() {
			congested++
		}
		// Namespace counters can include unrelated traffic. Require a large
		// sustained sample and independent evidence of a performance problem.
		loss := b.Reason == "" && v.Sustained && v.Server.TCPOut != nil && *v.Server.TCPOut >= 1000 && b.Retrans >= .005
		if loss {
			retrans++
		}
		if r.Number > last {
			last, latest, latestRetrans = r.Number, b, loss
		}
	}
	if last == 0 {
		return tuning.FQBaseline{Reason: "missing matching DTLS download, flow count or idle RTT"}
	}
	latest.Rounds, latest.CongestedRounds = len(seen), congested
	if latestRetrans {
		latest.RetransRounds = retrans
	}
	return latest
}
