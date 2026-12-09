// Aggregate local check: the fast subset of CI (.github/workflows/ci.yml)
// runnable from a dev machine with `npm run check`. CI remains the source of
// truth and additionally runs -race and the fuzz targets.
//
// Flags: --skip-tests (build/vet/lint only), --skip-ts, --skip-go.

import { spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const root = dirname(dirname(fileURLToPath(import.meta.url)));
// npm ships as a .cmd shim on Windows, which spawnSync cannot execute
// without a shell. Run npm's CLI JS through node instead when it sits
// beside the node executable (the standard installer/nvm layout).
const npmCli = join(dirname(process.execPath), "node_modules", "npm", "bin", "npm-cli.js");
const npmCmd = existsSync(npmCli)
  ? [process.execPath, npmCli]
  : [process.platform === "win32" ? "npm.cmd" : "npm"];

export function stepList(flags = []) {
  const skip = new Set(flags);
  const steps = [];
  if (!skip.has("--skip-go")) {
    steps.push(
      { name: "go build", cmd: "go", args: ["build", "./..."] },
      { name: "go vet", cmd: "go", args: ["vet", "./..."] },
      { name: "gofmt (tracked files)", cmd: "node", args: [join(root, "scripts", "check-gofmt.mjs")] },
      // staticcheck is optional locally (CI pins it via `go run`); skipped
      // with a warning when not installed.
      { name: "staticcheck (if installed)", cmd: "staticcheck", args: ["./..."], optional: true },
    );
    if (!skip.has("--skip-tests")) {
      steps.push({ name: "go test", cmd: "go", args: ["test", "./..."] });
    }
  }
  if (!skip.has("--skip-ts")) {
    const ts = (cwd, label) =>
      ["typecheck", "lint", ...(skip.has("--skip-tests") ? [] : ["test"])].map((script) => ({
        name: `${label} ${script}`,
        cmd: npmCmd[0],
        args: [...npmCmd.slice(1), "run", script],
        cwd: join(root, cwd),
      }));
    steps.push(...ts(".", "root"), ...ts("packages/opencode-v2-plugin", "opencode-v2-plugin"), ...ts("packages/pi-plugin", "pi-plugin"));
  }
  return steps;
}

function runStep(step) {
  const result = spawnSync(step.cmd, step.args, {
    cwd: step.cwd ?? root,
    stdio: "inherit",
    shell: false,
  });
  if (result.error) {
    if (result.error.code === "ENOENT" && step.optional) {
      console.log(`SKIP ${step.name} (not installed)`);
      return true;
    }
    console.error(`FAIL ${step.name}: could not start ${step.cmd}: ${result.error.message}`);
    return false;
  }
  const ok = result.status === 0;
  console.log(`${ok ? "PASS" : "FAIL"} ${step.name}`);
  return ok;
}

function main() {
  if (!existsSync(join(root, "go.mod"))) {
    console.error(`check.mjs: no go.mod at ${root}; run from the repo.`);
    process.exit(2);
  }
  const steps = stepList(process.argv.slice(2));
  let failed = 0;
  for (const step of steps) {
    if (!runStep(step)) failed += 1;
  }
  console.log(failed === 0 ? `check: all ${steps.length} steps passed` : `check: ${failed} step(s) failed`);
  process.exit(failed === 0 ? 0 : 1);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main();
}
