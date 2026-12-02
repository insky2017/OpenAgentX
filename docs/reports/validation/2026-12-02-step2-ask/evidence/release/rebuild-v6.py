"""Rebuild the installed v6 ask CLI from the recorded Git inputs."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def sha(data):
    return hashlib.sha256(data).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new binary path")
    output = parser.parse_args().output
    report = Path(__file__).resolve().parent
    record = json.loads((report / "source.json").read_text())
    previous = report.parents[2] / "2026-12-01-step1-auth/evidence/release"
    inputs = (previous / "v6-source-map.json").read_bytes()
    status = (report.parent / "status-release.json").read_bytes()
    if (sha(inputs), sha(status)) != (record["previous_source_manifest_sha256"], record["status_release_sha256"]):
        raise SystemExit("previous release manifest checksum differs")
    base, status = json.loads(inputs), json.loads(status)

    repo = subprocess.check_output(["git", "rev-parse", "--show-toplevel"], cwd=report, text=True).strip()

    def git(*args):
        return subprocess.check_output(["git", *args], cwd=repo)

    with tempfile.TemporaryDirectory(prefix="oax-ask-build-") as tmp:
        work = Path(tmp)

        def copy_source(name, revision):
            path = work / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(git("show", f"{revision}:{name}"))

        def apply(diff):
            subprocess.run(["patch", "-s", "--batch", "--fuzz=0", "--no-backup-if-mismatch", "-p1"],
                           cwd=work, input=diff, check=True)

        for name, (source, _) in base["files"].items():
            copy_source(name, base["sources"][source])
        overlay = (previous / "v6-overlay.patch").read_bytes()
        if sha(overlay) != base["overlay_sha256"]:
            raise SystemExit("v6 overlay checksum differs")
        apply(overlay)
        for name, (_, expected) in base["files"].items():
            if sha((work / name).read_bytes()) != expected:
                raise SystemExit(f"v6 baseline differs: {name}")
        for name, expected in status["replaced_files"].items():
            copy_source(name, status["product"])
            if sha((work / name).read_bytes()) != expected:
                raise SystemExit(f"status release differs: {name}")
        for name in record["new_files"]:
            copy_source(name, record["product"])
        apply(git("diff", record["parent"], record["product"], "--", "cmd/openagentx/main.go"))
        if sha((work / "cmd/openagentx/main.go").read_bytes()) != record["merged_cli_entry_sha256"]:
            raise SystemExit("CLI entrypoint checksum differs")
        tree = {str(p.relative_to(work)): sha(p.read_bytes()) for p in work.rglob("*") if p.is_file()}
        encoded = json.dumps(tree, sort_keys=True, separators=(",", ":")).encode()
        if len(tree) != record["total_files"] or sha(encoded) != record["source_tree_sha256"]:
            raise SystemExit("release source tree checksum differs")
        binary = work / "openagentx"
        env = dict(os.environ, GOOS="linux", GOARCH="amd64", GOAMD64=record["goamd64"],
                   CGO_ENABLED=record["cgo_enabled"], GOWORK="off")
        subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", binary, "./cmd/openagentx"],
                       cwd=work, env=env, check=True)
        if sha(binary.read_bytes()) != record["binary_sha256"]:
            raise SystemExit(f"binary differs; recorded toolchain: {record['go']}")
        with output.open("xb") as dest, binary.open("rb") as src:
            shutil.copyfileobj(src, dest)
        output.chmod(0o755)
        print(f"{record['binary_sha256']}  {output}")


if __name__ == "__main__":
    main()
