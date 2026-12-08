package gitident

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/gitsign"
	"github.com/darkodemic/smith/internal/gitsign/keydoc"
)

func TestParseAndValidate(t *testing.T) {
	id, err := Parse("  Alice Jones <alice@personal.example> ")
	if err != nil || *id != (Identity{Name: "Alice Jones", Email: "alice@personal.example"}) {
		t.Fatalf("parse = %+v, %v", id, err)
	}
	if id.String() != "Alice Jones <alice@personal.example>" {
		t.Fatalf("string = %q", id.String())
	}
	if id, err := New("", ""); id != nil || err != nil {
		t.Fatalf("empty identity = %+v, %v", id, err)
	}
	for _, bad := range [][2]string{
		{"Ana", ""}, {"", "a@b"}, {"Ana", "ana"}, {"Ana", "a@b@c"}, {"Ana", "a b@c"}, {"Ana", "<a@b>"},
		{"Ana\nEvil", "a@b"}, {"Ana <x>", "a@b"}, {"Ana", "a\"@b"}, {strings.Repeat("a", MaxNameRunes+1), "a@b"},
	} {
		if _, err := New(bad[0], bad[1]); err == nil {
			t.Errorf("New(%q, %q) accepted", bad[0], bad[1])
		}
	}
	for _, bad := range []string{"Ana", "Ana <a@b", "<a@b>", "Ana <>"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
}

func TestDecideFollowsADR0021(t *testing.T) {
	work := Identity{Name: "Alice Jones", Email: "alice.jones@acme.example"}
	own := Identity{Name: "Alice Jones", Email: "alice@personal.example"}
	host := &own

	// No profile with an identity: the host identity is the default.
	p := Decide(nil, host)
	if p.Default == nil || *p.Default != own || p.DefaultSource != SourceHost || len(p.Hosts) != 0 {
		t.Fatalf("host only = %+v", p)
	}
	// Profiles sharing one identity: that identity is the default.
	p = Decide([]HostIdentity{{"gitlab.com", "gl-acme", work}, {"github.com", "gh-acme", work}}, host)
	if *p.Default != work || p.DefaultSource != SourceProject || !reflect.DeepEqual(p.DefaultProfiles, []string{"gh-acme", "gl-acme"}) ||
		p.Hosts[0].Host != "github.com" {
		t.Fatalf("shared = %+v", p)
	}
	// Profiles that differ: each covers its host, the default falls back
	// to the host identity, or to none.
	p = Decide([]HostIdentity{{"github.com", "gh-acme", work}, {"gitlab.com", "gl-own", own}}, host)
	if *p.Default != own || p.DefaultSource != SourceHost || len(p.Hosts) != 2 {
		t.Fatalf("differing = %+v", p)
	}
	if p := Decide([]HostIdentity{{"github.com", "a", work}, {"gitlab.com", "b", own}}, nil); p.Default != nil || p.Empty() {
		t.Fatalf("differing without host = %+v", p)
	}
	if !Decide(nil, nil).Empty() {
		t.Fatal("nothing must decide nothing")
	}
}

// TestFilesGiveEachRepositoryItsIdentity writes the files the way smithd
// does and asks a real git which identity each repository gets.
func TestFilesGiveEachRepositoryItsIdentity(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	home := t.TempDir()
	work := Identity{Name: `Alice "AJ" Jones`, Email: "alice.jones@acme.example"}
	own := Identity{Name: "Alice Jones", Email: "alice@personal.example"}
	plan := Decide([]HostIdentity{{"github.com", "gh-acme", work}, {"gitlab.com", "gl-own", own}}, &own)
	config, hosts := plan.Files()
	dir := filepath.Join(home, ".config", "git")
	write := func(rel string, data []byte) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(ConfigFile, config)
	for rel, data := range hosts {
		write(rel, data)
	}
	env := []string{"HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH")}
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	repo := func(name, remote string) string {
		d := filepath.Join(t.TempDir(), name)
		git(filepath.Dir(d), "init", "-q", d)
		if remote != "" {
			git(d, "remote", "add", "origin", remote)
		}
		return d
	}
	cases := []struct{ remote, want string }{
		{"https://github.com/acme/api.git", work.String()},
		{"git@github.com:acme/api.git", work.String()},
		{"https://gitlab.com/alice/notes", own.String()},
		{"ssh://git@github.com/acme/api.git", work.String()},
		{"git@github.com:group/sub/api.git", work.String()},
		{"", own.String()},
		{"https://example.org/x/y", own.String()},
	}
	for _, c := range cases {
		d := repo("r", c.remote)
		if got := git(d, "config", "user.name") + " <" + git(d, "config", "user.email") + ">"; got != c.want {
			t.Errorf("remote %q: identity %q, want %q", c.remote, got, c.want)
		}
	}
	// ~/.gitconfig overrides smith's file, and a repository overrides both.
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\temail = me@sandbox\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := repo("plain", "")
	if got := git(d, "config", "user.email"); got != "me@sandbox" {
		t.Fatalf("~/.gitconfig must win: %q", got)
	}
	git(d, "config", "user.email", "repo@local")
	if got := git(d, "config", "user.email"); got != "repo@local" {
		t.Fatalf("the repository must win: %q", got)
	}
}

// TestFilesIncludeTheStagedSigningConfiguration covers ADR-0035 D3 in the
// rendered files: the file of a host with a key includes the configuration
// staged next to the key, whatever the state and also when the profile has
// no identity; the signing block itself never lands in the home; a profile
// without a key leaves no include; allowed_signers names the keys of
// profiles with an identity.
// TestSigningNoteTellsTheAgentHowToTag pins what an agent is told when the
// sandbox signs: the hosts, and the three forms of `git tag`. Without a
// staged key there is no note.
func TestSigningNoteTellsTheAgentHowToTag(t *testing.T) {
	if got := SigningNote(nil); got != "" {
		t.Fatalf("note without hosts = %q", got)
	}
	if got := SigningNote([]string{"bad host"}); got != "" {
		t.Fatalf("note for an invalid host = %q", got)
	}
	one := SigningNote([]string{"github.com"})
	for _, want := range []string{
		"## Git signing\n",
		"whose remote is on github.com, git signs every commit and every new tag",
		"`git tag NAME -m \"MESSAGE\"`",
		"`-m \"\"` is accepted",
		"`git tag NAME` without `-m` is refused",
		"`git tag --no-sign NAME` makes a lightweight tag",
	} {
		if !strings.Contains(one, want) {
			t.Errorf("note lacks %q:\n%s", want, one)
		}
	}
	if got := SigningNote([]string{"gitlab.com", "github.com"}); !strings.Contains(got, "on github.com or gitlab.com,") {
		t.Errorf("two hosts:\n%s", got)
	}
	if got := SigningNote([]string{"gitlab.com", "github.com", "git.acme.example"}); !strings.Contains(got, "on git.acme.example, github.com or gitlab.com,") {
		t.Errorf("three hosts:\n%s", got)
	}
}

func TestFilesIncludeTheStagedSigningConfiguration(t *testing.T) {
	if "~/.config/git/"+HostDir+"/"+AllowedSignersFile != keydoc.AllowedSignersFile {
		t.Fatalf("the staged configuration names %s, smithd writes ~/.config/git/%s/%s", keydoc.AllowedSignersFile, HostDir, AllowedSignersFile)
	}
	work := Identity{Name: "Alice Jones", Email: "alice.jones@acme.example"}
	staged, err := gitsign.Generate(gitsign.Comment("gh-acme"))
	if err != nil {
		t.Fatal(err)
	}
	bare, _ := gitsign.Generate(gitsign.Comment("gl-bare"))
	missing, _ := gitsign.Generate(gitsign.Comment("gl-old"))
	plan := Decide([]HostIdentity{{"github.com", "gh-acme", work}, {"old.example", "gl-old", work}, {"none.example", "gl-none", work}}, nil).WithSigning([]HostSigning{
		{Host: "old.example", Profile: "gl-old", Fingerprint: missing.Fingerprint, PublicKey: missing.Public, State: SigningNotStaged},
		{Host: "gitlab.com", Profile: "gl-bare", Fingerprint: bare.Fingerprint, PublicKey: bare.Public},
		{Host: "github.com", Profile: "gh-acme", Fingerprint: staged.Fingerprint, PublicKey: staged.Public, State: SigningSigned},
		{Host: "none.example", Profile: "gl-none", State: SigningNone},
		{Host: "bad host", Profile: "gl-bad", PublicKey: bare.Public},
	})
	if plan.Signing[1].Host != "github.com" || plan.Signing[4].Host != "old.example" {
		t.Fatalf("signing is not sorted by host: %+v", plan.Signing)
	}
	config, hosts := plan.Files()
	include := func(host string) string {
		return "[include]\n\tpath = \"/run/smith-git/signing/" + host + ".gitconfig\"\n"
	}
	gh := string(hosts["smith/github.com.gitconfig"])
	if !strings.Contains(gh, `email = "alice.jones@acme.example"`) || !strings.Contains(gh, include("github.com")) {
		t.Fatalf("github.com file =\n%s", gh)
	}
	// A key without an identity: the file exists for the include alone and
	// is included for the host.
	gl := string(hosts["smith/gitlab.com.gitconfig"])
	if !strings.Contains(gl, include("gitlab.com")) || strings.Contains(gl, "name =") ||
		!strings.Contains(gl, "profile gl-bare") || !strings.Contains(string(config), `hasconfig:remote.*.url:https://gitlab.com/**`) {
		t.Fatalf("gitlab.com file =\n%s\nconfig =\n%s", gl, config)
	}
	// The state does not decide the include: a key that did not arrive
	// leaves an include of a missing file, which git skips.
	if old := string(hosts["smith/old.example.gitconfig"]); !strings.Contains(old, include("old.example")) {
		t.Fatalf("old.example file =\n%s", old)
	}
	if none := string(hosts["smith/none.example.gitconfig"]); strings.Contains(none, "include") || !strings.Contains(none, "email") {
		t.Fatalf("a profile without a key must not include anything:\n%s", none)
	}
	for rel, data := range hosts {
		if strings.Contains(string(data), "signingkey") || strings.Contains(string(data), "gpgsign") {
			t.Fatalf("the signing block must stay on the tmpfs, found in %s:\n%s", rel, data)
		}
		if strings.Contains(rel, "bad host") {
			t.Fatalf("an invalid host got a file: %s", rel)
		}
	}
	signers := string(hosts["smith/allowed_signers"])
	if !strings.Contains(signers, "alice.jones@acme.example namespaces=\"git\" "+staged.Public+"\n") ||
		!strings.Contains(signers, missing.Public) || strings.Contains(signers, bare.Public) {
		t.Fatalf("allowed_signers =\n%s", signers)
	}
	// Without any host that could sign there is no allowed_signers file;
	// with one that lost its key the file is rewritten empty.
	if _, hosts := Decide([]HostIdentity{{"github.com", "gh-acme", work}}, nil).Files(); len(hosts) != 1 {
		t.Fatalf("files without signing = %v", hosts)
	}
	_, hosts = Decide(nil, nil).WithSigning([]HostSigning{{Host: "github.com", Profile: "gh-acme", State: SigningNone}}).Files()
	if s, ok := hosts["smith/allowed_signers"]; !ok || strings.Contains(string(s), "ssh-ed25519") || len(hosts) != 1 {
		t.Fatalf("files after the key was removed = %v", hosts)
	}
	// An email that would read as a pattern list is left out of the file.
	odd := Identity{Name: "A", Email: "a*,b@acme.example"}
	_, hosts = Decide([]HostIdentity{{"github.com", "gh-acme", odd}}, nil).WithSigning([]HostSigning{{Host: "github.com", Profile: "gh-acme", PublicKey: staged.Public}}).Files()
	if strings.Contains(string(hosts["smith/allowed_signers"]), "ssh-ed25519") {
		t.Fatalf("pattern email reached allowed_signers:\n%s", hosts["smith/allowed_signers"])
	}
}

// TestFilesMakeGitSignAndVerify writes the files the way smithd does, puts
// the key and the staged configuration where the supervisor would and lets
// a real git commit: a repository of the profile's host gets signed commits
// that git verifies through allowed_signers, any other repository stays
// unsigned, a tag with a message is signed (an empty message too), a tag
// without one is refused and `git tag --no-sign` stays lightweight,
// ~/.gitconfig can turn signing off, and a home whose staged files are gone
// (the next start of a sandbox whose key could not be staged) commits
// unsigned instead of failing (ADR-0035 D3).
func TestFilesMakeGitSignAndVerify(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	home := t.TempDir()
	keyDir := filepath.Join(t.TempDir(), "signing")
	// The sandbox holds the staged files on the /run tmpfs; the test holds
	// them in a temporary directory and rewrites the paths.
	relocate := func(data []byte) []byte { return []byte(strings.ReplaceAll(string(data), keydoc.Dir, keyDir)) }
	work := Identity{Name: "Alice Jones", Email: "alice.jones@acme.example"}
	key, err := gitsign.Generate(gitsign.Comment("gh-acme"))
	if err != nil {
		t.Fatal(err)
	}
	plan := Decide([]HostIdentity{{"github.com", "gh-acme", work}}, nil).WithSigning([]HostSigning{
		{Host: "github.com", Profile: "gh-acme", Fingerprint: key.Fingerprint, PublicKey: key.Public},
	})
	config, hosts := plan.Files()
	write := func(p string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(home, ".config", "git")
	write(filepath.Join(dir, ConfigFile), config)
	for rel, data := range hosts {
		write(filepath.Join(dir, filepath.FromSlash(rel)), relocate(data))
	}
	stagedKey := filepath.Join(keyDir, keydoc.FileName("github.com"))
	stagedConfig := filepath.Join(keyDir, keydoc.ConfigFileName("github.com"))
	write(stagedKey, key.Private)
	write(stagedConfig, relocate(keydoc.GitConfig("github.com")))
	// GIT_EDITOR=false: a command that wants an editor fails at once, as it
	// does for an agent without a terminal.
	env := []string{"HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_EDITOR=false", "PATH=" + os.Getenv("PATH")}
	run := func(dir string, args ...string) (string, error) {
		cmd := exec.Command(gitBin, append([]string{"-C", dir}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := run(dir, args...)
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return out
	}
	repo := func(remote string) string {
		d := filepath.Join(t.TempDir(), "r")
		git(filepath.Dir(d), "init", "-q", d)
		if remote != "" {
			git(d, "remote", "add", "origin", remote)
		} else {
			git(d, "config", "user.name", "Nobody")
			git(d, "config", "user.email", "nobody@example.com")
		}
		return d
	}
	signed := func(d string) bool {
		return strings.Contains(git(d, "cat-file", "commit", "HEAD"), "-----BEGIN SSH SIGNATURE-----")
	}

	d := repo("https://github.com/acme/widgets.git")
	git(d, "commit", "-q", "--allow-empty", "-m", "feat: signed")
	if !signed(d) {
		t.Fatal("a commit in a repository of the profile's host is not signed")
	}
	git(d, "verify-commit", "HEAD")
	if out := git(d, "log", "-1", "--show-signature"); !strings.Contains(out, `Good "git" signature for alice.jones@acme.example`) || !strings.Contains(out, key.Fingerprint) {
		t.Fatalf("log --show-signature =\n%s", out)
	}
	// Every new tag is a signed one (tag.gpgSign), and a signed tag has a
	// message: -m signs, with or without -a and with an empty message too.
	for name, args := range map[string][]string{
		"v1": {"tag", "v1", "-m", "release"},
		"v2": {"tag", "-a", "v2", "-m", "release"},
		"v3": {"tag", "v3", "-m", ""},
	} {
		git(d, args...)
		if got := git(d, "cat-file", "-t", name); got != "tag" {
			t.Fatalf("git %v made a %q, want a tag object", args, got)
		}
		git(d, "verify-tag", name)
	}
	// Without a message git refuses and makes nothing, whatever stands in
	// for the editor: one that fails, one that writes nothing (what Claude
	// Code sets), and none on a terminal that cannot run one.
	for _, editor := range []string{"GIT_EDITOR=false", "GIT_EDITOR=true", "TERM=dumb"} {
		cmd := exec.Command(gitBin, "-C", d, "tag", "bare")
		cmd.Env = []string{"HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH"), editor}
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("%s: a tag without a message must be refused, got %q", editor, out)
		}
		if out, err := run(d, "rev-parse", "-q", "--verify", "refs/tags/bare"); err == nil {
			t.Fatalf("%s: a refused tag must not exist: %s", editor, out)
		}
	}
	// A lightweight tag is still there for whoever asks for it.
	git(d, "tag", "--no-sign", "light")
	if got := git(d, "cat-file", "-t", "light"); got != "commit" {
		t.Fatalf("git tag --no-sign must stay lightweight, got %q", got)
	}
	if got := git(d, "tag", "-l"); got != "light\nv1\nv2\nv3" {
		t.Fatalf("tags = %q", got)
	}

	// No remote on a profile's host: no key would be verified there.
	plain := repo("")
	git(plain, "commit", "-q", "--allow-empty", "-m", "chore: unsigned")
	if signed(plain) {
		t.Fatal("a repository without a remote on the host must stay unsigned")
	}
	if _, err := run(plain, "verify-commit", "HEAD"); err == nil {
		t.Fatal("an unsigned commit verified")
	}

	// The user's own file is above smith's: signing can be turned off.
	userFile := filepath.Join(home, ".gitconfig")
	write(userFile, []byte("[commit]\n\tgpgsign = false\n"))
	git(d, "commit", "-q", "--allow-empty", "-m", "chore: switched off")
	if signed(d) {
		t.Fatal("~/.gitconfig must be able to turn signing off")
	}
	if err := os.Remove(userFile); err != nil {
		t.Fatal(err)
	}

	// The staged files are gone while the home still includes them: the
	// commit goes through without a signature.
	for _, p := range []string{stagedConfig, stagedKey} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	git(d, "commit", "-q", "--allow-empty", "-m", "chore: no key in this run")
	if signed(d) {
		t.Fatal("a commit without the staged key cannot be signed")
	}
}
