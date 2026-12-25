package ocserv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/GentleKingson/ocserv-tuner/internal/system"
)

// ParseUsers projects only protocol evidence, never account names or raw occtl rows.
func ParseUsers(raw []byte) ([]system.Connection, error) {
	if len(raw) > 4<<20 {
		return nil, fmt.Errorf("occtl response too large")
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '{' {
		raw = append(append([]byte{'['}, raw...), ']')
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, fmt.Errorf("missing user list")
	}
	users := make([]system.Connection, 0, len(rows))
	for _, row := range rows {
		var id string
		protocol := "unknown"
		for k, v := range row {
			name := strings.ToLower(strings.ReplaceAll(k, "-", " "))
			switch name {
			case "id", "pid":
				id = strings.Trim(string(v), "\"")
			case "dtls cipher", "dtls ciphersuite", "dtls":
				var cipher string
				if json.Unmarshal(v, &cipher) != nil {
					continue
				}
				switch strings.ToLower(strings.TrimSpace(cipher)) {
				case "none", "(none)", "n/a", "no", "-":
					protocol = "tls"
				case "disabled":
					protocol = "disabled"
				case "failed":
					protocol = "failed"
				case "fallback":
					protocol = "fallback"
				case "", "unknown":
				default:
					protocol = "dtls"
				}
			}
		}
		pid, err := strconv.Atoi(id)
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("invalid occtl connection id")
		}
		users = append(users, system.Connection{PID: pid, Protocol: protocol, RSS: system.Missing[uint64]("VmRSS", nil)})
	}
	return users, nil
}
