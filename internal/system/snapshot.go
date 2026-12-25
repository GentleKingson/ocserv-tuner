// Package system defines immutable observations shared by Linux probes and offline analysis.
package system

import (
	"errors"
	"os"
	"os/exec"
	"time"
)

type Measurement[T any] struct {
	Value      T         `json:"value"`
	Status     string    `json:"status"`
	Source     string    `json:"source"`
	ObservedAt time.Time `json:"observed_at"`
	Samples    int       `json:"samples"`
	Reason     string    `json:"reason,omitempty"`
}

func Valid[T any](src string, v T) Measurement[T] {
	return Measurement[T]{Value: v, Source: src, Status: "valid", ObservedAt: time.Now().UTC(), Samples: 1}
}

func Missing[T any](src string, err error) Measurement[T] {
	m := Measurement[T]{Source: src, ObservedAt: time.Now().UTC(), Status: "unknown"}
	if err != nil {
		m.Reason = err.Error()
		m.Status = "failed"
		if errors.Is(err, os.ErrPermission) {
			m.Status = "unavailable"
		} else if errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			m.Status = "unsupported"
		}
	}
	return m
}

type HostInfo struct {
	OS             string                         `json:"os"`
	Kernel         string                         `json:"kernel"`
	Arch           string                         `json:"arch"`
	Virtualization Measurement[string]            `json:"virtualization"`
	Headroom       Measurement[uint64]            `json:"headroom_bytes"`
	CPUQuota       Measurement[float64]           `json:"effective_cpus"`
	Gauges         map[string]Measurement[uint64] `json:"gauges"`
}

type Counter struct {
	BootID   string `json:"boot_id"`
	Identity string `json:"identity"`
	Measurement[uint64]
}

type Interface struct {
	Name  string              `json:"name"`
	Index int                 `json:"ifindex"`
	MTU   int                 `json:"mtu"`
	Speed Measurement[uint64] `json:"speed_mbps"`
	Qdisc string              `json:"qdisc"`
}

type NetworkSample struct {
	Interfaces   []Interface                    `json:"interfaces"`
	Routes       []string                       `json:"routes"`
	Namespace    string                         `json:"namespace"`
	Counters     map[string]Counter             `json:"counters"`
	Gauges       map[string]Measurement[uint64] `json:"gauges"`
	Capabilities map[string]Measurement[bool]   `json:"capabilities"`
}

type Instance struct {
	Service     string                       `json:"service"`
	Config      string                       `json:"config"`
	Candidates  []string                     `json:"candidates,omitempty"`
	Active      bool                         `json:"active"`
	Installed   string                       `json:"package_version"`
	Running     string                       `json:"running_version"`
	Settings    map[string]string            `json:"settings"`
	Connections []Connection                 `json:"connections"`
	Checks      map[string]Measurement[bool] `json:"checks"`
}

type Connection struct {
	PID      int                 `json:"pid"`
	Protocol string              `json:"protocol"`
	RSS      Measurement[uint64] `json:"rss_kib"`
}

type Path struct {
	Device      string `json:"device,omitempty"`
	Index       int    `json:"index,omitempty"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination,omitempty"`
	Outer       string `json:"outer,omitempty"`

	Name    string                         `json:"name"`
	Metrics map[string]Measurement[uint64] `json:"metrics"`
}

type Snapshot struct {
	Parameters map[string]Measurement[string] `json:"parameters,omitempty"`
	Schema     int                            `json:"schema_version"`
	BootID     string                         `json:"boot_id"`
	Start      time.Time                      `json:"start"`
	End        time.Time                      `json:"end"`
	Host       HostInfo                       `json:"host"`
	NetworkSample
	Instances []Instance                     `json:"instances"`
	Paths     []Path                         `json:"paths"`
	Deltas    map[string]Measurement[uint64] `json:"deltas"`
}
