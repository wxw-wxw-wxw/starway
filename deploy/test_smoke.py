import io
import json
import struct
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
import zlib

import smoke


def frame(event, **payload):
    return ("event: " + event + "\ndata: " + json.dumps(payload) + "\n\n").encode()


class SmokeProbeTests(unittest.TestCase):
    def test_existing_run_journal_blocks_another_paid_workflow_before_writes(self):
        with tempfile.TemporaryDirectory() as directory:
            local = Path(directory)
            (local / "smoke-run.json").write_text('{"state":"verified"}', encoding="utf-8")
            with patch.object(smoke.stack, "LOCAL", local), patch.object(smoke.stack, "require_configuration"), \
                    patch.object(smoke.stack, "check_health", return_value=True), \
                    patch.object(smoke.urllib.request, "build_opener") as open_request:
                with self.assertRaisesRegex(smoke.SmokeFailure, "PREVIOUS_SMOKE_RUN"):
                    smoke.main(["--paid"])
                open_request.assert_not_called()

    def test_complete_real_shape_and_exact_known_identity(self):
        data = frame("started", run_id="run-a", request_id="request-a")
        data += frame("delta", run_id="run-a", request_id="request-a", content="2")
        data += frame("completed", run_id="run-a", request_id="request-a")
        counts, answer = smoke.consume_sse(io.BytesIO(data), "run-a", "request-a")
        self.assertEqual(answer, "2")
        self.assertEqual(counts["completed"], 1)

    def test_wrong_first_identity_rejected(self):
        with self.assertRaisesRegex(smoke.SmokeFailure, "WRONG_RUN"):
            smoke.consume_sse(io.BytesIO(frame("started", run_id="run-b")), "run-a", "request-a")

    def test_terminal_followed_by_error_or_duplicate_rejected(self):
        for second in ("error", "completed"):
            with self.subTest(second=second), self.assertRaisesRegex(smoke.SmokeFailure, "EVENT_AFTER_TERMINAL"):
                smoke.consume_sse(io.BytesIO(frame("completed", content="2") + frame(second)), "run-a", "request-a")

    def test_truncated_tail_and_missing_terminal_rejected(self):
        for content in (frame("delta", content="2"), frame("completed", content="2") + b"data: {\"x\":"):
            with self.subTest(content_length=len(content)), self.assertRaises(smoke.SmokeFailure):
                smoke.consume_sse(io.BytesIO(content), "run-a", "request-a")

    def test_error_never_counts_as_success(self):
        with self.assertRaisesRegex(smoke.SmokeFailure, "SSE_ERROR"):
            smoke.consume_sse(io.BytesIO(frame("error", code="agent_runtime_failed")), "run-a", "request-a")

    def test_generated_png_has_valid_chunk_checksums(self):
        data = smoke.tiny_png()
        self.assertTrue(data.startswith(b"\x89PNG\r\n\x1a\n"))
        offset = 8
        kinds = []
        while offset < len(data):
            length = struct.unpack("!I", data[offset:offset + 4])[0]
            kind_and_body = data[offset + 4:offset + 8 + length]
            crc = struct.unpack("!I", data[offset + 8 + length:offset + 12 + length])[0]
            self.assertEqual(zlib.crc32(kind_and_body), crc)
            kinds.append(kind_and_body[:4])
            offset += 12 + length
        self.assertEqual(kinds, [b"IHDR", b"IDAT", b"IEND"])


if __name__ == "__main__":
    unittest.main()
