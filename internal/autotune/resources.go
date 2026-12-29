package autotune

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

type ResourceStatus struct {
	HeadroomBytes *uint64  `json:",omitzero"`
	PressurePct   *float64 `json:",omitzero"`
	Reason        string
	Stop          bool
}

type resourceMonitor struct {
	resources   ResourceStatus
	at          time.Time
	busy, total uint64
	memory      *[3]uint64
	events      map[string]uint64
	psi         pressureWindow
}

// Compare the host and service separately. Adding their stall times would
// double count the service. Never reuse an interval for the next strike.
type pressureWindow struct {
	start      time.Time
	base, last [2]uint64
	local      bool
	pct        *float64
	severe     int
}

func (w *pressureWindow) observe(now time.Time, host, service system.Measurement[uint64]) {
	local := service.Status == "valid"
	if host.Status != "valid" || !local && service.Status != "" && service.Status != "unsupported" {
		*w = pressureWindow{}
		return
	}
	current := [2]uint64{host.Value, service.Value}
	span := now.Sub(w.start)
	if w.start.IsZero() || span <= 0 || span > 4*time.Second || local != w.local || current[0] < w.last[0] || current[1] < w.last[1] {
		*w = pressureWindow{start: now, base: current, last: current, local: local}
		return
	}
	w.last = current
	if span < 2*time.Second {
		return
	}
	stalled := max(current[0]-w.base[0], current[1]-w.base[1])
	w.pct = new(100 * float64(stalled) / float64(span.Microseconds()))
	w.start, w.base = now, current
	if *w.pct >= 10 {
		w.severe++
	} else {
		w.severe = 0
	}
}

func (e *engine) sampleResources(ctx context.Context) {
	busy, total, _ := system.CPUSnapshot()
	h, err := system.HostResources(ctx, "/")
	if err != nil {
		e.resourceMonitor = resourceMonitor{resources: ResourceStatus{Stop: true, Reason: err.Error()}}
		return
	}
	var vm string
	if h.Gauges["memory_pressure_us"].Status == "unsupported" {
		vm, err = system.Read("/proc/vmstat")
		if err != nil {
			vm = ""
		}
	}
	e.update(time.Now(), busy, total, h, vm)
}

func (e *engine) update(now time.Time, busy, total uint64, h system.HostInfo, vm string) {
	if gap := now.Sub(e.at); gap <= 0 || gap > 2*time.Second {
		e.resourceMonitor = resourceMonitor{}
	}
	validCPU := e.total > 0 && total > e.total && busy >= e.busy && h.CPUQuota.Status == "valid" && h.CPUQuota.Value > 0
	busyCPU := validCPU && float64(busy-e.busy) >= .90*float64(total-e.total)
	e.busy, e.total, e.at = busy, total, now
	status := ResourceStatus{}
	if h.Headroom.Status == "valid" {
		status.HeadroomBytes = &h.Headroom.Value
	}
	previous := e.events
	e.events = make(map[string]uint64)
	var oom, reclaim, invalid bool
	for key, v := range h.Gauges {
		if !strings.HasPrefix(key, "events/") {
			continue
		}
		old, ok := previous[key]
		if v.Status != "valid" {
			invalid = true
			continue
		}
		e.events[key] = v.Value
		if !ok || old == v.Value {
			continue
		}
		switch {
		case v.Value < old:
			invalid = true
		case strings.HasSuffix(key, "/oom"), strings.HasSuffix(key, "/oom_kill"):
			oom = true
		default:
			reclaim = true
		}
	}
	psi := h.Gauges["memory_pressure_us"]
	e.psi.observe(now, psi, h.Gauges["service_pressure_us"])
	status.PressurePct = e.psi.pct
	if psi.Status != "unsupported" {
		e.memory = nil
	}
	hard := h.Gauges["hard_headroom_bytes"]
	switch {
	case oom:
		status.Reason, status.Stop = "cgroup OOM event", true
	case invalid || status.HeadroomBytes == nil || hard.Status != "valid":
		status.Reason, status.Stop = "unverified memory counters", true
	case hard.Value == 0:
		status.Reason, status.Stop = "hard memory limit exhausted: "+hard.Source, true
	case psi.Status == "unsupported" && !e.quietVM(vm):
		status.Reason, status.Stop = "vmstat busy or unverified", true
	case psi.Status != "unsupported" && e.psi.pct == nil:
		status.Reason, status.Stop = "memory PSI unavailable or warming up", true
	case e.psi.severe >= 2:
		status.Reason, status.Stop = "sustained memory pressure", true
	case !validCPU:
		status.Reason, status.Stop = "CPU counters unavailable or warming up", true
	case h.Headroom.Value == 0:
		status.Reason = "memory.high reached"
	case reclaim:
		status.Reason = "cgroup high/max event"
	case e.psi.pct != nil && *e.psi.pct >= 5:
		status.Reason = "memory pressure"
	case busyCPU:
		status.Reason = "CPU busy"
	}
	e.resources = status
}

// A cleared rate leaves CAKE allocated. Charge each live journal identity
// once, using the larger of the explicit 8 MiB TUN CAKE memlimit and the
// kernel-reported limit (so larger pre-upgrade queues are still charged in full).
func queueBudget(prepared map[string]transaction.AutoTarget, device string, target transaction.AutoTarget, links map[string]linkStats, queues map[string]queue) (uint64, error) {
	const (
		tunnelCAKEMemory   = 8 << 20
		tunnelCAKEOverhead = 2 << 20
	)
	var required uint64
	charge := func(name string, index int, limit uint64) error {
		link := links[name]
		if link.index != index || link.mtu == 0 || link.mtu > 65535 {
			return fmt.Errorf("unverified TUN MTU for %s", name)
		}
		buffer := max(tunnelCAKEMemory, limit)
		if buffer > math.MaxUint64-tunnelCAKEOverhead || required > math.MaxUint64-buffer-tunnelCAKEOverhead {
			return fmt.Errorf("queue budget overflow for %s", name)
		}
		required += buffer + tunnelCAKEOverhead
		return nil
	}
	for name, t := range prepared {
		q := queues[name]
		if !q.Root || q.Kind != "cake" || q.Handle != "7f01:" || q.MemoryLimit == nil || *q.MemoryLimit == 0 {
			return 0, fmt.Errorf("unverified CAKE memory limit for %s", name)
		}
		if err := charge(name, t.Index, *q.MemoryLimit); err != nil {
			return 0, err
		}
	}
	if _, ok := prepared[device]; ok {
		return 0, transaction.ErrDrift
	}
	if err := charge(device, target.Index, 0); err != nil {
		return 0, err
	}
	return required, nil
}

func (e *engine) checkAdmission(now time.Time, h system.HostInfo, required uint64) error {
	available := h.Headroom.Value
	budget := available/20*3 + available%20*3/20
	reason := e.resources.Reason
	switch {
	case h.Headroom.Status != "valid":
		reason = "unverified headroom: " + h.Headroom.Reason
	case now.Before(e.at) || now.Sub(e.at) > 2*time.Second:
		reason = "stale resource sample"
	case reason != "":
	case required > budget:
		reason = "insufficient queue budget"
	default:
		return nil
	}
	pressure := "unknown"
	if p := e.resources.PressurePct; p != nil {
		pressure = fmt.Sprintf("%.2f%%", *p)
	}
	return fmt.Errorf("%s: managed=%d required=%d budget=%d headroom=%d PSI=%s", reason, len(e.prepared), required, budget, available, pressure)
}
