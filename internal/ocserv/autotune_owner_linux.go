package ocserv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

func procGone(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, syscall.ESRCH)
}

type fdSnapshot struct {
	owner map[string]string
	count map[string]int
}

// Scan the whole visible process table once, not just occtl's worker list:
// an inherited fd in a helper or a worker still logging in is also shared.
// Empty owner marks a duplicate, including dup() in a single process.
func socketOwners(ctx context.Context, proc string) (*fdSnapshot, error) {
	procs, err := os.ReadDir(proc)
	if err != nil {
		return nil, errDiag
	}
	owners := &fdSnapshot{owner: make(map[string]string), count: make(map[string]int)}
	for _, p := range procs {
		if !p.IsDir() || p.Name()[0] < '0' || p.Name()[0] > '9' {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := filepath.Join(proc, p.Name(), "fd")
		fds, err := os.ReadDir(dir)
		if procGone(err) {
			continue
		}
		if err != nil {
			return nil, errDiag
		}
		for _, fd := range fds {
			path := filepath.Join(dir, fd.Name())
			inode, err := os.Readlink(path)
			if procGone(err) {
				continue
			}
			if err != nil {
				return nil, errDiag
			}
			if !strings.HasPrefix(inode, "socket:[") {
				continue
			}
			owners.count[dir]++
			if _, found := owners.owner[inode]; found {
				path = ""
			}
			owners.owner[inode] = path
		}
	}
	return owners, nil
}

func diagSnapshot(ctx context.Context, proc string, group uint64) (outerLookup, error) {
	owners, err := socketOwners(ctx, proc)
	if err != nil {
		return nil, err
	}
	table := make(diagTable)
	for _, proto := range []byte{syscall.IPPROTO_TCP, syscall.IPPROTO_UDP} {
		for _, family := range []byte{syscall.AF_INET, syscall.AF_INET6} {
			if err := table.dump(ctx, proc, family, proto); err != nil {
				return nil, err
			}
		}
	}
	return func(s *AutoSession, u autoUser, dir string, row []string) bool {
		return table.lookup(s, u, dir, row, owners, group)
	}, nil
}

func (table diagTable) lookup(s *AutoSession, u autoUser, dir string, row []string, owners *fdSnapshot, group uint64) bool {
	comm, err := system.Read(filepath.Join(dir, "comm"))
	if err != nil || comm != "ocserv-worker" {
		return false
	}
	fdDir := filepath.Join(dir, "fd")
	fds, err := os.ReadDir(fdDir)
	if err != nil {
		return false
	}
	var data *AutoSession
	udp, sockets := 0, 0
	for _, fd := range fds {
		path := filepath.Join(fdDir, fd.Name())
		inode, err := os.Readlink(path)
		if err != nil {
			return false
		}
		if !strings.HasPrefix(inode, "socket:[") {
			continue
		}
		sockets++
		owner, seen := owners.owner[inode]
		if !seen || owner != "" && owner != path {
			return false
		}
		d, ok := table[inode]
		if !ok {
			continue
		}
		if owner == "" || d.cookie == "" || !d.fromProc && (group == 0 || d.group != group) {
			return false
		}
		matches := d.established && matchesEndpoint(d.local, u.Local) && matchesEndpoint(d.peer, u.Peer)
		if d.udp {
			udp++
			if d.established && udp == 1 {
				data = new(AutoSession)
			}
			if matches && udp == 1 {
				data.Worker, data.LocalPort, data.PeerPort = d.cookie, d.local.Port(), d.peer.Port()
			}
			continue
		}
		if s.Worker != "" || !matches || !d.tcp(s) {
			return false
		}
		s.Worker = d.cookie
		s.Local, s.Peer = d.local.Addr().Unmap().String(), d.peer.Addr().Unmap().String()
		s.LocalPort, s.PeerPort = d.local.Port(), d.peer.Port()
	}
	// A UDP fd disappearing during the dump is not proof of TLS fallback.
	if s.Worker == "" || sockets != owners.count[fdDir] {
		return false
	}
	s.classify(u, row, udp, data)
	return true
}
