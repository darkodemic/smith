import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createFakeApi, fakeSnapshot, fakeTarget, hostile } from "@/api/fake";
import type { FleetSnapshot } from "@/api/types";
import { noMarkupCameAlive, renderApp } from "@/test/render";

describe("Sandboxes screen", () => {
  it("shows the fleet grouped by project, with sandboxes without a project last", async () => {
    const { container } = renderApp("/");
    const table = await screen.findByTestId("fleet");
    const groups = within(table)
      .getAllByRole("columnheader")
      .filter((th) => th.getAttribute("scope") === "colgroup")
      .map((th) => th.textContent);
    expect(groups).toEqual([`${hostile.bold}2`, "billing-api2", "docs1", "storefront3", "No project1"]);
    expect(within(table).getAllByTestId("fleet-row")).toHaveLength(9);
    expect(screen.getByText("9 sandboxes, 4 running · This host")).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("renders hostile names, projects and profiles as text", async () => {
    const { container } = renderApp("/");
    await screen.findByTestId("fleet");
    // The markup is on the screen, character for character.
    expect(screen.getAllByText(hostile.markup).length).toBeGreaterThan(0);
    expect(screen.getByText(hostile.bold)).toBeInTheDocument();
    expect(screen.getByText(hostile.long)).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("shows usage only for sampled sandboxes and marks an older image", async () => {
    renderApp("/");
    const table = await screen.findByTestId("fleet");
    const row = (name: string) => within(table).getByText(name).closest("tr")!;
    expect(within(row("storefront-1")).getByText("37.5%")).toBeInTheDocument();
    expect(within(row("storefront-1")).getByRole("meter")).toHaveAttribute("aria-valuenow", "39");
    expect(within(row("docs-1")).queryByRole("meter")).toBeNull();
    // A limit of zero draws no bar: a share of nothing would be made up.
    expect(within(row("billing-api-1")).getByRole("meter")).toBeInTheDocument();
    expect(within(row("storefront-2")).getByText("older image")).toBeInTheDocument();
    expect(within(row("docs-1")).getByText("unconfigured")).toBeInTheDocument();
  });

  it("filters by text and by state", async () => {
    const user = userEvent.setup();
    renderApp("/");
    const table = await screen.findByTestId("fleet");
    await user.type(screen.getByPlaceholderText("Filter"), "billing");
    expect(within(table).getAllByTestId("fleet-row")).toHaveLength(2);
    await user.clear(screen.getByPlaceholderText("Filter"));
    await user.click(screen.getByRole("tab", { name: /Needs attention/ }));
    const names = within(screen.getByTestId("fleet"))
      .getAllByTestId("fleet-row")
      .map((r) => r.querySelector("a")?.textContent);
    expect(names).toEqual(["billing-api-2", "storefront-2"]);
    await user.type(screen.getByPlaceholderText("Filter"), "no-such-sandbox");
    expect(screen.getByText("Nothing matches")).toBeInTheDocument();
  });

  it("sorts by a column when its header is clicked", async () => {
    const user = userEvent.setup();
    renderApp("/");
    const table = await screen.findByTestId("fleet");
    // A numeric column sorts with the largest value first on the first click.
    await user.click(within(table).getByRole("button", { name: "CPU" }));
    const storefront = within(table)
      .getAllByTestId("fleet-row")
      .map((r) => r.querySelector("a")?.textContent)
      .filter((n) => n?.startsWith("storefront"));
    expect(storefront).toEqual(["storefront-1", "storefront-2", "storefront-3"]);
    expect(within(table).getByRole("columnheader", { name: "CPU" })).toHaveAttribute("aria-sort", "descending");
  });

  it("follows the snapshots the Go side pushes, and ignores one that is older", async () => {
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    const next = fakeSnapshot({ seq: 5, sandboxes: fakeSnapshot().sandboxes!.slice(0, 2) });
    act(() => api.push(next));
    expect(await screen.findByText("2 sandboxes, 2 running · This host")).toBeInTheDocument();
    act(() => api.push(fakeSnapshot({ seq: 3 })));
    expect(screen.getByText("2 sandboxes, 2 running · This host")).toBeInTheDocument();
  });

  it("keeps the last rows, dimmed, and says why when the daemon is unreachable", async () => {
    const { api, container } = renderApp("/");
    await screen.findByTestId("fleet");
    const problem = { category: "precondition_failed", message: `smithd control socket not found at /run/smith/control.sock ${hostile.markup}`, remediation: "start smithd (systemctl start smithd)" };
    act(() => api.push(fakeSnapshot({ seq: 9, stale: true, target: fakeTarget({ reachable: false, problem }) })));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("smithd on this host is unreachable. Retrying.");
    expect(alert).toHaveTextContent("start smithd (systemctl start smithd)");
    expect(screen.getByTestId("fleet")).toHaveAttribute("aria-busy", "true");
    expect(within(screen.getByTestId("fleet")).getAllByTestId("fleet-row")).toHaveLength(9);
    expect(within(screen.getByTestId("target")).getByText("Unreachable")).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("names the remote and marks a version skew at the foot of the navigation", async () => {
    renderApp("/", fakeSnapshot({ target: fakeTarget({ kind: "remote", name: "devbox", source: "remotes.yaml", skew: true, daemonVersion: "v0.1.0" }) }));
    expect(await screen.findByText("9 sandboxes, 4 running · devbox")).toBeInTheDocument();
    expect(within(screen.getByTestId("target")).getByText("devbox")).toBeInTheDocument();
    expect(within(screen.getByTestId("target")).getByText("Version differs")).toBeInTheDocument();
    // The explanation is on the Host screen; the fleet is not covered by it.
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("marks made-up data as such on every screen", async () => {
    renderApp("/host");
    expect(await screen.findByTestId("demo")).toHaveTextContent("Demo data. Nothing here is a daemon's.");
  });

  it("says that it is connecting before the first answer, not that the daemon is gone", async () => {
    renderApp("/", fakeSnapshot({ seq: 0, sandboxes: [], target: fakeTarget({ reachable: false, problem: null, daemonVersion: "" }) }));
    expect(await screen.findByText("Connecting to the daemon")).toBeInTheDocument();
    expect(within(screen.getByTestId("target")).getByText("Connecting")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("says that the device is a client where no daemon can run, and does not promise a retry", async () => {
    const problem = { category: "unsupported", message: "smithd runs on Linux only: on this device the application is a client of a workstation, and none is chosen", remediation: "register the workstation under Remotes and use it" };
    renderApp("/", fakeSnapshot({ sandboxes: [], target: fakeTarget({ reachable: false, clientOnly: true, problem, daemonVersion: "" }) }));
    expect(await screen.findByText("No workstation is chosen")).toBeInTheDocument();
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("register the workstation under Remotes and use it");
    expect(alert).not.toHaveTextContent("Retrying");
    expect(within(screen.getByTestId("target")).getByText("No workstation")).toBeInTheDocument();
  });

  it("does not take a daemon's own refusal of that category for a device without a daemon", async () => {
    // A daemon on another control protocol answers "unsupported" too.
    const problem = { category: "unsupported", message: "control protocol 2 is not supported by this daemon", remediation: "install matching versions" };
    renderApp("/", fakeSnapshot({ sandboxes: [], target: fakeTarget({ reachable: false, problem, daemonVersion: "" }) }));
    expect(await screen.findByText("The fleet could not be read")).toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent("smithd on this host is unreachable. Retrying.");
    expect(within(screen.getByTestId("target")).getByText("Unreachable")).toBeInTheDocument();
  });

  it("says that the daemon is starting while it reconciles", async () => {
    renderApp("/", fakeSnapshot({ sandboxes: [], target: fakeTarget({ starting: true }) }));
    expect(await screen.findByText("The daemon is starting")).toBeInTheDocument();
  });

  it("does not let a late first read put an older snapshot back", async () => {
    // The first read is still on its way when a pushed snapshot arrives.
    const api = createFakeApi();
    let answer: (s: FleetSnapshot) => void = () => {};
    api.snapshot = () => new Promise((resolve) => (answer = resolve));
    renderApp("/", undefined, api);
    // The navigation is there once the shell, and with it the subscription, is mounted.
    await screen.findByRole("link", { name: "Sandboxes" });
    act(() => api.push(fakeSnapshot({ seq: 7, sandboxes: [] })));
    expect(await screen.findByText("No sandboxes yet")).toBeInTheDocument();
    await act(async () => answer(fakeSnapshot({ seq: 1 })));
    expect(screen.getByText("No sandboxes yet")).toBeInTheDocument();
    expect(screen.queryByTestId("fleet")).toBeNull();
  });

  it("re-reads every list when another daemon comes into effect", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    await screen.findAllByTestId("project");
    const reads = () => api.calls.filter((c) => c === "projects.list").length;
    expect(reads()).toBe(1);
    // The same daemon, a later snapshot: nothing is read again.
    act(() => api.push(fakeSnapshot({ seq: 2 })));
    await user.click(screen.getByRole("link", { name: "Host" }));
    await screen.findByRole("heading", { level: 1, name: "Host" });
    expect(reads()).toBe(1);
    act(() => api.push(fakeSnapshot({ seq: 3, target: fakeTarget({ kind: "remote", name: "devbox" }) })));
    await user.click(screen.getByRole("link", { name: "Projects" }));
    await waitFor(() => expect(reads()).toBe(2));
  });

  it("says so when the host has no sandbox", async () => {
    renderApp("/", fakeSnapshot({ sandboxes: [] }));
    expect(await screen.findByText("No sandboxes yet")).toBeInTheDocument();
  });

  it("asks the Go side for a snapshot on refresh instead of reading itself", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/");
    await screen.findByTestId("fleet");
    await user.click(screen.getByRole("button", { name: "Refresh" }));
    expect(api.calls).toContain("refresh");
  });
});
