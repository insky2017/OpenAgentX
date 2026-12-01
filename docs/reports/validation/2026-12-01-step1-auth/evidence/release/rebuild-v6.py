"""Rebuild the deployed v6 CLI from the recorded Git sources and print its SHA-256."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new binary path")
    output = parser.parse_args().output
    evidence = Path(__file__).resolve().parent
    record = json.loads((evidence / "v6-source-map.json").read_text())
    patch = evidence / "v6-overlay.patch"
    if digest(patch) != record["overlay_sha256"]:
        raise SystemExit("v6 overlay checksum differs")
    with tempfile.TemporaryDirectory(prefix="oax-step1-rebuild-") as temporary:
        work = Path(temporary)
        for name, (source, _) in record["files"].items():
            dest = work / name
            dest.parent.mkdir(parents=True, exist_ok=True)
            ref = record["sources"][source]
            with dest.open("xb") as stream:
                subprocess.run(["git", "show", f"{ref}:{name}"], cwd=evidence, stdout=stream, check=True)
        subprocess.run(["git", "apply", "--no-index", "--unidiff-zero", str(patch)], cwd=work, check=True)
        for name, (_, expected) in record["files"].items():
            if digest(work / name) != expected:
                raise SystemExit(f"v6 source checksum differs: {name}")
        binary = work / "openagentx"
        env = dict(os.environ, GOOS="linux", GOARCH="amd64", GOAMD64=record["goamd64"],
                   CGO_ENABLED=record["cgo_enabled"], GOWORK="off")
        subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", binary, "./cmd/openagentx"],
                       cwd=work, env=env, check=True)
        actual = digest(binary)
        if actual != record["sha256"]:
            raise SystemExit(f"binary checksum differs ({actual}); recorded toolchain: {record['go']}")
        with output.open("xb") as destination, binary.open("rb") as compiled:
            shutil.copyfileobj(compiled, destination)
        output.chmod(0o755)
        print(f"{actual}  {output}")


if __name__ == "__main__":
    main()
