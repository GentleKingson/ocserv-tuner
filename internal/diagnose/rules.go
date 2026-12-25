package diagnose

type rule struct{ layer, impact, exclude, action, verify string }

var rules = map[string]rule{
	"CLI-001": {"client", "vpn_bypass", "split_policy", "inspect_route", "check_source"},
	"NET-001": {"path", "large_packet_loss", "dns_or_target", "probe_mtu", "repeat_sizes"},
	"DNS-001": {"business", "dns_failure", "target_failure", "inspect_dns", "compare_ip"},
	"QDS-001": {"queue", "loaded_latency", "upstream_queue", "inspect_qdisc", "repeat_load"},
	"OCS-001": {"ocserv", "dtls_unavailable", "client_policy", "inspect_udp", "check_new_session"},
	"CFG-001": {"ocserv", "config_conflict", "different_instance", "select_instance", "check_process"},
	"CFG-002": {"ocserv", "mtu_requires_dpd", "scope_override", "inspect_dpd", "check_config"},
	"VPS-001": {"host", "cpu_contention", "short_spike", "inspect_steal", "repeat_window"},
	"CPU-001": {"host", "worker_saturation", "short_spike", "inspect_worker", "repeat_load"},
	"NIC-001": {"queue", "receive_drops", "other_traffic", "inspect_softirq", "repeat_window"},
	"CT-001":  {"transport", "conntrack_pressure", "short_spike", "inspect_conntrack", "repeat_window"},
	"TCP-001": {"transport", "retransmissions", "other_traffic", "inspect_tcp", "repeat_window"},
	"UDP-001": {"transport", "socket_drops", "worker_saturation", "inspect_buffer", "repeat_load"},
}
