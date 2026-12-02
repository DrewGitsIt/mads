// check-app-modules.mjs fails if the packed app.asar lacks a module the
// Electron main or shell host requires (scripts/build-app.sh runs it): a
// missing one only shows up at runtime, as the shell host dying when the
// first terminal opens.
//
//   node scripts/check-app-modules.mjs path/to/app.asar
import { createRequire } from "node:module";
import { builtinModules } from "node:module";

const require = createRequire(new URL("../ui/package.json", import.meta.url));
const asar = require("@electron/asar");
const archive = process.argv[2];
if (!archive) throw new Error("usage: check-app-modules.mjs APP.ASAR");

const files = asar.listPackage(archive).map((f) => f.replace(/\\/g, "/"));
const builtins = new Set([...builtinModules, "electron"]);
const missing = new Set();
for (const f of files.filter((f) => f.startsWith("/dist-electron/") && f.endsWith(".js"))) {
  const src = asar.extractFile(archive, f.slice(1)).toString();
  for (const [, spec] of src.matchAll(/require\("([^"]+)"\)/g)) {
    if (spec.startsWith(".") || spec.startsWith("node:") || builtins.has(spec)) continue;
    const pkg = spec.startsWith("@") ? spec.split("/").slice(0, 2).join("/") : spec.split("/")[0];
    if (!files.includes(`/node_modules/${pkg}/package.json`)) missing.add(`${pkg} (required by ${f})`);
  }
}
if (missing.size) {
  console.error(`app.asar is missing modules main needs:\n  ${[...missing].join("\n  ")}\nadd them to files in ui/electron-builder.yml`);
  process.exit(1);
}
console.log("app.asar holds every module main requires");
