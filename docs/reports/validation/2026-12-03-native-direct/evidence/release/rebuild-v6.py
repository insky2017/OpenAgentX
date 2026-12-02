"""Rebuild the v6 CLI and Worker from the public release manifest."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def digest(data):
    return hashlib.sha256(data).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new executable path")
    args = parser.parse_args()
    here = Path(__file__).resolve().parent
    reports = here.parents[2]
    repo = subprocess.check_output(["git", "rev-parse", "--show-toplevel"], cwd=here, text=True).strip()
    record = json.loads((here / "source.json").read_text())
    step1 = (reports / "2026-12-01-step1-auth/evidence/release/v6-source-map.json").read_bytes()
    step2 = (reports / "2026-12-02-step2-ask/evidence/release/source.json").read_bytes()
    patch = (here / "v6.patch").read_bytes()
    if (digest(step1), digest(step2), digest(patch)) != (
        record["step1_manifest_sha256"], record["step2_manifest_sha256"], record["patch_sha256"]
    ):
        raise SystemExit("v6 manifest or overlay checksum differs")
    names = set(json.loads(step1)["files"]) | set(json.loads(step2)["new_files"]) | set(record["added"])
    with tempfile.TemporaryDirectory(prefix="oax-native-v6-") as temp:
        root = Path(temp)
        for name in sorted(names):
            revision = record["overrides"].get(name, record["product"])
            content = subprocess.check_output(["git", "show", f"{revision}:{name}"], cwd=repo)
            path = root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        if patch:
            subprocess.run(["git", "apply", "--no-index", "--unidiff-zero", "-"], cwd=root, input=patch, check=True)
        tree = {name: digest((root / name).read_bytes()) for name in names}
        encoded = json.dumps(tree, sort_keys=True, separators=(",", ":")).encode()
        if len(tree) != record["source_count"] or digest(encoded) != record["source_tree_sha256"]:
            raise SystemExit("v6 source tree checksum differs")
        binary = root / "openagentx"
        env = dict(os.environ, GOOS="linux", GOARCH="amd64", GOAMD64="v1", CGO_ENABLED="1", GOWORK="off")
        subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", binary, "./cmd/openagentx"],
                       cwd=root, env=env, check=True)
        if digest(binary.read_bytes()) != record["binary_sha256"]:
            raise SystemExit(f"candidate checksum differs; recorded compiler: {record['toolchain']}")
        with args.output.open("xb") as dest, binary.open("rb") as src:
            shutil.copyfileobj(src, dest)
        args.output.chmod(0o755)
        print(f"{record['binary_sha256']}  {args.output}")


if __name__ == "__main__":
    main()
