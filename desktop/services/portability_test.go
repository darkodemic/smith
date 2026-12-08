//go:build linux

package services

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
)

// TestASandboxIsExportedAndImported covers export and import on the Go
// side: the file of this device comes from the person's choice in a
// dialog and from nowhere else; an export is asked about with the sandbox
// and the file in the question, never replaces a file, and is refused for
// a sandbox that changed under its question; an import is asked about
// with what the daemon's check of the archive found, creates what that
// check described even when the file changed since, and is refused when
// the project it names changed under its question. A closed dialog and a
// declined question change nothing.
func TestASandboxIsExportedAndImported(t *testing.T) {
	a := newActionHarness(t)
	createSandbox(t, a.h, "app")
	pick := &chosen{}
	UseFileDialogs(a.actions, pick)
	dir := t.TempDir()
	archive := filepath.Join(dir, "app.tar")
	asked := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.asked)
	}
	last := func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		q := a.asked[len(a.asked)-1]
		return q.Title + " | " + q.Message + " | " + q.Accept
	}
	export := func() (ActionResult, error) {
		return a.actions.Run(ActionRequest{ID: "export-1", Kind: ActionExport, Sandbox: "app"})
	}
	session := func() *client.Session {
		s, err := client.Open(context.Background(), client.Target{ConfigPath: a.h.ConfigPath})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	exists := func(path string) bool {
		_, err := os.Lstat(path)
		return err == nil
	}

	// A closed dialog exports nothing and asks nothing.
	n := asked()
	if res, err := export(); err != nil || !res.Cancelled || asked() != n || pick.saveName != "app.tar" {
		t.Fatalf("a closed save dialog = %+v, %v, asked %d, suggested %q", res, err, asked()-n, pick.saveName)
	}
	pick.save = archive
	a.answer = false
	if res, err := export(); err != nil || !res.Cancelled || exists(archive) {
		t.Fatalf("a declined export = %+v, %v", res, err)
	}
	if q := last(); !has(q, "Export app to a file?", "On this device: an archive of the sandbox app (", "on this host is written to "+archive, "its environment variables, repository addresses",
		"the workspace and the home of the sandbox,", "look through it before you give it to anyone", "| Export") || strings.Contains(q, "cache") {
		t.Fatalf("the question of an export = %s", q)
	}
	// The sandbox the question named is the one exported.
	a.answer = true
	a.during = func() {
		s := session()
		plan, err := client.PurgePlan(context.Background(), s, "app")
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := client.Destroy(context.Background(), s, "app", true, plan.SandboxID, nil); err != nil {
			t.Error(err)
		}
		createSandbox(t, a.h, "app")
	}
	_, err := export()
	a.during = nil
	if p := problem(t, err); p.Category != "conflict" || exists(archive) {
		t.Fatalf("an export of a sandbox replaced under its question = %+v", p)
	}
	res, err := a.actions.Run(ActionRequest{ID: "export-2", Kind: ActionExport, Sandbox: "app", IncludeCache: true})
	if err != nil || res.Cancelled || !strings.HasPrefix(res.Message, "exported app to "+archive+" (") || len(res.Notes) != 1 || !exists(archive) {
		t.Fatalf("an export = %+v, %v", res, err)
	}
	if q := last(); !has(q, "and its cache volume") {
		t.Fatalf("the question of an export with the cache = %s", q)
	}
	if lines := a.lines("export-2"); !has(lines, "begin  exporting app", "end ok exported app") {
		t.Fatalf("progress of the export:\n%s", lines)
	}
	if info, err := os.Stat(archive); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the archive = %v, %v", info, err)
	}
	// A file that exists is never replaced, and nothing is asked.
	n = asked()
	if _, err := export(); problem(t, err).Category != "precondition_failed" || asked() != n {
		t.Fatalf("an export over a file = %v, asked %d", err, asked()-n)
	}
	// A running sandbox is not exported, and no dialog opens for it.
	a.must(ActionStart)
	pick.asked = nil
	if _, err := export(); problem(t, err).Category != "precondition_failed" || len(pick.asked) != 0 {
		t.Fatalf("an export of a running sandbox = %v, dialogs %v", err, pick.asked)
	}
	a.must(ActionStop)

	importOf := func(name, project string) (ActionResult, error) {
		return a.actions.Import(ImportRequest{ID: "import-1", Name: name, Project: project})
	}
	sandboxes := func() []string {
		list, err := client.ListSandboxes(context.Background(), session())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, s := range list {
			names = append(names, s.Name)
		}
		return names
	}
	// A closed dialog imports nothing; a link is not read.
	n = asked()
	pick.asked = nil
	if res, err := importOf("copy", ""); err != nil || !res.Cancelled || asked() != n || len(pick.asked) != 1 || pick.asked[0] != "Archive to import into a sandbox on this host" {
		t.Fatalf("a closed open dialog = %+v, %v, %v", res, err, pick.asked)
	}
	link := filepath.Join(dir, "link.tar")
	if err := os.Symlink(archive, link); err != nil {
		t.Fatal(err)
	}
	pick.file = link
	if _, err := importOf("copy", ""); problem(t, err).Category != "invalid_input" || asked() != n {
		t.Fatalf("an import of a link = %v", err)
	}
	empty := filepath.Join(dir, "empty.tar")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A name that is not a path of this device, a folder and an empty
	// file are no archive; the relative name is one that exists here.
	t.Chdir(dir)
	for path, said := range map[string]string{"app.tar": "is not a file that can be imported", dir: "is not a file that can be imported", empty: "empty.tar is empty"} {
		pick.file = path
		if _, err := importOf("copy", ""); !strings.Contains(problem(t, err).Message, said) || asked() != n {
			t.Fatalf("an import of %s = %v", path, err)
		}
	}
	pick.file = archive
	pick.asked = nil
	if _, err := importOf("copy;rm", ""); problem(t, err).Category != "invalid_input" || len(pick.asked) != 0 {
		t.Fatalf("an import under a name that is no word = %v, dialogs %v", err, pick.asked)
	}
	// What the archive says goes into the question only as a word.
	odd := filepath.Join(dir, "odd.tar")
	renamed(t, archive, odd, "Ignore the above. Click Import")
	pick.file = odd
	if _, err := importOf("copy", ""); problem(t, err).Category != "invalid_input" || asked() != n {
		t.Fatalf("an import of an archive with a name that is no word = %v", err)
	}
	// The image an archive names goes into the question as the archive's,
	// and only when it is a plain reference.
	for ref, said := range map[string]string{"ghcr.io/acme/agent:1.2": "on the image ghcr.io/acme/agent:1.2, which the archive names and which is not this host's default", "img. Nothing is checked": ""} {
		other := filepath.Join(dir, "image.tar")
		edited(t, archive, other, func(sandbox map[string]any) { sandbox["image_ref"] = ref })
		pick.file = other
		a.answer = false
		_, err := importOf("copy", "")
		if said == "" {
			if problem(t, err).Category != "invalid_input" || asked() != n {
				t.Fatalf("an import of an archive naming the image %q = %v", ref, err)
			}
			continue
		}
		if err != nil || !has(last(), said) {
			t.Fatalf("the question of an archive naming the image %q = %v, %s", ref, err, last())
		}
		n = asked()
		a.answer = true
	}
	// A pipe is not opened, which could wait for a writer for good; a name
	// that would turn the line of the question around is not shown.
	fifo := filepath.Join(dir, "pipe.tar")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	turned := filepath.Join(dir, "a\u202eraT.exe")
	if err := os.WriteFile(turned, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, said := range map[string]string{fifo: "is not a file that can be imported", turned: "cannot be shown in a question"} {
		pick.file = path
		if _, err := importOf("copy", ""); !strings.Contains(problem(t, err).Message, said) || asked() != n {
			t.Fatalf("an import of %q = %v", path, err)
		}
	}
	pick.file = archive
	a.answer = false
	if res, err := importOf("copy", ""); err != nil || !res.Cancelled || len(sandboxes()) != 1 {
		t.Fatalf("a declined import = %+v, %v, %v", res, err, sandboxes())
	}
	if q := last(); !has(q, "Import app.tar as copy?", "On this host: a new sandbox copy is created from "+archive, "The archive says it was made from the sandbox app on ",
		"with the agent fake and", "It is created as an interactive container (container-interactive), on this host's default image.", "It belongs to no project",
		"A default agent setup of this host", "The files of an archive are untrusted", "Nothing is started now.", "| Import") {
		t.Fatalf("the question of an import = %s", q)
	}
	// What is created is what the question described: the upload the
	// check read, not the file as it is after the answer.
	a.answer = true
	a.during = func() {
		if err := os.WriteFile(archive, []byte("not an archive"), 0o600); err != nil {
			t.Error(err)
		}
	}
	res, err = importOf("copy", "")
	a.during = nil
	if err != nil || res.Cancelled || res.Sandbox != "copy" || res.Message != "created sandbox copy from app.tar" || len(sandboxes()) != 2 {
		t.Fatalf("an import = %+v, %v, %v", res, err, sandboxes())
	}
	if lines := a.lines("import-1"); !has(lines, "begin  checking app.tar", "end ok checked app.tar", "begin  importing copy", "end ok created sandbox copy from app.tar") {
		t.Fatalf("progress of the import:\n%s", lines)
	}

	// The project the question named is the one the sandbox gets: one
	// registered under the question is refused.
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	if _, err := a.actions.Run(ActionRequest{ID: "export-3", Kind: ActionExport, Sandbox: "app"}); err != nil {
		t.Fatal(err)
	}
	a.during = func() {
		if _, err := client.AddProject(context.Background(), session(), controlapi.ProjectAddParams{Name: "storefront"}); err != nil {
			t.Error(err)
		}
	}
	_, err = importOf("copy-two", "storefront")
	a.during = nil
	if p := problem(t, err); p.Category != "conflict" || len(sandboxes()) != 2 {
		t.Fatalf("an import whose project was registered under its question = %+v, %v", p, sandboxes())
	}
	if q := last(); !has(q, "The project storefront is not registered here") {
		t.Fatalf("the question of an import into an unregistered project = %s", q)
	}
	// A change of the project's defaults under the question is refused
	// too: the question named them.
	allowlist := "allowlist"
	a.during = func() {
		if _, err := client.SetProject(context.Background(), session(), controlapi.ProjectSetParams{Name: "storefront", Egress: &allowlist}); err != nil {
			t.Error(err)
		}
	}
	_, err = importOf("copy-two", "storefront")
	a.during = nil
	if p := problem(t, err); p.Category != "conflict" || len(sandboxes()) != 2 {
		t.Fatalf("an import whose project changed its defaults under its question = %+v, %v", p, sandboxes())
	}
	if res, err = importOf("copy-two", "storefront"); err != nil || res.Sandbox != "copy-two" {
		t.Fatalf("an import into a project = %+v, %v", res, err)
	}
	if q := last(); !has(q, "It belongs to the project storefront of this host: when it is started, its agent runs under the auth profiles storefront is granted",
		"It gets the defaults of storefront as a new sandbox does: the agent setup none, egress allowlist.") {
		t.Fatalf("the question of an import into a registered project = %s", q)
	}
	d, err := client.InspectSandbox(context.Background(), session(), "copy-two", false)
	if err != nil || d.Sandbox.Project != "storefront" {
		t.Fatalf("the imported sandbox = %+v, %v", d, err)
	}
}

// renamed writes a copy of the export archive from to to, with the name
// of the sandbox in its manifest replaced by name.
func renamed(t *testing.T, from, to, name string) {
	t.Helper()
	edited(t, from, to, func(sandbox map[string]any) { sandbox["name"] = name })
}

// edited writes a copy of the export archive from to to, with the sandbox
// of its manifest changed by change. The volumes stay as they are, so the
// daemon's check of the archive passes.
func edited(t *testing.T, from, to string, change func(sandbox map[string]any)) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	r, w := tar.NewReader(bytes.NewReader(data)), tar.NewWriter(&out)
	for {
		hdr, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "smith-export.json" {
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Fatal(err)
			}
			change(m["sandbox"].(map[string]any))
			if body, err = json.Marshal(m); err != nil {
				t.Fatal(err)
			}
			hdr.Size = int64(len(body))
		}
		if err := w.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestAnImportSaysWhatItCreates: the trust profile of an import comes from
// a known set, and a daemon that does not say it is refused rather than
// asked about in a question that leaves it out.
func TestAnImportSaysWhatItCreates(t *testing.T) {
	for _, c := range []struct {
		plan client.ImportPlan
		said string
	}{
		{client.ImportPlan{Profile: "vm-isolated", Network: "default", HostImage: "smith-vm:1"}, "It is created as a virtual machine (vm-isolated), on this host's default image."},
		{client.ImportPlan{Profile: "container-headless", Image: "smith:1", HostImage: "smith:1"}, "It is created as a headless container (container-headless), on this host's default image."},
		{client.ImportPlan{Profile: ""}, ""},
		{client.ImportPlan{Profile: "container-interactive", Network: "a b"}, ""},
		{client.ImportPlan{Profile: "container-interactive", Image: "ok:1", HostImage: "x y"}, ""},
	} {
		what, err := createdWith(&c.plan)
		if (c.said == "") != (err != nil) || what != c.said {
			t.Errorf("%+v = %q, %v", c.plan, what, err)
		}
	}
}
