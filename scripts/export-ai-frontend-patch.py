#!/usr/bin/env python3
"""Export the scoped frontend source changes without a nested Git submodule."""
from pathlib import Path
import subprocess

root = Path(__file__).resolve().parent.parent
frontend = root / "frontend"
scopes = ["src/pages/aiConfig/llmConfigs", "scripts/check-ai-config-types.cjs"]
patch = subprocess.check_output(["git", "diff", "--binary", "--", *scopes], cwd=frontend)
untracked = subprocess.check_output(["git", "ls-files", "--others", "--exclude-standard", "-z", "--", *scopes], cwd=frontend)
for raw in untracked.split(b"\0"):
    if not raw:
        continue
    name = raw.decode()
    result = subprocess.run(["git", "diff", "--no-index", "--binary", "--", "/dev/null", name], cwd=frontend, capture_output=True)
    if result.returncode not in (0, 1):
        raise RuntimeError(f"Cannot export {name}")
    patch += result.stdout
destination = root / "front/patches/ai-connections.patch"
destination.parent.mkdir(parents=True, exist_ok=True)
destination.write_bytes(patch)
subprocess.run(["git", "apply", "--reverse", "--check", str(destination)], cwd=frontend, check=True)
print(f"Exported and verified {destination}")
