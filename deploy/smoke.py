"""Opt-in public-API smoke check against the dedicated local Docker stack.

--paid creates one synthetic student/conversation, uploads a tiny image, and starts
one real main workflow (which may make multiple billable physical model calls).
No request is retried automatically. Credentials live only in deploy/.local.
"""
import argparse
from collections import Counter
import http.cookiejar
import json
import secrets
import struct
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
import zlib

import stack

ORIGIN = "http://localhost:8088"


class SmokeFailure(Exception):
    pass


def require(condition, label):
    if not condition:
        raise SmokeFailure(label)


def tiny_png():
    def chunk(kind, value):
        return struct.pack("!I", len(value)) + kind + value + struct.pack("!I", zlib.crc32(kind + value))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack("!IIBBBBB", 1, 1, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(b"\x00\xff\x00\x00")) + chunk(b"IEND", b""))


def consume_sse(response, run_id, request_id):
    counts = Counter()
    event, data, deltas, terminal = "", [], [], None
    total = 0
    deadline = time.monotonic() + 180
    for line in iter(lambda: response.readline(524289), b""):
        total += len(line)
        require(time.monotonic() <= deadline and total <= 4 * 1024 * 1024, "SSE_BOUND_EXCEEDED")
        require(len(line) <= 524288, "SSE_LINE_TOO_LARGE")
        text = line.decode("utf-8").rstrip("\r\n")
        if not text:
            if not data:
                event = ""
                continue
            require(terminal is None, "EVENT_AFTER_TERMINAL")
            payload = json.loads("\n".join(data))
            require(isinstance(payload, dict), "SSE_INVALID_PAYLOAD")
            require(payload.get("run_id", run_id) == run_id, "SSE_WRONG_RUN")
            require(payload.get("request_id", request_id) == request_id, "SSE_WRONG_REQUEST")
            counts[event] += 1
            require(event != "error", "SSE_ERROR")
            if event == "delta":
                require(isinstance(payload.get("content"), str), "INVALID_DELTA")
                deltas.append(payload["content"])
            if event == "completed":
                terminal = payload
            event, data = "", []
        elif text.startswith("event:"):
            event = text[6:].strip()
        elif text.startswith("data:"):
            data.append(text[5:].lstrip(" "))
        elif text.startswith(":"):
            continue
        else:
            raise SmokeFailure("MALFORMED_SSE")
    require(not data and not event, "TRUNCATED_SSE")
    require(terminal is not None and counts["completed"] == 1, "MISSING_COMPLETED")
    answer = terminal.get("content") or "".join(deltas)
    require(bool(answer.strip()), "EMPTY_SSE_ANSWER")
    return dict(counts), answer


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--paid", action="store_true", help="Explicitly allow synthetic writes and one real workflow.")
    args = parser.parse_args(argv)
    if not args.paid:
        return 0 if stack.check_health(timeout=5) else 1
    stack.require_configuration()
    if not stack.check_health(timeout=5):
        return 1
    run_journal = stack.LOCAL / "smoke-run.json"
    require(not run_journal.exists(), "PREVIOUS_SMOKE_RUN_REQUIRES_EXPLICIT_REVIEW")
    jar = http.cookiejar.CookieJar()
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(jar))
    token = None
    results = []

    def call(method, path, body=None, expected=200, raw=False, content_type=None):
        headers = {"Origin": ORIGIN}
        if token:
            headers["Authorization"] = "Bearer " + token
        if raw:
            encoded = body
            headers["Content-Type"] = content_type
        elif body is not None:
            encoded = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        else:
            encoded = None
        if path == "/api/v1/auth/logout":
            csrf = next((cookie.value for cookie in jar if cookie.name == "starway_csrf"), None)
            require(bool(csrf), "CSRF_COOKIE_MISSING")
            headers["X-Starway-CSRF"] = csrf
        request = urllib.request.Request(ORIGIN + path, data=encoded, headers=headers, method=method)
        with opener.open(request, timeout=30) as response:
            require(response.status == expected, "UNEXPECTED_HTTP_STATUS")
            value = response.read(1024 * 1024 + 1)
            require(len(value) <= 1024 * 1024, "HTTP_BODY_TOO_LARGE")
            return json.loads(value) if value else None

    account_file = stack.LOCAL / "smoke-account.json"
    if account_file.exists():
        account = json.loads(account_file.read_text(encoding="utf-8"))
    else:
        account = {"username": "docker_probe_" + uuid.uuid4().hex[:12], "password": secrets.token_urlsafe(32)}
        # Save before the first write: an interrupted response must not cause a new
        # account to be silently created on the next manual run.
        with account_file.open("x", encoding="utf-8") as handle:
            json.dump(account, handle)
        account_file.chmod(0o600)
        user = call("POST", "/api/v1/auth/register", account, expected=201)
        require(user["role"] == "student", "UNEXPECTED_ROLE")
        results.append("register_student")
    login = call("POST", "/api/v1/auth/login", account)
    token = login["access_token"]
    refresh_cookie = next((cookie for cookie in jar if cookie.name == "starway_refresh"), None)
    require(refresh_cookie is not None and refresh_cookie.has_nonstandard_attr("HttpOnly"), "REFRESH_NOT_HTTPONLY")
    user = call("GET", "/api/v1/me")
    require(user["username"] == account["username"], "WRONG_ACCOUNT")
    results.extend(["login_httponly_cookie", "authenticated_me"])

    image = tiny_png()
    boundary = "starway" + uuid.uuid4().hex
    body = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"request_id\"\r\n\r\n{uuid.uuid4()}\r\n"
            f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"docker-probe.png\"\r\n"
            "Content-Type: image/png\r\n\r\n").encode() + image + f"\r\n--{boundary}--\r\n".encode()
    upload = call("POST", "/api/v1/ai-images", body, expected=201, raw=True,
                  content_type="multipart/form-data; boundary=" + boundary)
    image_id = upload["image"]["id"]
    preview = call("GET", f"/api/v1/ai-images/{image_id}/preview")
    parsed = urllib.parse.urlsplit(preview["url"])
    require(parsed.scheme == "http" and parsed.hostname == "localhost" and parsed.port == 19000, "UNEXPECTED_IMAGE_ORIGIN")
    # Separate client: never forward the application Bearer/Cookie to object storage.
    image_opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    image_request = urllib.request.Request(preview["url"], headers={"Origin": ORIGIN})
    with image_opener.open(image_request, timeout=10) as response:
        require(response.read(len(image) + 1) == image, "PREVIEW_BYTES_MISMATCH")
        require(response.headers.get("Access-Control-Allow-Origin") == ORIGIN, "UNEXPECTED_CORS")
    results.extend(["upload_image", "signed_preview_exact_bytes"])

    conversation = call("POST", "/api/v1/conversations", {
        "title": "Docker deployment smoke", "subject": "math", "education_stage": "high",
    }, expected=201)
    request_id = str(uuid.uuid4())
    # Do not turn a lost response or a second manual execution into another paid
    # workflow. Persist the exact intent before admission; never auto-delete it.
    with run_journal.open("x", encoding="utf-8") as handle:
        json.dump({"user_id": user["id"], "conversation_id": conversation["id"],
                   "request_id": request_id, "image_id": image_id,
                   "state": "admission_about_to_start"}, handle)
    run_journal.chmod(0o600)
    turn = call("POST", f"/api/v1/conversations/{conversation['id']}/messages", {
        "request_id": request_id, "content": "1+1等于几？请尽量简短回答。", "memory_search_mode": "off",
    }, expected=202)
    run_id = turn["run"]["id"]
    stream_request = urllib.request.Request(ORIGIN + f"/api/v1/agent-runs/{request_id}/stream",
        data=b"", method="POST", headers={"Origin": ORIGIN, "Authorization": "Bearer " + token})
    with opener.open(stream_request, timeout=30) as response:
        require(response.headers.get_content_type() == "text/event-stream", "WRONG_STREAM_TYPE")
        events, answer = consume_sse(response, run_id, request_id)
    authoritative = call("GET", f"/api/v1/agent-runs/{request_id}")
    require(authoritative["run"]["id"] == run_id and authoritative["run"]["status"] == "completed", "RUN_NOT_COMPLETED")
    require(authoritative["assistant_message"]["status"] == "completed", "MESSAGE_NOT_AUTHORITATIVE")
    require(authoritative["assistant_message"]["content"].strip() == answer.strip(), "PERSISTED_ANSWER_MISMATCH")
    results.extend(["real_workflow_sse_completed", "authoritative_answer_matches"])
    call("POST", "/api/v1/auth/logout", expected=204)
    results.append("logout")
    report = {"checks": results, "events": events, "user_id": user["id"],
              "conversation_id": conversation["id"], "request_id": request_id, "run_id": run_id,
              "image_id": image_id, "real_model_workflows_started": 1,
              "physical_model_call_count": "not measured by this public-API probe",
              "retained_synthetic_data": True}
    with run_journal.open("w", encoding="utf-8") as handle:
        json.dump({"state": "verified", **report}, handle)
    print(json.dumps(report, ensure_ascii=True))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except urllib.error.HTTPError as error:
        # Never echo server body, headers, signed URL or authorization data.
        print("SMOKE_FAILED_HTTP_STATUS=" + str(error.code))
        sys.exit(1)
    except SmokeFailure as error:
        print("SMOKE_FAILED=" + str(error))
        sys.exit(1)
    except Exception as error:
        print("SMOKE_FAILED_TYPE=" + type(error).__name__)
        sys.exit(1)
