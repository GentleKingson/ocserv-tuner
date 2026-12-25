package system

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"
)

func observePath(ctx context.Context, p *Path) {
	if p.Source == "127.0.0.1" || p.Source == "::1" {
		return
	}
	b, e := Exec(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "$i="+strconv.Itoa(p.Index)+"; $a=Get-NetAdapter -InterfaceIndex $i; $s=$a|Get-NetAdapterStatistics; @{rx_bytes=$s.ReceivedBytes;tx_bytes=$s.SentBytes;dns_servers=@((Get-DnsClientServerAddress -InterfaceIndex $i).ServerAddresses).Count}|ConvertTo-Json -Compress")
	var m map[string]*uint64
	if e == nil && json.Unmarshal(b, &m) == nil {
		for k, v := range m {
			if v != nil {
				p.Metrics[k] = Valid("NetAdapter", *v)
			}
		}
	}
}
func Exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second
	r, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	b, err := io.ReadAll(io.LimitReader(r, (4<<20)+1))
	if err != nil || len(b) > 4<<20 {
		cancel()
		cmd.Wait()
		return nil, fmt.Errorf("invalid command output")
	}
	return b, cmd.Wait()
}
