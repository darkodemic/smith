// smith-desktop is the graphical client of smithd (ADR-0041): a window over
// the same control API as the smith command line, with the same rights. It
// opens no listening port; the page is served from the binary over the
// toolkit's own scheme, and it talks to this process through the bound
// services of package services, never to the daemon itself.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/darkodemic/smith/desktop/runtimeguard"
	"github.com/darkodemic/smith/desktop/services"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/version"
)

//go:embed all:frontend/dist
var assets embed.FS

// contentSecurityPolicy is the policy of ADR-0041 D6: scripts and styles
// from the binary only, no remote origin at all, no inline script, no
// inline <style> element. Inline style attributes are allowed, because the
// component primitives position popovers and menus that way; an attribute
// cannot call a binding.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; style-src-attr 'unsafe-inline'; " +
	"img-src 'self'; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// applicationID names the application to the desktop: the Wayland app id,
// the desktop entry and the single-instance lock derive from it.
const applicationID = "io.github.darkodemic.SmithDesktop"

func init() {
	// Registering the event types gives the frontend typed events.
	application.RegisterEvent[services.FleetSnapshot](services.EventFleet)
	application.RegisterEvent[services.Progress](services.EventProgress)
}

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		_, _ = os.Stdout.WriteString("smith-desktop " + version.String() + "\n")
		return
	}

	var app *application.App
	core := services.NewCore(services.Options{
		ConfigPath: os.Getenv("SMITH_CONFIG"),
		Emit: func(name string, data any) {
			if app != nil {
				app.Event.Emit(name, data)
			}
		},
	})
	// Every destructive action is confirmed here, in a native dialog, and
	// not in the page.
	ask := func(ctx context.Context, c services.Confirmation) (bool, error) { return confirm(ctx, app, c) }
	// The token page of a forge opens in the person's browser, never in
	// this window. The service derives the address; see OpenForgePage.
	browse := func(url string) error {
		if app == nil {
			return errors.New("the application is not running yet")
		}
		return app.Browser.OpenURL(url)
	}
	profiles := services.NewProfiles(core, ask, browse)
	actions := services.NewActions(core, ask)
	// A file or a folder of this device is chosen by the person in a
	// dialog of the operating system, never named by the page.
	services.UseFileDialogs(actions, fileDialogs{app: func() *application.App { return app }})
	bound := []application.Service{
		application.NewService(services.NewFleet(core)),
		application.NewService(services.NewHost(core, ask)),
		application.NewService(actions),
		application.NewService(services.NewProjects(core, ask)),
		application.NewService(profiles),
		application.NewService(services.NewSetups(core, ask)),
		application.NewService(services.NewAccess(core, ask)),
		application.NewService(services.NewRemotes(core, ask)),
	}
	// The self-test reports what the page sees to the terminal that started
	// the application; it is bound only when asked for (see selftest.go).
	if st := newSelftest(); st != nil {
		bound = append(bound, application.NewService(st))
	}

	app = application.New(application.Options{
		Name:        "Smith",
		Description: "Graphical client of smithd",
		Services:    bound,
		// A bound method fails with a services.Error; the frontend gets its
		// Problem as JSON and shows the message with the remediation.
		MarshalError: marshalError,
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
			// This handler is the outermost one: it sees a request of the
			// page before the toolkit's own runtime does, and lets only
			// the calls of the bound services through (runtimeguard).
			Middleware: func(next http.Handler) http.Handler {
				guarded := runtimeguard.Middleware(next)
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
					w.Header().Set("X-Content-Type-Options", "nosniff")
					guarded.ServeHTTP(w, r)
				})
			},
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: applicationID,
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				if w := app.Window.Current(); w != nil {
					w.Show()
					w.Focus()
				}
			},
		},
		Linux: application.LinuxOptions{ProgramName: applicationID},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "main",
		Title:            "Smith",
		Width:            1200,
		Height:           780,
		MinWidth:         880,
		MinHeight:        560,
		BackgroundColour: application.NewRGB(15, 16, 18),
		URL:              startURL(),
	})

	// Nothing is read from the daemon while nobody looks at the window
	// (ADR-0031 D4).
	for event, visible := range map[events.WindowEventType]bool{
		events.Common.WindowMinimise:   false,
		events.Common.WindowHide:       false,
		events.Common.WindowUnMinimise: true,
		events.Common.WindowShow:       true,
	} {
		window.OnWindowEvent(event, func(*application.WindowEvent) { core.SetVisible(visible) })
	}

	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		core.Start(app.Context())
	})
	app.OnShutdown(core.Stop)
	// A subscription login that still runs ends with the application.
	app.OnShutdown(func() { services.StopLogins(profiles) })
	// So does every forwarded port the application holds.
	app.OnShutdown(func() { services.StopForwards(actions) })

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

// choosing is held while a file dialog is open: there is one at a time, as
// with a confirmation.
var choosing sync.Mutex

// fileDialogs asks the person for files and folders of this device in the
// dialogs of the operating system. A dialog the person closed answers
// with nothing.
type fileDialogs struct {
	app func() *application.App
}

func (f fileDialogs) dialog(title string) (*application.OpenFileDialogStruct, func(), error) {
	app := f.app()
	if app == nil {
		return nil, nil, errors.New("the application is not running yet")
	}
	if !choosing.TryLock() {
		return nil, nil, ops.New(ops.CategoryConflict, "another file dialog is open").WithRemediation("choose there first, then repeat the action")
	}
	d := app.Dialog.OpenFile().SetTitle(title)
	if w := app.Window.Current(); w != nil {
		d.AttachToWindow(w)
	}
	return d, choosing.Unlock, nil
}

// Files asks for one or more files.
func (f fileDialogs) Files(title string) ([]string, error) {
	d, done, err := f.dialog(title)
	if err != nil {
		return nil, err
	}
	defer done()
	return d.CanChooseFiles(true).CanChooseDirectories(false).PromptForMultipleSelection()
}

// Folder asks for one folder, which the person may make in the dialog.
func (f fileDialogs) Folder(title string) (string, error) {
	d, done, err := f.dialog(title)
	if err != nil {
		return "", err
	}
	defer done()
	return d.CanChooseFiles(false).CanChooseDirectories(true).CanCreateDirectories(true).PromptForSingleSelection()
}

// File asks for one file.
func (f fileDialogs) File(title string) (string, error) {
	d, done, err := f.dialog(title)
	if err != nil {
		return "", err
	}
	defer done()
	return d.CanChooseFiles(true).CanChooseDirectories(false).PromptForSingleSelection()
}

// SaveFile asks for the path of a new file, suggesting name. Whether the
// dialog asks before it names a file that exists is the platform's; the
// caller never replaces one.
func (f fileDialogs) SaveFile(title, name string) (string, error) {
	app := f.app()
	if app == nil {
		return "", errors.New("the application is not running yet")
	}
	if !choosing.TryLock() {
		return "", ops.New(ops.CategoryConflict, "another file dialog is open").WithRemediation("choose there first, then repeat the action")
	}
	defer choosing.Unlock()
	d := app.Dialog.SaveFile()
	d.SetOptions(&application.SaveFileDialogOptions{Title: title, Filename: name, CanCreateDirectories: true, Window: app.Window.Current()})
	return d.PromptForSingleSelection()
}

// confirmWait is how long a confirmation dialog may stay open before the
// action it guards is given up as not confirmed.
const confirmWait = 5 * time.Minute

// confirmSettle is how long a confirmation has to be on the screen before
// its accept button counts. A click that lands on a dialog in the moment
// it appears was aimed at whatever was there before it.
const confirmSettle = 800 * time.Millisecond

// confirming is held while a confirmation is open: there is one at a time.
var confirming sync.Mutex

// confirm asks the person in a native dialog, outside the page
// (ADR-0041 D6): the page can ask for a destructive action, but nothing
// that runs in it can press this button. Cancel is the default and the
// answer to Escape; a dialog that goes away without an answer counts as no.
//
// Only one confirmation is open at a time. A second one, asked for while
// the first is on the screen, is refused instead of stacked: two dialogs
// that look alike, one over the other, are how a person confirms the one
// they did not read. An accept in the first moment after the dialog
// appeared does not count either.
func confirm(ctx context.Context, app *application.App, c services.Confirmation) (bool, error) {
	if app == nil {
		return false, nil
	}
	if !confirming.TryLock() {
		return false, ops.New(ops.CategoryConflict, "another confirmation is open").
			WithRemediation("answer it first, then repeat the action")
	}
	defer confirming.Unlock()
	shown := time.Now()
	answer := make(chan bool, 1)
	reply := func(ok bool) func() {
		return func() {
			select {
			case answer <- ok:
			default:
			}
		}
	}
	dialog := app.Dialog.Warning().SetTitle(c.Title).SetMessage(c.Message)
	cancel := dialog.AddButton("Cancel").OnClick(reply(false))
	dialog.AddButton(c.Accept).OnClick(reply(true))
	dialog.SetDefaultButton(cancel)
	dialog.SetCancelButton(cancel)
	if w := app.Window.Current(); w != nil {
		dialog.AttachToWindow(w)
	}
	go dialog.Show()
	select {
	case ok := <-answer:
		if ok && time.Since(shown) < confirmSettle {
			return false, ops.New(ops.CategoryConflict, "the confirmation was answered the moment it appeared, which is not taken as an answer").
				WithRemediation("repeat the action and read the question")
		}
		return ok, nil
	case <-ctx.Done():
		return false, nil
	case <-time.After(confirmWait):
		return false, nil
	}
}

// marshalError hands a services.Error to the frontend as its Problem. Any
// other error falls back to the toolkit's default, a plain message.
func marshalError(err error) []byte {
	var e *services.Error
	if !errors.As(err, &e) {
		return nil
	}
	data, merr := json.Marshal(e.Problem)
	if merr != nil {
		return nil
	}
	return data
}
