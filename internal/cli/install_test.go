package cli

import (
	"bytes"
	"github.com/GentleKingson/ocserv-tuner/internal/installer"
	"os"
	"testing"
)

func TestResumeExternalEdit(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/draft"
	config := dir + "/config"
	if e := os.WriteFile(config, []byte("base"), 0600); e != nil {
		t.Fatal(e)
	}
	d := installer.Draft{Config: config, Version: "1", Account: "secret", Step: 5}
	if e := installer.SaveDraft(path, d); e != nil {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte("secret")) {
		t.Fatal("secret persisted")
	}
	if e := os.WriteFile(config, []byte("new"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := installer.Resume(t.Context(), path); e == nil {
		t.Fatal("changed config")
	}
	if e := os.WriteFile(path, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := installer.Resume(t.Context(), path); e == nil {
		t.Fatal("bad draft")
	}
}
