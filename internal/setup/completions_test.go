package setup

import (
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/paths"
)

// testCompletions stands in for the scripts `smith completion <shell>`
// prints; cmd/smith renders the real ones from its command tree.
var testCompletions = map[string]string{
	paths.ShellBash: "# bash completion V2 for smith\n",
	paths.ShellZsh:  "#compdef smith\ncompdef _smith smith\n",
	paths.ShellFish: "# fish completion for smith\n",
}

// TestTarballInstallWritesTheCompletionScripts pins the tarball step
// (ADR-0017, amendment of 22 October 2026): the three scripts under
// /usr/local/share, verbatim and world-readable, recorded in the manifest
// so that uninstall can remove them by checksum.
func TestTarballInstallWritesTheCompletionScripts(t *testing.T) {
	p := buildPlan(t, refHostFacts(t), remoteAnswers())
	ids := stepIDs(p)
	if i := strings.Index(strings.Join(ids, " "), "binaries completions "); i < 0 {
		t.Fatalf("completions must follow binaries: %v", ids)
	}
	st := findStep(t, p, "completions")
	if !st.RequiresRoot {
		t.Fatal("the completions step writes under /usr/local and needs root")
	}
	want := map[string]string{
		"/usr/local/share/bash-completion/completions/smith":    testCompletions[paths.ShellBash],
		"/usr/local/share/zsh/site-functions/_smith":            testCompletions[paths.ShellZsh],
		"/usr/local/share/fish/vendor_completions.d/smith.fish": testCompletions[paths.ShellFish],
	}
	if len(st.Files) != len(want) {
		t.Fatalf("files = %v", filePaths(st))
	}
	for _, fc := range st.Files {
		if want[fc.Path] != fc.Content || fc.Mode != 0o644 || fc.Owner != "root" || fc.Group != "root" {
			t.Errorf("file %s = %q %o %s:%s", fc.Path, fc.Content, fc.Mode, fc.Owner, fc.Group)
		}
		mf, ok := p.State.Installed.file(fc.Path)
		if !ok || mf.Step != "completions" || mf.SHA256 != contentSHA256(fc.Content) || mf.Editable {
			t.Errorf("manifest entry for %s = %+v, %v", fc.Path, mf, ok)
		}
	}
	if len(st.Rollback) != len(want) {
		t.Fatalf("every written script must roll back: %v", st.Rollback)
	}

	// Without scripts from the caller there is nothing to write and no step.
	bare, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), Facts: refHostFacts(t), Answers: remoteAnswers(), Operator: "alice", DistDir: "/opt/dist", DistFiles: allBinaries})
	if err != nil {
		t.Fatal(err)
	}
	if containsStep(bare, "completions") {
		t.Fatal("no scripts, no completions step")
	}
}

// TestPackageInstallLeavesTheCompletionScriptsToThePackage: the smith
// package ships them under /usr/share, so setup writes and records nothing.
func TestPackageInstallLeavesTheCompletionScriptsToThePackage(t *testing.T) {
	usePackagePaths(t)
	p, err := Build(packageInputs(t, refHostFacts(t), remoteAnswers()))
	if err != nil {
		t.Fatal(err)
	}
	if containsStep(p, "completions") {
		t.Fatalf("package mode must not write completion scripts: %v", stepIDs(p))
	}
	for _, mf := range p.State.Installed.Files {
		if mf.Step == "completions" {
			t.Fatalf("package mode recorded %s", mf.Path)
		}
	}
}

// TestUninstallRemovesTheCompletionScripts: each script goes while its
// checksum matches, then its directory and that directory's parent when
// empty, never the data root itself.
func TestUninstallRemovesTheCompletionScripts(t *testing.T) {
	install := buildPlan(t, refHostFacts(t), remoteAnswers())
	st := install.State
	un, err := BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	text := commandsText(findStep(t, un, "completions"))
	for _, want := range []string{
		PrimRmIfSHA256 + " /usr/local/share/zsh/site-functions/_smith " + contentSHA256(testCompletions[paths.ShellZsh]),
		PrimRmIfSHA256 + " /usr/local/share/bash-completion/completions/smith ",
		PrimRmIfSHA256 + " /usr/local/share/fish/vendor_completions.d/smith.fish ",
		PrimRmdirIfEmpty + " /usr/local/share/zsh/site-functions\n",
		PrimRmdirIfEmpty + " /usr/local/share/zsh\n",
		PrimRmdirIfEmpty + " /usr/local/share/bash-completion\n",
		PrimRmdirIfEmpty + " /usr/local/share/fish\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("uninstall lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, PrimRmdirIfEmpty+" /usr/local/share\n") {
		t.Fatalf("the data root is never removed:\n%s", text)
	}

	// A manifest without completion scripts, from an install before the
	// step existed, has no such step.
	var kept []ManifestFile
	for _, mf := range st.Installed.Files {
		if mf.Step != "completions" {
			kept = append(kept, mf)
		}
	}
	st.Installed.Files = kept
	un, err = BuildUninstall(UninstallInputs{Config: config.Default(), Facts: installedFacts(t, install), State: &st, Answers: UninstallAnswers{}, Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if containsStep(un, "completions") {
		t.Fatal("no recorded scripts, no completions step")
	}
}
