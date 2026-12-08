package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/remote"
	"github.com/darkodemic/smith/internal/transfer"
)

// File transfer into and out of a running interactive sandbox (ADR-0016 F1).
// The bytes go over SFTP through the same managed ssh_config, alias, relay
// and pinned host key that `smith ssh` uses; the daemon only learns the
// metadata of a finished transfer. Every path rule is enforced here, before
// a connection is opened, because the sandbox side is not trusted to refuse
// anything (S14).

// Transport names for --via. Only ssh exists in F1; control is the F2
// transport for stopped sandboxes and is refused with a clear message.
const (
	viaSSH     = "ssh"
	viaControl = "control"
)

// defaultMaxBytes caps a download unless --max-bytes says otherwise.
const defaultMaxBytes = "2GiB"

// transferTimeout bounds the control calls around a transfer; the sftp
// process itself runs until it finishes or the operator interrupts it.
const transferTimeout = time.Minute

// sftpLimits are the guards the sftp child runs under during a download.
type sftpLimits struct {
	// MaxBytes caps every file sftp may write (RLIMIT_FSIZE, inherited by
	// the child) and the total size under WatchDir, which a monitor polls
	// while sftp runs. Zero disables both.
	MaxBytes int64
	WatchDir string
	// OnLine, when set, receives every line sftp prints as it arrives: in
	// batch mode that is the echo of each command before it runs, which is
	// how a long batch reports its progress.
	OnLine func(line string)
}

// sftpRunner runs one batch script against an alias and returns what sftp
// printed. Tests replace it; the real one is runSFTPProcess.
type sftpRunner func(ctx context.Context, argv []string, batch string, lim sftpLimits) (stdout, stderr []byte, err error)

// errSizeCap reports that a download was stopped at --max-bytes.
var errSizeCap = errors.New("download stopped at --max-bytes")

// transferFlags are the options put and get share.
type transferFlags struct {
	export    exportFlags
	via       string
	force     bool
	recursive bool
}

func (f *transferFlags) bind(cmd *cobra.Command) {
	f.export.bind(cmd, true)
	cmd.Flags().StringVar(&f.via, "via", viaSSH, "transport: ssh (SFTP through the sandbox alias) or control (not implemented in F1)")
	cmd.Flags().BoolVar(&f.force, "force", false, "overwrite an existing file, or merge into an existing directory, at the target")
	cmd.Flags().BoolVar(&f.recursive, "recursive", false, "allow directories and copy them with their contents")
}

// checkVia refuses everything but ssh in this phase.
func checkVia(via string) error {
	switch via {
	case viaSSH:
		return nil
	case viaControl:
		return ops.New(ops.CategoryInvalidInput, "--via control is not implemented in F1").
			WithRemediation("the control-channel transport for stopped sandboxes comes with ADR-0016 F2; use --via ssh against a running interactive sandbox")
	default:
		return ops.New(ops.CategoryInvalidInput, "--via must be ssh or control")
	}
}

// transferReport is what a finished transfer prints.
type transferReport struct {
	Sandbox   string         `json:"sandbox"`
	Direction string         `json:"direction"`
	Transport string         `json:"transport"`
	Items     []transferItem `json:"items"`
	// Skipped lists local entries a put left out because they are neither
	// regular files nor directories (sftp would skip them too).
	Skipped []string `json:"skipped,omitempty"`
	// Removed lists what the post-download check deleted from a get: links
	// and special files the transport never creates.
	Removed []string `json:"removed,omitempty"`
	// Warnings are what the operator should look at before using what
	// came out: version-control files in a fetched tree, which git reads
	// and runs the first time it is used there.
	Warnings []string `json:"warnings,omitempty"`
	Recorded int      `json:"recorded"`
}

// vcsWarnings names the files of a fetched tree that version control reads
// and acts on (a .git/config runs its hooks and helpers, .gitattributes its
// filters, .hg and .svn their own). The tree is what the operator named,
// so it is kept; the warning says what to look at before running git in it.
func vcsWarnings(remote string, files []transfer.LocalFile) []string {
	var out []string
	for _, lf := range files {
		rel := lf.Rel
		if rel == "" {
			continue
		}
		flag := false
		for _, c := range strings.Split(rel, "/") {
			switch c {
			case ".git", ".hg", ".svn", ".bzr", ".gitattributes", ".gitmodules":
				flag = true
			}
		}
		if flag {
			out = append(out, path.Join(remote, rel))
		}
	}
	if len(out) == 0 {
		return nil
	}
	if len(out) > 5 {
		out = append(out[:5], fmt.Sprintf("and %d more", len(out)-5))
	}
	return []string{"the downloaded tree holds version-control files that git reads and runs when used there; review them first: " + strings.Join(out, ", ")}
}

// transferItem is one file that was moved.
type transferItem struct {
	LocalPath  string `json:"local_path"`
	RemotePath string `json:"remote_path"`
	Bytes      int64  `json:"bytes"`
	SHA256     string `json:"sha256"`
}

func (a *app) putCommand() *cobra.Command {
	var f transferFlags
	var dest, mode string
	cmd := &cobra.Command{
		Use:   "put NAME|N LOCAL... --dest PATH",
		Short: "Copy local files into a running sandbox over SFTP through the pinned SSH alias",
		Long: "Uploads the LOCAL files (directories with --recursive) to --dest inside the sandbox as the dev user, through the same managed ssh_config, relay and pinned host key as `smith ssh`.\n" +
			"A relative --dest is taken under /workspace; an absolute one must lie under /workspace or /home/dev. With one LOCAL, --dest names the target itself (a file lands inside --dest when that already is a directory); with several LOCALs or a trailing slash, --dest is the directory they go into.\n" +
			"Files land with mode 0600 (or --mode), directories with 0700; nothing is executed, extracted or chmod +x'ed. An existing file at the target is overwritten only with --force. The daemon records only metadata (size, SHA-256), shown by `smith inspect`.",
		Args: minimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := a.sandboxArg(args[0])
			if err != nil {
				return err
			}
			return a.runPut(cmd.Context(), name, args[1:], dest, mode, f)
		},
	}
	f.bind(cmd)
	cmd.Flags().StringVar(&dest, "dest", "", "target path in the sandbox: relative to /workspace, or absolute under /workspace or /home/dev (required)")
	cmd.Flags().StringVar(&mode, "mode", "", "octal permission bits for the uploaded files (default 0600; directories always get 0700)")
	return cmd
}

func (a *app) getCommand() *cobra.Command {
	var f transferFlags
	var out, maxBytes string
	cmd := &cobra.Command{
		Use:   "get NAME|N PATH... --out LOCALDIR",
		Short: "Copy files out of a running sandbox over SFTP into a local directory",
		Long: "Downloads the sandbox PATHs (directories with --recursive) into --out, which is created with mode 0700 when missing. A relative PATH is taken under /workspace; an absolute one must lie under /workspace or /home/dev.\n" +
			"What comes out is untrusted input: symbolic links are never followed or kept, nothing is extracted, files are written 0600 and directories 0700, the total is capped by --max-bytes, and an existing local path is replaced or merged only with --force.\n" +
			"The daemon records only metadata (size, SHA-256), shown by `smith inspect`.",
		Args: minimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := a.sandboxArg(args[0])
			if err != nil {
				return err
			}
			return a.runGet(cmd.Context(), name, args[1:], out, maxBytes, f)
		},
	}
	f.bind(cmd)
	cmd.Flags().StringVar(&out, "out", "", "local directory to download into (required; created 0700 when missing)")
	cmd.Flags().StringVar(&maxBytes, "max-bytes", defaultMaxBytes, "refuse downloads whose total exceeds this size, e.g. 500MiB")
	return cmd
}

// transferTarget refreshes the managed ssh_config exactly like `smith ssh`
// and returns it with the alias of the sandbox. The preconditions come from
// the shared path: the sandbox exists, has an SSH endpoint (interactive
// profile), its runtime is running and access is READY. The messages are
// adjusted for what a transfer can and cannot do in this phase.
func (a *app) transferTarget(ctx context.Context, name string, f exportFlags) (*syncResult, string, error) {
	if err := checkIdentity(f.identity); err != nil {
		return nil, "", err
	}
	res, _, err := a.sandboxTarget(ctx, name, f)
	if err != nil {
		if e, ok := ops.As(err); ok {
			switch {
			case e.Category == ops.CategoryPrecondition:
				e.Remediation += "; stopped sandboxes are supported in a later phase (ADR-0016 F2)"
			case e.Category == ops.CategoryNotFound && strings.Contains(e.Message, "no SSH access descriptor"):
				e.Message = "sandbox " + name + " has no SSH endpoint; file transfer needs a running container-interactive sandbox"
			}
		}
		return nil, "", err
	}
	return res, remote.SandboxAlias(f.aliasPrefix, name), nil
}

// preflight lists the given remote directories in one sftp session and
// returns the parsed listings keyed by directory.
func (a *app) preflight(ctx context.Context, name string, argv []string, dirs []string) (map[string]transfer.Listing, error) {
	var script transfer.Script
	for _, d := range transfer.SortedUnique(dirs) {
		if err := script.Ls(d); err != nil {
			return nil, err
		}
	}
	stdout, stderr, err := a.sftp(ctx, argv, script.String(), sftpLimits{})
	if err != nil {
		return nil, ops.Coerce(err).WithRemediation("the sandbox did not answer over SFTP before anything was transferred (" + tail(string(stderr), 3) + "); check that `smith ssh " + name + "` works")
	}
	return transfer.ParseListings(string(stdout)), nil
}

// finishTransfer prints the outcome and records the metadata with the
// daemon. A transfer that cannot be recorded is reported as an error even
// though the files moved: the record is the audit trail of what entered and
// left a sandbox outside git (ADR-0016).
func (a *app) finishTransfer(ctx context.Context, report *transferReport) error {
	recErr := a.recordTransfer(ctx, report)
	if !a.json {
		u := a.out()
		st := u.OutStyle()
		var total int64
		for _, it := range report.Items {
			total += it.Bytes
			meta := st.Dim(fmt.Sprintf("(%d bytes, sha256 %s)", it.Bytes, shortDigest(it.SHA256)))
			if report.Direction == controlapi.TransferDirectionPut {
				fmt.Fprintf(a.stdout, "put %s -> %s %s\n", redact.Line(it.LocalPath), redact.Line(it.RemotePath), meta)
			} else {
				fmt.Fprintf(a.stdout, "get %s -> %s %s\n", redact.Line(it.RemotePath), redact.Line(it.LocalPath), meta)
			}
		}
		for _, s := range report.Skipped {
			u.Note("skipped " + s + ": not a regular file or directory")
		}
		for _, r := range report.Removed {
			u.Note("removed " + r + ": not a regular file (links and special files never leave the sandbox)")
		}
		if recErr == nil {
			files := fmt.Sprintf("%d files", len(report.Items))
			if len(report.Items) == 1 {
				files = "1 file"
			}
			if report.Direction == controlapi.TransferDirectionPut {
				u.Step(ui.OK, fmt.Sprintf("uploaded %s to %s (%s, via %s)", files, report.Sandbox, ui.Bytes(total), report.Transport))
			} else {
				u.Step(ui.OK, fmt.Sprintf("downloaded %s from %s (%s, via %s)", files, report.Sandbox, ui.Bytes(total), report.Transport))
			}
		}
	}
	if recErr != nil {
		return ops.Coerce(recErr).WithRemediation(fmt.Sprintf("%d file(s) were transferred via %s but the daemon did not record them; check smithd and `smith inspect %s`", len(report.Items), report.Transport, report.Sandbox))
	}
	if a.json {
		return cliout.WriteJSON(a.stdout, "transfer", report)
	}
	return nil
}

// recordTransfer sends the metadata to the daemon in bounded batches.
func (a *app) recordTransfer(ctx context.Context, report *transferReport) error {
	if len(report.Items) == 0 {
		return nil
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return err
	}
	defer cl.close()
	for start := 0; start < len(report.Items); start += controlapi.MaxTransferItems {
		end := min(start+controlapi.MaxTransferItems, len(report.Items))
		params := controlapi.SandboxTransferRecordParams{Name: report.Sandbox, Direction: report.Direction, Transport: report.Transport}
		for _, it := range report.Items[start:end] {
			params.Items = append(params.Items, controlapi.SandboxTransferItem{RemotePath: it.RemotePath, LocalName: transfer.LocalName(it.LocalPath), Bytes: it.Bytes, SHA256: it.SHA256})
		}
		var res controlapi.SandboxTransferRecordResult
		if err := cl.call(ctx, controlapi.MethodSandboxTransferRecord, params, &res, nil, transferTimeout); err != nil {
			return err
		}
		report.Recorded += res.Recorded
	}
	return nil
}

// shortDigest keeps text output readable; --json carries the full digest.
func shortDigest(sum string) string {
	if len(sum) > 16 {
		return sum[:16] + "…"
	}
	return sum
}

// agentStateRoot is where the agent keeps its credentials and transcripts
// inside the sandbox (ADR-0010).
const agentStateRoot = "/home/dev/.smith"

// resolvedHint names a link's target for a remediation, or the link itself
// when it cannot be resolved.
func resolvedHint(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}
