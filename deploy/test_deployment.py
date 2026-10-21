"""Offline deployment tests: no Docker daemon, real keys, network, or model cost.

Run: python -m unittest discover -s deploy -p test_deployment.py -v
Optional YAML/schema validation is run separately; these use only the stdlib.
"""
import contextlib
import importlib.util
import ast
import io
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import stack

ROOT = Path(__file__).resolve().parent.parent
MODEL = {"AGENT_RUNTIME_MODEL_API_KEY": "SYNTHETIC-deploy-key-$literal'quote\""}


def parse_env(value):
    return dict(line.split("=", 1) for line in value.splitlines())


class ConfigurationTests(unittest.TestCase):
    def test_paid_runtime_is_default_but_dual_path_not_bypassed(self):
        files = stack.make_configuration(MODEL)
        backend, runtime = (parse_env(files[name]) for name in ("backend.env", "runtime.env"))
        self.assertEqual(runtime["AGENT_RUNTIME_MODEL_API_KEY"], MODEL["AGENT_RUNTIME_MODEL_API_KEY"])
        self.assertEqual(backend["AGENT_RUNTIME_BASE_URL"], "http://127.0.0.1:8001")
        self.assertEqual(runtime["AGENT_DUAL_PATH_ENABLED"], "false")
        self.assertEqual(backend["AGENT_MAIN_DUAL_PATH_TEST_USER_IDS"], "")
        self.assertEqual(backend["AGENT_RUNTIME_SHARED_SECRET"], runtime["AGENT_RUNTIME_SHARED_SECRET"])

    def test_credentials_are_scoped_not_admin_or_model_everywhere(self):
        files = stack.make_configuration(MODEL)
        backend, runtime, migrate = (parse_env(files[name]) for name in ("backend.env", "runtime.env", "migrate.env"))
        self.assertIn("starway_app:", backend["DATABASE_URL"])
        self.assertIn("starway_reader:", runtime["AGENT_RUNTIME_DATABASE_URL"])
        self.assertIn("postgres:", migrate["GOOSE_DBSTRING"])
        self.assertNotIn("AGENT_RUNTIME_MODEL_API_KEY", backend)
        self.assertNotIn("MINIO_ROOT_PASSWORD", backend)
        self.assertNotEqual(backend["REDIS_URL"], runtime["AGENT_RUNTIME_REDIS_URL"])
        self.assertNotIn("DATABASE_URL", parse_env(files["minio.env"]))

    def test_redis_reader_acl_cannot_write_or_read_sessions(self):
        files = stack.make_configuration(MODEL)
        line = next(line for line in files["users.acl"].splitlines() if line.startswith("user starway_reader"))
        self.assertIn("~starway:g7:context:v2:*", line)
        self.assertNotIn("~*", line)
        self.assertNotIn("+@", line)
        self.assertNotIn("+set", line)
        self.assertNotIn("+eval", line)
        self.assertIn("+get", line)
        self.assertNotIn(parse_env(files["redis.env"])["REDIS_PASSWORD"], files["users.acl"])

    def test_config_publish_is_atomic_and_never_overwrites(self):
        with tempfile.TemporaryDirectory() as directory:
            target = Path(directory) / ".local"
            files = stack.make_configuration(MODEL)
            stack.write_configuration(files, target)
            before = {p.name: p.read_bytes() for p in target.iterdir()}
            with self.assertRaises(ValueError):
                stack.write_configuration(stack.make_configuration(MODEL), target)
            self.assertEqual(before, {p.name: p.read_bytes() for p in target.iterdir()})
            self.assertFalse(list(Path(directory).glob(".local-init-*")))
            self.assertEqual(len(before), 8)
            self.assertTrue(all(b"\r" not in value for value in before.values()))

    def test_failed_write_does_not_publish_partial_configuration(self):
        with tempfile.TemporaryDirectory() as directory:
            target = Path(directory) / ".local"
            with patch.object(Path, "open", side_effect=OSError("synthetic")):
                with self.assertRaises(OSError):
                    stack.write_configuration({"runtime.env": "x=y\n"}, target)
            self.assertFalse(target.exists())
            self.assertEqual(list(Path(directory).iterdir()), [])

    def test_injection_placeholder_and_unsafe_endpoint_rejected(self):
        for updates in (
            {"AGENT_RUNTIME_MODEL_API_KEY": ""},
            {"AGENT_RUNTIME_MODEL_API_KEY": "REPLACE_WITH_KEY"},
            {"AGENT_RUNTIME_MODEL_API_KEY": "x\nBAD=value"},
            {"AGENT_RUNTIME_MODEL_BASE_URL": "http://provider.invalid"},
            {"AGENT_RUNTIME_MODEL_BASE_URL": "https://name:pw@provider.invalid"},
            {"AGENT_RUNTIME_MODEL_BASE_URL": "https://provider.invalid?key=secret"},
            {"AGENT_RUNTIME_MAIN_MODEL": "model\nINJECT=true"},
            {"AGENT_RUNTIME_SIDE_MODEL": "bad model"},
            {"DASHSCOPE_API_KEY": "x\nINJECT=true"},
        ):
            with self.subTest(keys=list(updates)):
                with self.assertRaises(ValueError):
                    stack.make_configuration(MODEL | updates)

    def test_initialization_does_not_read_existing_env_or_call_models(self):
        with tempfile.TemporaryDirectory() as directory, patch.object(stack, "LOCAL", Path(directory) / ".local"), \
                patch.dict(os.environ, MODEL | {"AGENT_RUNTIME_MAIN_MODEL": "chosen-model"}, clear=True), \
                patch.object(stack.subprocess, "run") as run, patch.object(stack.urllib.request, "urlopen") as request:
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                self.assertEqual(stack.main(["init"]), 0)
            run.assert_not_called()
            request.assert_not_called()
            self.assertNotIn(MODEL["AGENT_RUNTIME_MODEL_API_KEY"], output.getvalue())
            self.assertIn("chosen-model", (stack.LOCAL / "runtime.env").read_text())


class StartupTests(unittest.TestCase):
    def test_compose_environment_cannot_silently_switch_project(self):
        with patch.dict(os.environ, {"COMPOSE_FILE": "other.yaml", "COMPOSE_PROJECT_NAME": "other"}), \
                patch.object(stack, "docker_command", return_value=["docker", "compose"]), \
                patch.object(stack.subprocess, "run", return_value=subprocess.CompletedProcess([], 0)) as run:
            stack.compose(["ps"])
        environment = run.call_args.kwargs["env"]
        self.assertNotIn("COMPOSE_FILE", environment)
        self.assertNotIn("COMPOSE_PROJECT_NAME", environment)
        self.assertEqual(environment["COMPOSE_DISABLE_ENV_FILE"], "true")

    def test_down_never_deletes_volumes(self):
        with patch.object(stack, "require_configuration"), \
                patch.object(stack, "compose", return_value=subprocess.CompletedProcess([], 0)) as command:
            self.assertEqual(stack.main(["down"]), 0)
        command.assert_called_once_with(["down"])

    def test_windows_existing_proxy_is_scoped_to_subprocess(self):
        with patch.dict(os.environ, {}, clear=True), patch.object(stack.sys, "platform", "win32"), \
                patch.object(stack.urllib.request, "getproxies", return_value={"https": "http://127.0.0.1:6268"}), \
                patch.object(stack, "docker_command", return_value=["docker", "compose"]), \
                patch.object(stack.subprocess, "run", return_value=subprocess.CompletedProcess([], 0)) as run:
            stack.compose(["ps"])
            self.assertEqual(run.call_args.kwargs["env"]["HTTPS_PROXY"], "http://127.0.0.1:6268")
            self.assertNotIn("HTTPS_PROXY", os.environ)

    def test_windows_explicit_proxy_is_not_overwritten(self):
        with patch.dict(os.environ, {"HTTPS_PROXY": "http://explicit.invalid:3128"}, clear=True), \
                patch.object(stack.sys, "platform", "win32"), \
                patch.object(stack.urllib.request, "getproxies", return_value={"https": "http://127.0.0.1:6268"}), \
                patch.object(stack, "docker_command", return_value=["docker", "compose"]), \
                patch.object(stack.subprocess, "run", return_value=subprocess.CompletedProcess([], 0)) as run:
            stack.compose(["ps"])
            self.assertEqual(run.call_args.kwargs["env"]["HTTPS_PROXY"], "http://explicit.invalid:3128")

    def test_docker_credential_helper_path_is_scoped_to_child(self):
        executable = str((ROOT / "synthetic-docker-bin" / "docker.exe").resolve())
        with patch.dict(os.environ, {"PATH": "original-path"}, clear=True), \
                patch.object(stack, "docker_command", return_value=[executable, "compose"]), \
                patch.object(stack.urllib.request, "getproxies", return_value={}), \
                patch.object(stack.subprocess, "run", return_value=subprocess.CompletedProcess([], 0)) as run:
            stack.compose(["ps"])
            self.assertEqual(run.call_args.kwargs["env"]["PATH"], str(Path(executable).parent) + os.pathsep + "original-path")
            self.assertEqual(os.environ["PATH"], "original-path")

    def test_degraded_200_is_not_ready(self):
        value = {"status": "degraded", "dependencies": {name: "available" for name in
                 ("database", "object_storage", "redis", "agent_runtime")}}
        value["dependencies"]["redis"] = "unavailable"
        response = io.BytesIO(json.dumps(value).encode())
        with patch.object(stack.urllib.request, "build_opener") as opener, patch.object(stack, "compose") as command:
            opener.return_value.open.return_value = response
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertFalse(stack.check_health(timeout=0))
            command.assert_not_called()

    def test_all_dependencies_and_runtime_health_required(self):
        value = {"status": "ok", "dependencies": {name: "available" for name in
                 ("database", "object_storage", "redis", "agent_runtime")}}
        for code in (0, 1):
            with self.subTest(runtime_exit=code), \
                    patch.object(stack.urllib.request, "build_opener") as opener, \
                    patch.object(stack, "compose", return_value=subprocess.CompletedProcess([], code)):
                opener.return_value.open.return_value = io.BytesIO(json.dumps(value).encode())
                with contextlib.redirect_stdout(io.StringIO()):
                    self.assertEqual(stack.check_health(timeout=0), code == 0)

    def test_occupied_port_rejected_without_killing_anything(self):
        with patch.object(stack.socket, "socket") as sock:
            sock.return_value.__enter__.return_value.connect_ex.return_value = 0
            with self.assertRaisesRegex(ValueError, "occupied"):
                stack.preflight_ports()

    def test_docker_missing_fails_before_any_start(self):
        with patch.object(stack.shutil, "which", return_value=None), patch.object(Path, "is_file", return_value=False):
            with self.assertRaisesRegex(ValueError, "Docker is not installed"):
                stack.docker_command()

    def test_compose_version_guard(self):
        for version, accepted in (("2.29.9", False), ("v2.30.0", True), ("2.40.1", True), ("invalid", False)):
            with self.subTest(version=version), patch.object(stack.shutil, "which", return_value="docker"), \
                    patch.object(stack.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, version)):
                if accepted:
                    self.assertIn("compose", stack.docker_command())
                else:
                    with self.assertRaises(ValueError):
                        stack.docker_command()


class ArtifactTests(unittest.TestCase):
    def test_proxy_has_no_buffering_no_write_retry_and_no_internal_route(self):
        config = (ROOT / "deploy/nginx.conf").read_text()
        for required in ("proxy_buffering off;", "proxy_next_upstream off;", "proxy_read_timeout 650s;",
                         "proxy_set_header Origin $http_origin;", "location /internal/ { return 404; }", "access_log off;"):
            self.assertIn(required, config)

    def test_reader_has_no_write_grants_and_no_public_create(self):
        sql = (ROOT / "deploy/postgres-init.sh").read_text()
        self.assertIn("default_transaction_read_only = on", sql)
        self.assertIn("REVOKE CREATE ON SCHEMA public FROM PUBLIC", sql)
        self.assertNotIn("GRANT ALL", sql)
        grants = (ROOT / "deploy/runtime-grants.sql").read_text()
        self.assertIn("REVOKE ALL ON ALL TABLES", grants)
        self.assertIn("GRANT SELECT (id, status) ON TABLE users", grants)
        self.assertNotIn("auth_sessions", grants)
        self.assertNotIn("password_hash", grants)
        self.assertNotIn("GRANT SELECT ON ALL TABLES", grants)

    def test_build_context_excludes_secrets_native_state_and_archives(self):
        ignore = (ROOT / ".dockerignore").read_text().splitlines()
        for required in ("**/.env*", "**/.local/**", "**/.venv/**", "**/logs/**", "**/*.rar", "**/.git/**"):
            self.assertIn(required, ignore)
        for file in (ROOT / "deploy").glob("*.Dockerfile"):
            content = file.read_text()
            self.assertNotIn("ARG AGENT_RUNTIME_MODEL_API_KEY", content)
            self.assertNotIn("COPY . .", content)
            self.assertNotIn(":latest", content.replace("minio:latest", "moving-tag-comment"))

    def test_bucket_is_private_and_app_policy_is_bucket_scoped(self):
        policy = json.loads((ROOT / "deploy/bucket-policy.json").read_text())
        for statement in policy["Statement"]:
            self.assertTrue(all(value.startswith("arn:aws:s3:::starway-local") for value in statement["Resource"]))
            self.assertNotIn("s3:*", statement["Action"])
        self.assertIn("mc anonymous set none", (ROOT / "deploy/storage-init.sh").read_text())

    def test_changed_deployment_sources_are_lf(self):
        for file in [ROOT / "compose.yaml", ROOT / ".dockerignore", *(ROOT / "deploy").glob("*")]:
            if file.is_file():
                data = file.read_bytes()
                self.assertNotIn(b"\r", data, str(file))
                self.assertTrue(data.endswith(b"\n"), str(file))

    def test_runtime_probe_requires_authenticated_healthy_redis(self):
        spec = importlib.util.spec_from_file_location("runtime_health", ROOT / "deploy/runtime-health.py")
        probe = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(probe)
        for redis, expected in (("available", 0), ("disabled", 1), ("unavailable", 1)):
            with self.subTest(redis=redis), patch.dict(os.environ, {"AGENT_RUNTIME_SHARED_SECRET": "synthetic"}), \
                    patch.object(probe.urllib.request, "build_opener") as opener:
                dependencies = {name: "available" for name in ("database", "model", "workflow", "review")}
                dependencies["redis"] = redis
                request = opener.return_value.open
                request.return_value = io.BytesIO(json.dumps({"status": "ok", "dependencies": dependencies}).encode())
                self.assertEqual(probe.main(), expected)
                self.assertEqual(request.call_args.args[0].get_header("X-starway-internal-token"), "synthetic")

    def test_enabled_dual_path_requires_actual_readiness(self):
        spec = importlib.util.spec_from_file_location("runtime_health", ROOT / "deploy/runtime-health.py")
        probe = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(probe)
        for enabled, status, expected in (("false", "disabled", 0), ("true", "available", 0), ("true", "disabled", 1), ("true", "unavailable", 1), ("true", None, 1)):
            with self.subTest(enabled=enabled, status=status), patch.dict(os.environ, {"AGENT_RUNTIME_SHARED_SECRET": "synthetic", "AGENT_DUAL_PATH_ENABLED": enabled}), patch.object(probe.urllib.request, "build_opener") as opener:
                value = {"status": "ok", "dependencies": {name: "available" for name in ("database", "model", "workflow", "redis", "review")}}
                if status is not None:
                    value["dual_path"] = {"status": status}
                opener.return_value.open.return_value = io.BytesIO(json.dumps(value).encode())
                self.assertEqual(probe.main(), expected)


class AnswerDiagnosticsDeploymentTests(unittest.TestCase):
    def test_runtime_named_volume_and_non_root_log_directory(self):
        compose = (ROOT / "compose.yaml").read_text(encoding="utf-8")
        runtime = compose.split("  runtime:\n", 1)[1].split("\nvolumes:", 1)[0]
        self.assertIn("runtime-logs:/app/logs", runtime)
        self.assertIn("runtime-logs:", compose.split("\nvolumes:\n", 1)[1])
        dockerfile = (ROOT / "deploy/runtime.Dockerfile").read_text(encoding="utf-8")
        self.assertIn("chown 10001:10001 /app/logs", dockerfile)
        self.assertIn("chmod 0750 /app/logs", dockerfile)
        self.assertIn("USER 10001:10001", dockerfile)
        self.assertNotIn("chmod 777", dockerfile)

    def test_diagnostics_are_not_in_docker_build_context(self):
        dockerignore = (ROOT / ".dockerignore").read_text(encoding="utf-8")
        self.assertIn("**/logs/**", dockerignore)

    def test_new_runtime_log_sink_real_rotation_is_current_plus_seven_archives(self):
        from loguru import logger
        import tempfile
        diagnostics = (ROOT / "starway-agent/services/answer_diagnostics.py").read_text(encoding="utf-8")
        self.assertIn('"answer_diagnostic.jsonl"', diagnostics)
        self.assertIn("maxBytes=MAX_DIAGNOSTIC_FILE_BYTES", diagnostics)
        self.assertIn("backupCount=DIAGNOSTIC_ARCHIVES", diagnostics)
        with tempfile.TemporaryDirectory() as directory:
            old_file = Path(directory) / "app_2026-10-01.log"
            old_file.write_text("historical log", encoding="utf-8")
            sink_id = logger.add(
                str(Path(directory) / "runtime_app_test.log"),
                rotation=128, retention=7, format="{message}",
                filter=lambda record: record["extra"].get("retention_test") is True,
                diagnose=False, backtrace=False,
            )
            try:
                for index in range(40):
                    logger.bind(retention_test=True).info(f"synthetic-{index}-" + "x" * 96)
            finally:
                logger.remove(sink_id)
            managed = list(Path(directory).glob("runtime_app_test*"))
            self.assertLessEqual(len(managed), 8)  # current + at most seven archives
            self.assertTrue(any(path.name == "runtime_app_test.log" for path in managed))
            self.assertTrue(all(path.stat().st_size <= 256 for path in managed))
            self.assertEqual(old_file.read_text(encoding="utf-8"), "historical log")
        logger_source = (ROOT / "starway-agent/core/logger.py").read_text(encoding="utf-8")
        tree = ast.parse(logger_source)
        registered_sink_strings = [
            node.value for call in ast.walk(tree)
            if isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute)
            and isinstance(call.func.value, ast.Name) and call.func.value.id == "logger"
            and call.func.attr == "add"
            for node in ast.walk(call) if isinstance(node, ast.Constant) and isinstance(node.value, str)
        ]
        self.assertFalse(any(value.startswith("app_") for value in registered_sink_strings))


if __name__ == "__main__":
    unittest.main()
