import assert from "node:assert/strict";
import test from "node:test";
import { e2eFixturesChanged, stepList } from "./check.mjs";

test("step list mirrors the fast subset of CI", () => {
  const names = stepList([]).map((s) => s.name);
  for (const expected of [
    "go build",
    "go vet",
    "gofmt (tracked files)",
    "bundled binary contract",
    "go test",
    "root typecheck",
    "root lint",
    "root test",
    "opencode-v2-plugin typecheck",
    "opencode-v2-plugin lint",
    "opencode-v2-plugin test",
    "pi-plugin typecheck",
    "pi-plugin lint",
    "pi-plugin test",
  ]) {
    assert.ok(names.includes(expected), `missing step: ${expected}`);
  }
});

test("--skip-tests drops test steps only", () => {
  const names = stepList(["--skip-tests"]).map((s) => s.name);
  assert.ok(!names.some((n) => n.endsWith(" test")), names.join(", "));
  assert.ok(names.includes("go vet"));
  assert.ok(names.includes("pi-plugin lint"));
});

test("--skip-go and --skip-ts partition the steps", () => {
  assert.ok(stepList(["--skip-go"]).every((s) => !s.name.startsWith("go")));
  assert.ok(stepList(["--skip-ts"]).every((s) => s.name.startsWith("go") || s.name.startsWith("gofmt") || s.name.startsWith("staticcheck") || s.name.startsWith("bundled")));
});

test("e2eFixturesChanged sees working-tree and last-commit test/ changes", () => {
  const fakeGit = (porcelain, lastCommit) => (args) =>
    args[0] === "status" ? porcelain : lastCommit;
  assert.equal(e2eFixturesChanged(fakeGit(" M test/agentboxstandin/main.go\n", "")), true);
  assert.equal(e2eFixturesChanged(fakeGit("", "test/e2e/main_test.go\n")), true);
  assert.equal(e2eFixturesChanged(fakeGit("", "")), false);
  assert.equal(e2eFixturesChanged(fakeGit("  \n", " \n")), false);
});
