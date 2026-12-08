package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/setup"
)

// setupClient is the operator-side install step: an SSH key with the name
// ssh-config expects, and the Include line the operator adds by hand.
func (a *app) setupClient(ctx context.Context, f setupFlags, stdin io.Reader) error {
	if os.Geteuid() == 0 {
		return ops.New(ops.CategoryUnauthorized, "install --client runs as the operator, not as root")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot determine the home directory")
	}
	u := a.out()
	keyPath := filepath.Join(home, ".ssh", "id_ed25519_smith")
	_, privErr := os.Stat(keyPath)
	_, pubErr := os.Stat(keyPath + ".pub")
	switch {
	case privErr == nil:
		u.Info(tildePath(keyPath) + " exists; keeping it")
	case pubErr == nil:
		// Only the public half on disk: the private key lives in an SSH
		// agent or on a hardware token. ssh_config(5)
		// resolves IdentityFile through the .pub in that case, so the alias
		// file works unchanged. Generating a new pair here would silently
		// replace the key the operator registered.
		u.Info(tildePath(keyPath) + ".pub exists without a private key; treating the key as held by your SSH agent and keeping it")
	default:
		keygen, err := exec.LookPath("ssh-keygen")
		if err != nil {
			return ops.New(ops.CategoryPrecondition, "ssh-keygen is not on PATH").WithRemediation("install OpenSSH client tools")
		}
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot create ~/.ssh")
		}
		host, _ := os.Hostname()
		if f.nonInteractive {
			u.Note("no SSH key yet: --non-interactive does not run ssh-keygen")
			u.Detail(fmt.Sprintf("would run: ssh-keygen -t ed25519 -f %s -C smith-%s (interactive passphrase prompt)", keyPath, host))
		} else {
			u.Instruction("generating "+tildePath(keyPath)+" (Ed25519); choose a passphrase when ssh-keygen asks", "")
			cmd := exec.Command(keygen, "-t", "ed25519", "-f", keyPath, "-C", "smith-"+host)
			// ssh-keygen asks for the passphrase and draws the key's
			// randomart on the terminal itself.
			cmd.Stdin = os.Stdin
			cmd.Stdout, cmd.Stderr = a.terminalStreams()
			if r, ok := stdin.(*os.File); ok {
				cmd.Stdin = r
			}
			if err := cmd.Run(); err != nil {
				return ops.Wrap(ops.CategoryBackend, err, "ssh-keygen failed")
			}
			u.Step(ui.OK, "generated "+tildePath(keyPath))
		}
	}
	tilde, abs := "~/.ssh/smith.conf", filepath.Join(home, ".ssh", "smith.conf")
	if f.noSSHConfig {
		u.Instruction("add this line once at the top of ~/.ssh/config (--no-ssh-config: not edited)", "Include "+tilde)
	} else if err := a.ensureSSHConfigInclude(home, tilde, abs); err != nil {
		return err
	}
	// Shell completion is a convenience: a file it cannot read or write is
	// reported, and the key registration after it still runs.
	if err := a.offerShellCompletion(f, home, stdin); err != nil {
		u.Note("shell completion is not set up: " + ops.Coerce(err).Message)
	}
	a.reportHerdrMachines(ctx)
	return a.offerKeyRegistration(ctx, f, keyPath+".pub", stdin)
}

// reportHerdrMachines says whether the sandboxes show up as machines in
// the operator's clients on this device: the saved machines of the local
// herdr (ADR-0028) and the machines of the local hc (ADR-0038 D8). Nothing
// is asked: the sync is on unless the operator turned it off on this
// device (ADR-0028 D5, amended), and `smith herdr off` is the switch.
// Without either client there is nothing to report.
func (a *app) reportHerdrMachines(ctx context.Context) {
	var clients []string
	if _, _, _, err := herdrLocal(ctx); err == nil {
		clients = append(clients, "Herdr")
	}
	if _, _, ok := herdrCoreCLI(); ok && os.Geteuid() != 0 {
		clients = append(clients, "hc")
	}
	if len(clients) == 0 {
		return
	}
	names := strings.Join(clients, " and ")
	switch {
	case !herdrSyncOn():
		a.out().Info("sandboxes stay out of " + names + " on this device; `smith herdr on` changes that")
	case requireHerdrInclude() != nil:
		a.out().Note("sandboxes show up as " + names + " machines once ~/.ssh/config has the Include line above; the clients resolve their aliases through it")
	default:
		a.out().Step(ui.OK, "sandboxes show up as "+names+" machines; `smith herdr off` stops that")
	}
}

// ensureSSHConfigInclude gives ~/.ssh/config the fenced Include of the alias
// file (ADR-0014: setup owns one fenced block in a shared file and nothing
// else). herdr and VS Code read ~/.ssh/config themselves, so without the
// Include the sandbox aliases resolve for `smith ssh` only.
func (a *app) ensureSSHConfigInclude(home, tilde, abs string) error {
	u := a.out()
	path := filepath.Join(home, ".ssh", "config")
	content, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+path)
	}
	out, action := setup.EnsureSSHInclude(string(content), tilde, abs)
	if action == setup.IncludePresent {
		u.Info(tildePath(path) + " already includes " + tilde + " inside the smith fence")
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create ~/.ssh")
	}
	if err := atomicfile.Write(path, []byte(out), 0o600); err != nil {
		return err
	}
	if action == setup.IncludeFenced {
		u.Step(ui.OK, "your existing Include of "+tilde+" in "+tildePath(path)+" is now inside the smith fence")
		u.Detail("so `smith uninstall --client` can remove it")
		return nil
	}
	u.Step(ui.OK, "added a fenced Include of "+tilde+" at the top of "+tildePath(path))
	u.Detail("`--no-ssh-config` skips this")
	return nil
}

func (a *app) answers(f setupFlags, facts *hostfacts.Facts, lock *imagelock.Lock, saved *reviewedPlan, stdin io.Reader) (setup.Answers, error) {
	// Without any answer flag, the reviewed plan supplies the answers: for
	// --apply and --reapply verbatim, for a new interactive plan as the
	// defaults.
	noFlags := f.remoteAccess == "" && f.iface == "" && f.gatewayHost == "" && f.herdr == "" && f.adapters == ""
	if noFlags && saved != nil && (f.apply || f.nonInteractive || f.reapply) {
		def := saved.Answers
		if err := def.Validate(facts); err != nil {
			return def, err
		}
		return def, nil
	}
	adapters, err := setup.ParseAdapters(f.adapters)
	if err != nil {
		return setup.Answers{}, err
	}
	remote, err := parseYesNo("remote-access", f.remoteAccess)
	if err != nil {
		return setup.Answers{}, err
	}
	herdr, err := parseYesNo("herdr", f.herdr)
	if err != nil {
		return setup.Answers{}, err
	}
	def := setup.Answers{RemoteAccess: remote, Interface: f.iface, GatewayHost: f.gatewayHost, InstallHerdr: herdr, Adapters: adapters}
	if f.nonInteractive || f.apply {
		if f.remoteAccess == "" && f.apply {
			return def, ops.New(ops.CategoryInvalidInput, "--apply needs the answers of the reviewed plan, and no saved plan was found").
				WithRemediation("run `smith install` as the operator to review and save the plan, or pass --remote-access and the other answer flags")
		}
		if err := def.Validate(facts); err != nil {
			return def, err
		}
		return def, nil
	}
	if noFlags && saved != nil {
		def = saved.Answers
	}
	if def.GatewayHost == "" {
		if h, err := os.Hostname(); err == nil {
			def.GatewayHost = h
		}
	}
	return setup.Ask(a.prompter(stdin), facts, lock, def)
}

// herdrFlow downloads the official installer, shows it for review and runs
// it only after explicit confirmation, as the operator.
func (a *app) herdrFlow(ctx context.Context, lock *imagelock.Lock, pinned bool, stdin io.Reader) error {
	if os.Geteuid() == 0 {
		return ops.New(ops.CategoryUnauthorized, "the Herdr installer runs as the operator, not as root")
	}
	prompter := a.prompter(stdin)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if pinned {
		return a.herdrPinnedFlow(ctx, lock, prompter)
	}
	u := a.out()
	t := u.Begin("downloading the Herdr installer")
	file, err := setup.DownloadInstaller(ctx, &http.Client{Timeout: time.Minute}, setup.HerdrInstallerURL, os.TempDir())
	if err := t.End(err, "downloaded "+setup.HerdrInstallerURL); err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Path) }()
	u.Detail("file:   " + file.Path)
	u.Detail(fmt.Sprintf("size:   %d bytes", file.Size))
	u.Detail("sha256: " + file.SHA256)
	show, err := prompter.Confirm("Print the installer script now?", true)
	if err != nil {
		return err
	}
	if show {
		data, err := os.ReadFile(file.Path)
		if err != nil {
			return err
		}
		// The script is shown for review before it runs; control sequences
		// in it could hide lines from that review, so they are removed.
		fmt.Fprintln(a.stdout, redact.Terminal(string(data)))
	}
	home, _ := os.UserHomeDir()
	installDir := filepath.Join(home, ".local", "bin")
	ok, err := prompter.Confirm(fmt.Sprintf("Run `sh %s` with HERDR_INSTALL_DIR=%s as %s?", file.Path, installDir, currentUserName()), false)
	if err != nil {
		return err
	}
	if !ok {
		u.Info("Herdr installation skipped")
		return nil
	}
	t = u.Begin("running the Herdr installer")
	out, err := setup.RunInstaller(ctx, file.Path, installDir, os.Geteuid, setup.RunArgvEnv)
	_ = t.End(err, "ran the Herdr installer into "+installDir)
	shown := a.childWriter()
	_, _ = io.WriteString(shown, out)
	shown.Close(err != nil)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "Herdr installer failed")
	}
	if lock != nil {
		if h, ok := lock.Components["herdr"]; ok {
			installed := hostfacts.ParseVersion(runVersion(ctx, filepath.Join(installDir, "herdr")))
			switch {
			case setup.CompareVersion(installed, h.Version) == setup.VersionEqual:
				u.Step(ui.OK, "herdr "+installed+" matches the image pin")
			case setup.HerdrRemoteCompatible(installed, h.Version):
				u.Step(ui.OK, "herdr "+installed+" attaches natively to the image's "+h.Version)
			default:
				if asset, ok := h.HostAsset(); ok {
					u.Note(fmt.Sprintf("installed herdr %q cannot attach natively to the image's %s; `smith attach` falls back to `ssh -tt`", installed, h.Version))
					u.Instruction("download the pinned release and verify it against the lock", asset.URL)
				} else {
					u.Note(fmt.Sprintf("installed herdr %q cannot attach natively to the image's %s, and the lock has no %s asset to point at; pin one before installing herdr on this platform",
						installed, h.Version, imagelock.HostAssetKey()))
				}
			}
		}
	}
	return nil
}

// herdrPinnedFlow replaces an installed client with the exact release the
// image lock pins, verified against the lock's SHA-256, so that `herdr
// --remote` and the sandbox server agree on the version.
func (a *app) herdrPinnedFlow(ctx context.Context, lock *imagelock.Lock, prompter *prompt.Prompter) error {
	if lock == nil {
		return ops.New(ops.CategoryPrecondition, "the pinned Herdr release needs the image lock").WithRemediation("pass --lock images/versions.lock.yaml")
	}
	comp, ok := lock.Components["herdr"]
	if !ok {
		return ops.New(ops.CategoryPrecondition, "the image lock has no herdr component")
	}
	asset, ok := comp.HostAsset()
	if !ok {
		return ops.Newf(ops.CategoryPrecondition, "the image lock has no herdr asset for %s", imagelock.HostAssetKey())
	}
	home, _ := os.UserHomeDir()
	dest := filepath.Join(home, ".local", "bin", "herdr")
	u := a.out()
	u.Info("pinned herdr " + comp.Version)
	u.Detail("url:    " + asset.URL)
	u.Detail("sha256: " + asset.SHA256)
	u.Detail("into:   " + dest)
	ok, err := prompter.Confirm("Download and install this release?", false)
	if err != nil {
		return err
	}
	if !ok {
		u.Info("Herdr replacement skipped")
		return nil
	}
	t := u.Begin("downloading herdr " + comp.Version)
	if err := setup.DownloadTo(ctx, &http.Client{Timeout: 2 * time.Minute}, setup.Download{URL: asset.URL, SHA256: asset.SHA256, Dest: dest, Mode: 0o755}); err != nil {
		t.Fail("")
		return ops.Wrap(ops.CategoryBackend, err, "pinned herdr download failed")
	}
	t.Done("herdr " + hostfacts.ParseVersion(runVersion(ctx, dest)) + " installed at " + dest)
	return nil
}

func runVersion(ctx context.Context, path string) string {
	out, _ := setup.RunArgvEnv(ctx, []string{path, "--version"}, []string{"PATH=/usr/bin:/bin"})
	return out
}

func currentUserName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "the current user"
}

// removeSSHConfigInclude strips the fenced Include from ~/.ssh/config. An
// Include the operator wrote and never let setup fence is theirs and is only
// mentioned.
func (a *app) removeSSHConfigInclude(home, tilde, abs string) error {
	path := filepath.Join(home, ".ssh", "config")
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+path)
	}
	out, removed := setup.RemoveSSHInclude(string(content), tilde, abs)
	if !removed {
		if strings.Contains(string(content), "smith.conf") {
			a.out().Note(tildePath(path) + " mentions " + tilde + " outside the smith fence; that line is yours, remove it by hand if you want it gone")
		}
		return nil
	}
	if err := atomicfile.Write(path, []byte(out), 0o600); err != nil {
		return err
	}
	a.out().Step(ui.OK, "removed the fenced Include of "+tilde+" from "+tildePath(path))
	return nil
}

// deviceName turns a hostname into a valid device name for `access key
// add` (lowercase letters, digits, '-', '_' and '.', starting with a letter
// or digit, at most 32 characters).
func deviceName(host string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(host) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.TrimLeft(b.String(), "-_.")
	if len(name) > 32 {
		name = name[:32]
	}
	if !access.ValidDeviceName(name) {
		return "workstation"
	}
	return name
}

// offerKeyRegistration is the end of the client step (ADR-0018 D8): it
// registers the operator's key for every sandbox of this host, which is
// what `smith access key add DEVICE KEY --all-sandboxes` does. It skips,
// with the manual command, when the key is already registered, when smithd
// cannot be reached (the host is not set up yet) or when the answer is no.
func (a *app) offerKeyRegistration(ctx context.Context, f setupFlags, pubPath string, stdin io.Reader) error {
	env := a.env()
	u := a.out()
	device := f.device
	if device == "" {
		host, _ := env.hostname()
		device = deviceName(host)
	} else if !access.ValidDeviceName(device) {
		return ops.New(ops.CategoryInvalidInput, "--device must be lowercase letters, digits, '-', '_' or '.', up to 32 characters")
	}
	manual := "smith access key add " + device + " " + pubPath + " --all-sandboxes"
	answer, err := parseYesNo("register-key", f.registerKey)
	if err != nil {
		return err
	}
	ask := f.registerKey == "" && !f.nonInteractive && env.terminal()
	if f.registerKey == "" && !ask {
		u.Instruction("register the key once for every sandbox", manual)
		return nil
	}
	if f.registerKey != "" && !answer {
		u.Info("key registration skipped (--register-key no)")
		u.Instruction("register it later with", manual)
		return nil
	}
	if a.remote != "" {
		u.Note("key registration is a local operator step and never runs over --remote" + remoteSourceSuffix(a.remoteSource))
		u.Instruction("on the workstation run", manual)
		return nil
	}
	pub, err := readPublicKeyFile(pubPath)
	if err != nil {
		u.Note("no public key to register yet (" + err.Error() + ")")
		u.Instruction("after it exists, run", manual)
		return nil
	}
	key, err := access.ParseDeviceKey(pub)
	if err != nil {
		return err
	}
	cl, err := a.connect(ctx)
	if err != nil {
		u.Note("smithd is not reachable, so the key is not registered yet")
		u.Detail(ops.Coerce(err).Message)
		u.Instruction("once the host is set up, run", manual)
		return nil
	}
	defer cl.close()
	var keys []controlapi.AccessKey
	if err := cl.call(ctx, controlapi.MethodAccessKeyList, nil, &keys, nil, time.Minute); err != nil {
		return err
	}
	for _, k := range keys {
		if k.Revoked || k.Fingerprint != key.Fingerprint {
			continue
		}
		u.Info("the key " + key.Fingerprint + " is already registered as device " + k.Device + " (" + scopeText(k) + ")")
		return nil
	}
	if ask {
		ok, err := a.prompter(stdin).Confirm("Register this key for all sandboxes on this host?", true)
		if err != nil {
			return err
		}
		if !ok {
			u.Info("key registration skipped")
			u.Instruction("register it later with", manual)
			return nil
		}
	}
	var added controlapi.AccessKey
	params := controlapi.AccessKeyAddParams{Device: device, PublicKey: pub, AllSandboxes: true}
	if err := cl.call(ctx, controlapi.MethodAccessKeyAdd, params, &added, nil, time.Minute); err != nil {
		if ops.CategoryOf(err) == ops.CategoryConflict {
			return ops.Coerce(err).WithRemediation("the device name " + device + " is taken by another key; choose one with --device NAME, or revoke the old key with `smith access key revoke " + device + "`")
		}
		return err
	}
	u.Step(ui.OK, "registered "+added.Fingerprint+" as device "+added.Device+" for "+scopeText(added))
	return nil
}
