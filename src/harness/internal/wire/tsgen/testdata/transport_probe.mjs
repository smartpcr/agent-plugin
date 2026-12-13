// Behavioural checks of clients/typescript/transport.ts (DH-D-SDK-11), run by
// TestTransportBehaviour through a type-stripping node: node transport_probe.mjs <transport.ts>.
// It prints "ok" and exits 0 when every check holds.
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";

const { LineTransport, RpcError } = await import(pathToFileURL(process.argv[2]).href);

const unhandled = [];
process.on("unhandledRejection", (e) => unhandled.push(e));
const settle = () => new Promise((r) => setImmediate(r));

function rig(answer) {
  const lines = [];
  const t = new LineTransport((l) => lines.push(JSON.parse(l)), answer);
  return { t, lines };
}

// A handler that throws synchronously still answers its request with the id,
// and the transport goes on answering.
{
  const { t, lines } = rig((method) => {
    if (method === "boom") throw new Error("handler failed");
    if (method === "late") return Promise.reject(new Error("rejected later"));
    if (method === "text") return Promise.reject("a string");
    if (method === "ok") return Promise.resolve(7);
    if (method === "note") throw new Error("a notification failed");
    if (method === "note-later") return Promise.reject(new Error("a notification rejected"));
    return undefined;
  });
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 41, method: "boom", params: {} }));
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 42, method: "ok", params: {} }));
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 43, method: "late", params: {} }));
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: "s", method: "text", params: {} }));
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 44, method: "nobody", params: {} }));
  t.receive(JSON.stringify({ jsonrpc: "2.0", method: "note", params: {} }));
  t.receive(JSON.stringify({ jsonrpc: "2.0", method: "note-later", params: {} }));
  await settle();
  const byId = new Map(lines.map((f) => [f.id, f]));
  assert.equal(lines.length, 5, `frames ${JSON.stringify(lines)}`);
  assert.deepEqual(byId.get(41), { jsonrpc: "2.0", id: 41, error: { code: -32603, message: "handler failed" } });
  assert.deepEqual(byId.get(42), { jsonrpc: "2.0", id: 42, result: 7 });
  assert.deepEqual(byId.get(43), { jsonrpc: "2.0", id: 43, error: { code: -32603, message: "rejected later" } });
  assert.deepEqual(byId.get("s"), { jsonrpc: "2.0", id: "s", error: { code: -32603, message: "a string" } });
  assert.equal(byId.get(44).error.code, -32601);
  assert.deepEqual(unhandled, [], "a notification's rejection was left unhandled");
}

// Responses settle their requests; closing fails those still waiting and every
// later request at once, without writing, and keeps its first reason.
{
  const { t, lines } = rig();
  const ok = t.request("a", { n: 1 });
  const bad = t.request("b", {});
  const waiting = t.request("c", {});
  assert.deepEqual(lines.map((f) => [f.id, f.method]), [[1, "a"], [2, "b"], [3, "c"]]);
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 1, result: "done" }));
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 2, error: { code: -32000, message: "no", data: { reason: "x/y" } } }));
  assert.equal(await ok, "done");
  await assert.rejects(bad, (e) => e instanceof RpcError && e.code === -32000 && e.data.reason === "x/y");
  assert.equal(t.closed, undefined);
  t.close("EOF");
  await assert.rejects(waiting, { message: "EOF" });
  const written = lines.length;
  let settled = false;
  const after = t.request("d", {}).then(
    () => assert.fail("a request after close resolved"),
    (e) => {
      settled = true;
      return e;
    },
  );
  await settle();
  assert.ok(settled, "a request after close is still pending");
  assert.equal((await after).message, "EOF");
  t.notify("e", {});
  t.close("again");
  assert.equal(t.closed, "EOF");
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 9, method: "ok", params: {} }));
  assert.equal(lines.length, written, `wrote after close: ${JSON.stringify(lines.slice(written))}`);
}

// A host request still being handled when the transport closes is not answered.
{
  let finish;
  const { t, lines } = rig(() => new Promise((r) => (finish = r)));
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 5, method: "slow", params: {} }));
  t.close("EOF");
  finish(1);
  await settle();
  assert.deepEqual(lines, []);
}

// A reply that cannot be written, sync or async, closes the transport with the
// write's failure: pending requests reject with it, nothing is left unhandled,
// and later requests fail at once.
for (const method of ["throws", "async", "nobody"]) {
  let broken = false;
  const lines = [];
  const t = new LineTransport(
    (l) => {
      if (broken) throw new Error("pipe closed");
      lines.push(JSON.parse(l));
    },
    (m) => {
      if (m === "throws") throw new Error("handler failed");
      return m === "async" ? Promise.resolve(2) : undefined;
    },
  );
  const pending = t.request("waiting", {}).then(
    () => assert.fail(`${method}: pending request resolved`),
    (e) => e,
  );
  broken = true;
  t.receive(JSON.stringify({ jsonrpc: "2.0", id: 7, method, params: {} }));
  await settle();
  assert.equal(t.closed, "pipe closed", `${method}: transport still open after a failed reply`);
  assert.equal((await pending).message, "pipe closed", `${method}: pending request not settled`);
  await assert.rejects(t.request("after", {}), { message: "pipe closed" });
  assert.equal(lines.length, 1, `${method}: frames ${JSON.stringify(lines)}`);
}

assert.deepEqual(unhandled, []);
console.log("ok");
