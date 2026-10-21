"""Local Docker deployment entrypoint (Python standard library only).

Never reads existing development .env files, prints secrets, destroys volumes, or
automatically sends a model request. The configured Runtime uses real paid SDKs.
"""
from __future__ import annotations

import argparse
import getpass
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parent.parent
LOCAL = ROOT / "deploy" / ".local"
SERVICES = ("web", "postgres", "redis", "minio", "storage-init", "migrate", "backend", "runtime")
SAFE_ENV_KEYS = {
    "AGENT_RUNTIME_MODEL_API_KEY", "AGENT_RUNTIME_MODEL_BASE_URL",
    "AGENT_RUNTIME_MAIN_MODEL", "AGENT_RUNTIME_SIDE_MODEL",
    "AGENT_RUNTIME_REVIEW_GENERATION_MODEL", "AGENT_RUNTIME_REVIEW_EVALUATION_MODEL",
    "AGENT_RUNTIME_VISION_MODEL", "DASHSCOPE_API_KEY",
}


def validate_model(key: str, base: str, model: str) -> None:
    if not key or len(key) > 8192 or any(c.isspace() or ord(c) < 32 for c in key):
        raise ValueError("A non-empty model API key without whitespace is required.")
    if key.startswith("REPLACE_") or key == "local-dev-placeholder":
        raise ValueError("A placeholder is not a real model API key.")
    parsed = urlsplit(base)
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username is not None
            or parsed.password is not None or parsed.query or parsed.fragment
            or any(c.isspace() for c in base)):
        raise ValueError("Model endpoint must be an HTTPS base URL without credentials/query/fragment.")
    try:
        port = parsed.port
    except ValueError:
        raise ValueError("Model endpoint port is invalid.") from None
    if port is not None and not 1 <= port <= 65535:
        raise ValueError("Model endpoint port is invalid.")
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}", model):
        raise ValueError("Model name is invalid.")


def env_text(values: dict[str, str]) -> str:
    # Compose env_file format: raw. Dollar signs/quotes remain literal.
    if any("\n" in v or "\r" in v or "\x00" in v for v in values.values()):
        raise ValueError("Multiline environment values are not supported.")
    return "".join(f"{k}={v}\n" for k, v in values.items())


def make_configuration(model_env: dict[str, str]) -> dict[str, str]:
    key = model_env["AGENT_RUNTIME_MODEL_API_KEY"]
    base = model_env.get("AGENT_RUNTIME_MODEL_BASE_URL", "https://api.deepseek.com")
    model = model_env.get("AGENT_RUNTIME_MAIN_MODEL", "deepseek-flash")
    validate_model(key, base, model)
    password = lambda: secrets.token_hex(32)
    admin, app, reader, redis_app, redis_reader, root_store, store, jwt, shared = (
        password() for _ in range(9)
    )
    db = lambda user, pw: f"postgresql://{user}:{pw}@postgres:5432/starway?sslmode=disable"
    backend = {
        "APP_PORT": "8080", "DATABASE_URL": db("starway_app", app),
        "REDIS_URL": f"redis://starway_app:{redis_app}@redis:6379/0",
        "JWT_SECRET": jwt, "AUTH_COOKIE_MODE": "local",
        "AUTH_PUBLIC_ORIGIN": "http://localhost:8088",
        "TRUSTED_PROXY_CIDRS": "127.0.0.1/32",
        "AGENT_RUNTIME_BASE_URL": "http://127.0.0.1:8001",
        "AGENT_RUNTIME_SHARED_SECRET": shared,
        "AGENT_DUAL_PATH_ENABLED": "false",
        "AGENT_MAIN_DUAL_PATH_TEST_USER_IDS": "",
        "OBJECT_STORAGE_ENDPOINT": "127.0.0.1:19000",
        "OBJECT_STORAGE_PUBLIC_ENDPOINT": "localhost:19000",
        "OBJECT_STORAGE_ACCESS_KEY": "starway_app",
        "OBJECT_STORAGE_SECRET_KEY": store, "OBJECT_STORAGE_BUCKET": "starway-local",
        "OBJECT_STORAGE_REGION": "us-east-1", "OBJECT_STORAGE_USE_SSL": "false",
        "OBJECT_STORAGE_PUBLIC_USE_SSL": "false",
    }
    runtime = {
        "AGENT_RUNTIME_DATABASE_URL": db("starway_reader", reader),
        "AGENT_RUNTIME_REDIS_URL": f"redis://starway_reader:{redis_reader}@redis:6379/0",
        "AGENT_RUNTIME_SHARED_SECRET": shared,
        "AGENT_RUNTIME_MODEL_API_KEY": key, "AGENT_RUNTIME_MODEL_BASE_URL": base,
        "AGENT_RUNTIME_MAIN_MODEL": model,
        "AGENT_RUNTIME_SIDE_MODEL": model,
        "AGENT_RUNTIME_REVIEW_GENERATION_MODEL": model,
        "AGENT_RUNTIME_REVIEW_EVALUATION_MODEL": model,
        "AGENT_RUNTIME_VISION_MODEL": model,
        "AGENT_RUNTIME_INTERNAL_API_BASE_URL": "http://127.0.0.1:8080",
        "AGENT_RUNTIME_VISION_ALLOWED_IMAGE_ORIGINS": "http://localhost:19000,http://127.0.0.1:19000",
        "AGENT_DUAL_PATH_ENABLED": "false", "AGENT_RUNTIME_RAG_ENABLED": "false",
    }
    for name in SAFE_ENV_KEYS:
        if name in model_env:
            runtime[name] = model_env[name]
    for name in ("AGENT_RUNTIME_SIDE_MODEL", "AGENT_RUNTIME_REVIEW_GENERATION_MODEL",
                 "AGENT_RUNTIME_REVIEW_EVALUATION_MODEL", "AGENT_RUNTIME_VISION_MODEL"):
        validate_model(key, base, runtime[name])
    if "DASHSCOPE_API_KEY" in model_env:
        backend["DASHSCOPE_API_KEY"] = model_env["DASHSCOPE_API_KEY"]
    digest = lambda value: hashlib.sha256(value.encode()).hexdigest()
    # Runtime cannot write Redis, read auth/limiter keys, or administer the server.
    acl = (
        "user default off\n"
        f"user starway_app on #{digest(redis_app)} ~* &* +@all -@admin -@dangerous +eval +evalsha +script|load\n"
        f"user starway_reader on #{digest(redis_reader)} ~starway:g7:context:v2:* "
        "+get +ping +select +hello +client|setinfo +client|setname\n"
    )
    return {
        "backend.env": env_text(backend), "runtime.env": env_text(runtime),
        "postgres.env": env_text({"POSTGRES_USER": "postgres", "POSTGRES_DB": "starway",
                                  "POSTGRES_PASSWORD": admin, "DB_APP_PASSWORD": app,
                                  "DB_READER_PASSWORD": reader}),
        "migrate.env": env_text({"GOOSE_DRIVER": "postgres", "GOOSE_DBSTRING": db("postgres", admin)}),
        "redis.env": env_text({"REDIS_PASSWORD": redis_app}), "users.acl": acl,
        "minio.env": env_text({"MINIO_ROOT_USER": "starway_root", "MINIO_ROOT_PASSWORD": root_store,
                               "MINIO_API_CORS_ALLOW_ORIGIN": "http://localhost:8088"}),
        "storage-init.env": env_text({"MINIO_ROOT_USER": "starway_root", "MINIO_ROOT_PASSWORD": root_store,
                                      "STORAGE_APP_USER": "starway_app", "STORAGE_APP_PASSWORD": store}),
    }


def write_configuration(files: dict[str, str], target: Path | None = None) -> None:
    target = LOCAL if target is None else target
    if target.exists():
        raise ValueError("Configuration already exists; refusing to rotate credentials or overwrite it.")
    # Publish the whole generation at once; interrupted init cannot leave half a stack.
    temporary = Path(tempfile.mkdtemp(prefix=".local-init-", dir=target.parent))
    try:
        temporary.chmod(0o700)
        for name, body in files.items():
            path = temporary / name
            with path.open("x", encoding="utf-8", newline="\n") as handle:
                handle.write(body)
            path.chmod(0o600)
        # The Redis image drops to its own uid. ACL contains hashes, not passwords.
        (temporary / "users.acl").chmod(0o644)
        temporary.rename(target)
    finally:
        if temporary.exists():
            shutil.rmtree(temporary)


def docker_command() -> list[str]:
    executable = shutil.which("docker")
    defaults = [Path("C:/Program Files/Docker/Docker/resources/bin/docker.exe")]
    if os.environ.get("LOCALAPPDATA"):
        defaults.append(Path(os.environ["LOCALAPPDATA"]) / "Programs/DockerDesktop/resources/bin/docker.exe")
    if not executable:
        executable = next((str(path) for path in defaults if path.is_file()), None)
    if not executable:
        raise ValueError("Docker is not installed/on PATH. Install/start Docker Desktop (Linux containers) first.")
    result = subprocess.run([executable, "compose", "version", "--short"], capture_output=True, text=True, timeout=15)
    match = re.search(r"(\d+)\.(\d+)", result.stdout)
    if result.returncode != 0 or not match or tuple(map(int, match.groups())) < (2, 30):
        raise ValueError("Docker Compose >= 2.30 is required (raw environment files).")
    return [executable, "compose", "--project-directory", str(ROOT), "--file", str(ROOT / "compose.yaml")]


def compose(args: list[str], *, capture: bool = False) -> subprocess.CompletedProcess:
    command = docker_command()
    # Do not inherit COMPOSE_FILE/PROJECT_NAME/profiles overrides or default .env.
    environment = {k: v for k, v in os.environ.items() if not k.startswith("COMPOSE_")}
    environment["COMPOSE_DISABLE_ENV_FILE"] = "true"
    # An already-open terminal may locate docker.exe via our per-user fallback
    # while still lacking its sibling credential helper on PATH. Scope this fix
    # to the child, and never add a relative/current directory to PATH.
    executable_path = Path(command[0])
    if executable_path.is_absolute():
        environment["PATH"] = str(executable_path.parent) + os.pathsep + environment.get("PATH", "")
    # Native BuildKit's auth helper does not always inherit Windows' system proxy.
    # Use the existing user's proxy for this subprocess only; never persist settings
    # or forward proxy credentials as Docker build arguments/container environment.
    if sys.platform == "win32":
        proxies = urllib.request.getproxies()
        for scheme in ("http", "https"):
            if proxies.get(scheme) and not any(
                environment.get(name) for name in (scheme.upper() + "_PROXY", scheme + "_proxy")
            ):
                environment[scheme.upper() + "_PROXY"] = proxies[scheme]
    return subprocess.run(command + args, cwd=ROOT, env=environment,
                          capture_output=capture, text=True, check=False)


def require_configuration() -> None:
    required = ("backend.env", "runtime.env", "postgres.env", "migrate.env",
                "minio.env", "storage-init.env", "redis.env", "users.acl")
    if not LOCAL.is_dir() or any(not (LOCAL / name).is_file() for name in required):
        raise ValueError("Run deploy/stack.py init first; configuration is missing/incomplete.")


def preflight_ports() -> None:
    # Check, never kill/rebind a user's native service. The startup bind is authoritative.
    for port in (8088, 19000):
        with socket.socket() as connection:
            if connection.connect_ex(("127.0.0.1", port)) == 0:
                raise ValueError(f"Local port {port} is occupied; do not stop an unowned process.")


def check_health(timeout: float = 120) -> bool:
    deadline = time.monotonic() + timeout
    while True:
        try:
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            with opener.open("http://127.0.0.1:8088/health", timeout=3) as response:
                value = json.load(response)
            dependencies = value.get("dependencies", {})
            healthy = value.get("status") == "ok" and all(
                dependencies.get(name) == "available"
                for name in ("database", "object_storage", "redis", "agent_runtime")
            )
            if healthy:
                # A core Go snapshot must not hide an unhealthy optional Runtime Redis.
                result = compose(["exec", "-T", "runtime", "python", "/opt/starway/runtime-health.py"], capture=True)
                if result.returncode == 0:
                    print("READY: database/object storage/Redis/Runtime available; http://localhost:8088")
                    print("Real model calls are enabled and billable; health probes made no model calls.")
                    return True
        except (OSError, ValueError, TimeoutError):
            pass
        if time.monotonic() >= deadline:
            print("NOT READY: one or more dependencies unavailable. No model smoke call was sent.")
            return False
        time.sleep(min(2, max(0, deadline - time.monotonic())))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("init", "up", "check", "status", "down", "logs"))
    parser.add_argument("--service", choices=SERVICES, help="Required for logs; output may contain private business data.")
    args = parser.parse_args(argv)
    try:
        if args.action == "init":
            if LOCAL.exists():
                raise ValueError("Configuration already exists; refusing overwrite.")
            values = {name: os.environ[name] for name in SAFE_ENV_KEYS if os.environ.get(name)}
            if "AGENT_RUNTIME_MODEL_API_KEY" not in values:
                values["AGENT_RUNTIME_MODEL_API_KEY"] = getpass.getpass("Real model API key (hidden): ")
            # Provider/name are deliberately explicit, not taken from unrelated .env.
            if "AGENT_RUNTIME_MAIN_MODEL" not in values:
                values["AGENT_RUNTIME_MAIN_MODEL"] = input("Model name [deepseek-flash]: ").strip() or "deepseek-flash"
            write_configuration(make_configuration(values))
            print("Created deploy/.local (private local credentials; never commit/share it).")
            print("Default: paid real model enabled; dual-path gated separately; independent fresh database.")
            return 0
        require_configuration()
        if args.action == "up":
            # Existing stack: do not mistake our own published ports for another process.
            existing = compose(["ps", "--quiet"], capture=True)
            if existing.returncode != 0:
                return existing.returncode
            if not existing.stdout.strip():
                preflight_ports()
            validation = compose(["config", "--quiet"], capture=True)
            if validation.returncode != 0:
                print("Compose configuration invalid; refusing startup (configuration output suppressed).")
                return 1
            result = compose(["up", "--build", "--detach", "--wait", "--wait-timeout", "240"])
            return result.returncode if result.returncode else (0 if check_health() else 1)
        if args.action == "check":
            return 0 if check_health(timeout=10) else 1
        if args.action == "status":
            return compose(["ps", "--all"]).returncode
        if args.action == "down":
            # No --volumes, prune, native-service shutdown, or credential rotation.
            return compose(["down"]).returncode
        if not args.service:
            parser.error("logs requires --service")
        return compose(["logs", "--tail", "100", args.service]).returncode
    except (ValueError, OSError, subprocess.TimeoutExpired):
        # Error text from parsers/processes may include secret material. Only our safe
        # validation messages are printable; external error details are never echoed.
        print("Deployment command failed. Check Docker availability/version, local configuration, and occupied ports.")
        return 1
    except KeyboardInterrupt:
        print("Interrupted; no data volumes or existing native services were deleted/stopped.")
        return 130


if __name__ == "__main__":
    sys.exit(main())
