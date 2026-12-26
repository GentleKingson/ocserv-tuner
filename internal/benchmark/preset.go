package benchmark

import (
	"fmt"
	"time"
)

type Profile struct {
	Sustained                bool   `json:",omitempty"`
	Bind, CredentialFile     string `json:"-"`
	Consent, AlternateAccess bool   `json:"-"`
	Name                     string
	Duration                 time.Duration
	Bytes, Rate              uint64
	Flows, Rounds            int
	Path, Direction          string
}

func Preset(name string) (Profile, error) {
	p := Profile{Name: name, Path: "B", Direction: "both", Flows: 1, Rounds: 1}
	switch name {
	case "quick":
		p.Duration = 20 * time.Second
		p.Bytes = 5 << 20
	case "standard":
		p.Duration = 2 * time.Minute
		p.Bytes = 256 << 20
		p.Flows = 4
		p.Rounds = 3
	case "full":
		p.Duration = 5 * time.Minute
		p.Bytes = 1 << 30
		p.Flows = 4
		p.Rounds = 3
	case "stability":
		p.Duration = 15 * time.Minute
		p.Bytes = 64 << 10
	default:
		return p, fmt.Errorf("unknown preset or missing custom limits")
	}
	return p, nil
}
func (p Profile) Validate() error {
	if p.Sustained && (p.Name == "stability" || p.Duration <= time.Duration(p.Rounds)*transferTime) {
		return fmt.Errorf("sustained mode needs a TCP profile with a time budget exceeding 5s per round")
	}
	if p.Bytes < 1024 || p.Bytes > 1<<40 || p.Duration <= 0 || p.Duration > 30*time.Minute || p.Rate > 1000000000000 || p.Flows != 1 && p.Flows != 4 && p.Flows != 8 || p.Rounds < 1 || p.Rounds > 7 || p.Direction != "both" && p.Direction != "upload" && p.Direction != "download" || p.Path != "A" && p.Path != "B" && p.Path != "C" && p.Path != "D" {
		return fmt.Errorf("invalid benchmark limits")
	}
	// At least one byte per stream must fit before the 5s cutoff.
	if p.Sustained && p.Rate > 0 && p.streamRate()/uint64(p.Flows) < 2 {
		return fmt.Errorf("sustained rate budget requires at least 2 bit/s per stream in each direction")
	}
	return nil
}
func (p Profile) Split() [2]Profile { q := p; q.Bytes /= 2; return [2]Profile{q, q} }
