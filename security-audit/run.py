#!/usr/bin/env python3
"""Run bounded security reproductions in a temporary copy of this repository."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def main():
    repo = Path(__file__).resolve().parent.parent
    tracked = subprocess.check_output(
        ["git", "ls-files", "-z"], cwd=repo
    ).decode().split("\0")
    with tempfile.TemporaryDirectory(prefix="agentctl-security-audit-") as tmp:
        root = Path(tmp)
        src = root / "src"
        src.mkdir()
        for name in filter(None, tracked):
            source = repo / name
            dest = src / name
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(source, dest)

        # The only production-code substitution: capture the destroy command
        # instead of starting a detached process that deletes a real worktree.
        path = src / "autoreview.go"
        text = path.read_text()
        original = 'startDestroy(self, w.Worktree.RepoRoot, args, "0s")'
        if text.count(original) != 1:
            raise RuntimeError("Destroy dispatch changed; review the harness before running")
        path.write_text(text.replace(original, 'auditCaptureDestroy(self, w.Worktree.RepoRoot, args, "0s")'))
        shutil.copy2(repo / "security-audit" / "repro_test.go.txt", src / "security_audit_test.go")
        env = os.environ.copy()
        env["GOCACHE"] = str(root / "gocache")
        subprocess.run(
            ["go", "test", "-race", "-count=1", "-run", "^TestSecurityAudit", "-v", "."],
            cwd=src, env=env, check=True,
        )


if __name__ == "__main__":
    main()
