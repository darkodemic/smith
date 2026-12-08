// The theme of the window: the system's choice unless the person made one.
// The choice is a data-theme attribute on the root element, which index.css
// reads; it is remembered in localStorage, which stays on this device.

export type Theme = "system" | "light" | "dark";

const key = "smith.theme";

export function storedTheme(): Theme {
  try {
    const value = window.localStorage.getItem(key);
    return value === "light" || value === "dark" ? value : "system";
  } catch {
    return "system";
  }
}

export function applyTheme(theme: Theme): void {
  const root = document.documentElement;
  if (theme === "system") root.removeAttribute("data-theme");
  else root.setAttribute("data-theme", theme);
}

export function setTheme(theme: Theme): void {
  try {
    if (theme === "system") window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, theme);
  } catch {
    // Without storage the choice lasts until the window closes.
  }
  applyTheme(theme);
}
