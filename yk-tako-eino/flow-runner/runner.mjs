// runner.mjs — the fixed Node communication runner for Dynamic Workflow / Flow.
//
// Contract: construction package §8 (doc/85 §7). The Go engine starts one Node
// process per Flow with this file; the model script runs ONLY inside
// QuickJS-WASM (the patched variant in vendor/quickjs-patched). Node never
// executes model code; it drives the QuickJS pending-job queue and speaks
// NDJSON over stdio.
//
// Runner→Go: step / heartbeat / protocolError
// Go→runner: start / evaluate / committed / cancel
//
// One step = inject one result (or first null) → drain ALL pending jobs →
// snapshot batch/state/value/pendingCount/unhandled rejections → send step →
// wait for committed before accepting the next evaluate.
//
// Testable entry: runDriver({input, output}) wires the protocol onto arbitrary
// streams; the CLI main wires process.stdin/stdout.

import * as Q from "quickjs-emscripten";
import { GUEST_PRELUDE } from "./guest.mjs";
import { LineAssembler, parseFrame, PROTOCOL_VERSION, DEFAULT_LIMITS } from "./protocol.mjs";

// Engine-level rejection tracker (patched WASM, see vendor/quickjs-patch).
// netUnhandled = Σ(is_handled=0) − Σ(is_handled=1).
let rejUnhandled = 0;
let rejHandled = 0;
globalThis.takoRejectionCount = (isHandled) => {
  if (isHandled) rejHandled += 1;
  else rejUnhandled += 1;
};
function netUnhandled() {
  return rejUnhandled - rejHandled;
}

// The patched variant ships in-repo; versions are pinned there.
import patchedVariant from "./vendor/quickjs-patched/dist/index.mjs";

let quickJSModule = null;
async function getModule() {
  if (!quickJSModule) {
    quickJSModule = await Q.newQuickJSWASMModuleFromVariant(patchedVariant);
  }
  return quickJSModule;
}

function writeLine(output, obj) {
  output.write(JSON.stringify(obj) + "\n");
}

// deepCheckJson validates the script return value: strict JSON, depth ≤ 32,
// no functions/undefined/BigInt/cycles, size ≤ maxResultBytes.
function deepCheckJson(v, depth, limitBytes) {
  if (depth > 32) throw new TypeError("JSON 嵌套超过 32 层");
  if (v === undefined || typeof v === "function" || typeof v === "bigint" || typeof v === "symbol") {
    throw new TypeError("返回值含有不是严格 JSON 的成分");
  }
  if (v === null || typeof v !== "object") return;
  if (Array.isArray(v)) {
    for (const item of v) deepCheckJson(item, depth + 1, limitBytes);
    return;
  }
  for (const k of Object.keys(v)) deepCheckJson(v[k], depth + 1, limitBytes);
}

function jsonBytes(v) {
  return Buffer.byteLength(JSON.stringify(v) ?? "", "utf8");
}

// normalizeThrown converts a thrown value into the step error shape
// {name, code, message} (§8.1: stacks are never stored or compared).
function normalizeThrown(thrown) {
  if (thrown && typeof thrown === "object") {
    const name = typeof thrown.name === "string" ? thrown.name : "Error";
    const code = typeof thrown.code === "string" ? thrown.code : "";
    const message = typeof thrown.message === "string" ? thrown.message : String(thrown);
    return { name, code, message };
  }
  return { name: "Error", code: "", message: String(thrown) };
}

export async function runDriver({ input, output, stderr, limits = DEFAULT_LIMITS, module = null, signal }) {
  const mod = module ?? (await getModule());
  const state = {
    flowId: "",
    driverEpoch: 0,
    rt: null,
    vm: null,
    wrapperPromise: null, // host-side settlement promise for the script wrapper
    settled: false,
    settledError: undefined,
    settledValue: undefined,
    started: false,
    committedThrough: 0, // highest stepSeq committed by Go
    pendingEvaluate: null, // {stepSeq, agentOutput} awaiting execution
    evaluating: false,
    cancelled: false,
    finished: false,
  };

  const send = (obj) => writeLine(output, obj);
  const sendError = (message) => {
    send({ protocolVersion: PROTOCOL_VERSION, type: "protocolError", flowId: state.flowId, driverEpoch: state.driverEpoch, message });
  };

  // Heartbeat: only ticks while the Node event loop is free. A pure sync loop
  // or an endless microtask drain inside QuickJS blocks the loop, so heartbeats
  // naturally stop (§4.2.8) — no extra detection logic.
  const heartbeatTimer = setInterval(() => {
    if (state.started && !state.finished && output.writable) {
      send({ protocolVersion: PROTOCOL_VERSION, type: "heartbeat", flowId: state.flowId, driverEpoch: state.driverEpoch });
    }
  }, 5000);
  heartbeatTimer.unref?.();

  function disposeAll() {
    state.finished = true;
    clearInterval(heartbeatTimer);
    try {
      state.vm?.dispose();
    } catch { /* runtime may already be aborted */ }
    try {
      state.rt?.dispose();
    } catch { /* ditto */ }
    state.vm = null;
    state.rt = null;
  }

  async function handleStart(msg) {
    if (state.started) throw Object.assign(new Error("duplicate start"), { protocol: true });
    if (typeof msg.flowId !== "string" || msg.flowId === "") throw Object.assign(new Error("bad flowId"), { protocol: true });
    if (!Number.isInteger(msg.driverEpoch) || msg.driverEpoch < 0) throw Object.assign(new Error("bad driverEpoch"), { protocol: true });
    if (typeof msg.script !== "string" || msg.script === "") throw Object.assign(new Error("bad script"), { protocol: true });
    state.flowId = msg.flowId;
    state.driverEpoch = msg.driverEpoch;
    // Counters are per-Flow: one Node process hosts one Flow in production;
    // tests share the process, so start resets them.
    rejUnhandled = 0;
    rejHandled = 0;
    const lim = { ...DEFAULT_LIMITS, ...(msg.limits || {}) };

    state.rt = mod.newRuntime();
    state.rt.setMemoryLimit(lim.memoryBytes);
    state.rt.setMaxStackSize(lim.stackBytes);
    state.vm = state.rt.newContext();

    // Install args, then the trusted prelude, then harden the guest globals:
    // no Date, no randomness, no eval/Function, no timers (QuickJS ships none).
    const argsJSON = JSON.stringify(msg.args ?? {});
    const setup = state.vm.evalCode(`globalThis.__TAKO_ARGS = ${argsJSON}; 1;`);
    if (setup.error) { setup.error.dispose(); throw Object.assign(new Error("args install failed"), { protocol: true }); }
    setup.value.dispose();

    const preludeResult = state.vm.evalCode(GUEST_PRELUDE, "guest-prelude.js", { type: "global" });
    if (preludeResult.error) {
      const dumped = state.vm.dump(preludeResult.error);
      preludeResult.error.dispose();
      throw Object.assign(new Error("prelude failed: " + JSON.stringify(dumped)), { protocol: true });
    }
    preludeResult.value.dispose();

    state.vm.evalCode(
      `delete globalThis.Date; delete globalThis.eval; delete globalThis.Function;` +
      ` if (globalThis.Math) { delete globalThis.Math.random; }` +
      ` globalThis.setTimeout = undefined; globalThis.setInterval = undefined;` +
      ` globalThis.fetch = undefined; globalThis.process = undefined; 1;`,
    ).value?.dispose();

    // Evaluate the script wrapped in an async function so top-level await and
    // top-level return both work. The wrapper's settlement decides returned /
    // thrown / waiting (§7 step states).
    const wrapperCode = `"use strict";\nglobalThis.__takoResult = (async () => {\n${msg.script}\n})(); 1;`;
    const evalResult = state.vm.evalCode(wrapperCode, "flow-script.js", { type: "global" });
    if (evalResult.error) {
      const thrown = state.vm.dump(evalResult.error);
      evalResult.error.dispose();
      state.settled = true;
      state.settledError = normalizeThrown(thrown);
    } else {
      evalResult.value.dispose();
      const handle = state.vm.getProp(state.vm.global, "__takoResult");
      state.wrapperPromise = state.vm.resolvePromise(handle);
      handle.dispose();
      state.wrapperPromise.then(
        (result) => {
          state.settled = true;
          if (result.error) {
            const thrown = state.vm.dump(result.error);
            result.error.dispose();
            state.settledError = normalizeThrown(thrown);
          } else {
            try {
              const v = state.vm.dump(result.value);
              deepCheckJson(v, 0, lim.maxResultBytes);
              const bytes = jsonBytes(v);
              if (bytes > lim.maxResultBytes) throw new TypeError("最终结果超过 256KiB 上限");
              state.settledValue = v;
              result.value.dispose();
            } catch (e) {
              result.value?.dispose?.();
              state.settledError = { name: "TypeError", code: "invalid_json", message: e.message };
            }
          }
        },
        () => { state.settled = true; state.settledError = { name: "Error", code: "", message: "wrapper settlement lost" }; },
      );
    }
    state.started = true;
  }

  // executeStep drains the QuickJS job queue fully and produces one step msg.
  async function executeStep(stepSeq, agentOutput) {
    // Inject the single result for this step (or nothing for step 1).
    if (agentOutput !== null && agentOutput !== undefined) {
      if (typeof agentOutput !== "object") throw Object.assign(new Error("bad agentOutput"), { protocol: true });
      const { callSeq, ok, result, error } = agentOutput;
      if (!Number.isInteger(callSeq)) throw Object.assign(new Error("bad agentOutput callSeq"), { protocol: true });
      const payloadJSON = JSON.stringify(ok ? result ?? null : null);
      const errorJSON = JSON.stringify(ok ? null : error ?? { code: "", message: "" });
      const r = state.vm.evalCode(
        `globalThis.__takoInject(${callSeq}, ${ok ? "true" : "false"}, ${JSON.stringify(payloadJSON)}, ${JSON.stringify(errorJSON)})`,
        "inject.js",
      );
      if (r.error) { r.error.dispose(); throw Object.assign(new Error("inject failed"), { protocol: true }); }
      const injectErr = state.vm.getString(r.value);
      r.value.dispose();
      if (injectErr !== "") throw Object.assign(new Error("inject rejected: " + injectErr), { protocol: true });
    }

    // Drain ALL pending jobs (§8.4): loop until hasPendingJob() is false.
    for (;;) {
      if (!state.rt.hasPendingJob()) break;
      const res = state.rt.executePendingJobs(-1);
      if (res.error) {
        const thrown = state.vm.dump(res.error);
        res.error.dispose();
        const err = Object.assign(new Error("pending job failed: " + JSON.stringify(normalizeThrown(thrown))), { protocol: true });
        throw err;
      }
      // Allow the host-side settlement callbacks (registered via resolvePromise)
      // to run; they live on the Node microtask queue.
      await Promise.resolve();
      if (signal?.aborted) throw Object.assign(new Error("cancelled"), { protocol: true });
    }
    // Flush host microtasks once more so wrapper settlement is observed.
    for (let i = 0; i < 4; i++) await Promise.resolve();

    // Snapshot the guest state.
    const snapResult = state.vm.evalCode("JSON.stringify(globalThis.__takoSnapshot())", "snapshot.js");
    if (snapResult.error) {
      snapResult.error.dispose();
      throw Object.assign(new Error("snapshot failed"), { protocol: true });
    }
    const snap = JSON.parse(state.vm.getString(snapResult.value));
    snapResult.value.dispose();

    const agentInput = snap.batch;
    const pendingCount = snap.pendingCount;

    let stateName, value = null, error = null;
    if (state.settled && state.settledError !== undefined) {
      stateName = "thrown";
      error = state.settledError;
    } else if (state.settled) {
      stateName = "returned";
      value = state.settledValue;
    } else {
      stateName = "waiting";
    }
    return {
      protocolVersion: PROTOCOL_VERSION,
      type: "step",
      flowId: state.flowId,
      driverEpoch: state.driverEpoch,
      stepSeq,
      agentInput,
      state: stateName,
      value,
      error,
      pendingCount,
      unhandledRejections: netUnhandled(),
    };
  }

  const assembler = new LineAssembler(
    (line) => {
      let msg;
      try {
        msg = parseFrame(line);
      } catch (e) {
        sendError(e.message);
        disposeAll();
        process.exitCode = 70;
        return;
      }
      handleFrame(msg).catch((e) => {
        const message = e?.protocol ? e.message : "runner internal failure: " + (e?.message ?? String(e));
        try { sendError(message); } catch { /* output closed */ }
        disposeAll();
        process.exitCode = 70;
      });
    },
    (len) => {
      sendError(`frame too long: ${len} bytes`);
      disposeAll();
      process.exitCode = 70;
    },
  );

  async function handleFrame(msg) {
    switch (msg.type) {
      case "start": {
        await handleStart(msg);
        // §8.1: start does not implicitly run step 1; Go sends evaluate(1, null).
        return;
      }
      case "evaluate": {
        if (!state.started) throw Object.assign(new Error("evaluate before start"), { protocol: true });
        if (!Number.isInteger(msg.stepSeq) || msg.stepSeq < 1) throw Object.assign(new Error("bad stepSeq"), { protocol: true });
        if (msg.stepSeq <= state.committedThrough) throw Object.assign(new Error("duplicate stepSeq"), { protocol: true });
        if (state.committedThrough + 1 !== msg.stepSeq) throw Object.assign(new Error("stepSeq must be committedThrough+1"), { protocol: true });
        if (state.evaluating) throw Object.assign(new Error("evaluate while evaluating"), { protocol: true });
        state.evaluating = true;
        let step;
        try {
          step = await executeStep(msg.stepSeq, msg.agentOutput === undefined ? null : msg.agentOutput);
        } finally {
          state.evaluating = false;
        }
        state.vm.evalCode("globalThis.__takoResetBatch(); 1;").value?.dispose();
        send(step);
        return;
      }
      case "committed": {
        if (!Number.isInteger(msg.stepSeq) || msg.stepSeq !== state.committedThrough + 1) {
          throw Object.assign(new Error("committed stepSeq out of order"), { protocol: true });
        }
        state.committedThrough = msg.stepSeq;
        return;
      }
      case "cancel": {
        // Best effort: stop reading further work and exit. The engine kills the
        // process group for non-responsive runners (§9.3).
        state.cancelled = true;
        disposeAll();
        return;
      }
      default:
        throw Object.assign(new Error("unknown type " + msg.type), { protocol: true });
    }
  }

  input.on("data", (chunk) => {
    try {
      assembler.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
    } catch (e) {
      try { sendError(e.message); } catch { /* ignore */ }
      disposeAll();
      process.exitCode = 70;
    }
  });
  input.on("end", () => {
    // stdin EOF without cancel: engine gone. Exit so no orphan stays behind.
    if (!state.finished) disposeAll();
  });
  input.on("error", () => disposeAll());
  output.on("error", () => disposeAll());

  return {
    disposeAll,
    get state() { return state; },
  };
}

// CLI entry: `node runner.mjs` — stdio is the only host channel (§11.1).
function main() {
  runDriver({ input: process.stdin, output: process.stdout, stderr: process.stderr }).catch((e) => {
    process.stderr.write("runner fatal: " + (e?.message ?? String(e)) + "\n");
    process.exitCode = 70;
  });
}
if (import.meta.url === `file://${process.argv[1]}` || process.argv[1]?.endsWith("runner.mjs")) {
  main();
}
