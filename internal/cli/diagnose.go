package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

var checks = map[string]string{
	"download": "ocserv transport host queue path client", "upload": "client transport queue host ocserv path",
	"latency": "path queue host transport", "load": "queue transport host", "drop": "ocserv path transport", "sleep": "ocserv client path",
	"sites": "business path client", "offline": "business client ocserv", "users": "host transport queue ocserv",
	"dtls": "ocserv", "peak": "host path queue transport", "all": "", "": "",
}

func Diagnose(ctx context.Context, o CollectOptions) (report.Envelope, error) {
	return diagnoseWithPath(ctx, o, nil)
}
func diagnoseWithPath(ctx context.Context, o CollectOptions, path *system.Path) (report.Envelope, error) {
	var s system.Snapshot
	var err error
	if o.Replay != "" {
		f, e := os.Open(o.Replay)
		if e != nil {
			return report.Envelope{}, e
		}
		defer f.Close()
		s, err = system.Decode(f)
	} else if path != nil && o.Root == "" && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
		s = system.Snapshot{Schema: 1, Start: time.Now().UTC(), End: time.Now().UTC()}
	} else {
		if o.Root == "" && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
			return report.Envelope{}, fmt.Errorf("live: linux/amd64; --replay FILE")
		}
		s, err = Collect(ctx, o)
	}
	if err != nil {
		return report.Envelope{}, err
	}
	if path != nil {
		s.Paths = append(s.Paths, *path)
	}
	r := report.Result{Snapshot: s, Findings: []diagnose.Finding{}, Missing: []string{}}
	layers := checks[o.Check]
	for _, f := range diagnose.Evaluate(s) {
		if o.Module != "" && o.Module != f.Layer || layers != "" && !strings.Contains(layers, f.Layer) {
			continue
		}
		if o.Check == "dtls" && f.ID != "OCS-001" {
			continue
		}
		r.Findings = append(r.Findings, f)
	}
	if layers != "" {
		sort.SliceStable(r.Findings, func(i, j int) bool {
			return strings.Index(layers, r.Findings[i].Layer) < strings.Index(layers, r.Findings[j].Layer)
		})
	}
	for key, v := range s.Capabilities {
		if v.Status != "valid" {
			r.Missing = append(r.Missing, key+"="+v.Status)
		}
	}
	for _, inst := range s.Instances {
		for k, v := range inst.Checks {
			if v.Status != "valid" {
				r.Missing = append(r.Missing, k+"="+v.Status)
			}
		}
	}
	if len(s.Paths) == 0 {
		r.Missing = append(r.Missing, "client/path/business")
	}
	if s.Host.Headroom.Status != "valid" {
		r.Missing = append(r.Missing, "memory")
	}
	if len(s.Deltas) == 0 {
		r.Missing = append(r.Missing, "counter deltas")
	}
	sort.Strings(r.Missing)
	var observed []string
	if (o.Module == "" || o.Module == "host") && (layers == "" || strings.Contains(layers, "host")) && s.Deltas["cpu.total"].Status == "valid" && s.Deltas["cpu.total"].Value > 0 && s.Deltas["cpu.steal"].Status == "valid" {
		observed = append(observed, "host")
	}
	r.Grades = diagnose.Grades(observed, r.Findings)
	env := report.New("diagnose", r)
	if o.Replay == "" {
		if warning := transactionWarning(o.Root); warning != "" {
			env.Warnings = append(env.Warnings, warning)
		}
	}
	return env, nil
}

func transactionWarning(root string) string {
	if root == "" {
		root = "/"
	}
	dir, e := filepath.EvalSymlinks(filepath.Join(root, transaction.DefaultRoot))
	if os.IsNotExist(e) {
		return ""
	}
	if e != nil {
		return "transaction status unavailable"
	}
	s := transaction.Store{Root: dir}
	r, e := s.Active()
	if e != nil {
		return "transaction status unavailable"
	}
	if r.ID == "" {
		return ""
	}
	return fmt.Sprintf("%s %s", r.ID, r.State)
}
