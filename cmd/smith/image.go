package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/backend/docker/engine"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/vmimage"
)

// imageCommand groups image operations. The runtime account's daemon never
// pulls anything itself (ADR-0013): a full image is built on the operator's
// own daemon and moved over the control channel, and the refresh's newer
// components are fetched and verified by smithd through smith-egress
// (ADR-0027).
func (a *app) imageCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "image", Short: "Move built images into the runtime daemon and refresh their agent components"}
	cmd.AddCommand(a.imageImportCommand(), a.imageRefreshCommand(), a.imageStatusCommand())
	return cmd
}

func (a *app) imageRefreshCommand() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "refresh",
		Short: "Refresh Claude Code, Codex and Herdr in the runtime image from their official sources",
		Long: "smithd asks the official sources through smith-egress for the newest release each component's policy allows (the image lock's `refresh` block,\n" +
			"narrowed by image_refresh in the configuration), never below the lock's pin and never into another major version (ADR-0027).\n" +
			"A newer release is downloaded and verified: Claude Code by Anthropic's signed manifest, Codex by its sigstore bundle, Herdr by two matching checksums.\n" +
			"The refreshed image is one layer on the last full build, committed from a container that never starts (no build, no network); the configured image tag moves to it\n" +
			"only after a smoke test without network passes. New sandboxes get it; existing ones keep their image until `smith upgrade`.\n" +
			"After it answers, a successful refresh removes in the background the images earlier refreshes built that no tag names and no sandbox runs,\n" +
			"keeping the previous one; smithd's log names any it had to keep, and the next refresh or `smith gc --apply` tries those again.\n" +
			"With --check nothing is built; the verified files stay in smithd's cache for the next refresh.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			u := a.out()
			var res controlapi.ImageRefreshResult
			t := u.Begin("asking the official sources")
			err = cl.call(ctx, controlapi.MethodImageRefresh, controlapi.ImageRefreshParams{Check: check}, &res, func(p control.Progress) {
				t.Update(p.Message)
			}, 35*time.Minute)
			done := "checked " + strconv.Itoa(len(res.Components)) + " components"
			if res.Built {
				done = "refreshed " + res.Ref
			}
			_ = t.End(err, done)
			if err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "image-refresh", res)
			}
			a.printRefresh(res, check)
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "resolve and verify only; build nothing")
	return cmd
}

// printRefresh shows one row per component and, under the table, why a
// component is waiting, frozen or failed.
func (a *app) printRefresh(res controlapi.ImageRefreshResult, check bool) {
	u := a.out()
	st := u.OutStyle()
	rows := make([][]string, 0, len(res.Components))
	var notes []string
	changes := 0
	for _, c := range res.Components {
		target := "-"
		if c.Target != c.Current {
			target = c.Target
			changes++
		}
		current := c.Current
		if current == "" {
			// A full build made before the image carried the component.
			current = "-"
		}
		rows = append(rows, []string{c.Component, current, target, c.State})
		if c.Detail != "" {
			notes = append(notes, c.Component+": "+c.Detail)
		}
	}
	u.Gap()
	a.out().Table([]string{"COMPONENT", "IMAGE", "REFRESH TO", "STATE"}, rows, func(_, col int, cell string) string {
		switch {
		case col == 0:
			return st.Cyan(cell)
		case col == 3 && cell == "failed":
			return st.Red(cell)
		case col == 3 && cell == "newer":
			return st.Green(cell)
		}
		return cell
	})
	for _, n := range notes {
		u.Note(n)
	}
	switch {
	case changes == 0:
		u.Info(res.Ref + " already has the newest releases its policy allows")
	case check:
		u.Info(strconv.Itoa(changes) + " to refresh, verified and kept in smithd's cache; nothing was built (--check)")
	case res.Built:
		u.Info(res.Ref + " is now " + shortID(res.ImageID) + "; new sandboxes get it, existing ones keep their image until `smith upgrade`")
	}
	if t := res.Tools; t != nil {
		switch {
		case t.Error != "":
			u.Note("VM tools generation: " + t.Error)
		case t.Built:
			u.Info("VM tools generation " + t.Generation + " is now current (" + toolsVersions(t.Components) + "); VM sandboxes get it at their next start")
		default:
			u.Info("VM tools generation " + t.Generation + " already holds these releases")
		}
	}
}

// toolsVersions renders a tools generation's components in a stable order.
func toolsVersions(components map[string]string) string {
	names := make([]string, 0, len(components))
	for n := range components {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, n+" "+components[n])
	}
	return strings.Join(parts, ", ")
}

func (a *app) imageStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the image refresh: policy, versions, the last refresh and the next daily one",
		Long: "Asks smithd for the configured image, the full build under it, each component's pin, version and refresh policy (ADR-0027),\n" +
			"the last refresh and when the daily one runs next, and how many sandboxes still run an older image.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			st, err := core.ImageStatus(ctx, cl.Session, 0)
			if err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "image-status", st)
			}
			a.printImageStatus(st)
			return nil
		},
	}
}

// printImageStatus shows the image, the schedule and the last run as pairs,
// then one row per component.
func (a *app) printImageStatus(st controlapi.ImageRefreshStatus) {
	u := a.out()
	sty := u.OutStyle()
	when := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.Local().Format("2006-01-02 15:04")
	}
	image := st.Ref
	switch {
	case st.ImageError != "":
		image += " (" + st.ImageError + ")"
	case st.RefreshedAt != nil:
		image += " " + shortID(st.ImageID) + ", refreshed " + when(st.RefreshedAt) + " on the full build " + shortID(st.BaseID)
	default:
		image += " " + shortID(st.ImageID) + ", a full build"
	}
	if st.ImageID != "" {
		if st.AptSnapshot != "" {
			image += "; apt from the archive snapshot " + st.AptSnapshot
		} else {
			image += "; apt from the live archive (no snapshot)"
		}
	}
	daily := "off (image_refresh.enabled); `smith image refresh` still works"
	if st.Enabled {
		daily = "on, window " + st.Window + ", next " + when(st.NextRun)
	}
	last := "never"
	if st.LastAttempt != nil {
		last = when(st.LastAttempt) + " " + st.LastTrigger + ": " + st.LastResult
		if st.LastChanges != "" && st.LastResult == "built" {
			last += " (" + st.LastChanges + ")"
		}
	}
	u.Gap()
	kv := [][2]string{{"image", image}, {"daily refresh", daily}, {"last refresh", last}}
	switch {
	case st.Tools != nil:
		kv = append(kv, [2]string{"vm tools", st.Tools.Generation + " (" + toolsVersions(st.Tools.Components) + ")"})
	case st.ToolsError != "":
		kv = append(kv, [2]string{"vm tools", st.ToolsError})
	}
	a.out().KeyValues(kv)
	if st.LastError != "" {
		u.Note("last refresh: " + st.LastError)
	}
	if st.PolicyError != "" {
		u.Note(st.PolicyError)
	}
	rows := make([][]string, 0, len(st.Components))
	for _, c := range st.Components {
		policy := "pinned"
		if c.Follow {
			policy = "latest"
			if c.Channel != "" {
				policy = c.Channel + " channel"
			}
			if c.MinAge != "" {
				policy += ", min_age " + c.MinAge
			}
		}
		if c.Configured {
			policy += " (configured)"
		}
		rows = append(rows, []string{c.Component, c.Floor, orDashStr(c.Base), orDashStr(c.Current), policy})
	}
	u.Gap()
	a.out().Table([]string{"COMPONENT", "PIN", "FULL BUILD", "IMAGE", "POLICY"}, rows, func(_, col int, cell string) string {
		if col == 0 {
			return sty.Cyan(cell)
		}
		return cell
	})
	switch {
	case st.OlderSandboxes == 1:
		u.Info("1 sandbox runs an older image; `smith upgrade --all` moves it when it is idle")
	case st.OlderSandboxes > 1:
		u.Info(strconv.Itoa(st.OlderSandboxes) + " sandboxes run an older image; `smith upgrade --all` moves them when they are idle")
	}
}

// shortID shortens an image ID for a message.
func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func (a *app) imageImportCommand() *cobra.Command {
	var fromDocker, spoolDir string
	var vm bool
	cmd := &cobra.Command{
		Use:   "import (ARCHIVE | REF --from-docker ENDPOINT | DIR --vm)",
		Short: "Load a built image into the runtime account's Docker through the control channel",
		Long: "The runtime account has no network and no shell, so an image built elsewhere is streamed to smithd in chunks and loaded there.\n" +
			"ARCHIVE is a `docker save` tar. With --from-docker the image REF is read from a local rootless daemon (for example the one smith-imagebuild built into), spooled to a temporary file, and sent.\n" +
			"The size and SHA-256 are announced first and verified by the daemon before anything is loaded; the result names the loaded references and the digests they resolve to.\n" +
			"An image the daemon already holds (the same image ID) is not loaded again: smithd only moves its references, because loading it twice can leave Docker with a cycle of image parents.",
		Args: exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if vm && fromDocker != "" {
				return ops.New(ops.CategoryInvalidInput, "--vm and --from-docker exclude each other")
			}
			var src *os.File
			var cleanup func()
			var err error
			kind := ""
			if vm {
				kind = controlapi.ImageKindVM
				src, cleanup, err = a.vmImageSource(args[0], spoolDir)
			} else {
				src, cleanup, err = a.imageSource(ctx, args[0], fromDocker, spoolDir)
			}
			if err != nil {
				return err
			}
			defer cleanup()
			res, err := a.uploadImage(ctx, src, kind, nil)
			if err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "image-import", res)
			}
			refs := append([]string(nil), res.Refs...)
			sort.Strings(refs)
			rows := make([][]string, 0, len(refs))
			for _, r := range refs {
				d := res.Digests[r]
				if d == "" {
					d = "-"
				}
				rows = append(rows, []string{r, d})
			}
			u := a.out()
			st := u.OutStyle()
			u.Gap()
			a.out().Table([]string{"IMAGE", "DIGEST"}, rows, func(_, col int, cell string) string {
				if col == 0 {
					return st.Cyan(cell)
				}
				return st.Dim(cell)
			})
			if res.Tagged {
				fmt.Fprintf(a.stdout, "The runtime daemon already had this image (sha256 %s of the archive), so only the references moved to it. Sandboxes created with one of them now resolve on the runtime daemon.\n", res.SHA256[:12])
				return nil
			}
			fmt.Fprintf(a.stdout, "Loaded %s (sha256 %s). Sandboxes created with one of these references now resolve on the runtime daemon.\n", ui.Bytes(res.Bytes), res.SHA256[:12])
			return nil
		},
	}
	cmd.Flags().StringVar(&fromDocker, "from-docker", "", "read REF from this local Docker endpoint (unix:///run/user/<uid>/docker.sock) instead of an archive file")
	cmd.Flags().StringVar(&spoolDir, "spool-dir", "", "where --from-docker and --vm spool the archive before sending (default: the user cache directory; /tmp is often a RAM disk)")
	cmd.Flags().BoolVar(&vm, "vm", false, "DIR is a guest image directory of the VM backend (rootfs.qcow2, manifest.json, seed/ as smith-imagebuild vm wrote it); smithd stores it under its state directory instead of loading it into Docker (ADR-0037)")
	return cmd
}

// vmImageSource bundles a guest image directory into a spool file so that
// its size and checksum are known before the upload starts.
func (a *app) vmImageSource(dir, spoolDir string) (*os.File, func(), error) {
	if _, err := vmimage.ReadManifest(dir); err != nil {
		return nil, nil, ops.Coerce(err).WithRemediation("pass the directory smith-imagebuild vm wrote (--out), which holds " + vmimage.ManifestName + ", " + vmimage.RootfsName + " and " + vmimage.SeedDir + "/")
	}
	tmp, cleanup, err := spoolFile(spoolDir, "smith-vm-image-*.tar")
	if err != nil {
		return nil, nil, err
	}
	u := a.out()
	t := u.Begin("bundling " + dir)
	if err := vmimage.Bundle(dir, tmp); err != nil {
		cleanup()
		return nil, nil, t.End(err, "")
	}
	st, err := tmp.Stat()
	if err != nil {
		cleanup()
		return nil, nil, t.End(ops.Wrap(ops.CategoryInternal, err, "cannot stat the spool file"), "")
	}
	if _, err := tmp.Seek(0, 0); err != nil {
		cleanup()
		return nil, nil, t.End(ops.Wrap(ops.CategoryInternal, err, "cannot rewind the spool file"), "")
	}
	t.Done(fmt.Sprintf("bundled %s (%s)", dir, ui.Bytes(st.Size())))
	u.Detail("spooled to " + tmp.Name())
	return tmp, cleanup, nil
}

// spoolFile opens a temporary file in the spool directory (the user cache
// directory unless told otherwise, because /tmp is a RAM disk on many
// hosts) and returns it with its cleanup.
func spoolFile(spoolDir, pattern string) (*os.File, func(), error) {
	if spoolDir == "" {
		if cache, err := os.UserCacheDir(); err == nil {
			spoolDir = filepath.Join(cache, paths.DirName, "spool")
		} else {
			spoolDir = os.TempDir()
		}
	}
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		return nil, nil, ops.Wrap(ops.CategoryInternal, err, "cannot create the spool directory "+spoolDir)
	}
	tmp, err := os.CreateTemp(spoolDir, pattern)
	if err != nil {
		return nil, nil, ops.Wrap(ops.CategoryInternal, err, "cannot create a spool file in "+spoolDir)
	}
	return tmp, func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }, nil
}

// imageSource opens the archive to send: a file as given, or a `docker save`
// stream from a local daemon spooled into a temporary file so that its size
// and checksum are known before the upload starts.
func (a *app) imageSource(ctx context.Context, arg, fromDocker, spoolDir string) (*os.File, func(), error) {
	if fromDocker == "" {
		f, err := os.Open(filepath.Clean(arg))
		if err != nil {
			return nil, nil, ops.Wrap(ops.CategoryInvalidInput, err, "cannot open image archive "+arg).
				WithRemediation("pass a `docker save` archive, or use --from-docker ENDPOINT with an image reference")
		}
		return f, func() { _ = f.Close() }, nil
	}
	cl, err := engine.New(fromDocker)
	if err != nil {
		return nil, nil, err
	}
	u := a.out()
	t := u.Begin("reading " + arg + " from " + fromDocker)
	tmp, cleanup, n, err := spoolImage(ctx, cl, arg, spoolDir, &byteCounter{task: t})
	if err != nil {
		return nil, nil, t.End(err, "")
	}
	t.Done(fmt.Sprintf("read %s from %s (%s)", arg, fromDocker, ui.Bytes(n)))
	u.Detail("spooled to " + tmp.Name())
	return tmp, cleanup, nil
}

// spoolImage copies the `docker save` stream of ref into a temporary file
// and rewinds it; progress counts the bytes as they arrive.
func spoolImage(ctx context.Context, cl *engine.Client, ref, spoolDir string, progress io.Writer) (*os.File, func(), int64, error) {
	stream, err := cl.ImageSave(ctx, []string{ref})
	if err != nil {
		return nil, nil, 0, ops.Coerce(err)
	}
	defer func() { _ = stream.Close() }()
	// A `docker save` stream is gigabytes; /tmp is a RAM disk on many hosts,
	// so the spool goes to the cache directory on disk unless told otherwise.
	if spoolDir == "" {
		if cache, err := os.UserCacheDir(); err == nil {
			spoolDir = filepath.Join(cache, paths.DirName, "spool")
		} else {
			spoolDir = os.TempDir()
		}
	}
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		return nil, nil, 0, ops.Wrap(ops.CategoryInternal, err, "cannot create the spool directory "+spoolDir)
	}
	tmp, err := os.CreateTemp(spoolDir, "smith-image-*.tar")
	if err != nil {
		return nil, nil, 0, ops.Wrap(ops.CategoryInternal, err, "cannot create a spool file in "+spoolDir)
	}
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }
	n, err := io.Copy(tmp, io.TeeReader(stream, progress))
	if err != nil {
		cleanup()
		return nil, nil, 0, ops.Wrap(ops.CategoryBackend, err, "reading the image from the local daemon failed")
	}
	if _, err := tmp.Seek(0, 0); err != nil {
		cleanup()
		return nil, nil, 0, ops.Wrap(ops.CategoryInternal, err, "cannot rewind the spool file")
	}
	return tmp, cleanup, n, nil
}

// uploadImage announces the archive, sends it in chunks and commits. done
// names the finished import on its step line; without it the caller prints
// the result in its own form.
func (a *app) uploadImage(ctx context.Context, src *os.File, kind string, done func(*controlapi.ImageImportResult) string) (*controlapi.ImageImportResult, error) {
	st, err := src.Stat()
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "cannot stat the image archive")
	}
	size := st.Size()
	if size == 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "the image archive is empty")
	}
	cl, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer cl.close()
	u := a.out()
	t := u.Begin("sending the archive to smithd")
	uploadID, err := sendArchive(ctx, cl, src, size, kind, t)
	if err := t.End(err, "sent "+ui.Bytes(size)+" to smithd"); err != nil {
		return nil, err
	}
	t = u.Begin("loading into the runtime daemon")
	var result controlapi.ImageImportResult
	if err := cl.call(ctx, controlapi.MethodImageImportCommit, controlapi.ImageImportCommitParams{UploadID: uploadID}, &result, a.progressPrinter(), lifecycleTimeout); err != nil {
		t.Fail("")
		if ops.CategoryOf(err) == ops.CategoryBackend && strings.Contains(err.Error(), "control channel") {
			return nil, ops.Coerce(err).WithRemediation("the daemon may still be loading the image; before re-running the import, check whether the reference already resolves (for example `smith create --image REF` on a scratch sandbox)")
		}
		return nil, err
	}
	if done == nil {
		t.Discard()
	} else {
		t.Done(done(&result))
	}
	return &result, nil
}

// sendArchive checksums the archive, announces it and streams it to smithd
// in chunks, with the progress on t's line. It returns the upload the
// commit names.
func sendArchive(ctx context.Context, cl *client, src *os.File, size int64, kind string, t *ui.Task) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.TeeReader(src, &byteCounter{task: t, total: size, prefix: "checksum "})); err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the image archive")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if _, err := src.Seek(0, 0); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "cannot rewind the image archive")
	}
	var begin controlapi.ImageImportBeginResult
	if err := cl.call(ctx, controlapi.MethodImageImportBegin, controlapi.ImageImportBeginParams{Size: size, SHA256: sum, Source: filepath.Base(src.Name()), Kind: kind}, &begin, nil, time.Minute); err != nil {
		return "", err
	}
	chunk := begin.ChunkBytes
	if chunk <= 0 || chunk > controlapi.ImageChunkBytes {
		chunk = controlapi.ImageChunkBytes
	}
	abort := func() {
		// The abort must reach the daemon even when the operator cancelled or
		// the import context is already done; otherwise the spool stays until
		// it expires.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = cl.call(actx, controlapi.MethodImageImportAbort, controlapi.ImageImportAbortParams{UploadID: begin.UploadID}, nil, nil, 30*time.Second)
	}
	buf := make([]byte, chunk)
	progress := &byteCounter{task: t, total: size}
	var sent int64
	for sent < size {
		n, err := io.ReadFull(src, buf)
		if err != nil && err != io.ErrUnexpectedEOF {
			abort()
			return "", ops.Wrap(ops.CategoryInvalidInput, err, "reading the image archive failed")
		}
		if n == 0 {
			break
		}
		var res controlapi.ImageImportChunkResult
		if err := cl.call(ctx, controlapi.MethodImageImportChunk, controlapi.ImageImportChunkParams{UploadID: begin.UploadID, Offset: sent, Data: buf[:n]}, &res, nil, 2*time.Minute); err != nil {
			abort()
			return "", err
		}
		progress.add(res.Received - sent)
		sent = res.Received
	}
	return begin.UploadID, nil
}

// byteCounter shows the bytes that pass through it on a task's line: with a
// progress bar when the total is known, as a running count otherwise.
type byteCounter struct {
	task  *ui.Task
	total int64
	// prefix names what is counted, for example "checksum ".
	prefix   string
	n, shown int64
}

func (c *byteCounter) Write(p []byte) (int, error) {
	c.add(int64(len(p)))
	return len(p), nil
}

// add counts n more bytes. The line is redrawn about once per MiB and at
// the end, not on every small write.
func (c *byteCounter) add(n int64) {
	c.n += n
	if c.n-c.shown < 1<<20 && c.n != c.total {
		return
	}
	c.shown = c.n
	detail := c.prefix + ui.Bytes(c.n)
	if c.total > 0 {
		detail += " of " + ui.Bytes(c.total)
	}
	c.task.Progress(c.n, c.total, detail)
}
