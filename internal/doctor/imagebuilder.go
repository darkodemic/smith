package doctor

import (
	"context"
	"path/filepath"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/setup"
)

// BuilderDaemon describes the operator's own rootless Docker daemon, the one
// smith-imagebuild builds the runtime image in and `smith image import
// --from-docker` reads it from (ADR-0017 D5). The runtime account's daemon
// never builds: its egress is limited to the proxy and its environment
// carries no proxy token.
type BuilderDaemon struct {
	// Account is the operator's account name, UID its numeric ID.
	Account string
	UID     int
	// Endpoint is the socket the daemon is expected at.
	Endpoint string
	// ServerVersion is what the daemon reported when it answered.
	ServerVersion string
}

// imageBuilder reports whether the operator has the rootless daemon image
// builds need. A missing daemon is a WARN, never a FAIL: sandboxes run
// without it, only building a new image does not.
func (r *runner) imageBuilder(ctx context.Context) {
	if r.in.ImageBuilder == nil {
		return
	}
	const id, title = "image-builder", "Image builder daemon"
	d, err := r.in.ImageBuilder(ctx)
	if err == nil {
		r.add(id, title, StatusPass, "rootless daemon of "+d.Account+" at "+d.Endpoint+" answers (engine "+d.ServerVersion+"); smith-imagebuild builds there and `smith image import REF --from-docker "+d.Endpoint+"` moves the image to the runtime account", "")
		return
	}
	who := d.Account
	if who == "" {
		who = "the operator"
	}
	switch ops.CategoryOf(err) {
	case ops.CategoryPrecondition:
		family := setup.PathsFor(r.in.Facts.Family)
		r.add(id, title, StatusWarn, "no rootless Docker daemon of "+who+" at "+d.Endpoint+"; running sandboxes do not need it, but building the runtime image does",
			"as "+who+", not as root: "+filepath.Join(family.RootlessBin, "dockerd-rootless-setuptool.sh")+" install, then systemctl --user enable --now docker.service; build with smith-imagebuild and move the image with smith image import REF --from-docker "+d.Endpoint)
	default:
		r.add(id, title, StatusWarn, "the image builder daemon of "+who+" is not usable: "+err.Error(),
			"the builder must be the operator's own rootless daemon; a rootful daemon or another account's socket is refused (ADR-0017 D5)")
	}
}
