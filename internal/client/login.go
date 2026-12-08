package client

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/codexauth"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// The login of a subscription (ADR-0026, ADR-0032 D2). Smith does not
// sign in to claude.ai or ChatGPT itself: it runs the agent's own login
// command on the person's device, with the agent's configuration directory
// pointed at a private, temporary one, and takes the login that command
// leaves there to the daemon. The person's own login of that agent on the
// device is never touched.
//
// The command prints the address of the sign-in page, opens it in the
// person's browser and waits for the browser to come back to a listener on
// the loopback address. A front end with a terminal hands the terminal to
// the command (the CLI). One without (the desktop application) starts it
// here, shows the address it printed, and waits.

// Kinds of a login, by the profile kind they make.
const (
	KindCodexSubscription = "codex-subscription"
)

// LoginRequest says which login to make.
type LoginRequest struct {
	// Kind is KindClaudeSubscription or KindCodexSubscription.
	Kind string
	// Email fills in the address on the claude.ai sign-in page; SSO asks
	// for the single sign-on form. Both are for claude.ai only.
	Email string
	SSO   bool
}

// loginSpec is what differs between the two logins.
type loginSpec struct {
	program string
	args    []string
	env     func(environ []string, dir string) []string
	// hosts are the hosts a sign-in address may be on; an address the
	// command prints on another host is not handed to a front end as one.
	hosts []string
	what  string
	read  func(dir string) ([]byte, error)
}

// loginEmail is what an address to fill in on the sign-in page may look
// like. It becomes an argument of a command, which on Windows may be a
// batch file that the system runs through its command interpreter, so
// nothing that interpreter reads as its own is let through: letters,
// digits and . _ + - on both sides of one @.
var loginEmail = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}@[A-Za-z0-9][A-Za-z0-9.-]{0,189}$`)

func specOf(req LoginRequest) (*loginSpec, error) {
	switch req.Kind {
	case KindClaudeSubscription:
		args := []string{"auth", "login", "--claudeai"}
		if email := strings.TrimSpace(req.Email); email != "" {
			if !loginEmail.MatchString(email) {
				return nil, ops.New(ops.CategoryInvalidInput, "that is no email address to fill in on the sign-in page").
					WithRemediation("leave it empty and type the address on the page itself")
			}
			args = append(args, "--email", email)
		}
		if req.SSO {
			args = append(args, "--sso")
		}
		return &loginSpec{program: "claude", args: args, env: ClaudeLoginEnv, hosts: []string{"claude.ai", "claude.com", "anthropic.com"},
			what: "claude.ai", read: readClaudeLogin}, nil
	case KindCodexSubscription:
		if req.Email != "" || req.SSO {
			return nil, ops.New(ops.CategoryInvalidInput, "an email address and single sign-on belong to the claude.ai login")
		}
		return &loginSpec{program: "codex", args: []string{"login"}, env: CodexLoginEnv, hosts: []string{"openai.com", "chatgpt.com"},
			what: "ChatGPT", read: readCodexLogin}, nil
	}
	return nil, ops.Newf(ops.CategoryInvalidInput, "%q is no kind of login", req.Kind)
}

// loginEnvKept are variables of the two programs that a login needs to
// reach its provider at all and that carry no credential of the provider:
// the shell Claude Code runs with on Windows, and the certificates of a
// proxy that inspects TLS.
var loginEnvKept = map[string]bool{
	"CLAUDE_CODE_GIT_BASH_PATH": true,
	"CLAUDE_CODE_CLIENT_CERT":   true,
	"CLAUDE_CODE_CLIENT_KEY":    true,
	"CODEX_CA_CERTIFICATE":      true,
}

// ClaudeLoginEnv is the environment of `claude auth login`: the person's,
// with the configuration directory pointed at dir and nothing that would
// make Claude Code use another credential, provider or sign-in service, or
// keep the login somewhere else than dir.
//
// Every variable of Claude Code's own is dropped, not a list of known
// ones: a refresh token in the environment (CLAUDE_CODE_OAUTH_REFRESH_TOKEN)
// would finish the login with no browser and no person, and another
// storage directory (CLAUDE_SECURESTORAGE_CONFIG_DIR) would put the new
// login into the person's own files. The few in loginEnvKept stay. Names
// are compared without regard to case, as Windows reads them.
func ClaudeLoginEnv(environ []string, dir string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		k = strings.ToUpper(k)
		if !loginEnvKept[k] && (strings.HasPrefix(k, "CLAUDE_") || strings.HasPrefix(k, "ANTHROPIC_") || k == "USE_STAGING_OAUTH" || k == "USE_LOCAL_OAUTH") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "CLAUDE_CONFIG_DIR="+dir)
}

// CodexLoginEnv is the environment of `codex login`: the person's, with
// CODEX_HOME pointed at dir and nothing that would make Codex take a key
// or another home instead of signing in.
func CodexLoginEnv(environ []string, dir string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		k = strings.ToUpper(k)
		if !loginEnvKept[k] && (strings.HasPrefix(k, "OPENAI_") || strings.HasPrefix(k, "CODEX_")) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "CODEX_HOME="+dir)
}

func readClaudeLogin(dir string) ([]byte, error) {
	creds, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ops.New(ops.CategoryPrecondition, "`claude auth login` finished without leaving a claude.ai login").
			WithRemediation("sign in again and complete the login in the browser")
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read the new login")
	}
	config, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read the account of the new login")
	}
	cred, err := claudeoauth.FromFiles(creds, config)
	if err != nil {
		return nil, err
	}
	return cred.Marshal()
}

func readCodexLogin(dir string) ([]byte, error) {
	doc, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ops.New(ops.CategoryPrecondition, "`codex login` finished without leaving a login").
			WithRemediation("sign in again and complete the login in the browser")
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read the new login")
	}
	// The daemon parses it again; failing here names the problem before
	// anything is sent.
	if _, err := codexauth.Parse(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// AgentLogin is a login command that runs. It ends in Wait, which returns
// the login document, or in Cancel. Either removes its private directory.
type AgentLogin struct {
	spec   *loginSpec
	dir    string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	cancel context.CancelFunc
	// exited is closed when the command ended; exitErr is its error.
	exited  chan struct{}
	exitErr error

	mu sync.Mutex
	// address is the sign-in page the command printed, once it did;
	// found is closed then.
	address string
	found   chan struct{}
	// said are the last lines the command printed that hold no address,
	// for the reason of a login that failed.
	said    []string
	once    sync.Once
	cleaned sync.Once
	// leftover is the private directory when it could not be removed.
	leftover string
}

// loginDirMax is how old a private login directory may be before a later
// login removes it: one that the application left behind when it was
// killed. A login is bounded well below it.
const loginDirMax = time.Hour

// loginStopGrace is how long the command gets to end by itself after it
// was asked to, before it is killed.
const loginStopGrace = 3 * time.Second

// loginDirPrefix names the private directories of the logins this package
// starts. It is not the prefix of the CLI's own login directories, which
// have no time bound and must not be swept from here.
func loginDirPrefix(program string) string { return "smith-app-" + program + "-login-" }

// CheckAgentLogin says whether a login could start on this device, without
// starting it: the request is one, and the agent's command is there. A
// front end that asks the person first calls it before the question.
func CheckAgentLogin(req LoginRequest, look func(string) (string, error)) error {
	_, _, err := loginCommand(req, look)
	return err
}

// loginCommand settles what a login runs.
func loginCommand(req LoginRequest, look func(string) (string, error)) (*loginSpec, string, error) {
	spec, err := specOf(req)
	if err != nil {
		return nil, "", err
	}
	if runtime.GOOS == "darwin" && req.Kind == KindClaudeSubscription {
		// On macOS Claude Code keeps a login in the Keychain, not in the
		// files of its configuration directory: this flow would find no
		// login after a finished sign-in and leave one in the Keychain.
		return nil, "", ops.New(ops.CategoryUnsupported, "a claude.ai login cannot be made from macOS yet: Claude Code keeps it in the Keychain there, where Smith does not read it").
			WithRemediation("run `smith auth login` on the workstation itself, or make the profile from a setup token")
	}
	bin, err := look(spec.program)
	if err != nil {
		return nil, "", ops.Newf(ops.CategoryPrecondition, "the %s login runs the agent's own `%s %s`, and `%s` was not found on this device", spec.what, spec.program, strings.Join(spec.args[:1], " "), spec.program).
			WithRemediation("install it on this device and make sure it is on the PATH the application runs with, or make the profile from a device that has it")
	}
	if ext := strings.ToLower(filepath.Ext(bin)); ext == ".bat" || ext == ".cmd" {
		// A batch file is run through the system's command interpreter,
		// which reads its arguments by rules of its own.
		return nil, "", ops.Newf(ops.CategoryUnsupported, "`%s` on this device is a batch file (%s), which Smith does not run with arguments", spec.program, filepath.Base(bin)).
			WithRemediation("install the native build of " + spec.program + ", or make the profile from another device")
	}
	return spec, bin, nil
}

// StartAgentLogin starts the login command of an agent in a private
// directory. look finds the program (FindLoginProgram in production).
// Nothing is opened or sent by this package: the command itself opens the
// browser, and the caller hands the result of Wait to the daemon.
func StartAgentLogin(req LoginRequest, look func(string) (string, error)) (*AgentLogin, error) {
	spec, bin, err := loginCommand(req, look)
	if err != nil {
		return nil, err
	}
	// The directory of a login lies in the run directory of logins, which
	// holds nothing else: what a killed application left there (with a
	// sign-in finished afterwards, a login) is removed from it, and from
	// nowhere else.
	parent, err := RunDir("logins")
	if err != nil {
		return nil, err
	}
	SweepRunDir("logins", loginDirPrefix(spec.program), loginDirMax)
	dir, err := os.MkdirTemp(parent, loginDirPrefix(spec.program))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot create a private directory for the login")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, spec.args...)
	cmd.Env = spec.env(os.Environ(), dir)
	// The private directory is the working directory too: the program
	// reads project settings from where it runs, and those of the folder
	// the application was started in could set what the environment above
	// leaves out.
	cmd.Dir = dir
	// A command that is stopped is asked first, so that it can end what it
	// started (its listener, a helper); it is killed when it does not.
	cmd.Cancel = func() error { return stopProcess(cmd.Process) }
	cmd.WaitDelay = loginStopGrace
	// The command asks for a pasted code on its input when the browser
	// cannot come back to it; the input stays open for SendCode.
	stdin, err := cmd.StdinPipe()
	if err == nil {
		// The output is a pipe of this package's own, not one the command
		// runner closes at the command's exit: what the command printed
		// last is still read then.
		var out, in *os.File
		if out, in, err = os.Pipe(); err == nil {
			cmd.Stdout, cmd.Stderr = in, in
			l := &AgentLogin{spec: spec, dir: dir, cmd: cmd, stdin: stdin, cancel: cancel, exited: make(chan struct{}), found: make(chan struct{})}
			err = cmd.Start()
			_ = in.Close()
			if err == nil {
				read := make(chan struct{})
				go func() {
					l.scan(out)
					close(read)
				}()
				go func() {
					// The end of the command is its exit, not the end of
					// its output: the browser it starts inherits the pipe
					// and may hold it open for as long as it runs. What
					// the command itself printed is in the pipe by now and
					// gets a moment to be read; then the pipe is closed,
					// which ends scan.
					l.exitErr = cmd.Wait()
					select {
					case <-read:
					case <-time.After(loginDrain):
					}
					_ = out.Close()
					close(l.exited)
				}()
				return l, nil
			}
			_ = out.Close()
		}
	}
	cancel()
	_ = os.RemoveAll(dir)
	return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot start `"+spec.program+"`")
}

// loginDrain is how long the rest of the command's output is read for
// after the command ended, when something else still holds the output
// open.
const loginDrain = 500 * time.Millisecond

// loginSaidMax bounds what is kept of the command's output: its last few
// lines, each cut short.
const (
	loginSaidLines = 4
	loginSaidWidth = 160
)

// scan reads what the command prints, keeps the first sign-in address and
// the last few lines that hold no address. It reads to the end whatever
// the command prints: a line of any length is read in pieces, so the
// command never blocks on a full pipe.
func (l *AgentLogin) scan(out io.Reader) {
	r := bufio.NewReaderSize(out, 64<<10)
	continued := false
	for {
		piece, more, err := r.ReadLine()
		if len(piece) > 0 {
			l.read(string(piece), continued)
		}
		continued = more
		if err != nil {
			return
		}
	}
}

// read takes one line of the command's output, or with continued a later
// piece of a line too long to be read at once.
func (l *AgentLogin) read(line string, continued bool) {
	holdsAddress := strings.Contains(line, "://")
	for _, word := range strings.Fields(line) {
		if address := l.signInAddress(word); address != "" {
			l.once.Do(func() {
				l.mu.Lock()
				l.address = address
				l.mu.Unlock()
				close(l.found)
			})
		}
	}
	// A line with an address may carry the state of a sign-in; it is not
	// kept. What is kept is for a person to read why a login failed.
	line = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, line))
	if holdsAddress || continued || line == "" {
		return
	}
	if len(line) > loginSaidWidth {
		line = line[:loginSaidWidth]
	}
	l.mu.Lock()
	l.said = append(l.said, line)
	if len(l.said) > loginSaidLines {
		l.said = l.said[len(l.said)-loginSaidLines:]
	}
	l.mu.Unlock()
}

// signInAddress returns the address of word when it is an https address of
// a sign-in on one of the hosts the login's provider signs in on, and
// nothing otherwise. The host is plain ASCII, so that no character that
// only looks like a dot or a slash moves it elsewhere; the address is one
// of an authorization, so that a link to documentation printed first is
// not taken for it; and what is returned is the parsed address written
// out again, not the word as it came.
func (l *AgentLogin) signInAddress(word string) string {
	if !strings.HasPrefix(word, "https://") {
		return ""
	}
	u, err := url.Parse(word)
	if err != nil || u.User != nil || u.Host == "" || u.Port() != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	for _, r := range host {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-' {
			return ""
		}
	}
	q := u.Query()
	if !strings.Contains(u.Path, "authorize") && !q.Has("code_challenge") && !q.Has("client_id") {
		return ""
	}
	for _, h := range l.spec.hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			u.Host = host
			return u.String()
		}
	}
	return ""
}

// Address waits for the sign-in address the command prints and returns
// it. The command opens the address in the person's browser by itself;
// the address is for a person whose browser did not open. It is empty when
// the command printed none within the wait, which is not an error: the
// login may still finish.
func (l *AgentLogin) Address(wait time.Duration) string {
	select {
	case <-l.found:
	case <-l.exited:
	case <-time.After(wait):
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.address
}

// loginCodeMax bounds a code of the sign-in page.
const loginCodeMax = 2048

// SendCode hands the command a code the sign-in page showed, for a login
// whose browser could not come back to the command by itself. It does not
// wait on a command that reads no input.
func (l *AgentLogin) SendCode(code string) error {
	code = strings.TrimSpace(code)
	if code == "" || len(code) > loginCodeMax || strings.ContainsFunc(code, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ops.New(ops.CategoryInvalidInput, "that is no code of the sign-in page")
	}
	wrote := make(chan error, 1)
	go func() {
		_, err := io.WriteString(l.stdin, code+"\n")
		afterCodeWrite()
		wrote <- err
	}()
	select {
	case err := <-wrote:
		return codeWritten(err)
	case <-l.exited:
		// A command can read the code and end before the writer reports
		// back, so its end alone does not say the code was refused: the
		// write does. A command that ended without reading leaves no
		// reader, and the write fails at once.
		select {
		case err := <-wrote:
			return codeWritten(err)
		case <-time.After(loginStopGrace):
			return ops.New(ops.CategoryPrecondition, "the login no longer takes a code")
		}
	case <-time.After(loginStopGrace):
		return ops.New(ops.CategoryPrecondition, "the login command does not read a code now")
	}
}

// afterCodeWrite runs between the write of a code and its report; a test
// holds the writer there to replay a command that ends first.
var afterCodeWrite = func() {}

func codeWritten(err error) error {
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "the login no longer takes a code")
	}
	return nil
}

// whatItSaid is the end of the command's output, for an error.
func (l *AgentLogin) whatItSaid() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.said) == 0 {
		return ""
	}
	return " (it said: " + strings.Join(l.said, " / ") + ")"
}

// Wait waits for the command to end and returns the login document it
// left: what the daemon stores as the profile's credential. The private
// directory is removed before Wait returns, whatever happened.
func (l *AgentLogin) Wait(ctx context.Context) ([]byte, error) {
	defer l.clean()
	select {
	case <-l.exited:
	case <-ctx.Done():
		l.cancel()
		<-l.exited
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ops.New(ops.CategoryPrecondition, "the "+l.spec.what+" login was cancelled; nothing was stored")
		}
		return nil, ops.New(ops.CategoryPrecondition, "the "+l.spec.what+" login was not finished in time; nothing was stored")
	}
	if l.exitErr != nil {
		return nil, ops.New(ops.CategoryPrecondition, "`"+l.spec.program+"` did not finish the login; nothing was stored"+l.whatItSaid()).
			WithRemediation("sign in again and complete the login in the browser")
	}
	return l.spec.read(l.dir)
}

// Cancel stops the command and removes its private directory.
func (l *AgentLogin) Cancel() {
	l.cancel()
	<-l.exited
	l.clean()
}

// Leftover returns the private directory of the login when it could not be
// removed after the login ended, and nothing otherwise. A login the
// command wrote may still be in it.
func (l *AgentLogin) Leftover() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.leftover
}

func (l *AgentLogin) clean() {
	l.cleaned.Do(func() {
		l.cancel()
		_ = l.stdin.Close()
		// The files that hold a login go first and by name, so that a
		// directory that cannot be removed whole does not keep them.
		for _, name := range []string{".credentials.json", ".claude.json", "auth.json"} {
			_ = os.Remove(filepath.Join(l.dir, name))
		}
		if err := os.RemoveAll(l.dir); err != nil {
			l.mu.Lock()
			l.leftover = l.dir
			l.mu.Unlock()
		}
	})
}

// loginPlaces are where an agent's command is usually installed, for an
// application that was started without the person's shell: from a desktop
// it gets the system's PATH, which has none of them.
func loginPlaces() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	places := []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".claude", "local"), filepath.Join(home, ".npm-global", "bin")}
	if runtime.GOOS != "windows" {
		places = append(places, "/usr/local/bin", "/opt/homebrew/bin")
	}
	return places
}

// FindLoginProgram finds the command of an agent on this device: on the
// PATH, and otherwise in the places it is usually installed to.
func FindLoginProgram(name string) (string, error) {
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	for _, dir := range loginPlaces() {
		path := filepath.Join(dir, name)
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		if found, err := exec.LookPath(path); err == nil {
			return found, nil
		}
	}
	return "", exec.ErrNotFound
}

// loginTimeout bounds the call that stores a login: the daemon checks
// with the provider whose login it is.
const loginTimeout = 2 * time.Minute

func loginCredential(kind string) (string, error) {
	switch kind {
	case KindClaudeSubscription:
		return CredentialLogin, nil
	case KindCodexSubscription:
		return CredentialCodexLogin, nil
	}
	return "", ops.Newf(ops.CategoryInvalidInput, "%q is no kind of login", kind)
}

// AddLoginProfile registers a subscription profile from the login document
// of Wait. The document is sent to the daemon and not kept.
func AddLoginProfile(ctx context.Context, s *Session, kind, alias, label string, document []byte, setDefault bool) (*AuthProfile, error) {
	credential, err := loginCredential(kind)
	if err != nil {
		return nil, err
	}
	params := controlapi.AuthAddParams{Alias: alias, Kind: kind, Credential: credential, AccountLabel: label, Secret: string(document), SetDefault: setDefault}
	var out AuthProfile
	if err := s.Call(ctx, controlapi.MethodAuthAdd, params, &out, nil, loginTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReplaceLogin signs an existing subscription profile in again: the login
// document of Wait takes the place of the one the profile holds.
func ReplaceLogin(ctx context.Context, s *Session, alias string, document []byte) (*ProfileChange, error) {
	var out ProfileChange
	if err := s.Call(ctx, controlapi.MethodAuthImport, controlapi.AuthImportParams{Alias: alias, Secret: string(document)}, &out, nil, loginTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}
