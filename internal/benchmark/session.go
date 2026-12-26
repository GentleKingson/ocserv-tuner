package benchmark

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

const setupTimeout = 12 * time.Second

type credential struct {
	ID, Token, Pin string
	Cert           []byte
	Expires        time.Time
}
type TunnelProbe func(context.Context, netip.Addr) (TunnelPath, error)

type Session struct {
	tunnel     TunnelProbe
	extended   bool
	legacy     atomic.Bool
	exhausted  atomic.Bool
	device     string
	receipts   map[receipt]*traffic
	snapshot   func() system.Path
	active     map[string]int
	fanout     map[string]int
	udpSent    atomic.Uint64
	result     Summary
	Profile    Profile
	ctx        context.Context
	cancel     context.CancelFunc
	ln         net.Listener
	udp        *net.UDPConn
	control    net.Conn
	address    string
	config     *tls.Config
	cred       credential
	budget     *Budget
	mu         sync.Mutex
	key        string
	peer       netip.Addr
	udpPeer    netip.AddrPort
	challenge  string
	used       map[uint64]bool
	seq, pings atomic.Uint64
	wg         sync.WaitGroup
	closed     chan struct{}
	transfer   func(net.Conn, frame)
}

func (s *Session) Addr() string          { return s.address }
func (s *Session) Done() <-chan struct{} { return s.closed }
func (s *Session) Close()                { s.cancel(); <-s.closed }
func (s *Session) Credential() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cred.Token == "" || s.ctx.Err() != nil {
		return nil
	}
	b, _ := json.Marshal(s.cred)
	return b
}
func (s *Session) acceptUDP(addr netip.AddrPort, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctx.Err() == nil && s.key != "" && s.key == key && addr == s.udpPeer && addr.Addr().Unmap() == s.peer
}
func Listen(ctx context.Context, bind netip.Addr, p Profile) (*Session, error) {
	return ListenWithTunnel(ctx, bind, p, nil)
}

func ListenWithTunnel(ctx context.Context, bind netip.Addr, p Profile, probe TunnelProbe) (*Session, error) {
	if e := p.Validate(); e != nil {
		return nil, e
	}
	if !bind.IsValid() || bind.IsUnspecified() || bind.IsMulticast() || p.Path == "B" && !bind.IsPrivate() && !bind.IsLoopback() {
		return nil, fmt.Errorf("explicit VPN bind address required")
	}
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return nil, e
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IPAddresses: []net.IP{net.IP(bind.AsSlice())}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, e := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if e != nil {
		return nil, e
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	l, e := tls.Listen("tcp", netip.AddrPortFrom(bind, 0).String(), cfg)
	if e != nil {
		return nil, e
	}
	udp, e := net.ListenUDP("udp", net.UDPAddrFromAddrPort(l.Addr().(*net.TCPAddr).AddrPort()))
	if e != nil {
		l.Close()
		return nil, e
	}
	child, cancel := context.WithCancel(ctx)
	s := &Session{Profile: p, ctx: child, cancel: cancel, ln: l, udp: udp, address: l.Addr().String(), cred: credential{rand.Text(), rand.Text(), fmt.Sprintf("%x", sha256.Sum256(der)), der, now.Add(5 * time.Minute)}, budget: NewBudget(p.Bytes), used: map[uint64]bool{}, closed: make(chan struct{})}
	s.tunnel = probe
	s.snapshot = system.ResourceSnapshot
	s.transfer = s.handle
	s.wg.Go(s.serveUDP)
	s.wg.Go(s.serve)
	go func() {
		timer := time.AfterFunc(5*time.Minute, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.key == "" {
				cancel()
			}
		})
		defer timer.Stop()
		<-child.Done()
		l.Close()
		udp.Close()
		s.wg.Wait()
		close(s.closed)
	}()
	return s, nil
}
func (s *Session) serve() {
	slots := make(chan struct{}, 20)
	for {
		c, e := s.ln.Accept()
		if e != nil {
			s.cancel()
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		s.wg.Go(func() {
			defer func() { <-slots }()
			defer c.Close()
			stop := context.AfterFunc(s.ctx, func() { c.Close() })
			defer stop()
			c.SetDeadline(time.Now().Add(setupTimeout))
			f, e := readFrame(c)
			if e != nil || f.ID != s.cred.ID {
				return
			}
			peer := c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
			s.mu.Lock()
			if f.Kind == "pair" && s.key == "" && time.Now().Before(s.cred.Expires) && f.Token == s.cred.Token {
				s.cred.Token = ""
				s.key = rand.Text()
				s.peer = peer
				s.challenge = rand.Text()
				s.budget.until = time.Now().Add(s.Profile.Duration)
				// Ready previously left Seq zero. Advertise extended summary
				// support without adding fields to strict v1 frames.
				reply := frame{Kind: "ready", Seq: 1, ID: f.ID, Token: s.key, Profile: s.Profile}
				s.mu.Unlock()
				defer s.cancel()
				timer := time.AfterFunc(s.Profile.Duration, s.cancel)
				defer timer.Stop()
				c.SetDeadline(s.budget.until)
				var start system.Path
				var tunnel TunnelPath
				collected := time.Now().UTC()
				if s.tunnel != nil {
					var err error
					tunnel, err = s.tunnel(s.ctx, peer)
					if err != nil {
						return
					}
				}
				if runtime.GOOS == "linux" {
					var err error
					start, err = system.Route(s.ctx, peer)
					if err != nil {
						return
					}
				}
				if cutoff, ok := s.ctx.Deadline(); ok && cutoff.Before(s.budget.until) {
					reply.Remaining = time.Until(cutoff)
					if reply.Remaining <= 0 {
						return
					}
				}
				if writeFrame(c, reply) != nil {
					return
				}
				for seq := uint64(1); ; seq++ {
					msg, e := readFrame(c)
					if e == nil && msg.ID == f.ID && msg.Seq == seq && msg.Kind == "budget" && s.Profile.Sustained {
						s.exhausted.Store(true)
						return
					}
					if e == nil && msg.ID == f.ID && msg.Seq == seq && msg.Kind == "finish" && msg.Bytes > 0 && msg.Bytes <= 256<<10 {
						raw := make([]byte, msg.Bytes)
						var summary Summary
						if _, e = io.ReadFull(c, raw); e != nil || strict(raw, &summary) != nil || !summary.Complete || len(summary.Samples) == 0 || len(summary.Samples) > 64 {
							return
						}
						if !s.validateSummary(summary) {
							return
						}
						result := Summarize(summary.Samples)
						if runtime.GOOS == "linux" {
							end, err := system.Route(s.ctx, peer)
							if err != nil || !start.SameRoute(end) {
								return
							}
							result.Server = resourceDelta(start, end)
						}
						if s.tunnel != nil {
							end, err := s.tunnel(s.ctx, peer)
							if err != nil || end != tunnel {
								return
							}
							tunnel.Collected = collected
							result.Tunnel = &tunnel
						}
						s.result = result
						writeFrame(c, frame{Kind: "done"})
						return
					}
					if e != nil || msg.ID != f.ID || msg.Seq != seq || msg.Kind != "ping" {
						return
					}
					if writeFrame(c, msg) != nil {
						return
					}
				}
			}
			ok := s.key != "" && f.Token == s.key && s.peer == peer && f.Seq > 0 && f.Seq <= 4096 && !s.used[f.Seq] && s.transfer != nil
			if ok {
				s.used[f.Seq] = true
			}
			fn := s.transfer
			s.mu.Unlock()
			if ok {
				c.SetDeadline(s.budget.until)
				fn(c, f)
			}
		})
	}
}
func dialTLS(ctx context.Context, addr, device string, cfg *tls.Config) (net.Conn, error) {
	ap, e := netip.ParseAddrPort(addr)
	if e != nil {
		return nil, e
	}
	p, e := system.TransportRoute(ctx, "tcp", ap)
	if e != nil {
		return nil, e
	}
	child, cancel := context.WithTimeout(ctx, setupTimeout)
	defer cancel()
	c, e := p.Dial(child, "tcp", addr, device)
	if e != nil {
		return nil, e
	}
	conn := tls.Client(c, cfg)
	if e = conn.HandshakeContext(child); e != nil {
		c.Close()
		return nil, e
	}
	return conn, nil
}
func Pair(ctx context.Context, addr string, raw []byte) (*Session, error) {
	return PairOn(ctx, addr, raw, "")
}
func PairOn(ctx context.Context, addr string, raw []byte, device string) (*Session, error) {
	var cr credential
	ap, e := netip.ParseAddrPort(addr)
	if e != nil || len(raw) > 8192 || strict(raw, &cr) != nil || cr.ID == "" || cr.Token == "" || !time.Now().Before(cr.Expires) || fmt.Sprintf("%x", sha256.Sum256(cr.Cert)) != cr.Pin {
		return nil, errors.New("invalid pairing credential")
	}
	cert, e := x509.ParseCertificate(cr.Cert)
	if e != nil {
		return nil, errFrame
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	cfg := &tls.Config{RootCAs: roots, ServerName: ap.Addr().String(), MinVersion: tls.VersionTLS13}
	conn, e := dialTLS(ctx, addr, device, cfg)
	if e != nil {
		return nil, e
	}
	conn.SetDeadline(time.Now().Add(setupTimeout))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if e = writeFrame(conn, frame{Kind: "pair", ID: cr.ID, Token: cr.Token}); e != nil {
		conn.Close()
		return nil, e
	}
	f, e := readFrame(conn)
	if e != nil || f.Kind != "ready" || f.ID != cr.ID || f.Token == "" || f.Profile.Validate() != nil {
		conn.Close()
		return nil, errors.New("pairing rejected")
	}
	duration := f.Profile.Duration
	if f.Remaining > 0 {
		duration = min(duration, f.Remaining)
	}
	child, cancel := context.WithTimeout(ctx, duration)
	deadline, _ := child.Deadline()
	conn.SetDeadline(deadline)
	s := &Session{ctx: child, cancel: cancel, device: device, address: addr, control: conn, config: cfg, key: f.Token, cred: credential{ID: f.ID}, Profile: f.Profile, budget: NewBudget(f.Profile.Bytes), closed: make(chan struct{})}
	s.extended = f.Seq == 1
	s.budget.until = deadline
	go func() { <-child.Done(); conn.Close(); close(s.closed) }()
	return s, nil
}
