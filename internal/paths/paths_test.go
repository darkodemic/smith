package paths

import "testing"

func TestDefaultsAreTheTarballLayout(t *testing.T) {
	if Package() {
		t.Fatalf("a build without -ldflags must be a tarball build, got Mode=%q", Mode)
	}
	want := map[string]string{
		"Bindir": "/usr/local/bin", "Libexecdir": "/usr/local/libexec", "Datadir": "/usr/local/share/smith",
		"Unitdir": "/etc/systemd/system", "Sysconfdir": "/etc",
	}
	got := map[string]string{"Bindir": Bindir, "Libexecdir": Libexecdir, "Datadir": Datadir, "Unitdir": Unitdir, "Sysconfdir": Sysconfdir}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if err := Validate(); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

func TestValidateRejectsBadInjectedValues(t *testing.T) {
	restore := func(b, l, m string) { Bindir, Libexecdir, Mode = b, l, m }
	t.Cleanup(func() { restore("/usr/local/bin", "/usr/local/libexec", ModeTarball) })

	Bindir = "usr/bin"
	if err := Validate(); err == nil {
		t.Error("a relative Bindir must be rejected")
	}
	Bindir = "/usr/bin/"
	if err := Validate(); err == nil {
		t.Error("an unclean Bindir must be rejected")
	}
	Bindir = "/usr/bin"
	Mode = "deb"
	if err := Validate(); err == nil {
		t.Error("an unknown Mode must be rejected")
	}
	Mode = ModePackage
	if err := Validate(); err != nil {
		t.Errorf("package mode with clean paths must validate: %v", err)
	}
	if !Package() {
		t.Error("Package() must report package mode")
	}
}

// TestCompletionFilesFollowTheDataRoot pins where the completion scripts go
// in both layouts: the tarball step of `smith install` and the smith package
// derive them from the same function (ADR-0017, amendment of 22 October 2026).
func TestCompletionFilesFollowTheDataRoot(t *testing.T) {
	if got := Sharedir(); got != "/usr/local/share" {
		t.Fatalf("Sharedir = %q, want /usr/local/share", got)
	}
	for share, want := range map[string]map[string]string{
		"/usr/local/share": {
			ShellBash: "/usr/local/share/bash-completion/completions/smith",
			ShellZsh:  "/usr/local/share/zsh/site-functions/_smith",
			ShellFish: "/usr/local/share/fish/vendor_completions.d/smith.fish",
		},
		"/usr/share": {
			ShellBash: "/usr/share/bash-completion/completions/smith",
			ShellZsh:  "/usr/share/zsh/site-functions/_smith",
			ShellFish: "/usr/share/fish/vendor_completions.d/smith.fish",
		},
	} {
		got := CompletionFiles(share)
		if len(got) != len(want) {
			t.Fatalf("CompletionFiles(%s) = %v", share, got)
		}
		for shell, path := range want {
			if got[shell] != path {
				t.Errorf("CompletionFiles(%s)[%s] = %q, want %q", share, shell, got[shell], path)
			}
		}
	}
}
