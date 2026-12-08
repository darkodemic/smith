// Command renderunits writes the static systemd units for the package build
// (ADR-0017 D1). It is a build tool, not an operator command: `task units`
// runs it with the package -ldflags so that the rendered ExecStart lines name
// the package's binary directory, and the package recipe ships the output
// from dist/units/ into /usr/lib/systemd/system. It lives under internal/ on
// purpose: Taskfile.yml builds every cmd/* into bin/, and this must not
// become a shipped binary.
//
// The host drop-ins are not rendered here: they carry values only the host
// knows (the runtime uid, the proxy port) and are written by `smith install
// --apply` on that host.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("renderunits", flag.ContinueOnError)
	out := fs.String("out", "dist/units", "directory to write the static unit files into")
	anyMode := fs.Bool("any-mode", false, "render even in a tarball build (the output then names the tarball paths and is not what a package ships)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := paths.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "renderunits:", err)
		return 1
	}
	if !paths.Package() && !*anyMode {
		fmt.Fprintf(os.Stderr, "renderunits: this is a %s build; the package units must be rendered with the package -ldflags (task units), or pass -any-mode to render them anyway\n", paths.Mode)
		return 1
	}
	units, err := setup.RenderStaticUnits()
	if err != nil {
		fmt.Fprintln(os.Stderr, "renderunits:", err)
		return 1
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "renderunits:", err)
		return 1
	}
	names := make([]string, 0, len(units))
	for name := range units {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		target := filepath.Join(*out, name)
		if err := os.WriteFile(target, []byte(units[name]), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "renderunits:", err)
			return 1
		}
		fmt.Printf("%s (%s mode, Bindir=%s)\n", target, paths.Mode, paths.Bindir)
	}
	return 0
}
