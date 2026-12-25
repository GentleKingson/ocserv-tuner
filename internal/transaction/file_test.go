package transaction

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GentleKingson/ocserv-tuner/internal/ocserv"
)

func TestDriftAndLinks(t *testing.T) {
	base := " dpd = \"90\" # a\r\nmax-clients = 50\r\n[vhost:x]\r\ndpd = 90\r\n"
	a, e := ocserv.Edit([]byte(base), "", "dpd", "30")
	if e != nil || string(a) != strings.Replace(base, "90", "30", 1) {
		t.Fatal(string(a), e)
	}
	m, c, e := ocserv.Merge([]byte(base), a, []byte(strings.Replace(string(a), "50", "100", 1)))
	if e != nil || len(c) != 0 || string(m) != strings.Replace(base, "50", "100", 1) {
		t.Fatal(string(m), c, e)
	}
	_, c, e = ocserv.Merge([]byte(base), a, []byte(strings.Replace(string(a), "30", "60", 1)))
	if e != nil || len(c) != 1 || c[0] != "dpd" {
		t.Fatal(c, e)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	if e = os.WriteFile(p, []byte(base), 0640); e != nil {
		t.Fatal(e)
	}
	img, e := Capture(p)
	if e != nil {
		t.Fatal(e)
	}
	if e = replace(p, img, a, func(*os.File, []byte) (int, error) { return 1, nil }, syncDir); !errors.Is(e, io.ErrShortWrite) {
		t.Fatal(e)
	}
	if e = replace(p, img, a, writeAll, func(string) error { return io.ErrClosedPipe }); !errors.Is(e, ErrUncertain) {
		t.Fatal(e)
	}
	link := p + ".sym"
	if e = os.Symlink(p, link); e != nil {
		t.Fatal(e)
	}
	img, e = Capture(link)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(link); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(link+".other", link); e != nil {
		t.Fatal(e)
	}
	if Replace(link, img, a) == nil {
		t.Fatal("changed link")
	}
}
