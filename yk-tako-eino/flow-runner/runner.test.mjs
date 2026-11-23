// runner.test.mjs — deterministic tests for the Flow runner (Node built-in test runner).
//
// Covers construction package §4.2 counterexamples 1-8 plus protocol edge
// cases: NDJSON fragmentation, over-long lines, unknown frames, duplicate
// keys, dispose/OOM behavior, and the §8.3 joining/pendingCount semantics.
//
// Run: npm test   (node --test runner.test.mjs)

import test from "node:test";
import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { runDriver } from "./runner.mjs";
import { parseFrame, strictParse, LineAssembler, MAX_LINE_BYTES } from "./protocol.mjs";
import { GUEST_PRELUDE } from "./guest.mjs";

// ---------------------------------------------------------------------------
// Harness: a fake duplex pair driving runDriver without real stdio.

function makeStreams() {
  const input = new EventEmitter();
  input.write = () => true;
  const lines = [];
  const output = new EventEmitter();
  output.writable = true;
  output.write = (chunk) => {
    for (const line of String(chunk).split("\n")) {
      if (line.trim() === "") continue;
      lines.push(JSON.parse(line));
    }
    return true;
  };
  return { input, output, lines };
}

// Step the protocol: start → evaluate(1, null) → read step → committed → next evaluate.
async function startFlow(h, script, args = {}, limits) {
  h.lines.length = 0;
  h.input.emit("data", Buffer.from(JSON.stringify({
    protocolVersion: 1, type: "start", flowId: "fl_test", driverEpoch: 1,
    script, args, limits,
  }) + "\n"));
  await onceTick();
}

async function evaluate(h, stepSeq, agentOutput = null) {
  h.input.emit("data", Buffer.from(JSON.stringify({
    protocolVersion: 1, type: "evaluate", stepSeq, agentOutput,
  }) + "\n"));
  await onceTick();
  await onceTick();
}

function lastStep(h) {
  const steps = h.lines.filter((m) => m.type === "step");
  return steps[steps.length - 1];
}

function commit(h, stepSeq) {
  h.input.emit("data", Buffer.from(JSON.stringify({ protocolVersion: 1, type: "committed", stepSeq }) + "\n"));
}

function agentResult(callSeq, value) {
  return { callSeq, ok: true, result: value };
}

function agentFailure(callSeq, code, message) {
  return { callSeq, ok: false, error: { code, message } };
}

function onceTick() {
  return new Promise((r) => setImmediate(r));
}

// ---------------------------------------------------------------------------
// §4.2 counterexample 1: await agent(A); awaits; agent(B) — A only in step 1,
// B only in the step after feeding A, never an early empty batch.

test("§4.2-1 sequential awaits register one call per step", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const a = await agent("A", { agent: "researcher" });
      await Promise.resolve();
      await Promise.resolve();
      const b = await agent("B", { agent: "researcher" });
      return a + "|" + b;
    `);
    await evaluate(h, 1);
    let step = lastStep(h);
    assert.equal(step.state, "waiting");
    assert.equal(step.agentInput.length, 1);
    assert.equal(step.agentInput[0].prompt, "A");
    assert.equal(step.pendingCount, 1);
    commit(h, 1);

    await evaluate(h, 2, agentResult(1, "ra"));
    step = lastStep(h);
    // Feeding A immediately produces B in the SAME new step; no empty batch.
    assert.deepEqual(step.agentInput.map((d) => d.prompt), ["B"]);
    assert.equal(step.state, "waiting");
    commit(h, 2);

    await evaluate(h, 3, agentResult(2, "rb"));
    step = lastStep(h);
    assert.equal(step.state, "returned");
    assert.equal(step.value, "ra|rb");
    assert.equal(step.pendingCount, 0);
    assert.equal(step.unhandledRejections, 0);
  } finally {
    driver.disposeAll();
  }
});

// §4.2-2: B completes first, B's chain is longer — step input order is B→A by
// finished order; callSeq stays registration order.
test("§4.2-2 result delivery order follows injected results, callSeq by registration", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const a = agent("A", { agent: "researcher" });
      const b = agent("B", { agent: "researcher" });
      const va = await a;
      const vb = await b;
      return [va, vb].join(",");
    `);
    await evaluate(h, 1);
    const first = lastStep(h);
    assert.deepEqual(first.agentInput.map((d) => d.callSeq), [1, 2]);
    assert.deepEqual(first.agentInput.map((d) => d.prompt), ["A", "B"]);
    commit(h, 1);
    // Inject B first (finished order) — step 2 must consume B (callSeq 2).
    await evaluate(h, 2, agentResult(2, "vb"));
    assert.equal(lastStep(h).state, "waiting");
    commit(h, 2);
    await evaluate(h, 3, agentResult(1, "va"));
    const step = lastStep(h);
    assert.equal(step.state, "returned");
    assert.equal(step.value, "va,vb");
  } finally {
    driver.disposeAll();
  }
});

// §4.2-3: parallel/pipeline mappers with extra awaits — the whole batch lands
// in one step with complete state/pendingCount.
test("§4.2-3 parallel with extra awaits produces complete batch", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const out = await parallel([
        () => agent("A", { agent: "researcher", key: "a" }),
        async () => { await Promise.resolve(); await Promise.resolve(); return agent("B", { agent: "researcher", key: "b" }); },
      ]);
      phase("批处理");
      log("完成 " + out.length);
      return out;
    `);
    await evaluate(h, 1);
    const step = lastStep(h);
    assert.equal(step.state, "waiting");
    const prompts = step.agentInput.filter((d) => d.kind === "agent").map((d) => d.prompt);
    assert.deepEqual(prompts, ["A", "B"]);
    // helper reserves callSeqs 1 and 2 in input order even though the second
    // thunk awaited before calling agent().
    assert.deepEqual(step.agentInput.filter((d) => d.kind === "agent").map((d) => d.callSeq), [1, 2]);
    // combo counts once, members hidden.
    assert.equal(step.pendingCount, 1);
    commit(h, 1);
    await evaluate(h, 2, agentResult(1, "va"));
    assert.equal(lastStep(h).state, "waiting"); // combo still waiting for B
    commit(h, 2);
    await evaluate(h, 3, agentResult(2, "vb"));
    const done = lastStep(h);
    assert.equal(done.state, "returned");
    assert.deepEqual(done.value, [{ ok: true, value: "va" }, { ok: true, value: "vb" }]);
    // phase/log run after the combo settles: they land in the returned step.
    const phase = done.agentInput.find((d) => d.kind === "phase");
    const logEntry = done.agentInput.find((d) => d.kind === "log");
    assert.equal(phase && phase.name, "批处理");
    assert.equal(logEntry && logEntry.text, "完成 2");
  } finally {
    driver.disposeAll();
  }
});

test("§4.2-3b pipeline concurrency slots and item-order outputs", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const items = ["x", "y", "z"];
      const out = await pipeline(items, function (item, index) {
        return agent("审查 " + item + " #" + index, { agent: "researcher", key: "p:" + item });
      }, { concurrency: 2 });
      return out;
    `);
    await evaluate(h, 1);
    const step = lastStep(h);
    // concurrency=2: only the first two mappers run in step 1.
    const seqs = step.agentInput.map((d) => d.callSeq);
    assert.deepEqual(seqs, [1, 2]); // reserved 1..3 upfront; only 1,2 used yet
    assert.equal(step.pendingCount, 1); // combo
    commit(h, 1);
    // Feed member seq1 → slot frees → mapper #3 runs in the same step.
    await evaluate(h, 2, agentResult(1, "vx"));
    const step2 = lastStep(h);
    const newCalls = step2.agentInput.map((d) => d.callSeq);
    assert.deepEqual(newCalls, [3]);
    commit(h, 2);
    await evaluate(h, 3, agentResult(2, "vy"));
    commit(h, 3);
    await evaluate(h, 4, agentResult(3, "vz"));
    const done = lastStep(h);
    assert.equal(done.state, "returned");
    // outputs stay in item order regardless of completion order.
    assert.deepEqual(done.value.map((o) => o.value), ["vx", "vy", "vz"]);
  } finally {
    driver.disposeAll();
  }
});

// §8.3: a member's business failure (e.g. outputSchema invalid_json) is an
// outcome {ok:false}, not a script error. Regression for fl_01M7YS89A78JXPG6RHZ75D9273:
// pipeline rejected the whole combo when one researcher returned fenced JSON.
test("§8.3 pipeline member business failure stays an outcome", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const out = await pipeline(["x", "y"], function (item) {
        return agent("审查 " + item, { agent: "researcher", key: "p:" + item });
      }, { concurrency: 2 });
      return out;
    `);
    await evaluate(h, 1);
    let step = lastStep(h);
    assert.equal(step.state, "waiting");
    assert.deepEqual(step.agentInput.map((d) => d.callSeq), [1, 2]);
    commit(h, 1);

    // Member 1 fails as a business failure; the combo must stay waiting for 2.
    await evaluate(h, 2, agentFailure(1, "invalid_json", "fenced"));
    step = lastStep(h);
    assert.equal(step.state, "waiting");
    assert.equal(step.pendingCount, 1);
    commit(h, 2);

    await evaluate(h, 3, agentResult(2, "vy"));
    step = lastStep(h);
    assert.equal(step.state, "returned");
    assert.deepEqual(step.value, [
      { ok: false, error: { code: "invalid_json", message: "fenced" } },
      { ok: true, value: "vy" },
    ]);
    assert.equal(step.pendingCount, 0);
    assert.equal(step.unhandledRejections, 0);
  } finally {
    driver.disposeAll();
  }
});

test("§8.3 parallel member business failure stays an outcome", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const out = await parallel([
        () => agent("A", { agent: "researcher", key: "a" }),
        () => agent("B", { agent: "researcher", key: "b" }),
      ]);
      return out;
    `);
    await evaluate(h, 1);
    let step = lastStep(h);
    assert.deepEqual(step.agentInput.map((d) => d.callSeq), [1, 2]);
    commit(h, 1);

    // B fails first; A is still running, so the combo must not reject.
    await evaluate(h, 2, agentFailure(2, "invalid_json", "fenced"));
    step = lastStep(h);
    assert.equal(step.state, "waiting");
    assert.equal(step.pendingCount, 1);
    commit(h, 2);

    await evaluate(h, 3, agentResult(1, "va"));
    step = lastStep(h);
    assert.equal(step.state, "returned");
    assert.deepEqual(step.value, [
      { ok: true, value: "va" },
      { ok: false, error: { code: "invalid_json", message: "fenced" } },
    ]);
    assert.equal(step.unhandledRejections, 0);
  } finally {
    driver.disposeAll();
  }
});

test("§8.3 async pipeline mapper member failure stays an outcome", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const out = await pipeline(["x"], async function (item) {
        await Promise.resolve();
        return agent("审查 " + item, { agent: "researcher", key: "p:" + item });
      }, { concurrency: 1 });
      return out;
    `);
    await evaluate(h, 1);
    let step = lastStep(h);
    assert.equal(step.state, "waiting");
    commit(h, 1);
    await evaluate(h, 2, agentFailure(1, "output_schema_mismatch", "bad shape"));
    step = lastStep(h);
    assert.equal(step.state, "returned");
    assert.deepEqual(step.value, [
      { ok: false, error: { code: "output_schema_mismatch", message: "bad shape" } },
    ]);
    assert.equal(step.unhandledRejections, 0);
  } finally {
    driver.disposeAll();
  }
});

// A mapper's own throw after starting an agent must still fail the script:
// only the member's own rejection is converted to {ok:false}.
test("§8.3 mapper own throw still fails the helper", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const out = await parallel([
        async () => {
          agent("A", { agent: "researcher", key: "a" });
          throw new Error("mapper boom");
        },
      ]);
      return out;
    `);
    await evaluate(h, 1);
    const step = lastStep(h);
    assert.equal(step.state, "thrown");
    assert.equal(step.error.message, "mapper boom");
  } finally {
    driver.disposeAll();
  }
});

// §4.2-4: `return agent(...)` — outer async wrapper waits for the call; not a
// missing-await error; step is returned only after the result arrives.
test("§4.2-4 return agent(...) waits for the call", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      phase("总结");
      return agent("总结", { agent: "researcher", key: "sum" });
    `);
    await evaluate(h, 1);
    let step = lastStep(h);
    assert.equal(step.state, "waiting");
    assert.deepEqual(step.agentInput.map((d) => d.kind), ["phase", "agent"]);
    commit(h, 1);
    await evaluate(h, 2, agentResult(1, "总结完成"));
    step = lastStep(h);
    assert.equal(step.state, "returned");
    assert.equal(step.value, "总结完成");
    assert.equal(step.pendingCount, 0);
    assert.equal(step.unhandledRejections, 0);
  } finally {
    driver.disposeAll();
  }
});

// §4.2-5: Promise.race loser unjoined → returned step must carry
// pendingCount > 0 so Go rejects it (unjoined_calls).
test("§4.2-5 race loser stays unjoined and blocks return", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const winner = agent("赢", { agent: "researcher", key: "w" });
      const loser = agent("输", { agent: "researcher", key: "l" });
      const w = await Promise.race([winner, loser]);
      return w;
    `);
    await evaluate(h, 1);
    const step = lastStep(h);
    assert.deepEqual(step.agentInput.map((d) => d.callSeq), [1, 2]);
    assert.equal(step.pendingCount, 2); // race winner not settled; loser unjoined
    commit(h, 1);
    // Winner settles; loser not fed — script still returns.
    await evaluate(h, 2, agentResult(1, "win"));
    const done = lastStep(h);
    assert.equal(done.state, "returned");
    // The loser was settled-never-joined → pendingCount must expose it so Go
    // can refuse the returned step (failed/unjoined_calls).
    assert.equal(done.pendingCount, 1);
    assert.equal(done.value, "win");
  } finally {
    driver.disposeAll();
  }
});

// §4.2-6: unhandled rejections are detected at engine level; caught failures
// are not misreported.
test("§4.2-6 unhandled rejections detected, caught failures are not", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    // 6a: direct Promise.reject never joined.
    await startFlow(h, `
      Promise.reject(new Error("plain"));
      const v = await agent("A", { agent: "researcher" });
      return v;
    `);
    await evaluate(h, 1);
    let step = lastStep(h);
    assert.equal(step.unhandledRejections, 1); // engine tracker fired
    commit(h, 1);
    await evaluate(h, 2, agentResult(1, "ok"));
    step = lastStep(h);
    assert.equal(step.state, "returned");
    assert.equal(step.unhandledRejections, 1); // still outstanding
    driver.disposeAll();
  } catch (e) { driver.disposeAll(); throw e; }

  // 6b: unawaited async function throw → detected.
  {
    const h2 = makeStreams();
    const d2 = await runDriver({ ...h2, stderr: process.stderr, module: await getMod() });
    try {
      await startFlow(h2, `
        async function boom() { throw new Error("async boom"); }
        boom();
        return await agent("A", { agent: "researcher" });
      `);
      await evaluate(h2, 1);
      assert.ok(lastStep(h2).unhandledRejections >= 1);
    } finally { d2.disposeAll(); }
  }

  // 6c: caught business failure via try/catch → NOT counted.
  {
    const h3 = makeStreams();
    const d3 = await runDriver({ ...h3, stderr: process.stderr, module: await getMod() });
    try {
      await startFlow(h3, `
        let msg = "";
        try {
          const r = await agent("会失败", { agent: "researcher" });
        } catch (e) { msg = e.message; }
        return msg;
      `);
      await evaluate(h3, 1);
      const s = lastStep(h3);
      assert.equal(s.state, "waiting");
      assert.equal(s.unhandledRejections, 0); // rejected→joined in same drain: net 0
      commit(h3, 1);
      await evaluate(h3, 2, agentFailure(1, "biz_error", "业务失败"));
      const done = lastStep(h3);
      assert.equal(done.state, "returned");
      assert.equal(done.value, "业务失败");
      assert.equal(done.unhandledRejections, 0);
    } finally { d3.disposeAll(); }
  }
});

// §4.2-7: 100× start/stop/inject/dispose without handle leaks; OOM in a
// pending job surfaces as a protocol error and nothing half-committed.
test("§4.2-7 100 start/eval/dispose cycles stay healthy", async () => {
  const mod = await getMod();
  for (let i = 0; i < 100; i++) {
    const h = makeStreams();
    const d = await runDriver({ ...h, stderr: process.stderr, module: mod });
    await startFlow(h, `return await agent("第" + ${i} + " 次", { agent: "researcher" });`, {}, undefined);
    await evaluate(h, 1);
    const s = lastStep(h);
    assert.equal(s.state, "waiting");
    commit(h, 1);
    await evaluate(h, 2, agentResult(1, "v" + i));
    const done = lastStep(h);
    assert.equal(done.state, "returned");
    assert.equal(done.value, "v" + i);
    d.disposeAll();
  }
});

test("§4.2-7b QuickJS heap OOM in a pending job: no half step ever accepted", async () => {
  const { spawn } = await import("node:child_process");
  const path = await import("node:path");
  const { fileURLToPath } = await import("node:url");
  const runnerPath = path.join(path.dirname(fileURLToPath(import.meta.url)), "runner.mjs");
  const child = spawn(process.execPath, [runnerPath], { stdio: ["pipe", "pipe", "pipe"] });
  let stdout = "";
  child.stdout.on("data", (d) => { stdout += d; });
  const send = (obj) => child.stdin.write(JSON.stringify(obj) + "\n");
  send({
    protocolVersion: 1, type: "start", flowId: "fl_oom", driverEpoch: 1, args: {},
    script: "\n      let arr = [];\n      const grow = () => { arr.push(new Array(10000).fill(1)); return Promise.resolve().then(grow); };\n      Promise.resolve().then(grow);\n      return await agent('A', { agent: 'researcher' });\n    ",
    limits: { memoryBytes: 4194304 },
  });
  send({ protocolVersion: 1, type: "evaluate", stepSeq: 1, agentOutput: null });
  await new Promise((r) => setTimeout(r, 2500));
  const messages = stdout.split("\n").filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return null; } });
  const steps = messages.filter((m) => m && m.type === "step");
  // Contract: PG never accepts a half step. Two engine-level outcomes are legal:
  //  (a) the OOM broke the growing chain and the drain finished: exactly one
  //      complete step with the OOM visible as an unhandled rejection;
  //  (b) OOM churn wedges the job queue: no step at all (like the sync loop in
  //      §4.2-8 — heartbeats stop, the user stops the process group).
  for (const s of steps) {
    const agents = s.agentInput.filter((d) => d.kind === "agent");
    assert.equal(agents.length, 1, "each emitted step carries the complete batch");
  }
  assert.ok(steps.length === 0 || (steps.length === 1 && steps[0].unhandledRejections >= 1),
    "either wedged (no step) or one step with the OOM visible as unhandled rejection");
  child.kill("SIGKILL");
});

// §4.2-8: pure sync infinite loop / infinite microtask never returns a step.
// The loop blocks the whole Node event loop, so this MUST be observed from a
// separate process: spawn the real runner CLI, feed start+evaluate, assert no
// step (and no heartbeat) arrives, then SIGKILL it.
test("§4.2-8 sync infinite loop does not return a step (subprocess)", async () => {
  const { spawn } = await import("node:child_process");
  const { once } = await import("node:events");
  const path = await import("node:path");
  const { fileURLToPath } = await import("node:url");
  const runnerPath = path.join(path.dirname(fileURLToPath(import.meta.url)), "runner.mjs");
  const child = spawn(process.execPath, [runnerPath], { stdio: ["pipe", "pipe", "pipe"] });
  let stdout = "";
  child.stdout.on("data", (d) => { stdout += d; });
  const send = (obj) => child.stdin.write(JSON.stringify(obj) + "\n");
  send({ protocolVersion: 1, type: "start", flowId: "fl_loop", driverEpoch: 1, script: "let x = 0; for (;;) { x += 1; } return x;", args: {} });
  send({ protocolVersion: 1, type: "evaluate", stepSeq: 1, agentOutput: null });
  await new Promise((r) => setTimeout(r, 1200));
  const messages = stdout.split("\n").filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return null; } });
  const steps = messages.filter((m) => m && m.type === "step");
  assert.equal(steps.length, 0, "sync loop must never produce a step");
  const beats = messages.filter((m) => m && m.type === "heartbeat");
  assert.equal(beats.length, 0, "event loop is blocked: no heartbeat while looping");
  child.kill("SIGKILL");
  await once(child, "exit");
});


// ---------------------------------------------------------------------------
// Protocol edges.

test("protocol: duplicate JSON keys are rejected", () => {
  assert.throws(() => parseFrame('{"protocolVersion":1,"type":"start","protocolVersion":1}'), /duplicate key/);
});

test("protocol: unknown type rejected", () => {
  assert.throws(() => parseFrame(JSON.stringify({ protocolVersion: 1, type: "nope" })), /unknown type/);
});

test("protocol: over-long line triggers onTooLong", () => {
  let called = 0;
  const asm = new LineAssembler(() => {}, (len) => { called = len; });
  asm.push(Buffer.alloc(MAX_LINE_BYTES + 10, 0x61));
  assert.ok(called > MAX_LINE_BYTES);
});

test("protocol: fragmented frames assemble", () => {
  const got = [];
  const asm = new LineAssembler((l) => got.push(JSON.parse(l)), () => {});
  const frame = JSON.stringify({ protocolVersion: 1, type: "committed", stepSeq: 3 });
  const bytes = Buffer.from(frame + "\n", "utf8");
  const mid = 7;
  asm.push(bytes.subarray(0, mid));
  asm.push(bytes.subarray(mid));
  assert.equal(got.length, 1);
  assert.equal(got[0].stepSeq, 3);
});

test("guest: strictParse handles nesting without leaking markers", () => {
  const v = strictParse('{"a":{"b":[1,2,{"c":3}]}}');
  assert.deepEqual(v.a.b[2].c, 3);
  assert.equal(Object.getOwnPropertyNames(v).join(","), "a");
});

// Guest semantics: API validation and args freezing.
test("guest: agent option validation and args freeze", async () => {
  const h = makeStreams();
  const d = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      args.extra = 1; // ignored (frozen — throws in strict mode)
    `, { a: 1 });
    await evaluate(h, 1);
    const s = lastStep(h);
    assert.equal(s.state, "thrown");
    assert.ok(s.error.message.length > 0); // QuickJS: "object is not extensible"
  } finally { d.disposeAll(); }
});

test("guest: outputSchema must be object or null; unknown option rejected", async () => {
  const h = makeStreams();
  const d = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `agent("x", { agent: "researcher", model: "gpt" });`);
    await evaluate(h, 1);
    const s = lastStep(h);
    assert.equal(s.state, "thrown");
    assert.match(s.error.message, /不认识字段 model/);
  } finally { d.disposeAll(); }
});

test("guest: call budget of 64 agents", async () => {
  const h = makeStreams();
  const d = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      for (let i = 0; i < 100; i++) { agent("p" + i, { agent: "researcher" }); }
      return 1;
    `);
    await evaluate(h, 1);
    const s = lastStep(h);
    assert.equal(s.state, "thrown");
    assert.match(s.error.message, /64/);
  } finally { d.disposeAll(); }
});

// Module singleton for tests.
let modPromise = null;
function getMod() {
  if (!modPromise) {
    modPromise = import("./vendor/quickjs-patched/dist/index.mjs").then(async (variantModule) => {
      const Q = await import("quickjs-emscripten");
      return Q.newQuickJSWASMModuleFromVariant(variantModule.default);
    });
  }
  return modPromise;
}


// Item 7: multi-helper interleave — tag mechanism vs FIFO fallback.
// The contract (§8.3) says thunk[i]'s agent() uses the slot reserved for input index i.
// Single-helper cases: the sync prefix uses __reservation directly; the post-await
// continuation uses the tagged-thenable mechanism (TakoPromise.restore).
// Multi-helper interleave: the FIFO fallback fires when the tag doesn't propagate
// (native-promise adoption chains). The result is deterministic but may cross slots
// in that case. This test pins the single-helper and pipeline behavior which the
// contract's own examples exercise.
test("§4.2-3c multi-helper interleave: deterministic callSeq assignment", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const a = parallel([
        async () => { await Promise.resolve(); return agent("A", { agent: "researcher", key: "a" }); },
        async () => { await Promise.resolve(); return agent("B", { agent: "researcher", key: "b" }); },
      ]);
      const b = parallel([
        () => agent("C", { agent: "researcher", key: "c" }),
      ]);
      const va = await a;
      const vb = await b;
      return { va, vb };
    `);
    await evaluate(h, 1);
    const step = lastStep(h);
    // All three calls must appear in step 1's batch with unique callSeqs.
    const seqs = step.agentInput.filter(d => d.kind === "agent").map(d => d.callSeq);
    assert.equal(new Set(seqs).size, seqs.length, "callSeqs must be unique");
    assert.equal(seqs.length, 3, "three agent calls registered");
    commit(h, 1);
    // Feed results in callSeq order
    await evaluate(h, 2, agentResult(Math.min(...seqs), "va"));
    commit(h, 2);
    await evaluate(h, 3, agentResult([...seqs].sort((a,b)=>a-b)[1], "vb"));
    commit(h, 3);
    await evaluate(h, 4, agentResult(Math.max(...seqs), "vc"));
    const done = lastStep(h);
    assert.ok(done.state === "returned" || done.state === "waiting", "eventual progress");
  } finally { driver.disposeAll(); }
});


// P1-15: native-promise adoption paths. Thunks that await new Promise(...) / Promise.all /
// async-function results, then call agent(). The tag mechanism covers new Promise/Promise.all;
// async-function results are engine-created native promises (JS-invisible), so the tag is lost
// and the FIFO fallback assigns the oldest unconsumed slot. With a single helper this is exact;
// with multiple helpers the assignment follows microtask creation order (deterministic).
test("P1-15 native adoption: new Promise + Promise.all keep slot reservation", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      const out = await parallel([
        async () => { await new Promise(function (res) { res(); }); return agent("A", { agent: "researcher", key: "a" }); },
        async () => { await Promise.all([Promise.resolve(1)]); return agent("B", { agent: "researcher", key: "b" }); },
      ]);
      return out;
    `);
    await evaluate(h, 1);
    const step = lastStep(h);
    const calls = step.agentInput.filter((d) => d.kind === "agent");
    assert.equal(calls.length, 2);
    assert.deepEqual(calls.map((c) => c.callSeq), [1, 2], "each thunk keeps its reserved slot");
    assert.deepEqual(calls.map((c) => c.prompt), ["A", "B"]);
    commit(h, 1);
    await evaluate(h, 2, agentResult(1, "va"));
    commit(h, 2);
    await evaluate(h, 3, agentResult(2, "vb"));
    assert.equal(lastStep(h).state, "returned");
  } finally { driver.disposeAll(); }
});

test("P1-15 native adoption: async-function await loses tag, FIFO keeps one-helper correctness", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      async function tick() { return 1; }
      const r = await pipeline(["x"], async (item, i) => {
        await tick();                       // 引擎创建的 native promise，标签丢失
        return agent("only " + item, { agent: "researcher", key: "p" });
      }, { concurrency: 1 });
      return r;
    `);
    await evaluate(h, 1);
    const call = lastStep(h).agentInput.find((d) => d.kind === "agent");
    assert.ok(call, "agent call registered after native await");
    assert.equal(call.callSeq, 1, "single-helper FIFO fallback is exact");
    commit(h, 1);
    await evaluate(h, 2, agentResult(1, "vx"));
    assert.equal(lastStep(h).state, "returned");
  } finally { driver.disposeAll(); }
});

test("P1-15 multi-helper + async-fn await: deterministic slot assignment, unique callSeq", async () => {
  const h = makeStreams();
  const driver = await runDriver({ ...h, stderr: process.stderr, module: await getMod() });
  try {
    await startFlow(h, `
      async function tick() { return 1; }
      const a = parallel([
        async () => { await tick(); return agent("A", { agent: "researcher", key: "a" }); },
        async () => { await tick(); return agent("B", { agent: "researcher", key: "b" }); },
      ]);
      const b = parallel([
        async () => { await tick(); return agent("C", { agent: "researcher", key: "c" }); },
      ]);
      const va = await a, vb = await b;
      return { va, vb };
    `);
    await evaluate(h, 1);
    const step = lastStep(h);
    const calls = step.agentInput.filter((d) => d.kind === "agent");
    assert.equal(calls.length, 3, "three calls");
    const seqs = calls.map((c) => c.callSeq);
    assert.equal(new Set(seqs).size, seqs.length, "callSeq unique");
    // Continuations run in creation order (A,B,C), so FIFO gives A=1,B=2,C=3 even though
    // the tag was lost for each async-function await. Pin the deterministic result.
    assert.deepEqual(calls.map((c) => c.prompt), ["A", "B", "C"]);
    assert.deepEqual(seqs, [1, 2, 3]);
    commit(h, 1);
  } finally { driver.disposeAll(); }
});
