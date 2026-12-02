"""Run the local provider-queue contract from the OpenAgentX checkout root."""
import json
from pathlib import Path
import subprocess
import tempfile

repo = Path.cwd()
source = Path(__file__).with_name("official-adapter-test.go.txt").resolve()
virtual_test = repo / "internal/runtime/codex/step4_real_queue_overlay_test.go"
with tempfile.TemporaryDirectory() as temp:
    overlay = Path(temp) / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(virtual_test): str(source)}}))
    subprocess.run(
        [
            "go", "test", "-vet=off", "-overlay", str(overlay),
            "-run", "^TestStep4RealQueueContractLocal$", "-count=1",
            "-v", "./internal/runtime/codex",
        ],
        check=True,
    )
