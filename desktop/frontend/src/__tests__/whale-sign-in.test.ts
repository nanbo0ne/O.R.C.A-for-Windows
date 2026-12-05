import assert from "node:assert/strict";
import { WhaleSignInOwner } from "../lib/whaleSignIn";

const owner = new WhaleSignInOwner();
const first = owner.begin()!;
assert.ok(first);
assert.equal(owner.begin(), null, "double click must not launch another start");
assert.equal(owner.cancel(), first, "cancel targets the pending start too");
const second = owner.begin()!;
assert.notEqual(second, first);
assert.equal(owner.owns(first), false, "late start cannot begin polling");
assert.equal(owner.release(first), false, "old completion cannot clear the next attempt");
assert.equal(owner.owns(second), true);
assert.equal(owner.release(second), true);
assert.equal(owner.release(second), false, "completion is consumed once");
console.log("whale-sign-in: ok");
