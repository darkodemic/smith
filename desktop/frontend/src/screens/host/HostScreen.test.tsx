import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { fakeSnapshot, fakeTarget, hostile } from "@/api/fake";
import { noMarkupCameAlive, renderApp } from "@/test/render";

describe("Host screen", () => {
  it("shows versions, backends, the image and the read-only configuration", async () => {
    const { api, container } = renderApp("/host");
    expect(await screen.findByText("/run/smith/control.sock")).toBeInTheDocument();
    expect(api.calls).toContain("host");
    expect(screen.getByText("docker-rootless")).toBeInTheDocument();
    expect(screen.getByText("cloud-hypervisor 49.0")).toBeInTheDocument();
    expect(screen.getByText("smith-runtime:stable")).toBeInTheDocument();
    expect(screen.getByText("built with 2.1.308")).toBeInTheDocument();
    expect(screen.getByText("/etc/smith/config.yaml")).toBeInTheDocument();
    expect(screen.getByText(/is read-only here/)).toBeInTheDocument();
    // What a backend and the image say about themselves is on the screen
    // as text; the last assertion of this test is that none of it came
    // alive.
    expect(screen.getAllByText(hostile.markup).length).toBeGreaterThanOrEqual(3);
    expect(screen.getAllByText(hostile.bold).length).toBeGreaterThanOrEqual(2);
    expect(screen.getByText(`pull failed: ${hostile.markup}`)).toBeInTheDocument();
    await screen.findByTestId("unreferenced");
    // The buttons of this screen read again or ask the daemon for its own
    // maintenance; none of them changes the host configuration, which has
    // no field here at all.
    expect(screen.getAllByRole("button").map((b) => b.getAttribute("aria-label") ?? b.textContent)).toEqual(["Read again", "Check for newer versions", "Refresh now…", "Read again", "Remove…", "Compare now"]);
    expect(container.querySelectorAll("input, textarea, select")).toHaveLength(0);
    noMarkupCameAlive(container);
  });

  it("does not claim to read the configuration of a remote", async () => {
    renderApp("/host", fakeSnapshot({ target: fakeTarget({ kind: "remote", name: "devbox" }) }));
    expect(await screen.findByText(/lives on that workstation/)).toBeInTheDocument();
    expect(screen.queryByText("/etc/smith/config.yaml")).toBeNull();
  });

  it("explains a version skew between the daemon and the application", async () => {
    renderApp("/host", fakeSnapshot({ target: fakeTarget({ skew: true, daemonVersion: "v0.1.0" }) }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("smithd is v0.1.0, this application is v0.2.0.");
    expect(alert).toHaveTextContent("`smith install` installs the matching pair.");
  });

  it("checks what a refresh of the image would change, and shows a refresh as an activity, also a declined one", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/host");
    await user.click(await screen.findByRole("button", { name: "Check for newer versions" }));
    const checked = await screen.findByTestId("refresh-check");
    expect(api.calls).toContain("maintenance.refreshCheck");
    expect(api.calls).not.toContain("maintenance.refresh");
    expect(within(checked).getAllByRole("listitem")).toHaveLength(4);
    expect(checked).toHaveTextContent("2.1.326 → 2.1.332");
    expect(checked).toHaveTextContent("would move");
    // What a source said about a release is text from outside.
    expect(checked).toHaveTextContent(hostile.markup);
    expect(checked).toHaveTextContent("A refresh would move 1 of 3.");
    // The refresh runs as an activity; while it runs, a second one is not offered.
    // Declined in the dialog of the Go side: said as that, nothing ran.
    api.confirms = false;
    await user.click(screen.getByRole("button", { name: "Refresh now…" }));
    expect(await screen.findByText("the image refresh: not confirmed, nothing changed")).toBeInTheDocument();
    api.confirms = true;
    let release: () => void = () => {};
    api.hold = new Promise<void>((resolve) => (release = resolve));
    await user.click(screen.getByRole("button", { name: "Refresh now…" }));
    expect(await screen.findByRole("button", { name: "Refreshing…" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Check for newer versions" })).toBeDisabled();
    expect(await screen.findByText("claude-code: verifying 2.1.332 against Anthropic's manifest")).toBeInTheDocument();
    release();
    const done = (await screen.findByText("refreshed smith-runtime:stable; new sandboxes get it, existing ones with an upgrade")).closest("[data-state]")!;
    expect(done).toHaveTextContent("claude-code: 2.1.326 -> 2.1.332 (update)");
    expect(await screen.findByRole("button", { name: "Refresh now…" })).toBeEnabled();
    expect(api.calls.filter((c) => c === "maintenance.refresh")).toHaveLength(2);
    noMarkupCameAlive(container);
  });

  it("lists what no sandbox refers to, apart from the disk of a VM sandbox that exists, and shows what a removal did", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/host");
    const list = await screen.findByTestId("unreferenced");
    expect(api.calls).toContain("maintenance.unreferenced");
    // Three to remove, the disk of a VM sandbox that is compacted and not
    // removed, and one image that is kept, with the backend's names as text.
    expect(within(list).getAllByRole("listitem")).toHaveLength(5);
    expect(list).toHaveTextContent("of a stopped sandbox that exists; compacted in place, not removed");
    expect(list).toHaveTextContent(hostile.markup);
    expect(list).toHaveTextContent("kept for a rollback");
    api.confirms = false;
    await user.click(screen.getByRole("button", { name: "Remove…" }));
    await waitFor(() => expect(api.calls).toContain("maintenance.collect"));
    expect(within(screen.getByTestId("unreferenced")).queryByText("removed")).toBeNull();
    api.confirms = true;
    await user.click(screen.getByRole("button", { name: "Remove…" }));
    // What the removal did stays on the screen: what went, and what did
    // not with the backend's reason.
    await waitFor(() => expect(within(screen.getByTestId("unreferenced")).getAllByText("removed")).toHaveLength(2));
    expect(within(screen.getByTestId("unreferenced")).getByText("compacted")).toBeInTheDocument();
    expect(within(screen.getByTestId("unreferenced")).getByText("not removed")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Remove…" })).toBeNull();
    // Read again, the list is what is left.
    await user.click(screen.getAllByRole("button", { name: "Read again" }).at(-1)!);
    await waitFor(() => expect(within(screen.getByTestId("unreferenced")).getAllByRole("listitem")).toHaveLength(2));
    expect(screen.getByRole("button", { name: "Remove…" })).toBeEnabled();
    noMarkupCameAlive(container);
  });

  it("compares the registry with the backend and says what was not as recorded", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/host");
    await user.click(await screen.findByRole("button", { name: "Compare now" }));
    const report = await screen.findByTestId("reconcile");
    expect(api.calls).toContain("maintenance.reconcile");
    expect(report).toHaveTextContent("1 was not in the state that was recorded");
    expect(report).toHaveTextContent("2 egress tokens of sandboxes that do not run were removed");
    expect(within(report).getByText("docs-1")).toBeInTheDocument();
    expect(report).toHaveTextContent("observed FAILED; its runtime is gone");
    expect(report).toHaveTextContent(`Runtimes no sandbox owns: ${hostile.markup}`);
    noMarkupCameAlive(container);
  });

  it("is reached from the navigation", async () => {
    const user = userEvent.setup();
    renderApp("/");
    await user.click(await screen.findByRole("link", { name: "Host" }));
    expect(await screen.findByRole("heading", { level: 1, name: "Host" })).toBeInTheDocument();
  });
});
