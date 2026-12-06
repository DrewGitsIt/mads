// A vitest config for one Stryker target. The repo's ui/vitest.config.ts
// crashes inside Stryker's sandbox (EISDIR on "electron": vi.mock("electron")
// resolves to the sandbox's electron/ source dir), so Stryker gets this narrow
// one, listing only the tests for the mutated file. Run Stryker with cwd=ui/.
import { createRequire } from "node:module";
const UI = process.cwd();
const req = createRequire(UI + "/package.json");
const { defineConfig } = req("vitest/config");
const react = req("@vitejs/plugin-react").default;
export default defineConfig({
  root: UI,
  plugins: [react()],
  test: {
    environment: "happy-dom",
    include: ["__TESTS__"],
    setupFiles: ["./src/setupTests.ts"],
  },
});
