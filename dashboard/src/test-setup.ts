import "@testing-library/jest-dom/vitest";
import { configure } from "@testing-library/react";

// The first test of a page also loads it (code splitting); on a busy computer that takes longer than the default 1 s.
configure({ asyncUtilTimeout: 4000 });

// Recharts' ResponsiveContainer needs ResizeObserver, which jsdom lacks.
class RO {
  observe() {}
  unobserve() {}
  disconnect() {}
}
(globalThis as unknown as { ResizeObserver: typeof RO }).ResizeObserver ??= RO;

// jsdom does not implement scrolling; the router resets scroll on navigation.
window.scrollTo = () => {};
