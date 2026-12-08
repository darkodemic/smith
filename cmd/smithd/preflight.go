package main

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/securedir"
)

// egressTokenDirMode is the mode of the token directory: the runtime account
// writes it, the proxy's group reads it, and the setgid bit gives every
// token file the proxy's group without smithd being a member of it.
const egressTokenDirMode = 0o2750

// runPreflight is what smithd.service runs as root before the daemon starts
// (ExecStartPre with the "+" prefix). It does the two things the daemon's
// own account cannot: hand the egress token directory to the proxy's group,
// and refuse the start while the smith_egress table, the egress boundary
// of ADR-0002, is not loaded.
//
// The directory lives under /run/smith, which systemd gives to the
// runtime account. That account must never be able to redirect root's
// work there, so the directory is created and chowned through securedir,
// on file descriptors, never through a path that could be a link.
func runPreflight(cfg *config.Config, logger *slog.Logger) error {
	runtimeDir := filepath.Dir(control.SocketPath(cfg.Runtime.ControlEndpoint))
	tokenDir := sandbox.EgressTokenDir(runtimeDir)
	uid, err := lookupUID(cfg.Runtime.Account)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "runtime account "+cfg.Runtime.Account+" is not known to this host").
			WithRemediation("run `sudo smith install --apply`; the accounts step creates it")
	}
	gid, err := lookupGID(cfg.Egress.ProxyAccount)
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "egress group "+cfg.Egress.ProxyAccount+" is not known to this host").
			WithRemediation("run `sudo smith install --apply`; the accounts step creates it")
	}
	created, err := securedir.EnsureDir(tokenDir, egressTokenDirMode, uid, gid)
	if err != nil {
		if errors.Is(err, securedir.ErrSymlink) {
			return ops.Wrap(ops.CategoryPolicy, err, tokenDir+" is a symbolic link; refusing to hand its target to another account").
				WithRemediation("remove the link from " + runtimeDir + " and start smithd again")
		}
		return ops.Wrap(ops.CategoryBackend, err, "egress token directory "+tokenDir+" could not be prepared")
	}
	logger.Info("egress token directory ready", "path", tokenDir, "created", created, "owner", cfg.Runtime.Account, "group", cfg.Egress.ProxyAccount)
	if !cfg.Egress.SandboxProxy {
		// A development daemon without the proxy and the table; nothing
		// to enforce, nothing to check.
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nft", "list", "table", "inet", "smith_egress").CombinedOutput()
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "the smith_egress nftables table is not loaded: "+string(out)).
			WithRemediation("`systemctl restart smith-nft.service` loads it; if that fails, `nft -c -f /etc/smith/nft/smith.nft` shows why")
	}
	logger.Info("smith_egress table is loaded")
	return nil
}

func lookupUID(name string) (int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Uid)
}

func lookupGID(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}
