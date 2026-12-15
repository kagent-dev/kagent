import os
import subprocess
import sys


def test_a2a_sdk_spans_are_off_when_kagent_core_loads_first():
    env = {key: value for key, value in os.environ.items() if not key.startswith("OTEL_")}
    code = "import kagent.core, a2a.utils.telemetry as t; print(t.otel_enabled)"
    result = subprocess.run([sys.executable, "-c", code], env=env, capture_output=True, text=True, check=True)

    assert result.stdout.strip().splitlines()[-1] == "False"


def test_kagent_core_imports_without_fastapi():
    # kagent-core does not depend on fastapi; BYO runtimes install it without one.
    env = {key: value for key, value in os.environ.items() if not key.startswith("OTEL_")}
    code = "import sys; sys.modules['fastapi'] = None; import kagent.core, kagent.core.telemetry"
    result = subprocess.run([sys.executable, "-c", code], env=env, capture_output=True, text=True)

    assert result.returncode == 0, result.stderr
