package cli

import (
	"encoding/json"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/benchmark"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func shareBenchmark(env report.Envelope) report.Envelope {
	switch v := env.Data.(type) {
	case benchmark.Sample:
		v.Round.Target, v.Round.Device = "", ""
		env.Data = v
	case benchmark.Comparison:
		if v.Verdict == "Skipped" {
			v.Reason = sharedSkipReason(v.Reason)
		}
		for _, s := range []*benchmark.Summary{&v.Before, &v.After} {
			s.Tunnel = nil
			s.Target, s.Device = "", ""
			s.Samples = slices.Clone(s.Samples)
			for i := range s.Samples {
				s.Samples[i].Round.Target, s.Samples[i].Round.Device = "", ""
			}
		}
		env.Data = v
	case report.Result:
		env.Data = report.Share(v)
	}
	return env
}
func SaveBenchmark(root string, c benchmark.Comparison) error {
	if !reportID(c.ID) {
		return fmt.Errorf("invalid report ID")
	}
	if e := os.MkdirAll(root, 0700); e != nil {
		return e
	}
	dir := filepath.Join(root, c.ID)
	if e := os.Mkdir(dir, 0700); e != nil {
		return e
	}
	write := func(name string, b []byte) error {
		p := filepath.Join(dir, name)
		old, e := transaction.Capture(p)
		if e != nil {
			return e
		}
		return transaction.Replace(p, old, b)
	}
	if e := write("report.md", []byte(markdown(c))); e != nil {
		return e
	}
	for _, item := range []struct {
		name string
		data any
	}{{"baseline", c.Before}, {"after", c.After}, {"comparison", c}, {"manifest", map[string]any{"schema_version": 1, "id": c.ID, "transaction": c.Transaction, "protocol": 1}}} {
		if item.name == "after" && len(c.After.Samples) == 0 {
			continue
		}
		b, e := json.MarshalIndent(item.data, "", "  ")
		if e != nil {
			return e
		}
		if e = write(item.name+".json", b); e != nil {
			return e
		}
	}
	return nil
}
func reportID(id string) bool {
	return strings.HasPrefix(id, "bench-") && strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" && len(id) <= 80
}
func markdown(c benchmark.Comparison) string {
	var report strings.Builder
	fmt.Fprintf(&report, "# VPN benchmark\n\n%s · %s\n\n| Metric | Before | After |\n|---|---:|---:|\n| Goodput (Mbps) | %.3f | %.3f |\n| P95 (ms) | %.2f | %.2f |\n| Loss (%%) | %.3f | %.3f |\n", c.ID, c.Verdict, c.Before.BPS/1e6, c.After.BPS/1e6, c.Before.P95, c.After.P95, c.Before.Loss, c.After.Loss)
	if c.Trial != "" {
		fmt.Fprintf(&report, "\nTunnel trial: %s\n", c.Trial)
	}
	if c.QueueTarget != "" {
		fmt.Fprintf(&report, "\nQueue target: %s\n", c.QueueTarget)
	}
	percent := func(rate float64) string {
		if rate < 0 {
			return "unknown"
		}
		return fmt.Sprintf("%.3f%%", rate*100)
	}
	counter := func(value *uint64) string {
		if value == nil {
			return "unknown"
		}
		return fmt.Sprint(*value)
	}
	var windows strings.Builder
	header := false
	for _, phase := range []struct {
		name    string
		samples []benchmark.Sample
	}{{"Before", c.Before.Samples}, {"After", c.After.Samples}} {
		for _, sample := range phase.samples {
			if sample.Short || sample.Sustained {
				if windows.Len() == 0 {
					windows.WriteString("\n## TCP measurements\n\n| Phase | Round | Direction | Flows | Mode | Received bytes | First second (Mbps) | Measured bytes | Measured time |\n|---|---:|---|---:|---|---:|---:|---:|---:|\n")
				}
				mode, measured := "short", sample.Bytes
				if sample.Sustained {
					mode, measured = "sustained", sample.WindowBytes
				}
				startup := "unknown"
				if sample.StartupBytes != nil {
					startup = fmt.Sprintf("%.3f", float64(*sample.StartupBytes)*8/1e6)
				}
				fmt.Fprintf(&windows, "| %s | %d | %s | %d | %s | %d | %s | %d | %s |\n", phase.name, sample.Round.Number, sample.Round.Direction, sample.Round.Flows, mode, sample.Bytes, startup, measured, sample.Duration)
			}
			if sample.Round.Direction != "download" {
				continue
			}
			if !header {
				report.WriteString(`
## Download pressure

Each row uses Linux network namespace deltas from one download. Client UDP receive overflows and server TCP retransmissions or timeouts in the same window indicate correlation only. Other traffic can contribute. Missing or reset counters are unknown.

| Phase | Round | Flows | Client Udp.RcvbufErrors | Server Tcp.RetransSegs | Server TcpExt.TCPTimeouts | Pressure | Retransmission | Overflow | Jain | Extra P50 (ms) |
|---|---:|---:|---:|---:|---:|---|---:|---:|---:|---:|
`)
				header = true
			}
			pressure := "unknown"
			udp, retrans, timeouts := sample.Client.UDPOverflows, sample.Server.Retrans, sample.Server.Timeouts
			if sample.DownloadPressure() {
				pressure = "yes"
			} else if sample.Status == "complete" && udp != nil && (*udp == 0 || retrans != nil && timeouts != nil) {
				pressure = "no"
			}
			r, o := sample.DownloadRates()
			fairness, load := "unknown", "unknown"
			if sample.Fairness > 0 {
				fairness = fmt.Sprintf("%.3f", sample.Fairness)
			}
			if sample.Loaded.Count > 0 && sample.RTT.Count > 0 {
				load = fmt.Sprintf("%.2f", sample.Loaded.P50-sample.RTT.P50)
			}
			fmt.Fprintf(&report, "| %s | %d | %d | %s | %s | %s | %s | %s | %s | %s | %s |\n", phase.name, sample.Round.Number, sample.Round.Flows, counter(udp), counter(retrans), counter(timeouts), pressure, percent(r), percent(o), fairness, load)
		}
	}
	return report.String() + windows.String()
}
func readBenchmark(root, id string) (benchmark.Comparison, error) {
	var c benchmark.Comparison
	if !reportID(id) {
		return c, fmt.Errorf("invalid report ID")
	}
	b, e := transaction.Capture(filepath.Join(root, id, "comparison.json"))
	if e != nil {
		return c, e
	}
	if json.Unmarshal(b.Data, &c) != nil || c.ID != id {
		return c, fmt.Errorf("invalid benchmark report")
	}
	return c, nil
}

// Queue diagnostics can include interface names, file paths and command errors.
// Only copy a known explanation into a shared report, including older reports.
func sharedSkipReason(reason string) string {
	for _, label := range []string{"CPU quota unavailable", "memory headroom unavailable"} {
		if strings.HasPrefix(reason, label+":") {
			return label
		}
	}
	if !strings.HasPrefix(reason, "queue ") {
		return reason
	}
	if strings.Contains(reason, "cannot restore default fq_codel quantum") {
		return "cannot restore default fq_codel because quantum differs from MTU"
	}
	return "cannot verify a recoverable queue on the selected tunnel"
}
