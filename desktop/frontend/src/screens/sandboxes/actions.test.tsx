import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { hostile } from "@/api/fake";
import { actionsFor } from "@/lib/actions";
import { noMarkupCameAlive, renderApp } from "@/test/render";

const row = (name: string) => within(screen.getByTestId("fleet")).getByText(name).closest("tr")!;
// The runtime state is the second cell of a row; the agent's state has the same words.
const runtimeOf = (name: string) => row(name).querySelectorAll("td")[1]?.textContent;

describe("actions on a sandbox", () => {
  it("offers what the state allows", () => {
    const kinds = (runtime: string, agent = "RUNNING") => {
      const a = actionsFor({ runtime, agent });
      return [a.primary?.kind ?? "-", ...a.more.map((m) => (m.disabled ? `(${m.kind})` : m.kind))].join(" ");
    };
    expect(kinds("STOPPED")).toBe("start resume fetch upgrade remove purge");
    expect(kinds("FAILED")).toBe("start resume fetch upgrade remove purge");
    expect(kinds("RUNNING")).toBe("stop terminal editor fetch pause agent-stop upgrade disconnect (remove) (purge)");
    expect(kinds("RUNNING", "STOPPED")).toBe("stop terminal editor fetch pause agent-start upgrade disconnect (remove) (purge)");
    expect(kinds("PAUSED")).toBe("unpause stop (remove) (purge)");
    // A sandbox on its way from one state to another offers nothing.
    expect(kinds("STARTING")).toBe("-");
    expect(kinds("STOPPING")).toBe("-");
  });

  it("stops a sandbox, shows the progress as text and the result", async () => {
    const user = userEvent.setup();
    let release = () => {};
    const { api, container } = renderApp("/");
    await screen.findByTestId("fleet");
    api.hold = new Promise<void>((resolve) => (release = resolve));
    await user.click(within(row("storefront-1")).getByRole("button", { name: "Stop storefront-1" }));

    // While it runs: the row gives way to a spinner, the activity names the
    // step and the daemon's latest line, which here carries markup.
    const running = await screen.findByText("stopping storefront-1");
    expect(within(row("storefront-1")).getByRole("status")).toBeInTheDocument();
    expect(within(row("storefront-1")).queryByRole("button", { name: /Stop/ })).toBeNull();
    expect(within(running.closest("[data-state]") as HTMLElement).getByText(`runtime: ${hostile.markup}`)).toBeInTheDocument();
    noMarkupCameAlive(container);

    release();
    expect(await screen.findByText("stopped storefront-1")).toBeInTheDocument();
    expect(api.calls).toContain("run stop storefront-1");
    // The fleet follows from the snapshot the Go side pushes after the action.
    await waitFor(() => expect(runtimeOf("storefront-1")).toBe("Stopped"));
    expect(within(row("storefront-1")).getByRole("button", { name: "Start storefront-1" })).toBeInTheDocument();
  });

  it("shows what the machine sync did as a note, and can be dismissed", async () => {
    const user = userEvent.setup();
    renderApp("/");
    await screen.findByTestId("fleet");
    await user.click(within(row("docs-1")).getByRole("button", { name: "Start docs-1" }));
    const done = await screen.findByText("started docs-1");
    const entry = done.closest("[data-state]") as HTMLElement;
    expect(entry).toHaveAttribute("data-state", "done");
    expect(within(entry).getByText("added docs-1 to Herdr")).toBeInTheDocument();
    await user.click(within(entry).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText("started docs-1")).toBeNull();
  });

  it("offers the other actions in a menu and disables what needs a stop first", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    await user.click(within(row("storefront-1")).getByRole("button", { name: "More actions for storefront-1" }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getByRole("menuitem", { name: /Delete for good/ })).toHaveAttribute("aria-disabled", "true");
    expect(within(menu).getByRole("menuitem", { name: /Remove the runtime/ })).toHaveTextContent("stop it first");
    await user.click(within(menu).getByRole("menuitem", { name: "Pause" }));
    expect(await screen.findByText("paused storefront-1")).toBeInTheDocument();
    expect(api.calls).toContain("run pause storefront-1");
  });

  it("shows a refusal with what to do about it, and keeps it until dismissed", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    // The daemon is the one that refuses; the fake stands in for it here.
    api.run = async () => {
      const { ApiError } = await import("@/api/types");
      throw new ApiError({ category: "precondition_failed", message: `docs-1 was created from a folder on this device ${hostile.markup}`, remediation: "run `smith stop docs-1` to stop it" });
    };
    await user.click(within(row("docs-1")).getByRole("button", { name: "Start docs-1" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("docs-1 was created from a folder on this device");
    expect(alert).toHaveTextContent("run `smith stop docs-1` to stop it");
    expect(alert.querySelector("img")).toBeNull();
    expect(within(row("docs-1")).getByRole("button", { name: "Start docs-1" })).toBeInTheDocument();
  });

  it("keeps a failure on the screen however many actions follow it", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    const real = api.run.bind(api);
    api.run = async () => {
      const { ApiError } = await import("@/api/types");
      throw new ApiError({ category: "backend_failure", message: "the runtime did not come up", remediation: "" });
    };
    await user.click(within(row("docs-1")).getByRole("button", { name: "Start docs-1" }));
    await screen.findByRole("alert");
    api.run = real;
    for (const name of ["storefront-1", "storefront-2", "billing-api-1"]) {
      await user.click(within(row(name)).getByRole("button", { name: `Stop ${name}` }));
      await screen.findByText(`stopped ${name}`);
    }
    await user.click(within(row("storefront-3")).getByRole("button", { name: "Unpause storefront-3" }));
    await screen.findByText("unpaused storefront-3");
    await user.click(within(row("docs-1")).getByRole("button", { name: "Start docs-1" }));
    await screen.findByText("started docs-1");
    expect(screen.getByRole("alert")).toHaveTextContent("the runtime did not come up");
    // The oldest success made room; the failure did not.
    expect(screen.queryByText("stopped storefront-1")).toBeNull();
  });

  it("shows what an upgrade would do before it does it, and then runs it as an action", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    // storefront-2 runs an older image than its reference names now.
    await user.click(within(row("storefront-2")).getByRole("button", { name: "More actions for storefront-2" }));
    await user.click(await screen.findByRole("menuitem", { name: /Upgrade the image/ }));
    let dialog = await screen.findByRole("dialog");
    const plan = await within(dialog).findByTestId("upgrade-plan");
    expect(api.calls).toContain("upgradePlan storefront-2");
    expect(api.calls.some((c) => c.startsWith("run upgrade"))).toBe(false);
    expect(plan).toHaveTextContent("smith-runtime:stable");
    expect(within(plan).getAllByRole("listitem")).toHaveLength(3);
    expect(plan).not.toHaveTextContent("would only restart it");
    await user.click(within(dialog).getByRole("button", { name: "Upgrade" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(api.calls).toContain("run upgrade storefront-2"));
    expect(await screen.findByText("upgraded storefront-2")).toBeInTheDocument();
    expect(within(row("storefront-2")).queryByText("older image")).toBeNull();
    expect(api.calls.filter((c) => c.startsWith("upgradePlan"))).toHaveLength(1);

    // A sandbox on the image it already has: the dialog says the upgrade
    // would only restart it, and the button says so too.
    await user.click(within(row("docs-1")).getByRole("button", { name: "More actions for docs-1" }));
    await user.click(await screen.findByRole("menuitem", { name: /Upgrade the image/ }));
    dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByTestId("upgrade-plan")).toHaveTextContent("would only restart it");
    expect(within(dialog).getByRole("button", { name: "Restart on the same image" })).toBeEnabled();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    // A paused sandbox is not offered an upgrade: it cannot be stopped cleanly.
    await user.click(within(row("storefront-3")).getByRole("button", { name: "More actions for storefront-3" }));
    expect(screen.queryByRole("menuitem", { name: /Upgrade the image/ })).toBeNull();
    await user.keyboard("{Escape}");
    noMarkupCameAlive(container);
  });

  it("applies only the upgrade the dialog showed, and shows what a failed one had done", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    const open = async () => {
      await user.click(within(row("storefront-2")).getByRole("button", { name: "More actions for storefront-2" }));
      await user.click(await screen.findByRole("menuitem", { name: /Upgrade the image/ }));
      const dialog = await screen.findByRole("dialog");
      await within(dialog).findByTestId("upgrade-plan");
      return dialog;
    };
    // The reference moves between the look and the click: the upgrade to an
    // image nobody saw is refused, and the sandbox keeps its image.
    let dialog = await open();
    api.newImage = "sha256:0000000000000000000000000000000000000000000000000000000000000000";
    await user.click(within(dialog).getByRole("button", { name: "Upgrade" }));
    let alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("is no longer the one this question showed");
    expect(alert).toHaveTextContent("look at the upgrade again and repeat it");
    expect(within(row("storefront-2")).getByText("older image")).toBeInTheDocument();
    await user.click(within(alert).getByRole("button", { name: "Dismiss" }));

    // An upgrade the daemon rolled back: the failure says so, and the steps
    // it had done and the backup are there to read, as text.
    api.upgradeFails = true;
    dialog = await open();
    await user.click(within(dialog).getByRole("button", { name: "Upgrade" }));
    alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("was rolled back; the sandbox is on its previous image");
    expect(alert).toHaveTextContent(`start: failed (${hostile.markup})`);
    expect(alert).toHaveTextContent("rollback: done");
    expect(alert).toHaveTextContent("backup: /var/lib/smith/backups/app.tar on the workstation");
    expect(within(row("storefront-2")).getByText("older image")).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("stops and starts the sandboxes of a project together; a stop only after the native confirmation", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    const menu = async (scope: string, item: string | RegExp) => {
      await user.click(screen.getByRole("button", { name: `Actions for the sandboxes of ${scope}` }));
      await user.click(await screen.findByRole("menuitem", { name: item }));
    };
    // Sandboxes without a project have no bulk action: a project names what one takes.
    expect(screen.queryByRole("button", { name: /Actions for the sandboxes of No project/ })).toBeNull();

    api.confirms = false;
    await menu("storefront", /Stop all that run/);
    expect(await screen.findByText("storefront: not confirmed, nothing changed")).toBeInTheDocument();
    expect(runtimeOf("storefront-1")).toBe("Running");

    api.confirms = true;
    await menu("storefront", /Stop all that run/);
    expect(await screen.findByText("stopped 3 of 3 sandboxes of storefront")).toBeInTheDocument();
    expect(api.calls.filter((c) => c === "bulk stop storefront")).toHaveLength(2);
    await waitFor(() => expect(runtimeOf("storefront-3")).toBe("Stopped"));
    expect(runtimeOf("billing-api-1")).toBe("Running");

    // Nothing of the project runs now: only a start is offered, and it asks nothing.
    await user.click(screen.getByRole("button", { name: "Actions for the sandboxes of storefront" }));
    expect(await screen.findByRole("menuitem", { name: /Stop all that run/ })).toHaveAttribute("aria-disabled", "true");
    api.confirms = false;
    await user.click(screen.getByRole("menuitem", { name: "Start all that are stopped" }));
    expect(await screen.findByText("started 3 of 3 sandboxes of storefront")).toBeInTheDocument();

    // The whole fleet, from the head of the screen.
    api.confirms = true;
    await menu("the fleet", "Start all that are stopped");
    await waitFor(() => expect(api.calls).toContain("bulk start (fleet)"));
    await waitFor(() => expect(runtimeOf("docs-1")).toBe("Running"));
  });

  it("does not show a bulk action that missed a sandbox as a success, and offers one whatever the filter shows", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    api.bulkFails = ["storefront-2"];
    await user.click(screen.getByRole("button", { name: "Actions for the sandboxes of storefront" }));
    await user.click(await screen.findByRole("menuitem", { name: /Stop all that run/ }));
    const entry = (await screen.findByText("stopped 2 of 3 sandboxes of storefront")).closest("[data-state]")!;
    expect(entry).toHaveAttribute("data-state", "incomplete");
    expect(entry).toHaveTextContent(`storefront-2: ${hostile.markup}`);
    await waitFor(() => expect(runtimeOf("storefront-1")).toBe("Stopped"));
    expect(runtimeOf("storefront-2")).toBe("Running");
    // It stays until it is dismissed, like a failure.
    api.bulkFails = [];
    await user.click(within(row("docs-1")).getByRole("button", { name: "Start docs-1" }));
    await screen.findByText("started docs-1");
    await user.click(within(row("billing-api-1")).getByRole("button", { name: "Stop billing-api-1" }));
    await screen.findByText("stopped billing-api-1");
    expect(screen.getByText("stopped 2 of 3 sandboxes of storefront")).toBeInTheDocument();

    // With only the sandboxes that do not run on the screen, the menu of the project
    // still offers to stop the one that runs: it follows the project, not
    // the rows the filter left.
    await user.click(screen.getByRole("tab", { name: /Not running/ }));
    await user.click(screen.getByRole("button", { name: "Actions for the sandboxes of storefront" }));
    expect(await screen.findByRole("menuitem", { name: /Stop all that run/ })).not.toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Escape}");
    noMarkupCameAlive(container);
  });

  // Whether and when the Go side asks is its own to decide and is tested
  // there; the fake stands in for its answer. What is held here is what the
  // window offers and how it shows each outcome.
  it("offers a terminal and VS Code for a running sandbox only, and shows a declined one as not confirmed", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    const pick = async (sandbox: string, item: RegExp) => {
      await user.click(within(row(sandbox)).getByRole("button", { name: `More actions for ${sandbox}` }));
      await user.click(await screen.findByRole("menuitem", { name: item }));
    };
    api.confirms = false;
    await pick("storefront-1", /Open a terminal/);
    expect(await screen.findByText("storefront-1: not confirmed, nothing changed")).toBeInTheDocument();
    api.confirms = true;
    await pick("storefront-1", /Open a terminal/);
    expect(await screen.findByText("opened a terminal on storefront-1 in kitty")).toBeInTheDocument();
    await pick("storefront-1", /Open in VS Code/);
    expect(await screen.findByText("opened storefront-1 in VS Code")).toBeInTheDocument();
    expect(api.calls.filter((c) => c === "run terminal storefront-1")).toHaveLength(2);
    expect(api.calls).toContain("run editor storefront-1");
    // A sandbox that does not run is offered neither: nothing in it to go into.
    await user.click(within(row("docs-1")).getByRole("button", { name: "More actions for docs-1" }));
    expect(screen.queryByRole("menuitem", { name: /Open a terminal/ })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: /Open in VS Code/ })).toBeNull();
    await user.keyboard("{Escape}");
  });

  it("imports an archive without naming a file, and the new sandbox joins the fleet", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    await user.click(screen.getByRole("button", { name: "Import…" }));
    let dialog = await screen.findByRole("dialog");
    // The form has a name and a project, and no place for a file.
    expect(dialog.querySelectorAll('input[type="file"]')).toHaveLength(0);
    await user.type(within(dialog).getByLabelText("Name"), "Bad Name");
    expect(within(dialog).getByRole("button", { name: "Choose the archive…" })).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Name"));
    // Declined in the dialogs of the Go side: nothing is created.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Choose the archive…" }));
    expect(await screen.findByText("an archive: not confirmed, nothing changed")).toBeInTheDocument();
    expect(api.calls).toContain("import (the archive's name) (the archive's project)");
    api.confirms = true;
    await user.click(screen.getByRole("button", { name: "Import…" }));
    dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(within(dialog).getByLabelText("Project")).getAllByRole("option").length).toBeGreaterThan(1));
    await user.selectOptions(within(dialog).getByLabelText("Project"), "storefront");
    await user.type(within(dialog).getByLabelText("Name"), "storefront-9");
    await user.click(within(dialog).getByRole("button", { name: "Choose the archive…" }));
    const done = (await screen.findByText("created sandbox storefront-9 from storefront-7.tar")).closest("[data-state]")!;
    // What the daemon noticed about the archive is a note, as text.
    expect(done).toHaveTextContent(`the source sandbox used auth profile ${hostile.markup}`);
    expect(done).toHaveTextContent("nothing runs in it yet");
    expect(api.calls).toContain("import storefront-9 storefront");
    expect(await screen.findByRole("link", { name: "storefront-9" })).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("makes a sandbox from a folder without naming a folder, and fetches the work of one that came from a folder", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    await user.click(screen.getByRole("button", { name: "From a folder…" }));
    const dialog = await screen.findByRole("dialog");
    // The form has a project and a name, and no place for a folder.
    expect(dialog.querySelectorAll('input[type="file"]')).toHaveLength(0);
    await waitFor(() => expect(within(within(dialog).getByLabelText("Project")).getAllByRole("option").length).toBeGreaterThan(1));
    await user.selectOptions(within(dialog).getByLabelText("Project"), "storefront");
    await user.type(within(dialog).getByLabelText("Name"), "Bad Name");
    expect(within(dialog).getByRole("button", { name: "Choose the folder…" })).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Name"));
    await user.type(within(dialog).getByLabelText("Name"), "storefront-9");
    // The dialog of the Go side was closed, or its question declined.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Choose the folder…" }));
    await waitFor(() => expect(api.calls).toContain("upFromFolder storefront storefront-9"));
    expect(within(dialog).queryByTestId("folder-started")).toBeNull();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Choose the folder…" }));
    const started = await within(dialog).findByTestId("folder-started");
    expect(started).toHaveTextContent("The command runs in your terminal");
    expect(started).toHaveTextContent("/home/alice/src/storefront");
    // The project is the folder's own binding: the command gets none.
    expect(started).toHaveTextContent("smith --remote local up storefront-9");
    expect(started).not.toHaveTextContent("--project");
    // A folder that is not bound to the project the form expects is the
    // Go side's refusal, shown as text.
    await user.selectOptions(within(dialog).getByLabelText("Project"), "billing-api");
    await user.click(within(dialog).getByRole("button", { name: "Choose another folder…" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("is not bound to the project billing-api");
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    // The work of a sandbox that was made from a folder comes back with
    // what the command said, as text; another has nothing to fetch into.
    await user.click(within(row("storefront-1")).getByRole("button", { name: "More actions for storefront-1" }));
    await user.click(await screen.findByRole("menuitem", { name: /Fetch its work/ }));
    const done = (await screen.findByText("fetched the work of storefront-1")).closest("[data-state]")!;
    expect(done).toHaveTextContent("refs/remotes/smith-storefront-1/");
    expect(done).toHaveTextContent(`uncommitted changes stay in the sandbox: ${hostile.markup}`);
    await user.click(within(row("docs-1")).getByRole("button", { name: "More actions for docs-1" }));
    await user.click(await screen.findByRole("menuitem", { name: /Fetch its work/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent("docs-1 was not made from a folder of this device");
    noMarkupCameAlive(container);
  });

  it("closes the live connections of a sandbox only after the native confirmation", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findAllByTestId("fleet-row");
    const close = async () => {
      await user.click(within(row("storefront-1")).getByRole("button", { name: "More actions for storefront-1" }));
      await user.click(await screen.findByRole("menuitem", { name: /Close the live connections/ }));
    };
    api.confirms = false;
    await close();
    expect(await screen.findByText("storefront-1: not confirmed, nothing changed")).toBeInTheDocument();
    api.confirms = true;
    await close();
    expect(await screen.findByText("dropped the live connections of storefront-1")).toBeInTheDocument();
    expect(runtimeOf("storefront-1")).toBe("Running");
    // A sandbox that does not run has no connection to close.
    await user.click(within(row("docs-1")).getByRole("button", { name: "More actions for docs-1" }));
    expect(screen.queryByRole("menuitem", { name: /Close the live connections/ })).toBeNull();
  });

  it("removes a runtime only after the native confirmation, and says so when it was declined", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    api.confirms = false;
    await user.click(within(row("docs-1")).getByRole("button", { name: "More actions for docs-1" }));
    await user.click(await screen.findByRole("menuitem", { name: /Remove the runtime/ }));
    expect(await screen.findByText("docs-1: not confirmed, nothing changed")).toBeInTheDocument();
    expect(runtimeOf("docs-1")).toBe("Stopped");
    expect(api.calls).toContain("run remove docs-1");
  });

  it("deletes a sandbox only when its name was typed, with the plan it was shown", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    await user.click(within(row("docs-1")).getByRole("button", { name: "More actions for docs-1" }));
    await user.click(await screen.findByRole("menuitem", { name: /Delete for good/ }));
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByText("smith-docs-1-workspace")).toBeInTheDocument();
    const del = within(dialog).getByRole("button", { name: "Delete…" });
    expect(del).toBeDisabled();
    await user.type(within(dialog).getByRole("textbox"), "docs-2");
    expect(del).toBeDisabled();
    await user.clear(within(dialog).getByRole("textbox"));
    await user.type(within(dialog).getByRole("textbox"), "docs-1");
    expect(del).toBeEnabled();
    await user.click(del);
    expect(await screen.findByText("deleted docs-1")).toBeInTheDocument();
    expect(api.calls).toEqual(expect.arrayContaining(["purgePlan docs-1", "run purge docs-1"]));
    await waitFor(() => expect(within(screen.getByTestId("fleet")).queryByText("docs-1")).toBeNull());
  });

  it("creates a sandbox of a project with the project's agent, the next free number and the identity it showed", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    await user.click(screen.getByRole("button", { name: "New sandbox" }));
    const dialog = await screen.findByRole("dialog");
    const submit = within(dialog).getByRole("button", { name: "Create and start" });
    // Neither a name nor a project, and no agent: nothing to create yet.
    expect(submit).toBeDisabled();
    await user.type(within(dialog).getByLabelText("Name"), "scratch-2");
    expect(submit).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Name"));
    await waitFor(() => expect(within(within(dialog).getByLabelText("Project")).getAllByRole("option").length).toBe(3));
    await user.selectOptions(within(dialog).getByLabelText("Project"), "storefront");
    expect(within(dialog).getByText("The project's default: claude.")).toBeInTheDocument();
    // The identity that goes along is on the form before anything is sent.
    await waitFor(() => expect(within(dialog).getByLabelText("Git email")).toHaveValue("alice@example.com"));
    expect(within(dialog).getByText("/home/alice/.gitconfig")).toBeInTheDocument();
    await user.type(within(dialog).getByLabelText("Task"), "Fix the rounding of the checkout total.");
    expect(submit).toBeEnabled();
    await user.click(submit);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const done = await screen.findByText("started storefront-4 (claude)");
    const entry = done.closest("[data-state]") as HTMLElement;
    expect(within(entry).getByText("added storefront-4 to Herdr")).toBeInTheDocument();
    expect(within(entry).getByText("commits fall back to Alice Example <alice@example.com>")).toBeInTheDocument();
    expect(api.created).toEqual([
      { name: "", project: "storefront", agent: "", model: "", task: "Fix the rounding of the checkout total.", gitName: "Alice Example", gitEmail: "alice@example.com", start: true },
    ]);
    await waitFor(() => expect(runtimeOf("storefront-4")).toBe("Running"));
  });

  it("uses the agent of the project, not a made-up one, and guards the new sandbox while it starts", async () => {
    const user = userEvent.setup();
    let release = () => {};
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    api.hold = new Promise<void>((resolve) => (release = resolve));
    await user.click(screen.getByRole("button", { name: "New sandbox" }));
    const dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(within(dialog).getByLabelText("Project")).getAllByRole("option").length).toBe(3));
    await user.selectOptions(within(dialog).getByLabelText("Project"), "billing-api");
    await user.click(within(dialog).getByRole("button", { name: "Create and start" }));
    // The daemon named it billing-api-3; while its start runs, its row
    // offers no action.
    await screen.findByText("starting billing-api-3");
    await waitFor(() => expect(within(row("billing-api-3")).getByRole("status")).toBeInTheDocument());
    expect(within(row("billing-api-3")).queryByRole("button")).toBeNull();
    release();
    expect(await screen.findByText("started billing-api-3 (codex)")).toBeInTheDocument();
  });

  it("holds the form back for a name the daemon would refuse, and for half an identity", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    await user.click(screen.getByRole("button", { name: "New sandbox" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(within(dialog).getByLabelText("Agent"), "fake");
    const submit = within(dialog).getByRole("button", { name: "Create and start" });
    await user.type(within(dialog).getByLabelText("Name"), "42");
    expect(within(dialog).getByText(/A bare number/)).toBeInTheDocument();
    expect(submit).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Name"));
    await user.type(within(dialog).getByLabelText("Name"), "My Sandbox");
    expect(submit).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Name"));
    await user.type(within(dialog).getByLabelText("Name"), "lab-2");
    await waitFor(() => expect(submit).toBeEnabled());
    await user.clear(within(dialog).getByLabelText("Git email"));
    expect(within(dialog).getByText(/needs both a name and an email/)).toBeInTheDocument();
    expect(submit).toBeDisabled();
    // Emptying both is the choice of no identity.
    await user.clear(within(dialog).getByLabelText("Git name"));
    expect(submit).toBeEnabled();
    await user.click(submit);
    expect(await screen.findByText("no fallback git identity: the agent asks before its first commit")).toBeInTheDocument();
    expect(api.created[0]).toMatchObject({ name: "lab-2", gitName: "", gitEmail: "" });
  });

  it("creates a sandbox without a project when its agent is named, and shows a refusal", async () => {
    const user = userEvent.setup();
    renderApp("/");
    await screen.findByTestId("fleet");
    const open = async (name: string) => {
      await user.click(screen.getByRole("button", { name: "New sandbox" }));
      const dialog = await screen.findByRole("dialog");
      await user.type(within(dialog).getByLabelText("Name"), name);
      await user.selectOptions(within(dialog).getByLabelText("Agent"), "fake");
      await user.click(within(dialog).getByLabelText("Start it right away"));
      await waitFor(() => expect(within(dialog).getByRole("button", { name: "Create" })).toBeEnabled());
      await user.click(within(dialog).getByRole("button", { name: "Create" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    };
    await open("lab");
    expect(await screen.findByText("created lab")).toBeInTheDocument();
    await waitFor(() => expect(runtimeOf("lab")).toBe("Stopped"));
    await open("lab");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("sandbox lab already exists");
    expect(alert).toHaveTextContent("choose another name");
  });

  it("says that the sandbox exists when it was created and did not start", async () => {
    const user = userEvent.setup();
    renderApp("/");
    await screen.findByTestId("fleet");
    await user.click(screen.getByRole("button", { name: "New sandbox" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Name"), "probe");
    await user.selectOptions(within(dialog).getByLabelText("Agent"), "codex");
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Create and start" })).toBeEnabled());
    await user.click(within(dialog).getByRole("button", { name: "Create and start" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("probe was created and did not start");
    // It is in the fleet, and its row offers to start it.
    expect(within(row("probe")).getByRole("button", { name: "Start probe" })).toBeInTheDocument();
  });

  it("says so when the projects cannot be read, instead of offering none", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    api.projects.list = async () => {
      const { ApiError } = await import("@/api/types");
      throw new ApiError({ category: "backend_failure", message: "the registry is locked", remediation: "" });
    };
    await user.click(screen.getByRole("button", { name: "New sandbox" }));
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("The projects could not be read: the registry is locked");
  });

  it("acts from the sandbox screen too, and leaves it after a delete", async () => {
    const user = userEvent.setup();
    const { router } = renderApp("/sandboxes/docs-1");
    await screen.findByRole("tab", { name: "Overview" });
    await user.click(screen.getByRole("button", { name: "More actions for docs-1" }));
    await user.click(await screen.findByRole("menuitem", { name: /Delete for good/ }));
    const dialog = await screen.findByRole("dialog");
    await within(dialog).findByText("smith-docs-1-home");
    await user.type(within(dialog).getByRole("textbox"), "docs-1");
    await user.click(within(dialog).getByRole("button", { name: "Delete…" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/"));
    expect(await screen.findByTestId("fleet")).toBeInTheDocument();
  });
});
