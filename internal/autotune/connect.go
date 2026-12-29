package autotune

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/network"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
	"github.com/GentleKingson/ocserv-tuner/internal/transaction"
)

const hookSocket = "/run/ocserv-tuner/connect.sock"

// Connect is exec'd by the administrator's connect-script, after any access
// checks. It has no queue-writing path, even if run as root from a shell.
func Connect(ctx context.Context) error {
	if os.Getenv("REASON") != "connect" || os.Geteuid() != 0 {
		return errors.New("requires ocserv connect-script")
	}
	deadline := time.Now().Add(3 * time.Second)
	dialer := net.Dialer{Deadline: deadline}
	c, err := dialer.DialContext(ctx, "unixpacket", hookSocket)
	if err != nil {
		return err
	}
	defer c.Close()
	if err = c.SetDeadline(deadline); err != nil {
		return err
	}
	if _, err = fmt.Fprintf(c, "%d", deadline.UnixNano()); err != nil {
		return err
	}
	var reply [2]byte
	n, err := c.Read(reply[:])
	if err != nil {
		return err
	}
	if n != 1 || reply[0] != 1 {
		return errors.New("preparation declined")
	}
	return nil
}

// Read the actual waiting process's environment, not a device name supplied
// by a socket message. At this point ocserv's main process still owns the fd.
func pendingDevice(proc, peer, main, service string) (string, error) {
	invalid := errors.New("unverified ocserv connect-script")
	status, err := system.Read(filepath.Join(proc, peer, "status"))
	if err != nil || !strings.Contains(status, "\nPPid:\t"+main+"\n") {
		return "", invalid
	}
	env, err := system.Read(filepath.Join(proc, peer, "environ"))
	if err != nil {
		return "", err
	}
	var device, worker, reason string
	for field := range strings.SplitSeq(env, "\x00") {
		k, v, _ := strings.Cut(field, "=")
		switch k {
		case "DEVICE":
			device = v
		case "ID":
			worker = v
		case "REASON":
			reason = v
		}
	}
	id, err := strconv.ParseUint(worker, 10, 31)
	if err != nil || id == 0 || reason != "connect" || device == "" || len(device) > 15 || strings.ContainsAny(device, "/\r\n\t ") {
		return "", invalid
	}
	ns, err := os.Readlink(filepath.Join(proc, "self/ns/net"))
	if err != nil {
		return "", err
	}
	group, err := system.Read(filepath.Join(proc, main, "cgroup"))
	if err != nil || !strings.HasPrefix(group, "0::/") || filepath.Base(group) != service {
		return "", invalid
	}
	for _, pid := range []string{peer, main, worker} {
		g, err := system.Read(filepath.Join(proc, pid, "cgroup"))
		n, nsErr := os.Readlink(filepath.Join(proc, pid, "ns/net"))
		if err != nil || nsErr != nil || n != ns || g != group {
			return "", invalid
		}
	}
	dir := filepath.Join(proc, main, "fdinfo")
	fds, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, fd := range fds {
		info, err := system.Read(filepath.Join(dir, fd.Name()))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if strings.Contains("\n"+info+"\n", "\niff:\t"+device+"\n") {
			return device, nil
		}
	}
	return "", invalid
}

func (e *engine) admit(ctx context.Context, c *net.UnixConn, service string, w *transaction.AutoWriter) error {
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	var buf [32]byte
	n, err := c.Read(buf[:])
	if err != nil {
		return err
	}
	end, err := strconv.ParseInt(string(buf[:n]), 10, 64)
	remaining := time.Until(time.Unix(0, end))
	if err != nil || remaining < time.Second || remaining > 3*time.Second {
		return errors.New("expired admission")
	}
	ctx, cancel := context.WithTimeout(ctx, remaining-500*time.Millisecond)
	defer cancel()
	peer, err := hookPeer(c)
	if err != nil {
		return err
	}
	pid, err := system.Exec(ctx, "systemctl", "show", "-p", "MainPID", "--value", "--", service)
	if err != nil {
		return err
	}
	device, err := pendingDevice("/proc", peer, strings.TrimSpace(string(pid)), service)
	if err != nil {
		return err
	}
	if _, err = os.Stat("/sys/module/sch_cake"); err != nil {
		return err
	}
	index, identity, err := network.TunnelLink(device)
	if err != nil {
		return err
	}
	t := transaction.AutoTarget{Index: index, Identity: identity, Unlimited: true}
	prepared, err := w.Prepared()
	if err != nil {
		return err
	}
	e.prepared = prepared
	if prepared[device] != t {
		queues, links, _, _, err := readNetwork(ctx)
		if err != nil {
			return err
		}
		required, err := queueBudget(prepared, device, t, links, queues)
		if err != nil {
			return err
		}
		h, err := system.HostResources(ctx, "/")
		if err != nil {
			return err
		}
		if err = e.checkAdmission(time.Now(), h, required); err != nil {
			return err
		}
	}
	if err = w.Prepare(ctx, t, device); err != nil {
		return err
	}
	e.prepared[device] = t
	_, err = c.Write([]byte{1})
	return err
}
