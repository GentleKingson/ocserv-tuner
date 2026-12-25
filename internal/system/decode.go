package system

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

func Decode(r io.Reader) (Snapshot, error) {
	var s Snapshot
	b, err := bounded(r, 16<<20)
	if err != nil {
		return s, err
	}
	// The CLI also accepts the full result of status --json or diagnose --json.
	var header struct {
		Command string
		Schema  int `json:"schema_version"`
	}
	if err = json.Unmarshal(b, &header); err != nil {
		return s, err
	}
	if header.Command != "" {
		if header.Schema != 1 || (header.Command != "status" && header.Command != "diagnose") {
			return s, fmt.Errorf("unsupported report")
		}
		var wrapper struct {
			Schema           int    `json:"schema_version"`
			Version          string `json:"tool_version"`
			Command, Status  string
			Warnings, Errors []string
			Data             struct {
				Snapshot json.RawMessage
				Findings []json.RawMessage
				Grades   map[string]string
				Missing  []string
			}
		}
		outer := json.NewDecoder(bytes.NewReader(b))
		outer.DisallowUnknownFields()
		if err = outer.Decode(&wrapper); err != nil {
			return s, err
		}
		b = wrapper.Data.Snapshot
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&s); err != nil {
		return s, err
	}
	if d.Decode(new(any)) != io.EOF || s.Schema != 1 || s.Start.IsZero() || s.End.Before(s.Start) {
		return s, fmt.Errorf("invalid snapshot header or trailing data")
	}
	if !validMap(s.Parameters) || !valid(s.Host.CPUQuota) || !valid(s.Host.Headroom) || !valid(s.Host.Virtualization) || !validMap(s.Host.Gauges) || !validMap(s.Deltas) || !validMap(s.Gauges) || !validMap(s.Capabilities) {
		return s, fmt.Errorf("invalid snapshot measurement")
	}
	for k, c := range s.Counters {
		if !valid(c.Measurement) {
			return s, fmt.Errorf("invalid counter %q", k)
		}
	}
	for _, i := range s.Interfaces {
		if i.Index <= 0 || i.MTU < 0 || !valid(i.Speed) {
			return s, fmt.Errorf("invalid interface")
		}
	}
	for _, p := range s.Paths {
		if !validMap(p.Metrics) {
			return s, fmt.Errorf("invalid path")
		}
	}
	for _, i := range s.Instances {
		if !validMap(i.Checks) {
			return s, fmt.Errorf("invalid instance observation")
		}
		for _, c := range i.Connections {
			if c.PID <= 0 || !valid(c.RSS) {
				return s, fmt.Errorf("invalid connection")
			}
		}
	}
	return s, nil
}

func validMap[T any](ms map[string]Measurement[T]) bool {
	for _, m := range ms {
		if !valid(m) {
			return false
		}
	}
	return true
}

func valid[T any](m Measurement[T]) bool {
	switch m.Status {
	case "valid":
		return m.Samples > 0 && m.Source != "" && !m.ObservedAt.IsZero()
	case "unavailable", "failed", "unknown", "unsupported", "stale":
		return m.Samples >= 0
	}
	return false
}

// Pointers distinguish a real zero reading from an absent or null value.
type reading[T any] struct {
	Value      *T        `json:"value"`
	Status     string    `json:"status"`
	Source     string    `json:"source"`
	ObservedAt time.Time `json:"observed_at"`
	Samples    int       `json:"samples"`
	Reason     string    `json:"reason"`
}

func (r reading[T]) assign(m *Measurement[T]) error {
	if r.Value == nil && r.Status == "valid" {
		return fmt.Errorf("missing reading value")
	}
	*m = Measurement[T]{Status: r.Status, Source: r.Source, ObservedAt: r.ObservedAt, Samples: r.Samples, Reason: r.Reason}
	if r.Value != nil {
		m.Value = *r.Value
	}
	return nil
}

func (m *Measurement[T]) UnmarshalJSON(data []byte) error {
	var r reading[T]
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return err
	}
	return r.assign(m)
}

func (c *Counter) UnmarshalJSON(data []byte) error {
	var r struct {
		reading[uint64]
		BootID   string `json:"boot_id"`
		Identity string `json:"identity"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return err
	}
	c.BootID, c.Identity = r.BootID, r.Identity
	return r.assign(&c.Measurement)
}
