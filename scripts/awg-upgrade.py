"""Run from the checkout with Python 3, Git, Go and the baseline in local history.

Build the old manager in a temporary archive, then run the upgrade test
against the working directory including uncommitted changes. No VM required.
"""
import os
from pathlib import Path
import subprocess
import tempfile


def main():
    root = Path(__file__).resolve().parents[1]
    package = "internal/adapters/openwrt"
    with tempfile.TemporaryDirectory() as work:
        old = Path(work)
        archive = subprocess.check_output(
            ["git", "archive", "487b1b8f708af54d05ba2e7e712eadef724e1897"], cwd=root
        )
        subprocess.run(["tar", "-xf", "-"], cwd=old, input=archive, check=True)
        helper = old / package / "baseline_test.go"
        helper.write_text((root / package / "testdata/baseline.go").read_text())
        binary = old / "baseline"
        subprocess.run(
            ["go", "test", "-c", "-o", binary, "./" + package], cwd=old, check=True
        )
        subprocess.run(
            ["go", "test", "-count=1", "-v", "-run", "^TestAWGUpgrade$", "./" + package],
            cwd=root, env=dict(os.environ, VB_AWG_BASE=str(binary)), check=True
        )


if __name__ == "__main__":
    main()
