import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { hostile } from "@/api/fake";
import { ApiError } from "@/api/types";
import { noMarkupCameAlive, renderApp } from "@/test/render";

describe("Sandbox screen", () => {
  it("opens from the fleet and shows the sandbox", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/");
    const table = await screen.findByTestId("fleet");
    await user.click(within(table).getByRole("link", { name: "storefront-2" }));
    expect(await screen.findByRole("tab", { name: "Overview" })).toBeInTheDocument();
    expect(api.calls).toContain("inspect storefront-2");
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("storefront-2");
    expect(screen.getByText("the workspace has uncommitted changes in storefront")).toBeInTheDocument();
    expect(screen.getByText("r8 is current")).toBeInTheDocument();
    expect(screen.getByText("900 MiB")).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("shows repositories and the task with hostile text as text", async () => {
    const user = userEvent.setup();
    const { container } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    expect(screen.getByText("https://github.com/acme/storefront.git")).toBeInTheDocument();
    expect(screen.getByText(hostile.markup)).toBeInTheDocument();
    expect(screen.getByText(`Fix the checkout total rounding. ${hostile.bold}`)).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("shows per forge host whom the commits name and whether they are signed", async () => {
    const user = userEvent.setup();
    const { container } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    const github = (await screen.findByText("github.com")).closest("li")!;
    expect(within(github).getByText("signed")).toBeInTheDocument();
    // The profile name is the person's text, shown as text.
    expect(within(github).getByText(hostile.bold)).toBeInTheDocument();
    expect(within(github).getByText("SHA256:q2Vf8kLr0bT1mX7nC4sD9eH6jA3wP5yZ0uI8oK2lN1g")).toBeInTheDocument();
    const gitlab = screen.getByText("gitlab.com").closest("li")!;
    expect(within(gitlab).getByText("not signed")).toBeInTheDocument();
    expect(within(gitlab).getByText("The profile has no signing key. One is made on the Profiles screen.")).toBeInTheDocument();
    expect(screen.getByText("Repositories on any other host")).toBeInTheDocument();
    expect(screen.getByText("given when the sandbox was created")).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("says when the signing key did not reach a running sandbox, and what a sandbox that does not run waits for", async () => {
    const user = userEvent.setup();
    const { unmount } = renderApp("/sandboxes/storefront-2");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    const github = (await screen.findByText("github.com")).closest("li")!;
    expect(within(github).getByText("not signed")).toBeInTheDocument();
    expect(within(github).getByText(/did not reach the sandbox/)).toHaveTextContent("refresh the image on the Host screen and upgrade this sandbox");
    unmount();

    renderApp("/sandboxes/docs-1");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    const stopped = (await screen.findByText("github.com")).closest("li")!;
    expect(within(stopped).getByText("at the start")).toBeInTheDocument();
    expect(within(stopped).getByText("The key is staged when the sandbox starts.")).toBeInTheDocument();
  });

  it("shows the output as preformatted text", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Output" }));
    const out = await screen.findByTestId("log-stdout");
    expect(api.calls).toContain("logs storefront-1");
    expect(out.tagName).toBe("PRE");
    expect(out.textContent).toContain(`agent: ${hostile.markup}`);
    expect(out.children).toHaveLength(0);
    expect(screen.getByTestId("log-stderr").textContent).toContain(hostile.bold);
    noMarkupCameAlive(container);
  });

  it("gives the agent another profile of its project, after showing what that does", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("button", { name: "Change the auth profile of storefront-1" }));
    const dialog = await screen.findByRole("dialog");
    // What the project was granted for claude, and its default; the forge
    // token of the project is no agent profile and is not offered.
    await waitFor(() => expect(within(within(dialog).getByLabelText("Run the agent under")).getAllByRole("option").map((o) => o.textContent)).toEqual(["the project's default", "team-max (the project's default) (in use now)", "company-gateway"]));
    const plan = await within(dialog).findByTestId("switch-plan");
    await waitFor(() => expect(api.calls).toContain("switchPlan storefront-1 company-gateway"));
    expect(plan).toHaveTextContent("company-gateway · anthropic-gateway · https://llm.company.example");
    expect(plan).toHaveTextContent("continues the same conversation");
    expect(plan).toHaveTextContent("approve it again");
    expect(api.calls.some((c) => c.startsWith("run switch"))).toBe(false);
    // The Go side asks once more, outside the page; declined, nothing changes.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Switch…" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await screen.findByText("storefront-1: not confirmed, nothing changed")).toBeInTheDocument();
    expect((await api.inspect("storefront-1")).auth?.profile).toBe("team-max");
    api.confirms = true;
    await user.click(screen.getByRole("button", { name: "Change the auth profile of storefront-1" }));
    await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Switch…" }));
    await waitFor(() => expect(api.calls.filter((c) => c === "run switch storefront-1")).toHaveLength(2));
    expect(await screen.findByText("switched storefront-1 to company-gateway; the same conversation continues")).toBeInTheDocument();
  });

  it("sets the rotation of one sandbox apart, with the risk shown before it is turned on", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("button", { name: "Change the account rotation of storefront-1" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("This sandbox")).toHaveValue("project");
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled();
    expect(within(dialog).queryByRole("alert")).toBeNull();
    await user.selectOptions(within(dialog).getByLabelText("This sandbox"), "on");
    expect(within(dialog).getByRole("alert")).toHaveTextContent("gray zone of Anthropic's terms of use");
    await user.selectOptions(within(dialog).getByLabelText("This sandbox"), "off");
    expect(within(dialog).queryByRole("alert")).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("setRotation storefront-1 off");
    expect(await screen.findByText("(sandbox)")).toBeInTheDocument();

    // Turning it on is asked about by the Go side, outside the page: a
    // declined question leaves the dialog open and the rotation as it was.
    await user.click(screen.getByRole("button", { name: "Change the account rotation of storefront-1" }));
    const again = await screen.findByRole("dialog");
    await user.selectOptions(within(again).getByLabelText("This sandbox"), "on");
    api.confirms = false;
    await user.click(within(again).getByRole("button", { name: "Turn on…" }));
    await waitFor(() => expect(api.calls).toContain("setRotation storefront-1 on"));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect((await api.inspect("storefront-1")).rotation?.on).toBe(false);
    api.confirms = true;
    await user.click(within(again).getByRole("button", { name: "Turn on…" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect((await api.inspect("storefront-1")).rotation?.on).toBe(true);
  });

  it("shows where the sandbox went and what was refused, with host names as text", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Network" }));
    const hosts = await screen.findByTestId("egress-destinations");
    expect(api.calls).toContain("egress storefront-1");
    // A host name is what the sandbox asked for: text, whatever it is.
    expect(within(hosts).getByText(`${hostile.markup}:443`)).toBeInTheDocument();
    expect(within(hosts).getAllByRole("row")).toHaveLength(5);
    const lines = within(screen.getByTestId("egress-records")).getAllByRole("listitem");
    expect(lines).toHaveLength(6);
    expect(screen.getByText("the newest 6 of 301")).toBeInTheDocument();
    // The end of a connection is shown as that, with what it carried and
    // how long it lasted; it is not one more request that was allowed.
    expect(lines.map((l) => l.children[1]!.textContent)).toEqual(["allowed", "refused", "closed", "allowed", "closed", "allowed"]);
    expect(lines[2]!).toHaveTextContent("1.1 MiB in, 2.8 KiB out, 1m");
    expect(lines[4]!).toHaveTextContent("upstream_gone");
    expect(screen.queryByText("The record is not complete")).toBeNull();
    await user.click(screen.getByLabelText("Refused only"));
    await waitFor(() => expect(api.calls).toContain("egress storefront-1 denied"));
    await waitFor(() => expect(within(screen.getByTestId("egress-records")).getAllByRole("listitem")).toHaveLength(1));
    expect(within(screen.getByTestId("egress-records")).getByText("refused")).toBeInTheDocument();
    expect(within(screen.getByTestId("egress-records")).getByText("not_allowlisted")).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("says that the record is not complete when the daemon could not read all of it", async () => {
    const user = userEvent.setup();
    renderApp("/sandboxes/storefront-2");
    await user.click(await screen.findByRole("tab", { name: "Network" }));
    await screen.findByTestId("egress-destinations");
    expect(screen.getByText("The record is not complete")).toBeInTheDocument();
    expect(screen.getByText(/could not open an older file of the record \(egress-audit\.log\.3\)/)).toBeInTheDocument();
  });

  it("copies files in and out: the form names only the path inside the sandbox", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    const into = screen.getByRole("form", { name: "Copy files into the sandbox" });
    const out = screen.getByRole("form", { name: "Copy files out of the sandbox" });
    // No field of the form takes a path of this device: those are chosen
    // in a dialog of the operating system, by the Go side.
    expect(container.querySelectorAll('input[type="file"]')).toHaveLength(0);
    expect(within(into).getByRole("button", { name: "Choose files…" })).toBeDisabled();
    expect(within(out).getByRole("button", { name: "Choose a folder…" })).toBeDisabled();
    await user.type(within(into).getByLabelText("Into the sandbox, to"), " docs/ ");
    // Declined in the dialogs of the Go side: nothing is copied.
    api.confirms = false;
    await user.click(within(into).getByRole("button", { name: "Choose files…" }));
    expect(await screen.findByText("storefront-1: not confirmed, nothing changed")).toBeInTheDocument();
    api.confirms = true;
    await user.click(within(into).getByRole("button", { name: "Choose files…" }));
    expect(await screen.findByText("copied 2 files into storefront-1 at docs/")).toBeInTheDocument();
    expect(api.calls.filter((c) => c === "run put storefront-1 docs/")).toHaveLength(2);

    // Out: one path per line, folders only when asked for.
    await user.click(within(out).getByLabelText("Out of the sandbox"));
    await user.paste("build/report.html\n\n  logs  \n");
    await user.click(within(out).getByRole("checkbox", { name: /Folders too/ }));
    await user.click(within(out).getByRole("button", { name: "Choose a folder…" }));
    expect(await screen.findByText("copied 2 paths out of storefront-1 into /home/alice/Downloads")).toBeInTheDocument();
    expect(api.calls).toContain("run get storefront-1 build/report.html,logs recursive");
    // A copy the command refuses says what the command said, as text.
    await user.clear(within(out).getByLabelText("Out of the sandbox"));
    await user.type(within(out).getByLabelText("Out of the sandbox"), "missing.txt");
    await user.click(within(out).getByRole("button", { name: "Choose a folder…" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(`\`smith get\` failed: ${hostile.markup}`);
    noMarkupCameAlive(container);
  });

  it("exports a stopped sandbox without naming a file, and not a running one", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/sandboxes/docs-1");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    const form = screen.getByRole("form", { name: "Export the sandbox" });
    // No field takes a path of this device: the Go side opens a save dialog.
    expect(container.querySelectorAll('input[type="file"]')).toHaveLength(0);
    expect(within(form).queryByRole("textbox")).toBeNull();
    // Declined in the dialogs of the Go side: nothing is written.
    api.confirms = false;
    await user.click(within(form).getByRole("button", { name: "Export to a file…" }));
    expect(await screen.findByText("docs-1: not confirmed, nothing changed")).toBeInTheDocument();
    api.confirms = true;
    await user.click(within(form).getByRole("checkbox", { name: "The cache volume too" }));
    await user.click(within(form).getByRole("button", { name: "Export to a file…" }));
    const done = (await screen.findByText("exported docs-1 to /home/alice/docs-1.tar (48.2 MiB)")).closest("[data-state]")!;
    expect(done).toHaveTextContent("look through it before sharing it");
    expect(api.calls).toContain("run export docs-1");
    expect(api.calls).toContain("run export docs-1 with the cache");
    noMarkupCameAlive(container);
  });

  it("offers no export of a running sandbox", async () => {
    const user = userEvent.setup();
    renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    expect(screen.getByText("Only a stopped sandbox is exported.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Export to a file…" })).toBeNull();
  });

  it("offers no copy for a sandbox that does not run", async () => {
    const user = userEvent.setup();
    renderApp("/sandboxes/docs-1");
    await user.click(await screen.findByRole("tab", { name: "Workspace" }));
    expect(screen.getByText("Files are copied over SSH, which needs the sandbox running.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Choose files…" })).toBeNull();
  });

  it("lists a forward once the call says it was started, keeps the form when it was declined, and stops it", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Network" }));
    const form = await screen.findByRole("form", { name: "Forward a port" });
    expect(api.calls).toContain("forwards");
    expect(screen.queryByTestId("forwards")).toBeNull();
    expect(within(form).getByRole("button", { name: "Forward…" })).toBeDisabled();
    await user.type(within(form).getByLabelText("Port on this device"), "8080");
    await user.type(within(form).getByLabelText("Port in the sandbox"), "3000");
    // Declined outside the page: nothing is forwarded and the form stays.
    api.confirms = false;
    await user.click(within(form).getByRole("button", { name: "Forward…" }));
    await waitFor(() => expect(api.calls).toContain("forward storefront-1 8080:3000"));
    expect(screen.queryByTestId("forwards")).toBeNull();
    expect(within(form).getByLabelText("Port on this device")).toHaveValue("8080");
    api.confirms = true;
    await user.click(within(form).getByRole("button", { name: "Forward…" }));
    const list = await screen.findByTestId("forwards");
    expect(list).toHaveTextContent("127.0.0.1:8080 → 3000");
    expect(within(list).getByText("forwarding")).toBeInTheDocument();
    await waitFor(() => expect(within(form).getByLabelText("Port on this device")).toHaveValue(""));
    // The same port again is the Go side's refusal; a port that is taken
    // on the device says what the command said, as text.
    await user.type(within(form).getByLabelText("Port on this device"), "8080");
    await user.click(within(form).getByRole("button", { name: "Forward…" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("port 8080 of this device is forwarded to storefront-1 already");
    await user.clear(within(form).getByLabelText("Port on this device"));
    await user.type(within(form).getByLabelText("Port on this device"), "5432");
    await user.click(within(form).getByRole("button", { name: "Forward…" }));
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(hostile.markup));
    // An empty port in the sandbox is the same port.
    expect(api.calls).toContain("forward storefront-1 5432:5432");
    // Stopped, it is gone from the list.
    await user.click(within(screen.getByTestId("forwards")).getByRole("button", { name: "Stop the forward of port 8080" }));
    await waitFor(() => expect(screen.queryByTestId("forwards")).toBeNull());
    expect(api.calls).toContain("stopForward forward-1");
    noMarkupCameAlive(container);
  });

  it("shows every forward the application holds on the list of sandboxes, with its sandbox and daemon", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/sandboxes/storefront-1");
    await user.click(await screen.findByRole("tab", { name: "Network" }));
    const form = await screen.findByRole("form", { name: "Forward a port" });
    await user.type(within(form).getByLabelText("Port on this device"), "8080");
    await user.click(within(form).getByRole("button", { name: "Forward…" }));
    await screen.findByTestId("forwards");
    // A forward of a sandbox with the same name that is another sandbox is
    // not this sandbox's.
    const rows = await api.forwards();
    rows.push({ ...rows[0]!, id: "forward-other", sandboxId: "another-sandbox-of-the-name", where: "devbox", local: 9090 });
    // Away from the sandbox, the forwards are still in sight.
    await user.click(screen.getByRole("link", { name: "Sandboxes" }));
    const held = await screen.findByTestId("held-forwards");
    expect(held).toHaveTextContent("127.0.0.1:8080 → 8080");
    expect(held).toHaveTextContent("into storefront-1 on this host");
    expect(held).toHaveTextContent("into storefront-1 on workstation devbox");
    await user.click(within(held).getByRole("button", { name: "Stop the forward of port 8080" }));
    await waitFor(() => expect(screen.getByTestId("held-forwards")).not.toHaveTextContent("127.0.0.1:8080"));
    expect(api.calls).toContain("stopForward forward-1");
  });

  it("says so when the daemon keeps no network record", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/sandboxes/storefront-1");
    api.egress = async () => {
      throw new ApiError({ category: "precondition_failed", message: "this daemon runs without the egress proxy, so there is no egress audit log", remediation: "" });
    };
    await user.click(await screen.findByRole("tab", { name: "Network" }));
    expect(await screen.findByText("No network record to show")).toBeInTheDocument();
    expect(screen.getByText("this daemon runs without the egress proxy, so there is no egress audit log")).toBeInTheDocument();
  });

  it("explains why a sandbox that does not run has no output", async () => {
    const user = userEvent.setup();
    renderApp("/sandboxes/docs-1");
    await user.click(await screen.findByRole("tab", { name: "Output" }));
    expect(await screen.findByText("No output to show")).toBeInTheDocument();
    expect(screen.getByText("start the sandbox first; logs of a destroyed runtime are gone")).toBeInTheDocument();
  });

  it("reports a sandbox that does not exist, and a hostile name in the address stays text", async () => {
    const { container } = renderApp(`/sandboxes/${encodeURIComponent(hostile.bold)}x`);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The sandbox could not be read");
    expect(alert).toHaveTextContent(`sandbox ${hostile.bold}x not found`);
    noMarkupCameAlive(container);
  });
});
