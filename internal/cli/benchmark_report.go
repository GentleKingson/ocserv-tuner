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
		for _, s := range []*benchmark.Summary{&v.Before, &v.After} {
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
	return fmt.Sprintf("# VPN benchmark\n\n%s · %s\n\n| Metric | Before | After |\n|---|---:|---:|\n| Goodput (Mbps) | %.3f | %.3f |\n| P95 (ms) | %.2f | %.2f |\n| Loss (%%) | %.3f | %.3f |\n", c.ID, c.Verdict, c.Before.BPS/1e6, c.After.BPS/1e6, c.Before.P95, c.After.P95, c.Before.Loss, c.After.Loss)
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
