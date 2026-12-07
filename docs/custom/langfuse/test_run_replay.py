import contextlib
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from run_replay import Evidence, META, OBS, attrs, main, put


class ReplayTest(unittest.TestCase):
    def run_replay(self, spans, *options):
        with tempfile.TemporaryDirectory() as directory:
            batch = {"resourceSpans": [{"scopeSpans": [{"spans": spans}]}]}
            (Path(directory) / "input.json").write_text(json.dumps(batch), encoding="utf-8")
            with (patch("sys.argv", ["run_replay.py", directory, *options]),
                  patch("run_replay.Exporter") as exporter,
                  contextlib.redirect_stdout(io.StringIO()) as output,
                  contextlib.redirect_stderr(io.StringIO()) as errors):
                try:
                    main()
                except SystemExit as error:
                    exporter.return_value.send.assert_not_called()
                    return error.code, errors.getvalue(), []
                sent = [
                    span
                    for call in exporter.return_value.send.call_args_list
                    for resource in call.args[0]["resourceSpans"]
                    for scope in resource["scopeSpans"]
                    for span in scope["spans"]
                ]
                return 0, output.getvalue(), sent

    def generation(self, span_id, start, end, run="run", **fields):
        span = {"traceId": "a" * 32, "spanId": span_id, "startTimeUnixNano": str(start),
                "endTimeUnixNano": str(end)}
        put(span, {OBS+"type": "generation", META+"run_id": run, META+"workspace_id": "workspace",
                   **fields})
        return span

    def test_replay_isolated_ids_first_bounds_and_exact_tool_time(self):
        request = self.generation("1" * 16, 100, 250, **{
            OBS+"output": json.dumps({"tool_calls": [{"id": "call", "name": "lookup"}]}),
        })
        result = self.generation("2" * 16, 3_000_001, 4_000_000, **{
            OBS+"input": json.dumps([{"role": "tool", "tool_call_id": "call", "content": "ok"}]),
        })
        duplicate = dict(request, startTimeUnixNano="1", endTimeUnixNano="999999999")
        options = ("--endpoint", "http://localhost:4318/v1/traces", "--confirm")
        code, output, first = self.run_replay([request, result, duplicate], *options)
        self.assertEqual(code, 0, output)
        self.assertEqual(len(first), 4)
        self.assertEqual(len({(s["traceId"], s["spanId"]) for s in first}), 4)
        by_type = {attrs(s)[OBS+"type"]: s for s in first}
        self.assertEqual(by_type["agent"]["startTimeUnixNano"], "100")
        self.assertEqual(by_type["agent"]["endTimeUnixNano"], "4000000")
        self.assertEqual(by_type["tool"]["startTimeUnixNano"], "250")
        self.assertEqual(by_type["tool"]["endTimeUnixNano"], "250")
        batch = attrs(first[0])[META+"replay_batch"]
        self.assertTrue(all(attrs(s)[META+"replay_batch"] == batch for s in first))
        self.assertIn(batch, output)
        self.assertIn(first[0]["traceId"][:12], output)
        code, output, second = self.run_replay([request, result], *options)
        self.assertEqual(code, 0, output)
        self.assertNotEqual(first[0]["traceId"], second[0]["traceId"])

    def test_conflicting_runs_rejected_before_sending(self):
        first = self.generation("1" * 16, 100, 250)
        second = self.generation("1" * 16, 100, 250, run="other")
        code, output, _ = self.run_replay(
            [first, second], "--endpoint", "http://127.0.0.1:4318", "--confirm")
        self.assertEqual(code, 2)
        self.assertIn("multiple runs", output)

    def test_endpoint_requires_opt_ins(self):
        for endpoint, options, message in (
            ("http://127.0.0.1:4318", (), "--confirm"),
            ("http://example.invalid:4318", ("--confirm",), "--allow-remote"),
        ):
            with self.subTest(endpoint=endpoint):
                code, output, _ = self.run_replay([], "--endpoint", endpoint, *options)
                self.assertEqual(code, 2)
                self.assertIn(message, output)


class EvidenceTest(unittest.TestCase):
    def test_history_before_request_and_other_runs(self):
        evidence = Evidence()
        message = {"role": "tool", "tool_call_id": "c", "content": "result"}
        evidence.observe(("w", "r"), "later", 30, [message], [])
        evidence.observe(("w", "r"), "earlier", 20, [message], [])
        evidence.observe(("w", "other"), "foreign", 10, [dict(message, content="wrong")], [])
        evidence.observe(("w", "r"), "origin", 1, [], [{"id": "c", "name": "lookup", "args": {}}])
        self.assertEqual(list(evidence.matches(("w", "r"), "origin")), [
            ("c", "lookup", {}, "result", "earlier", 20)])
        evidence.observe(("w", "r"), "conflict", 40, [dict(message, content="changed")], [])
        self.assertEqual(list(evidence.matches(("w", "r"), "origin")), [])


    def test_trace_input_uses_latest_nonempty_user_message(self):
        import json
        from run_replay import trace_input_preview

        messages = [
            {"role": "system", "content": "instructions"},
            {"role": "user", "content": "previous request"},
            {"role": "tool", "content": "tool data"},
            {"role": "user", "content": "current request"},
            {"role": "user", "content": " "},
        ]
        self.assertEqual(trace_input_preview(json.dumps(messages)), '"current request"')
        self.assertEqual(trace_input_preview(json.dumps(messages[:1])), "null")
        self.assertEqual(trace_input_preview('"plain input"'), '"plain input"')

    def test_trace_output_previews_tool_only_generation(self):
        import json
        from run_replay import trace_output_preview

        output = {"content": "", "tool_calls": [
            {"name": "read_file"}, {"function": {"name": "bash"}}]}
        self.assertEqual(trace_output_preview(json.dumps(output)), "Tool calls: read_file, bash")
        output["content"] = "answer"
        self.assertEqual(trace_output_preview(json.dumps(output)), "answer")
        self.assertEqual(trace_output_preview('{"content":"answer"}'), '{"content":"answer"}')

    def test_unpaired_history_does_not_count_as_result_conflict(self):
        evidence = Evidence()
        context = ("w", "r")
        def result(key, content):
            return {"role": "tool", "tool_call_id": key, "content": content}

        evidence.observe(context, "request", 1, [], [{"id": "paired", "name": "lookup"}])
        evidence.observe(context, "early", 2, [result("orphan", "full"), result("paired", "a")], [])
        evidence.observe(context, "late", 3, [result("orphan", "short"), result("paired", "b")], [])
        self.assertEqual(evidence.result_diagnostics(), {
            "conflicting result keys": 1,
            "unpaired history keys": 1,
            "ambiguous request keys": 0,
        })
        self.assertEqual(list(evidence.matches(context, "request")), [])

    def test_compacted_tool_result_keeps_complete_evidence(self):
        context = ("w", "r")
        for reverse in (False, True):
            evidence = Evidence()
            evidence.observe(context, "request", 1, [], [{"id": "c", "name": "lookup"}])
            full = "prefix12345suffix"
            compacted = "prefix\n... [tool result compacted: 5 chars omitted] ...\nsuffix"
            observations = [("full", 2, full), ("compacted", 3, compacted)]
            for source, timestamp, content in observations[::(-1 if reverse else 1)]:
                evidence.observe(context, source, timestamp,
                                 [{"role": "tool", "tool_call_id": "c", "content": content}], [])
            self.assertEqual(list(evidence.matches(context, "request")), [
                ("c", "lookup", None, full, "full", 2)])
            self.assertEqual(evidence.result_diagnostics()["conflicting result keys"], 0)
