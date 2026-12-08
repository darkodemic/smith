package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// A forwarded port: a port of this device's loopback address that leads to
// a port inside a sandbox, for as long as the application holds it. It is
// `smith forward` of this device, held open as a child of the application.
//
// A forward opens a listener on the person's device that hands whatever
// connects to it to a sandbox, so each one is asked about in a native
// dialog. The application ends every forward when it ends.

// ForwardRow is one forwarded port.
type ForwardRow struct {
	ID      string `json:"id"`
	Sandbox string `json:"sandbox"`
	// SandboxID is the sandbox the forward was started for, which a name
	// alone does not say once it is given to another; Where the registered
	// workstation it is on, empty for the daemon of this host.
	SandboxID string `json:"sandboxId"`
	Where     string `json:"where"`
	// Local is the port on this device's loopback address; Remote the
	// port inside the sandbox.
	Local     int       `json:"local"`
	Remote    int       `json:"remote"`
	StartedAt time.Time `json:"startedAt"`
	// Ended is true once the command behind the forward ended by itself;
	// Problem says what it said then.
	Ended   bool   `json:"ended"`
	Problem string `json:"problem" redact:"secrets"`
}

// ForwardStarted is a forward that runs, or one the person declined.
type ForwardStarted struct {
	Declined bool       `json:"declined"`
	Forward  ForwardRow `json:"forward"`
}

// held is a command the application keeps running.
type held interface {
	// Stop ends the command and returns when it is gone.
	Stop()
	// Done is closed when the command ended.
	Done() <-chan struct{}
	// Said is the end of what the command printed.
	Said() string
}

// maxForwards is how many forwards the application holds at once.
const maxForwards = 16

// forwardSettle is how long a forward has to stay up before it counts as
// started: a port that is taken, or a sandbox that refuses, ends the
// command within it.
const forwardSettle = 2 * time.Second

type forwardRun struct {
	row  ForwardRow
	proc held
}

// forwards holds the forwarded ports of this run of the application.
type forwards struct {
	mu      sync.Mutex
	list    map[string]*forwardRun
	stopped bool
	// settle is how long a start waits; zero takes forwardSettle.
	settle time.Duration
}

// tail keeps the end of what a command prints.
type tail struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if over := t.buf.Len() - 4096; over > 0 {
		t.buf.Next(over)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}

type heldCommand struct {
	cmd  *exec.Cmd
	out  *tail
	done chan struct{}
}

// holdCommand starts a command and keeps it running.
func holdCommand(argv []string) (held, error) {
	// The program and every argument are settled by Forward, from names
	// and numbers that were checked.
	cmd := exec.Command(argv[0], argv[1:]...)
	out := &tail{}
	cmd.Stdout, cmd.Stderr = out, out
	endWithParent(cmd)
	h := &heldCommand{cmd: cmd, out: out, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// The command is started and waited for on one thread that does
		// nothing else: where the system ends a command with its parent,
		// "the parent" is the thread that started it, and a thread the
		// runtime retires would end the command with it.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		_ = cmd.Wait()
		close(h.done)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return h, nil
}

func (h *heldCommand) Done() <-chan struct{} { return h.done }
func (h *heldCommand) Said() string          { return h.out.String() }

// Stop asks the command to end, which lets it end what it started (the
// `smith forward` command stops its ssh), and kills it when it does not.
func (h *heldCommand) Stop() {
	_ = interrupt(h.cmd.Process)
	select {
	case <-h.done:
	case <-time.After(3 * time.Second):
		_ = h.cmd.Process.Kill()
		<-h.done
	}
}

// Forwards lists the forwarded ports this application holds, the oldest
// first, with the ones whose command ended by itself until they are
// stopped.
func (a *Actions) Forwards() []ForwardRow {
	a.forwards.mu.Lock()
	out := make([]ForwardRow, 0, len(a.forwards.list))
	for _, f := range a.forwards.list {
		out = append(out, f.row)
	}
	a.forwards.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	clean(&out)
	return out
}

// Forward forwards a port of this device's loopback address to a port
// inside a running sandbox, after a confirmation in a native dialog, and
// holds it until StopForward or the end of the application.
func (a *Actions) Forward(sandbox string, local, remotePort int) (ForwardStarted, error) {
	o := a.openers
	if o == nil || o.hold == nil {
		return ForwardStarted{}, fail(ops.New(ops.CategoryUnsupported, "this build of the application starts no program of the device"))
	}
	if hostOS() == "windows" {
		return ForwardStarted{}, fail(ops.New(ops.CategoryUnsupported, "a port is not forwarded from the application on Windows yet").
			WithRemediation("run `smith forward` in a terminal"))
	}
	// Below 1024 a port needs rights this application does not have.
	if local < 1024 || local > 65535 {
		return ForwardStarted{}, fail(ops.New(ops.CategoryInvalidInput, "the port on this device is 1024 to 65535"))
	}
	if remotePort < 1 || remotePort > 65535 {
		return ForwardStarted{}, fail(ops.New(ops.CategoryInvalidInput, "the port inside the sandbox is 1 to 65535"))
	}
	a.forwards.mu.Lock()
	switch {
	case a.forwards.stopped:
		a.forwards.mu.Unlock()
		return ForwardStarted{}, fail(ops.New(ops.CategoryPrecondition, "the application is closing"))
	case len(a.forwards.list) >= maxForwards:
		a.forwards.mu.Unlock()
		return ForwardStarted{}, fail(ops.Newf(ops.CategoryConflict, "the application holds %d forwards already", maxForwards).WithRemediation("stop one first"))
	}
	for _, f := range a.forwards.list {
		if f.row.Local == local && !f.row.Ended {
			a.forwards.mu.Unlock()
			return ForwardStarted{}, fail(ops.Newf(ops.CategoryConflict, "port %d of this device is forwarded to %s already", local, f.row.Sandbox).WithRemediation("stop that forward first, or take another port"))
		}
	}
	settle := a.forwards.settle
	a.forwards.mu.Unlock()
	if settle == 0 {
		settle = forwardSettle
	}

	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+confirmTimeout)
	defer cancel()
	remote, s, err := a.core.openNamed(ctx)
	if err != nil {
		return ForwardStarted{}, fail(err)
	}
	defer s.Close()
	d, err := client.InspectSandbox(ctx, s, sandbox, false)
	if err != nil {
		return ForwardStarted{}, fail(err)
	}
	name := d.Sandbox.Name
	if !strings.EqualFold(d.Sandbox.ObservedRuntimeState, "RUNNING") {
		return ForwardStarted{}, fail(ops.Newf(ops.CategoryPrecondition, "%s is not running", name).WithRemediation("start it first"))
	}
	argv, err := o.smith("forwards a port", remote, name, "--non-interactive", "forward")
	if err != nil {
		return ForwardStarted{}, fail(err)
	}
	ports := fmt.Sprintf("%d:%d", local, remotePort)
	argv = append(argv, ports)
	s.Release()
	ok, err := ask(a.confirm, Confirmation{
		Title: fmt.Sprintf("Forward port %d of this device to %s?", local, name),
		Message: fmt.Sprintf("On this device: `%s` listens on 127.0.0.1:%d until you stop it or the application ends, and passes whatever connects there to port %d inside the sandbox %s (%s) on %s. "+
			"A program of this device that connects to 127.0.0.1:%d then talks to the sandbox, not to anything of this device.",
			strings.Join(argv, " "), local, remotePort, name, d.Sandbox.ID, whereOf(remote), local),
		Accept: "Forward the port",
	})
	if err != nil {
		return ForwardStarted{}, fail(err)
	}
	if !ok {
		return ForwardStarted{Declined: true}, nil
	}
	if err := sameSandbox(ctx, s, name, d.Sandbox.ID); err != nil {
		return ForwardStarted{}, fail(err)
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return ForwardStarted{}, fail(ops.Wrap(ops.CategoryInternal, err, "cannot name the forward"))
	}
	proc, err := o.hold(argv)
	if err != nil {
		return ForwardStarted{}, fail(ops.Wrap(ops.CategoryBackend, err, "`smith forward` did not start"))
	}
	// A command that ends at once did not forward anything: the port is
	// taken, or the sandbox refused.
	select {
	case <-proc.Done():
		return ForwardStarted{}, fail(commandProblem("smith forward "+name+" "+ports, proc.Said(), fmt.Errorf("it ended at once")))
	case <-time.After(settle):
	}
	run := &forwardRun{row: ForwardRow{ID: hex.EncodeToString(raw), Sandbox: name, SandboxID: d.Sandbox.ID, Where: remote, Local: local, Remote: remotePort, StartedAt: time.Now()}, proc: proc}
	a.forwards.mu.Lock()
	if a.forwards.stopped {
		a.forwards.mu.Unlock()
		proc.Stop()
		return ForwardStarted{}, fail(ops.New(ops.CategoryPrecondition, "the application is closing"))
	}
	if a.forwards.list == nil {
		a.forwards.list = map[string]*forwardRun{}
	}
	a.forwards.list[run.row.ID] = run
	a.forwards.mu.Unlock()
	go func() {
		<-proc.Done()
		a.forwards.mu.Lock()
		if f := a.forwards.list[run.row.ID]; f != nil {
			f.row.Ended = true
			f.row.Problem = problemOf(commandProblem("smith forward", proc.Said(), fmt.Errorf("it ended"))).Message
		}
		a.forwards.mu.Unlock()
	}()
	out := ForwardStarted{Forward: run.row}
	clean(&out)
	return out, nil
}

// StopForward ends a forward and forgets it. One that is not held any more
// has nothing to stop.
func (a *Actions) StopForward(id string) error {
	a.forwards.mu.Lock()
	f := a.forwards.list[id]
	delete(a.forwards.list, id)
	a.forwards.mu.Unlock()
	if f != nil {
		f.proc.Stop()
	}
	return nil
}

// StopForwards ends every forward when the application ends, and lets none
// start afterwards. It is a function and not a method: every exported
// method of a bound service is a call the page can make.
func StopForwards(a *Actions) {
	a.forwards.mu.Lock()
	a.forwards.stopped = true
	list := a.forwards.list
	a.forwards.list = nil
	a.forwards.mu.Unlock()
	for _, f := range list {
		f.proc.Stop()
	}
}
