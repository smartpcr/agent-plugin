"""A stand-in dsh for the client tests: speaks the SDK protocol over stdio.

FAKE_MODE selects a behaviour: ok (default), badversion, silent (never answers
initialize), stubborn (ignores shutdown and end of input), deaf (stops reading
its input after the handshake), notools (answers clientTools false to a client
that declared tools). Prompt texts steer a run: "slow:<s>" delays
completion, "ask" sends approval/request first, "askcancel" withdraws it with
$/cancel and reports whether an answer still came, "flood" sends 12 approval
requests at once, "bogus" sends an unknown host request, "env" answers with
DSH_TEST_KEY, "events:<n>" emits n events, "exit" completes and exits at once,
"tool:<name>:<json args>" calls a declared tool and answers with its reply,
"toolcancel:<name>" withdraws the call like askcancel,
"/<name>" is a command run, "question" sends question/ask first. Runs of one session run one at a time, like the
host's inbox; seqs are per session and kept for session/history. FAKE_EMPTY_INFO
leaves serverInfo.version empty; "--version" prints FAKE_BUILD and exits.
"""

import json
import os
import sys
import threading
import time

MODE = os.environ.get("FAKE_MODE", "ok")
BUILD = os.environ.get("FAKE_BUILD", "v0.0.0-test")
if "--version" in sys.argv[1:]:
    print(f"dsh {BUILD} (fake; test)")
    sys.exit(0)
out_lock = threading.Lock()
ids = iter(range(1000, 10**9))
waiting = {}
cancels = [0]
seq_lock = threading.Lock()
seqs, history, turn_locks, caps = {}, {}, {}, {}


def send(frame):
    with out_lock:
        sys.stdout.write(json.dumps(frame) + "\n")
        sys.stdout.flush()


def ask(method, params, withdraw_after=None):
    rid = next(ids)
    ev = threading.Event()
    waiting[rid] = [ev, None]
    send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
    if withdraw_after is not None:
        time.sleep(withdraw_after)
        send({"jsonrpc": "2.0", "method": "$/cancel", "params": {"id": rid}})
        ev.wait(1.5)
        return "late-reply" if waiting.pop(rid)[1] is not None else "no-reply"
    ev.wait(10)
    return waiting.pop(rid)[1]


def approval(sid):
    return {"interactionId": "i1", "sessionId": sid, "rootSessionId": sid, "toolName": "shell", "origin": "tool"}


def event(sid, seq):
    ev = {"seq": seq, "time": "2026-01-01T00:00:00Z", "type": "message", "version": 1, "ignorable": False, "data": None}
    with seq_lock:
        history.setdefault(sid, []).append(ev)
    send({"jsonrpc": "2.0", "method": "session.event", "params": {"sessionId": sid, "rootSessionId": sid, "event": ev}})


def complete(sid, run, text):
    with seq_lock:
        lock = turn_locks.setdefault(sid, threading.Lock())
    with lock:
        with seq_lock:
            first = seqs.get(sid, 0) + 1
            last = seqs[sid] = first - 1 + (int(text[7:]) if text.startswith("events:") else 1)
        finish(sid, run, text, first, last)


def finish(sid, run, text, first, last):
    if text.startswith("slow:"):
        time.sleep(float(text[5:]))
    answer = "echo:" + text
    if text == "ask":
        answer = json.dumps(ask("approval/request", approval(sid)))
    elif text == "question":
        answer = json.dumps(ask("question/ask", {"interactionId": "i2", "sessionId": sid, "rootSessionId": sid,
                                                 "questions": [{"id": "q1", "text": "which?", "options": [
                                                     {"id": "a", "label": "A"}, {"id": "b", "label": "B"}]}]}))
    elif text == "askcancel":
        answer = ask("approval/request", approval(sid), withdraw_after=0.3)
    elif text == "flood":
        replies = []
        threads = [threading.Thread(target=lambda: replies.append(ask("approval/request", approval(sid)))) for _ in range(12)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        answer = json.dumps(sorted(r.get("outcome") or r["data"]["code"] for r in replies))
    elif text == "bogus":
        answer = json.dumps(ask("bogus/method", {}))
    elif text.startswith(("tool:", "toolcancel:")):
        kind, name, args = (text.split(":", 2) + ["{}"])[:3]
        call = {"callId": "call-1", "sessionId": sid, "rootSessionId": sid, "name": name, "arguments": json.loads(args)}
        if kind == "toolcancel":
            answer = ask("tool/call", call, withdraw_after=0.3)
        else:
            answer = json.dumps(ask("tool/call", call))
    elif text == "env":
        answer = os.environ.get("DSH_TEST_KEY", "") + "|" + " ".join(sys.argv[1:])
    elif run["kind"] == "command":
        answer = "command:" + text
    for seq in range(first, last + 1):
        event(sid, seq)
    send({"jsonrpc": "2.0", "method": "session.run.completed", "params": {
        "sessionId": sid, "rootSessionId": sid, "run": run,
        "finishReason": "stop", "finalResponse": answer, "firstSeq": first, "lastSeq": last}})
    if text == "exit":
        os._exit(0)


def handle(msg):
    m, p, rid = msg["method"], msg.get("params") or {}, msg.get("id")
    if m == "initialize":
        if MODE == "silent":
            return
        if MODE == "noise":
            sys.stdout.write("this is not json\n")
            send({"jsonrpc": "2.0", "id": rid, "method": "bogus/collision", "params": {}})
        version = 99 if MODE == "badversion" else 1
        caps.update(p.get("capabilities") or {})
        build = "" if os.environ.get("FAKE_EMPTY_INFO") else BUILD
        client_tools = bool(caps.get("tools")) and MODE != "notools"
        res = {"protocolVersion": version, "serverInfo": {"name": "dsh", "version": build},
               "capabilities": {"images": False, "commands": [], "clientTools": client_tools},
               "limits": {"maxFrameBytes": 1 << 20, "maxInlineBytes": 1 << 16}}
    elif m == "session/create":
        res = {"sessionId": p.get("sessionId", "s1"), "cwd": os.getcwd(), "lastSeq": 0}
    elif m in ("session/prompt", "session/query"):
        text, sid = p["content"][0]["text"], p["sessionId"]
        n = next(ids)
        if m == "session/query" and text.startswith("/"):
            run = {"kind": "command", "commandId": f"c{n}"}
            res = {"kind": "command", "commandId": run["commandId"]}
        else:
            run = {"kind": "prompt", "messageId": p.get("messageId") or f"m{n}"}
            res = {"messageId": run["messageId"]} | ({"kind": "prompt"} if m == "session/query" else {})
        send({"jsonrpc": "2.0", "id": rid, "result": res})
        complete(sid, run, text)
        return
    elif m == "session/history":
        with seq_lock:
            evs = [e for e in history.get(p["sessionId"], []) if e["seq"] > p.get("afterSeq", 0)]
            res = {"events": evs, "lastSeq": seqs.get(p["sessionId"], 0), "more": False}
    elif m == "session/wait":
        time.sleep(1.5)
        res = {"lastSeq": seqs.get(p["sessionId"], 0)}
    elif m == "test/caps":
        res = dict(caps)
    elif m == "test/cancels":
        res = {"count": cancels[0]}
    elif m == "test/badcode":
        send({"jsonrpc": "2.0", "id": rid, "error": {"code": "oops", "message": "x"}})
        return
    elif m == "test/badframes":
        for frame in ({"jsonrpc": "2.0", "method": 5}, {"jsonrpc": "2.0", "method": "$/cancel", "params": [1]},
                      {"jsonrpc": "2.0", "id": True, "result": 1}, {"jsonrpc": "2.0", "id": [1], "method": "x"},
                      {"jsonrpc": "2.0"}, {"jsonrpc": "2.0", "method": "session.event", "params": {"sessionId": 3}}):
            send(frame)
        res = {"ok": True}
    elif m == "shutdown":
        if MODE == "stubborn":
            return
        send({"jsonrpc": "2.0", "id": rid, "result": {}})
        sys.exit(0)
    else:
        send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32601, "message": "no " + m, "data": {"code": "jsonrpc/method-not-found"}}})
        return
    send({"jsonrpc": "2.0", "id": rid, "result": res})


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
        if msg["method"] == "$/cancel":
            cancels[0] += 1
        continue
    threading.Thread(target=handle, args=(msg,)).start()
    if MODE == "deaf" and msg["method"] == "initialize":
        while True:
            time.sleep(1)

if MODE == "stubborn":
    while True:
        time.sleep(1)
