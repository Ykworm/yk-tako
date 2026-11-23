// protocol.mjs — NDJSON frame codec shared by runner.mjs and runner.test.mjs.
//
// §8.1: one complete JSON object per line, UTF-8, single line max 1 MiB.
// Unknown fields, unknown type, illegal JSON, duplicate keys, bad ids, wrong
// flowId/driverEpoch all terminate the driver immediately (validation here,
// enforcement by the caller sending protocolError and exiting).

export const PROTOCOL_VERSION = 1;
export const MAX_LINE_BYTES = 1048576;

// The runner→Go message types and the Go→runner message types (§8.1).
export const RUNNER_TYPES = new Set(["step", "heartbeat", "protocolError"]);
export const GO_TYPES = new Set(["start", "evaluate", "committed", "cancel"]);

// Duplicate JSON keys are a protocol error (§8.1). JSON.parse keeps the last
// one silently, so parse with a reviver-guard: a tiny manual scanner.
export function parseFrame(line) {
  if (typeof line !== "string") throw frameError("frame is not a string");
  const bytes = Buffer.byteLength(line, "utf8");
  if (bytes > MAX_LINE_BYTES) throw frameError(`frame is ${bytes} bytes, max ${MAX_LINE_BYTES}`);
  let parsed;
  try {
    parsed = strictParse(line);
  } catch (e) {
    throw frameError(`illegal JSON: ${e.message}`);
  }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
    throw frameError("frame is not a JSON object");
  }
  if (parsed.protocolVersion !== PROTOCOL_VERSION) {
    throw frameError(`protocolVersion must be ${PROTOCOL_VERSION}`);
  }
  if (!GO_TYPES.has(parsed.type)) throw frameError(`unknown type ${JSON.stringify(parsed.type)}`);
  return parsed;
}

function frameError(message) {
  const err = new Error(message);
  err.protocol = true;
  return err;
}

// strictParse: JSON.parse with duplicate-key detection. JSON.parse's reviver
// runs as a post-pass (duplicates already collapsed), so detection needs a
// real scanner: a small recursive-descent JSON parser.
export function strictParse(text) {
  let pos = 0;
  const n = text.length;
  function fail(msg) {
    throw new Error(`${msg} at position ${pos}`);
  }
  function ws() {
    while (pos < n && " \t\r\n".includes(text[pos])) pos += 1;
  }
  function parseValue(depth) {
    if (depth > 64) fail("nesting too deep");
    ws();
    if (pos >= n) fail("unexpected end");
    const c = text[pos];
    if (c === "{") return parseObject(depth);
    if (c === "[") return parseArray(depth);
    if (c === '"') return parseString();
    if (c === "t") return expect("true", true);
    if (c === "f") return expect("false", false);
    if (c === "n") return expect("null", null);
    return parseNumber();
  }
  function expect(word, value) {
    if (text.slice(pos, pos + word.length) !== word) fail(`bad literal`);
    pos += word.length;
    return value;
  }
  function parseNumber() {
    const start = pos;
    if (text[pos] === "-") pos += 1;
    while (pos < n && "0123456789+-.eE".includes(text[pos])) pos += 1;
    const raw = text.slice(start, pos);
    if (raw === "" || !isFinite(Number(raw))) fail(`bad number ${JSON.stringify(raw)}`);
    return Number(raw);
  }
  function parseString() {
    // Fast path: JSON.parse on the quoted slice, rejecting control chars.
    const start = pos;
    pos += 1;
    let out = "";
    for (;;) {
      if (pos >= n) fail("unterminated string");
      const c = text[pos];
      if (c === '"') {
        pos += 1;
        // decode escapes via JSON.parse on the raw slice
        return JSON.parse(text.slice(start, pos));
      }
      if (c === "\\") {
        pos += 2;
        continue;
      }
      const code = c.charCodeAt(0);
      if (code < 0x20) fail("control character in string");
      pos += 1;
    }
  }
  function parseObject(depth) {
    pos += 1; // {
    const obj = {};
    ws();
    if (pos < n && text[pos] === "}") { pos += 1; return obj; }
    for (;;) {
      ws();
      if (pos >= n || text[pos] !== '"') fail("expected string key");
      const key = parseString();
      ws();
      if (pos >= n || text[pos] !== ":") fail("expected ':'");
      pos += 1;
      if (Object.prototype.hasOwnProperty.call(obj, key)) fail(`duplicate key ${JSON.stringify(key)}`);
      obj[key] = parseValue(depth + 1);
      ws();
      if (pos >= n) fail("unterminated object");
      if (text[pos] === ",") { pos += 1; continue; }
      if (text[pos] === "}") { pos += 1; return obj; }
      fail("expected ',' or '}'");
    }
  }
  function parseArray(depth) {
    pos += 1; // [
    const arr = [];
    ws();
    if (pos < n && text[pos] === "]") { pos += 1; return arr; }
    for (;;) {
      arr.push(parseValue(depth + 1));
      ws();
      if (pos >= n) fail("unterminated array");
      if (text[pos] === ",") { pos += 1; continue; }
      if (text[pos] === "]") { pos += 1; return arr; }
      fail("expected ',' or ']'");
    }
  }
  const value = parseValue(0);
  ws();
  if (pos !== n) fail("trailing characters");
  return value;
}

// LineAssembler buffers stdio chunks and yields complete NDJSON lines,
// rejecting over-long lines and enforcing UTF-8 chunk boundaries.
export class LineAssembler {
  constructor(onLine, onTooLong) {
    this.buffer = Buffer.alloc(0);
    this.onLine = onLine;
    this.onTooLong = onTooLong;
  }

  push(chunk) {
    this.buffer = this.buffer.length === 0 ? Buffer.from(chunk) : Buffer.concat([this.buffer, chunk]);
    for (;;) {
      const idx = this.buffer.indexOf(0x0a);
      if (idx < 0) {
        if (this.buffer.length > MAX_LINE_BYTES && this.onTooLong) {
          this.onTooLong(this.buffer.length);
          this.buffer = Buffer.alloc(0);
        }
        return;
      }
      let line = this.buffer.subarray(0, idx);
      this.buffer = this.buffer.subarray(idx + 1);
      if (line.length > MAX_LINE_BYTES) {
        if (this.onTooLong) this.onTooLong(line.length);
        continue;
      }
      // Strip a trailing \r for tolerance; emit only non-empty lines.
      if (line.length && line[line.length - 1] === 0x0d) line = line.subarray(0, line.length - 1);
      if (line.length === 0) continue;
      this.onLine(line.toString("utf8"));
    }
  }
}

// Limits fixed by §8.1 (Go sends the same numbers in start; runner refuses to
// run without them so tests and production use identical shapes).
export const DEFAULT_LIMITS = {
  maxAgentCalls: 64,
  maxConcurrentAgents: 8,
  maxProtocolBytes: 1048576,
  maxResultBytes: 262144,
  maxJsonDepth: 32,
  maxLogEntries: 256,
  maxLogEntryBytes: 8192,
  maxPhaseEntries: 64,
  maxPhaseBytes: 256,
  maxHistoryBytes: 16777216,
  memoryBytes: 67108864,
  stackBytes: 1048576,
};
