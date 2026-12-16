#!/usr/bin/env python3
"""Offline AGY stdio peer. No network, external tools or provider credentials."""
import json
import os
from pathlib import Path
import sys

sid = "11111111-2222-3333-4444-555555555555"
other = "99999999-2222-3333-4444-555555555555"
base = "gemini-4-hydrogen"
scenario = Path("scenario").read_text().strip() if Path("scenario").exists() else ""
if sys.argv[1:] == ["--version"]:
    print("1.5.31")
    sys.exit()
if sys.argv[1:] == ["login", "--status"]:
    if scenario == "logout":
        print("Error: not signed in", file=sys.stderr)
        sys.exit(1)
    print("Signed in (fixture)")
    sys.exit()
assert sys.argv[1:] == ["acp", "--stdio", "--include-default-customizations=false"]


def write(**msg):
    print(json.dumps(dict(jsonrpc="2.0", **msg)), flush=True)


def update(kind, session=sid, **fields):
    write(method="session/update", params=dict(sessionId=session, update=dict(sessionUpdate=kind, **fields)))


def chunk(text, session=sid):
    update("agent_message_chunk", session, messageId="final", content=dict(type="text", text=text))


def config():
    return dict(configOptions=[dict(id=k, currentValue=v, options=[dict(value=o) for o in (v, opts[k])])
                               for k, v in values.items()])


def trace(method):
    with Path("calls").open("a") as f:
        print(os.getpid(), method, file=f)


for line in sys.stdin:
    request = json.loads(line)
    assert request["jsonrpc"] == "2.0"
    method = request["method"]
    rid = request.get("id")
    args = request["params"]
    trace(method)
    if method == "initialize":
        assert args["protocolVersion"] == 1
        caps = dict(close={})
        if scenario not in ("load", "replay-empty"):
            caps["resume"] = {}
        write(id=rid, result=dict(protocolVersion=1, agentCapabilities=dict(loadSession=True, sessionCapabilities=caps)))
    elif method == "session/list":
        if not args:
            write(id=rid, result=dict(sessions=[dict(sessionId=other, cwd="/elsewhere")], nextCursor="next"))
        else:
            assert args == {"cursor": "next"}
            directory = "/previous/%E7%AE%80%E5%8E%86" if scenario == "escaped" else "/previous"
            write(id=rid, result=dict(sessions=[dict(sessionId=sid, cwd=directory)]))
    elif method in ("session/new", "session/resume", "session/load"):
        assert args["cwd"] == os.getcwd() and args["mcpServers"] == []
        if method != "session/new":
            assert args["sessionId"] == sid
        if method == "session/load":
            if scenario != "no-user":
                update("user_message_chunk", content=dict(type="text", text="PRIVATE_OLD_QUESTION"))
            chunk("HISTORICAL_CONTENT")
        if scenario == "auth":
            write(id=rid, error=dict(code=-32000, message="PRIVATE_DIAGNOSTIC"))
            continue
        values = dict(model="other-model", thought_level="high")
        opts = dict(model=base, thought_level="low")
        write(id=rid, result=dict(sessionId=other if scenario == "wrong-id" else sid,
                                  models=dict(availableModels=[dict(modelId=base+"-low")]), **config()))
    elif method == "session/set_config_option":
        assert args["sessionId"] == sid and args["value"] == opts[args["configId"]]
        if scenario != "bad-model":
            values[args["configId"]] = args["value"]
        write(id=rid, result=config())
        update("config_option_update", **config())
    elif method == "session/prompt":
        assert args["sessionId"] == sid and values == opts
        assert not os.getenv("OPENAGENTX_ACTIVE_TASK_ID")
        if scenario in ("resume", "load"):
            assert os.getenv("OPENAGENTX_AGENT_ID") == "quote"
            assert os.getenv("OPENAGENTX_SOCKET_PATH") == os.getcwd()+"/control.sock"
        text = args["prompt"][0]["text"]
        assert "frozen for this run" in text and os.getcwd() in text
        if scenario == "wrong-session":
            chunk("IGNORED", other)
            continue
        if scenario == "bad-frame":
            print("invalid", flush=True)
            sys.exit()
        if scenario == "drop":
            chunk("partial")
            sys.exit()
        # A resident ACP process serves several prompts. Read the per-turn
        # fixture here too so the next prompt can succeed on the same session.
        turn_scenario = Path("scenario").read_text().strip() if Path("scenario").exists() else scenario
        if turn_scenario.startswith("executor-"):
            # Sanitized AGY 1.5.31 ACP receipt. The RPC itself succeeds.
            diagnostic = ('⚠ failed to construct executor: failed to resolve components: '
                          'unknown component: prompt section "IdentitySection"\n'
                          'unknown component: prompt section "UserInformationSection"\n'
                          'unknown component: prompt section "UserRulesSection"')
            if turn_scenario == "executor-tool":
                update("tool_call", toolCallId="t1", status="completed")
            if turn_scenario == "executor-split":
                chunk(" ")
                chunk("⚠")
                chunk(diagnostic[1:])
            else:
                chunk(diagnostic)
            if turn_scenario == "executor-explanation":
                chunk("\n\n这是日志里的警告。")
            write(id=rid, result=dict(stopReason="end_turn"))
            continue
        if scenario in ("hold", "drop-cancel"):
            turn = rid
            update("agent_thought_chunk", content=dict(type="text", text="PRIVATE_THOUGHT"))
            continue
        if scenario in ("approve", "reject", "cancel-approval", "permanent"):
            chunk("preliminary")
            update("tool_call", toolCallId="t1", status="pending")
            choices = ["allow_always", "reject_once"]
            if scenario != "permanent":
                choices.append("allow_once")
            write(id="perm", method="session/request_permission", params=dict(
                sessionId=sid, toolCall=dict(toolCallId="t1", rawInput="PRIVATE_TOOL"),
                options=[dict(optionId="choice-"+k, kind=k) for k in choices]))
            decision = json.loads(sys.stdin.readline())
            assert decision["id"] == "perm"
            outcome = decision["result"]["outcome"]
            trace(outcome.get("optionId", outcome["outcome"]))
            update("tool_call_update", toolCallId="t1", status="completed")
            update("tool_call_update", toolCallId="t1", title="Metadata only")
            if scenario == "cancel-approval":
                turn = rid
                continue
        if scenario not in ("empty", "replay-empty"):
            chunk("SECOND_" if "SECOND_QUESTION" in text else "FIRST_")
            chunk("OK")
        write(id=rid+1 if scenario == "wrong-rpc" else rid,
              result=dict(stopReason="max_tokens" if scenario == "truncated" else "end_turn"))
    elif method == "session/cancel":
        assert rid is None and args["sessionId"] == sid
        if scenario == "drop-cancel":
            sys.exit()
        write(id=turn, result=dict(stopReason="cancelled"))
    elif method == "session/close":
        assert args["sessionId"] == sid
        if scenario == "late":
            chunk("unexpected")
        write(id=rid, result={})
    else:
        raise AssertionError(method)
