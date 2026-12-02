#!/usr/bin/env python3
"""Extract selected fields from the private Step 4 fixture. Prints only JSON."""
import hashlib
import json
import re
import sys
from collections import Counter
from pathlib import Path


def sha(value):
    return hashlib.sha256(value.encode()).hexdigest()


def pick(row, *names):
    return {name: row[name] for name in names}


def extract(source):
    def read(label):
        return json.loads((source / (label + ".json")).read_text())

    fixture = json.loads((source.parent / "fixture.json").read_text())
    final = read("acceptance")
    version = pick(final, "at", "schema", "candidate_sha256", "daemon_sha256", "codex", "thread_id")
    version["codex_sha256"] = fixture["codex_sha256"]

    ledger = {}
    for label in ("bootstrap", "held-mailbox", "completed-background", "interrupted-task", "after-recovery-task"):
        detail = read(label)
        runs = []
        for row in detail["runs"]:
            item = pick(row, "run_id", "status", "worker_generation", "model", "reasoning_mode")
            reply = row["turn_result"] or {}
            if reply.get("body"):
                item["reply_sha256"] = sha(reply["body"].strip())
            runs.append(item)
        ledger[label] = {
            "at": detail["at"], "task": pick(detail["task"], "id", "status"), "runs": runs,
            "journal": [[e["sequence"], e["event_type"]] for e in detail["events"]
                        if e["event_type"] != "runtime.turn.output"],
        }

    isolation = read("turn-isolation")
    turns = []
    for turn in read("after-task-turns")["turns"]:
        if turn["id"] not in (isolation["human_turn"], isolation["worker_turn"]):
            continue
        item = pick(turn, "id", "status")
        item["commands"] = []
        for event in turn["items"]:
            if event["type"] == "commandExecution":
                command = re.fullmatch(r"/usr/bin/zsh -lc 'python3 (hold|once)\.py'", event["command"])
                if not command:
                    raise ValueError("Unexpected command in the isolated challenge")
                item["commands"].append({"script": command[1] + ".py", "item_id": event["id"],
                                         "exit": event["exitCode"]})
        answers = [e["text"] for e in turn["items"] if e["type"] == "agentMessage"]
        item["final_reply_sha256"] = sha(answers[-1].strip())
        turns.append(item)

    nonce = isolation["nonce_reply"]
    suffix = re.fullmatch(r"OAX4_BACKGROUND_([0-9a-f]{24})", nonce)[1]
    challenge = {"reference_witness_sha256": fixture["inputs"]["witness"],
                 "returned_witness_sha256": sha(suffix), "expected_reply_sha256": sha(nonce)}

    native = {}
    for label in ("initial", "reconnect"):
        opened, closed = read("native-" + label), read("pty-closed-" + label)
        tui = next(p for p in opened["processes"] if "--remote" in p["argv"])
        endpoint = opened["endpoint"]
        thread = opened["thread"]
        if tui["argv"] != ["codex", "resume", "--remote", endpoint, "--no-alt-screen", thread]:
            raise ValueError("Unexpected native invocation")
        native[label] = {
            "at": opened["at"], "tui_pid": tui["pid"], "argv": ["codex", "resume", "--remote",
            "unix://…/" + endpoint.rsplit("/", 1)[-1], "--no-alt-screen", thread],
            "endpoint_sha256": sha(endpoint), "official_tui_heading": "OpenAI Codex" in opened["rendered"],
            "socket_mode": opened["socket_mode"], "parent_mode": opened["parent_mode"],
            "foreground_pty_exit": closed["exit"], "pty_stream_sha256": closed["text_sha256"],
        }
    restored = read("reconnected")
    raw_pty = (source / "native-history-readback.pty.log").read_bytes()
    marker = restored["response"]
    native["rebuild"] = {
        **pick(restored, "thread", "old_server_pid", "new_server_pid", "user_turn", "unexpected_background_tasks"),
        "reply_sha256": sha(marker), "history_pty_contains_reply": marker.encode() in raw_pty,
        "history_pty_size": len(raw_pty), "history_pty_sha256": hashlib.sha256(raw_pty).hexdigest(),
    }

    settings = read("settings")
    health = read("foreground-worker-health")
    rpc = [r for r in read("final-app-server-rpc")["requests"] if r["request_id"].startswith("oax-")]
    method_counts = Counter(r["method"] for r in rpc)
    # Keep one correlated request per method and all queue-start requests, never RPC payloads.
    exemplars = []
    seen = set()
    for row in rpc:
        method = row["method"]
        if method not in seen or method == "thread/queue/start":
            exemplars.append(pick(row, "ts", "nanos", "server", "connection", "method", "request_id"))
            seen.add(method)

    old, newer = read("alpha-worker-failed"), read("main-beta-v6-register-failed")
    busy = read("recover-busy")
    recovery = {"busy_exit": busy["exit"], "same_running_task": busy["same_running_task"]}
    for label in ("0", "1", "2"):
        step = read("recover-" + label)
        observation = step["result"]
        entry = {"exit": step["exit"], **pick(observation, "eligible", "unresolved", "process", "thread")}
        if observation.get("last_recovery"):
            receipt = observation["last_recovery"]
            entry["receipt"] = pick(receipt, "task_id", "run_id", "thread_id", "turn_id", "worker_id",
                                    "generation", "principal_id", "confirmed_at")
        recovery[["preview", "confirmed", "repeated"][int(label)]] = entry

    return {
        "version": version, "ledger": ledger, "native": native, "turns": turns, "challenge": challenge,
        "mailbox": {**pick(read("enqueued"), "at", "task_id", "file_lock", "foreground_status"),
                    "still_locked_at_read": read("active-turns")["file_lock"],
                    "worker": pick(health, "worker_status", "generation", "backend_health", "busy_thread")},
        "settings": {part: pick(settings[part], "model", "effort", "version") for part in ("before", "after")}
                    | {"update": pick(settings["input"], "threadId", "model", "effort")},
        "rpc": {"metadata_read": read("light-read"), "method_counts": dict(method_counts), "requests": exemplars},
        "recovery": recovery, "final_task_statuses": read("cleanup")["task_statuses"],
        "failed_candidates": [pick(row, "at", "sha256", "stderr", "worker_status", "task_count")
                              for row in (old, newer)],
        "declared_gates": final["release_results"],
    }


if __name__ == "__main__":
    print(json.dumps(extract(Path(sys.argv[1])), ensure_ascii=False, indent=2))
