"""Authenticated local health probe; never prints token/body/configuration."""
import json
import os
import sys
import urllib.request


def main():
    request = urllib.request.Request(
        "http://127.0.0.1:8001/internal/v1/health",
        headers={"X-Starway-Internal-Token": os.environ["AGENT_RUNTIME_SHARED_SECRET"]},
    )
    try:
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        with opener.open(request, timeout=3) as response:
            value = json.load(response)
        # HTTP 200 alone is not sufficient (Redis is an optional core dependency).
        available = value["status"] == "ok" and all(
            value["dependencies"].get(name) == "available"
            for name in ("database", "model", "workflow", "redis", "review")
        )
        if os.environ.get("AGENT_DUAL_PATH_ENABLED") == "true":
            available = available and value.get("dual_path", {}).get("status") == "available"
        return 0 if available else 1
    except Exception:
        return 1


if __name__ == "__main__":
    sys.exit(main())
