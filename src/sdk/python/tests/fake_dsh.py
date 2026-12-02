"""A stand-in dsh for the client tests: speaks the SDK protocol over stdio.

FAKE_MODE selects a behaviour: ok (default), badversion, silent (never answers
initialize), stubborn (ignores shutdown and end of input). Prompt texts steer a
run: "slow:<s>" delays completion, "ask" sends approval/request first,
"bogus" sends an unknown host request, "env" answers with DSH_TEST_KEY.
"""

import json
import os
import sys
import threading
import time

MODE = os.environ.get("FAKE_MODE", "ok")
out_lock = threading.Lock()
ids = iter(range(1000, 10**9))
waiting = {}


def send(frame):
    with out_lock:
        sys.stdout.write(json.dumps(frame) + "\n")
        sys.stdout.flush()


def ask(method, params):
    rid = next(ids)
    ev = threading.Event()
    waiting[rid] = [ev, None]
    send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
    ev.wait(10)
    return waiting.pop(rid)[1]


def complete(sid, mid, text, seq):
    if text.startswith("slow:"):
        time.sleep(float(text[5:]))
    answer = "echo:" + text
    if text == "ask":
        reply = ask("approval/request", {"interactionId": "i1", "sessionId": sid, "rootSessionId": sid,
                                         "toolName": "shell", "origin": "tool"})
        answer = json.dumps(reply)
    elif text == "bogus":
        answer = json.dumps(ask("bogus/method", {}))
    elif text == "env":
        answer = os.environ.get("DSH_TEST_KEY", "") + "|" + " ".join(sys.argv[1:])
    send({"jsonrpc": "2.0", "method": "session.event", "params": {
        "sessionId": sid, "rootSessionId": sid,
        "event": {"seq": seq, "time": "2026-01-01T00:00:00Z", "type": "message", "version": 1,
                  "ignorable": False, "data": None}}})
    send({"jsonrpc": "2.0", "method": "session.run.completed", "params": {
        "sessionId": sid, "rootSessionId": sid, "run": {"kind": "prompt", "messageId": mid},
        "finishReason": "stop", "finalResponse": answer, "firstSeq": seq, "lastSeq": seq}})


def handle(msg):
    m, p, rid = msg["method"], msg.get("params") or {}, msg.get("id")
    if m == "initialize":
        if MODE == "silent":
            return
        if MODE == "noise":
            sys.stdout.write("this is not json\n")
            send({"jsonrpc": "2.0", "id": rid, "method": "bogus/collision", "params": {}})
        version = 99 if MODE == "badversion" else 1
        res = {"protocolVersion": version, "serverInfo": {"name": "dsh", "version": os.environ.get("FAKE_BUILD", "v0.0.0-test")},
               "capabilities": {"images": False, "commands": [], "clientTools": False},
               "limits": {"maxFrameBytes": 1 << 20, "maxInlineBytes": 1 << 16}}
    elif m == "session/create":
        res = {"sessionId": p.get("sessionId", "s1"), "cwd": os.getcwd(), "lastSeq": 0}
    elif m == "session/prompt":
        handle.seq += 1
        res = {"messageId": p["messageId"], "seq": handle.seq}
        threading.Thread(target=complete, args=(p["sessionId"], p["messageId"], p["content"][0]["text"], handle.seq)).start()
    elif m == "session/wait":
        time.sleep(1.5)
        res = {"lastSeq": handle.seq}
    elif m == "shutdown":
        if MODE == "stubborn":
            return
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
        sys.exit(0)
    else:
        send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32601, "message": "no " + m, "data": {"code": "jsonrpc/method-not-found"}}})
        return
    send({"jsonrpc": "2.0", "id": rid, "result": res})


handle.seq = 0
if MODE == "silent":
    sys.stderr.write("fake dsh: stuck before the handshake\n")
    sys.stderr.flush()

for line in sys.stdin:
    msg = json.loads(line)
    if "method" not in msg:
        slot = waiting.get(msg["id"])
        if slot:
            slot[1] = msg.get("result", msg.get("error"))
            slot[0].set()
        continue
    if "id" not in msg:
        continue
    threading.Thread(target=handle, args=(msg,)).start()

if MODE == "stubborn":
    while True:
        time.sleep(1)
