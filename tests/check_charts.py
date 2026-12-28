"""Exercise chart defaults without a running cluster."""
import re
import shutil
import sys
import tempfile
import textwrap
import subprocess
from pathlib import Path


def helm(*args, expected=0):
    result = subprocess.run(["helm", *args], text=True, capture_output=True, timeout=60)
    if result.returncode != expected:
        raise RuntimeError(f"helm {args}: exit {result.returncode}: {result.stderr}")
    return result.stdout if not expected else result.stderr


for chart in ("xe-dmem-nri", "xe-vram-exporter"):
    path = str(Path("apps/infra") / chart)
    helm("lint", "--strict", path)
    cmd = ["template", "smoke", path]
    if helm(*cmd).strip():
        raise RuntimeError(f"{chart}: disabled chart rendered resources")
    cmd += ["--set", "enabled=true", "--set", "image.repository=registry.example.org/preview"]
    if chart == "xe-dmem-nri":
        if "node.hostname" not in helm(*cmd, expected=1):
            raise RuntimeError("NRI chart must require a target node")
        cmd += ["--set", "node.hostname=fixture-node"]
    if "image.digest" not in helm(*cmd, expected=1):
        raise RuntimeError(f"{chart}: missing image digest was not diagnosed")
    digest = "sha256:" + "a" * 64
    rendered = helm(*cmd, "--set-string", "image.digest=" + digest)
    if "kind: DaemonSet" not in rendered or "@" + digest not in rendered:
        raise RuntimeError(f"{chart}: missing workload or pinned image")
    print(f"{chart}: disabled, missing configuration and pinned render passed")
    source = {
        "xe-dmem-nri": "internal/plugin/metrics.go",
        "xe-vram-exporter": "internal/collector/collector.go",
    }[chart]
    metrics = (Path(path) / source).read_text(encoding="utf-8")
    rules = helm(*cmd, "--set-string", "image.digest=" + digest,
                 "--show-only", "templates/prometheusrule.yaml")
    referenced = set(re.findall(r"\bxe_[a-z0-9_]+\b", rules))
    defined = set(re.findall(r'"(xe_[a-z0-9_]+)"', metrics))
    if not referenced or referenced - defined:
        raise RuntimeError(f"{chart}: missing alert inputs or unknown metrics {sorted(referenced - defined)}")
    if "--alerts" in sys.argv:
        with tempfile.TemporaryDirectory() as output:
            target = Path(output) / (chart + ".rules.yaml")
            _, marker, groups = rules.partition("\nspec:\n")
            if not marker:
                raise RuntimeError(f"{chart}: missing rule spec")
            target.write_text(textwrap.dedent(groups), encoding="utf-8")
            subprocess.run(["promtool", "check", "rules", target.name],
                           cwd=output, check=True, timeout=60)
            if chart == "xe-vram-exporter":
                shutil.copy(Path(path) / "promtool/alerts_test.yaml", output)
                subprocess.run(["promtool", "test", "rules", "alerts_test.yaml"],
                               cwd=output, check=True, timeout=60)
