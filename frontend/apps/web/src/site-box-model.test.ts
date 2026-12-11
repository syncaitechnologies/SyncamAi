import assert from "node:assert/strict";
import test from "node:test";
import { canRestart, linuxInstallCommand, removeCameraQuestion, restartFailure } from "./site-box-model.ts";

test("removing a camera asks first and says past alerts stay", () => {
  assert.match(removeCameraQuestion("Gate 1"), /^Remove "Gate 1"\?/);
  assert.match(removeCameraQuestion("Gate 1"), /Past alerts stay/);
  assert.match(removeCameraQuestion("  "), /^Remove "this camera"\?/);
});

test("older boxes get a clear explanation instead of a raw error", () => {
  assert.match(restartFailure("unknown setup task 'restart'"), /older version/);
  assert.match(restartFailure("The site box is taking too long. Try again."), /older version/);
});

test("offline and server messages are passed on in plain words", () => {
  assert.match(restartFailure("The site box did not pick this up. Check that it is online."), /on, awake and connected/);
  const offline = "The site box is offline, so it cannot be restarted from here. Check that the computer is switched on, awake and connected to the internet.";
  assert.equal(restartFailure(offline), offline);
  assert.match(restartFailure(""), /could not be restarted/);
  assert.match(restartFailure(undefined), /could not be restarted/);
});

test("only managers see the button, and only while the box is online", () => {
  assert.equal(canRestart(true, true), true);
  assert.equal(canRestart(true, false), false);
  assert.equal(canRestart(false, true), false);
});

test("the Linux install command downloads, unpacks and pairs in one line", () => {
  const command = linuxInstallCommand("K7Q4-XM92");
  assert.equal(
    command,
    "curl -fsSL https://github.com/syncaitechnologies/SyncamAi/releases/latest/download/SyncCamBox-linux-x86_64.tar.gz | tar -xz && sudo ./syncam-box/install.sh --code K7Q4-XM92",
  );
  assert.ok(linuxInstallCommand("K7Q4; rm -rf /").endsWith("--code K7Q4rm-rf"), "only code characters reach the shell");
});
