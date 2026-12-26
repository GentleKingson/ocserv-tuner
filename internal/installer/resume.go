package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
	"io"
	"os"
)

const DraftPath = Root + "/draft.json"

func SaveDraft(path string, d Draft) error {
	if d.Digest == "" {
		if _, err := os.Stat(path); err == nil {
			previous, err := Resume(context.Background(), path)
			if err != nil {
				return err
			}
			if previous.Config != d.Config || previous.Version != d.Version {
				return transaction.ErrDrift
			}
			d.Digest = previous.Digest
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	b, e := os.ReadFile(d.Config)
	if e != nil {
		return e
	}
	if d.Digest != "" && d.Digest != checksum(b) {
		return transaction.ErrDrift
	}
	d.Schema = 1
	d.Digest = checksum(b)
	return writeJSON(path, d)
}
func Resume(ctx context.Context, path string) (Draft, error) {
	var d Draft
	b, e := os.ReadFile(path)
	if e != nil {
		return d, e
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if len(b) > 65536 || dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF || d.Schema != 1 || d.Step < 1 || d.Step > 8 || d.Config == "" || d.Version == "" {
		return d, fmt.Errorf("invalid draft, inspect manually")
	}
	raw, e := os.ReadFile(d.Config)
	if e != nil {
		return d, e
	}
	d.Applied = d.Step == 8 && d.Candidate != "" && checksum(raw) == d.Candidate
	if !d.Applied && checksum(raw) != d.Digest {
		return d, fmt.Errorf("preview configuration again: %w", transaction.ErrDrift)
	}
	return d, ctx.Err()
}
func Manage(v Inventory, service string) error {
	return Maintenance(func() error {
		for _, i := range v.Affected {
			if i.Service != service || service == "" || i.Config == "" {
				continue
			}
			b, e := os.ReadFile(i.Config)
			if e != nil {
				return e
			}
			path := Root + "/managed-" + checksum([]byte(i.Config)) + ".conf"
			if _, e = os.Stat(path); e == nil {
				return nil
			} else if !os.IsNotExist(e) {
				return e
			}
			return save(path, b)
		}
		return fmt.Errorf("select one service with --service")
	})
}
