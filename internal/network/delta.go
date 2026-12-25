package network

import "github.com/GentleKingson/ocserv-tuner/internal/system"

func Delta(a, b system.Counter) system.Measurement[uint64] {
	if a.Status != "valid" {
		return system.Missing[uint64](a.Source, nil)
	}
	if b.Status != "valid" {
		return b.Measurement
	}
	if a.BootID == "" || a.BootID != b.BootID || a.Identity == "" || a.Identity != b.Identity || a.Source != b.Source || b.Value < a.Value {
		m := system.Missing[uint64](b.Source, nil)
		m.Reason = "counter reset or identity changed"
		return m
	}
	m := b.Measurement
	m.Value -= a.Value
	m.Samples = 2
	return m
}
