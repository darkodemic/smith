import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App, createQueryClient } from "@/app";
import type { SmithAPI } from "@/api/index";
import { createAppRouter } from "@/routes";
import { applyTheme, storedTheme } from "@/theme";
import "./index.css";

// Inside the application the page talks to the Go side through the
// generated bindings. Opened in a plain browser (npm run dev) there is no
// Go side, and the fake API stands in, so the screens can be worked on
// without a daemon.
//
// The fake API shows plain made-up data. ?hostile=1 makes it carry the
// hostile strings of the screen tests instead (markup in every place text
// comes from outside), to see in a real webview that they stay text.
function inApplication(): boolean {
  const w = window as unknown as {
    chrome?: { webview?: { postMessage?: unknown } };
    webkit?: { messageHandlers?: Record<string, unknown> };
  };
  // The message channel of the webview the toolkit embeds: WebView2 on
  // Windows, WebKit on Linux and macOS.
  return Boolean(w.chrome?.webview?.postMessage) || Boolean(w.webkit?.messageHandlers?.["external"]);
}

const params = new URLSearchParams(window.location.search);

async function loadApi(): Promise<SmithAPI> {
  // ?demo=1 shows the fixed data of the fake API inside the application
  // too (SMITH_DESKTOP_DEMO=1): the screens can be looked at, and shown to
  // someone, without a daemon and without touching one.
  if (inApplication() && params.get("demo") !== "1") return (await import("@/api/wails")).wailsApi;
  return (await import("@/api/fake")).createFakeApi(undefined, { plain: params.get("hostile") !== "1" });
}

// A file or a link dropped on the window would make the webview navigate
// to it, away from the application and its content security policy. The
// window takes no drops.
for (const type of ["dragover", "drop"] as const) {
  document.addEventListener(type, (event) => event.preventDefault());
}

async function start() {
  // ?theme=light or ?theme=dark shows one theme without storing the choice,
  // for a screenshot; otherwise the stored choice applies, else the system's.
  const forced = params.get("theme");
  applyTheme(forced === "light" || forced === "dark" ? forced : storedTheme());
  const api = await loadApi();
  const router = createAppRouter();
  const queryClient = createQueryClient();
  createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <App api={api} router={router} queryClient={queryClient} />
    </StrictMode>,
  );
  if (params.get("selftest") === "1") {
    (await import("@/selftest")).runSelftest(router);
  }
}

void start();
