import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { hostile } from "@/api/fake";
import { navigation } from "@/navigation";
import { noMarkupCameAlive, renderApp } from "@/test/render";

// The configuration screens over the fake API. Every test ends by checking
// that the hostile strings of the fake data are on the screen as text.

/** No input, state or text on the page may hold a credential once its form is gone. */
function credentialIsGone(container: HTMLElement, secret: string) {
  expect(container.ownerDocument.body.textContent).not.toContain(secret);
  for (const input of Array.from(container.ownerDocument.querySelectorAll("input, textarea"))) {
    expect((input as HTMLInputElement).value).not.toContain(secret);
  }
}

describe("navigation", () => {
  it("reaches every screen", async () => {
    const user = userEvent.setup();
    renderApp("/");
    for (const item of navigation.flatMap((g) => g.items)) {
      await user.click(await screen.findByRole("link", { name: item.label }));
      expect(await screen.findByRole("heading", { level: 1, name: item.label })).toBeInTheDocument();
    }
  });
});

describe("Projects screen", () => {
  it("shows defaults, repositories and grants of each project", async () => {
    const { container } = renderApp("/projects");
    const cards = await screen.findAllByTestId("project");
    expect(cards.map((c) => c.getAttribute("aria-label"))).toEqual(["Project billing-api", "Project storefront"]);
    const storefront = cards[1]!;
    expect(within(storefront).getByText("account rotation on")).toBeInTheDocument();
    expect(within(storefront).getByText("changed since granted")).toBeInTheDocument();
    expect(within(storefront).getAllByText(hostile.markup).length).toBeGreaterThan(0);
    expect(within(cards[0]!).getByText("8.0 GiB")).toBeInTheDocument();
    noMarkupCameAlive(container);
  });

  it("creates a project and shows the daemon's refusal of a bad name", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    await screen.findAllByTestId("project");
    await user.click(screen.getByRole("button", { name: "New project" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Name"), "Bad Name");
    await user.click(within(dialog).getByRole("button", { name: "Create the project" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("use lowercase letters, digits and -");
    await user.clear(within(dialog).getByLabelText("Name"));
    await user.type(within(dialog).getByLabelText("Name"), "docs{Enter}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("projects.add docs");
    expect((await screen.findAllByTestId("project")).map((c) => c.getAttribute("aria-label"))).toContain("Project docs");
  });

  it("sends the defaults the person changed, and only those", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    await screen.findAllByTestId("project");
    await user.click(screen.getByRole("button", { name: "Edit the defaults of storefront" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Model")).toHaveValue("opus");
    // A limit that is no whole number of GiB is shown to the byte, and
    // nothing is there to save until something changes.
    expect(within(dialog).getByLabelText("Memory limit")).toHaveValue("1536MiB");
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Model"));
    await user.selectOptions(within(dialog).getByLabelText("Egress"), "public");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // The untouched limit, agent and setup were not sent.
    expect(api.calls).toContain("projects.setDefaults storefront model= egress=public");
    const card = (await screen.findAllByTestId("project"))[1]!;
    expect(within(card).getByText("public")).toBeInTheDocument();
    expect(within(card).getByText("1.5 GiB")).toBeInTheDocument();
    expect(within(card).queryByText("opus")).toBeNull();
  });

  it("keeps a default the form does not offer on the screen, as the selected option", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    const list = await api.projects.list();
    // A terminal provider and a limit that the form has no option or unit for.
    api.projects.list = async () => list.map((p) => (p.name === "storefront" ? { ...p, defaults: { ...p.defaults, terminal: "herdr-next", memoryMax: 1_000_000_000 } } : p));
    await screen.findAllByTestId("project");
    await user.click(screen.getByRole("button", { name: "Edit the defaults of storefront" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Terminal")).toHaveValue("herdr-next");
    expect(within(within(dialog).getByLabelText("Terminal")).getByRole("option", { name: "herdr-next" })).toBeInTheDocument();
    // Not a whole number of any unit: shown to the byte, not rounded.
    expect(within(dialog).getByLabelText("Memory limit")).toHaveValue("1000000000");
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled();
  });

  it("shows a refused memory limit and a default the form does not offer", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    await screen.findAllByTestId("project");
    await user.click(screen.getByRole("button", { name: "Edit the defaults of billing-api" }));
    const dialog = await screen.findByRole("dialog");
    // The daemon's own word for the trust profile is the selected option.
    expect(within(dialog).getByLabelText("Trust profile")).toHaveValue("vm-isolated");
    expect(within(dialog).getByLabelText("Memory limit")).toHaveValue("8GiB");
    await user.clear(within(dialog).getByLabelText("Memory limit"));
    await user.type(within(dialog).getByLabelText("Memory limit"), "lots");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("for example 8GiB");
    await user.clear(within(dialog).getByLabelText("Memory limit"));
    await user.type(within(dialog).getByLabelText("Memory limit"), "512MiB");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("projects.setDefaults billing-api memory-max=512MiB");
    expect(within((await screen.findAllByTestId("project"))[0]!).getByText("512 MiB")).toBeInTheDocument();
  });

  it("adds and removes a repository, and grants and revokes a profile", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    await screen.findAllByTestId("project");
    await user.click(screen.getByRole("button", { name: "Add a repository to billing-api" }));
    let dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Clone URL"), "https://github.com/acme/ledger.git");
    expect(within(dialog).getByLabelText("Name")).toHaveAttribute("placeholder", "ledger");
    await user.click(within(dialog).getByRole("button", { name: "Add the repository" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("projects.addRepo billing-api ledger");
    await user.click(await screen.findByRole("button", { name: "Remove the repository ledger from billing-api" }));
    await waitFor(() => expect(screen.queryByText("https://github.com/acme/ledger.git")).toBeNull());

    await user.click(screen.getByRole("button", { name: "Grant a profile to billing-api" }));
    dialog = await screen.findByRole("dialog");
    // Only profiles that run the chosen agent are offered.
    const options = () => within(within(dialog).getByLabelText("Profile")).getAllByRole("option").map((o) => o.textContent);
    await waitFor(() => expect(options()).toEqual(["codex-team", "old-key"]));
    await user.selectOptions(within(dialog).getByLabelText("For"), "claude");
    expect(options()).toEqual(["company-gateway", "team-max", "team-max-2"]);
    await user.selectOptions(within(dialog).getByLabelText("Profile"), "team-max-2");
    await user.click(within(dialog).getByRole("button", { name: "Grant" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("projects.allow billing-api claude team-max-2");
    expect(await screen.findByText("sandboxes of billing-api pick the grant up at their next start")).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Revoke team-max-2 from billing-api" }));
    await waitFor(() => expect(api.calls).toContain("projects.revoke billing-api claude team-max-2"));
  });

  it("shows a declined revoke of the project's default as not made, and the grant that takes over", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    const cards = await screen.findAllByTestId("project");
    const storefront = cards[1]!;
    const granted = (alias: string) => within(storefront).getByText(alias).closest("li")!;
    expect(within(granted("team-max")).getByText("default")).toBeInTheDocument();
    // The Go side asks before the default of a project moves; declined, the
    // project comes back as it was, with the note.
    api.confirms = false;
    await user.click(within(storefront).getByRole("button", { name: "Revoke team-max from storefront" }));
    expect(await screen.findByText("team-max was not revoked: the confirmation was declined")).toBeInTheDocument();
    expect(api.calls).toContain("projects.revoke storefront claude team-max");
    expect(within(granted("team-max")).getByText("default")).toBeInTheDocument();
    api.confirms = true;
    await user.click(within(storefront).getByRole("button", { name: "Revoke team-max from storefront" }));
    await waitFor(() => expect(within(storefront).queryByText("team-max")).toBeNull());
    expect(within(granted("company-gateway")).getByText("default")).toBeInTheDocument();
  });

  it("binds a folder of this device to a project without naming a folder, and shows what the command said", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/projects");
    const cards = await screen.findAllByTestId("project");
    const storefront = cards.find((c) => c.getAttribute("aria-label") === "Project storefront")!;
    const bind = async () => {
      await user.click(within(storefront).getByRole("button", { name: "More for storefront" }));
      await user.click(await screen.findByRole("menuitem", { name: "Bind a folder of this device…" }));
    };
    api.confirms = false;
    await bind();
    await waitFor(() => expect(api.calls).toContain("bindFolder storefront"));
    expect(screen.queryByRole("status")).toBeNull();
    api.confirms = true;
    await bind();
    // The folder was chosen in a dialog of the Go side; its name comes back in what the command printed, as text.
    expect(await screen.findByRole("status")).toHaveTextContent(`bound /home/alice/src/${hostile.markup} to storefront`);
    noMarkupCameAlive(container);
  });

  it("sets the account rotation of a project; turning it on only after the native confirmation", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    const card = async (name: string) => (await screen.findAllByTestId("project")).find((c) => c.getAttribute("aria-label") === `Project ${name}`)!;
    const open = async (name: string) => {
      await user.click(within(await card(name)).getByRole("button", { name: `More for ${name}` }));
      await user.click(await screen.findByRole("menuitem", { name: "Account rotation…" }));
      return screen.findByRole("dialog");
    };
    // A project without rotation: turning it on shows the risk first, and
    // a declined question leaves the dialog open and the project as it was.
    let dialog = await open("billing-api");
    expect(within(dialog).getByLabelText("Rotation")).toHaveValue("off");
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled();
    await user.selectOptions(within(dialog).getByLabelText("Rotation"), "on");
    expect(within(dialog).getByRole("alert")).toHaveTextContent("gray zone of Anthropic's terms of use");
    await user.selectOptions(within(dialog).getByLabelText("Which login next"), "consume-first");
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Turn on…" }));
    await waitFor(() => expect(api.calls).toContain("projects.setRotation billing-api on consume-first continue"));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(within(await card("billing-api")).queryByText("account rotation on")).toBeNull();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Turn on…" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(within(await card("billing-api")).getByText("account rotation on")).toBeInTheDocument();

    // A project whose rotation is on: how it rotates is saved without the
    // warning, since nothing is turned on, and turning it off asks nothing.
    dialog = await open("billing-api");
    expect(within(dialog).getByLabelText("Which login next")).toHaveValue("consume-first");
    expect(within(dialog).queryByRole("alert")).toBeNull();
    await user.click(within(dialog).getByRole("checkbox", { name: /Continue a turn/ }));
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("projects.setRotation billing-api on consume-first");
    dialog = await open("billing-api");
    await user.selectOptions(within(dialog).getByLabelText("Rotation"), "off");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("projects.setRotation billing-api off");
    expect(within(await card("billing-api")).queryByText("account rotation on")).toBeNull();
  });

  it("shows the approved repository configuration as text, approves another from its text, and explains the choice", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/projects");
    const cards = await screen.findAllByTestId("project");
    const storefront = cards.find((c) => c.getAttribute("aria-label") === "Project storefront")!;
    expect(within(storefront).getByText("repository configuration approved")).toBeInTheDocument();
    await user.click(within(storefront).getByRole("button", { name: "More for storefront" }));
    await user.click(await screen.findByRole("menuitem", { name: "Repository configuration…" }));
    let dialog = await screen.findByRole("dialog");
    // What a repository asks for was written by whoever wrote the file.
    const approved = within(dialog).getByTestId("repo-config");
    expect(approved).toHaveTextContent("asks for team-max");
    expect(approved).toHaveTextContent(`allows only: team-max, ${hostile.markup}`);
    expect(approved).toHaveTextContent("suggests the agent setup default");
    expect(within(dialog).getByRole("button", { name: "Approve" })).toBeDisabled();
    // A file the daemon refuses says why, and the approved one stays.
    const field = within(dialog).getByLabelText("Approve another");
    await user.type(field, "schema_version: 2");
    await user.click(within(dialog).getByRole("button", { name: "Approve" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("schema_version is not supported");
    expect(within(dialog).getByTestId("repo-config")).toHaveTextContent("asks for team-max");
    // One that narrows the choice to a profile that is not the default.
    await user.clear(field);
    await user.click(field);
    await user.paste("schema_version: 1\nagents:\n  claude:\n    allowed_auth_profiles: [company-gateway]\n");
    await user.click(within(dialog).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(within(dialog).getByTestId("repo-config")).toHaveTextContent("allows only: company-gateway"));
    expect(api.calls.filter((c) => c === "projects.applyConfig storefront")).toHaveLength(2);
    expect(field).toHaveValue("");
    // The dialog points at what that did: the default is excluded now.
    await user.click(within(dialog).getByRole("button", { name: "see how a profile is chosen now" }));
    dialog = await screen.findByRole("dialog");
    const explained = await within(dialog).findByTestId("explain");
    expect(api.calls).toContain("projects.explain storefront claude");
    expect(explained).toHaveTextContent("no auth profile is selected (AUTH_POLICY_DENIED)");
    expect(within(dialog).getByTestId("explain-steps")).toHaveTextContent("team-max: granted by the host but excluded by the repo allowlist");
    expect(explained).toHaveTextContent("For git, not for the agent");
    // Another agent of the project has an answer of its own.
    await user.selectOptions(within(dialog).getByLabelText("Agent"), "codex");
    await waitFor(() => expect(api.calls).toContain("projects.explain storefront codex"));
    await waitFor(() => expect(within(dialog).getByTestId("explain")).toHaveTextContent("AUTH_PROFILE_REQUIRED"));
    noMarkupCameAlive(container);
  });

  // That a grant is asked about is the Go side's and is tested there; here: what the form sends and how a declined grant is shown.
  it("grants a git-forge profile for git, to the sandbox as a whole, and shows a declined grant as not made", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/projects");
    await screen.findAllByTestId("project");
    // The grant the project has reads as "git", not as the daemon's "*".
    const storefront = screen.getAllByTestId("project")[1]!;
    expect(within(within(storefront).getByText("gh-acme").closest("li")!).getByText("git")).toBeInTheDocument();

    const open = async () => {
      await user.click(screen.getByRole("button", { name: "Grant a profile to billing-api" }));
      const dialog = await screen.findByRole("dialog");
      await user.selectOptions(within(dialog).getByLabelText("For"), "git and gh");
      return dialog;
    };
    let dialog = await open();
    // Only forge tokens are offered, no default is asked for, and the
    // form says that the token goes into running sandboxes at once.
    await waitFor(() => expect(within(within(dialog).getByLabelText("Profile")).getAllByRole("option").map((o) => o.textContent)).toEqual(["gh-acme", "gitlab-old"]));
    expect(within(dialog).queryByLabelText("The default of the project for this agent")).toBeNull();
    expect(dialog).toHaveTextContent("into the running ones at once");
    await user.selectOptions(within(dialog).getByLabelText("Profile"), "gitlab-old");

    // Declined in the native dialog: nothing is granted, and the screen says so.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Grant…" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await screen.findByText("gitlab-old was not granted: the confirmation was declined")).toBeInTheDocument();
    expect(within(screen.getAllByTestId("project")[0]!).queryByText("gitlab-old")).toBeNull();

    api.confirms = true;
    dialog = await open();
    await user.selectOptions(within(dialog).getByLabelText("Profile"), "gitlab-old");
    await user.click(within(dialog).getByRole("button", { name: "Grant…" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls.filter((c) => c === "projects.allow billing-api * gitlab-old")).toHaveLength(2);
    expect(await screen.findByText("staged the token of gitlab-old into 2 running sandboxes of billing-api")).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Revoke gitlab-old from billing-api" }));
    await waitFor(() => expect(api.calls).toContain("projects.revoke billing-api * gitlab-old"));
  });
});

describe("Auth profiles screen", () => {
  it("lists the profiles with their state and never an input for an existing credential", async () => {
    const { container } = renderApp("/profiles");
    const table = await screen.findByTestId("profiles");
    const row = (alias: string) => within(table).getByText(alias).closest("tr")!;
    expect(within(row("team-max")).getByText("alice@example.com")).toBeInTheDocument();
    expect(within(row("team-max")).getByText("Ready")).toBeInTheDocument();
    expect(within(row("team-max-2")).getByText("Login failing")).toBeInTheDocument();
    expect(within(row("old-key")).getByText("Disabled")).toBeInTheDocument();
    expect(within(row("company-gateway")).getByText(hostile.markup)).toBeInTheDocument();
    expect(container.querySelectorAll("input")).toHaveLength(0);
    noMarkupCameAlive(container);
  });

  it("adds a gateway profile with the models the gateway offers, and drops the key", async () => {
    const user = userEvent.setup();
    const secret = "sk-live-do-not-echo-0123456789";
    const { api, container } = renderApp("/profiles");
    await screen.findByTestId("profiles");
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(await within(dialog).findByLabelText("Kind"), "anthropic-gateway");
    await user.type(within(dialog).getByLabelText("Alias"), "bedrock");
    await user.type(within(dialog).getByLabelText("Gateway base URL"), "https://llm.company.example");
    const key = within(dialog).getByLabelText("Key");
    expect(key).toHaveAttribute("type", "password");
    expect(key).toHaveAttribute("autocomplete", "off");
    await user.type(key, secret);
    const add = within(dialog).getByRole("button", { name: "Add the profile" });
    expect(add).toBeDisabled();
    await user.click(within(dialog).getByRole("button", { name: "Ask the gateway for its models" }));
    await within(dialog).findByText("3 models offered");
    await user.selectOptions(within(dialog).getByLabelText("haiku"), "company-haiku");
    expect(add).toBeEnabled();
    await user.click(add);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("profiles.add bedrock anthropic-gateway");
    expect(api.secretsSeen).toEqual([secret, secret]);
    const row = (await within(await screen.findByTestId("profiles")).findByText("bedrock")).closest("tr")!;
    expect(within(row).getByText("https://llm.company.example")).toBeInTheDocument();
    credentialIsGone(container, secret);
  });

  it("keeps the form of a profile that was to become a default when that was declined", async () => {
    const user = userEvent.setup();
    const secret = "sk-ant-oat01-another-setup-token";
    const { api, container } = renderApp("/profiles");
    await screen.findByTestId("profiles");
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(await within(dialog).findByLabelText("Alias"), "team-spare");
    await user.type(within(dialog).getByLabelText("Setup token"), secret);
    await user.click(within(dialog).getByRole("checkbox", { name: /Make it the default of its agent/ }));
    // The Go side asks in a dialog of the device; declined, nothing is
    // stored and the form stays, with what was said.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Add the profile" }));
    expect(await within(dialog).findByRole("status")).toHaveTextContent("team-spare was not added: the confirmation was declined");
    expect(api.calls).toContain("profiles.add team-spare claude-subscription");
    expect(within(screen.getByTestId("profiles")).queryByText("team-spare")).toBeNull();
    expect(within(dialog).getByLabelText("Alias")).toHaveValue("team-spare");
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Add the profile" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await within(await screen.findByTestId("profiles")).findByText("team-spare")).toBeInTheDocument();
    credentialIsGone(container, secret);
  });

  it("adds a subscription from a setup token and shows a refusal without echoing the token", async () => {
    const user = userEvent.setup();
    const secret = "sk-ant-oat01-setup-token-value";
    const { container } = renderApp("/profiles");
    await screen.findByTestId("profiles");
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(await within(dialog).findByLabelText("Alias"), "team-max");
    await user.type(within(dialog).getByLabelText("Setup token"), secret);
    await user.click(within(dialog).getByRole("button", { name: "Add the profile" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent("auth profile team-max already exists");
    expect(alert).not.toHaveTextContent(secret);
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    credentialIsGone(container, secret);
  });

  it("disables, sets the default, and removes only after the native confirmation", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/profiles");
    const table = await screen.findByTestId("profiles");
    const row = (alias: string) => within(table).getByText(alias).closest("tr")!;
    const menu = async (alias: string, item: string | RegExp) => {
      await user.click(within(row(alias)).getByRole("button", { name: `Actions for ${alias}` }));
      await user.click(await screen.findByRole("menuitem", { name: item }));
    };
    await menu("team-max-2", "Disable");
    await waitFor(() => expect(within(row("team-max-2")).getByText("Disabled")).toBeInTheDocument());
    await menu("team-max-2", "Make the default for claude");
    await waitFor(() => expect(within(row("team-max-2")).getByText("claude")).toBeInTheDocument());
    expect(within(row("team-max")).queryByText("claude")).toBeNull();

    // A declined confirmation removes nothing.
    api.confirms = false;
    await menu("old-key", "Remove…");
    await waitFor(() => expect(api.calls).toContain("profiles.remove old-key"));
    expect(within(table).getByText("old-key")).toBeInTheDocument();
    api.confirms = true;

    // A profile still in use is refused, with the way to remove it anyway.
    await menu("codex-team", "Remove…");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("codex-team was not removed");
    await user.click(within(alert).getByRole("button", { name: "Remove anyway…" }));
    await waitFor(() => expect(within(screen.getByTestId("profiles")).queryByText("codex-team")).toBeNull());
    expect(api.calls).toContain("profiles.remove codex-team force");
  });

  it("shows what a git-forge profile reaches, when its token ends, and the signing key to add by hand", async () => {
    const user = userEvent.setup();
    const { container } = renderApp("/profiles");
    const table = await screen.findByTestId("profiles");
    const row = (alias: string) => within(table).getByText(alias).closest("tr")!;
    expect(within(row("gh-acme")).getByText("github.com")).toBeInTheDocument();
    expect(within(row("gh-acme")).getByText("2 repositories · expires in 200 days · signing key not on the account")).toBeInTheDocument();
    expect(within(row("gitlab-old")).getByText("Expires soon")).toBeInTheDocument();
    expect(within(row("gitlab-old")).getByText("no repository list · expires in 12 days")).toBeInTheDocument();

    await user.click(within(row("gh-acme")).getByRole("button", { name: "Actions for gh-acme" }));
    // A forge token runs no agent: there is no default to make it.
    expect(screen.queryByRole("menuitem", { name: /default/ })).toBeNull();
    await user.click(await screen.findByRole("menuitem", { name: "Details and checks…" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("acme/storefront, acme/design-system");
    expect(dialog).toHaveTextContent("Alice Example <alice@example.com>");
    expect(dialog).toHaveTextContent("ssh-ed25519 AAAA");
    expect(dialog).toHaveTextContent("https://github.com/settings/ssh/new");
    // The details show, they take nothing in.
    expect(dialog.querySelectorAll("input, textarea")).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    noMarkupCameAlive(container);
  });

  it("adds a git-forge profile in two steps: the description, then the token, which is checked and dropped", async () => {
    const user = userEvent.setup();
    const secret = "forge-value-that-must-not-stay-0123";
    const { api, container } = renderApp("/profiles");
    await screen.findByTestId("profiles");
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    await user.type(await within(await screen.findByRole("dialog")).findByLabelText("Alias"), "gh-mine");
    await user.selectOptions(within(screen.getByRole("dialog")).getByLabelText("Kind"), "git-forge");
    // The form of a forge token takes the place of the other; the alias stays.
    let dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Alias")).toHaveValue("gh-mine");
    expect(within(dialog).queryByLabelText("Token")).toBeNull();
    // The person's own git identity is proposed, and shown before it is sent.
    await waitFor(() => expect(within(dialog).getByLabelText("Commit email")).toHaveValue("alice@example.com"));
    await user.type(within(dialog).getByLabelText("Repositories the token must reach"), "https://github.com/alice/storefront.git\nhttps://gitlab.com/alice/other.git");
    await user.click(within(dialog).getByRole("button", { name: "Continue" }));
    // A repository on another forge is refused before any token exists.
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("is on gitlab.com, not on github.com");
    await user.clear(within(dialog).getByLabelText("Repositories the token must reach"));
    await user.type(within(dialog).getByLabelText("Repositories the token must reach"), "https://github.com/alice/storefront.git");
    await user.click(within(dialog).getByRole("button", { name: "Continue" }));

    // The second step: what to do on the forge, the page, and the token.
    const token = await within(dialog).findByLabelText("Token");
    expect(token).toHaveAttribute("type", "password");
    expect(dialog).toHaveTextContent('tick the 1 repository under "Only select repositories"');
    expect(dialog).toHaveTextContent("https://github.com/settings/personal-access-tokens/new?name=smith-gh-mine");
    // The page is opened by the Go side, from the description; no link in
    // the window leads there.
    expect(dialog.querySelectorAll("a")).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Open the token page in the browser" }));
    await waitFor(() => expect(api.calls).toContain("profiles.openForgePage https://github.com/settings/personal-access-tokens/new?name=smith-gh-mine"));
    const store = within(dialog).getByRole("button", { name: "Check and store" });
    expect(store).toBeDisabled();

    // A token the forge rejects is not stored, and the refusal does not echo it.
    await user.type(token, "rejected");
    await user.click(store);
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("the token was rejected");
    await user.clear(token);
    await user.type(token, secret);
    await user.click(store);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("profiles.addForge gh-mine github");
    expect(api.secretsSeen).toEqual(["rejected", secret]);

    // What the steps said stays on the screen; the token does not.
    const stored = await screen.findByTestId("forge-stored");
    expect(stored).toHaveTextContent("the token can push to the 1 repository on github.com");
    expect(stored).toHaveTextContent('registered on github.com as "smith gh-mine"');
    expect(stored).not.toHaveTextContent("By hand");
    const row = (await within(await screen.findByTestId("profiles")).findByText("gh-mine")).closest("tr")!;
    expect(within(row).getByText("1 repository · expires in 365 days · signs commits")).toBeInTheDocument();
    credentialIsGone(container, secret);
    await user.click(within(stored).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByTestId("forge-stored")).toBeNull();

    // A token of an organisation cannot register the key: the line to add
    // by hand is shown, and going back to the description drops the token.
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    await user.selectOptions(await within(await screen.findByRole("dialog")).findByLabelText("Kind"), "git-forge");
    dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Alias"), "gh-org");
    await user.type(within(dialog).getByLabelText("Repositories the token must reach"), "https://github.com/acme/billing-api.git");
    await user.click(within(dialog).getByRole("button", { name: "Continue" }));
    await user.type(await within(dialog).findByLabelText("Token"), "typed-then-abandoned");
    await user.click(within(dialog).getByRole("button", { name: "Back to the description" }));
    await user.click(await within(dialog).findByRole("button", { name: "Continue" }));
    expect(await within(dialog).findByLabelText("Token")).toHaveValue("");
    await user.type(within(dialog).getByLabelText("Token"), secret);
    await user.click(within(dialog).getByRole("button", { name: "Check and store" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const byHand = await screen.findByTestId("forge-stored");
    expect(byHand).toHaveTextContent("By hand: add it once on the account page as a Signing Key");
    expect(byHand).toHaveTextContent("ssh-ed25519 AAAA");
    credentialIsGone(container, secret);
    credentialIsGone(container, "typed-then-abandoned");
  });

  it("asks outside the page before a self-hosted forge is contacted, and before a granted forge token is enabled again", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/profiles");
    const table = await screen.findByTestId("profiles");
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    await user.selectOptions(await within(await screen.findByRole("dialog")).findByLabelText("Kind"), "git-forge");
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Alias"), "own");
    await user.selectOptions(within(dialog).getByLabelText("Forge"), "other");
    await user.type(within(dialog).getByLabelText("Host"), "git.company.example");
    await user.type(within(dialog).getByLabelText("Username"), "alice");
    // No lifetime, no way on: a git token has to expire.
    await user.clear(within(dialog).getByLabelText("Expires in days"));
    await user.type(within(dialog).getByLabelText("Expires in days"), "0");
    expect(within(dialog).getByRole("button", { name: "Continue" })).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Expires in days"));
    await user.type(within(dialog).getByLabelText("Expires in days"), "90");
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Continue" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("git.company.example was not contacted");
    expect(within(dialog).queryByLabelText("Token")).toBeNull();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Continue" }));
    expect(await within(dialog).findByLabelText("Token")).toBeInTheDocument();
    // A forge of no known kind has no page to open.
    expect(within(dialog).queryByRole("button", { name: "Open the token page in the browser" })).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    // gh-acme is granted to a project: disabling is not asked about,
    // enabling it again is, and a declined question leaves it disabled.
    const row = (alias: string) => within(table).getByText(alias).closest("tr")!;
    const menu = async (alias: string, item: string) => {
      await user.click(within(row(alias)).getByRole("button", { name: `Actions for ${alias}` }));
      await user.click(await screen.findByRole("menuitem", { name: item }));
    };
    api.confirms = false;
    await menu("gh-acme", "Disable");
    await waitFor(() => expect(within(row("gh-acme")).getByText("Disabled")).toBeInTheDocument());
    await menu("gh-acme", "Enable");
    await waitFor(() => expect(api.calls).toContain("profiles.setEnabled gh-acme true"));
    expect(within(row("gh-acme")).getByText("Disabled")).toBeInTheDocument();
    api.confirms = true;
    await menu("gh-acme", "Enable");
    await waitFor(() => expect(within(row("gh-acme")).queryByText("Disabled")).toBeNull());
  });
});

describe("Auth profiles screen, the upkeep of a profile", () => {
  const open = async (path = "/profiles") => {
    const user = userEvent.setup();
    const rendered = renderApp(path);
    const table = await screen.findByTestId("profiles");
    const row = (alias: string) => within(table).getByText(alias).closest("tr")!;
    const menu = async (alias: string, item: string | RegExp) => {
      await user.click(within(row(alias)).getByRole("button", { name: `Actions for ${alias}` }));
      await user.click(await screen.findByRole("menuitem", { name: item }));
    };
    const items = async (alias: string) => {
      await user.click(within(row(alias)).getByRole("button", { name: `Actions for ${alias}` }));
      const names = (await screen.findAllByRole("menuitem")).map((i) => i.textContent);
      await user.keyboard("{Escape}");
      return names;
    };
    return { user, table, row, menu, items, ...rendered };
  };

  it("offers each profile what its kind can change", async () => {
    const { items } = await open();
    // A login is replaced by signing in again, not by pasting; it can rotate.
    expect(await items("team-max")).toEqual(["Details and checks…", "Rename…", "Sign in again…", "Take out of account rotation", "Disable", "Stop being the default for claude", "Remove…"]);
    expect(await items("company-gateway")).toEqual(["Details and checks…", "Rename…", "Replace the credential…", "Routes…", "Disable", "Make the default for claude", "Remove…"]);
    expect(await items("gh-acme")).toEqual(["Details and checks…", "Rename…", "Replace the token…", "Commit identity…", "Remove the signing key…", "Disable", "Remove…"]);
  });

  it("runs the checks, and asks the gateway only when told to", async () => {
    const { user, menu, api, container } = await open();
    await menu("company-gateway", "Details and checks…");
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("https://llm.company.example");
    expect(dialog).toHaveTextContent("experimental betas off");
    expect(within(dialog).queryByTestId("profile-checks")).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Run the checks" }));
    const checks = await within(dialog).findByTestId("profile-checks");
    expect(within(checks).getAllByRole("listitem")).toHaveLength(2);
    expect(api.calls).toContain("profiles.check company-gateway");
    expect(api.calls).not.toContain("profiles.check company-gateway probe");
    await user.click(within(dialog).getByRole("button", { name: "…and ask the gateway" }));
    await waitFor(() => expect(within(within(dialog).getByTestId("profile-checks")).getAllByRole("listitem")).toHaveLength(4));
    expect(api.calls).toContain("profiles.check company-gateway probe");
    expect(dialog.querySelectorAll("input, textarea")).toHaveLength(0);
    noMarkupCameAlive(container);
  });

  it("renames a profile and replaces a key, which is gone with its dialog", async () => {
    const secret = "replacement-value-that-must-not-stay-01";
    const { user, menu, table, api, container } = await open();
    await menu("old-key", "Rename…");
    let dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByRole("button", { name: "Rename…" })).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("New alias"));
    await user.type(within(dialog).getByLabelText("New alias"), "team-max");
    await user.click(within(dialog).getByRole("button", { name: "Rename…" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("auth profile team-max already exists");
    await user.clear(within(dialog).getByLabelText("New alias"));
    await user.type(within(dialog).getByLabelText("New alias"), "retired-key");
    // The rename is asked about outside the page; declined, nothing is
    // renamed and the form stays.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Rename…" }));
    await waitFor(() => expect(api.calls).toContain("profiles.rename old-key retired-key"));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    expect(within(table).getByText("old-key")).toBeInTheDocument();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Rename…" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await within(table).findByText("retired-key")).toBeInTheDocument();
    expect(within(table).queryByText("old-key")).toBeNull();
    // The profile is disabled and has lost its credential; enabled, the
    // screen says what is wrong with it.
    await menu("retired-key", "Enable");
    await waitFor(() => expect(within(within(table).getByText("retired-key").closest("tr")!).getByText("Credential missing")).toBeInTheDocument());

    await menu("retired-key", "Replace the credential…");
    dialog = await screen.findByRole("dialog");
    const field = within(dialog).getByLabelText("New key");
    expect(field).toHaveAttribute("type", "password");
    await user.type(field, secret);
    await user.click(within(dialog).getByRole("button", { name: "Replace the credential" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("profiles.replaceSecret retired-key");
    expect(api.secretsSeen).toEqual([secret]);
    // It has a credential again, which the screen says.
    await waitFor(() => expect(within(within(table).getByText("retired-key").closest("tr")!).getByText("Ready")).toBeInTheDocument());
    credentialIsGone(container, secret);
  });

  it("adds and changes the routes of a gateway; a new address is asked about outside the page", async () => {
    const { user, menu, api } = await open();
    await menu("company-gateway", "Routes…");
    let dialog = await screen.findByRole("dialog");
    expect(within(within(dialog).getByTestId("routes")).getAllByRole("listitem")).toHaveLength(1);
    // The only route of a gateway profile stays.
    expect(within(dialog).getByRole("button", { name: "Remove the route for anthropic-messages" })).toBeDisabled();

    await user.click(within(dialog).getByRole("button", { name: "Add a route for codex" }));
    dialog = await screen.findByRole("dialog");
    // The address of the other route is proposed; the form says the key goes there.
    expect(within(dialog).getByLabelText("Gateway base URL")).toHaveValue("https://llm.company.example");
    expect(dialog).toHaveTextContent("stored key will be sent to this address");
    const save = within(dialog).getByRole("button", { name: "Save…" });
    expect(save).toBeDisabled();
    await user.type(within(dialog).getByLabelText("primary"), "company-gpt");
    api.confirms = false;
    await user.click(save);
    dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(dialog).getByTestId("routes")).toBeInTheDocument());
    expect(within(within(dialog).getByTestId("routes")).getAllByRole("listitem")).toHaveLength(1);

    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Add a route for codex" }));
    dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("primary"), "company-gpt");
    await user.click(within(dialog).getByRole("button", { name: "Save…" }));
    dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(within(dialog).getByTestId("routes")).getAllByRole("listitem")).toHaveLength(2));
    expect(api.calls.filter((c) => c === "profiles.addRoute company-gateway openai-responses https://llm.company.example")).toHaveLength(2);

    // Another model at the same address: saved without a question, and
    // the screen says what that means for the projects that grant the profile.
    await user.click(within(dialog).getByRole("button", { name: "Edit the route for openai-responses" }));
    dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("The address stays");
    expect(dialog).toHaveTextContent("approve it again");
    // A save that changes nothing is refused.
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("nothing was changed");
    await user.clear(within(dialog).getByLabelText("primary"));
    await user.type(within(dialog).getByLabelText("primary"), "company-gpt-2");
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(dialog).getByTestId("routes")).toHaveTextContent("primary: company-gpt-2"));
    expect(within(dialog).getByRole("status")).toHaveTextContent("every project granting company-gateway has to approve it again");

    // Another address for a route that exists: the form says the key goes
    // there and the Go side asks; declined, the route stays where it was.
    await user.click(within(dialog).getByRole("button", { name: "Edit the route for openai-responses" }));
    dialog = await screen.findByRole("dialog");
    await user.clear(within(dialog).getByLabelText("Gateway base URL"));
    await user.type(within(dialog).getByLabelText("Gateway base URL"), "https://other.company.example");
    expect(dialog).toHaveTextContent("stored key will be sent to this address");
    await user.click(within(dialog).getByRole("button", { name: "Save…" }));
    dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(dialog).getByRole("status")).toHaveTextContent("the route was not saved"));
    expect(within(dialog).getByTestId("routes")).not.toHaveTextContent("other.company.example");
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Edit the route for openai-responses" }));
    dialog = await screen.findByRole("dialog");
    await user.clear(within(dialog).getByLabelText("Gateway base URL"));
    await user.type(within(dialog).getByLabelText("Gateway base URL"), "https://other.company.example/");
    await user.click(within(dialog).getByRole("button", { name: "Save…" }));
    dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(within(dialog).getByTestId("routes")).toHaveTextContent("https://other.company.example"));
    await user.click(within(dialog).getByRole("button", { name: "Remove the route for openai-responses" }));
    await waitFor(() => expect(within(within(dialog).getByTestId("routes")).getAllByRole("listitem")).toHaveLength(1));
    expect(api.calls).toContain("profiles.removeRoute company-gateway openai-responses");
  });

  it("shows the usage of the logins and what stopped at a limit", async () => {
    const { api, container } = await open();
    const usage = await screen.findByTestId("usage");
    expect(api.calls).toContain("profiles.usage");
    const rows = within(usage).getAllByRole("listitem");
    // The logins only: a key and a forge token have no usage to read.
    expect(rows.map((r) => r.querySelector("span")?.textContent)).toEqual(["team-max", "team-max-2"]);
    const max = rows[0]!;
    expect(within(max).getAllByRole("meter")).toHaveLength(3);
    expect(within(max).getByRole("meter", { name: "week of team-max" })).toHaveAttribute("aria-valuenow", "93");
    expect(max).toHaveTextContent("ahead of an even pace");
    expect(max).toHaveTextContent("resets in 2h");
    // A window whose reset the provider did not give says so; it does not
    // read as one that never resets.
    expect(max).toHaveTextContent("the reset is not known");
    expect(max).not.toHaveTextContent("resets never");
    expect(max).toHaveTextContent("storefront-3 stopped at a usage limit of team-max");
    // A login whose reading failed says so, with what the daemon said as text.
    expect(rows[1]!).toHaveTextContent("not read yet");
    expect(rows[1]!).toHaveTextContent(`the last usage read failed (${hostile.markup})`);
    noMarkupCameAlive(container);
  });

  it("signs a subscription in through the browser: the address is shown, the login is not, and closing cancels", async () => {
    const code = "code-of-the-sign-in-page-0123";
    const { user, table, menu, api, container } = await open();
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    await user.selectOptions(await within(await screen.findByRole("dialog")).findByLabelText("Kind"), "login:claude-subscription");
    let dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("your own login of it on this device is not touched");
    // An alias that is taken is refused before anything is started.
    await user.type(within(dialog).getByLabelText("Alias"), "team-max");
    await user.click(within(dialog).getByRole("button", { name: "Sign in…" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("auth profile team-max already exists");
    await user.clear(within(dialog).getByLabelText("Alias"));
    await user.type(within(dialog).getByLabelText("Alias"), "team-max-3");
    await user.type(within(dialog).getByLabelText("Email"), "carol@example.com");
    await user.type(within(dialog).getByLabelText("Account label"), "the team");
    await user.click(within(dialog).getByRole("checkbox", { name: /Make it the default of its agent/ }));
    // The Go side asks first, outside the page: declined, nothing starts
    // and the form stays as it was filled in.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Sign in…" }));
    await waitFor(() => expect(api.calls.filter((c) => c.startsWith("profiles.loginStart claude-subscription team-max-3"))).toHaveLength(1));
    expect(within(dialog).queryByTestId("login-running")).toBeNull();
    expect(within(dialog).getByLabelText("Email")).toHaveValue("carol@example.com");
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Sign in…" }));

    // The login runs: the address the command printed is text to copy, no
    // link, and the dialog waits. What was asked for is what the form held.
    const running = await within(dialog).findByTestId("login-running");
    expect(api.calls).toContain("profiles.loginStart claude-subscription team-max-3 email=carol@example.com default label=the team");
    await waitFor(() => expect(running).toHaveTextContent("https://claude.ai/oauth/authorize?state=demo"));
    expect(dialog.querySelectorAll("a")).toHaveLength(0);
    expect(within(dialog).getByRole("button", { name: "Waiting for the browser…" })).toBeDisabled();
    // Closing the dialog cancels the login: nothing is stored.
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(api.calls).toContain("profiles.loginCancel login-1"));
    expect(within(table).queryByText("team-max-3")).toBeNull();

    // Again, and this time the sign-in page shows a code to paste.
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    await user.selectOptions(await within(await screen.findByRole("dialog")).findByLabelText("Kind"), "login:claude-subscription");
    dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Alias")).toHaveValue("");
    await user.type(within(dialog).getByLabelText("Alias"), "team-max-3");
    await user.click(within(dialog).getByRole("button", { name: "Sign in…" }));
    const field = await within(dialog).findByLabelText("Code from the sign-in page");
    expect(field).toHaveAttribute("type", "password");
    await user.type(field, code);
    await user.click(within(dialog).getByRole("button", { name: "Send the code" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const row = (await within(table).findByText("team-max-3")).closest("tr")!;
    expect(within(row).getByText("alice@example.com")).toBeInTheDocument();
    credentialIsGone(container, code);

    // Signing in again says what the daemon said about it: a previous
    // login that could not be revoked, the agents that get the new one.
    await menu("team-max", "Sign in again…");
    dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("It has to be the same account");
    await user.click(within(dialog).getByRole("button", { name: "Sign in…" }));
    await within(dialog).findByTestId("login-running");
    await api.profiles.loginCode("login-3", "a-code-from-the-page");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const said = await screen.findByTestId("forge-stored");
    expect(said).toHaveTextContent(`the previous login could not be revoked at Anthropic: ${hostile.markup}`);
    expect(said).toHaveTextContent("2 running agents get the new login without a restart");

    // A ChatGPT login for Codex has no email and no code to paste; one
    // that fails says so and can be started again.
    await menu("codex-team", "Sign in again…");
    dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Alias")).toBeDisabled();
    expect(within(dialog).queryByLabelText("Email")).toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Sign in…" }));
    await waitFor(async () => expect(await within(dialog).findByTestId("login-running")).toHaveTextContent("https://auth.openai.com/oauth/authorize?state=demo"));
    expect(api.calls.some((c) => c.startsWith("profiles.loginStart codex-subscription codex-team replace"))).toBe(true);
    expect(within(dialog).queryByLabelText("Code from the sign-in page")).toBeNull();
    await api.profiles.loginCode("login-4", "fail");
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("did not finish the login");
    expect(within(dialog).getByRole("button", { name: "Sign in again…" })).toBeEnabled();
    noMarkupCameAlive(container);
  });

  it("cancels a login that only starts after its dialog was closed, and lets nothing of it reach the screen", async () => {
    const { user, table, api } = await open();
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    await user.selectOptions(await within(await screen.findByRole("dialog")).findByLabelText("Kind"), "login:claude-subscription");
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Alias"), "team-max-3");
    // The start is on its way for as long as the native question is open.
    const start = api.profiles.loginStart.bind(api.profiles);
    let answer: () => void = () => {};
    const asked = new Promise<void>((resolve) => (answer = resolve));
    api.profiles.loginStart = async (input) => {
      await asked;
      return start(input);
    };
    await user.click(within(dialog).getByRole("button", { name: "Sign in…" }));
    // Nothing of the form can be changed meanwhile: what is asked about is
    // what was sent.
    await waitFor(() => expect(within(dialog).getByLabelText("Alias")).toBeDisabled());
    expect(within(dialog).getByLabelText("Kind")).toBeDisabled();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls.some((c) => c.startsWith("profiles.loginCancel"))).toBe(false);

    // Another dialog is open when the start of the closed one comes back.
    await user.click(screen.getByRole("button", { name: "Add a profile" }));
    const other = await screen.findByRole("dialog");
    answer();
    // The login that started is cancelled as soon as it has a name; nobody
    // waits for it, and the dialog that is open now stays open.
    await waitFor(() => expect(api.calls).toContain("profiles.loginCancel login-1"));
    expect(api.calls.some((c) => c.startsWith("profiles.loginFinish"))).toBe(false);
    expect(other).toBeInTheDocument();
    expect(screen.getByRole("dialog")).toBe(other);
    expect(within(table).queryByText("team-max-3")).toBeNull();
    // And the next login can start: nothing is left running.
    await user.selectOptions(within(other).getByLabelText("Kind"), "login:claude-subscription");
    const next = await screen.findByRole("dialog");
    await user.type(within(next).getByLabelText("Alias"), "team-max-4");
    api.profiles.loginStart = start;
    await user.click(within(next).getByRole("button", { name: "Sign in…" }));
    expect(await within(next).findByTestId("login-running")).toBeInTheDocument();
  });

  it("takes a login out of account rotation", async () => {
    const { menu, items, api } = await open();
    await menu("team-max", "Take out of account rotation");
    await waitFor(() => expect(api.calls).toContain("profiles.setRotation team-max false"));
    await waitFor(async () => expect(await items("team-max")).toContain("Take into account rotation"));
  });

  it("changes the commit identity and the signing key of a git-forge profile, and replaces its token", async () => {
    const secret = "new-forge-value-that-must-not-stay-012";
    const { user, menu, row, api, container } = await open();
    await menu("gh-acme", "Commit identity…");
    let dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByLabelText("Email")).toHaveValue("alice@example.com");
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Name"));
    await user.type(within(dialog).getByLabelText("Name"), "Alice A. Example");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("profiles.setForgeIdentity gh-acme Alice A. Example alice@example.com");
    expect(await screen.findByTestId("forge-stored")).toHaveTextContent("updated the git credential and identity in running sandboxes");

    // A new token: only its lifetime is asked; the page comes from the profile.
    await menu("gh-acme", "Replace the token…");
    dialog = await screen.findByRole("dialog");
    await user.clear(within(dialog).getByLabelText("Expires in days"));
    await user.type(within(dialog).getByLabelText("Expires in days"), "90");
    await user.click(within(dialog).getByRole("button", { name: "Continue" }));
    const token = await within(dialog).findByLabelText("Token");
    expect(dialog).toHaveTextContent("Create the replacement token on the page and tick acme/storefront, acme/design-system.");
    expect(dialog.querySelectorAll("a")).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Open the token page in the browser" }));
    await waitFor(() => expect(api.calls).toContain("profiles.openRenewPage https://github.com/settings/personal-access-tokens/new?name=smith-gh-acme"));
    await user.type(token, secret);
    await user.click(within(dialog).getByRole("button", { name: "Check and store" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("profiles.renewForge gh-acme 90");
    expect(await screen.findByTestId("forge-stored")).toHaveTextContent("replaced the token of gh-acme");
    expect(within(row("gh-acme")).getByText(/expires in 90 days/)).toBeInTheDocument();
    credentialIsGone(container, secret);

    // The signing key: a declined removal keeps it; a new one comes with the line to add.
    api.confirms = false;
    await menu("gh-acme", "Remove the signing key…");
    await waitFor(() => expect(screen.getByTestId("forge-stored")).toHaveTextContent("the signing key of gh-acme was kept"));
    api.confirms = true;
    await menu("gh-acme", "Remove the signing key…");
    await waitFor(() => expect(screen.getByTestId("forge-stored")).toHaveTextContent("gh-acme no longer signs commits"));
    await menu("gh-acme", "Make a signing key");
    await waitFor(() => expect(screen.getByTestId("forge-stored")).toHaveTextContent("By hand: add it to the forge account as a signing key"));
    expect(screen.getByTestId("forge-stored")).toHaveTextContent("ssh-ed25519 AAAA");
    noMarkupCameAlive(container);
  });
});

describe("Agent setup screen", () => {
  it("lists the setups and changes the default", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/setups");
    const table = await screen.findByTestId("setups");
    // The name of the setup and its badge both read "default".
    expect(within(table).getAllByText("default")[0]!.closest("tr")).toHaveTextContent("r8 of 8");
    expect(within(table).getByText(hostile.markup)).toBeInTheDocument();
    await user.click(within(table).getByRole("button", { name: "Stop using default as the default" }));
    await waitFor(() => expect(api.calls).toContain("setups.setDefault "));
    noMarkupCameAlive(container);
  });

  it("shows what a setup holds and deletes an OAuth grant only after the native confirmation", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/setups");
    await user.click(await screen.findByRole("button", { name: "Details of default" }));
    const dialog = await screen.findByRole("dialog");
    const details = await within(dialog).findByTestId("setup-details");
    expect(details).toHaveTextContent(".agents, .claude");
    expect(details).toHaveTextContent("skills: review, release-notes");
    expect(details).toHaveTextContent("storefront-3@r7");
    expect(within(within(dialog).getByTestId("setup-history")).getAllByRole("listitem")).toHaveLength(8);
    expect(within(dialog).getByTestId("setup-history")).toHaveTextContent("r8");
    // A name in a setup comes from the files of whoever published it.
    expect(within(dialog).getByTestId("setup-files")).toHaveTextContent(`home/.agents/skills/${hostile.markup}/SKILL.md`);
    const grants = within(dialog).getByTestId("setup-grants");
    expect(within(grants).getAllByRole("listitem")).toHaveLength(2);
    expect(grants).toHaveTextContent("expired");
    expect(dialog.querySelectorAll("input, textarea")).toHaveLength(0);

    api.confirms = false;
    await user.click(within(grants).getByRole("button", { name: "Delete the OAuth grant of github" }));
    await waitFor(() => expect(api.calls).toContain("setups.removeGrant default github"));
    expect(within(within(dialog).getByTestId("setup-grants")).getAllByRole("listitem")).toHaveLength(2);
    api.confirms = true;
    await user.click(within(within(dialog).getByTestId("setup-grants")).getByRole("button", { name: "Delete the OAuth grant of github" }));
    await waitFor(() => expect(within(within(dialog).getByTestId("setup-grants")).getAllByRole("listitem")).toHaveLength(1));
    noMarkupCameAlive(container);
  });

  it("removes a setup after the confirmation, and one that is in use only when told to", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/setups");
    const table = await screen.findByTestId("setups");
    // While sandboxes use it the removal is refused before anybody is
    // asked; the refusal offers the way on.
    await user.click(within(table).getByRole("button", { name: "Remove default" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("default was not removed");
    expect(alert).toHaveTextContent("used by 4 sandboxes");
    // Declined in the native dialog: the setup stays.
    api.confirms = false;
    await user.click(within(alert).getByRole("button", { name: "Remove anyway…" }));
    await waitFor(() => expect(api.calls).toContain("setups.remove default force"));
    expect(within(screen.getByTestId("setups")).getByRole("button", { name: "Remove default" })).toBeInTheDocument();
    expect(screen.queryByTestId("setup-removed")).toBeNull();
    // Confirmed: it is gone, and what the removal left to read stays on
    // the screen, as text.
    api.confirms = true;
    await user.click(within(screen.getByTestId("setups")).getByRole("button", { name: "Remove default" }));
    await user.click(within(await screen.findByRole("alert")).getByRole("button", { name: "Remove anyway…" }));
    await waitFor(() => expect(within(screen.getByTestId("setups")).queryByRole("button", { name: "Remove default" })).toBeNull());
    const removed = await screen.findByTestId("setup-removed");
    expect(removed).toHaveTextContent(`${hostile.markup}, storefront-2 start without a setup from now on`);
    noMarkupCameAlive(container);
    await user.click(within(removed).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByTestId("setup-removed")).toBeNull();
  });

  it("does a setup's part on this device: a manifest, a look at what it takes, and a publish after the look", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/setups");
    await screen.findByTestId("setups");
    await user.click(screen.getByRole("button", { name: "From this device…" }));
    const dialog = await screen.findByRole("dialog");
    // No field of the dialog takes a path of the device, and nothing can
    // be done before the setup has a name that is one.
    expect(dialog.querySelectorAll('input[type="file"]')).toHaveLength(0);
    expect(within(dialog).getByRole("button", { name: "See what it takes…" })).toBeDisabled();
    await user.type(within(dialog).getByLabelText("Setup"), "Personal");
    expect(within(dialog).getByRole("button", { name: "Write a manifest…" })).toBeDisabled();
    await user.clear(within(dialog).getByLabelText("Setup"));
    await user.type(within(dialog).getByLabelText("Setup"), "personal");
    await user.selectOptions(within(dialog).getByLabelText("A new manifest is"), "snapshot");
    // Declined in the dialog of the Go side: nothing is shown.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Write a manifest…" }));
    await waitFor(() => expect(api.calls).toContain("setups.initManifest personal snapshot"));
    expect(within(dialog).queryByTestId("device-output")).toBeNull();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Write a manifest…" }));
    expect(await within(dialog).findByTestId("device-output")).toHaveTextContent("wrote ~/.config/smith/setups/personal.yaml");
    // A publish is offered only after the look at what the setup takes.
    expect(within(dialog).getByRole("button", { name: "Publish…" })).toBeDisabled();
    await user.click(within(dialog).getByRole("button", { name: "See what it takes…" }));
    await waitFor(() => expect(within(dialog).getByTestId("device-output")).toHaveTextContent("3 files, 6.4 KiB would be published"));
    // What the command printed is the names of the person's files, as text.
    expect(within(dialog).getByTestId("device-output")).toHaveTextContent(`home/.agents/skills/${hostile.markup}/SKILL.md`);
    expect(within(dialog).getByTestId("device-output")).toHaveTextContent("setup push --dry-run personal");
    await user.click(within(dialog).getByRole("button", { name: "Publish…" }));
    await waitFor(() => expect(within(dialog).getByTestId("device-output")).toHaveTextContent("published personal r1"));
    expect(api.calls).toContain("setups.publish personal");
    // Another name has not been looked at: no publish for it yet.
    await user.type(within(dialog).getByLabelText("Setup"), "x");
    expect(within(dialog).getByRole("button", { name: "Publish…" })).toBeDisabled();
    noMarkupCameAlive(container);
    await user.click(within(dialog).getByRole("button", { name: "Close" }));
    // The published setup is on the list, and its row publishes it again.
    const row = (await within(screen.getByTestId("setups")).findByText("personal")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Publish personal from this device" }));
    const again = await screen.findByRole("dialog");
    expect(within(again).getByLabelText("Setup")).toBeDisabled();
    expect(within(again).queryByRole("button", { name: "Write a manifest…" })).toBeNull();
    await user.click(within(again).getByRole("button", { name: "Close" }));
  });

  it("starts the sign-in of an MCP server in the terminal and says where it runs", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/setups");
    await user.click(await screen.findByRole("button", { name: "Details of default" }));
    const dialog = await screen.findByRole("dialog");
    const grants = await within(dialog).findByTestId("setup-grants");
    api.confirms = false;
    await user.click(within(grants).getByRole("button", { name: "Sign in again to the MCP server github" }));
    await waitFor(() => expect(api.calls).toContain("setups.oauthLogin default github"));
    expect(within(dialog).queryByRole("status")).toBeNull();
    api.confirms = true;
    await user.click(within(grants).getByRole("button", { name: "Sign in again to the MCP server github" }));
    expect(await within(dialog).findByRole("status")).toHaveTextContent("The login of github runs in your terminal");
    noMarkupCameAlive(container);
  });

  it("binds a sandbox to the current revision or pins it to that one", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/setups");
    await user.click(await screen.findByRole("button", { name: "Give default to a sandbox" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(within(dialog).getByLabelText("Sandbox"), "docs-1");
    // Only the current revision can be pinned here: the native question
    // shows what it holds. An earlier one is pinned with the command.
    await waitFor(() => expect(within(within(dialog).getByLabelText("Revision")).getAllByRole("option")).toHaveLength(2));
    await user.selectOptions(within(dialog).getByLabelText("Revision"), "r8");
    await user.click(within(dialog).getByRole("button", { name: "Bind" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("setups.bind docs-1 default@r8");
  });

  it("sets a secret without ever showing one", async () => {
    const user = userEvent.setup();
    const secret = "ghp_secretvalue0123456789";
    const { api, container } = renderApp("/setups");
    await user.click(await screen.findByRole("button", { name: "Secrets of default" }));
    const dialog = await screen.findByRole("dialog");
    const list = await within(dialog).findByTestId("secrets");
    const item = (name: string) => within(list).getByText(name).closest("li")!;
    expect(within(item("GITHUB_MCP_TOKEN")).getByText("set")).toBeInTheDocument();
    expect(within(item("SENTRY_AUTH_TOKEN")).getByText("not set")).toBeInTheDocument();
    // A secret that is set has no field holding it.
    expect(dialog.querySelectorAll("input")).toHaveLength(0);
    await user.click(within(item("SENTRY_AUTH_TOKEN")).getByRole("button", { name: "Set the value of SENTRY_AUTH_TOKEN" }));
    const field = within(dialog).getByLabelText("New value of SENTRY_AUTH_TOKEN");
    expect(field).toHaveAttribute("type", "password");
    await user.type(field, `${secret}{Enter}`);
    await waitFor(() => expect(within(item("SENTRY_AUTH_TOKEN")).getByText("set")).toBeInTheDocument());
    expect(api.secretsSeen).toEqual([secret]);
    credentialIsGone(container, secret);
    // A stored value is deleted only after the native confirmation.
    api.confirms = false;
    await user.click(within(item("GITHUB_MCP_TOKEN")).getByRole("button", { name: "Clear the value of GITHUB_MCP_TOKEN" }));
    await waitFor(() => expect(api.calls).toContain("setups.removeSecret default GITHUB_MCP_TOKEN"));
    expect(within(item("GITHUB_MCP_TOKEN")).getByText("set")).toBeInTheDocument();
    api.confirms = true;
    await user.click(within(item("GITHUB_MCP_TOKEN")).getByRole("button", { name: "Clear the value of GITHUB_MCP_TOKEN" }));
    await waitFor(() => expect(within(item("GITHUB_MCP_TOKEN")).getByText("not set")).toBeInTheDocument());
  });

  it("gives a setup to a sandbox", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/setups");
    await user.click(await screen.findByRole("button", { name: "Give default to a sandbox" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(within(dialog).getByLabelText("Sandbox"), "docs-1");
    await user.click(within(dialog).getByRole("button", { name: "Bind" }));
    await waitFor(() => expect(api.calls).toContain("setups.bind docs-1 default"));
  });

  it("keeps the binding dialog open when the native question is declined", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/setups");
    await user.click(await screen.findByRole("button", { name: "Give default to a sandbox" }));
    const dialog = await screen.findByRole("dialog");
    await user.selectOptions(within(dialog).getByLabelText("Sandbox"), "docs-1");
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Bind" }));
    await waitFor(() => expect(api.calls).toContain("setups.bind docs-1 default"));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Bind" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});

describe("Access screen", () => {
  it("lists the keys and revokes one only after the native confirmation", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/access");
    const table = await screen.findByTestId("keys");
    const row = (device: string) => within(table).getByText(device).closest("tr")!;
    expect(within(row("laptop")).getByText("every sandbox")).toBeInTheDocument();
    // An operator key is no key into a sandbox and says what it is instead;
    // it is not a key that reaches "no sandbox" by accident.
    expect(within(row("admin-laptop")).getByText("the control channel, with your rights")).toBeInTheDocument();
    expect(within(row("old-tablet")).getByText("revoked")).toBeInTheDocument();
    expect(within(row("old-tablet")).queryByRole("button")).toBeNull();
    noMarkupCameAlive(container);
    const revoke = async (device: string, choice: string) => {
      await user.click(within(row(device)).getByRole("button", { name: `Revoke the key of ${device}` }));
      await user.click(await screen.findByRole("menuitem", { name: choice }));
    };
    api.confirms = false;
    await revoke("laptop", "Revoke the key…");
    await waitFor(() => expect(api.calls).toContain("access.revoke laptop"));
    expect(within(row("laptop")).queryByText("revoked")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    api.confirms = true;
    await revoke("laptop", "Revoke the key…");
    await waitFor(() => expect(within(row("laptop")).getByText("revoked")).toBeInTheDocument());
    expect(await screen.findByRole("status")).toHaveTextContent("connections that are open stay open until they end");
  });

  it("revokes and disconnects as its own choice, and says whose connections were closed", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/access");
    const table = await screen.findByTestId("keys");
    const row = (device: string) => within(table).getByText(device).closest("tr")!;
    await user.click(within(row("laptop")).getByRole("button", { name: "Revoke the key of laptop" }));
    await user.click(await screen.findByRole("menuitem", { name: "Revoke and disconnect…" }));
    await waitFor(() => expect(api.calls).toContain("access.revoke laptop disconnect"));
    const status = await screen.findByRole("status");
    expect(status).toHaveTextContent("Closed the open connections of 2 sandboxes:");
    expect(status).toHaveTextContent("storefront-1");
    noMarkupCameAlive(container);
  });

  it("offers an operator key a revoke and no disconnect", async () => {
    const user = userEvent.setup();
    renderApp("/access");
    const table = await screen.findByTestId("keys");
    await user.click(within(within(table).getByText("admin-laptop").closest("tr")!).getByRole("button", { name: "Revoke the key of admin-laptop" }));
    expect(await screen.findByRole("menuitem", { name: "Revoke the key…" })).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Revoke and disconnect…" })).toBeNull();
  });

  it("shows a scope it does not know as unknown", async () => {
    const { api } = renderApp("/access");
    const keys = await api.access.keys();
    api.access.keys = async () => [{ ...keys[0]!, device: "future", scope: "unknown" }];
    const table = await screen.findByTestId("keys");
    expect(await within(table).findByText(/^unknown; see/)).toBeInTheDocument();
    expect(within(table).queryByText("no sandbox")).toBeNull();
  });

  it("adds a key for chosen sandboxes and shows the refusal of a private key", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/access");
    await screen.findByTestId("keys");
    await user.click(screen.getByRole("button", { name: "Add a device key" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Device name"), "phone");
    await user.type(within(dialog).getByLabelText("Public key"), "-----BEGIN OPENSSH PRIVATE KEY-----");
    await user.click(within(dialog).getByRole("button", { name: "Add the key" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("use the .pub file next to it");
    await user.clear(within(dialog).getByLabelText("Public key"));
    await user.type(within(dialog).getByLabelText("Public key"), "ssh-ed25519 AAAAC3Nza phone");
    await user.selectOptions(within(dialog).getByLabelText("The key is for"), "some");
    expect(within(dialog).getByRole("button", { name: "Add the key" })).toBeDisabled();
    await user.click(within(dialog).getByLabelText("docs-1"));
    // Declined in the native dialog, nothing is registered and the form
    // keeps what was typed.
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Add the key" }));
    await waitFor(() => expect(api.calls).toContain("access.add phone"));
    expect(within(dialog).getByLabelText("Device name")).toHaveValue("phone");
    expect(within(screen.getByTestId("keys")).queryByText("phone")).toBeNull();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Add the key" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(api.calls).toContain("access.add phone");
    expect(within((await within(await screen.findByTestId("keys")).findByText("phone")).closest("tr")!).getByText("docs-1")).toBeInTheDocument();
  });

  it("registers an operator key only with what it means on the screen, and after the confirmation", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/access");
    await screen.findByTestId("keys");
    await user.click(screen.getByRole("button", { name: "Add a device key" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Device name"), "desk");
    await user.type(within(dialog).getByLabelText("Public key"), "ssh-ed25519 AAAAC3Nza desk");
    expect(within(dialog).queryByRole("alert")).toBeNull();
    await user.selectOptions(within(dialog).getByLabelText("The key is for"), "operator");
    // What an operator key is stands in the form before it can be added.
    const warning = within(dialog).getByRole("alert");
    expect(warning).toHaveTextContent("your own login to this workstation");
    expect(warning).toHaveTextContent("download the whole content of any sandbox");
    expect(warning).toHaveTextContent("the address a stored key is sent to");
    expect(within(dialog).queryByText("Sandboxes the key reaches")).toBeNull();
    api.confirms = false;
    await user.click(within(dialog).getByRole("button", { name: "Add the key" }));
    await waitFor(() => expect(api.calls).toContain("access.add desk operator"));
    expect(within(screen.getByTestId("keys")).queryByText("desk")).toBeNull();
    api.confirms = true;
    await user.click(within(dialog).getByRole("button", { name: "Add the key" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const row = (await within(await screen.findByTestId("keys")).findByText("desk")).closest("tr")!;
    expect(within(row).getByText("the control channel, with your rights")).toBeInTheDocument();
  });
});

describe("Remotes screen", () => {
  it("shows which daemon is in effect and switches", async () => {
    const user = userEvent.setup();
    const { api } = renderApp("/remotes");
    const table = await screen.findByTestId("remotes");
    expect(screen.getByText("The application talks to the daemon of this host.")).toBeInTheDocument();
    const row = (name: string) => within(table).getByText(name).closest("tr")!;
    expect(within(row("lab")).getByText("never synced")).toBeInTheDocument();
    expect(within(row("lab")).getByText("10.0.4.20:2222")).toBeInTheDocument();
    // Going to a workstation is confirmed outside the page.
    api.confirms = false;
    await user.click(within(row("devbox")).getByRole("button", { name: "Use devbox" }));
    await waitFor(() => expect(api.calls).toContain("remotes.use devbox"));
    expect(within(row("devbox")).queryByText("current")).toBeNull();
    api.confirms = true;
    await user.click(within(row("devbox")).getByRole("button", { name: "Use devbox" }));
    expect(await within(row("devbox")).findByText("current")).toBeInTheDocument();
    expect(within(row("devbox")).queryByRole("button", { name: "Use devbox" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Use this host" }));
    await waitFor(() => expect(api.calls).toContain("remotes.use "));
    await waitFor(() => expect(within(row("devbox")).queryByText("current")).toBeNull());
  });

  it("syncs a remote, shows a failure as text, adds and forgets", async () => {
    const user = userEvent.setup();
    const { api, container } = renderApp("/remotes");
    const table = await screen.findByTestId("remotes");
    const row = (name: string) => within(table).getByText(name).closest("tr")!;
    await user.click(within(row("devbox")).getByRole("button", { name: "Sync devbox" }));
    expect(await screen.findByText("smith-storefront-1, smith-billing-api-1")).toBeInTheDocument();
    expect(screen.getByText("added storefront-1 to Herdr")).toBeInTheDocument();
    await user.click(within(row("lab")).getByRole("button", { name: "Sync lab" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Connection refused");
    expect(alert).toHaveTextContent("check that the workstation is on");
    noMarkupCameAlive(container);

    await user.click(screen.getByRole("button", { name: "Add a remote" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Name"), "attic");
    await user.type(within(dialog).getByLabelText("Gateway"), "attic.example");
    await user.type(within(dialog).getByLabelText("SSH port"), "22a22");
    expect(within(dialog).getByLabelText("SSH port")).toHaveValue("2222");
    await user.click(within(dialog).getByRole("button", { name: "Add the remote" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(await within(screen.getByTestId("remotes")).findByText("attic")).toBeInTheDocument();

    api.confirms = false;
    await user.click(within(row("attic")).getByRole("button", { name: "Forget attic" }));
    await waitFor(() => expect(api.calls).toContain("remotes.remove attic"));
    expect(within(table).getByText("attic")).toBeInTheDocument();
    api.confirms = true;
    await user.click(within(row("attic")).getByRole("button", { name: "Forget attic" }));
    await waitFor(() => expect(within(screen.getByTestId("remotes")).queryByText("attic")).toBeNull());
  });
});
