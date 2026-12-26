package report

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"

	"github.com/GentleKingson/ocserv-tuner/internal/diagnose"
	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

type Result struct {
	Snapshot system.Snapshot    `json:"snapshot"`
	Findings []diagnose.Finding `json:"findings"`
	Grades   map[string]string  `json:"grades"`
	Missing  []string           `json:"missing"`
	Chinese  bool               `json:"-"`
	Quiet    bool               `json:"-"`
	Verbose  bool               `json:"-"`
}

// Shared reports keep aggregate evidence only. File names, paths, labels,
// third-party diagnostics and arbitrary keys can contain personal data.
func Share(r Result) Result {
	s := r.Snapshot
	r.Snapshot = system.Snapshot{Schema: s.Schema, Start: s.Start, End: s.End, Host: system.HostInfo{Arch: s.Host.Arch}}
	r.Findings = append([]diagnose.Finding{}, r.Findings...)
	for n := range r.Findings {
		r.Findings[n].Scope = "redacted"
	}
	r.Missing = nil
	for _, v := range s.Capabilities {
		if v.Status != "valid" {
			r.Missing = append(r.Missing, v.Status)
		}
	}
	sort.Strings(r.Missing)
	return r
}

var advice = map[string][2]string{
	"CLI-001": {"Traffic bypasses the VPN. Verify source and route.", "流量绕过 VPN。核对源地址和路由。"},
	"NET-001": {"Large packets fail. Repeat path MTU tests.", "大包传输失败。复测路径 MTU。"},
	"DNS-001": {"DNS fails. Compare IP and domain access.", "DNS 异常。对比 IP 与域名访问。"},
	"QDS-001": {"Loaded latency rises. Check the egress queue.", "满载延迟上升。检查出口队列。"},
	"OCS-001": {"DTLS unavailable. Check UDP and client policy.", "DTLS 未使用。检查 UDP 和客户端策略。"},
	"CFG-001": {"Several config paths. Check the running process.", "存在多个配置路径。核对运行进程。"},
	"CFG-002": {"MTU discovery requires DPD. Check both settings.", "MTU 探测依赖 DPD。请核对两项配置。"},
	"VPS-001": {"CPU steal is high. Repeat in another window.", "CPU Steal 偏高。换时段复测。"},
	"CPU-001": {"Worker near saturation. Check single-core load.", "Worker 接近饱和。检查单核负载。"},
	"NIC-001": {"Receive drops. Check network softirqs.", "接收队列丢包。检查网络软中断。"},
	"CT-001":  {"Connection table near capacity. Check growth.", "连接跟踪表接近上限。检查增长速度。"},
	"TCP-001": {"Host retransmissions. Check per-socket statistics.", "主机 TCP 重传偏高。检查各 Socket。"},
	"UDP-001": {"Socket drops. Check buffers and worker load.", "UDP Socket 丢包。检查缓冲区与 Worker 负载。"},
}

func Render(w io.Writer, e Envelope, format string, redact bool) error {
	r, ok := e.Data.(Result)
	if !ok {
		return fmt.Errorf("invalid diagnostic payload")
	}
	if redact {
		r = Share(r)
		e.Data = r
	}
	if format == "json" {
		return Write(w, e)
	}
	lang := 0
	if r.Chinese {
		lang = 1
	}
	tr := func(en, zh string) string { return [2]string{en, zh}[lang] }
	var b strings.Builder
	if format == "markdown" {
		b.WriteString("# ocserv-tuner\n\n    ")
	}
	line := func(v ...any) {
		text := strings.Map(func(c rune) rune {
			if unicode.IsControl(c) {
				return ' '
			}
			return c
		}, fmt.Sprintln(v...))
		b.WriteString(strings.TrimSpace(text))
		b.WriteByte('\n')
		if format == "markdown" {
			b.WriteString("    ")
		}
	}
	s := r.Snapshot
	if !r.Quiet {
		line(tr("System", "系统"), s.Host.OS, s.Host.Kernel, s.Host.Arch)
		if s.Host.Headroom.Status == "valid" {
			line(tr("Available MiB", "可用 MiB"), s.Host.Headroom.Value>>20)
		}
		if len(s.Instances) == 0 && !redact {
			line(tr("No ocserv instance detected", "未发现 ocserv 实例"))
		}
		for _, i := range s.Instances {
			unknown := tr("unknown", "未知")
			state := tr("inactive", "未运行")
			if i.Active {
				state = tr("active", "运行中")
			}
			connections := unknown
			if i.Connections != nil {
				connections = fmt.Sprint(len(i.Connections))
			}
			line("ocserv", i.Service, state, tr("connections", "连接"), connections)
			version := func(v string) string {
				if v == "" || v == "unknown" {
					return unknown
				}
				return v
			}
			line(tr("Package / running", "安装 / 运行"), version(i.Installed), "/", version(i.Running))
			if r.Verbose {
				line(i.Config)
			}
		}
		for _, iface := range s.Interfaces {
			line(iface.Name, "MTU", iface.MTU, iface.Qdisc)
		}
		for _, dim := range []string{"host", "queue", "transport", "ocserv", "client", "path", "business"} {
			if grade, ok := r.Grades[dim]; ok {
				line(dim, grade)
			}
		}
	}
	if e.Command == "diagnose" {
		line(tr("Findings", "发现问题"), len(r.Findings))
		for _, f := range r.Findings {
			line(f.ID, f.Severity, f.Confidence, f.Scope)
			line(advice[f.ID][lang])
			if r.Verbose {
				line(strings.Join(f.Evidence, ", "))
			}
		}
	}
	for _, warning := range e.Warnings {
		line(tr("Warning", "警告"), warning)
	}
	if len(r.Missing) > 0 {
		line(tr("Missing observations", "缺少观测"), strings.Join(r.Missing, ", "))
		line(tr("Check tools and permissions. Verify paths from the client.", "核对工具和权限。路径需客户端验证。"))
	}
	_, err := io.WriteString(w, strings.TrimSpace(b.String())+"\n")
	return err
}
