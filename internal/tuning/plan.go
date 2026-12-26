package tuning

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/report"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type Operation struct {
	Restore    string   `json:"restore,omitempty"`
	Kind       string   `json:"kind"`
	Key        string   `json:"key"`
	Scope      ScopeKey `json:"scope"`
	Before     string   `json:"before"`
	Target     string   `json:"target"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Activation string   `json:"activation"`
	Risk       string   `json:"risk"`
	Recovery   string   `json:"recovery"`
	FlowLimit  uint64   `json:"flow_limit,omitempty"`
}

func (op Operation) Identity() string {
	b, _ := json.Marshal(op.Scope)
	return string(b) + "/" + op.Key
}

type Plan struct {
	Schema         int         `json:"schema_version"`
	Tool           string      `json:"tool_version"`
	Rules          int         `json:"rule_version"`
	BootID         string      `json:"boot_id"`
	Instances      []string    `json:"instances"`
	Intent         Intent      `json:"intent"`
	Mode           Mode        `json:"mode"`
	Budget         uint64      `json:"budget"`
	Cost           Cost        `json:"cost"`
	Decisions      []Decision  `json:"decisions"`
	Operations     []Operation `json:"operations"`
	RequiredChecks []string    `json:"required_checks"`
	Digest         string      `json:"digest"`
}

func (p Plan) Hash() string {
	p.Digest = ""
	b, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func order(in []Operation) ([]Operation, error) {
	pending := slices.Clone(in)
	slices.SortFunc(pending, func(a, b Operation) int { return strings.Compare(a.Identity(), b.Identity()) })
	done := map[string]bool{}
	out := []Operation{}
	for len(pending) > 0 {
		index := slices.IndexFunc(pending, func(o Operation) bool {
			for _, k := range o.DependsOn {
				if !done[k] {
					return false
				}
			}
			return true
		})
		if index < 0 {
			return nil, fmt.Errorf("cyclic or missing dependency")
		}
		o := pending[index]
		pending = slices.Delete(pending, index, index+1)
		if done[o.Identity()] {
			return nil, fmt.Errorf("duplicate operation %s", o.Key)
		}
		done[o.Identity()] = true
		out = append(out, o)
	}
	return out, nil
}

func Build(s system.Snapshot, f []diagnose.Finding, u Intent) (Plan, error) {
	u.Exclude = slices.Clone(u.Exclude)
	slices.Sort(u.Exclude)
	p := Plan{Schema: 1, Tool: report.Version, Rules: 1, BootID: s.BootID, Intent: u, Mode: SelectMode(u.Mode, f), RequiredChecks: []string{"readback", "service", "listeners", "routes"}}
	for _, i := range s.Instances {
		p.Instances = append(p.Instances, strings.Join([]string{i.Service, i.Config, i.Running, i.Installed}, "|"))
	}
	slices.Sort(p.Instances)
	if u.Set["qdisc"] == "fq-auto" {
		b := u.Baseline
		if u.Mode == Auto && p.Mode == Balanced && b.Reason == "" {
			switch {
			case b.PersistentPressure() && b.Pressure && b.Overflow >= .005:
				p.Mode = Stability
			case b.PersistentPressure() && b.LoadedMS >= 15:
				p.Mode = Latency
			case b.RTT >= 50*time.Millisecond && b.BPS < .75*float64(u.fqCapacity()):
				p.Mode = Throughput
			}
		}
		// The last check at the netlink send must use the same resolved mode.
		p.Intent.Mode = p.Mode
	}
	u.Mode = p.Mode
	p.Budget = budget(s, u)
	ds, e := Propose(s, f, u)
	if e != nil {
		return p, e
	}
	slices.SortFunc(ds, func(a, b Decision) int {
		return strings.Compare(Operation{Scope: a.Scope, Key: a.Key}.Identity(), Operation{Scope: b.Scope, Key: b.Key}.Identity())
	})
	seen := map[string]string{}
	for _, d := range ds {
		sp, _ := Lookup(d.Key)
		op := Operation{"", sp.Kind, d.Key, d.Scope, d.Before, d.Target, d.DependsOn, d.Activation, d.Risk, d.Recovery, 0}
		if u.Set[d.Key] == "fq-auto" {
			op.FlowLimit = u.flowLimit(op)
		}
		if d.State == "change" || d.State == "recommend" {
			if prev, ok := seen[op.Identity()]; ok {
				if prev != d.Candidate {
					return p, fmt.Errorf("conflict: %s", d.Key)
				}
				continue
			}
			seen[op.Identity()] = d.Candidate
			d.Cost, e = cost(s, u, d)
			if e != nil || d.Cost.Peak > p.Budget-p.Cost.Peak {
				d.State = "blocked"
				switch {
				case s.Host.CPUQuota.Status != "valid" || s.Host.CPUQuota.Value <= 0:
					d.Reason = "CPU quota unavailable: " + s.Host.CPUQuota.Source + " " + s.Host.CPUQuota.Reason
				case metric(s, "cpu_safe") == 0:
					d.Reason = "CPU busy or missing CPU samples"
				case e != nil:
					d.Reason = "unknown resource impact"
				case s.Host.Headroom.Status != "valid":
					d.Reason = "memory headroom unavailable: " + s.Host.Headroom.Source + " " + s.Host.Headroom.Reason
				case metric(s, "memory_safe") == 0:
					d.Reason = "memory pressure or missing PSI samples"
				default:
					d.Reason = fmt.Sprintf("peak %d bytes exceeds remaining budget %d bytes", d.Cost.Peak, p.Budget-p.Cost.Peak)
				}
				d.Target = d.Before
			}
		}
		if d.Explicit && d.State != "change" && d.State != "keep" && !(d.Key == "qdisc" && u.Set[d.Key] == "fq-auto") {
			return p, fmt.Errorf("%s: %s", d.Key, d.Reason)
		}
		if d.State == "change" {
			p.Cost.Peak += d.Cost.Peak
			p.Cost.Expected += d.Cost.Expected
			p.Cost.Immediate += d.Cost.Immediate
			p.Operations = append(p.Operations, op)
		}
		p.Decisions = append(p.Decisions, d)
	}
	for j, op := range p.Operations {
		for _, parent := range p.Operations {
			if parent.Scope == op.Scope && (op.Key == "output-buffer" && parent.Key == "mtu" || op.Key == "try-mtu-discovery" && parent.Key == "dpd") {
				p.Operations[j].DependsOn = append(p.Operations[j].DependsOn, parent.Identity())
			}
		}
	}
	p.Operations, e = order(p.Operations)
	if e != nil {
		return p, e
	}
	p.Digest = p.Hash()
	return p, nil
}
