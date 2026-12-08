import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { navigation } from "@/navigation";
import { createAppRouter } from "@/routes";

describe("routes", () => {
  it("are the ones written in routes.tsx", () => {
    const router = createAppRouter();
    expect(Object.keys(router.routesByPath).sort()).toEqual(["/", "/access", "/host", "/profiles", "/projects", "/remotes", "/sandboxes/$name", "/setups"]);
  });

  it("give every navigation entry a screen", () => {
    const router = createAppRouter();
    for (const item of navigation.flatMap((g) => g.items)) {
      expect(Object.keys(router.routesByPath)).toContain(item.to);
    }
  });

  // The operator's requirement of 26 November 2026 (plan P9): routes are
  // defined in code, never generated from files. The generator would show
  // up as a plugin of the build or as its output file.
  it("are not generated from files", () => {
    // The tests run with the frontend directory as the working directory.
    const config = readFileSync(resolve(process.cwd(), "vite.config.ts"), "utf8");
    const manifest = readFileSync(resolve(process.cwd(), "package.json"), "utf8");
    expect(config).not.toMatch(/router-plugin|tanstackRouter|TanStackRouterVite/);
    expect(manifest).not.toMatch(/router-plugin|router-cli|router-generator/);
  });
});
