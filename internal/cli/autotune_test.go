package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestAutoCommandAuthorization(t *testing.T) {
	t.Setenv("REASON", "disconnect")
	var warning bytes.Buffer
	if code := Run(t.Context(), []string{"autotune", "connect"}, nil, io.Discard, &warning); code != OK || warning.Len() == 0 {
		t.Fatal("optional hook must report skipped tuning without vetoing login", code, warning.String())
	}
	for args, want := range map[string]int{"run": Denied, "recover": Denied, "observe --authorize": Invalid, "observe --service other.service": Invalid, "run --authorize --socket relative": Invalid, "status --watch 1s": Invalid, "observe --watch -1s": Invalid} {
		var out bytes.Buffer
		if code := Run(t.Context(), strings.Fields("autotune "+args), nil, &out, io.Discard); code != want || !json.Valid(out.Bytes()) {
			t.Fatal(args, code, out.String())
		}
	}
}
