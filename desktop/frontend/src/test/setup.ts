import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterEach } from "vitest";

// jsdom has no scrolling; the router restores the scroll position on every
// navigation.
window.scrollTo = () => {};

afterEach(() => {
  cleanup();
  window.location.hash = "";
});
