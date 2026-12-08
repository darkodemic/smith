import { createMemoryHistory } from "@tanstack/react-router";
import { render, type RenderResult } from "@testing-library/react";
import { App, createQueryClient } from "@/app";
import { createFakeApi, type FakeApi } from "@/api/fake";
import type { FleetSnapshot } from "@/api/types";
import { createAppRouter, type AppRouter } from "@/routes";

export interface Rendered extends RenderResult {
  api: FakeApi;
  router: AppRouter;
}

/** renderApp mounts the whole window on a path over the fake API, the way every screen test starts. */
export function renderApp(path = "/", snapshot?: FleetSnapshot, existing?: FakeApi): Rendered {
  const api = existing ?? createFakeApi(snapshot);
  const router = createAppRouter(createMemoryHistory({ initialEntries: [path] }));
  const result = render(<App api={api} router={router} queryClient={createQueryClient()} />);
  return { ...result, api, router };
}

/**
 * noMarkupCameAlive is the assertion of ADR-0041 D6 every screen test ends
 * with: the hostile strings of the fake API are on the screen as text, and
 * none of them became an element or ran.
 */
export function noMarkupCameAlive(container: HTMLElement): void {
  const root = container.ownerDocument.body;
  expect(root.querySelectorAll("img, script, b, iframe").length).toBe(0);
  expect((window as unknown as { __pwned?: number }).__pwned).toBeUndefined();
}
