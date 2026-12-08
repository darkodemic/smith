package services

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// The part of an agent setup that happens on the person's device: writing
// a manifest from what the device has, publishing what a manifest selects
// to the workstation, and the OAuth login of an MCP server.
//
// All three are the `smith` command's of this device (`smith setup init`,
// `smith setup push`, `smith setup oauth login`). They read files of the
// person's home directory, as the person, and what a manifest selects
// leaves the device. The application starts the command and shows what it
// printed; it reads no file of the device itself, and the window names a
// setup and nothing of the device. Every one is asked about natively.
//
// A publish has two steps, as in the CLI: what the setup takes from this
// device is shown first (`--dry-run`), and published only on a second
// call, behind its own question.

var (
	setupName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	mcpServer = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// setupRun bounds a setup command of the device; it reads files and sends
// what the workstation does not have yet.
const setupRun = 5 * time.Minute

// DeviceOutput is what a setup command of this device printed. It is the
// command's own text about the person's files: names and sizes, never
// contents.
type DeviceOutput struct {
	// Done is false when the person declined.
	Done bool `json:"done"`
	// Command is what was run, for the window to name.
	Command string `json:"command"`
	Output  string `json:"output" redact:"secrets"`
}

// outputMax bounds what of a command's output reaches the window.
const outputMax = 64 << 10

func deviceOutput(argv []string, out string) DeviceOutput {
	out = redact.Secrets(strings.TrimRight(out, "\n"))
	if len(out) > outputMax {
		out = out[:outputMax] + "\n… (cut)"
	}
	return DeviceOutput{Done: true, Command: strings.Join(argv, " "), Output: out}
}

// setupAsk is what a setup command of the device is asked about with.
type setupAsk struct {
	// question words the question; look is what the command of the look
	// printed, when the call has one.
	question func(where, command, look string) Confirmation
	// once names an agreement that is asked for once per setup and daemon
	// in a run of the application; empty asks every time.
	once string
	// needs names an agreement the call is refused without.
	needs string
	// look are the words of a command that is run before the question,
	// and whose output the question carries.
	look []string
}

// lookMax and lookLines bound the look a question can carry whole; a
// setup whose look is longer is not published from the application.
const (
	lookMax   = 4000
	lookLines = 80
)

// setupCommand settles a `smith setup` invocation for the daemon in
// effect, asks the person, and runs it to its end.
func (st *Setups) setupCommand(name string, how setupAsk, words ...string) (DeviceOutput, error) {
	o := st.openers
	if o == nil {
		return DeviceOutput{}, fail(ops.New(ops.CategoryUnsupported, "this build of the application starts no program of the device"))
	}
	name = strings.TrimSpace(name)
	if !setupName.MatchString(name) {
		return DeviceOutput{}, fail(ops.New(ops.CategoryInvalidInput, "a setup name is lowercase letters, digits and '-', starting with a letter, up to 32 characters"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+confirmTimeout+2*setupRun)
	defer cancel()
	remote, s, err := st.core.openNamed(ctx)
	if err != nil {
		return DeviceOutput{}, fail(err)
	}
	defer s.Close()
	// A daemon that does not answer is found out before the person is
	// asked and before the command reads anything.
	if _, err := client.Ping(ctx, s); err != nil {
		return DeviceOutput{}, fail(err)
	}
	s.Release()
	settle := func(words ...string) ([]string, error) {
		return o.smith("reads a setup from it", remote, name, append([]string{"--non-interactive", "setup"}, words...)...)
	}
	argv, err := settle(words...)
	if err != nil {
		return DeviceOutput{}, fail(err)
	}
	command := strings.Join(argv, " ")
	// An agreement is about one setup on one daemon.
	agreed := how.once != "" && o.agreedTo(how.once, remote, name)
	looked := how.needs == "" || o.agreedTo(how.needs, remote, name)
	if !looked {
		return DeviceOutput{}, fail(ops.Newf(ops.CategoryPrecondition, "what the setup %s takes from this device was not looked at yet", name).
			WithRemediation("look at it first; the publish is asked about with what the look finds"))
	}
	look := ""
	if len(how.look) > 0 {
		// The look was agreed to in this run; it is taken again now, so
		// that the question names the files as they are.
		largv, err := settle(how.look...)
		if err != nil {
			return DeviceOutput{}, fail(err)
		}
		lctx, stop := context.WithTimeout(ctx, setupRun)
		out, more, err := o.all(lctx, largv, lookMax)
		stop()
		if err != nil {
			return DeviceOutput{}, fail(commandProblem(strings.Join(largv, " "), out, err))
		}
		// The whole of it or nothing: a question that names part of what
		// leaves the device and points at the window for the rest is not
		// a question about the rest. The look is taken from its first
		// byte, and one the command printed more of than fits is refused,
		// by what it printed and not by what is left after tidying.
		var lines []string
		for _, line := range strings.Split(redact.Secrets(out), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				lines = append(lines, line)
			}
		}
		look = strings.Join(lines, " / ")
		if more || len(lines) > lookLines {
			return DeviceOutput{}, fail(ops.Newf(ops.CategoryPrecondition, "the setup %s takes more from this device than a question can name", name).
				WithRemediation("publish it in a terminal, where all of it is shown before it is asked about: smith setup push " + name))
		}
	}
	if !agreed {
		ok, err := ask(st.confirm, how.question(whereOf(remote), command, look))
		if err != nil {
			return DeviceOutput{}, fail(err)
		}
		if !ok {
			return DeviceOutput{}, nil
		}
		if how.once != "" {
			o.agree(how.once, remote, name)
		}
	}
	rctx, stop := context.WithTimeout(ctx, setupRun)
	out, err := o.run(rctx, argv)
	stop()
	if err != nil {
		return DeviceOutput{}, fail(commandProblem(command, out, err))
	}
	res := deviceOutput(argv, out)
	clean(&res)
	return res, nil
}

// syncNote says what a setup in sync mode means for later commands.
const syncNote = "A setup in sync mode is published again, without a further question, by every later `smith attach`, `smith up` and `smith start` of this device when its files changed, a terminal opened from this application included."

// Preview shows what a setup takes from this device and what a publish
// would change, without publishing: `smith setup push NAME --dry-run`. It
// reads the files the setup's manifest selects in the person's home
// directory, so it is asked about, once per setup in a run of the
// application.
func (st *Setups) Preview(name string) (DeviceOutput, error) {
	return st.setupCommand(name, setupAsk{once: "preview", question: func(where, command, _ string) Confirmation {
		return Confirmation{
			Title: "Read what the setup " + strings.TrimSpace(name) + " takes from this device?",
			Message: "On this device: `" + command + "` reads the files that the manifest ~/.config/smith/setups/" + strings.TrimSpace(name) +
				".yaml selects in your home directory and compares them with the setup on " + where + ". Nothing is published; the names and sizes of the files are shown in the window.",
			Accept: "Read",
		}
	}}, "push", "--dry-run")
}

// Publish reads a setup from this device and publishes it to the
// workstation when it changed: `smith setup push NAME --yes`. It is asked
// about every time: what the manifest selects leaves the device, and the
// sandboxes that have the setup see it.
//
// The command's own question for a setup that is new on the workstation
// is skipped with --yes, so what that question would have shown is in this
// one: a publish is refused until the setup was looked at on this daemon
// in this run (Preview), and the look is taken again right before the
// question, which carries all of what it found; a setup whose look does
// not fit a question is published in a terminal.
func (st *Setups) Publish(name string) (DeviceOutput, error) {
	out, err := st.setupCommand(name, setupAsk{needs: "preview", look: []string{"push", "--dry-run"}, question: func(where, command, look string) Confirmation {
		return Confirmation{
			Title: "Publish the setup " + strings.TrimSpace(name) + " from this device?",
			Message: "On this device: `" + command + "` reads the files that the manifest ~/.config/smith/setups/" + strings.TrimSpace(name) +
				".yaml selects in your home directory and publishes them to " + where + " as a new revision of the setup. The files leave this device. What it takes, as read just now: " + look +
				" . Sandboxes that have the setup see the new revision: skills, agents and settings at once, instructions and MCP servers at the next start of their agent. " + syncNote,
			Accept: "Publish",
		}
	}}, "push", "--yes")
	if err == nil && out.Done {
		st.core.Wake()
	}
	return out, err
}

// InitManifest writes a setup manifest on this device from what the device
// has: `smith setup init NAME`. Nothing is published. An existing manifest
// is not written over. mode is "sync" (pushed again when the device's
// files change) or "snapshot".
func (st *Setups) InitManifest(name, mode string) (DeviceOutput, error) {
	if mode != "sync" && mode != "snapshot" {
		return DeviceOutput{}, fail(ops.New(ops.CategoryInvalidInput, "the mode of a setup is sync or snapshot"))
	}
	return st.setupCommand(name, setupAsk{question: func(_, command, _ string) Confirmation {
		q := Confirmation{
			Title: "Write a setup manifest for " + strings.TrimSpace(name) + " on this device?",
			Message: "On this device: `" + command + "` looks for your agent configuration (~/.agents, the instructions, skills, agents, hooks and portable settings under ~/.claude, ~/.codex/AGENTS.md) and writes ~/.config/smith/setups/" +
				strings.TrimSpace(name) + ".yaml with what it finds. Nothing is published, and a manifest that exists is left as it is.",
			Accept: "Write the manifest",
		}
		if mode == "sync" {
			q.Message += " The manifest is in sync mode: once the setup is published, " + strings.ToLower(syncNote[:1]) + syncNote[1:]
		}
		return q
	}}, "init", "--mode", mode)
}

// OAuthLogin starts the OAuth login of an MCP server of a setup in the
// person's terminal: `smith setup oauth login SETUP SERVER`. The command
// opens the browser, waits for it on a loopback port of this device, and
// hands the tokens to the daemon; where the browser runs elsewhere it asks
// for the address the browser ended on, which is why it has a terminal.
// It returns false when the person declined.
func (st *Setups) OAuthLogin(setup, server string) (bool, error) {
	o := st.openers
	if o == nil {
		return false, fail(ops.New(ops.CategoryUnsupported, "this build of the application starts no program of the device"))
	}
	setup, server = strings.TrimSpace(setup), strings.TrimSpace(server)
	if !setupName.MatchString(setup) || !mcpServer.MatchString(server) {
		return false, fail(ops.New(ops.CategoryInvalidInput, "that is no setup and MCP server to sign in for").
			WithRemediation("run `smith setup oauth login SETUP SERVER` in a terminal"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+confirmTimeout)
	defer cancel()
	remote, s, err := st.core.openNamed(ctx)
	if err != nil {
		return false, fail(err)
	}
	defer s.Close()
	// The setup has to be one of the workstation's: the login is for it.
	if _, err := client.ShowSetup(ctx, s, setup, false); err != nil {
		return false, fail(err)
	}
	s.Release()
	command, err := o.smith("signs in", remote, setup, "setup", "oauth", "login")
	if err != nil {
		return false, fail(err)
	}
	command = append(command, server)
	// The emulator is named for the question; what it is started with is
	// settled after the answer.
	if err := terminalPossible("", command); err != nil {
		return false, fail(err)
	}
	_, emulator, err := o.terminalCommand(command)
	if err != nil {
		return false, fail(err)
	}
	ok, err := ask(st.confirm, Confirmation{
		Title: "Sign in to the MCP server " + server + " of " + setup + "?",
		Message: "On this device: `" + strings.Join(command, " ") + "` is started in " + emulator +
			". It opens the sign-in page of the server in your browser and waits for it on a port of this device; the tokens go to the secret store of " + whereOf(remote) +
			", where agents of sandboxes with the setup " + setup + " use the server through them. A new login takes the place of the grant the setup has.",
		Accept: "Sign in",
	})
	if err != nil || !ok {
		return false, fail(err)
	}
	argv, _, err := o.terminalFor("", command)
	if err != nil {
		return false, fail(err)
	}
	if err := o.start(argv); err != nil {
		return false, fail(ops.Wrap(ops.CategoryBackend, err, "the terminal did not start"))
	}
	return true, nil
}
