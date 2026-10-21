"""Offline checks for public templates; never read .env or connect to a service."""
from pathlib import Path
import re
import sys
import unittest


ROOT = Path(__file__).resolve().parent.parent


def text(path):
    return (ROOT / path).read_text(encoding="utf-8-sig")


def active_values(path):
    entries = re.findall(r"^([A-Z][A-Z0-9_]*)=(.*)$", text(path), re.M)
    return [(key, value.strip()) for key, value in entries]


class ConfigurationExamplesTests(unittest.TestCase):
    def test_literal_config_keys_are_documented(self):
        for source, template in (
            ("starway-backend/internal/config/config.go", "starway-backend/.env.example"),
            ("starway-agent/core/runtime_config.py", "starway-agent/.env.example"),
        ):
            with self.subTest(source=source):
                keys = set(re.findall(r'''["']([A-Z][A-Z0-9_]{2,})["']''', text(source)))
                documented = set(re.findall(r"^\s*#?\s*([A-Z][A-Z0-9_]*)\s*=", text(template), re.M))
                self.assertFalse(keys - documented, sorted(keys - documented))

    def test_no_duplicate_active_keys(self):
        for path in ("starway-backend/.env.example", "starway-backend/.env.test.example",
                     "starway-agent/.env.example", "starway-agent/.env.test.example",
                     "starway-web/.env.example"):
            with self.subTest(path=path):
                keys = [key for key, _ in active_values(path)]
                self.assertEqual(len(keys), len(set(keys)))

    def test_runtime_template_parses_without_loading_real_environment(self):
        sys.path.insert(0, str(ROOT / "starway-agent"))
        try:
            from core.runtime_config import (
                AgentRuntimeSettings, AgentRuntimeDatabaseSettings, AgentRuntimeMemorySettings,
            )
            values = dict(active_values("starway-agent/.env.example"))
            settings = AgentRuntimeSettings.from_environment(values)
            self.assertIsNone(settings.internal_api_base_url)
            self.assertFalse(settings.internal_api_base_url_invalid)
            self.assertNotIn("DASHSCOPE_API_KEY", values)
            self.assertEqual(values["AGENT_DUAL_PATH_ENABLED"], "false")
            AgentRuntimeDatabaseSettings.from_environment(values)
            AgentRuntimeMemorySettings.from_environment(values)
        finally:
            sys.path.pop(0)

    def test_all_three_go_python_selectors_are_documented(self):
        values = dict(active_values("starway-backend/.env.test.example"))
        self.assertEqual(values["TEST_PYTHON_EXECUTABLE"], values["AGENT_RUNTIME_TEST_PYTHON"])
        self.assertEqual(values["TEST_PYTHON_EXECUTABLE"], values["TASK14_PYTHON"])

    def test_optional_python_integrations_are_opt_in(self):
        self.assertEqual(active_values("starway-agent/.env.test.example"), [])
        self.assertEqual(dict(active_values("starway-web/.env.example")), {"VITE_API_BASE": ""})

    def test_requirements_have_unique_pins_and_runtime_httpx(self):
        lines = [line.strip() for line in text("starway-agent/requirements.txt").splitlines()
                 if line.strip() and not line.lstrip().startswith("#")]
        names = [line.split("==")[0].split("[")[0].lower().replace("_", "-") for line in lines]
        self.assertEqual(len(names), len(set(names)))
        self.assertTrue(all("==" in line for line in lines))
        self.assertIn("httpx==0.28.1", lines)


if __name__ == "__main__":
    unittest.main()
