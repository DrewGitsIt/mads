// A vitest config for one Stryker target. The repo's ui/vitest.config.ts
// crashes inside Stryker's sandbox (EISDIR on "electron": vi.mock("electron")
// resolves to the sandbox's electron/ source dir), so Stryker gets this narrow
// one, listing the tests that import the mutated file (config/importers.py).
// The alias sends a bare "electron" to the package, not the sandbox's
// electron/ source dir: without it, targets whose tests vi.mock("electron")
// (electron/linkOpener.ts) still crash with EISDIR. Run Stryker with cwd=ui/.
import { createRequire } from "node:module";
const UI = process.cwd();
const req = createRequire(UI + "/package.json");
const { defineConfig } = req("vitest/config");
const react = req("@vitejs/plugin-react").default;
export default defineConfig({
  root: UI,
  plugins: [react()],
  resolve: { alias: [{ find: /^electron$/, replacement: req.resolve("electron") }] },
  test: {
    environment: "happy-dom",
    include: [__TESTS__],
    setupFiles: ["./src/setupTests.ts"],
  },
});
