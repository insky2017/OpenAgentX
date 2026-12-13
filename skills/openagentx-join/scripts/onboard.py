#!/usr/bin/env python3
"""Shared local onboarding command for interactive hosts and Orchestrator."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
from prepare import (IntakeError, LIMIT, PATHS, diagnostic, encoded, exact_file,
                     identifier, no_duplicate_keys, object_fields, path_flags, prepare,
                     private_directory, profile_paths, read_regular, text_field, thread_source)


def digest(data):
    return hashlib.sha256(data).hexdigest()[:24]


def decode(raw):
    if len(raw) > LIMIT:
        raise IntakeError("输入过大")
    try:
        return json.loads(raw.decode("utf-8"), object_pairs_hook=no_duplicate_keys)
    except (ValueError, UnicodeError, RecursionError):
        raise IntakeError("无效的 UTF-8 JSON") from None


def cli(profile, action, *args):
    try:
        result = subprocess.run(["openagentx", "agent", action, *path_flags(profile), *args, "--json"],
                                stdin=subprocess.DEVNULL, capture_output=True, timeout=210 if action == "create" else 30)
    except subprocess.TimeoutExpired:
        raise IntakeError(f"agent {action} 超时，先核实原操作，勿自动重试") from None
    if result.returncode:
        raise IntakeError(f"agent {action} 失败 ({diagnostic(result)['category']})，请用 agent list/status 核实")
    data = decode(result.stdout)
    if not isinstance(data, dict):
        raise IntakeError("CLI 回执无效")
    return data


def directory(profile):
    agents = cli(profile, "list").get("agents")
    if not isinstance(agents, list) or not all(isinstance(a, dict) and a.get("agent_id")
                                               and a.get("workspace_root") for a in agents):
        raise IntakeError("无法核实负责人目录")
    if len({a["agent_id"] for a in agents}) != len(agents):
        raise IntakeError("目录存在重复的负责人 ID")
    return agents


def stamp(path):
    if not path.is_absolute() or path.resolve(strict=True) != path or not path.is_dir():
        raise IntakeError("工作区须为真实目录，不能经过软链")
    info = path.stat()
    return [info.st_dev, info.st_ino]


def projects(agents):
    owner = next((a for a in agents if a["agent_id"] == "orchestrator"), None)
    if not owner:
        raise IntakeError("缺少总指挥的登记工作区")
    root = Path(owner["workspace_root"])
    stamp(root)
    if root in (Path("/"), Path.home()):
        raise IntakeError("总指挥工作区范围过大")
    return {p.name: p for p in sorted(root.iterdir()) if not p.name.startswith(".")
            and not p.is_symlink() and p.is_dir() and p.name not in {"node_modules", "__pycache__", "vendor"}
            and p.name.isprintable()}


def discover(agents, words):
    # Only a hint. Do not capture panes, infer sessions or follow file links.
    panes = []
    try:
        p = subprocess.run(["tmux", "list-panes", "-a", "-F", "#{pane_current_path}"],
                           stdin=subprocess.DEVNULL, capture_output=True, timeout=3)
        if p.returncode == 0:
            panes = [Path(os.fsdecode(line)) for line in p.stdout.splitlines()]
    except (OSError, subprocess.TimeoutExpired):
        pass
    terms = [text_field(t, "关键词", True).casefold() for t in words]
    matches = []
    for name, path in projects(agents).items():
        sources = []
        for doc in ("README.md", "AGENTS.md"):
            try:
                data = read_regular(path / doc)[:32768].decode("utf-8", errors="ignore")
            except (OSError, IntakeError):
                continue
            if any(t in data.casefold() for t in terms):
                sources.append(doc)
        if sources or any(t in name.casefold() for t in terms):
            matches.append(dict(project=name, documents=sources,
                                panes=sum(p.is_relative_to(path) for p in panes),
                                registered=[a["agent_id"] for a in agents if Path(a["workspace_root"]) == path]))
    return {"matches": matches, "unique": len(matches) == 1}


def review(fields, project, agents, profile):
    object_fields(fields, {"agent_id", "name", "role", "summary", "capabilities"},
                  {"runtime", "history", "thread_id", "peers", "handoff"}, "draft")
    agent = identifier(fields["agent_id"], "agent_id")
    if agent in {"overview", "router", "auto", "oaxops", "orchestrator"}:
        raise IntakeError("保留身份不能用作领域负责人")
    for key in ("name", "summary"):
        value = text_field(fields[key], key, True)
        if not value.isprintable() or len(value) > 240:
            raise IntakeError("名称和摘要须为至多 240 字的单行文本")
    if len(text_field(fields["role"], "role").encode()) > 60000:
        raise IntakeError("职责说明过长")
    fields.setdefault("peers", [])
    for key in ("capabilities", "peers"):
        items = fields[key]
        if not isinstance(items, list) or (key == "capabilities" and not items):
            raise IntakeError("能力标签至少一项，协作意向可为空")
        for item in items:
            identifier(item, key)
        if len(set(items)) != len(items):
            raise IntakeError("重复的能力或协作意向")
    runtime = fields.setdefault("runtime", "codex")
    history = fields.setdefault("history", "new")
    if runtime not in ("agy", "codex") or history not in ("current", "new"):
        raise IntakeError("仅支持 codex/agy 和 new/current")
    if project is None:
        path = Path.cwd()
    else:
        path = projects(agents).get(project)
        if not path:
            raise IntakeError("请使用 discover 返回的项目名")
    if history == "current":
        if project is not None or runtime != "codex":
            raise IntakeError("仅本机 Codex 可选择交接当前会话")
        source = thread_source(fields)
        if not source["thread_id"]:
            raise IntakeError("缺少可信的当前 Codex thread，不能按目录或窗口猜测")
        fields["thread_id"] = source["thread_id"]
        handoff = fields.setdefault("handoff", {"completed": [], "next": [], "uncertain": []})
        object_fields(handoff, {"completed", "next", "uncertain"}, set(), "handoff")
        for items in handoff.values():
            if not isinstance(items, list):
                raise IntakeError("交接项须为列表")
            for item in items:
                text_field(item, "交接项")
    elif "thread_id" in fields or "handoff" in fields:
        raise IntakeError("新会话不接收旧 thread 或交接内容")
    if any(Path(p).resolve().is_relative_to(path) for p in profile.values()):
        raise IntakeError("OAX 私有目录不能放在业务工作区内")
    return dict(version=1, project=project, workspace=str(path), identity=stamp(path),
                fields=fields, profile=profile, explicit_auth=PATHS["credentials"][0] in os.environ)


def worker_guard(profile, thread):
    if any(os.getenv(k) for k in ("OPENAGENTX_TASK_CONTEXT", "OPENAGENTX_ACTIVE_TASK_ID", "OPENAGENTX_AGENT_ID")):
        raise IntakeError("受管任务只能拟定草案，不能代替本机用户确认")
    # Shared Codex daemon threads have no per-Worker environment.
    ids = set(filter(None, [thread, os.getenv("CODEX_THREAD_ID"), os.getenv("CODEX_SESSION_ID")]))
    if ids:
        for path in (Path(profile["worker_dir"]) / "codex").glob("*/state.json"):
            state = decode(read_regular(path))
            if not isinstance(state, dict) or any(state.get(k) in ids for k in
                                                  ("thread_id", "joined_thread_id", "initial_thread_id")):
                raise IntakeError("无法确认线程独立于受管 Worker，请在本机独立终端核对")


def confirm(args, profile, sources, store, draft, agents):
    fields = draft["fields"]
    agent = fields["agent_id"]
    workspace = draft["workspace"]
    worker_guard(profile, fields.get("thread_id"))
    # Revalidate all inputs. This includes the workspace inode and the
    # Orchestrator's current scope. Never execute paths from a saved profile.
    if draft["project"] is None:
        os.chdir(workspace)
    if encoded(review(fields.copy(), draft["project"], agents, profile)) != encoded(draft):
        raise IntakeError("草案、工作区或配置已变化，请重新拟定")
    receipt = store / (args.code + ".ready")
    for a in agents:
        if a["agent_id"] == agent:
            if receipt.exists() and read_regular(receipt) == encoded(draft) and matches(a, draft):
                return dict(agent_id=agent, state="ready", ready=True, replayed=True)
            raise IntakeError("该 ID 已登记，请先检查 agent status，不能重复接入或覆盖")
    if receipt.exists():
        raise IntakeError("该版本曾经上线但当前未登记，请核实历史，不能用旧回执重新创建")
    if fields["history"] == "current":
        brief = {k: v for k, v in fields.items() if k != "runtime"}
        brief["workspace"] = workspace
        thread = thread_source(brief)
        thread["sources"] = ["confirmed_draft"]
        return prepare(args, brief, {"draft": args.code}, thread, profile, sources)
    content = fields["role"].strip() + "\n"
    if fields["peers"]:
        content += "\n协作意向（不授予权限） " + "、".join(fields["peers"]) + "\n"
    # agent create takes an owned Markdown snapshot. The hidden profile is
    # deliberately not an accepted source directory for arbitrary role files.
    with tempfile.TemporaryDirectory(prefix="oax-role-", dir="/tmp") as staging:
        role = Path(staging) / "ROLE.md"
        exact_file(role, content.encode())
        result = cli(profile, "create", "--id", agent, "--workspace", workspace, "--name", fields["name"],
                     "--role-file", str(role), "--runtime", fields["runtime"], "--summary", fields["summary"],
                     "--capabilities", ",".join(fields["capabilities"]), "--start")
    if (result.get("ready") is not True or result.get("agent_id") != agent or
            not all(isinstance(result.get(k), bool) for k in ("created", "replayed")) or
            result["created"] == result["replayed"] or
            not any(matches(a, draft) for a in directory(profile))):
        raise IntakeError("注册或就绪回读不一致，请检查 agent status，勿自动重试")
    exact_file(receipt, encoded(draft))
    return dict(agent_id=agent, state="ready", ready=True, replayed=result["replayed"])


def matches(a, draft):
    f = draft["fields"]
    return (a["agent_id"] == f["agent_id"] and a.get("display_name") == f["name"]
            and a["workspace_root"] == draft["workspace"] and a.get("summary") == f["summary"]
            and sorted(a.get("capabilities") or []) == sorted(f["capabilities"])
            and a.get("readiness", {}).get("ready") is True)


def main():
    parser = argparse.ArgumentParser(prog="oax-join", description="本机拟定和确认领域负责人。草案从标准输入读入 JSON。")
    parser.add_argument("--profile-home")
    parser.set_defaults(**dict.fromkeys(PATHS))
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("discover", help="只读匹配总指挥工作区内的项目").add_argument("words", nargs="+")
    draft = sub.add_parser("draft", help="从标准输入生成私有草案，不注册")
    target = draft.add_mutually_exclusive_group(required=True)
    target.add_argument("--here", action="store_true")
    target.add_argument("--project")
    for name, help_text in (("show", "在本机核对完整草案"), ("confirm", "本机 owner 确认该版本并执行")):
        sub.add_parser(name, help=help_text).add_argument("code")
    args = parser.parse_args()
    profile, sources = profile_paths(args)
    if args.command == "discover":
        return discover(directory(profile), args.words)
    store = Path(profile["worker_dir"]) / "onboarding"
    if args.command == "draft":
        fields = decode(sys.stdin.buffer.read(LIMIT + 1))
        agents = directory(profile)
        data = review(fields, args.project, agents, profile)
        if any(a["agent_id"] == fields["agent_id"] for a in agents):
            raise IntakeError("该 ID 已登记，先检查 agent status")
        raw = encoded(data)
        if len(raw) > LIMIT:
            raise IntakeError("完整草案过大，请精简交接信息")
        code = digest(raw)
        private_directory(store)
        exact_file(store / (code + ".json"), raw)
        return dict(state="pending_confirmation", ready=False, code=code,
                    **{k: fields[k] for k in ("agent_id", "name", "runtime", "history", "summary", "capabilities", "peers")})
    if not re.fullmatch("[a-f0-9]{24}", args.code):
        raise IntakeError("无效的草案编号")
    private_directory(store)
    raw = read_regular(store / (args.code + ".json"))
    if digest(raw) != args.code:
        raise IntakeError("草案内容与编号不匹配")
    data = decode(raw)
    if data["profile"] != profile:
        raise IntakeError("草案不属于当前 profile")
    if args.command == "show":
        return dict(code=args.code, workspace=data["workspace"], **data["fields"])
    fd = os.open(store / ".lock", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "rb") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise IntakeError("另一项接入正在确认，请检查原操作") from None
        return confirm(args, profile, sources, store, data, directory(profile))


if __name__ == "__main__":
    os.umask(0o077)
    try:
        print(encoded(main()).decode(), end="")
    except (IntakeError, OSError, ValueError, TypeError, KeyError, UnicodeError) as error:
        msg = str(error) if isinstance(error, IntakeError) else "本机文件、数据或命令异常，请核实原状态"
        print(encoded(dict(state="unconfirmed", ready=False, error=msg)).decode(), file=sys.stderr, end="")
        sys.exit(1)
