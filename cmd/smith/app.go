package main

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/prompt"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/localrepo"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/version"
)

// app carries the global flags and output streams for every subcommand.
type app struct {
	// setupsChecked keeps the agent setup check (ADR-0025 D3) to one run per
	// invocation, also when --all walks several sandboxes.
	setupsChecked bool
	// stdout and stderr are the streams every command writes to. Once the
	// flags are parsed they are the UI's wrapped writers, which keep the
	// animated progress line intact around any write (ADR-0020).
	stdout, stderr io.Writer
	// rawStdout and rawStderr are the streams under the UI's writers.
	rawStdout, rawStderr io.Writer
	// ui renders steps, notes, questions and errors; see app.out.
	ui *ui.UI
	// color, verbose and quiet are the global output flags.
	color          string
	verbose, quiet bool
	// uiEvents is the hidden --ui-events: this smith was started by
	// another smith, which renders its output; the UI sends every element
	// to it as an event instead (ADR-0020, amendment of 2026-10-26).
	uiEvents bool
	// cmdPath is the running command ("smith stop"), for the header.
	cmdPath string
	// pc is the project context the command announced, if any; short
	// sandbox references in the output are relative to it.
	pc *projectContext
	// stdin feeds --secret-stdin and other piped input; tests replace it.
	stdin      io.Reader
	json       bool
	configPath string
	// remote selects a registered workstation; the control channel then
	// runs through the smith-operator SSH relay instead of the local socket.
	// Typed as --remote, or resolved from SMITH_REMOTE and the device's
	// current remote (ADR-0033, resolveRemote).
	remote string
	// remoteSource says where remote came from when it was not typed:
	// remote.SourceEnv or remote.SourceFile; the header then names the
	// remote once (ADR-0033 D4). Empty for a typed --remote and for local.
	remoteSource string
	// headerDone records that the header line of this invocation is out,
	// so that the remote is announced once (app.header).
	headerDone bool
	// execFn replaces process execution in tests.
	execFn func(argv []string) error
	// sftpFn replaces the sftp batch runner of put and get in tests.
	sftpFn sftpRunner
	// gitFn and sshRunFn replace the host git and the ssh command runner
	// of the local repository transfer in tests (ADR-0019).
	gitFn    localrepo.Runner
	sshRunFn func(ctx context.Context, argv []string) (string, error)
	// setupEnv replaces the side effects of the orchestrated setup in tests
	// (ADR-0018 D9); nil means the real ones.
	setupEnv *setupEnv
	// prompt is the one prompter of this invocation, bound to promptIn;
	// see app.prompter. Every question reads through its buffered reader.
	prompt   *prompt.Prompter
	promptIn io.Reader
	// nonInteractive is the global --non-interactive: no question is asked,
	// input a question would have supplied is an error (ADR-0030 D4).
	nonInteractive bool
	// asked records that a question was answered in this invocation, so
	// that the equivalent command line is shown (app.sameAs).
	asked bool
}

// interactive reports whether this invocation may ask questions: a
// terminal on stdin, stdout and stderr, no --json and no --non-interactive
// (ADR-0030 D1, D4). Commands check it before every question whose answer
// a flag could have given.
func (a *app) interactive() bool {
	return !a.nonInteractive && !a.json && interactiveTerminal()
}

// uiEventsFlag is how a smith that starts another one asks for events in
// place of rendered output.
const uiEventsFlag = "--ui-events"

func newApp(stdout, stderr io.Writer) *app {
	return &app{stdout: stdout, stderr: stderr, stdin: os.Stdin}
}

// out returns the UI of this invocation, built on first use from the
// global flags. From then on a.stdout and a.stderr write through it. JSON
// output keeps stdout to the envelope, so the UI is quiet then: no header,
// steps or animation, only notes and questions on stderr.
func (a *app) out() *ui.UI {
	if a.ui != nil {
		return a.ui
	}
	mode, err := ui.ParseColorMode(a.color)
	if err != nil {
		mode = ui.ColorAuto
	}
	a.rawStdout, a.rawStderr = a.stdout, a.stderr
	var events io.Writer
	if a.uiEvents {
		events = a.rawStderr
	}
	a.ui = ui.New(a.rawStdout, a.rawStderr, ui.Options{Color: mode, Verbose: a.verbose, Quiet: a.quiet || a.json, InputEchoed: ui.IsTerminalReader(a.stdin), Events: events})
	a.stdout, a.stderr = a.ui.Stdout(), a.ui.Stderr()
	return a.ui
}

// checkOutputFlags validates the global output flags and builds the UI.
func (a *app) checkOutputFlags(cmd *cobra.Command) error {
	if _, err := ui.ParseColorMode(a.color); err != nil {
		return usageError(cmd, err)
	}
	if a.verbose && a.quiet {
		return usageError(cmd, ops.New(ops.CategoryInvalidInput, "--verbose and --quiet exclude each other"))
	}
	if a.uiEvents && a.json {
		return usageError(cmd, ops.New(ops.CategoryInvalidInput, "--ui-events and --json exclude each other"))
	}
	a.out()
	return nil
}

// defaultConfigPath is the configuration file read when --config is not
// given (see core.DefaultConfigPath).
func defaultConfigPath() string { return core.DefaultConfigPath() }

func (a *app) rootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "smith",
		Short:         "Persistent coding-agent sandboxes on your workstation",
		SilenceUsage:  true,
		SilenceErrors: true,
		// `smith --version` is the convention; `smith version` adds the
		// daemon's version and the skew between the two.
		Version: version.String(),
	}
	root.SetVersionTemplate("smith {{.Version}}\n")
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)
	// Unknown or malformed flags are the caller's mistake; without this they
	// surface as "internal" with exit code 1.
	root.SetFlagErrorFunc(usageError)
	root.PersistentFlags().BoolVar(&a.json, "json", false, "print machine-readable JSON")
	root.PersistentFlags().StringVar(&a.configPath, "config", defaultConfigPath(), "path to the configuration file")
	root.PersistentFlags().StringVar(&a.remote, "remote", "", "run against the registered workstation `NAME` over its SSH control channel; local means this host (default: SMITH_REMOTE, else the device's choice from smith remote use, else this host)")
	root.PersistentFlags().StringVar(&a.color, "color", string(ui.ColorAuto), "color in human output: auto (terminals, unless NO_COLOR is set), always or never")
	root.PersistentFlags().BoolVarP(&a.verbose, "verbose", "v", false, "show more: the daemon's progress messages, error categories and other details")
	root.PersistentFlags().BoolVarP(&a.quiet, "quiet", "q", false, "show less: only results, notes, questions and errors")
	root.PersistentFlags().BoolVar(&a.nonInteractive, "non-interactive", false, "never ask: take every answer from flags and arguments, and fail when one is missing (also the behaviour without a terminal and with --json)")
	// The flag is a contract between two smith processes of one build (the
	// root step of `smith install` under sudo), not something to type.
	root.PersistentFlags().BoolVar(&a.uiEvents, uiEventsFlag[2:], false, "send the human output to the smith that started this one as events, one JSON line each on stderr; it renders them (internal)")
	_ = root.PersistentFlags().MarkHidden(uiEventsFlag[2:])
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		a.cmdPath = cmd.CommandPath()
		if err := a.checkOutputFlags(cmd); err != nil {
			return err
		}
		return a.resolveRemote(cmd)
	}
	// `smith` alone: the menu of what makes sense here on a terminal, the
	// help everywhere else (ADR-0030 D5).
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if !a.interactive() {
			return cmd.Help()
		}
		return a.rootMenu(cmd)
	}
	root.AddCommand(a.versionCommand(), a.configCommand(), a.lockCommand(), a.installCommand(), a.uninstallCommand(), a.doctorCommand())
	root.AddCommand(a.upCommand(), a.initCommand())
	root.AddCommand(a.sandboxCommands()...)
	root.AddCommand(a.accessCommand(), a.sshConfigCommand(), a.sshCommand(), a.codeCommand(), a.forwardCommand(), a.attachCommand(), a.herdrCommand(), a.remoteCommand())
	root.AddCommand(a.putCommand(), a.getCommand(), a.fetchCommand(), a.egressCommand())
	root.AddCommand(a.authCommand(), a.usageCommand(), a.projectCommand(), a.agentSetupCommand(), a.reportCommand(), a.imageCommand())
	// cobra's built-in completion command (bash, zsh, fish, powershell) is
	// registered here, after every other command, instead of lazily inside
	// Execute: the unknown-command lookup in run must see it, and `smith
	// --help` must list it. `task completions` ships its output with the
	// smith package (ADR-0017 D9).
	root.InitDefaultCompletionCmd()
	a.groupCommands(root)
	a.registerCompletions(root)
	return root
}

// groupCommands arranges the root help by what the operator does (ADR-0030
// D5), instead of one alphabetical list of every command. Commands not
// named here appear under "Additional Commands".
func (a *app) groupCommands(root *cobra.Command) {
	groups := []struct {
		id, title string
		commands  []string
	}{
		{"everyday", "Everyday", []string{"up", "attach", "list", "fetch", "stop", "start", "resume", "code", "ssh"}},
		{"sandboxes", "Sandboxes", []string{"create", "destroy", "prune", "pause", "unpause", "upgrade", "inspect", "logs", "egress", "stats", "put", "get", "export", "import", "forward"}},
		{"projects", "Projects, agents and accounts", []string{"init", "project", "auth", "usage", "setup", "agent"}},
		{"host", "Host and images", []string{"install", "uninstall", "doctor", "image", "lock", "config", "gc", "reconcile", "info"}},
		{"access", "Access and remote workstations", []string{"access", "remote", "herdr", "ssh-config"}},
	}
	byName := map[string]string{}
	for _, g := range groups {
		root.AddGroup(&cobra.Group{ID: g.id, Title: g.title + ":"})
		for _, c := range g.commands {
			byName[c] = g.id
		}
	}
	for _, c := range root.Commands() {
		if id, ok := byName[c.Name()]; ok {
			c.GroupID = id
		}
	}
}

func (a *app) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the smith version, and the version of the smithd it reaches",
		Long: "The daemon is asked over the control channel with a short deadline; when it does not answer, only the client's version is printed. " +
			"A daemon of another version is reported, because the two ship together and an older daemon refuses what a newer client asks (`smith install --apply` installs the pair).",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			data := map[string]any{"version": version.Version, "commit": version.Commit, "date": version.Date}
			daemon, derr := a.daemonVersion(cmd.Context())
			if derr == nil {
				data["daemon"] = daemon
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "version", data)
			}
			if _, err := io.WriteString(a.stdout, "smith "+version.String()+"\n"); err != nil {
				return err
			}
			if derr != nil {
				return nil
			}
			if _, err := io.WriteString(a.stdout, "smithd "+daemon.Version+"\n"); err != nil {
				return err
			}
			if daemon.Version != version.Version {
				a.out().Note("the daemon runs another version than this smith; `sudo smith install --apply` installs the matching pair")
			}
			return nil
		},
	}
}

// daemonVersion asks the daemon for its version with a short deadline; an
// unreachable daemon is not an error of `smith version`.
func (a *app) daemonVersion(ctx context.Context) (controlapi.PingResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cl, err := a.connect(ctx)
	if err != nil {
		return controlapi.PingResult{}, err
	}
	defer cl.close()
	return core.Ping(ctx, cl.Session)
}

func (a *app) configCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Inspect the configuration"}
	validate := &cobra.Command{
		Use:   "validate [path]",
		Short: "Validate a configuration file and print the effective values",
		Args:  optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			path := a.configPath
			if len(args) == 1 {
				path = args[0]
			}
			cfg, err := config.Load(path)
			if err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "config", map[string]any{"path": path, "config": cfg})
			}
			a.out().KeyValues([][2]string{
				{"config", path},
				{"status", "valid"},
				{"backend", cfg.Runtime.Backend},
				{"runtime account", cfg.Runtime.Account},
				{"control endpoint", cfg.Runtime.ControlEndpoint},
				{"default profile", cfg.SandboxDefaults.Profile},
				{"default network", cfg.SandboxDefaults.Network},
				{"aggregate memory", cfg.Resources.Aggregate.MemoryHigh.String() + " high, " + cfg.Resources.Aggregate.MemoryMax.String() + " max"},
			})
			return nil
		},
	}
	cmd.AddCommand(validate)
	return cmd
}

func (a *app) lockCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "lock", Short: "Inspect the image lock"}
	verify := &cobra.Command{
		Use:   "verify [path]",
		Short: "Report unresolved pins in the image lock",
		Long:  "Exit status is precondition_failed while any entry is still PIN_REQUIRED; builds and setup refuse to proceed in that state.",
		Args:  optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			path := ""
			if len(args) == 1 {
				path = args[0]
			} else {
				cfg, err := config.Load(a.configPath)
				if err != nil {
					return ops.Coerce(err).WithRemediation("pass the lock path explicitly: smith lock verify images/versions.lock.yaml")
				}
				path = cfg.Runtime.ImageLock
			}
			lock, err := imagelock.Load(path)
			if err != nil {
				return err
			}
			pending := lock.Pending()
			if a.json {
				if err := cliout.WriteJSON(a.stdout, "lock", map[string]any{"path": path, "pending": pending, "resolved": len(pending) == 0}); err != nil {
					return err
				}
			} else {
				a.out().KeyValues([][2]string{{"lock", path}, {"image", lock.Image.Name + ":" + lock.Image.Tag}, {"pending pins", itoa(len(pending))}})
				for _, p := range pending {
					_, _ = io.WriteString(a.stdout, "  - "+p+"\n")
				}
			}
			return lock.Verify()
		},
	}
	cmd.AddCommand(verify)
	return cmd
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// Argument and flag mistakes belong to whoever typed the command, not to
// the program. Cobra returns plain errors for them, which ops.Coerce
// reports as "internal" with exit code 1: it reads like a defect in smith
// and scripts cannot tell it apart from a real internal failure. These
// wrappers give such errors the invalid-input category and exit code, and
// point at the usage line.
func usageError(cmd *cobra.Command, err error) error {
	e := ops.Wrap(ops.CategoryInvalidInput, err, err.Error())
	if cmd == nil {
		return e
	}
	return e.WithRemediation("usage: " + cmd.UseLine() + "; see `" + cmd.CommandPath() + " --help`")
}

// checkedArgs adapts a cobra validator so that its error carries a category.
func checkedArgs(v cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := v(cmd, args); err != nil {
			return usageError(cmd, err)
		}
		return nil
	}
}

func exactArgs(n int) cobra.PositionalArgs { return checkedArgs(cobra.ExactArgs(n)) }

// optionalArg accepts zero or one positional argument.
var optionalArg = checkedArgs(cobra.MaximumNArgs(1))

func minimumNArgs(n int) cobra.PositionalArgs   { return checkedArgs(cobra.MinimumNArgs(n)) }
func rangeArgs(lo, hi int) cobra.PositionalArgs { return checkedArgs(cobra.RangeArgs(lo, hi)) }
func noArgs(cmd *cobra.Command, args []string) error {
	return checkedArgs(cobra.NoArgs)(cmd, args)
}
