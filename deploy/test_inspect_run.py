"""Offline tests for the bounded, read-only Runtime log query."""

import importlib.util
import ast
import contextlib
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch


PATH = Path(__file__).with_name("inspect_run.py")
SPEC = importlib.util.spec_from_file_location("inspect_run", PATH)
inspect_run = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(inspect_run)
ROOT = Path(__file__).resolve().parents[1]


class InspectRunTests(unittest.TestCase):
    def test_calculation_failure_roundtrip_and_strict_bounds(self):
        source_text=(ROOT/'starway-agent/agent/calculation_contract.py').read_text(encoding='utf-8')
        tree=ast.parse(source_text)
        producer=next(ast.literal_eval(node.value) for node in tree.body
            if isinstance(node,ast.AnnAssign) and isinstance(node.target,ast.Name) and node.target.id=='CALCULATION_FAILURE_MESSAGES')
        self.assertEqual(inspect_run._CALCULATION_CODES,set(producer))
        event={'schema_version':1,'timestamp':'2026-10-22T00:00:00Z',
            'request_id':'10000000-0000-4000-8000-000000000001','run_id':'20000000-0000-4000-8000-000000000002',
            'seq':1,'elapsed_ms':0,'event':'calculation_failure','role':'checker','sequence':2,'replayed':False,
            'items':[{'index':1,'operation':'simplify','reason':'scope_unproven'}]}
        variants=[event]
        for bad in (True,0,17):
            row=json.loads(json.dumps(event));row['items'][0]['index']=bad;variants.append(row)
        for bad in ('PRIVATE_REASON',True):
            row=json.loads(json.dumps(event));row['items'][0]['reason']=bad;variants.append(row)
        row=json.loads(json.dumps(event));row['items'][0]['expression']='PRIVATE_EXPRESSION';variants.append(row)
        row=json.loads(json.dumps(event));row['items']*=17;variants.append(row)
        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            target=Path(directory)/'answer_diagnostic.jsonl'
            source=inspect_run._CONTAINER_READER.replace('Path("/app/logs")',f'Path({directory!r})')
            for index,row in enumerate(variants):
                target.write_text(json.dumps(row)+'\n',encoding='utf-8')
                out=io.StringIO()
                with patch('sys.argv',['-c','--run-id',event['run_id']]),contextlib.redirect_stdout(out):
                    exec(compile(source,'container-reader','exec'),{})
                container=json.loads(out.getvalue())
                safe=inspect_run._safe_result(container)
                self.assertEqual(safe['matches'],1 if index==0 else 0)
                direct=inspect_run._safe_result({'scan_status':'complete_scan','bad_lines':0,'records':[row]})
                self.assertEqual(direct['matches'],1 if index==0 else 0)
                self.assertNotIn('PRIVATE_',out.getvalue())
                if index==0:self.assertEqual(safe['records'][0]['items'],event['items'])

    def test_validation_codes_match_the_producer_single_closed_vocabulary(self):
        source = (ROOT / 'starway-agent/agent/dual_path/model_client.py').read_text(encoding='utf-8')
        tree = ast.parse(source)
        producer = next(ast.literal_eval(node.value) for node in tree.body
            if isinstance(node, ast.Assign) and any(isinstance(t, ast.Name) and t.id == 'STRUCTURED_VALIDATION_ERROR_MESSAGES' for t in node.targets))
        self.assertEqual(inspect_run._VALIDATION_CODES, set(producer))

    def test_validation_reasons_survive_both_projections_and_untrusted_values_fail_closed(self):
        attempt = {'role':'checker','attempt_kind':'format_repair','outcome':'completed',
            'finish_label':'stop','failure_code':None,'duration_ms':1,'charged_tokens':0,
            'charge_source':'provider_total','is_estimated':False,
            'validation_errors':['checker_revision_missing_issues']}
        event = {'schema_version':1,'timestamp':'2026-10-22T00:00:00Z',
            'request_id':'10000000-0000-4000-8000-000000000001',
            'run_id':'20000000-0000-4000-8000-000000000002','seq':1,'elapsed_ms':0,
            'event':'dual_path_failure','failure_kind':'model_client_error','failure_code':'model_output_invalid',
            'last_observed_role':'checker','last_observed_stage':'checking','last_observed_status':'failed',
            'last_model_role':'checker','last_model_stage':'checking','last_model_status':'failed',
            'records_scope':'failed_operation','attempt_records_available':True,'attempt_records_count':1,
            'attempts':[attempt],'attempts_truncated':False,'truncated':False}
        payload = {'scan_status':'complete_scan','bad_lines':0,'records':[event]}
        projected = inspect_run._safe_result(payload)
        self.assertEqual(projected['matches'],1)
        self.assertEqual(projected['records'][0]['attempts'][0]['validation_errors'],['checker_revision_missing_issues'])
        invalid_values = [None, True, 'invalid_json', [{}], ['PRIVATE_REASON_SENTINEL'], ['invalid_json']*9]
        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            target = Path(directory) / 'answer_diagnostic.jsonl'
            source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
            for invalid in [False, *invalid_values]:
                current = json.loads(json.dumps(event))
                if invalid is not False:
                    current['attempts'][0]['validation_errors'] = invalid
                target.write_text(json.dumps(current)+'\n',encoding='utf-8')
                stdout = io.StringIO()
                with patch('sys.argv',['-c','--run-id',event['run_id']]), contextlib.redirect_stdout(stdout):
                    exec(compile(source,'container-reader','exec'),{})
                container = json.loads(stdout.getvalue())
                safe = inspect_run._safe_result(container)
                self.assertEqual(safe['matches'],1 if invalid is False else 0)
                self.assertNotIn('PRIVATE_REASON_SENTINEL',stdout.getvalue())
                direct = inspect_run._safe_result({'scan_status':'complete_scan','bad_lines':0,'records':[current]})
                self.assertEqual(direct['matches'],1 if invalid is False else 0)

    def test_domain_failure_roundtrip_and_forged_kind_are_rejected(self):
        failure = {
            'schema_version':1, 'timestamp':'2026-10-22T00:00:00Z',
            'request_id':'10000000-0000-4000-8000-000000000001',
            'run_id':'20000000-0000-4000-8000-000000000002', 'seq':1,'elapsed_ms':0,
            'event':'dual_path_failure','failure_kind':'domain_error',
            'failure_code':'evidence_reference_invalid', 'last_observed_role':'simple_generator',
            'last_observed_stage':'generating_candidate','last_observed_status':'failed',
            'last_model_role':'simple_generator','last_model_stage':'generating_candidate',
            'last_model_status':'failed','records_scope':'failed_operation',
            'attempt_records_available':False,'attempt_records_count':None,'attempts':[],
            'attempts_truncated':False,'truncated':False,
        }
        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            target = Path(directory) / 'answer_diagnostic.jsonl'
            target.write_text(json.dumps(failure)+'\n',encoding='utf-8')
            source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
            stdout = io.StringIO()
            with patch('sys.argv',['-c','--run-id',failure['run_id']]), contextlib.redirect_stdout(stdout):
                exec(compile(source,'container-reader','exec'),{})
            container = json.loads(stdout.getvalue())
            self.assertEqual(container['matches'],1)
            self.assertEqual(inspect_run._safe_result(container)['records'][0]['failure_code'],'evidence_reference_invalid')
        forged = dict(failure, failure_kind='model_client_error')
        rejected = inspect_run._safe_result({'scan_status':'complete_scan','bad_lines':0,'records':[forged]})
        self.assertEqual(rejected['matches'], 0)
        self.assertEqual(rejected['bad_lines'], 1)
        self.assertEqual(rejected['records'], [])

    class FakeProcess:
        def __init__(self, output=b"{}", return_code=0):
            self.stdout = io.BytesIO(output)
            self.return_code = return_code
            self.terminated = False
        def wait(self, timeout=None):
            return self.return_code
        def terminate(self):
            self.terminated = True
        def kill(self):
            self.terminated = True
        def poll(self):
            return self.return_code

    def test_missing_or_invalid_filter_is_rejected_before_docker(self):
        for arguments in ([], ["--run-id", "not-a-uuid"]):
            with self.subTest(arguments=arguments), patch.object(
                inspect_run.subprocess, "Popen"
            ) as run, patch("sys.stderr.write"):
                self.assertEqual(inspect_run.main(arguments), 2)
                run.assert_not_called()

    def test_text_mode_is_opt_in_and_does_not_call_models_or_change_status(self):
        event = {
            "schema_version": 1, "timestamp": "2026-10-20T05:38:29Z",
            "request_id": "10000000-0000-4000-8000-000000000001",
            "run_id": "20000000-0000-4000-8000-000000000002",
            "seq": 1, "elapsed_ms": 0, "event": "dual_path_stage",
            "role": "checker", "stage": "checking", "status": "succeeded",
            "sequence": 1, "duration_ms": None,
        }
        response = {"scan_status": "complete_scan", "matches": 1, "bad_lines": 0, "records": [event]}
        output = json.dumps(response).encode()
        for arguments, human in (([], False), (["--format", "text"], True)):
            with self.subTest(human=human), patch.object(inspect_run, "_bounded_compose_output", return_value=(0, output)) as query:
                stdout = io.StringIO()
                with contextlib.redirect_stdout(stdout):
                    code = inspect_run.main(["--run-id", event["run_id"], *arguments])
                self.assertEqual(code, 0)
                query.assert_called_once()
                self.assertNotIn("--format", query.call_args.args[0])
                if human:
                    self.assertIn("北京时间", stdout.getvalue())
                    self.assertIn("不代表核查通过", stdout.getvalue())
                    self.assertIn("13:38:29+08:00", stdout.getvalue())
                else:
                    self.assertEqual(json.loads(stdout.getvalue())["matches"], 1)

    def test_text_truncated_and_empty_queries_do_not_claim_successful_generation(self):
        for status in ("truncated", "unavailable", "complete_scan"):
            with self.subTest(status=status), patch.object(inspect_run, "_bounded_compose_output", return_value=(0, json.dumps({"scan_status": status, "matches": 0, "bad_lines": 0, "records": []}).encode())):
                stdout = io.StringIO()
                with contextlib.redirect_stdout(stdout):
                    code = inspect_run.main(["--run-id", "20000000-0000-4000-8000-000000000002", "--format", "text"])
                self.assertEqual(code, 0 if status == "complete_scan" else 2)
                self.assertIn("不代表没有模型调用", stdout.getvalue())

    def test_text_display_has_a_byte_limit_and_marks_its_own_truncation(self):
        event = {"event": "dual_path_failure", "failure_code": "model_output_truncated"}
        result = {"scan_status": "complete_scan", "matches": 40, "bad_lines": 0, "records": [event] * 40}
        stdout = io.StringIO()
        with patch.object(inspect_run, "MAX_OUTPUT_BYTES", 2048), contextlib.redirect_stdout(stdout):
            truncated = inspect_run._print_result(result, "text")
        self.assertTrue(truncated)
        self.assertLessEqual(len(stdout.getvalue().encode()), 2048)
        self.assertIn("展示达到字节上限", stdout.getvalue())

    def test_both_filters_are_passed_to_fixed_compose_service(self):
        request_id = "10000000-0000-4000-8000-000000000001"
        run_id = "20000000-0000-4000-8000-000000000002"
        response = {"scan_status": "complete_scan", "matches": 0, "bad_lines": 0, "ambiguous": False, "records": []}
        process = self.FakeProcess(json.dumps(response).encode())
        with patch.object(inspect_run.subprocess, "Popen", return_value=process) as popen, patch("sys.stdout.write"):
            self.assertEqual(inspect_run.main(["--run-id", run_id, "--request-id", request_id]), 0)
        args, kwargs = popen.call_args
        self.assertIn("runtime", args[0])
        self.assertIn("--run-id", args[0])
        self.assertIn(run_id, args[0])
        self.assertIn("--request-id", args[0])
        self.assertIn(request_id, args[0])
        self.assertNotIn("shell", kwargs)
        self.assertFalse(kwargs.get("shell", False))
        self.assertEqual(kwargs["stderr"], inspect_run.subprocess.DEVNULL)
        self.assertLessEqual(inspect_run.TIMEOUT_SECONDS, 15)

    def test_result_is_reprojected_and_unknown_fields_are_removed(self):
        payload = {
            "scan_status": "complete_scan",
            "matches": 1,
            "bad_lines": 0,
            "ambiguous": False,
            "records": [{
                "schema_version": 1,
                "timestamp": "2026-10-19T00:00:00Z",
                "request_id": "10000000-0000-4000-8000-000000000001",
                "run_id": "20000000-0000-4000-8000-000000000002",
                "seq": 1,
                "elapsed_ms": 2,
                "event": "outlet_selected",
                "outlet": "legacy_free_text",
                "fallback_reasons": ["render_failed"],
                "question": "synthetic secret",
            }],
        }
        result = inspect_run._safe_result(payload)
        encoded = json.dumps(result)
        self.assertNotIn("synthetic secret", encoded)
        self.assertNotIn("question", encoded)
        self.assertEqual(result["records"][0]["fallback_reasons"], ["render_failed"])

    def test_truncated_scan_returns_nonzero(self):
        response = {"scan_status": "truncated", "matches": 0, "bad_lines": 0, "ambiguous": False, "records": []}
        process = self.FakeProcess(json.dumps(response).encode())
        with patch.object(inspect_run.subprocess, "Popen", return_value=process), patch("sys.stdout.write"):
            self.assertEqual(
                inspect_run.main(["--run-id", "20000000-0000-4000-8000-000000000002"]),
                2,
            )

    def test_container_scanner_filters_counts_bad_lines_and_marks_duplicate_seq(self):
        request_id = "10000000-0000-4000-8000-000000000001"
        run_id = "20000000-0000-4000-8000-000000000002"
        record = {
            "schema_version": 1,
            "timestamp": "2026-10-19T00:00:00Z",
            "request_id": request_id,
            "run_id": run_id,
            "seq": 1,
            "elapsed_ms": 0,
            "event": "outlet_selected",
            "outlet": "legacy_free_text",
            "fallback_reasons": ["render_failed"],
            "secret": "synthetic secret",
        }
        unrelated = dict(record, request_id="30000000-0000-4000-8000-000000000003", seq=2)
        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            path = Path(directory) / "answer_diagnostic.jsonl"
            path.write_text("\n".join((json.dumps(record), json.dumps(unrelated), json.dumps(record), "not-json")) + "\n", encoding="utf-8")
            source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
            stdout = io.StringIO()
            with patch("sys.argv", ["-c", "--run-id", run_id, "--request-id", request_id]), contextlib.redirect_stdout(stdout):
                exec(compile(source, "container-reader", "exec"), {})
        result = json.loads(stdout.getvalue())
        self.assertEqual(result["scan_status"], "complete_scan")
        self.assertEqual(result["matches"], 2)
        self.assertEqual(result["bad_lines"], 1)
        self.assertTrue(result["ambiguous"])
        self.assertNotIn("synthetic secret", stdout.getvalue())

    def test_container_scanner_marks_overlong_line_truncated(self):
        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            path = Path(directory) / "answer_diagnostic.jsonl"
            path.write_text("x" * 8193 + "\n", encoding="utf-8")
            source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
            stdout = io.StringIO()
            with patch("sys.argv", ["-c", "--request-id", "10000000-0000-4000-8000-000000000001"]), contextlib.redirect_stdout(stdout):
                exec(compile(source, "container-reader", "exec"), {})
        self.assertEqual(json.loads(stdout.getvalue())["scan_status"], "truncated")

    def test_docker_timeout_is_nonzero_and_redacted(self):
        timeout = subprocess.TimeoutExpired("docker compose", 15, output="secret argument")
        with patch.object(inspect_run, "_bounded_compose_output", side_effect=timeout), patch("sys.stdout.write") as output:
            self.assertEqual(inspect_run.main(["--run-id", "20000000-0000-4000-8000-000000000002"]), 2)
            self.assertNotIn("secret argument", "".join(call.args[0] for call in output.call_args_list))

    def test_host_reader_stops_at_output_byte_limit(self):
        process = self.FakeProcess(b"x" * (inspect_run.MAX_OUTPUT_BYTES + 100), return_code=None)
        with patch.object(inspect_run.subprocess, "Popen", return_value=process):
            with self.assertRaises(ValueError):
                inspect_run._bounded_compose_output(["synthetic"])
        self.assertTrue(process.terminated)

    def test_parent_exit_waits_for_inherited_pipe_then_returns_normally(self):
        child_code = "import time; time.sleep(0.08); print('child-finished', flush=True)"
        parent_code = "import subprocess,sys,time; time.sleep(0.05); subprocess.Popen([sys.executable, '-c', sys.argv[1]]); print('parent-finished', flush=True)"
        with patch.object(inspect_run, "TIMEOUT_SECONDS", 2):
            return_code, output = inspect_run._bounded_compose_output(
                [sys.executable, "-c", parent_code, child_code]
            )
        self.assertEqual(return_code, 0)
        self.assertIn(b"parent-finished", output)
        self.assertIn(b"child-finished", output)

    def test_parent_exit_with_inherited_pipe_is_bounded_and_kills_owned_child(self):
        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            marker = Path(directory) / "late-child-marker.txt"
            child_code = f"import time,pathlib; time.sleep(0.8); pathlib.Path({str(marker)!r}).write_text('late')"
            parent_code = "import subprocess,sys,time; time.sleep(0.05); subprocess.Popen([sys.executable, '-c', sys.argv[1]]); print('parent-finished', flush=True)"
            started = time.monotonic()
            with patch.object(inspect_run, "TIMEOUT_SECONDS", 0.25):
                with self.assertRaises(subprocess.TimeoutExpired):
                    inspect_run._bounded_compose_output(
                        [sys.executable, "-c", parent_code, child_code]
                    )
            self.assertLess(time.monotonic() - started, 1.5)
            time.sleep(0.9)
            self.assertFalse(marker.exists(), "owned descendant survived the query deadline")

    def test_container_projection_preserves_structure_and_strict_truncation(self):
        from datetime import datetime
        base = {
            "schema_version": 1, "timestamp": "2026-10-19T00:00:00Z",
            "request_id": "10000000-0000-4000-8000-000000000001",
            "run_id": "20000000-0000-4000-8000-000000000002",
            "seq": 1, "elapsed_ms": 0,
        }
        generation_end = dict(base, event="generation_end", status="finished", truncated=True)
        result = inspect_run._safe_result({"scan_status": "complete_scan", "bad_lines": 0, "records": [generation_end]})
        self.assertIs(result["records"][0]["truncated"], True)
        generation_end["truncated"] = "SYNTHETIC_PRIVATE_VALUE_SENTINEL"
        rejected = inspect_run._safe_result({"scan_status": "complete_scan", "bad_lines": 0, "records": [generation_end]})
        self.assertEqual(rejected["records"], [])
        self.assertEqual(rejected["bad_lines"], 1)

    def test_dual_path_failure_container_and_host_require_closed_safe_shape(self):
        base = {
            "schema_version": 1, "timestamp": "2026-10-19T00:00:00Z",
            "request_id": "10000000-0000-4000-8000-000000000001",
            "run_id": "20000000-0000-4000-8000-000000000002",
            "seq": 1, "elapsed_ms": 0,
        }
        failure = dict(base, event="dual_path_failure", failure_kind="model_client_error",
            failure_code="model_output_invalid", last_observed_role="classifier",
            last_observed_stage="classifying", last_observed_status="failed",
            last_model_role="classifier", last_model_stage="classifying",
            last_model_status="failed",
            records_scope="failed_operation", attempt_records_available=True,
            attempt_records_count=1, attempts=[{
                "role": "classifier", "attempt_kind": "original", "outcome": None,
                "finish_label": None, "failure_code": "model_output_invalid",
                "duration_ms": 0, "charged_tokens": 0,
                "charge_source": "provider_total", "is_estimated": False,
                "model": "SYNTHETIC_PRIVATE_MODEL_SENTINEL",
            }], attempts_truncated=False, truncated=False)
        result = inspect_run._safe_result({"scan_status": "complete_scan", "bad_lines": 0, "records": [failure]})
        self.assertEqual(result["matches"], 1)
        encoded = json.dumps(result)
        self.assertNotIn("SYNTHETIC_PRIVATE_MODEL_SENTINEL", encoded)
        self.assertNotIn('"model"', encoded)

        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            (Path(directory) / "answer_diagnostic.jsonl").write_text(json.dumps(failure) + "\n", encoding="utf-8")
            source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
            stdout = io.StringIO()
            with patch("sys.argv", ["-c", "--request-id", failure["request_id"]]), contextlib.redirect_stdout(stdout):
                exec(compile(source, "container-reader", "exec"), {})
        container_bytes = stdout.getvalue()
        self.assertNotIn("SYNTHETIC_PRIVATE_MODEL_SENTINEL", container_bytes)
        self.assertNotIn('"model"', container_bytes)
        container_result = json.loads(container_bytes)
        self.assertEqual(container_result["matches"], 1)
        safe_attempt = container_result["records"][0]["attempts"][0]
        self.assertEqual(safe_attempt["duration_ms"], 0)
        self.assertEqual(safe_attempt["charged_tokens"], 0)
        self.assertIs(safe_attempt["is_estimated"], False)
        self.assertIsNone(safe_attempt["outcome"])
        host_result = inspect_run._safe_result(container_result)
        self.assertEqual(host_result["matches"], 1)
        self.assertNotIn("SYNTHETIC_PRIVATE_MODEL_SENTINEL", json.dumps(host_result))

        for finish_label in (
            "stop", "length", "content_filter", "tool_calls_unsupported",
            "unknown_finish_reason", "refusal", "empty_content", "shape_invalid",
            "content_too_large", "content_encoding_invalid",
        ):
            candidate = json.loads(json.dumps(failure))
            candidate["attempts"][0]["finish_label"] = finish_label
            with tempfile.TemporaryDirectory(dir=ROOT) as directory:
                (Path(directory) / "answer_diagnostic.jsonl").write_text(json.dumps(candidate) + "\n", encoding="utf-8")
                source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
                stdout = io.StringIO()
                with patch("sys.argv", ["-c", "--request-id", candidate["request_id"]]), contextlib.redirect_stdout(stdout):
                    exec(compile(source, "container-reader", "exec"), {})
            projected = json.loads(stdout.getvalue())
            self.assertEqual(projected["matches"], 1, finish_label)
            self.assertEqual(projected["records"][0]["attempts"][0]["finish_label"], finish_label)
            self.assertEqual(inspect_run._safe_result(projected)["matches"], 1, finish_label)

        failure["attempts"][0]["charged_tokens"] = True
        rejected = inspect_run._safe_result({"scan_status": "complete_scan", "bad_lines": 0, "records": [failure]})
        self.assertEqual(rejected["records"], [])
        self.assertEqual(rejected["bad_lines"], 1)

        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            (Path(directory) / "answer_diagnostic.jsonl").write_text(json.dumps(failure) + "\n", encoding="utf-8")
            source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
            stdout = io.StringIO()
            with patch("sys.argv", ["-c", "--request-id", failure["request_id"]]), contextlib.redirect_stdout(stdout):
                exec(compile(source, "container-reader", "exec"), {})
        self.assertEqual(json.loads(stdout.getvalue())["bad_lines"], 1)

    def test_container_reader_rejects_invalid_dual_path_stage_before_output(self):
        record = {
            "schema_version": 1, "timestamp": "2026-10-19T00:00:00Z",
            "request_id": "10000000-0000-4000-8000-000000000001",
            "run_id": "20000000-0000-4000-8000-000000000002",
            "seq": 1, "elapsed_ms": 0, "event": "dual_path_stage",
            "role": "classifier", "stage": "classifying", "status": "started",
            "sequence": True, "duration_ms": None,
        }
        with tempfile.TemporaryDirectory(dir=ROOT) as directory:
            (Path(directory) / "answer_diagnostic.jsonl").write_text(json.dumps(record) + "\n", encoding="utf-8")
            source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f'Path({directory!r})')
            stdout = io.StringIO()
            with patch("sys.argv", ["-c", "--request-id", record["request_id"]]), contextlib.redirect_stdout(stdout):
                exec(compile(source, "container-reader", "exec"), {})
        result = json.loads(stdout.getvalue())
        self.assertEqual(result["matches"], 0)
        self.assertEqual(result["bad_lines"], 1)


if __name__ == "__main__":
    unittest.main()
