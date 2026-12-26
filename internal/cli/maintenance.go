package cli

import (
	"context"
	"fmt"
	"github.com/GentleKingson/ocserv-tuner/internal/installer"
)

func maintenance(ctx context.Context, cmd string, o packageOptions) (any, error) {
	if cmd == "update" {
		if o.offline {
			return nil, fmt.Errorf("update requires network access")
		}
		return installer.Update(ctx, o.version, o.check || o.dry || !o.yes)
	}
	if o.retain || !o.yes || o.dry {
		return "Retain ocserv, accounts, history and executable for recovery", nil
	}
	return "Retain ocserv, accounts and history", installer.UninstallWithRestart(ctx, o.restore, o.allow)
}
