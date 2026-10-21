"""Formal entrypoint regression: run with the existing Runtime Python environment."""
import os
from pathlib import Path
import subprocess
import sys
import unittest

import stack


class FormalRuntimeImportTests(unittest.TestCase):
    def test_formal_entry_needs_no_legacy_env_or_database_or_network(self):
        runtime = dict(line.split("=", 1) for line in stack.make_configuration(
            {"AGENT_RUNTIME_MODEL_API_KEY": "SYNTHETIC-runtime-import-key"}
        )["runtime.env"].splitlines())
        environment = {key: value for key, value in os.environ.items()
                       if key in {"PATH", "SYSTEMROOT", "WINDIR", "TEMP", "TMP", "COMSPEC"}}
        environment.update(runtime)
        environment["PYTHONIOENCODING"] = "utf-8"
        environment["PYTHONDONTWRITEBYTECODE"] = "1"
        code = '''
import importlib.abc, socket, sys, dotenv
class ForbiddenLegacyDependency(importlib.abc.MetaPathFinder):
    def find_spec(self, fullname, path=None, target=None):
        if fullname in {"core.database", "services.ai_service"}:
            raise RuntimeError("legacy database/config imported")
def forbidden(*args, **kwargs):
    raise RuntimeError("import attempted dotenv or network access")
sys.meta_path.insert(0, ForbiddenLegacyDependency())
dotenv.load_dotenv = forbidden
socket.socket.connect = forbidden
socket.create_connection = forbidden
import runtime_main
assert runtime_main.app is not None
assert "core.database" not in sys.modules
assert "services.ai_service" not in sys.modules
print("FORMAL_RUNTIME_IMPORT_ISOLATION=PASS")
'''
        result = subprocess.run([sys.executable, "-c", code],
                                cwd=Path(__file__).resolve().parent.parent / "starway-agent",
                                env=environment, capture_output=True, text=True,
                                encoding="utf-8", timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FORMAL_RUNTIME_IMPORT_ISOLATION=PASS", result.stdout)


if __name__ == "__main__":
    unittest.main()
