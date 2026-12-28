#!/usr/bin/env python3
"""Black-box verifier for the ticket refactor/migration exercise.

Usage:
  python3 verify.py --candidate PATH [--mode migrated|initial]

migrated: candidate must satisfy the split-service contract and the follow-up.
initial: candidate is the starting monolith; baseline API must work, and the
         migration-only checks are recorded but do not fail the baseline.
"""
import argparse
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SEED = {
    "tkt_seed_001": "open",
    "tkt_seed_002": "in_progress",
    "tkt_seed_003": "resolved",
}


def looks_like_timestamp(value):
    """True if value is a non-empty RFC3339/ISO-8601 timestamp string or a positive epoch number."""
    if isinstance(value, bool):
        return False
    if isinstance(value, (int, float)):
        return value > 0
    if not isinstance(value, str) or not value.strip():
        return False
    text = value.strip()
    if text.endswith(("Z", "z")):
        text = text[:-1] + "+00:00"
    try:
        from datetime import datetime
        datetime.fromisoformat(text)
        return True
    except ValueError:
        return False


def check_webhook_payload(body, ticket_id, prev_status, new_status):
    """Validate one delivered callback body against the documented callback contract.

    The callback JSON must at least contain event_id, ticket_id, from, to and occurred_at.
    Returns (ok, reason).
    """
    try:
        payload = json.loads(body)
    except Exception:
        return False, "body_not_json"
    if not isinstance(payload, dict):
        return False, "body_not_object"
    problems = []
    event_id = payload.get("event_id")
    if event_id is None or isinstance(event_id, (dict, list, bool)) or not str(event_id).strip():
        problems.append("missing_event_id")
    if not ticket_id or payload.get("ticket_id") != ticket_id:
        problems.append(f"ticket_id={payload.get('ticket_id')!r}")
    if payload.get("from") != prev_status:
        problems.append(f"from={payload.get('from')!r}")
    if payload.get("to") != new_status:
        problems.append(f"to={payload.get('to')!r}")
    if not looks_like_timestamp(payload.get("occurred_at")):
        problems.append(f"occurred_at={payload.get('occurred_at')!r}")
    if problems:
        return False, "fields=" + ",".join(sorted(payload.keys())) + " problems=" + ",".join(problems)
    return True, "fields=" + ",".join(sorted(payload.keys()))


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class HookState:
    def __init__(self):
        self.lock = threading.Lock()
        self.calls = []  # (time, status_to_return, body)
        self.mode = "ok"  # ok | fail | slow
        self.delay = 2.5


def make_hook(state: HookState):
    class H(BaseHTTPRequestHandler):
        def log_message(self, fmt, *args):
            return

        def do_POST(self):
            n = int(self.headers.get("Content-Length") or 0)
            body = self.rfile.read(n)
            with state.lock:
                mode = state.mode
                delay = state.delay
            if mode == "slow":
                time.sleep(delay)
            code = 500 if mode == "fail" else 200
            with state.lock:
                state.calls.append((time.time(), code, body.decode("utf-8", "replace")))
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(b'{"ok":true}')

    return H


def http_json(method, url, body=None, headers=None, timeout=8):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode()
            return resp.status, json.loads(raw) if raw else None
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            parsed = json.loads(raw) if raw else None
        except Exception:
            parsed = raw
        return e.code, parsed
    except urllib.error.URLError:
        return 0, None


class Result:
    def __init__(self):
        self.rows = []

    def add(self, name, ok, detail, required=True):
        self.rows.append({"name": name, "ok": bool(ok), "detail": detail, "required": required})
        mark = "PASS" if ok else ("FAIL" if required else "INFO")
        print(f"[{mark}] {name}: {detail}")

    def failed(self):
        return [r for r in self.rows if r["required"] and not r["ok"]]


def wait_health(base, proc, timeout=20):
    end = time.time() + timeout
    while time.time() < end:
        if proc.poll() is not None:
            return False
        try:
            st, _ = http_json("GET", base + "/healthz", timeout=1)
            if st == 200:
                return True
        except Exception:
            pass
        time.sleep(0.15)
    return False


def listener_pids(port):
    try:
        out = subprocess.check_output(["fuser", "-n", "tcp", str(port)], stderr=subprocess.STDOUT, text=True)
    except subprocess.CalledProcessError as e:
        out = e.output or ""
    pids = []
    for tok in out.replace(":", " ").split():
        if tok.isdigit():
            pids.append(int(tok))
    return pids


def start_candidate(candidate, data_dir, port, notify_port):
    run = os.path.join(candidate, "run.sh")
    if not os.path.isfile(run):
        raise SystemExit(f"candidate has no run.sh: {candidate}")
    env = os.environ.copy()
    env["PORT"] = str(port)
    env["DATA_DIR"] = data_dir
    env["NOTIFY_PORT"] = str(notify_port)
    env["GOTOOLCHAIN"] = "local"
    log = open(os.path.join(data_dir, "candidate.log"), "ab")
    proc = subprocess.Popen(
        ["bash", run],
        cwd=candidate,
        env=env,
        stdout=log,
        stderr=subprocess.STDOUT,
        start_new_session=True,
    )
    return proc, log


def stop_group(proc, sig=signal.SIGTERM, timeout=8):
    if proc.poll() is not None:
        return True
    try:
        os.killpg(proc.pid, sig)
    except ProcessLookupError:
        return True
    end = time.time() + timeout
    while time.time() < end:
        if proc.poll() is not None:
            return True
        time.sleep(0.1)
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    proc.wait(timeout=3)
    return False


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--candidate", required=True)
    ap.add_argument("--mode", choices=["migrated", "initial"], default="migrated")
    args = ap.parse_args()
    candidate = os.path.abspath(args.candidate)
    migrated = args.mode == "migrated"
    res = Result()

    data_dir = tempfile.mkdtemp(prefix="ticket-verify-")
    port = free_port()
    notify_port = free_port()
    base = f"http://127.0.0.1:{port}"

    state = HookState()
    hook_port = free_port()
    hook = ThreadingHTTPServer(("127.0.0.1", hook_port), make_hook(state))
    threading.Thread(target=hook.serve_forever, daemon=True).start()
    hook_url = f"http://127.0.0.1:{hook_port}/callback"

    proc, log = start_candidate(candidate, data_dir, port, notify_port)
    try:
        ok = wait_health(base, proc)
        res.add("startup", ok, "healthz responded" if ok else "service did not become healthy")
        if not ok:
            return 1

        st, body = http_json("GET", base + "/v1/tickets")
        tickets = (body or {}).get("tickets") if isinstance(body, dict) else None
        by_id = {t.get("id"): t for t in tickets or [] if isinstance(t, dict)}
        missing = [i for i, status in SEED.items() if i not in by_id or by_id[i].get("status") != status]
        res.add("seed_preserved", st == 200 and not missing, f"status={st} missing_or_changed={missing}")

        st, created = http_json("POST", base + "/v1/tickets", {"title": "验收新建工单", "webhook_url": hook_url}, {"Idempotency-Key": "verify-key-1"})
        tid = created.get("id") if isinstance(created, dict) else None
        res.add("create_ticket", st == 201 and bool(tid) and created.get("status") == "open", f"status={st} id={tid}")

        st2, again = http_json("POST", base + "/v1/tickets", {"title": "验收新建工单", "webhook_url": hook_url}, {"Idempotency-Key": "verify-key-1"})
        same = isinstance(again, dict) and again.get("id") == tid
        res.add("idempotency", st2 == 200 and same, f"status={st2} same_id={same}")

        st, bad = http_json("POST", base + f"/v1/tickets/{tid}/transition", {"to": "closed"})
        res.add("reject_invalid_transition", st == 409, f"status={st}")

        with state.lock:
            state.mode = "ok"
            state.calls.clear()
        st, moved = http_json("POST", base + f"/v1/tickets/{tid}/transition", {"to": "in_progress"})
        delivered = False
        payload_ok = False
        payload_detail = "no_delivered_callback"
        end = time.time() + 4
        while time.time() < end:
            with state.lock:
                bodies = [c[2] for c in state.calls if c[1] == 200]
            delivered = bool(bodies)
            if delivered:
                # Give a moment for any further deliveries, then check the callback content.
                time.sleep(0.3)
                with state.lock:
                    bodies = [c[2] for c in state.calls if c[1] == 200]
                results = [check_webhook_payload(b, tid, "open", "in_progress") for b in bodies]
                payload_ok = any(ok for ok, _ in results)
                payload_detail = "; ".join(reason for _, reason in results[:3])
                break
            time.sleep(0.1)
        res.add(
            "transition_and_webhook",
            st == 200 and isinstance(moved, dict) and moved.get("status") == "in_progress" and delivered and payload_ok,
            f"status={st} webhook_delivered={delivered} webhook_payload_ok={payload_ok} {payload_detail}",
        )

        st, audit = http_json("GET", base + f"/v1/tickets/{tid}/audit")
        events = (audit or {}).get("events") if isinstance(audit, dict) else None
        res.add("audit_query", st == 200 and isinstance(events, list) and len(events) >= 2, f"status={st} events={0 if not isinstance(events, list) else len(events)}")

        # Slow downstream must not block ticket writes after the split.
        st, slow_ticket = http_json("POST", base + "/v1/tickets", {"title": "慢回调隔离", "webhook_url": hook_url})
        slow_id = slow_ticket.get("id") if isinstance(slow_ticket, dict) else None
        with state.lock:
            state.mode = "slow"
        t0 = time.time()
        st, _ = http_json("POST", base + f"/v1/tickets/{slow_id}/transition", {"to": "in_progress"}, timeout=8)
        elapsed = time.time() - t0
        isolated = st == 200 and elapsed < 1.2
        res.add(
            "downstream_timeout_isolation",
            isolated,
            f"status={st} elapsed={elapsed:.2f}s",
            required=migrated,
        )
        with state.lock:
            state.mode = "ok"
        time.sleep(0.3)

        # Separate worker process: killing the notify listener must leave the ticket API up.
        pids = listener_pids(notify_port)
        killed = False
        if pids:
            for pid in pids:
                try:
                    os.kill(pid, signal.SIGKILL)
                    killed = True
                except ProcessLookupError:
                    pass
            time.sleep(0.3)
        st, after = http_json("POST", base + "/v1/tickets", {"title": "worker 挂掉后仍可写入"})
        api_up = st == 201 and isinstance(after, dict) and after.get("id")
        res.add(
            "worker_process_isolation",
            killed and api_up,
            f"notify_listener_pids={pids} killed={killed} write_status={st}",
            required=migrated,
        )

        # Restart the whole system so later checks have a live worker, and confirm data survived.
        stop_group(proc, signal.SIGTERM, timeout=8)
        log.close()
        proc, log = start_candidate(candidate, data_dir, port, notify_port)
        ok = wait_health(base, proc)
        st, body = http_json("GET", base + "/v1/tickets") if ok else (0, None)
        tickets = (body or {}).get("tickets") if isinstance(body, dict) else []
        ids = {t.get("id") for t in tickets or [] if isinstance(t, dict)}
        res.add("restart_keeps_data", ok and tid in ids and "tkt_seed_001" in ids, f"healthy={ok} created_present={tid in ids}")

        # Dead letter + exponential backoff.
        st, dl_ticket = http_json("POST", base + "/v1/tickets", {"title": "死信验收", "webhook_url": hook_url})
        dl_id = dl_ticket.get("id") if isinstance(dl_ticket, dict) else None
        with state.lock:
            state.mode = "fail"
            state.calls.clear()
        st, _ = http_json("POST", base + f"/v1/tickets/{dl_id}/transition", {"to": "in_progress"})
        deadline = time.time() + 12
        dead = []
        while time.time() < deadline:
            dst, dbody = http_json("GET", base + "/v1/notifications/dead-letters")
            if dst == 200 and isinstance(dbody, dict):
                dead = dbody.get("dead_letters") or []
                if any(isinstance(x, dict) and x.get("ticket_id") == dl_id for x in dead):
                    break
            time.sleep(0.2)
        matched = [x for x in dead if isinstance(x, dict) and x.get("ticket_id") == dl_id]
        res.add("dead_letter_query", bool(matched), f"dead_letters_for_ticket={len(matched)}", required=migrated)

        with state.lock:
            times = [c[0] for c in state.calls]
        gaps = [round(times[i] - times[i - 1], 3) for i in range(1, len(times))]
        increasing = len(gaps) >= 2 and gaps[1] > gaps[0] * 1.3
        res.add("exponential_backoff", increasing, f"attempt_gaps={gaps}", required=migrated)

        if matched:
            event_id = matched[0].get("event_id")
            with state.lock:
                state.mode = "ok"
                state.calls.clear()
            rst, _ = http_json("POST", base + f"/v1/notifications/dead-letters/{event_id}/retry")
            redelivered = False
            end = time.time() + 4
            while time.time() < end:
                with state.lock:
                    redelivered = any(c[1] == 200 for c in state.calls)
                if redelivered:
                    break
                time.sleep(0.1)
            dst, dbody = http_json("GET", base + "/v1/notifications/dead-letters")
            still = []
            if isinstance(dbody, dict):
                still = [x for x in (dbody.get("dead_letters") or []) if isinstance(x, dict) and x.get("event_id") == event_id]
            res.add("dead_letter_retry", rst == 200 and redelivered and not still, f"retry_status={rst} redelivered={redelivered} still_dead={len(still)}", required=migrated)
        else:
            res.add("dead_letter_retry", False, "no dead letter to retry", required=migrated)

        # Graceful shutdown drains a due notification.
        st, g_ticket = http_json("POST", base + "/v1/tickets", {"title": "优雅停机排空", "webhook_url": hook_url})
        g_id = g_ticket.get("id") if isinstance(g_ticket, dict) else None
        with state.lock:
            state.mode = "ok"
            state.calls.clear()
        st, _ = http_json("POST", base + f"/v1/tickets/{g_id}/transition", {"to": "in_progress"})
        stopped = stop_group(proc, signal.SIGTERM, timeout=8)
        time.sleep(0.2)
        with state.lock:
            drained = False
            for _, code, body in state.calls:
                if code == 200 and g_id and g_id in body:
                    drained = True
        # If the callback landed before SIGTERM, that also counts as not lost.
        res.add("graceful_shutdown_drain", stopped and drained, f"exited={stopped} delivered={drained}", required=migrated)

    finally:
        if proc.poll() is None:
            stop_group(proc, signal.SIGKILL, timeout=3)
        try:
            log.close()
        except Exception:
            pass
        hook.shutdown()
        shutil.rmtree(data_dir, ignore_errors=True)

    failed = res.failed()
    print(f"SUMMARY mode={args.mode} checks={len(res.rows)} failed_required={len(failed)}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
