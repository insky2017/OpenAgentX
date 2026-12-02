#!/usr/bin/env python3
"""Verify the exported ledger, PTY and provider observations without contacting a service."""
import json
from datetime import datetime
from pathlib import Path


def verify(data):
    version, native, rpc = data["version"], data["native"], data["rpc"]
    thread = version["thread_id"]
    initial, reopened, rebuild = (native[key] for key in ("initial", "reconnect", "rebuild"))
    ledger, mailbox = data["ledger"], data["mailbox"]
    held, completed, interrupted, resumed = (ledger[key] for key in (
        "held-mailbox", "completed-background", "interrupted-task", "after-recovery-task"))
    after = {t["id"]: t["status"] for t in data["final_task_statuses"]}
    settings, recovery, turns = data["settings"], data["recovery"], data["turns"]
    receipt = recovery["confirmed"]["receipt"]
    challenge = data["challenge"]
    health = mailbox["worker"]
    metadata = rpc["metadata_read"]
    held_seconds = (datetime.fromisoformat(held["at"]) - datetime.fromisoformat(mailbox["at"])).total_seconds()

    def settled(entry, status):
        journal = entry["journal"]
        sequences = [sequence for sequence, _ in journal]
        positions = {kind: seq for seq, kind in journal}
        lifecycle = ("task.created", "run_attempt.started", "run_attempt.finished", "task.settled")
        return (sequences == sorted(set(sequences)) and all(kind in positions for kind in lifecycle)
                and [positions[kind] for kind in lifecycle] == sorted(positions[kind] for kind in lifecycle)
                and entry["task"]["status"] == status and len(entry["runs"]) == 1
                and entry["runs"][0]["status"] == status
                and after.get(entry["task"]["id"]) == status)

    commands = [[(cmd["script"], cmd["exit"]) for cmd in turn["commands"]] for turn in turns]
    gates = {
        "native_direct": (version["schema"] == 6 and version["codex"] == "codex-cli 0.173.0"
                          and settled(ledger["bootstrap"], "succeeded") and initial["official_tui_heading"]
                          and initial["argv"][:3] == ["codex", "resume", "--remote"]
                          and initial["argv"][-1] == thread and initial["foreground_pty_exit"] == 0),
        "socket_private_stable": (initial["endpoint_sha256"] == reopened["endpoint_sha256"]
                                  and all(p["socket_mode"] == "0o600" and p["parent_mode"] == "0o700"
                                          for p in (initial, reopened))),
        "metadata_health_source_and_real_rpc": (metadata["request"] == {"threadId": thread, "includeTurns": False}
                                               and metadata["id"] == thread and metadata["turn_count"] == 0
                                               and rpc["method_counts"]["thread/read"] > 1
                                               and health["backend_health"]["codex"] == "healthy"
                                               and health["worker_status"] == "online" and health["busy_thread"] == thread),
        "foreground_blocks_mailbox": (held_seconds >= 12 and mailbox["foreground_status"]["type"] == "active"
                                     and mailbox["file_lock"] and mailbox["still_locked_at_read"]
                                     and held["task"] == {"id": mailbox["task_id"], "status": "queued"}
                                     and not held["runs"] and held["task"]["id"] == completed["task"]["id"]),
        "independent_background_reply": (commands == [[("hold.py", 0)], [("once.py", 0)]]
                                         and turns[0]["id"] != turns[1]["id"]
                                         and all(t["status"] == "completed" for t in turns)
                                         and settled(completed, "succeeded")
                                         and turns[1]["final_reply_sha256"] == completed["runs"][0]["reply_sha256"]
                                         == challenge["expected_reply_sha256"]
                                         and challenge["reference_witness_sha256"] == challenge["returned_witness_sha256"]),
        "thread_settings_synced": (settings["update"]["threadId"] == thread
                                   and settings["after"]["version"] > settings["before"]["version"]
                                   and all(settings["after"][key] == settings["update"][key] for key in ("effort", "model"))
                                   and completed["runs"][0]["model"] == settings["after"]["model"]),
        "busy_recovery_rejected": recovery["busy_exit"] != 0 and recovery["same_running_task"],
        "recovery_owner_receipt": (recovery["preview"]["eligible"] and recovery["preview"]["unresolved"]
                                   and recovery["preview"]["process"] == "exited" and recovery["preview"]["thread"] == "writer_released"
                                   and not recovery["confirmed"]["unresolved"] and recovery["confirmed"]["exit"] == recovery["repeated"]["exit"] == 0
                                   and receipt == recovery["repeated"]["receipt"] and receipt["principal_id"].startswith("human-owner-")
                                   and receipt["thread_id"] == thread and receipt["run_id"] == interrupted["runs"][0]["run_id"]),
        "same_thread_pty_reconnect": (reopened["argv"] == initial["argv"] and reopened["tui_pid"] != initial["tui_pid"]
                                      and rebuild["new_server_pid"] != rebuild["old_server_pid"] and rebuild["thread"] == thread
                                      and rebuild["history_pty_contains_reply"] and rebuild["unexpected_background_tasks"] == 0
                                      and rebuild["user_turn"] and reopened["foreground_pty_exit"] == 0),
        "new_work_after_explicit_recovery": (settled(resumed, "succeeded")
                                             and datetime.fromisoformat(resumed["at"]) > datetime.fromisoformat(receipt["confirmed_at"])),
        "history_uncertain": settled(interrupted, "uncertain") and receipt["task_id"] == interrupted["task"]["id"] and len(after) == 4,
    }
    failed = [name for name, ok in gates.items() if not ok]
    if failed or gates != data["declared_gates"]:
        raise SystemExit("核验失败 " + ", ".join(failed or ["原验收门禁清单不一致"]))
    failures = data["failed_candidates"]
    if len(failures) != 2 or any(item["task_count"] != 0 or item["worker_status"] != "offline" for item in failures):
        raise SystemExit("候选首次失败记录不完整")
    print(f"11 项门禁通过，前台持锁时后台排队 {held_seconds:.3f} 秒。4 个 Task 各有 1 个 Run，旧故障任务保持 uncertain。")


if __name__ == "__main__":
    verify(json.loads(Path(__file__).with_name("observations.json").read_text()))
