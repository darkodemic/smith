package client_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

type operator struct{}

func (operator) Authorize(control.Cred) (control.Principal, error) {
	return control.Principal{Role: control.RoleOperator}, nil
}

// olderDaemon is a daemon from before the blob transfers: no blob
// methods, and the export and import parameters without download and
// upload_id. It hands out and takes the archive in the call.
func olderDaemon(t *testing.T, archive []byte, imported *[]byte) *client.Session {
	t.Helper()
	srv := control.NewServer(operator{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.Handle(controlapi.MethodSandboxExport, func(_ context.Context, call *control.Call) (any, error) {
		var p struct {
			Name         string `json:"name"`
			IncludeCache bool   `json:"include_cache,omitempty"`
		}
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return controlapi.ExportResult{Archive: archive}, nil
	})
	srv.Handle(controlapi.MethodSandboxImport, func(_ context.Context, call *control.Call) (any, error) {
		var p struct {
			Archive []byte `json:"archive,omitempty"`
			Name    string `json:"name,omitempty"`
			Project string `json:"project,omitempty"`
			DryRun  bool   `json:"dry_run,omitempty"`
		}
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		*imported = p.Archive
		return client.ImportPlan{Name: p.Name, Created: !p.DryRun}, nil
	})
	return serve(t, srv)
}

// serve runs srv on a socket of its own and returns a session on it.
func serve(t *testing.T, srv *control.Server) *client.Session {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "c.sock")
	l, err := control.ListenUnix(sock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx, l) }()
	s := client.NewSession(func(ctx context.Context) (*control.Client, func() error, error) {
		c, err := control.Dial(ctx, sock)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Close, nil
	})
	t.Cleanup(s.Close)
	return s
}

// TestAnOlderDaemonGetsTheArchiveInTheCall: against a daemon from before
// the blob transfers, an export writes the archive of the call's result,
// and an import of a small archive sends it in the call; a larger one is
// refused with that daemon's own words.
func TestAnOlderDaemonGetsTheArchiveInTheCall(t *testing.T) {
	var imported []byte
	s := olderDaemon(t, []byte("archive"), &imported)
	ctx := context.Background()
	out := filepath.Join(t.TempDir(), "a.tar")
	if n, err := client.ExportTo(ctx, s, "app", false, out, nil, nil); err != nil || n != 7 {
		t.Fatalf("an export from an older daemon = %d, %v", n, err)
	}
	if data, err := os.ReadFile(out); err != nil || string(data) != "archive" {
		t.Fatalf("the archive = %q, %v", data, err)
	}
	if _, err := client.ExportTo(ctx, s, "app", false, out, nil, nil); ops.Coerce(err).Code != client.CodeArchiveExists {
		t.Fatalf("an export over a file = %v", err)
	}

	small := bytes.NewReader([]byte("archive"))
	up, err := client.UploadForImport(ctx, s, small, small.Size(), nil)
	if err != nil {
		t.Fatalf("an upload to an older daemon = %v", err)
	}
	plan, err := client.Import(ctx, s, up, controlapi.ImportParams{Name: "copy", DryRun: true}, nil)
	if err != nil || plan.Name != "copy" || plan.Created || string(imported) != "archive" {
		t.Fatalf("a dry run on an older daemon = %+v, %v, %q", plan, err, imported)
	}
	if plan, err = client.Import(ctx, s, up, controlapi.ImportParams{Name: "copy"}, nil); err != nil || !plan.Created {
		t.Fatalf("an import on an older daemon = %+v, %v", plan, err)
	}
	large := bytes.NewReader(make([]byte, client.InlineArchiveBytes+1))
	if _, err := client.UploadForImport(ctx, s, large, large.Size(), nil); !client.OlderDaemon(err) || !strings.Contains(err.Error(), "does not know") {
		t.Fatalf("a large upload to an older daemon = %v", err)
	}
}

// TestAnOlderDaemonTakesAProjectChangeWithoutTheCheck: a daemon from
// before the expectations refuses their fields as unknown, Session.Call
// reports that as a version skew, and the change goes to it once more
// without them, with the note that nothing was checked.
func TestAnOlderDaemonTakesAProjectChangeWithoutTheCheck(t *testing.T) {
	srv := control.NewServer(operator{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var sets, grants int
	srv.Handle(controlapi.MethodProjectSet, func(_ context.Context, call *control.Call) (any, error) {
		var p struct {
			Name   string  `json:"name"`
			Egress *string `json:"egress,omitempty"`
		}
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		sets++
		return client.Project{Name: p.Name, Defaults: client.ProjectDefaults{Egress: *p.Egress}}, nil
	})
	srv.Handle(controlapi.MethodProjectAuthAllow, func(_ context.Context, call *control.Call) (any, error) {
		var p struct {
			Name  string `json:"name"`
			Agent string `json:"agent"`
			Alias string `json:"alias"`
		}
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		grants++
		return client.Project{Name: p.Name}, nil
	})
	s := serve(t, srv)
	ctx := context.Background()
	read := &client.Project{Name: "storefront", PolicyRevision: 3, Rotation: &client.ProjectRotation{AutoContinue: true, Strategy: client.RotationBest}}
	public := "public"
	out, err := client.SetProjectAt(ctx, s, read, controlapi.ProjectSetParams{Name: "storefront", Egress: &public})
	if err != nil || sets != 1 || out.Defaults.Egress != "public" || !slices.Contains(out.Notes, client.NoteUncheckedRevision) {
		t.Fatalf("a change of the defaults on an older daemon = %+v, %v, %d calls", out, err, sets)
	}
	out, err = client.AllowProjectAuthAt(ctx, s, client.GrantExpect{Revision: 3}, "storefront", "claude", "gw", false)
	if err != nil || grants != 1 || !slices.Contains(out.Notes, client.NoteUncheckedRevision) {
		t.Fatalf("a grant on an older daemon = %+v, %v, %d calls", out, err, grants)
	}
}

// TestADownloadWithNowhereToGoIsEnded: when the file of an export cannot
// be made, the download the daemon published is ended at once instead of
// holding one of its transfers until it expires.
func TestADownloadWithNowhereToGoIsEnded(t *testing.T) {
	srv := control.NewServer(operator{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var ended []string
	srv.Handle(controlapi.MethodBlobDownloadEnd, func(_ context.Context, call *control.Call) (any, error) {
		var p controlapi.BlobDownloadParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		ended = append(ended, p.DownloadID)
		return nil, nil
	})
	s := serve(t, srv)
	out := filepath.Join(t.TempDir(), "gone", "a.tar")
	err := client.SaveArchive(context.Background(), s, &controlapi.BlobDownload{DownloadID: "d1", Size: 7, SHA256: strings.Repeat("0", 64)}, out, false, nil)
	if err == nil || len(ended) != 1 || ended[0] != "d1" {
		t.Fatalf("an export into a folder that is gone = %v, ended %v", err, ended)
	}
}
