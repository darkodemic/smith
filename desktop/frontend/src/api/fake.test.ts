import { createFakeApi, hostile } from "./fake";

// The fake API has two faces. The screen tests take the hostile strings, to
// prove that text from outside stays text. The demo of the application
// takes plain data: a person looking at the screens reads markup in a name
// as a rendering fault of the application.

/** everything collects what the reads of the API return, as one string. */
async function everything(api: ReturnType<typeof createFakeApi>): Promise<string> {
  const snapshot = await api.snapshot();
  const parts: unknown[] = [snapshot, await api.host(), await api.gitIdentity()];
  for (const row of snapshot.sandboxes ?? []) {
    parts.push(await api.inspect(row.name));
    parts.push(await api.logs(row.name).catch((problem: unknown) => String(problem)));
  }
  const setups = await api.setups.list();
  parts.push(await api.projects.list(), await api.profiles.list(), await api.profiles.kinds(), setups, await api.access.keys(), await api.remotes.list());
  for (const setup of setups) parts.push(await api.setups.secrets(setup.name));
  return JSON.stringify(parts);
}

describe("the fake API", () => {
  it("shows plain data to a person: no markup anywhere in the demo", async () => {
    const text = await everything(createFakeApi(undefined, { plain: true }));
    expect(text).not.toContain("<");
    expect(text).not.toContain("pwned");
    expect(text).not.toContain(hostile.long);
    // The demo is still a fleet worth looking at.
    expect(text).toContain("storefront-1");
    expect(text).toContain("company-gateway");
  });

  it("carries the hostile strings for the screen tests by default", async () => {
    const text = await everything(createFakeApi());
    expect(text).toContain(JSON.stringify(hostile.markup).slice(1, -1));
    expect(text).toContain(JSON.stringify(hostile.bold).slice(1, -1));
    expect(text).toContain(hostile.long);
  });

  it("shows a sandbox it created", async () => {
    const api = createFakeApi(undefined, { plain: true });
    await api.create({ name: "notes", project: "storefront", agent: "", start: false, gitName: "", gitEmail: "" } as Parameters<typeof api.create>[0], () => {});
    expect((await api.inspect("notes")).name).toBe("notes");
  });
});
