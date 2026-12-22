// Aggregate local check: the fast subset of CI (.github/workflows/ci.yml)
// runnable from a dev machine with `npm run check`. CI remains the source of
// truth and additionally runs -race and the fuzz targets.
//
// Flags: --skip-tests (build/vet/lint only), --skip-ts, --skip-go.

import { spawnSync } from "node:child_process";
import { closeSync, existsSync, openSync, readFileSync, unlinkSync, writeSync } from "node:fs";
import { tmpdir } from "node:os";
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
      { name: "bundled binary contract", cmd: "node", args: [join(root, "scripts", "check-bundled.mjs")] },
      // staticcheck is optional locally (CI pins it via `go run`); skipped
      // with a warning when not installed.
      { name: "staticcheck (if installed)", cmd: "staticcheck", args: ["./..."], optional: true },
    );
    if (!skip.has("--skip-tests")) {
      steps.push({ name: "go test", cmd: "go", args: ["test", "./..."] });
    }
  }
  if (!skip.has("--skip-ts")) {
    // Version lockstep is cheap and needs no toolchain; CI runs it in the TS
    // job, so it belongs to this half of the partition.
    steps.push({ name: "version lockstep", cmd: "node", args: [join(root, "scripts", "check-versions.mjs")] });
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

// The e2e suite builds the agentbox stand-in as a subprocess, outside the
// test binary's import graph, so `go test` caching cannot see stand-in
// changes and can serve a stale pass. When fixtures under test/ changed
// (working tree, or the last commit), main() adds an uncached e2e re-run.
function gitOut(args) {
  const result = spawnSync("git", args, { cwd: root, encoding: "utf8", windowsHide: true });
  return result.status === 0 ? result.stdout : "";
}

export function e2eFixturesChanged(git = gitOut) {
  if (git(["status", "--porcelain", "--", "test/"]).trim() !== "") return true;
  return git(["diff", "--name-only", "HEAD~1", "HEAD", "--", "test/"]).trim() !== "";
}

// Single-flight: two concurrent local checks duplicate minutes of work and
// contend on the Go build cache (a stray `go vet` once slowed a targeted
// test 7x). The lock lives in tmpdir, keyed by repo path, so it never
// dirties the tree; a lock whose pid is dead is stale and taken over.
function checkLockPath() {
  let hash = 0;
  for (const ch of root) hash = (hash * 31 + ch.charCodeAt(0)) >>> 0;
  return join(tmpdir(), `antakarsa-check-${hash.toString(36)}.lock`);
}

function acquireCheckLock() {
  const lockPath = checkLockPath();
  for (let attempt = 0; attempt < 2; attempt += 1) {
    try {
      const fd = openSync(lockPath, "wx");
      writeSync(fd, String(process.pid));
      closeSync(fd);
      return lockPath;
    } catch (err) {
      if (err.code !== "EEXIST") throw err;
      let pid = Number.NaN;
      try {
        pid = Number.parseInt(readFileSync(lockPath, "utf8"), 10);
      } catch {
        // Unreadable lock: treat as stale and retry the takeover below.
      }
      let alive = false;
      if (Number.isInteger(pid)) {
        try {
          process.kill(pid, 0);
          alive = true;
        } catch (killErr) {
          alive = killErr.code === "EPERM";
        }
      }
      if (alive) {
        console.error(`check: another run is already in progress (pid ${pid}, ${lockPath}).`);
        console.error("check: wait for it, or stop it; duplicate runs only contend on the build cache.");
        process.exit(2);
      }
      try {
        unlinkSync(lockPath);
      } catch {
        // Someone else took it first; the retry loop re-reads the new pid.
      }
    }
  }
  console.error(`check: could not take the single-flight lock at ${lockPath}.`);
  process.exit(2);
}

function runStep(step) {
  const result = spawnSync(step.cmd, step.args, {
    cwd: step.cwd ?? root,
    stdio: "inherit",
    shell: false,
    windowsHide: true,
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
  const lockPath = acquireCheckLock();
  const releaseLock = () => {
    try {
      unlinkSync(lockPath);
    } catch {
      // Already gone (stale takeover raced us); nothing to release.
    }
  };
  process.on("exit", releaseLock);
  for (const signal of ["SIGINT", "SIGTERM"]) {
    process.on(signal, () => {
      releaseLock();
      process.exit(signal === "SIGINT" ? 130 : 143);
    });
  }
  const flags = process.argv.slice(2);
  const steps = stepList(flags);
  if (!flags.includes("--skip-go") && !flags.includes("--skip-tests") && e2eFixturesChanged()) {
    const at = steps.findIndex((s) => s.name === "go test");
    if (at >= 0) {
      steps.splice(at + 1, 0, {
        name: "go test (e2e fixtures changed, -count=1)",
        cmd: "go",
        args: ["test", "-count=1", "./test/..."],
      });
    }
  }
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
