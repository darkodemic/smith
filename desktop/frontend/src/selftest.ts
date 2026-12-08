import type { AppRouter } from "@/routes";

// The self-test of a build in the real webview (see selftest.go). It runs
// only when the application was started for it: the page then walks its
// screens and reports what it sees. It asserts nothing itself; the process
// that started the application reads the reports.

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

async function report(stage: string, data: unknown): Promise<void> {
  const { Report } = await import("../bindings/github.com/darkodemic/smith/desktop/selftest");
  await Report(stage, JSON.stringify(data));
}

async function waitFor(selector: string, timeout = 8000): Promise<Element | null> {
  const end = performance.now() + timeout;
  while (performance.now() < end) {
    const el = document.querySelector(selector);
    if (el) return el;
    await sleep(100);
  }
  return null;
}

const text = (selector: string) => document.querySelector(selector)?.textContent ?? null;

/**
 * probePolicy tries what the content security policy forbids and says what
 * happened: an inline script, an inline style element, and a request to
 * another origin. Each has to come back blocked.
 */
async function probePolicy(): Promise<Record<string, string>> {
  const w = window as unknown as { __selftestInline?: number };
  const script = document.createElement("script");
  script.textContent = "window.__selftestInline = 1";
  document.head.append(script);
  script.remove();

  const style = document.createElement("style");
  style.textContent = "#selftest-probe { width: 123px }";
  const box = document.createElement("div");
  box.id = "selftest-probe";
  document.body.append(style, box);
  const width = getComputedStyle(box).width;
  style.remove();
  box.remove();

  const request = await fetch("https://selftest.invalid/probe").then(
    () => "allowed",
    () => "blocked",
  );
  await sleep(50);
  return {
    inlineScript: w.__selftestInline === 1 ? "ran" : "blocked",
    inlineStyle: width === "123px" ? "applied" : "blocked",
    foreignRequest: request,
  };
}

/**
 * probeRuntime asks the toolkit's runtime for two things the application
 * does not offer its page: the text of the clipboard and a fact about the
 * system. Both are harmless to ask and both have to be refused (403); a 200
 * means the page can reach the whole runtime, opening addresses included.
 */
async function probeRuntime(): Promise<Record<string, string>> {
  const ask = (object: number, method: number) =>
    fetch("/wails/runtime", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ object, method, args: {} }) }).then(
      (response) => String(response.status),
      (err) => `failed: ${String(err)}`,
    );
  return { clipboardText: await ask(1, 1), systemIsDarkMode: await ask(8, 0) };
}

export async function runSelftest(router: AppRouter): Promise<void> {
  const violations: string[] = [];
  document.addEventListener("securitypolicyviolation", (e) => {
    violations.push(`${e.violatedDirective} ${e.blockedURI}`);
  });
  // A list without violations proves nothing unless the policy is known to
  // be applied. Three probes that the policy has to block come first; the
  // report says whether each was, and the violations they caused are kept
  // apart from the ones of the application itself.
  const probes = await probePolicy();
  const expected = violations.splice(0);
  await report("policy", { probes, violationsOfTheProbes: expected });
  await report("runtime", await probeRuntime());
  try {
    await waitFor('[data-testid="target"]');
    await sleep(1500);
    const rows = Array.from(document.querySelectorAll('[data-testid="fleet-row"]'));
    await report("fleet", {
      userAgent: navigator.userAgent,
      href: window.location.href,
      target: text('[data-testid="target"]'),
      title: text("h1"),
      rows: rows.length,
      firstRow: rows[0]?.textContent ?? null,
      // Markup in a name must still be text: no element may have come of it.
      injected: document.querySelectorAll('[data-testid="fleet"] img, [data-testid="fleet"] script, [data-testid="fleet"] b').length,
      font: getComputedStyle(document.body).fontFamily,
      fontsLoaded: Array.from(document.fonts).filter((f) => f.status === "loaded").map((f) => f.family),
      background: getComputedStyle(document.body).backgroundColor,
      scheme: window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light",
      alert: text('[role="alert"]'),
    });

    const first = rows[0]?.querySelector("a");
    if (first) {
      (first as HTMLAnchorElement).click();
      await waitFor('[role="tablist"]');
      await sleep(800);
      await report("sandbox", { href: window.location.href, title: text("h1"), sections: Array.from(document.querySelectorAll("h2")).map((h) => h.textContent), alert: text('[role="alert"]') });
    }

    await router.navigate({ to: "/host" });
    await waitFor("h2");
    await sleep(1200);
    await report("host", {
      href: window.location.href,
      title: text("h1"),
      sections: Array.from(document.querySelectorAll("h2")).map((h) => h.textContent),
      facts: Array.from(document.querySelectorAll("dl")).map((dl) => dl.textContent),
      alert: text('[role="alert"]'),
    });
    await router.navigate({ to: "/" });
    await sleep(300);
  } catch (err) {
    await report("error", String(err));
  }
  await report("csp", { violations });
  await report("done", {});
}
