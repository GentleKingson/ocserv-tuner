package transaction

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/tuning"
)

type Entry struct {
	fqTrial           *tuning.Intent // live evidence only, never required for recovery
	recordUndoMTU     func(uint64) error
	AutoStage         string `json:",omitempty"` // preinstall intent or acknowledged lifetime ownership
	UndoMTU           uint64 `json:",omitempty"`
	PreviousRate      uint64 `json:",omitempty"` // possible old CAKE rate until the change is acknowledged
	PreviousUnlimited bool   `json:",omitempty"` // distinguish a prior unlimited root from no pending change
	Remove            bool
	Queue, Desired    *network.QueueImage
	Path              string
	Operation         tuning.Operation
	Stage             string
	Error             string
	Time              time.Time
	Image             *FileImage
	Next              []byte
	Persistent        bool
}

func (s *Store) dir(id ID) string { return filepath.Join(s.Root, "transactions", string(id)) }

func (s *Store) Prepare(id ID, p tuning.Plan) error {
	if !validID(id) || p.Hash() != p.Digest {
		return ErrIntegrity
	}
	dir := s.dir(id)
	if e := mkdir(filepath.Join(dir, "journal")); e != nil {
		return e
	}
	path := filepath.Join(dir, "plan.json")
	if _, e := os.Lstat(path); !os.IsNotExist(e) {
		return ErrIntegrity
	}
	if e := save(path, p); e != nil {
		return e
	}
	if e := s.SaveSnapshot(Snapshot{ID: id, Created: time.Now().UTC(), Protected: true, Operations: p.Operations}); e != nil {
		return e
	}
	return s.baseline(p.Operations)
}

func (s *Store) Plan(id ID) (tuning.Plan, error) {
	var p tuning.Plan
	if !validID(id) {
		return p, ErrIntegrity
	}
	e := load(filepath.Join(s.dir(id), "plan.json"), &p)
	if e == nil && p.Hash() != p.Digest {
		e = ErrIntegrity
	}
	return p, e
}

func (s *Store) Record(id ID, op Entry) error {
	if !validID(id) {
		return ErrIntegrity
	}
	dir := filepath.Join(s.dir(id), "journal")
	items, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	n := 0
	for _, f := range items {
		if filepath.Ext(f.Name()) == ".json" {
			n++
			if f.Name() != fmt.Sprintf("%08d.json", n) {
				return ErrIntegrity
			}
		}
	}
	op.Time = time.Now().UTC()
	// Publish the undo image first. Execute only runs once both writes are durable.
	if e = save(filepath.Join(dir, fmt.Sprintf("%08d.json", n+1)), op); e != nil {
		return e
	}
	if op.Stage == "prepared" {
		return save(filepath.Join(s.dir(id), "required.json"), n+1)
	}
	return nil
}

func (s *Store) Entries(id ID) ([]Entry, error) {
	if !validID(id) {
		return nil, ErrIntegrity
	}
	dir := filepath.Join(s.dir(id), "journal")
	items, e := os.ReadDir(dir)
	if e != nil {
		return nil, e
	}
	var entries []Entry
	for _, f := range items {
		if filepath.Ext(f.Name()) != ".json" {
			continue
		}
		if f.Name() != fmt.Sprintf("%08d.json", len(entries)+1) {
			return nil, ErrIntegrity
		}
		var op Entry
		if e = load(filepath.Join(dir, f.Name()), &op); e != nil {
			return nil, e
		}
		entries = append(entries, op)
	}
	var required int
	e = load(filepath.Join(s.dir(id), "required.json"), &required)
	if e != nil && !os.IsNotExist(e) {
		return nil, e
	}
	// An older writer could publish the next marker before the undo image.
	// Recover the intact prefix, but never certify a truncated log as complete.
	if required == len(entries)+1 {
		return entries, ErrIntegrity
	}
	if required > len(entries) || required < 0 || required > 0 && entries[required-1].Stage != "prepared" {
		return nil, ErrIntegrity
	}
	return entries, nil
}
