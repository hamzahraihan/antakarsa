// Fail if any tracked .go file is not gofmt-clean. Tracked files only, so
// local worktrees under .ak/ and node_modules never pollute the result.

import { spawnSync } from "node:child_process";

const ls = spawnSync("git", ["ls-files", "*.go"], { encoding: "utf8", windowsHide: true });
if (ls.error || ls.status !== 0) {
  console.error("check-gofmt: git ls-files failed");
  process.exit(2);
}
const files = ls.stdout.split(/\r?\n/).filter(Boolean);
const fmt = spawnSync("gofmt", ["-l", ...files], { encoding: "utf8", windowsHide: true });
if (fmt.error || fmt.status !== 0) {
  console.error("check-gofmt: gofmt failed to run");
  process.exit(2);
}
const bad = fmt.stdout.split(/\r?\n/).filter(Boolean);
if (bad.length > 0) {
  console.error(`gofmt: not formatted:\n${bad.join("\n")}`);
  process.exit(1);
}
console.log(`gofmt: ${files.length} tracked .go files clean`);
